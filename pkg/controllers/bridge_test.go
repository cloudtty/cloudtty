/*
Copyright The CloudTTY Authors.

SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
	"github.com/cloudtty/cloudtty/pkg/constants"
	"github.com/cloudtty/cloudtty/pkg/utils/gclient"
)

func backendCloudShell() *cloudshellv1alpha1.CloudShell {
	return &cloudshellv1alpha1.CloudShell{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "team-a",
			UID:       types.UID("uid-1234"),
		},
		Spec: cloudshellv1alpha1.CloudShellSpec{
			Backend: &cloudshellv1alpha1.BackendRef{
				Type:   "cubesandbox",
				Config: map[string]string{"endpoint": "http://10.233.33.33:80", "sandboxID": "demo-sandbox", "shell": "/bin/bash"},
			},
		},
	}
}

func TestIsBackendPath(t *testing.T) {
	legacy := &cloudshellv1alpha1.CloudShell{}
	if isBackendPath(legacy) {
		t.Fatal("legacy CR (Backend=nil) must not take backend path")
	}
	if isBackendPath(nil) {
		t.Fatal("nil CR must not take backend path")
	}
	if !isBackendPath(backendCloudShell()) {
		t.Fatal("CR with Backend set must take backend path")
	}
}

func TestBridgePodNameAndSelectorLabel(t *testing.T) {
	cs := backendCloudShell()
	if got, want := bridgePodName(cs), "cloudshell-bridge-demo"; got != want {
		t.Fatalf("bridge pod name: got %q want %q", got, want)
	}
}

func TestBridgeAllowedType(t *testing.T) {
	c := &Controller{}
	if !bridgeAllowedType(c, "echo") {
		t.Fatal("default registry must allow echo (verification backend)")
	}
	if !bridgeAllowedType(c, "cubesandbox") {
		t.Fatal("default registry must allow cubesandbox (Sub-4 adapter)")
	}
	if bridgeAllowedType(c, "unknown-backend") {
		t.Fatal("default registry must reject unknown backend")
	}

	c = (&Controller{}).WithBridgeConfig("", map[string]bool{"cubesandbox": true})
	if bridgeAllowedType(c, "echo") {
		t.Fatal("injected registry must not implicitly allow echo")
	}
	if !bridgeAllowedType(c, "cubesandbox") {
		t.Fatal("injected registry must allow cubesandbox")
	}
}

func TestBridgeConditionTypeQualified(t *testing.T) {
	// metav1.Condition.Type must be "domain/name" (k8s validation regex);
	// a bare name makes every status update fail and the CR never gets Ready.
	if !strings.Contains(bridgeConditionType, "/") {
		t.Fatalf("bridgeConditionType %q is not qualified as domain/name", bridgeConditionType)
	}
}

func TestDesiredBridgePod(t *testing.T) {
	cs := backendCloudShell()
	c := &Controller{Scheme: gclient.NewSchema()}

	pod, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatalf("desiredBridgePod: %v", err)
	}

	if pod.Name != "cloudshell-bridge-demo" {
		t.Fatalf("pod name = %q", pod.Name)
	}
	if pod.Namespace != "team-a" {
		t.Fatalf("pod namespace = %q", pod.Namespace)
	}
	// Only the Service selector label should be present. owner-name in
	// particular would make the worker pool treat the bridge Pod as an idle
	// worker and potentially delete it.
	if len(pod.Labels) != 1 || pod.Labels[constants.WorkerNameLabelKey] != pod.Name {
		t.Fatalf("bridge pod labels = %#v, want only %s=%q", pod.Labels, constants.WorkerNameLabelKey, pod.Name)
	}
	if got := pod.Spec.Containers[0].Image; got != defaultBridgeImage {
		t.Fatalf("image = %q, want default %q", got, defaultBridgeImage)
	}
	if len(pod.Spec.Containers[0].Ports) != 1 || pod.Spec.Containers[0].Ports[0].ContainerPort != constants.DefaultServicePort {
		t.Fatalf("bridge ports = %#v", pod.Spec.Containers[0].Ports)
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("restart policy = %q", pod.Spec.RestartPolicy)
	}
	// Owner reference ties lifecycle to the CR (garbage collection safety net).
	if len(pod.OwnerReferences) != 1 || pod.OwnerReferences[0].Name != "demo" {
		t.Fatalf("owner refs = %#v", pod.OwnerReferences)
	}

	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env[bridgeEnvBackendType] != "cubesandbox" {
		t.Fatalf("backend type env = %q", env[bridgeEnvBackendType])
	}
	for _, key := range []string{"CLOUDSHELL_SESSION_KEY", "CLOUDSHELL_NAMESPACE", "CLOUDSHELL_NAME"} {
		if _, ok := env[key]; ok {
			t.Errorf("unused env %s must not be injected into bridge Pod", key)
		}
	}

	var cfg map[string]string
	if err := json.Unmarshal([]byte(env[bridgeEnvBackendCfg]), &cfg); err != nil {
		t.Fatalf("backend config env is not JSON: %v (%q)", err, env[bridgeEnvBackendCfg])
	}
	if cfg["endpoint"] != "http://10.233.33.33:80" || cfg["sandboxID"] != "demo-sandbox" || cfg["shell"] != "/bin/bash" {
		t.Fatalf("backend config = %#v", cfg)
	}
}

func TestDesiredBridgePodExplicitImage(t *testing.T) {
	cs := backendCloudShell()
	c := (&Controller{Scheme: gclient.NewSchema()}).WithBridgeConfig("registry.example/bridge:v1", nil)
	pod, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatalf("desiredBridgePod: %v", err)
	}
	if got := pod.Spec.Containers[0].Image; got != "registry.example/bridge:v1" {
		t.Fatalf("image = %q, want explicit image", got)
	}
}

func TestDesiredBridgePodDefaultEnvPassthrough(t *testing.T) {
	t.Setenv("BRIDGE_BUFFER_LIMIT", "4096")
	t.Setenv("BRIDGE_HEARTBEAT_INTERVAL", "15s")
	t.Setenv("CUBESANDBOX_SHELL", "/bin/bash")
	// GRACE_PERIOD left unset: it must not appear in the pod env.

	cs := backendCloudShell()
	c := &Controller{Scheme: gclient.NewSchema()}
	pod, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatalf("desiredBridgePod: %v", err)
	}

	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["BRIDGE_BUFFER_LIMIT"] != "4096" {
		t.Errorf("BRIDGE_BUFFER_LIMIT = %q, want 4096", env["BRIDGE_BUFFER_LIMIT"])
	}
	if env["BRIDGE_HEARTBEAT_INTERVAL"] != "15s" {
		t.Errorf("BRIDGE_HEARTBEAT_INTERVAL = %q, want 15s", env["BRIDGE_HEARTBEAT_INTERVAL"])
	}
	if env["CUBESANDBOX_SHELL"] != "/bin/bash" {
		t.Errorf("CUBESANDBOX_SHELL = %q, want /bin/bash", env["CUBESANDBOX_SHELL"])
	}
	if _, ok := env["BRIDGE_GRACE_PERIOD"]; ok {
		t.Errorf("unset BRIDGE_GRACE_PERIOD should not be injected, got %q", env["BRIDGE_GRACE_PERIOD"])
	}

	// The base env keys must still be present.
	if env[bridgeEnvBackendType] != "cubesandbox" {
		t.Errorf("base backend env lost: %q", env[bridgeEnvBackendType])
	}
}

func TestDesiredBridgePodNeverInjectsPerSandboxIdentity(t *testing.T) {
	// Per-sandbox identity must never be taken from the controller process env,
	// otherwise every CloudShell would point at the same sandbox. These values
	// come only from the CR's backend config.
	t.Setenv("CUBESANDBOX_ENDPOINT", "http://wrong:9999")
	t.Setenv("CUBESANDBOX_SANDBOX_ID", "wrong-sandbox-id")
	t.Setenv("CUBESANDBOX_ENVD_PORT", "9999")

	cs := backendCloudShell()
	c := &Controller{Scheme: gclient.NewSchema()}
	pod, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatalf("desiredBridgePod: %v", err)
	}
	for _, e := range pod.Spec.Containers[0].Env {
		switch e.Name {
		case "CUBESANDBOX_ENDPOINT", "CUBESANDBOX_SANDBOX_ID", "CUBESANDBOX_ENVD_PORT":
			t.Errorf("per-sandbox identity %s must not be injected into bridge Pod", e.Name)
		}
	}
}

func TestBridgePodByteStable(t *testing.T) {
	cs := backendCloudShell()
	c := &Controller{Scheme: gclient.NewSchema()}
	a, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.desiredBridgePod(cs)
	if err != nil {
		t.Fatal(err)
	}
	aJSON, _ := json.Marshal(a)
	bJSON, _ := json.Marshal(b)
	if string(aJSON) != string(bJSON) {
		t.Fatalf("desiredBridgePod is not deterministic:\n%s\n%s", aJSON, bJSON)
	}
}

func TestDesiredBridgeService(t *testing.T) {
	cs := backendCloudShell()
	c := &Controller{Scheme: gclient.NewSchema()}

	svc, err := c.desiredBridgeService(cs)
	if err != nil {
		t.Fatalf("desiredBridgeService: %v", err)
	}
	if svc.Name != bridgePodName(cs) {
		t.Fatalf("service name = %q, want %q", svc.Name, bridgePodName(cs))
	}
	if svc.Namespace != cs.Namespace {
		t.Fatalf("service namespace = %q, want %q", svc.Namespace, cs.Namespace)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Fatalf("service type = %q, want ClusterIP", svc.Spec.Type)
	}
	if got := svc.Spec.Selector[constants.WorkerNameLabelKey]; got != bridgePodName(cs) {
		t.Fatalf("selector %s = %q, want %q", constants.WorkerNameLabelKey, got, bridgePodName(cs))
	}
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != constants.DefaultServicePort {
		t.Fatalf("unexpected service ports: %+v", svc.Spec.Ports)
	}
	if len(svc.Labels) != 0 {
		t.Fatalf("bridge service labels = %#v, want none", svc.Labels)
	}
	if !metav1.IsControlledBy(svc, cs) {
		t.Fatal("bridge service must be owned by the CloudShell CR")
	}
}

func TestNeedsBridgeService(t *testing.T) {
	cases := []struct {
		mode cloudshellv1alpha1.ExposureMode
		want bool
	}{
		{"", false},
		{cloudshellv1alpha1.ExposureServiceNodePort, false},
		{cloudshellv1alpha1.ExposureServiceClusterIP, true},
		{cloudshellv1alpha1.ExposureIngress, true},
		{cloudshellv1alpha1.ExposureVirtualService, true},
		{cloudshellv1alpha1.ExposureGatewayAPI, true},
	}
	for _, tc := range cases {
		if got := needsBridgeService(tc.mode); got != tc.want {
			t.Errorf("needsBridgeService(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

// routeCleanupClient is a minimal in-memory client for removeBridge cleanup
// tests: it only implements Get/Delete/Update, which are the calls made by
// removeBridge, removeCloudshellRoute, and deleteGatewayAPIRoute.
type routeCleanupClient struct {
	client.Client
	objects map[string]client.Object
}

func objectStoreKey(obj client.Object) string {
	return fmt.Sprintf("%T/%s", obj, client.ObjectKeyFromObject(obj))
}

func (c *routeCleanupClient) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	stored, ok := c.objects[fmt.Sprintf("%T/%s", obj, key)]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "object"}, key.Name)
	}
	switch dst := obj.(type) {
	case *corev1.Pod:
		*dst = *stored.(*corev1.Pod)
	case *corev1.Service:
		*dst = *stored.(*corev1.Service)
	case *gatewayv1beta1.HTTPRoute:
		*dst = *stored.(*gatewayv1beta1.HTTPRoute)
	case *cloudshellv1alpha1.CloudShell:
		*dst = *stored.(*cloudshellv1alpha1.CloudShell)
	default:
		return fmt.Errorf("unsupported object type %T", obj)
	}
	return nil
}

func (c *routeCleanupClient) Delete(_ context.Context, obj client.Object, _ ...client.DeleteOption) error {
	delete(c.objects, objectStoreKey(obj))
	return nil
}

func (c *routeCleanupClient) Update(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
	c.objects[objectStoreKey(obj)] = obj.DeepCopyObject().(client.Object)
	return nil
}

func TestRemoveBridgeGatewayAPIRoute(t *testing.T) {
	cs := backendCloudShell()
	cs.Spec.ExposeMode = cloudshellv1alpha1.ExposureGatewayAPI
	cs.Finalizers = []string{CloudshellControllerFinalizer}
	cs.Status.AccessURL = "http://gateway.example/terminal"

	scheme := gclient.NewSchema()
	route := desiredGatewayAPIRoute(cs, bridgePodName(cs), "gateway-system", "shared-gateway", "https")
	if err := ctrlutil.SetControllerReference(cs, route, scheme); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: cs.Namespace, Name: bridgePodName(cs)}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: cs.Namespace, Name: bridgeServiceName(cs)}}
	store := &routeCleanupClient{objects: map[string]client.Object{}}
	for _, obj := range []client.Object{cs.DeepCopy(), route, pod, svc} {
		store.objects[objectStoreKey(obj)] = obj
	}
	c := &Controller{Client: store, Scheme: scheme}

	if err := c.removeBridge(context.Background(), cs); err != nil {
		t.Fatalf("removeBridge: %v", err)
	}
	for _, obj := range []client.Object{route, pod, svc} {
		if _, ok := store.objects[objectStoreKey(obj)]; ok {
			t.Errorf("expected %s to be deleted", objectStoreKey(obj))
		}
	}
	if len(cs.Finalizers) != 0 {
		t.Errorf("finalizers not removed: %v", cs.Finalizers)
	}
	if cs.Status.AccessURL != "" {
		t.Errorf("gateway route status not cleared: %q", cs.Status.AccessURL)
	}
}

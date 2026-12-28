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
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
	"github.com/cloudtty/cloudtty/pkg/constants"
	"github.com/cloudtty/cloudtty/pkg/manifests"
	"github.com/cloudtty/cloudtty/pkg/utils"
)

const (
	// defaultBridgeImage is the fallback image for bridge Pods when no image
	// is configured via WithBridgeConfig. It is intentionally a distinct image
	// from the legacy ttyd worker image: the bridge binary is a different
	// process. Deployment charts should pin this explicitly.
	defaultBridgeImage = "ghcr.io/cloudtty/cloudtty-bridge:latest"

	// bridgeForLabelKey marks a Pod as the bridge helper of a CloudShell.
	bridgeForLabelKey = "cloudshell.cloudtty.io/bridge-for"

	// Env keys consumed by the bridge process entrypoint.
	bridgeEnvBackendType = "CLOUDSHELL_BACKEND_TYPE"
	bridgeEnvBackendCfg  = "CLOUDSHELL_BACKEND_CONFIG"
	bridgeEnvNamespace   = "CLOUDSHELL_NAMESPACE"
	bridgeEnvName        = "CLOUDSHELL_NAME"
	bridgeEnvSessionKey  = "CLOUDSHELL_SESSION_KEY"

	// bridgeConditionType is surfaced on status.conditions for backend errors
	// (unknown type, invalid config). It is display-only. Kubernetes requires
	// condition types to be qualified as "domain/name" (see GatewayRouteReadyCondition).
	bridgeConditionType = "cloudtty.io/BackendReady"
)

// bridgeDefaultEnvKeys are deployment-level defaults copied from the
// controller process env into each bridge Pod. Unset keys are skipped so the
// bridge falls back to its built-in defaults. Per-CR values always win: the
// bridge applies these as adapter defaults, which CLOUDSHELL_BACKEND_CONFIG
// overrides.
//
// Only stateless defaults belong here. Per-sandbox identity (endpoint,
// sandboxID, envd port) must NOT be listed — injecting one globally would
// point every CloudShell at the same sandbox. Those stay in the CR config.
var bridgeDefaultEnvKeys = []string{
	// Bridge timing knobs (no CRD field; deployment concern).
	"BRIDGE_BUFFER_LIMIT",
	"BRIDGE_GRACE_PERIOD",
	"BRIDGE_HEARTBEAT_INTERVAL",
	"BRIDGE_PONG_TIMEOUT",
	// Default shell for CubeSandbox sessions. /bin/bash reinstalls the SIGINT
	// handler at startup so Ctrl-C works; the adapter's /bin/sh fallback does
	// not. A CR's spec.backend.config.shell still overrides this.
	"CUBESANDBOX_SHELL",
}

// bridgeDefaultEnv returns the deployment-level env vars set on the controller
// process, for injection into a bridge Pod. Values are passed through verbatim;
// the bridge validates them and applies defaults for anything malformed.
func bridgeDefaultEnv() []corev1.EnvVar {
	var out []corev1.EnvVar
	for _, key := range bridgeDefaultEnvKeys {
		if v, ok := os.LookupEnv(key); ok {
			out = append(out, corev1.EnvVar{Name: key, Value: v})
		}
	}
	return out
}

// WithBridgeConfig configures the bridge path. Callers may pass an empty
// image (falls back to defaultBridgeImage) and a nil backendTypes (falls back
// to the built-in set). This setter is additive: not calling it keeps the
// legacy-only behaviour byte-for-byte.
func (c *Controller) WithBridgeConfig(image string, backendTypes map[string]bool) *Controller {
	c.bridgeImage = image
	c.backendTypes = backendTypes
	return c
}

// isBackendPath reports whether a CloudShell uses the generic backend path.
// Legacy CRs (Backend unset) always take the original Kubernetes Pod + ttyd
// path, untouched.
func isBackendPath(cs *cloudshellv1alpha1.CloudShell) bool {
	return cs != nil && cs.Spec.Backend != nil
}

// bridgePodName is deterministic so reconcile is idempotent: one CloudShell
// maps to exactly one bridge Pod, recreated if deleted.
func bridgePodName(cs *cloudshellv1alpha1.CloudShell) string {
	return fmt.Sprintf("cloudshell-bridge-%s", cs.Name)
}

// bridgeServiceName matches the workerPool convention: a ClusterIP Service
// named after the Pod. Legacy Ingress / VirtualService / GatewayAPI routes
// target that Service name, so the bridge path creates one too.
func bridgeServiceName(cs *cloudshellv1alpha1.CloudShell) string {
	return bridgePodName(cs)
}

// needsBridgeService reports whether an expose mode relies on the per-Pod
// ClusterIP Service that workerPool creates on the legacy path. NodePort (and
// the default empty mode) instead creates its own "cloudshell-<name>" Service
// inside CreateRouteRule.
func needsBridgeService(mode cloudshellv1alpha1.ExposureMode) bool {
	switch mode {
	case "", cloudshellv1alpha1.ExposureServiceNodePort:
		return false
	default:
		return true
	}
}

// bridgeAllowedType validates backend.type against the controller's registry.
// A nil registry accepts the built-in types:
//   - echo:        in-process verification backend (Sub-2b)
//   - cubesandbox: CubeSandbox envd adapter (Sub-4)
//
// Extra types can be injected via WithBridgeConfig without changing the CRD.
func bridgeAllowedType(c *Controller, typeName string) bool {
	if c.backendTypes != nil {
		return c.backendTypes[typeName]
	}
	return typeName == "echo" || typeName == "cubesandbox"
}

// desiredBridgePod builds the bridge Pod spec. Pure function apart from the
// owner reference (needs the scheme), so it is straightforward to assert in
// tests. It mirrors worker Pod shape (7681 port, same selector label) so the
// existing Service / Ingress / GatewayAPI plumbing is reused unchanged.
func (c *Controller) desiredBridgePod(cs *cloudshellv1alpha1.CloudShell) (*corev1.Pod, error) {
	cfgJSON, err := json.Marshal(cs.Spec.Backend.Config)
	if err != nil {
		return nil, fmt.Errorf("marshal backend config: %w", err)
	}
	image := c.bridgeImage
	if image == "" {
		image = defaultBridgeImage
	}

	labels := map[string]string{
		// Same label the Service selector expects (see ServiceTmplV1).
		constants.WorkerOwnerLabelKey: "",
		constants.WorkerNameLabelKey:  bridgePodName(cs),
		// Marks this Pod as a bridge helper and ties it to its CloudShell.
		bridgeForLabelKey: cs.Name,
	}
	if cs.UID != "" {
		labels["cloudshell.cloudtty.io/uid"] = string(cs.UID)
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bridgePodName(cs),
			Namespace: cs.Namespace,
			Labels:    labels,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:            "bridge",
					Image:           image,
					ImagePullPolicy: corev1.PullIfNotPresent,
					Ports: []corev1.ContainerPort{
						{Name: "tty-ui", ContainerPort: constants.DefaultServicePort, Protocol: corev1.ProtocolTCP},
					},
					Env: append([]corev1.EnvVar{
						{Name: bridgeEnvBackendType, Value: cs.Spec.Backend.Type},
						{Name: bridgeEnvBackendCfg, Value: string(cfgJSON)},
						{Name: bridgeEnvNamespace, Value: cs.Namespace},
						{Name: bridgeEnvName, Value: cs.Name},
						{Name: bridgeEnvSessionKey, Value: fmt.Sprintf("%s/%s", cs.Namespace, cs.Name)},
					}, bridgeDefaultEnv()...),
					Resources: corev1.ResourceRequirements{},
				},
			},
			RestartPolicy: corev1.RestartPolicyNever,
		},
	}
	if c.resources != nil {
		pod.Spec.Containers[0].Resources = corev1.ResourceRequirements{
			Limits:   c.resources.Limits,
			Requests: c.resources.Requests,
		}
	}
	if len(c.nodeSelector) > 0 {
		pod.Spec.NodeSelector = c.nodeSelector
	}

	if err := ctrlutil.SetControllerReference(cs, pod, c.Scheme); err != nil {
		return nil, fmt.Errorf("set owner reference on bridge pod: %w", err)
	}
	return pod, nil
}

// ensureBridgePod creates the bridge Pod if missing. An existing Pod is left
// untouched — container restarts are not a controller concern.
func (c *Controller) ensureBridgePod(ctx context.Context, cs *cloudshellv1alpha1.CloudShell) (*corev1.Pod, error) {
	key := types.NamespacedName{Namespace: cs.Namespace, Name: bridgePodName(cs)}
	existing := &corev1.Pod{}
	if err := c.Get(ctx, key, existing); err == nil {
		return existing, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}

	pod, err := c.desiredBridgePod(cs)
	if err != nil {
		return nil, err
	}
	if err := c.Create(ctx, pod); err != nil {
		if apierrors.IsAlreadyExists(err) {
			if err := c.Get(ctx, key, existing); err != nil {
				return nil, err
			}
			return existing, nil
		}
		return nil, err
	}
	klog.InfoS("bridge pod created", "cloudshell", klog.KObj(cs), "pod", pod.Name)
	return pod, nil
}

// desiredBridgeService builds the ClusterIP Service that backs Ingress,
// VirtualService, GatewayAPI and ClusterIP exposure modes. It mirrors the
// Service created by workerPool.CreateServiceFor on the legacy path so the
// existing route functions can be reused unchanged.
func (c *Controller) desiredBridgeService(cs *cloudshellv1alpha1.CloudShell) (*corev1.Service, error) {
	serviceBytes, err := utils.ParseTemplate(manifests.ServiceTmplV1, struct {
		Name      string
		Namespace string
		Worker    string
		Type      string
	}{
		Name:      bridgeServiceName(cs),
		Namespace: cs.Namespace,
		Worker:    bridgePodName(cs),
		Type:      string(corev1.ServiceTypeClusterIP),
	})
	if err != nil {
		return nil, fmt.Errorf("parse bridge service manifest: %w", err)
	}

	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(serviceBytes, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("decode bridge service manifest: %w", err)
	}
	svc := obj.(*corev1.Service)
	svc.SetLabels(map[string]string{constants.WorkerOwnerLabelKey: cs.Name})
	if err := ctrlutil.SetControllerReference(cs, svc, c.Scheme); err != nil {
		return nil, fmt.Errorf("set owner reference on bridge service: %w", err)
	}
	return svc, nil
}

// ensureBridgeService creates or updates the ClusterIP Service for the bridge
// Pod. Called only for expose modes that need a Pod-named Service.
func (c *Controller) ensureBridgeService(cs *cloudshellv1alpha1.CloudShell) (*corev1.Service, error) {
	svc, err := c.desiredBridgeService(cs)
	if err != nil {
		return nil, err
	}
	return svc, utils.CreateOrUpdateService(c.Client, svc)
}

// setBridgeCondition records a display-only condition on the CloudShell.
func (c *Controller) setBridgeCondition(ctx context.Context, cs *cloudshellv1alpha1.CloudShell, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&cs.Status.Conditions, metav1.Condition{
		Type:               bridgeConditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: cs.Generation,
	})
	// Best-effort status write; a failed write must not block reconcile.
	if err := c.UpdateCloudshellStatus(ctx, cs, cs.Status.Phase); err != nil {
		klog.ErrorS(err, "failed to update bridge condition", "cloudshell", klog.KObj(cs))
	}
}

// syncBridge is the backend-path branch of syncCloudShell. It creates the
// bridge Pod, reuses the existing route plumbing, and writes status. It never
// touches the worker pool or the sandbox.
func (c *Controller) syncBridge(ctx context.Context, cs *cloudshellv1alpha1.CloudShell) (*time.Duration, error) {
	// TTL timeout mirrors the legacy path: tear down the bridge and either
	// delete the CR (Cleanup) or mark it Complete.
	t := nextRequeueTimeDuration(cs)
	if t != nil && *t < 0 {
		if err := c.removeBridge(ctx, cs); err != nil {
			return nil, err
		}
		if cs.Spec.Cleanup {
			return nil, c.Delete(ctx, cs)
		}
		return nil, c.UpdateCloudshellStatus(ctx, cs, cloudshellv1alpha1.PhaseCompleted)
	}

	if !bridgeAllowedType(c, cs.Spec.Backend.Type) {
		msg := fmt.Sprintf("unsupported backend type %q", cs.Spec.Backend.Type)
		c.setBridgeCondition(ctx, cs, metav1.ConditionFalse, "UnsupportedBackendType", msg)
		return nil, c.UpdateCloudshellStatus(ctx, cs, cloudshellv1alpha1.PhaseFailed)
	}

	pod, err := c.ensureBridgePod(ctx, cs)
	if err != nil {
		return nil, fmt.Errorf("failed to ensure bridge pod: %w", err)
	}

	// CreateRouteRule reuses the legacy route plumbing. NodePort builds its own
	// "cloudshell-<name>" Service selecting the bridge Pod; all other modes
	// target a Service named after the Pod, which workerPool provides on the
	// legacy path. Provide the equivalent here.
	var bridgeSvc *corev1.Service
	if needsBridgeService(cs.Spec.ExposeMode) {
		bridgeSvc, err = c.ensureBridgeService(cs)
		if err != nil {
			return nil, fmt.Errorf("failed to ensure bridge service: %w", err)
		}
	}

	url, err := c.CreateRouteRule(ctx, cs, pod)
	if err != nil {
		return nil, fmt.Errorf("failed to create route for bridge: %w", err)
	}
	if url == "" && cs.Spec.ExposeMode == cloudshellv1alpha1.ExposureServiceClusterIP && bridgeSvc != nil {
		url = fmt.Sprintf("%s:%d", bridgeSvc.Name, constants.DefaultServicePort)
	}
	cs.Status.AccessURL = url

	// Gateway API controllers publish HTTPRoute status asynchronously; keep
	// reconciling until the route is accepted and its backend resolved.
	if cs.Spec.ExposeMode == cloudshellv1alpha1.ExposureGatewayAPI && url == "" && gatewayRouteIsPending(cs) {
		requeue := gatewayAPIRouteRequeuePeriod
		if t == nil || requeue < *t {
			t = &requeue
		}
	}

	c.setBridgeCondition(ctx, cs, metav1.ConditionTrue, "BridgeReady", "bridge pod is present")

	if cs.Status.LastScheduleTime == nil {
		now := metav1.Now()
		cs.Status.LastScheduleTime = &now
	}
	if err := c.UpdateCloudshellStatus(ctx, cs, cloudshellv1alpha1.PhaseReady); err != nil {
		return nil, err
	}
	return t, nil
}

// removeBridge is the backend-path branch of removeCloudshell. It deletes the
// bridge Pod and route but never calls Teardown on the sandbox — cloudtty does
// not own the sandbox and must not delete it. Backend-specific helper cleanup,
// if any, belongs in the adapter's Teardown implementation.
func (c *Controller) removeBridge(ctx context.Context, cs *cloudshellv1alpha1.CloudShell) error {
	pod := &corev1.Pod{}
	key := types.NamespacedName{Namespace: cs.Namespace, Name: bridgePodName(cs)}
	if err := c.Get(ctx, key, pod); err == nil {
		if err := c.Delete(ctx, pod); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete bridge pod: %w", err)
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}

	// Delete the Pod-named ClusterIP Service explicitly: with cleanup=false the
	// CR stays behind after TTL expiry, so ownerReference GC alone cannot
	// remove it. NotFound is fine for NodePort (which uses cloudshell-<name>).
	svc := &corev1.Service{}
	svcKey := types.NamespacedName{Namespace: cs.Namespace, Name: bridgeServiceName(cs)}
	if err := c.Get(ctx, svcKey, svc); err == nil {
		if err := c.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete bridge service: %w", err)
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}

	// Remove route resources following the same mode switch as the legacy
	// path: GatewayAPI uses its own HTTPRoute cleanup, everything else uses
	// removeCloudshellRoute.
	if cs.Spec.ExposeMode == cloudshellv1alpha1.ExposureGatewayAPI {
		if err := c.deleteGatewayAPIRoute(ctx, cs); err != nil {
			return err
		}
	} else if err := c.removeCloudshellRoute(ctx, cs); err != nil {
		return err
	}

	if err := c.removeFinalizer(cs); err != nil {
		return err
	}
	if cs.Spec.ExposeMode == cloudshellv1alpha1.ExposureGatewayAPI {
		clearGatewayRouteStatus(cs)
	}
	return nil
}

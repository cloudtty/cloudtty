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

package e2e

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/net/websocket"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
	"github.com/cloudtty/cloudtty/pkg/bridge"
	"github.com/cloudtty/cloudtty/pkg/constants"
)

const backendReadyCondition = "cloudtty.io/BackendReady"

var _ = Describe("CloudShell Backend Path", Ordered, func() {
	var testNS string

	BeforeAll(func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-test-backend-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		testNS = ns.Name

		DeferCleanup(func() {
			deleteNamespaceIgnoreNotFound(ctx, testNS)
			Eventually(func() bool {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: testNS}, &corev1.Namespace{})
				return apierrors.IsNotFound(err)
			}, 2*time.Minute, 2*time.Second).Should(BeTrue())
		})
	})

	It("should wire a bridge Pod and serve the browser WebSocket protocol", func() {
		csName := "test-backend-echo"
		key := types.NamespacedName{Name: csName, Namespace: testNS}
		podName := "cloudshell-bridge-" + csName
		svcName := "cloudshell-" + csName

		By("Creating a CloudShell CR using the in-process echo backend")
		cs := &cloudshellv1alpha1.CloudShell{
			ObjectMeta: metav1.ObjectMeta{Name: csName, Namespace: testNS},
			Spec: cloudshellv1alpha1.CloudShellSpec{
				Backend: &cloudshellv1alpha1.BackendRef{
					Type:   "echo",
					Config: map[string]string{"probe": "e2e"},
				},
				ExposeMode: cloudshellv1alpha1.ExposureServiceNodePort,
			},
		}
		Expect(k8sClient.Create(ctx, cs)).To(Succeed())
		DeferCleanup(func() {
			obj := &cloudshellv1alpha1.CloudShell{}
			if err := k8sClient.Get(ctx, key, obj); err == nil {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			}
		})

		By("Waiting for Ready phase and BackendReady condition")
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, cs)).To(Succeed())
			g.Expect(cs.Status.Phase).To(Equal(cloudshellv1alpha1.PhaseReady))
			cond := meta.FindStatusCondition(cs.Status.Conditions, backendReadyCondition)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		By("Verifying the bridge Pod is ready with per-CR env and no legacy worker")
		Eventually(func(g Gomega) {
			pod := &corev1.Pod{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: podName, Namespace: testNS}, pod)).To(Succeed())
			g.Expect(pod.Status.Phase).To(Equal(corev1.PodRunning))
			ready := false
			for _, c := range pod.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					ready = true
				}
			}
			g.Expect(ready).To(BeTrue())

			env := map[string]string{}
			for _, e := range pod.Spec.Containers[0].Env {
				env[e.Name] = e.Value
			}
			g.Expect(env["CLOUDSHELL_BACKEND_TYPE"]).To(Equal("echo"))
			g.Expect(env["CLOUDSHELL_BACKEND_CONFIG"]).To(ContainSubstring(`"probe":"e2e"`))
			for _, forbidden := range []string{"endpoint", "sandboxID", "session"} {
				g.Expect(env).NotTo(HaveKey(forbidden))
			}
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		workerPods := &corev1.PodList{}
		Expect(k8sClient.List(ctx, workerPods,
			client.InNamespace(testNS),
			client.MatchingLabels{constants.WorkerOwnerLabelKey: csName},
		)).To(Succeed())
		Expect(workerPods.Items).To(BeEmpty())

		By("Verifying the Service routes to the bridge Pod")
		svc := &corev1.Service{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNS}, svc)).To(Succeed())
			g.Expect(svc.Spec.Selector).To(HaveKeyWithValue(constants.WorkerNameLabelKey, podName))
		}, 30*time.Second, 2*time.Second).Should(Succeed())

		By("Checking the embedded frontend and health endpoint")
		cmd, localPort, err := portForwardService(testNS, svcName, constants.DefaultServicePort)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
		Eventually(func() int {
			code, _, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/", localPort))
			if err != nil {
				return 0
			}
			return code
		}, 30*time.Second, 2*time.Second).Should(Equal(200))
		code, _, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/healthz", localPort))
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(200))

		By("Driving the browser WebSocket protocol: banner, input, resize, takeover")
		ws := dialBridgeWS(localPort)
		defer ws.Close()

		sendBridgeText(ws, `{"AuthToken":""}`)
		sendBridgeBinary(ws, append([]byte{bridge.CmdResize}, []byte(`{"columns":120,"rows":40}`)...))

		Eventually(func() string { return recvBridgeOutput(ws, 2*time.Second) },
			15*time.Second, 500*time.Millisecond).Should(ContainSubstring("echo backend session"))

		sendBridgeBinary(ws, append([]byte{bridge.CmdInput}, []byte("ping")...))
		Expect(recvBridgeOutput(ws, 5*time.Second)).To(Equal("ping"))

		sendBridgeBinary(ws, append([]byte{bridge.CmdResize}, []byte(`{"columns":80,"rows":24}`)...))
		sendBridgeBinary(ws, append([]byte{bridge.CmdInput}, []byte("after-resize")...))
		Expect(recvBridgeOutput(ws, 5*time.Second)).To(Equal("after-resize"))

		ws2 := dialBridgeWS(localPort)
		defer ws2.Close()
		sendBridgeText(ws2, `{"AuthToken":""}`)
		sendBridgeBinary(ws2, append([]byte{bridge.CmdResize}, []byte(`{"columns":80,"rows":24}`)...))
		Eventually(func() string { return recvBridgeOutput(ws2, 2*time.Second) },
			15*time.Second, 500*time.Millisecond).Should(ContainSubstring("echo backend session"))
		Expect(recvBridgeOutput(ws, 3*time.Second)).To(BeEmpty(), "first window should be disconnected on takeover")

		By("Deleting the CloudShell CR and verifying bridge resources are removed")
		Expect(k8sClient.Delete(ctx, cs)).To(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: podName, Namespace: testNS}, &corev1.Pod{})
			return apierrors.IsNotFound(err)
		}, 2*time.Minute, 2*time.Second).Should(BeTrue())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: svcName, Namespace: testNS}, &corev1.Service{})
			return apierrors.IsNotFound(err)
		}, 2*time.Minute, 2*time.Second).Should(BeTrue())
	})

	It("should wire ClusterIP and Ingress routes to the bridge Pod", func() {
		By("Creating a ClusterIP-mode CloudShell CR")
		csName := "test-backend-clusterip"
		key := types.NamespacedName{Name: csName, Namespace: testNS}
		podName := "cloudshell-bridge-" + csName
		cs := &cloudshellv1alpha1.CloudShell{
			ObjectMeta: metav1.ObjectMeta{Name: csName, Namespace: testNS},
			Spec: cloudshellv1alpha1.CloudShellSpec{
				Backend:    &cloudshellv1alpha1.BackendRef{Type: "echo"},
				ExposeMode: cloudshellv1alpha1.ExposureServiceClusterIP,
			},
		}
		Expect(k8sClient.Create(ctx, cs)).To(Succeed())
		DeferCleanup(func() {
			obj := &cloudshellv1alpha1.CloudShell{}
			if err := k8sClient.Get(ctx, key, obj); err == nil {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			}
		})

		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, cs)).To(Succeed())
			g.Expect(cs.Status.Phase).To(Equal(cloudshellv1alpha1.PhaseReady))
			g.Expect(cs.Status.AccessURL).To(Equal(fmt.Sprintf("%s:%d", podName, constants.DefaultServicePort)))
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		By("Verifying the Pod-named ClusterIP Service targets the bridge Pod")
		svc := &corev1.Service{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: podName, Namespace: testNS}, svc)).To(Succeed())
			g.Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
			g.Expect(svc.Spec.Selector).To(HaveKeyWithValue(constants.WorkerNameLabelKey, podName))
		}, 30*time.Second, 2*time.Second).Should(Succeed())

		cmd, localPort, err := portForwardService(testNS, podName, constants.DefaultServicePort)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
		Eventually(func() int {
			code, _, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/healthz", localPort))
			if err != nil {
				return 0
			}
			return code
		}, 30*time.Second, 2*time.Second).Should(Equal(200))

		By("Deleting the ClusterIP CR and verifying its Service is removed")
		Expect(k8sClient.Delete(ctx, cs)).To(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: podName, Namespace: testNS}, &corev1.Service{})
			return apierrors.IsNotFound(err)
		}, 2*time.Minute, 2*time.Second).Should(BeTrue())

		By("Creating an Ingress-mode CloudShell CR")
		ingName := "test-backend-ingress"
		ingKey := types.NamespacedName{Name: ingName, Namespace: testNS}
		ingPodName := "cloudshell-bridge-" + ingName
		ingCS := &cloudshellv1alpha1.CloudShell{
			ObjectMeta: metav1.ObjectMeta{Name: ingName, Namespace: testNS},
			Spec: cloudshellv1alpha1.CloudShellSpec{
				Backend:    &cloudshellv1alpha1.BackendRef{Type: "echo"},
				ExposeMode: cloudshellv1alpha1.ExposureIngress,
				// The legacy Ingress template renders ingressClassName verbatim;
				// an empty string is rejected by the Kubernetes API server.
				IngressConfig: &cloudshellv1alpha1.IngressConfig{IngressClassName: "nginx"},
			},
		}
		Expect(k8sClient.Create(ctx, ingCS)).To(Succeed())
		DeferCleanup(func() {
			obj := &cloudshellv1alpha1.CloudShell{}
			if err := k8sClient.Get(ctx, ingKey, obj); err == nil {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			}
		})

		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, ingKey, ingCS)).To(Succeed())
			g.Expect(ingCS.Status.Phase).To(Equal(cloudshellv1alpha1.PhaseReady))
			g.Expect(ingCS.Status.AccessURL).To(ContainSubstring(ingName))
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		By("Verifying the Pod-named Service and Ingress backend reference")
		Eventually(func(g Gomega) {
			backendSvc := &corev1.Service{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ingPodName, Namespace: testNS}, backendSvc)).To(Succeed())
			g.Expect(backendSvc.Spec.Selector).To(HaveKeyWithValue(constants.WorkerNameLabelKey, ingPodName))

			ing := &networkingv1.Ingress{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: constants.DefaultIngressName, Namespace: testNS}, ing)).To(Succeed())
			found := false
			for _, rule := range ing.Spec.Rules {
				if rule.HTTP == nil {
					continue
				}
				for _, path := range rule.HTTP.Paths {
					if path.Backend.Service != nil && path.Backend.Service.Name == ingPodName {
						found = true
					}
				}
			}
			g.Expect(found).To(BeTrue(), "Ingress backend should point to the bridge Pod's Service")
		}, 30*time.Second, 2*time.Second).Should(Succeed())

		By("Deleting the Ingress CR and verifying its Service is removed")
		Expect(k8sClient.Delete(ctx, ingCS)).To(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: ingPodName, Namespace: testNS}, &corev1.Service{})
			return apierrors.IsNotFound(err)
		}, 2*time.Minute, 2*time.Second).Should(BeTrue())
	})

	It("should fail cleanly for an unsupported backend type", func() {
		csName := "test-backend-unsupported"
		key := types.NamespacedName{Name: csName, Namespace: testNS}

		By("Creating a CloudShell CR with an unknown backend type")
		cs := &cloudshellv1alpha1.CloudShell{
			ObjectMeta: metav1.ObjectMeta{Name: csName, Namespace: testNS},
			Spec: cloudshellv1alpha1.CloudShellSpec{
				Backend: &cloudshellv1alpha1.BackendRef{Type: "unknown-provider"},
			},
		}
		Expect(k8sClient.Create(ctx, cs)).To(Succeed())
		DeferCleanup(func() {
			obj := &cloudshellv1alpha1.CloudShell{}
			if err := k8sClient.Get(ctx, key, obj); err == nil {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			}
		})

		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, cs)).To(Succeed())
			g.Expect(cs.Status.Phase).To(Equal(cloudshellv1alpha1.PhaseFailed))
			cond := meta.FindStatusCondition(cs.Status.Conditions, backendReadyCondition)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal("UnsupportedBackendType"))
		}, 2*time.Minute, 2*time.Second).Should(Succeed())

		pod := &corev1.Pod{}
		err := k8sClient.Get(ctx, types.NamespacedName{Name: "cloudshell-bridge-" + csName, Namespace: testNS}, pod)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
})

func dialBridgeWS(port int) *websocket.Conn {
	u := fmt.Sprintf("ws://127.0.0.1:%d/ws", port)
	cfg, err := websocket.NewConfig(u, fmt.Sprintf("http://127.0.0.1:%d", port))
	Expect(err).NotTo(HaveOccurred())
	cfg.Protocol = []string{bridge.WSProtocol}
	ws, err := websocket.DialConfig(cfg)
	Expect(err).NotTo(HaveOccurred())
	return ws
}

func sendBridgeText(ws *websocket.Conn, payload string) {
	Expect(websocket.Message.Send(ws, payload)).To(Succeed())
}

func sendBridgeBinary(ws *websocket.Conn, payload []byte) {
	Expect(websocket.Message.Send(ws, payload)).To(Succeed())
}

// recvBridgeOutput collects OUTPUT frames until one arrives or the deadline
// expires. Preferences and title frames are ignored.
func recvBridgeOutput(ws *websocket.Conn, timeout time.Duration) string {
	_ = ws.SetReadDeadline(time.Now().Add(timeout))
	var out []byte
	for {
		var payload []byte
		if err := websocket.Message.Receive(ws, &payload); err != nil {
			break
		}
		if len(payload) > 0 && payload[0] == bridge.CmdOutput {
			out = append(out, payload[1:]...)
			if len(out) > 0 {
				break
			}
		}
	}
	return string(out)
}

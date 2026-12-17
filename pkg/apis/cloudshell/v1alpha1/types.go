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

package v1alpha1

import (
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ExposeMode describes how to access the ttyd service.
// +enum
type ExposureMode string

const (
	ExposureServiceClusterIP ExposureMode = "ClusterIP"
	ExposureServiceNodePort  ExposureMode = "NodePort"
	ExposureIngress          ExposureMode = "Ingress"
	ExposureVirtualService   ExposureMode = "VirtualService"
	ExposureGatewayAPI       ExposureMode = "GatewayAPI"

	PhaseReady     = "Ready"
	PhaseCompleted = "Complete"
	PhaseFailed    = "Failed"

	// GatewayRouteReadyCondition reports whether the Gateway API route has been
	// accepted by the configured Gateway and its backend references are valid.
	GatewayRouteReadyCondition = "cloudtty.io/GatewayRouteReady"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required. Any new fields you add must have json tags for the fields to be serialized.

// CloudShellSpec defines the desired state of CloudShell
type CloudShellSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// SecretRef represents the secret contains mandatory credentials to access the target cluster.
	// The secret should hold credentials as follows:
	// - secret.data.token
	// - secret.data.caBundle
	// The field is alpha phase, paleas open the featuregate AllowSecretStoreKubeconfig to use it.
	// +optional
	SecretRef *LocalSecretReference `json:"secretRef,omitempty"`

	// Image defines the image to cloudshell, we can customize an image.
	// Note: the image must be built on top of the officially available base image.
	// Please see: https://github.com/cloudtty/cloudtty#how-to-build-custom-cloudshell-image
	// +optional
	Image string `json:"image,omitempty"`

	// accept only one client and exit on disconnection
	// +optional
	Once bool `json:"once,omitempty"`

	// +optional
	CommandAction string `json:"commandAction,omitempty"`

	// +optional
	TTLSecondsAfterStarted *int64 `json:"ttlSecondsAfterStarted,omitempty"`

	// Cleanup specified whether to delete cloudshell resources when corresponding job status is completed.
	// +optional
	Cleanup bool `json:"cleanup,omitempty"`

	// +kubebuilder:validation:Enum=ClusterIP;NodePort;Ingress;VirtualService;GatewayAPI
	// + optional
	ExposeMode ExposureMode `json:"exposureMode,omitempty"`

	// Specifies a port number range 30000-32767 when using nodeport mode,
	// if not specified, kubernetes default random rule is used.
	// NodePort int32 `json:"NodePort,omitempty"`
	// IngressConfig specifies necessary parameters to create ingress.
	// +optional
	IngressConfig *IngressConfig `json:"ingressConfig,omitempty"`

	// VirtualServiceConfig specifies some of the parameters necessary to create the virtaulService.
	// +optional
	VirtualServiceConfig *VirtualServiceConfig `json:"virtualServiceConfig,omitempty"`

	// GatewayConfig specifies the Gateway and listener the HTTPRoute attaches to.
	// It is only used when exposeMode is GatewayAPI, and unset fields fall back
	// to the --gateway-api-* flags of the operator.
	// +optional
	GatewayConfig *GatewayConfig `json:"gatewayConfig,omitempty"`

	// PathPrefix specified a path prefix to access url, if not, the default path is used.
	// +optional
	PathPrefix string `json:"pathPrefix,omitempty"`

	// PathSuffix specified a path suffix to access url, if not, the default path is used.
	// +optional
	PathSuffix string `json:"pathSuffix,omitempty"`

	// UrlArg allow client to send command line arguments in URL (eg: http://localhost:7681?arg=foo&arg=bar)
	// +optional
	UrlArg bool `json:"urlArg,omitempty"`

	// List of environment variables to set in the container.
	// If it begins with "TTYD", that means it's a parameter configured for ttyd, eg: TTYD_SERVER_BUFFER_SIZE.
	// Cannot be updated.
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge
	Env []corev1.EnvVar `json:"env,omitempty"`

	// TtydClientOptions can define some kv Pair.
	// By passing the kv pair to the ttyd server, parameters can be passed to the browser to achieve different effects.
	// Ttyd project called client options, Reference: https://github.com/tsl0922/ttyd/wiki/Client-Options.
	// +optional
	TtydClientOptions map[string]string `json:"ttydClientOptions,omitempty"`

	// Backend selects a non-default sandbox backend. When unset, the existing
	// Kubernetes Pod + ttyd + kubectl exec path is used and all fields below
	// are ignored. Backend type validity is checked by the controller against
	// the backend registry, not by the CRD schema.
	// +optional
	Backend *BackendRef `json:"backend,omitempty"`

	// Session holds platform-neutral terminal session options. Only used when
	// Backend is set.
	// +optional
	Session *SessionSpec `json:"session,omitempty"`
}

// BackendRef identifies a sandbox backend instance. Config keys are
// backend-specific; unknown keys are ignored and each adapter validates its
// own required keys. Credentials must be Secret references, never inlined.
type BackendRef struct {
	// Type is a free-form backend registry key (e.g. "substrate").
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]*$`
	Type string `json:"type"`

	// Config carries backend-specific location data (e.g. substrate:
	// {atespace, actor, port}). Credentials are referenced by name only.
	// +optional
	Config map[string]string `json:"config,omitempty"`
}

// SessionSpec holds platform-neutral terminal session options for the backend
// path. Fields map to each backend's native open-session parameters.
type SessionSpec struct {
	// Shell to start (e.g. /bin/sh, /bin/bash).
	// +optional
	Shell string `json:"shell,omitempty"`

	// Cwd is the working directory.
	// +optional
	Cwd string `json:"cwd,omitempty"`

	// Env is the environment for the session.
	// +optional
	Env map[string]string `json:"env,omitempty"`

	// Rows and Cols are the initial terminal size.
	// +optional
	Rows uint16 `json:"rows,omitempty"`
	// +optional
	Cols uint16 `json:"cols,omitempty"`
}

type ResourceSetting struct {
	Limits   corev1.ResourceList `json:"limits,omitempty"`
	Requests corev1.ResourceList `json:"requests,omitempty"`
}

func (r *ResourceSetting) String() string {
	resources, err := json.Marshal(*r)
	if err != nil {
		fmt.Println(err.Error())
	}
	return string(resources)
}

func (r *ResourceSetting) Set(value string) error {
	err := json.Unmarshal([]byte(value), &r)
	if err != nil {
		fmt.Println(err.Error())
		return err
	}
	return nil
}

func (r *ResourceSetting) Type() string {
	return "ResourceSetting"
}

// VirtualServiceConfig specifies some of the parameters necessary to create the virtaulService.
type VirtualServiceConfig struct {
	// VirtualServiceName specifies a name to virtualService, if it's
	// empty, default "cloudshell-VirtualService"
	VirtualServiceName string `json:"virtualServiceName,omitempty"`

	// Namespace specifies a namespace that the virtualService will be
	// created in it. if it's empty, default the cloudshell namespace.
	Namespace string `json:"namespace,omitempty"`

	// The value "." is reserved and defines an export to the same namespace that
	// the virtual service is declared in. Similarly the value "*" is reserved and
	// defines an export to all namespaces.
	ExportTo string `json:"export_to,omitempty"`

	// Gateway must be specified and the gateway already exists in the cluster.
	Gateway string `json:"gateway,omitempty"`
}

// GatewayConfig specifies the Gateway a CloudShell attaches its HTTPRoute to.
// Every field is optional and falls back to the operator flag of the same name,
// so an administrator can still configure a cluster-wide default.
type GatewayConfig struct {
	// Name specifies the Gateway to attach to, if it's empty, the
	// --gateway-api-gateway-name flag is used.
	Name string `json:"name,omitempty"`

	// Namespace specifies the namespace of the Gateway, if it's empty, the
	// --gateway-api-gateway-namespace flag is used.
	Namespace string `json:"namespace,omitempty"`

	// SectionName specifies a listener on the Gateway, if it's empty, the
	// --gateway-api-section-name flag is used.
	SectionName string `json:"sectionName,omitempty"`
}

// IngressConfig specifies some of the parameters necessary to create the ingress.
type IngressConfig struct {
	// IngressName specifies a name to ingress, if it's empty, default "cloudshell-ingress".
	IngressName string `json:"ingressName,omitempty"`

	// Namespace specifies a namespace that the virtualService will be
	// created in it. if it's empty, default the cloudshell namespace.
	Namespace string `json:"namespace,omitempty"`

	// IngressClassName specifies a ingress controller to ingress,
	// it must be fill when the cluster have multiple ingress controller service.
	IngressClassName string `json:"ingressClassName,omitempty"`

	// Annotations specifies a set of key-value pairs that you can attach annotations to a Ingress.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// Host specifies a host to access the ingress.
	// +optional
	Host string `json:"host,omitempty"`
}

// LocalSecretReference is a reference to a secret within the enclosing
// namespace.
type LocalSecretReference struct {
	// Name is the name of resource being referenced.
	Name string `json:"name,omitempty"`
}

// SessionCapabilities is a status cache of a sandbox instance's reported
// capabilities. It mirrors backends.CapabilitySet on purpose: the API package
// must not import the implementation package. The authoritative values come
// from the backend's Capabilities() at WS handshake time; these are for
// kubectl/display only and may be stale.
type SessionCapabilities struct {
	PTY      bool `json:"pty,omitempty"`
	Resize   bool `json:"resize,omitempty"`
	Attach   bool `json:"attach,omitempty"`
	Replay   bool `json:"replay,omitempty"`
	Teardown bool `json:"teardown,omitempty"`
	// Signals holds the numeric signal values (SIGINT=2, etc.).
	// +optional
	Signals []int32 `json:"signals,omitempty"`
}

// SessionStatus is the observed live session state for the backend path.
// Unset on the legacy path.
type SessionStatus struct {
	// ID is the backend session identifier, used for attach/reconnect.
	ID string `json:"id"`

	// State is running | suspended | exited.
	State string `json:"state"`

	// Capabilities is a cache for display only, not the source of truth.
	// +optional
	Capabilities *SessionCapabilities `json:"capabilities,omitempty"`
}

// CloudShellStatus defines the observed state of CloudShell
type CloudShellStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	// +optional
	Phase string `json:"phase"`

	// +optional
	AccessURL string `json:"accessUrl"`

	// Information when was the last time the pod was successfully scheduled.
	// +optional
	LastScheduleTime *metav1.Time `json:"lastScheduleTime,omitempty"`

	// Conditions reports the observed state of externally managed resources.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Session is the live session state for the backend path. Unset on the
	// legacy Kubernetes Pod path.
	// +optional
	Session *SessionStatus `json:"session,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name=User,type="string",JSONPath=".spec.runAsUser",description="User"
// +kubebuilder:printcolumn:name=Command,type="string",JSONPath=".spec.commandAction",description="Command"
// +kubebuilder:printcolumn:name=Type,type="string",JSONPath=".spec.exposureMode",description="Expose mode"
// +kubebuilder:printcolumn:name=URL,type="string",JSONPath=".status.accessUrl",description="Access Url"
// +kubebuilder:printcolumn:name=Phase,type="string",JSONPath=".status.phase",description="Phase"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// CloudShell is the Schema for the cloudshells API
type CloudShell struct {
	metav1.TypeMeta `json:",inline"`

	// Standard object's metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec defines the desired behavior of the cloudshell.
	// +optional
	Spec CloudShellSpec `json:"spec,omitempty"`

	// Most recently observed status of the cloudshell.
	// +optional
	Status CloudShellStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// CloudShellList contains a list of CloudShell
type CloudShellList struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []CloudShell `json:"items"`
}

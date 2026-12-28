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
	"fmt"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
)

// legacyStartupTTYDCommand mirrors the exact inline logic that used to live in
// StartupWorker before BuildTTYDArgs was extracted. It is kept here only as a
// byte-for-byte oracle: if this test passes, the refactor changed nothing.
func legacyStartupTTYDCommand(cs *cloudshellv1alpha1.CloudShell, kubeConfigByte []byte, serverBufferSize, pingInterval string) ([]string, error) {
	var podName, namespace, container, ps1, credential, clientOptionsStr string
	for _, env := range cs.Spec.Env {
		switch env.Name {
		case "POD_NAME":
			podName = env.Value
		case "POD_NAMESPACE":
			namespace = env.Value
		case "CONTAINER":
			container = env.Value
		case "TTYD_SERVER_BUFFER_SIZE":
			serverBufferSize = env.Value
		case "TTYD_PING_INTERVAL":
			pingInterval = env.Value
		case "TTYD_CREDENTIAL":
			credential = env.Value
		case "PS1":
			ps1 = env.Value
		}
	}
	if clientOptions := cs.Spec.TtydClientOptions; clientOptions != nil {
		var parts []string
		for k, v := range clientOptions {
			parts = append(parts, fmt.Sprintf("%s=%s", k, v))
		}
		clientOptionsStr = joinMock(parts, "|")
	}
	return []string{
		startupScriptPath,
		string(kubeConfigByte),
		fmt.Sprint(cs.Spec.Once),
		fmt.Sprint(cs.Spec.UrlArg),
		cs.Spec.CommandAction,
		podName, namespace, container, ps1,
		serverBufferSize, pingInterval, clientOptionsStr, credential,
	}, nil
}

// joinMock is a local strings.Join replacement so this oracle does not share
// any helper with the code under test.
func joinMock(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += sep + p
	}
	return out
}

func TestBuildTTYDArgsByteIdentical(t *testing.T) {
	cases := []struct {
		name     string
		cs       *cloudshellv1alpha1.CloudShell
		kubeCfg  string
		defaults TTYDDefaults
	}{
		{
			name: "minimal empty spec",
			cs: &cloudshellv1alpha1.CloudShell{
				Spec: cloudshellv1alpha1.CloudShellSpec{},
			},
			kubeCfg:  "apiVersion: v1\nkind: Config\n",
			defaults: TTYDDefaults{ServerBufferSize: "10MB", PingInterval: "30s"},
		},
		{
			name: "full env overrides and flags",
			cs: &cloudshellv1alpha1.CloudShell{
				Spec: cloudshellv1alpha1.CloudShellSpec{
					Once:          true,
					UrlArg:        true,
					CommandAction: "bash -c 'echo hi'",
					Env: []corev1.EnvVar{
						{Name: "POD_NAME", Value: "worker-abc"},
						{Name: "POD_NAMESPACE", Value: "default"},
						{Name: "CONTAINER", Value: "web-tty"},
						{Name: "TTYD_SERVER_BUFFER_SIZE", Value: "1MB"},
						{Name: "TTYD_PING_INTERVAL", Value: "10s"},
						{Name: "TTYD_CREDENTIAL", Value: "user:pass"},
						{Name: "PS1", Value: "\\u@\\h"},
					},
					TtydClientOptions: map[string]string{"foo": "bar"},
				},
			},
			kubeCfg:  "kubeconfig-bytes",
			defaults: TTYDDefaults{ServerBufferSize: "10MB", PingInterval: "30s"},
		},
		{
			name: "client options none and unknown env ignored",
			cs: &cloudshellv1alpha1.CloudShell{
				Spec: cloudshellv1alpha1.CloudShellSpec{
					Env: []corev1.EnvVar{
						{Name: "UNRELATED", Value: "ignored"},
						{Name: "POD_NAME", Value: "w"},
					},
				},
			},
			kubeCfg:  "k",
			defaults: TTYDDefaults{ServerBufferSize: "", PingInterval: ""},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BuildTTYDArgs(tc.cs, tc.kubeCfg, tc.defaults)
			if err != nil {
				t.Fatalf("BuildTTYDArgs returned error: %v", err)
			}
			gotFull := append([]string{startupScriptPath}, got...)

			want, err := legacyStartupTTYDCommand(tc.cs, []byte(tc.kubeCfg), tc.defaults.ServerBufferSize, tc.defaults.PingInterval)
			if err != nil {
				t.Fatalf("oracle error: %v", err)
			}
			if !reflect.DeepEqual(gotFull, want) {
				t.Fatalf("not byte-identical:\n got: %#v\nwant: %#v", gotFull, want)
			}
		})
	}
}

func TestBuildTTYDArgsRejectsDelimiter(t *testing.T) {
	cs := &cloudshellv1alpha1.CloudShell{
		Spec: cloudshellv1alpha1.CloudShellSpec{
			TtydClientOptions: map[string]string{"bad|key": "v"},
		},
	}
	if _, err := BuildTTYDArgs(cs, "k", TTYDDefaults{}); err == nil {
		t.Fatal("expected delimiter error for clientOptions key")
	}
	cs.Spec.TtydClientOptions = map[string]string{"k": "bad|value"}
	if _, err := BuildTTYDArgs(cs, "k", TTYDDefaults{}); err == nil {
		t.Fatal("expected delimiter error for clientOptions value")
	}
}

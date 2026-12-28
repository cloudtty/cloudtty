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
	"strings"

	"github.com/pkg/errors"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
)

// TTYDDefaults holds controller-level defaults for the ttyd positional args.
// They are overridden by same-named entries in CloudShell.Spec.Env, preserving
// the exact precedence of the original inline StartupWorker logic.
type TTYDDefaults struct {
	ServerBufferSize string
	PingInterval     string
}

// BuildTTYDArgs builds the 12 positional arguments passed to startup.sh
// ($1..$12). The script path itself ($0) is NOT included: callers invoke it as
// append([]string{startupScriptPath}, BuildTTYDArgs(...)...).
//
// This is a pure extraction of the arg assembly that used to live inline in
// StartupWorker (cloudshell_controller.go). It must stay byte-for-byte
// identical to that logic: the legacy kubectl-exec path uses it, and keeping a
// single source of truth avoids divergence with future bridge adapters.
func BuildTTYDArgs(cs *cloudshellv1alpha1.CloudShell, kubeConfig string, defaults TTYDDefaults) ([]string, error) {
	var podName, namespace, container, ps1, credential string
	serverBufferSize := defaults.ServerBufferSize
	pingInterval := defaults.PingInterval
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

	// clientOptions is a map; convert to "k1=v1|k2=v2|...". A delimiter in
	// either key or value is rejected (same behaviour as before).
	var clientOptionsStr string
	if clientOptions := cs.Spec.TtydClientOptions; clientOptions != nil {
		var clientOptionsSlice []string
		for k, v := range clientOptions {
			if strings.Contains(k, ClientOptionsDelimiter) || strings.Contains(v, ClientOptionsDelimiter) {
				return nil, errors.New("clientOptions key or value contains delimiter(|)")
			}
			clientOptionsSlice = append(clientOptionsSlice, fmt.Sprintf("%s=%s", k, v))
		}
		clientOptionsStr = strings.Join(clientOptionsSlice, ClientOptionsDelimiter)
	}

	return []string{
		kubeConfig,                 // $1 kubeconfig
		fmt.Sprint(cs.Spec.Once),   // $2 once
		fmt.Sprint(cs.Spec.UrlArg), // $3 urlArg
		cs.Spec.CommandAction,      // $4 command
		podName,                    // $5 podName
		namespace,                  // $6 namespace
		container,                  // $7 container
		ps1,                        // $8 ps1
		serverBufferSize,           // $9 serverBufferSize
		pingInterval,               // $10 pingInterval
		clientOptionsStr,           // $11 clientOptions
		credential,                 // $12 credential
	}, nil
}

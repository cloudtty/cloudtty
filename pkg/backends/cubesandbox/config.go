/*
Copyright 2022.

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

// Package cubesandbox implements the SandboxBackend contract for CubeSandbox
// envd's process.Process Connect-RPC service. It speaks Connect-RPC directly
// to a configurable HTTP endpoint and never creates or deletes sandboxes.
// How that endpoint is reached (direct host_port or via cube-proxy) and how
// identity is carried are deployment concerns injected as config, not coded
// into the adapter.
package cubesandbox

import (
	"net/http"
	"strings"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

const (
	// DefaultShell is started when OpenOptions does not name one.
	DefaultShell = "/bin/sh"
	// DefaultRows / DefaultCols match the geometry the PoC used.
	DefaultRows uint16 = 40
	DefaultCols uint16 = 120

	// SandboxRef config keys. The controller fills these from the CR; direct
	// testing can set them by hand. Values override Config defaults.
	RefKeyEndpoint = "endpoint" // envd/proxy base URL, e.g. http://172.16.176.14:20088
	RefKeyToken    = "token"    // optional bearer token
)

// Config carries the deployment-specific bits of the CubeSandbox adapter.
type Config struct {
	// Endpoint is the default base URL for envd / cube-proxy. A SandboxRef
	// may override it per sandbox with RefKeyEndpoint.
	Endpoint string
	// Token is an optional bearer token. A SandboxRef may override it with
	// RefKeyToken. The transport always sends it as Authorization: Bearer;
	// if cube-proxy expects a different header, wrap the endpoint behind a
	// sidecar rather than teaching the adapter proxy-specific auth.
	Token string
	// Shell / Args are the defaults when OpenOptions leaves them empty.
	Shell string
	Args  []string
	// Rows / Cols are the default PTY geometry.
	Rows uint16
	Cols uint16
	// Client is injectable for tests; nil means http.DefaultClient.
	Client *http.Client
}

func (c Config) withDefaults() Config {
	if c.Shell == "" {
		c.Shell = DefaultShell
	}
	if c.Rows == 0 {
		c.Rows = DefaultRows
	}
	if c.Cols == 0 {
		c.Cols = DefaultCols
	}
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	return c
}

// endpointFor resolves the base URL for a sandbox: ref override wins.
// A bare host:port is upgraded to http:// for convenience.
func (c Config) endpointFor(ref backends.SandboxRef) string {
	return normalizeEndpoint(firstNonEmpty(ref.Config[RefKeyEndpoint], c.Endpoint))
}

func (c Config) tokenFor(ref backends.SandboxRef) string {
	return firstNonEmpty(ref.Config[RefKeyToken], c.Token)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func normalizeEndpoint(v string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" || strings.Contains(v, "://") {
		return v
	}
	return "http://" + v
}

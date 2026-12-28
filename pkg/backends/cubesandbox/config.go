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

// Package cubesandbox implements the SandboxBackend contract for CubeSandbox
// envd's process.Process Connect-RPC service. It speaks Connect-RPC directly
// to a configurable HTTP endpoint and never creates or deletes sandboxes.
// How that endpoint is reached (direct host_port or via cube-proxy) and how
// identity is carried are deployment concerns injected as config, not coded
// into the adapter.
//
// Protocol references:
//   - Connect protocol (envelope framing, JSON mapping, error trailers):
//     https://connectrpc.com/docs/protocol/
//   - E2B-compatible PTY semantics (create / sendInput / resize / connect / kill):
//     https://docs.e2b.dev/sandbox/pty
//   - CubeSandbox templates (envd preinstalled, health port 49983):
//     https://cubesandbox.com/guide/templates
//
// envd's process.Process protobuf definitions are not published as a versioned
// Go module, so this package implements the minimal Connect JSON transport
// with the standard library instead of generated protobuf stubs: only six
// methods are used, and per-request Host routing plus cube-proxy traffic
// token headers are deployment-specific. Cube-proxy conventions (Host format,
// traffic token header names, signal restrictions) are verified by the tests
// in this package (host_test.go, token_test.go, fake_envd_test.go).
package cubesandbox

import (
	"net/http"
	"strings"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

const (
	// DefaultShell is the adapter fallback when neither backend.config.shell
	// nor the deployment-level CUBESANDBOX_SHELL is set.
	DefaultShell = "/bin/sh"
	// DefaultRows / DefaultCols match the geometry the PoC used.
	DefaultRows uint16 = 40
	DefaultCols uint16 = 120

	// SandboxRef config keys. The controller fills these from the CR; direct
	// testing can set them by hand. Values override Config defaults.
	RefKeyEndpoint  = "endpoint"  // envd/proxy base URL, e.g. http://cube-proxy.cube-system.svc:80
	RefKeyToken     = "token"     // optional cube-proxy traffic token
	RefKeySandboxID = "sandboxID" // CubeSandbox sandbox id; enables cube-proxy Host routing
	RefKeyEnvDPort  = "envdPort"  // guest port in the proxy Host (default 49983)
	RefKeyShell     = "shell"     // shell/command to start in the PTY (e.g. /bin/bash)

	// DefaultEnvDPort is the guest-side envd port used in cube-proxy's
	// "<port>-<sandboxID>.cube-proxy" Host header.
	DefaultEnvDPort = "49983"
	// proxyDomain is the fixed suffix cube-proxy recognizes on this cluster.
	proxyDomain = "cube-proxy"
)

// Config carries the deployment-specific bits of the CubeSandbox adapter.
type Config struct {
	// Endpoint is the default base URL for envd / cube-proxy. A SandboxRef
	// may override it per sandbox with RefKeyEndpoint.
	Endpoint string
	// Token is an optional cube-proxy traffic token for sandboxes with
	// Restrict Public Access enabled. A SandboxRef may override it with
	// RefKeyToken. The transport sends it in e2b-traffic-access-token and
	// cube-traffic-access-token headers on every request.
	Token string
	// SandboxID, when set, makes every request carry
	// "Host: <EnvDPort>-<SandboxID>.cube-proxy" so cube-proxy routes to the
	// right sandbox. A SandboxRef may override it with RefKeySandboxID.
	// Leave empty for direct host_port access (PoC / debugging).
	SandboxID string
	// EnvDPort is the guest port in that Host header (default 49983).
	// A SandboxRef may override it with RefKeyEnvDPort.
	EnvDPort string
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

// shellFor resolves the shell to start in the PTY: per-sandbox config wins,
// then the deployment default (CUBESANDBOX_SHELL via Config.Shell), then the
// adapter fallback /bin/sh applied by withDefaults.
func (c Config) shellFor(ref backends.SandboxRef) string {
	return firstNonEmpty(ref.Config[RefKeyShell], c.Shell)
}

// sandboxIDFor resolves the sandbox id used for cube-proxy Host routing.
func (c Config) sandboxIDFor(ref backends.SandboxRef) string {
	return firstNonEmpty(ref.Config[RefKeySandboxID], c.SandboxID)
}

// envDPortFor resolves the guest port embedded in the proxy Host header.
func (c Config) envDPortFor(ref backends.SandboxRef) string {
	return firstNonEmpty(ref.Config[RefKeyEnvDPort], c.EnvDPort, DefaultEnvDPort)
}

// hostFor builds the cube-proxy routing Host header for a sandbox. It returns
// "" when no sandbox id is configured, meaning callers should not set req.Host
// at all (direct host_port access keeps the endpoint's own host).
func (c Config) hostFor(ref backends.SandboxRef) string {
	sid := c.sandboxIDFor(ref)
	if sid == "" {
		return ""
	}
	return c.envDPortFor(ref) + "-" + sid + "." + proxyDomain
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

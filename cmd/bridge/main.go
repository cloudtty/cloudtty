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

// Command bridge runs the browser-facing WebSocket server inside the bridge
// Pod. One process serves one CloudShell. All backend config arrives via env
// injected by the controller (see pkg/controllers/bridge.go).
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/cloudtty/cloudtty/pkg/backends"
	"github.com/cloudtty/cloudtty/pkg/backends/cubesandbox"
	"github.com/cloudtty/cloudtty/pkg/backends/echo"
	"github.com/cloudtty/cloudtty/pkg/bridge"
)

const (
	envBackendType = "CLOUDSHELL_BACKEND_TYPE"
	envBackendCfg  = "CLOUDSHELL_BACKEND_CONFIG"
	envListenAddr  = "BRIDGE_LISTEN_ADDR"

	// One bridge process serves one CloudShell, so every WebSocket connection
	// shares this single session key. A stable key is what makes reconnect,
	// takeover and ring-buffer replay attach to the same backend shell.
	defaultSessionKey = "cloudshell"

	// CubeSandbox deployment knobs. Endpoint/token are defaults: per-sandbox
	// values in CLOUDSHELL_BACKEND_CONFIG override them via SandboxRef.Config,
	// so how envd/cube-proxy is reached stays a deployment concern.
	envCubeEndpoint  = "CUBESANDBOX_ENDPOINT"
	envCubeToken     = "CUBESANDBOX_TOKEN"
	envCubeShell     = "CUBESANDBOX_SHELL"
	envCubeSandboxID = "CUBESANDBOX_SANDBOX_ID" // enables cube-proxy Host routing
	envCubeEnvDPort  = "CUBESANDBOX_ENVD_PORT"  // guest port in the proxy Host

	// Bridge timing knobs. All optional: unset/invalid falls back to the
	// built-in defaults in bridge.Config.withDefaults. The controller copies
	// these from its own env into the bridge Pod (see pkg/controllers/bridge.go).
	envBridgeBufferLimit       = "BRIDGE_BUFFER_LIMIT"
	envBridgeGracePeriod       = "BRIDGE_GRACE_PERIOD"
	envBridgeHeartbeatInterval = "BRIDGE_HEARTBEAT_INTERVAL"
	envBridgePongTimeout       = "BRIDGE_PONG_TIMEOUT"
)

func main() {
	klog.InitFlags(nil)
	addr := os.Getenv(envListenAddr)
	if addr == "" {
		addr = ":7681"
	}

	backendType := os.Getenv(envBackendType)
	if backendType == "" {
		klog.Fatalf("missing %s", envBackendType)
	}

	bridgeCfg := bridgeConfig()
	reg := bridge.NewRegistry(bridgeCfg)

	// Backend registry. Adapters are compiled into the bridge process.
	//   echo        : in-process echo backend for protocol verification (Sub-2b).
	//   cubesandbox : CubeSandbox envd process.Process Connect-RPC adapter (Sub-4).
	switch backendType {
	case "echo":
		reg.Register("echo", echo.New())
	case "cubesandbox":
		reg.Register("cubesandbox", cubesandbox.New(cubesandboxConfig()))
	default:
		klog.Fatalf("unsupported backend type %q", backendType)
	}

	resolver := envResolver()
	mux := http.NewServeMux()
	// The frontend connects to <route-path>/ws; Ingress/VirtualService rewrite
	// strips the route prefix, so the bridge sees exactly /ws.
	mux.Handle("/ws", bridge.NewServer(reg, resolver, bridgeCfg).Handler())
	mux.Handle("/token", bridge.TokenHandler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	// Catch-all: serve the embedded terminal frontend. The frontend builds
	// its WS URL from the current path, so / and any Ingress prefix work.
	mux.Handle("/", bridge.FrontendHandler())

	klog.InfoS("bridge server starting", "addr", addr, "backend", backendType)
	srv := &http.Server{
		Addr:              addr,
		Handler:           normalizeLeadingSlashes(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		klog.Fatalf("bridge server failed: %v", err)
	}
}

// normalizeLeadingSlashes collapses duplicate leading slashes before passing
// the request to ServeMux. Istio's VirtualService template combines a prefix
// match with `rewrite.uri: /`, which rewrites "<prefix>/ws" to "//ws"; ttyd
// accepted that path, but Go's ServeMux responds with a 307 redirect to "/ws"
// that the browser's WebSocket client does not follow. Folding the slashes
// in-process keeps the existing VirtualService template working without
// changing the legacy ttyd path.
func normalizeLeadingSlashes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "//") {
			r.URL.Path = "/" + strings.TrimLeft(r.URL.Path, "/")
			r.URL.RawPath = ""
		}
		next.ServeHTTP(w, r)
	})
}

// envResolver builds a bridge.Resolver from the env injected by the
// controller. One bridge Pod serves one CloudShell, so the target is fixed for
// the process lifetime; there is no per-request session key or identity.
func envResolver() bridge.Resolver {
	ref := backends.SandboxRef{
		Backend: os.Getenv(envBackendType),
		Config:  parseStringMap(os.Getenv(envBackendCfg)),
	}
	// Session geometry is decided by the browser (it sends a resize on
	// connect). The shell comes from backend.config.shell or the deployment
	// default, never from a CR session field.
	opts := backends.OpenOptions{}

	return func(_ *http.Request) (bridge.ResolvedTarget, error) {
		if ref.Backend == "" {
			return bridge.ResolvedTarget{}, fmt.Errorf("backend type is empty")
		}
		return bridge.ResolvedTarget{
			SessionKey: defaultSessionKey,
			Ref:        ref,
			Opts:       opts,
		}, nil
	}
}

func parseStringMap(raw string) map[string]string {
	if raw == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		klog.ErrorS(err, "failed to parse string map from env", "raw", raw)
		return nil
	}
	return m
}

// cubesandboxConfig builds the adapter config from deployment env. Endpoint
// and token are only defaults; CLOUDSHELL_BACKEND_CONFIG values (already
// parsed into SandboxRef.Config) take precedence per sandbox.
func cubesandboxConfig() cubesandbox.Config {
	return cubesandbox.Config{
		Endpoint:  os.Getenv(envCubeEndpoint),
		Token:     os.Getenv(envCubeToken),
		Shell:     os.Getenv(envCubeShell),
		SandboxID: os.Getenv(envCubeSandboxID),
		EnvDPort:  os.Getenv(envCubeEnvDPort),
	}
}

// bridgeConfig builds the bridge timing config from deployment env. Each knob
// is optional: an unset or malformed value logs a warning and is left at zero,
// so bridge.Config.withDefaults applies the built-in default. Durations use
// Go's time.ParseDuration syntax (e.g. "45s", "2m").
func bridgeConfig() bridge.Config {
	cfg := bridge.Config{}

	if raw := os.Getenv(envBridgeBufferLimit); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			klog.ErrorS(err, "invalid buffer limit, using default", "env", envBridgeBufferLimit, "value", raw)
		} else {
			cfg.BufferLimit = n
		}
	}

	durFields := []struct {
		env string
		dst *time.Duration
	}{
		{envBridgeGracePeriod, &cfg.GracePeriod},
		{envBridgeHeartbeatInterval, &cfg.HeartbeatInterval},
		{envBridgePongTimeout, &cfg.PongTimeout},
	}
	for _, f := range durFields {
		raw := os.Getenv(f.env)
		if raw == "" {
			continue
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			klog.ErrorS(err, "invalid duration, using default", "env", f.env, "value", raw)
			continue
		}
		*f.dst = d
	}
	return cfg
}

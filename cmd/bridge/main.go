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
	"time"

	"k8s.io/klog/v2"

	cloudshellv1alpha1 "github.com/cloudtty/cloudtty/pkg/apis/cloudshell/v1alpha1"
	"github.com/cloudtty/cloudtty/pkg/backends"
	"github.com/cloudtty/cloudtty/pkg/backends/cubesandbox"
	"github.com/cloudtty/cloudtty/pkg/backends/echo"
	"github.com/cloudtty/cloudtty/pkg/bridge"
)

const (
	envBackendType = "CLOUDSHELL_BACKEND_TYPE"
	envBackendCfg  = "CLOUDSHELL_BACKEND_CONFIG"
	envSessionSpec = "CLOUDSHELL_SESSION_SPEC"
	envNamespace   = "CLOUDSHELL_NAMESPACE"
	envName        = "CLOUDSHELL_NAME"
	envSessionKey  = "CLOUDSHELL_SESSION_KEY"
	envListenAddr  = "BRIDGE_LISTEN_ADDR"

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
	//   substrate   : Sub-3 — inject ttyd + connect to its WS.
	//   cubesandbox : Sub-4 — envd process.Process Connect-RPC.
	switch backendType {
	case "echo":
		reg.Register("echo", echo.New())
	case "substrate":
		// Sub-3 wires the substrate adapter here. Until then, fail loudly at
		// startup rather than accept sessions that can never open.
		klog.Fatalf("backend type %q is not registered yet (wired in Sub-3)", backendType)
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
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		klog.Fatalf("bridge server failed: %v", err)
	}
}

// envResolver builds a bridge.Resolver from the env injected by the
// controller. One bridge Pod serves one CloudShell, so the target is fixed for
// the process lifetime; the request path is still checked for sanity.
func envResolver() bridge.Resolver {
	typeName := os.Getenv(envBackendType)
	namespace := os.Getenv(envNamespace)
	name := os.Getenv(envName)
	sessionKey := os.Getenv(envSessionKey)
	if sessionKey == "" {
		sessionKey = namespace + "/" + name
	}

	ref := backends.SandboxRef{
		Backend:   typeName,
		Namespace: namespace,
		Name:      name,
		Config:    parseStringMap(os.Getenv(envBackendCfg)),
	}
	opts := parseOpenOptions(os.Getenv(envSessionSpec))

	return func(_ *http.Request) (bridge.ResolvedTarget, error) {
		if ref.Backend == "" {
			return bridge.ResolvedTarget{}, fmt.Errorf("backend type is empty")
		}
		return bridge.ResolvedTarget{
			SessionKey: sessionKey,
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

func parseOpenOptions(raw string) backends.OpenOptions {
	opts := backends.OpenOptions{}
	if raw == "" {
		return opts
	}
	var spec cloudshellv1alpha1.SessionSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		klog.ErrorS(err, "failed to parse session spec from env", "raw", raw)
		return opts
	}
	opts.Shell = spec.Shell
	opts.Cwd = spec.Cwd
	opts.Env = spec.Env
	opts.Rows = spec.Rows
	opts.Cols = spec.Cols
	return opts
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

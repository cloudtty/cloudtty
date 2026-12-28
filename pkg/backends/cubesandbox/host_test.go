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

package cubesandbox

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

const testSandboxID = "1626c1d9ea4a41ab8744c3d4f8cdf399"

// hostFor is the single place that knows cube-proxy's "<port>-<sandboxID>.cube-proxy"
// Host convention. Everything else just passes its result to req.Host.
func TestHostFor(t *testing.T) {
	cfg := Config{}
	ref := backends.SandboxRef{}

	// No sandbox id: no Host override (direct host_port path).
	if got := cfg.hostFor(ref); got != "" {
		t.Fatalf("host with no sandbox id = %q, want empty", got)
	}

	// From SandboxRef config (CR-supplied sidecar), default envd port.
	ref.Config = map[string]string{RefKeySandboxID: testSandboxID}
	want := DefaultEnvDPort + "-" + testSandboxID + ".cube-proxy"
	if got := cfg.hostFor(ref); got != want {
		t.Fatalf("host = %q, want %q", got, want)
	}

	// Custom envd port via ref config.
	ref.Config[RefKeyEnvDPort] = "50000"
	want = "50000-" + testSandboxID + ".cube-proxy"
	if got := cfg.hostFor(ref); got != want {
		t.Fatalf("host with custom port = %q, want %q", got, want)
	}

	// Instance-level defaults, ref overrides still win.
	cfg = Config{SandboxID: "instance-default", EnvDPort: "49999"}
	if got := cfg.hostFor(backends.SandboxRef{}); got != "49999-instance-default.cube-proxy" {
		t.Fatalf("instance host = %q", got)
	}
	ref.Config = map[string]string{RefKeySandboxID: testSandboxID, RefKeyEnvDPort: "48000"}
	if got := cfg.hostFor(ref); got != "48000-"+testSandboxID+".cube-proxy" {
		t.Fatalf("ref did not override instance defaults: %q", got)
	}
}

// TestRequestsCarryProxyHost verifies all six RPCs send the routing Host when
// sandboxID is configured. Uses the real request path (Backend -> rpc.go), so
// it also proves req.Host (not a Header entry) is set.
func TestRequestsCarryProxyHost(t *testing.T) {
	f := newFakeEnvD()
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	b := New(Config{Endpoint: srv.URL, SandboxID: testSandboxID})
	ref := backends.SandboxRef{Backend: "cubesandbox", Config: map[string]string{}}
	wantHost := DefaultEnvDPort + "-" + testSandboxID + ".cube-proxy"
	ctx := context.Background()

	check := func(what string) {
		t.Helper()
		if got := f.lastHost(); got != wantHost {
			t.Fatalf("%s Host = %q, want %q", what, got, wantHost)
		}
	}

	if err := b.Ready(ctx, ref); err != nil {
		t.Fatal(err)
	}
	check("health")

	if _, err := b.List(ctx, ref); err != nil {
		t.Fatal(err)
	}
	check("List")

	if err := b.Close(ctx, ref, "cubesandbox-79"); err != nil {
		t.Fatal(err)
	}
	check("SendSignal")

	sess, err := b.Open(ctx, ref, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	check("Start")
	// The fake Start stream stays open; exercise session-level unary RPCs
	// directly without waiting for the pump to finish.
	if err := sess.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	check("SendInput")
	if err := sess.Resize(24, 80); err != nil {
		t.Fatal(err)
	}
	check("Update")
	if err := sess.Signal(backends.SignalTERM); err != nil {
		t.Fatal(err)
	}
	check("Signal(TERM)")
	_ = sess.Close()
}

// TestDirectModeSendsNoProxyHost: without sandboxID the endpoint's own host is
// used (PoC style direct host_port). This guards against accidentally breaking
// the existing direct path.
func TestDirectModeSendsNoProxyHost(t *testing.T) {
	f := newFakeEnvD()
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	b := New(Config{Endpoint: srv.URL})
	ref := backends.SandboxRef{Backend: "cubesandbox", Config: map[string]string{}}

	if err := b.Ready(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	// httptest sets r.Host to its 127.0.0.1:port; no cube-proxy suffix.
	if got := f.lastHost(); got == "" || got == DefaultEnvDPort+"-"+testSandboxID+".cube-proxy" {
		t.Fatalf("direct-mode Host = %q, want the endpoint's own host", got)
	}
}

// TestShellForResolution verifies the shell priority chain: per-sandbox CR
// config > deployment default (Config.Shell from CUBESANDBOX_SHELL) > the
// /bin/sh fallback applied by withDefaults.
func TestShellForResolution(t *testing.T) {
	cfg := Config{Shell: "/bin/bash"} // deployment default

	// No per-sandbox override: deployment default wins.
	ref := backends.SandboxRef{Config: map[string]string{}}
	if got := cfg.shellFor(ref); got != "/bin/bash" {
		t.Fatalf("shell without ref override = %q, want /bin/bash", got)
	}

	// CR backend.config.shell overrides the deployment default.
	ref.Config[RefKeyShell] = "/usr/bin/zsh"
	if got := cfg.shellFor(ref); got != "/usr/bin/zsh" {
		t.Fatalf("shell with ref override = %q, want /usr/bin/zsh", got)
	}

	// No default at all: withDefaults supplies the /bin/sh fallback.
	bare := Config{}.withDefaults()
	if got := bare.shellFor(backends.SandboxRef{}); got != DefaultShell {
		t.Fatalf("shell fallback = %q, want %s", got, DefaultShell)
	}
}

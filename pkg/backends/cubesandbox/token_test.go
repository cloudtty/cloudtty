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
	"strings"
	"testing"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// TestRequestsCarryTrafficToken verifies every RPC sends cube-proxy's traffic
// token headers (and not Authorization: Bearer) when a token is configured.
// The CR-supplied token overrides the deployment-level default.
func TestRequestsCarryTrafficToken(t *testing.T) {
	f := newFakeEnvD()
	f.requireToken = "secret"
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	b := New(Config{Endpoint: srv.URL, SandboxID: testSandboxID, Token: "default-token"})
	ref := backends.SandboxRef{
		Backend: "cubesandbox",
		Config:  map[string]string{RefKeyToken: "secret"},
	}
	ctx := context.Background()

	check := func(what string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.tokens) == 0 {
			t.Fatalf("%s: no requests recorded", what)
		}
		i := len(f.tokens) - 1
		if f.tokens[i] != "secret" || f.altTokens[i] != "secret" {
			t.Fatalf("%s traffic tokens = (%q, %q), want (\"secret\", \"secret\")",
				what, f.tokens[i], f.altTokens[i])
		}
		if f.authHeaders[i] != "" {
			t.Fatalf("%s sent unexpected Authorization %q", what, f.authHeaders[i])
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

// TestTrafficTokenRejection mirrors cube-proxy's Restrict Public Access gate:
// missing or wrong tokens must fail the health and Start calls with 403.
func TestTrafficTokenRejection(t *testing.T) {
	f := newFakeEnvD()
	f.requireToken = "secret"
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	b := New(Config{Endpoint: srv.URL, SandboxID: testSandboxID})
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		token string
	}{
		{name: "missing"},
		{name: "wrong", token: "wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := backends.SandboxRef{Backend: "cubesandbox", Config: map[string]string{}}
			if tc.token != "" {
				ref.Config[RefKeyToken] = tc.token
			}
			if err := b.Ready(ctx, ref); err == nil || !strings.Contains(err.Error(), "403") {
				t.Fatalf("Ready error = %v, want 403", err)
			}
			if _, err := b.Open(ctx, ref, backends.OpenOptions{}); err == nil || !strings.Contains(err.Error(), "403") {
				t.Fatalf("Open error = %v, want 403", err)
			}
		})
	}
}

func TestTokenForResolution(t *testing.T) {
	cfg := Config{Token: "default-token"}
	ref := backends.SandboxRef{Config: map[string]string{}}
	if got := cfg.tokenFor(ref); got != "default-token" {
		t.Fatalf("token without override = %q, want default-token", got)
	}
	ref.Config[RefKeyToken] = "secret"
	if got := cfg.tokenFor(ref); got != "secret" {
		t.Fatalf("token with override = %q, want secret", got)
	}
	if got := (Config{}).tokenFor(backends.SandboxRef{}); got != "" {
		t.Fatalf("token fallback = %q, want empty", got)
	}
}

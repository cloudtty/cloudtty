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

package bridge

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
	"github.com/cloudtty/cloudtty/pkg/backends/echo"
	"golang.org/x/net/websocket"
)

// TestEchoBackendThroughServer proves the exact assembly used by cmd/bridge
// (echo backend -> Registry -> Server) works end to end: WS handshake, banner
// output, input echo. This is the bridge Pod's runnable path in Sub-2b without
// a real sandbox backend.
func TestEchoBackendThroughServer(t *testing.T) {
	registry := NewRegistry(testConfig())
	registry.Register("echo", echo.New())

	resolver := func(_ *http.Request) (ResolvedTarget, error) {
		return ResolvedTarget{
			SessionKey: "team-a/demo",
			Ref:        backends.SandboxRef{Backend: "echo", Namespace: "team-a", Name: "demo"},
			Opts:       backends.OpenOptions{Rows: 40, Cols: 120, Shell: "/bin/sh"},
		}, nil
	}
	srv := httptest.NewServer(NewServer(registry, resolver, testConfig()).Handler())
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()

	// First frame: capabilities preferences.
	prefs := recvFrame(t, ws, 2*time.Second)
	if len(prefs) == 0 || prefs[0] != CmdSetPrefs {
		t.Fatalf("first frame = %q, want preferences", prefs)
	}

	// Banner from the echo backend arrives as an output frame.
	banner := recvUntilOutput(t, ws, 2*time.Second)
	if len(banner) == 0 {
		t.Fatal("expected echo banner output")
	}

	// Send an input frame (cmd '0' + bytes) and expect the echo back.
	if err := websocket.Message.Send(ws, append([]byte{CmdInput}, []byte("ping")...)); err != nil {
		t.Fatalf("send input: %v", err)
	}
	echoed := recvUntilOutput(t, ws, 2*time.Second)
	if string(echoed) != "ping" {
		t.Fatalf("echo output = %q, want ping", echoed)
	}
}

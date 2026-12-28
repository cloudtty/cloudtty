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
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
	"github.com/cloudtty/cloudtty/pkg/backends/cubesandbox"
	"golang.org/x/net/websocket"
)

// TestCubeSandboxBackendThroughServer proves the exact assembly used by
// cmd/bridge for backend.type=cubesandbox (adapter -> Registry -> Server)
// works end to end over the browser WebSocket protocol: handshake preference
// frame, PTY output from the envd stream, and typed input delivered to envd.
// The envd stub speaks the Connect-RPC wire format so this exercises the real
// adapter RPC code, not a mock of the backend interface.
func TestCubeSandboxBackendThroughServer(t *testing.T) {
	envd := newEnvDStub()
	envdSrv := httptest.NewServer(envd.handler())
	defer envdSrv.Close()

	registry := NewRegistry(testConfig())
	registry.Register("cubesandbox", cubesandbox.New(cubesandbox.Config{Endpoint: envdSrv.URL}))
	resolver := func(_ *http.Request) (ResolvedTarget, error) {
		return ResolvedTarget{
			SessionKey: "team-a/cube",
			Ref:        backends.SandboxRef{Backend: "cubesandbox", Namespace: "team-a", Name: "cube"},
			Opts:       backends.OpenOptions{Rows: 40, Cols: 120, Shell: "/bin/sh"},
		}, nil
	}
	srv := httptest.NewServer(NewServer(registry, resolver, testConfig()).Handler())
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()

	// First frame is the capability preferences.
	prefs := recvFrame(t, ws, 2*time.Second)
	if len(prefs) == 0 || prefs[0] != CmdSetPrefs {
		t.Fatalf("first frame = %q, want preferences", prefs)
	}
	var prefDoc map[string]interface{}
	if err := json.Unmarshal(prefs[1:], &prefDoc); err != nil {
		t.Fatalf("decode prefs: %v", err)
	}
	if prefDoc["pty"] != true || prefDoc["resize"] != true {
		t.Fatalf("prefs missing pty/resize: %v", prefDoc)
	}

	// envd stub pushes a prompt on the Start stream.
	out := recvUntilOutput(t, ws, 2*time.Second)
	if string(out) != "prompt# " {
		t.Fatalf("output = %q, want prompt# ", out)
	}

	// Typing goes through SendInput; the stub records it.
	if err := websocket.Message.Send(ws, append([]byte{CmdInput}, []byte("echo hi\r")...)); err != nil {
		t.Fatalf("send input: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		envd.mu.Lock()
		got := string(envd.lastInput)
		envd.mu.Unlock()
		if got == "echo hi\r" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("envd never received input, last=%q", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// envDStub is a minimal process.Process service: Start returns a pid then a
// prompt, SendInput records bytes, everything else returns 200.
type envDStub struct {
	mu        sync.Mutex
	lastInput []byte
}

func newEnvDStub() *envDStub { return &envDStub{} }

func (e *envDStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			w.WriteHeader(http.StatusNoContent)
		case hasSuffix(r.URL.Path, "/Start"):
			start, _ := stubEnvelope(map[string]interface{}{
				"event": map[string]interface{}{"start": map[string]int{"pid": 42}},
			})
			prompt := base64.StdEncoding.EncodeToString([]byte("prompt# "))
			data, _ := stubEnvelope(map[string]interface{}{
				"event": map[string]interface{}{"data": map[string]string{"pty": prompt}},
			})
			w.Header().Set("Content-Type", "application/connect+json")
			w.Header().Set("Connect-Protocol-Version", "1")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(start)
			_, _ = w.Write(data)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case hasSuffix(r.URL.Path, "/SendInput"):
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Input struct {
					PTY string `json:"pty"`
				} `json:"input"`
			}
			_ = json.Unmarshal(raw, &req)
			decoded, _ := base64.StdEncoding.DecodeString(req.Input.PTY)
			e.mu.Lock()
			e.lastInput = decoded
			e.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	})
}

func stubEnvelope(obj interface{}) ([]byte, error) {
	body, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	frame := make([]byte, 5+len(body))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(body)))
	copy(frame[5:], body)
	return frame, nil
}

func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

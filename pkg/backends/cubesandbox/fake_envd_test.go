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
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// fakeEnvD is an in-process envd process.Process service. It records unary
// calls and drives Start/Connect streams from a script of frames.
type fakeEnvD struct {
	mu sync.Mutex

	healthCode int
	startPID   int64

	// startFrames are pushed after the start frame on the Start stream.
	startFrames    [][]byte
	startProcesses []processRequest // decoded Start request bodies

	inputs  [][]byte // decoded pty bytes from SendInput
	resizes []ptySize
	signals []string

	signalCh chan string
	listRaw  string

	hosts       []string // r.Host of every request, for cube-proxy routing tests
	tokens      []string // e2b-traffic-access-token of every request
	altTokens   []string // cube-traffic-access-token of every request
	authHeaders []string // Authorization of every request

	// requireToken, when set, enforces cube-proxy's Restrict Public Access gate.
	requireToken string
}

func (f *fakeEnvD) recordHost(r *http.Request) {
	f.mu.Lock()
	f.hosts = append(f.hosts, r.Host)
	f.tokens = append(f.tokens, r.Header.Get("e2b-traffic-access-token"))
	f.altTokens = append(f.altTokens, r.Header.Get("cube-traffic-access-token"))
	f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
	f.mu.Unlock()
}

func (f *fakeEnvD) lastHost() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.hosts) == 0 {
		return ""
	}
	return f.hosts[len(f.hosts)-1]
}

func newFakeEnvD() *fakeEnvD {
	return &fakeEnvD{
		healthCode: http.StatusNoContent,
		startPID:   79,
		signalCh:   make(chan string, 8),
		listRaw:    `{"processes":[{"process":{"pid":79,"state":"RUNNING"}}]}`,
	}
}

func (f *fakeEnvD) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.recordHost(r)
		if f.requireToken != "" {
			got := r.Header.Get("e2b-traffic-access-token")
			if got == "" {
				got = r.Header.Get("cube-traffic-access-token")
			}
			if got != f.requireToken {
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				return
			}
		}
		switch {
		case r.URL.Path == "/health":
			w.WriteHeader(f.healthCode)

		case strings.HasSuffix(r.URL.Path, "/Start"):
			f.handleStartStream(w, r)

		case strings.HasSuffix(r.URL.Path, "/Connect"):
			f.handleStartStream(w, r) // same frame shape, minus the start event

		case strings.HasSuffix(r.URL.Path, "/SendInput"):
			var req struct {
				Input struct {
					PTY string `json:"pty"`
				} `json:"input"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("SendInput decode: %v", err)
			}
			decoded, err := base64.StdEncoding.DecodeString(req.Input.PTY)
			if err != nil {
				t.Errorf("SendInput base64: %v", err)
			}
			f.mu.Lock()
			f.inputs = append(f.inputs, decoded)
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case strings.HasSuffix(r.URL.Path, "/Update"):
			var req struct {
				PTY ptyConfig `json:"pty"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("Update decode: %v", err)
			}
			f.mu.Lock()
			f.resizes = append(f.resizes, req.PTY.Size)
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case strings.HasSuffix(r.URL.Path, "/SendSignal"):
			var req struct {
				Signal string `json:"signal"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("SendSignal decode: %v", err)
			}
			f.mu.Lock()
			f.signals = append(f.signals, req.Signal)
			f.mu.Unlock()
			select {
			case f.signalCh <- req.Signal:
			default:
			}
			w.WriteHeader(http.StatusOK)

		case strings.HasSuffix(r.URL.Path, "/List"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, f.listRaw)

		default:
			http.Error(w, "unknown method "+r.URL.Path, http.StatusNotFound)
		}
	})
}

func (f *fakeEnvD) handleStartStream(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	frames, rest := parseFrames(raw)
	if len(frames) > 0 {
		var req processRequest
		if err := json.Unmarshal(frames[0], &req); err == nil {
			f.mu.Lock()
			f.startProcesses = append(f.startProcesses, req)
			f.mu.Unlock()
		}
	}
	if len(rest) != 0 {
		// Not fatal: just verify the request was an envelope at all by checking
		// we could parse at least one frame via the tests that assert it.
		_ = rest
	}

	w.Header().Set("Content-Type", "application/connect+json")
	w.Header().Set("Connect-Protocol-Version", "1")
	w.WriteHeader(http.StatusOK)

	f.mu.Lock()
	script := append([][]byte{}, f.startFrames...)
	pid := f.startPID
	isStart := strings.HasSuffix(r.URL.Path, "/Start")
	f.mu.Unlock()

	if isStart {
		startFrame, _ := envelope(map[string]interface{}{
			"event": map[string]interface{}{"start": map[string]interface{}{"pid": pid}},
		})
		f.writeFrame(w, startFrame)
	}
	for _, frame := range script {
		f.writeFrame(w, frame)
	}
	<-r.Context().Done()
}

func (f *fakeEnvD) writeFrame(w http.ResponseWriter, frame []byte) {
	_, _ = w.Write(frame)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (f *fakeEnvD) addFrames(frames ...[]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startFrames = append(f.startFrames, frames...)
}

// dataFrame / endFrame return fully enveloped Connect stream frames, ready
// to be written straight to the response body.
func dataFrame(s string) []byte {
	enc := base64.StdEncoding.EncodeToString([]byte(s))
	frame, _ := envelope(json.RawMessage(`{"event":{"data":{"pty":"` + enc + `"}}}`))
	return frame
}

func endFrame(code int) []byte {
	frame, _ := envelope(json.RawMessage(`{"event":{"end":{"code":` + strconv.Itoa(code) + `}}}`))
	return frame
}

func newTestBackend(t *testing.T, f *fakeEnvD) (*Backend, backends.SandboxRef) {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	b := New(Config{Endpoint: srv.URL})
	return b, backends.SandboxRef{Backend: "cubesandbox", Config: map[string]string{}}
}

func waitSignal(t *testing.T, f *fakeEnvD) string {
	t.Helper()
	select {
	case s := <-f.signalCh:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SendSignal")
		return ""
	}
}

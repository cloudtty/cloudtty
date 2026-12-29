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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

func TestCapabilities(t *testing.T) {
	b, ref := newTestBackend(t, newFakeEnvD())
	caps, err := b.Capabilities(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if !caps.PTY || !caps.Resize {
		t.Fatalf("PTY/Resize should be true: %+v", caps)
	}
	if len(caps.Signals) != 2 || caps.Signals[0] != backends.SignalTERM || caps.Signals[1] != backends.SignalKILL {
		t.Fatalf("Signals = %v, want TERM,KILL", caps.Signals)
	}
	if caps.Attach || caps.Replay || caps.Teardown {
		t.Fatalf("Attach/Replay/Teardown should be false: %+v", caps)
	}
}

func TestReady(t *testing.T) {
	f := newFakeEnvD()
	b, ref := newTestBackend(t, f)
	if err := b.Ready(context.Background(), ref); err != nil {
		t.Fatalf("Ready healthy: %v", err)
	}
	f.healthCode = http.StatusServiceUnavailable
	if err := b.Ready(context.Background(), ref); err == nil {
		t.Fatal("Ready should fail on 503")
	}
}

func TestReadyHonorsRefEndpointOverride(t *testing.T) {
	f := newFakeEnvD()
	b, _ := newTestBackend(t, f)
	// A ref endpoint overrides the (broken) default; point it at a second
	// healthy server via the same fake by rebuilding ref with its URL.
	srv := newTestBackendServer(t, f)
	ref := backends.SandboxRef{Config: map[string]string{RefKeyEndpoint: srv.URL}}
	if err := b.Ready(context.Background(), ref); err != nil {
		t.Fatalf("Ready via ref endpoint: %v", err)
	}
}

// newTestBackendServer starts a bare fake envd server (no Backend attached).
func newTestBackendServer(t *testing.T, f *fakeEnvD) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAndOutput(t *testing.T) {
	f := newFakeEnvD()
	f.addFrames(dataFrame("prompt# "), dataFrame("hello\r\n"), endFrame(0))
	b, ref := newTestBackend(t, f)

	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{Rows: 40, Cols: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if sess.ID() == "" {
		t.Fatal("empty session ID")
	}

	out, err := sess.Output()
	if err != nil {
		t.Fatal(err)
	}

	var got []byte
	var end *backends.EndEvent
	deadline := time.After(2 * time.Second)
	for end == nil {
		select {
		case chunk := <-out:
			if chunk.End != nil {
				end = chunk.End
			} else {
				got = append(got, chunk.Data...)
			}
		case <-deadline:
			t.Fatal("timed out waiting for output/end")
		}
	}
	if string(got) != "prompt# hello\r\n" {
		t.Fatalf("output = %q", got)
	}
	if end.Kind != backends.EndEventExited {
		t.Fatalf("end kind = %s, want exited", end.Kind)
	}
	if end.Code == nil || *end.Code != 0 {
		t.Fatalf("end code = %v, want 0", end.Code)
	}
}

func TestOpenStartFirstFrameNoPID(t *testing.T) {
	// A Start stream whose first frame is not a start event must fail Open.
	f := newFakeEnvD()
	f.startPID = 0
	b, ref := newTestBackend(t, f)
	// The fake always sends a start frame, so instead drive a bespoke server
	// that sends a data frame as the very first frame.
	srv := newFirstFrameServer(t, dataFrame("no pid yet"))
	ref.Config[RefKeyEndpoint] = srv.URL
	if _, err := b.Open(context.Background(), ref, backends.OpenOptions{}); err == nil {
		t.Fatal("Open should fail when first frame has no pid")
	}
}

func newFirstFrameServer(t *testing.T, first []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/connect+json")
		w.Header().Set("Connect-Protocol-Version", "1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(first)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		// Return immediately. Open reads the first frame, sees no pid and
		// errors out without needing the stream to stay open.
	}))
}

func TestWriteResizeSignal(t *testing.T) {
	f := newFakeEnvD()
	b, ref := newTestBackend(t, f)

	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if err := sess.Write([]byte("ls\r")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := sess.Resize(24, 80); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if err := sess.Signal(backends.SignalTERM); err != nil {
		t.Fatalf("Signal TERM: %v", err)
	}
	if err := sess.Signal(backends.SignalINT); err != backends.ErrSignalUnsupported {
		t.Fatalf("Signal INT = %v, want ErrSignalUnsupported", err)
	}
	if err := sess.Signal(backends.SignalHUP); err != backends.ErrSignalUnsupported {
		t.Fatalf("Signal HUP = %v, want ErrSignalUnsupported", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inputs) != 1 || string(f.inputs[0]) != "ls\r" {
		t.Fatalf("inputs = %q", f.inputs)
	}
	if len(f.resizes) != 1 || f.resizes[0].Rows != 24 || f.resizes[0].Cols != 80 {
		t.Fatalf("resizes = %+v", f.resizes)
	}
	if len(f.signals) != 1 || f.signals[0] != "SIGNAL_SIGTERM" {
		t.Fatalf("signals = %v", f.signals)
	}
}

func TestCloseSendsKill(t *testing.T) {
	f := newFakeEnvD()
	b, ref := newTestBackend(t, f)
	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	if got := waitSignal(t, f); got != "SIGNAL_SIGKILL" {
		t.Fatalf("close signal = %s", got)
	}
	// Close is idempotent: no second KILL.
	_ = sess.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.signals) != 1 {
		t.Fatalf("signals after double close = %v", f.signals)
	}
}

func TestEndEventUnknownOnBareEOF(t *testing.T) {
	// Stream ends with no end frame: envd closed the connection abruptly.
	srv := newEOFServer(t)
	b, _ := newTestBackend(t, newFakeEnvD())
	ref := backends.SandboxRef{Config: map[string]string{RefKeyEndpoint: srv.URL}}
	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	out, _ := sess.Output()

	select {
	case chunk := <-out:
		if chunk.End == nil || chunk.End.Kind != backends.EndEventUnknown {
			t.Fatalf("want unknown end, got %+v", chunk)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unknown end")
	}
}

func newEOFServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := envelope(map[string]interface{}{
			"event": map[string]interface{}{"start": map[string]int{"pid": 79}},
		})
		w.Header().Set("Content-Type", "application/connect+json")
		w.Header().Set("Connect-Protocol-Version", "1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(start)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		// Return immediately => clean EOF after the start frame.
	}))
}

func TestEndEventErrorOnTrailer(t *testing.T) {
	srv := newTrailerServer(t)
	b, _ := newTestBackend(t, newFakeEnvD())
	ref := backends.SandboxRef{Config: map[string]string{RefKeyEndpoint: srv.URL}}
	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	out, _ := sess.Output()

	select {
	case chunk := <-out:
		if chunk.End == nil || chunk.End.Kind != backends.EndEventError {
			t.Fatalf("want error end, got %+v", chunk)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for error end")
	}
}

func newTrailerServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := envelope(map[string]interface{}{
			"event": map[string]interface{}{"start": map[string]int{"pid": 79}},
		})
		trailer, _ := envelope(map[string]interface{}{
			"error": map[string]string{"code": "resource_exhausted", "message": "sandbox gone"},
		})
		w.Header().Set("Content-Type", "application/connect+json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(start)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		_, _ = w.Write(trailer)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
}

func TestAttachUnsupported(t *testing.T) {
	b, ref := newTestBackend(t, newFakeEnvD())
	if _, err := b.Attach(context.Background(), ref, "cubesandbox-79"); err != backends.ErrAttachUnsupported {
		t.Fatalf("Attach = %v, want ErrAttachUnsupported", err)
	}
}

func TestListAndClose(t *testing.T) {
	f := newFakeEnvD()
	b, ref := newTestBackend(t, f)

	infos, err := b.List(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].ID != "cubesandbox-79" || infos[0].State != "running" {
		t.Fatalf("List = %+v", infos)
	}

	if err := b.Close(context.Background(), ref, "cubesandbox-79"); err != nil {
		t.Fatal(err)
	}
	if got := waitSignal(t, f); got != "SIGNAL_SIGKILL" {
		t.Fatalf("Close signal = %s", got)
	}
	// Unknown id is a no-op.
	if err := b.Close(context.Background(), ref, "garbage"); err != nil {
		t.Fatalf("Close unknown id: %v", err)
	}
}

func TestTeardownNoop(t *testing.T) {
	b, ref := newTestBackend(t, newFakeEnvD())
	if err := b.Teardown(context.Background(), ref); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
}

func TestOpenResetsInheritedSIGINT(t *testing.T) {
	f := newFakeEnvD()
	b, ref := newTestBackend(t, f)
	ref.Config[RefKeyShell] = "/bin/bash"

	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{Args: []string{"-l"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.startProcesses) != 1 {
		t.Fatalf("Start requests = %d, want 1", len(f.startProcesses))
	}
	proc := f.startProcesses[0].Process
	if proc.Cmd != "python3" {
		t.Fatalf("Start cmd = %q, want python3 wrapper", proc.Cmd)
	}
	wantArgs := []string{"-c", sigintResetScript, "/bin/bash", "-l"}
	if len(proc.Args) != len(wantArgs) {
		t.Fatalf("Start args = %q, want %q", proc.Args, wantArgs)
	}
	for i := range wantArgs {
		if proc.Args[i] != wantArgs[i] {
			t.Fatalf("Start args[%d] = %q, want %q", i, proc.Args[i], wantArgs[i])
		}
	}
}

func TestOpenFallsBackWithoutPython3(t *testing.T) {
	var starts []processRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		frames, _ := parseFrames(raw)
		if len(frames) == 0 {
			http.Error(w, "bad envelope", http.StatusBadRequest)
			return
		}
		var req processRequest
		_ = json.Unmarshal(frames[0], &req)
		starts = append(starts, req)
		if req.Process.Cmd == "python3" {
			http.Error(w, "python3 not found", http.StatusNotFound)
			return
		}
		start, _ := envelope(map[string]interface{}{
			"event": map[string]interface{}{"start": map[string]int{"pid": 79}},
		})
		w.Header().Set("Content-Type", "application/connect+json")
		w.Header().Set("Connect-Protocol-Version", "1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(start)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	b := New(Config{Endpoint: srv.URL})
	ref := backends.SandboxRef{Config: map[string]string{RefKeyShell: "/bin/bash"}}
	sess, err := b.Open(context.Background(), ref, backends.OpenOptions{})
	if err != nil {
		t.Fatalf("Open fallback: %v", err)
	}
	defer sess.Close()
	if len(starts) != 2 || starts[0].Process.Cmd != "python3" || starts[1].Process.Cmd != "/bin/bash" {
		t.Fatalf("Start sequence = %+v, want python3 then /bin/bash", starts)
	}
}

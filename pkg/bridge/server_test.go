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
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
	"golang.org/x/net/websocket"
)

func testConfig() Config {
	return Config{
		BufferLimit:       4096,
		GracePeriod:       2 * time.Second,
		HeartbeatInterval: 10 * time.Second,
		PongTimeout:       10 * time.Second,
	}
}

func testCaps() backends.CapabilitySet {
	return backends.CapabilitySet{
		PTY: true, Resize: true, Signals: []backends.Signal{backends.SignalINT},
		Teardown: true,
	}
}

func newTestServer(t *testing.T, caps backends.CapabilitySet, reg **Registry) *httptest.Server {
	t.Helper()
	registry := NewRegistry(testConfig())
	fb := newFakeBackend(caps)
	registry.Register("test", fb)
	*reg = registry

	resolver := func(r *http.Request) (ResolvedTarget, error) {
		return ResolvedTarget{
			SessionKey: "cs-uid-1",
			Ref:        backends.SandboxRef{Backend: "test", Namespace: "ns", Name: "sandbox"},
			Opts:       backends.OpenOptions{Rows: 40, Cols: 120, Shell: "/bin/sh"},
		}, nil
	}
	srv := NewServer(registry, resolver, testConfig())
	return httptest.NewServer(srv.Handler())
}

func dialWS(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	origin := srv.URL
	cfg, err := websocket.NewConfig(url, origin)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	cfg.Protocol = []string{WSProtocol}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		t.Fatalf("DialConfig: %v", err)
	}
	return ws
}

// recvFrame reads one binary frame payload.
func recvFrame(t *testing.T, ws *websocket.Conn, timeout time.Duration) []byte {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(timeout))
	var payload []byte
	if err := websocket.Message.Receive(ws, &payload); err != nil {
		t.Fatalf("Receive: %v", err)
	}
	return payload
}

func recvUntilOutput(t *testing.T, ws *websocket.Conn, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := recvFrame(t, ws, time.Until(deadline))
		if len(frame) > 0 && frame[0] == CmdOutput {
			return frame[1:]
		}
	}
	t.Fatal("no output frame before timeout")
	return nil
}

func TestEndToEndHandshakeAndEcho(t *testing.T) {
	var reg *Registry
	srv := newTestServer(t, testCaps(), &reg)
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()

	// First server frame must be the capability preferences (cmd '2').
	prefs := recvFrame(t, ws, 2*time.Second)
	if len(prefs) == 0 || prefs[0] != CmdSetPrefs {
		t.Fatalf("first frame = %q, want preferences frame", prefs)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(prefs[1:], &got); err != nil {
		t.Fatalf("prefs JSON: %v", err)
	}
	if got["pty"] != true || got["resize"] != true {
		t.Fatalf("prefs = %v, want pty/resize true", got)
	}

	// Browser sends auth (bare JSON), then input; receives echo.
	_ = websocket.Message.Send(ws, []byte(`{"AuthToken":""}`))
	_ = websocket.Message.Send(ws, []byte("0hello"))

	echo := recvUntilOutput(t, ws, 2*time.Second)
	if string(echo) != "echo:hello" {
		t.Fatalf("echo = %q, want echo:hello", echo)
	}
}

// TestIdleSessionSurvivesPongTimeout guards against the read-deadline bug:
// an idle browser (no frames sent) must stay connected well past PongTimeout.
// Liveness is write-driven via HeartbeatInterval instead.
func TestIdleSessionSurvivesPongTimeout(t *testing.T) {
	cfg := testConfig()
	cfg.HeartbeatInterval = 200 * time.Millisecond
	cfg.PongTimeout = 100 * time.Millisecond // would have killed the old server

	registry := NewRegistry(cfg)
	registry.Register("test", newFakeBackend(testCaps()))
	resolver := func(r *http.Request) (ResolvedTarget, error) {
		return ResolvedTarget{
			SessionKey: "cs-idle",
			Ref:        backends.SandboxRef{Backend: "test", Namespace: "ns", Name: "sandbox"},
			Opts:       backends.OpenOptions{Rows: 40, Cols: 120, Shell: "/bin/sh"},
		}, nil
	}
	srv := httptest.NewServer(NewServer(registry, resolver, cfg).Handler())
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()

	// Drain the initial prefs frame.
	recvFrame(t, ws, 2*time.Second)

	// Stay silent for 3x the old PongTimeout. A heartbeat (empty OUTPUT frame)
	// should arrive; more importantly the socket must NOT be dropped.
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	var gotHeartbeat bool
	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		var payload []byte
		if err := websocket.Message.Receive(ws, &payload); err != nil {
			t.Fatalf("idle connection dropped before echo: %v", err)
		}
		if len(payload) == 1 && payload[0] == CmdOutput {
			gotHeartbeat = true
		}
	}
	if !gotHeartbeat {
		t.Fatal("no heartbeat frame observed during idle period")
	}

	// Still alive: send input and expect an echo.
	_ = websocket.Message.Send(ws, []byte("0stillalive"))
	echo := recvUntilOutput(t, ws, 2*time.Second)
	if string(echo) != "echo:stillalive" {
		t.Fatalf("echo = %q, want echo:stillalive", echo)
	}
}

func TestEndToEndResizeCapabilityGate(t *testing.T) {
	// Backend without Resize: server still reports false; bridge rejects resize.
	caps := testCaps()
	caps.Resize = false
	var reg *Registry
	srv := newTestServer(t, caps, &reg)
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()
	prefs := recvFrame(t, ws, 2*time.Second)
	var got map[string]interface{}
	_ = json.Unmarshal(prefs[1:], &got)
	if got["resize"] != false {
		t.Fatalf("prefs.resize = %v, want false", got["resize"])
	}
	// Sending a resize to a no-resize backend must not crash the bridge; the
	// rejection is surfaced to the browser before the next echo.
	_ = websocket.Message.Send(ws, []byte(`1{"columns":80,"rows":24}`))
	_ = websocket.Message.Send(ws, []byte("0ping"))
	errMsg := recvUntilOutput(t, ws, 2*time.Second)
	if !strings.Contains(string(errMsg), "resize failed") {
		t.Fatalf("first output = %q, want a resize failure notice", errMsg)
	}
	echo := recvUntilOutput(t, ws, 2*time.Second)
	if string(echo) != "echo:ping" {
		t.Fatalf("echo = %q, want echo:ping", echo)
	}
}

func TestSessionBufferAcrossDisconnect(t *testing.T) {
	// Drive the session directly with a fake browserConn to test the buffer /
	// takeover path without WS timing flakiness.
	cfg := testConfig()
	fb := newFakeBackend(testCaps())
	term, _ := fb.Open(context.Background(), backends.SandboxRef{}, backends.OpenOptions{})
	fake := term.(*fakeSession)

	s := newBridgeSession("k", fake, testCaps(), cfg)
	s.start()
	defer s.endWith(backends.EndEvent{Kind: backends.EndEventExited})

	c1 := &fakeConn{frames: make(chan []byte, 64)}
	if err := s.attach(c1); err != nil {
		t.Fatalf("attach c1: %v", err)
	}

	// Online output goes straight to the client, not the buffer.
	fake.emit([]byte("online"))
	frame := <-c1.frames
	if string(frame) != "0online" {
		t.Fatalf("online frame = %q", frame)
	}
	if s.buf.Len() != 0 {
		t.Fatalf("buffer used while online, len=%d", s.buf.Len())
	}

	// Disconnect; output now buffers.
	s.detach(c1)
	fake.emit([]byte("offline1"))
	fake.emit([]byte("offline2"))
	deadline := time.Now().Add(time.Second)
	for s.buf.Len() < len("offline1offline2") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Reconnect with a new client; buffered output is replayed.
	c2 := &fakeConn{frames: make(chan []byte, 64)}
	if err := s.attach(c2); err != nil {
		t.Fatalf("attach c2: %v", err)
	}
	replayed := <-c2.frames
	if string(replayed) != "0offline1offline2" {
		t.Fatalf("replayed = %q", replayed)
	}
}

func TestSessionTakeoverReplaysRecentOutput(t *testing.T) {
	// A takeover (new browser displaces an old one) finds the offline buffer
	// empty, because online output was written straight to the old client.
	// The rolling recent snapshot must still replay the last screen so the new
	// browser is not left staring at a blank terminal.
	cfg := testConfig()
	fb := newFakeBackend(testCaps())
	term, _ := fb.Open(context.Background(), backends.SandboxRef{}, backends.OpenOptions{})
	fake := term.(*fakeSession)

	s := newBridgeSession("k", fake, testCaps(), cfg)
	s.start()
	defer s.endWith(backends.EndEvent{Kind: backends.EndEventExited})

	c1 := &fakeConn{frames: make(chan []byte, 64)}
	if err := s.attach(c1); err != nil {
		t.Fatalf("attach c1: %v", err)
	}

	// Output while c1 is online goes straight to it and into recent, never
	// into the offline buffer. First output stands in for the shell prompt.
	fake.emit([]byte("PROMPT# "))
	frame := <-c1.frames
	if string(frame) != "0PROMPT# " {
		t.Fatalf("c1 frame = %q, want 0PROMPT# ", frame)
	}
	if s.buf.Len() != 0 {
		t.Fatalf("offline buffer used while online, len=%d", s.buf.Len())
	}

	// c2 takes over. Offline buffer is empty, so replay must come from recent.
	c2 := &fakeConn{frames: make(chan []byte, 64)}
	if err := s.attach(c2); err != nil {
		t.Fatalf("attach c2: %v", err)
	}
	replayed := <-c2.frames
	if string(replayed) != "0PROMPT# " {
		t.Fatalf("takeover replay = %q, want 0PROMPT# ", replayed)
	}

	// c1 was displaced; c2 is the active client.
	if !c1.closeOnce {
		t.Fatal("old client not closed on takeover")
	}
	s.mu.Lock()
	active := s.client
	s.mu.Unlock()
	if active != c2 {
		t.Fatal("active client is not c2 after takeover")
	}
}

func TestSessionEndEventExited(t *testing.T) {
	cfg := testConfig()
	fb := newFakeBackend(testCaps())
	term, _ := fb.Open(context.Background(), backends.SandboxRef{}, backends.OpenOptions{})
	fake := term.(*fakeSession)

	s := newBridgeSession("k", fake, testCaps(), cfg)
	s.start()
	c := newSyncConn()
	if err := s.attach(c); err != nil {
		t.Fatalf("attach: %v", err)
	}

	fake.emitEnd(backends.EndEvent{Kind: backends.EndEventExited})
	select {
	case <-s.done:
	case <-time.After(time.Second):
		t.Fatal("session did not close on exited end event")
	}
	deadline := time.Now().Add(time.Second)
	for !c.isClosed() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !c.isClosed() {
		t.Fatal("browser connection stayed open after exited end event")
	}
}

// failingWriteBackend injects a Write error into the backend session so the
// server's input failure feedback can be tested over a real WebSocket.
type failingWriteBackend struct {
	*fakeBackend
	err error
}

func (b *failingWriteBackend) Open(ctx context.Context, ref backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	term, err := b.fakeBackend.Open(ctx, ref, opts)
	if err != nil {
		return nil, err
	}
	term.(*fakeSession).writeErr = b.err
	return term, nil
}

func TestEndToEndInputErrorFeedback(t *testing.T) {
	registry := NewRegistry(testConfig())
	registry.Register("test", &failingWriteBackend{
		fakeBackend: newFakeBackend(testCaps()),
		err:         errors.New("write rejected"),
	})
	resolver := func(r *http.Request) (ResolvedTarget, error) {
		return ResolvedTarget{
			SessionKey: "cs-uid-input-err",
			Ref:        backends.SandboxRef{Backend: "test", Namespace: "ns", Name: "sandbox"},
			Opts:       backends.OpenOptions{Rows: 40, Cols: 120, Shell: "/bin/sh"},
		}, nil
	}
	srv := httptest.NewServer(NewServer(registry, resolver, testConfig()).Handler())
	defer srv.Close()

	ws := dialWS(t, srv)
	defer ws.Close()
	_ = recvFrame(t, ws, 2*time.Second) // capability preferences

	_ = websocket.Message.Send(ws, []byte(`{"AuthToken":""}`))
	_ = websocket.Message.Send(ws, []byte("0ping"))
	msg := recvUntilOutput(t, ws, 2*time.Second)
	if !strings.Contains(string(msg), "input failed: write rejected") {
		t.Fatalf("output = %q, want input failure notice", msg)
	}
}

// fakeConn is a browserConn for direct session tests.
type fakeConn struct {
	frames    chan []byte
	pongFn    func()
	closeOnce bool
}

func (c *fakeConn) WriteFrame(p []byte) error {
	cp := append([]byte(nil), p...)
	c.frames <- cp
	return nil
}
func (c *fakeConn) Ping() error              { return nil }
func (c *fakeConn) SetPongHandler(fn func()) { c.pongFn = fn }
func (c *fakeConn) Close() error             { c.closeOnce = true; return nil }

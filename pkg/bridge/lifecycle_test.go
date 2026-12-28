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
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// syncConn is a concurrency-safe browserConn for lifecycle tests.
type syncConn struct {
	mu     sync.Mutex
	frames [][]byte
	closed bool
	notify chan struct{}
}

func newSyncConn() *syncConn {
	return &syncConn{notify: make(chan struct{}, 1)}
}

func (c *syncConn) WriteFrame(p []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("conn closed")
	}
	c.frames = append(c.frames, append([]byte(nil), p...))
	select {
	case c.notify <- struct{}{}:
	default:
	}
	return nil
}

func (c *syncConn) Ping() error           { return nil }
func (c *syncConn) SetPongHandler(func()) {}
func (c *syncConn) Close() error          { c.markClosed(); return nil }
func (c *syncConn) markClosed() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *syncConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *syncConn) frameCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.frames)
}

func (c *syncConn) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, f := range c.frames {
		if len(f) > 0 && f[0] == CmdOutput {
			b.Write(f[1:])
		}
	}
	return b.String()
}

// slowBackend delays Open to widen the race window for concurrent GetOrOpen.
type slowBackend struct {
	*fakeBackend
	delay time.Duration
}

func (b *slowBackend) Open(ctx context.Context, ref backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	time.Sleep(b.delay)
	return b.fakeBackend.Open(ctx, ref, opts)
}

func newTestSession(t *testing.T, grace time.Duration) (*bridgeSession, *fakeSession) {
	t.Helper()
	fb := newFakeBackend(backends.CapabilitySet{PTY: true, Resize: true})
	term, err := fb.Open(context.Background(), backends.SandboxRef{}, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := newBridgeSession("test", term, fb.caps, Config{GracePeriod: grace})
	s.start()
	t.Cleanup(func() { s.endWith(backends.EndEvent{Kind: backends.EndEventExited}) })
	return s, term.(*fakeSession)
}

// TestGetOrOpenConcurrent guards against two browsers opening two backend
// sessions for the same key and overwriting each other in the registry.
func TestGetOrOpenConcurrent(t *testing.T) {
	fb := newFakeBackend(backends.CapabilitySet{PTY: true, Resize: true})
	r := NewRegistry(Config{GracePeriod: time.Minute})
	r.Register("fake", &slowBackend{fakeBackend: fb, delay: 20 * time.Millisecond})
	ref := backends.SandboxRef{Backend: "fake"}

	const n = 16
	var wg sync.WaitGroup
	got := make([]*bridgeSession, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got[i], errs[i] = r.GetOrOpen(context.Background(), "key", ref, backends.OpenOptions{})
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range got {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if got[i] != got[0] {
			t.Fatalf("caller %d got a different session: %p vs %p", i, got[i], got[0])
		}
	}
	fb.mu.Lock()
	opened := len(fb.sessions)
	fb.mu.Unlock()
	if opened != 1 {
		t.Fatalf("backend opened %d sessions, want 1", opened)
	}
}

// gatedOpenBackend holds Open until release is closed, widening the window for
// Close to happen while a session is still being opened.
type gatedOpenBackend struct {
	*fakeBackend
	opened  chan backends.TerminalSession
	release chan struct{}
}

func (b *gatedOpenBackend) Open(ctx context.Context, ref backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	term, err := b.fakeBackend.Open(ctx, ref, opts)
	if err != nil {
		return nil, err
	}
	b.opened <- term
	<-b.release
	return term, nil
}

// TestCloseDuringOpenDoesNotResurrectSession verifies that a Close arriving
// while b.Open is in flight prevents the opened session from being published.
func TestCloseDuringOpenDoesNotResurrectSession(t *testing.T) {
	fb := newFakeBackend(backends.CapabilitySet{PTY: true, Resize: true})
	r := NewRegistry(Config{GracePeriod: time.Minute})
	b := &gatedOpenBackend{fakeBackend: fb, opened: make(chan backends.TerminalSession, 1), release: make(chan struct{})}
	r.Register("fake", b)
	ref := backends.SandboxRef{Backend: "fake"}

	errCh := make(chan error, 1)
	go func() {
		_, err := r.GetOrOpen(context.Background(), "key", ref, backends.OpenOptions{})
		errCh <- err
	}()

	term := <-b.opened
	if err := r.Close(context.Background(), "key"); err != nil {
		t.Fatal(err)
	}
	close(b.release)
	if err := <-errCh; err != ErrSessionClosed {
		t.Fatalf("GetOrOpen error = %v, want ErrSessionClosed", err)
	}
	if s := r.liveSession("key"); s != nil {
		t.Fatal("session was resurrected in registry after Close")
	}
	if !term.(*fakeSession).closed {
		t.Fatal("backend terminal session was not closed")
	}
}

// TestAttachReplaysBeforeLiveOutput verifies history is delivered before any
// live frame even when the backend keeps emitting during takeover.
func TestAttachReplaysBeforeLiveOutput(t *testing.T) {
	for iter := 0; iter < 20; iter++ {
		s, term := newTestSession(t, time.Minute)
		term.emit([]byte("HISTORY"))
		// Wait for pump to buffer the history while offline.
		deadline := time.Now().Add(time.Second)
		for s.buf.Len() == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if s.buf.Len() == 0 {
			t.Fatal("history was not buffered offline")
		}

		const liveChunks = 20
		produced := make(chan struct{})
		var prod sync.WaitGroup
		prod.Add(1)
		go func() {
			defer prod.Done()
			for i := 0; i < liveChunks; i++ {
				term.out <- backends.OutputChunk{Data: []byte("LIVE")}
				if i == 0 {
					close(produced)
				}
			}
		}()
		<-produced // ensure live output is being emitted while attach replays

		c := newSyncConn()
		attachErr := s.attach(c)
		prod.Wait()
		if attachErr != nil {
			t.Fatal(attachErr)
		}

		// Wait for the pump to drain all in-flight LIVE chunks.
		wantLen := len("HISTORY") + liveChunks*len("LIVE")
		deadline = time.Now().Add(2 * time.Second)
		for len(c.output()) < wantLen && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		out := c.output()
		hi, li := strings.Index(out, "HISTORY"), strings.Index(out, "LIVE")
		if hi < 0 || li < 0 || hi > li {
			t.Fatalf("iter %d: replay order wrong: %q (HISTORY@%d LIVE@%d), frames=%d",
				iter, out, hi, li, c.frameCount())
		}
		if strings.Count(out, "HISTORY") != 1 || strings.Count(out, "LIVE") != liveChunks || len(out) != wantLen {
			t.Fatalf("iter %d: replay incomplete: %q, HISTORY=%d LIVE=%d len=%d want=%d",
				iter, out, strings.Count(out, "HISTORY"), strings.Count(out, "LIVE"), len(out), wantLen)
		}
		s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
	}
}

// gatedConn blocks its first WriteFrame until release is signalled, so a test
// can hold the pump mid-write while a takeover attach runs.
type gatedConn struct {
	*syncConn
	started chan struct{}
	release chan error
	once    sync.Once
}

func (c *gatedConn) WriteFrame(p []byte) error {
	c.once.Do(func() {
		close(c.started)
		<-c.release
	})
	return c.syncConn.WriteFrame(p)
}

// TestTakeoverDoesNotDuplicateInFlightChunk covers the window where a takeover
// replays a chunk that the old client's in-flight write is about to fail on.
func TestTakeoverDoesNotDuplicateInFlightChunk(t *testing.T) {
	for iter := 0; iter < 20; iter++ {
		s, term := newTestSession(t, time.Minute)
		old := &gatedConn{
			syncConn: newSyncConn(),
			started:  make(chan struct{}),
			release:  make(chan error),
		}
		if err := s.attach(old); err != nil {
			t.Fatal(err)
		}
		term.out <- backends.OutputChunk{Data: []byte("PAYLOAD")}
		<-old.started // pump recorded PAYLOAD in recent and is blocked on old

		next := newSyncConn()
		if err := s.attach(next); err != nil {
			t.Fatal(err)
		}
		old.release <- errors.New("conn closed")

		// A sentinel after PAYLOAD proves the pump finished its failure path.
		term.out <- backends.OutputChunk{Data: []byte("SENTINEL")}
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(next.output(), "SENTINEL") && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		out := next.output()
		if !strings.Contains(out, "SENTINEL") {
			t.Fatalf("iter %d: pump did not advance: %q", iter, out)
		}
		if got := strings.Count(out, "PAYLOAD"); got != 1 {
			t.Fatalf("iter %d: PAYLOAD delivered %d times: %q", iter, got, out)
		}
		if s.buf.Len() != 0 {
			t.Fatalf("iter %d: offline buffer holds %d bytes after takeover", iter, s.buf.Len())
		}
		s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
	}
}

// failConn fails every WriteFrame to exercise replay failure handling.
type failConn struct {
	*syncConn
}

func (c *failConn) WriteFrame([]byte) error { return errors.New("write failed") }

// TestAttachReplayFailureKeepsOfflineData verifies that a client failing during
// replay is not published and does not drain the offline buffer.
func TestAttachReplayFailureKeepsOfflineData(t *testing.T) {
	s, term := newTestSession(t, time.Minute)
	term.emit([]byte("OFFLINE"))
	deadline := time.Now().Add(time.Second)
	for s.buf.Len() < len("OFFLINE") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.buf.Len() != len("OFFLINE") {
		t.Fatalf("offline buffer = %d bytes, want %d", s.buf.Len(), len("OFFLINE"))
	}

	if err := s.attach(&failConn{newSyncConn()}); err == nil {
		t.Fatal("attach succeeded despite replay write failure")
	}
	if s.client != nil {
		t.Fatal("broken client was published as active")
	}
	if data, _ := s.buf.Peek(); string(data) != "OFFLINE" {
		t.Fatalf("offline data lost on failed replay: %q", data)
	}

	good := newSyncConn()
	if err := s.attach(good); err != nil {
		t.Fatal(err)
	}
	if got := good.output(); got != "OFFLINE" {
		t.Fatalf("replayed output = %q, want OFFLINE", got)
	}
	if s.buf.Len() != 0 {
		t.Fatalf("offline buffer not drained after successful replay: %d", s.buf.Len())
	}
	s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
}

// TestGraceExpiryVsReconnect hammers the boundary between grace expiry and a
// reconnecting browser. A successful attach must never be killed by the timer
// that was already firing when it attached.
func TestGraceExpiryVsReconnect(t *testing.T) {
	const grace = 10 * time.Millisecond
	for iter := 0; iter < 40; iter++ {
		s, _ := newTestSession(t, grace)
		c1 := newSyncConn()
		if err := s.attach(c1); err != nil {
			t.Fatal(err)
		}
		s.detach(c1)

		time.Sleep(time.Duration(iter%10) * time.Millisecond)
		c2 := newSyncConn()
		err := s.attach(c2)
		if err == ErrSessionClosed {
			continue // grace won: reconnect cleanly rejected
		}
		if err != nil {
			t.Fatalf("iter %d: unexpected attach error: %v", iter, err)
		}
		// Reconnect won: the session must stay alive past the grace deadline.
		select {
		case <-s.done:
			t.Fatalf("iter %d: reconnect succeeded but session ended shortly after", iter)
		case <-time.After(3 * grace):
		}
		s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
		if !c2.isClosed() {
			t.Fatalf("iter %d: browser connection not closed on session end", iter)
		}
	}
}

// TestStaleGraceCallbackDoesNotEndNewGrace simulates a grace callback that was
// already running (blocked on s.mu) when Stop() was called, followed by a
// reconnect and a second disconnect starting a new grace period. The stale
// callback must not end the session.
func TestStaleGraceCallbackDoesNotEndNewGrace(t *testing.T) {
	s, _ := newTestSession(t, time.Minute)
	c1 := newSyncConn()
	if err := s.attach(c1); err != nil {
		t.Fatal(err)
	}
	s.detach(c1)
	gen1 := s.graceGen
	if s.grace == nil {
		t.Fatal("first detach did not start a grace timer")
	}

	c2 := newSyncConn()
	if err := s.attach(c2); err != nil {
		t.Fatal(err)
	}
	s.detach(c2)
	gen2 := s.graceGen
	if s.grace == nil || gen2 == gen1 {
		t.Fatal("second detach did not start a new grace timer")
	}

	s.graceExpired(gen1)
	select {
	case <-s.done:
		t.Fatal("stale grace callback ended the session")
	case <-time.After(20 * time.Millisecond):
	}

	s.graceExpired(gen2)
	select {
	case <-s.done:
	default:
		t.Fatal("current grace callback did not end the session")
	}
}

// blockingCloseSession stalls term.Close() so tests can observe the ordering
// of browser and backend shutdown.
type blockingCloseSession struct {
	*fakeSession
	closing chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingCloseSession) Close() error {
	s.once.Do(func() {
		close(s.closing)
		<-s.release
	})
	return s.fakeSession.Close()
}

// TestFinishEndClosesBrowserBeforeBackend verifies that a slow backend Close
// cannot keep the browser connection open after the session has ended.
func TestFinishEndClosesBrowserBeforeBackend(t *testing.T) {
	fb := newFakeBackend(backends.CapabilitySet{PTY: true, Resize: true})
	term, err := fb.Open(context.Background(), backends.SandboxRef{}, backends.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	blocked := &blockingCloseSession{
		fakeSession: term.(*fakeSession),
		closing:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	s := newBridgeSession("test", blocked, fb.caps, Config{GracePeriod: time.Minute})
	s.start()

	c := newSyncConn()
	if err := s.attach(c); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
		close(done)
	}()

	<-blocked.closing // backend Close has started and is blocked
	select {
	case <-done:
		t.Fatal("endWith returned before backend Close completed")
	default:
	}
	if !c.isClosed() {
		t.Fatal("browser connection stayed open while backend Close was blocked")
	}
	close(blocked.release)
	<-done
}

// TestEndWithClosesBrowserConn verifies ending a session while a browser is
// attached closes the WS connection instead of leaving it hanging.
func TestEndWithClosesBrowserConn(t *testing.T) {
	s, _ := newTestSession(t, time.Minute)
	c := newSyncConn()
	if err := s.attach(c); err != nil {
		t.Fatal(err)
	}
	s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
	if !c.isClosed() {
		t.Fatal("browser connection stayed open after session end")
	}
}

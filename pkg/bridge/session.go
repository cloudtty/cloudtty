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
	"sync"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// recentOutputLimit bounds the rolling snapshot of the most recent output.
// Unlike the offline buffer (which is only filled while no browser is
// attached), this snapshot is written on every chunk so a takeover attach can
// repaint the last screen — including the shell prompt — to the new browser.
// 32 KiB comfortably covers a terminal screen plus scrollback without
// replaying an unbounded history.
const recentOutputLimit = 32 << 10

// browserConn is the narrow view a session has of a browser WebSocket. The
// WS server adapts x/net/websocket to this interface; tests inject a fake.
type browserConn interface {
	// WriteFrame sends one binary frame to the browser.
	WriteFrame(payload []byte) error
	// Ping sends a heartbeat. The adapter wires the transport pong to
	// onPong via SetPongHandler.
	Ping() error
	SetPongHandler(func())
	Close() error
}

// bridgeSession owns one backend TerminalSession and bridges its output to at
// most one browser client at a time. When the browser disconnects the session
// keeps holding the backend stream and buffers output until grace expiry.
type bridgeSession struct {
	mu sync.Mutex

	id     string
	term   backends.TerminalSession
	cfg    Config
	buf    *ringBuffer
	recent *ringBuffer // rolling snapshot of the most recent output, always written

	client    browserConn // nil when no browser attached
	grace     *time.Timer
	graceGen  uint64 // generation of the active grace timer
	closeOnce sync.Once
	done      chan struct{}

	// capability snapshot reported at handshake.
	caps backends.CapabilitySet
}

func newBridgeSession(id string, term backends.TerminalSession, caps backends.CapabilitySet, cfg Config) *bridgeSession {
	return &bridgeSession{
		id:     id,
		term:   term,
		caps:   caps,
		cfg:    cfg,
		buf:    newRingBuffer(cfg.BufferLimit),
		recent: newRingBuffer(recentOutputLimit),
		done:   make(chan struct{}),
	}
}

// start launches the output pump. It reads the backend stream and either
// writes to the attached browser or buffers while offline.
func (s *bridgeSession) start() {
	out, err := s.term.Output()
	if err != nil {
		s.endWith(backends.EndEvent{Kind: backends.EndEventError})
		return
	}
	go s.pump(out)
}

func (s *bridgeSession) pump(out <-chan backends.OutputChunk) {
	defer s.endWith(backends.EndEvent{Kind: backends.EndEventUnknown})
	for chunk := range out {
		if chunk.End != nil {
			s.handleEnd(*chunk.End)
			return
		}
		if len(chunk.Data) == 0 {
			continue
		}
		// Hold s.mu across the client decision and the buffer writes: an
		// attach replaying history holds the same lock, so no live frame can
		// overtake the replayed bytes.
		s.mu.Lock()
		client := s.client
		// Always keep a rolling snapshot of recent output. This is what makes
		// a takeover attach able to repaint the last screen (prompt included)
		// even though the offline buffer was drained by the previous client.
		s.recent.Write(chunk.Data)
		if client == nil {
			s.buf.Write(chunk.Data)
			s.mu.Unlock()
			continue
		}
		s.mu.Unlock()

		// Browser online: write directly. A slow browser blocks this
		// pump, which is the backpressure the contract requires.
		if err := client.WriteFrame(EncodeOutput(chunk.Data)); err != nil {
			// Write failed: treat as a disconnect, detach and buffer. Do not
			// resend to a replacement client: chunk.Data was already written
			// to s.recent under s.mu before this write, so a takeover attach
			// has replayed it (and no client is attached while s.buf holds
			// data). Resending here would duplicate the chunk.
			s.detach(client)
			s.mu.Lock()
			if s.client == nil {
				s.buf.Write(chunk.Data)
			}
			s.mu.Unlock()
		}
	}
	// Channel closed without an End chunk is an adapter violation; the pump's
	// defer already records EndEventUnknown.
}

func (s *bridgeSession) handleEnd(ev backends.EndEvent) {
	// exited/error end the session. unknown ends it too when the backend
	// cannot attach; attach-based recovery is a Sub-3/bridge-restart concern.
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client != nil {
		// Tell the frontend a session ended so it can show a clean message.
		_ = client.WriteFrame(EncodeOutput([]byte("\r\n[session ended]\r\n")))
	}
	s.endWith(ev)
}

// attach connects a browser client to this session. A previous client (if
// any) is displaced — takeover. Buffered output is replayed first, along with
// a truncation notice if the offline buffer dropped bytes.
func (s *bridgeSession) attach(client browserConn) error {
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return ErrSessionClosed
	default:
	}
	old := s.client

	// Replay before publishing s.client, under the same lock the pump uses:
	// history (offline buffer or rolling snapshot) must reach the new browser
	// before any live output, otherwise the two can interleave out of order.
	// Peek the offline buffer and drain only after every replay frame succeeds:
	// a failed write must leave the data for the next browser to replay.
	if data, truncated := s.buf.Peek(); len(data) > 0 || truncated {
		if truncated {
			if err := client.WriteFrame(EncodeOutput([]byte("\r\n[output truncated while disconnected]\r\n"))); err != nil {
				s.mu.Unlock()
				return err
			}
		}
		if len(data) > 0 {
			if err := client.WriteFrame(EncodeOutput(data)); err != nil {
				s.mu.Unlock()
				return err
			}
		}
		s.buf.Drain()
	} else if recent := s.recent.Snapshot(); len(recent) > 0 {
		// Takeover (or first attach) with an empty offline buffer: replay the
		// rolling snapshot so the new browser is not left with a blank screen.
		// envd's Connect does not replay history, so without this the freshly
		// attached client sees only capabilities and no prompt until it types.
		if err := client.WriteFrame(EncodeOutput(recent)); err != nil {
			s.mu.Unlock()
			return err
		}
	}

	s.client = client
	if s.grace != nil {
		s.grace.Stop()
		s.grace = nil
		s.graceGen++
	}
	// s.mu is held across the replay, so the pump cannot produce new live
	// frames or offline bytes until s.client is published above.
	s.mu.Unlock()

	if old != nil && old != client {
		_ = old.Close()
	}
	client.SetPongHandler(func() { /* liveness recorded by the WS adapter */ })
	return nil
}

// detach disconnects a browser client and starts the grace timer. If no
// browser returns before it fires, the session is closed.
func (s *bridgeSession) detach(client browserConn) {
	s.mu.Lock()
	if s.client != client {
		s.mu.Unlock()
		return
	}
	s.client = nil
	s.graceGen++
	gen := s.graceGen
	if s.grace != nil {
		s.grace.Stop()
	}
	s.grace = time.AfterFunc(s.cfg.GracePeriod, func() { s.graceExpired(gen) })
	s.mu.Unlock()
}

// graceExpired ends the session only if gen is still the active grace
// generation. A callback that already started before Stop() can still run after
// a reconnect and a subsequent detach; the generation check prevents it from
// killing the newer grace period.
func (s *bridgeSession) graceExpired(gen uint64) {
	s.mu.Lock()
	if s.client != nil || s.grace == nil || s.graceGen != gen {
		s.mu.Unlock()
		return
	}
	// Finish the transition while still holding s.mu: unlocking before
	// endWith would let a reconnecting attach succeed and then get killed
	// by this timer callback.
	client, ended := s.endWithLocked()
	s.mu.Unlock()
	s.finishEnd(client, ended)
}

// Write sends raw terminal bytes from the browser to the backend.
func (s *bridgeSession) Write(data []byte) error {
	return s.term.Write(data)
}

// Resize forwards a resize to the backend, honoring its capability.
func (s *bridgeSession) Resize(rows, cols uint16) error {
	if !s.caps.Resize {
		return backends.ErrResizeUnsupported
	}
	return s.term.Resize(rows, cols)
}

// endWithLocked transitions the session to ended and returns the browser
// connection to close plus whether this call performed the transition.
// Caller must hold s.mu.
func (s *bridgeSession) endWithLocked() (browserConn, bool) {
	var client browserConn
	ended := false
	s.closeOnce.Do(func() {
		ended = true
		client = s.client
		s.client = nil
		if s.grace != nil {
			s.grace.Stop()
			s.grace = nil
			s.graceGen++
		}
		close(s.done)
	})
	return client, ended
}

func (s *bridgeSession) endWith(ev backends.EndEvent) {
	s.mu.Lock()
	client, ended := s.endWithLocked()
	s.mu.Unlock()
	s.finishEnd(client, ended)
}

func (s *bridgeSession) finishEnd(client browserConn, ended bool) {
	if !ended {
		return
	}
	// Close the browser connection first: term.Close() may block on a backend
	// RPC, and the frontend should not keep showing a connected terminal while
	// that happens. Closing the WS unblocks serveConn's read loop immediately.
	if client != nil {
		_ = client.Close()
	}
	_ = s.term.Close()
}

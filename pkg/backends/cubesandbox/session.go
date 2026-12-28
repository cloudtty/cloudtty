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
	"encoding/base64"
	"fmt"
	"io"
	"sync"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// session is a TerminalSession backed by envd's process.Process streaming
// RPC. Output comes from the Start (or Connect) stream; input, resize and
// signals are short unary RPCs addressed by the shell pid.
type session struct {
	id       string // envd pid, as a string; stable across reconnects
	pid      int64
	ctx      context.Context
	cancel   context.CancelFunc
	client   *client
	endpoint string
	token    string
	host     string // cube-proxy routing Host ("" for direct host_port)

	body io.ReadCloser // the long-lived Start/Connect response stream
	fr   *frameReader  // reader already advanced past the first frame by Open
	out  chan backends.OutputChunk

	closeOnce sync.Once
	done      chan struct{}
}

var _ backends.TerminalSession = (*session)(nil)

// newSession starts the output pump on an already-opened stream whose first
// start frame has been consumed (pid is known before this returns). fr is the
// reader already advanced past that first frame; passing it at construction
// (rather than setting it later) avoids a race where pump reads from a fresh
// reader and loses bytes buffered behind the first frame.
func newSession(pid int64, ctx context.Context, cancel context.CancelFunc, c *client, endpoint, token, host string, body io.ReadCloser, fr *frameReader) *session {
	s := &session{
		id:       fmt.Sprintf("cubesandbox-%d", pid),
		pid:      pid,
		ctx:      ctx,
		cancel:   cancel,
		client:   c,
		endpoint: endpoint,
		token:    token,
		host:     host,
		body:     body,
		fr:       fr,
		out:      make(chan backends.OutputChunk, 64),
		done:     make(chan struct{}),
	}
	go s.pump()
	return s
}

// pump translates Connect-RPC events into OutputChunks. End classification:
//   - end event               -> exited (Code carried when envd reports one)
//   - Connect error trailer   -> error  (policy denial / sandbox gone)
//   - bare EOF / read error   -> unknown
//
// Unknown is only recoverable via backend Attach, which we intentionally do
// not implement this round; the bridge ends the session either way.
func (s *session) pump() {
	defer close(s.out)

	fr := s.fr
	if fr == nil {
		fr = newFrameReader(s.body)
	}
	for {
		frame, err := fr.Next()
		if err != nil {
			s.classifyReadEnd(err)
			return
		}
		if te := errorTrailer(frame); te != nil {
			s.emitEnd(backends.EndEvent{Kind: backends.EndEventError})
			return
		}
		ev, err := parseEvent(frame)
		if err != nil {
			// A malformed frame from envd is a backend fault, not a clean exit.
			s.emitEnd(backends.EndEvent{Kind: backends.EndEventError})
			return
		}
		if ev.Event.Start != nil {
			// Already consumed during Open; tolerate duplicates.
			continue
		}
		if data, derr := eventPTY(ev); derr != nil {
			// Bad base64 in a data frame: treat as backend error.
			s.emitEnd(backends.EndEvent{Kind: backends.EndEventError})
			return
		} else if len(data) > 0 {
			select {
			case s.out <- backends.OutputChunk{Data: append([]byte(nil), data...)}:
			case <-s.done:
				return
			}
		}
		if ev.Event.End != nil {
			evEnd := backends.EndEvent{Kind: backends.EndEventExited}
			if ev.Event.End.ExitCode != nil {
				evEnd.Code = ev.Event.End.ExitCode
			} else if ev.Event.End.Code != nil {
				evEnd.Code = ev.Event.End.Code
			}
			s.emitEnd(evEnd)
			return
		}
		// keepalive frames carry no data and are ignored.
	}
}

func (s *session) classifyReadEnd(err error) {
	if s.ctx.Err() != nil {
		// We closed the stream ourselves; the bridge is already ending it.
		return
	}
	s.emitEnd(backends.EndEvent{Kind: backends.EndEventUnknown})
}

func (s *session) emitEnd(ev backends.EndEvent) {
	select {
	case s.out <- backends.OutputChunk{End: &ev}:
	case <-s.done:
	}
}

func (s *session) ID() string { return s.id }

func (s *session) Output() (<-chan backends.OutputChunk, error) { return s.out, nil }

// Write sends raw terminal bytes (including control chars) to the PTY.
func (s *session) Write(data []byte) error {
	select {
	case <-s.done:
		return fmt.Errorf("session %s is closed", s.id)
	default:
	}
	_, err := s.client.unary(s.ctx, s.endpoint, s.token, s.host, methodInput, map[string]interface{}{
		"process": map[string]interface{}{"pid": s.pid},
		"input":   map[string]interface{}{"pty": base64.StdEncoding.EncodeToString(data)},
	})
	return err
}

// Resize changes the PTY geometry via Update; envd applies SIGWINCH.
func (s *session) Resize(rows, cols uint16) error {
	select {
	case <-s.done:
		return fmt.Errorf("session %s is closed", s.id)
	default:
	}
	_, err := s.client.unary(s.ctx, s.endpoint, s.token, s.host, methodUpdate, map[string]interface{}{
		"process": map[string]interface{}{"pid": s.pid},
		"pty":     ptyConfig{Size: ptySize{Cols: cols, Rows: rows}},
	})
	return err
}

// Signal sends an out-of-band signal. envd's SendSignal enum only has
// TERM and KILL; INT/HUP are honestly reported unsupported. Note that Ctrl-C
// typed by a user travels through Write as \x03, not through Signal.
func (s *session) Signal(sig backends.Signal) error {
	var name string
	switch sig {
	case backends.SignalTERM:
		name = "SIGNAL_SIGTERM"
	case backends.SignalKILL:
		name = "SIGNAL_SIGKILL"
	default:
		return backends.ErrSignalUnsupported
	}
	select {
	case <-s.done:
		return fmt.Errorf("session %s is closed", s.id)
	default:
	}
	_, err := s.client.unary(s.ctx, s.endpoint, s.token, s.host, methodSignal, map[string]interface{}{
		"process": map[string]interface{}{"pid": s.pid},
		"signal":  name,
	})
	return err
}

// Close stops the output stream and kills the shell process it created. It
// does not delete the sandbox. KILL on an already-exited pid is harmless and
// its error is ignored (the shell may have exited on its own first).
func (s *session) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		// Kill the shell before cancelling so the RPC still has a live ctx.
		_, _ = s.client.unary(s.ctx, s.endpoint, s.token, s.host, methodSignal, map[string]interface{}{
			"process": map[string]interface{}{"pid": s.pid},
			"signal":  "SIGNAL_SIGKILL",
		})
		s.cancel()
		_ = s.body.Close()
	})
	return nil
}

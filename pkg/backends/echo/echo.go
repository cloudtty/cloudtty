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

// Package echo provides a minimal in-process SandboxBackend that echoes
// input. It exists so the bridge Pod built in Sub-2b is end-to-end usable for
// protocol verification without a real sandbox backend.
// It is NOT a production sandbox backend: it never touches a real terminal or
// sandbox, and is only selected when backend.type is "echo".
package echo

import (
	"context"
	"fmt"
	"sync"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// Backend implements backends.SandboxBackend with echo sessions.
type Backend struct {
	mu       sync.Mutex
	seq      int
	sessions map[string]*Session
}

var _ backends.SandboxBackend = (*Backend)(nil)

func New() *Backend {
	return &Backend{sessions: make(map[string]*Session)}
}

func (b *Backend) Ready(context.Context, backends.SandboxRef) error { return nil }

func (b *Backend) Capabilities(context.Context, backends.SandboxRef) (backends.CapabilitySet, error) {
	return backends.CapabilitySet{
		PTY:      true,
		Resize:   true,
		Signals:  []backends.Signal{backends.SignalINT},
		Teardown: true,
	}, nil
}

func (b *Backend) Open(_ context.Context, _ backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	id := fmt.Sprintf("echo-%d", b.seq)
	s := newSession(id, opts)
	b.sessions[id] = s
	return s, nil
}

func (b *Backend) Attach(context.Context, backends.SandboxRef, string) (backends.TerminalSession, error) {
	return nil, backends.ErrAttachUnsupported
}

func (b *Backend) List(context.Context, backends.SandboxRef) ([]backends.SessionInfo, error) {
	return nil, nil
}

func (b *Backend) Close(_ context.Context, _ backends.SandboxRef, sessionID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.sessions[sessionID]; ok {
		_ = s.Close()
		delete(b.sessions, sessionID)
	}
	return nil
}

func (b *Backend) Teardown(context.Context, backends.SandboxRef) error { return nil }

// Session echoes written bytes back with a short banner on open.
type Session struct {
	id         string
	rows, cols uint16
	out        chan backends.OutputChunk
	once       sync.Once
	mu         sync.Mutex
}

var _ backends.TerminalSession = (*Session)(nil)

func newSession(id string, opts backends.OpenOptions) *Session {
	s := &Session{
		id:   id,
		rows: opts.Rows,
		cols: opts.Cols,
		out:  make(chan backends.OutputChunk, 256),
	}
	banner := []byte(fmt.Sprintf("echo backend session %s (%dx%d) — type to echo, Ctrl-D to exit\r\n", id, opts.Cols, opts.Rows))
	s.out <- backends.OutputChunk{Data: banner}
	return s
}

func (s *Session) ID() string { return s.id }

func (s *Session) Output() (<-chan backends.OutputChunk, error) { return s.out, nil }

func (s *Session) Write(data []byte) error {
	// Ctrl-D ends the session the way a real shell would.
	for _, c := range data {
		if c == 4 {
			s.end()
			return nil
		}
	}
	s.out <- backends.OutputChunk{Data: append([]byte(nil), data...)}
	return nil
}

func (s *Session) Resize(rows, cols uint16) error {
	s.mu.Lock()
	s.rows, s.cols = rows, cols
	s.mu.Unlock()
	return nil
}

func (s *Session) Signal(sig backends.Signal) error {
	if sig == backends.SignalINT {
		s.out <- backends.OutputChunk{Data: []byte("^C\r\n")}
		return nil
	}
	return backends.ErrSignalUnsupported
}

func (s *Session) Close() error {
	s.end()
	return nil
}

func (s *Session) end() {
	s.once.Do(func() {
		code := 0
		s.out <- backends.OutputChunk{End: &backends.EndEvent{Kind: backends.EndEventExited, Code: &code}}
		close(s.out)
	})
}

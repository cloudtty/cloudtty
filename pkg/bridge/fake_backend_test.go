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
	"fmt"
	"sync"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// fakeBackend is an in-memory SandboxBackend used to drive bridge tests.
// Its sessions echo input back as output and support resize.
type fakeBackend struct {
	mu       sync.Mutex
	caps     backends.CapabilitySet
	sessions map[string]*fakeSession
}

func newFakeBackend(caps backends.CapabilitySet) *fakeBackend {
	return &fakeBackend{caps: caps, sessions: make(map[string]*fakeSession)}
}

func (b *fakeBackend) Ready(context.Context, backends.SandboxRef) error { return nil }
func (b *fakeBackend) Capabilities(context.Context, backends.SandboxRef) (backends.CapabilitySet, error) {
	return b.caps, nil
}
func (b *fakeBackend) Open(_ context.Context, _ backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := fmt.Sprintf("fake-%d", len(b.sessions)+1)
	s := newFakeSession(id, b.caps, opts.Rows, opts.Cols)
	b.sessions[id] = s
	return s, nil
}
func (b *fakeBackend) Attach(context.Context, backends.SandboxRef, string) (backends.TerminalSession, error) {
	return nil, backends.ErrAttachUnsupported
}
func (b *fakeBackend) List(context.Context, backends.SandboxRef) ([]backends.SessionInfo, error) {
	return nil, nil
}
func (b *fakeBackend) Close(context.Context, backends.SandboxRef, string) error { return nil }
func (b *fakeBackend) Teardown(context.Context, backends.SandboxRef) error      { return nil }

// fakeSession echoes written bytes and lets tests inject output/end events.
type fakeSession struct {
	mu         sync.Mutex
	id         string
	caps       backends.CapabilitySet
	rows, cols uint16
	out        chan backends.OutputChunk
	closed     bool
	writeErr   error
}

func newFakeSession(id string, caps backends.CapabilitySet, rows, cols uint16) *fakeSession {
	return &fakeSession{id: id, caps: caps, rows: rows, cols: cols, out: make(chan backends.OutputChunk, 256)}
}

func (s *fakeSession) ID() string { return s.id }
func (s *fakeSession) Output() (<-chan backends.OutputChunk, error) {
	return s.out, nil
}
func (s *fakeSession) Write(data []byte) error {
	s.mu.Lock()
	writeErr := s.writeErr
	s.mu.Unlock()
	if writeErr != nil {
		return writeErr
	}
	// Echo with a recognizable prefix so tests can assert routing.
	s.out <- backends.OutputChunk{Data: append([]byte("echo:"), data...)}
	return nil
}
func (s *fakeSession) Resize(rows, cols uint16) error {
	if !s.caps.Resize {
		return backends.ErrResizeUnsupported
	}
	s.mu.Lock()
	s.rows, s.cols = rows, cols
	s.mu.Unlock()
	return nil
}
func (s *fakeSession) Signal(backends.Signal) error { return backends.ErrSignalUnsupported }
func (s *fakeSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		close(s.out)
		s.closed = true
	}
	return nil
}

// emit lets tests push output or an EndEvent into the stream.
func (s *fakeSession) emit(data []byte) { s.out <- backends.OutputChunk{Data: data} }
func (s *fakeSession) emitEnd(ev backends.EndEvent) {
	s.out <- backends.OutputChunk{End: &ev}
}

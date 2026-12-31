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
	"sync"

	"github.com/cloudtty/cloudtty/pkg/backends"

	"golang.org/x/sync/singleflight"
)

var (
	// ErrSessionClosed is returned when attaching to a session that has ended.
	ErrSessionClosed = errors.New("session is closed")
	// ErrBackendUnknown is returned when backend.type is not in the registry.
	ErrBackendUnknown = errors.New("unknown backend type")
)

// Registry maps backend types to implementations and holds live sessions.
// One CloudShell has one session, keyed by a stable session key (in production
// a fixed key because one bridge process serves one CloudShell; in tests an
// arbitrary id). The key groups reconnects and takeovers onto the same backend
// PTY and ring buffer; it does not distinguish multiple CloudShells.
type Registry struct {
	mu       sync.RWMutex
	backends map[string]backends.SandboxBackend
	sessions map[string]*bridgeSession
	// closing records a monotonically increasing epoch per key incremented by
	// Close. An in-flight GetOrOpen checks its epoch before publishing a new
	// session so Close cannot be followed by a resurrected session.
	closing map[string]uint64
	cfg     Config
	// opening deduplicates concurrent GetOrOpen calls for the same key so two
	// browsers arriving together never open two backend sessions and overwrite
	// each other in sessions (leaking the first one's PTY and pump).
	opening singleflight.Group
}

func NewRegistry(cfg Config) *Registry {
	return &Registry{
		backends: make(map[string]backends.SandboxBackend),
		sessions: make(map[string]*bridgeSession),
		closing:  make(map[string]uint64),
		cfg:      cfg.withDefaults(),
	}
}

// Register adds a backend implementation under a type key.
func (r *Registry) Register(typeName string, b backends.SandboxBackend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backends[typeName] = b
}

func (r *Registry) backend(typeName string) (backends.SandboxBackend, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.backends[typeName]
	return b, ok
}

// Capabilities queries a backend instance's capabilities. The WS server must
// call this before the handshake so the frontend renders the right controls.
func (r *Registry) Capabilities(ctx context.Context, ref backends.SandboxRef) (backends.CapabilitySet, error) {
	b, ok := r.backend(ref.Backend)
	if !ok {
		return backends.CapabilitySet{}, ErrBackendUnknown
	}
	return b.Capabilities(ctx, ref)
}

// GetOrOpen returns the live session for key, or opens a new one. When an
// existing session is alive it is reused, which is what lets a reconnecting
// browser attach to the same session without a new backend Open.
func (r *Registry) GetOrOpen(ctx context.Context, key string, ref backends.SandboxRef, opts backends.OpenOptions) (*bridgeSession, error) {
	if s := r.liveSession(key); s != nil {
		return s, nil
	}

	v, err, _ := r.opening.Do(key, func() (interface{}, error) {
		r.mu.RLock()
		epoch := r.closing[key]
		r.mu.RUnlock()
		// Another caller may have finished opening while we waited for the
		// singleflight slot.
		if s := r.liveSession(key); s != nil {
			return s, nil
		}

		b, ok := r.backend(ref.Backend)
		if !ok {
			return nil, ErrBackendUnknown
		}
		if err := b.Ready(ctx, ref); err != nil {
			return nil, err
		}
		caps, err := b.Capabilities(ctx, ref)
		if err != nil {
			return nil, err
		}
		term, err := b.Open(ctx, ref, opts)
		if err != nil {
			return nil, err
		}

		s := newBridgeSession(key, term, caps, r.cfg)
		r.mu.Lock()
		if r.closing[key] != epoch {
			r.mu.Unlock()
			_ = term.Close()
			return nil, ErrSessionClosed
		}
		r.sessions[key] = s
		delete(r.closing, key)
		r.mu.Unlock()
		s.start()
		return s, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*bridgeSession), nil
}

// liveSession returns the session for key if it has not ended.
func (r *Registry) liveSession(key string) *bridgeSession {
	r.mu.RLock()
	s, ok := r.sessions[key]
	r.mu.RUnlock()
	if !ok {
		return nil
	}
	select {
	case <-s.done:
		return nil
	default:
		return s
	}
}

// Close removes and closes a session by key.
func (r *Registry) Close(ctx context.Context, key string) error {
	r.mu.Lock()
	s, ok := r.sessions[key]
	delete(r.sessions, key)
	r.closing[key]++
	r.mu.Unlock()
	if !ok {
		return nil
	}
	s.endWith(backends.EndEvent{Kind: backends.EndEventExited})
	return nil
}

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

// Package backends defines the narrow-waist session contract between the
// terminal bridge and sandbox backends. It deliberately knows nothing about
// ttyd frames, Cube/Miller streams, or gRPC — those stay inside adapters.
package backends

import (
	"errors"
	"time"
)

// Signal is a platform-neutral signal value (the union of what backends
// support). A backend that does not support a signal returns
// ErrSignalUnsupported rather than silently ignoring it.
type Signal int

const (
	SignalINT  Signal = 2
	SignalTERM Signal = 15
	SignalKILL Signal = 9
	SignalHUP  Signal = 1
)

var (
	ErrAttachUnsupported = errors.New("backend does not support attach")
	ErrResizeUnsupported = errors.New("backend does not support live resize")
	ErrSignalUnsupported = errors.New("backend does not support this signal")
)

// EndEventKind values. The three states are a hard requirement: collapsing
// them loses the ability to tell a process exit from a lost backend stream.
const (
	EndEventExited  = "exited"
	EndEventError   = "error"
	EndEventUnknown = "unknown"
)

// EndEvent marks the end of an output stream.
//   - exited:  the process exited on its own; Code is optional (ttyd-like
//     backends cannot report an exit code). The bridge ends the session.
//   - error:   a backend-side error (policy denial, sandbox gone). The bridge
//     ends the session and does not reconnect — retry would only loop.
//   - unknown: exit vs. disconnection is indistinguishable. Only when the
//     backend supports attach does the bridge attempt recovery.
type EndEvent struct {
	Kind string // exited | error | unknown
	Code *int   // meaningful only for exited; may be nil
}

// OutputChunk is one segment of output. stdout and stderr are merged into a
// single stream by the adapter (the correct terminal shape, not a defect).
type OutputChunk struct {
	Data []byte
	End  *EndEvent // non-nil marks end of stream; channel is closed afterwards
}

// TerminalSession is one terminal session — the only object the bridge knows.
// A bare byte stream is legal; PTY and everything else are capabilities.
type TerminalSession interface {
	// ID identifies the session for attach/reconnect.
	ID() string

	// Output returns the output stream. The channel is closed after a chunk
	// with End != nil. A close without an End chunk is an adapter violation;
	// the bridge treats it as EndEventUnknown.
	Output() (<-chan OutputChunk, error)

	// Write sends raw bytes to the session, including control chars like \x03.
	Write(data []byte) error

	// Resize changes the terminal size and must trigger a real SIGWINCH when
	// supported; otherwise returns ErrResizeUnsupported.
	Resize(rows, cols uint16) error

	// Signal sends an explicit out-of-band signal; returns
	// ErrSignalUnsupported when unsupported.
	Signal(sig Signal) error

	// Close ends the session. It does not destroy the sandbox.
	Close() error
}

// OpenOptions are platform-neutral parameters for opening a session; each
// backend maps them to its native API.
type OpenOptions struct {
	Shell string
	Args  []string
	Cwd   string
	Env   map[string]string
	User  string
	Rows  uint16
	Cols  uint16
}

// SessionInfo is session state without a byte stream, used to rebuild status.
type SessionInfo struct {
	ID         string
	State      string // running | suspended | exited
	Rows, Cols uint16
	CreatedAt  time.Time
}

// CapabilitySet is reported per sandbox instance at the WS handshake — never
// cached as a static table keyed by backend type, since one type can differ by
// template/configuration.
type CapabilitySet struct {
	PTY      bool
	Resize   bool
	Signals  []Signal // subset, may be empty
	Attach   bool
	Replay   bool // independent of Attach: can reconnect != can replay output
	Teardown bool
}

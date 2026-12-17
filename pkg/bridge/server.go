/*
Copyright 2022.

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
	"fmt"
	"net/http"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
	"golang.org/x/net/websocket"
)

// ResolvedTarget carries everything needed to open a session for an incoming
// browser connection. The WS server itself does not know how a CloudShell maps
// to a sandbox — 2b supplies that mapping from the CR; tests supply their own.
type ResolvedTarget struct {
	SessionKey string
	Ref        backends.SandboxRef
	Opts       backends.OpenOptions
}

// Resolver resolves an incoming WS request into a backend target.
type Resolver func(req *http.Request) (ResolvedTarget, error)

// Server is the browser-facing WebSocket server. It speaks one frame format
// for all backends; backend differences stay behind the Registry.
type Server struct {
	registry *Registry
	resolver Resolver
	cfg      Config
}

func NewServer(registry *Registry, resolver Resolver, cfg Config) *Server {
	return &Server{registry: registry, resolver: resolver, cfg: cfg.withDefaults()}
}

// Handler returns an http.Handler that upgrades to WebSocket and serves the
// terminal session. Callers mount it on their mux / Service.
func (s *Server) Handler() http.Handler {
	wsServer := websocket.Server{
		Config: websocket.Config{},
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			// x/net/websocket copies the client's Sec-WebSocket-Protocol list
			// into cfg.Protocol. AcceptHandshake rejects >1 entries, so we must
			// select exactly one. Require 'tty' (the frontend offers ['tty'])
			// and answer with it; reject clients offering no tty subprotocol.
			for _, p := range cfg.Protocol {
				if p == WSProtocol {
					cfg.Protocol = []string{WSProtocol}
					return nil
				}
			}
			return fmt.Errorf("client did not offer %q subprotocol", WSProtocol)
		},
		Handler: s.serveConn,
	}
	return wsServer
}

func (s *Server) serveConn(ws *websocket.Conn) {
	defer ws.Close()

	target, err := s.resolver(ws.Request())
	if err != nil {
		_ = websocket.Message.Send(ws, EncodeOutput([]byte("bridge: "+err.Error()+"\r\n")))
		return
	}

	ctx := context.Background()

	// Capability query happens BEFORE the session starts, so the frontend can
	// render the right controls from the first frame.
	caps, err := s.registry.Capabilities(ctx, target.Ref)
	if err != nil {
		_ = websocket.Message.Send(ws, EncodeOutput([]byte("bridge: "+err.Error()+"\r\n")))
		return
	}
	prefs, _ := json.Marshal(capabilityPreferences(caps))
	_ = websocket.Message.Send(ws, EncodePreferences(prefs))

	sess, err := s.registry.GetOrOpen(ctx, target.SessionKey, target.Ref, target.Opts)
	if err != nil {
		_ = websocket.Message.Send(ws, EncodeOutput([]byte("bridge: "+err.Error()+"\r\n")))
		return
	}

	conn := newWSConn(ws)
	if err := sess.attach(conn); err != nil {
		_ = websocket.Message.Send(ws, EncodeOutput([]byte("bridge: "+err.Error()+"\r\n")))
		return
	}
	defer sess.detach(conn)

	// Read loop: decode browser frames and route to the session. A read
	// deadline provides liveness detection with x/net/websocket (no control
	// ping API); refreshing it on each frame keeps active sessions alive.
	for {
		_ = ws.SetReadDeadline(time.Now().Add(s.cfg.PongTimeout))
		var payload []byte
		if err := websocket.Message.Receive(ws, &payload); err != nil {
			return // disconnect / timeout -> detach via defer
		}
		frame, err := DecodeInbound(payload, false)
		if err != nil {
			continue
		}
		switch frame.Kind {
		case InputData:
			_ = sess.Write(frame.Data)
		case InputResize:
			_ = sess.Resize(frame.Resize.Rows, frame.Resize.Columns)
		case InputPause, InputResume, InputAuth:
			// flow control and auth are accepted but not acted on in 2a.
		}
	}
}

// capabilityPreferences maps a capability set into the preferences frame the
// frontend understands. Unknown keys are ignored by the frontend; this gives
// it capability info without changing the frontend in P1.
func capabilityPreferences(caps backends.CapabilitySet) map[string]interface{} {
	signals := make([]int32, 0, len(caps.Signals))
	for _, sig := range caps.Signals {
		signals = append(signals, int32(sig))
	}
	return map[string]interface{}{
		"pty":      caps.PTY,
		"resize":   caps.Resize,
		"signals":  signals,
		"attach":   caps.Attach,
		"replay":   caps.Replay,
		"teardown": caps.Teardown,
	}
}

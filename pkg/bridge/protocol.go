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

// Package bridge implements the browser-facing WebSocket server and the
// in-memory session machinery of the terminal bridge. It speaks exactly one
// frame format to the browser, independent of the backend behind it.
package bridge

import (
	"encoding/json"
	"fmt"
)

// Command bytes, shared by both directions. Values match the cloudtty fork
// frontend (html/src/components/terminal/index.tsx, Command enum) and ttyd
// 1.7.8. The first byte of every payload is the command.
const (
	CmdOutput   byte = '0' // server -> browser: terminal bytes
	CmdSetTitle byte = '1' // server -> browser: window title
	CmdSetPrefs byte = '2' // server -> browser: preferences JSON

	CmdInput  byte = '0' // browser -> server: raw keystrokes
	CmdResize byte = '1' // browser -> server: resize JSON
	CmdPause  byte = '2' // browser -> server: flow control pause
	CmdResume byte = '3' // browser -> server: flow control resume
)

// WSProtocol is the required Sec-WebSocket-Protocol subprotocol. The frontend
// opens the socket with ['tty']; the server must answer with 'tty' or the
// browser rejects the connection.
const WSProtocol = "tty"

// AuthMessage is the first frame the browser sends. Real frontend uses
// textEncoder.encode(), so it arrives as a binary frame whose bytes are this
// JSON (no command prefix). Some older clients send it as a text frame; the
// decoder accepts both.
type AuthMessage struct {
	AuthToken string `json:"AuthToken"`
}

// ResizeMessage is the payload after CmdResize ('1'). The field is "columns",
// not "cols" — the PoC read "cols" and the width never changed.
type ResizeMessage struct {
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
}

// InputKind classifies a decoded inbound frame.
type InputKind int

const (
	InputUnknown InputKind = iota
	InputAuth              // AuthMessage
	InputData              // terminal bytes
	InputResize            // ResizeMessage
	InputPause
	InputResume
)

// InboundFrame is a decoded browser->server frame.
type InboundFrame struct {
	Kind   InputKind
	Data   []byte // set for InputData
	Auth   AuthMessage
	Resize ResizeMessage
}

// DecodeInbound decodes one inbound payload. The command byte is the first
// byte. A payload that parses as an AuthMessage JSON object is treated as an
// auth frame (the browser's first frame has no command prefix).
func DecodeInbound(payload []byte, wasText bool) (InboundFrame, error) {
	if len(payload) == 0 {
		return InboundFrame{}, fmt.Errorf("empty frame")
	}

	// Auth frame: a bare JSON object with no command prefix (the real
	// frontend's first frame). Detect by a leading '{' AND the presence of
	// the AuthToken key, so a resize frame like 1{"columns":...} is not
	// mistaken for auth.
	if payload[0] == '{' {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(payload, &probe); err == nil {
			if _, ok := probe["AuthToken"]; ok {
				var auth AuthMessage
				_ = json.Unmarshal(payload, &auth)
				return InboundFrame{Kind: InputAuth, Auth: auth}, nil
			}
		}
	}

	// Control/data frames: first byte is the command.
	switch payload[0] {
	case CmdInput:
		return InboundFrame{Kind: InputData, Data: payload[1:]}, nil
	case CmdResize:
		var r ResizeMessage
		if err := json.Unmarshal(payload[1:], &r); err != nil {
			return InboundFrame{}, fmt.Errorf("invalid resize JSON: %w", err)
		}
		return InboundFrame{Kind: InputResize, Resize: r}, nil
	case CmdPause:
		return InboundFrame{Kind: InputPause}, nil
	case CmdResume:
		return InboundFrame{Kind: InputResume}, nil
	default:
		return InboundFrame{}, fmt.Errorf("unknown command byte %q", payload[0])
	}
}

// EncodeOutput wraps terminal bytes in a binary Output frame.
func EncodeOutput(data []byte) []byte {
	frame := make([]byte, 1+len(data))
	frame[0] = CmdOutput
	copy(frame[1:], data)
	return frame
}

// EncodeTitle wraps a window title in a binary SetTitle frame.
func EncodeTitle(title string) []byte {
	frame := make([]byte, 1+len(title))
	frame[0] = CmdSetTitle
	copy(frame[1:], title)
	return frame
}

// EncodePreferences wraps a preferences object in a binary SetPrefs frame.
// payload must be a JSON object.
func EncodePreferences(payload []byte) []byte {
	frame := make([]byte, 1+len(payload))
	frame[0] = CmdSetPrefs
	copy(frame[1:], payload)
	return frame
}

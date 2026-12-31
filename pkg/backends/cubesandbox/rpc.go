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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	servicePath  = "/process.Process/"
	methodStart  = "Start"
	methodInput  = "SendInput"
	methodUpdate = "Update"
	methodSignal = "SendSignal"
	methodList   = "List"
)

// Connect-RPC over HTTP has two wire formats that must never be mixed
// (https://connectrpc.com/docs/protocol/, "Streaming RPCs"):
//   - unary methods (SendInput / Update / SendSignal / List): Content-Type
//     application/json, body is one bare JSON object.
//   - server-streaming methods (Start / Connect): Content-Type
//     application/connect+json with Connect-Protocol-Version: 1, request body
//     is one enveloped frame, response is a continuous sequence of enveloped
//     frames. The envelope is:
//
//	Enveloped-Message = Envelope-Flags(1) Message-Length(4, big-endian uint32) Message(JSON)
//
// Flags bit 0 marks compression and bit 1 marks an EndStreamResponse trailer;
// request frames use 0, while errorTrailer handles flag 2 responses.
// No protobuf dependency: the JSON mapping is enough for process.Process.

// envelope wraps a JSON object as one Connect streaming request frame.
func envelope(obj interface{}) ([]byte, error) {
	body, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	frame := make([]byte, 5+len(body))
	frame[0] = 0 // flags
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(body)))
	copy(frame[5:], body)
	return frame, nil
}

// parseFrames cuts complete enveloped frames from buf and returns the
// unconsumed tail (a partial frame waiting for more bytes). HTTP chunk
// boundaries do not align with frame boundaries, so the tail must be kept.
func parseFrames(buf []byte) (frames [][]byte, rest []byte) {
	off := 0
	for off+5 <= len(buf) {
		n := int(binary.BigEndian.Uint32(buf[off+1 : off+5]))
		// The Connect spec allows a 4-byte length (up to 4 GiB); 16 MiB is a
		// local defensive cap against a corrupted length or misaligned frame:
		// stop parsing and return the unconsumed tail without allocating.
		if n > 16<<20 {
			return frames, buf[off:]
		}
		if off+5+n > len(buf) {
			break
		}
		frames = append(frames, buf[off+5:off+5+n])
		off += 5 + n
	}
	return frames, buf[off:]
}

// frameReader incrementally parses envelopes from a streaming response body.
type frameReader struct {
	r       io.Reader
	buf     []byte   // unconsumed raw bytes (may end in a partial frame)
	pending [][]byte // fully parsed frames not yet returned by Next
}

func newFrameReader(r io.Reader) *frameReader {
	return &frameReader{r: r}
}

// Next returns the next frame's JSON payload. io.EOF means a clean stream end;
// a truncated trailing frame is reported as an error. When one Read yields
// several frames, the extras are queued in pending so none are dropped.
func (f *frameReader) Next() ([]byte, error) {
	for {
		if len(f.pending) > 0 {
			out := f.pending[0]
			f.pending = f.pending[1:]
			return out, nil
		}
		frames, rest := parseFrames(f.buf)
		if len(frames) > 0 {
			f.buf = rest
			f.pending = frames[1:]
			return frames[0], nil
		}
		chunk := make([]byte, 32<<10)
		n, err := f.r.Read(chunk)
		if n > 0 {
			f.buf = append(f.buf, chunk[:n]...)
			// Read may return the final bytes together with io.EOF. Always try
			// to parse the newly arrived data before acting on the error; a
			// clean frame plus EOF is a normal stream end, not a truncation.
			if frames, rest := parseFrames(f.buf); len(frames) > 0 {
				f.buf = rest
				f.pending = frames[1:]
				return frames[0], nil
			}
		}
		if err != nil {
			if err == io.EOF && len(f.buf) > 0 {
				return nil, fmt.Errorf("truncated envelope frame (%d trailing bytes): %w", len(f.buf), io.ErrUnexpectedEOF)
			}
			return nil, err
		}
	}
}

// client is the minimal Connect-RPC transport. Per-sandbox endpoint / token
// are arguments so one adapter instance can serve multiple sandboxes.
type client struct {
	http *http.Client
}

func newClient(h *http.Client) *client {
	if h == nil {
		h = http.DefaultClient
	}
	return &client{http: h}
}

// applyRequestHeaders sets the optional cube-proxy traffic token and routing
// Host. cube-proxy routes by "Host: <port>-<sandboxID>.cube-proxy" and its
// Restrict Public Access gate checks traffic tokens in
// e2b-traffic-access-token or cube-traffic-access-token, not
// Authorization: Bearer. req.Host must be used (not Header.Set("Host")): Go's
// http.Client ignores a Host header set via Header and sends the URL host.
// See host_test.go and token_test.go for the verified request shapes.
func (c *client) applyRequestHeaders(req *http.Request, token, host string) {
	if token != "" {
		// E2B-compatible header first; cube-proxy also accepts its native
		// alias. Sending both covers gateways that check either name.
		req.Header.Set("e2b-traffic-access-token", token)
		req.Header.Set("cube-traffic-access-token", token)
	}
	if host != "" {
		req.Host = host
	}
}

// unary posts a bare-JSON body and returns the response body.
func (c *client) unary(ctx context.Context, endpoint, token, host, method string, payload interface{}) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		endpoint+servicePath+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyRequestHeaders(req, token, host)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s rpc: %w", method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s rpc read body: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return raw, fmt.Errorf("%s rpc status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

// stream opens a server-streaming RPC with one enveloped request frame. The
// caller owns the returned ReadCloser and must close it to stop the stream.
func (c *client) stream(ctx context.Context, endpoint, token, host, method string, payload interface{}) (io.ReadCloser, error) {
	frame, err := envelope(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		endpoint+servicePath+method, bytes.NewReader(frame))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	c.applyRequestHeaders(req, token, host)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s stream: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("%s stream status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp.Body, nil
}

// health checks envd's /health endpoint; 204 (or 200) means ready.
func (c *client) health(ctx context.Context, endpoint, token, host string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/health", nil)
	if err != nil {
		return err
	}
	c.applyRequestHeaders(req, token, host)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("envd health: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("envd health status %d", resp.StatusCode)
	}
	return nil
}

// ---- wire event types ----

// processRequest is the enveloped streaming request body for Start/Connect.
type processRequest struct {
	Process processRef `json:"process"`
	PTY     *ptyConfig `json:"pty,omitempty"`
	Stdin   bool       `json:"stdin,omitempty"`
}

type processRef struct {
	Cmd  string   `json:"cmd,omitempty"`
	Args []string `json:"args,omitempty"`
	PID  int64    `json:"pid,omitempty"`
}

type ptyConfig struct {
	Size ptySize `json:"size"`
}

type ptySize struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// processEvent is the oneof envelope of the Start/Connect output stream.
type processEvent struct {
	Event struct {
		Start *struct {
			PID int64 `json:"pid"`
		} `json:"start,omitempty"`
		Data *struct {
			PTY    string `json:"pty,omitempty"`
			Stdout string `json:"stdout,omitempty"`
			Stderr string `json:"stderr,omitempty"`
		} `json:"data,omitempty"`
		End       *processEnd     `json:"end,omitempty"`
		Keepalive json.RawMessage `json:"keepalive,omitempty"`
	} `json:"event,omitempty"`
}

// processEnd carries the exit status. envd's exact JSON shape varies by
// version (exitCode vs code); both are optional, so a nil code is acceptable.
type processEnd struct {
	ExitCode *int `json:"exitCode,omitempty"`
	Code     *int `json:"code,omitempty"`
}

func parseEvent(frame []byte) (processEvent, error) {
	var ev processEvent
	if err := json.Unmarshal(frame, &ev); err != nil {
		return ev, err
	}
	return ev, nil
}

// eventPTY decodes the base64 PTY bytes from a data event. stdout/stderr are
// merged into the same stream when PTY is absent (non-PTY mode).
func eventPTY(ev processEvent) ([]byte, error) {
	if ev.Event.Data == nil {
		return nil, nil
	}
	encoded := ev.Event.Data.PTY
	if encoded == "" {
		encoded = ev.Event.Data.Stdout
	}
	if encoded == "" {
		encoded = ev.Event.Data.Stderr
	}
	if encoded == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(encoded)
}

// errorTrailer reports a Connect EndStreamResponse trailer frame (https://connectrpc.com/docs/protocol/):
// the spec marks those with flags bit 1, and this minimal reader identifies
// them by the "error" JSON key. Normal event frames return nil.
func errorTrailer(frame []byte) error {
	var t struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(frame, &t); err != nil || t.Error == nil {
		return nil
	}
	return fmt.Errorf("connect error %s: %s", t.Error.Code, t.Error.Message)
}

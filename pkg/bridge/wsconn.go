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

	"golang.org/x/net/websocket"
)

// wsConn adapts x/net/websocket.Conn to browserConn. WebSocket writes must be
// serialized, hence the write mutex.
type wsConn struct {
	ws           *websocket.Conn
	wmu          sync.Mutex
	writeTimeout time.Duration
	pongCh       chan struct{}
	closeOnce    sync.Once
}

func newWSConn(ws *websocket.Conn, writeTimeout time.Duration) *wsConn {
	c := &wsConn{ws: ws, writeTimeout: writeTimeout, pongCh: make(chan struct{}, 1)}
	ws.SetReadDeadline(time.Time{})
	return c
}

func (c *wsConn) WriteFrame(payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.writeTimeout > 0 {
		if err := c.ws.SetWriteDeadline(time.Now().Add(c.writeTimeout)); err != nil {
			return err
		}
	}
	return websocket.Message.Send(c.ws, payload)
}

// Ping is a no-op at the data-frame level. x/net/websocket has no public API
// to send a control ping; liveness in 2a is detected by read errors and by
// the read deadline set in serve(). The pong handler is wired for the future
// control-frame implementation.
func (c *wsConn) Ping() error { return nil }

func (c *wsConn) SetPongHandler(fn func()) {
	// x/net/websocket does not expose pong frames; retained for interface
	// compatibility with a future gorilla-based adapter.
	_ = fn
}

func (c *wsConn) Close() error {
	c.closeOnce.Do(func() { _ = c.ws.Close() })
	return nil
}

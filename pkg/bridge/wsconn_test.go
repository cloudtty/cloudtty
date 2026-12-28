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
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// TestWSConnWriteTimeout verifies a half-open peer that never reads cannot
// block WriteFrame indefinitely (and therefore cannot hold the session lock).
func TestWSConnWriteTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		<-block
	}))
	defer func() {
		close(block)
		srv.Close()
	}()

	ws, err := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), "", "http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	c := newWSConn(ws, 100*time.Millisecond)
	start := time.Now()
	err = c.WriteFrame(make([]byte, 4<<20))
	if err == nil {
		t.Fatal("expected write to time out against a non-reading peer")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("write timeout did not bound the write: %v", time.Since(start))
	}
}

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

import "time"

// Config holds the timing and size parameters of the bridge. All are
// configurable via BRIDGE_* env on the bridge process (copied from the
// controller env); zero values fall back to the defaults below.
type Config struct {
	// BufferLimit is the max bytes of backend output buffered while the
	// browser is offline. 0 means 1 MiB.
	BufferLimit int

	// GracePeriod is how long the bridge keeps a session's backend stream
	// after the browser disconnects, waiting for a reconnect. 0 means 60s.
	GracePeriod time.Duration

	// HeartbeatInterval is how often the bridge writes an empty OUTPUT frame
	// to probe a connected browser for half-open disconnects. 0 means 25s.
	HeartbeatInterval time.Duration

	// WriteTimeout bounds a single WebSocket frame write so a half-open
	// browser cannot hold the session lock indefinitely during replay.
	// 0 means 10s.
	WriteTimeout time.Duration

	// PongTimeout is retained for config compatibility. It is no longer used
	// as a read deadline (that dropped idle sessions); liveness is now driven
	// by HeartbeatInterval write probes. 0 means 60s.
	PongTimeout time.Duration
}

func (c Config) withDefaults() Config {
	if c.BufferLimit <= 0 {
		c.BufferLimit = 1 << 20
	}
	if c.GracePeriod <= 0 {
		c.GracePeriod = 60 * time.Second
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = 25 * time.Second
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = 10 * time.Second
	}
	if c.PongTimeout <= 0 {
		c.PongTimeout = 60 * time.Second
	}
	return c
}

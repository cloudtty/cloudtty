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

import "sync"

// ringBuffer is a bounded byte buffer used to hold backend output while no
// browser is connected. It is safe for concurrent use.
//
// Contract behavior:
//   - When a browser is connected, output is NOT buffered here; backpressure
//     is applied to the backend instead. The bridge only uses this buffer
//     while the browser is offline.
//   - While offline, the oldest bytes are dropped once the limit is reached,
//     and Truncated() reports whether that happened so the frontend can be
//     told on reconnect.
type ringBuffer struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	head      int // read position
	size      int // bytes currently stored
	truncated bool
}

func newRingBuffer(limit int) *ringBuffer {
	if limit <= 0 {
		limit = 1 << 20 // 1 MiB default
	}
	return &ringBuffer{buf: make([]byte, limit), limit: limit}
}

// Write appends data, dropping the oldest bytes if needed and marking the
// buffer truncated. It returns the number of bytes actually stored.
func (r *ringBuffer) Write(data []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(data)
	if n > r.limit {
		// Only the tail survives.
		r.truncated = true
		copy(r.buf, data[n-r.limit:])
		r.head = 0
		r.size = r.limit
		return r.limit
	}
	for _, b := range data {
		if r.size == r.limit {
			r.buf[r.head] = b
			r.head = (r.head + 1) % r.limit
			r.truncated = true
		} else {
			idx := (r.head + r.size) % r.limit
			r.buf[idx] = b
			r.size++
		}
	}
	return n
}

// Drain returns all buffered bytes in order and clears the buffer, resetting
// the truncated flag. The returned slice is a copy.
func (r *ringBuffer) Drain() (data []byte, truncated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 {
		return nil, r.truncated
	}
	out := make([]byte, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.buf[(r.head+i)%r.limit]
	}
	r.head = 0
	r.size = 0
	truncated = r.truncated
	r.truncated = false
	return out, truncated
}

// Peek returns a copy of all buffered bytes in order and the truncated flag
// WITHOUT clearing the buffer. It lets attach replay offline data before
// committing Drain, so a failed write does not lose that data.
func (r *ringBuffer) Peek() (data []byte, truncated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 {
		return nil, r.truncated
	}
	out := make([]byte, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.buf[(r.head+i)%r.limit]
	}
	return out, r.truncated
}

// Snapshot returns a copy of all buffered bytes in order WITHOUT clearing
// the buffer or the truncated flag. It is used to replay recent output on a
// takeover attach, where the offline buffer is empty but the newly attached
// browser still needs to see the prompt and the last screen of output.
func (r *ringBuffer) Snapshot() []byte {
	data, _ := r.Peek()
	return data
}

// Truncated reports whether bytes were dropped since the last Drain.
func (r *ringBuffer) Truncated() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}

// Len returns the number of buffered bytes.
func (r *ringBuffer) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.size
}

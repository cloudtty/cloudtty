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

import "testing"

func TestRingBufferBasic(t *testing.T) {
	r := newRingBuffer(8)
	if n := r.Write([]byte("hello")); n != 5 {
		t.Fatalf("Write = %d, want 5", n)
	}
	data, trunc := r.Drain()
	if string(data) != "hello" || trunc {
		t.Fatalf("Drain = %q, trunc=%v", data, trunc)
	}
	if r.Len() != 0 {
		t.Fatalf("Len after drain = %d", r.Len())
	}
}

func TestRingBufferDropsOldestAndMarksTruncated(t *testing.T) {
	r := newRingBuffer(4)
	r.Write([]byte("abcdef")) // keep "cdef"
	if !r.Truncated() {
		t.Fatal("Truncated = false, want true")
	}
	data, trunc := r.Drain()
	if string(data) != "cdef" || !trunc {
		t.Fatalf("Drain = %q, trunc=%v, want cdef/true", data, trunc)
	}
	// flag resets after drain
	if r.Truncated() {
		t.Fatal("Truncated still true after drain")
	}
}

func TestRingBufferSnapshotDoesNotClear(t *testing.T) {
	r := newRingBuffer(8)
	r.Write([]byte("hello"))
	snap := r.Snapshot()
	if string(snap) != "hello" {
		t.Fatalf("Snapshot = %q, want hello", snap)
	}
	// Snapshot must not consume: a following Snapshot returns the same bytes.
	if string(r.Snapshot()) != "hello" {
		t.Fatal("second Snapshot lost data")
	}
	if r.Len() != 5 {
		t.Fatalf("Len after Snapshot = %d, want 5", r.Len())
	}
	data, _ := r.Drain()
	if string(data) != "hello" {
		t.Fatalf("Drain after Snapshot = %q, want hello", data)
	}
}

func TestRingBufferWrapAround(t *testing.T) {
	r := newRingBuffer(4)
	r.Write([]byte("ab"))
	r.Drain()
	r.Write([]byte("cdefgh")) // wraps, keep "efgh"
	data, _ := r.Drain()
	if string(data) != "efgh" {
		t.Fatalf("Drain = %q, want efgh", data)
	}
}

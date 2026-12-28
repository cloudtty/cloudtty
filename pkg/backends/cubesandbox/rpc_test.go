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
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	frame, err := envelope(map[string]int{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(frame) < 5 {
		t.Fatalf("frame too short: %d", len(frame))
	}
	if frame[0] != 0 {
		t.Fatalf("flag = %d, want 0", frame[0])
	}
	n := int(binary.BigEndian.Uint32(frame[1:5]))
	if n != len(frame)-5 {
		t.Fatalf("declared len %d != body %d", n, len(frame)-5)
	}
	frames, rest := parseFrames(frame)
	if len(frames) != 1 || len(rest) != 0 {
		t.Fatalf("got %d frames, rest=%d", len(frames), len(rest))
	}
	if string(frames[0]) != `{"a":1}` {
		t.Fatalf("body = %s", frames[0])
	}
}

func TestParseFramesPartialAndMulti(t *testing.T) {
	a, _ := envelope(map[string]string{"x": "1"})
	b, _ := envelope(map[string]string{"x": "2"})
	stream := append(append([]byte{}, a...), b...)
	// Feed one byte short of the first frame.
	cut := len(a) - 1
	frames, rest := parseFrames(stream[:cut])
	if len(frames) != 0 || len(rest) != cut {
		t.Fatalf("partial: frames=%d rest=%d", len(frames), len(rest))
	}
	frames, rest = parseFrames(stream)
	if len(frames) != 2 || len(rest) != 0 {
		t.Fatalf("full: frames=%d rest=%d", len(frames), len(rest))
	}
}

func TestFrameReaderAcrossChunks(t *testing.T) {
	a, _ := envelope(map[string]int{"seq": 1})
	b, _ := envelope(map[string]int{"seq": 2})
	r := newFrameReader(&chunkReader{data: append(append([]byte{}, a...), b...), size: 3})
	first, err := r.Next()
	if err != nil || string(first) != `{"seq":1}` {
		t.Fatalf("first=%s err=%v", first, err)
	}
	second, err := r.Next()
	if err != nil || string(second) != `{"seq":2}` {
		t.Fatalf("second=%s err=%v", second, err)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

// chunkReader returns at most size bytes per Read to simulate chunked HTTP.
type chunkReader struct {
	data []byte
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.size
	if n > len(c.data) {
		n = len(c.data)
	}
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestFrameReaderKeepsAllFramesFromOneRead(t *testing.T) {
	// Three frames delivered in a single Read: Next must yield all three,
	// not drop frames 2 and 3 (regression for dropped buffered frames).
	a, _ := envelope(map[string]int{"seq": 1})
	b, _ := envelope(map[string]int{"seq": 2})
	c, _ := envelope(map[string]int{"seq": 3})
	all := append(append(append([]byte{}, a...), b...), c...)
	r := newFrameReader(bytes.NewReader(all))
	for want := 1; want <= 3; want++ {
		frame, err := r.Next()
		if err != nil {
			t.Fatalf("frame %d: %v", want, err)
		}
		var m map[string]int
		if err := json.Unmarshal(frame, &m); err != nil {
			t.Fatal(err)
		}
		if m["seq"] != want {
			t.Fatalf("frame %d: seq=%d", want, m["seq"])
		}
	}
}

// dataAndEOFReader delivers all bytes in one Read and returns io.EOF in the
// same call, simulating a short-lived stream whose final frame and end arrive
// together (this is what net/http does for a small chunked response).
type dataAndEOFReader struct {
	data []byte
	done bool
}

func (d *dataAndEOFReader) Read(p []byte) (int, error) {
	if d.done {
		return 0, io.EOF
	}
	d.done = true
	n := copy(p, d.data)
	return n, io.EOF
}

func TestFrameReaderFinalFrameWithEOF(t *testing.T) {
	frame, _ := envelope(map[string]int{"seq": 7})
	r := newFrameReader(&dataAndEOFReader{data: frame})
	got, err := r.Next()
	if err != nil {
		t.Fatalf("final frame with EOF should parse: %v", err)
	}
	if string(got) != `{"seq":7}` {
		t.Fatalf("got %s", got)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("expected EOF afterwards, got %v", err)
	}
}

func TestParseEventAndPTY(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("hello\r\n"))
	frame := []byte(`{"event":{"data":{"pty":"` + data + `"}}}`)
	ev, err := parseEvent(frame)
	if err != nil {
		t.Fatal(err)
	}
	got, err := eventPTY(ev)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello\r\n" {
		t.Fatalf("pty = %q", got)
	}
}

func TestEventPTYStdoutFallback(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("out"))
	ev, _ := parseEvent([]byte(`{"event":{"data":{"stdout":"` + data + `"}}}`))
	got, _ := eventPTY(ev)
	if string(got) != "out" {
		t.Fatalf("stdout fallback = %q", got)
	}
}

func TestEventPTYBadBase64(t *testing.T) {
	ev, _ := parseEvent([]byte(`{"event":{"data":{"pty":"!!!not-base64!!!"}}}`))
	if _, err := eventPTY(ev); err == nil {
		t.Fatal("expected base64 error")
	}
}

func TestErrorTrailer(t *testing.T) {
	if err := errorTrailer([]byte(`{"error":{"code":"permission_denied","message":"nope"}}`)); err == nil {
		t.Fatal("expected error trailer")
	}
	if err := errorTrailer([]byte(`{"event":{"keepalive":{}}}`)); err != nil {
		t.Fatalf("normal frame flagged as error: %v", err)
	}
}

func TestParseFramesRejectsHugeLength(t *testing.T) {
	b := make([]byte, 5)
	binary.BigEndian.PutUint32(b[1:5], 1<<30)
	frames, rest := parseFrames(b)
	if len(frames) != 0 || !bytes.Equal(rest, b) {
		t.Fatalf("huge length not left untouched: frames=%d rest=%d", len(frames), len(rest))
	}
}

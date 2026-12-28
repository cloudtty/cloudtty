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

package echo

import (
	"context"
	"testing"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

func TestEchoSessionLifecycle(t *testing.T) {
	b := New()
	s, err := b.Open(context.Background(), backends.SandboxRef{Backend: "echo"}, backends.OpenOptions{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	out, err := s.Output()
	if err != nil {
		t.Fatalf("Output: %v", err)
	}

	// First chunk is the banner.
	first := <-out
	if len(first.Data) == 0 || first.End != nil {
		t.Fatalf("expected banner, got %#v", first)
	}

	if err := s.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	chunk := <-out
	if string(chunk.Data) != "hello" {
		t.Fatalf("echo = %q, want hello", chunk.Data)
	}

	if err := s.Resize(50, 100); err != nil {
		t.Fatalf("Resize: %v", err)
	}

	// Ctrl-D ends with exited, then channel closes.
	if err := s.Write([]byte{4}); err != nil {
		t.Fatalf("Write ctrl-d: %v", err)
	}
	end := <-out
	if end.End == nil || end.End.Kind != backends.EndEventExited {
		t.Fatalf("end = %#v, want exited", end)
	}
	if _, ok := <-out; ok {
		t.Fatal("output channel must be closed after End")
	}
}

func TestEchoCapabilities(t *testing.T) {
	caps, err := New().Capabilities(context.Background(), backends.SandboxRef{})
	if err != nil {
		t.Fatal(err)
	}
	if !caps.PTY || !caps.Resize || !caps.Teardown {
		t.Fatalf("unexpected capabilities: %#v", caps)
	}
}

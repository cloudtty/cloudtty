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
	"bytes"
	"testing"
)

func TestDecodeInboundAuth(t *testing.T) {
	f, err := DecodeInbound([]byte(`{"AuthToken":""}`), false)
	if err != nil || f.Kind != InputAuth {
		t.Fatalf("got kind=%v err=%v, want InputAuth", f.Kind, err)
	}
	// A resize frame must NOT be misread as auth even though its payload
	// contains a JSON object with a command prefix.
	f2, err := DecodeInbound([]byte(`1{"columns":120,"rows":40}`), false)
	if err != nil || f2.Kind != InputResize {
		t.Fatalf("resize misread as auth: kind=%v err=%v", f2.Kind, err)
	}
}

func TestDecodeInboundData(t *testing.T) {
	f, err := DecodeInbound([]byte("0\x03"), false)
	if err != nil || f.Kind != InputData || !bytes.Equal(f.Data, []byte{0x03}) {
		t.Fatalf("got kind=%v data=%v err=%v", f.Kind, f.Data, err)
	}
}

func TestDecodeInboundResize(t *testing.T) {
	f, err := DecodeInbound([]byte(`1{"columns":120,"rows":40}`), false)
	if err != nil || f.Kind != InputResize {
		t.Fatalf("got kind=%v err=%v", f.Kind, err)
	}
	if f.Resize.Columns != 120 || f.Resize.Rows != 40 {
		t.Fatalf("resize = %+v, want 120x40", f.Resize)
	}
	// the classic PoC bug: reading "cols" must not silently produce 0
	f2, err := DecodeInbound([]byte(`1{"cols":120,"rows":40}`), false)
	if err == nil && f2.Resize.Columns == 120 {
		t.Fatal("legacy 'cols' field unexpectedly accepted as columns")
	}
}

func TestDecodeInboundControl(t *testing.T) {
	if f, _ := DecodeInbound([]byte("2"), false); f.Kind != InputPause {
		t.Fatal("'2' should decode as InputPause")
	}
	if f, _ := DecodeInbound([]byte("3"), false); f.Kind != InputResume {
		t.Fatal("'3' should decode as InputResume")
	}
}

func TestEncodeFrames(t *testing.T) {
	if got := EncodeOutput([]byte("hi")); !bytes.Equal(got, []byte("0hi")) {
		t.Fatalf("EncodeOutput = %q", got)
	}
	if got := EncodeTitle("abc"); !bytes.Equal(got, []byte("1abc")) {
		t.Fatalf("EncodeTitle = %q", got)
	}
	if got := EncodePreferences([]byte(`{}`)); !bytes.Equal(got, []byte("2{}")) {
		t.Fatalf("EncodePreferences = %q", got)
	}
}

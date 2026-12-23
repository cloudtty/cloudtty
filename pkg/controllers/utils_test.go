/*
Copyright 2022-2026 The CloudTTY Authors.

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

package controllers

import (
	"testing"
)

func TestTruncateAndHashIfExceed(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{
			input:    "short-pod-name",
			expected: "short-pod-name",
		},
		{
			input:    "pod-name-with-63-characters-12345678901234567891111111123456789", // 63 characters
			expected: "pod-name-with-63-characters-12345678901234567891111111123456789",
		},
		{
			input:    "another-very-long-pod-name-that-exceeds-63-characters-123456789012345678901111111",
			expected: "another-very-long-pod-name-that5b2d51014a9e6924828703237fa40bfd",
		},
	}

	for _, test := range tests {
		result := truncateAndHashIfExceed(test.input)
		if result != test.expected {
			t.Errorf("For input '%s', expected '%s', but got '%s'", test.input, test.expected, result)
		}
	}
}

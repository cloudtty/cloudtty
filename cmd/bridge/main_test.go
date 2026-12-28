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

package main

import (
	"testing"
	"time"
)

func TestBridgeConfigFromEnv(t *testing.T) {
	t.Setenv(envBridgeBufferLimit, "8192")
	t.Setenv(envBridgeGracePeriod, "2m")
	t.Setenv(envBridgeHeartbeatInterval, "45s")
	t.Setenv(envBridgePongTimeout, "90s")

	cfg := bridgeConfig()
	if cfg.BufferLimit != 8192 {
		t.Errorf("BufferLimit = %d, want 8192", cfg.BufferLimit)
	}
	if cfg.GracePeriod != 2*time.Minute {
		t.Errorf("GracePeriod = %v, want 2m", cfg.GracePeriod)
	}
	if cfg.HeartbeatInterval != 45*time.Second {
		t.Errorf("HeartbeatInterval = %v, want 45s", cfg.HeartbeatInterval)
	}
	if cfg.PongTimeout != 90*time.Second {
		t.Errorf("PongTimeout = %v, want 90s", cfg.PongTimeout)
	}
}

func TestBridgeConfigEmptyUsesDefaults(t *testing.T) {
	// Ensure none of the knobs are set (t.Setenv cannot unset, but the test
	// process starts clean; explicitly set empty strings to be robust).
	for _, k := range []string{
		envBridgeBufferLimit, envBridgeGracePeriod,
		envBridgeHeartbeatInterval, envBridgePongTimeout,
	} {
		t.Setenv(k, "")
	}

	cfg := bridgeConfig()
	if cfg.BufferLimit != 0 || cfg.GracePeriod != 0 || cfg.HeartbeatInterval != 0 || cfg.PongTimeout != 0 {
		t.Fatalf("bridgeConfig with empty env should leave all fields zero (defaults applied later), got %+v", cfg)
	}
}

func TestBridgeConfigMalformedFallsBackToZero(t *testing.T) {
	t.Setenv(envBridgeBufferLimit, "not-a-number")
	t.Setenv(envBridgeGracePeriod, "bogus")
	t.Setenv(envBridgeHeartbeatInterval, "-5s")
	t.Setenv(envBridgePongTimeout, "0")

	cfg := bridgeConfig()
	if cfg.BufferLimit != 0 {
		t.Errorf("malformed BufferLimit = %d, want 0", cfg.BufferLimit)
	}
	if cfg.GracePeriod != 0 {
		t.Errorf("malformed GracePeriod = %v, want 0", cfg.GracePeriod)
	}
	if cfg.HeartbeatInterval != 0 {
		t.Errorf("negative HeartbeatInterval = %v, want 0", cfg.HeartbeatInterval)
	}
	if cfg.PongTimeout != 0 {
		t.Errorf("zero PongTimeout = %v, want 0", cfg.PongTimeout)
	}
}

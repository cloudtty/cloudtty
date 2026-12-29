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
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cloudtty/cloudtty/pkg/backends"
)

// Backend implements backends.SandboxBackend for CubeSandbox envd's
// process.Process service. It never creates, pauses or deletes a sandbox.
type Backend struct {
	cfg    Config
	client *client
}

var _ backends.SandboxBackend = (*Backend)(nil)

// New builds a CubeSandbox backend. A nil http client in cfg uses the default.
func New(cfg Config) *Backend {
	cfg = cfg.withDefaults()
	return &Backend{cfg: cfg, client: newClient(cfg.Client)}
}

// Ready checks that envd is reachable and healthy. It is idempotent and does
// not create, pause or delete the sandbox. Snapshot restore / auto-resume, if
// the platform needs it, is CubeSandbox's own lifecycle concern.
func (b *Backend) Ready(ctx context.Context, ref backends.SandboxRef) error {
	return b.client.health(ctx, b.cfg.endpointFor(ref), b.cfg.tokenFor(ref), b.cfg.hostFor(ref))
}

// Capabilities reports a real PTY with live resize and TERM/KILL signals.
// Attach / Replay / Teardown stay false: the bridge handles browser reconnect
// in memory, there is no output replay store, and this adapter creates no
// helper resources inside the sandbox. INT is absent from the out-of-band
// signal list because envd's SendSignal only accepts TERM/KILL; Ctrl-C travels
// through the PTY ^C character, and Open resets the inherited SIG_IGN before
// starting the shell so foreground commands (e.g. tail -f) are interruptible.
// The TERM/KILL-only signal set matches E2B's PTY API
// (https://docs.e2b.dev/sandbox/pty) and was verified against envd's
// SendSignal in fake_envd_test.go.
func (b *Backend) Capabilities(context.Context, backends.SandboxRef) (backends.CapabilitySet, error) {
	return backends.CapabilitySet{
		PTY:     true,
		Resize:  true,
		Signals: []backends.Signal{backends.SignalTERM, backends.SignalKILL},
	}, nil
}

// sigintResetScript restores SIGINT/SIGQUIT to SIG_DFL before exec'ing the
// configured shell. CubeSandbox's envd starts processes with SIGINT ignored
// (SigIgn=0x2), which interactive bash inherits as an ignored SIGINT;
// without this reset the PTY ^C byte only echoes and never interrupts
// foreground commands such as tail -f. python3 is used as a small launcher
// because shells themselves restore the inherited SIG_IGN across exec; if the
// image lacks python3, Open falls back to starting the shell directly.
const sigintResetScript = `import signal, os, sys
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGQUIT, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])
`

// Open starts a shell in the sandbox and returns a session bound to its pid.
// It consumes the first Start frame synchronously (that is where envd reports
// start.pid), then hands the remaining stream to the session's output pump.
func (b *Backend) Open(ctx context.Context, ref backends.SandboxRef, opts backends.OpenOptions) (backends.TerminalSession, error) {
	endpoint := b.cfg.endpointFor(ref)
	token := b.cfg.tokenFor(ref)
	host := b.cfg.hostFor(ref)

	shell, args := b.cfg.shellFor(ref), b.cfg.Args
	if len(opts.Args) > 0 {
		args = opts.Args
	}
	rows, cols := b.cfg.Rows, b.cfg.Cols
	if opts.Rows != 0 {
		rows = opts.Rows
	}
	if opts.Cols != 0 {
		cols = opts.Cols
	}

	start := func(cmd string, cmdArgs []string) (backends.TerminalSession, error) {
		streamCtx, cancel := context.WithCancel(ctx)
		body, err := b.client.stream(streamCtx, endpoint, token, host, methodStart, processRequest{
			Process: processRef{Cmd: cmd, Args: cmdArgs},
			PTY:     &ptyConfig{Size: ptySize{Cols: cols, Rows: rows}},
			Stdin:   false,
		})
		if err != nil {
			cancel()
			return nil, err
		}

		fr := newFrameReader(body)
		first, err := fr.Next()
		if err != nil {
			cancel()
			_ = body.Close()
			return nil, fmt.Errorf("read Start first frame: %w", err)
		}
		if te := errorTrailer(first); te != nil {
			cancel()
			_ = body.Close()
			return nil, te
		}
		ev, err := parseEvent(first)
		if err != nil {
			cancel()
			_ = body.Close()
			return nil, fmt.Errorf("parse Start first frame: %w", err)
		}
		if ev.Event.Start == nil {
			cancel()
			_ = body.Close()
			return nil, fmt.Errorf("start first frame has no pid")
		}
		pid := ev.Event.Start.PID

		// The session pump must read from the same frame reader so bytes buffered
		// after the first frame are not lost.
		return newSession(pid, streamCtx, cancel, b.client, endpoint, token, host, body, fr), nil
	}

	// envd starts processes with SIGINT ignored. Launch the configured shell
	// through a small python3 wrapper that restores SIG_DFL first so Ctrl-C
	// interrupts foreground commands. Images without python3 fall back to
	// starting the shell directly.
	wrappedArgs := append([]string{"-c", sigintResetScript, shell}, args...)
	sess, err := start("python3", wrappedArgs)
	if err == nil {
		return sess, nil
	}
	return start(shell, args)
}

// Attach is intentionally unsupported this round. envd's Connect RPC can
// reattach by pid, but only if the bridge persists pid across restarts, which
// is deferred. Browser reconnect while the bridge stays up is handled in
// memory by the bridge's own session registry and buffer.
func (b *Backend) Attach(context.Context, backends.SandboxRef, string) (backends.TerminalSession, error) {
	return nil, backends.ErrAttachUnsupported
}

// List reports live processes from envd's List RPC. The response shape is
// intentionally parsed loosely: exact fields are not needed by the bridge
// (status rebuild is best-effort), and envd versions may differ.
func (b *Backend) List(ctx context.Context, ref backends.SandboxRef) ([]backends.SessionInfo, error) {
	raw, err := b.client.unary(ctx, b.cfg.endpointFor(ref), b.cfg.tokenFor(ref), b.cfg.hostFor(ref), methodList, map[string]interface{}{})
	if err != nil {
		return nil, err
	}
	return parseList(raw), nil
}

// Close kills a single shell process by pid via SendSignal. It does not touch
// the sandbox itself.
func (b *Backend) Close(ctx context.Context, ref backends.SandboxRef, sessionID string) error {
	pid, ok := pidFromID(sessionID)
	if !ok {
		return nil // unknown id: nothing to close (idempotent)
	}
	_, err := b.client.unary(ctx, b.cfg.endpointFor(ref), b.cfg.tokenFor(ref), b.cfg.hostFor(ref), methodSignal, map[string]interface{}{
		"process": map[string]interface{}{"pid": pid},
		"signal":  "SIGNAL_SIGKILL",
	})
	return err
}

// Teardown is a no-op for CubeSandbox: this adapter injects no helper binary
// and starts no sidecar, so there is nothing labelled with the CloudShell UID
// to clean. The sandbox is never deleted here.
func (b *Backend) Teardown(context.Context, backends.SandboxRef) error { return nil }

// pidFromID converts our session ID ("cubesandbox-<pid>") back to a numeric
// pid for SendSignal. Session IDs handed to Close/List come from our own ID(),
// so this format is internal and stable.
func pidFromID(id string) (int64, bool) {
	pid, err := strconv.ParseInt(strings.TrimPrefix(id, "cubesandbox-"), 10, 64)
	return pid, err == nil
}

// parseList reads envd's List response. The proto's exact JSON shape is not
// pinned in our docs and may differ by envd version, so this is deliberately
// tolerant: it looks for an array of process entries containing a pid and
// derives a session ID + state. Unknown shapes yield an empty (non-error)
// result rather than breaking status rebuild.
func parseList(raw []byte) []backends.SessionInfo {
	if len(raw) == 0 {
		return nil
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}

	// Find the first array in the top-level object (typically "processes").
	var items []interface{}
	for _, v := range doc {
		if arr, ok := v.([]interface{}); ok {
			items = arr
			break
		}
	}

	out := make([]backends.SessionInfo, 0, len(items))
	for _, item := range items {
		obj, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		pid := findPID(obj)
		if pid == 0 {
			continue
		}
		state := "running"
		if s := findString(obj, "state", "status"); s != "" {
			state = strings.ToLower(s)
		}
		out = append(out, backends.SessionInfo{
			ID:        fmt.Sprintf("cubesandbox-%d", pid),
			State:     state,
			CreatedAt: time.Time{},
		})
	}
	return out
}

// findPID walks a nested JSON object looking for a "pid" number.
func findPID(obj map[string]interface{}) int64 {
	for k, v := range obj {
		if k == "pid" {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case json.Number:
				i, _ := n.Int64()
				return i
			}
		}
		if child, ok := v.(map[string]interface{}); ok {
			if pid := findPID(child); pid != 0 {
				return pid
			}
		}
	}
	return 0
}

func findString(obj map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok {
			return v
		}
	}
	for _, v := range obj {
		if child, ok := v.(map[string]interface{}); ok {
			if s := findString(child, keys...); s != "" {
				return s
			}
		}
	}
	return ""
}

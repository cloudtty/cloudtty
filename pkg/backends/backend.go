/*
Copyright 2022.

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

package backends

import "context"

// SandboxRef is backend-specific location data. It is a map rather than a
// strongly typed struct so new sandboxes can be added without changing the
// CRD schema. Config holds keys such as atespace / actor / port /
// openshellGateway.
type SandboxRef struct {
	Backend   string
	Namespace string
	Name      string
	Config    map[string]string
}

// SandboxBackend is a session factory plus lifecycle. The bridge selects an
// implementation by backend.type. Adapters are compiled into the bridge —
// they are in-process modules, not separate processes or sidecars.
type SandboxBackend interface {
	// Ready ensures the sandbox is in an exec-able state. Only idempotent,
	// reportable wake/restore actions are allowed; it must not create, pause,
	// or delete the sandbox.
	//   substrate    : wake a SUSPENDED actor; restart a frozen ttyd
	//   CubeSandbox  : snapshot restore / state check
	//   OpenShell    : exec only during Ready phase
	//   agent-sandbox: wait for Pod Running
	Ready(ctx context.Context, ref SandboxRef) error

	// Capabilities reports this sandbox instance's actual capabilities. The
	// bridge calls it before the WS handshake so the frontend can render the
	// right controls.
	Capabilities(ctx context.Context, ref SandboxRef) (CapabilitySet, error)

	// Open creates a new session.
	Open(ctx context.Context, ref SandboxRef, opts OpenOptions) (TerminalSession, error)

	// Attach reconnects to an existing session by ID. Implementations that do
	// not support it return ErrAttachUnsupported.
	Attach(ctx context.Context, ref SandboxRef, sessionID string) (TerminalSession, error)

	// List returns live sessions so status can be rebuilt during reconcile.
	List(ctx context.Context, ref SandboxRef) ([]SessionInfo, error)

	// Close closes a single session.
	Close(ctx context.Context, ref SandboxRef, sessionID string) error

	// Teardown removes helper resources this CloudShell created (ttyd process
	// / ttyd container). Helpers must be labelled with the CloudShell UID so
	// any bridge instance or cleanup task can find them, not just the one that
	// created them. It must never delete the sandbox itself.
	Teardown(ctx context.Context, ref SandboxRef) error
}

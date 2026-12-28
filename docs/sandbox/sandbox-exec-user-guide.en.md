# cloudtty Sandbox Exec User Guide

> Applies to: cloudtty builds that include `spec.backend` and the corresponding sandbox adapter. The custom resource kind remains `CloudShell` (`cloudshell.cloudtty.io/v1alpha1`).
> Currently integrated sandbox backend: **CubeSandbox**. When another sandbox is integrated, add it to the backend table in Part I and add a self-contained chapter with the same structure in Part II.
> For design background, see [Design Proposal: Generic Exec Access to Sandboxes](kep-cloudtty-sandbox-exec.md).
> 中文版：[sandbox-exec-user-guide.md](sandbox-exec-user-guide.md)

---

## Part I: Generic Sandbox Exec Capability

### 1. Overview

cloudtty now supports **exec into an existing sandbox from a web browser**. When `spec.backend` is set on a `CloudShell` CR, the controller no longer borrows a worker Pod or starts ttyd. Instead, it creates a dedicated `cloudshell-bridge` Pod for that CloudShell. The bridge selects an adapter by `spec.backend.type` and connects the browser terminal session to the target sandbox's native terminal interface.

cloudtty only establishes the terminal channel and access route; it **does not create, pause, or delete sandboxes**. Sandbox creation, TTL, suspension, and reclamation remain the responsibility of the sandbox platform.

The two paths compared:

| Path | CR config | How it runs | Use case |
|---|---|---|---|
| Legacy (default) | `spec.backend` unset | ttyd in a worker Pod using `kubectl exec` to reach the target container | Original CloudShell behavior, unchanged |
| Sandbox backend | `spec.backend` set | Bridge Pod talks directly to the sandbox terminal via a backend adapter | Exec into an existing sandbox instance |

Generic request flow:

```text
Browser
  └─ WebSocket (ttyd frame protocol) → cloudshell-bridge Pod
                                        └─ backend adapter (selected by spec.backend.type)
                                                              └─ terminal session in the target sandbox
```

The terminal page embedded in the bridge is identical to the legacy frontend (same ttyd UI and `/ws` WebSocket endpoint). The user experience looks the same; only the backend behind the page differs. **Do not judge which path was used by whether the page looks like ttyd.** Check the bridge Pod and `spec.backend` on the CR instead.

Supported backends:

| `backend.type` | Platform | Status | Guide |
|---|---|---|---|
| `cubesandbox` | CubeSandbox | Integrated | See Part II below |

> Note: the controller and bridge also include an `echo` type for protocol connectivity testing; it is not a production sandbox backend.

---

### 2. Deployment Prerequisites

#### 2.1 Required components in the cluster

- The CRD `cloudshells.cloudshell.cloudtty.io` includes `spec.backend` and `status.conditions`.
- The controller image includes the backend path (supports the `--bridge-image` flag) and allows the target `spec.backend.type`.
- The bridge image is built from source containing the corresponding adapter. Adapters are compiled into the bridge binary, not run as sidecars.

`backend.type` is not enum-constrained in the CRD schema (only its format is checked); the controller validates it during reconcile. An unsupported type puts the CR into `Failed`, with `cloudtty.io/BackendReady=False` (reason `UnsupportedBackendType`) in `status.conditions`.

Check whether the cluster CRD accepts `spec.backend`:

```bash
kubectl get crd cloudshells.cloudshell.cloudtty.io -o json \
  | jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties | has("backend")'
```

Only `true` means the API server will preserve `spec.backend`. If `spec.backend` disappears after creating a CR, an old CRD schema usually pruned it (see section 8.2).

#### 2.2 Build and push images

Published release images (such as the chart defaults `cloudtty/cloudshell-operator:v0.8.10` and `cloudtty/cloudtty-bridge:latest`) are not guaranteed to contain this feature. Build from a branch containing the backend code and push to a registry reachable by your cluster.

From the repository root (adjust `--platform` to match your cluster architecture):

```bash
export IMAGE_REGISTRY="registry.example.com/cloudtty"
export IMAGE_TAG="sandbox-v1"

docker build --platform linux/amd64 \
  -f docker/operator/Dockerfile \
  -t "${IMAGE_REGISTRY}/cloudshell-operator:${IMAGE_TAG}" .

docker build --platform linux/amd64 \
  -f docker/bridge/Dockerfile \
  -t "${IMAGE_REGISTRY}/cloudtty-bridge:${IMAGE_TAG}" .

docker push "${IMAGE_REGISTRY}/cloudshell-operator:${IMAGE_TAG}"
docker push "${IMAGE_REGISTRY}/cloudtty-bridge:${IMAGE_TAG}"
```

On an arm64 Mac, if Docker QEMU cross-builds fail for the CubeSandbox bridge, use the host cross-compilation script instead:

```bash
export IMAGE="registry.example.com/cloudtty/cloudtty-bridge:sandbox-v1"
./docker/bridge/build-cubesandbox.sh
docker push "${IMAGE}"
```

Prefer immutable tags (commit SHA or version) over `latest`: the bridge Pod's `imagePullPolicy` is fixed to `IfNotPresent`, so a node that already cached that tag may keep running an old image.

#### 2.3 Apply the CRD and upgrade the Helm release

Apply the updated CRD explicitly before upgrading the controller so that CRs created right after the upgrade do not lose `spec.backend`:

```bash
kubectl apply --server-side \
  -f charts/cloudtty/_crds/cloudshell.cloudtty.io_cloudshells.yaml \
  --force-conflicts
```

Upgrade or install the controller with Helm:

```bash
export IMAGE_REGISTRY="registry.example.com/cloudtty"
export IMAGE_TAG="sandbox-v1"

helm upgrade --install cloudtty ./charts/cloudtty \
  --namespace cloudtty-system --create-namespace \
  --set image.registry="${IMAGE_REGISTRY}" \
  --set image.repository=cloudshell-operator \
  --set image.tag="${IMAGE_TAG}" \
  --set bridge.image.registry="${IMAGE_REGISTRY}" \
  --set bridge.image.repository=cloudtty-bridge \
  --set bridge.image.tag="${IMAGE_TAG}"
```

If a release with the same name already exists, reuse its release name, namespace, and existing custom values rather than overwriting unrelated settings.

Notes:

- The chart defaults to `installCRDs: true`, but applies CRDs via a **post-install/post-upgrade hook** that runs `kubectl apply` asynchronously. Applying the CRD manually beforehand eliminates the race between CRD update and CR creation.
- A later `helm upgrade` using an older chart can overwrite the CRD back to a schema without `spec.backend`.
- The bridge Pod image comes from the controller's `--bridge-image` flag (generated from `bridge.image.*`). Changing that Helm value does not update bridge Pods that already exist (see section 3.2).

---

### 3. Generic CR and Behavioral Semantics

#### 3.1 Common CR skeleton and field semantics

All sandbox backends share the same `spec.backend` structure:

```yaml
apiVersion: cloudshell.cloudtty.io/v1alpha1
kind: CloudShell
metadata:
  name: sandbox-demo
  namespace: default
spec:
  backend:
    type: "<backend-type>"
    config:
      "<config-key>": "<config-value>"
  exposureMode: NodePort
```

| Field | Required | Description |
|---|---|---|
| `spec.backend.type` | Yes | Backend type, 1–63 characters, lowercase letters, digits, and `-`, starting with a letter or digit. Allowed values are checked by the controller |
| `spec.backend.config` | Backend-specific | `map[string]string`; every value must be a string (for example, write `"49983"`, not a bare number). Keys are defined per backend; unrecognized keys are ignored |
| `spec.exposureMode` | No | Access route mode. Defaults (empty or `NodePort`) use NodePort; see the modes below |

**Supported `exposureMode` values:**

- **NodePort (default)**: creates a Service named `cloudshell-<name>` selecting the bridge Pod and writes `<node-ip>:<node-port>` to `status.accessUrl`.
- **ClusterIP**: creates a ClusterIP Service named `cloudshell-bridge-<name>` selecting the bridge Pod, and writes `cloudshell-bridge-<name>:7681` to `status.accessUrl`. Reach it in-cluster via Service DNS or `kubectl port-forward service/cloudshell-bridge-<name> 7681`.
- **Ingress / VirtualService / GatewayAPI**: reuse the legacy route functions, targeting the `cloudshell-bridge-<name>` ClusterIP Service (created automatically by the controller). Configuration requirements match the legacy path: set `spec.ingressConfig.ingressClassName` for `Ingress` (an empty value is rejected by the Kubernetes API), `spec.virtualServiceConfig` for `VirtualService`, and `spec.gatewayConfig` or controller Gateway flags for `GatewayAPI`. For GatewayAPI, `status.accessUrl` is written only after the HTTPRoute is accepted and its backend is resolved.

How other legacy `spec` fields behave on the backend path:

| Field | Effective on backend path? | Notes |
|---|---|---|
| `exposureMode` | Yes | NodePort by default; see above |
| `ttlSecondsAfterStarted` | Yes | Counted from `lastScheduleTime`. On expiry, bridge and routes are cleaned up; the sandbox is not |
| `cleanup` | Yes | Used with TTL: if `true`, the CloudShell CR is deleted on expiry; if `false`, phase becomes `Complete` |
| `image` | Ignored | Bridge Pods use the controller's `--bridge-image` |
| `commandAction` | Ignored | The process started is determined by the backend adapter (CubeSandbox uses `shell`) |
| `secretRef` | Ignored | Only used by legacy to mount kubeconfig into workers |
| `once`, `urlArg`, `env`, `ttydClientOptions` | Ignored | Apply only to legacy worker/ttyd |

#### 3.2 Sessions, reconnects, and bridge Pod lifecycle

- **`Ready` does not mean the target sandbox is healthy.** The controller writes `cloudtty.io/BackendReady=True` and `status.phase: Ready` once the bridge Pod object exists and route creation succeeds. At that point the bridge Pod may still be pulling its image or Pending, and has not contacted the sandbox yet. Actual sandbox health checks (`Ready`) and session creation (`Open`) happen when a browser opens a WebSocket.
- **One CloudShell maps to one session and at most one active browser connection.** When a second window connects, it takes over by closing the first connection rather than opening an independent shell session.
- **Browser reconnects are handled in bridge memory, independent of backend `Attach`:**
  - After a browser disconnects, the bridge keeps the backend session open for **60 seconds** by default (grace period, tunable via `BRIDGE_GRACE_PERIOD`). Reconnecting within that window reuses the same backend shell process.
  - Output produced while disconnected is buffered in bridge memory (default limit 1 MiB, tunable via `BRIDGE_BUFFER_LIMIT`). If that limit is exceeded, the oldest bytes are dropped and a `[output truncated while disconnected]` notice is shown on reconnect.
  - On takeover or reconnect with an empty offline buffer, the bridge replays a rolling snapshot of recent output (up to 32 KiB). It does not restore full terminal scrollback.
  - **If nobody reconnects before grace expiry, or the user runs `exit` in the shell:** the session is closed (the CubeSandbox adapter kills the shell process it started). The next browser connection starts a brand-new shell, not the previous process.
- **A recreated bridge Pod cannot restore old sessions.** Session state lives in bridge process memory. Whether the original process can be recovered after a bridge restart depends on the adapter's `Attach` support; CubeSandbox reports `Attach=false`, so a recreated bridge opens a new shell.
- **Bridge Pod containers do not restart automatically.** Bridge Pods have `RestartPolicy: Never`. When the container exits, the Pod goes to `Failed` (or `Succeeded` on exit code 0) and must be deleted manually so the controller recreates it. Fix image/config problems before deleting it.
- **Editing `backend.config` does not update an existing bridge Pod.** Connection settings are injected at Pod creation via the `CLOUDSHELL_BACKEND_CONFIG` env var. The controller leaves an existing bridge Pod untouched and never rolls it on config changes. After editing `backend.config` on the CR (or `CUBESANDBOX_SHELL` on the controller), delete the old bridge Pod or recreate the CloudShell for changes to take effect:

  ```bash
  kubectl -n default delete pod cloudshell-bridge-sandbox-demo
  ```

  As long as the CloudShell CR still exists, the controller recreates the bridge Pod from the latest CR. Any in-memory session on the old Pod is lost.

- **Deployment-level environment variables passed through to bridge Pods.** The controller copies only these env vars from its own environment into newly created bridge Pods:
  - Bridge tuning: `BRIDGE_BUFFER_LIMIT`, `BRIDGE_GRACE_PERIOD`, `BRIDGE_HEARTBEAT_INTERVAL`, `BRIDGE_PONG_TIMEOUT` (`BRIDGE_PONG_TIMEOUT` is kept only for config compatibility and is not an idle disconnect timeout)
  - Default CubeSandbox shell: `CUBESANDBOX_SHELL`

  The current Helm chart does not expose values for these env vars; set them manually on the controller Deployment if needed. Other `CUBESANDBOX_*` variables are not passed through by the controller; put connection settings in `backend.config`.

#### 3.3 Access control and security boundary

- **The bridge currently has no built-in user authentication.** `/token` always returns an empty token and WebSocket auth frames are ignored. In other words: **anyone who can reach `accessUrl` over the network can run commands inside the target sandbox.**
- Do not expose the NodePort to untrusted networks or the public internet. Restrict reachability with network isolation, security groups/firewall rules, controlled internal entry points, or an authenticating front proxy. Terminal user authentication is the caller's responsibility.
- A backend `token` setting (such as the CubeSandbox traffic token) authenticates the **bridge to the sandbox/proxy**; it is not a password for users logging in to the web terminal.

---

## Part II: Using CubeSandbox

> This chapter applies to `spec.backend.type: cubesandbox`. When another sandbox is added, give it its own chapter following the structure of sections 4–8.

### 4. Integration and Prerequisites

#### 4.1 CubeSandbox connection flow

The CubeSandbox adapter speaks HTTP/Connect-RPC directly to `envd` (`process.Process`) inside the sandbox; it uses neither ttyd nor kubectl exec:

```text
Browser
  └─ WebSocket → cloudshell-bridge Pod
                   └─ HTTP / Connect-RPC → cube-proxy (or direct envd address)
                                               └─ envd → PTY shell in the sandbox
```

The adapter never creates, pauses, resumes, or deletes CubeSandbox instances. The target sandbox must already exist and be available.

#### 4.2 Information to prepare

1. **`sandboxID`**: ID of the target CubeSandbox instance (from the Cube console or CLI).
2. **`endpoint`**: cube-proxy address reachable from bridge Pods (or a direct envd `host:port` address; `sandboxID` can be omitted in direct mode).
   - `http://cube-proxy.cube-system.svc:80` in the examples is illustrative. Check the actual Service name, namespace, and port in your cluster:

     ```bash
     kubectl get svc -A | grep cube-proxy
     ```

3. **envd port (`envdPort`)**: defaults to `49983`. In cube-proxy mode the adapter sets `Host: <envdPort>-<sandboxID>.cube-proxy` and cube-proxy uses it to route to the right sandbox's envd. Confirm your cube-proxy uses this Host routing format.
4. **Traffic token (`token`)**: required if Restrict Public Access is enabled on the sandbox; leave empty otherwise.
5. **Network reachability**: the namespace running bridge Pods must be able to reach `endpoint` (check NetworkPolicies).

Verify envd `/health` through cube-proxy from inside the cluster (running curl against a cluster Service DNS name on your laptop usually fails, so use a temporary Pod):

```bash
export CUBE_ENDPOINT="http://cube-proxy.cube-system.svc:80"
export SANDBOX_ID="replace-with-sandbox-id"

kubectl run cube-envd-health --rm -i --restart=Never \
  --image=curlimages/curl:8.10.1 -- \
  curl -sS -i "${CUBE_ENDPOINT}/health" \
  -H "Host: 49983-${SANDBOX_ID}.cube-proxy"
```

If Restrict Public Access is enabled, include the token header:

```bash
export TRAFFIC_TOKEN="replace-with-traffic-token"

kubectl run cube-envd-health --rm -i --restart=Never \
  --image=curlimages/curl:8.10.1 -- \
  curl -sS -i "${CUBE_ENDPOINT}/health" \
  -H "Host: 49983-${SANDBOX_ID}.cube-proxy" \
  -H "e2b-traffic-access-token: ${TRAFFIC_TOKEN}"
```

How to read the result:

- `200` or `204`: endpoint, Host routing, token (if any), and envd are basically healthy.
- `403`: token missing or wrong. A `403` without a token header confirms access restriction is enabled.
- `400`: cube-proxy does not accept the Host route format (check that the `<port>-` prefix is present).
- Timeout or connection refused: check Service DNS, port, NetworkPolicy, and whether the sandbox still exists. If your offline cluster cannot pull `curlimages/curl`, substitute an internal image containing curl via `--image`.

---

### 5. Quick Start

#### 5.1 Create a CloudShell

Replace `<sandbox-id>` with a real `sandboxID` and save as `cloudshell-cubesandbox.yaml`:

```yaml
apiVersion: cloudshell.cloudtty.io/v1alpha1
kind: CloudShell
metadata:
  name: cubesandbox-demo
  namespace: default
spec:
  backend:
    type: cubesandbox
    config:
      endpoint: "http://cube-proxy.cube-system.svc:80"
      sandboxID: "<sandbox-id>"
      shell: "/bin/bash"
      # Uncomment and fill in if Restrict Public Access is enabled on the sandbox
      # token: "replace-with-traffic-token"
      # Set only when envd port differs from 49983:
      # envdPort: "49983"
  exposureMode: NodePort
```

Explicitly setting `shell: "/bin/bash"` is recommended. Without it, `/bin/sh` is used by default and can inherit `SIG_IGN` in some images, causing Ctrl-C to echo `^C` without interrupting foreground processes (see section 6).

Apply and watch status:

```bash
kubectl apply -f cloudshell-cubesandbox.yaml
kubectl -n default get cloudshell cubesandbox-demo -w
```

Once `STATUS` (`status.phase`) becomes `Ready`, press Ctrl-C to stop local `kubectl -w` (this only stops watching; it does not touch the remote shell).

#### 5.2 Get and open the access URL

```bash
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.accessUrl}{"\n"}'
```

NodePort mode returns `<node-ip>:<node-port>` (without `http://`). Open this URL in your browser:

```text
http://<address-from-previous-step>
```

> Note: in NodePort mode the IP in `accessUrl` comes from a Ready node labeled `node-role.kubernetes.io/master` or `node-role.kubernetes.io/control-plane` (ExternalIP preferred). If `accessUrl` is empty or controller logs show `no nodes found with the master node labels`, check control-plane node labels.

#### 5.3 Verify created resources

```bash
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo -o wide
kubectl -n default get svc cloudshell-cubesandbox-demo -o wide
kubectl -n default get endpoints cloudshell-cubesandbox-demo
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.phase}{"\n"}{.status.conditions}{"\n"}'
```

Expected:

- A Pod named `cloudshell-bridge-cubesandbox-demo` (not `cloudshell-worker-*`) reaching `Running` with `READY` `1/1`.
- Service `cloudshell-cubesandbox-demo` of type `NodePort` on port `7681`, with endpoints pointing to the bridge Pod IP.
- `spec.backend` preserved on the CR, `status.phase` equal to `Ready`, and `status.conditions` containing `type: cloudtty.io/BackendReady, status: "True"`.

---

### 6. CubeSandbox Configuration Reference

`spec.backend.config` supports these keys (all values are strings):

| Key | Required | Default | Description |
|---|---|---|---|
| `endpoint` | Yes (when configured in CR) | None | Base URL of cube-proxy or envd. Supports `http://` and `https://`; a bare `host:port` gets `http://` prepended |
| `sandboxID` | Yes when using cube-proxy | None | CubeSandbox instance ID used to build `Host: <envdPort>-<sandboxID>.cube-proxy`. Can be omitted when `endpoint` points directly at envd `host:port` (in which case no proxy Host header is set) |
| `shell` | No | `CUBESANDBOX_SHELL` → `/bin/sh` | Shell executable started inside the sandbox, e.g. `/bin/bash` |
| `token` | No | Empty | Traffic token for Restrict Public Access. When set, the adapter sends both `e2b-traffic-access-token` and `cube-traffic-access-token` on health checks, unary RPCs, and streaming RPCs |
| `envdPort` | No | `"49983"` | envd port used in the cube-proxy Host header |

#### 6.1 Choosing `endpoint`

`endpoint` determines where the bridge Pod opens TCP/HTTP connections; `sandboxID` determines which sandbox cube-proxy routes to. They are independent.

Because bridge Pods run inside the cluster, prefer a Service DNS address. ClusterIP works too as long as it is reachable. Use a NodePort or external address only when bridge Pods run outside the target cluster and can reach cube-proxy through it.

#### 6.2 `shell` precedence and Ctrl-C

`shell` is resolved in this order of precedence:

1. `backend.config.shell` in the CR
2. `CUBESANDBOX_SHELL` in the bridge Pod environment (copied by the controller from its own environment into newly created bridge Pods)
3. The adapter's built-in default `/bin/sh`

In some base images `/bin/sh` inherits `SIG_IGN` (ignoring SIGINT), so Ctrl-C only echoes `^C` and foreground commands such as `sleep 100` keep running. `/bin/bash` reinstalls a SIGINT handler on startup, which is why setting it explicitly is recommended.

#### 6.3 Credential injection limitations

- `token` is currently a plain string field; the CRD has **no Secret reference mechanism**. It appears in the CloudShell CR (`.spec.backend.config.token`) and as part of the JSON in bridge Pod env `CLOUDSHELL_BACKEND_CONFIG`. Anyone with RBAC permission to `get` either resource can read it.
- Never commit a real token to Git. Render and apply CRs through a controlled deployment pipeline, or restrict RBAC read access to CRs and bridge Pods, until Secret reference support is added.

---

### 7. CubeSandbox Capabilities and Verification

#### 7.1 Capability matrix

After the WebSocket connection is established and before opening a session, the bridge queries the adapter's `Capabilities` and sends them to the frontend. This table lists **native CubeSandbox adapter capabilities** (bridge memory reconnect/replay is separate; see section 3.2):

| Capability | Supported | Notes |
|---|---|---|
| Native PTY | Yes | Allocates a PTY inside the sandbox and starts an interactive shell |
| Live resize | Yes | Browser resize calls envd `Update` and triggers `SIGWINCH` |
| Out-of-band signals | `TERM`, `KILL` | Only these two are accepted by envd `SendSignal`; out-of-band `SIGINT`/`SIGHUP` are unsupported |
| Ctrl-C (`SIGINT`) | Via PTY input | Sent as byte `\x03` into the PTY rather than an out-of-band signal; depends on the shell installing a SIGINT handler (use `/bin/bash`) |
| `Attach` (recover process across bridge restart) | No | A recreated bridge cannot resume the stream for the old pid and opens a new shell |
| `Replay` (adapter-persisted replay) | No | The adapter does not persist output. Replay seen on page refresh/takeover comes from bridge memory |
| `Teardown` (helper cleanup) | No (no-op) | The adapter installs no helper files or persistent helper processes in the sandbox and never deletes the sandbox itself |

#### 7.2 Verification checklist

After opening the browser page, check the following:

| Item | Action and expected result |
|---|---|
| Initial prompt | Shell prompt from the sandbox appears, with no `bridge: ...` error |
| Command execution | `echo hello` prints `hello` after Enter; `pwd` and `hostname` run inside the target sandbox |
| Ctrl-C | Run `sleep 100` and press Ctrl-C; it returns immediately to the prompt |
| Live resize | Run `tput cols`, resize the browser window, then run `tput cols` again; the column count changes |
| Idle survival | Leave the page idle for several minutes (default heartbeat interval is 25s); connection stays open |
| Refresh keeps session | Run `export CLOUDTTY_PROBE=alive`, refresh within 60s (default grace period), then run `echo $CLOUDTTY_PROBE`; it still prints `alive` |
| Two-window takeover | Open a second window with the same URL: the first window's connection closes (expected), and the second shows recent output and works |

If you suspect the CR fell back to legacy, **do not judge by page appearance**. Confirm that `cloudshell-bridge-cubesandbox-demo` exists and that the Service endpoints point to its Pod IP.

---

### 8. Troubleshooting and Cleanup

#### 8.1 CR is `Ready`, but the page cannot connect or shows `bridge: ...`

Start with three checks:

```bash
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo -o wide
kubectl -n default describe pod cloudshell-bridge-cubesandbox-demo
kubectl -n default get endpoints cloudshell-cubesandbox-demo
```

- **Bridge Pod is not `Running` or `READY` is not `1/1`**: `describe` will show issues such as `ImagePullBackOff` or immediate process exit. `BackendReady=True` on the CR does not mean the bridge container is ready.
- **Bridge Pod is healthy, but the page shows `bridge: ...`**: that text is the specific failure sent by the bridge to the browser (it may not appear in container logs):
  - `envd health status 403`: cube-proxy rejected the request. Check whether Restrict Public Access is enabled and whether `token` is set and valid. Delete the bridge Pod after changing `token` so it takes effect.
  - `envd health: Get ...` (timeout, connection refused, no such host): `endpoint` is unreachable. Test from an in-cluster temporary curl Pod (section 4.2) and verify that `sandboxID` has not been reclaimed.
  - `Start stream status ...` or `Start first frame ...`: health check succeeded but starting the shell failed. A common cause is that `shell` (e.g. `/bin/bash`) does not exist in the sandbox image. Try `/bin/sh` first, or use a shell path present in the image.
- Bridge logs for additional context:

  ```bash
  kubectl -n default logs cloudshell-bridge-cubesandbox-demo
  ```

#### 8.2 `spec.backend` disappears, no bridge Pod exists, or a worker Pod was used

The CR took the legacy path. Check in order:

```bash
# 1. Whether the CRD includes the backend field
kubectl get crd cloudshells.cloudshell.cloudtty.io -o json \
  | jq '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties | has("backend")'

# 2. Whether spec.backend is still stored by the API server
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.spec.backend}{"\n"}'

# 3. Controller Deployment image and --bridge-image flag
kubectl -n cloudtty-system get deploy -o yaml \
  | grep -E 'image:|bridge-image'
```

How to fix:

- Step 1 returns `false`: the CRD was overwritten by an older manifest or chart. Reapply the updated CRD (section 2.3), then **delete and recreate the CloudShell CR** (an existing CR whose `backend` was already pruned does not get that field back automatically).
- Step 1 is `true` but step 2 is empty: the old CR was created under the wrong CRD schema. Run `kubectl apply -f cloudshell-cubesandbox.yaml` to write `backend` again and verify `spec.backend` is preserved.
- If both an older stock controller and a fork controller run in the cluster, make sure the stock controller is not also reconciling the same CloudShell.

#### 8.3 Editing CR config (`token`, `shell`, `endpoint`) has no effect

This is expected because bridge Pods are not rolled on config changes (section 3.2). Delete the bridge Pod so the controller recreates it with the new CR values; you do not need to delete the CloudShell CR:

```bash
kubectl -n default delete pod cloudshell-bridge-cubesandbox-demo
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo \
  -o jsonpath='{.spec.containers[0].env}{"\n"}' | grep CLOUDSHELL_BACKEND_CONFIG
```

Once the new Pod's `CLOUDSHELL_BACKEND_CONFIG` contains the updated config, refresh the browser page.

#### 8.4 Ctrl-C does not work (only echoes `^C`)

Set `backend.config.shell` to `/bin/bash`, then delete the bridge Pod and reopen the page. Do not rely on the default `/bin/sh`.

#### 8.5 New window is blank, old window closes, or shell state is lost after reconnecting

- **Old window disconnects suddenly**: opening a second window triggers takeover and closes the old one. Only one active connection is allowed at a time.
- **New window is blank**: the bridge replays an in-memory offline buffer or a recent 32 KiB output snapshot, not full terminal screen state. Press Enter once to make the shell print a fresh prompt. Output older than the buffer capacity is not retained.
- **Environment variables are gone after more than 60s away or after `exit`**: the old session ended and a new shell was started (section 3.2). To keep a disconnected session alive longer, increase `BRIDGE_GRACE_PERIOD` on the controller Deployment env and recreate the bridge Pod; you must also ensure the bridge Pod itself does not exit.
- **Session lost after deleting/recreating the bridge Pod**: CubeSandbox has `Attach=false` and cannot resume the old process; a new shell is opened.

#### 8.6 Bridge Pod is in `Failed` and does not recover by itself

Bridge Pods use `RestartPolicy: Never`, so an exited process is not restarted automatically. Use `kubectl describe pod` and `kubectl logs` to find the cause (image, config format, runtime error), fix the controller/bridge image or configuration, and delete the failed Pod so the controller recreates it.

#### 8.7 Cleanup

Delete the sample CloudShell:

```bash
kubectl -n default delete cloudshell cubesandbox-demo
# Or using the YAML file you saved:
# kubectl delete -f cloudshell-cubesandbox.yaml
```

This removes the bridge Pod and access route (the Service is garbage-collected via its ownerReference), **but does not delete the CubeSandbox instance**. If the sandbox itself is no longer needed, clean it up separately in the Cube console or CLI to avoid continued resource usage.

---

## Related Documents

- [Design Proposal: Generic Exec Access to Sandboxes](kep-cloudtty-sandbox-exec.md): overall architecture, session contract, capability model, and roadmap
- [Sandbox Backend Abstraction Design](sandbox-backend-abstraction-design.md): `SandboxBackend` / `TerminalSession` interfaces and internal bridge design

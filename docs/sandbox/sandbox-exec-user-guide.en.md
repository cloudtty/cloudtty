# cloudtty Sandbox Exec User Guide

## 1. Overview

cloudtty supports **exec into an existing sandbox from a web browser**. After you create a `CloudShell` CR and specify `spec.backend`, cloudtty connects the browser terminal directly to a shell inside the target sandbox.

cloudtty only establishes the terminal channel and access route; it **does not create, pause, or delete sandboxes**. Sandbox creation, TTL, suspension, and reclamation are handled by the sandbox platform.

| Path | CR config | Use case |
|---|---|---|
| Standard CloudShell | `spec.backend` unset | Exec into a Kubernetes container |
| Sandbox exec | `spec.backend` set | Exec into an existing sandbox instance |

The browser UI is identical to standard CloudShell; users do not need to tell the two apart. Currently supported backends:

| `backend.type` | Platform |
|---|---|
| `cubesandbox` | CubeSandbox |

---

## 2. Installation

### 2.1 Version

This feature is available on the `main` branch and has not yet been included in a formal release. CI automatically builds and pushes `cloudshell-operator:latest` and `cloudtty-bridge:latest` under `ghcr.io/cloudtty`. Use `latest` when installing; **you do not need to build images yourself**.

### 2.2 First-time installation

```bash
helm install cloudtty ./charts/cloudtty \
  --namespace cloudtty-system --create-namespace \
  --set image.tag=latest
```

If your cluster cannot reach `ghcr.io`, additionally set `image.registry` and `bridge.image.registry` to point to an internal image registry.

### 2.3 Upgrading an existing cloudtty

When an older version of cloudtty is already installed, Helm upgrade does not apply the CRD synchronously (the chart applies it via a post-upgrade hook in the background). Apply the new CRD manually first, then upgrade the controller:

```bash
kubectl apply --server-side \
  -f charts/cloudtty/_crds/cloudshell.cloudtty.io_cloudshells.yaml \
  --force-conflicts
```

Then run the upgrade with the original release name, namespace, and business values, overriding only the image tag:

```bash
helm upgrade cloudtty ./charts/cloudtty \
  --namespace cloudtty-system \
  --set image.tag=latest
```

---

## 3. Generic CR and Behavioral Conventions

### 3.1 CR skeleton and fields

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
| `spec.backend.type` | Yes | Backend type; currently `cubesandbox` |
| `spec.backend.config` | Depends on backend | Backend-specific string key-value pairs; see the corresponding backend chapter |
| `spec.exposureMode` | No | Access route mode; defaults to `NodePort` |

`ttlSecondsAfterStarted` and `cleanup` still apply: on expiry, the terminal channel and access route are cleaned up, but **the sandbox itself is not deleted**. Standard CloudShell worker/ttyd fields (such as `image` and `commandAction`) do not apply to sandbox exec.

**Supported `exposureMode` values:**

- **NodePort (default)**: accessed via node IP and NodePort; `status.accessUrl` is written as `<node-ip>:<node-port>`.
- **ClusterIP**: in-cluster access only; `status.accessUrl` is written as `cloudshell-bridge-<name>:7681`. You can also reach it locally with `kubectl port-forward service/cloudshell-bridge-<name> 7681`.
- **Ingress**: set `spec.ingressConfig.ingressClassName`; the controller creates the Ingress route.
- **VirtualService**: set `spec.virtualServiceConfig` (including `virtualServiceName`, `namespace`, `gateway`, etc.); the controller creates the Istio VirtualService route.
- **GatewayAPI**: specify the target Gateway via `spec.gatewayConfig` or controller flags; the controller creates the HTTPRoute.

### 3.2 Session behavior

- **One CloudShell maps to one terminal session, with at most one active browser connection at a time.** Opening the same address in a new window takes over the session and closes the old window's connection.
- **Page refresh or a brief disconnect keeps the original session.** After the browser disconnects, reconnecting within 60 seconds by default reattaches to the same shell and replays output produced while offline. If that window is exceeded, or you run `exit` in the shell, opening the page again starts a new shell.
- **After changing `backend.config`, delete and recreate the bridge Pod for the change to take effect**:

  ```bash
  kubectl -n default delete pod cloudshell-bridge-sandbox-demo
  ```

  Recreating the Pod loses the current terminal session, so make sure no important task is running.

### 3.3 Access security

**The bridge itself does not provide user login authentication.** Anyone who can reach `status.accessUrl` over the network can run commands directly inside the target sandbox, with the same privileges as a shell in that sandbox.

Restrict access as follows:

- Do not expose the NodePort to untrusted networks or the public internet; prefer controlled internal entry points.
- Limit sources with NetworkPolicy, security group/firewall allowlists, or an authenticating front proxy.
- End-user authentication and authorization are the responsibility of the upper-level platform; do not rely on the bridge for authentication.

---

## 4. CubeSandbox Quick Start

This chapter applies to `spec.backend.type: cubesandbox`. The CubeSandbox instance you want to connect to must already exist and be available.

### 4.1 Information to prepare

1. **`sandboxID`**: ID of the target CubeSandbox instance (from the Cube platform console or CLI).
2. **`endpoint`**: Service address of cube-proxy inside the cluster, for example `http://cube-proxy.cube-system.svc:80`. Use the actual Service name, namespace, and port in your cluster:

   ```bash
   kubectl get svc -A | grep cube-proxy
   ```

3. **`token` (optional)**: if the Cube platform enables access restriction for this sandbox, fill in the traffic token provided by the platform; otherwise leave it empty.
4. **`shell` (optional)**: shell to start inside the sandbox; defaults to `/bin/sh` and can be set to `/bin/bash` as needed.

### 4.2 Create a CloudShell and connect

Replace `<sandbox-id>` with the real `sandboxID` and save it as `cloudshell-cubesandbox.yaml`:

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
      # If the platform enables access restriction, set the traffic token:
      # token: "replace-with-actual-token"
  exposureMode: NodePort
```

Create the CloudShell and get its access address:

```bash
kubectl apply -f cloudshell-cubesandbox.yaml
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.accessUrl}{"\n"}'
```

In NodePort mode the returned value is `<node-ip>:<node-port>` (without the `http://` prefix). Open `http://<address-from-previous-step>` in your browser to enter the terminal.

For other exposure modes, configure `spec.exposureMode` as described above and obtain the address from `status.accessUrl` in the same way (see [Section 3.1](#31-cr-skeleton-and-fields)).

---

## 5. CubeSandbox Configuration Reference

`spec.backend.config` supports the following keys (all values are strings):

| Key | Required | Default | Description |
|---|---|---|---|
| `endpoint` | Yes | None | Base URL of cube-proxy or envd, must be reachable from the bridge Pod; supports `http://` and `https://`. A bare `host:port` without a scheme gets `http://` prepended automatically |
| `sandboxID` | Yes when using cube-proxy | None | Target CubeSandbox instance ID |
| `shell` | No | `/bin/sh` | Shell executable started inside the sandbox, e.g. `/bin/bash` |
| `token` | No | Empty | Traffic token required when the platform enables access restriction; leave empty otherwise |
| `envdPort` | No | `"49983"` | envd port inside the sandbox; normally no need to change |

---

## 6. Cleanup

Delete the sample CloudShell:

```bash
kubectl -n default delete cloudshell cubesandbox-demo
```

Deletion cleans up the terminal channel and the corresponding access route; **the CubeSandbox instance is not deleted**.

---

## Related Documents

- [Design Proposal: Generic Exec Access to Sandboxes (#747)](https://github.com/cloudtty/cloudtty/issues/747): overall architecture, session contract, and capability model
- [Implement CubeSandbox backend adapter and bridge (#757)](https://github.com/cloudtty/cloudtty/issues/757): CubeSandbox implementation scope and acceptance criteria

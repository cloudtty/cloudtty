# cloudtty Sandbox Exec 使用指南

## 1. 功能概述

cloudtty 支持从浏览器 **exec 进入已有 sandbox**。创建 `CloudShell` CR 并指定 `spec.backend` 后，cloudtty 会把浏览器终端直接接到目标 sandbox 内的 shell。

cloudtty 只负责建立终端通道和访问路由，**不负责创建、暂停或删除 sandbox**。sandbox 的创建、TTL、暂停和回收由对应的 sandbox 平台负责。

| 方式 | CR 写法 | 适用场景 |
|---|---|---|
| 标准 CloudShell | 不设置 `spec.backend` | 进入 Kubernetes 容器 |
| Sandbox exec | 设置 `spec.backend` | 进入已存在的 sandbox 实例 |

浏览器界面与标准 CloudShell 一致，用户无需区分。当前支持的 backend：

| `backend.type` | 对应平台 |
|---|---|
| `cubesandbox` | CubeSandbox |

---

## 2. 安装

### 2.1 版本说明

本功能已在 `main` 分支提供，尚未发布正式版本。CI 会自动构建并推送 `ghcr.io/cloudtty` 下的 `cloudshell-operator:latest` 和 `cloudtty-bridge:latest`，安装时使用 `latest` 即可，**无需自行构建镜像**。

### 2.2 首次安装

```bash
helm install cloudtty ./charts/cloudtty \
  --namespace cloudtty-system --create-namespace \
  --set image.tag=latest
```

如果集群无法访问 `ghcr.io`，可额外指定 `image.registry`、`bridge.image.registry` 指向内部镜像仓库。

### 2.3 已有 cloudtty 的升级

集群中已安装旧版 cloudtty 时，Helm 升级不会同步更新 CRD（chart 通过 post-upgrade hook 异步应用），建议先手动应用新版 CRD，再升级 controller：

```bash
kubectl apply --server-side \
  -f charts/cloudtty/_crds/cloudshell.cloudtty.io_cloudshells.yaml \
  --force-conflicts
```

然后复用原来的 release 名称、namespace 和业务 values 执行升级，只覆盖镜像 tag：

```bash
helm upgrade cloudtty ./charts/cloudtty \
  --namespace cloudtty-system \
  --set image.tag=latest
```

---

## 3. 通用 CR 与行为约定

### 3.1 CR 骨架与字段

所有 sandbox backend 共用同一个 `spec.backend` 结构：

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

| 字段 | 必填 | 说明 |
|---|---|---|
| `spec.backend.type` | 是 | backend 类型，当前支持 `cubesandbox` |
| `spec.backend.config` | 视 backend 而定 | backend 专属配置，字符串键值对，见对应 backend 章节 |
| `spec.exposureMode` | 否 | 访问方式，默认 `NodePort` |

`ttlSecondsAfterStarted` 与 `cleanup` 仍然生效：超时后会清理终端通道和访问路由，但**不会删除 sandbox 本身**。标准 CloudShell 的 worker/ttyd 相关字段（如 `image`、`commandAction`）在 sandbox exec 方式下不适用。

**`exposureMode` 支持范围：**

- **NodePort（默认）**：通过节点 IP 和 NodePort 访问，`status.accessUrl` 写入 `<node-ip>:<node-port>`。
- **ClusterIP**：仅集群内访问，`status.accessUrl` 写入 `cloudshell-bridge-<name>:7681`；也可通过 `kubectl port-forward service/cloudshell-bridge-<name> 7681` 从本地访问。
- **Ingress**：需填写 `spec.ingressConfig.ingressClassName`，由 controller 生成 Ingress 路由。
- **VirtualService**：需填写 `spec.virtualServiceConfig`（包括 `virtualServiceName`、`namespace`、`gateway` 等），由 controller 生成 Istio VirtualService 路由。
- **GatewayAPI**：需通过 `spec.gatewayConfig` 或 controller 参数指定目标 Gateway，由 controller 生成 HTTPRoute 路由。

### 3.2 会话行为

- **一个 CloudShell 对应一个终端会话，同一时间只允许一个活动浏览器连接。** 新窗口打开同一地址时会接管旧窗口，旧窗口连接被关闭。
- **页面刷新或短暂断线会保留原会话。** 浏览器断开后，默认 60 秒内重连会接回同一个 shell，并回放离线期间的输出；超过该时间或在 shell 中主动 `exit`，再打开页面会启动新 shell。
- **修改 `backend.config` 后需删除并重建 bridge Pod 才会生效**：

  ```bash
  kubectl -n default delete pod cloudshell-bridge-sandbox-demo
  ```

  重建会丢失当前终端会话，请确认没有正在执行的重要任务。

### 3.3 访问安全

**bridge 本身不提供用户登录鉴权。** 只要网络能访问到 `status.accessUrl`，就可以直接进入目标 sandbox 执行命令，拥有该 sandbox 内 shell 的同等权限。

请按以下方式约束访问范围：

- 不要把 NodePort 直接暴露到不可信网络或公网，优先通过受控内网入口访问；
- 使用 NetworkPolicy、安全组/防火墙白名单或前置鉴权代理限制来源；
- 终端用户的身份认证与授权由上层平台负责，不要依赖 bridge 做鉴权。

---

## 4. CubeSandbox 快速开始

本章对应 `spec.backend.type: cubesandbox`。要连接的 CubeSandbox 实例必须已经存在且处于可用状态。

### 4.1 准备信息

1. **`sandboxID`**：目标 CubeSandbox 实例的 ID（通过 Cube 平台控制台或 CLI 获取）。
2. **`endpoint`**：集群内 cube-proxy 的 Service 地址，例如 `http://cube-proxy.cube-system.svc:80`。以集群里实际的 Service 名称、命名空间和端口为准：

   ```bash
   kubectl get svc -A | grep cube-proxy
   ```

3. **`token`（可选）**：如果 Cube 平台对该 sandbox 开启了访问限制，按平台提供的 traffic token 填写；未开启则留空。
4. **`shell`（可选）**：sandbox 内启动的 shell，默认 `/bin/sh`，可按需设为 `/bin/bash`。

### 4.2 创建 CloudShell 并访问

把 `<sandbox-id>` 替换为真实的 `sandboxID`，保存为 `cloudshell-cubesandbox.yaml`：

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
      # 如平台开启了访问限制，填入对应的 traffic token：
      # token: "替换为实际token"
  exposureMode: NodePort
```

创建并获取访问地址：

```bash
kubectl apply -f cloudshell-cubesandbox.yaml
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.accessUrl}{"\n"}'
```

NodePort 模式下返回的是 `<node-ip>:<node-port>`（不带 `http://` 前缀），在浏览器地址栏访问 `http://<上一步返回的地址>` 即可进入终端。

其他暴露方式按 `spec.exposureMode` 配置后，同样从 `status.accessUrl` 获取访问地址（详见[第 3.1 节](#31-cr-骨架与字段)）。

---

## 5. CubeSandbox 配置项参考

`spec.backend.config` 支持以下键（全部是字符串）：

| 配置键 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `endpoint` | 是 | 无 | cube-proxy 或 envd 的 base URL，需填写 bridge Pod 可访问到的地址，支持 `http://`、`https://`；省略 scheme 的 `host:port` 会自动补 `http://` |
| `sandboxID` | 使用 cube-proxy 时必填 | 无 | 目标 CubeSandbox 实例 ID |
| `shell` | 否 | `/bin/sh` | sandbox 内启动的 shell 可执行文件，如 `/bin/bash` |
| `token` | 否 | 空 | 平台开启访问限制时所需的 traffic token，未开启则留空 |
| `envdPort` | 否 | `"49983"` | sandbox 内 envd 的端口，一般无需修改 |


---

## 6. 清理

删除示例 CloudShell：

```bash
kubectl -n default delete cloudshell cubesandbox-demo
```

删除过程会清理终端通道和对应的访问路由，**不会删除 CubeSandbox 实例**。

---

## 相关文档

- [Design Proposal: Generic Exec Access to Sandboxes (#747)](https://github.com/cloudtty/cloudtty/issues/747)：整体架构、会话契约与能力模型
- [Implement CubeSandbox backend adapter and bridge (#757)](https://github.com/cloudtty/cloudtty/issues/757)：CubeSandbox 实现范围与验收标准

# cloudtty Sandbox Exec 使用指南

## 1. 功能概述

cloudtty 支持从浏览器 **exec 进入已有 sandbox**。在 `CloudShell` CR 中设置 `spec.backend` 后，controller 会为该 CloudShell 创建一个专用的 `cloudshell-bridge` Pod；bridge 按 `spec.backend.type` 选择对应的 adapter，把浏览器终端会话接到目标 sandbox 的原生终端接口上。

cloudtty 只负责建立终端通道和访问路由，**不负责创建、暂停或删除 sandbox**。sandbox 的创建、TTL、暂停和回收由对应的 sandbox 平台负责。

两种方式对比：

| 方式 | CR 写法 | 运行方式 | 适用场景 |
|---|---|---|---|
| 标准 CloudShell | 不设置 `spec.backend` | worker Pod 内运行 ttyd，通过 `kubectl exec` 连接目标容器 | 进入 Kubernetes 容器 |
| Sandbox exec | 设置 `spec.backend` | bridge Pod 通过 backend adapter 直连 sandbox 的终端接口 | 进入已存在的 sandbox 实例 |

请求链路：

```text
浏览器
  └─ WebSocket（ttyd 帧协议）→ cloudshell-bridge Pod
                                └─ backend adapter（按 spec.backend.type 选择）
                                                        └─ 目标 sandbox 的终端会话
```

bridge 内嵌的终端页面与标准 CloudShell 相同，用户看到的浏览器界面一致，区别只是页面背后连接的是具体 sandbox，而不是 worker Pod。要确认某条 CloudShell 走的是哪条路径，可查看 CR 是否设置了 `spec.backend`，以及集群中是否存在 `cloudshell-bridge-<name>` Pod。

当前支持的 backend：

| `backend.type` | 对应平台 | 使用说明 |
|---|---|---|
| `cubesandbox` | CubeSandbox | 见[第 4～6 节](#4-cubesandbox-快速开始) |

> controller 与 bridge 还内置了 `echo` 类型，仅用于协议连通性自测，不是面向业务使用的 sandbox backend。

---

## 2. 部署前提与安装

### 2.1 镜像与 CRD

功能合入 main 分支后，CI 会自动构建并推送 `ghcr.io/cloudtty` 下的镜像（controller 为 `cloudshell-operator:latest`，bridge 为 `cloudtty-bridge:latest`）。安装时把 controller 镜像 tag 设为 `latest` 即可，**无需自行构建镜像**。

集群侧需要满足：

- CRD `cloudshells.cloudshell.cloudtty.io` 包含 `spec.backend` 和 `status.conditions`（使用本版本的 Helm chart 安装会自动包含）；
- controller 与 bridge 镜像包含对应的 backend adapter。adapter 编译在 bridge 二进制内，不是独立 sidecar。

`backend.type` 只校验格式，由 controller 在 reconcile 时校验是否受支持。如果填了不支持的类型，CR 会进入 `Failed`，`status.conditions` 中 `cloudtty.io/BackendReady=False`（reason 为 `UnsupportedBackendType`）。

检查集群当前 CRD 是否接受 `spec.backend`：

```bash
kubectl get crd cloudshells.cloudshell.cloudtty.io -o json \
  | jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties | has("backend")'
```

输出 `true` 表示 API Server 会保留 `spec.backend`；返回 `false` 说明 CRD 仍是旧版本，需要先升级 CRD 再创建 CR。

### 2.2 首次安装

```bash
helm install cloudtty ./charts/cloudtty \
  --namespace cloudtty-system --create-namespace \
  --set image.tag=latest
```

chart 默认使用 `ghcr.io/cloudtty/cloudtty-bridge:latest` 作为 bridge 镜像，由 controller 通过 `--bridge-image` 注入到新建的 bridge Pod。若集群无法访问 `ghcr.io`，可额外指定 `image.registry`、`bridge.image.registry` 等参数指向内部镜像仓库。

> bridge Pod 的 `imagePullPolicy` 为 `IfNotPresent`，若节点上缓存过同名 tag 的旧镜像，需先清理缓存或改用不可变 tag，避免拉到旧版本。

### 2.3 已有 cloudtty 的升级

如果集群中已安装 cloudtty，先显式更新 CRD，再升级 controller，避免 chart 的 post-upgrade hook 异步执行导致升级后立即创建 CR 时字段被旧 schema 丢弃：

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

注意：不要再用旧版本 chart 执行 `helm upgrade`，否则可能把 CRD 覆盖回不含 `spec.backend` 的版本。

---

## 3. 通用 CR 与行为约定

### 3.1 CR 骨架与字段语义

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
| `spec.backend.type` | 是 | backend 类型，长度 1–63，仅允许小写字母、数字和 `-`，且以字母或数字开头。有效值由 controller 校验 |
| `spec.backend.config` | 视 backend 而定 | `map[string]string`，所有值都必须是字符串（例如端口写 `"49983"` 而不是数字）。各键由具体 backend 定义，未识别的键会被忽略 |
| `spec.exposureMode` | 否 | 访问方式，默认 `NodePort` |

**`exposureMode` 支持范围：**

- **NodePort（默认）**：创建 `cloudshell-<name>` Service，`status.accessUrl` 写入 `<node-ip>:<node-port>`。
- **ClusterIP**：创建 `cloudshell-bridge-<name>` Service，`status.accessUrl` 写入 `cloudshell-bridge-<name>:7681`。可在集群内通过 Service DNS 或 `kubectl port-forward service/cloudshell-bridge-<name> 7681` 访问。
- **Ingress / VirtualService / GatewayAPI**：controller 会自动创建与 bridge Pod 同名的 `cloudshell-bridge-<name>` ClusterIP Service 并生成对应路由。使用 `Ingress` 需在 `spec.ingressConfig.ingressClassName` 填写 ingressClass；使用 `VirtualService` 需填写 `spec.virtualServiceConfig`；使用 `GatewayAPI` 需通过 `spec.gatewayConfig` 或 controller 参数指定目标 Gateway，GatewayAPI 的 `status.accessUrl` 会在 HTTPRoute 被接受并解析后端后才写入。

其他原有 `spec` 字段在 sandbox exec 方式下的生效情况：

| 字段 | 是否生效 | 说明 |
|---|---|---|
| `exposureMode` | 生效 | 见上 |
| `ttlSecondsAfterStarted` | 生效 | 从首次调度起算 TTL；超时后清理 bridge 和路由，不清理 sandbox |
| `cleanup` | 生效 | 配合 TTL 使用：为 `true` 时超时后删除 CloudShell CR；为 `false` 时把阶段置为 `Complete` |
| `image`、`commandAction`、`secretRef`、`once`、`urlArg`、`env`、`ttydClientOptions` | 忽略 | 这些字段只用于标准 CloudShell 的 worker/ttyd；bridge Pod 使用 controller 的 `--bridge-image`，终端进程由 backend adapter 决定 |

### 3.2 会话与重连

- **CR 显示 `Ready` 不等于终端已连上 sandbox。** `Ready` 只表示 bridge Pod 对象和访问路由已创建；bridge 与 sandbox 的实际连接发生在浏览器打开终端页面时。若页面无法进入 shell，请检查 bridge Pod 是否 `Running` 且 `READY 1/1`。
- **一个 CloudShell 对应一个终端会话，同一时间只允许一个活动浏览器连接。** 新窗口打开同一地址时会接管旧窗口，旧窗口连接被关闭，两个窗口不会并行操作不同的 shell。
- **页面刷新或短暂断线会保留原会话。** 浏览器断开后，bridge 默认在 60 秒内保留后端会话（可通过 `BRIDGE_GRACE_PERIOD` 调整）；在此期间重连会接回同一个 shell，并回放离线期间的输出。超过该时间未重连，或在 shell 中主动 `exit`，再打开页面会启动一个全新的 shell。
- **修改 `backend.config` 后需要重建 bridge Pod。** bridge Pod 的连接配置在创建时注入，controller 不会滚动更新已存在的 bridge Pod。修改配置后删除对应 Pod，controller 会按最新 CR 重建：

  ```bash
  kubectl -n default delete pod cloudshell-bridge-sandbox-demo
  ```

  重建会丢失当前内存中的终端会话；删除前请确认没有正在执行的重要任务。

- **bridge Pod 退出后不会自动重启。** 其 `RestartPolicy` 为 `Never`，容器异常或正常退出后 Pod 进入 `Failed` 或 `Succeeded`，需手动删除该 Pod 让 controller 重建。bridge Pod 重建后不会恢复旧会话，新连接会启动新 shell。

### 3.3 访问控制与安全边界

**bridge 本身不提供用户登录鉴权。** 只要网络能访问到 `status.accessUrl`，就可以直接进入目标 sandbox 执行命令，拥有该 sandbox 内 shell 的同等权限。

因此请按以下方式约束访问范围：

- 不要把 NodePort 直接暴露到不可信网络或公网，优先通过受控内网入口访问；
- 使用 NetworkPolicy、安全组/防火墙白名单或前置鉴权代理限制来源；
- 终端用户的身份认证与授权由上层平台负责，不要依赖 bridge 做鉴权。

另外，`backend.config.token` 一类配置是 **bridge 访问 sandbox 的凭据**，不是浏览器登录终端的密码，两者不要混淆；其存放方式见[第 5.3 节](#53-凭据注入限制)。

---

## 4. CubeSandbox 快速开始

本章对应 `spec.backend.type: cubesandbox`。

### 4.1 连接链路

CubeSandbox adapter 直接通过 HTTP / Connect-RPC 调用 sandbox 内的 `envd`（`process.Process` 服务），不依赖 ttyd 或 `kubectl exec`：

```text
浏览器
  └─ WebSocket → cloudshell-bridge Pod
                   └─ HTTP / Connect-RPC → cube-proxy（或直连 envd 地址）
                                               └─ envd → sandbox 内 PTY shell
```

adapter 不会创建、暂停、恢复或删除 CubeSandbox 实例。要连接的 sandbox 必须已经存在且处于可用状态。

### 4.2 使用前需要准备的信息

1. **`sandboxID`**：目标 CubeSandbox 实例的 ID（通过 Cube 平台控制台或 CLI 获取）。
2. **`endpoint`**：bridge Pod 能访问到的 cube-proxy 地址（也可以是直连 envd 的 `host:port` 地址，直连方式下可不填 `sandboxID`）。
   - 示例中的 `http://cube-proxy.cube-system.svc:80` 是示意地址，请以集群里实际的 Service 名称、命名空间和端口为准：

     ```bash
     kubectl get svc -A | grep cube-proxy
     ```

3. **`envdPort`**：默认 `49983`。cube-proxy 模式下 adapter 会发送 `Host: <envdPort>-<sandboxID>.cube-proxy` 头，由 cube-proxy 据此路由到具体 sandbox 的 envd。请确认你的 cube-proxy 使用这一 Host 路由格式。
4. **流量访问凭据（`token`）**：如果 sandbox 开启了 Restrict Public Access（限制匿名访问），需要该 sandbox 的 `TrafficAccessToken`；未开启则留空。
5. **网络可达性**：运行 bridge Pod 的命名空间到 `endpoint` 之间网络连通（注意检查 NetworkPolicy）。

从集群内验证 cube-proxy 到 envd 的健康检查是否可用（在本地电脑直接 curl 集群内 Service DNS 通常不通，建议用临时 Pod 测试）：

```bash
export CUBE_ENDPOINT="http://cube-proxy.cube-system.svc:80"
export SANDBOX_ID="替换为实际sandboxID"

kubectl run cube-envd-health --rm -i --restart=Never \
  --image=curlimages/curl:8.10.1 -- \
  curl -sS -i "${CUBE_ENDPOINT}/health" \
  -H "Host: 49983-${SANDBOX_ID}.cube-proxy"
```

如果开启了 Restrict Public Access，追加 token 头再测：

```bash
export TRAFFIC_TOKEN="替换为实际token"

kubectl run cube-envd-health --rm -i --restart=Never \
  --image=curlimages/curl:8.10.1 -- \
  curl -sS -i "${CUBE_ENDPOINT}/health" \
  -H "Host: 49983-${SANDBOX_ID}.cube-proxy" \
  -H "e2b-traffic-access-token: ${TRAFFIC_TOKEN}"
```

结果判断：

- `200` 或 `204`：endpoint、Host 路由、token（如有）和 envd 基本可用。
- `403`：token 缺失或错误；如果 curl 没有带 token 且返回 403，说明目标 sandbox 开了访问限制。
- `400`：Host 路由格式不被 cube-proxy 接受（检查是否缺少 `<port>-` 前缀）。
- 连接超时或拒绝：Service DNS、端口、网络策略或 sandbox 存活状态有问题。离线环境无法拉取 `curlimages/curl` 时，把 `--image` 换为内部可用的 curl 镜像。

### 4.3 创建 CloudShell 并访问

把下面的 `<sandbox-id>` 替换为真实的 `sandboxID`，保存为 `cloudshell-cubesandbox.yaml`：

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
      # 如果 sandbox 开启了 Restrict Public Access，取消下一行注释并填入真实 token
      # token: "替换为traffic-token"
      # envd 端口不是默认 49983 时再设置：
      # envdPort: "49983"
  exposureMode: NodePort
```

建议显式配置 `shell: "/bin/bash"`。不配置时默认使用 `/bin/sh`，部分镜像中它会继承 `SIG_IGN`，导致按 Ctrl-C 只回显 `^C` 而不能中断前台进程（见[第 5.2 节](#52-shell-优先级与-ctrl-c)）。

创建并等待状态：

```bash
kubectl apply -f cloudshell-cubesandbox.yaml
kubectl -n default get cloudshell cubesandbox-demo -w
```

看到 `STATUS`（`status.phase`）变为 `Ready` 后按 Ctrl-C 退出 `kubectl -w`（这里的 Ctrl-C 只是退出本地 watch，不影响远端终端）。

获取访问地址：

```bash
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.accessUrl}{"\n"}'
```

NodePort 模式下返回的是 `<node-ip>:<node-port>`（不带 `http://` 前缀），在浏览器地址栏访问 `http://<上一步返回的地址>`。

> NodePort 模式下 `accessUrl` 的 IP 来自带 `node-role.kubernetes.io/master` 或 `node-role.kubernetes.io/control-plane` 标签的就绪节点（优先 ExternalIP）。如果返回空，请检查集群控制平面节点标签。

确认资源状态：

```bash
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo -o wide
kubectl -n default get svc cloudshell-cubesandbox-demo -o wide
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.phase}{"\n"}{.status.conditions}{"\n"}'
```

正常应满足：bridge Pod `cloudshell-bridge-cubesandbox-demo` 进入 `Running` 且 `READY` 为 `1/1`；Service `cloudshell-cubesandbox-demo` 为 `NodePort`；CR 的 `status.phase` 为 `Ready`，`status.conditions` 包含 `type: cloudtty.io/BackendReady, status: "True"`。

---

## 5. CubeSandbox 配置项参考

`spec.backend.config` 支持以下键（全部是字符串）：

| 配置键 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `endpoint` | 是 | 无 | cube-proxy 或 envd 的 base URL。支持 `http://`、`https://`；省略 scheme 的 `host:port` 会自动补 `http://` |
| `sandboxID` | 使用 cube-proxy 时必填 | 无 | CubeSandbox 实例 ID，用于生成 `Host: <envdPort>-<sandboxID>.cube-proxy`。如果 `endpoint` 直连 envd `host:port` 而不经 cube-proxy，可留空（此时不设置该 Host 头） |
| `shell` | 否 | `CUBESANDBOX_SHELL` → `/bin/sh` | sandbox 内启动的 shell 可执行文件，如 `/bin/bash` |
| `token` | 否 | 空 | Restrict Public Access 的 traffic token。非空时，adapter 在健康检查、流式和非流式 RPC 的所有请求上同时发送 `e2b-traffic-access-token` 和 `cube-traffic-access-token` 两个请求头 |
| `envdPort` | 否 | `"49983"` | cube-proxy Host 头中使用的 envd 端口号 |

### 5.1 `endpoint` 怎么选

`endpoint` 决定 bridge Pod 的 TCP/HTTP 连接发往哪里，`sandboxID` 决定 cube-proxy 把请求转给哪个 sandbox，两者相互独立。

bridge Pod 运行在集群内，优先使用 Service DNS 地址；使用 ClusterIP 也可以，只要网络可达。只有 bridge Pod 不在目标集群内、且能通过 NodePort/外部地址访问 cube-proxy 时，才需要使用 NodePort 地址。

### 5.2 `shell` 优先级与 Ctrl-C

`shell` 的解析优先级从高到低为：

1. CR 中的 `backend.config.shell`
2. bridge Pod 的 `CUBESANDBOX_SHELL` 环境变量（由 controller 从自己的环境变量透传给新建的 bridge Pod）
3. adapter 内置默认值 `/bin/sh`

`/bin/sh` 在某些基础镜像中会继承 `SIG_IGN`（忽略 SIGINT），导致终端里按 Ctrl-C 只回显 `^C`，前台命令（如 `sleep 100`）继续运行。`/bin/bash` 启动时会重新安装 SIGINT handler，因此建议显式写 `/bin/bash`。

### 5.3 凭据注入限制

`token` 当前是普通明文字符串字段，CRD **没有 Secret 引用机制**。它既会出现在 CloudShell CR（`.spec.backend.config.token`）中，也会以 JSON 形式出现在 bridge Pod 的环境变量 `CLOUDSHELL_BACKEND_CONFIG` 中；任何有权限 `get` 这两个资源的人都能看到它。

不要把真实 token 提交到 Git。请通过受控部署流水线渲染并下发 CR，或限制 CR / bridge Pod 的 RBAC 读取权限。

---

## 6. CubeSandbox 能力与验证

### 6.1 能力说明

bridge 在打开会话前会查询 adapter 的能力并下发给前端。CubeSandbox adapter 的能力如下（页面刷新、重连回放由 bridge 内存提供，见[第 3.2 节](#32-会话与重连)）：

| 能力 | CubeSandbox 支持 | 说明 |
|---|---|---|
| 真实 PTY | 是 | 在 sandbox 内分配 PTY 并启动交互 shell |
| 实时 resize | 是 | 浏览器窗口尺寸变化通过 envd `Update` RPC 生效并触发 `SIGWINCH` |
| 显式带外信号 | `TERM`、`KILL` | envd `SendSignal` 只支持这两种；不支持带外发送 `SIGINT`/`SIGHUP` |
| Ctrl-C（`SIGINT`） | 通过 PTY 输入实现 | Ctrl-C 作为字节 `\x03` 写入 PTY，不走带外 Signal；依赖 shell 正确安装 SIGINT handler（建议 `/bin/bash`） |
| `Attach`（跨 bridge 重启恢复进程） | 否 | bridge 重建后无法接回原 pid 的流，只能新开 shell |
| `Replay`（adapter 持久回放） | 否 | adapter 本身不做持久化回放；页面刷新/接管看到的回放来自 bridge 内存缓冲 |
| `Teardown`（辅助资源清理） | 否（空操作） | adapter 不在 sandbox 内安装辅助资源，也不删除 sandbox 本身 |

### 6.2 功能验证清单

打开浏览器终端页面后，可按下面几项确认连接质量：

| 验证项 | 操作与预期结果 |
|---|---|
| 首屏 prompt | 出现 sandbox 内 shell 的提示符，无 `bridge: ...` 报错 |
| 命令执行 | 执行 `echo hello` 回车后输出 `hello`；执行 `pwd`、`hostname` 确认环境是目标 sandbox |
| Ctrl-C | 执行 `sleep 100`，按 Ctrl-C 后能立即回到 shell 提示符 |
| 实时 resize | 先执行 `tput cols`，改变浏览器窗口宽度后再次执行 `tput cols`，数值随窗口宽度变化 |
| 静默存活 | 保持页面空闲几分钟（默认心跳间隔为 25 秒）不输入命令，连接不会无故断开 |
| 刷新保持原会话 | 执行 `export CLOUDTTY_PROBE=alive`，在 60 秒内刷新页面，再执行 `echo $CLOUDTTY_PROBE`，输出仍为 `alive` |
| 双窗口接管 | 打开第二个相同地址的窗口：第一个窗口连接被关闭（属预期行为），第二个窗口看到最近的终端画面并可以继续操作 |

---

## 7. 清理

删除示例 CloudShell：

```bash
kubectl -n default delete cloudshell cubesandbox-demo
# 或使用当初保存的 YAML：
# kubectl delete -f cloudshell-cubesandbox.yaml
```

删除过程会清理 bridge Pod 和对应的访问路由，**不会删除 CubeSandbox 实例**。如果 sandbox 本身不再需要，请到 Cube 平台控制台或 CLI 单独清理，避免持续占用资源。

---

## 相关文档

- [Design Proposal: Generic Exec Access to Sandboxes](kep-cloudtty-sandbox-exec.md)：总体架构、会话契约、能力模型和后续规划
- [Sandbox Backend Abstraction Design](sandbox-backend-abstraction-design.md)：`SandboxBackend` / `TerminalSession` 接口与 bridge 内部设计

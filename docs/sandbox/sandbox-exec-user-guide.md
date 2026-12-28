# cloudtty Sandbox Exec 使用指南

> 适用范围：包含 `spec.backend` 字段与对应 sandbox adapter 的 cloudtty 构建版本。自定义资源类型仍为 `CloudShell`（`cloudshell.cloudtty.io/v1alpha1`）。
> 当前已集成的 sandbox backend 为 **CubeSandbox**。后续接入其他 sandbox 时，在第一部分的 backend 列表中增加条目，并在第二部分新增同结构的独立章节即可。
> 设计背景见 [Design Proposal: Generic Exec Access to Sandboxes](kep-cloudtty-sandbox-exec.md)。
> English version: [sandbox-exec-user-guide.en.md](sandbox-exec-user-guide.en.md)

---

## 第一部分：Sandbox Exec 通用能力

### 1. 功能概述

cloudtty 新增了通过浏览器 **exec 进入已有 sandbox** 的能力。用户在 `CloudShell` CR 中设置 `spec.backend` 后，controller 不再借用 worker Pod 和启动 ttyd，而是为该 CloudShell 创建一个专用的 `cloudshell-bridge` Pod。bridge 按 `spec.backend.type` 选择对应的 adapter，把浏览器终端会话接到目标 sandbox 的原生终端接口上。

cloudtty 只负责建立终端通道和访问路由，**不负责创建、暂停或删除 sandbox**。sandbox 的创建、TTL、暂停和回收由对应的 sandbox 平台负责。

两种路径对比：

| 路径 | CR 写法 | 运行方式 | 适用场景 |
|---|---|---|---|
| Legacy（默认） | 不设置 `spec.backend` | worker Pod 内运行 ttyd，通过 `kubectl exec` 连接目标容器 | 原有 CloudShell 行为，保持不变 |
| Sandbox backend | 设置 `spec.backend` | bridge Pod 通过 backend adapter 直连 sandbox 的终端接口 | 进入已存在的 sandbox 实例 |

通用请求链路：

```text
浏览器
  └─ WebSocket（ttyd 帧协议）→ cloudshell-bridge Pod
                                └─ backend adapter（按 spec.backend.type 选择）
                                                        └─ 目标 sandbox 的终端会话
```

bridge 内嵌的终端页面与 legacy 路径相同（同一套 ttyd 前端和 `/ws` WebSocket 接口），用户看到的浏览器界面一致，区别只是页面背后连接的是具体 sandbox，而不是 worker Pod。**因此不能通过“页面长得像 ttyd”判断走了哪条路径**，应检查 bridge Pod 和 CR 的 `spec.backend`。

当前支持的 backend：

| `backend.type` | 对应平台 | 当前状态 | 使用说明 |
|---|---|---|---|
| `cubesandbox` | CubeSandbox | 已集成 | 见下方第二部分「CubeSandbox 使用指南」 |

> 注：controller 与 bridge 还内置了 `echo` 类型，用于协议连通性自测，不是面向业务使用的 sandbox backend。

---

### 2. 通用部署前提

#### 2.1 集群侧必须满足的组件要求

- 集群 CRD `cloudshells.cloudshell.cloudtty.io` 包含 `spec.backend` 和 `status.conditions`。
- controller 镜像包含 backend 分支逻辑（支持 `--bridge-image` 参数），并允许目标 `spec.backend.type`。
- bridge 镜像由包含对应 adapter 的代码构建。adapter 编译在 bridge 二进制内，不是独立 sidecar。

`backend.type` 不在 CRD schema 中做枚举限制（只校验格式），由 controller 在 reconcile 时校验。如果填了 controller 不认识的类型，CR 会进入 `Failed`，`status.conditions` 中 `cloudtty.io/BackendReady=False`（reason 为 `UnsupportedBackendType`）。

检查集群当前 CRD 是否接受 `spec.backend`：

```bash
kubectl get crd cloudshells.cloudshell.cloudtty.io -o json \
  | jq -e '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties | has("backend")'
```

输出 `true` 才表示 API Server 会保留 `spec.backend`。如果创建 CR 后 `spec.backend` 消失，通常是旧 CRD 把字段 prune 掉了（见第 8.2 节）。

#### 2.2 构建并推送镜像

当前 release 镜像（如 chart 默认的 `cloudtty/cloudshell-operator:v0.8.10` 和 `cloudtty/cloudtty-bridge:latest`）不保证包含该功能。请基于包含 backend 代码的分支自行构建并推送到集群可访问的镜像仓库。

在仓库根目录执行（按目标集群架构调整 `--platform`）：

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

在 arm64 Mac 上构建 CubeSandbox bridge 时如果遇到 Docker QEMU 交叉构建问题，也可以直接使用仓库自带的宿主机交叉编译脚本：

```bash
export IMAGE="registry.example.com/cloudtty/cloudtty-bridge:sandbox-v1"
./docker/bridge/build-cubesandbox.sh
docker push "${IMAGE}"
```

建议使用不可变 tag（如 commit SHA 或版本号），不要依赖 `latest`：bridge Pod 的 `imagePullPolicy` 固定为 `IfNotPresent`，节点上缓存过同名 tag 时可能不会拉取新镜像。

#### 2.3 应用 CRD 并升级 Helm Release

先显式应用包含 `backend` 的 CRD，再升级 controller，避免直接建 CR 时字段被旧 schema 丢弃：

```bash
kubectl apply --server-side \
  -f charts/cloudtty/_crds/cloudshell.cloudtty.io_cloudshells.yaml \
  --force-conflicts
```

使用 chart 升级或安装 controller：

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

如果已有同名 release，请复用原来的 release 名称、namespace 以及其他业务 values，不要覆盖掉原有配置。

注意事项：

- chart 的 `installCRDs: true` 默认开启，但它通过 Helm **post-install/post-upgrade hook** 异步执行 `kubectl apply`。上面手动执行一次 CRD apply，可以消除升级后立即创建 CR 时的时序竞争。
- 之后再执行旧版本 chart 的 `helm upgrade` 可能会把 CRD 覆盖回不含 `spec.backend` 的版本。
- bridge Pod 使用的镜像来自 controller 的 `--bridge-image`（由 Helm 的 `bridge.image.*` 生成）；如果 bridge Pod 已存在，改 Helm 的 bridge 镜像不会自动更新已存在的 bridge Pod（见第 3.2 节）。

---

### 3. 通用 CR 与行为约定

#### 3.1 公共 CR 骨架与字段语义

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
| `spec.exposureMode` | 否 | 访问方式。默认（空值或 `NodePort`）走 NodePort，其余模式见下方说明 |

**`exposureMode` 支持范围：**

- **NodePort（默认）**：创建名为 `cloudshell-<name>` 的 Service，selector 指向本 CloudShell 的 bridge Pod，`status.accessUrl` 写入 `<node-ip>:<node-port>`。
- **ClusterIP**：创建名为 `cloudshell-bridge-<name>` 的 ClusterIP Service（selector 指向 bridge Pod），`status.accessUrl` 写入 `cloudshell-bridge-<name>:7681`。可在集群内通过 Service DNS 或 `kubectl port-forward service/cloudshell-bridge-<name> 7681` 访问。
- **Ingress / VirtualService / GatewayAPI**：复用 legacy 路由函数，后端指向与 bridge Pod 同名的 `cloudshell-bridge-<name>` ClusterIP Service（由 controller 自动创建）。配置要求与 legacy 路径一致：`Ingress` 需在 `spec.ingressConfig.ingressClassName` 填写 ingressClass（留空会被 Kubernetes API 拒绝），`VirtualService` 需填写 `spec.virtualServiceConfig`，`GatewayAPI` 需通过 `spec.gatewayConfig` 或 controller 的 Gateway 参数指定目标 Gateway；GatewayAPI 的 `status.accessUrl` 会在 HTTPRoute 被接受并解析后端后才写入。

其他 legacy `spec` 字段在 backend 路径下的生效情况：

| 字段 | backend 路径下是否生效 | 说明 |
|---|---|---|
| `exposureMode` | 生效 | 默认 NodePort，其余模式见上 |
| `ttlSecondsAfterStarted` | 生效 | 从首次 `lastScheduleTime` 起算 TTL；超时后清理 bridge 和路由，不清理 sandbox |
| `cleanup` | 生效 | 配合 TTL 使用：为 `true` 时超时后删除 CloudShell CR；为 `false` 时把阶段置为 `Complete` |
| `image` | 忽略 | bridge Pod 使用 controller 的 `--bridge-image` |
| `commandAction` | 忽略 | 启动进程由 backend adapter 决定（CubeSandbox 使用 `shell` 配置） |
| `secretRef` | 忽略 | legacy 用于给 worker 挂载 kubeconfig，不参与 sandbox 连接 |
| `once`、`urlArg`、`env`、`ttydClientOptions` | 忽略 | 均只作用于 legacy worker/ttyd |

#### 3.2 通用会话、重连与 Pod 生命周期

- **`Ready` 不等于目标 sandbox 健康。** controller 只要成功确保 bridge Pod 对象存在并创建访问路由，就会写入 `cloudtty.io/BackendReady=True` 并把 `status.phase` 设为 `Ready`。此时 bridge Pod 可能还在拉取镜像或处于 Pending，bridge 也还没有连接 sandbox。真正的 sandbox 健康检查（`Ready`）和会话建立（`Open`）发生在浏览器建立 WebSocket 连接时。
- **一个 CloudShell 对应一个会话，同一时间只允许一个活动浏览器连接。** 新窗口连接进来时会接管（takeover）旧连接并关闭旧窗口，而不是另起一个并行 shell 会话。
- **浏览器重连由 bridge 内存负责，不依赖 backend 的 `Attach` 能力：**
  - 浏览器断开后，bridge 默认保留后端会话 **60 秒**（grace period，可由 `BRIDGE_GRACE_PERIOD` 调整）。在 grace period 内重新连接，会复用同一个后端 shell 进程。
  - 离线期间产生的输出保存在 bridge 内存缓冲区中（默认上限 1 MiB，可由 `BRIDGE_BUFFER_LIMIT` 调整）；超出上限会丢弃最旧内容并在重连时显示 `[output truncated while disconnected]` 提示。
  - 接管（takeover）或离线缓冲为空时重连，bridge 会回放最近输出的滚动快照（最多 32 KiB）来恢复画面，但不保证恢复完整的终端滚动历史。
  - **超过 grace period 未重连，或用户在 shell 中主动 `exit`：** 会话会被关闭（CubeSandbox adapter 会结束它创建的 shell 进程），后续浏览器再连接时会打开一个全新的 shell，而不是原来的进程。
- **bridge Pod 重建后不能恢复旧会话。** 会话状态只保存在 bridge 进程内存中。是否能在 bridge 重启后找回原进程取决于 adapter 是否实现 `Attach`；CubeSandbox 当前 `Attach=false`，bridge Pod 重建后会启动新 shell。
- **bridge Pod 容器退出后不会自动重启。** bridge Pod 的 `RestartPolicy` 固定为 `Never`。容器退出后 Pod 会进入 `Failed`（正常退出码 0 则为 `Succeeded`），需要手动删除该 Pod 让 controller 重建。删除前请先确认镜像和配置已修正。
- **修改 `backend.config` 不会自动应用到已存在的 bridge Pod。** bridge Pod 的连接配置来自创建时注入的环境变量 `CLOUDSHELL_BACKEND_CONFIG`；controller 发现已有 bridge Pod 会直接复用，不会滚动更新。因此修改 CR 的 `backend.config`（或修改 controller 的 `CUBESANDBOX_SHELL`）后，必须删除旧 bridge Pod 或重建 CloudShell 才会生效：

  ```bash
  kubectl -n default delete pod cloudshell-bridge-sandbox-demo
  ```

  只要 CloudShell CR 还在，controller 会按最新 CR 配置重新创建 bridge Pod；旧 Pod 上的内存会话会随之丢失。

- **部署级环境变量透传白名单。** controller 只会把自己的以下环境变量复制到新创建的 bridge Pod：
  - bridge 行为参数：`BRIDGE_BUFFER_LIMIT`、`BRIDGE_GRACE_PERIOD`、`BRIDGE_HEARTBEAT_INTERVAL`、`BRIDGE_PONG_TIMEOUT`（其中 `BRIDGE_PONG_TIMEOUT` 当前仅保留兼容，不作为空闲断开超时）
  - CubeSandbox 默认 shell：`CUBESANDBOX_SHELL`

  当前 Helm chart 没有暴露这些 env 的 values 字段，如需配置需手动加到 controller Deployment。其余 `CUBESANDBOX_*` 变量不会由 controller 透传，连接参数应写在 CR 的 `backend.config` 中。

#### 3.3 访问控制与安全边界

- **bridge 当前没有内建的用户登录认证。** `/token` 接口固定返回空 token，WebSocket 的认证帧也不会被校验。也就是说：**任何能够网络访问到 `accessUrl` 的人，都可以直接在目标 sandbox 内执行命令。**
- 不要把 NodePort 暴露到不可信网络或公网。请通过集群网络隔离、安全组/防火墙白名单、受控内网入口或前置鉴权代理限制访问；终端用户鉴权由调用方/上层平台负责。
- 部分 backend 的 `token` 类配置（例如 CubeSandbox 的 traffic token）是 **bridge 访问 sandbox/proxy 的凭据**，不是浏览器登录终端的密码。两者不要混淆。

---

## 第二部分：CubeSandbox 使用指南

> 本章对应 `spec.backend.type: cubesandbox`。后续新增其他 sandbox 时，可按第 4～8 节的结构另起独立章节。

### 4. 接入说明与前置条件

#### 4.1 CubeSandbox 连接链路

当前 CubeSandbox adapter 直接通过 HTTP/Connect-RPC 调用 sandbox 内的 `envd`（`process.Process` 服务），不依赖 ttyd 或 kubectl exec：

```text
浏览器
  └─ WebSocket → cloudshell-bridge Pod
                   └─ HTTP / Connect-RPC → cube-proxy（或直连 envd 地址）
                                               └─ envd → sandbox 内 PTY shell
```

adapter 本身不会创建、暂停、恢复或删除 CubeSandbox 实例。要连接的 sandbox 必须已经存在且处于可用状态。

#### 4.2 使用前需要准备的信息

1. **`sandboxID`**：目标 CubeSandbox 实例的 ID（通过 Cube 平台控制台或 CLI 获取）。
2. **`endpoint`**：bridge Pod 能访问到的 cube-proxy 地址（也可以是直连 envd 的 `host:port` 地址，直连方式下可不填 `sandboxID`）。
   - 示例中的 `http://cube-proxy.cube-system.svc:80` 是示意地址，请以你集群里的实际 Service 名称、命名空间和端口为准：

     ```bash
     kubectl get svc -A | grep cube-proxy
     ```

3. **envd 端口（`envdPort`）**：默认 `49983`。cube-proxy 模式下 adapter 会发送 `Host: <envdPort>-<sandboxID>.cube-proxy` 头，由 cube-proxy 据此路由到具体 sandbox 的 envd。请确认你的 cube-proxy 使用这一 Host 路由格式。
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

---

### 5. 快速开始

#### 5.1 创建 CloudShell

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

建议显式配置 `shell: "/bin/bash"`。不配置时默认使用 `/bin/sh`，部分镜像中它会继承 `SIG_IGN`，导致按 Ctrl-C 只回显 `^C` 而不能中断前台进程（详见第 6 节）。

执行创建并等待状态：

```bash
kubectl apply -f cloudshell-cubesandbox.yaml
kubectl -n default get cloudshell cubesandbox-demo -w
```

看到 `STATUS`（`status.phase`）变为 `Ready` 后按 Ctrl-C 退出 `kubectl -w`（这里的 Ctrl-C 只是退出本地 watch，不影响远端终端）。

#### 5.2 获取并打开访问地址

```bash
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.accessUrl}{"\n"}'
```

NodePort 模式下返回的是 `<node-ip>:<node-port>`（不带 `http://` 前缀），在浏览器地址栏访问：

```text
http://<上一步返回的地址>
```

> 注意：NodePort 模式下 `accessUrl` 的 IP 来自带 `node-role.kubernetes.io/master` 或 `node-role.kubernetes.io/control-plane` 标签的就绪节点（优先 ExternalIP）。如果返回空或 controller 日志报错 `no nodes found with the master node labels`，先检查集群控制平面节点标签。

#### 5.3 检查创建的资源

```bash
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo -o wide
kubectl -n default get svc cloudshell-cubesandbox-demo -o wide
kubectl -n default get endpoints cloudshell-cubesandbox-demo
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.status.phase}{"\n"}{.status.conditions}{"\n"}'
```

正常应满足：

- Pod 名为 `cloudshell-bridge-cubesandbox-demo`（不是 `cloudshell-worker-*`），最终进入 `Running` 且 `READY` 为 `1/1`。
- Service `cloudshell-cubesandbox-demo` 为 `NodePort`，端口 `7681`，endpoints 指向 bridge Pod 的 IP。
- CR 的 `spec.backend` 完整保留，`status.phase` 为 `Ready`，`status.conditions` 包含 `type: cloudtty.io/BackendReady, status: "True"`。

---

### 6. CubeSandbox 配置项参考

`spec.backend.config` 支持以下键（全部是字符串）：

| 配置键 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `endpoint` | 是（CR 配置方式下） | 无 | cube-proxy 或 envd 的 base URL。支持 `http://`、`https://`；省略 scheme 的 `host:port` 会自动补 `http://` |
| `sandboxID` | 使用 cube-proxy 时必填 | 无 | CubeSandbox 实例 ID，用于生成 `Host: <envdPort>-<sandboxID>.cube-proxy`。如果 `endpoint` 直连 envd `host:port` 而不经 cube-proxy，可留空（此时不设置该 Host 头） |
| `shell` | 否 | `CUBESANDBOX_SHELL` → `/bin/sh` | sandbox 内启动的 shell 可执行文件，如 `/bin/bash` |
| `token` | 否 | 空 | Restrict Public Access 的 traffic token。非空时，adapter 在健康检查、流式和非流式 RPC 的所有请求上同时发送 `e2b-traffic-access-token` 和 `cube-traffic-access-token` 两个请求头 |
| `envdPort` | 否 | `"49983"` | cube-proxy Host 头中使用的 envd 端口号 |

#### 6.1 `endpoint` 怎么选

`endpoint` 决定 bridge Pod 的 TCP/HTTP 连接发往哪里，`sandboxID` 决定 cube-proxy 把请求转给哪个 sandbox，两者相互独立。

bridge Pod 运行在集群内，优先使用 Service DNS 地址；使用 ClusterIP 也可以，只要网络可达。只有 bridge Pod 不在目标集群内、且能通过 NodePort/外部地址访问 cube-proxy 时，才需要使用 NodePort 地址。

#### 6.2 `shell` 优先级与 Ctrl-C

`shell` 的解析优先级从高到低为：

1. CR 中的 `backend.config.shell`
2. bridge Pod 的 `CUBESANDBOX_SHELL` 环境变量（由 controller 从自己的环境变量透传给新建的 bridge Pod）
3. adapter 内置默认值 `/bin/sh`

`/bin/sh` 在某些基础镜像中会继承 `SIG_IGN`（忽略 SIGINT），导致终端里按 Ctrl-C 只回显 `^C`，前台命令（如 `sleep 100`）继续运行。`/bin/bash` 启动时会重新安装 SIGINT handler，因此建议显式写 `/bin/bash`。

#### 6.3 凭据注入限制

- `token` 当前是普通的明文字符串字段，CRD **没有 Secret 引用机制**。它既会出现在 CloudShell CR（`.spec.backend.config.token`）中，也会以 JSON 形式出现在 bridge Pod 的环境变量 `CLOUDSHELL_BACKEND_CONFIG` 中；任何有权限 `get` 这两个资源的人都能看到它。
- 不要把真实 token 提交到 Git。请通过受控部署流水线渲染并下发 CR，或限制 CR/bridge Pod 的 RBAC 读取权限，待后续补齐 Secret 引用后再迁移。

---

### 7. CubeSandbox 能力与验证

#### 7.1 当前能力矩阵

bridge 在 WebSocket 连接建立后、打开会话前查询 adapter 的 `Capabilities` 并下发给前端。下表是 **CubeSandbox adapter 原生能力**（bridge 自身的内存重连和回放能力另算，见第 3.2 节）：

| 能力 | CubeSandbox 支持 | 说明 |
|---|---|---|
| 真实 PTY | 是 | 在 sandbox 内分配 PTY 并启动交互 shell |
| 实时 resize | 是 | 浏览器窗口尺寸变化通过 envd `Update` RPC 生效并触发 `SIGWINCH` |
| 显式带外信号 | `TERM`、`KILL` | envd `SendSignal` 只支持这两种；不支持带外发送 `SIGINT`/`SIGHUP` |
| Ctrl-C（`SIGINT`） | 通过 PTY 输入实现 | Ctrl-C 作为字节 `\x03` 写入 PTY，不走带外 Signal；依赖 shell 正确安装 SIGINT handler（建议 `/bin/bash`） |
| `Attach`（跨 bridge 重启恢复进程） | 否 | bridge 重建后无法接回原 pid 的流，只能新开 shell |
| `Replay`（adapter 持久回放） | 否 | adapter 本身不做持久化回放；页面刷新/takeover 看到的回放来自 bridge 内存缓冲 |
| `Teardown`（辅助资源清理） | 否（空操作） | adapter 不在 sandbox 内安装或创建辅助资源，也没有需要清理的常驻 helper；永不删除 sandbox 本身 |

#### 7.2 验证清单

打开浏览器终端页面后，按下面几项确认连接质量：

| 验证项 | 操作与预期结果 |
|---|---|
| 首屏 prompt | 出现 sandbox 内 shell 的提示符，无 `bridge: ...` 报错 |
| 命令执行 | 执行 `echo hello` 回车后输出 `hello`；执行 `pwd`、`hostname` 确认环境是目标 sandbox |
| Ctrl-C | 执行 `sleep 100`，按 Ctrl-C 后能立即回到 shell 提示符 |
| 实时 resize | 先执行 `tput cols`，改变浏览器窗口宽度后再次执行 `tput cols`，数值随窗口宽度变化 |
| 静默存活 | 保持页面空闲几分钟（默认心跳间隔为 25 秒）不输入命令，连接不会无故断开 |
| 刷新保持原会话 | 执行 `export CLOUDTTY_PROBE=alive`，在 60 秒（默认 grace period）内刷新页面，再执行 `echo $CLOUDTTY_PROBE`，输出仍为 `alive` |
| 双窗口 takeover | 打开第二个相同地址的窗口：第一个窗口连接被关闭（属预期行为），第二个窗口看到最近的终端画面并可以继续操作 |

如果怀疑实际走了 legacy 路径，**不要看页面样式**，直接确认集群里是否存在 `cloudshell-bridge-cubesandbox-demo` Pod，以及 Service 的 endpoints 是否指向该 Pod IP。

---

### 8. 常见问题、排障与清理

#### 8.1 CR 显示 `Ready`，但页面连不上或终端里打印 `bridge: ...`

先做三步检查：

```bash
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo -o wide
kubectl -n default describe pod cloudshell-bridge-cubesandbox-demo
kubectl -n default get endpoints cloudshell-cubesandbox-demo
```

- **bridge Pod 不是 `Running` 或 `READY` 不是 `1/1`**：`describe` 查看是否拉取镜像失败（`ImagePullBackOff`），或 bridge 启动即退出。CR 的 `BackendReady=True` 不代表 bridge 容器已经就绪。
- **bridge Pod 正常，但页面里出现 `bridge: ...` 文本**：这是 bridge 发给浏览器的具体失败原因（bridge 不一定把它写进容器日志）：
  - `envd health status 403`：cube-proxy 拒绝访问。检查 sandbox 是否开启了 Restrict Public Access、`token` 是否填写且有效。改 token 后记得删除 bridge Pod 使其生效。
  - `envd health: Get ...`（超时、connection refused、no such host）：`endpoint` 不可达。在集群内用第 4.2 节的临时 curl Pod 验证，并检查 `sandboxID` 对应的实例是否已被平台回收。
  - `Start stream status ...` 或 `Start first frame ...`：健康检查通过了，但 envd 启动 shell 失败。常见原因是 `shell` 指定的路径（如 `/bin/bash`）在 sandbox 镜像里不存在。可先用 `/bin/sh` 验证，或改用镜像内存在的 shell 路径。
- 查看 bridge 日志辅助排查：

  ```bash
  kubectl -n default logs cloudshell-bridge-cubesandbox-demo
  ```

#### 8.2 `spec.backend` 消失、没有 bridge Pod，或进了 worker Pod

说明 CR 走了 legacy 路径，按顺序检查：

```bash
# 1. CRD 是否包含 backend 字段
kubectl get crd cloudshells.cloudshell.cloudtty.io -o json \
  | jq '.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties | has("backend")'

# 2. API Server 实际保存的 CR 里是否还有 backend
kubectl -n default get cloudshell cubesandbox-demo \
  -o jsonpath='{.spec.backend}{"\n"}'

# 3. 当前集群里的 controller Deployment 使用的镜像与 --bridge-image 参数
kubectl -n cloudtty-system get deploy -o yaml \
  | grep -E 'image:|bridge-image'
```

处理方法：

- 第 1 步返回 `false`：CRD 被旧版 manifest 或旧 chart 覆盖了。按第 2.3 节重新应用新 CRD，然后**删除并重新创建 CloudShell CR**（之前已经被 prune 掉 `backend` 的 CR 不会自动恢复该字段）。
- 第 1 步 `true` 但第 2 步为空：旧 CR 是在错误 CRD 下创建的，重新 `kubectl apply -f cloudshell-cubesandbox.yaml` 补回 `backend`，再确认 `spec.backend` 能保留下来。
- 如果集群里同时运行了未支持 backend 的 stock controller 与 fork controller，确认它们没有同时 reconcile 同一批 CloudShell。

#### 8.3 修改了 CR 里的配置（如 `token`、`shell`、`endpoint`），但行为没变

这是 bridge Pod 不会滚动更新的预期行为（见第 3.2 节）。删除 bridge Pod 让它按新 CR 重建即可，不需要删除 CloudShell CR：

```bash
kubectl -n default delete pod cloudshell-bridge-cubesandbox-demo
kubectl -n default get pod cloudshell-bridge-cubesandbox-demo \
  -o jsonpath='{.spec.containers[0].env}{"\n"}' | grep CLOUDSHELL_BACKEND_CONFIG
```

确认新 Pod 环境变量 `CLOUDSHELL_BACKEND_CONFIG` 里已经包含新配置后，再刷新浏览器页面。

#### 8.4 Ctrl-C 无效（只回显 `^C`）

把 `backend.config.shell` 改为 `/bin/bash`，然后删除 bridge Pod 并重新打开页面。不要继续依赖默认的 `/bin/sh`。

#### 8.5 新窗口黑屏、旧窗口断开，或重连后 shell 状态丢了

- **旧窗口突然断开**：新开窗口会触发 takeover，旧窗口被关闭是正常设计，同一时间只保留一个活动连接。
- **新窗口画面空白**：bridge 回放的是内存输出缓冲或最近 32 KiB 输出快照，不是完整终端屏幕状态恢复。先在终端里按一次回车让 shell 重新输出提示符；如果之前输出量超过缓冲容量，更早的画面不会被保留。
- **超过 60 秒没连上，或手动 `exit` 后环境变量没了**：这表示原会话已经结束并新建了 shell（见第 3.2 节）。如果需要更长时间挂起后回来继续原进程，应调大 `BRIDGE_GRACE_PERIOD`（设置在 controller Deployment env 上，并重建 bridge Pod），但仍需自行保证 bridge Pod 不退出。
- **bridge Pod 被删除或重建后旧会话丢失**：CubeSandbox 当前 `Attach=false`，无法恢复旧进程，新连接会打开新 shell。

#### 8.6 bridge Pod 处于 `Failed` 且不会自己恢复

bridge Pod 的 `RestartPolicy` 为 `Never`，进程退出后不会自动拉起。先用 `kubectl describe pod` 和 `kubectl logs` 找到退出原因（镜像、配置格式或运行异常），修正 controller/bridge 镜像或配置后删除该失败 Pod，由 controller 重新创建。

#### 8.7 清理

删除示例 CloudShell：

```bash
kubectl -n default delete cloudshell cubesandbox-demo
# 或使用当初保存的 YAML：
# kubectl delete -f cloudshell-cubesandbox.yaml
```

删除过程会清理 bridge Pod 和对应的访问路由（Service 通过 ownerReference 由 Kubernetes 垃圾回收），**不会删除 CubeSandbox 实例**。如果 sandbox 本身不再需要，请到 Cube 平台控制台或 CLI 单独清理，避免持续占用资源。

---

## 相关文档

- [Design Proposal: Generic Exec Access to Sandboxes](kep-cloudtty-sandbox-exec.md)：总体架构、会话契约、能力模型和后续规划
- [Sandbox Backend Abstraction Design](sandbox-backend-abstraction-design.md)：`SandboxBackend` / `TerminalSession` 接口与 bridge 内部设计

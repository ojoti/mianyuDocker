# 基于 Docker 的环境创建平台开发设计

> 文档版本：v0.3  
> 文档状态：单节点首版已实现，以下架构与里程碑包含后续目标  
> 编写日期：2026-07-25  
> 实际对接与部署以 [API 契约](../api/openapi.yaml)、[对接文档](api/environment-api.md) 和 [部署说明](../DEPLOYMENT.md) 为准。

## 当前交付范围

已实现单节点控制面、Agent、PostgreSQL 持久队列、固定客户端和项目、模板创建、资源预占、限额更新、启停、删除、TTL、事件、日志、预登记 Webhook 和一键安装。安装入口为 Windows `install.cmd` 和 Linux `install.sh`。

v1.1 增加嵌入式中文管理控制台、节点与项目概览及项目操作历史。浏览器经独立的管理员会话调用与 OAuth 共用的业务处理器，服务端固定租户和项目，审计主体为 `console:admin`。浏览器不接触 OAuth 客户端密钥或 Agent 凭证。会话保存在单个控制面进程内，不支持多副本共享。CPU、内存等面板显示预占值，并非时序监控。

下文的多节点独立身份、mTLS、RBAC 管理、密钥引用、网关、持久卷、持续运行状态对账、用量指标与生产加固是设计目标，不是本版支持承诺。当前只接收受控模板；未启用磁盘配额时省略磁盘字段，根文件系统只读。

## 1. 背景与目标

平台向业务系统提供统一 API，根据调用方传入的模板、CPU、内存、临时磁盘、端口、环境变量和有效期创建 Docker 环境，并负责调度、状态查询、启停、删除、回调、配额和审计。

### 1.1 MVP 目标

1. 支持通过 API 创建、查询、启动、停止、重启和删除环境。
2. 支持 CPU、内存、PID 数、临时磁盘、端口、环境变量、密钥引用和 TTL 配置。
3. 支持多个 Linux Docker 工作节点、基础调度、节点心跳和容量预占。
4. 支持租户项目、资源配额、RBAC、幂等请求、异步任务和审计日志。
5. 支持失败回滚、状态对账、到期回收以及容器日志和基础指标查询。

### 1.2 MVP 非目标

- 不提供 Kubernetes 等价的 Deployment、Service、自动扩缩容和滚动发布能力。
- 不接受原始 Docker API JSON、任意 `docker run` 参数或任意 Compose 文件。
- 不允许特权容器、宿主机网络、宿主机路径挂载、设备挂载或 Docker socket 挂载。
- 不承诺本地持久卷跨节点迁移，也不把普通 Docker 容器描述成虚拟机级隔离。
- MVP 不实现 GPU、多可用区、计费和完全不可信代码沙箱。

### 1.3 核心边界

第一版一个环境对应一个主容器、一个独立网络和零到多个平台卷。多容器环境在后续版本中通过受控模板扩展，不能以开放 Compose 上传的方式实现。

## 2. 术语与角色

| 名称 | 含义 |
|---|---|
| 租户 | 使用平台的组织，来自认证凭证，不能由请求体指定 |
| 项目 | 租户内的资源和权限边界，承载配额 |
| 环境模板 | 管理员维护的镜像、启动命令、安全基线和可配置项 |
| 环境 | 调用方创建的运行实例，MVP 对应一个主容器 |
| 期望状态 | 控制面希望环境达到的状态，例如 `RUNNING` |
| 实际阶段 | Agent 观测到的阶段，例如 `PULLING_IMAGE`、`FAILED` |
| 操作 | 创建、更新、启停和删除产生的异步任务 |
| 工作节点 | 运行 Docker Engine 和 Node Agent 的 Linux 主机 |
| 临时磁盘 | 环境可写层或临时卷，随环境删除，不等同于持久卷 |

平台角色建议：

- `platform_admin`：节点、模板、镜像策略和全局配额管理。
- `project_admin`：项目成员、项目配额内资源、密钥和 Webhook 管理。
- `environment_operator`：创建和操作环境。
- `environment_viewer`：只读查看状态、事件和获授权日志。
- `integration_client`：通过 OAuth 2.0 Client Credentials 对接的机器身份。

## 3. 需求分级

| 级别 | 能力 |
|---|---|
| P0 | 模板、创建、详情、列表、启停、删除、异步任务、CPU/内存/PID 限制 |
| P0 | 项目配额、幂等、节点心跳、调度、失败清理、TTL、审计、租户隔离 |
| P0 | 独立网络、平台分配入口、镜像仓库凭证引用、密钥引用、日志轮转 |
| P1 | 配置热更新或重建、持久卷、Webhook 管理、用量指标、节点 drain |
| P1 | 镜像漏洞扫描、签名校验、自定义域名和 TLS |
| P2 | 高安全沙箱、GPU、计量计费、优先级抢占、多可用区 |

建议的初始 SLO：

- 控制类 API P95 小于 300 ms，不包含异步执行时间。
- 已缓存镜像的环境启动 P95 小于 15 秒。
- 删除和资源清理 P95 小于 30 秒。
- Agent 正常在线时状态收敛时间小于 10 秒。

## 4. 总体架构

```mermaid
flowchart LR
    Client["业务系统 / 管理端"] --> Gateway["API Gateway\n认证、限流、Request ID"]
    Gateway --> API["Environment API\n校验、配额、状态机"]
    API --> DB[(PostgreSQL)]
    API --> Outbox["Transactional Outbox"]
    Scheduler["Scheduler / Reconciler"] --> DB
    Outbox --> Scheduler
    Scheduler --> Command["命令通道"]
    Agent1["Node Agent A"] -->|"主动连接 / mTLS"| Command
    Agent2["Node Agent B"] -->|"主动连接 / mTLS"| Command
    Agent1 --> Docker1["Docker Engine A"]
    Agent2 --> Docker2["Docker Engine B"]
    Docker1 --> Workload1["Environment Containers"]
    Docker2 --> Workload2["Environment Containers"]
    Agent1 --> Telemetry["日志、指标、事件"]
    Agent2 --> Telemetry
    Ingress["Ingress / TCP Gateway"] --> Workload1
    Ingress --> Workload2
    Webhook["Webhook Dispatcher"] --> Receiver["业务回调地址"]
    DB --> Webhook
```

### 4.1 组件职责

| 组件 | 职责 |
|---|---|
| API Gateway | TLS、OAuth/JWT 校验、限流、请求大小限制、请求追踪 |
| Environment API | 参数校验、对象授权、配额检查、幂等、状态变更、OpenAPI |
| Scheduler | 节点过滤和打分、事务性容量预占、端口或入口分配 |
| Reconciler | 比较期望状态和实际状态，补偿失败或丢失的命令 |
| Node Agent | 幂等执行平台命令、调用本机 Docker、上报心跳和实际状态 |
| Webhook Dispatcher | 从 Outbox 投递签名事件，失败重试并保留投递记录 |
| PostgreSQL | 资源事实、版本、操作、配额预占、幂等和审计记录 |

### 4.2 为什么使用 Node Agent

Docker socket 等价于宿主机 root 权限。Web/API 服务不得挂载 `/var/run/docker.sock`，也不得向业务网络暴露未加密的 Docker TCP `2375`。Agent 是唯一访问本机 Docker socket 的组件，只接受平台定义的有限命令，并与控制面使用 mTLS。

Agent 建议主动连接或轮询控制面，因此工作节点不必向控制面开放 Docker API。控制面、数据库和密钥服务不能与用户容器混部。
Agent 不持有 PostgreSQL 凭证，也不能直接读写控制面数据库；心跳、任务结果和实际状态都通过经过 mTLS 认证的控制面接口上报。

## 5. 核心领域模型

| 实体 | 关键字段 |
|---|---|
| `tenants` | `id`、`name`、`status` |
| `projects` | `tenant_id`、名称、CPU/内存/磁盘/环境数配额 |
| `environment_templates` | 镜像 digest、命令、安全策略、参数定义、版本 |
| `environments` | 项目、模板、期望状态、实际阶段、revision、节点、TTL |
| `environment_specs` | 版本化且规范化的环境配置 JSON、配置摘要 |
| `operations` | 类型、状态、进度、错误、目标 revision |
| `nodes` | 心跳、标签、能力、可分配量、已预占量、状态 |
| `resource_reservations` | 环境对节点资源的事务性预占 |
| `volumes` / `volume_mounts` | 存储类、容量、节点约束和挂载关系 |
| `port_bindings` | 环境端口、入口地址、协议和暴露范围 |
| `secrets` / `secret_versions` | 加密数据或外部密钥系统引用 |
| `idempotency_records` | 作用域、请求摘要、响应快照、过期时间 |
| `environment_events` | 状态变化和运行时事件 |
| `webhooks` / `webhook_deliveries` | 预登记回调和每次投递结果 |
| `audit_logs` | 操作者、对象、动作、来源、变更摘要和 Request ID |

所有业务表必须包含租户归属或可通过项目关联租户。对象查询不能只依赖客户端传来的 `projectId`，必须再次执行对象级授权。

## 6. 环境配置模型

对接层只暴露平台语义，禁止调用方直接传 `HostConfig` 等 Docker 底层结构。

```json
{
  "templateId": "tpl-java-21-v3",
  "resources": {
    "requests": {
      "cpuMilli": 500,
      "memoryMiB": 512,
      "ephemeralDiskGiB": 5
    },
    "limits": {
      "cpuMilli": 500,
      "memoryMiB": 512,
      "ephemeralDiskGiB": 5,
      "pids": 256
    }
  },
  "lifecycle": {
    "ttlSeconds": 86400,
    "stopGracePeriodSeconds": 20
  }
}
```

### 6.1 单位与 Docker 映射

| API 字段 | 含义 | Docker/cgroup 映射 |
|---|---|---|
| `cpuMilli` | 1000 表示 1 个逻辑 CPU | limit 映射为 `NanoCPUs = cpuMilli * 1,000,000` |
| `memoryMiB` | 1024 表示 1 GiB 内存 | limit 映射为 `Memory = MiB * 1024 * 1024` |
| `ephemeralDiskGiB` | 临时可写空间 | 依赖受配额卷或支持 project quota 的存储驱动 |
| `pids` | 容器最大进程数 | `PidsLimit` |

`requests` 用于配额和调度语义，`limits` 用于运行时硬限制。MVP 不超卖 CPU、内存和临时磁盘，因此三者都要求 request 等于 limit，并按 limit 预占；接口保留 requests/limits 两层是为了后续增加明确的 QoS 或超卖策略。默认设置 `MemorySwap = Memory`，避免容器无限使用交换空间。PID 只有 limit。

Docker 可写层通常没有通用、可靠的磁盘限额。只有节点声明并通过测试的存储能力才能接受 `ephemeralDiskGiB`；否则必须返回 `422 CAPABILITY_UNSUPPORTED`，不能只记录数值却不真正限制。持久数据应使用平台管理且可配额的卷。

### 6.2 初始策略建议

具体数值应做成管理员配置，而不是写死在业务代码中。

| 项目 | 默认值 | 允许范围 |
|---|---:|---:|
| CPU request/limit | 500m / 500m | 100m - 8000m，步长 100m |
| 内存 request/limit | 512 / 512 MiB | 128 - 32768 MiB |
| 临时磁盘 request/limit | 5 / 5 GiB | 1 - 200 GiB |
| PID limit | 256 | 64 - 4096 |
| TTL | 24 小时 | 10 分钟 - 30 天 |
| 端口数 | 1 | 0 - 10 |

节点应预留 10% 至 15% CPU、内存、磁盘和 inode 给操作系统及 Docker。

## 7. 调度与容量一致性

调度分为两个阶段：

1. 硬过滤：节点在线、未 drain、架构匹配、标签/可用区匹配、资源足够、存储能力满足、镜像策略满足。
2. 打分：优先资源装箱或均衡、镜像缓存、数据位置和故障域分散。

容量检查必须在数据库事务中预占，防止多个并发创建同时看到相同剩余资源。调度阶段的临时预占记录应带过期时间，只有命令尚未被节点接受时才能过期；运行环境的正式预占在删除完成前不能因心跳丢失而直接释放。

MVP 中，停止环境仍保留项目配额和原节点 CPU/内存预占，以保证它能在原节点再次启动；临时磁盘始终保留到删除。只有删除环境才完整释放配额。后续如需提高利用率，可以增加“休眠并释放计算资源”这一独立动作，但调用方必须接受唤醒时可能重新调度或容量不足。

节点丢失心跳后进入 `UNREACHABLE`，立即停止新调度并隔离该节点的外部入口，但继续保留其资源预占。网络分区并不证明旧容器已经停止；MVP 禁止仅因心跳超时就在其他节点重建，以免同一环境出现两个实例。只有通过云平台关机、机房电源控制等 fencing 手段确认旧节点不能运行后，才可释放预占并重建无状态环境。没有 fencing 能力时必须由管理员处置；使用节点本地持久卷的环境还需单独确认数据恢复策略。

## 8. 生命周期与状态机

环境同时保存 `desiredState` 和 `phase`。一次 Docker API 调用成功不等于环境已经健康运行。

```mermaid
stateDiagram-v2
    [*] --> PENDING
    PENDING --> SCHEDULING
    SCHEDULING --> PULLING_IMAGE
    PULLING_IMAGE --> PROVISIONING
    PROVISIONING --> RUNNING
    PROVISIONING --> DELETING
    RUNNING --> STOPPING
    RUNNING --> FAILED
    RUNNING --> DELETING
    STOPPING --> STOPPED
    STOPPING --> FAILED
    STOPPING --> DELETING
    STOPPED --> PROVISIONING
    STOPPED --> DELETING
    RUNNING --> UPDATING
    UPDATING --> RUNNING
    UPDATING --> FAILED
    UPDATING --> DELETING
    PENDING --> FAILED
    PENDING --> DELETING
    SCHEDULING --> FAILED
    SCHEDULING --> DELETING
    PULLING_IMAGE --> FAILED
    PULLING_IMAGE --> DELETING
    PROVISIONING --> FAILED
    RUNNING --> EXPIRING
    STOPPED --> EXPIRING
    EXPIRING --> DELETING
    FAILED --> DELETING
    DELETING --> FAILED
    DELETING --> DELETED
    DELETED --> [*]
```

每次配置变更递增 `revision`。命令必须携带 `operationId`、`environmentId` 和目标 `revision`；Agent 对重复命令返回已有结果，并拒绝旧 revision 覆盖新状态。

手工删除可从任意非终态进入 `DELETING`；图中逐项列出主要路径。删除清理失败时进入 `FAILED` 并允许再次删除。TTL 到期也应中断未完成的创建或更新并进入清理流程。

停止流程先发送 TERM，超过 `stopGracePeriodSeconds` 后再 KILL。删除和创建失败必须清理容器、独立网络、入口/端口、临时卷、临时密钥及资源预占。环境删除后保留最小审计元数据，日志按项目保留策略清理。

## 9. 创建环境流程

```mermaid
sequenceDiagram
    participant C as 调用方
    participant A as Environment API
    participant D as PostgreSQL
    participant S as Scheduler
    participant N as Node Agent
    participant E as Docker Engine
    participant W as Webhook Dispatcher

    C->>A: POST environment + Idempotency-Key
    A->>A: 认证、授权、参数和策略校验
    A->>D: 事务写入环境、操作、Outbox
    A-->>C: 202 + environmentId + operationId
    S->>D: 领取任务并事务性预占节点资源
    S->>N: CREATE(environmentId, revision, spec)
    N->>E: 拉镜像、建网络、卷、容器并启动
    E-->>N: 容器实际状态
    N->>A: mTLS 上报阶段、端点和操作结果
    A->>D: 事务更新状态并写入事件 Outbox
    W->>D: 领取待投递事件
    W-->>C: 签名 Webhook（可选）
    C->>A: GET operation / environment
    A-->>C: 当前状态
```

数据库写入环境与 Outbox 必须同事务提交。命令和 Webhook 均采用至少一次投递，因此消费者必须幂等。

## 10. API 设计原则

详细契约见 [环境 API 对接文档](api/environment-api.md)。核心约定：

- Base URL：`/api/v1`，JSON 字段使用 camelCase。
- 所有 ID 都是不透明字符串标识，调用方不得解析其格式；所有时间为 UTC ISO 8601。
- 创建、更新、启停、删除返回 `202 Accepted` 和 `operationId`。
- 写操作必须支持 `Idempotency-Key`；更新使用 `ETag` / `If-Match` 防止覆盖并发修改。
- 租户来自 Token；`projectId` 只是资源范围，不是可信的租户声明。
- 任意回调 URL 不能随创建请求传入，调用方只能引用管理员预登记的 `webhookId`，避免 SSRF。
- OpenAPI 3.1 文件是接口事实来源，服务端校验、SDK 和示例由其生成。

## 11. 安全设计

### 11.1 身份与数据隔离

- 外部系统使用 OAuth 2.0 Client Credentials，短期 JWT 包含租户、主体和 scope。
- 每次请求执行 RBAC 与对象级授权；数据库、缓存、日志和指标查询都绑定租户。
- 管理操作写入不可篡改或追加式审计日志，记录主体、来源 IP、Request ID 和变更摘要。

### 11.2 容器基线

- 每个环境使用独立 Docker network，禁止默认 bridge、`network_mode=host` 和跨租户直连。
- 默认非 root、`no-new-privileges`、drop all capabilities、受控 seccomp，并启用 AppArmor/SELinux。
- 默认只读根文件系统；需要写入的位置挂载受控临时卷。
- 禁止 `privileged`、宿主机 PID/IPC、任意 bind mount、设备和 Docker socket。
- 外部入口由平台分配；调用方不能任意指定宿主机端口。
- Agent 写入平台保留 labels，用于对账和孤儿资源清理，调用方不能覆盖。

### 11.3 镜像与密钥

- 生产模板按 digest 固定镜像，只允许受信任 Registry；tag 仅用于解析，不能作为最终运行身份。
- 后续接入漏洞扫描、Cosign 签名校验和镜像准入策略。
- Registry 凭证、密码和 Token 只通过引用传递，不进入普通环境变量、日志或 API 响应。
- Agent 启动时短期获取密钥，优先以只读文件或 tmpfs 注入，并对错误、事件和 inspect 数据脱敏。
- 配置 Docker 日志轮转和节点磁盘水位保护，避免日志耗尽宿主机。

### 11.4 隔离声明

Docker 容器共享宿主机内核。MVP 只适合受信任或半受信任工作负载。若允许公网用户执行完全不可信代码，必须增加 gVisor/Kata 等沙箱或改用满足该隔离等级的执行平台。

## 12. 可靠性与对账

- 控制面和 Agent 重启后，通过数据库及平台 labels 双向对账。
- “数据库存在但容器缺失”按期望状态重建或标记失败。
- “容器存在但数据库已删除”经过宽限期和审计后回收。
- Agent 上报 Docker daemon 状态；daemon 异常时停止领取新任务。
- 对镜像拉取、网络创建等可重试错误使用有上限的指数退避。
- 操作失败保留结构化原因；补偿清理失败进入单独的清理队列和告警。
- TTL 扫描使用数据库时间并加锁领取，确保多实例不会重复执行产生副作用。

## 13. 可观测性

至少采集以下指标：

- API 请求量、错误率、延迟、限流次数、幂等命中率。
- 排队和调度耗时、失败原因、创建成功率、环境启动耗时。
- 节点 allocatable、reserved 和 actual CPU/内存/磁盘/inode。
- CPU throttling、OOMKilled、PID 达限、容器重启和镜像拉取失败。
- Agent 心跳、Docker daemon 状态、孤儿资源数和对账差异。
- TTL 清理延迟、网络/卷清理失败和 Webhook 投递失败。

日志、指标和链路统一携带 `tenantId`、`projectId`、`environmentId`、`operationId`、`requestId`。敏感值不得用作 label，避免高基数和泄露。

## 14. 建议技术选型

以下为建议，需在评审后形成 ADR：

| 层次 | 建议 |
|---|---|
| 服务语言 | Go 当前受支持稳定版，便于部署单文件服务并使用官方 Docker SDK |
| 外部协议 | REST + OpenAPI 3.1；事件使用签名 Webhook |
| Agent 协议 | gRPC + mTLS，或由 Agent 以长轮询主动领取命令 |
| 数据库 | PostgreSQL，事务保存状态、配额预占、Outbox 和幂等记录 |
| 消息 | MVP 先用 PostgreSQL Outbox/任务表；吞吐需要时再引入 NATS JetStream 等 |
| 指标与追踪 | Prometheus + OpenTelemetry |
| 日志 | Loki 或现有集中日志平台，Node Agent 负责采集与租户元数据绑定 |
| 生产节点 | Linux、cgroup v2、overlay2；Docker Desktop 仅用于本地开发 |

不建议 MVP 一开始就引入多个中间件。只要任务表使用 `FOR UPDATE SKIP LOCKED`、租约和幂等执行，PostgreSQL 足以支撑首版；达到可测量的瓶颈后再拆消息系统。

## 15. 建议代码结构

```text
.
├── cmd/
│   ├── control-plane/
│   └── node-agent/
├── internal/
│   ├── api/
│   ├── auth/
│   ├── environment/
│   ├── operation/
│   ├── scheduler/
│   ├── reconciler/
│   ├── runtime/docker/
│   ├── quota/
│   ├── webhook/
│   └── audit/
├── migrations/
├── api/openapi.yaml
├── deployments/
├── docs/
└── tests/
```

控制面领域逻辑依赖抽象的 `Runtime` 接口，Docker 细节限制在 `runtime/docker`。这样未来迁移 Kubernetes 或其他执行层时，外部环境 API 和核心状态机不必整体重写。

## 16. 里程碑

### M0：契约与验证（1 周）

- 评审本文、OpenAPI、状态机、资源单位和错误码。
- 在目标 Linux 节点验证 CPU、内存、PID 和磁盘配额能力。
- 确认认证来源、Registry、入口方案和租户模型。

### M1：单节点闭环（2 周）

- 模板、环境、操作数据模型和迁移。
- API、幂等、Docker Adapter、创建/查询/启停/删除。
- 失败补偿、TTL、日志查询和审计。

### M2：多节点与对接（2 周）

- Node Agent、mTLS、节点心跳、调度和容量预占。
- Webhook、配额、RBAC、入口分配和状态对账。
- 完成第三方联调和故障注入测试。

### M3：生产加固（1 至 2 周）

- 监控告警、备份恢复、节点 drain、限流、镜像与密钥安全。
- 性能测试、安全测试、运维手册和灰度发布。

以上为小团队的初估，不是承诺排期；完成 M0 后按实际技术栈和基础设施重新估算。

## 17. 测试与验收基线

1. 传入 500m CPU、1024 MiB 后检查 cgroup 实际限制正确，压力测试不能持续越界。
2. 内存超限触发 OOMKilled，但节点和其他租户环境保持正常。
3. fork bomb 被 PID 限制阻断。
4. 临时盘持续写入超过限额后被拒绝，且不能耗尽宿主机磁盘。
5. 同一幂等键并发请求 20 次只创建一个环境。
6. 两个租户互查环境、日志、网络、卷和密钥均被拒绝。
7. 特权模式、host network、Docker socket、宿主机路径和设备挂载全部被拒绝。
8. 节点掉线后不接收新任务；控制面或 Agent 重启后状态自动收敛。
9. TTL 到期后在 SLO 内清理容器、网络、入口、临时卷、密钥和资源预占。
10. 镜像拉取、容器创建和入口分配失败时不存在未跟踪的半创建资源。
11. 无效 mTLS 证书不能连接 Agent；所有管理操作均有审计记录。
12. Webhook 重复投递不会导致对接方重复执行业务副作用。

## 18. 上线前必须确认

1. 工作负载是内部可信代码、半受信任代码，还是完全不可信代码？这决定是否必须使用沙箱。
2. 环境是否只允许平台模板，还是允许有权限的项目使用自定义镜像？
3. 环境需要公网 HTTP 域名、TCP 端口，还是仅项目内网访问？
4. 是否需要持久卷、备份和跨节点恢复？MVP 建议只承诺无状态临时环境。
5. 目标节点的文件系统和 Docker storage driver 是否真的支持可验证的磁盘配额？
6. 现有系统使用什么身份协议、租户 ID、项目 ID 和回调网络策略？
7. 是否已有 Registry、密钥中心、日志、监控和 Ingress 可以复用？

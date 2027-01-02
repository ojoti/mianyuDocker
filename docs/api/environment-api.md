# 环境 API 对接文档

> 接口版本：v1（平台版本 2.0.0-rc.2） · [OpenAPI 3.1](../../api/openapi.yaml) · [Go、PHP、Python SDK](../../sdk/README.md)
> 默认 Base URL：`http://127.0.0.1:8080/api/v1`，远程接入请使用 HTTPS  
> 数据格式：`application/json`

本文面向需要创建 Docker 环境的上游业务系统。接口传递的是平台受控配置，不接受 Docker 原始 JSON、命令行参数或 Compose 文件。服务端仍使用 OAuth 2.0，不使用 `admin` 登录密码、浏览器 Cookie 或控制台内部的 `/console/` 路径。

**选择接入方式**：临时开发环境走本文的 `/environments`，以毫核 `cpuMilli` 和秒 `ttlSeconds` 计量。面向客户销售的实例走[订单、续费与 SSO](../commerce.md)，以核 `cpu` 和天 `durationDays` 计量，客户和套餐需先由管理员创建。两种方式不要对同一笔业务重复开通。

## 快速联调

以下 PowerShell 示例在安装成功后从项目根目录执行，使用安装器生成的配置。示例读取两个客户端字段，不把 `.env` 当脚本执行，不输出密钥。远程业务系统应从自己的凭证管理系统读取这两个值。默认示例环境 1 小时后自动删除。

```powershell
$base = 'http://127.0.0.1:8080'
$client = Get-Content -LiteralPath .env |
    Where-Object { $_ -match '^API_CLIENT_(ID|SECRET)=' } | ConvertFrom-StringData
$token = Invoke-RestMethod -Method Post -Uri "$base/oauth2/token" -Body @{
    grant_type = 'client_credentials'
    client_id = $client.API_CLIENT_ID
    client_secret = $client.API_CLIENT_SECRET
}
$headers = @{ Authorization = "Bearer $($token.access_token)" }
$project = "$base/api/v1/projects/prj_demo"
Invoke-RestMethod -Headers $headers -Uri "$project/quota"
$key = [guid]::NewGuid().ToString('N')
$write = $headers.Clone()
$write['Idempotency-Key'] = $key
$body = @{
    name = "web-$key"
    templateId = 'tpl_nginx'
    resources = @{
        requests = @{ cpuMilli = 500; memoryMiB = 512 }
        limits = @{ cpuMilli = 500; memoryMiB = 512; pids = 256 }
    }
    lifecycle = @{ ttlSeconds = 3600 }
} | ConvertTo-Json -Depth 5
$created = Invoke-RestMethod -Method Post -Headers $write -Uri "$project/environments" `
    -ContentType 'application/json' -Body $body
$envUrl = "$base/api/v1/environments/$($created.environmentId)"
$opUrl = "$base/api/v1/operations/$($created.operationId)"
$deadline = (Get-Date).AddMinutes(10)
do {
    Start-Sleep -Seconds 2
    $op = Invoke-RestMethod -Headers $headers -Uri $opUrl
    if ((Get-Date) -gt $deadline) { throw "请继续查询 $opUrl" }
} while ($op.status -in 'QUEUED','RUNNING')
if ($op.status -ne 'SUCCEEDED') { throw "$($op.status): $($op.error.code)" }
(Invoke-RestMethod -Headers $headers -Uri $envUrl).status.endpoints
```

如需提前删除，在相同会话中运行以下命令，然后用新的 `operationId` 查询删除结果：

```powershell
$write['Idempotency-Key'] = [guid]::NewGuid().ToString('N')
Invoke-RestMethod -Method Delete -Headers $write -Uri $envUrl
```

示例每次完整执行都会生成新业务键。上游系统在提交前应保存业务键与请求体；网络超时只重发原请求。

## 1. 接入准备

对接方需要从平台管理员获得：

- API 域名和 OAuth 2.0 Token Endpoint。
- `client_id`、`client_secret` 和允许的 scopes。
- 所属 `projectId`、项目配额和可用 `templateId`。
- 可选的预登记 `webhookId` 及其签名密钥。

可申请的 scopes（省略 `scope` 时授予该客户端获准的全部权限，以空格分隔可缩小范围）：

| Scope | 权限 |
|---|---|
| `environment:read` | 查询概览、配额、模板、环境、操作、事件、监控及上架套餐 |
| `environment:write` | 创建、更新、重装、修改端口和删除环境 |
| `environment:operate` | 启动、停止和重启环境 |
| `environment:logs` | 查询已授权环境日志 |
| `commerce:write` | 开通、读取和续费项目内订单，为指定客户签发 SSO 链接 |

租户身份从 Access Token 获取。对接方不能在请求体或 Header 中自行声明 `tenantId`。管理台“API 客户端”中可为每个系统单独授权、配置来源 CIDR 和限流。禁用、撤销或收紧授权后，已有令牌也需通过新策略。控制台管理接口不对 OAuth 客户端开放。

### 1.1 获取 Access Token

控制面自带 Token Endpoint。使用表单提交 `client_id` 和 `client_secret`，不使用 HTTP Basic。默认凭证由安装器生成。此路径不含 `/api/v1`：

```http
POST /oauth2/token HTTP/1.1
Content-Type: application/x-www-form-urlencoded

grant_type=client_credentials&client_id={client_id}&client_secret={client_secret}&scope=environment%3Aread%20environment%3Awrite%20environment%3Aoperate
```

```json
{
  "access_token": "{access_token}",
  "token_type": "Bearer",
  "expires_in": 3600,
  "scope": "environment:read environment:write environment:operate"
}
```

对接方应在服务端安全保存 Client Secret，并在 Token 到期前刷新；不能把 Client Secret 或 Access Token 写入日志。

## 2. 通用约定

### 2.1 请求 Header

```http
Authorization: Bearer {access_token}
Content-Type: application/json
X-Request-ID: 018f5d5e-7c3a-7e32-a1f0-4a96df9e5a10
Idempotency-Key: order-20260725-0001
```

- `X-Request-ID` 可选。服务端始终返回最终使用的 Request ID。
- `Idempotency-Key` 在创建、更新、启停、删除和失败操作重试请求中必填，建议使用业务订单号或 UUID，最大 128 字节。
- 业务写请求体上限 256 KiB；令牌表单上限 16 KiB。
- 所有时间使用 UTC ISO 8601，例如 `2026-07-25T08:30:00Z`。
- 分页使用 `limit` 和不透明的 `cursor`，不要解析 cursor 内容。
- 未特别说明时，未知 JSON 字段返回 `400 VALIDATION_ERROR`，避免拼写错误被静默忽略。

### 2.2 异步操作

创建、更新、启动、停止、重启和删除均返回 `202 Accepted`：

```http
HTTP/1.1 202 Accepted
Location: /api/v1/environments/env_01K...
Operation-Location: /api/v1/operations/op_01K...
X-Request-ID: req_01K...
```

调用方可轮询操作或环境详情，也可消费 Webhook。不要把 `202` 当作环境已经运行成功。

### 2.3 资源单位

| 字段 | 单位 | 示例 | 说明 |
|---|---|---:|---|
| `cpuMilli` | 毫核 | `500` | 500m = 0.5 个逻辑 CPU；1000m = 1 CPU |
| `memoryMiB` | MiB | `1024` | 1024 MiB = 1 GiB |
| `ephemeralDiskGiB` | GiB | `10` | 随环境删除的临时空间，不是持久盘 |
| `pids` | 个 | `256` | 容器最大进程数 |
| `ttlSeconds` | 秒 | `86400` | 环境生存时间 |

资源包含 `requests` 和 `limits`。前者表示调度需求，后者是运行时上限。单个环境的 CPU、内存和临时磁盘必须分别满足 `requests` 等于 `limits`，并按上限计入配额。节点的可分配容量可由管理员单独配置超售比例，不改变单个环境的运行时上限。PID 只配置在 `limits` 中。

## 3. 接口清单

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/overview` | 查询当前项目、节点心跳、资源预占与能力 |
| `GET` | `/projects/{projectId}/operations` | 分页查询操作历史，可按环境或状态筛选 |
| `GET` | `/projects/{projectId}/quota` | 查询项目配额和当前预占 |
| `GET` | `/projects/{projectId}/environment-templates` | 查询可用模板 |
| `POST` | `/projects/{projectId}/environments` | 创建环境 |
| `GET` | `/projects/{projectId}/environments` | 查询环境列表 |
| `POST` | `/environments/{environmentId}/actions/clone` | 克隆普通环境的配置，需同时具备读、写权限 |
| `GET` | `/environments/{environmentId}` | 查询环境详情 |
| `PATCH` | `/environments/{environmentId}` | 修改允许变更的配置 |
| `DELETE` | `/environments/{environmentId}` | 删除环境 |
| `POST` | `/environments/{environmentId}/actions/start` | 启动环境 |
| `POST` | `/environments/{environmentId}/actions/stop` | 停止环境 |
| `POST` | `/environments/{environmentId}/actions/restart` | 重启环境 |
| `POST` | `/environments/{environmentId}/actions/ports` | 调整模板端口的发布方式，重建容器 |
| `POST` | `/environments/{environmentId}/actions/reinstall` | 按原配置重装，保留持久卷 |
| `GET` | `/environments/{environmentId}/metrics` | [资源曲线和月流量](../fleet.md) |
| `GET` | `/projects/{projectId}/products` | 上架套餐 |
| `POST` / `GET` | `/projects/{projectId}/orders` | 开通订单、查询订单列表 |
| `GET` | `/projects/{projectId}/orders/{orderId}` | 订单详情和套餐快照 |
| `POST` | `/projects/{projectId}/orders/{orderId}/renew` | 延长已付款订单的有效期 |
| `POST` | `/projects/{projectId}/sso` | 生成客户面板一次性登录链接 |
| `GET` | `/operations/{operationId}` | 查询异步操作 |
| `POST` | `/operations/{operationId}/actions/retry` | 重试一个允许重试的终态失败操作 |
| `GET` | `/environments/{environmentId}/events` | 查询环境事件 |
| `GET` | `/environments/{environmentId}/logs` | 查询容器日志 |

项目配额响应示例：

```json
{
  "quota": {
    "cpuMilli": 16000,
    "memoryMiB": 32768,
    "ephemeralDiskGiB": 500,
    "environments": 20
  },
  "reserved": {
    "cpuMilli": 3500,
    "memoryMiB": 6144,
    "ephemeralDiskGiB": 55,
    "environments": 6
  }
}
```

`STOPPED` 环境仍计入项目配额并保留计算资源预占和专用端口租约，删除完成后才释放。

模板列表至少返回 `id`、`version`、镜像显示信息、允许配置的资源范围、端口和参数定义。调用方必须把模板 ID 当作不透明字符串。

### 3.1 查询节点与项目概览

```http
GET /api/v1/overview HTTP/1.1
Authorization: Bearer {access_token}
```

```json
{
  "projectId": "prj_demo",
  "quota": {"cpuMilli": 16000, "memoryMiB": 32768, "ephemeralDiskGiB": 500, "environments": 20},
  "reserved": {"cpuMilli": 500, "memoryMiB": 512, "ephemeralDiskGiB": 0, "environments": 1},
  "node": {
    "id": "local-node-1", "name": "local-node-1", "status": "READY",
    "lastHeartbeat": "2026-07-25T08:30:00Z", "dockerVersion": "27.0",
    "allocatable": {"cpuMilli": 4000, "memoryMiB": 8192, "ephemeralDiskGiB": 20},
    "reserved": {"cpuMilli": 500, "memoryMiB": 512, "ephemeralDiskGiB": 0},
    "diskQuota": false
  },
  "allowPublicPorts": false,
  "webhookId": ""
}
```

- 项目从令牌确定。`node` 保留供旧版客户端使用；完整节点列表为 `nodes`，包括 `region`、`group`、`line`、容量及 `maintenance` 等字段。未注册时状态为 `UNREGISTERED`；超出心跳时限时为 `UNREACHABLE`。只有非维护的 `READY` 节点接受新调度。`defaultTTLSeconds` 为当前项目默认有效期，`displayName` 为平台名称。
- `reserved` 是已预占资源，不是实时 CPU 或内存利用率。项目与节点各自计算剩余额度，并受模板约束。查询不锁定容量，写请求的受理结果为准。
- 即使节点申报了磁盘容量，`diskQuota=false` 仍不允许申请正数磁盘。`allowPublicPorts=false` 禁止公网发布。`webhookId` 为空表示未登记回调，不返回接收地址和密钥。

## 4. 创建环境

### 4.1 请求

```http
POST /api/v1/projects/prj_demo/environments HTTP/1.1
Authorization: Bearer {access_token}
Content-Type: application/json
Idempotency-Key: order-20260725-0001
```

```json
{
  "clientReferenceId": "order-20260725-0001",
  "name": "order-service-dev",
  "description": "订单服务开发环境",
  "templateId": "tpl_nginx",
  "templateVersion": 1,
  "resources": {
    "requests": {
      "cpuMilli": 500,
      "memoryMiB": 512
    },
    "limits": {
      "cpuMilli": 500,
      "memoryMiB": 512,
      "pids": 256
    }
  },
  "env": [
    {
      "name": "APP_ENV",
      "value": "dev"
    }
  ],
  "ports": [
    {
      "name": "http",
      "containerPort": 8080,
      "protocol": "TCP",
      "exposure": "PROJECT"
    }
  ],
  "healthCheck": {
    "type": "HTTP",
    "portName": "http",
    "path": "/",
    "intervalSeconds": 3,
    "timeoutSeconds": 2,
    "failureThreshold": 5
  },
  "lifecycle": {
    "ttlSeconds": 86400,
    "stopGracePeriodSeconds": 20,
    "deleteOnExpiry": true
  },
  "labels": {
    "business": "order",
    "stage": "dev"
  }
}
```

创建接口固定令 `desiredState=RUNNING`，不要传入目标状态。

### 4.2 字段说明

| 字段 | 必填 | 约束 |
|---|---|---|
| `clientReferenceId` | 否 | 最多 255 字节，可用于查询；同项目内建议唯一 |
| `name` | 是 | 1-63 个小写字母、数字或连字符，首尾不能为连字符；未删除的环境名称不能重复 |
| `templateId` | 是 | 必须属于当前项目可用模板 |
| `nodeId` / `region` | 否 | 指定节点或区域，同时提供时必须同时满足。均省略则自动选择可用节点 |
| `uploadMbps` / `downloadMbps` | 否 | 容器发出、接收速率的整数上限（0 至 1000000 Mbps），0 不限制。普通 Docker 节点默认不提供整形能力 |
| `volumeGiB` | 否 | 0 至 200 GiB，非零要求模板有持久卷挂载点及节点有容量插件，会和临时磁盘一起预占磁盘额度 |
| `portCount` | 否 | 0 至 10，0 沿用端口设置；正数只发布列表中前 N 个非 `NONE` 端口，其余设为 `NONE`。超过可发布数量返回 400 |
| `templateVersion` | 否 | 不传时解析为提交瞬间的当前版本，并在响应中固化 |
| `resources` | 是 | 必须通过单环境范围、项目配额和节点能力校验 |
| `env` | 否 | 只接受模板 `allowedEnv` 列出的普通变量，名称不能重复；默认仅 `APP_ENV`、`TZ`，不得传密码 |
| `ports` | 否 | 省略继承模板。传入时名称、协议与端口须匹配模板；空数组不发布端口 |
| `healthCheck` | 否 | HTTP 检查引用已声明的 TCP 端口名，省略时继承适用的模板检查 |
| `lifecycle` | 否 | TTL 600-2592000 秒，省略则采用项目默认值（初始 86400），从创建时起算。停止宽限 1-300 秒，默认 20。`deleteOnExpiry` 只能为 true |
| `labels` | 否 | 最多 32 个；不能使用 `platform.*`、`com.mianyu.*` 保留前缀 |
| `callback.webhookId` | 否 | 必须引用项目管理员预登记且启用的 Webhook |

`exposure` 可取：

- `NONE`：不创建入口。
- `PROJECT`：默认在 Docker 宿主机 `127.0.0.1` 随机端口发布，不是远程调用方的本机地址。
- `PUBLIC`：默认返回 403。管理员开启后直接绑定宿主机 `0.0.0.0`，不会自动附加 TLS 或鉴权网关。

调用方不能指定 `hostPort`。可由管理员配置节点独立端口池，否则由 Docker 自动分配。使用详情的 `status.endpoints` 读取实际访问地址，不要直接使用 `spec.hostPorts`。

### 4.3 默认模板范围

`tpl_nginx` v1 使用 `nginxinc/nginx-unprivileged:alpine`。CPU 100-2000 毫核，步长 100；内存 128-4096 MiB；`limits.pids` 64-4096，默认 256。全局上限分别为 8000 毫核和 32768 MiB，模板与剩余容量可以更低。

默认省略 `ephemeralDiskGiB` 或传 0，使用只读根文件系统和受限 tmpfs。手动启用底层配额并通过验证后，模板允许 1-20 GiB 可写层；未启用时申请正数返回 422。`image` 返回 403；`env[].valueFrom` 返回 422。命令、运行用户和持久卷挂载路径只由管理员在模板中设置，对接方不能覆盖。模板更新、停用或归档不改写既有环境的配置。

### 4.4 响应

```json
{
  "environmentId": "env_01K0B8P7P0M2",
  "operationId": "op_01K0B8P7P5Q9",
  "phase": "PENDING",
  "status": "QUEUED",
  "resolvedTemplateVersion": 1,
  "createdAt": "2026-07-25T08:30:00Z"
}
```

## 5. 查询环境详情

```http
GET /api/v1/environments/env_01K0B8P7P0M2 HTTP/1.1
Authorization: Bearer {access_token}
```

```http
HTTP/1.1 200 OK
ETag: "revision-1"
```

```json
{
  "id": "env_01K0B8P7P0M2",
  "projectId": "prj_demo",
  "clientReferenceId": "order-20260725-0001",
  "name": "order-service-dev",
  "revision": 1,
  "resourceRevision": 5,
  "spec": {
    "templateId": "tpl_nginx",
    "templateVersion": 1,
    "resolvedImage": "nginxinc/nginx-unprivileged:alpine",
    "readOnlyRootFilesystem": true,
    "resources": {
      "requests": {
        "cpuMilli": 500,
        "memoryMiB": 512
      },
      "limits": {
        "cpuMilli": 500,
        "memoryMiB": 512,
        "pids": 256
      }
    }
  },
  "status": {
    "desiredState": "RUNNING",
    "phase": "RUNNING",
    "observedRevision": 1,
    "nodeId": "local-node-1",
    "startedAt": "2026-07-25T08:30:12Z",
    "expiresAt": "2026-07-26T08:30:00Z",
    "endpoints": [
      {
        "name": "http",
        "protocol": "TCP",
        "containerPort": 8080,
        "exposure": "PROJECT",
        "host": "127.0.0.1",
        "hostPort": 31415,
        "url": "http://127.0.0.1:31415"
      }
    ]
  },
  "createdAt": "2026-07-25T08:30:00Z",
  "updatedAt": "2026-07-25T08:30:12Z"
}
```

`desiredState` 与 `phase` 必须分别判断。例如 `desiredState=RUNNING` 且 `phase=FAILED` 表示调用方希望运行，但平台未能达到目标。

示例省略部分 `spec` 字段。配置版本 `revision` 用于改配；`observedRevision` 是已确认执行的版本；`resourceRevision` 随状态事件增加。普通环境变量会保存在数据库并随详情和列表返回，不要传入敏感值。端口应在每次启动后重新查询。

## 6. 环境状态

| Phase | 含义 |
|---|---|
| `PENDING` | 已接收，等待处理 |
| `SCHEDULING` | 保留值；当前在受理事务内选择并预占节点 |
| `PULLING_IMAGE` | 正在拉取或验证镜像 |
| `PROVISIONING` | 正在创建网络和容器，或正在启动 |
| `RUNNING` | 容器运行且通过启动检查 |
| `STOPPING` | 正在停止 |
| `STOPPED` | 已停止，可再次启动 |
| `UPDATING` | 正在应用新 revision |
| `EXPIRING` | TTL 已到期，进入回收 |
| `FAILED` | 创建或运行失败，查看 `reason` 和关联操作 |
| `DELETING` | 正在删除并回收资源 |
| `DELETED` | 资源已回收，列表不再显示，详情和历史记录仍保留 |

调用方首先应以关联操作的 `status` 判断命令是否执行成功，再按操作类型确认环境阶段：

| 操作 | 操作成功 | 预期环境阶段 |
|---|---|---|
| 创建、启动、重启 | `SUCCEEDED` | `RUNNING` |
| 更新 | `SUCCEEDED` | 保持原 `desiredState`，通常为 `RUNNING` 或 `STOPPED` |
| 停止 | `SUCCEEDED` | `STOPPED` |
| 删除 | `SUCCEEDED` | `DELETED` |
| 失败操作重试 | 新操作 `SUCCEEDED` | 取决于被重试的原操作类型 |

操作 `status=FAILED` 表示本次命令失败；环境 `phase=FAILED` 表示环境当前故障。其他非终态组合均视为处理中，调用方不应只用一个统一的 phase 判断所有动作。

## 7. 查询异步操作

```http
GET /api/v1/operations/op_01K0B8P7P5Q9 HTTP/1.1
Authorization: Bearer {access_token}
```

```json
{
  "id": "op_01K0B8P7P5Q9",
  "projectId": "prj_demo",
  "targetRevision": 1,
  "type": "CREATE_ENVIRONMENT",
  "resourceId": "env_01K0B8P7P0M2",
  "environmentName": "order-service-dev",
  "status": "FAILED",
  "progress": 30,
  "error": {
    "code": "IMAGE_PULL_FAILED",
    "message": "node could not complete CREATE",
    "retryable": true
  },
  "createdAt": "2026-07-25T08:30:00Z",
  "finishedAt": "2026-07-25T08:31:15Z"
}
```

操作状态：`QUEUED`、`RUNNING`、`SUCCEEDED`、`FAILED`、`CANCELED`。

### 7.1 重试终态失败操作

网络超时重放与终态失败重试是两件事。重发原创建请求和原 `Idempotency-Key` 只会返回原环境及原操作，不会执行第二次。只有操作为 `FAILED`、`error.retryable=true`、目标环境尚未删除且 revision 未变化时，才可显式请求重试：

```http
POST /api/v1/operations/op_01K0B8P7P5Q9/actions/retry HTTP/1.1
Authorization: Bearer {access_token}
Idempotency-Key: retry-op-01K0B8P7P5Q9-01
```

```json
{
  "operationId": "op_01K0E9Q2W8A1",
  "environmentId": "env_01K0B8P7P0M2",
  "phase": "PENDING",
  "createdAt": "2026-07-25T08:32:00Z",
  "retriedOperationId": "op_01K0B8P7P5Q9",
  "resourceId": "env_01K0B8P7P0M2",
  "status": "QUEUED"
}
```

重试需要原操作的权限、新的幂等键，并返回新的 `operationId`。只能重试当前版本最近一次可重试的失败操作，否则返回 `409 STATE_CONFLICT`。创建失败且清理未确认时应先请求删除，平台不会提前释放预占。

### 7.2 查询项目操作历史

```http
GET /api/v1/projects/prj_demo/operations?environmentId=env_01K0B8P7P0M2&status=FAILED&limit=20 HTTP/1.1
Authorization: Bearer {access_token}
```

`environmentId` 和 `status` 均可省略。`status` 为操作状态，不是环境阶段。`limit` 默认 50，范围 1 至 200。返回 `{"items":[...],"nextCursor":"..."}`，每项均为第 7 节的操作对象，含 `environmentName`。已删除环境仍可查询历史，名称可以复用，请用 `resourceId` 标识环境。

按创建时间和操作 ID 倒序排列。下一页保留原查询条件并传入 URL 编码后的 `cursor={nextCursor}`；空串表示结束。无效游标、未知状态或错误页长返回 400。筛选执行中任务时状态可能变化，刷新时从第一页重新查询。

## 8. 更新环境

仅在 `RUNNING` 或 `STOPPED` 时允许更新。使用部分 JSON 对象并携带详情接口返回的 ETag。未传字段保留，不支持用 `null` 删除字段：

```http
PATCH /api/v1/environments/env_01K0B8P7P0M2 HTTP/1.1
Authorization: Bearer {access_token}
Content-Type: application/merge-patch+json
Idempotency-Key: resize-order-20260725-01
If-Match: "revision-1"
```

```json
{
  "resources": {
    "requests": {
      "cpuMilli": 1000,
      "memoryMiB": 1024
    },
    "limits": {
      "cpuMilli": 1000,
      "memoryMiB": 1024,
      "pids": 256
    }
  },
  "lifecycle": {
    "ttlSeconds": 172800
  }
}
```

更新规则：

- 支持 CPU、内存、PID 和生命周期。变更资源时先留足新旧配置中的较大值，运行时确认后释放差额。TTL 从最初创建时刻起算，不是从本次改配起算。
- 不能更改临时磁盘、镜像、命令、环境变量、端口或网络。
- 缺少 `If-Match` 返回 428，版本不一致返回 `412 SPEC_VERSION_CONFLICT`。
- 返回格式与创建相同，为 `202` 加新的 `operationId`。

## 9. 启停、重启和删除

### 9.1 启动

```http
POST /api/v1/environments/{environmentId}/actions/start
Authorization: Bearer {access_token}
Idempotency-Key: start-{business-id}
```

### 9.2 停止

```http
POST /api/v1/environments/{environmentId}/actions/stop
Authorization: Bearer {access_token}
Content-Type: application/json
Idempotency-Key: stop-{business-id}

{"gracePeriodSeconds": 20}
```

### 9.3 重启

```http
POST /api/v1/environments/{environmentId}/actions/restart
Authorization: Bearer {access_token}
Idempotency-Key: restart-{business-id}
```

### 9.4 删除

```http
DELETE /api/v1/environments/{environmentId}
Authorization: Bearer {access_token}
Idempotency-Key: delete-{business-id}
```

重复删除返回之前的操作或当前删除状态。删除时会取消进行中的环境操作，待 Agent 确认容器、网络和持久卷清理完成后释放配额。已确认清理的失败环境可以直接完成删除。存在运行中工具任务时先等待任务结束。

### 9.5 重装与端口调整

两个动作都需要 `environment:write`、新幂等键和当前详情返回的 `ETag`。仅支持 `RUNNING` 和 `STOPPED`。**会重建容器并丢失临时数据**，命名卷和到期日保留，完成后维持原运行或停止目标。成功受理返回 202，缺少 `If-Match` 返回 428，版本不符返回 412。提交前备份，提交后轮询任务并重新查询端点。

```http
POST /api/v1/environments/{environmentId}/actions/ports HTTP/1.1
Authorization: Bearer {access_token}
Content-Type: application/json
Idempotency-Key: ports-{business-id}
If-Match: "revision-1"

{"ports":[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"PROJECT"}]}
```

`ports` 为完整端口列表，名称、协议、容器端口必须来自原模板版本。将 `exposure` 设为 `NONE` 取消发布而保留健康检查引用的端口。订单环境还受套餐端口数限制。

```http
POST /api/v1/environments/{environmentId}/actions/reinstall HTTP/1.1
Authorization: Bearer {access_token}
Content-Type: application/json
Idempotency-Key: reinstall-{business-id}
If-Match: "revision-2"

{}
```

### 克隆配置

读取源环境的 ETag，再向同一项目创建独立环境。需要 `environment:read` 与 `environment:write`，源环境须为普通、已稳定运行或已停止的环境，原模板版本仍须可用。订单环境应重新下单。

```http
POST /api/v1/environments/{environmentId}/actions/clone HTTP/1.1
Authorization: Bearer <access_token>
Content-Type: application/json
Idempotency-Key: copy-dev-001
If-Match: "revision-1"

{"name":"dev-copy","ttlSeconds":3600}
```

可选 `nodeId`，省略时重新调度。省略 `ttlSeconds` 时按源配置的完整 TTL 从新创建时间开始计；不复制业务编号、回调或域名。**只复制配置，持久卷不复制数据**。`202` 中的 `environmentId` 是新环境，`operationId` 用于轮询。携数据克隆和冷迁移使用[管理员工具](../tools.md)，机器客户端不能传非空 `backupId` 或设置 `migrate: true`。

`uploadMbps`、`downloadMbps`、`volumeGiB` 是创建请求顶层字段，不能用 PATCH 修改。缺少能力返回 `422`，容量不足返回 `503`。参见[运行时配置](../runtime-v2.md)。

## 10. 列表、事件与日志

列表查询示例：

```http
GET /api/v1/projects/{projectId}/environments?phase=RUNNING&clientReferenceId=order-20260725-0001&limit=50
GET /api/v1/projects/{projectId}/environments?q=web&sort=expiry&limit=20
```

`q` 是名称、环境 ID、业务编号或模板 ID 的不区分大小写子串，最多 128 字节。`sort` 可取 `latest`（默认，最新创建）、`oldest`（最早创建）、`expiry`（最早到期）。同一时刻以环境 ID 打破并列。翻页时保持筛选和排序不变；切换条件后从首页重新查询。

响应：

```json
{
  "items": [],
  "nextCursor": ""
}
```

列表和事件的 `limit` 默认 50，范围 1-200。将非空的 `nextCursor` 按查询参数编码后透传；为空则结束。事件查询：

```http
GET /api/v1/environments/{environmentId}/events?limit=100&cursor={cursor}
```

日志查询建议使用时间游标，不用行号作为稳定游标：

```http
GET /api/v1/environments/{environmentId}/logs?since=2026-07-25T08:30:00Z&limit=1000
```

日志需要 `environment:logs`，`limit` 默认 200，范围 1-1000。响应为 `{"items":["..."]}`，最多读取 256 KiB 的日志帧。仅对部分敏感关键词做整帧遮蔽，不能替代应用自身的保密措施。Agent 繁忙或离线时可能返回 503。

## 11. 幂等与并发控制

幂等作用域为：`租户 + HTTP 方法 + 规范化路径 + Idempotency-Key`。

- 默认保存 24 小时，具体时间由服务端响应文档声明。
- 相同 Key、请求体和 `If-Match` 返回首次受理的状态码和响应。
- 相同 Key 但请求体或 `If-Match` 不同，返回 `409 IDEMPOTENCY_KEY_REUSED`。
- 服务端保存规范化请求体摘要，不在幂等记录中保存敏感明文。
- 网络超时后，对接方必须使用相同 Key 重试，不能生成新 Key。
- 原操作已经终态失败时，同一 Key 仍只返回原响应；要再次执行必须调用操作重试接口并使用新的 Key。
- 更新使用 `If-Match`，避免两个调用方互相覆盖配置。

## 12. 错误结构与错误码

```json
{
  "error": {
    "code": "QUOTA_EXCEEDED",
    "message": "project quota exceeded",
    "retryable": false
  },
  "requestId": "req_01K0C"
}
```

| HTTP | 业务码 | 是否建议重试 | 含义 |
|---:|---|---|---|
| 400 | `VALIDATION_ERROR` | 否 | 格式、单位或字段约束错误 |
| 401 | `UNAUTHORIZED` | 获取新 Token 后 | 未认证或 Token 失效 |
| 403 | `FORBIDDEN` | 否 | scope、角色或对象权限不足 |
| 404 | `ENVIRONMENT_NOT_FOUND` | 否 | 环境不存在或无权查看 |
| 404 | `OPERATION_NOT_FOUND` | 否 | 操作不存在或无权查看 |
| 409 | `STATE_CONFLICT` | 查询状态后决定 | 当前状态不允许操作 |
| 409 | `QUOTA_EXCEEDED` | 释放或提高配额后 | 项目配额不足 |
| 409 | `IDEMPOTENCY_KEY_REUSED` | 否 | 同 Key 被不同请求复用 |
| 412 | `SPEC_VERSION_CONFLICT` | 重新 GET 后 | ETag/revision 已变化 |
| 422 | `CAPABILITY_UNSUPPORTED` | 修改配置后 | 无节点支持请求的能力 |
| 428 | `SPEC_VERSION_CONFLICT` | 先 GET | 更新缺少 If-Match |
| 503 | `CAPACITY_UNAVAILABLE` | 是 | 当前无可调度容量 |
| 429 | `RATE_LIMITED` | 是 | 达到令牌或 API 请求限额，按 `Retry-After` 等待 |
| 503 | `RUNTIME_UNAVAILABLE` | 是 | 工作节点或运行时暂不可用 |

异步操作常见错误：`IMAGE_PULL_FAILED`、`CONTAINER_CREATE_FAILED`、`CONTAINER_START_FAILED`、`RUNTIME_ERROR`、`CLEANUP_FAILED`。

503 或请求结果未知时可按指数退避和随机抖动重发原请求，并复用原 `Idempotency-Key`。异步操作已明确进入 `FAILED` 后，不得靠重发原创建请求重试；仅当 `retryable=true` 时调用操作重试接口。

## 13. Webhook

默认关闭。管理员在 `.env` 中同时配置 `WEBHOOK_ID`、`WEBHOOK_URL`（HTTPS）和 `WEBHOOK_SECRET` 并重新执行安装器。创建环境时增加 `"callback":{"webhookId":"wh_platform_events"}`，其中 ID 必须与配置一致。不能提交任意 URL。当前仅投递 `environment.status.changed`，操作终态仍可轮询确认。

事件示例：

```json
{
  "eventId": "evt_01K0D",
  "eventType": "environment.status.changed",
  "schemaVersion": "1.0",
  "occurredAt": "2026-07-25T08:30:12Z",
  "projectId": "prj_demo",
  "resourceRevision": 5,
  "data": {
    "environmentId": "env_01K0B8P7P0M2",
    "previousPhase": "PROVISIONING",
    "currentPhase": "RUNNING",
    "operationId": "op_01K0B8P7P5Q9"
  }
}
```

请求 Header：

```http
X-Webhook-Event-ID: evt_01K0D
X-Webhook-Timestamp: 1784968212
X-Webhook-Signature: v1={hex-hmac-sha256}
```

签名内容为：

```text
HMAC-SHA256(webhookSecret, timestamp + "." + rawRequestBody)
```

接收方必须：

1. 使用原始请求体校验签名，并使用恒定时间比较。
2. 校验时间戳在允许窗口内，建议 5 分钟。
3. 按 `eventId` 去重后再执行业务动作。
4. 在 5 秒内返回 2xx；耗时业务放入自己的异步队列。

Webhook 可能重复或乱序。非 2xx 或超时分别于 1 分钟、5 分钟、30 分钟、2 小时、12 小时后重投，不跟随重定向。仍失败则标记为 `DEAD`，应通过接口对账。接收方先按 `eventId` 去重，再按同一资源单调递增的 `resourceRevision` 拒绝旧状态覆盖新状态；`occurredAt` 仅用于展示和审计。

## 14. 最小联调流程

1. 获取 Access Token，查询模板和项目配额。
2. 使用唯一 `Idempotency-Key` 创建一个 CPU 500m、内存 512 MiB 且 request 等于 limit 的测试环境。
3. 轮询 `operationId`，如启用 Webhook 则验证签名和重复事件去重。
4. 环境进入 `RUNNING` 后使用详情接口取得平台分配的 endpoint。
5. 更新 CPU/内存并使用 `If-Match` 验证并发冲突处理。
6. 执行停止、启动、删除，确认重复请求不会重复产生资源。
7. 覆盖配额不足、镜像拉取失败、节点不可用和 TTL 到期场景。

## 15. 联调验收项

- CPU、内存、PID 和临时磁盘的传入单位及实际限制一致。
- 同一幂等键并发创建只产生一个环境。
- 对接方能区分 HTTP 接收成功、操作成功和环境运行成功。
- 401、403、409、412、422、428、503 均按约定处理。
- 除令牌签发外，凭证不应出现在业务响应、事件或日志中。
- Webhook 可验证签名、抵御重放并按 `eventId` 去重。
- 删除和 TTL 到期后不残留容器、入口、网络、临时卷或配额预占。

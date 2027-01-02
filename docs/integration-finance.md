# mianyuDocker × ojoti/mianyu-idc 集成契约

本文件定义容器云与 [ojoti/mianyu-idc](https://github.com/ojoti/mianyu-idc) 财务系统的最小可用边界。财务系统负责客户、商品、收款、账期和业务订单；mianyuDocker 负责容器环境、节点 Agent、资源配额、任务执行和运行状态。双方都可以独立部署，不能假设共享数据库。

## 1. 两种部署模式

### 独立控制面模式（默认）

财务系统调用 mianyuDocker 的 OAuth 商业 API：

```text
财务系统 -> OAuth /api/v1/projects/{projectId} -> mianyuDocker 控制面
                                                  -> Agent -> Docker Engine
```

推荐用于新接入。财务系统只保存业务订单号、客户 ID、套餐快照和 `operationId`，不接触 Docker socket。

### 财务系统直管 Agent 模式

财务系统本身作为业务主控，直接管理已有被控 Agent，或在财务系统内实现一个兼容适配层。当前仓库实际暴露的 Agent 内部接口仍挂在控制面地址上；若由财务系统接管，必须保证同一 Agent 不再同时回连旧控制面：

```text
财务系统主控 -> /internal/v1/agents/* -> 被控 Agent -> Docker Engine
```

原有独立控制面和 Agent 模式继续保留。一个 Agent 同一时刻只能绑定一个有效主控租约；切换主控前应先撤销旧租约，不能让两个主控同时执行写操作。

## 2. 独立控制面推荐 API

所有请求使用服务端 OAuth `client_credentials`，令牌只放在服务端。每个改变状态的请求都带稳定的 `Idempotency-Key`，超时重试前先复用同一键。

| 业务动作 | 方法 | 说明 |
| --- | --- | --- |
| 获取令牌 | `POST /oauth2/token` | 请求 `commerce:write environment:read` |
| 查询套餐 | `GET /api/v1/projects/{projectId}/products` | 固化 `productId` 和资源快照 |
| 开通 | `POST /api/v1/projects/{projectId}/orders` | 返回 `202`、`orderId`、`environmentId`、`operationId` |
| 查询状态 | `GET /api/v1/operations/{operationId}`、`GET /api/v1/environments/{environmentId}` | 以 `SUCCEEDED` 和环境状态为准 |
| 续期 | `POST /api/v1/projects/{projectId}/orders/{orderId}/renew` | 已确认收款后调用 |
| 改配/冻结/解冻 | `POST /api/v1/projects/{projectId}/orders/{orderId}/adjust` | `change-plan` 返回异步操作 |
| 停复机 | `POST /api/v1/environments/{environmentId}/actions/stop`、`/actions/start` | 停机不释放配额；商业冻结优先调用订单 `freeze` |
| 解除/销毁 | `DELETE /api/v1/environments/{environmentId}` | 删除完成后再释放业务侧资源 |

开通请求中的 CPU 使用 `cpuMilli`（500 表示 0.5 核）；套餐订单资源使用 `cpu` 核数。内存单位为 `memoryMiB`，临时盘和持久卷为 `diskGiB` / `volumeGiB`，速率为 `uploadMbps` / `downloadMbps`。`202` 只表示已入队，不表示容器已经可用。

## 3. Agent 直管最小协议

直管协议使用内部 HTTPS，建议 mTLS；至少校验 `Authorization: Bearer`、Agent ID、主控租约和请求时间窗。下面的路径是现有内部契约的语义名称，具体 JSON 字段以运行中的 `api/openapi.yaml` 和 `docs/fleet.md` 为准。

| 阶段 | 方法 | 必备语义 |
| --- | --- | --- |
| 注册 | `POST /internal/v1/agents/register` | Agent 提交稳定 `id`、名称、地址、容量、能力和 Docker 版本；控制面返回 `204`，注册凭据由节点管理界面单独签发 |
| 心跳 | `POST /internal/v1/agents/{agentId}/heartbeat` | 以 Bearer Agent 凭据发送在线状态；控制面刷新节点心跳 |
| 领任务 | `POST /internal/v1/agents/{agentId}/tasks/lease?lane=work` | 按 `work`、`tools-first` 或 `logs` lane 原子领取任务；无任务返回 `204` |
| 进度/回报 | `POST /internal/v1/agents/{agentId}/tasks/{taskId}/progress`、`/result` | 携带 `leaseToken`、阶段/进度或结果、端点和结构化错误；重复回报按任务租约处理 |
| 节点状态 | `POST /internal/v1/agents/{agentId}/targets`、`/samples` | 上报托管目标和采样；控制面通过心跳、目标与采样汇总节点状态，没有独立的 `GET .../status` 路由 |

### 鉴权、租约和重试

- 注册凭据只用于注册，日常请求使用节点 Bearer 凭据；生产环境建议在此基础上增加 mTLS 和来源网段限制。
- 每个任务带 `leaseToken` 和 `revision`。任务租约过期、Agent 失联或版本落后时先重新读取任务与环境状态，主控不得静默执行旧写操作。
- 网络超时可用同一幂等键重试；`409` 先重新读取任务和环境状态，不能盲目创建第二个容器。
- 心跳只证明 Agent 可达，不等于容器健康。主控应以任务回报、环境状态和 Docker 检查结果综合判断。
- 任务领取后若执行时间超过租约，回报会被拒绝或标记为过期；主控可重发未确认任务，但创建类任务必须按容器标签和卷标签复核，防止重复创建。

### 创建和电源动作

任务 payload 至少包含 `taskId`、`environmentId`、`revision`、模板镜像、CPU/内存限制、端口策略、卷声明和生命周期。创建必须使用稳定容器名或标签：

```json
{
  "action": "create",
  "environmentId": "env_01",
  "revision": 3,
  "resources": {"cpuMilli": 500, "memoryMiB": 512, "pids": 256},
  "lifecycle": {"ttlSeconds": 3600}
}
```

电源动作使用同一环境版本：

```json
{"action":"start","environmentId":"env_01","revision":3}
{"action":"stop","environmentId":"env_01","revision":3}
{"action":"restart","environmentId":"env_01","revision":3}
```

Agent 应返回 `accepted`、`running`、`stopped`、`deleted` 或结构化失败码。创建超时不能直接删除卷；先按标签查找并复用已有容器。停机不代表删除，删除才释放配额和持久卷。

## 4. 财务状态映射

| 财务事件 | 推荐动作 | 备注 |
| --- | --- | --- |
| 收款确认 | `POST orders` | 业务订单号写入幂等键或订单字段 |
| 续费成功 | `POST .../renew` | 查询新 `expiresAt` |
| 欠费/人工冻结 | `adjust freeze` | 不等同于用户主动停机 |
| 补款/解冻 | `adjust unfreeze` | 仍需检查到期、客户禁用和流量限制 |
| 到期 | 查询 `suspension=EXPIRED` | 平台按保留期停机并回收 |
| 退款/销毁 | `DELETE environment` | 等待删除操作成功再关业务订单 |

财务系统应保存 `orderId`、`environmentId`、`operationId`、最近一次 `revision`、最后状态时间和 `requestId`。Webhook 或轮询都必须按事件/操作 ID 去重。不要把“请求已受理”当作“开通成功”。

## 5. 离线验收清单

在提交或发布前可完全离线检查：

```bash
go mod verify
go vet ./...
go test -count=1 ./...
git diff --check
```

有 PostgreSQL 时再运行完整集成测试；有 Linux Docker 主机时运行 `bash install.sh --smoke-test` 和 Docker 专项测试。没有真实 Docker、S3、DNS、TLS 或跨节点环境时，只能声称模拟和单元测试通过，不能声称生产验收完成。

## 6. 安全边界

财务系统和控制面之间使用 HTTPS、最小 OAuth scope、来源网段限制和服务端密钥存储。Agent 直管接口必须放在内网或 mTLS 后面。Docker socket 等价于宿主机管理员权限；该平台不是对抗恶意租户的内核沙箱。任何凭据、SSO 票据和一次性链接都不得写入日志。

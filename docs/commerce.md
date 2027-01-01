# mianyuDocker v1.4 业务系统对接

业务系统负责用户身份、收款和退款。平台负责按套餐创建环境、限制额度、记录有效期、统计流量、执行暂停和回收，并向客户提供独立面板。这里的“续费”指已确认收款后延长有效期，**接口不会自动扣款**。

完整字段、权限和返回值见 [OpenAPI 3.1 定义](../api/openapi.yaml)。运行中的控制面也在 `GET /openapi.yaml` 提供相同定义。以下以项目 `prj_demo`、客户 `alex`、套餐 `small` 为例。

## 一、开通前准备

1. 使用安装工具启动控制面、PostgreSQL 和节点 Agent，确认 `/readyz` 返回 `200`。升级时应用包含 `005_fleet.sql` 和 `006_commerce.sql` 的完整迁移目录。不要单独执行商业模块的迁移。
2. 设置 `PUBLIC_BASE_URL` 为浏览器实际可访问的站点根地址，例如 `https://cloud.example.com`，不带 `/portal/`。生产环境使用 HTTPS。反向代理需保留原始 `Host`，转发 `/portal/`、`/api/v1/` 和 `/oauth2/token`，不缓存登录及 API 响应。
3. 管理控制台的“产品套餐”中新增 `small`，选择一个生效模板，例如 `tpl_nginx`，填写 `0.5` 核、`512 MiB` 内存、`0 GiB` 临时磁盘、月流量 `100 GiB`、`1` 个发布端口、有效期 `30` 天、到期保留 `3` 天，并上架。
4. 在“客户管理”新增 `alex` 并启用。客户 ID 使用业务系统中的稳定标识，避免使用手机号、邮箱等个人信息。客户额度中的 `0` 表示不单独限制，仍受项目配额、模板策略和节点容量限制。停机后资源仍计入客户额度，直至环境完成删除。
5. 为服务端调用方分配 `commerce:write` 和 `environment:read`。不要把客户端凭据、OAuth 令牌或控制台 Cookie 发给浏览器。`commerce:write` 能访问项目内所有客户订单，还能生成任意已启用客户的登录链接。

管理控制台支持直接快速开通、下架套餐、禁用客户、续费和生成一次性链接。客户及套餐属于管理员维护的基础数据，第三方 OAuth 客户端不能调用控制台管理接口。模板停用或修订导致规格不再匹配时，公共套餐列表会自动隐藏受影响的套餐，管理台标为“模板失效”。恢复模板或调整套餐后会重新检查。删除套餐不会修改历史快照；仍有未释放环境的客户不能删除。删除后 ID 保留，不可复用。

## 二、接口速查

下表中的 `P` 表示 `/api/v1/projects/{projectId}`。默认用 JSON 请求和响应，令牌接口使用表单。

| 方法与路径 | 权限 | 成功返回 |
| --- | --- | --- |
| `POST /oauth2/token` | 客户端凭据 | `200`，令牌与有效期 |
| `GET P/products` | `environment:read` | `200`，上架套餐 `items` |
| `POST P/orders` | `commerce:write` | `202`，订单号、环境 ID、操作 ID |
| `GET P/orders?userId=alex&limit=50&cursor=...` | `commerce:write` | `200`，订单列表及 `nextCursor` |
| `GET P/orders/{orderId}` | `commerce:write` | `200`，套餐快照、到期日、状态及流量 |
| `POST P/orders/{orderId}/renew` | `commerce:write` | `200`，本笔续费后的 `expiresAt` |
| `POST P/sso` | `commerce:write` | `200`，一次性 `url`、失效时间 |
| `GET /api/v1/operations/{operationId}` | `environment:read` | `200`，任务最终结果 |
| `GET /api/v1/environments/{environmentId}/metrics` | `environment:read` | `200`，最近采样及 UTC 本月累计流量 |

订单列表默认每页 50 条，上限 200 条；按订单号升序排列，下一次请求透传 `nextCursor`，为空则读取完毕。省略 `userId` 会返回整个项目的订单，含历史订单。业务系统必须根据当前登录人的身份限制读取范围。

## 三、调用示例

示例在服务端 Bash 环境执行，需要 `curl` 和 `jq`。预先通过安全配置注入 `API_CLIENT_ID` 和 `API_CLIENT_SECRET`。示例不打印令牌。

```bash
BASE=https://cloud.example.com
P="$BASE/api/v1/projects/prj_demo"
TOKEN="$(curl -fsS "$BASE/oauth2/token" \
  --data-urlencode grant_type=client_credentials \
  --data-urlencode "client_id=$API_CLIENT_ID" \
  --data-urlencode "client_secret=$API_CLIENT_SECRET" \
  --data-urlencode 'scope=environment:read commerce:write' | jq -er .access_token)"
api() {
  curl --fail-with-body -sS -H "Authorization: Bearer $TOKEN" \
    -H "Content-Type: application/json" "$@"
}
api "$P/products"
```

### 开通与查询

先在业务数据库中持久化订单号和幂等键。收到支付成功事件后再下单。网络异常时重用原键和原请求体。

```bash
accepted="$(api "$P/orders" -H 'Idempotency-Key: provision-invoice-1' \
  -d '{"orderId":"invoice-1","userId":"alex","productId":"small","cpu":0.5,"memoryMiB":512}')"
operation="$(jq -er .operationId <<<"$accepted")"
environment="$(jq -er .environmentId <<<"$accepted")"
api "$BASE/api/v1/operations/$operation"
api "$P/orders/invoice-1"
api "$BASE/api/v1/environments/$environment/metrics?limit=120"
```

`202` 仅表示订单、环境、配额预留和任务已一起提交。以退避间隔查询 `operationId`：`QUEUED`、`RUNNING` 尚未结束，`SUCCEEDED` 才确认开通，`FAILED` 或 `CANCELED` 应进入业务补偿流程。调度前的失败会回滚整个事务；任务执行失败后应检查已有订单和错误信息，不能重复开新订单。

| 开通字段 | 约束 |
| --- | --- |
| `orderId`、`userId`、`productId` | 必填，1 至 96 位，首字符为英文字母或数字，其余可包含英文句点、下划线、连字符。订单号在项目内永久唯一 |
| `name` | 可选，省略则自动生成。指定时为 1 至 63 个小写字母、数字或连字符，首尾不能为连字符 |
| `nodeId`、`region` | 可选，分别指定节点、区域；若同时填写，两项都必须满足。省略则自动调度 |
| `templateId`、`durationDays` | 可选，传入时须匹配套餐。有效期 1 至 3650 天，额外保留 0 至 365 天由套餐决定 |
| `cpu` | 核数，范围 0.1 至 8，步长 0.1。**不同于普通环境接口的 `cpuMilli`**，如 0.5 核对应 500 毫核 |
| `memoryMiB`、`diskGiB` | 内存 128 至 32768 MiB，临时磁盘 0 至 200 GiB。非零磁盘需要节点支持硬配额 |
| `portCount` | 0 至 10。0 使用模板默认发布策略，正数选择前 N 个非 `NONE` 端口，不得超出模板声明数量 |
| `trafficGiB` | 每个环境每 UTC 自然月的收发字节合计额度，0 不限。1 GiB = 1,073,741,824 字节 |
| `bandwidthMbps` | 合同带宽，仅记录，不执行网络限速 |

资源字段均可省略，显式值与套餐不一致时返回 `400`。开通按生效模板校验并固化套餐快照。禁止公网发布时，订单将模板中的 `PUBLIC` 端口收窄为 `PROJECT`，仅绑定宿主机回环地址。普通环境创建仍按原接口拒绝未授权的 `PUBLIC` 端口。

订单环境的列表和详情会返回 `orderId`，普通环境即使设置了 `clientReferenceId` 也不会返回该字段。控制台通过“关联订单”查看套餐快照。订单环境不接受普通 `PATCH` 改配或修改 TTL；可授权管理员在合同范围内调整端口、重装环境。有效期以 `order.expiresAt` 或 `environment.status.expiresAt` 为准，不能根据 `spec.lifecycle.ttlSeconds` 反算，尤其是超过 30 天的套餐或已续费订单。

### 续费

```bash
api "$P/orders/invoice-1/renew" -H 'Idempotency-Key: payment-2' -d '{"days":30}'
```

天数是 1 至 3650 的整数。从原到期时间与当前时间的较晚者起算；保留期内续费不会扣除已过期天数。已回收、正在删除、超过保留期或客户已被禁用时不允许新续费。续费成功不代表容器立即启动，调度器会按以下策略检查。

| `suspension` | 行为 |
| --- | --- |
| 空字符串 | 未受商业策略限制，实际运行状态读 `phase` |
| `TRAFFIC` | 本月流量达到上限，排队停机；下个 UTC 月清零后可恢复。续费不会重置流量 |
| `DISABLED` | 客户、项目或租户停用，暂停环境。禁用客户还会撤销登录票据和面板会话 |
| `EXPIRED` | 到期暂停；`purgeAt` 为回收时间，保留 0 天时到期直接进入删除流程 |
| `CLOSED` | 已进入删除流程或已删除，不可续费或启动 |

控制器只自动恢复商业策略主动停掉的运行中环境，手动停机的环境不会自动启动。仍有其他限制、节点离线或公网策略发生变化时，不保证即时恢复。若环境正在执行工具任务，控制器会先处理其他环境，在工具任务结束或其执行期限届满后重查该环境。流量按 Agent 采样累计，并非实时网络闸门。

### 用户面板单点登录

业务服务端核对当前用户身份后，由服务端决定 `userId`，不得直接使用网页提交的任意客户 ID。调用 `POST P/sso`，请求体 `{"userId":"alex"}`。成功返回：

```json
{
  "url": "https://cloud.example.com/portal/#ticket=EXAMPLE",
  "expiresAt": "2027-02-01T12:01:00Z"
}
```

将浏览器跳转到完整 `url`，不要去掉 `#ticket=...`，不要将 URL 写入应用日志、埋点或客服记录。票据有效 60 秒，只能成功兑换一次，数据库仅保存摘要。面板登录成功后使用路径为 `/portal/` 的独立 `HttpOnly`、`SameSite=Strict` 会话，HTTPS 下启用 `Secure`，有效期 1 小时。退出会撤销当前会话。

客户只能查看自己的订单、资源额度、到期日、端点和流量，并对自己的环境执行启动、停止、重启。面板不下发环境变量、节点 ID、管理凭据；客户会话不能用于控制台或 OAuth API。

## 四、失败与重试

- **开通**：`Idempotency-Key` 为 1 至 128 字符，同项目同路径的成功响应保留 24 小时。超过保留期后用业务订单号查单，避免重复提交。同一订单号即使换键也不会创建第二个环境。
- **续费**：按项目、订单号和幂等键永久去重。每笔付款用一个独立键；相同键、不同天数返回 `409`。同键重放返回原付款完成时的到期日，查询最新到期日用 `GET P/orders/{orderId}`。
- `400` 检查字段、单位、模板约束、幂等键；`401` 重新取令牌；`403` 检查项目、权限或客户状态；`404` 确认套餐、客户、订单存在；`409` 区分额度不足、订单重复、状态冲突、幂等键复用；`422` 检查节点能力；`429` 按 `Retry-After` 退避；`503` 检查可用节点及容量。
- 记录响应的 `requestId`、业务订单号和操作 ID，排查时关联控制台审计及任务记录。不要记录令牌、客户端密钥或 SSO 链接。

# 多节点、调度与运行监控

## 接入节点

每台专用 Linux 工作节点运行一个 Agent，通过 HTTPS 主动访问控制面。无需向网络开放 Docker API。宿主机 Docker socket 等同于主机管理权限，请仅使用受信任的 Agent 镜像及独立工作主机。多副本控制面与节点的升级顺序见[节点运行与故障恢复](runtime-v2.md)。

1. 在控制台「节点与配额」选择「接入节点」，填写唯一 ID、区域、分组、线路和容量策略。ID 由 1 至 63 个小写字母、数字、`-`、`_` 构成，首字符须为字母或数字。登记后立即记录一次性显示的 `node_` 凭证。未完成注册前状态为「未注册」。
2. 在工作节点安装 Docker Engine 及 Docker CLI，准备同版本完整源码，确保能验证控制面的 HTTPS 证书。反向代理需要将 `/internal/v1/agents/` 转发至控制面并保留 `Authorization`。建议只允许工作节点网段访问该路径。
3. 在工作节点源码目录执行下列命令，交互输入凭证。第三个参数是对外端口返回的主机名或 IP，不包含协议或端口。

```bash
sudo bash scripts/join-node.sh https://control.example.com east-1 worker.example.com
```

默认 CPU 为 `nproc * 1000` 毫核，内存为主机总量的 90%。也可明确限定分配基数：

```bash
sudo AGENT_CPU_MILLI=4000 AGENT_MEMORY_MIB=8192 bash scripts/join-node.sh https://control.example.com east-1 worker.example.com
```

脚本使用 Linux 本地 Docker socket，默认从源码构建；可在最后追加已发布且与控制面匹配的版本标签（例如 `v2.0.0-rc.2`），改从 GHCR 拉取镜像。脚本拒绝覆盖已有 Agent。凭证通过临时 `0600` 环境文件传入后删除，不进入命令行。Docker 管理员仍能读取容器环境变量。远程凭证在控制面只保留摘要，本机节点始终使用安装时的 `AGENT_ID` 和 `AGENT_TOKEN`。

4. 等待控制台显示「节点在线」。启动 Agent 容器不等于注册成功。可在工作节点执行 `sudo docker logs --tail 40 mianyu-node-agent` 查看注册状态，检查 DNS、证书、代理和节点 ID。

### 远程节点扩展

每个远程 Agent 使用独立命名卷 `mianyu-node-backups-<节点ID>` 挂载至 `/var/lib/mianyu/backups`，保存本节点的环境备份。在同一台主机上以原 ID 重建 Agent 会重新挂载此卷。控制面数据库快照不包括该卷，也不包括环境数据卷。

以下变量按需在运行接入脚本的受保护环境中设置，确保提权后仍然可见。不要把密钥直接写在命令行、源码目录或构建参数中。

| 变量 | 作用 |
| --- | --- |
| `AGENT_WORKERS` | 并发任务数，默认 `4`，范围 1 至 32。同一环境的操作串行执行，日志单独读取。 |
| `AGENT_DISK_GIB` | 接入脚本默认 `20`，为容器可写层和配额卷合计可预占的容量，按实际主机资源设置。 |
| `AGENT_DISK_QUOTA_SUPPORTED` | 默认 `false`。仅在 Docker 存储驱动已验证支持可写层限额时启用。 |
| `AGENT_QUOTA_VOLUME_DRIVER` | 默认空，填写已验证能执行 `size=<整数>G` 硬配额的 Docker 卷插件名。 |
| `MIANYU_BACKUP_LIMIT_GIB` | 单个归档上限，1 至 64 GiB，默认 `1`。应预留本地临时空间；下调后超出限制的旧备份无法校验或恢复。 |
| `MIANYU_TERMINAL_ENABLED` | 默认 `false`；明确设置 `true` 才允许该节点的受控终端操作。 |
| `MIANYU_REGISTRY_CONFIG` | 项目目录外的专用 Docker `auths` JSON 文件绝对路径，以只读方式挂入 `/etc/mianyu/registry.json`。需允许容器 UID 65532 读取，仅放入本节点所需仓库的最小权限凭据。 |
| `MIANYU_S3_BUCKET`、`MIANYU_S3_REGION`、`MIANYU_S3_ACCESS_KEY`、`MIANYU_S3_SECRET_KEY` | 启用 S3 备份时必须成组提供；为该节点配置独立、限定存储桶及前缀的凭据。 |
| `MIANYU_S3_ENDPOINT` | 可选自定义 HTTPS S3 端点，不含凭据、查询参数或片段。 |

示例：在已有受信任的专用仓库配置时，执行 `sudo MIANYU_REGISTRY_CONFIG=/etc/mianyu/registry.json bash scripts/join-node.sh https://control.example.com east-1 worker.example.com`。S3 凭证由 Docker CLI 按环境变量名传递，不出现在启动命令参数中；Docker 管理员仍可访问容器环境。

配置并发和持久卷时，将示例中的 `quota-plugin` 替换为该主机上实际启用的驱动名：

```bash
sudo AGENT_WORKERS=6 AGENT_DISK_GIB=200 AGENT_QUOTA_VOLUME_DRIVER=quota-plugin \
  bash scripts/join-node.sh https://control.example.com east-1 worker.example.com
```

带宽整形仅供直接运行在 Linux 主机网络命名空间内的 Agent 使用；接入脚本不增加网络管理权限。启用前请阅读[带宽和卷驱动要求](runtime-v2.md)。

### 维护与轮换

- 开启维护模式后停止新建调度，保留当前环境、已有操作与监控，暂停异常自愈。重新注册或心跳恢复不清除维护状态。不会自动迁移工作负载。
- 轮换前进入维护并等待任务结束。轮换立即作废旧凭证。在原工作主机执行 `sudo docker stop mianyu-node-agent` 和 `sudo docker rm mianyu-node-agent`，只移除 Agent 自身，不加 `-v`，再执行接入脚本输入新凭证。确认同一台主机在线后解除维护。禁止把仍有环境的节点 ID 转移到其他主机。
- 仅无资源预占的远程节点可禁用。重新启用会生成新凭证。节点变更写入审计记录，不记录明文凭证。
- 控制台管理接口使用同源管理员会话和 `X-Mianyu-Console: 1`，普通 OAuth 客户端无权调用。`GET /console/api/v1/admin/nodes` 返回 `items` 和最近 50 条 `alerts`；`POST .../nodes` 登记，`PUT .../nodes/{id}` 替换策略，`POST .../nodes/{id}/rotate` 轮换，`POST .../nodes/{id}/disable` 禁用。

节点策略示例：

```json
{
  "id": "east-1",
  "region": "east",
  "group": "general",
  "line": "dual",
  "cpuPercent": 120,
  "memoryPercent": 100,
  "portStart": 21000,
  "portEnd": 21999,
  "maintenance": false,
  "autoRepair": true
}
```

## 对接创建

沿用 [环境 API](api/environment-api.md) 的 OAuth、幂等键和异步操作语义。向 `POST /api/v1/projects/{projectId}/environments` 提交：

```json
{
  "name": "east-web",
  "templateId": "tpl_nginx",
  "region": "east",
  "portCount": 1,
  "resources": {
    "requests": {"cpuMilli": 500, "memoryMiB": 512},
    "limits": {"cpuMilli": 500, "memoryMiB": 512, "pids": 256}
  }
}
```

可选 `nodeId` 固定节点；同时传入 `region` 时必须都匹配。不传则对可用节点自动调度。分组和线路为展示标签。`portCount` 仅选择前 N 个允许发布的端口，不能扩大模板权限。0 或省略沿用模板；不发布端口可显式设 `exposure: "NONE"`。项目额度、可调度容量、心跳、磁盘配额能力和端口余量均满足后，优先选择放置后 CPU 与内存占用比例最大值最低的节点。`GET /api/v1/overview` 的 `nodes` 列出已登记节点；原 `node` 字段兼容旧客户端。

- 分配率基于 Agent 报告的容量。CPU 100% 至 400%，内存 100% 至 200%。超售不会增加实际可用资源，内存超售可能导致主机内存不足。策略不能缩减到已有预占以下。
- 端口池边界均为 0 时使用 Docker 自动分配。否则在 1024 至 65535 间按节点管理连续闭区间；请预留不与其他服务和系统临时端口范围重叠的区间。仅平台分配的端口纳入租约，外部占用会导致 Docker 创建失败。`PROJECT` 仍仅绑定工作节点回环地址，不会自动开放公网。
- 停止不释放租约。改配时延迟释放旧租约，直到 Agent 确认完成；删除确认后回收。不会为已有自动映射的环境强制改写映射。无法匹配调度条件通常返回 `503 CAPACITY_UNAVAILABLE`，不满足磁盘能力返回 `422 CAPABILITY_UNSUPPORTED`。

## 监控与对账

持 `environment:read` 权限访问 `GET /api/v1/environments/{environmentId}/metrics?limit=120`。`limit` 范围 1 至 5760，默认 120。`items` 按旧到新排序，无数据时为空数组。

```json
{
  "month": "2027-01",
  "rxBytes": 1024,
  "txBytes": 512,
  "items": [{
    "collectedAt": "2027-01-01T01:10:00Z",
    "state": "RUNNING",
    "cpuPercent": 25.5,
    "memoryBytes": 4096000,
    "diskBytes": 8192,
    "rxBytesPerSecond": 64,
    "txBytesPerSecond": 32
  }]
}
```

- Agent 约每 15 秒采集稳态环境，查询时核对托管标签和容器 ID。控制面核对节点归属、资源版本和采样时间，忽略过期、重复或乱序样本。正常连续采集的曲线保留约 24 小时。
- `cpuPercent` 以单核为 100%，多核可能超过 100%；`memoryBytes` 为 Docker 内存用量，`diskBytes` 仅为可写层，不含数据卷，未知为 `null`。网速按字节/秒计算。
- `rxBytes` 和 `txBytes` 按 UTC 自然月累计容器全部网络接口的计数器增量，包括内网。首次读数、端口重建导致的容器更换、计数器回零后，从当前计数开始计算。跨月采样间隔的增量归入新样本所在月份。短时运行、采样间隔内重启和离线期间的计数器重置可能造成误差，不等价于运营商出口计费。
- 节点掉线产生 `NODE_OFFLINE`。目标运行但意外退出或不健康时，默认尝试重启；目标停止但意外运行时尝试补停。同一环境同类告警和恢复动作五分钟内最多一次。维护、关闭自愈、业务暂停或访问策略限制时不会强行重启。容器缺失只告警，需人工核对主机和数据后决定是否重装；不会自动销毁卷、重装或跨节点迁移。

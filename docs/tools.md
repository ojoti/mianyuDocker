# v1.4 节点与环境工具

## 入口与权限

在管理控制台打开「镜像管理」，按节点查看、搜索、拉取、更新或移除镜像。列表只显示带标签的镜像，最多 1000 个标签。更新只拉取指定标签，不重启运行中的环境。移除不强制、不清理父镜像。节点镜像缓存是共享资源，移除前请检查其他项目的依赖。

在环境详情中打开「环境工具」。运行中的环境提供文件和单次命令；有持久卷的环境另有备份页，停止后可恢复。管理员可接触容器文件和容器内进程可读的配置，属于高权限操作。请启用 HTTPS、独立管理员密码及双因素验证，跨主机 Agent 连接也要使用可信 TLS。

这些接口只接受当前控制台的同源管理员会话，要求 `X-Mianyu-Console: 1` 和会话 Cookie。普通 OAuth 客户端、客户门户以及 Agent 凭据都不能直接调用。第三方开通环境仍应通过 `/api/v1/projects/{projectId}/environments` 传入模板、CPU、内存等参数。不要向外部业务分发控制台会话、Docker Socket 或 Agent 令牌。

## 节点配置

| Agent 环境变量 | 说明 |
| --- | --- |
| `MIANYU_TERMINAL_ENABLED` | 只有精确值 `true` 才启用单次命令，默认关闭。 |
| `MIANYU_REGISTRY_CONFIG` | 可选，指向只读挂载的 Docker `config.json` 文件，按目标 `host[:port]` 精确选择 `auths` 下的 `auth` 字段。支持 Docker Hub 的传统配置键，不执行外部凭据助手。 |
| `MIANYU_S3_ENDPOINT` | 可选的 HTTPS 兼容服务地址，省略则使用 AWS CLI 默认服务。 |
| `MIANYU_S3_REGION`、`MIANYU_S3_BUCKET` | 区域和已存在的存储桶。 |
| `MIANYU_S3_ACCESS_KEY`、`MIANYU_S3_SECRET_KEY` | 只在节点提供，授予备份前缀内必要的读、写、删除及分段上传权限。 |

节点需要可写、持久化的 `/var/lib/mianyu/backups`，并确保目录归 Agent 运行用户所有。不要将该目录挂到业务容器。S3 模式要求 Agent 镜像内有 `aws` 命令。对象名固定为 `mianyu/{environmentId}/{backupId}.tar`，密钥通过子进程环境传入，不写在命令行中。远端备份上传确认后仅保留远端对象，恢复时临时下载到节点。切换桶或端点前迁移已有对象。备份本身是未加密的 tar，请使用加密磁盘、存储桶加密、访问控制及独立备份保留策略。

## 模板与文件

- 模板 `runAs` 使用非零数字 `UID:GID`，默认 `101:101`。`volumePath` 留空时，工具目录为 `/tmp`，其中内容不保证持久化。指定规范绝对路径可为每个环境创建独立的 Docker 本地命名卷。不要设置为 `/`、系统目录、宿主机路径或含有链接的目录。镜像应预先设置好挂载点的属主和权限，平台不会为初始化目录启用特权容器。
- 变更端口或重装会重建容器并保留命名卷；删除环境会删除其受管数据卷和本机的初始数据库密码。卷容量不包含在 Docker 可写层的临时磁盘配额内。删除前应另行导出需要保留的数据及密钥。
- 官方 `mysql:8.4` 使用 `/var/lib/mysql`，`postgres:16-bookworm` 使用 `/var/lib/postgresql/data`，建议 `999:999`。在目标节点实测后再启用这些模板。Agent 为各环境生成随机初始密码，保存在节点备份卷内的 `.initial/{environmentId}`，文件权限 `0600`；不写入控制面、业务数据卷或备份清单。重装仍使用该初始值；在数据库内修改密码后，此文件不代表当前密码。Docker 管理员仍可查看容器初始化环境变量。
- 文件工具依赖镜像内 `/bin/sh`、`timeout`、`head`、`stat`、`mkdir`、`mktemp`、`cat`、`chmod`、`mv` 和 `rm`。文件名通过独立参数传入，拒绝绝对路径、路径回退、反斜杠、冒号、控制字符和链接。单文件上限 2 MiB，每个目录最多 1000 项；编辑器只处理 UTF-8 文本。ZIP 输入最多 2 MiB、128 项、解压后共 8 MiB；先验证后逐文件写入，同名文件会被覆盖，写入中途失败不会回滚已写文件。
- 终端为容器内非特权、非交互的 `/bin/sh` 单次命令，不是宿主机 Shell。每次从工作目录开始，不保留上一次的当前目录或进程会话。命令最长 4096 字节，使用容器内 `timeout` 限时 15 秒，输出上限 256 KiB；不适用于交互式或长期后台作业。请勿在命令行输入口令。

## 管理员接口

下表路径相对于同源控制台的 `/console/api/v1/admin`。除另有说明外，请求和响应均为 JSON。`POST` 必须设置长度为 1 至 128 的 `Idempotency-Key`。相同键与相同请求返回原任务 ID，键相同但请求不同返回 `409`。

| 方法与路径 | 用途 |
| --- | --- |
| `POST /tools` | 提交一个工具任务，返回 `202 {"id":"tool_..."}`。 |
| `GET /tools/{id}` | 查询 `status`：`QUEUED`、`RUNNING`、`SUCCEEDED` 或 `FAILED`，成功附 `result`，失败附 `errorCode`。 |
| `GET /environments/{environmentId}/backups` | 返回 `items`、`schedule`、`nextRun` 和最近 24 小时计划任务状态 `lastStatus`。 |
| `PUT /environments/{environmentId}/backup-schedule` | `{"everyHours":24,"remote":false}`，成功 `204`。间隔为 1 至 720 小时，`0` 关闭。重复保存相同配置不推迟下次时间。 |

`POST /tools` 的 `kind` 和字段：

| `kind` | 输入 | 结果 |
| --- | --- | --- |
| `IMAGE_LIST` | `nodeId` | `images`，包含 `ref`、`id`、字节数 `size`、Unix 秒 `created`。 |
| `IMAGE_PULL`、`IMAGE_REMOVE` | `nodeId`、`image` | 成功为空对象。 |
| `FILES` | `environmentId`、可选相对目录 `path` | `files`，包含 `name`、`dir`、`size`、`mode`。 |
| `READ`、`WRITE` | `environmentId`、`path`；写入附标准 Base64 `data` | 读取返回 Base64 `data`，空文件可省略该字段。 |
| `CHMOD` | `environmentId`、`path`、三位八进制字符串 `mode` | 成功为空对象。 |
| `UNZIP` | `environmentId`、可选目标目录 `path`、Base64 `data` | `size` 是成功写入的文件个数。 |
| `TERMINAL` | `environmentId`、`command` | `output` 和 `exitCode`，空输出和零退出码可省略。 |
| `BACKUP` | `environmentId`、可选 `remote`，默认本地 | `backupId`、`size`、`digest`。 |
| `RESTORE`、`DROP_BACKUP` | `environmentId`、`backupId` | 服务端查找存储位置和校验值，不接受用户指定的摘要或远端位置。 |

例如，写入相对路径 `notes.txt`，内容为 `hello`：

```json
{"kind":"WRITE","environmentId":"env_...","path":"notes.txt","data":"aGVsbG8="}
```

工具队列在 PostgreSQL 中保存。请求和结果通过从 `JWT_SECRET` 独立派生的密钥进行 AES-GCM 加密，绑定任务 ID。审计只记操作者、动作和目标等元数据。任务结束时清除请求，结果只可查询 10 分钟；节点空闲轮询时清理过期内容和超过 24 小时的任务。更换 `JWT_SECRET` 前应排空任务，旧密文将不可读。队列等待上限 3 分钟，领取后租约 9 分钟，超时不会自动重新执行。收到 `TOOL_TIMEOUT` 时执行结果可能未知，应先核对实际状态；`TOOL_STALE` 表示环境状态或配置已变化，`TERMINAL_DISABLED` 表示节点关闭了终端。

## 备份与恢复

备份只包含当前受管持久卷中的普通文件、目录，拒绝符号链接、硬链接、设备文件及越界路径。单个 tar 上限 1 GiB、最多 50000 项，每个环境最多 100 份备份。达到上限后暂停新增备份，需管理员清理，平台不会自动删除旧备份。空闲节点轮询时触发到期计划，离线时不保证按时执行，上线后按当前时间重新计算下一次，不补跑所有错过的周期。

运行中备份是文件级副本，不提供数据库事务一致性。数据库建议停机备份或先使用数据库专用导出工具。恢复仅允许原环境、原节点、原挂载点，并要求环境已停止。节点在写入前校验 SHA-256 和当前目标目录，拒绝目录与文件类型冲突。恢复为覆盖式操作，不删除备份以外的额外文件，不自动启动环境，失败时不保证原子回滚。建议先备份当前状态再恢复。

环境删除后保留的归档不能经此接口恢复到其他环境。可在删除前清理，或在删除后由管理员凭原环境 ID 通过列表和 `DROP_BACKUP` 删除；请单独管理对象存储生命周期和节点备份卷容量。

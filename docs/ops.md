# 日常运维

适用于使用项目 `docker-compose.yml` 和 `.env` 安装的单控制面部署。Linux 使用 Bash 4+，Windows 使用 PowerShell 5.1+ 和 Docker Desktop Linux 容器。需要正常运行的 PostgreSQL 服务、Docker CLI 和支持 `up --wait` 的 Compose v2。所有命令从项目根目录执行，使用同一系统账户、同一 Docker 上下文、相同的 Compose 项目名。

**恢复范围**：运维快照只备份平台 PostgreSQL 数据库，不包含环境实际文件、环境数据卷、工作节点备份卷、S3 对象、`.env`、证书或镜像层。升级或恢复前另行备份配置和业务数据。回滚依赖原 Docker 主机保留的镜像标签。恢复较旧数据库会使其记录与现有容器不一致，请先暂停外部调用、安排维护窗口并核对资源。不要同时运行多个升级、恢复、回滚或安装操作。

## 常用命令

| 操作 | Linux | Windows PowerShell |
| --- | --- | --- |
| 诊断 | `bash scripts/ops.sh diagnose` | `.\scripts\ops.ps1 diagnose` |
| 在线备份 | `bash scripts/ops.sh backup` | `.\scripts\ops.ps1 backup` |
| 从当前源码升级 | `bash scripts/ops.sh upgrade` | `.\scripts\ops.ps1 upgrade` |
| 只检查最新正式版 | `bash scripts/ops.sh check-update` | `.\scripts\ops.ps1 check-update` |
| 按检查结果升级镜像 | `bash scripts/ops.sh upgrade-image vX.Y.Z` | `.\scripts\ops.ps1 upgrade-image vX.Y.Z` |
| 仅恢复数据库 | `bash scripts/ops.sh restore ID --confirm-restore` | `.\scripts\ops.ps1 restore ID -ConfirmRestore` |
| 恢复数据库与旧镜像 | `bash scripts/ops.sh rollback ID --confirm-restore` | `.\scripts\ops.ps1 rollback ID -ConfirmRestore` |

将 `ID` 替换为工具输出的快照目录名，例如 `20270101T080000Z-1234abcd`，不传目录路径。所有操作可附加 `--dry-run` 或 `-DryRun`，只检查参数并打印计划，不调用 Docker、不读写数据库、不核对快照内容。预演恢复时仍需确认参数。

## 诊断与备份

`diagnose` 检查 Compose 配置、PostgreSQL 是否接受连接、Docker 版本、三个容器的运行和健康状态，以及应用项目表是否可查询。默认不转储配置、凭证或业务日志。诊断失败时，优先检查 Docker 上下文、Compose 项目名和服务状态。必要时在本机查看 `docker compose --profile agent logs --tail 50 control-plane node-agent`，分享前先脱敏。

普通安装、`upgrade` 和 `upgrade-image` 自动运行 `check-ready`，验证数据库连通、项目与模板可用、节点心跳及控制台（如启用）和客户面板资源。这个检查不申请 OAuth 令牌，也不占用业务客户端额度。可单独运行：

```bash
docker compose --profile agent exec -T control-plane /app/control-plane check-ready
```

上线前另做业务验收。`docker compose --profile agent exec -T control-plane /app/control-plane check` 用初始客户端从容器内 `127.0.0.1` 申请令牌并发起 5 次只读 API 请求。`smoke` 和安装器的 `--smoke-test` / `-SmokeTest` 还会创建、操作和删除临时环境，需更多请求额度。它们不豁免 `API_CLIENT_CIDRS` 和 `API_CLIENT_RPM`。若仅允许业务网段或限流严格，请从获准的业务主机按[接口文档](api/environment-api.md)分步验收。显式验收收到 `403` 或 `429` 时检查来源、权限及限流，不要仅据此回滚或放宽策略。

`backup` 可在线运行。通过数据库容器内的 `pg_dump -Fc` 生成备份，验证目录后用 `docker cp` 保存二进制文件。默认在当前用户主目录下的 `.mianyu-backups/<ID>/`。设置 `MIANYU_BACKUP_PARENT` 为可信、仅本机管理员可写的绝对路径，可改用其他位置，例如：

```bash
export MIANYU_BACKUP_PARENT=/srv/private
bash scripts/ops.sh backup
```

```powershell
$env:MIANYU_BACKUP_PARENT = 'D:\Private'
.\scripts\ops.ps1 backup
```

备份内有 `database.dump`、备份校验值、数据库名称和 `.env` 文件的 SHA-256 摘要，不存 `.env` 明文。Linux 使用 `umask 077`；Windows 在新快照目录上限制访问权限。备份本身**未加密**，包含项目、订单及运行数据，必须妥善保护并另存加密副本。校验值能发现损坏，不能替代可信来源验证。只恢复自行生成且来源可信的快照。

## 升级与回滚

1. 准备已核实版本的完整源码，保留原 `.env`、Compose 项目名、服务名和卷。脚本不会拉取 Git、改写 `.env`、删除数据卷或升级 PostgreSQL 主版本。确认有足够空间容纳镜像、数据库转储、暂存库和保留的旧库。
2. `upgrade` 将正在部署的控制面和本机 Agent 镜像 ID 固定到带快照名的本地标签，停止这两个服务，备份数据库，再从当前源码构建并重新创建两个应用容器。数据库和用户环境容器不重建。服务启动时由控制面运行迁移。等待健康检查最长 150 秒。
3. 记录**升级前快照 ID**，检查 `diagnose`、节点列表和业务请求。远程工作节点须在各自工作主机上更新，见 [多节点接入与维护](fleet.md)。确认稳定前不要清理回滚标签或旧版本源码。
4. `restore` 恢复所选数据库，使用恢复前正在部署的两个应用镜像；如果数据库版本落后，当前控制面启动后可能再次迁移。`rollback` 同时使用指定快照固定的历史应用镜像。仅升级、恢复和回滚前自动生成的快照含镜像 ID，普通在线备份只能用于 `restore`。
5. 两种操作均要求 `--confirm-restore` 或 `-ConfirmRestore`。脚本检查数据库名、`.env` 摘要、备份校验值，回滚时另核对镜像 ID。先恢复到新建的 `mianyu_stage_<后缀>` 库并检查项目表，然后停止应用、备份当前状态。切换前检查原库和暂存库的客户端会话与预备事务，若有阻塞则不执行切换并尝试重启旧应用。通过后才在同一事务中重命名数据库，原库保留为 `mianyu_before_<后缀>`。脚本不会强制断开连接或处理预备事务。

**注意**：工具仅在本次启动时覆盖应用镜像标签，不改写 `.env` 和源码。回滚后，下一次运行安装器、构建或 `docker compose up` 之前，需先恢复对应版本的源码和 Compose 配置，核对镜像来源。回滚不会自动还原业务容器和远程 Agent。

### 从控制台操作

默认没有后台升级权限。管理员手动检查版本时，控制面仅访问固定的 GitHub 正式版接口，不发送站点密钥。不接受语义版本以外的标签、草稿、预发布版、当前版本或降级；例如 `2.0.0-rc.2` 可升级至 `2.0.0`，不会降级到 `1.4`。网络或 GitHub 限流导致检查失败时保持原部署不动。

Linux 单控制面可在**维护窗口内**以有权操作 Docker 的运维账户在项目根目录运行：

```bash
bash scripts/watch-updates.sh --upgrade-only
```

守护脚本依赖 `flock`，只从当前项目 PostgreSQL 获取固定动作，不解析任意命令、路径和镜像源。主项目管理员在控制台确认升级后，脚本重新校验正式版号，从 GHCR 拉取两个镜像，创建旧镜像标签与数据库快照，重建本机两个应用容器并检查健康。重复排队被拒绝，守护心跳超过 30 秒时禁止新任务，排队超过 2 分钟或重启前的请求不重放。按 `Ctrl+C` 退出前请等待运行中动作完成。

明确允许数据库回退时，改用 `bash scripts/watch-updates.sh --allow-rollback`。控制台仅能选择**本次守护进程刚创建的升级前快照**，必须二次确认。回滚会撤销快照之后的平台数据更改，并保留切换前数据库；严禁在有新订单或业务写入时操作。历史快照、进程中断、控制台无法访问等情形使用上表离线命令。审计写入当前数据库，回滚后应在保留库或独立审计系统核对历史。

只对已经具备 `platform_update` 表的版本开放此入口。`upgrade-image` 与守护脚本仅替换当前运行镜像；成功后在下一次维护前同步匹配版本的源码、Compose 配置与 `.env` 镜像名，另保存与原快照哈希一致的旧 `.env`。不能用于 PostgreSQL 主版本升级或任意升级后的降级。单机升级、恢复和回滚仅适用于默认 `docker-compose.yml`；守护脚本检查控制面数量和 Compose 文件标签，不接管 HA、证书入口或自定义覆盖文件的部署。升级入口默认不授予控制面 Docker socket，也不需要交互式终端功能。

### 双控制面示例

安装并检查单机后，使用支持 `!reset` 的 Compose（建议 2.24.4 以上），提前备份数据库。示例配置将控制面端口收回，由 HAProxy 对外提供原监听地址和端口，在两个控制面之间轮询。两个副本共用 PostgreSQL、JWT 和登录凭据，仅运行一个本地 Agent。代理检查 `/healthz`，避免启动时依赖尚未注册的节点形成循环。

```bash
docker compose -f docker-compose.yml -f scripts/ha.compose.yml --profile agent config --quiet
docker compose -f docker-compose.yml -f scripts/ha.compose.yml --profile agent up -d --build --wait
docker compose -f docker-compose.yml -f scripts/ha.compose.yml --profile agent ps
curl -fsS http://127.0.0.1:8080/readyz
```

所有日常 Compose 操作必须包含两份配置。切回单副本时，先用同样的文件组合执行 `down`（不加 `-v`），再执行默认安装器。不要对多副本部署直接运行上面的单机升级脚本。演练时逐个停止一个副本并验证节点心跳、已有会话和 API，恢复后再检查另一个。代理后端的客户端地址是代理自身，API 源地址策略必须同时设置代理网络和前置访问控制。

这是同一主机的进程级冗余，**不是跨机灾备**。主机、代理、Docker 和单实例 PostgreSQL 仍是单点。生产高可用另需跨故障域部署控制面、外部冗余负载均衡与 PostgreSQL 主备、备份演练、统一凭据和 TLS。不要直接将本机代理暴露到公网，尤其不能开放 `/internal/`。

### 多节点发布验收

请在**独占、可销毁的 Linux 测试机**上执行。需要本地 `/var/run/docker.sock`、Docker Engine、Compose v2（支持 `up --wait`）、Buildx、Python 3.9+、可用的 cgroup 和桥接网络，以及构建和拉取镜像的网络。只运行已审核的代码。两个 Docker-in-Docker 引擎使用 `privileged`，共享宿主机内核，不能用在生产主机或共享 Runner。脚本不安装系统软件。

```bash
python3 scripts/multinode-test.py --disposable-linux-host
```

`scripts/multinode-test.compose.yml` 使用随机项目名、随机凭据、独立 PostgreSQL 临时库、回环随机端口以及每个节点独立的 Unix 套接字、Docker 数据卷和备份卷。宿主 Docker 只负责创建这套测试服务，两个 Agent 均不挂载宿主机套接字或业务目录。脚本忽略已安装项目的 `.env`，通过控制台接口生成第二节点凭据并启用带持久卷的 Node.js 模板。

验收先写入 4 KiB 随机二进制文件，停机备份、校验实际归档，再启动改写、停机恢复并逐字节比较。随后检查本地备份不能直接跨节点使用、同节点带数据克隆可独立修改、跨节点仅复制规格时新卷不含原文件。最后通过平台删除临时环境和快照，检查两个引擎中没有剩余受管容器、卷或网络。每次运行都使用新的项目，故障或正常退出时仅清理本次 Compose 项目和本地构建的项目镜像，不做全局 Docker 清理。强制杀进程或主机断电可能中断清理，可按输出的 `mianyu-test-...` 项目名核对资源，或销毁临时测试机。

跨节点**携带数据**的迁移需要专用 S3 测试桶，默认跳过。仅在隔离测试机通过机密管理工具注入 `MIANYU_TEST_S3_BUCKET`（名称必须以 `mianyu-test-` 开头）、`MIANYU_TEST_S3_REGION`、`MIANYU_TEST_S3_ACCESS_KEY`、`MIANYU_TEST_S3_SECRET_KEY`；兼容服务另设 `MIANYU_TEST_S3_ENDPOINT`（受信任 HTTPS 端点）。只授予测试桶 `mianyu/` 前缀下必要的上传、读取及删除权限，禁止使用生产凭据。不要把密钥写入命令行或提交到仓库。

```bash
python3 scripts/multinode-test.py --disposable-linux-host --verify-s3
```

该分支验证停机上传、回读校验、另一节点首次启动前恢复、目标文件内容和原环境仍停止。结束时尝试删除测试对象，失败后检查输出中的对象路径；建议为测试桶配置生命周期清理。通过本脚本不等同于验证物理跨机网络、真实 DNS、ACME 或生产对象存储灾备。

普通推送和 PR 的 `Verify` 不使用对象存储凭据。维护者须在 GitHub 的 `storage-acceptance` 环境配置必要审批、限制为受保护的 `main` 分支和正式版标签，并仅在该环境配置 `MIANYU_TEST_S3_BUCKET`、`MIANYU_TEST_S3_REGION`、`MIANYU_TEST_S3_ACCESS_KEY`、`MIANYU_TEST_S3_SECRET_KEY`，必要时配置 HTTPS 的 `MIANYU_TEST_S3_ENDPOINT`。只授予独立 `mianyu-test-*` 测试桶所需的对象操作权限。可在 `main` 手动执行 `Storage acceptance`；正式版标签还必须在同一提交重新通过该验收后才能构建发布镜像，缺少凭据或测试失败会阻断发布。RC 标签不调用该环境。

### 发布流水线

`Verify` 在主分支推送、PR 和发版前检查 Go、独立 PostgreSQL、Chrome 控制台与客户门户、PowerShell、Bash 与打包校验，还在一次性 Linux Runner 中执行 Docker 安装、临时环境 HTTP 验收、升级、回滚、双控制面单副本停机、上述多节点默认分支、离线包安装和模拟演示。`scripts/docker-ci.sh` 含清理专用数据卷的操作，仅限一次性 GitHub 托管 Runner。普通主机使用安装器的 `--smoke-test`。

发布管理员需在同一提交中同步 `VERSION` 和 `internal/release.Current`，核实许可证、变更说明、依赖、GHCR 可见性和 Actions 权限。匹配 `vX.Y.Z` 或 `vX.Y.Z-rc.N` 的 Git 标签经测试通过后触发 `Release`：构建 amd64 和 arm64 镜像，发布多架构清单、源码 ZIP/tar.gz、Linux amd64 离线包、SHA-256、许可证和安装入口。候选版标为预发布。首次创建 GHCR 包后单独配置公开可见性并匿名验证，仓库公开不代表包已公开。没有发布标签不会上传镜像或发行文件。

## 失败处理

- 备份校验、镜像验证或暂存恢复失败时，原库不变。可能遗留暂存库，确认来源、用途和保留要求后再由数据库管理员处理。
- 停服后快照、构建或切库预检失败时，脚本尝试重启原应用容器。检查 `diagnose`，由数据库管理员排查外部客户端及预备事务后再重试。预检不能阻止新会话接入；若数据库切换命令本身失败或连接中断，为防止错误版本写入，应用可能保留在停止状态。先确认应用库与 `mianyu_before_*`、`mianyu_stage_*` 对应关系，再决定启动哪个版本。
- 健康检查超时或迁移失败不会自动再次切换数据库。检查健康状态和控制面日志，必要时使用本次操作前输出的快照 ID 执行显式回滚。不要执行清卷卸载。
- 工具不会自动清理历史快照、保留数据库或回滚镜像。定期核算空间，并在验证可恢复性后按保留制度处理。

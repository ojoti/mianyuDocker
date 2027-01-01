# v1.4 日常运维

适用于使用项目 `docker-compose.yml` 和 `.env` 安装的单控制面部署。Linux 使用 Bash 4+，Windows 使用 PowerShell 5.1+ 和 Docker Desktop Linux 容器。需要正常运行的 PostgreSQL 服务、Docker CLI 和支持 `up --wait` 的 Compose v2。所有命令从项目根目录执行，使用同一系统账户、同一 Docker 上下文、相同的 Compose 项目名。

**恢复范围**：运维快照只备份平台 PostgreSQL 数据库，不包含环境实际文件、环境数据卷、工作节点备份卷、S3 对象、`.env`、证书或镜像层。升级或恢复前另行备份配置和业务数据。回滚依赖原 Docker 主机保留的镜像标签。恢复较旧数据库会使其记录与现有容器不一致，请先暂停外部调用、安排维护窗口并核对资源。不要同时运行多个升级、恢复、回滚或安装操作。

## 常用命令

| 操作 | Linux | Windows PowerShell |
| --- | --- | --- |
| 诊断 | `bash scripts/ops.sh diagnose` | `.\scripts\ops.ps1 diagnose` |
| 在线备份 | `bash scripts/ops.sh backup` | `.\scripts\ops.ps1 backup` |
| 从当前源码升级 | `bash scripts/ops.sh upgrade` | `.\scripts\ops.ps1 upgrade` |
| 仅恢复数据库 | `bash scripts/ops.sh restore ID --confirm-restore` | `.\scripts\ops.ps1 restore ID -ConfirmRestore` |
| 恢复数据库与旧镜像 | `bash scripts/ops.sh rollback ID --confirm-restore` | `.\scripts\ops.ps1 rollback ID -ConfirmRestore` |

将 `ID` 替换为工具输出的快照目录名，例如 `20270101T080000Z-1234abcd`，不传目录路径。所有操作可附加 `--dry-run` 或 `-DryRun`，只检查参数并打印计划，不调用 Docker、不读写数据库、不核对快照内容。预演恢复时仍需确认参数。

## 诊断与备份

`diagnose` 检查 Compose 配置、PostgreSQL 是否接受连接、Docker 版本、三个容器的运行和健康状态，以及应用项目表是否可查询。默认不转储配置、凭证或业务日志。诊断失败时，优先检查 Docker 上下文、Compose 项目名和服务状态。必要时在本机查看 `docker compose --profile agent logs --tail 50 control-plane node-agent`，分享前先脱敏。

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
5. 两种操作均要求 `--confirm-restore` 或 `-ConfirmRestore`。脚本检查数据库名、`.env` 摘要、备份校验值，回滚时另核对镜像 ID。先恢复到新建的 `mianyu_stage_<后缀>` 库并检查项目表，然后停止应用、备份当前状态，在同一事务中重命名数据库。原库保留为 `mianyu_before_<后缀>`。不会强制踢出外部数据库连接。

**注意**：工具仅在本次启动时覆盖应用镜像标签，不改写 `.env` 和源码。回滚后，下一次运行安装器、构建或 `docker compose up` 之前，需先恢复对应版本的源码和 Compose 配置，核对镜像来源。回滚不会自动还原业务容器和远程 Agent。

## 失败处理

- 备份校验、镜像验证或暂存恢复失败时，原库不变。可能遗留暂存库，确认来源、用途和保留要求后再由数据库管理员处理。
- 停服后快照或构建失败时，脚本尝试重启原应用容器。若数据库切换命令本身失败或连接中断，为防止错误版本写入，应用可能保留在停止状态。先确认应用库与 `mianyu_before_*`、`mianyu_stage_*` 对应关系，再决定启动哪个版本。
- 健康检查超时或迁移失败不会自动再次切换数据库。检查健康状态和控制面日志，必要时使用本次操作前输出的快照 ID 执行显式回滚。不要执行清卷卸载。
- 工具不会自动清理历史快照、保留数据库或回滚镜像。定期核算空间，并在验证可恢复性后按保留制度处理。

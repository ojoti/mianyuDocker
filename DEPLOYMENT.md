# mianyuDocker 2.0 候选版部署

在一台专用的 Linux Docker 主机或使用 Linux 容器的 Windows Docker Desktop 上部署。建议至少 2 个逻辑 CPU、4 GiB 内存，并为镜像、构建缓存和数据库留出磁盘空间。需要访问系统软件源、Docker 镜像仓库和 Go 模块源。不要在不受信任的目录下以管理员身份运行安装器。

## 1. 安装

从完整项目根目录启动，不能只取一个脚本。安装器不会自动同意 Docker Desktop 许可，也不会自动重启机器。

一键安装会启动控制面、数据库和一个本地节点。扩容请按[多节点手册](docs/fleet.md)为每台新主机分配独立凭证，不要复制本机 `.env`。已有 v1.1 生产部署先阅读第 4 节及[升级与回滚](docs/ops.md)。

| 场景 | Windows PowerShell | Ubuntu / Debian |
|---|---|---|
| 一键安装 | 双击 `install.cmd` | `sudo bash install.sh` |
| 仅检查本机条件 | `.\install.cmd -Check` | `sudo bash install.sh --check` |
| 使用已发布镜像 | `.\install.cmd -ImageVersion v2.0.0-rc.2` | `sudo bash install.sh --image-version v2.0.0-rc.2` |
| 已有离线包 | `.\install.cmd -Offline -SmokeTest` | `sudo bash install.sh --offline --smoke-test` |
| 安装并创建临时环境验收 | `.\install.cmd -SmokeTest` | `sudo bash install.sh --smoke-test` |
| 只生成配置，不安装软件、不启动服务 | `.\install.cmd -PrepareOnly` | `bash install.sh --prepare-only` |
| 已有镜像，不重新构建 | `.\install.cmd -NoBuild` | `sudo bash install.sh --no-build` |
| 将每项健康等待时间调至 300 秒 | `.\install.cmd -HealthTimeoutSeconds 300` | `sudo bash install.sh --timeout 300` |

**Windows**：入口调用 PowerShell 5.1 脚本。找不到 Docker 时使用 WinGet 安装 `Docker.DockerDesktop`。需要可用的 Windows 应用安装程序、硬件虚拟化和 Docker 支持的 Linux 后端。根据系统提示完成管理员授权、首次许可或重启后，重新运行入口。可以用 `powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\install.ps1 -InstallDocker -SmokeTest` 跳过批处理结束时的暂停。

**Linux**：自动安装针对使用 systemd 的 Ubuntu、Debian，使用 Docker 官方 APT 源安装缺失的 Engine、Compose 和 Buildx，启用并启动 Docker。APT 使用 `--no-remove`，如果已有软件包冲突将停止，请先人工确认。其他 Linux 发行版需自行准备本地 Docker Engine（API 1.43 或更新版本）、`docker compose` 和 `docker buildx`，再运行 `bash scripts/install.sh`。

已有 Docker 且不允许安装系统软件时，直接运行 `bash scripts/install.sh` 或 `powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\install.ps1`，不加 `--install-docker` / `-InstallDocker`。要求本地 Docker 上下文，Linux 使用 `/var/run/docker.sock`。以下命令均需具备访问 Docker 和项目 `.env` 的权限。

### 在线安装、离线包和演示

源码在本地即可构建。以下在线安装命令仅适用于**对应 GitHub Release 和 GHCR 镜像均已公开的版本**。发布前使用源码安装。专用 Linux 主机需有 `curl`、`tar`、`sha256sum`，目标为全新的 `/opt/mianyuDocker` 目录：

```bash
v=v2.0.0-rc.2 && curl -q -fsSL --proto '=https' --proto-redir '=https' "https://github.com/ojoti/mianyuDocker/releases/download/$v/bootstrap.sh" -o bootstrap.sh && sudo bash bootstrap.sh "$v"
```

仅在可信、非共享工作目录运行。建议下载后独立核对并审阅脚本，再以管理员权限执行。引导器校验同一 Release 中的 SHA-256、版本号，再解压并调用 `--image-version` 和 `--smoke-test`。同源摘要能发现文件损坏，不能替代来源验证。`--image-version` 在 `.env` 中保存两个版本化镜像名。后续使用 `--no-build`，不要用本地源码覆盖同名镜像标签。

从干净 Git 检出运行 `bash scripts/package.sh --source` 生成 **HEAD 已提交版本**的 ZIP、tar.gz、`.commit` 提交编号和 SHA-256 清单，包含项目 LICENSE 和前端组件许可，不包含本机 `.env`。存在未提交源码、缺失必需文件或版本不一致时会拒绝打包。`bash scripts/package.sh --offline` 从 GHCR 获取该版本；`--offline-local` 用 HEAD 源码构建两个应用镜像。两者还会拉取 PostgreSQL 16 和默认非 root Nginx，打包到 `dist/`，并占用对应 Docker 标签。请在专用构建机上执行。

离线主机必须预装 Linux 容器模式的 Docker Engine 和 Compose，架构与离线包一致。先在包所在目录用 `sha256sum -c <完整离线包名>.sha256` 或 `Get-FileHash -Algorithm SHA256` 核对外层包，在新目录解压后运行表中离线命令。脚本验证内部归档、加载镜像并禁止 Compose 拉取。仅默认 `tpl_nginx` 随包提供，其他应用及私有镜像要单独导入；若模板配置了 `ALWAYS` 仍需要镜像仓库。离线模式不会尝试安装 Docker 或启用系统服务。

只想体验界面时，在独立开发机上执行 `bash scripts/demo.sh start`（需 Docker、Compose、OpenSSL），打开 `http://127.0.0.1:18081/`；账号 `admin`，密码见 `tmp/mianyu-demo/.env` 的 `DEMO_PASSWORD`。该独立 Compose 项目使用临时 PostgreSQL 和模拟 Agent，不挂载 Docker socket，不运行用户负载或终端，不对外开放。`bash scripts/demo.sh stop` 结束并丢弃演示数据。不要在演示中输入真实凭据。

## 2. 自动步骤与验收

1. 检查项目文件、Docker API、Compose、构建所需的 Buildx、Linux 容器模式、控制面 TCP 端口和项目文件系统可用空间（至少 512 MiB，镜像和数据实际需要更多）。`--check` / `-Check` 不生成配置、不安装依赖、不启动服务。检查不能防止之后出现端口竞争或 Docker 独立磁盘耗尽。
2. 首次从 `.env.example` 生成 `.env`，用随机数填充数据库密码、JWT 密钥、Agent Token、控制台密码、客户端 ID 和密钥。之后只补空值或占位符，不打印密钥。不要提交或转发 `.env`，也不要将 `docker compose config` 的完整输出发给别人。
3. 首次启动自动按 Docker CPU 和内存的约 80% 填写节点容量，并检测 socket GID。Windows 通过本项目 Agent 镜像的临时容器读取 Linux socket 元数据。成功后设置 `AGENT_AUTODETECT=false`。
4. 校验 Compose 并构建两个镜像，启动 PostgreSQL 16、控制面和 Agent。控制面自动串行执行未应用的 SQL 迁移，无需手动导入。
5. 等待三个服务健康，然后运行 `check-ready`，验证 `/healthz`、`/readyz`、控制台页面与静态资源（如启用）及客户面板。默认安装不请求 OAuth 令牌，不消耗初始客户端的业务 API 额度。
6. 可选的 `check` 还会申请 OAuth 令牌，读取模板、配额、概览、操作历史及套餐。`smoke` 在此基础上用本地 `tpl_nginx` 创建 500m / 512 MiB 的临时环境，验证 HTTP 健康检查、停机、启动、重启和回环端口，最后请求删除。安装器 `--smoke-test` / `-SmokeTest` 还会通过宿主机 `curl` 访问随机端口并从 Nginx 日志核实同一请求返回 200。测试 TTL 为 600 秒；需保留默认 Nginx 的端口、访问日志和 API 的日志、读写、操作权限。

安装后复查，无需重新安装：

```bash
docker compose --profile agent ps
docker compose --profile agent exec -T control-plane /app/control-plane check-ready
docker compose --profile agent exec -T control-plane /app/control-plane check
docker compose --profile agent exec -T control-plane /app/control-plane smoke
```

最后两条均使用容器内 `127.0.0.1` 和初始客户端，遵守 `API_CLIENT_CIDRS`、`API_CLIENT_RPM`。只允许业务网段或额度有限时，请使用普通安装命令，在允许的业务主机上按[对接文档](docs/api/environment-api.md)验收，不必为安装放宽策略。`check-ready` 成功不代表业务请求已获授权。

默认入口：

- `http://127.0.0.1:8080/`：控制台。账号 `admin`，密码见安装目录 `.env` 中的 `CONSOLE_PASSWORD`。不使用 OAuth 客户端密钥登录。
- `http://127.0.0.1:8080/portal/`：独立客户面板。由[业务系统](docs/commerce.md)或“客户管理”生成 60 秒有效的单次登录链接。
- `GET http://127.0.0.1:8080/healthz`：数据库连通时返回 `{"status":"ok"}`。
- `GET http://127.0.0.1:8080/readyz`：可用项目、模板和节点心跳均存在时返回 `{"status":"ready"}`。这不代表剩余容量足够或镜像仓库可达。
- `GET http://127.0.0.1:8080/openapi.yaml`：接口定义。使用本地 `.env` 中的 `API_CLIENT_ID`、`API_CLIENT_SECRET`，按 [对接文档](docs/api/environment-api.md) 换取令牌。

## 3. 配置

可先执行准备模式，再用本地编辑器修改 `.env`。保持 `KEY=value` 格式，避免在系统环境变量中设置同名变量覆盖本地配置。修改后重新运行安装器。

| 变量 | 说明 |
|---|---|
| `CONTROL_PLANE_BIND_ADDRESS` / `CONTROL_PLANE_PORT` | 默认 `127.0.0.1:8080`。更改外部端口后同步调整 `PUBLIC_BASE_URL`，确保客户登录链接指向正确地址 |
| `CONSOLE_ENABLED` / `CONSOLE_PASSWORD` | 默认启用，安装器为 `admin` 生成独立随机密码，手动指定时至少 16 个字符。设 `CONSOLE_ENABLED=false` 可关闭页面及会话接口，保留 OAuth API |
| `PUBLIC_BASE_URL` | 通过 HTTPS 反向代理访问时设置为完整外部地址，例如 `https://console.example.com`，控制面据此校验请求来源并为登录 Cookie 添加 Secure |
| `POSTGRES_USER` / `POSTGRES_DB` / `POSTGRES_PASSWORD` | 默认账户及数据库 `mianyu`；自动密码为十六进制。已有数据卷更换密码需先同步修改数据库账户，不能只改文件 |
| `API_TENANT_ID` / `API_PROJECT_ID` | 默认 `tnt_demo` / `prj_demo`；仅修改变量不会创建新项目 |
| `API_CLIENT_ID` / `API_CLIENT_SECRET` | 初始机器客户端，密钥仅保存在服务端，至少 24 字符 |
| `API_CLIENT_CIDRS` / `API_CLIENT_RPM` | 初始客户端的来源网段和每分钟请求数，默认不限来源、600 次。多个 CIDR 用逗号分隔。普通安装和升级不需要放行回环地址，显式业务验收仍受策略约束 |
| `CONSOLE_TOTP_SECRET` | 可选，不带填充的 Base32 密钥，解码后至少 20 字节。验证器使用 6 位、30 秒、SHA-1。启用前先在受信设备上登记并安全备份，保持时钟同步 |
| `ALERT_SMTP_HOST` / `ALERT_SMTP_USER` / `ALERT_SMTP_PASSWORD` | 邮件服务器域名，固定直连 TLS 465；如需认证，用户名、密码一起设置 |
| `ALERT_FROM` / `ALERT_TO` | 发件和收件邮箱，各一个，不填写显示名 |
| `ALERT_WECOM_KEY` / `ALERT_DINGTALK_TOKEN` | 企业微信群机器人 key 或钉钉自定义机器人 access_token，填凭证而非整条 URL。仅支持文本消息；需关键词时可配置 `mianyuDocker`，未实现加签机器人 |
| `MIANYU_REGISTRY_CONFIG` | 私有镜像仓库专用 `config.json` 的宿主机绝对路径，需允许 UID 65532 读取。留空挂载空配置；不要把真实凭证放入源码目录 |
| `MIANYU_TERMINAL_ENABLED` | 默认 false；仅在可信节点开启，允许管理员在运行中的受管容器内使用非 root 命令或交互会话 |
| `AGENT_WORKERS` | 节点任务并发数，1 到 32，默认 4 |
| `AGENT_QUOTA_VOLUME_DRIVER` | 节点已安装且验证可执行容量配额的 Docker 卷插件，默认空。不能填写 `local`。带宽整形仅供具备相应权限的独立 Linux Agent，本 Compose 不授予宿主机网络管理权限 |
| `MIANYU_BACKUP_LIMIT_GIB` | 单份归档上限，1 到 64 GiB，默认 1；节点本地空间和任务超时仍可能先达到限制 |
| `MIANYU_S3_ENDPOINT` / `MIANYU_S3_REGION` / `MIANYU_S3_BUCKET` / `MIANYU_S3_ACCESS_KEY` / `MIANYU_S3_SECRET_KEY` | 节点端对象存储参数，详见[工具手册](docs/tools.md)。端点留空使用 AWS 默认值；自定义端点必须使用 HTTPS |
| `JWT_SECRET` / `AGENT_TOKEN` | 内部独立凭证，分别至少 32 / 24 字符，不得下发给 API 使用者 |
| `AGENT_ID` / `CONTROL_PLANE_URL` | 默认 `local-node-1` / `http://control-plane:8080`，有存量环境时不要变更节点 ID |
| `AGENT_CPU_MILLI` / `AGENT_MEMORY_MIB` | 可分配毫核和 MiB，不能低于已预占容量。手动配置前先将 `AGENT_AUTODETECT` 设为 `false` 并指定正确 `DOCKER_GID` |
| `AGENT_DISK_QUOTA_SUPPORTED` / `AGENT_DISK_GIB` | 默认 `false` / `20`。后者只是申报值。只有验证存储驱动支持写入层 `StorageOpt.size` 且容量充足时才可开启 |
| `ALLOW_PUBLIC_PORTS` / `ADVERTISE_ADDRESS` | 默认 `false` / `localhost`。开启后显式 `PUBLIC` 将发布到所有 IPv4 接口，需正确设置可达地址并自行保护端口 |
| `WEBHOOK_ID` / `WEBHOOK_URL` / `WEBHOOK_SECRET` | 默认均为空。要启用时同时配置 ID、受信任 HTTPS 地址和至少 32 字符的独立随机密钥。更改同一 ID 的 URL 会改变待投递事件的接收方 |

平台只接受预设模板。每个环境拥有独立桥接网络，不等于隔绝外网。默认通过宿主机 `127.0.0.1` 的随机端口访问。远程对接应通过 TLS 反向代理仅开放 `/oauth2/token`、`/api/v1/` 等必要接口，禁止公开 `/internal/`、数据库和 Docker API。只有 Agent 挂载 Docker socket，该权限接近宿主机管理员权限。

### 管理员访问

“API 客户端”创建的密钥只显示一次，丢失时创建新客户端并撤销旧客户端。权限、网段和启用状态在每次 API 请求时复核。来源使用 TCP 直连地址，不信任转发头；经反向代理时还需在代理层限制真实客户端 IP。每分钟限流为单进程计数。通过“审计日志”可按调用人、动作、资源或请求 ID 查询。

配置告警凭证并重启控制面后，在“系统设置”开启对应渠道。新告警才会入队，不回发历史记录；支持节点离线、容器缺失、异常启停和健康检查失败。投递失败按 1 分钟、5 分钟、30 分钟、2 小时、12 小时重试，最多 6 次。在“告警中心”查询各渠道状态。通知中只有项目、节点、环境 ID 和告警信息，不包含容器日志或密钥。

控制台使用独立的 `HttpOnly`、`SameSite=Strict` 会话 Cookie，有效期一小时，退出登录后失效。会话摘要和登录限流存放在共享数据库中，重启控制面不等于撤销会话。一分钟内登录失败 10 次会暂时限制登录。无密码时直接运行控制面默认不注册管理页面；安装器会补齐空密码，长期禁用应使用 `CONSOLE_ENABLED=false`。

- 重置登录密码：仅清空 `.env` 中的 `CONSOLE_PASSWORD=` 值，再运行安装器生成新密码。不要删除整个 `.env`，否则已有数据库密码会不匹配。
- 远程管理：仅在受信任的管理网络或 VPN 内通过 HTTPS 访问。以同一个站点根路径代理 `/`（精确匹配）、`/assets/`、`/console/` 和 `/openapi.yaml`，保留浏览器发送的 `Host`（包括非默认端口），透传 `Origin` 和 `X-Mianyu-Console`，不要缓存 `/console/` 或放开跨域。管理页面和业务 API 不需要共用对外暴露范围。
- 控制台中的 `PROJECT` 地址为 Docker 宿主机回环地址。远程浏览器中打开 `127.0.0.1` 会访问浏览器所在电脑，不是服务器。请在宿主机测试或配置受控的应用代理。

### 可选：应用 HTTPS 入口

只在已经持有并控制 DNS 区域、读过并同意 ACME 服务条款、已设置安全组限制的主机启用。此配置会额外对外发布 TCP 443，管理面仍默认只绑定回环。将应用域名 DNS 指向入口主机，确保 TLS-ALPN 验证可直达，不能在前面另做 TLS 终止。`.env` 示例：

```dotenv
MIANYU_INGRESS_ZONE=apps.example.com
MIANYU_INGRESS_CONTACT=ops@example.com
MIANYU_INGRESS_BACKENDS=local-node-1=192.168.1.3,node2=10.0.8.2
MIANYU_INGRESS_ACCEPT_TOS=false
```

确认上述条件后由管理员手动设置 `MIANYU_INGRESS_ACCEPT_TOS=true`。后端仅限白名单节点的受管 `PUBLIC` TCP 端点，另需 `ALLOW_PUBLIC_PORTS=true`，防火墙只应允许入口访问后端端口。执行 `docker compose -f docker-compose.yml -f scripts/ingress.compose.yml --profile agent up -d --build`；覆盖文件使用 `MIANYU_INGRESS_ADDR=:8443` 和持久卷 `MIANYU_INGRESS_CACHE=/var/lib/mianyu/certs`。妥善保护证书及 ACME 私钥，不要和双副本示例一起启用。后续维护继续使用同一组 Compose 文件。

## 4. 排查与升级

```bash
docker context show
docker info
docker compose --profile agent config --quiet
docker compose --profile agent logs --tail 100 postgres control-plane node-agent
```

- Windows Docker 启动失败：检查 Docker Desktop 的首次启动界面、WSL 2、Linux 容器模式和当前上下文。Linux 检查 `stat -c '%g %A %n' /var/run/docker.sock`。需要重新检测时设置 `AGENT_AUTODETECT=true`，注意这也会重算 CPU、内存。
- 从 v1.1 升级：保留原 `.env`、项目名、镜像和数据卷，另行备份配置、旧代码、数据库及业务卷。使用新版目录的 `bash scripts/ops.sh upgrade` 或 `.\scripts\ops.ps1 upgrade`，详见[运维手册](docs/ops.md)。配置缺项有 Compose 默认值；如需补齐 `.env`，应在创建升级快照前执行安装器的准备模式。恢复要求 `.env` 与快照摘要一致。不要手工修改已执行的 SQL 文件。
- 控制面首次启动自动应用迁移目录中尚未执行的 SQL，保留旧环境和原 API 路径。新增九个模板默认停用。建议为不同用途签发最小权限客户端。
- 根路径为 404 时检查控制台开关、密码和镜像版本。登录返回 403 时检查反向代理是否保留原 `Host` 及 `PUBLIC_BASE_URL` 是否与外部协议相符。登录返回 429 时稍后再试。
- `/healthz` 正常但 `/readyz` 为 503：检查 Agent 注册日志、节点 ID 和 socket 权限，以及默认项目和模板是否启用。
- `IMAGE_PULL_FAILED`：检查宿主机到镜像仓库的网络。`CAPACITY_UNAVAILABLE` 检查节点心跳和可分配资源。默认不支持临时磁盘硬配额，不要传正数 `ephemeralDiskGiB`。
- “系统设置”可下载诊断报告。平台不可用时运行 `bash scripts/ops.sh diagnose` 或 `.\scripts\ops.ps1 diagnose`。节点会采样、告警和有限自愈，但不会自动跨节点迁移或重建已丢失的容器。

## 5. 停止与卸载

**先通过控制台或 API 删除所有不再需要的环境，确认删除任务成功且预占归零。** Agent 创建的业务容器和网络不属于 Compose 服务。停止平台后，它们可能继续运行，TTL 回收也会暂停。清空数据库会丢失管理这些环境的记录。

```bash
docker compose --profile agent stop
docker compose --profile agent start
```

保留数据库卷和 `.env` 并移除平台容器：Linux 使用 `bash scripts/uninstall.sh`，Windows 使用 `powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\uninstall.ps1`。

加 `--purge` 或 `-Purge` 会永久删除 Compose 数据卷（含 PostgreSQL、节点本地备份及数据库模板初始化凭据）和 `.env`，并尝试删除应用镜像。仅在确认没有存量环境且已另存备份后执行。业务命名卷不属于 Compose，删除环境时由 Agent 清除。卸载不会删除远程节点数据或 S3 对象。

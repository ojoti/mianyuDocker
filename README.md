# mianyuDocker v1.4

基于 Docker 的多节点环境平台。可以在中文控制台里创建和管理环境，也可以由业务系统通过 HTTP API 传入 CPU、内存、端口、地区等配置，或按套餐开通和续费。Go 控制面将任务和配额保存在 PostgreSQL 16 中，只有工作节点上的 Agent 访问 Docker socket。

## 一键安装

**Windows**：解压完整项目后双击 [install.cmd](install.cmd)。缺少 Docker Desktop 时通过 WinGet 安装。首次使用可能需要确认许可、启用虚拟化和 WSL 2 或重启，完成后再次双击即可。使用 Linux 容器模式。

**Ubuntu / Debian**：在项目根目录执行：

```bash
sudo bash install.sh --smoke-test
```

安装器检查或安装 Docker、Compose 和 Buildx，生成 `.env`，构建并启动数据库、控制面和 Agent。无需在宿主机安装 Go、PostgreSQL。默认仅监听本机。`--smoke-test` 会额外创建一个临时 Nginx 环境，检查状态和端口后删除。Windows 对应 `.\install.cmd -SmokeTest`。

安装成功后打开 [管理控制台](http://127.0.0.1:8080/)，账号 `admin`，随机密码见安装目录 `.env` 中的 `CONSOLE_PASSWORD`。初始机器客户端使用独立的 `API_CLIENT_ID` 与 `API_CLIENT_SECRET`。重复安装保留非占位凭证。另见 [就绪状态](http://127.0.0.1:8080/readyz) 和 [OpenAPI 契约](http://127.0.0.1:8080/openapi.yaml)。

## 控制台

1. 在“节点与配额”确认节点在线。预占是已分配的资源额度，并非实际使用率。
2. 在“环境管理”选择“创建环境”，填写名称并选择模板。默认模板为非 root Nginx。表单中的 CPU 单位是核，`0.5` 对应 API 的 `500` 毫核。默认创建后 24 小时自动删除。
3. 点击环境名称查看访问地址、事件和日志。列表可改配、启停、重启和删除。停止不释放配额，修改有效期仍从原创建时间起算。
4. 在“操作记录”查看异步任务，确认失败原因并重试仍允许重试的任务。“API 对接”展示当前站点地址、项目 ID 和契约下载，不展示密钥。
5. 在“环境模板”中编辑、复制、启停或查看历史。初次安装另有 9 个停用模板：Ubuntu、Debian、Python、Node.js、Java、PHP、Redis、MySQL、PostgreSQL。请先验证镜像、非 root 用户和数据目录权限，再决定是否启用。
6. 在“产品套餐”和“客户管理”中创建套餐与客户，再进入“订单管理”快速开通、续费。客户通过一次性 SSO 链接进入 `/portal/`。支付、退款和客户身份核验由上游系统负责。
7. 在“系统设置”配置项目配额、默认有效期和告警开关，或下载诊断报告。日常对接请在“API 客户端”按需授权，单独设置来源网段和每分钟请求上限。

控制台和客户面板静态资源已嵌入控制面，不需要 Node.js 或外部 CDN。`CONSOLE_ENABLED=false` 关闭管理员登录和管理页面，不关闭客户面板或 OAuth API。

## 创建示例

使用 OAuth 令牌和唯一 `Idempotency-Key` 调用 `POST /api/v1/projects/prj_demo/environments`。以下配置表示 **1 核、1 GiB 内存、256 个进程、1 小时后回收**：

```json
{
  "name": "dev-web",
  "templateId": "tpl_nginx",
  "resources": {
    "requests": {"cpuMilli": 1000, "memoryMiB": 1024},
    "limits": {"cpuMilli": 1000, "memoryMiB": 1024, "pids": 256}
  },
  "lifecycle": {"ttlSeconds": 3600}
}
```

`202` 表示已受理。按 `operationId` 查询执行结果，成功后按 `environmentId` 查询 `status.endpoints`。默认示例只在 Docker 宿主机回环地址发布随机端口。停止仍占用配额，删除后释放。

## 文档

- [部署与排错](DEPLOYMENT.md)：安装选项、配置、验收、升级和卸载。
- [API 对接文档](docs/api/environment-api.md)：获取令牌、概览、创建、改配、启停、操作历史、幂等重试、日志和回调。
- [OpenAPI 3.1](api/openapi.yaml)：可直接导入接口工具。
- [套餐、订单和 SSO](docs/commerce.md)：客户配额、续费、到期停机与月流量限制。
- [节点接入与监控](docs/fleet.md)：独立凭证、区域、调度、超售、端口池、维护和故障对账。
- [运行时工具](docs/tools.md)：镜像、文件、非 root 单次命令、命名卷备份和 S3。
- [日常运维](docs/ops.md)：数据库快照、恢复、升级、回滚和诊断。
- [初始架构设计](docs/container-cloud-platform-design.md)：规划背景；实际能力以本版部署和对接文档为准。

运行边界：单控制面、单项目、多个受信任 Docker 节点，不是强隔离的多租户沙箱。禁止对接方传任意镜像或挂载宿主机目录，公网端口、命令执行和通知默认关闭。未启用磁盘硬配额时使用只读根文件系统和受限 tmpfs；命名卷不计入临时磁盘额度。月流量按采样累计，超额后异步停机；合同带宽字段不执行网络整形。Web 终端为限时单次命令，不提供交互式 PTY。

## 开源许可证

mianyuDocker（包括已发布的 v1.4）采用 [Apache License 2.0](LICENSE)（`Apache-2.0`）开源。
第三方组件保留各自的许可证，控制台图标的授权声明见 [Lucide 许可证](internal/api/web/lucide.txt)。

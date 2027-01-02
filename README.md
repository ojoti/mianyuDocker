# mianyuDocker v2.0.0-rc.2

[English](README.en.md) · [安装](DEPLOYMENT.md) · [接口文档](docs/api/environment-api.md) · [财务系统联动](docs/integration-finance.md) · [SDK](sdk/README.md) · [升级与验收](docs/v2.md)

基于 Docker 的多节点环境平台。可以在中文控制台里创建和管理环境，也可以由业务系统通过 HTTP API 传入 CPU、内存、端口、地区等配置，或按套餐开通和续费。Go 控制面将任务和配额保存在 PostgreSQL 16 中，只有工作节点上的 Agent 访问 Docker socket。

## 一键安装

**Windows**：解压完整项目后双击 [install.cmd](install.cmd)。缺少 Docker Desktop 时通过 WinGet 安装。首次使用可能需要确认许可、启用虚拟化和 WSL 2 或重启，完成后再次双击即可。使用 Linux 容器模式。

**Ubuntu / Debian**：在项目根目录执行：

```bash
sudo bash install.sh --smoke-test
```

安装器检查或安装 Docker、Compose 和 Buildx，生成 `.env`，构建并启动数据库、控制面和 Agent。无需在宿主机安装 Go、PostgreSQL。默认仅监听本机。`--smoke-test` 会额外创建临时 Nginx 环境，检查启停、实际 HTTP 请求与访问日志后清理。Windows 对应 `.\install.cmd -SmokeTest`。仅检查使用 `--check` 或 `-Check`。

这是候选版源码。预构建镜像、离线包、独立模拟演示和在线引导的前置条件见[部署指南](DEPLOYMENT.md)。从 v1.4 升级请先分别备份数据库、业务卷和配置。

## 财务系统联动

本项目可作为容器云执行层，与 [ojoti/mianyu-idc](https://github.com/ojoti/mianyu-idc) 财务系统联动。财务系统负责客户、计费、收款和订单状态；本项目负责环境编排、节点 Agent、资源配额和运行结果。

- 财务系统可通过 OAuth 商业 API 传递 CPU、内存、磁盘、持久卷、端口、流量和有效期等配置，执行开通、续费、改配、冻结、解冻、停复机和销毁。
- 财务系统也可以直接管理现有被控 Agent，使用注册、心跳、领任务、回报和状态协议；原有“独立控制面 + Agent”模式继续保留。
- 双方接口以[财务系统集成契约](docs/integration-finance.md)、[商业 API](docs/commerce.md)和[Agent 接入文档](docs/fleet.md)为准。不要把 Docker socket、客户端密钥或 OAuth 令牌交给浏览器。

安装成功后打开 [管理控制台](http://127.0.0.1:8080/)，账号 `admin`，随机密码见安装目录 `.env` 中的 `CONSOLE_PASSWORD`。初始机器客户端使用独立的 `API_CLIENT_ID` 与 `API_CLIENT_SECRET`。重复安装保留非占位凭证。另见 [就绪状态](http://127.0.0.1:8080/readyz) 和 [OpenAPI 契约](http://127.0.0.1:8080/openapi.yaml)。

## 控制台

1. 在“节点与配额”确认节点在线。预占是已分配的资源额度，并非实际使用率。
2. 在“环境管理”选择“创建环境”，填写名称并选择模板。默认模板为非 root Nginx。表单中的 CPU 单位是核，`0.5` 对应 API 的 `500` 毫核。默认创建后 24 小时自动删除。
3. 点击环境名称查看访问地址、事件和日志。列表可改配、启停、重启和删除。停止不释放配额，修改有效期仍从原创建时间起算。
4. 在“操作记录”查看异步任务，确认失败原因并重试仍允许重试的任务。“API 对接”展示当前站点地址、项目 ID 和契约下载，不展示密钥。
5. 在“环境模板”中编辑、复制、启停或查看历史。初次安装另有 9 个停用模板：Ubuntu、Debian、Python、Node.js、Java、PHP、Redis、MySQL、PostgreSQL。请先验证镜像、非 root 用户和数据目录权限，再决定是否启用。
6. 在“产品套餐”和“客户管理”中创建套餐与客户，再进入“订单管理”快速开通、续费。客户通过一次性 SSO 链接进入 `/portal/`。支付、退款和客户身份核验由上游系统负责。
7. 在“系统设置”配置项目配额、默认有效期和告警开关，或下载诊断报告。日常对接请在“API 客户端”按需授权，单独设置来源网段和每分钟请求上限。
8. 在“应用市场”选择应用或预热镜像，在“环境管理”搜索、排序和批量操作。在“备份与快照”校验归档、查看任务或恢复数据，在“克隆与迁移”核对每个目标的状态。
9. 在“客户管理”建立代理项目和独立凭证，通过左侧项目选择器切换管理范围。可为项目设置标志和主题色。“回调投递”可重放终态事件，接收端仍需按事件 ID 去重。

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
- [Go、PHP、Python SDK](sdk/README.md)：创建、改配、任务等待、订单和 SSO。
- [套餐、订单和 SSO](docs/commerce.md)：客户配额、续费、到期停机与月流量限制。
- [节点接入与监控](docs/fleet.md)：独立凭证、区域、调度、超售、端口池、维护和故障对账。
- [运行时工具](docs/tools.md)：镜像、文件、交互终端、备份、校验、克隆和停机迁移。
- [节点运行与恢复](docs/runtime-v2.md)：并发、重建回滚、带宽和持久卷硬限制。
- [日常运维](docs/ops.md)：数据库快照、恢复、升级、回滚和诊断。
- [初始架构设计](docs/container-cloud-platform-design.md)：规划背景；实际能力以本版部署和对接文档为准。

运行边界：可部署多个控制面副本，代理商按租户和项目隔离数据及额度，节点管理员和平台管理员仍属于受信任角色。共享 Docker 内核不是强隔离沙箱。公网端口、域名入口、命令执行、通知及宿主机升级守护默认关闭。合同带宽 `bandwidthMbps` 仅作记录；实际限速 `uploadMbps`、`downloadMbps` 和持久卷上限 `volumeGiB` 需单独启用节点能力。默认 Compose 不包含跨机数据库容灾。

## 开源许可证

mianyuDocker（包括已发布的 v1.4）采用 [Apache License 2.0](LICENSE)（`Apache-2.0`）开源。
第三方组件保留各自的许可证：[Lucide](internal/api/web/lucide.txt)、[xterm.js](internal/api/web/xterm-license.txt)、[Fit addon](internal/api/web/addon-fit-license.txt)、[highlight.js](internal/api/web/highlight-license.txt)。

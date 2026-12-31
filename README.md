# NexPanel

极低内存、跨平台、单可执行文件的 VPS 管理内核。NexPanel 把认证、权限、审计、存储、任务、市场和更新收敛到一个 Go 程序里；所有业务功能由限制字节码（NVM）插件提供，插件只能通过带权限校验的 Host API 请求系统能力。

> 设计基线：[docs/architecture.md](docs/architecture.md) · 冻结接口：[docs/interfaces.md](docs/interfaces.md)

![首页概览](docs/screenshots/dashboard.png)

![插件市场](docs/screenshots/market.png)


## 卸载

完全卸载 NexPanel（停止并删除服务、`/usr/local/bin/paneld`、`/etc/nexpanel`、`/var/lib/nexpanel`、`/var/log/nexpanel`、防火墙 7800 端口规则等）：

```sh
sudo paneld uninstall --yes
```

不删除数据目录可使用 `sudo paneld uninstall --keep-data --yes`；不带 `--yes` 时会要求输入 `yes` 确认。

## 特性

- **单二进制、零第三方 Go 依赖**：`CGO_ENABLED=0`，Go 标准库即可构建。
- **受限 NVM 沙箱**：自研栈式字节码、静态验证、fuel/栈/内存/超时/输出限制，无 FFI、socket、进程或文件系统指令。
- **插件即功能**：插件由 SDK 编译为 `module.nvm`，清单声明权限与一级/二级导航；安装启用后菜单自动出现。
- **插件全部独立发布**：所有插件（包括 `core.*` 官方插件和示例插件）源码统一在 [`nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins)，通过插件市场独立安装、升级、回滚和卸载；核心生产二进制不内嵌任何插件，插件不随面板核心更新。
- **核心插件自动预装**：面板安装/首次启动时自动从官方市场安装缺失的 `core.*` 官方核心插件的最新稳定版；已安装插件不会被核心更新覆盖，之后通过插件市场独立升级。
- **能力代理**：每次 Host API 调用都重新校验用户能力、插件已批准能力、参数和路径根目录。
- **插件能力提供者**：官方服务插件可以导出 capability 给其他插件，支持 manifest `provides`/`requires`、操作白名单、版本约束、生命周期依赖和独立审计；容器、数据库、系统账户、流式备份四个服务插件由官方市场独立发布。
- **内嵌 WAL+Snapshot 存储**：原子批次、崩溃重放、校验和、只读损坏保护。
- **持久任务队列**：有界队列、全局/单插件并发限制、取消、重试、分片日志、SSE。
- **GitHub 静态市场**：两级索引、Ed25519 规范 JSON 签名、包摘要+签名校验、安全解压、安装/升级/回滚事务和离线缓存。
- **安全下载**：HTTPS-only、重定向逐跳校验、SSRF 地址拦截、代理前缀链、显式 HTTP CONNECT 代理、流式哈希。
- **原生界面**：无前端框架的响应式 Shell、暗/亮主题、Web Components、标签页、动态侧边栏、沙箱 iframe 插件桥。
- **核心自更新**：签名元数据、流式下载、`--self-test`、原子替换、回滚副本、并发互斥（需服务管理器重启生效）。

## 环境

- 构建：Go 1.24+；目标主机不需要安装 Go。
- 首批平台：Linux amd64/arm64、Windows amd64（Windows 适配器已实现，真实 Windows Server 集成验证见“当前边界”）。

## 快速开始

### 一键安装（默认镜像代理，安装后自启动）

```bash
curl -fsSL https://v4.gh-proxy.org/https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo sh
```

脚本会：

- 通过默认镜像 `https://v4.gh-proxy.org/${url}` 下载 `paneld` 发布包（代理失败自动回退直连）；
- 校验 `SHA256SUMS` 并执行 `paneld --doctor`；
- 安装到 `/usr/local/bin/paneld`，创建 `/etc/nexpanel`、`/var/lib/nexpanel`；
- 首次安装生成每机独立的 TLS 自签证书，默认监听 `0.0.0.0:7800` HTTPS，可直接通过外网 IP 访问（浏览器会提示证书不受信任，生产建议替换为受信任证书/域名证书）；
- 首次安装生成随机 Owner 密码，保存到 `/root/nexpanel-initial-admin.txt`（0600）；
- 自动从官方插件市场预装最新稳定版核心插件（`core.dashboard`、文件管理、进程/任务/插件中心、容器/数据库/用户/备份服务提供者）；`NEXPANEL_PREINSTALL=0` 可跳过；
- 检测到 **systemd** 时注册并启用 `nexpanel.service`，检测到 **OpenRC** 时注册 `nexpanel` 服务到 `default` runlevel，随后立即启动；
- 不会暴露明文 HTTP 登录接口；只接受 HTTPS。

核心插件在安装时自动从官方市场预装为最新稳定版，之后可在插件市场独立更新。若安装时市场暂时不可达，面板服务会在后续启动时重试；每个核心插件只自动预装一次，管理员之后移除的插件不会被后续启动重新安装。

安装完成后访问（以实际公网 IP 为准）：

```text
https://<server-public-ip>:7800/
```

云安全组/防火墙需允许 TCP 7800。若只希望本地监听，可显式使用：

```bash
curl -fsSL https://v4.gh-proxy.org/https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo env NEXPANEL_LOOPBACK_ONLY=1 sh
```

然后通过 SSH 隧道访问 `http://127.0.0.1:7800`。安装/登录后请修改初始密码。需要直连 GitHub 时使用 `NEXPANEL_MIRROR=direct`；已有受信任证书可通过 `NEXPANEL_TLS_CERT`、`NEXPANEL_TLS_KEY` 指定。

```bash
curl -fsSL https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo sh
```

该一键脚本面向 Linux；Windows 请使用 Release 中的 `.exe`，Windows 原生服务/自启动适配仍在后续版本。

### 手动安装

```bash
# 构建
CGO_ENABLED=0 go build -o bin/paneld ./cmd/paneld
CGO_ENABLED=0 go build -o bin/nexpanel ./cmd/nexpanel

# 本地数据目录（也可使用默认 /etc/nexpanel + /var/lib/nexpanel）
mkdir -p ./devdata
cat > ./devdata/paneld.json <<'EOF'
{
  "listen": "127.0.0.1:7800",
  "data_dir": "/absolute/path/to/devdata/data",
  "log_dir": "/absolute/path/to/devdata/logs"
}
EOF

# 创建 Owner（不提供默认账号密码）
printf 'change-me-now\n' > ./devdata/pw
./bin/paneld --config ./devdata/paneld.json --create-user admin --password-file ./devdata/pw

# 前台启动
./bin/paneld --config ./devdata/paneld.json
```

打开 `http://127.0.0.1:7800/`。远程监听必须同时配置 `tls_cert` 与 `tls_key`，否则核心拒绝启动；公网不会以明文暴露登录。

部署前/换发行版时可以在目标机本地运行无网络诊断：

```bash
./bin/paneld --doctor
```

`--doctor` 会校验临时 WAL 存储、NVM、内嵌插件检查（生产应为 0）、OS 身份、系统能力清单和 loopback
监听，输出 JSON；不读写生产数据目录。`--self-test` 是更轻量的发布自检。

首次安装也可以通过一次性令牌初始化：

```bash
printf 'one-time-token\n' > ./devdata/bootstrap.token
./bin/paneld --config ./devdata/paneld.json --bootstrap-token-file ./devdata/bootstrap.token
# 然后 POST /api/v1/auth/bootstrap {token, username, password}
```

令牌文件读取后会被删除，并在成功创建第一个 Owner 后失效。

## 仓库结构

```text
cmd/paneld            核心可执行文件
cmd/nexpanel          SDK 开发 CLI（仅开发期使用）
internal/             核心、NVM、OS 适配器、市场、更新器、HTTP、UI 嵌入
builtin-plugins/      插件测试夹具快照（仅测试使用，不链接进生产 paneld）
sdk/                  NexScript 编译器、模板、Host API schema、文档
tools/                nxc、devhost、发布辅助工具
docs/                 架构、冻结接口、安全说明
tests/                集成/安全/兼容性测试入口
updates/              签名后的核心更新元数据示例
```

## 官方插件（通过插件市场独立安装/更新）

| 插件 | 功能 | 导航 |
|---|---|---|
| `core.dashboard` | 身份、指标、最近任务 | 首页固定入口 |
| `core.file-manager` | 文件浏览、读写、目录、重命名 | 文件管理 |
| `core.process-manager` | 进程列表/信号、服务列表/控制 | 系统管理 |
| `core.task-center` | 任务列表、详情、分页日志、取消 | 系统管理 |
| `core.plugin-center` | 市场、已安装、更新、回滚、市场源 | 系统管理 |
| `core.container-service` | 容器运行时能力提供者（container.read/control/create） | 无 UI |
| `core.database-service` | MySQL/PostgreSQL 客户端能力提供者（database.read/manage） | 无 UI |
| `core.user-service` | 系统用户/用户组能力提供者（system.user.*/system.group.*） | 无 UI |
| `core.backup-service` | 流式备份能力提供者（backup.stream/archive/transfer/copy/hash） | 无 UI |

所有官方插件走与第三方插件相同的 Manifest、NVM、Host API、市场签名和更新流程。生产 `paneld` 不内嵌插件实现；`builtin-plugins/` 只保留给核心单元测试作为夹具，不进入发布二进制。安装时由安装器/首次启动调用官方市场安装缺失的核心插件，并自动批准其签名清单声明的能力；每个核心插件只自动预装一次。安装后的官方插件和第三方插件一样可以禁用、升级、回滚和卸载，核心更新不会覆盖已安装的插件版本。

所有插件的唯一维护入口是
[`zhangsen0/nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins)：

- `plugins/core/` — 官方插件源码（`core.*`，由官方市场签名发布）；
- `plugins/examples/` — 示例插件（`example.*`）；
- `plugins/<category>/` — 后续官方业务插件；
- 每个插件独立 SemVer、独立发布标签 `<plugin-id>-v<version>` 和独立回滚点。

详细规则见 [docs/plugin-repositories.md](docs/plugin-repositories.md) 与插件仓库的
[仓库规划](https://github.com/zhangsen0/nexpanel-plugins/blob/main/docs/PLUGIN_REPO_PLAN.md)。

## SDK

```bash
./bin/nexpanel plugin init nginx-manager --template=service-manager
cd nginx-manager
../bin/nexpanel plugin dev --os=linux-debian   # 本地 Mock Host，实时重载
../bin/nexpanel plugin test
../bin/nexpanel plugin build --release
../bin/nexpanel plugin validate dist/nginx-manager-1.0.0.nxp
../bin/nexpanel market prepare-publish --market=official --repository=https://github.com/you/repo
```

`nexpanel plugin dev` 默认使用确定性 Mock Host，不操作真实主机；`--real-os` 会被拒绝。开发 CLI 不会进入目标 VPS。

NexScript 是开发期语言，仅支持面板插件所需的最小子集（函数、map/list/string/int、if/while、Host 调用）。完整语法与 Host API 见 [sdk/README.md](sdk/README.md)、[sdk/host_api.md](sdk/host_api.md) 与 [sdk/host-api.schema.json](sdk/host-api.schema.json)。
插件服务能力提供者模型见 [docs/service-providers.md](docs/service-providers.md)。
面向插件开发 Agent 的自包含手册（含完整 Host API 与语言附录）见 [PLUGIN_DEVELOPMENT_MANUAL.md](https://github.com/zhangsen0/nexpanel-plugins/blob/main/docs/PLUGIN_DEVELOPMENT_MANUAL.md)。

## 市场与发布

默认官方市场已合并到插件单仓库
[`zhangsen0/nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins)：
插件源码、发布工作流、GitHub Releases 和静态市场元数据统一维护。旧仓库
`zhangsen0/nexpanel-market` 已停用。市场静态文件位于该仓库根目录，包含：

- `index.json` 与 `signatures/index.json.sig`
- `plugins/<id>.json` 与 `signatures/plugins/<id>/<version>.json.sig`
- 插件发布包由插件仓库的 GitHub Release 提供，市场记录引用其 HTTPS URL；包签名载荷为规范 JSON `{"id","sha256","version"}`
- JSON Schema 与 `scripts/validate_market.py`（GitHub Actions 执行 schema、签名、摘要、包内容校验）

核心内置公钥 `nexpanel-2026`。私钥不进入仓库；本交付使用的临时发布私钥仅保存在构建环境，不随代码分发。正式上线前应替换为受保护的离线/CI 密钥并轮换。

## 测试

```bash
./scripts/check-stdlib-only.sh
go test ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/paneld
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./cmd/paneld
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/paneld
./bin/paneld --self-test
```

集成测试覆盖认证/CSRF、RBAC、插件调用、测试夹具文件管理、权限边界、审计；市场、归档、签名、存储恢复、NVM 资源限制、OS 适配器与更新器各有单元测试。`go test -race` 需要 C 编译器；本环境未安装 gcc，因此在 CI/带 gcc 的机器上运行。

本次交付的自动测试、CentOS Stream 9 实机测试、浏览器测试与内存数据记录在 [docs/test-evidence.md](docs/test-evidence.md)。

## 部署与运行说明

- Linux/Windows 的 `NetworkApply`、`FirewallApply` 支持快照、自动回滚定时器以及 `confirm`/`rollback` 操作，调用方在超时前确认即可生效。
- Windows 适配器实现完整 OSAdapter 接口（Win32 + 固定参数内置工具）并覆盖 Win32 账户、权限、ACL 等能力；已通过交叉编译、解析器测试与 Wine 探针，生产环境建议在目标 Windows Server 完成一次集成验收。Windows 服务安装与核心自更新由管理员按部署流程执行。
- 更新器完成签名校验、下载、自检、原子替换与回滚；Linux 支持原子替换与回滚，更新后在服务管理器或管理员重启进程生效。
- `panel.jobs.enqueue` 支持立即执行和定时任务（5 段 cron、`@hourly/@daily/@weekly/@monthly/@yearly/@annually`、`@every <duration>`），任务持久化并在重启后恢复。
- 官方市场支持 GitHub 公网源签名校验、安装、更新、回滚、禁用/启用和卸载；`core.*` 官方插件同样通过市场维护。
- CSP 对插件 UI 采用 `sandbox allow-scripts` 与受限静态源；插件通过 Shell Bridge 和核心鉴权访问业务，不获取 Cookie/CSRF。
- 插件 UI 的 CSP 为 `connect-src 'none'`；`filesystem.transfer`/`backup.transfer` 签发的流式 URL 可通过 Shell Bridge 或顶层浏览器导航使用，后端提供 `GET|PUT /api/v1/transfers/{token}` 接口。
- 核心提供 `logs.read` 结构化日志读取与 `ssh.session` 真实 PTY/OpenSSH 会话能力（`v0.1.1` 起），用于日志中心与 WebSSH 网页终端插件。
- `plugin.update` Host API 支持 `uninstall` 操作（`v0.1.2` 起），插件中心可卸载非核心插件；`core.*` 与内置插件受保护不可卸载，卸载时保留插件数据。

## License

MIT。见 [LICENSE](LICENSE)。

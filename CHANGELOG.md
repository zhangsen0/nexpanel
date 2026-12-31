# NexPanel 更新日志

## [0.1.25] - 2026-12-31

- 插件市场刷新在签名校验失败时自动带缓存绕过参数重试一次，修复刚发布插件后经前缀代理刷新出现 `PLUGIN_SIGNATURE_INVALID: market metadata signature verification failed`（代理缓存了不同时间的 `index.json` 与签名文件）的问题。
- `install.sh` 默认安装版本更新到 0.1.25。

## [0.1.24] - 2026-12-31

- 容器网络与数据卷创建支持幂等：`network_create` / `volume_create` 遇到已存在的同名资源时先 inspect 确认并复用，不再返回 CONFLICT，修复应用一键部署失败后重试时的 `network_create failed: operation conflicts with the current state` 问题（配合 `containers.app-store` 1.2.6）。
- `install.sh` 默认安装版本更新到 0.1.24。

## [0.1.23] - 2026-12-31

- 新增容器镜像升级能力（`container.control.image_upgrade`）：按容器当前镜像拉取最新版，镜像有更新时保留原配置（端口、环境变量、数据卷、网络、重启策略等）重建容器，命名卷数据保留；镜像未变化时自动跳过，重建失败时尝试回滚旧镜像。
- 包含 0.1.22：`runtime_mirrors` 改由核心容器 Provider 统一写入容器镜像源配置，修复应用一键部署「镜像加速源」报 `CAPABILITY_DENIED: 当前插件未获得文件系统根目录授权`；容器命令默认超时提升到 30 分钟、插件 `timeout_ms` 上限提升到 1800000，修复首次拉取较大镜像报 `TASK_TIMEOUT: container runtime run timed out`。
- 包含 0.1.22：新增 Docker 拉取代理配置（`runtime_pull_proxy_get` / `runtime_pull_proxy_set`），支持前缀镜像代理（默认 `https://v4.gh-proxy.org/${url}`，`nginx:latest` → `v4.gh-proxy.org/docker/nginx:latest`）、前缀账号密码、HTTP/HTTPS 代理与直连回退。
- 包含 0.1.22：`paneld uninstall` 支持完全卸载（停止并删除服务、程序、配置、TLS、数据、日志、初始管理员文件与 7800 端口防火墙规则，支持 `--yes` / `--keep-data`）。
- `install.sh` 默认安装版本更新到 0.1.23。

## [0.1.22] - 2026-12-31

- 修复「应用一键部署 → 镜像加速源」报 `CAPABILITY_DENIED: 当前插件未获得文件系统根目录授权`：`container.control.runtime_mirrors` 现在由核心容器 Provider 统一写入 `/etc/containers/registries.conf.d/999-nexpanel-mirrors.conf`，并在检测到 Docker 时继续同步写入 `/etc/docker/daemon.json` 与重启 Docker 服务，插件无需再申请文件系统根目录授权。
- 镜像源地址在核心侧增加格式校验，禁止换行、引号等可注入配置的字符；容器镜像源配置仅在内容变化时原子写入。
- 容器命令默认超时从 5 分钟提升到 30 分钟，插件 `timeout_ms` 上限同步提升到 1800000（30 分钟），修复首次拉取较大镜像（如 ghcr.io）时部署步骤报 `TASK_TIMEOUT: container runtime run timed out` 的问题。
- 新增 Docker 拉取代理配置（`container.control.runtime_pull_proxy_get` / `runtime_pull_proxy_set`）：支持前缀镜像代理（默认 `https://v4.gh-proxy.org/${url}`，Docker Hub 镜像会改写为 `v4.gh-proxy.org/docker/<镜像>` 后拉取，例如 `nginx:latest` → `v4.gh-proxy.org/docker/nginx:latest`）、前缀账号密码（写入 Docker 凭据）、HTTP/HTTPS 代理（含账号密码，写入 Docker systemd 代理配置并重启服务）以及前缀失败时的直连回退。
- `paneld uninstall` 命令支持完全卸载：停止并移除 NexPanel 服务、二进制、配置、TLS 证书、数据、日志、初始管理员密码文件与 7800 端口防火墙规则，支持 `--yes` 与 `--keep-data`。
- `install.sh` 默认安装版本更新到 0.1.22。

## [0.1.21] - 2026-12-31

- `system.service.control` 新增 `enable` / `disable` 动作（systemd），供插件让新建服务开机自启。
- `download.proxies` 自动把旧版默认镜像 `https://gh-proxy.org/` 迁移为新的默认前缀 `https://v4.gh-proxy.org/${url}`（自定义前缀不受影响）。
- `install.sh` 默认安装版本更新到 0.1.21，并默认使用 `https://v4.gh-proxy.org/${url}` 前缀下载。

## [0.1.20] - 2026-12-31

- 系统设置新增「下载代理」统一配置：支持前缀代理（默认 `https://v4.gh-proxy.org/${url}`，`${url}` 占位符替换为原始地址，可选用户名/密码 Basic 认证）、HTTP/HTTPS CONNECT 代理（可选账号密码）以及代理失败时直连回退；保存后立即作用于面板更新、插件市场刷新、插件安装/升级与核心插件自动更新，无需重启面板。
- 下载管理器支持 `${url}` 前缀占位符、按域名范围使用前缀代理（默认对 `github.com` / `githubusercontent.com` 生效）以及前缀代理 Basic 认证。
- 面板升级后自动更新已安装的官方核心插件：启动时检测面板版本变化，后台刷新官方市场并把已安装核心插件升级到最新兼容稳定版；失败时保留旧版本标记并在下次启动重试，管理员已删除的插件不会被重新安装。
- `install.sh` 默认 GitHub 下载前缀改为 `https://v4.gh-proxy.org/${url}`，支持直接填写带 `${url}` 占位符的前缀。

## [0.1.19] - 2026-12-31

- `system.service.control` 新增 `daemon-reload` 动作（无需服务名），支持插件写入新的 systemd 单元后重新加载配置。
- `http_profiles.allowed_hosts` 支持显式 `"*"` 通配符（由管理员在面板配置中授权，仍受 HTTPS 与环回/内网地址保护约束），便于订阅类插件拉取多个 HTTPS 订阅源。
- 配合「节点与订阅」插件 (`network.node-subscription`)：原生 sing-box 多协议节点 + 远程订阅拉取 + Nginx 聚合订阅链接，不依赖容器运行时。

## [0.1.18] - 2026-12-31

- 修复插件市场刷新/安装/更新在插件中心调用时固定约 5 秒超时（504 `PLUGIN_TIMEOUT`）的问题：`core.plugin-center` 插件调用超时由 5 秒提升到 300 秒。
- 默认启用软件包安装能力（`allow_package_install` 默认 `true`，仍可在 `paneld.json` 显式设为 `false` 关闭），并在配置加载时保留显式关闭设置；修复 PHP 多版本管理点击「安装软件包」返回 `UNSUPPORTED: 管理员未启用软件安装能力` 的问题。
- `web.php-manager` 插件调用超时由 5 秒提升到 300 秒，避免 `dnf`/`apt` 等真实软件包安装因耗时较长被中断。
- 补齐真实服务链路测试覆盖：Nginx 站点管理、PHP-FPM、MariaDB、PostgreSQL、Redis、FirewallD 及插件市场安装/卸载均实际部署验证。

## [0.1.17] - 2026-12-31

- Docker 安装（apt 系发行版）：显式安装 `docker-cli`，修复 Debian 13 / Ubuntu 上 `docker.io` 安装成功但系统中没有 `docker` 命令的问题。
- Docker 静态二进制回退：内置标准 CA 证书包并与系统根证书合并，未安装 `ca-certificates` 的最小系统也能正常通过 HTTPS 下载静态二进制。
- dnf/yum 主安装命令超时后直接进入 Docker 静态二进制回退，不再依次等待多个慢仓库包候选。
- 更新检查与更新说明拉取：优先使用已配置的下载代理并附加随机参数绕过 CDN 缓存，代理失败再回退直连，直连超时缩短为 8 秒；修复更新检查耗时约 90 秒和并发检查失败的问题。

## [0.1.16] - 2026-12-31

- 面板「更新说明」现在会展示每个版本的更新日志，数据来自仓库 `CHANGELOG.md` 的对应版本段落和签名更新源旁的 `updates/stable.json.notes`。
- 更新元数据直连获取增加唯一查询参数并禁用环境代理，避免 GitHub raw 边缘缓存不一致导致签名校验失败。
- 包含 0.1.15 修复：更新元数据直连重试，失败后再回退配置代理。
- 包含 0.1.14 修复：Docker 包管理器安装后未检测到可执行文件时自动回退官方静态二进制，并执行 `systemctl daemon-reload`。

## [0.1.15] - 2026-12-31

- 更新元数据与签名文件直连获取时增加唯一查询参数（nonce），避免缓存不一致导致 `PLUGIN_SIGNATURE_INVALID`。
- 直连失败重试后再回退配置的下载代理。

## [0.1.14] - 2026-12-31

- Docker 安装流程在包管理器执行成功后校验 Docker 可执行文件；若不存在（如部分 Debian 13 arm64 环境 `docker.io` 未提供 CLI）自动回退官方静态二进制。
- 静态二进制安装写入 systemd unit 后自动执行 `systemctl daemon-reload`，确保服务正常启动。

## [0.1.13] - 2026-12-31

- 更新元数据优先直连 GitHub raw 获取，失败时再回退配置的代理，避免 `gh-proxy` 缓存旧 `stable.json`。

## [0.1.12] - 2026-12-31

- 面板启动时把当前运行版本同步写入 `updates/state.json`，修复首次安装自更新报 `current installation version is unknown`。
- 更新器增加安装状态同步测试。

## [0.1.11] - 2026-12-31

- 发布构建通过 `-ldflags` 注入真实版本号，修复面板始终自报 `0.1.0`、检测不到新版的问题。
- 重新签名发布 `updates/stable.json`，包含 `linux/amd64`、`linux/arm64`、`windows/amd64` 产物。

## [0.1.10] - 2026-12-31

- Docker 服务启动/重启失败时自动执行 `systemctl reset-failed docker` 后重试，修复 systemd `start-limit-hit` 导致 Docker 无法恢复。

## [0.1.9] - 2026-12-31

- 新增容器运行环境一键安装 Docker：支持主流 Linux 发行版包管理器与静态二进制回退，以及 Windows Docker Desktop。
- 新增 Docker 镜像加速源同步写入 `daemon.json`，保留其他配置并自动补全 `https://`。
- 插件调用超时提升到 300 秒。

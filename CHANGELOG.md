# NexPanel 更新日志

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

#!/bin/sh
# NexPanel 核心升级脚本（保留现有配置、证书、数据、日志与已装插件数据）
#
# 用法：
#   sudo sh nexpanel-upgrade.sh                  # 升级到脚本默认版本（当前 0.1.24）
#   sudo sh nexpanel-upgrade.sh 0.1.23           # 指定版本
#   sudo NEXPANEL_VERSION=0.1.23 sh nexpanel-upgrade.sh
#
# 可选环境变量：
#   NEXPANEL_MIRROR=https://v4.gh-proxy.org/${url}   # 下载前缀，默认即此值；direct 或空字符串表示直连 GitHub
#   NEXPANEL_KEEP_BACKUPS=1                          # 保留旧二进制备份，默认保留最近 3 份
#
# 说明：
#   - 自动识别 Linux amd64 / arm64，下载 paneld-linux-<arch> 与 SHA256SUMS 并校验
#   - 停止现有服务 -> 备份旧二进制 -> 原子替换 -> 启动服务；启动失败自动回滚旧版本
#   - 核心启动时会按版本自动升级官方核心插件；其他插件在面板「插件中心」更新即可
set -eu

REPO="zhangsen0/nexpanel"
VERSION="${1:-${NEXPANEL_VERSION:-0.1.24}}"
MIRROR="${NEXPANEL_MIRROR:-https://v4.gh-proxy.org/\${url}}"
BINARY="/usr/local/bin/paneld"
BACKUP_KEEP="${NEXPANEL_KEEP_BACKUPS:-3}"

fail() {
    echo "NexPanel upgrade: $*" >&2
    exit 1
}

[ "$(id -u)" = "0" ] || fail "请使用 root 运行（例如 sudo sh nexpanel-upgrade.sh）"
command -v curl >/dev/null 2>&1 || fail "未找到 curl"

case "$(uname -s)" in
    Linux) ;;
    *) fail "该脚本仅支持 Linux；Windows 请直接替换 paneld-windows-amd64.exe" ;;
esac

case "$(uname -m)" in
    x86_64|amd64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) fail "不支持的 CPU 架构: $(uname -m)" ;;
esac

case "$VERSION" in
    v*) VERSION="${VERSION#v}" ;;
esac
case "$VERSION" in
    ''|*[!0-9.]*) fail "版本号格式不正确: $VERSION" ;;
esac

case "$MIRROR" in
    ""|direct|none) MIRROR="" ;;
    *'${url}'*) ;;
    */) ;;
    *) MIRROR="$MIRROR/" ;;
esac

TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/nexpanel-upgrade.XXXXXX") || fail "无法创建临时目录"
cleanup() { rm -rf "$TMPDIR"; }
trap cleanup EXIT INT TERM

fetch() {
    url=$1
    out=$2
    if [ -n "$MIRROR" ]; then
        case "$MIRROR" in
            *'${url}'*) proxied=$(printf '%s' "$MIRROR" | sed "s|\${url}|$url|g") ;;
            *) proxied="${MIRROR}${url}" ;;
        esac
        if curl -fsSL --retry 2 --connect-timeout 15 --max-time 300 -o "$out" "$proxied" 2>/dev/null; then
            return 0
        fi
        echo "前缀代理下载失败，尝试直连 GitHub..." >&2
    fi
    curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "$out" "$url"
}

# 识别服务管理器
SERVICE=""
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] &&
    systemctl list-unit-files nexpanel.service >/dev/null 2>&1 &&
    systemctl cat nexpanel.service >/dev/null 2>&1; then
    SERVICE="systemd"
elif command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nexpanel ]; then
    SERVICE="openrc"
fi

BASE_URL="https://github.com/$REPO/releases/download/v$VERSION"
ASSET="paneld-linux-$ARCH"
echo "准备升级 NexPanel 到 v$VERSION ($ASSET)..."
fetch "$BASE_URL/$ASSET" "$TMPDIR/$ASSET" || fail "下载 $ASSET 失败"
fetch "$BASE_URL/SHA256SUMS" "$TMPDIR/SHA256SUMS" || fail "下载 SHA256SUMS 失败"

want=$(awk -v f="$ASSET" '$2 == f {print $1; exit}' "$TMPDIR/SHA256SUMS")
[ -n "$want" ] || fail "SHA256SUMS 中未找到 $ASSET"
if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$TMPDIR/$ASSET" | awk '{print $1}')
else
    got=$(openssl dgst -sha256 "$TMPDIR/$ASSET" | awk '{print $NF}')
fi
[ "$got" = "$want" ] || fail "SHA-256 校验失败（期望 $want，实际 $got）"
echo "SHA-256 校验通过"

OLD_VERSION=""
if [ -x "$BINARY" ]; then
    OLD_VERSION=$("$BINARY" --version 2>/dev/null | head -1 || true)
fi

# 先准备好新二进制并通过版本自检，再停服务
cp "$TMPDIR/$ASSET" "$TMPDIR/paneld.new"
chmod 0755 "$TMPDIR/paneld.new"
chk=$("$TMPDIR/paneld.new" --version 2>&1 | head -1 || true)
case "$chk" in
    *"$VERSION"*) ;;
    *) fail "新二进制自检失败: $chk" ;;
esac

if [ -f "$BINARY" ] && [ "$BACKUP_KEEP" != "0" ]; then
    BACKUP="$BINARY.bak.$(date +%Y%m%d-%H%M%S)"
    cp -p "$BINARY" "$BACKUP" || fail "备份旧二进制失败"
    echo "已备份旧版本到 $BACKUP"
fi

stop_service() {
    case "$SERVICE" in
        systemd) systemctl stop nexpanel >/dev/null 2>&1 || true ;;
        openrc) rc-service nexpanel stop >/dev/null 2>&1 || true ;;
    esac
}

start_service() {
    case "$SERVICE" in
        systemd) systemctl start nexpanel ;;
        openrc) rc-service nexpanel start ;;
        *) return 0 ;;
    esac
}

service_ok() {
    sleep 2
    case "$SERVICE" in
        systemd) systemctl is-active --quiet nexpanel ;;
        openrc) rc-service nexpanel status >/dev/null 2>&1 ;;
        *) "$BINARY" --version >/dev/null 2>&1 ;;
    esac
}

stop_service
mkdir -p /usr/local/bin
install -m 0755 "$TMPDIR/paneld.new" "$BINARY.new"
mv -f "$BINARY.new" "$BINARY"

if ! start_service; then
    echo "新版本服务启动失败，正在回滚..." >&2
    if [ -n "${BACKUP:-}" ] && [ -f "$BACKUP" ]; then
        stop_service
        cp -p "$BACKUP" "$BINARY"
        start_service || true
        echo "已回滚到升级前版本" >&2
    fi
    fail "升级失败"
fi

if ! service_ok; then
    echo "新版本服务未能保持运行，正在回滚..." >&2
    if [ -n "${BACKUP:-}" ] && [ -f "$BACKUP" ]; then
        stop_service
        cp -p "$BACKUP" "$BINARY"
        start_service || true
        echo "已回滚到升级前版本" >&2
    fi
    fail "升级后服务检查失败"
fi

# 清理超出保留数量的旧备份（仅清理本脚本生成的 .bak.<时间戳>）
if [ -f "$BINARY" ] && [ "$BACKUP_KEEP" != "0" ]; then
    ls -1t "$BINARY".bak.* 2>/dev/null | awk -v keep="$BACKUP_KEEP" 'NR > keep' | while IFS= read -r old; do
        rm -f "$old"
    done
fi

echo "升级完成：${OLD_VERSION:-未知版本} -> $("$BINARY" --version 2>/dev/null | head -1)"
if [ "$SERVICE" = "" ]; then
    echo "未检测到 nexpanel 服务，请手动重启正在运行的 paneld 进程使新版本生效。"
fi
echo "说明：核心启动时会自动把内置核心插件升级到最新版；其余插件请在面板「插件中心」更新。"

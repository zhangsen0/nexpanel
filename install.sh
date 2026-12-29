#!/bin/sh
# NexPanel one-command installer for Linux.
#
# Usage (default GitHub mirror prefix):
#   curl -fsSL https://gh-proxy.org/https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo sh
#
# Environment overrides:
#   NEXPANEL_VERSION=0.1.0
#   NEXPANEL_MIRROR=https://gh-proxy.org/   (or "direct" / empty for no prefix)
#
# This script installs the single binary to /usr/local/bin/paneld, creates the
# private config/data/log directories, verifies SHA-256 + --doctor, creates a
# random initial Owner when the data store is new, and enables the systemd unit
# when systemd is available. It never exposes a remote plaintext listener.
set -eu

VERSION="${NEXPANEL_VERSION:-0.1.0}"
REPO="zhangsen0/nexpanel"
MIRROR="${NEXPANEL_MIRROR:-https://gh-proxy.org/}"
CONFIG="/etc/nexpanel/paneld.json"
BINARY="/usr/local/bin/paneld"
DATA_DIR="/var/lib/nexpanel"
LOG_DIR="/var/log/nexpanel"

fail() {
    echo "NexPanel installer: $*" >&2
    exit 1
}

if [ "$(id -u)" != "0" ]; then
    fail "please run as root (for example: ... | sudo sh)"
fi
if [ "$(uname -s)" != "Linux" ]; then
    fail "this curl installer supports Linux only; use the Windows .exe release on Windows"
fi

case "$(uname -m)" in
    x86_64|amd64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) fail "unsupported architecture: $(uname -m)" ;;
esac

case "$MIRROR" in
    ""|direct|none) MIRROR="" ;;
    */) ;;
    *) MIRROR="$MIRROR/" ;;
esac

if command -v mktemp >/dev/null 2>&1; then
    TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/nexpanel-install.XXXXXX")
else
    TMPDIR="${TMPDIR:-/tmp}/nexpanel-install.$$"
    mkdir -p "$TMPDIR"
fi
cleanup() {
    rm -rf "$TMPDIR"
}
trap cleanup EXIT INT TERM

fetch() {
    url=$1
    out=$2
    if [ -n "$MIRROR" ]; then
        if curl -fsSL --retry 2 --connect-timeout 15 --max-time 300 -o "$out" "${MIRROR}${url}" 2>/dev/null; then
            return 0
        fi
        echo "mirror failed, trying direct GitHub URL..." >&2
    fi
    curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "$out" "$url"
}

BASE_URL="https://github.com/$REPO/releases/download/v$VERSION"
ASSET="paneld-linux-$ARCH"
echo "Downloading NexPanel $VERSION ($ASSET)..."
fetch "$BASE_URL/$ASSET" "$TMPDIR/$ASSET"
fetch "$BASE_URL/SHA256SUMS" "$TMPDIR/SHA256SUMS"

want=$(awk -v f="$ASSET" '$2 == f {print $1; exit}' "$TMPDIR/SHA256SUMS")
[ -n "$want" ] || fail "SHA256SUMS does not list $ASSET"
if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$TMPDIR/$ASSET" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
    got=$(shasum -a 256 "$TMPDIR/$ASSET" | awk '{print $1}')
elif command -v openssl >/dev/null 2>&1; then
    got=$(openssl dgst -sha256 "$TMPDIR/$ASSET" | awk '{print $NF}')
else
    fail "no sha256 tool found (need sha256sum, shasum or openssl)"
fi
[ "$got" = "$want" ] || fail "checksum mismatch: got $got, want $want"
chmod 755 "$TMPDIR/$ASSET"

echo "Running local doctor check..."
if ! "$TMPDIR/$ASSET" --doctor > "$TMPDIR/doctor.json" 2> "$TMPDIR/doctor.err"; then
    cat "$TMPDIR/doctor.err" >&2
    cat "$TMPDIR/doctor.json" >&2
    fail "binary doctor check failed"
fi

HAS_SYSTEMD=0
HAS_OPENRC=0
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    HAS_SYSTEMD=1
elif command -v rc-service >/dev/null 2>&1 && command -v rc-update >/dev/null 2>&1; then
    HAS_OPENRC=1
fi
if [ "$HAS_SYSTEMD" = 1 ]; then
    systemctl stop nexpanel >/dev/null 2>&1 || true
elif [ "$HAS_OPENRC" = 1 ]; then
    rc-service nexpanel stop >/dev/null 2>&1 || true
fi

mkdir -p /usr/local/bin /etc/nexpanel "$DATA_DIR" "$LOG_DIR"
chmod 700 /etc/nexpanel "$DATA_DIR" "$LOG_DIR"

if [ ! -f "$CONFIG" ]; then
    cat > "$CONFIG" <<'EOF'
{
  "listen": "127.0.0.1:7800",
  "data_dir": "/var/lib/nexpanel",
  "log_dir": "/var/log/nexpanel"
}
EOF
    chmod 600 "$CONFIG"
fi

cp "$TMPDIR/$ASSET" "$BINARY.new"
chmod 0755 "$BINARY.new"
mv "$BINARY.new" "$BINARY"

ADMIN_CREATED=0
if [ ! -f "$DATA_DIR/state.wal" ]; then
    if command -v openssl >/dev/null 2>&1; then
        ADMIN_PASSWORD=$(openssl rand -hex 16)
    else
        ADMIN_PASSWORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
    fi
    [ "${#ADMIN_PASSWORD}" -ge 24 ] || fail "could not generate an initial admin password"
    printf '%s\n' "$ADMIN_PASSWORD" > "$TMPDIR/pw"
    chmod 600 "$TMPDIR/pw"
    if ! "$BINARY" --config "$CONFIG" --create-user admin --password-file "$TMPDIR/pw" > "$TMPDIR/create.log" 2>&1; then
        cat "$TMPDIR/create.log" >&2
        fail "could not create the initial admin account"
    fi
    umask 077
    cat > /root/nexpanel-initial-admin.txt <<EOF
username: admin
password: $ADMIN_PASSWORD
EOF
    chmod 600 /root/nexpanel-initial-admin.txt
    ADMIN_CREATED=1
fi

if [ "$HAS_SYSTEMD" = 1 ]; then
    if [ ! -f /etc/systemd/system/nexpanel.service ]; then
        cat > /etc/systemd/system/nexpanel.service <<'EOF'
[Unit]
Description=NexPanel management core
Documentation=https://github.com/zhangsen0/nexpanel
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/paneld --config /etc/nexpanel/paneld.json
Restart=on-failure
RestartSec=3
TimeoutStopSec=20
KillSignal=SIGTERM
LimitNOFILE=8192
User=root
Group=root
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF
    fi
    systemctl daemon-reload
    if ! systemctl enable nexpanel >/dev/null 2>&1; then
        echo "warning: systemctl enable nexpanel failed; check the unit and enable it manually" >&2
    fi
    if ! systemctl restart nexpanel; then
        systemctl status nexpanel --no-pager >&2 || true
        fail "NexPanel service failed to start"
    fi
elif [ "$HAS_OPENRC" = 1 ]; then
    if [ ! -f /etc/init.d/nexpanel ]; then
        cat > /etc/init.d/nexpanel <<'EOF'
#!/sbin/openrc-run

name="NexPanel"
description="NexPanel management core"
command="/usr/local/bin/paneld"
command_args="--config /etc/nexpanel/paneld.json"
command_background="yes"
pidfile="/run/nexpanel.pid"

depend() {
    need net
    after firewall
}
EOF
        chmod 755 /etc/init.d/nexpanel
    fi
    if ! rc-update add nexpanel default >/dev/null 2>&1; then
        echo "warning: rc-update add nexpanel default failed; enable it manually" >&2
    fi
    if ! rc-service nexpanel restart; then
        rc-service nexpanel status >&2 || true
        fail "NexPanel OpenRC service failed to start"
    fi
fi

echo
echo "NexPanel $VERSION installed at $BINARY"
echo "Data: $DATA_DIR"
echo "Logs: $LOG_DIR"
echo "Config: $CONFIG"
if [ "$HAS_SYSTEMD" = 1 ]; then
    echo "Service: systemctl status nexpanel"
elif [ "$HAS_OPENRC" = 1 ]; then
    echo "Service: rc-service nexpanel status (enabled at boot in the default runlevel)"
else
    echo "No systemd detected; start it in the foreground with:"
    echo "  $BINARY --config $CONFIG"
    echo "Automatic boot start needs systemd or OpenRC; install/enable one before relying on reboot persistence."
fi
if [ "$ADMIN_CREATED" = 1 ]; then
    echo
    echo "Initial Owner created:"
    echo "  username: admin"
    echo "  password: $ADMIN_PASSWORD"
    echo "  saved to: /root/nexpanel-initial-admin.txt (mode 0600)"
    echo "Change this password after the first login."
else
    echo "Existing data directory detected; no new admin account was created."
fi
echo
echo "The default listener is loopback-only: http://127.0.0.1:7800"
echo "For remote access use an SSH tunnel:"
echo "  ssh -L 7800:127.0.0.1:7800 root@<server>"
echo "or configure a non-loopback listener together with valid TLS cert/key."

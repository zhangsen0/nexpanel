#!/bin/sh
# NexPanel one-command installer for Linux.
#
# Usage (default GitHub mirror prefix):
#   curl -fsSL https://v4.gh-proxy.org/https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo sh
#
# Environment overrides:
#   NEXPANEL_VERSION=0.1.17
#   NEXPANEL_MIRROR=https://v4.gh-proxy.org/${url}   (or "direct" / empty for no prefix)
#   NEXPANEL_LOOPBACK_ONLY=1                 (disable the new external HTTPS default)
#   NEXPANEL_PUBLIC_IP=203.0.113.10          (add the public IP to the TLS SAN)
#   NEXPANEL_SAN=panel.example.com,203.0.113.10
#   NEXPANEL_TLS_CERT=/path/cert.pem NEXPANEL_TLS_KEY=/path/key.pem
#   NEXPANEL_PREINSTALL=0                    (skip automatic latest core-plugin preinstall)
#
# This script installs the single binary to /usr/local/bin/paneld, creates the
# private config/data/log directories, verifies SHA-256 + --doctor, creates a
# random initial Owner when the data store is new, and enables the systemd unit
# when systemd is available. By default it exposes HTTPS on 0.0.0.0:7800 with
# a per-install self-signed certificate; replace with a trusted certificate for
# production. It never exposes a remote plaintext listener.
set -eu

VERSION="${NEXPANEL_VERSION:-0.1.21}"
REPO="zhangsen0/nexpanel"
MIRROR="${NEXPANEL_MIRROR:-https://v4.gh-proxy.org/\${url}}"
CONFIG="/etc/nexpanel/paneld.json"
BINARY="/usr/local/bin/paneld"
DATA_DIR="/var/lib/nexpanel"
LOG_DIR="/var/log/nexpanel"
LOOPBACK_ONLY="${NEXPANEL_LOOPBACK_ONLY:-0}"
PUBLIC_IP="${NEXPANEL_PUBLIC_IP:-}"
TLS_CERT="${NEXPANEL_TLS_CERT:-/etc/nexpanel/tls.crt}"
TLS_KEY="${NEXPANEL_TLS_KEY:-/etc/nexpanel/tls.key}"
EXTERNAL=1
if [ "$LOOPBACK_ONLY" = "1" ]; then
    EXTERNAL=0
fi

fail() {
    echo "NexPanel installer: $*" >&2
    exit 1
}

CUSTOM_TLS=0
if [ -n "${NEXPANEL_TLS_CERT:-}" ] || [ -n "${NEXPANEL_TLS_KEY:-}" ]; then
    if [ -z "${NEXPANEL_TLS_CERT:-}" ] || [ -z "${NEXPANEL_TLS_KEY:-}" ]; then
        fail "set both NEXPANEL_TLS_CERT and NEXPANEL_TLS_KEY, or neither"
    fi
    TLS_CERT="$NEXPANEL_TLS_CERT"
    TLS_KEY="$NEXPANEL_TLS_KEY"
    CUSTOM_TLS=1
fi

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
    *'${url}'*) ;;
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
        case "$MIRROR" in
            *'${url}'*) proxied=$(printf '%s' "$MIRROR" | sed "s|\${url}|$url|g") ;;
            *) proxied="${MIRROR}${url}" ;;
        esac
        if curl -fsSL --retry 2 --connect-timeout 15 --max-time 300 -o "$out" "$proxied" 2>/dev/null; then
            return 0
        fi
        echo "mirror failed, trying direct GitHub URL..." >&2
    fi
    curl -fsSL --retry 3 --connect-timeout 15 --max-time 300 -o "$out" "$url"
}

detect_public_ip() {
    for url in https://api.ipify.org https://ifconfig.me/ip https://ipinfo.io/ip; do
        ip=$(curl -fsSL --max-time 4 "$url" 2>/dev/null | tr -d ' \r\n' || true)
        case "$ip" in
            ""|*[!0-9a-fA-F:.]*) continue ;;
        esac
        printf '%s\n' "$ip"
        return 0
    done
    return 0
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

cp "$TMPDIR/$ASSET" "$BINARY.new"
chmod 0755 "$BINARY.new"
mv "$BINARY.new" "$BINARY"

write_external_config() {
    if [ -n "$MIRROR" ]; then
        cat > "$CONFIG" <<EOF
{
  "listen": "0.0.0.0:7800",
  "data_dir": "/var/lib/nexpanel",
  "log_dir": "/var/log/nexpanel",
  "tls_cert": "$TLS_CERT",
  "tls_key": "$TLS_KEY",
  "download": {
    "proxies": [
      {
        "id": "install-mirror",
        "prefix": "$MIRROR",
        "enabled": true,
        "priority": 100
      }
    ],
    "allow_direct_fallback": true
  }
}
EOF
    else
        cat > "$CONFIG" <<EOF
{
  "listen": "0.0.0.0:7800",
  "data_dir": "/var/lib/nexpanel",
  "log_dir": "/var/log/nexpanel",
  "tls_cert": "$TLS_CERT",
  "tls_key": "$TLS_KEY"
}
EOF
    fi
    chmod 600 "$CONFIG"
}

write_loopback_config() {
    if [ -n "$MIRROR" ]; then
        cat > "$CONFIG" <<EOF
{
  "listen": "127.0.0.1:7800",
  "data_dir": "/var/lib/nexpanel",
  "log_dir": "/var/log/nexpanel",
  "download": {
    "proxies": [
      {
        "id": "install-mirror",
        "prefix": "$MIRROR",
        "enabled": true,
        "priority": 100
      }
    ],
    "allow_direct_fallback": true
  }
}
EOF
    else
        cat > "$CONFIG" <<'EOF'
{
  "listen": "127.0.0.1:7800",
  "data_dir": "/var/lib/nexpanel",
  "log_dir": "/var/log/nexpanel"
}
EOF
    fi
    chmod 600 "$CONFIG"
}

if [ "$EXTERNAL" = 1 ]; then
    if [ -z "$PUBLIC_IP" ]; then
        PUBLIC_IP=$(detect_public_ip)
    fi
    if [ "$CUSTOM_TLS" = 1 ]; then
        [ -f "$TLS_CERT" ] || fail "TLS certificate not found: $TLS_CERT"
        [ -f "$TLS_KEY" ] || fail "TLS private key not found: $TLS_KEY"
    else
        EXTRA_SAN="${NEXPANEL_SAN:-}"
        if [ -n "$PUBLIC_IP" ]; then
            if [ -n "$EXTRA_SAN" ]; then
                EXTRA_SAN="$EXTRA_SAN,$PUBLIC_IP"
            else
                EXTRA_SAN="$PUBLIC_IP"
            fi
        fi
        if ! "$BINARY" --init-tls-dir /etc/nexpanel --init-tls-san "$EXTRA_SAN" >/dev/null 2>&1; then
            fail "could not generate the self-signed TLS certificate"
        fi
        TLS_CERT="/etc/nexpanel/tls.crt"
        TLS_KEY="/etc/nexpanel/tls.key"
    fi
fi

if [ ! -f "$CONFIG" ]; then
    if [ "$EXTERNAL" = 1 ]; then
        write_external_config
    else
        write_loopback_config
    fi
elif [ "$EXTERNAL" = 1 ] && grep -q '"listen"[[:space:]]*:[[:space:]]*"127.0.0.1:7800"' "$CONFIG" &&
        ! grep -q '"tls_cert"' "$CONFIG"; then
    # Migrate a previous default loopback-only install to the external HTTPS
    # default. Keep a timestamped backup of the old config.
    cp "$CONFIG" "$CONFIG.bak.$(date +%s)" 2>/dev/null || true
    write_external_config
fi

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

if [ "$EXTERNAL" = 1 ]; then
    if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
        firewall-cmd --permanent --add-port=7800/tcp >/dev/null 2>&1 || true
        firewall-cmd --reload >/dev/null 2>&1 || true
    fi
    if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
        ufw allow 7800/tcp >/dev/null 2>&1 || true
    fi
fi

if [ "${NEXPANEL_PREINSTALL:-1}" != "0" ]; then
    echo "Installing latest official core plugins from the plugin market..."
    if ! "$BINARY" --config "$CONFIG" --preinstall-core-plugins > "$TMPDIR/preinstall.log" 2>&1; then
        echo "warning: automatic core-plugin preinstall did not complete; the service will retry on startup" >&2
        cat "$TMPDIR/preinstall.log" >&2 || true
    else
        cat "$TMPDIR/preinstall.log"
    fi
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
if [ "$EXTERNAL" = 1 ]; then
    echo "Web console: https://${PUBLIC_IP:-<server-ip>}:7800/"
    echo "TLS certificate: $TLS_CERT"
    if [ "$CUSTOM_TLS" = 0 ]; then
        echo "A per-install self-signed certificate is used; browsers will show a warning."
        echo "For production, replace it with a trusted certificate and restart nexpanel."
    fi
    echo "Ensure the cloud security group/firewall allows TCP 7800."
else
    echo "Loopback-only listener: http://127.0.0.1:7800"
    echo "For remote access use an SSH tunnel:"
    echo "  ssh -L 7800:127.0.0.1:7800 root@<server>"
fi

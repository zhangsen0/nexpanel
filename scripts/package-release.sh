#!/bin/sh
# Build reproducible release binaries. Run from a clean checkout.
set -eu
cd "$(dirname "$0")/.."

VERSION=${VERSION:-0.1.0}
OUT=${OUT:-dist/release/v$VERSION}
mkdir -p "$OUT"

LDFLAGS="-s -w -buildid= -X github.com/zhangsen0/nexpanel/internal/config.Version=$VERSION"

build() {
    os=$1
    arch=$2
    ext=""
    if [ "$os" = "windows" ]; then ext=".exe"; fi
    name="paneld-${os}-${arch}${ext}"
    echo "building $name"
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -buildvcs=false -trimpath -ldflags "$LDFLAGS" \
        -o "$OUT/$name" ./cmd/paneld
}

build linux amd64
build linux arm64
build windows amd64

# The developer CLI is a build-time tool, not part of the VPS runtime.
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "$LDFLAGS" \
    -o "$OUT/nexpanel-linux-amd64" ./cmd/nexpanel

(cd "$OUT" && sha256sum paneld-* nexpanel-* > SHA256SUMS)
echo "release artifacts in $OUT"
cat "$OUT/SHA256SUMS"

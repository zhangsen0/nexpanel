#!/bin/sh
# Fail if the module acquired a third-party Go dependency or CGO requirement.
set -eu
cd "$(dirname "$0")/.."

if grep -Eq '^[[:space:]]*require([[:space:]]|\()' go.mod; then
    echo "ERROR: go.mod contains a require directive" >&2
    exit 1
fi
if [ -s go.sum ]; then
    echo "ERROR: go.sum is non-empty (third-party module dependency)" >&2
    exit 1
fi

deps=$(go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... \
    | grep -v '^$' \
    | grep -v '^github.com/zhangsen0/nexpanel' || true)
if [ -n "$deps" ]; then
    echo "ERROR: non-standard-library packages found:" >&2
    echo "$deps" >&2
    exit 1
fi
if [ "${CGO_ENABLED:-0}" != "0" ]; then
    echo "ERROR: check with CGO_ENABLED=0" >&2
    exit 1
fi
echo "ok: standard library only, no third-party Go modules"

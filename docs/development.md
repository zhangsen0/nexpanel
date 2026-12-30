# Development

Requirements: Go 1.24+, optionally Node.js for JavaScript syntax checks, and
OpenSSL 3 for signing release metadata/market files. Target hosts need neither.

## Build and run

```bash
export PATH=$HOME/go/bin:$PATH
CGO_ENABLED=0 go build -o bin/paneld ./cmd/paneld
CGO_ENABLED=0 go build -o bin/nexpanel ./cmd/nexpanel
./bin/paneld --self-test
./bin/paneld --doctor
```

`paneld --doctor` performs local, no-network diagnostics for startup readiness:
storage, NVM, embedded-plugin independence (production starts without bundled plugins), OS identity/capability detection and loopback
listening. It is used by the distribution compatibility checks.

`paneld` never reads environment proxy variables. Configure proxies explicitly
under `download.proxies` (prefix chain) or `download.http_proxy` (standard
HTTP CONNECT proxy) if the host needs one.

Plugin sources live in the separate
[`nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins) monorepo.
The production `paneld` binary embeds and loads no plugin implementation. On
installation and first startup it automatically installs missing official
`core.*` plugins at their latest stable version from the trusted official
market; each plugin is auto-preinstalled at most once. Installed versions are
never replaced by a core update and are updated independently from the market.
The core `builtin-plugins/` directory is only a test fixture snapshot and is
not linked into production; do not use it as the plugin source of truth.

## Tests

```bash
go test ./...
go vet ./...
./scripts/check-stdlib-only.sh
GOOS=linux GOARCH=amd64 go build ./cmd/paneld
GOOS=linux GOARCH=arm64 go build ./cmd/paneld
GOOS=windows GOARCH=amd64 go build ./cmd/paneld
```

The test environment in this delivery has no C compiler, so `-race` could not
be executed locally. CI includes a race job on a toolchain with gcc.

## Market signing

```bash
go run ./tools/marketsign sign-doc --key /secure/release-key.pem \
  --out signatures/index.json.sig index.json
go run ./tools/marketsign sign-package --id example.hello --version 1.0.0 \
  --key /secure/release-key.pem --out artifacts/example.hello-1.0.0.sig \
  artifacts/example.hello-1.0.0.nxp
```

Private keys must never be committed. `sdk/cli` (`nexpanel market
prepare-publish --key-file`) can also sign package descriptors offline.

## Static market validation

```bash
cd ../nexpanel-plugins
python3 scripts/validate_market.py
```

The validator checks index/record schemas, Ed25519 signatures, package
hashes/signatures, HTTPS URLs and zip path safety.

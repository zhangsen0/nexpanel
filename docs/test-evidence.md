# Test Evidence

This file records the verification performed for the 0.1.0 delivery. It is not
a substitute for running the suites on your own CI and target VMs.

## Automated

```text
CGO_ENABLED=0 ./scripts/check-stdlib-only.sh
ok: standard library only, no third-party Go modules

go test ./...
all packages pass (storage, auth, rbac, manifest, nvm, os adapters, market,
archive, proxy, signature, verifier, updater, jobs, events, audit, logging,
httpserver integration, SDK/compiler/CLI/devhost)

go vet ./...
clean

CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build ./cmd/paneld   # ok
CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build ./cmd/paneld   # ok
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/paneld  # ok

./bin/paneld --self-test
{"builtin_plugins":5,"nvm":true,"ok":true,"storage":true,"version":"0.1.0"}
```

The NVM suite covers verifier/bounds, fuel, stack/call depth, timeout,
memory/output limits, host errors, panic isolation and forbidden imports.
Storage tests cover WAL replay, truncated tail recovery, checksum corruption,
snapshot/compaction and concurrency. Market tests cover path traversal,
decompression limits, signatures, SSRF/redirect policy, proxy candidates and
version selection. Updater tests cover signature verification, self-test,
atomic replacement, state-save failure recovery, rollback and concurrent apply
conflicts.

`go test -race` was not run in this environment because no C compiler
(`gcc`/`clang`) is installed. CI includes a race job.

## Linux integration on a real server

Target: a user-provided test VM, CentOS Stream 9, Linux 5.14 x86_64,
systemd 249. Core ran as root with a temporary data directory and
loopback-only listener.

The scripted integration run passed 43 checks:

* login, session, CSRF rejection, audit listing;
* dynamic navigation and builtin plugin manifest/NVM execution;
* Linux identity and capability detection (systemd, dnf, network.apply
  correctly reported unsupported);
* metrics, process list, process TERM signal on a disposable child;
* real systemd service list/start/stop via a temporary `np-test.service`;
* file manager list/read/write/mkdir/rename/delete, recursive delete with
  confirmation, and file content round trips;
* path confinement (reads of `/etc/passwd` and a symlink pointing there were
  denied as `CAPABILITY_DENIED`);
* builtin plugin disable/enable and uninstall protection;
* read-only role restrictions (write denied, write-requiring menus hidden);
* sandboxed plugin UI response with `sandbox allow-scripts` CSP and the Shell
  bridge asset.

The temporary service, test files, test user and test scripts were removed.

## Market

Static official market (`zhangsen0/nexpanel-market`) validation:

```text
python3 scripts/validate_market.py
ok example.hello: 1 version(s)
ok market index: 1 plugin(s)
```

End-to-end install against the live GitHub market repository:

```text
POST /api/v1/market/refresh
 -> {"sources":[{"id":"official","ok":true,"plugins":1}]}

POST /api/v1/market/plugins/example.hello/install
 {"version":"1.0.0","approve_capabilities":true}
 -> {"ok":true,"data":{"id":"example.hello","state":"ACTIVE",
      "version":"1.0.0","signature_key_id":"nexpanel-2026"}}

POST /api/v1/plugins/example.hello/invoke/hello
 -> {"ok":true,"data":{"message":"Hello from Hello", ...}}
```

The index, record and package signatures were verified; a stale CDN copy
caused a signature mismatch and was correctly rejected until the pinned commit
was used. This confirms that a mismatched record/signature pair is not
accepted.

## Memory

Build: Linux arm64, `CGO_ENABLED=0`, default `GOMAXPROCS=1`,
`SetGCPercent(50)`, 64 MiB soft memory limit.

* idle after start: **8.5 MiB RSS**
* after 20 rounds of login/navigation/dashboard/process/file API calls:
  **11.9 MiB RSS**, 11.9 MiB VmHWM

Remote x86_64 instance after the full integration run (build before the
default `GOMAXPROCS=1` change) reported **15.7 MiB RSS**. Both are within the
architecture's 32/64 MiB initial targets. A 1 GiB download/decompression
benchmark and 72-hour soak were not run in this delivery.

## UI

All shell and plugin JavaScript passes `node --check`. A headless Chromium
image was present, but the environment lacks required shared libraries
(`libglib-2.0`, `libnss3`, X11 libraries), so rendered browser interaction
could not be automated. The shell was exercised through its live HTTP API and
static/iframe endpoints; manual browser verification remains a follow-up.

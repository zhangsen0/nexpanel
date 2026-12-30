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
{"embedded_plugins":0,"nvm":true,"ok":true,"storage":true,"version":"0.1.0"}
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

The scripted integration run on the provider-release build (before the final
market-only decoupling) passed 52 checks:

* login, session, CSRF rejection, audit listing;
* dynamic navigation and test-fixture plugin manifest/NVM execution;
* Linux identity and capability detection (systemd, dnf, network.apply
  correctly reported unsupported);
* metrics, process list, process TERM signal on a disposable child;
* real systemd service list/start/stop via a temporary `np-test.service`;
* file manager list/read/write/mkdir/rename/delete, recursive delete with
  confirmation, and file content round trips;
* path confinement (reads of `/etc/passwd` and a symlink pointing there were
  denied as `CAPABILITY_DENIED`);
* test-fixture plugin disable/enable and uninstall protection;
* read-only role restrictions (write denied, write-requiring menus hidden);
* sandboxed plugin UI response with `sandbox allow-scripts` CSP and the Shell
  bridge asset.
* market refresh, catalog listing, package download/signature verification,
  install, invocation and uninstall from the live static market;
* update metadata signature verification (no update available for 0.1.0).

The same run after replacing the binary also confirmed that the Owner account,
audit history and configuration persisted across a restart. The final
market-only build and live official-plugin installation are recorded below.

The temporary service, test files, test user and test scripts were removed.

## Market

Static official market (`zhangsen0/nexpanel-plugins` root) validation:

```text
python3 scripts/validate_market.py
... (all 12 plugin records validated by downloading and verifying the signed packages)
ok market index: 12 plugin(s)
```

End-to-end install against the live GitHub market repository:

```text
POST /api/v1/market/refresh
 -> {"sources":[{"id":"official","ok":true,"plugins":12}]}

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

## Plugin monorepo migration

All plugin sources now live in
[`zhangsen0/nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins):

- 12 plugins (9 `core.*`, 3 `example.*`) compiled, validated and tested by the
  plugin repository CI using the pinned 0.1.0 CLI;
- all 12 plugins (9 `core.*` official, 3 `example.*`) were released through
  `nexpanel-plugins` tags; each tag-triggered release workflow built, signed and
  uploaded `.nxp`, `.sig` and a market-record draft;
- the official market now contains signed records and package signatures for
  all 12 plugins (`index.json` lists 12); the market validator downloaded every
  package, verified its hash/signature and extracted its manifest;
- the four official service-provider plugins were republished with `Official`
  descriptions (not "Built-in") and their records reflect the same signed
  packages;
- `scripts/sync-builtins.sh` is now test-fixture-only; production `paneld` does
  not embed the core `builtin-plugins/` directory.

## Market-only plugin deployment milestone (62 VM)

This milestone established that every plugin is a market package with no
embedded plugin implementation. The production binary was verified to have no
embedded-plugin dependency with `go list -deps ./cmd/paneld`; the installed
`--self-test`/`--doctor` reported no embedded plugins. At that milestone the
panel started from zero installed plugins and used the built-in market shell
page to install from the official market manually:

* `POST /api/v1/market/refresh` listed 12 official-market plugins;
* the nine official plugins (`core.dashboard`, `core.file-manager`,
  `core.process-manager`, `core.task-center`, `core.plugin-center`,
  `core.container-service`, `core.database-service`, `core.user-service`,
  `core.backup-service`) were installed with `approve_all` and all became
  `ACTIVE` with `builtin:false`, `source_id:official` and
  `signature_key_id:nexpanel-2026`;
* dashboard, file-manager, container status/list, database engine detection
  and local user listing were invoked through the installed official plugins;
* the scoped file-root policy was demonstrated: `core.backup-service` transfer
  worked only after a temporary `plugin_file_roots` grant for that plugin
  (streamed `/etc/hostname` through the signed unauthenticated HTTPS URL), and
  with the grant restored the same provider's hash call was rejected with
  `CAPABILITY_DENIED`;
* all nine market-installed plugins and their state persisted across a service
  restart; no plugin was installed automatically with the core binary;
* the runtime download mirror (`download.proxies` → `https://gh-proxy.org/`)
  was used for market/package downloads;
* CentOS doctor: 39 supported / 9 unsupported capabilities, `embedded_plugins`
  count 0.

The previous provider-milestone live checks (podman 5.8.5, mariadb 10.5.29,
psql 13.23, real `/etc/passwd`/`/etc/group` reads and the signed transfer
download) remain in the record; the market-installed providers are the same
code published as official packages, decoupled from the core binary.

## Automatic latest core-plugin preinstall (final)

Automatic preinstall was added after the market-only milestone. The core still
embeds no plugin implementation; it auto-installs missing official core plugins
from the trusted official market at the latest stable version during installer
setup and first service start.

* The 62 installer upgrade ran the new preinstall step and printed
  `official core plugins are installed`; the nine already-installed market
  versions were preserved unchanged.
* A fresh temporary data directory on 62 was initialized with a new temporary
  config and owner, then `paneld --preinstall-core-plugins` ran without any
  manual plugin API calls. It reported success and materialized all nine
  `core.*` plugin directories at version `1.0.0`, which is the current latest
  stable version in the market.
* A temporary paneld server on that fresh data directory returned all nine
  plugins as `ACTIVE`, version `1.0.0`, `builtin:false` through
  `/api/v1/plugins`.
* The temporary data/server were removed after the test; the production 62
  panel remained active with its nine market-installed plugins.
* Preinstall markers are written per plugin ID after success. Existing
  installed plugins, including market-updated versions, are skipped; a core
  update therefore does not replace installed plugin versions. A plugin an
  administrator removes later is not silently reinstalled on subsequent starts.
* The installer now writes its runtime download mirror into a fresh
  config (`download.proxies`) and supports `NEXPANEL_PREINSTALL=0` to skip the
  automatic preinstall step. The preinstall path was also covered by a unit
  test for completed per-ID markers.


### Merged official market repository

The former standalone `zhangsen0/nexpanel-market` repository was merged into the
plugin monorepo:

* `index.json`, `categories.json`, `plugins/*.json` market records,
  `signatures/`, `schemas/`, `scripts/validate_market.py` and the
  `validate-market` workflow now live at the root of
  `zhangsen0/nexpanel-plugins`;
* the merged market validator downloaded and verified all 12 signed packages;
  plugin CI and the merged `Validate market` workflow both passed;
* the core default official source now points at
  `https://github.com/zhangsen0/nexpanel-plugins` (root `index.json`), and
  existing installations migrate the persisted official source URL on startup;
* the 62 panel's `/api/v1/market/sources` reported the merged repository URL
  after upgrade, a refresh returned all 12 market plugins, and its nine
  installed plugins remained active;
* after verification, the old `zhangsen0/nexpanel-market` repository was
  deleted (GitHub API returned 404); a local git history bundle was retained
  outside the repositories at `/home/agent/nexpanel-market-history.bundle`.

## Memory

Build: Linux arm64, `CGO_ENABLED=0`, default `GOMAXPROCS=1`,
`SetGCPercent(50)`, 64 MiB soft memory limit.

* idle after start: **8.5 MiB RSS**
* after 20 rounds of login/navigation/dashboard/process/file API calls:
  **11.9 MiB RSS**, 11.9 MiB VmHWM

Remote x86_64 instance after the full integration run reported **14.8 MiB
RSS**, 7 OS threads. Both are within the
architecture's 32/64 MiB initial targets. A 1 GiB download/decompression
benchmark and 72-hour soak were not run in this delivery.

## UI

All shell and plugin JavaScript passes `node --check`.

Chromium headless was run with a locally extracted library/font set (not
shipped with NexPanel). The browser smoke test exercised the real UI:

1. login via the login form;
2. dashboard iframe handshake, bridge invocation and metric rendering;
3. file-manager iframe and directory listing;
4. process-manager iframe and process table;
5. task-center and plugin-center iframes;
6. fixed plugin market shell page and settings/capability page;
7. mobile 390px drawer navigation;
8. logout returning to the login screen.

The run produced no console errors, no failed requests and no CSP violations
(the only observed error in an intermediate run was an expected HTTP 501 from
the intentionally disabled update source in that test configuration).
Screenshots are under `docs/screenshots/`. This browser smoke test was run at
the provider milestone. The final market-only build changed plugin
provisioning and the fallback home route; it was verified through live HTTP/API
checks and a service-restart persistence check, but the Chromium UI smoke was
not repeated for that build.

## Multi-distribution compatibility (62 test VM)

The `paneld --doctor` diagnostic is used for repeatable target checks. It
validates temporary WAL storage, NVM, that production has no embedded plugins,
OS identity/capability detection and a loopback listener without touching
production data.

Target VM: x86_64, CentOS Stream 9 host, no KVM exposed. Raw doctor/API results
are committed under
[`tests/compatibility/results/`](../tests/compatibility/results).

| Distribution / build | Doctor | Capabilities (supported / unsupported) | Live HTTP/plugin checks |
|---|---|---:|---|
| CentOS Stream 9 host | pass | 39 / 9 | final market-only build + full API suite |
| Ubuntu 24.04 base chroot | pass | 25 / 19 | pass |
| Alpine 3.25.1 minirootfs (musl/BusyBox, no systemd) | pass | 21 / 23 | pass |
| Windows amd64 PE32+ under Wine 9.0 | pass | 31 / 17 | pass (live API + Win32 probe) |

The Ubuntu/Alpine rows were measured at the ACL milestone; the final
market-only release was measured on the CentOS host (39/9, `embedded_plugins:0`)
and exercised with the nine official market plugins installed. The
stream/container/database primitives were exercised by unit tests and
dependency injection rather than by re-running the minimal rootfs matrix.

Alpine (the minimal Linux target) successfully started storage, NVM, its
test-fixture plugins, HTTP auth and file/metrics APIs without glibc or systemd.
Ubuntu 24.04 detected apt/SysV-style services; CentOS detected dnf/systemd.
Capabilities requiring unavailable tools or approved optional gates were
reported as `UNSUPPORTED` with reasons rather than faked.

Windows compatibility was runtime-verified under Wine 9.0 at the provider
milestone (the Windows build at that time embedded fixture plugins): doctor
reported 31 supported capabilities and 17 unsupported (the unsupported
package-mutation entries have no winget/choco under Wine); the live HTTP checks
covered bootstrap, login, session, identity, capabilities, metrics, dashboard,
process list, file list/write/read/delete, all four service providers active,
navigation and tasks. A Win32 probe from the ACL milestone
verified identity, metrics, disks, process listing, service enumeration, file
mode projection, ACL read and ACL write (`results/windows-amd64-wine-probe.log`).
The new Windows account primitive is cross-compiled and parser-tested; under
Wine, `NetUserEnum` failed (`OS_OPERATION_FAILED`, native code 124) and account
listing must be verified on a real Windows Server (see
`results/windows-amd64-wine-accounts.log`). The final no-embedded-plugin Windows
PE binary was cross-compiled and self-test/doctor-compatible in the build, but
its Wine/API matrix was not re-run after the market-only decoupling; a real
Windows Server remains required for final integration. The Windows PE binary is
`PE32+ x86-64` and cross-builds from the same standard-library source.
`netsh`/`schtasks`/package-manager mutation paths still require a real Windows
Server host; the test VM has no KVM, and Windows Service installation and
Windows core self-update remain future work.

## One-line installer and autostart

The Linux installer was exercised on the same test VM using the default
mirror proxy:

```bash
curl -fsSL https://gh-proxy.org/https://raw.githubusercontent.com/zhangsen0/nexpanel/main/install.sh | sudo sh
```

The run downloaded and SHA-256 verified the release binary, passed
`paneld --doctor`, installed `/usr/local/bin/paneld` and private directories,
generated a random initial Owner password (mode 0600 credential file), installed
the systemd unit, and finished with:

```text
systemctl is-active nexpanel  -> active
systemctl is-enabled nexpanel -> enabled
```

After `systemctl restart nexpanel`, login, session, navigation, dashboard and
process-list APIs were verified again. The installer also contains an OpenRC
path for Alpine-style systems; no systemd/OpenRC system falls back to a
foreground-run instruction instead of pretending boot integration exists.

The same installer was re-run to verify the default external HTTPS mode:

* it generated `/etc/nexpanel/tls.crt` and `tls.key` (key mode 0600), migrated
  the loopback-only config to `0.0.0.0:7800` with `tls_cert`/`tls_key`, and
  restarted the enabled systemd service;
* `https://62.234.222.223:7800/api/v1/bootstrap` returned HTTP 200 with
  `secure:true` over the public address; login, session, navigation, identity
  and dashboard succeeded over TLS;
* the certificate SAN includes the public address after detecting it through a
  fallback public-IP lookup; browsers still show a warning because the
  installer default is a self-signed certificate.

## OS interaction interface completion

The OSAdapter surface and Host API were extended so common system-management
plugins only need plugin code and capability declarations:

- Linux `NetworkApply` and `FirewallApply` now snapshot the prior state, return
  an operation id, auto-rollback when unconfirmed, and expose
  `NetworkConfirm/NetworkRollback` and `FirewallConfirm/FirewallRollback`.
  `SchedulerApply` manages `/etc/cron.d/nexpanel-<id>`; `PackageInstall` covers
  apt/dnf/yum/apk/pacman. Unit tests use fake tools and temporary roots and do
  not mutate the host network, firewall or cron.
- Windows implements the full Adapter interface with Win32 APIs and fixed-argv
  built-in tools (`netsh`, `schtasks`, `winget`/`choco`), including network and
  firewall transactions and scheduled tasks. `GOOS=windows GOARCH=amd64`
  builds, Windows test binaries compile, and pure parser/validation tests run
  on the Linux host. No real Windows Server host was available for the final
  integration run.
- Host API adds `system.disk.read`, `system.scheduler.read`,
  `system.scheduler.apply`, and `confirm`/`rollback` operations under
  `system.network.apply` and `system.firewall.apply`. RBAC and
  `sdk/host-api.schema.json` / `sdk/host_api.md` were updated and tested.
  The final exposure pass also added `system.capabilities.read`,
  `filesystem.stat`, and `package.query` operation `managers` (with `query`
  kept as the default), so every OSAdapter method is reachable by plugins.
- `panel.jobs.enqueue` now supports recurring plugin jobs: 5-field cron, common
  `@hourly/@daily/@weekly/@monthly/@yearly` macros and `@every <duration>`,
  persisted across restart and cancellable like normal jobs. The
  `scheduled-job` template now exports the scheduled handler.
- Filesystem permissions and ACL interfaces were added:
  `filesystem.permissions.read/write` and `filesystem.acl.read/write`.
  Linux uses POSIX mode/owner/group plus `getfacl`/`setfacl` when installed;
  Windows uses Win32 security APIs with allow/deny/inherited ACEs. Permission
  and ACL writes are high-risk capabilities requiring confirmation.

On the 62 test VM the final Linux adapter test binary passed, and a temporary
file probe changed mode 0600 -> 0640, added a named `u:root` ACL entry, read
it back, and cleared it successfully. The deployed service reports 35 supported
capabilities (including `network.apply`, `firewall.apply`, `scheduler.apply`,
and all four file permission/ACL capabilities) and 9 unsupported capabilities;
the remaining unsupported entries are expected platform/tool/optional gates
such as package installation disabled by config.

Validation on the development host: `go test ./...`, `go vet ./...`,
`scripts/check-stdlib-only.sh`, Linux arm64 cross-build and Windows amd64
cross-build all pass.

## Plugin-provided system services

The container/database/system-account/backup domains are implemented as
official service provider plugins distributed through the trusted official
market and backed by thin core primitives. They are not embedded in production:

- **provider framework**: manifest `provides`/`requires`, SemVer minimums,
  operation whitelists, provider uniqueness, consumer requirement gates,
  disable/remove dependency checks, service-authority invocation, original
  user audit identity, provider recursion depth/cycle checks, and consumer
  file-root propagation (`FileRootsPluginID`).
- **official provider plugins**: `core.container-service`,
  `core.database-service`, `core.user-service`, `core.backup-service`, built
  with the official SDK CLI and published as signed official-market packages
  with no navigation UI. They are installed/updated independently of core.
- **core primitives**: `container.runtime` (Docker/Podman structured CLI),
  `database.client` (MySQL/MariaDB/PostgreSQL CLI clients, passwords only in
  child env/stdin), `system.account.*` (Linux account files/shadow utilities;
  Windows netapi32), and `filesystem.stream/archive/copy/hash/transfer`
  (chunked >4 MiB files, tar/tar.gz/zip, HMAC-signed transfer URLs).
- **end-to-end core test**: `TestProviderServicePluginsAvailableToConsumerPlugins`
  loads a test consumer plugin that `requires` `system.user.read` and
  `backup.hash`; calls are routed through fixture-loaded official
  `core.user-service` and `core.backup-service` provider code to the mock OS
  adapter and stream service. The test verifies provider resolution, service
  authority, original-user scope, file-root propagation, and results.
- **schema/SDK**: `sdk/host-api.schema.json` now has 61 capabilities (9 core
  primitives + 14 provider-marked capabilities plus the previous surface);
  provider build validation permits dynamic operations only for manifests with
  `provides`. `sdk/host_api.md` was regenerated.

Unit tests cover fake Docker/Podman and MySQL/PostgreSQL CLI scripts (no real
daemon/database), stream round trips larger than the adapter's 4 MiB read cap,
archive traversal/symlink rejection, transfer token tamper/expiry/one-time
upload, CORS/preflight, provider/consumer lifecycle and permission denial.

Live target checks on the 62 VM after installing `podman`, `mariadb` and
`postgresql` clients:

* at the provider milestone, all four service providers were `ACTIVE` and
  `paneld --doctor` reported 39 supported / 9 unsupported capabilities
  (including the four `user.*`/`group.*` keys);
* invoking provider entrypoints returned `container.runtime` status
  `podman 5.8.5` and an empty container list, and `database.client` detected
  `mariadb 10.5.29` and `psql (PostgreSQL) 13.23`;
* `core.user-service` read real local accounts from `/etc/passwd`/`/etc/group`;
* with a temporary `plugin_file_roots` grant, a `core.backup-service` provider
  call created a signed download URL and an unauthenticated HTTPS GET streamed
  `/etc/hostname` (the temporary config grant was restored immediately after
  the test);
* after the final market-only deployment, the nine official plugins were
  installed from the official market (all `ACTIVE`, `builtin:false`), and the
  same container/database/user checks passed; the backup provider was again
  granted a temporary root for one signed transfer test and restored
  immediately. All nine installed plugins and their active state survived a
  service restart.

Container/DB provider routing through the normal core broker is covered by the
`internal/core` integration test with a test consumer plugin; the live
provider entrypoint checks above exercise the official NVM plugins and real
host CLIs/account files, now installed independently from the market.

Windows Wine/API evidence from earlier milestones remains recorded above; the
current Windows local-account primitives are cross-compiled and covered by
parser/validation tests, and still need a real Windows Server integration run. netsh/schtasks/package-manager mutations also need a real
Windows Server. Docker and database **servers** were not available for live
operation testing (the native clients were installed and detected), and no
container/database/backup management UI plugin has been built yet; these are
service interfaces for future plugins.

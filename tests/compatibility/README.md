# Distribution Compatibility Tests

These tests run the static Linux amd64 `paneld --doctor` and a live HTTP/plugin
smoke test inside minimal root filesystems on the user-provided test VM
(x86_64, CentOS Stream 9 host). The Windows amd64 build was run under Wine 9.0
in an Ubuntu 24.04 chroot because the VM exposes no KVM device.

Results are in `results/`:

| Target | Runtime | Doctor | Capabilities (supported / unsupported) | Live checks |
|---|---|---|---:|---|
| CentOS Stream 9 (host) | native Linux x86_64 | pass | 39 / 9 | full API suite + provider/real tool probes |
| Ubuntu 24.04 base | Linux x86_64, chroot | pass | 25 / 19 | bootstrap/login/plugins/files/metrics |
| Alpine 3.25.1 minirootfs | Linux x86_64, musl + BusyBox, chroot | pass | 21 / 23 | bootstrap/login/plugins/files/metrics |
| Windows amd64 (PE32+) | Wine 9.0, Ubuntu 24.04 chroot | pass | 31 / 17 | live HTTP/plugin checks + ACL/Win32 probe; local-account enumeration fails under Wine |

Notes:

* No third-party runtime is required inside the Linux test root filesystems;
  `paneld` is a static binary and `--doctor` uses only `/proc`, `/sys`, `/tmp`
  and no production-embedded plugins.
* Alpine is the minimal test: 3.7 MiB minirootfs, musl libc, BusyBox, no
  systemd. Unsupported capabilities such as systemd service control are
  reported as `UNSUPPORTED`, while core startup, storage, NVM, plugins, local
  HTTP, file manager and metrics work.
* Wine is not a native Windows Server test. It verifies the Windows PE core can
  launch, serve HTTP, authenticate, use storage/NVM and fixture plugins, and run
  the Win32-backed metrics, disk, process, service, permission and ACL paths
  (see `results/windows-amd64-wine-probe.log`). `netsh`/`schtasks`/`winget`/
  `choco` mutation paths still need a real Windows Server integration run; the
  final no-embedded-plugin Windows binary was cross-compiled and parser/validation
  tests pass, but its Wine matrix was not re-run after the market-only decoupling.
  The Windows PE binary is `PE32+ x86-64` and cross-builds from the same
  standard-library source. The Windows local-account probe under Wine failed
  to enumerate users (`OS_OPERATION_FAILED`, native code 124); this path needs
  verification on a real Windows Server.
* A Rocky Linux 9 container rootfs download was attempted but was too slow on
  this VM; the RHEL-family path is covered by the CentOS Stream 9 host run.
* Ubuntu and Alpine rows were captured at the ACL milestone. Final releases
  were measured on the CentOS host (embedded_plugins:0), including automatic
  preinstall of the latest stable official core plugins from the official
  market on a fresh data directory; the
  stream/container/database primitives were covered by unit tests and
  injected-service integration tests rather than by re-running the minimal
  rootfs matrix. The Windows row is from the provider milestone, before the
  final no-embedded-plugin build.

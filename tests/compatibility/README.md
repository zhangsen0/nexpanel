# Distribution Compatibility Tests

These tests run the static Linux amd64 `paneld --doctor` and a live HTTP/plugin
smoke test inside minimal root filesystems on the user-provided test VM
(x86_64, CentOS Stream 9 host). The Windows amd64 build was run under Wine 9.0
in an Ubuntu 24.04 chroot because the VM exposes no KVM device.

Results are in `results/`:

| Target | Runtime | Doctor | Capabilities (supported / unsupported) | Live checks |
|---|---|---|---:|---|
| CentOS Stream 9 (host) | native Linux x86_64 | pass | 28 / 12 | full API suite (see `docs/test-evidence.md`) |
| Ubuntu 24.04 base | Linux x86_64, chroot | pass | 22 / 18 | bootstrap/login/plugins/files/metrics |
| Alpine 3.25.1 minirootfs | Linux x86_64, musl + BusyBox, chroot | pass | 17 / 23 | bootstrap/login/plugins/files/metrics |
| Windows amd64 (PE32+) | Wine 9.0, Ubuntu 24.04 chroot | pass | 9 / 31 | bootstrap/login/session/plugins/files/tasks/users/audit |

Notes:

* No third-party runtime is required inside the Linux test root filesystems;
  `paneld` is a static binary and `--doctor` uses only `/proc`, `/sys`, `/tmp`
  and embedded plugins.
* Alpine is the minimal test: 3.7 MiB minirootfs, musl libc, BusyBox, no
  systemd. Unsupported capabilities such as systemd service control are
  reported as `UNSUPPORTED`, while core startup, storage, NVM, plugins, local
  HTTP, file manager and metrics work.
* Wine is not a native Windows Server test. It verifies the Windows PE core can
  launch, serve HTTP, authenticate, use storage/NVM/embedded plugins and the
  Windows filesystem adapter subset. Native Windows process/service/SCM and
  firewall support are not implemented in the current adapter and correctly
  return `UNSUPPORTED` from the real Windows build as well.
* A Rocky Linux 9 container rootfs download was attempted but was too slow on
  this VM; the RHEL-family path is covered by the CentOS Stream 9 host run.

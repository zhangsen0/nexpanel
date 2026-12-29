# OS Capability Matrix

Capabilities are detected at runtime and reported by
`GET /api/v1/system/capabilities`. Unsupported operations return
`UNSUPPORTED` with the platform and reason; they never pretend success.

| Capability | Linux | Windows |
|---|---|---|
| identity, metrics, disks | yes (`/proc`, `/sys`, `statfs`) | yes (Win32 registry/kernel32/IP Helper) |
| filesystem list/stat/read/write/mkdir/delete/rename | yes, symlink-safe, root-confined | yes via Go `os` package |
| filesystem permissions read/write (mode/owner/group) | yes, POSIX mode/owner/group (`stat`/`chmod`/`chown`); owner/group changes require privilege | ACL is authoritative; `mode` is a best-effort projection, owner/group semantics are limited |
| filesystem ACL read/write | `getfacl`/`setfacl` when installed; otherwise `UNSUPPORTED` | yes via Windows security APIs/ACL entries with account or SID, allow/deny and inherited flags |
| process list/signal | yes (`/proc`, allowlisted signals) | yes (Toolhelp, terminate `KILL`/`TERM`) |
| service list/control | systemd, OpenRC or SysV when installed | yes (Service Control Manager) |
| network interfaces/routes | yes | yes (Win32 IP Helper) |
| network apply | yes, snapshot + confirm/rollback transaction (`ip`) | yes, snapshot + confirm/rollback transaction (`netsh`) |
| firewall status | nftables/iptables/ufw/firewalld detection | yes (`netsh advfirewall` status) |
| firewall apply | nftables/iptables managed chain/table + transaction; ufw/firewalld-only reports unsupported | yes, managed rules + transaction (`netsh`) |
| scheduled task list | `/etc/crontab`, `/etc/cron.d` | yes (`schtasks`) |
| scheduled task apply | managed `/etc/cron.d/nexpanel-<id>` files | yes (`schtasks`, NexPanel- tasks) |
| package managers/query | apt/dpkg, dnf/yum/rpm, apk, pacman | winget/choco; scoop is detected only |
| package install | apt/dnf/yum/apk/pacman when `AllowPackageInstall` is enabled | winget/choco when `AllowPackageInstall` is enabled |
| local user/group list/apply | `/etc/passwd`/`/etc/group`/`/etc/shadow` read; fixed-argv shadow utilities for mutations | Win32 netapi32 local users/groups/SIDs |
| mock adapter | all operations deterministic for dev/test | all operations deterministic |

Linux network/firewall operations use a per-adapter snapshot with an automatic
rollback deadline; the Host API exposes `confirm` and `rollback` operations
under `system.network.apply` and `system.firewall.apply`. Windows persists
pending transaction state under its data directory. Unknown or expired
operation IDs return `NOT_FOUND`.

File permission and ACL writes are high-risk operations exposed as
`filesystem.permissions.write` and `filesystem.acl.write`; they require
explicit confirmation and remain subject to the administrator-approved
filesystem roots. Linux ACL support depends on `getfacl`/`setfacl` and is
reported unsupported when those tools are absent. Windows ACLs are
authoritative and `mode` is a best-effort projection.

Command execution never uses a shell. Argument vectors, minimal environment,
timeouts, bounded output and allowlisted tool directories are enforced in the
adapters. Plugins cannot call `exec`, and system tools are not required for
core startup. On a target where a tool/backend is absent, the corresponding
capability is reported unsupported with a reason.

Windows native paths were cross-compiled and parser-tested in the development
environment; a real Windows Server integration test still requires a Windows
target (see `internal/osadapter/windows/README.md`).

The "provider" Host API capabilities (container/database/user/group/backup
service APIs) are implemented by official service plugins distributed through
the official plugin market, on top of the core primitives above. They are not
embedded in the core binary. See [service-providers.md](service-providers.md).

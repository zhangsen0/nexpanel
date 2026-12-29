# OS Capability Matrix

Capabilities are detected at runtime and reported by
`GET /api/v1/system/capabilities`. Unsupported operations return
`UNSUPPORTED` with the platform and reason; they never pretend success.

| Capability | Linux | Windows |
|---|---|---|
| identity, metrics, disks | yes (/proc, /sys, statfs) | identity/basic only |
| filesystem list/stat/read/write/mkdir/delete/rename | yes, symlink-safe, root-confined | basic via os package |
| process list/signal | yes (/proc, allowlisted signals) | unsupported |
| service list/control | systemd, OpenRC or SysV when installed | unsupported |
| network interfaces/routes | read-only | interfaces only |
| network apply | unsupported (requires transaction/probe/rollback) | unsupported |
| firewall status | read-only detection | unsupported |
| firewall apply | unsupported (requires transaction) | unsupported |
| scheduled task list | crontab/cron.d read-only | unsupported |
| scheduled task apply | unsupported (requires transaction) | unsupported |
| package managers/query | apt/dpkg, dnf/yum/rpm, apk, pacman detection | unsupported |
| package install | apt only, disabled by default; requires explicit config | unsupported |
| mock adapter | all operations deterministic for dev/test | all operations deterministic |

Command execution never uses a shell. Argument vectors, minimal environment,
timeouts, bounded output and allowlisted tool directories are enforced in the
adapter. Plugins cannot call `exec`, and system tools are not required for
core startup.

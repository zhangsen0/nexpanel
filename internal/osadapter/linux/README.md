# Linux Adapter

`linux` is the real Linux implementation of `contract.Adapter`
(`//go:build linux`). It uses only the Go standard library: `/proc`, `/etc`,
`syscall.Statfs`, `syscall.Kill`, `net.Interfaces`, and a small allowlisted
set of external tools invoked with explicit argv.

```go
opts := linux.Options{
    Root:                "/",              // filesystem confinement root
    DataDir:             "/var/lib/nexpanel", // tool cwd if it exists
    AllowPackageInstall: false,            // high-risk, off by default
    CommandTimeout:      15 * time.Second, // 0 => 15s
    ToolDirs:            nil,              // tests only; default is fixed system dirs
}
adapter := linux.New(opts)
```

`osadapter.New(Options)` builds this adapter with `Root: "/"` and no way to
change the root; tests construct `linux.New` directly to use a temporary root.

## Implemented capabilities

* **Identity** — `/etc/os-release` (falls back to the host file when the
  configured root has none), runtime arch, hostname, kernel release, `euid == 0`.
* **Metrics** — CPU percent from cached `/proc/stat` deltas (mutex protected,
  refreshed at most once per second; first call returns 0), memory from
  `/proc/meminfo` (available/used/swap), loadavg, uptime, process count from
  `/proc`, network counters from `/proc/net/dev`, disk aggregate from `Disks`.
* **Disks** — `/proc/mounts` parsed and deduplicated by device; pseudo
  filesystems are excluded; `statfs` supplies total/used/available.
* **Filesystem** — list/stat (lstat semantics; symlinks reported), range read
  (max 4 MiB, `length == 0` means up to the max), atomic write
  (temp file → fsync → rename, exact mode, preserves existing mode when mode
  is 0), single-directory mkdir, delete (recursive guarded; symlink removal
  never follows the link), rename. Every path is cleaned and mapped into
  `Root`; parent directories are resolved with `EvalSymlinks` and a resolved
  target outside the root is rejected with `PERMISSION_DENIED`. Writes through
  a symlink are refused.
* **Processes** — `/proc/[0-9]/*` parsed for pid/ppid/name/state/rss/cmdline/
  user/start time; lifetime-average CPU percent; filter and limit; signals
  limited to `TERM, KILL, HUP, INT, USR1, USR2` with validation. Missing PIDs
  return `NOT_FOUND`, permission failures `PERMISSION_DENIED`.
* **Services** — backend detection prefers `systemctl`, then `rc-service`,
  then `service`. List uses the manager's fixed argv with timeout and bounded
  output. Control accepts only `start|stop|restart|reload` and a strict service
  name grammar. `systemctl` listing does not set `Enabled` (no second command).
  If no manager exists the capability is `supported:false` and calls return
  `UNSUPPORTED`.
* **Network** — interfaces from `net.Interfaces` plus counters from
  `/proc/net/dev`; routes from `/proc/net/route` as CIDR destinations.
  `NetworkApply` always returns `UNSUPPORTED`.
* **Firewall** — read-only status using the first detected of `nft`,
  `iptables`, `ufw`, `firewall-cmd`; output is parsed into structured JSON
  objects/maps. `FirewallApply` always returns `UNSUPPORTED`.
* **Scheduler** — read-only parsing of `<root>/etc/crontab` and
  `<root>/etc/cron.d/*` (system crontab format with user column). Missing cron
  files make the capability unsupported. `SchedulerApply` returns `UNSUPPORTED`.
* **Packages** — detects `apt-get`/`dpkg-query`, `dnf`/`rpm`, `yum`/`rpm`,
  `apk`, `pacman`. `PackageManagers` reports the install/manager tool paths.
  `PackageQuery` uses `dpkg-query -W -f=...`, `rpm -q --qf ...`, `apk info -v`,
  `pacman -Q`; exit code 1 is reported as status `not-installed` rather than an
  error. `PackageInstall` is `UNSUPPORTED` unless `AllowPackageInstall` is true
  and only runs `apt-get install -y --no-install-recommends <validated-name>`.

## Command execution rules

`runCommand` never uses a shell. The tool must resolve in the fixed allowlist
directories (or test `ToolDirs`) and must be executable. The environment is
limited to `PATH`, `LANG`, `LC_ALL`, `TERM`. Each command uses
`exec.CommandContext` with a timeout, a working directory (`DataDir` or `/`),
and 256 KiB output bounds per stream. Non-zero exits become
`OS_OPERATION_FAILED` with `native_code` set to the exit code; timeouts become
retryable `TASK_TIMEOUT`; cancellation becomes `TASK_CANCELLED`. Raw output is
only parsed by callers and never placed in error messages.

Input validation: service names use `^[A-Za-z0-9][A-Za-z0-9@._:+-]{0,127}$`,
package names use `^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`; both reject leading
`-` and shell metacharacters.

## Known limitations

* Network, firewall and scheduler mutation are intentionally unsupported until
  the core transaction coordinator exists.
* Firewall status, package queries and service calls depend on installed tools
  and privileges; failures are surfaced as structured errors.
* Enabled state for systemd services is not queried (avoids a second command
  per listing).
* Root confinement uses path resolution + prefix checks, not `openat2`; a
  hostile local process racing symlinks cannot be fully excluded without
  kernel-level APIs.
* Process CPU percent is a lifetime average, not a sampled delta.

## Tests

`linux_test.go` (`//go:build linux`) covers identity/capabilities, fake-tool
detection, tool allowlisting and argv, timeouts, cancellation, command output
bounds, environment whitelist, metrics, disks, process listing/validation,
filesystem confinement and symlink escapes, cron parsing, firewall parsing,
and apt-only package install. Nothing requires root; tests that depend on host
tools either use fake executables in temporary directories or skip. Run:

```sh
go test ./internal/osadapter/linux -race
```

# OS Adapter Layer

`internal/osadapter` is the platform compatibility layer for NexPanel. Plugins
and the host API never see `/proc`, systemd, SCM or Win32; they see the frozen
`Adapter` interface and the `CapabilityReport` matrix. Unavailable operations
return `*errs.Error` with code `UNSUPPORTED` and a human-readable reason; they
never pretend to succeed.

## Layout

| Path | Responsibility |
|---|---|
| `adapter.go` | Frozen public API: type aliases and `Unsupported`/`Failed` helpers. |
| `contract/` | Leaf package holding the frozen interface, data types and canonical capability keys. |
| `options.go` | Platform independent `Options` passed to `New`. |
| `new_linux.go`, `new_windows.go`, `new_other.go` | Build tagged constructors `New(opts Options) Adapter`. |
| `unsupported_adapter.go` | All-`UNSUPPORTED` adapter for platforms without an implementation (e.g. darwin). |
| `linux/` | Real Linux adapter (`//go:build linux`). |
| `windows/` | Native Windows adapter (`//go:build windows`): Win32 APIs plus fixed-argv `netsh`, `schtasks`, `winget`/`choco`. |
| `mock/` | Deterministic mock for the SDK development host and tests. |

`adapter.go` originally defined the types directly. Because `New` in this
package must return a Linux/Windows implementation, and those implementations
must satisfy the interface, definitions live in the leaf package `contract`
and are re-exported as aliases here. Every exported name, field, JSON tag and
method signature is unchanged; `adapter.go` still exposes the same API.

## API

```go
type Options struct {
    DataDir                 string        // data directory (mock filesystem root; adapter working/state dir)
    AllowPackageInstall     bool          // enables detected package managers (disabled by default)
    CommandTimeout          time.Duration // per-command timeout; 0 = adapter default
    NetworkRollbackTimeout  time.Duration // network auto-rollback deadline; 0 = adapter default
    FirewallRollbackTimeout time.Duration // firewall auto-rollback deadline; 0 = adapter default
}

func New(opts Options) Adapter
```

The full interface (`Adapter`) is documented in `adapter.go` / `contract`.
`CapabilityReport` contains an entry for every canonical key in
`contract.AllCapabilityKeys()`. Operation keys mirror the interface; backend
detection keys (`service.systemd`, `package.apt`, `firewall.nftables`, ...)
let plugins explain why something is missing.

Errors carry `code`, `message`, `retryable`, `platform`, and `native_code`
(for command failures this is the native exit code, never raw command text).

## Support matrix

| Capability | Linux | Windows | Mock |
|---|---|---|---|
| identity, metrics, disks | yes | yes (Win32) | yes |
| filesystem list/stat/read/write/mkdir/delete/rename | yes (confined, atomic writes) | yes via `os` | yes |
| process list / signal | yes (`/proc`, allowlisted signals) | yes (Toolhelp, `KILL`/`TERM`) | yes |
| service list / control | systemd, OpenRC, SysV if detected | yes (SCM) | yes |
| network interfaces / routes | yes | yes (IP Helper) | yes |
| network.apply | `ip` transaction + confirm/rollback | `netsh` transaction + confirm/rollback | simulated |
| firewall status | nft, iptables, ufw, firewalld if detected | `netsh advfirewall` | simulated |
| firewall.apply | nft/iptables transaction + confirm/rollback; ufw/firewalld-only unsupported | managed rules + confirm/rollback | simulated |
| scheduler.list | `/etc/crontab`, `/etc/cron.d` | `schtasks` | yes |
| scheduler.apply | managed `/etc/cron.d/nexpanel-<id>` | `NexPanel-<id>` tasks | simulated |
| package managers / query | apt, dnf, yum, apk, pacman | winget, choco (scoop detect only) | yes |
| package.install | all detected managers, only if `AllowPackageInstall` | winget/choco, only if `AllowPackageInstall` | simulated |

Network and firewall mutations use a snapshot + automatic rollback timer. The
Host API exposes `confirm` and `rollback` operations; the pending operation ID
identifies the transaction. The adapters never shell out, never call
`cmd /c`/PowerShell, and never report a missing tool as success. The mock
supports the same operations for development without touching the host.

## Build and test

Use Go 1.24 (standard library only). From the repository root:

```sh
/home/agent/go/bin/gofmt -l internal/osadapter
/home/agent/go/bin/go test ./internal/osadapter/... -race
/home/agent/go/bin/go vet ./internal/osadapter/...
/home/agent/go/bin/go build ./internal/osadapter/...
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go build ./internal/osadapter/...
GOOS=linux GOARCH=amd64 /home/agent/go/bin/go build ./internal/osadapter/...
GOOS=linux GOARCH=arm64 /home/agent/go/bin/go build ./internal/osadapter/...
# Optional: verify Windows tests also compile.
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go test -c -o /tmp/osadapter-windows.test ./internal/osadapter/windows
```

Tests needing symlinks or host tools skip or use fake tools in temporary
directories; they do not require root or mutate host services.

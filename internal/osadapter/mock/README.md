# Mock OS Adapter

`mock` is a deterministic, side-effect free `contract.Adapter` for the SDK
development host (`nexpanel plugin dev`), examples and tests. It never touches
the real host: its filesystem is confined to a temporary root and every other
capability is backed by profile-selected synthetic data. The SDK dev host
should use `mock.New(mock.Options{Profile: ...})` by default; real system
changes are never performed by the mock.

```go
a := mock.New(mock.Options{
    Profile: "linux-debian",       // default; unknown falls back to linux-debian
    DataDir: "",                   // empty: temp dir removed by Close()
    Now:     nil,                  // default fixed clock 2024-01-01T00:00:00Z
    Files: map[string][]byte{"/etc/motd": []byte("hello")},
})
defer a.Close()
root := a.DataDir()                 // confined filesystem root
a.SeedFiles(map[string][]byte{"/var/www/index.html": []byte("<h1>hi</h1>")})
a.SetFault("filesystem.write", &errs.Error{Code: errs.PermissionDenied, Message: "denied"})
a.SetFault("filesystem.write", nil) // clear
```

## Profiles

| Profile | Distro / version | Service manager | Package manager | Firewall | Scheduler |
|---|---|---|---|---|---|
| `linux-debian` | debian 12 | systemd | apt | nftables | cron |
| `linux-ubuntu` | ubuntu 24.04 | systemd | apt | ufw | cron |
| `linux-alpine` | alpine 3.20 | openrc | apk | iptables | cron |
| `linux-rhel` | rhel 9.4 | systemd | dnf | firewalld | cron |
| `windows` | windows 2022 | sc | winget | windows-firewall | schtasks |

Each profile supplies identity, capability matrix, synthetic metrics, disks,
processes, services, interfaces, routes, firewall rules, scheduled tasks,
package managers and installed packages; local account state is synthesized
per platform unless a profile supplies users/groups. `SupportedProfiles` lists
them. Geometry: Linux profiles use amd64; all profiles are deterministic.

## Semantics

* **All interface operations succeed** (unless a fault is injected), including
  `NetworkApply`, `FirewallApply`, `SchedulerApply` and `PackageInstall`.
  These are simulated and validated; the real Linux/Windows adapters report
  those mutations `UNSUPPORTED`. This lets plugin UI/flows be developed in the
  dev host; integration on real target VMs is still required (architecture
  section 4.9.5).
* **Network/firewall transactions** — `NetworkApply` snapshots the prior
  interface/route state and `FirewallApply` snapshots the prior rule set and
  enabled status. Each registers a pending operation under a deterministic
  `operation_id`; `NetworkConfirm`/`FirewallConfirm` commit by dropping the
  pending entry, and `NetworkRollback`/`FirewallRollback` restore the snapshot.
  Unknown, already-confirmed or already-rolled-back ids return `NOT_FOUND`.
* **Filesystem** — paths are virtual absolute paths rooted at `DataDir`
  (`/etc/x` → `<DataDir>/etc/x`); physical paths already under `DataDir` are
  accepted too. List/stat/read/write/mkdir/delete/rename follow the same
  containment and symlink rules as the Linux adapter: parent symlinks are
  resolved and must stay in the root, reads/writes through escaping links are
  rejected, writes are atomic (temp + fsync + rename) and preserve mode when
  mode is 0, symlink deletion removes only the link, recursive deletion is
  guarded against the root. Reads are capped at 4 MiB.
* **Metrics** — fixed values per profile; only the timestamp follows `Now`.
  Process count and disk totals reflect current state.
* **Processes/services/packages/network/firewall/scheduler** — stateful within
  an adapter instance: signals (`TERM`/`KILL`) remove processes (PID 1 and the
  Windows System PID 4 are protected), service control changes state, network
  plans update addresses/MTU/gateway, firewall rules must validate before
  replacing state, scheduler tasks add/replace by ID, package install adds a
  synthetic installed package.
* **Local accounts** — deterministic in-memory users and groups seeded per
  platform (Linux `root`/`alice`, Windows `Administrator`/`alice`). `UserApply`
  supports create/update/delete/set_password/add_group/remove_group/lock/unlock
  and `GroupApply` supports create/delete/add_member/remove_member. Passwords
  are validated but never stored in or returned with account data; `root`,
  Windows built-in accounts/groups and privileged ID 0 are protected.
* **Determinism** — default clock is fixed; no randomness, no wall-clock
  dependent values, stable ordering. Two adapters with the same profile and
  options produce equal results.

## Fault injection

`SetFault(name, err)` stores an `*errs.Error`; `SetFault(name, nil)` clears it.
Names:

* exact operation/capability name, e.g. `filesystem.write`, `process.list`,
  `service.control` — applies only to that operation;
* `all`, `denied`, `unsupported`, `timeout` — wildcard faults applied to every
  operation when no exact fault exists (the injected error determines the
  resulting code, so `denied` typically carries `PERMISSION_DENIED`,
  `unsupported` `UNSUPPORTED`, `timeout` `TASK_TIMEOUT`);
* `disk.full` — applies to filesystem write, mkdir and rename.

Precedence: exact name → `disk.full` (filesystem mutations) → wildcards in the
order `all`, `denied`, `unsupported`, `timeout`. Construct errors with any
`errs.Error`; helpers are unnecessary. A typical dev-host mapping of fault
kinds:

```go
denied      := &errs.Error{Code: errs.PermissionDenied, Message: "injected denial", Platform: "linux"}
unsupported := &errs.Error{Code: errs.Unsupported, Message: "injected unsupported", Platform: "linux"}
timeout     := &errs.Error{Code: errs.TaskTimeout, Message: "injected timeout", Retryable: true, Platform: "linux"}
diskFull    := &errs.Error{Code: errs.OSOperationFailed, Message: "injected disk full", NativeCode: "ENOSPC", Platform: "linux"}
```

## Notes for the dev host

* Close the adapter to remove a temporary root; caller-provided `DataDir` is
  left in place.
* `SeedFiles` writes through the same path validation as normal operations.
* Mock capability reports include all canonical keys and backend detection
  keys; `package.install` is reported supported even though the real adapter
  requires `AllowPackageInstall`.
* Mock errors set `Platform` to the profile OS.

## Tests

`mock_test.go` covers all profiles/capabilities, deterministic metrics,
filesystem lifecycle and mode preservation, symlink escape protection, fault
injection (specific, wildcard, disk full), processes, services, network,
firewall validation, scheduler, packages and temp-dir ownership. Run:

```sh
go test ./internal/osadapter/mock -race
```

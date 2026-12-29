# Windows Adapter (Skeleton)

`windows` is a safe skeleton implementation of `contract.Adapter` with
`//go:build windows`. It uses only the Go standard library (no
`golang.org/x/sys` and no CGO), compiles for `GOOS=windows GOARCH=amd64`, and
reports `UNSUPPORTED` with a clear reason for everything not yet implemented.
It is not a full Windows management layer; it exists so the panel builds and
degrades gracefully on Windows while native support is added.

## Supported

* **Identity** — OS `windows`, distro `windows`, version `unknown`, runtime
  arch, hostname. `IsAdmin` is not detected yet (always false).
* **Filesystem** — list, lstat-style stat (symlinks reported with target),
  range read (max 4 MiB), atomic write (temp file → fsync → rename; mode 0
  preserves an existing file's read-only bits, otherwise defaults to 0644),
  single-directory mkdir, delete (recursive guarded against volume roots),
  rename. Paths are cleaned; relative paths are rooted at `Options.DataDir`
  when set, otherwise rejected. ACLs are intentionally not mapped to POSIX
  owner/group.
* **Network interfaces** — via `net.Interfaces` (MAC, up, MTU, addresses).
  Byte counters are zero because they require a Win32 API call.

## Unsupported (return UNSUPPORTED, capabilities false)

Metrics, disks, processes (list/signal), services, routes, network apply,
firewall status/apply, scheduler list/apply, package managers/query/install.
Reasons are `"not implemented in this build"`. `NetworkApply`/`FirewallApply`
would additionally require the core transaction coordinator.

## Compile check

```sh
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go build ./internal/osadapter/...
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go test -c -o /tmp/osadapter-windows.test ./internal/osadapter/windows
```

`windows.New(windows.Options{DataDir, AllowPackageInstall, CommandTimeout})`
constructs the adapter; `osadapter.New` selects it under `GOOS=windows`.

## Future work

Native Win32 process/service/disk/network/firewall queries (Service Control
Manager, IP Helper, Windows Firewall COM or netsh through a structured command
adapter), Windows ACL preservation and an optional winget package capability.
Tests must run on a Windows target (architecture section 17.5).

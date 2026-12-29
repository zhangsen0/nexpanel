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
    NetworkRollbackTimeout:  2 * time.Minute, // 0 => RollbackTimeout or 120s
    FirewallRollbackTimeout: 2 * time.Minute, // 0 => RollbackTimeout or 120s
    RollbackTimeout:     2 * time.Minute,  // common fallback for both
    ToolDirs:            nil,              // tests only; default is fixed system dirs
}
adapter := linux.New(opts)
```

`RollbackTimeout` is a shared convenience fallback. If a per-kind timeout is
zero, the adapter uses `RollbackTimeout`, and if both are zero it uses 120
seconds. The per-kind fields exist so tests can use short timers without
affecting the other transaction type.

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
  * **Permissions** — `FilesystemPermissions` uses Lstat semantics: the final
    component is reported as a symlink itself rather than followed, while
    parent directories are symlink-resolved inside `Root`. Mode is four-digit
    octal text (for example `0644`). Owner and Group are resolved through the
    host account database and fall back to decimal numeric IDs if lookup
    fails. `FilesystemSetPermissions` is a partial update (empty fields stay
    unchanged; an all-empty request is `INVALID_ARGUMENT`). Mode accepts 3 or
    4 octal digits and rejects setuid/setgid/sticky or other unsupported bits.
    Owner/Group accept account names or decimal numeric IDs. A final symlink
    is refused with `PERMISSION_DENIED`; chown/chmod never follow a link and
    never escape `Root`.
  * **POSIX ACLs** — `FilesystemACLRead` uses `getfacl -p --absolute-names
    <root-confined path>` and parses the access ACL into entries with
    principals `u`, `g`, `m`, `o`, `u:name` and `g:name`, `Type` `allow`,
    symbolic permissions (`rwx`, `r-x`, `---`), and `Inherited` false.
    Symlinks are resolved only when the target stays inside `Root` (like
    `FilesystemRead`); escaping symlinks are rejected with
    `PERMISSION_DENIED`. `#effective:` comments and `default:` entries are
    skipped. Missing `getfacl` returns `UNSUPPORTED`.
    `FilesystemACLWrite` validates principals,
    `allow`/empty types and symbolic permissions (rejecting control
    characters, shell metacharacters and unknown tags), requires `setfacl`,
    refuses final symlinks, snapshots the previous ACL with `getfacl` when
    available, and applies `setfacl -b <path>` followed by one fixed-argv
    `setfacl -m <spec> <path>` per entry (`u::rwx`, `g::r-x`, `m::rwx`,
    `o::---`, `u:name:rwx`, `g:name:r-x`). Missing `setfacl` returns
    `UNSUPPORTED`. If a later apply step fails, the captured ACL is restored
    best-effort with the same fixed-argv commands and the original structured
    error is returned. Empty entries clear the extended ACL (`setfacl -b`).
* **Accounts** — `Users` reads only `<root>/etc/passwd`, `<root>/etc/group`
  and (when readable) `<root>/etc/shadow`; host NSS is never consulted.
  Malformed lines are skipped, duplicate names keep the first entry, and
  results are sorted by username/group name. `UserInfo` fills UID/GID/Home/
  Shell, primary plus supplementary group names, `System` (UID < 1000),
  and `Disabled` (shadow password starts with `!` or `*`). `GroupInfo` fills
  GID, sorted unique members and `System` (GID < 1000). A missing passwd file
  makes `Users`/`user.list` unavailable; a missing group file makes
  `Groups`/`group.list` unavailable. `Users` tolerates a missing group file
  (returning no group names) and an unreadable shadow file (leaving
  `Disabled` false). `UserApply` supports `create`, `update`, `delete`,
  `set_password`, `add_group`, `remove_group`, `lock` and `unlock`;
  `GroupApply` supports `create`, `delete`, `add_member` and `remove_member`.
  Mutations use fixed-argv `useradd`, `usermod`, `userdel`, `chpasswd`,
  `gpasswd`, `groupadd` and `groupdel`. User creation uses
  `useradd -m|-M [-d home] [-s shell] [-u uid] [-g gid] [-G groups] [-r] user`
  (`-M` and `-r` for `System`); updates use `usermod -u/-g/-d/-s/-G`; delete
  uses `userdel [-r]`; `set_password` and optional create passwords are sent
  to `chpasswd` on stdin as `user:password\n` and never appear in argv,
  errors or logs; `add_group` uses `usermod -aG a,b user`; `remove_group`
  issues `gpasswd -d user group` per group; lock/unlock use `usermod -L/-U`;
  group create uses `groupadd [-g gid] [-r] name`, delete `groupdel name`,
  member operations `gpasswd -a|-d member group`. Passwords reject control
  characters and lengths over 1024 bytes; usernames/group names reject
  whitespace, shell metacharacters and leading `-`; UID/GID must be decimal
  (1..4294967294); home/shell must be absolute paths. Protected `root`/UID 0
  accounts, group `root`/GID 0 and member `root` are refused with
  `PERMISSION_DENIED`. Existing-account conflicts, missing targets and
  missing tools are reported as `CONFLICT`, `NOT_FOUND` and `UNSUPPORTED`
  when the corresponding Root account files are present; tool failures are
  `OS_OPERATION_FAILED` with the exit code and never raw output.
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
  `NetworkApply` is a real transaction built on the `ip` tool and `ip -j`
  JSON snapshots. The plan is validated first (existing interface grammar,
  CIDR addresses, gateway IP and family, DNS IPs, MTU 576..9000 or 0, comment);
  the snapshot records global IPv4/IPv6 addresses on the target interface,
  default routes, MTU and `<root>/etc/resolv.conf` (content, mode, or symlink
  target). Apply sets MTU with `ip link`, replaces/removes addresses with
  `ip addr replace|del`, flushes and replaces the gateway family's default
  route, and atomically writes `resolv.conf` for DNS. Addresses are replaced
  before stale ones are removed; an empty address list leaves existing
  addresses untouched. Every apply step uses fixed argv and no shell.
  `NetworkApply` returns an operation ID and starts an automatic rollback
  timer. `NetworkConfirm` commits and cancels the timer; `NetworkRollback`
  restores the snapshot immediately. Unknown or expired IDs return
  `NOT_FOUND`. If any apply step fails, the snapshot is restored and the
  structured apply error is returned. Missing `ip` or an `ip` without JSON
  support returns `UNSUPPORTED` with a reason.
* **Firewall** — read-only status using the first detected of `nft`,
  `iptables`, `ufw`, `firewall-cmd`; output is parsed into structured JSON
  objects/maps. `FirewallApply` supports the detected `nftables` or `iptables`
  backend only (if only `ufw`/`firewalld` exists it returns `UNSUPPORTED`).
  Rules are validated strictly: action `accept|allow`, `drop|deny`, `reject`;
  protocol `tcp|udp|icmp|icmpv6|all`; single port or `start:end`/`start-end`
  range 1..65535 (tcp/udp only); IPv4/IPv6 address or CIDR source; bounded
  printable comment; IPv6 sources and `icmpv6` are rejected on iptables.
  * `iptables`: dedicated `NEXPANEL` chain plus a jump from `INPUT`. Existing
    rules are preserved; the snapshot stores the previous chain rules and the
    positions of existing `INPUT` jumps so rollback recreates them.
  * `nftables`: dedicated `inet nexpanel` table with an `input` base chain
    (policy accept). The previous table is captured as text and restored by
    loading it through `nft -f <temporary file>`; rules are loaded from a
    temporary script. The temporary file is mode 0600 and removed after use.
  `FirewallApply` returns an operation ID with an automatic rollback timer;
  `FirewallConfirm` / `FirewallRollback` have the same semantics and
  `NOT_FOUND` behavior as the network transaction, and apply failures restore
  the previous managed state before returning the structured error.
* **Scheduler** — reads `<root>/etc/crontab` and `<root>/etc/cron.d/*`
  (system crontab format with user column; `@reboot/@hourly/@daily/@weekly/
  @monthly/@yearly/@annually` macros are parsed too). `SchedulerApply` manages
  only `<root>/etc/cron.d/nexpanel-<id>`: task IDs are alphanumeric with
  `_-.` (starting alphanumeric, max 64 chars), schedules are validated 5-field cron expressions or the
  supported macros, and commands must be non-empty, at most 4096 bytes, and
  free of newlines/control characters. Enabled files use mode 0644 and the
  cron directory is kept at 0755 (created when a cron tool is present). The
  managed line runs as `root`. `Enabled=false` or an empty command removes the
  managed file; removal is idempotent. SchedulerList includes managed entries
  with their task ID as `ID`. Cron is never invoked and commands are never
  executed. If `<root>/etc/cron.d` is absent and no `cron`/`crond`/`crontab`
  tool is found the capability is false with a reason and apply returns
  `UNSUPPORTED`.
* **Packages** — detects `apt-get`/`dpkg-query`, `dnf`/`rpm`, `yum`/`rpm`,
  `apk`, `pacman`. `PackageManagers` reports the install/manager tool paths.
  `PackageQuery` uses `dpkg-query -W -f=...`, `rpm -q --qf ...`, `apk info -v`,
  `pacman -Q`; exit code 1 is reported as status `not-installed` rather than an
  error. `PackageInstall` is gated by `AllowPackageInstall` and uses the first
  detected manager with fixed argv: apt-get
  `install -y --no-install-recommends <name>`, dnf/yum `install -y <name>`,
  apk `add --no-cache <name>`, pacman `-S --noconfirm <name>`. Package names
  must match `^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`.

## Capabilities report

Runtime detection reports `network.apply` only when `ip` exists and returns
valid `ip -j` JSON; `firewall.apply` only when `nft` or `iptables` is
available; `scheduler.apply` when `/etc/cron.d` exists or a cron tool is
present; and `package.install` only when `AllowPackageInstall` is true and at
least one supported package manager is detected. Every unsupported capability
carries a human-readable reason. `filesystem.permissions.read` and
`filesystem.permissions.write` are always supported on Linux;
`filesystem.acl.read` and `filesystem.acl.write` are reported supported only
when `getfacl` and `setfacl` (respectively) are detected, with
`getfacl binary not found` / `setfacl binary not found` reasons otherwise.
`user.list` / `group.list` require `<root>/etc/passwd` / `<root>/etc/group`;
`user.apply` requires `useradd`, `usermod`, `userdel`, `chpasswd` and
`gpasswd`; `group.apply` requires `groupadd`, `groupdel` and `gpasswd`.
Missing tools are listed in the capability reason.

## Command execution rules

`runCommand` never uses a shell. The tool must resolve in the fixed allowlist
directories (or test `ToolDirs`) and must be executable. The environment is
limited to `PATH`, `LANG`, `LC_ALL`, `TERM`. Each command uses
`exec.CommandContext` with a timeout, a working directory (`DataDir` or `/`),
and 256 KiB output bounds per stream. Non-zero exits become
`OS_OPERATION_FAILED` with `native_code` set to the exit code; timeouts become
retryable `TASK_TIMEOUT`; cancellation becomes `TASK_CANCELLED`. Raw output is
only parsed by callers and never placed in error messages. All mutating tools
(`ip`, `iptables`, `nft`, package managers and shadow-utils account tools) are
invoked with explicit argv; the only generated file passed to a tool is the
mode-0600 temporary nft script (`nft -f <path>`), which contains only
validated rule text. Account passwords are sent only through command stdin
(`runCommandWithStdin`) to `chpasswd`, never in argv or environment.

Input validation: service names use `^[A-Za-z0-9][A-Za-z0-9@._:+-]{0,127}$`,
package names use `^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`, interface names use
`^[A-Za-z0-9_][A-Za-z0-9_.:@-]{0,14}$`; all reject leading `-` and shell
metacharacters.

## Known limitations

* Network and firewall transactions are in-memory. An adapter/core restart
  while a change is pending loses the confirm/rollback timer; the applied
  state remains until manually changed. (The core is expected to keep the
  lifetime of the adapter stable during a transaction.)
* Automatic rollback is timer driven; the adapter does not perform its own
  connectivity probe. The core still owns the probe/user-confirm workflow by
  calling `NetworkConfirm` or `NetworkRollback`.
* Rollback of network default routes flushes and recreates all default routes
  captured in the snapshot for both families. Address rollback flushes global
  addresses on the target interface and recreates the snapshotted global
  addresses; link-local addresses are left alone.
* iptables apply supports IPv4 sources only; use the nftables backend for
  IPv6 rules. nftables apply is implemented with text scripts and does not
  parse arbitrary existing nft rule expressions.
* Managed cron entries run as `root` and the task name is not stored in the
  cron file; `SchedulerList` reports the managed task ID as the name.
* Permission/ACL owner and group name lookup uses the host account database;
  `Root` does not virtualize `/etc/passwd` or `/etc/group`, and lookup failures
  fall back to numeric IDs.
* `FilesystemSetPermissions` and `FilesystemACLWrite` refuse a final symlink
  rather than following it. Like the rest of the filesystem API, there is a
  small TOCTOU window between Lstat/parent resolution and chmod/lchown or
  `setfacl`; `openat2`-style kernel confinement is not used.
* ACL support covers POSIX access ACLs only. Default ACLs, NFSv4/rich ACLs and
  SELinux labels are not represented. `FilesystemACLWrite` clears extended and
  default ACLs (`setfacl -b`) before applying the requested access entries, so
  a default ACL is not preserved; rollback is best-effort and only possible
  when `getfacl` is available. ACL writes and permission updates are not
  atomic against concurrent changes.
* Account listing is file-based only and does not consult NSS/LDAP/systemd
  userdb. Group membership names come from `<root>/etc/group`; if that file
  is absent users are still listed without group names. Shadow lock state is
  only available when `<root>/etc/shadow` is readable.
* Account mutations rely on shadow-utils being installed and on the Root
  account files being the authoritative view. Existence/conflict checks are
  skipped when those files are absent under Root (so tests and non-standard
  roots can still drive fake tools). Multi-step operations are not atomic:
  a create with a password can leave the user created if `chpasswd` fails,
  and removing several groups stops at the first failure. User creation
  uses `-m` for regular accounts and `-M` for system accounts; an explicit
  `Home`/`Shell` is only passed through, not validated against the host.
  `update` also accepts `Groups` as `usermod -G`, replacing supplementary
  groups.
* Firewall status, package queries and service calls depend on installed tools
  and privileges; failures are surfaced as structured errors.
* Enabled state for systemd services is not queried (avoids a second command
  per listing).
* Root confinement uses path resolution + prefix checks, not `openat2`; a
  hostile local process racing symlinks cannot be fully excluded without
  kernel-level APIs.
* Process CPU percent is a lifetime average, not a sampled delta.

## Tests

`linux_test.go`, `linux_mutation_test.go`, `permissions_test.go` and
`accounts_test.go`
(`//go:build linux`) cover
identity/capabilities, fake-tool detection, tool allowlisting and argv,
timeouts, cancellation, command output bounds, environment whitelist, metrics,
disks, process listing/validation, filesystem confinement and symlink escapes,
cron parsing, firewall parsing, permission mode/owner/group round-trips,
invalid modes and accounts, Lstat symlink behavior, ACL capability detection,
getfacl parsing, fixed-argv getfacl/setfacl ordering, ACL validation, ACL
rollback on failure, account file parsing/ordering/malformed lines, missing
account files and shadow handling, account capability detection, all user and
group actions with exact fake-tool argv/stdin/env, protected root/ID 0
guards, validation matrices, conflicts/not-found, missing tools and failure
mapping, and all mutation paths. Network and firewall
tests use fake `ip`/`iptables`/`nft` scripts in temporary `ToolDirs` plus a
temporary `Root`; they never touch host networking, firewall or cron. Package
install tests use fake manager scripts with the gate on and off. Failure paths
cover missing tools, invalid arguments, non-JSON `ip`, apply failure with
snapshot restore, transaction timeouts, unknown/expired operation IDs, invalid
package names, a failing manager, and scheduler symlink escapes. Run:

```sh
go test ./internal/osadapter/linux
go vet ./internal/osadapter/linux
```

# Windows OS Adapter

`windows` implements the full frozen `contract.Adapter` for 64-bit Windows
(`windows/amd64`; the same 64-bit layout is used on `windows/arm64`). It uses
only the Go standard library: Win32 APIs through `syscall.NewLazyDLL` plus a
small, strictly allowlisted set of built-in executables invoked with explicit
argv through `exec.CommandContext`. No CGO, no `golang.org/x/sys`, no
PowerShell, no `cmd /c` and no shell strings are used. Inputs that cannot be
performed safely or whose tool is missing return `UNSUPPORTED`; raw command
output is never returned through the stable error contract.

## Construction

```go
windows.New(windows.Options{
    DataDir:                  dir,   // transaction state + tool cwd
    AllowPackageInstall:      false, // enable winget/choco install
    CommandTimeout:           15*time.Second,
    NetworkRollbackTimeout:   2*time.Minute,
    FirewallRollbackTimeout:  2*time.Minute,
    ToolDirs:                 nil,   // tests only; default fixed system dirs
})
```

`osadapter.New` passes `DataDir`, `AllowPackageInstall` and `CommandTimeout`
and therefore uses the default 2 minute rollback timers. The rollback
timeouts and `ToolDirs` are available when constructing the Windows adapter
directly. All other packages are unchanged.

Tools are resolved only from a fixed directory allowlist (the Windows system
directory, `chocolatey\bin`, the `winget` WindowsApps alias directory and the
scoop shim directories). Child processes get a minimal whitelisted
environment (`SystemRoot`, `windir`, `SystemDrive`, `PATH` built from the tool
directories, `TEMP`/`TMP`, profile/program locations, architecture variables);
service secrets and plugin configuration are not inherited. Output is bounded
to 256 KiB per stream and each command has a timeout and context cancellation.
On timeout the command process is killed. `WaitDelay` bounds pipe teardown.

## Capabilities

Every canonical key in `contract.AllCapabilityKeys()` is reported. Linux-only
backend keys (`service.systemd`, `service.openrc`, `service.sysv`,
`firewall.nftables`, `firewall.iptables`, `firewall.ufw`,
`firewall.firewalld`, `scheduler.cron`, `package.apt`, `package.dnf`,
`package.yum`, `package.apk`, `package.pacman`) are reported unsupported with
reason `not available on windows`.

| Capability | Backend | Notes |
|---|---|---|
| `system.identity` | registry `CurrentVersion` + `GetTokenInformation(TokenElevation)` | Version/kernel are `major.minor.build`; `IsAdmin` means the current token is elevated, not merely a member of Administrators. |
| `system.metrics` | `GetSystemTimes`, `GlobalMemoryStatusEx`, `GetTickCount64`, `GetIfTable`, Toolhelp | CPU percent is the lifetime delta between consecutive calls (first call is 0). Windows has no load average, so `load1/5/15` are always 0. Network counters are the 32-bit MIB_IFROW totals and can wrap at 4 GiB. |
| `system.disks` | `GetLogicalDriveStringsW`, `GetDriveTypeW`, `GetDiskFreeSpaceExW`, `GetVolumeInformationW` | Fixed and removable drives only; not-ready media/network drives are skipped. |
| `filesystem.*` | Go `os` | Existing implementation kept: paths cleaned, relative paths rooted at `DataDir`, atomic writes, symlink write refusal, delete guarded against volume roots, reads capped at 4 MiB. |
| `filesystem.permissions.read` | `GetNamedSecurityInfoW` + `LookupAccountSidW` | Owner/Group are account names (SID string fallback). Mode is only a read-only projection of the Windows read-only attribute. |
| `filesystem.permissions.write` | `SetNamedSecurityInfoW` (owner/group) + file attributes | Partial update. Mode toggles only the read-only attribute; Owner/Group can be changed with sufficient privilege. Does not touch the DACL. |
| `filesystem.acl.read` / `.write` | `GetNamedSecurityInfoW`, `GetAclInformation`, `GetAce`, `SetEntriesInAclW`, `SetNamedSecurityInfoW` | Basic allow/deny DACL entries only. Write replaces the DACL and protects it from inheritance. See below. |
| `user.list` / `group.list` | `netapi32` `NetUserEnum`, `NetUserGetInfo`, `NetLocalGroupEnum`, `NetLocalGroupGetMembers` + SID lookup | Local machine accounts/groups only. See below. |
| `user.apply` / `group.apply` | `NetUserAdd`, `NetUserDel`, `NetUserSetInfo`, `NetLocalGroupAdd/Del`, `NetLocalGroupAddMembers/DelMembers` | Reported supported only when the current token is elevated; otherwise false with reason `administrator privileges are required`. Passwords are only passed in UTF-16 API buffers. See below. |
| `process.list` | Toolhelp snapshot, `GetProcessTimes`, `GetProcessMemoryInfo`, token owner lookup, `NtQueryInformationProcess(ProcessCommandLineInformation)` | Best effort per process: protected processes report zeros/empty user or command and fall back to the image path. State is always `running`. |
| `process.signal` | `TerminateProcess` | Only `KILL` and `TERM` (optionally prefixed with `SIG`); both terminate. Other signals return `UNSUPPORTED`. PIDs 0-4 are protected. |
| `service.list` / `service.control` / `service.sc` | Service Control Manager (`advapi32`, no `sc.exe`) | Locale-independent `EnumServicesStatusExW`. Control actions: `start`, `stop`, `restart`, `reload` (sends `SERVICE_CONTROL_PARAMCHANGE`; a service that does not accept it returns `UNSUPPORTED`). Mutations require an elevated process. Name grammar is allowlisted. |
| `network.interfaces` | `net.Interfaces` + `GetIfTable` | MAC, up, MTU, addresses and octet counters. |
| `network.routes` | `GetIpForwardTable2` | IPv4 and IPv6 routes as CIDR, gateway, interface name and metric. Layout is verified at runtime. |
| `network.apply` (+ confirm/rollback) | `netsh interface ipv4/ipv6 ...` with structured argv | See transactions below. Requires `netsh.exe` and elevation. |
| `firewall.status` / `firewall.apply` (+ confirm/rollback) | `netsh advfirewall ...` with structured argv | Requires `netsh.exe`; apply requires elevation. Only `NexPanel-<n>` rules are managed by the adapter. |
| `scheduler.list` / `scheduler.apply` / `scheduler.schtasks` | `schtasks.exe` | Requires `schtasks.exe`; apply requires elevation and only mutates `NexPanel-<ID>` tasks. |
| `package.managers` / `package.query` / `package.install` | `winget.exe`, `choco.exe`; `scoop.cmd` detected only | Install requires `AllowPackageInstall=true`. Query/install need winget or choco. scoop is reported by `PackageManagers` but never executed because it is a `.cmd` shim and would require a shell. |

`system.metrics`, `system.disks`, process, service, route and filesystem
capabilities are Win32-backed and always reported supported on Windows even if
the current token is not elevated; operations that need administrator rights
return `PERMISSION_DENIED` instead. `network.apply`, firewall and scheduler
capabilities depend on `netsh.exe` / `schtasks.exe` being present and report
the missing tool in `reason`.

## File permissions and ACLs

Windows ACLs are the authoritative access-control model. The POSIX-looking
`Mode` string is **not** a permission grant and is never derived from the
DACL; it is the same read-only projection that `os.Stat` gives on Windows
(`0444`/`0666` for files, `0555`/`0777` for directories, based on the
read-only file attribute and directory bit). `FileEntry.Mode` and `FilesystemStat` keep using the Go `os.FileMode` projection as before.

### FilesystemPermissions

`FilesystemPermissions(ctx, path)` reads the owner and primary group SIDs
with `GetNamedSecurityInfoW`, resolving each with `LookupAccountSidW`. If
account lookup fails (deleted/unknown SID) the SID string is returned.
`Mode` comes from `os.Lstat` of the path, so a final symlink is reported as
the link itself for that field; the Win32 security calls may follow a reparse
point. Missing paths return `NOT_FOUND`, unreadable/denied paths are mapped to
`PERMISSION_DENIED`, and all other native failures become
`OS_OPERATION_FAILED` with a numeric native code.

### FilesystemSetPermissions

`FilesystemSetPermissions(ctx, path, perms)` is a partial update: empty
`Mode`, `Owner` or `Group` fields are left unchanged, and all three empty is
`INVALID_ARGUMENT`.

* **Mode** accepts a 3- or 4-digit octal string without special bits
  (`0000`..`0777`). Windows has no Unix owner/group/other or execute bits, so
  the mapping is deliberately lossy and documented: if the requested mode has
  no write bit (`0222` set anywhere) the adapter sets the read-only file
  attribute; if any write bit is set it clears that attribute. Group/other and
  execute bits are not represented. Use `FilesystemACLWrite` for actual
  access control. Invalid octal or special-bit modes return
  `INVALID_ARGUMENT`.
* **Owner / Group** accept an account name (optionally `DOMAIN\name`) or a
  SID string and are applied with `SetNamedSecurityInfoW`. Changing ownership
  requires `WRITE_OWNER` or `SeTakeOwnershipPrivilege`/`SeRestorePrivilege`;
  the adapter does **not** pretend: a privileged failure is
  `PERMISSION_DENIED`. A value equal to the current owner/group is a no-op.
  Unknown accounts/SIDs return `INVALID_ARGUMENT`.
* A final symlink is refused with `PERMISSION_DENIED` for all mutations.
* This method never modifies ACL entries.

Because read-only attribute + ownership changes are real, representable
operations, `filesystem.permissions.write` is reported supported. Requested
POSIX modes beyond the read-only bit are not silently claimed to be applied:
the projection above is the only semantics and is part of the contract
documentation.

### FilesystemACLRead

`FilesystemACLRead` returns the file's basic DACL (allow/deny ACEs) in DACL
order:

* `Principal` is the account name from `LookupAccountSidW`, or the SID string
  when lookup fails;
* `Type` is `allow` or `deny`;
* `Inherited` reflects `INHERITED_ACE`;
* `Permissions` is a documented ACCESS_MASK rendering: a simple icacls-style
  token (`F` full, `M` modify, `RX` read+execute, `R` read, `W` write, `D`
  delete, `N` no access), a comma-separated list of specific tokens (`DE`,
  `RC`, `WDAC`, `WO`, `S`, `AS`, `RD`, `WD`, `AD`, `REA`, `WEA`, `X`, `DC`,
  `RA`, `WA`, `GA`, `GR`, `GW`, `GE`) in that fixed order, or `0xXXXXXXXX`
  (raw ACCESS_MASK) if any other bit is present. The parser accepts all of
  these forms case-insensitively.

Only basic `ACCESS_ALLOWED_ACE` and `ACCESS_DENIED_ACE` entries are returned;
object ACEs (with GUIDs), callback ACEs, audit ACEs and mandatory-label ACEs
are skipped and this is documented. A NULL DACL (unrestricted) is represented
as `{"principal":"S-1-1-0","type":"allow","permissions":"F"}`; an empty DACL
returns an empty slice. No SACL/audit information is exposed.

### FilesystemACLWrite

`FilesystemACLWrite(ctx, path, entries)` replaces the object's DACL:

1. Every entry is validated before any native call: at most 256 entries;
   `Principal` non-empty, ≤256 bytes, trimmed, no control characters and no
   quotes; `Type` exactly `allow` or `deny`; `Permissions` accepted by the
   token/hex parser above. `Inherited` is advisory on write and is ignored
   (Windows computes inheritance, so all supplied entries become explicit).
2. Every principal is resolved to a SID (account name or SID string) before
   any change, so an unknown account/SID fails with `INVALID_ARGUMENT` and
   leaves the DACL untouched.
3. `SetEntriesInAclW` builds an explicit ACL with `GRANT_ACCESS` /
   `DENY_ACCESS`, `NO_INHERITANCE` and SID trustees; `SetNamedSecurityInfoW`
   installs it with `DACL_SECURITY_INFORMATION |
   PROTECTED_DACL_SECURITY_INFORMATION`.

Explicit semantics: supplied entries appear in the supplied order (place deny
entries before allow entries), have no `OI`/`CI`/`IO` inheritance flags, and
the parent's inheritable ACEs are not merged because the DACL is protected.
Windows may merge duplicate explicit entries for the same trustee. An empty
list writes a valid empty DACL (deny all; the owner can still restore it via
`WRITE_DAC`). A final symlink is refused. The operation needs `WRITE_DAC`
(owner or administrator); insufficient rights return `PERMISSION_DENIED`.
There is no best-effort rollback: `SetEntriesInAclW` builds the ACL before
`SetNamedSecurityInfoW` swaps it in, so a build failure changes nothing and a
failed install leaves the previous DACL.

### Capability truth values and limitations

On Windows the security APIs are part of advapi32/ntdll, so all four keys are
reported supported: `filesystem.permissions.read`, `filesystem.permissions.write`,
`filesystem.acl.read`, `filesystem.acl.write`. Whether a *particular* write
succeeds still depends on the caller's privileges (read-only/owner changes and
DACL replacement) and is reported per call with `PERMISSION_DENIED` rather
than by hiding the capability.

Limitations: no inheritance flags (`OI`/`CI`/`IO`/`NP`) are representable in
`ACLEntry`, so write uses explicit non-inheriting ACEs and read only exposes
the boolean `Inherited`; object ACEs are skipped; SACL/audit is not exposed;
Mode is a lossy read-only projection and does not map POSIX bits. As with the
other filesystem methods, ACLs on symlink paths are resolved by the Win32
security APIs and ACL mutation refuses a final symlink.

## Local accounts and groups

All account operations use `netapi32` DLL entry points directly (no
`net.exe`, `cmd.exe` or PowerShell). The server name is NULL, so every call
targets the local machine only. Passwords and usernames never appear in an
argv or in logs; passwords are converted to UTF-16 buffers only for
`NetUserAdd` / `NetUserSetInfo`.

### Users

`Users` enumerates local SAM accounts with `NetUserEnum` level 1 and
`FILTER_NORMAL_ACCOUNT`:

* `Username` is the SAM account name.
* `UID` is the account SID string (`LookupAccountName`/`LookupSID`, then
  `ConvertSidToStringSid`).
* `GID` is the primary group derived from `USER_INFO_4.primary_group_id`
  (the last SID sub-authority is replaced and resolved with
  `LookupAccountSid`). It is empty when the primary group cannot be resolved
  or read. Windows does not use a POSIX primary group for local access
  checks; explicit membership is in `Groups`.
* `Home` is `usri1_home_dir` (the value is stored only; the directory is
  never created or deleted).
* `Shell` is always empty because Windows local accounts have no login shell
  field. Setting `Shell` on create/update returns `UNSUPPORTED`.
* `Disabled` reflects `UF_ACCOUNTDISABLE`.
* `Groups` is the sorted list of local groups whose SID member list contains
  the account (built from `NetLocalGroupEnum` + `NetLocalGroupGetMembers`
  level 0).
* `System` is a heuristic for built-in accounts: well-known system SIDs
  (`S-1-5-18/19/20`) and local SAM RIDs 500-504. It is a safety marker, not an
  authorization decision.

Accounts are sorted case-insensitively by username; group names are sorted
case-insensitively.

### Groups

`Groups` enumerates local groups with `NetLocalGroupEnum` level 0 and reads
members with `NetLocalGroupGetMembers` level 0 (SIDs). `GID` is the group SID
string; `Members` are account names resolved from member SIDs, falling back to
SID strings when account lookup fails. `System` is true for built-in groups
(`S-1-5-32-*`) and local SAM groups with RID below 1000. Members and groups
are sorted case-insensitively. A group deleted between enumeration calls is
skipped.

Enumeration requires only ordinary read access in normal configurations; an
access-denied result is returned as `PERMISSION_DENIED`, and an empty local
database returns an empty slice without error.

### UserApply

`UserApply` validates the change before any API call. Changes are normalized
by action; unsupported/invalid fields are rejected with `UNSUPPORTED` or
`INVALID_ARGUMENT` rather than ignored. The adapter requires an elevated
administrator token (otherwise `PERMISSION_DENIED`).

* **create** — `Username` (1-20 characters, Windows forbidden characters and
  no control characters), `Password` (required, no control characters, never
  echoed in errors), optional `Home` mapped to `usri1_home_dir`, optional
  `Groups` (existing local groups added after creation with `NetLocalGroup`
  membership calls). If adding a group fails, the newly created account is
  deleted best-effort and the error is returned. `UID`, `GID`, `System`,
  `Shell` and `RemoveHome` are rejected (Windows assigns SIDs; local primary
  groups are not settable; no shell; no home-directory creation/removal).
* **update** — supports `Home` (`NetUserSetInfo` level 1004) only, which
  must be non-empty. `Password` is only accepted by create and set_password
  (matching the Linux adapter); group changes use `add_group`/`remove_group`;
  `UID`/`GID`/`Shell` are unsupported on Windows. There is no multi-field
  update.
* **delete** — `NetUserDel`. Built-in/system users (by SID heuristic) are
  refused with `PERMISSION_DENIED`. `RemoveHome=true` is `UNSUPPORTED`
  (delete files through the filesystem capability).
* **set_password** — `NetUserSetInfo` level 1003 (`USER_INFO_1003`); no old
  password is needed when run elevated. Local password-policy failures are
  mapped to `INVALID_ARGUMENT` with a fixed message, never the password.
* **add_group / remove_group** — requires `Groups` (one or more local group
  names). Every group is checked with `NetLocalGroupGetInfo` first; the
  target account is resolved to a SID. Membership is changed with
  `NetLocalGroupAddMembers` / `NetLocalGroupDelMembers` level 0 (SID).
  Earlier changes are reversed best-effort if a later group fails; removing
  the built-in Administrator from Administrators is refused.
* **lock / unlock** — reads current flags (`NetUserGetInfo` level 1), then
  sets/clears `UF_ACCOUNTDISABLE` with `NetUserSetInfo` level 1002. Locking a
  built-in/system account is refused; unlocking remains allowed. An
  already-locked/unlocked account is a no-op.

### GroupApply

Also requires an elevated administrator token and validates everything first.

* **create** — `Name` required; `GID` and `System=true` are rejected because
  Windows assigns group SIDs and built-in groups cannot be created; uses
  `NetLocalGroupAdd` level 0.
* **delete** — `Name` or `GID` (SID resolved to a name via `LookupAccountSid`)
  identifies the group. Built-in/system groups (`S-1-5-32-*` or local RID
  < 1000) are refused with `PERMISSION_DENIED`; uses `NetLocalGroupDel`.
* **add_member / remove_member** — `Member` accepts an account name
  (optionally `DOMAIN\name`) or SID string; it is resolved to a SID before
  the call. Uses `NetLocalGroupAddMembers` / `NetLocalGroupDelMembers` level 0
  (SID), so no domain-qualified name string is assembled. Removing the
  built-in Administrator from Administrators is refused.

Errors are structured: `PERMISSION_DENIED` (elevation/ACL), `NOT_FOUND`
(user/group/member missing), `CONFLICT` (already exists / already member),
`INVALID_ARGUMENT` (bad name/SID/password policy), and
`OS_OPERATION_FAILED` with a numeric NetAPI status for other failures. Raw
Win32 messages and passwords are never returned.

The guards are heuristics based on SIDs (built-in Administrator RID 500,
system SIDs, built-in group SIDs) and are not a security boundary; the core
approval/audit layer remains authoritative.

## Network apply / confirm / rollback

`NetworkApply` validates the plan (`NetworkPlan`) before touching the host:

* interface: non-empty, <= 256 bytes, no control characters, quotes or `=`;
* addresses: <= 64 unique CIDRs, canonicalized;
* gateway: a bare IP address;
* DNS: <= 16 unique bare IP addresses;
* MTU: 0 or 68..65535; comment: <= 256 bytes without control characters.

It snapshots the interface's addresses, gateways, DNS servers and MTU with
`GetAdaptersAddresses` (link-local/APIPA addresses excluded), applies the plan
with `netsh interface ipv4|ipv6` commands (`set/add/delete address`,
`set/add dns`/`dnsservers`, `set subinterface mtu`, `add/delete route` for
gateways that have no address), and returns an operation id. Applying an
address list replaces the addresses of each family present in the plan;
families not present are left untouched. DNS is replaced per family present.
MTU is applied to both IPv4 and IPv6. The gateway is applied with the IPv4
primary address when applicable, otherwise as a default route.

The change is **temporary until confirmed**: a timer (default 2 minutes,
`Options.NetworkRollbackTimeout`) restores the snapshot if
`NetworkConfirm(operationID)` is not called. `NetworkRollback(operationID)`
restores immediately. On an apply failure the adapter attempts to restore the
snapshot before returning the failure; if that restore also fails the error is
`OS_OPERATION_FAILED` with native code `rollback_incomplete`. Pending
operations and their snapshots are stored in
`<DataDir>/osadapter-windows/network/*.json` (0600) so a restart reloads the
timers. If persistence fails the in-memory timer still protects the live
change.

## Firewall apply / confirm / rollback

`FirewallApply` validates rules (action `allow`/`deny`/`accept`/`drop`/
`block`/`reject`; protocol `tcp`, `udp`, `icmp`/`icmpv4`, `icmpv6`, `any`;
port `N` or `A-B` for tcp/udp only; source `any`, IP or CIDR; comment limited
to `[A-Za-z0-9 .,_:()/#+@-]` and <= 255 bytes; at most 128 rules). Rules are
named deterministically `NexPanel-1`, `NexPanel-2`, ... in input order.
The previous managed rule set is snapshotted from memory/DataDir. Any
`NexPanel-` rule the adapter does not track causes `CONFLICT` rather than
being silently overwritten. The adapter deletes the previous managed rules,
adds the new set, returns an operation id and arms the auto-rollback timer
(default 2 minutes, `Options.FirewallRollbackTimeout`). Confirm commits the
set; rollback restores the previous set. Committed managed rules are stored in
`<DataDir>/osadapter-windows/firewall-state.json`; pending operations in
`<DataDir>/osadapter-windows/firewall/*.json`.

`FirewallStatus` reports the firewall profile ON/OFF state (netsh labels are
localized; only the ON/OFF tokens are parsed) and the managed `NexPanel-`
rules discovered with `show rule name=all` (output bounded to 256 KiB; rule
detail comes from the adapter's tracked state when the name matches).

## Scheduler

`SchedulerList` parses `schtasks.exe /Query /FO CSV /V`. English headers are
mapped by name; when headers are localized the fixed verbose column positions
are used; a 3-column `/FO CSV /NH` row set is also accepted. `Status`/
`Scheduled Task State` equal to `Disabled` sets `Enabled=false`; localized
state words are not translated. The schedule is normalized to `@daily
HH:MM`, `@weekly DAY HH:MM`, `@every 1h`, etc. where possible.

`SchedulerApply` manages only tasks named `NexPanel-<ID>` (the input `ID`
must match `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`). The task name is validated (<=
255 bytes, no control characters) and the command is restricted to <= 1024
bytes with no control characters/newlines. The command string is passed as a
single `/TR` argument and is intentionally the command Task Scheduler will
run; it is not shell-interpreted by the adapter. Supported schedules:

* `@hourly` / `hourly`;
* `@daily [HH:MM]` / `daily [HH:MM]` (default 00:00);
* `@weekly [DAY[,DAY...]] [HH:MM]` / `weekly ...` (default SUN 00:00);
* `@every <duration>` where the duration is a whole number of minutes, hours
  or days representable by schtasks (`1m..1439m`, `1h..23h`, `1d..365d`).

Cron expressions are rejected with an explicit message. Tasks are created
with `/RU SYSTEM /F`, so they run without an interactive logon; this requires
elevation. `Enabled=false` disables the task with `/Change /DISABLE`. A task
with **both** an empty schedule and an empty command is deleted (`/Query`
first, then `/Delete /F`); deleting a missing task returns `NOT_FOUND`. Other
system tasks are never modified.

## Package managers

Detection searches the fixed tool directories. Query/install use winget
first, then choco; `scoop.cmd` is reported by `PackageManagers` but never
executed. winget output is parsed by locating the exact package id token and
taking the following version column; choco uses `--limit-output`
(`name|version`). A recognised "no installed package found" result is
reported as status `not-installed`, not as an error. Installation is gated by
`AllowPackageInstall` and uses fixed argv with `--accept-*` flags (winget) or
`-y --no-progress --limit-output` (choco). The package-name grammar is
`[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}`. Limitation: winget can fail when the
panel runs as a service under SYSTEM; choco is the reliable service-context
option. scoop would require a shell, which this adapter never invokes.

## State files and security

Under `<DataDir>/osadapter-windows/`:

* `network/*.json` — pending network operation (plan + previous snapshot +
  deadline);
* `firewall/*.json` — pending firewall operation (previous + applied rules +
  deadline);
* `firewall-state.json` — committed managed firewall rules.

Files are written atomically (temp file, fsync, rename) with mode 0600 and
directory mode 0700. Operation ids are validated before being used in file
names. Files are strictly adapter state, never user commands.

External tools called: `netsh.exe`, `schtasks.exe`, `winget.exe`, `choco.exe`.
Each is invoked with explicit argv from internal allowlists. User-controlled
values are validated/canonicalized (interface name, IPs/CIDRs, MTU, ports,
source, comment, task id/name/command, package name) and never become shell
text. `sc.exe`, `tasklist`, `taskkill`, `route.exe`, `net.exe`, PowerShell and
`cmd.exe` are deliberately not used. `process.signal` checks the signal
allowlist before opening a handle; `service.control` validates the action
name.

Local account/group operations call `netapi32` DLL functions directly
(`NetUser*`, `NetLocalGroup*`) with UTF-16 buffers, not `net.exe`. Account
names, group names, SIDs, home paths and passwords are validated before any
call; passwords are never included in an error message, argv, or log, and are
transmitted only as UTF-16 API buffers. Passwords are not persisted by the
adapter.

## Known limitations

* Real Windows execution is not available in this build environment; the
  package is cross-compiled and its pure parsers/validators are unit tested on
  the host. Win32 integrations (SCM, IP Helper, firewall state, netsh syntax)
  still need target Windows Server integration testing per architecture
  section 17.5.
* Filesystem list/stat entries still leave FileEntry.Owner/Group empty (ACLs are exposed through the dedicated permission/ACL methods, not mapped into POSIX modes).
* No load average; disk/network counters are 32-bit; process state is always
  `running`; graceful termination does not exist for `TERM`.
* `net.Interfaces` names must match the adapter FriendlyName for network
  transactions; interfaces renamed through unusual mechanisms may not match.
* `service.control` and `scheduler.apply` require an elevated process; a
  non-elevated token receives `PERMISSION_DENIED`. Network apply requires
  elevation; firewall apply requires elevation.
* `netsh`/`schtasks` output is partially localized; parsers fall back to
  fixed column positions and ON/OFF tokens. A language that changes numeric
  column order or time formatting may degrade list details (never mutation
  safety).
* If the DataDir state file is lost while `NexPanel-` firewall rules or
  `NexPanel-` scheduled tasks exist, firewall apply reports `CONFLICT` for
  names it would overwrite; scheduler apply recreates only tasks it is asked
  to create and never touches other tasks.
* Command output is capped at 256 KiB. `schtasks /Query /FO CSV /V` on a host
  with a very large task list or `netsh ... show rule name=all` with many
  firewall rules can therefore be truncated; the list call returns the rows
  that fit. Firewall mutation independently verifies names it would overwrite.
* On timeout only the direct child process is killed; a package installer
  spawned by winget/choco may continue in the background (choco should be
  preferred in service context).
* IPv6 gateways must be bare addresses (no `%zone` syntax); the interface is
  supplied separately to netsh. Link-local IPv6 gateways work through the
  interface-scoped route command.
* Account management is local-machine only (server name NULL); domain
  controllers, remote computers, password expiry/history and logon-hour
  policy are not managed. `Shell` has no Windows equivalent; `UID`/`GID` are
  not settable; `Home` is stored as `usri1_home_dir` only and no directory is
  created or deleted; groups on create are added without transactional
  rollback guarantees beyond best effort.
* Built-in account/group protection is SID-based and deliberately refuses
  deleting/locking built-in users (RID 500-504) and deleting built-in groups;
  it cannot know every organizational policy.
* `user.apply`/`group.apply` capabilities are reported false when the current
  process token is not elevated. `user.list`/`group.list` remain supported
  when netapi32 is available but may still fail with `PERMISSION_DENIED` on a
  hardened machine.
* 32-bit Windows is not supported (structure layout constants assume 64-bit).

## Build and test

```sh
/home/agent/go/bin/gofmt -l internal/osadapter/windows
/home/agent/go/bin/go test -count=1 ./internal/osadapter/windows   # pure parsers on host
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go build ./internal/osadapter/windows
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go vet ./internal/osadapter/windows
GOOS=windows GOARCH=amd64 /home/agent/go/bin/go test -c -o /tmp/osadapter-windows.test ./internal/osadapter/windows
```

`parse.go` and `parse_test.go` have no build tag and contain all pure parsers,
validators, layout checks and CSV/schedule/package-output parsers, so they run
on any host. `windows_test.go` is `//go:build windows` and exercises adapter
construction, capability reporting and argument validation.

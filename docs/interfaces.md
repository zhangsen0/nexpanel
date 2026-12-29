# NexPanel Frozen Interfaces (v1)

This document is the implementation companion to `architecture.md`. Any
incompatible change requires a new ADR and a version bump.

## 1. Plugin manifest

Implemented by `internal/plugin/manifest`. JSON fields are strict
(`DisallowUnknownFields`). Required fields: `schema_version`, `id`, `name`,
`version`, `description`, `vendor`, `api_version`, `min_core_version`,
`platforms`, `entrypoints`.

* `id`: lower-case reverse-domain identifier, 2..128 chars. `core.` is reserved
  for official plugins and is accepted only from the trusted official market
  source; the core binary embeds no plugin implementation. Missing official core
  plugins are auto-installed at the latest stable version from that source
  during setup/first start (one-time per plugin ID).
* `version` and `min_core_version`: SemVer.
* `platforms`: subset of `linux/amd64`, `linux/arm64`, `windows/amd64`.
* `entrypoints`: name -> NVM function name. `api` is the optional dispatcher.
* `ui.navigation` is either an official `group_id` or a self-owned
  `plugin.<plugin_id>` group. At most two levels. Items need unique id/route/order,
  a whitelisted icon and relative route ids. All required capabilities must be
  declared by the plugin.
* Limits are clamped to 4 MiB, 1,000,000 fuel, 5 seconds and 1 MiB output.

## 2. NVM format

Implemented by `internal/plugin/nvm`. Encoding is big-endian:

```
magic "NVM1" | u16 version=1 | u16 flags=0
string name
u32 const_count | value*
u32 function_count | function*
u32 export_count | (string name, u16 function_index)*
u32 source_count | (u16 func, u32 pc, string file, u32 line)*
```

`string = u16 length + bytes`. A `value` is `u8 kind` followed by:
kind 0 null; 1 false; 2 true; 3 `i64`; 4 `string`; 5 `u32 byte length + bytes`;
6 list (`u32 count + value*`); 7 map (`u32 count + (string key, value)*`).
Top-level constants may use all kinds; list/map constants make immutable copies
when loaded.

Functions: `string name | u16 argc | u16 locals | u32 code_len | code`.
Locals include the arguments in slots `0..argc-1`.

Opcodes (defined in `internal/plugin/nvm/format.go`):

| op | encoding | stack effect |
|---|---|---|
| 0x00 NOP | | |
| 0x01 NULL | | push null |
| 0x02 BOOL | u8 | push bool |
| 0x03 I64 | i64 | push int |
| 0x04 STR | u32 const index | push string |
| 0x05 BYTES | u32 const index | push bytes |
| 0x06 LOAD_LOCAL | u16 slot | push local |
| 0x07 STORE_LOCAL | u16 slot | pop -> local |
| 0x08 POP | | pop |
| 0x09 DUP | | duplicate top |
| 0x10 ADD / 0x11 SUB / 0x12 MUL / 0x13 DIV / 0x14 MOD | | pop 2, push 1 |
| 0x15 CONCAT | | pop 2, push concatenation |
| 0x16 NEG | | pop int, push negated int |
| 0x20 EQ / 0x21 NE / 0x22 LT / 0x23 LE / 0x24 GT / 0x25 GE | | pop 2, push bool |
| 0x26 NOT | | pop, push bool |
| 0x30 LIST_NEW | u32 n | pop n, push list |
| 0x31 MAP_NEW | u32 n | pop n key/value pairs, push map |
| 0x32 INDEX | | pop key, obj; push element |
| 0x33 SET_INDEX | | pop value, key, obj; set and push obj |
| 0x34 LEN | | pop obj; push int length |
| 0x40 JUMP | u32 absolute pc | |
| 0x41 JUMP_IF_FALSE | u32 absolute pc | pop bool |
| 0x42 JUMP_IF_TRUE | u32 absolute pc | pop bool |
| 0x43 CALL | u16 function index | call */
| 0x44 CALL_HOST | u16 string const index, u16 argc | core bridge |
| 0x45 RET | | pop return value |
| 0x46 THROW | | pop message, raise |

Verifier rules: magic/version, bounds and indices, jump targets land on an
instruction boundary, local/function index bounds, code ends with RET, limited
call depth, stack depth <= 256, total code <= module limit. The interpreter
reports stable plugin VM error codes from `internal/errs`.

## 3. Host API bridge

`internal/hostapi.Bridge` is the only interface visible to NVM. The NVM host
call names are:

```
panel.core.invoke(capability, operation, args)
panel.storage.get(namespace, key)
panel.storage.put(namespace, key, value)
panel.storage.delete(namespace, key)
panel.jobs.enqueue(handler, args, schedule)
panel.events.publish(topic, payload)
panel.logs.write(level, message, fields)
panel.http.request(profile, request)
```

The core injects `plugin_id`, `plugin_version`, `user_id`, role, request id,
approval snapshot and permission snapshot. A plugin-visible namespace is always
rewritten to `plugin.<plugin_id>.<namespace>`; arbitrary namespace prefixes are
rejected at the bridge. Host calls re-check the current user and plugin
approval on every invocation.

Capability operations are deliberately structured:

| capability | operations and arguments |
|---|---|
| system.info.read | `identity` |
| system.capabilities.read | `list {}` |
| system.metrics.read | `metrics {}` |
| system.disk.read | `list {}` |
| system.process.read | `list {query,limit}` |
| system.process.signal | `signal {pid,signal}` |
| system.service.read | `list {}` |
| system.service.control | `control {name,action}` |
| system.network.read | `interfaces {}`, `routes {}` |
| system.network.apply | `apply {plan}`, `confirm {operation_id}`, `rollback {operation_id}` (transaction + confirmation) |
| system.firewall.read | `status {}` |
| system.firewall.apply | `apply {rules}`, `confirm {operation_id}`, `rollback {operation_id}` (transaction + confirmation) |
| system.scheduler.read | `list {}` |
| system.scheduler.apply | `apply {task}` |
| package.query | `query {name}`, `managers {}` (omitted operation defaults to `query`) |
| package.install | `install {name}` |
| filesystem.list | `list {path}` |
| filesystem.stat | `stat {path}` |
| filesystem.read | `read {path,offset,length}` |
| filesystem.write | `write {path,mode,data_base64}` (bounded) |
| filesystem.mkdir | `mkdir {path,mode}` |
| filesystem.delete | `delete {path,recursive}` |
| filesystem.rename | `rename {old_path,new_path}` |
| filesystem.permissions.read | `read {path}` |
| filesystem.permissions.write | `write {path,mode?,owner?,group?}` (high risk, confirmation; at least one field) |
| filesystem.acl.read | `read {path}` |
| filesystem.acl.write | `write {path,entries}` (high risk, confirmation) |
| container.runtime | `status`, `list`, `inspect`, `logs`, `images`, `volumes`, `networks`, `start`, `stop`, `restart`, `kill`, `remove`, `image_pull`, `image_remove`, `volume_create`, `volume_remove`, `network_create`, `network_remove`, `create`, `run` |
| database.client | `engines`, `databases`, `tables`, `users`, `execute` |
| system.account.read | `users`, `groups` |
| system.account.write | `user_apply {change}`, `group_apply {change}` |
| filesystem.stream | `open_read`, `read`, `open_write`, `write`, `close` |
| filesystem.archive | `create`, `extract` |
| filesystem.copy | `copy` |
| filesystem.hash | `hash` |
| filesystem.transfer | `create_download`, `create_upload` |
| tasks.read | `list {}`, `get {id}`, `logs {id,offset,limit}` |
| tasks.cancel | `cancel {id}` |
| market.read | `sources {}`, `plugins {}`, `status {}` |
| market.manage | `add_source {source}`, `remove_source {id}` |
| market.refresh | `refresh {source_id?}` |
| plugin.install | `install {plugin_id,version?,approve_capabilities?}` |
| plugin.update | `update {plugin_id,version?}`, `rollback {plugin_id}` |
| plugin.read | `list {}`, `get {id}` |
| update.read | `check {}` |
| update.apply | `apply {version}` |

Network and firewall changes are transactional. `apply` snapshots the prior
interface/route or firewall rule state and returns an opaque `operation_id`
while the change is pending. `confirm {operation_id}` commits and discards the
snapshot; `rollback {operation_id}` restores it. Confirm or rollback of an
unknown, expired, already-confirmed or already-rolled-back id returns
`NOT_FOUND`; a missing or blank `operation_id`, an unknown operation name and
a malformed payload return `INVALID_ARGUMENT`. If a pending network or firewall
change is not confirmed before its rollback deadline, the adapter restores its
snapshot automatically (the default is 120 seconds on Linux and 2 minutes on
Windows, configurable through adapter options). The core provides the
approval/audit boundary and confirm/rollback calls; it does not run an
automatic connectivity probe. Every operation re-checks the current user's
capability and the plugin's approved capabilities.

Filesystem capabilities additionally require an administrator-approved root
list. The default root list is empty for third-party plugins; the installed
`core.file-manager` plugin gets a configured root (default `/` on Linux).
Paths are cleaned and checked after symlink resolution.

Permission and ACL reads return the portable `FilePermissions` (`mode`,
`owner`, `group`) and `ACLEntry` list. Permission writes update `mode`,
`owner` and/or `group` (at least one field is required); ACL writes replace the
entry list, where each entry carries `principal`, `type`, `permissions` and
`inherited`. On Linux permissions map to POSIX mode/owner/group and ACLs use
`getfacl`/`setfacl` when available; on Windows the ACL is authoritative, `mode`
is a best-effort projection, and entries use native account names or SIDs with
allow/deny and inherited flags. Permission and ACL writes are high risk and
require explicit confirmation. Adapters that cannot apply a change return
`UNSUPPORTED`; unknown paths return `NOT_FOUND`. All of these capabilities use
the same approved-root and symlink-resolved path normalization as the other
filesystem capabilities.

### Plugin-provided capabilities

The `container.*`, `database.*`, `system.user.*`, `system.group.*` and
`backup.*` capabilities in the schema are marked `"provider": true`: their
implementations are official market service plugins, not core switch cases. The
core implements only the low-level `container.runtime`, `database.client`,
`system.account.*` and `filesystem.*` primitives listed above.

A provider plugin declares `provides` entries (capability, SemVer, entrypoint
and an explicit operation whitelist) and consumes core primitives through its
own approved `capabilities`. A consumer plugin lists a provided capability in
`capabilities` (for administrator approval) and in `requires` (minimum
capability version). The provider router enforces the operation whitelist,
checks provider state/uniqueness and recursion depth, and invokes the
provider with `{capability, operation, args}`. Provider-internal Host API calls
use the provider's approved capabilities as service authority while retaining
the original user for audit. The consumer's approved file roots are preserved
through `FileRootsPluginID`, so a service plugin cannot widen the path scope of
the plugin that called it.

The official providers are `core.container-service`, `core.database-service`,
`core.user-service` and `core.backup-service`; they have no UI and are
installed/updated independently from the official plugin market (the core
binary embeds no plugins). `filesystem.transfer`/`backup.transfer` create short-lived signed
bearer URLs served by `GET|PUT /api/v1/transfers/{token}` outside session
authentication; tokens are redacted from access logs, upload tokens are
one-time and size-limited. See [service-providers.md](service-providers.md) for
the complete contract and operation table. The sandboxed plugin iframe cannot
fetch these URLs directly (`connect-src 'none'`); a plugin UI must use the
Shell bridge or a top-level browser navigation when a transfer URL is needed.

## 4. OS Adapter

`internal/osadapter.Adapter` is implemented by Linux (`internal/osadapter/linux`),
Windows (`internal/osadapter/windows`) and a deterministic Mock
(`internal/osadapter/mock`). Every operation has a capability entry in
`CapabilityReport`. Missing tools return `UNSUPPORTED` with a human-readable
reason. The adapter layer never accepts shell strings: external commands use
an internal allowlist, explicit argv and `exec.CommandContext` with timeout and
bounded output.

The contract also exposes the transactional and scheduler operations:

```text
NetworkApply(ctx, plan) -> (operation_id, error)
NetworkConfirm(ctx, operation_id) -> error
NetworkRollback(ctx, operation_id) -> error
FirewallApply(ctx, ruleset) -> (operation_id, error)
FirewallConfirm(ctx, operation_id) -> error
FirewallRollback(ctx, operation_id) -> error
SchedulerList(ctx) -> []ScheduledTask
SchedulerApply(ctx, task) -> error
FilesystemPermissions(ctx, path) -> (FilePermissions, error)
FilesystemSetPermissions(ctx, path, perms) -> error
FilesystemACLRead(ctx, path) -> ([]ACLEntry, error)
FilesystemACLWrite(ctx, path, entries) -> error
Users(ctx) -> ([]UserInfo, error)
Groups(ctx) -> ([]GroupInfo, error)
UserApply(ctx, change) -> error
GroupApply(ctx, change) -> error
```

`NetworkApply` captures the prior interface and route state and registers a
pending operation under the returned deterministic `operation_id`;
`NetworkConfirm` commits the change and drops the pending entry;
`NetworkRollback` restores the snapshot and drops the entry.
`FirewallApply`, `FirewallConfirm` and `FirewallRollback` apply the same
semantics to the firewall enabled status and rule set. Confirm or rollback of
an unknown, expired, already-confirmed or already-rolled-back operation id
returns `NOT_FOUND`. Adapters that cannot guarantee probe/rollback report
`UNSUPPORTED` for these mutations instead of pretending to change the host;
the mock adapter implements the full lifecycle deterministically for tests and
the SDK development host.

`FilesystemPermissions`/`FilesystemSetPermissions` expose POSIX mode, owner
and group on Linux and a best-effort projection on Windows, where the ACL is
authoritative. `FilesystemACLRead`/`FilesystemACLWrite` expose portable
`ACLEntry` records: Linux maps them to `getfacl`/`setfacl` (basic POSIX
entries and named user/group entries, no deny entries), while Windows uses
native allow/deny ACEs with inherited flags and account names or SIDs. The
mock adapter keeps deterministic in-memory permission and ACL state keyed by
canonical virtual path, seeded from its filesystem entries and overridable
through these methods.

`Users`/`Groups` list local accounts and local groups; `UserApply`/`GroupApply`
perform structured create/update/delete/password/group-membership/lock actions.
Linux reads the root-confined account files and invokes fixed-argv shadow
utilities; Windows uses Win32 netapi32 APIs for local accounts and groups.
Passwords are passed through stdin or Win32 buffers, never argv, logs or error
text, and root/Administrator/UID-0/critical-group guards apply. These methods
back the low-level `system.account.read`/`system.account.write` capabilities
consumed by the official `core.user-service` provider plugin.

## 5. Storage

Data directory layout follows architecture section 11.1. The store is exposed
through `internal/storage`:

```go
Open(dir, Options) (*Store, error)
Get(ns, key string) (json.RawMessage, bool, error)
Put(ns, key string, value any) error
Delete(ns, key string) error
Batch(ns string, ops []Op) error
List(ns, prefix string) ([]Item, error)
Close() error
ReadOnly() bool
```

`state.wal` records are `u32 length | u64 seq | u8 type | payload | u32 crc32`
where CRC covers seq, type and payload. Type 1 is a put batch, type 2 is a
delete batch. JSON payload: `{"ops":[{"type":"put","ns":"...","key":"...",
"value":...}]}`. An incomplete final record is truncated; a corrupt middle
record sets read-only recovery mode and returns `STORAGE_CORRUPTED`. Snapshots
are written to `snapshot.dat.tmp`, fsynced and renamed to `snapshot.dat`.

## 6. Jobs and events

Jobs are persisted in namespace `core.jobs` with the fields shown in
architecture section 11.3. The queue is bounded (default capacity 128), global
workers default to 2, per-plugin workers default to 1. Cancellation propagates
through `context.Context`. Logs are stored separately per job and read in
bounded pages. SSE uses `text/event-stream` with `event`, `data` JSON and
`id` fields; supported events are `ready`, `job`, `notification` and `audit`.

## 7. HTTP API

Base path `/api/v1`. Every response includes `request_id`; success is
`{"ok":true,"data":...,"request_id":"..."}` and failure is
`{"ok":false,"error":{"code":"...","message":"...","retryable":false},
"request_id":"..."}`. Request bodies are limited to 4 MiB. File upload uses
`/api/v1/plugins/core.file-manager/invoke/upload` with a streaming multipart
endpoint handled by the core (not buffered).

Authentication uses the `np_session` HttpOnly, SameSite=Strict cookie. HTTPS
sets `Secure`. The session endpoint returns a CSRF token; all non-GET/HEAD
requests require `X-CSRF-Token`. Login is rate limited per source identity.
The first administrator is created only through the CLI (`nexpanel user
create`) or a one-time bootstrap token from `paneld --bootstrap-token-file`.

SSE endpoint `GET /api/v1/events/stream` requires an authenticated session.

## 8. Signatures and market

Canonical JSON is UTF-8 JSON with object keys sorted recursively, no
insignificant whitespace, and HTML characters left intact. Signatures are
Ed25519 over canonical JSON bytes, base64 (standard, padded) in files:

* `signatures/index.json.sig` signs `index.json`.
* `signatures/plugins/<plugin-id>/<version>.json.sig` signs the parsed plugin
  record as stored in `plugins/<plugin-id>.json`.
* Package signatures sign canonical JSON
  `{"id":"...","version":"...","sha256":"<lowercase hex>"}`. The `.sig` asset
  is referenced by `signature_url`.

Trust is configured per source with `trust_key_id` and a base64 public key or
a built-in key id. Unknown keys and changed keys are rejected unless an owner
explicitly replaces the trust configuration with a new key and audit reason.
Hash-only verification is never sufficient for installation.

Market `index.json` only lists plugin records; `plugins/<id>.json` lists
versions. `ref` must be a branch, tag or full commit. GitHub raw URLs are
derived from `repo_url`, `ref` and `index_path`; release URLs are used as
given. Download candidates are `prefix + original_url` for each enabled proxy
in priority order, followed by the original URL when direct fallback is
enabled. HTTPS only, redirects revalidated, private/loopback/metadata IPs
rejected unless configured as trusted.

## 9. UI ABI

The Shell embeds `/static/panel.css`, `/static/panel.js` and the built-in Web
Components. Plugin pages run in iframes with `sandbox="allow-scripts"`; the
Shell sends a per-frame random nonce via `postMessage` and accepts only
`protocol:1` structured `plugin.invoke` messages from the registered iframe's
`contentWindow`. Plugin pages never receive cookies or CSRF tokens. UI API
version is `1`; navigation data is served by `GET /api/v1/navigation` already
filtered by user capabilities.

## 10. Update and rollback

Update metadata is signed with the same canonical JSON rules using an
`update` trust key. Artifacts are downloaded to `updates/staging/`, streamed
through SHA-256, verified, executed with `--self-test`, and kept under
`updates/rollback/<version>/`. Replacement is a same-filesystem rename. A
failed post-restart health check restores the saved binary. Concurrent update
tasks are rejected with `CONFLICT`.

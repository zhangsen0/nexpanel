# Plugin-Provided System Services

This document defines the provider framework used by official service plugins
to expose system capabilities to other plugins. The core keeps the native
primitives and the authorization/audit boundary; high-level system domains are
implemented by market-distributed service plugins and consumed through the same
Host API.

## Manifest

A provider plugin declares exported capabilities:

```json
{
  "entrypoints": {"provide": "provide"},
  "capabilities": ["container.runtime"],
  "provides": [
    {"capability": "container.read", "version": "1.0.0", "entrypoint": "provide", "operations": ["status", "list", "inspect", "logs", "images", "volumes", "networks"]},
    {"capability": "container.control", "version": "1.0.0", "entrypoint": "provide", "operations": ["start", "stop", "restart", "kill", "remove", "image_pull", "image_remove", "volume_create", "volume_remove", "network_create", "network_remove"]},
    {"capability": "container.create", "version": "1.0.0", "entrypoint": "provide", "operations": ["create", "run"]}
  ]
}
```

A consumer lists each provided capability in `capabilities` (for user/plugin
approval) and in `requires` with a minimum provider capability version:

```json
{
  "capabilities": ["container.read"],
  "requires": [{"capability": "container.read", "version": "1.0.0"}]
}
```

- `provides` is allowed only for capabilities marked `"provider": true` in the
  Host API schema.
- `requires` capability names must be provider capabilities and must also be
  present in `capabilities`.
- `operations` is required and non-empty; the provider router rejects an
  operation not listed for the capability.
- A provider plugin is invoked with a one-argument map:
  `{"capability": "...", "operation": "...", "args": {...}}`.
- Provider uniqueness: at most one active provider may serve a capability.
- Consumers cannot be enabled until a satisfying active provider exists.
  Disabling/removing a provider is rejected while another plugin requires its
  capability.

## Authority and audit

The user must have the *provided* capability and the consumer plugin must be
approved for it. The provider plugin's own Host API calls use the provider's
approved capabilities as service authority; the original user is retained for
audit. Provider plugins are privileged service plugins (official providers are
signed official-market plugins, auto-preinstalled by the core setup path).
Core validates the consumer, user, provider, operation whitelist, recursion
depth and provider state on every call.
Provider internal calls are audited separately with the provider plugin id.

For filesystem primitives, the provider's host calls keep the **consumer's**
approved file roots (`FileRootsPluginID`). A service plugin cannot widen the
file scope of the consumer that invoked it, even though its own capabilities
are used for service authority. Provider plugins that call other provider
plugins propagate the same original file-root owner.

## Core primitives

Core implements nine low-level capabilities consumed by the official service
plugins (they remain documented Host API capabilities and still require
approval if requested by non-provider plugins):

- `container.runtime` - Docker/Podman runtime operations.
- `database.client` - MySQL/MariaDB and PostgreSQL client operations.
- `system.account.read` / `system.account.write` - OS users and groups.
- `filesystem.stream` - chunked stream read/write handles.
- `filesystem.archive` - stream archive create/extract.
- `filesystem.copy` - server-side recursive copy.
- `filesystem.hash` - streaming hash.
- `filesystem.transfer` - signed large download/upload URLs.

## Official service plugins

The four official service providers are distributed through the trusted official
plugin market and installed/updated independently of the core binary. The panel
automatically preinstalls missing official core plugins (including these four)
at their latest stable versions during setup/first start. They are not embedded
in production:

- `core.container-service` provides `container.read`, `container.control`, `container.create` from `container.runtime`.
- `core.database-service` provides `database.read`, `database.manage` from `database.client`.
- `core.user-service` provides `system.user.read`, `system.user.write`, `system.group.read`, `system.group.write` from `system.account.read` / `system.account.write`.
- `core.backup-service` provides `backup.stream`, `backup.archive`, `backup.transfer`, `backup.copy`, `backup.hash` from the `filesystem.*` primitives.

All four are official-market plugins with no navigation UI; they are not
embedded in the core and are automatically preinstalled by the setup/first-run
path. Once installed they can be disabled only when no active consumer requires
their capabilities.

## Large-file transfer HTTP endpoints

`filesystem.transfer` (and `backup.transfer`) create short-lived HMAC-signed
tokens for a specific authorized path. The HTTP server exposes:

- `GET /api/v1/transfers/{token}` - streaming download (`application/octet-stream`).
- `PUT /api/v1/transfers/{token}` - streaming upload of the request body.

Tokens are bound to the plugin, user, path, direction, expiry and max bytes;
upload tokens are one-time. The token URL is a bearer secret and is redacted
from access logs. The plugin UI must use the Shell bridge or a top-level
browser navigation to consume these URLs; sandboxed plugin iframes keep
`connect-src 'none'` and never receive panel cookies.

## Audit

Host call audit arguments are redacted recursively for sensitive keys
(`password`, `token`, `secret`, `authorization`, `cookie`, `data`, `content`,
`data_base64`, `body`, `sql`, `query`, `dsn`, `connection_string`). The outer
consumer call and each provider-internal primitive call are audited
separately; provider credentials are never written by the service
implementations.

## Operation surface (v1)

### Core container.runtime

Operations: `status`, `list`, `inspect`, `logs`, `images`, `volumes`,
`networks`, `start`, `stop`, `restart`, `kill`, `remove`, `image_pull`,
`image_remove`, `volume_create`, `volume_remove`, `network_create`,
`network_remove`, `create`, `run`.

Key arguments:
- `list`: `all` (bool), `limit` (int)
- `inspect`/`logs`/`start`/`stop`/`restart`/`kill`/`remove`: `id`; logs also
  `tail`, `timestamps`; remove also `force`, `volumes`; stop/restart/kill also
  `timeout`.
- `image_pull`/`image_remove`: `name`, `force`.
- `volume_create`/`volume_remove`/`network_create`/`network_remove`: `name`.
- `create`/`run`: `image`, optional `name`, `command` (list of strings), `env`
  (map), `ports` (list of `{host, container, protocol}`), `volumes` (list of
  `{source, target, read_only}`), `labels`, `network`, `restart`, `privileged`,
  `memory_limit_mb`, `cpus`, `hostname`, `user`, `working_dir`.
Results are structured maps/lists; long text output (logs) is bounded.

### Core database.client

Operations: `engines`, `databases`, `tables`, `users`, `execute`.

- `engines`: `{}` -> detected client engines (`mysql`/`mariadb`, `postgres`).
- Other operations require `connection`: `{engine, host?, port?, user?,
  password?, database?, socket?, ssl_mode?}`.
- `databases`: list names.
- `tables`: list tables (`connection.database` or `database` arg).
- `users`: list account names.
- `execute`: `sql` string; returns `{columns, rows, row_count, truncated}`.
  Results are bounded; errors never include credentials or raw command output.

### Core system.account.read / system.account.write

- `system.account.read`: `users` and `groups`.
- `system.account.write`: `user_apply` (`change` = UserChange) and
  `group_apply` (`change` = GroupChange).

### Core filesystem primitives

- `filesystem.stream`: `open_read {path}`, `read {stream_id, max_bytes?}`,
  `open_write {path, mode?}`, `write {stream_id, data_base64}`, `close
  {stream_id}`. `read` returns base64 data and `eof`; chunk size is bounded so
  it fits the NVM result limit. Handles are owner-bound and expire.
- `filesystem.archive`: `create {paths, destination, format?}` and
  `extract {archive, destination, format?}`. Formats: `tar`, `tar.gz`, `zip`.
  Entries are streamed; traversal/symlink escapes are rejected.
- `filesystem.copy`: `copy {source, destination, recursive?, overwrite?}`.
- `filesystem.hash`: `hash {path, algorithm?}` (`sha256` default, `sha512`).
- `filesystem.transfer`: `create_download {path, expires_in_seconds?}` and
  `create_upload {path, overwrite?, mode?, expires_in_seconds?, max_bytes?}`.
  Returns a signed token URL (`GET`/`PUT`) with expiry; upload tokens are
  one-time and size-limited. URLs are served at `/api/v1/transfers/{token}`.

### Provided capabilities

| Provider | Provided capability | Allowed operations | Maps to core primitive |
|---|---|---|---|
| core.container-service | container.read | status,list,inspect,logs,images,volumes,networks | container.runtime |
| core.container-service | container.control | start,stop,restart,kill,remove,image_pull,image_remove,volume_create,volume_remove,network_create,network_remove | container.runtime |
| core.container-service | container.create | create,run | container.runtime |
| core.database-service | database.read | engines,databases,tables,users | database.client |
| core.database-service | database.manage | execute | database.client |
| core.user-service | system.user.read | list | system.account.read (users) |
| core.user-service | system.user.write | apply | system.account.write (user_apply) |
| core.user-service | system.group.read | list | system.account.read (groups) |
| core.user-service | system.group.write | apply | system.account.write (group_apply) |
| core.backup-service | backup.stream | open_read,read,close,open_write,write | filesystem.stream |
| core.backup-service | backup.archive | create,extract | filesystem.archive |
| core.backup-service | backup.transfer | create_download,create_upload | filesystem.transfer |
| core.backup-service | backup.copy | copy | filesystem.copy |
| core.backup-service | backup.hash | hash | filesystem.hash |

All four provider plugins have no UI navigation and are installed from the
official market. Their `capabilities` declare only the core primitive(s) they
consume, and their `provides` declare the table above with version `1.0.0` and
the corresponding entrypoint. The official core-plugin preinstall auto-approves
only the capabilities declared in the signed manifests of these trusted
official packages; later third-party providers still require explicit
administrator approval. The provider framework then routes consumer calls to
them.

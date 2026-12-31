# NexPanel Host API

Single source of truth for Host API calls available to NexScript plugins. A plugin calls capabilities through panel.core.invoke(capability, operation, args). Every capability must be declared in plugin.json and approved by an administrator before it can be invoked. This file is frozen with docs/interfaces.md; changes require an ADR.

Schema version 1, Host API version 1.

> Generated from `sdk/host-api.schema.json`. Do not edit by hand.

## Host calls

| Call | Signature | Description |
|---|---|---|
| `panel.core.invoke` | `panel.core.invoke(capability: string, operation: string, args: map) -> any` | Invoke one structured operation of a capability. The core broker re-checks the current user, plugin approval and parameter scope on every call. |
| `panel.storage.get` | `panel.storage.get(namespace: string, key: string) -> any` | Read a value from the plugin-owned key/value namespace. The core rewrites the namespace to plugin.<plugin_id>.<namespace>. |
| `panel.storage.put` | `panel.storage.put(namespace: string, key: string, value: any) -> any` | Write a JSON-like value to the plugin-owned key/value namespace. |
| `panel.storage.delete` | `panel.storage.delete(namespace: string, key: string) -> any` | Delete a key from the plugin-owned key/value namespace. |
| `panel.jobs.enqueue` | `panel.jobs.enqueue(handler: string, args: map, schedule: string) -> string` | Persist a task for the core scheduler. Plugins never spawn processes. Returns the job id. |
| `panel.events.publish` | `panel.events.publish(topic: string, payload: any) -> any` | Publish a bounded event to the core event bus. |
| `panel.logs.write` | `panel.logs.write(level: string, message: string, fields: map) -> any` | Append a bounded structured log entry attributed to the plugin and request. |
| `panel.http.request` | `panel.http.request(profile: string, request: map) -> any` | Perform an outbound HTTP request through the core proxy using an approved profile. No raw sockets are exposed. |

## Permissions

Declaring a capability in plugin.json is a request, not a grant. Installation requires administrator approval and the core re-checks the current user's role and the plugin's approved capabilities on every invocation.

| Risk | Meaning |
|---|---|
| low | Read-only information that is safe to repeat. |
| medium | Reversible changes to plugin-owned data or non-critical state. |
| high | Destructive, privileged or externally visible changes that require explicit confirmation. |

## Capability summary

| Capability | Risk | Confirmation | Provider | Platforms | Operations |
|---|---|---|---|---|---|
| `system.info.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `identity` |
| `system.capabilities.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.metrics.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `metrics` |
| `system.disk.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.process.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.process.signal` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `signal` |
| `system.service.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.service.control` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `control` |
| `system.network.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `interfaces` `routes` |
| `system.network.apply` | high | true |  | linux/amd64, linux/arm64 | `apply` `confirm` `rollback` |
| `system.firewall.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `status` |
| `system.firewall.apply` | high | true |  | linux/amd64, linux/arm64 | `apply` `confirm` `rollback` |
| `system.scheduler.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.scheduler.apply` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `apply` |
| `package.query` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `query` `managers` |
| `package.install` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `install` |
| `filesystem.list` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `filesystem.stat` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `stat` |
| `filesystem.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `read` |
| `filesystem.write` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `write` |
| `filesystem.mkdir` | medium | false |  | linux/amd64, linux/arm64, windows/amd64 | `mkdir` |
| `filesystem.delete` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `delete` |
| `filesystem.rename` | medium | false |  | linux/amd64, linux/arm64, windows/amd64 | `rename` |
| `filesystem.permissions.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `read` |
| `filesystem.permissions.write` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `write` |
| `filesystem.acl.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `read` |
| `filesystem.acl.write` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `write` |
| `tasks.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` `get` `logs` |
| `tasks.cancel` | medium | false |  | linux/amd64, linux/arm64, windows/amd64 | `cancel` |
| `logs.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` `read` |
| `ssh.session` | high | false |  | linux/amd64, linux/arm64 | `open` `write` `read` `resize` `close` |
| `market.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `sources` `plugins` `status` |
| `market.manage` | medium | false |  | linux/amd64, linux/arm64, windows/amd64 | `add_source` `remove_source` |
| `market.refresh` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `refresh` |
| `plugin.install` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `install` |
| `plugin.update` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `update` `rollback` `enable` `disable` `uninstall` |
| `plugin.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `list` `get` |
| `update.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `check` |
| `update.apply` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `apply` |
| `container.runtime` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `status` `list` `inspect` `logs` `images` `volumes` `networks` `start` `stop` `restart` `kill` `remove` `image_pull` `image_remove` `volume_create` `volume_remove` `network_create` `network_remove` `create` `run` |
| `database.client` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `engines` `databases` `tables` `users` `execute` |
| `system.account.read` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `users` `groups` |
| `system.account.write` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `user_apply` `group_apply` |
| `filesystem.stream` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `open_read` `read` `open_write` `write` `close` |
| `filesystem.archive` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `create` `extract` |
| `filesystem.copy` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `copy` |
| `filesystem.hash` | low | false |  | linux/amd64, linux/arm64, windows/amd64 | `hash` |
| `filesystem.transfer` | high | true |  | linux/amd64, linux/arm64, windows/amd64 | `create_download` `create_upload` |
| `container.read` | low | false | plugin | linux/amd64, linux/arm64, windows/amd64 | `status` `list` `inspect` `logs` `images` `volumes` `networks` |
| `container.control` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `start` `stop` `restart` `kill` `remove` `image_pull` `image_remove` `volume_create` `volume_remove` `network_create` `network_remove` `runtime_install` `runtime_mirrors` `runtime_pull_proxy_get` `runtime_pull_proxy_set` `image_upgrade` |
| `container.create` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `create` `run` |
| `database.read` | low | false | plugin | linux/amd64, linux/arm64, windows/amd64 | `engines` `databases` `tables` `users` |
| `database.manage` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `execute` |
| `system.user.read` | low | false | plugin | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.user.write` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `apply` |
| `system.group.read` | low | false | plugin | linux/amd64, linux/arm64, windows/amd64 | `list` |
| `system.group.write` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `apply` |
| `backup.stream` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `open_read` `read` `close` `open_write` `write` |
| `backup.archive` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `create` `extract` |
| `backup.transfer` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `create_download` `create_upload` |
| `backup.copy` | high | true | plugin | linux/amd64, linux/arm64, windows/amd64 | `copy` |
| `backup.hash` | low | false | plugin | linux/amd64, linux/arm64, windows/amd64 | `hash` |

## Capability details

### `system.info.read`

Read system identity

Panel version, host name, operating system and kernel identity.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `identity` — Return panel, OS and host identity.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.info.read", "identity", {})
```

### `system.capabilities.read`

Read system capabilities

Return the OS adapter capability report, including supported backends and reasons for unsupported operations.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — Return the system capability report.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.capabilities.read", "list", {})
```

### `system.metrics.read`

Read system metrics

CPU, memory, load, disk and network summary metrics.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `metrics` — Return the current metrics snapshot.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.metrics.read", "metrics", {})
```

### `system.disk.read`

Read disk usage

List mounted disks and their capacity and usage through the OS adapter.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List mounted disks with total, used and available bytes.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.disk.read", "list", {})
```

### `system.process.read`

List processes

Read the process table through the OS adapter.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List processes, optionally filtered by query.
  - Example args: `{
            "query": "",
            "limit": 50
          }`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.process.read", "list", {"query": "", "limit": 50})
```

### `system.process.signal`

Signal a process

Send a controlled signal to a process.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `signal` — Send a signal (for example TERM or KILL) to a PID.
  - Example args: `{
            "pid": 1234,
            "signal": "TERM"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.process.signal", "signal", {"pid": 1234, "signal": "TERM"})
```

### `system.service.read`

List services

Read services managed by the platform service manager.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List known services and their state.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.service.read", "list", {})
```

### `system.service.control`

Control a service

Start, stop, restart or reload a service.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `control` — Apply an action to a named service.
  - Example args: `{
            "name": "nginx",
            "action": "restart"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.service.control", "control", {"name": "nginx", "action": "restart"})
```

### `system.network.read`

Read network configuration

Network interfaces and routing table.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `interfaces` — List network interfaces and addresses.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `routes` — List the routing table.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.network.read", "interfaces", {})
```

### `system.network.apply`

Apply network configuration

Apply a validated network plan with transaction, confirmation and automatic rollback on connectivity loss.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`

Operations:

- `apply` — Apply a network change plan atomically and return the pending operation_id.
  - Example args: `{
            "plan": {}
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `confirm` — Confirm a pending network operation by operation_id, committing the change before the automatic rollback deadline.
  - Example args: `{
            "operation_id": "network.apply:eth0:1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `rollback` — Roll back a pending network operation by operation_id, restoring the saved interface and route snapshot.
  - Example args: `{
            "operation_id": "network.apply:eth0:1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.network.apply", "apply", {"plan": {}})
panel.core.invoke("system.network.apply", "confirm", {"operation_id": "network.apply:eth0:1"})
```

### `system.firewall.read`

Read firewall status

Read the firewall status and rule summary.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `status` — Return firewall backend status and rules.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.firewall.read", "status", {})
```

### `system.firewall.apply`

Apply firewall rules

Apply a validated firewall rule set with transaction and confirmation.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`

Operations:

- `apply` — Apply the supplied rule set atomically and return the pending operation_id.
  - Example args: `{
            "rules": []
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `confirm` — Confirm a pending firewall operation by operation_id, committing the rules before the automatic rollback deadline.
  - Example args: `{
            "operation_id": "firewall.apply:ufw:1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `rollback` — Roll back a pending firewall operation by operation_id, restoring the saved rules and enabled status.
  - Example args: `{
            "operation_id": "firewall.apply:ufw:1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.firewall.apply", "apply", {"rules": []})
panel.core.invoke("system.firewall.apply", "confirm", {"operation_id": "firewall.apply:ufw:1"})
```

### `system.scheduler.read`

List scheduled tasks

List scheduled tasks managed by cron or the platform scheduler.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List scheduled tasks with id, name, schedule, command and manager.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.scheduler.read", "list", {})
```

### `system.scheduler.apply`

Create or update a scheduled task

Create or replace a scheduled task through the OS adapter. Changes affect the host scheduler and require explicit administrator approval.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `apply` — Create or update a task identified by task.id. The adapter validates the task before the scheduler is changed.
  - Example args: `{
            "task": {
              "id": "cleanup",
              "name": "Daily cache cleanup",
              "schedule": "0 2 * * *",
              "command": "/usr/local/bin/cleanup",
              "enabled": true,
              "manager": "cron"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.scheduler.apply", "apply", {"task": {"id": "cleanup", "name": "Daily cache cleanup", "schedule": "0 2 * * *", "command": "/usr/local/bin/cleanup", "enabled": true, "manager": "cron"}})
```

### `package.query`

Query packages

Look up a package in the platform package manager.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `query` — Query a package by name.
  - Example args: `{
            "name": "nginx"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`
- `managers` — List detected package managers and their executable paths.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("package.query", "query", {"name": "nginx"})
panel.core.invoke("package.query", "managers", {})
```

### `package.install`

Install a package

Install a package through the platform package manager.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `install` — Install a package by name.
  - Example args: `{
            "name": "nginx"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("package.install", "install", {"name": "nginx"})
```

### `filesystem.list`

List a directory

List entries of a directory under an administrator-approved root.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List a directory.
  - Example args: `{
            "path": "/"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.list", "list", {"path": "/"})
```

### `filesystem.stat`

Stat a path

Return metadata for a path under an administrator-approved root.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `stat` — Return file or directory metadata for a path.
  - Example args: `{
            "path": "/etc/hostname"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.stat", "stat", {"path": "/etc/hostname"})
```

### `filesystem.read`

Read a file

Read a bounded range of a file under an approved root.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `read` — Read a file range.
  - Example args: `{
            "path": "/etc/hostname",
            "offset": 0,
            "length": 4096
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `REQUEST_TOO_LARGE`

Example:

```text
panel.core.invoke("filesystem.read", "read", {"path": "/etc/hostname", "offset": 0, "length": 4096})
```

### `filesystem.write`

Write a file

Write bounded file content under an approved root. Content is Base64 encoded in the argument.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `write` — Write data to a file.
  - Example args: `{
            "path": "/tmp/example.txt",
            "mode": 420,
            "data_base64": "aGVsbG8="
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.write", "write", {"path": "/tmp/example.txt", "mode": 420, "data_base64": "aGVsbG8="})
```

### `filesystem.mkdir`

Create a directory

Create a directory under an approved root.

- Risk: **medium**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `mkdir` — Create a directory.
  - Example args: `{
            "path": "/tmp/newdir",
            "mode": 493
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `CONFLICT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.mkdir", "mkdir", {"path": "/tmp/newdir", "mode": 493})
```

### `filesystem.delete`

Delete a path

Delete a file or directory under an approved root.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `delete` — Delete a file, optionally recursively for directories.
  - Example args: `{
            "path": "/tmp/example.txt",
            "recursive": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.delete", "delete", {"path": "/tmp/example.txt", "recursive": false})
```

### `filesystem.rename`

Rename a path

Rename or move a file or directory under approved roots.

- Risk: **medium**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `rename` — Rename old_path to new_path.
  - Example args: `{
            "old_path": "/tmp/a.txt",
            "new_path": "/tmp/b.txt"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `CONFLICT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.rename", "rename", {"old_path": "/tmp/a.txt", "new_path": "/tmp/b.txt"})
```

### `filesystem.permissions.read`

Read file permissions

Read the portable mode, owner and group of a path under an approved root.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `read` — Return the mode, owner and group of a path.
  - Example args: `{
            "path": "/etc/hostname"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.permissions.read", "read", {"path": "/etc/hostname"})
```

### `filesystem.permissions.write`

Change file permissions

Change the mode, owner and/or group of a path under an approved root. At least one of mode, owner or group is required.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `write` — Update the mode, owner and/or group of a path, leaving omitted fields unchanged.
  - Example args: `{
            "path": "/tmp/example.txt",
            "mode": "0644",
            "owner": "root",
            "group": "root"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.permissions.write", "write", {"path": "/tmp/example.txt", "mode": "0644", "owner": "root", "group": "root"})
```

### `filesystem.acl.read`

Read file ACL

Read the access-control entries of a path under an approved root.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `read` — Return the ACL entries for a path.
  - Example args: `{
            "path": "/etc/hostname"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.acl.read", "read", {"path": "/etc/hostname"})
```

### `filesystem.acl.write`

Change file ACL

Replace the access-control entries of a path under an approved root. On Linux ACL changes require getfacl/setfacl support; Windows uses native allow/deny ACEs.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `write` — Replace the ACL entries for a path. An empty list clears explicit entries.
  - Example args: `{
            "path": "/etc/hostname",
            "entries": [
              {
                "principal": "u:alice",
                "type": "allow",
                "permissions": "rwx"
              },
              {
                "principal": "g:devs",
                "type": "allow",
                "permissions": "r-x"
              }
            ]
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.acl.write", "write", {"path": "/etc/hostname", "entries": [{"principal": "u:alice", "type": "allow", "permissions": "rwx"}]})
```

### `tasks.read`

Read tasks

List tasks, read one task and read its logs.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List tasks.
  - Example args: `{
            "limit": 20
          }`
  - Errors: `CAPABILITY_DENIED`
- `get` — Read one task.
  - Example args: `{
            "id": "job-..."
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`
- `logs` — Read a bounded page of task logs.
  - Example args: `{
            "id": "job-...",
            "offset": 0,
            "limit": 200
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `REQUEST_TOO_LARGE`

Example:

```text
panel.core.invoke("tasks.read", "list", {"limit": 20})
```

### `tasks.cancel`

Cancel a task

Request cancellation of a running or queued task.

- Risk: **medium**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `cancel` — Cancel a task by id.
  - Example args: `{
            "id": "job-..."
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `CONFLICT`

Example:

```text
panel.core.invoke("tasks.cancel", "cancel", {"id": "job-..."})
```

### `logs.read`

Read panel logs

Read bounded page of panel or plugin logs.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List log sources or recent log entries.
  - Example args: `{
            "source": "panel",
            "level": "warn",
            "limit": 100
          }`
  - Errors: `CAPABILITY_DENIED`
- `read` — Read a bounded page of log entries.
  - Example args: `{
            "source": "panel",
            "offset": 0,
            "limit": 200
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`

Example:

```text
panel.core.invoke("logs.read", "list", {"source": "panel", "limit": 100})
```

### `ssh.session`

Interactive SSH terminal session

Open, drive, resize and close an audited interactive SSH terminal session through the system OpenSSH client and a real PTY.

- Risk: **high**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`

Operations:

- `open` — Open an interactive SSH session. Credentials are used only for this session and are never persisted.
  - Example args: `{
            "host": "127.0.0.1",
            "port": 22,
            "username": "root",
            "password": "***",
            "cols": 120,
            "rows": 32
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `OS_OPERATION_FAILED`
- `write` — Write terminal input bytes (base64 or text) to a session.
  - Example args: `{
            "session_id": "ssh-1",
            "data": "whoami\\n"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`
- `read` — Read available terminal output, waiting up to timeout_ms for new data.
  - Example args: `{
            "session_id": "ssh-1",
            "timeout_ms": 500,
            "max_bytes": 65536
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`
- `resize` — Resize the remote PTY.
  - Example args: `{
            "session_id": "ssh-1",
            "cols": 120,
            "rows": 32
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`
- `close` — Close an interactive SSH session.
  - Example args: `{
            "session_id": "ssh-1"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`

Example:

```text
panel.core.invoke("ssh.session", "open", {"host": "127.0.0.1", "port": 22, "username": "root", "password": "***", "cols": 120, "rows": 32})
```

### `market.read`

Read market data

List market sources, cached plugins and refresh status.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `sources` — List configured market sources.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`
- `plugins` — List cached market plugin records.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`
- `status` — Read market refresh status.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`

Example:

```text
panel.core.invoke("market.read", "plugins", {})
```

### `market.manage`

Manage market sources

Add or remove a market source.

- Risk: **medium**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `add_source` — Add a market source.
  - Example args: `{
            "source": {}
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `CONFLICT`
- `remove_source` — Remove a market source by id.
  - Example args: `{
            "id": "official"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`

Example:

```text
panel.core.invoke("market.manage", "remove_source", {"id": "official"})
```

### `market.refresh`

Refresh market

Refresh cached market indexes and signatures.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `refresh` — Refresh all markets or one source.
  - Example args: `{
            "source_id": "official"
          }`
  - Errors: `CAPABILITY_DENIED`, `DOWNLOAD_FAILED`, `PLUGIN_SIGNATURE_INVALID`

Example:

```text
panel.core.invoke("market.refresh", "refresh", {})
```

### `plugin.install`

Install a plugin

Install a plugin from a market source with signature and manifest verification.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `install` — Install a plugin version.
  - Example args: `{
            "plugin_id": "web.nginx-manager",
            "version": "1.0.0"
          }`
  - Errors: `CAPABILITY_DENIED`, `CHECKSUM_MISMATCH`, `PLUGIN_SIGNATURE_INVALID`, `PLUGIN_INCOMPATIBLE`, `CONFLICT`

Example:

```text
panel.core.invoke("plugin.install", "install", {"plugin_id": "web.nginx-manager"})
```

### `plugin.update`

Update or roll back a plugin

Switch a plugin to another installed version or roll back to the previous version.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `update` — Update a plugin to a version.
  - Example args: `{
            "plugin_id": "web.nginx-manager",
            "version": "1.2.0"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `PLUGIN_SIGNATURE_INVALID`, `CONFLICT`
- `rollback` — Roll a plugin back to its previous version.
  - Example args: `{
            "plugin_id": "web.nginx-manager"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `ROLLBACK_FAILED`
- `enable` — Enable an installed plugin.
  - Example args: `{
            "plugin_id": "web.nginx-manager"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `CONFLICT`
- `disable` — Disable an installed plugin.
  - Example args: `{
            "plugin_id": "web.nginx-manager"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `CONFLICT`
- `uninstall` — Uninstall an installed non-builtin plugin. Builtin core plugins are protected; dependents block removal. Plugin data is preserved.
  - Example args: `{
            "plugin_id": "web.nginx-manager"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`, `CONFLICT`

Example:

```text
panel.core.invoke("plugin.update", "rollback", {"plugin_id": "web.nginx-manager"})
```

### `plugin.read`

Read plugins

List installed plugins and read one plugin record.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List installed plugins.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`
- `get` — Read one installed plugin.
  - Example args: `{
            "id": "web.nginx-manager"
          }`
  - Errors: `CAPABILITY_DENIED`, `NOT_FOUND`

Example:

```text
panel.core.invoke("plugin.read", "list", {})
```

### `update.read`

Check panel updates

Check whether a signed panel update is available.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `check` — Return current update availability.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `DOWNLOAD_FAILED`

Example:

```text
panel.core.invoke("update.read", "check", {})
```

### `update.apply`

Apply a panel update

Download, verify, stage and apply a signed panel update with rollback on failure.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `apply` — Apply a panel version.
  - Example args: `{
            "version": "1.2.0"
          }`
  - Errors: `CAPABILITY_DENIED`, `CHECKSUM_MISMATCH`, `UPDATE_FAILED`, `CONFLICT`

Example:

```text
panel.core.invoke("update.apply", "apply", {"version": "1.2.0"})
```

### `container.runtime`

Container runtime operations

Low-level Docker/Podman runtime operations used by container service provider plugins: container lifecycle, image, volume and network management. Still requires administrator approval when requested by a non-provider plugin.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `status` — Return container runtime availability and backend status.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `list` — List containers with id, name, image, state, status and ports.
  - Example args: `{
            "all": true,
            "limit": 50
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `inspect` — Inspect one container by id or name.
  - Example args: `{
            "id": "web"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `logs` — Read bounded container logs by id or name, optionally bounded by tail lines and timestamps.
  - Example args: `{
            "id": "web",
            "tail": 100,
            "timestamps": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `images` — List local container images.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `volumes` — List container volumes.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `networks` — List container networks.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `start` — Start a stopped container.
  - Example args: `{
            "id": "web"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `stop` — Stop a running container.
  - Example args: `{
            "id": "web",
            "timeout": 10
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `restart` — Restart a container.
  - Example args: `{
            "id": "web",
            "timeout": 10
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `kill` — Kill a container immediately.
  - Example args: `{
            "id": "web",
            "timeout": 5
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `remove` — Remove a container.
  - Example args: `{
            "id": "web",
            "force": false,
            "volumes": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `image_pull` — Pull a container image by name.
  - Example args: `{
            "name": "nginx:latest",
            "force": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `image_remove` — Remove a local container image by name.
  - Example args: `{
            "name": "nginx:latest",
            "force": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `volume_create` — Create a named container volume.
  - Example args: `{
            "name": "web-data"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `volume_remove` — Remove a named container volume.
  - Example args: `{
            "name": "web-data"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `network_create` — Create a named container network.
  - Example args: `{
            "name": "backend"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `network_remove` — Remove a named container network.
  - Example args: `{
            "name": "backend"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `create` — Create a container without starting it.
  - Example args: `{
            "image": "nginx:latest",
            "name": "web",
            "ports": [
              {
                "host": 8080,
                "container": 80,
                "protocol": "tcp"
              }
            ],
            "volumes": [
              {
                "source": "web-data",
                "target": "/usr/share/nginx/html",
                "read_only": false
              }
            ],
            "restart": "unless-stopped"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `run` — Create and start a container.
  - Example args: `{
            "image": "nginx:latest",
            "name": "web",
            "ports": [
              {
                "host": 8080,
                "container": 80,
                "protocol": "tcp"
              }
            ],
            "volumes": [
              {
                "source": "web-data",
                "target": "/usr/share/nginx/html",
                "read_only": false
              }
            ],
            "restart": "unless-stopped"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("container.runtime", "list", {"all": true, "limit": 50})
panel.core.invoke("container.runtime", "run", {"image": "nginx:latest", "name": "web"})
```

### `database.client`

Database client operations

Low-level database engine detection and connection-based client operations used by database service provider plugins. Queries and results are bounded and credentials are never logged or returned.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `engines` — Detect locally available database client engines (mysql/mariadb, postgres).
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `databases` — List databases available through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `tables` — List tables in a database through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>",
              "database": "app"
            },
            "database": "app"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `users` — List database account names through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `execute` — Execute one bounded SQL statement through a connection; results are bounded and never include credentials.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>",
              "database": "app"
            },
            "sql": "SELECT id, name FROM users LIMIT 10"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("database.client", "engines", {})
panel.core.invoke("database.client", "execute", {"connection": {"engine": "mysql", "host": "127.0.0.1", "port": 3306, "user": "root", "password": "<redacted>", "database": "app"}, "sql": "SELECT 1"})
```

### `system.account.read`

Read local accounts

List local OS users and groups through the OS adapter.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `users` — List local OS users with uid, gid, home, shell and group membership.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `groups` — List local OS groups with gid and member names.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.account.read", "users", {})
panel.core.invoke("system.account.read", "groups", {})
```

### `system.account.write`

Apply local account changes

Create, update, delete, lock or unlock local OS users and create, delete or change local group membership through the OS adapter.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `user_apply` — Apply a structured user change (create, update, delete, set_password, add_group, remove_group, lock or unlock).
  - Example args: `{
            "change": {
              "action": "create",
              "username": "deploy",
              "home": "/home/deploy",
              "shell": "/bin/bash",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `CONFLICT`, `OS_OPERATION_FAILED`
- `group_apply` — Apply a structured group change (create, delete, add_member or remove_member).
  - Example args: `{
            "change": {
              "action": "create",
              "name": "deployers"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `CONFLICT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.account.write", "user_apply", {"change": {"action": "create", "username": "deploy"}})
panel.core.invoke("system.account.write", "group_apply", {"change": {"action": "create", "name": "deployers"}})
```

### `filesystem.stream`

Stream files in chunks

Open owner-bound file handles and read or write bounded base64 chunks for large-file plugins. Handles expire and are bound to the owning plugin.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `open_read` — Open a bounded read handle for a file and return its stream_id.
  - Example args: `{
            "path": "/var/backups/site.tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `read` — Read the next bounded base64 chunk from an open stream; returns data and eof.
  - Example args: `{
            "stream_id": "stream-1",
            "max_bytes": 65536
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `open_write` — Open an owner-bound write handle for a file and return its stream_id.
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "mode": "0640"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `write` — Write one bounded base64 chunk to an open stream.
  - Example args: `{
            "stream_id": "stream-1",
            "data_base64": "aGVsbG8="
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `close` — Close an open stream handle and release its owner binding.
  - Example args: `{
            "stream_id": "stream-1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("filesystem.stream", "open_read", {"path": "/var/backups/site.tar.gz"})
panel.core.invoke("filesystem.stream", "read", {"stream_id": "stream-1", "max_bytes": 65536})
```

### `filesystem.archive`

Create and extract archives

Create or extract tar, tar.gz and zip archives by streaming entries; traversal and symlink escapes are rejected.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `create` — Create an archive by streaming the given source paths into the destination file.
  - Example args: `{
            "paths": [
              "/var/www/site"
            ],
            "destination": "/var/backups/site.tar.gz",
            "format": "tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `extract` — Extract an archive into a destination directory, rejecting traversal and symlink escapes.
  - Example args: `{
            "archive": "/var/backups/site.tar.gz",
            "destination": "/var/www/site",
            "format": "tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.archive", "create", {"paths": ["/var/www/site"], "destination": "/var/backups/site.tar.gz", "format": "tar.gz"})
panel.core.invoke("filesystem.archive", "extract", {"archive": "/var/backups/site.tar.gz", "destination": "/var/www/site"})
```

### `filesystem.copy`

Copy files and directories

Copy a file or directory tree on the server, rejecting path traversal.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `copy` — Copy a file or directory tree on the server, rejecting path traversal.
  - Example args: `{
            "source": "/var/www/site",
            "destination": "/var/www/site.bak",
            "recursive": true,
            "overwrite": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.copy", "copy", {"source": "/var/www/site", "destination": "/var/www/site.bak", "recursive": true, "overwrite": false})
```

### `filesystem.hash`

Hash a file

Compute a streaming cryptographic hash of a file (sha256 default or sha512).

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `hash` — Compute a streaming cryptographic hash of a file (sha256 default or sha512).
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "algorithm": "sha256"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.hash", "hash", {"path": "/var/backups/site.tar.gz", "algorithm": "sha256"})
```

### `filesystem.transfer`

Create transfer download and upload URLs

Create short-lived HMAC-signed URLs for large downloads and one-time size-limited uploads served at /api/v1/transfers/{token}. Token URLs are bearer secrets and are redacted from access logs.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `create_download` — Create a short-lived HMAC-signed GET URL for downloading a file.
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "expires_in_seconds": 300
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `create_upload` — Create a short-lived HMAC-signed one-time PUT URL for uploading a file with an optional max size.
  - Example args: `{
            "path": "/var/backups/upload.tar.gz",
            "overwrite": false,
            "mode": "0640",
            "expires_in_seconds": 300,
            "max_bytes": 104857600
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("filesystem.transfer", "create_download", {"path": "/var/backups/site.tar.gz", "expires_in_seconds": 300})
panel.core.invoke("filesystem.transfer", "create_upload", {"path": "/var/backups/upload.tar.gz", "overwrite": false, "expires_in_seconds": 300, "max_bytes": 104857600})
```

### `container.read`

Provided by: plugin

Read containers

Plugin-provided service capability: read container runtime status, containers, logs, images, volumes and networks, backed by core container.runtime.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `status` — Return container runtime availability and backend status.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `list` — List containers with id, name, image, state, status and ports.
  - Example args: `{
            "all": true,
            "limit": 50
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `inspect` — Inspect one container by id or name.
  - Example args: `{
            "id": "web"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `logs` — Read bounded container logs by id or name, optionally bounded by tail lines and timestamps.
  - Example args: `{
            "id": "web",
            "tail": 100,
            "timestamps": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `images` — List local container images.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `volumes` — List container volumes.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `networks` — List container networks.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("container.read", "status", {})
panel.core.invoke("container.read", "list", {"all": true, "limit": 50})
```

### `container.control`

Provided by: plugin

Control containers and runtime resources

Plugin-provided service capability: start, stop, restart, kill or remove containers and manage images, volumes and networks, backed by core container.runtime.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `start` — Start a stopped container.
  - Example args: `{
            "id": "web"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `stop` — Stop a running container.
  - Example args: `{
            "id": "web",
            "timeout": 10
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `restart` — Restart a container.
  - Example args: `{
            "id": "web",
            "timeout": 10
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `kill` — Kill a container immediately.
  - Example args: `{
            "id": "web",
            "timeout": 5
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `remove` — Remove a container.
  - Example args: `{
            "id": "web",
            "force": false,
            "volumes": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `image_pull` — Pull a container image by name.
  - Example args: `{
            "name": "nginx:latest",
            "force": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `image_remove` — Remove a local container image by name.
  - Example args: `{
            "name": "nginx:latest",
            "force": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `volume_create` — Create a named container volume.
  - Example args: `{
            "name": "web-data"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `volume_remove` — Remove a named container volume.
  - Example args: `{
            "name": "web-data"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `network_create` — Create a named container network.
  - Example args: `{
            "name": "backend"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `network_remove` — Remove a named container network.
  - Example args: `{
            "name": "backend"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `runtime_install` — Install Docker or Podman with the system package manager and start the Docker service when applicable.
  - Example args: `{
            "runtime": "docker"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `runtime_mirrors` — Write Docker Hub registry mirrors into /etc/docker/daemon.json when Docker is the active runtime, preserving other Docker daemon settings.
  - Example args: `{
            "mirrors": [
              "docker.m.daocloud.io",
              "docker.1ms.run"
            ],
            "ghcr_mirrors": [
              "ghcr.nju.edu.cn"
            ]
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `OS_OPERATION_FAILED`
- `runtime_pull_proxy_get` — Read the Docker image pull proxy configuration (prefix registry mirror and/or HTTP proxy).
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `OS_OPERATION_FAILED`
- `runtime_pull_proxy_set` — Save and apply the Docker image pull proxy configuration. Docker Hub images are rewritten through the prefix mirror (for example nginx:latest becomes v4.gh-proxy.org/docker/nginx:latest); HTTP proxy settings are written to the Docker systemd drop-in and Docker is restarted when changed.
  - Example args: `{
            "prefix": "https://v4.gh-proxy.org/${url}",
            "allow_direct_fallback": true
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `image_upgrade` — Pull the latest image for an existing container and recreate it with the same configuration and volumes.
  - Example args: `{
            "id": "web"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `TASK_TIMEOUT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("container.control", "restart", {"id": "web", "timeout": 10})
panel.core.invoke("container.control", "image_pull", {"name": "nginx:latest", "force": false})
```

### `container.create`

Provided by: plugin

Create or run containers

Plugin-provided service capability: create or run containers with image, ports, volumes, environment and resource limits, backed by core container.runtime.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `create` — Create a container without starting it.
  - Example args: `{
            "image": "nginx:latest",
            "name": "web",
            "ports": [
              {
                "host": 8080,
                "container": 80,
                "protocol": "tcp"
              }
            ],
            "volumes": [
              {
                "source": "web-data",
                "target": "/usr/share/nginx/html",
                "read_only": false
              }
            ],
            "restart": "unless-stopped"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`
- `run` — Create and start a container.
  - Example args: `{
            "image": "nginx:latest",
            "name": "web",
            "ports": [
              {
                "host": 8080,
                "container": 80,
                "protocol": "tcp"
              }
            ],
            "volumes": [
              {
                "source": "web-data",
                "target": "/usr/share/nginx/html",
                "read_only": false
              }
            ],
            "restart": "unless-stopped"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("container.create", "run", {"image": "nginx:latest", "name": "web", "ports": [{"host": 8080, "container": 80, "protocol": "tcp"}]})
```

### `database.read`

Provided by: plugin

Read database metadata

Plugin-provided service capability: list engines, databases, tables and users through core database.client.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `engines` — Detect locally available database client engines (mysql/mariadb, postgres).
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`
- `databases` — List databases available through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `tables` — List tables in a database through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>",
              "database": "app"
            },
            "database": "app"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `users` — List database account names through a connection.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("database.read", "engines", {})
panel.core.invoke("database.read", "databases", {"connection": {"engine": "mysql", "host": "127.0.0.1", "port": 3306, "user": "root", "password": "<redacted>"}})
```

### `database.manage`

Provided by: plugin

Execute database statements

Plugin-provided service capability: execute bounded SQL statements through core database.client.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `execute` — Execute one bounded SQL statement through a connection; results are bounded and never include credentials.
  - Example args: `{
            "connection": {
              "engine": "mysql",
              "host": "127.0.0.1",
              "port": 3306,
              "user": "root",
              "password": "<redacted>",
              "database": "app"
            },
            "sql": "SELECT id, name FROM users LIMIT 10"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("database.manage", "execute", {"connection": {"engine": "mysql", "host": "127.0.0.1", "port": 3306, "user": "root", "password": "<redacted>", "database": "app"}, "sql": "SELECT 1"})
```

### `system.user.read`

Provided by: plugin

List OS users

Plugin-provided service capability: list local OS users through core system.account.read.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List local OS users with uid, gid, home, shell and group membership.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.user.read", "list", {})
```

### `system.user.write`

Provided by: plugin

Apply OS user changes

Plugin-provided service capability: apply a structured local user change through core system.account.write.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `apply` — Apply a structured user change (create, update, delete, set_password, add_group, remove_group, lock or unlock).
  - Example args: `{
            "change": {
              "action": "create",
              "username": "deploy",
              "home": "/home/deploy",
              "shell": "/bin/bash",
              "password": "<redacted>"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `CONFLICT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.user.write", "apply", {"change": {"action": "create", "username": "deploy"}})
```

### `system.group.read`

Provided by: plugin

List OS groups

Plugin-provided service capability: list local OS groups through core system.account.read.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `list` — List local OS groups with gid and member names.
  - Example args: `{}`
  - Errors: `CAPABILITY_DENIED`, `UNSUPPORTED`

Example:

```text
panel.core.invoke("system.group.read", "list", {})
```

### `system.group.write`

Provided by: plugin

Apply OS group changes

Plugin-provided service capability: apply a structured local group change through core system.account.write.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `apply` — Apply a structured group change (create, delete, add_member or remove_member).
  - Example args: `{
            "change": {
              "action": "create",
              "name": "deployers"
            }
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `CONFLICT`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("system.group.write", "apply", {"change": {"action": "create", "name": "deployers"}})
```

### `backup.stream`

Provided by: plugin

Stream backup files

Plugin-provided service capability: open, read, write and close chunked backup streams through core filesystem.stream.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `open_read` — Open a bounded read handle for a file and return its stream_id.
  - Example args: `{
            "path": "/var/backups/site.tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `read` — Read the next bounded base64 chunk from an open stream; returns data and eof.
  - Example args: `{
            "stream_id": "stream-1",
            "max_bytes": 65536
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `close` — Close an open stream handle and release its owner binding.
  - Example args: `{
            "stream_id": "stream-1"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`
- `open_write` — Open an owner-bound write handle for a file and return its stream_id.
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "mode": "0640"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `write` — Write one bounded base64 chunk to an open stream.
  - Example args: `{
            "stream_id": "stream-1",
            "data_base64": "aGVsbG8="
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("backup.stream", "open_read", {"path": "/var/backups/site.tar.gz"})
panel.core.invoke("backup.stream", "read", {"stream_id": "stream-1", "max_bytes": 65536})
```

### `backup.archive`

Provided by: plugin

Create and extract backup archives

Plugin-provided service capability: create and extract backup archives through core filesystem.archive.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `create` — Create an archive by streaming the given source paths into the destination file.
  - Example args: `{
            "paths": [
              "/var/www/site"
            ],
            "destination": "/var/backups/site.tar.gz",
            "format": "tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `extract` — Extract an archive into a destination directory, rejecting traversal and symlink escapes.
  - Example args: `{
            "archive": "/var/backups/site.tar.gz",
            "destination": "/var/www/site",
            "format": "tar.gz"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("backup.archive", "create", {"paths": ["/var/www/site"], "destination": "/var/backups/site.tar.gz", "format": "tar.gz"})
```

### `backup.transfer`

Provided by: plugin

Create backup transfer URLs

Plugin-provided service capability: create signed backup download and one-time upload URLs through core filesystem.transfer.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `create_download` — Create a short-lived HMAC-signed GET URL for downloading a file.
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "expires_in_seconds": 300
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`
- `create_upload` — Create a short-lived HMAC-signed one-time PUT URL for uploading a file with an optional max size.
  - Example args: `{
            "path": "/var/backups/upload.tar.gz",
            "overwrite": false,
            "mode": "0640",
            "expires_in_seconds": 300,
            "max_bytes": 104857600
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("backup.transfer", "create_download", {"path": "/var/backups/site.tar.gz", "expires_in_seconds": 300})
```

### `backup.copy`

Provided by: plugin

Copy backup files

Plugin-provided service capability: copy backup files or trees through core filesystem.copy.

- Risk: **high**
- Requires confirmation: `true`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `copy` — Copy a file or directory tree on the server, rejecting path traversal.
  - Example args: `{
            "source": "/var/www/site",
            "destination": "/var/www/site.bak",
            "recursive": true,
            "overwrite": false
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `REQUEST_TOO_LARGE`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("backup.copy", "copy", {"source": "/var/backups/site.tar.gz", "destination": "/var/backups/site.copy.tar.gz", "recursive": false, "overwrite": false})
```

### `backup.hash`

Provided by: plugin

Hash backup files

Plugin-provided service capability: hash backup files through core filesystem.hash.

- Risk: **low**
- Requires confirmation: `false`
- Platforms: `linux/amd64`, `linux/arm64`, `windows/amd64`

Operations:

- `hash` — Compute a streaming cryptographic hash of a file (sha256 default or sha512).
  - Example args: `{
            "path": "/var/backups/site.tar.gz",
            "algorithm": "sha256"
          }`
  - Errors: `CAPABILITY_DENIED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `UNSUPPORTED`, `OS_OPERATION_FAILED`

Example:

```text
panel.core.invoke("backup.hash", "hash", {"path": "/var/backups/site.tar.gz", "algorithm": "sha256"})
```


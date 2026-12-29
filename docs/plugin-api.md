# Plugin API

The authoritative Host API schema is
[`sdk/host-api.schema.json`](../sdk/host-api.schema.json), with a generated
reference in [`sdk/host_api.md`](../sdk/host_api.md). This page only summarizes
the architecture boundary.

## Manifest

`plugin.json` declares id, version, API/core compatibility, platforms,
entrypoints, UI/navigation, capabilities, limits and dependencies. Schema +
validation rules are frozen in [`docs/interfaces.md`](interfaces.md).

## NVM

`nxc` compiles `.nxs` to binary `module.nvm`. The VM is stack based, has no
FFI/OS instructions and enforces per-call fuel, stack, memory, timeout, call
depth and output limits. See `internal/plugin/nvm/README.md`.

## Host API

Plugins call structured operations, not shell commands:

```text
panel.core.invoke(capability, operation, args)
panel.storage.get/put/delete(namespace, key[, value])
panel.jobs.enqueue(handler, args, schedule)
panel.events.publish(topic, payload)
panel.logs.write(level, message, fields)
panel.http.request(profile, request)
```

The core injects plugin id/version, user id/role, request id and capability
snapshots. Storage namespaces are rewritten to
`plugin.<plugin_id>.<namespace>`. Every host call is re-authorized and audited.

`panel.http.request` only works with an administrator-configured profile that
lists the plugin id and allowed HTTPS hosts. No raw sockets are available.

## Installing

Market packages must pass signature, hash, manifest, NVM verifier and
capability approval checks. Installation is transactional: old files stay
active until the new version is staged, verified and switched. Builtin plugin
ids (`core.*`) cannot be installed from a market.

## UI

Plugin pages live under `ui/` in the iframe and use
`/static/plugin-bridge.js`. The page never receives the session cookie or CSRF
token; it posts a structured `plugin.invoke` to the Shell, which validates the
nonce and calls the core API. Navigation is declared in the signed manifest,
limited to two levels, and rendered automatically when the plugin is enabled.

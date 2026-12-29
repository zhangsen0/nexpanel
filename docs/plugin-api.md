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

## Service providers

High-level system domains such as containers, databases, local accounts and
backups are implemented by official service plugins rather than the core
binary. The manifest uses:

* `provides`: list of `{capability, version, entrypoint, operations}` entries.
  A plugin may only provide capabilities marked `"provider": true` in
  `sdk/host-api.schema.json` (shown as "Provided by: plugin" in
  `sdk/host_api.md`); the core primitives they build on (`container.runtime`,
  `database.client`, `system.account.*`, `filesystem.*`) are not provider-marked.
  `operations` is required and acts as a whitelist: the provider router rejects
  any operation not listed for that capability.
* `requires`: list of `{capability, version}` entries naming a provider
  capability and the minimum provider capability version. Each required
  capability must also appear in `capabilities` for user/plugin approval.

At most one active provider may serve a capability. Consumers cannot be
enabled until a satisfying active provider exists, and a provider cannot be
disabled or removed while another plugin requires its capability.

Authorization has two layers: the current user must hold the *provided*
capability and the consumer plugin must be approved for it, while the provider
plugin's own Host API calls use the provider's approved capabilities as service
authority. The original user is retained for audit and provider internal calls
are audited separately with the provider plugin id. Core re-checks the
consumer, user, provider, operation whitelist, recursion depth and provider
state on every call.

Because a provider's `provide` entrypoint forwards the dispatched operation,
the SDK allows `panel.core.invoke` calls with a literal capability and a
dynamic operation (for example
`panel.core.invoke("container.runtime", call.operation, call.args)`) when the
manifest declares a non-empty `provides`. The capability must still be a
literal known capability declared in `capabilities`; dynamic capabilities are
always rejected. Ordinary plugins must keep both capability and operation as
string literals.

## Installing

Market packages must pass signature, hash, manifest, NVM verifier and
capability approval checks. Installation is transactional: old files stay
active until the new version is staged, verified and switched. The core does
not embed plugins; the official `core.*` plugins are installed from the trusted
official market. The `core.*` namespace is rejected from third-party market
sources; all installed plugins, including official ones, can be updated,
disabled, rolled back and uninstalled.

## UI

Plugin pages live under `ui/` in the iframe and use
`/static/plugin-bridge.js`. The page never receives the session cookie or CSRF
token; it posts a structured `plugin.invoke` to the Shell, which validates the
nonce and calls the core API. Navigation is declared in the signed manifest,
limited to two levels, and rendered automatically when the plugin is enabled.

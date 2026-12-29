# NexPanel Dev Host

`tools/devhost` implements the local plugin development host used by
`nexpanel plugin dev`. It is a development-time tool, not part of the target
VPS runtime.

## Safety model

* Binds to loopback only (`127.0.0.1`, `::1` or `localhost`). Non-loopback
  addresses are rejected before listening.
* Never runs host commands, shell strings, subprocesses or real OS adapter
  operations on behalf of a plugin.
* Never performs outbound network requests for `panel.http.request`; the
  mock returns a fixed in-memory response.
* Uses the real manifest validator, NexScript compiler, NVM verifier and NVM
  interpreter, so syntax/type/runtime failures match production.
* The Host API mock is deterministic and in-memory. It is explicitly not a
  security test substitute; release testing must still run on real target OS
  VMs.

The CLI flag `--real-os` is rejected. `--builtin` allows developing a builtin `core.*` plugin project with the same dev host. Mock OS profiles (`--os linux-debian`,
`ubuntu`, `alpine`, `rhel`, `windows`) only change the identity string reported
by `system.info.read`; they do not execute distribution-specific commands.

## What is mocked

* `panel.core.invoke(capability, operation, args)`: every operation in
  `sdk/host-api.schema.json` is accepted. Capabilities not declared in the
  plugin's `plugin.json` return `CAPABILITY_DENIED`. Common operations return
  structured, stable data (system identity, metrics, processes, services,
  network, firewall, packages, filesystem, tasks, logs, market, plugins,
  updates); remaining documented operations return a generic echo map.
* `panel.storage.get/put/delete`: in-memory, plugin-local KV storage. State
  survives recompiles for the life of the dev process but is not persisted.
* `panel.jobs.enqueue`: returns incrementing `job-dev-N` ids.
* `panel.events.publish`, `panel.logs.write`: accepted echo responses.
* `panel.http.request`: fixed 200 mock response, no network.

## Server endpoints

| Endpoint | Purpose |
|---|---|
| `GET /` | Shell preview page with sidebar menu and sandboxed iframe |
| `GET /__dev/state` | Current compile state, menu, UI URL, error and version fingerprint |
| `POST /__dev/invoke` | `{method,args}` → `{ok,data}` or `{ok,error}`; executes the plugin in NVM |
| `GET /ui/...` | Plugin UI static files (served from the project's UI directory) |
| `GET /static/plugin-bridge.js` | Shell bridge implementation used by the iframe |

The preview page polls `/__dev/state`; when the fingerprint of project files
changes, the iframe reloads. Each `/__dev/invoke` also recompiles when needed,
so `.nxs` edits take effect without restarting the host. Compile errors are
shown in the preview banner and returned to UI invocations as `PLUGIN_INVALID`
or `NOT_FOUND` errors.

## Calling convention

The dev host follows the core dispatcher convention:

1. `plugin.json` entrypoint `entrypoints[method]` if present,
2. otherwise an exported NVM function named `method`,
3. otherwise the `api` entrypoint as a fallback.

The target function receives no arguments for `argc == 0`, the request `args`
map for `argc == 1`, and `(method, args)` for `argc == 2`.

## Requirements intentionally not simulated

The dev host does not simulate real service managers, package managers,
firewall backends, OS processes, actual filesystem access, audit storage,
signature/market downloads or job execution. For these, UIs see structured
mock data; behavior against a real OS must be verified with integration tests
on Linux/Windows VMs.

## Testing

```bash
go test ./tools/devhost/
```

Tests start the host on an ephemeral loopback port and exercise state
fetching, UI/bridge serving, real NVM invocation with the mock host,
capability denial, in-memory storage, live-reload fingerprint changes and the
non-loopback refusal.

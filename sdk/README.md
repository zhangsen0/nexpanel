# NexPanel SDK

Development-time SDK for NexPanel plugins: the NexScript compiler, the
Host API schema, project templates and the `nexpanel` developer CLI. None of
this package is deployed to a target VPS; target hosts run only the core
binary and `.nxp` plugin packages.

## Layout

| Path | Purpose |
|---|---|
| `nexscript/` | Lexer, parser, compiler and static checks; compiles `.nxs` to `internal/plugin/nvm.Module` |
| `nexscript-language-spec.md` | Language reference for the supported NexScript subset |
| `host-api.schema.json` | Machine-readable Host API capabilities, operations, risk, platforms, permissions and examples |
| `host_api.md` | Generated from the schema (`RenderHostAPIDoc`); do not edit by hand. Provider capabilities are marked "Provided by: plugin" |
| `templates/` | Seven embedded project scaffolds used by `nexpanel plugin init` |
| `cli/` | Implementation of the `nexpanel` commands (used by `cmd/nexpanel` and `tools/nexpanelectl`) |
| `schema.go` | Embedded schema loader and schema validation helpers |

## Developer CLI

Build/run the CLI with Go 1.24 (standard library only):

```bash
go run ./cmd/nexpanel version
go run ./cmd/nexpanel plugin init my-plugin --template=crud
cd my-plugin
go run ../../../cmd/nexpanel plugin test
go run ../../../cmd/nexpanel plugin dev
go run ../../../cmd/nexpanel plugin build --release
go run ../../../cmd/nexpanel plugin pack
go run ../../../cmd/nexpanel plugin validate dist/my-plugin-1.0.0.nxp
go run ../../../cmd/nexpanel plugin menu validate
go run ../../../cmd/nexpanel plugin menu preview --no-serve
go run ../../../cmd/nexpanel plugin api list
go run ../../../cmd/nexpanel plugin api explain system.service.control
go run ../../../cmd/nexpanel plugin doctor
go run ../../../cmd/nexpanel market prepare-publish --market=official --repository=https://github.com/you/my-plugin
go run ../../../cmd/nexpanel user create --data-dir /var/lib/nexpanel --username admin --password '...' --role owner
```

`tools/nxc` is a smaller standalone compiler wrapper:

```bash
go run ./tools/nxc -o module.nvm source/main.nxs
go run ./tools/nxc -check source/main.nxs
```

`tools/nexpanelectl` shares the same CLI implementation for compatibility
with the historical tool name.

## Commands

### `plugin init <name>`

Creates `./<name>` (or `<--dir>/<name>`) from a template. Supported templates
are `hello`, `read-only`, `crud`, `service-manager`, `long-task`,
`scheduled-job` and `event-listener`. Existing files are never overwritten.
The generated project contains `plugin.json`, `source/main.nxs`,
`ui/index.html` and `README.md`, and always compiles.

### `plugin test`

Validates the manifest, compiles every `source/*.nxs` (main.nxs required),
validates the NVM module, checks that entrypoints are exported, checks host
call names and capability declarations, verifies the UI entry exists and
checks package file constraints. It does not write artifacts.

### `plugin build [--release]` / `plugin pack`

`build` and `pack` do the same thing: compile sources to `module.nvm`, write
it into the project directory, and create a reproducible package at
`dist/<id>-<version>.nxp` (fixed 1980-01-01 timestamps, sorted entries, stable
permissions). `--release` marks the build as a release build; package contents
remain reproducible. The package contains `plugin.json`, `module.nvm`, `ui/**`,
`assets/**`, `migrations/**`, `README.md` (if present) and
`SIGNATURE.ed25519` (if present). Native binaries, shell/PowerShell/batch
scripts and source files are rejected or excluded.

### `plugin validate <dir|package.nxp> [--builtin]`

Validates a directory or a `.nxp` package:

* manifest and UI/navigation declaration (icons, group namespace, unique
  ids/routes/order, required capabilities declared),
* NVM module decoding and verification, entrypoints exported,
* no forbidden native binaries/scripts,
* UI entry present,
* module/package paths are relative and safe (no traversal, absolute paths,
  drive prefixes, duplicate entries, symlinks or special files),
* package size/count limits,
* capability and Host API use are declared (source-level for project
  directories, module constants/`CALL_HOST` inspection for built packages),
* `panel.core.invoke` calls name a literal capability and operation, except
  that plugins with a non-empty manifest `provides` list may pass a dynamic
  operation (the capability must still be literal and declared),
* for directories with source, the existing `module.nvm` must match the
  current source (run `plugin build` after edits).

The historical `--builtin` flag means "allow the official `core.*` namespace"
for release tooling; the namespace is rejected otherwise. `core.*` plugins are
published through the official plugin market and are not embedded in the core
binary.

### Service providers and provider capabilities

Official service plugins export high-level capabilities (for example
`container.read` or `backup.stream`) to other plugins. Their manifest declares
`provides` entries with `{capability, version, entrypoint, operations}` and
consumers declare `requires` entries with `{capability, version}`; each
required capability must also be listed in `capabilities` for approval.
`provides` is accepted only for capabilities marked `"provider": true` in
`sdk/host-api.schema.json` (`sdk.HostAPISchema.ProviderCapabilityIDs()`);
low-level core primitives such as `container.runtime`, `database.client`,
`system.account.*` and `filesystem.*` are not provider-marked and remain
ordinary Host API capabilities.

The manifest's `operations` list is a required operation whitelist enforced by
the provider router. At most one active provider may serve a capability;
consumers cannot be enabled without a satisfying active provider, and a
provider cannot be disabled while another plugin requires its capability.
The user must hold the provided capability and the consumer plugin must be
approved for it; the provider plugin's own Host API calls use the provider's
approved capabilities as service authority, while the original user is
retained for audit. See `docs/service-providers.md`.

For the same reason, the SDK quality gate permits
`panel.core.invoke("literal.capability", call.operation, call.args)` only for
plugins whose manifest has a non-empty `provides` list. The capability must
still be a literal known capability declared in `capabilities`; dynamic
capabilities remain rejected, and ordinary plugins still require literal
capability and operation strings.

### `plugin menu validate` / `plugin menu preview`

`menu validate` checks manifest navigation and prints the sorted tree.
`menu preview` prints a text tree or `--html`, and by default also serves a
static local sidebar preview on a loopback address (default
`127.0.0.1:8090`). Use `--no-serve` to print only. Preview never runs plugin
code.

### `plugin api list` / `plugin api explain <capability>`

Reads the embedded `host-api.schema.json`. `list` prints host calls and a
capability table (`--json` prints the raw schema). `explain` prints risk,
confirmation requirement, platforms, operations, argument schema, examples and
errors; it also accepts a host call name such as `panel.core.invoke`.

### `plugin doctor`

Checks the Go toolchain (>= 1.24), Host API schema, manifest, presence of
`source/main.nxs`, compilation and static checks, `module.nvm` validity and
freshness, UI entry and README. It returns non-zero when a check fails.

### `plugin dev`

Starts the local development host (`tools/devhost`) on a loopback address. It
serves a small Shell preview with a sandboxed iframe, compiles on each state
poll, executes plugin methods in the real NVM with deterministic Mock Host
data, and live-reloads the iframe when `.nxs`, UI or manifest files change.
The dev host never executes host commands or performs network requests for a
plugin. `--real-os` is intentionally unsupported and rejected. See
`tools/devhost/README.md`.

### `market prepare-publish`

Builds the plugin (unless `--no-build`), hashes the `.nxp`, and emits a market
plugin record matching architecture section 6.8 to stdout or `--out`. It
requires `--repository=https://...`; artifact and signature URLs default to
GitHub release URLs for `v<version>`.

Without `--key-file` the record is intentionally unsigned: `key_id` is a
placeholder (`UNSIGNED-PLACEHOLDER` by default) and a
`<artifact-base>.sig.placeholder` file is written for the release process. It
never creates a fake `.sig`. With `--key-file` (Ed25519: PKCS#8 PEM, base64
seed/private key or raw 64-byte key) and `--key-id`, it signs canonical JSON
`{"id","sha256","version"}` and writes `<artifact-base>.sig` using the shared
`internal/market/signature` implementation. Private keys must never be
committed to plugin or market repositories.

### `user create`

Opens the panel data directory via `internal/storage` and creates a user with
`internal/auth` (PBKDF2 password hash), using the fixed role model. It is the
CLI path for bootstrapping the first owner. `--role` must be one of `owner`,
`admin`, `operator`, `auditor`, `readonly`; passwords need at least 8
characters.

## Generated Host API documentation

`sdk/host_api.md` is generated from the schema:

```go
sdk.RenderHostAPIDoc()
```

A small program that writes this string to `sdk/host_api.md` is sufficient to
regenerate it; `sdk` tests fail when the committed document is stale.

## Official plugin test fixtures

The files under `builtin-plugins/` are a test-fixture snapshot of the official
plugins from `plugins/core/` in the
[`nexpanel-plugins`](https://github.com/zhangsen0/nexpanel-plugins) monorepo.
They use the same NexScript compiler and Host API as third-party plugins and
are used by core/SDK tests only. Production `paneld` embeds and loads no
plugin implementations: all official `core.*` plugins are signed market packages.
Missing core plugins are automatically preinstalled at their latest stable
version from the official market during setup/first start and are updated
independently thereafter. Do not treat the fixture directory as a runtime
plugin source snapshot.

## Tests

```bash
go test ./sdk/... ./cmd/nexpanel/... ./tools/nexpanelectl/... ./tools/nxc/... ./tools/devhost/...
go vet ./sdk/... ./cmd/nexpanel/... ./tools/...
```

The SDK tests include runtime execution of compiled modules in the real NVM,
all fixture-plugin compilations, all seven templates, reproducibility of
packages and negative tests for traversal/forbidden files/undeclared
capabilities/unsigned records.

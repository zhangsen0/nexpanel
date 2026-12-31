# internal/containers

Core implementation of the `container.runtime` primitive used by the
`core.container-service` provider. It exposes container operations backed by a
locally installed **Docker** or **Podman** CLI. It is a standalone package with
no dependency on the broker, core, RBAC, SDK or plugins.

```go
type Options struct {
    ToolDirs       []string
    CommandTimeout time.Duration
    MaxOutputBytes int64
}

func New(opts Options) *Service
func (s *Service) Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error)
```

## Runtime discovery

- Executables are searched by name (`docker`, then `podman`) in a fixed set of
  system directories only. On Linux these are `/usr/local/sbin`, `/usr/local/bin`,
  `/usr/sbin`, `/usr/bin`, `/sbin`, `/bin`; on Windows the fixed system and
  Docker/Chocolatey install directories (including `%ProgramFiles%\Docker\Docker\resources\bin`,
  `%ProgramData%\DockerDesktop\version-bin`) are searched for `docker.exe` / `podman.exe`.
- The process `PATH` is **never** used for discovery.
- When `Options.ToolDirs` is non-empty it replaces the system list. This exists
  for tests so a fake runtime can be injected without affecting production.
- A candidate must be an executable regular file (symlinks are resolved by
  `os.Stat`). Docker is preferred when both are installed.
- If neither executable exists, operations return
  `UNSUPPORTED` (`errs.Unsupported`) with a clear reason. No operation fakes
  success.
- `status` runs only `<runtime> --version`; it does **not** contact the daemon.
  The first real daemon call (`list`, `inspect`, controls, ...) returns
  `OS_OPERATION_FAILED` when the daemon/socket is unavailable.
- No fallback from a present Docker to Podman is attempted if Docker fails.

`status` result: `{ "runtime": "docker"|"podman", "path": "/abs/path", "version": "27.1.1" }`.

## Operations

All results are JSON-serializable (`map[string]any`, slices, strings, bools and
numbers). Unknown operations and unknown argument keys are rejected with
`INVALID_ARGUMENT`.

| Operation | Arguments | Runtime argv | Result |
|---|---|---|---|
| `status` | none | `<rt> --version` | `{runtime, path, version}` |
| `runtime_install` | `runtime` (`docker` \| `podman`, default `docker`) | 系统包管理器或 Docker 静态二进制 / Windows Docker Desktop | `{ok, runtime, installed, version, path, service_started, steps[], warning?}` |
| `runtime_mirrors` | `mirrors` (string[]), `ghcr_mirrors` (string[]) | 写入 `/etc/docker/daemon.json`（Windows 为 `%ProgramData%\Docker\config\daemon.json`）并重启 Docker | `{ok, docker_configured, path, changed, restarted, warning?}` |
| `list` | `all` (bool, default **true**), `limit` (int, 0..10000, 0 = no limit) | `<rt> ps [-a] --no-trunc --format '{{json .}}'` | `{runtime, containers: []map, count}` |
| `images` | none | `<rt> images --no-trunc --format '{{json .}}'` | `{runtime, images: []map, count}` |
| `volumes` | none | `<rt> volume ls --format '{{json .}}'` | `{runtime, volumes: []map, count}` |
| `networks` | none | `<rt> network ls --format '{{json .}}'` | `{runtime, networks: []map, count}` |
| `inspect` | `id` | `<rt> inspect <id>` | `{runtime, objects: []any, count}` |
| `logs` | `id`, `tail` (int, default 200, 1..10000), `timestamps` (bool) | `<rt> logs --tail <n> [--timestamps] <id>` | `{runtime, id, logs, truncated}` |
| `start` | `id` | `<rt> start <id>` | `{runtime, id, action, success: true}` |
| `stop` | `id`, `timeout` (int seconds, 0..86400) | `<rt> stop [--time <n>] <id>` | `{runtime, id, action, success: true}` |
| `restart` | `id`, `timeout` (int seconds, 0..86400) | `<rt> restart [--time <n>] <id>` | `{runtime, id, action, success: true}` |
| `kill` | `id`, `timeout` (int seconds, 0..86400) | `<rt> kill <id>` | `{runtime, id, action, success: true}` |
| `remove` | `id`, `force` (bool), `volumes` (bool) | `<rt> rm [--force] [--volumes] <id>` | `{runtime, id, action, success: true}` |
| `image_pull` | `name` (image reference) | `<rt> pull <name>` | `{runtime, name, action, success: true}` |
| `image_remove` | `name` (image reference), `force` (bool) | `<rt> rmi [--force] <name>` | `{runtime, name, action, success: true}` |
| `volume_create` | `name` | `<rt> volume create <name>` | `{runtime, name, action, success: true}` |
| `volume_remove` | `name` | `<rt> volume rm <name>` | `{runtime, name, action, success: true}` |
| `network_create` | `name` | `<rt> network create <name>` | `{runtime, name, action, success: true}` |
| `network_remove` | `name` | `<rt> network rm <name>` | `{runtime, name, action, success: true}` |
| `create` | container spec (see below) | `<rt> create ... -- <image> [command...]` | `{runtime, id[, name]}` |
| `run` | container spec (see below) | `<rt> run -d ... -- <image> [command...]` | `{runtime, id[, name]}` |

Notes:

- `list` defaults to `all=true` (matching `ps -a`). Pass `all: false` to list
  only running containers. `limit` is applied to the parsed result in the
  service, after fetching the full list; the runtime command is unchanged.
  The runtime command is not given a limit flag so it behaves identically on
  Docker and Podman.
- `images`/`volumes`/`networks` parse one JSON object per line. Empty output is
  a valid empty list. A malformed line or an output-limit overflow is an
  `OS_OPERATION_FAILED` error rather than a partial result.
- `inspect` decodes the runtime's JSON array into `objects` (normally one
  object).
- `logs` merges stdout and stderr into `logs` (both are container output). The
  captured stream is bounded by `MaxOutputBytes`; when the limit is reached the
  result has `truncated: true` and contains only the captured prefix. It is
  never a command error by itself. Invalid UTF-8 is replaced with U+FFFD.
- Container `id` accepts a full/short hexadecimal ID or a container name
  matching the object-name grammar.
- `stop`/`restart` use the runtimes' `--time` seconds flag.
- Docker and Podman `kill` have no grace-period or timeout flag (they send a
  signal immediately), so `kill`'s optional `timeout` is used as this client
  invocation's deadline in seconds. `0` falls back to `CommandTimeout`.
- `create`/`run` return the container ID from a temporary `--cidfile` created
  under the system temp directory with mode 0700 and removed after reading.
  A caller-supplied `name` is returned; no name is generated. `run` is always
  detached (`-d`).

## create/run spec

Required: `image`. Optional fields:

| Field | Type | Rules |
|---|---|---|
| `name` | string | `[A-Za-z0-9][A-Za-z0-9_.-]{0,127}`, no leading `-` |
| `command` | []string | each arg a string; no control characters/NUL; args may start with `-` and are placed after `--` |
| `env` | map[string]string | keys `[A-Za-z_][A-Za-z0-9_]*`; values no control chars; max 256 entries |
| `ports` | list of `{host, container, protocol?}` | both ports required integers 1..65535; protocol `tcp` (default) or `udp`; max 128 |
| `volumes` | list of `{source, target, read_only?}` | target must be an absolute clean path (not `/`); source a named volume or path; no `:`, `,`, `..` segments or leading `-`; max 128 |
| `labels` | map[string]string | keys `[A-Za-z0-9][A-Za-z0-9._/-]*`; values no control chars; max 256 entries |
| `network` | string | same grammar as a name, no leading `-` |
| `restart` | string | `no`, `always`, `unless-stopped`, `on-failure`, `on-failure:N` (1..1000000) |
| `privileged` | bool | adds `--privileged` when true |
| `memory_limit_mb` | int | 1..1048576 (1 TiB) |
| `cpus` | number | > 0 and <= 4096; finite, integer or fractional |
| `hostname` | string | letters/digits/`.`/`-`, 1..253 chars, no leading `-` |
| `user` | string | `user` or `user:group`, each `[A-Za-z0-9_][A-Za-z0-9_.-]*`, no leading `-` |
| `working_dir` | string | 1..4096 chars, no control chars, no leading `-` |

Image references allow registry host/port, path, `:tag` and `@digest`
characters (`A-Za-z0-9._:/@+-`), must start with an alphanumeric character,
cannot be empty, contain whitespace/control/other shell characters, and are
limited to 512 characters.

Validation is strict: unknown fields are rejected, wrong JSON types are
rejected, numbers must be actual numbers (integer fields reject fractional
values), and every string field rejects control characters. No shell parsing
or shell quoting is used anywhere.

## Security and execution model

- Commands are executed with `exec.CommandContext` and an explicit argv. No
  shell (`sh -c`, `cmd /c`) is ever used in production.
- Every value is passed as a separate argv element. For `create`/`run`, all
  runtime options come before `--`, and the image plus container command come
  after it, so a container command beginning with `-` cannot become a runtime
  option.
- IDs, names, images, hostnames, users, networks and restart policies are
  validated before invoking the runtime; leading `-` is rejected for all of
  them.
- The environment is a strict allowlist: `PATH` is replaced with the fixed
  system path and only `HOME`, locale variables, Docker/Podman connection and
  config location variables are forwarded. All other parent variables
  (secrets, cloud credentials, tokens) are dropped.
- The working directory is fixed to `/`.
- Each invocation has a timeout. `Options.CommandTimeout` applies to every
  operation (default 60s); `kill`'s optional `timeout` can shorten its own
  invocation deadline. `exec.CommandContext` kills the runtime process on
  timeout/cancellation, and a bounded `WaitDelay` prevents inherited I/O pipes
  from hanging the caller.
- Stdout and stderr are captured through a bounded buffer (`MaxOutputBytes`,
  default 1 MiB, per command). Excess bytes are discarded and marked
  truncated. JSON-returning operations fail with `OS_OPERATION_FAILED` if
  stdout was truncated rather than returning a partial list.
- Runtime stderr is used only for classification. Error messages are built
  from fixed reason strings and never include raw stdout/stderr; only the
  process exit code is attached as `native_code`.
- Failure mapping:
  - daemon/socket unavailable -> `OS_OPERATION_FAILED`, retryable
  - no such container/image/volume/network, manifest unknown -> `NOT_FOUND`
  - conflict/already in use/already exists -> `CONFLICT`
  - unknown flag / invalid reference / bad request -> `INVALID_ARGUMENT`
  - permission denied / auth failure -> `OS_OPERATION_FAILED`
  - timeout -> `TASK_TIMEOUT` (retryable); context cancellation -> `TASK_CANCELLED`
  - unknown operation/argument/spec error -> `INVALID_ARGUMENT`
  - no docker/podman executable -> `UNSUPPORTED`

## Tests

`go test ./internal/containers` uses fake executable shell scripts in
temporary `ToolDirs`. No Docker or Podman installation, daemon or socket is
required. The scripts are test fixtures only; production code never invokes a
shell. Tests cover runtime detection/preference, status without the daemon,
JSON list parsing and limits, inspect, logs, all control/resource operations,
image reference handling, create/run argv building (including `--cidfile` and
`--`), strict validation, failure mapping without output leaks, minimal
environment, output caps, command timeouts and context cancellation.

## Limitations

- No `exec`, `attach`, interactive/TTY, stdin streaming, log following, or
  streaming APIs. `logs` is a bounded snapshot.
- No Compose, stack, build, swarm, secret/config, plugin or registry-login
  operations. Pull authentication relies on the runtime's own config
  (`DOCKER_CONFIG`/`HOME`) forwarded in the environment.
- No options beyond the documented spec (no entrypoint override, env-file,
  custom networks setup, port IP binding, restart-policy files, health checks,
  devices, capabilities, security options, resource limits other than memory
  and CPU, etc.).
- `run` is always detached; `create` does not start the container.
- Container names are never generated. `create`/`run` require the runtime to
  write `--cidfile`; if the runtime succeeds but the file is missing/invalid,
  the operation reports an error. No automatic cleanup of a partially created
  container is attempted if a create/run command times out or is cancelled.
- `list`'s `limit` is applied client-side after parsing the full list.
- `kill` has no grace period/signal argument; the optional timeout is only the
  client invocation deadline, not a runtime kill timeout.
- Runtime output from mutations (pull/start/stop/...) is discarded; success
  only indicates exit code 0 and a structured success map.
- No daemon discovery beyond invoking the selected CLI with its allowlisted
  environment; remote Docker/Podman endpoints are reachable only through the
  forwarded connection variables.


## Runtime installation

`runtime_install` supports:

- Linux package managers: `apt-get` (docker.io/docker-ce/docker), `dnf`/`yum`
  (Docker CE via the Aliyun mirror repo for CentOS/RHEL/Fedora families, with
  distribution package fallbacks), `zypper` (openSUSE/SLES), `pacman`
  (Arch/Manjaro), `apk` (Alpine), `emerge` (Gentoo), `xbps-install` (Void) and
  `eopkg` (Solus).
- Universal Linux fallback: if no package manager is available or installing
  fails, Docker static binaries are downloaded (Aliyun Docker CE mirror), safely
  extracted into `/usr/local/bin`, and systemd units are written when systemd is
  PID 1.
- Service management: `systemctl`, `service`, OpenRC (`rc-service`/`rc-update`),
  runit (`sv`).
- Windows: Docker Desktop via `winget`, Chocolatey, or the official Docker
  Desktop installer (WSL2 backend), then starts the backend service / Docker
  Desktop and waits for `docker info` to become ready.

`runtime_mirrors` updates Docker's `registry-mirrors` while preserving all other
keys in `daemon.json` and restarts Docker when the list changes. Docker requires
mirror URLs with a scheme, so bare hosts are written as `https://<host>`.
On Windows the file is written but Docker Desktop must be restarted to apply it.

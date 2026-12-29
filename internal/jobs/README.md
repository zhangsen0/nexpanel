# internal/jobs

Persistent, bounded job queue and scheduler. Standard library only.

## API

```go
type Handler func(ctx context.Context, job *Job, rt Runtime) error
type Runtime interface {
    Progress(int)
    Log(level, msg string)
    Cancelled() bool
}

NewManager(st *storage.Store, bus *events.Bus, opts Options) (*Manager, error)
(*Manager) Register(name string, h Handler, plugins ...string) error
(*Manager) Submit(spec Spec) (*Job, error)
(*Manager) Get(id string) (*Job, error)
(*Manager) List(limit int) ([]*Job, error)
(*Manager) Cancel(id string) error
(*Manager) Start()
(*Manager) Close() error
(*Manager) Logs(id string, offset, limit int64) ([]byte, error)
```

`Spec{PluginID, UserID, Handler, Args json.RawMessage, RequestID}`.
`Job` holds the architecture 11.3 fields (`id`, `plugin_id`, `handler`,
`state`, `progress`, `created_at`, `updated_at`, `request_id`, `log_ref`) plus
`user_id` (carried from `Spec`), `args`, `log_size`, `error_code` and
`retry_count`. States: `QUEUED`, `RUNNING`, `WAITING_CONFIRMATION`,
`SUCCEEDED`, `FAILED`, `CANCELLED`, `ROLLING_BACK`, `ROLLED_BACK`.

`Options{JobsDir, MaxQueue, Workers, PerPlugin, DefaultTimeout, MaxRetries}`.
Defaults: `JobsDir="jobs"`, queue 128, 2 global workers, 1 per plugin, 30 min
timeout, 3 retries. Hard caps: 32 workers, 100000 queue, 32 per plugin.
`Options.Resolve()` applies these.

## Behavior

* Jobs are persisted as JSON in storage namespace `core.jobs` (key = job ID)
  on submit and every state/progress transition.
* `Register` must be called before `Submit` for a handler name; optional
  `plugins` restrict which `PluginID`s may use it (empty = any, including core
  jobs with empty plugin id). Passing a `nil` handler is rejected.
* `Submit` rejects a full queue with `CONFLICT`, unknown handler with
  `NOT_FOUND`, and disallowed plugin with `PERMISSION_DENIED`.
* `Start` launches `Workers` goroutines. Per-plugin concurrency limits apply
  to non-empty plugin IDs; core jobs (empty plugin id) are bounded only by the
  global worker count.
* `Cancel` propagates through the job context. Running jobs finish as
  `CANCELLED` with `TASK_CANCELLED`; queued/waiting jobs are cancelled
  immediately; cancelling terminal jobs returns `CONFLICT`.
* Timeouts produce `FAILED` with `TASK_TIMEOUT`.
* Retryable handler errors (`*errs.Error` with `Retryable`) and interrupted
  RUNNING jobs are retried up to `MaxRetries`, incrementing `RetryCount`;
  permanent errors become `FAILED` with the handler's error code (or
  `INTERNAL_ERROR`). Handler panics are recovered and become `INTERNAL_ERROR`.
* On startup, persisted `RUNNING` jobs become `QUEUED` (retry counted) or
  `FAILED` when retries are exhausted. `WAITING_CONFIRMATION` is preserved.
* `Close` cancels running contexts, records interrupted jobs back as `QUEUED`
  for restart recovery, waits for workers and is idempotent.
* Job logs are append-only files `<JobsDir>/<job-id>.log` (mode `0600`,
  directory `0700`). Each `Runtime.Log` call appends one bounded line; newlines
  in messages are flattened. `Logs` reads a bounded page (default 64 KiB, max
  1 MiB) with `ReadAt`, never the whole file; missing files return empty.
* `List` returns newest-first snapshots (default 100, max 1000); `Get`/`List`
  return copies safe for callers. Job progress/state changes publish `job`
  events on the bus.

Tests cover submit/run/progress/log/cancel, timeout, queue full, persistence
and crash recovery, log paging, per-plugin and global concurrency limits,
retries, registration validation, `Close` recovery and graceful shutdown.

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

ParseSchedule(expr string) (*Schedule, error)
(*Schedule) Next(after time.Time) time.Time
```

`Spec{PluginID, UserID, Handler, Args json.RawMessage, RequestID, Schedule}`.
`Job` holds the architecture 11.3 fields (`id`, `plugin_id`, `handler`,
`state`, `progress`, `created_at`, `updated_at`, `request_id`, `log_ref`) plus
`user_id` (carried from `Spec`), `args`, `log_size`, `error_code` and
`retry_count`, plus `schedule` and `next_run_at` for recurring jobs.
States: `QUEUED`, `RUNNING`, `WAITING_CONFIRMATION`, `SUCCEEDED`, `FAILED`,
`CANCELLED`, `ROLLING_BACK`, `ROLLED_BACK`.

`Options{JobsDir, MaxQueue, Workers, PerPlugin, DefaultTimeout, MaxRetries,
ScheduleTick}`. Defaults: `JobsDir="jobs"`, queue 128, 2 global workers, 1 per
plugin, 30 min timeout, 3 retries, scheduler tick 100ms (minimum 1ms). Hard
caps: 32 workers, 100000 queue, 32 per plugin. `Options.Resolve()` applies
these.

## Schedules

`Spec.Schedule` is optional and backward compatible:

* Empty: the job is a one-off job queued immediately with `schedule` omitted
  and `next_run_at` zero (existing behavior).
* Non-empty: the job is recurring. It is persisted with its `schedule` and
  computed `next_run_at`, and validated before submission. Invalid expressions
  return `INVALID_ARGUMENT`.

Supported expressions:

* 5-field cron: `minute hour day-of-month month day-of-week`, each field
  supporting `*`, single values, ranges `a-b`, lists `a,b,c` and steps
  (`*/n`, `a-b/n`, `a/n`). Minutes `0-59`, hours `0-23`, day-of-month `1-31`,
  month `1-12`, day-of-week `0-7` (`0` and `7` are Sunday). When both day
  fields are restricted (neither covers its full range), either matching day
  triggers the job; otherwise both must match. Expressions that can never
  match (for example February 31st) are rejected.
* Macros: `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`,
  `@annually`. Extra tokens after a macro are rejected.
* Fixed interval: `@every <duration>` using Go duration syntax (for example
  `@every 30s` or `@every 1m30s`), with duration greater than zero.

Cron expressions are evaluated in UTC. `Schedule.Next(t)` returns the first
occurrence strictly after `t` (the next matching minute boundary for cron, or
`t + duration` for `@every`).

## Schedule behavior

* Scheduled jobs are visible through `Get`/`List` with their `id`, `schedule`
  and `next_run_at`. A scheduled job waiting for its next occurrence uses the
  non-terminal `QUEUED` state and is not placed in the worker queue yet.
* `Submit` returns the job ID and does not consume a queue slot for a
  scheduled job; the global queue bound applies when the job becomes due.
  Immediate (one-off) submissions still fail with `CONFLICT` when the queue is
  full.
* `Start` launches one scheduler goroutine in addition to the worker pool. It
  uses a single ticker (`Options.ScheduleTick`) and scans recurring jobs; it
  never creates per-job goroutines. Due jobs are promoted into the normal
  bounded worker queue, so global worker concurrency, per-plugin concurrency
  and queue capacity all apply exactly as for one-off jobs.
* When a scheduled job is promoted it keeps state `QUEUED` and its
  `next_run_at` is cleared while it is queued/running (preventing duplicate
  promotion). When due, it executes through the normal worker path and
  `Runtime`/logs/events.
* After a recurring occurrence succeeds, the job returns to `QUEUED` with
  `next_run_at` computed strictly after the completion time, `error_code`
  cleared, `retry_count` reset to 0 and progress 100. It is never terminal
  (`SUCCEEDED`/`FAILED`) unless cancelled.
* After a recurring occurrence fails (handler error, panic or timeout), the
  job still returns to `QUEUED` and reschedules its next occurrence; it is
  never terminal. `error_code` records the failure (`INTERNAL_ERROR` for
  panics, `TASK_TIMEOUT` for timeouts, the handler error code otherwise) and
  `retry_count` increments as a consecutive-failure counter capped at
  `MaxRetries` (reset to 0 on the next success). Recurring jobs are not
  retried immediately; the next attempt is the next scheduled occurrence.
  Scheduler failures are contained and never stop the scheduler goroutine.
* `Cancel` on a scheduled job works in every non-terminal state: waiting for
  the next occurrence, queued due, or running. It stops future runs, clears
  `next_run_at`, sets state `CANCELLED` and `error_code` `TASK_CANCELLED`.
  Cancelling an already cancelled job is a no-op; cancelling a terminal
  one-off job returns `CONFLICT`.
* Scheduling is persisted in the existing JSON job documents. On restart,
  waiting schedules retain their `schedule` and `next_run_at`. Past-due jobs
  run promptly once (single catch-up run), then `next_run_at` is recomputed
  from the current time so there is no unbounded catch-up loop. A scheduled
  job that was `RUNNING` at a crash/shutdown is recovered to `QUEUED` with a
  fresh future `next_run_at` (never terminal); an exhausted recovery retry
  count records `INTERNAL_ERROR` but still reschedules.
* The scheduler loop is bounded: one goroutine, one ticker, one scan of
  the in-memory job map per tick; due jobs that cannot enter the full queue remain
  scheduled with their past `next_run_at` and are retried on later ticks.

## Behavior

* Jobs are persisted as JSON in storage namespace `core.jobs` (key = job ID)
  on submit and every state/progress transition.
* `Register` must be called before `Submit` for a handler name; optional
  `plugins` restrict which `PluginID`s may use it (empty = any, including core
  jobs with empty plugin id). Passing a `nil` handler is rejected.
* `Submit` rejects an invalid schedule with `INVALID_ARGUMENT`, a full queue
  (one-off jobs) with `CONFLICT`, unknown handler with `NOT_FOUND`, and
  disallowed plugin with `PERMISSION_DENIED`.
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

Tests cover schedule parsing (valid/invalid cron, macros, `@every`), JSON
backward compatibility, due execution and recurrence, cancellation, schedule
persistence and restart, past-due single catch-up, queue-bound and
per-plugin/global concurrency interactions, failure/panic/timeout
rescheduling, bounded scheduler goroutines, submit/run/progress/log/cancel,
timeout, queue full, persistence and crash recovery, log paging, per-plugin
and global concurrency limits, retries, registration validation, `Close`
recovery and graceful shutdown.

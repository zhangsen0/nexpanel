# internal/logging

Structured JSON logger built on `log/slog`, writing to a size-rotated file and
optionally mirroring to the console. Standard library only.

## API

```go
Open(dir string, opts Options) (*Logger, error)
(*Logger) Debug/Info/Warn/Error(msg string, args ...any)
(*Logger) DebugContext/InfoContext/WarnContext/ErrorContext(ctx, msg, args...)
(*Logger) Slog() *slog.Logger
(*Logger) Writer() io.Writer
(*Logger) Write(p []byte) (int, error)   // implements io.Writer
(*Logger) Close() error
(*Logger) Path() string
(*Logger) Level() slog.Level

Redact(args ...any) []any
RedactAny(v any) any
IsSensitiveKey(key string) bool
```

`Options{Level, Console, ConsoleWriter, MaxSizeBytes, MaxFiles}`. Defaults:
level `info`, 5 MiB per file, 5 files total (active + 4 backups) under
`<dir>/nexpanel.log`. Directory mode `0700`, files `0600`.

## Redaction

All structured records pass through a `slog` `ReplaceAttr` hook. Keys
containing (case-insensitive) `token`, `password`, `passwd`, `secret`,
`authorization`, `cookie`, `api_key`/`api-key`/`apikey`, `private_key`,
`privatekey`, `credential`, `session_id` have their values replaced with
`[REDACTED]`. Nested maps/slices/JSON (via `slog.Any`) are walked recursively.
`Redact` and `RedactAny` expose the same helper for callers such as the audit
recorder.

Raw `Write`/`Writer` output is written verbatim and is not redacted; use the
structured methods for untrusted data.

## Rotation

A write that would exceed `MaxSizeBytes` rotates first: active ->
`nexpanel.log.1`, older backups shift up, the oldest is removed, and a new
active file is opened. `MaxFiles` counts all files including the active one.
Writes and rotation are mutex-protected; `Close` is idempotent.

Tests cover defaults/permissions, level filtering, redaction (including
nested), rotation with multiple files and a single file, reopen/append,
console mirroring, io.Writer output and concurrent logging.

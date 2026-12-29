# internal/audit

Audit recorder for security-relevant changes. Standard library only.

## API

```go
NewRecorder(st *storage.Store, log *logging.Logger, bus *events.Bus, max int) *Recorder
(*Recorder) Record(ev Event)
(*Recorder) List(limit int) ([]Event, error)
```

`Event` carries the architecture 10.4 fields: `time`, `event_id`,
`request_id`, `user_id`, `role`, `plugin_id`, `plugin_version`, `capability`,
`operation`, `params`, `target`, `adapter`, `result`, `error_code`,
`system_code`, `duration_ms`, `confirmed`, `approved_by`, `approved_at`.

## Behavior

* Events are stored in storage namespace `core.audit`. Keys are
  `YYYYMMDDTHHMMSS.NNNNNNNNNZ/<event-id>`, so sorted keys are chronological.
* `Record` fills `time` (UTC now) and a random `audit-<hex>` `event_id` when
  omitted, redacts sensitive fields in `params` and `system_code` via
  `logging.RedactAny`, persists the event, appends a structured `audit`
  record to the logger, and publishes the event on the bus topic `audit`.
* `max` bounds retained events (default `DefaultMax` = 10000). Excess oldest
  events are deleted from storage and from the in-memory index.
* `List` returns newest-first events, default 100 and max 1000. It lazily
  loads existing keys at first use, so a new recorder sees persisted history.
* `Record` has no error return: storage/load failures are written as error
  records to the logger (when present), and are surfaced by a later `List`.
* A read-only or closed store never causes a panic; records fail and are
  logged.

Tests cover persistence, log and bus publication, redaction, retention and
ordering, generated IDs/timestamps, concurrent records, lazy reload, and
failure paths for closed/read-only stores.

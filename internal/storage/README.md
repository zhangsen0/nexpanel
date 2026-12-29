# internal/storage

Embedded WAL + snapshot key/value store for NexPanel. Standard library only;
no SQL, no external dependencies.

## API

```go
Open(dir string, opts Options) (*Store, error)
(*Store) Get(ns, key string) (json.RawMessage, bool, error)
(*Store) GetJSON(ns, key string, dst any) (bool, error)
(*Store) Put(ns, key string, value any) error
(*Store) Delete(ns, key string) error
(*Store) Batch(ns string, ops []Op) error
(*Store) List(ns, prefix string) ([]Item, error)
(*Store) Snapshot() error
(*Store) Close() error
(*Store) ReadOnly() bool
```

`Options{SnapshotEvery, SnapshotInterval, ReadOnly}`. `SnapshotEvery` defaults
to 1000 committed WAL records; a positive `SnapshotInterval` adds time-based
compaction.

## On-disk format

Data directory files (dir mode `0700`, files `0600`):

* `state.wal` — records `u32 length | u64 seq | u8 type | payload | u32 crc32`,
  where `length` is the payload length and CRC-32 (IEEE) covers `seq`, `type`
  and `payload`. Type 1 = put batch, type 2 = delete batch. JSON payload:
  `{"ops":[{"type":"put","ns":"...","key":"...","value":...}]}`.
* `snapshot.dat` — magic `NPSNAP01`, `u32` payload length, JSON payload, CRC.
  Written to `snapshot.dat.tmp`, fsynced, then renamed. The previous snapshot
  is kept as `snapshot.dat.bak`.
* The WAL is reset after each snapshot via a fresh `state.wal.tmp` + rename.

## Recovery

* Missing `state.wal` / `snapshot.dat` is an empty store.
* An incomplete **final** WAL record (partial header, payload or checksum) is
  truncated when opened for writing.
* Checksum, type, length or payload corruption — including in the middle of
  the log — never modifies the files. `Open` returns the partially loaded store
  in read-only mode together with an `*errs.Error` with code
  `STORAGE_CORRUPTED`. Writes then return `ErrReadOnly` (same code).
* `Options.ReadOnly` opens without creating or truncating files and rejects
  writes.
* A corrupt snapshot also yields read-only mode with `STORAGE_CORRUPTED`.

Empty namespaces and keys are rejected with `INVALID_ARGUMENT`. `Batch` is a
single atomic WAL record; operations may use the `Batch` namespace or supply
their own. Missing-key `Delete` is an idempotent no-op record.

The store is safe for concurrent use and serializes commits with a mutex.
Tests cover round trips, batch atomicity, reopen, truncated final records,
middle-record corruption, snapshot/compaction, `List`, read-only rejection and
concurrent use.

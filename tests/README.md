# Tests

The executable test suites live next to the code they verify:

- `internal/httpserver/server_test.go` — HTTP auth, CSRF, navigation, plugin
  execution, file manager permissions, builtin protection and market-source
  aliases.
- `internal/plugin/nvm/*_test.go` — bytecode verifier, interpreter, resource
  limits, host-call boundary and alloc bounds.
- `internal/storage/*_test.go` — WAL/snapshot/crash recovery.
- `internal/market/**/*_test.go` — signatures, safe extraction, downloader
  policy and GitHub source resolution.
- `internal/updater/*_test.go` — signed metadata, staging, self-test, atomic
  apply/rollback and concurrency.
- `internal/osadapter/**/*_test.go` — Linux, mock and Windows compile checks.
- `sdk/**` and `tools/**` — compiler, SDK CLI, templates, dev host and builtin
  plugin artifact consistency.

`tests/integration` records how to run the external Linux/VM and browser
checks; those require a target host and are not run by plain `go test ./...`.
See `docs/test-evidence.md` for the results of the 0.1.0 delivery.

Run everything locally with:

```bash
CGO_ENABLED=0 ./scripts/check-stdlib-only.sh
go test ./...
go vet ./...
```

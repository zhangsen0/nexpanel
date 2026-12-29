# updater

Core self-update: signed metadata verification, artifact selection, staged
download with verification and `--self-test`, atomic replacement and rollback.
No dependency on the storage or HTTP packages; state and audit are injected.

## API

- `NewUpdater(Options) (*Updater, error)` with `Options{RootDir, StagingDir,
  RollbackDir, BinaryPath, StateStore, Audit, Downloader, TrustedKeys,
  SelfTestTimeout}`. Defaults: staging `RootDir/updates/staging`, rollback
  `RootDir/updates/rollback`, binary `os.Executable()`, in-memory state store.
- `(*Updater).Check(ctx, Source, currentVersion, platform, trustedKeys)
  (*CheckResult, error)` fetches metadata and default `<url>.sig`, verifies the
  metadata signature with `source.TrustKeyID`, validates channel/minimum
  version, selects the platform artifact, and verifies its signature.
- `ParseMetadata`, `(*Metadata).Validate`, `VerifyMetadataSignature`,
  `VerifyArtifactSignature`, `CanonicalDescriptor`, `DescriptorFor`.
- `(*Updater).Download(ctx, meta, artifact, trustedKeys) (stagedPath, error)`:
  streams to staging via the proxy downloader, checks size and SHA-256,
  verifies artifact signature, chmods executable, runs `<staged> --self-test`
  with timeout and bounded output, then atomically finalizes. Failures clean
  the staging file.
- `(*Updater).Apply(ctx, stagedPath, meta, artifact) (*Installation, error)`:
  re-verifies staged size/hash and artifact signature, backs up the current
  binary to `rollback/<current version>/`, atomically copies+fsyncs+renames
  the replacement (same directory), saves state, restores the old binary if
  state saving fails. Mutating operations use a mutex with `TryLock`; a
  concurrent apply/rollback returns `CONFLICT`.
- `(*Updater).Rollback(ctx, version) error`: verifies the saved binary hash,
  backs up the current version, restores atomically, saves state; also rolls
  back the commit if state saving fails.
- `StateStore` (`Load`/`Save`), `Installation`, `RollbackEntry`,
  `MemoryStateStore`, `FileStateStore`.
- `AuditSink`, `AuditFunc`; events carry Action (`update.check`,
  `update.download`, `update.apply`, `update.rollback`), version, OK and
  message.

`verify metadata signature` uses canonical JSON from market/signature and the
metadata trust key. Artifact signatures are Ed25519 over the canonical
`ArtifactDescriptor{version, channel, os, arch, size_bytes, sha256}` so they
cannot be replayed across releases or channels; `key_id` selects the key.

Rollback directory layout: `<rollbackDir>/<version>/<binary basename>`, with
the expected SHA-256 stored in `Installation.Rollbacks`. Rollback paths are
derived from the rollback directory, never trusted from state.

## Platform notes

- Linux/other Unix: replacement copies the staged file to a temp file in the
  binary's directory, fsyncs, chmods 0755 and renames over the binary.
- Windows: `replaceBinary` (build tag `windows`) returns `UPDATE_FAILED` with
  a clear message; the core must use the updater subcommand to replace the
  executable after the main process exits. The package cross-compiles for
  windows/amd64.

## Tests

`go test ./internal/updater/` covers metadata parsing/validations, artifact
signature binding, Check success/up-to-date/platform/min-version/channel/
signature failures, Download success/checksum mismatch/self-test failure/
timeout/bad signature, Apply + backup + rollback and roll-forward, tampered
staged file, state-save failure restoring the binary, tampered rollback
backup, concurrent apply CONFLICT, file state store persistence and updater
option validation. Tests run real shell-script self-test fixtures on Unix.

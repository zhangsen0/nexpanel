# market/archive

Bounded, strict extraction of plugin packages. Supported extensions:
`.zip`, `.nxp` (ZIP container), `.tar`, `.tar.gz`, `.tgz`.

## API

- `Extract(archivePath, destDir string, opts Options) (Manifest, error)`
- `SafeExtract(...)` alias
- `Manifest{Format, ArchiveBytes, TotalBytes, Files, Entries}` with sorted
  `Entry{Path, Size, SHA256, Dir}`.
- `Options` may lower limits; zero values use defaults and values above the
  hard caps are clamped:
  `MaxArchiveBytes` 512 MiB, `MaxExtractedBytes` 512 MiB, `MaxFiles` 5000,
  `MaxFileBytes` 128 MiB, `MaxDepth` 32, `MaxCompressionRatio` 200.

## Safety rules

- Reject absolute paths, `..`/`.` segments, empty segments, backslashes,
  drive letters, reserved Windows device names, control characters and
  path segments ending in dot/space; reject entries deeper than `MaxDepth`.
- Reject duplicate paths and file/directory conflicts (including via O_EXCL).
- Reject all links (symlink/hardlink), devices, FIFOs, sockets and unknown tar
  entry types; only regular files and directories are accepted.
- Reject `setuid`/`setgid`/sticky archive modes; extracted files are written
  0644 and directories 0755, never preserving archive execute bits.
- Reject script/executable extensions `.so .dll .dylib .exe .sh .bash .ps1
  .bat .cmd .com .msi` (case-insensitive) and ELF, PE/MZ and Mach-O/fat magic.
- Enforce compressed input size, per-file and total extracted bytes, file
  count, depth and compression ratio. Zip ratio uses per-entry compressed vs
  uncompressed size; gzip uses tar entry size vs archive size; entries below
  4 KiB are exempt from ratio checks to avoid false positives.
- Stream copies with bounded readers (no whole-archive buffering), hash each
  file with SHA-256, fsync before commit, create parent directories without
  following symlinks, reject a symlinked destination.
- On failure, files and directories created by the call are removed;
  pre-existing destination contents are untouched. Always extract into a
  dedicated staging directory.

Errors are `*errs.Error`: `INVALID_ARGUMENT` (unsafe archive),
`REQUEST_TOO_LARGE` (limits), `UNSUPPORTED` (extension),
`OS_OPERATION_FAILED` (IO).

## Tests

`go test ./internal/market/archive/` covers zip/nxp/tar/tar.gz/tgz
extraction, hashes and modes, traversal variants, zip/tar traversal,
duplicates, links/devices/FIFO, setuid, too many files, compression bombs,
per-file/total/depth/archive limits, executable extensions and magic, corrupt
archives and cleanup on failure.

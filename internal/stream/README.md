# Core streaming and backup primitives (`internal/stream`)

This package implements the five core filesystem primitives used by backup and
provider plugins:

- `filesystem.stream`
- `filesystem.archive`
- `filesystem.copy`
- `filesystem.hash`
- `filesystem.transfer`

Every operation is authorized through an `Authorizer` and executed through the
platform `osadapter.Adapter`. The package never touches the host filesystem
directly, never shells out, and never loads a whole backup file into memory.
Large backups therefore use chunked streaming (`filesystem.stream`) or signed
HTTP transfers (`filesystem.transfer`) instead of NVM-sized single
`filesystem.read` / `filesystem.write` calls. The plugin VM limits are never
the size limit of the backup operation.

## Construction and authorization

```go
type Authorizer func(pluginID, rawPath string, write bool) (string, *errs.Error)

type Options struct {
    ChunkSize         int64
    MaxStreams        int
    StreamIdleTimeout time.Duration
    TransferTTL       time.Duration
    MaxTransferBytes  int64
}

func New(adapter osadapter.Adapter, authorize Authorizer, opts Options) *Service
func (s *Service) Invoke(ctx context.Context, capability, operation string,
    args map[string]any, ownerPlugin, ownerUser string) (any, *errs.Error)
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request)
```

The authorizer is called for every path argument, including each archive
source, archive destination, copy source/destination, hash path, transfer path
and every stream `open_read` / `open_write`. `write` is `true` for
destinations, uploads and `open_write`; it is `false` for reads. Child entries
discovered while recursing through an already-authorized directory are
validated as single path components and a destination file is never written
outside the authorized destination.

`ownerPlugin` and `ownerUser` bind stream handles and are embedded in transfer
tokens. Handles are visible only to the exact `(plugin, user)` pair that opened
them; another owner receives `NOT_FOUND`.

### Defaults

| Option | Default | Notes |
|---|---|---|
| `ChunkSize` | 512 KiB | Clamped to at most 512 KiB raw so base64 plus JSON fits the NVM limits. |
| `MaxStreams` | 16 | Total open handles per `Service`. |
| `StreamIdleTimeout` | 5 minutes | Handle expires after this much inactivity. |
| `TransferTTL` | 5 minutes | Upper bound for transfer token lifetime. |
| `MaxTransferBytes` | 4 GiB | Upper bound for an upload token's `max_bytes`. |

Archive limits are package constants: `MaxArchiveEntries = 100000` and
`MaxArchiveBytes = 64 GiB` (total uncompressed bytes). Exceeding either limit
returns `REQUEST_TOO_LARGE`.

## `filesystem.stream`

Handles are owner-bound, expire after idle timeout, are counted against
`MaxStreams`, and hold bounded memory. Expired handles are removed lazily and
by a timer. An expired write handle aborts the atomic write and removes its
temporary file.

| Operation | Arguments | Result |
|---|---|---|
| `open_read` | `{path}` | `{stream_id, size}` |
| `read` | `{stream_id, max_bytes?}` | `{stream_id, data_base64, read_bytes, eof}` |
| `open_write` | `{path, mode?}` | `{stream_id}` |
| `write` | `{stream_id, data_base64}` | `{stream_id, written}` |
| `close` | `{stream_id}` | `{stream_id, ok:true}` |

Notes:

- `read` returns raw bytes base64-encoded. `max_bytes` defaults to the chunk
  size and is capped at the chunk size; `read_bytes` is the decoded length.
  `eof` is true when the last chunk has been returned. Reading after EOF
  returns an empty chunk with `eof:true`.
- `write` decodes one base64 chunk. The decoded chunk must not exceed
  `ChunkSize`; `written` is the number of bytes acknowledged by this call.
  Chunks are applied in call order. `close` sends EOF, waits for the atomic
  adapter write to finish, and propagates the adapter's error if it failed.
  Closing a read stream only releases the handle.
- Files larger than the adapter's 4 MiB per-call read cap stream correctly:
  reads use repeated `Adapter.FilesystemRead` calls at increasing offsets,
  one bounded chunk at a time.
- Writes use `io.Pipe` plus `Adapter.FilesystemWrite(ctx, path, reader, mode)`.
  The adapter writes atomically (temp file + rename). The write runs under a
  service-owned background context with a long timeout, independent of the
  Host call that opened or closed the stream, so a slow write can finish after
  the initiating call returns. A failed/expired write leaves no destination
  file.
- `mode` is limited to permission bits `0000`–`0777`; zero/omitted defaults to
  `0644`. Existing files keep their mode when `mode` is not effective.
- `open_read` rejects directories and symbolic links. `open_write` rejects
  directories and symbolic links, refuses `/`, and requires an existing parent
  directory (except the filesystem root).

## `filesystem.archive`

| Operation | Arguments | Result |
|---|---|---|
| `create` | `{paths:[...], destination, format?}` | `{ok, destination, format, entries, files, dirs, skipped, bytes, size}` |
| `extract` | `{archive, destination, format?}` | `{ok, archive, destination, format, entries, files, dirs, skipped, bytes, size}` |

`format` is `tar`, `tar.gz` (alias `tgz`) or `zip`. When omitted it is inferred
from the destination (create) or archive (extract) filename: `.tar.gz`/`.tgz`,
`.zip`, otherwise `tar`.

### Create

- Each source is archived under its basename; directories are walked
  recursively and empty directories are included. Regular files and
  directories are preserved. File data is streamed through repeated bounded
  adapter reads.
- **Symlinks are never followed and never archived.** A symlink encountered
  while walking a directory is skipped and counted in `skipped`. A symlink
  passed as a top-level source is rejected with `PERMISSION_DENIED`, as is any
  source that is not a regular file or directory. (The adapter's portable
  `FileEntry` does not expose every special-file type; if a special file is
  opened as a regular file, the adapter read fails and archive creation fails
  cleanly rather than following or copying it.)
- The archive destination is written atomically through the adapter. A
  destination inside a source directory, a duplicate top-level basename, or
  the filesystem root as a source is rejected.
- `bytes`/`size` are the total uncompressed regular-file bytes archived;
  `entries` includes directories and skipped entries.

### Extract

- Entry names are rejected if they contain NUL, a backslash, a `:` (drive or
  stream separator), are absolute, or contain a `..` component. Entries that
  clean to the archive root (`"."` / `"./"`) are skipped. Every target is
  recomputed and re-checked against the authorized destination.
- Only regular files and directories are accepted. Symlinks, hard links,
  character/block devices, FIFOs and unknown entry types are rejected with
  `INVALID_ARGUMENT`; zip symlink/special-file modes are rejected too.
- Parent directories are created with `Adapter.FilesystemMkdir`; files are
  written with `Adapter.FilesystemWrite` (streamed through a pipe so a short
  read, checksum failure or source change aborts the atomic write). Entry
  permissions are applied with permission bits `0777`; adapter/platform
  limitations mean modification times are not preserved.
- Entry counts and total uncompressed bytes are limited by
  `MaxArchiveEntries` and `MaxArchiveBytes` before data is written. Directory
  entries never replace files and files never replace directories
  (`CONFLICT`). A failed extraction may leave earlier entries in place; it
  never writes outside the destination.

## `filesystem.copy`

`copy {source, destination, recursive?, overwrite?}` returns
`{ok, source, destination, files, dirs, bytes}`.

- `destination` is the exact target path. A file is copied to that file path.
  A directory is copied to that directory path; its contents are placed
  directly inside it. Copying a directory requires `recursive:true`.
- Symbolic links encountered as source or anywhere in a recursive walk are
  rejected with `PERMISSION_DENIED`; they are never followed. Special files
  fail cleanly when the adapter rejects the read.
- If the destination exists and `overwrite` is false, the operation returns
  `CONFLICT`. With `overwrite:true`, regular files are replaced and existing
  destination directories are merged (extra destination files are left
  alone). Type conflicts (file vs directory, symlink) are always rejected.
- A destination inside the source directory, or equal to the source, is
  rejected. Child files stream through repeated adapter reads and an exact
  length check so a shrinking source aborts instead of committing a truncated
  copy. `dirs` counts directories created; `bytes` is copied file data.

## `filesystem.hash`

`hash {path, algorithm?}` returns `{path, algorithm, hash, size}`.

`algorithm` is `sha256` (default) or `sha512`, case-insensitive; the hash is
lowercase hex. File data is streamed through repeated bounded adapter reads.
The path must be a regular, non-symlink file; the returned `size` is the number
of bytes hashed.

## `filesystem.transfer`

| Operation | Arguments | Result |
|---|---|---|
| `create_download` | `{path, expires_in_seconds?}` | `{ok:true, url, token, expires_at, method:"GET"}` |
| `create_upload` | `{path, overwrite?, mode?, expires_in_seconds?, max_bytes?}` | `{ok:true, url, token, expires_at, method:"PUT"}` |

Download creation authorizes the path for read and requires a regular,
non-symlink file. Upload creation authorizes the path for write and rejects the
filesystem root. `max_bytes` defaults to `MaxTransferBytes`; a larger request
is clamped to the configured limit. `expires_in_seconds` is clamped to
`TransferTTL`; non-positive values are rejected. `expires_at` is RFC 3339
UTC with nanoseconds. `mode` defaults to `0644` and is limited to `0777`.

### Token URL semantics

The returned `url` is relative: `/api/v1/transfers/<token>`. The token is a
bearer secret; no panel session or cookie is used. It is signed with
HMAC-SHA256 using a process-random 32-byte secret generated by `New` (so
tokens become invalid on restart) and contains:

- direction (`download` / `upload`);
- the authorized normalized path;
- plugin and user identity;
- expiry;
- upload max bytes, mode and overwrite flag (upload only);
- a random nonce.

Verification is constant-time over the HMAC and happens before payload
decoding. The token is never logged or included in error messages.

`ServeHTTP` serves:

- `GET /api/v1/transfers/<token>` — streaming download,
  `Content-Type: application/octet-stream`, `Content-Length` from the file
  size when available, and a safe attachment filename. Download tokens can be
  reused until they expire.
- `PUT /api/v1/transfers/<token>` — streaming upload. The body is streamed
  through `io.Pipe` into `Adapter.FilesystemWrite` (atomic). Both the
  `Content-Length` header (when known) and the actual bytes read are enforced
  against the token's max. An existing destination is rejected unless the
  token was created with `overwrite:true`; directories and symlinks are never
  replaced. Success returns JSON `{ok:true, path, bytes}`.
- `OPTIONS /api/v1/transfers/<token>` — CORS preflight.

Upload tokens are **one-time**: the nonce is atomically consumed by the first
verified PUT, even if that PUT is later rejected for overwrite, size or body
error. Download tokens merely expire. Tokens and URLs do not outlive the
process.

Invalid, malformed or tampered tokens return `404`; valid tokens past their
expiry return `403`. Both responses have generic JSON
`{"ok":false,"error":{"code":...,"message":"transfer is not available"}}` and
never contain the token. Other failures use JSON with an appropriate status
(`400` bad request, `403` forbidden, `404` not found, `405` method not allowed,
`409` conflict, `413` too large, `5xx` internal/adapter failures).

CORS for token URLs allows any origin (`Access-Control-Allow-Origin: *`) with
`GET, PUT, OPTIONS`, content headers, no credentials and no cookies; it exposes
`Content-Length` and `Content-Disposition`. It is safe for plugin UIs to use
top-level navigation or a privileged Shell bridge; sandboxed iframes with
`connect-src 'none'` still never receive panel cookies.

## Errors

All errors are `*errs.Error` with stable codes. Invalid arguments return
`INVALID_ARGUMENT`; unknown operations return `INVALID_ARGUMENT`; unknown
capabilities and a missing/nil adapter return `UNSUPPORTED`. Adapter errors are
propagated (for example `NOT_FOUND`, `PERMISSION_DENIED`, `CONFLICT`,
`REQUEST_TOO_LARGE`). No operation shells out to a system command.

## Tests

Tests use a temporary-root Linux adapter (`linux.New(linux.Options{Root:
t.TempDir()})`) and a test authorizer; they never touch the host filesystem
outside `t.TempDir()`. They cover large (>5 MiB) streaming reads/writes,
ownership, idle expiry, stream limits, tar/tar.gz/zip round trips, unsafe
archive entries, copy/hash, and httptest transfer downloads/uploads (large
upload, tampering, expiry, one-time uploads, overwrite and size limits, CORS).

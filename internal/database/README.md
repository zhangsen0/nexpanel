# Database Client Primitive (`internal/database`)

`internal/database` implements the core `database.client` capability. It is a
standalone wrapper around the native database command line clients:

- MySQL / MariaDB: `mysql` or `mariadb`
- PostgreSQL: `psql`

No Go SQL driver is linked, no TCP protocol is implemented here, and no shell
is invoked. The service is constructed with `New(Options)` and called through
one entry point:

```go
type Options struct {
    ToolDirs       []string      // directories searched for client binaries
    CommandTimeout time.Duration // per-client-command timeout (0 = 30s)
    MaxOutputBytes int64         // stdout capture bound (0 = 4 MiB)
}

func New(opts Options) *Service
func (s *Service) Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error)
```

`New` never probes the host or opens a connection. `Invoke` is gated by the
broker: `database.read` covers `engines`, `databases`, `tables` and `users`;
`database.manage` covers `execute`.

## Operations

| Operation | Args | Result |
|---|---|---|
| `engines` | `{}` | `[]map[string]any` with `{name, path, version?}` |
| `databases` | `{connection}` | `[]string` database names |
| `tables` | `{connection, database?}` | `[]string` table names |
| `users` | `{connection}` | `[]string` account names |
| `execute` | `{connection, sql}` | `map[string]any`: `{columns, rows, row_count, truncated}` |

Every operation except `engines` requires `connection`:

```json
{
  "engine": "mysql" | "mariadb" | "postgres",
  "host": "db.example.com",
  "port": 3306,
  "user": "app",
  "password": "secret",
  "database": "shop",
  "socket": "/run/mysqld/mysqld.sock",
  "ssl_mode": "REQUIRED"
}
```

All fields except `engine` are optional. Unknown top-level arguments and
unknown connection fields are rejected. Validation messages are static field
names and never include argument values.

### Engine detection

`engines` searches `ToolDirs` (defaulting to
`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`) for `mariadb`,
`mysql` and `psql`. It runs `--version` with the same explicit argv/minimal
environment/timeout/bounded-output helper used for queries and reports:

- `psql` as engine `postgres`;
- `mariadb` as engine `mariadb`;
- `mysql` as `mariadb` when its version output contains `MariaDB`, otherwise
  `mysql`.

A missing binary is simply absent from the list. A client whose version probe
fails is still listed without a `version` field. If both names resolve to the
same MariaDB client, only one `mariadb` entry is returned. Connection requests
for `mysql`/`mariadb` may use either compatible binary as a fallback;
`postgres` only uses `psql`.

### Metadata operations

The service sends fixed SQL on the client's stdin (never argv):

| Operation | MySQL / MariaDB | PostgreSQL |
|---|---|---|
| `databases` | `SHOW DATABASES;` | `SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY datname;` |
| `tables` | `SHOW TABLES;` with `--database=<db>` | `information_schema.tables` excluding `pg_catalog`, `information_schema`, `pg_toast`; `--dbname=<db>` |
| `users` | `SELECT user, host FROM mysql.user ORDER BY user, host;`, returned as `user@host` | `SELECT rolname FROM pg_roles ORDER BY rolname;` |

For `tables`, the top-level `database` argument overrides `connection.database`.
PostgreSQL table output is table names only; identically named tables in
different schemas appear more than once.

Metadata output is bounded too. If a listing is cut by `MaxOutputBytes` or the
10,000-row cap, the operation fails with `OS_OPERATION_FAILED` instead of
silently returning a partial list.

### execute

`sql` is validated as a non-empty string, limited to 4 MiB and rejected if it
contains NUL. It is passed **verbatim to the client's stdin**, never placed in
argv and never passed with `-e`/`-c`; a trailing newline is added if needed.

- MySQL / MariaDB: `--no-defaults --batch` (metadata adds
  `--skip-column-names`). `--raw` is intentionally **not** used: batch-mode
  escaping (`\t`, `\n`, `\r`, `\\`, `\0`) keeps tabs/newlines inside values
  from corrupting the TSV stream, and the parser unescapes each field.
- PostgreSQL: `-X -q -v ON_ERROR_STOP=1 --csv --no-password` (metadata adds
  `--tuples-only`). Fields are parsed with `encoding/csv`, so quoted commas,
  doubled quotes and embedded newlines are preserved.

Result shape:

```json
{
  "columns": ["id", "name"],
  "rows": [["1", "alice"], ["2", "bob"]],
  "row_count": 2,
  "truncated": false
}
```

`row_count` is the number of returned rows. Empty results use non-nil empty
slices. Statements without a result set (for example `UPDATE`) return empty
`columns`/`rows` and `row_count` 0.

Result bounds: `MaxOutputBytes` (stdout; stderr capture is capped at 64 KiB) and
at most 10,000 rows. If either bound is hit, complete rows are kept, an
incomplete trailing line/record is dropped, and `truncated` is `true`.

## Connection flags

MySQL / MariaDB argv:

```
--no-defaults --batch [--skip-column-names]
[--host=...] [--port=...] [--user=...] [--database=...]
[--socket=...] [--ssl-mode=<upper-case mode>]
```

PostgreSQL argv:

```
-X -q -v ON_ERROR_STOP=1 --csv --no-password [--tuples-only]
[--host=...] [--port=...] [--username=...] [--dbname=...]
```

For PostgreSQL, `connection.socket` is a socket *directory* and maps to
`--host=<dir>` (it wins over `connection.host`). `--no-password` prevents
interactive prompts and potential stdin corruption; credentials must come from
`PGPASSWORD`.

`--ssl-mode` is only passed when `ssl_mode` is supplied. PostgreSQL's
`PGSSLMODE` is passed through the environment. Allowed values are
case-insensitive:

- MySQL / MariaDB: `DISABLED`, `PREFERRED`, `REQUIRED`, `VERIFY_CA`,
  `VERIFY_IDENTITY`
- PostgreSQL: `disable`, `allow`, `prefer`, `require`, `verify-ca`,
  `verify-full`

## Validation and injection resistance

- `engine` must be `mysql`, `mariadb` or `postgres` (case-insensitive).
- `port` must be an integer (JSON float64, integer types or `json.Number`)
  from 1 to 65535. Strings, fractions, NaN and out-of-range values are rejected.
- `host`, `user`, `database`, `socket` and `ssl_mode` must be strings without
  control characters or NUL, valid UTF-8, not whitespace-only, and must not
  start with `-`. Names are length-bounded (255 bytes; socket paths 4096).
- Every client option is passed as `--option=value`, so a value can never split
  into another option. No user value is ever part of a shell command because no
  shell is used.
- `password` is a string without NUL. It is never validated as an option and is
  never put in argv.
- `sql` must be non-empty and without NUL; leading `-` is allowed because SQL
  goes to stdin.

## Credentials handling

- Passwords go **only** to the child environment: `MYSQL_PWD` for
  MySQL/MariaDB, `PGPASSWORD` for PostgreSQL. They are never in argv, SQL, logs
  or returned errors.
- The child environment is built from scratch: `PATH` (fixed tool path),
  `LANG=C`, `LC_ALL=C`, the password variable when supplied, `PGPASSFILE`
  pointed at the null device for PostgreSQL, and `PGSSLMODE` when applicable.
  Parent environment variables (including unrelated secrets) are not
  inherited.
- MySQL/MariaDB use `--no-defaults`, so `~/.my.cnf` and other option files are
  not read. psql uses `-X` (`--no-psqlrc`), `--no-password` and
  `PGPASSFILE=<null device>`, so it neither prompts on stdin nor reads
  `~/.pgpass`; credentials come only from `connection.password`.
- The service never logs. Errors contain only static messages plus a native
  exit code; raw stdout/stderr is parsed internally and discarded.

## Error mapping

| Condition | `errs.Error.Code` | Notes |
|---|---|---|
| invalid args/connection | `INVALID_ARGUMENT` | static message, no values |
| client binary missing | `UNSUPPORTED` | |
| command timeout | `TASK_TIMEOUT` | `Retryable = true` |
| caller context cancelled | `TASK_CANCELLED` | |
| client non-zero exit | `OS_OPERATION_FAILED` | `NativeCode` = exit code; message is `database operation failed` or `database authentication failed` |
| malformed client output | `OS_OPERATION_FAILED` | raw output not included |
| metadata output exceeded limits | `OS_OPERATION_FAILED` | |
| client failed to start | `OS_OPERATION_FAILED` | |

Authentication is recognized by safe stderr markers (`Access denied for
user`, `password authentication failed`, `no password supplied`, no
`pg_hba.conf` entry) and mapped to `database authentication failed`; the raw
message is never returned.

## Timeouts and process control

Each client invocation gets `context.WithTimeout` using `CommandTimeout`.
On timeout or caller cancellation, the command context kills the client. On
Unix the client also runs in its own process group and the whole group is
killed, so helper processes cannot keep stdout/stderr pipes open and block
`Wait`. A `WaitDelay` safety net closes lingering pipes. The command runner
never uses a shell.

## Security model and limitations

- `execute` is an arbitrary-SQL primitive and is intentionally **not**
  read-only. It is high risk; the broker/capability gate is the authorization
  boundary. Database-side privileges still apply (a query can, for example,
  run DDL/DML or server-side facilities such as PostgreSQL `COPY ... PROGRAM`
  if the database role permits it).
- The service itself never executes OS/shell commands and never accepts a
  shell command argument. SQL is given to the native client on stdin, so the
  client's own meta-commands are interpreted by that client (for example psql
  backslash commands such as `\!`, `\i`, `\o`, or mysql `\!`/`source`). Callers
  that allow untrusted SQL should not be approved for `database.manage`;
  server-side permissions remain the second boundary. Avoiding client-local
  file access would require a protocol client, which is explicitly out of
  scope here.
- **No multi-result sets.** Each call should contain one statement. MySQL and
  psql print headers/rows for every result set; concatenated result sets are
  not split and will be misparsed. One statement per call is the supported
  protocol.
- No persistent sessions, transactions spanning calls, async queries, cursors,
  `COPY` streaming, multi-statement scripting or interactive `\g` workflows.
- `execute` returns strings; numeric/boolean/date types are not converted.
  NULL is rendered as the client does in the chosen format and is not
  distinguished from an empty string (MySQL batch prints `NULL`; psql CSV
  defaults to an empty field).
- Results are capped at 10,000 rows and `MaxOutputBytes`; large result sets
  must be paged with `LIMIT`/`OFFSET` or a cursor outside this primitive.
- No custom TLS CA/cert/key or client-certificate settings are exposed; only
  `ssl_mode` is supported. For PostgreSQL it maps to `PGSSLMODE`; for
  MySQL/MariaDB it maps to `--ssl-mode`. Older MariaDB clients that do not
  understand `--ssl-mode` may reject that flag.
- No local socket/TLS probing or server version negotiation. `engines` reports
  client binaries, not running servers.
- No credential storage, keychain integration, `.pgpass` or `.my.cnf` reading.
- Identifiers are not quoted in metadata SQL (queries are fixed). Table names
  are returned unqualified as described above.
- Platform support follows the native client binaries found in `ToolDirs`.
  Windows also probes `<name>.exe`; process-group killing is Unix-only, and
  tests here run on Linux. On Windows, set `ToolDirs` explicitly.

## Testing

Tests never install clients and never contact a database server. They place
fake `mysql`/`mariadb`/`psql` shell scripts in temporary `ToolDirs`; the
scripts record argv, environment and stdin and emit scripted outputs/errors.
Coverage includes engine detection (including the MariaDB/MySQL shared binary),
missing clients, all metadata operations and argument/env/stdin assertions,
execute parsing for TSV/CSV, output truncation and row caps, password secrecy
in argv and errors, timeouts/cancellation, invalid connection fields, malformed
output and client failure mapping.

From the repository root (Go 1.24, standard library only):

```sh
/home/agent/go/bin/gofmt -l internal/database
/home/agent/go/bin/go test ./internal/database -count=1
/home/agent/go/bin/go vet ./internal/database
```

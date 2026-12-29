package database

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// commandResult is the bounded result of one native client invocation.
type commandResult struct {
	stdout    []byte
	stderr    []byte
	exitCode  int
	truncated bool // stdout hit MaxOutputBytes
}

// boundedBuffer keeps at most limit bytes and records whether more were
// discarded. Write always reports success so the child is never blocked or
// killed by a short capture buffer.
type boundedBuffer struct {
	buf       []byte
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(b.buf) >= b.limit {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	remaining := b.limit - len(b.buf)
	if len(p) > remaining {
		b.buf = append(b.buf, p[:remaining]...)
		b.truncated = true
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// lookTool resolves a client binary in the configured tool directories. On
// Windows the .exe suffix is also tried and executable permission bits are not
// meaningful.
func (s *Service) lookTool(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", false
	}
	names := []string{name}
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		names = append(names, name+".exe")
	}
	for _, dir := range s.toolDirs {
		if dir == "" {
			continue
		}
		for _, candidateName := range names {
			candidate := filepath.Join(dir, candidateName)
			st, err := os.Stat(candidate)
			if err != nil || st.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && st.Mode()&0o111 == 0 {
				continue
			}
			return candidate, true
		}
	}
	return "", false
}

// lookupEngine returns the client path for an engine. MySQL and MariaDB
// clients are protocol compatible, so each falls back to the other binary.
func (s *Service) lookupEngine(engine string) (string, bool) {
	var names []string
	switch engine {
	case "mysql":
		names = []string{"mysql", "mariadb"}
	case "mariadb":
		names = []string{"mariadb", "mysql"}
	case "postgres":
		names = []string{"psql"}
	default:
		return "", false
	}
	for _, name := range names {
		if path, ok := s.lookTool(name); ok {
			return path, true
		}
	}
	return "", false
}

// minimalEnv builds the child environment from scratch. Only PATH and a fixed
// C locale are inherited/forced; callers append the single password (and, for
// PostgreSQL, the SSL mode) variable.
func minimalEnv(extra ...string) []string {
	env := []string{
		"PATH=" + defaultToolPath,
		"LANG=C",
		"LC_ALL=C",
	}
	return append(env, extra...)
}

// clientEnv returns the environment for a connection. Passwords only ever
// appear here, never in argv and never in errors.
func clientEnv(conn connection) []string {
	var extra []string
	switch conn.engine {
	case "mysql", "mariadb":
		if conn.password != "" {
			extra = append(extra, "MYSQL_PWD="+conn.password)
		}
	case "postgres":
		// Never let libpq pick up a password file from the panel host; the
		// only accepted credential source is connection.password.
		extra = append(extra, "PGPASSFILE="+os.DevNull)
		if conn.password != "" {
			extra = append(extra, "PGPASSWORD="+conn.password)
		}
		if conn.sslMode != "" {
			extra = append(extra, "PGSSLMODE="+conn.sslMode)
		}
	}
	return minimalEnv(extra...)
}

// mysqlArgv contains only explicit --option=value arguments; no SQL and no
// password are ever part of it.
func mysqlArgv(conn connection, header bool) []string {
	args := []string{"--no-defaults", "--batch"}
	if !header {
		args = append(args, "--skip-column-names")
	}
	if conn.host != "" {
		args = append(args, "--host="+conn.host)
	}
	if conn.port != 0 {
		args = append(args, "--port="+strconv.Itoa(conn.port))
	}
	if conn.user != "" {
		args = append(args, "--user="+conn.user)
	}
	if conn.database != "" {
		args = append(args, "--database="+conn.database)
	}
	if conn.socket != "" {
		args = append(args, "--socket="+conn.socket)
	}
	if conn.sslMode != "" {
		args = append(args, "--ssl-mode="+conn.sslMode)
	}
	return args
}

// postgresArgv uses psql's CSV output and never prompts. The socket field
// maps to PostgreSQL's socket-directory host.
func postgresArgv(conn connection, header bool) []string {
	args := []string{"-X", "-q", "-v", "ON_ERROR_STOP=1", "--csv", "--no-password"}
	if !header {
		args = append(args, "--tuples-only")
	}
	switch {
	case conn.socket != "":
		args = append(args, "--host="+conn.socket)
	case conn.host != "":
		args = append(args, "--host="+conn.host)
	}
	if conn.port != 0 {
		args = append(args, "--port="+strconv.Itoa(conn.port))
	}
	if conn.user != "" {
		args = append(args, "--username="+conn.user)
	}
	if conn.database != "" {
		args = append(args, "--dbname="+conn.database)
	}
	return args
}

func ensureTrailingNewline(sql string) string {
	if strings.HasSuffix(sql, "\n") {
		return sql
	}
	return sql + "\n"
}

// runCommand executes one native client with explicit argv, a timeout,
// bounded output and no shell. A non-zero exit is translated into a stable
// error carrying only the native exit code; raw stdout/stderr is never part
// of the returned error.
func (s *Service) runCommand(ctx context.Context, path string, argv, env []string, stdin string) (commandResult, *errs.Error) {
	runCtx, cancel := context.WithTimeout(ctx, s.commandTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, argv...)
	configureCommand(cmd)
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	stdout := &boundedBuffer{limit: s.maxOutputBytes}
	stderrLimit := s.maxOutputBytes
	if stderrLimit > 64*1024 {
		stderrLimit = 64 * 1024
	}
	stderr := &boundedBuffer{limit: stderrLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	res := commandResult{stdout: stdout.buf, stderr: stderr.buf, truncated: stdout.truncated}

	if runCtx.Err() == context.DeadlineExceeded {
		return res, timeoutError()
	}
	if ctx.Err() != nil || runCtx.Err() == context.Canceled {
		return res, canceledError()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.exitCode = exitErr.ExitCode()
			return res, commandFailure(res.exitCode, res.stderr)
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return res, &errs.Error{
				Code:     errs.Unsupported,
				Message:  "database client is not available",
				Platform: platformName,
			}
		}
		return res, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "database client failed to start",
			Platform: platformName,
		}
	}
	return res, nil
}

func timeoutError() *errs.Error {
	e := errs.New(errs.TaskTimeout, "database client command timed out")
	e.Platform = platformName
	e.Retryable = true
	return e
}

func canceledError() *errs.Error {
	e := errs.New(errs.TaskCancelled, "database client command was cancelled")
	e.Platform = platformName
	return e
}

// commandFailure maps a non-zero exit into a stable error. It inspects stderr
// only to distinguish authentication failures; the text itself is discarded.
func commandFailure(exitCode int, stderr []byte) *errs.Error {
	message := "database operation failed"
	if isAuthFailure(stderr) {
		message = "database authentication failed"
	}
	return &errs.Error{
		Code:       errs.OSOperationFailed,
		Message:    message,
		Platform:   platformName,
		NativeCode: exitCode,
	}
}

func isAuthFailure(stderr []byte) bool {
	lower := strings.ToLower(string(stderr))
	for _, marker := range []string{
		"access denied for user",
		"password authentication failed",
		"no password supplied",
		"fe_sendauth",
		"no pg_hba.conf entry",
		"authentication failed",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// query resolves the client, runs SQL on stdin and parses the output.
func (s *Service) query(ctx context.Context, conn connection, sql string, header bool) (queryResult, *errs.Error) {
	path, ok := s.lookupEngine(conn.engine)
	if !ok {
		return queryResult{}, &errs.Error{
			Code:     errs.Unsupported,
			Message:  "database client for the requested engine is not available",
			Platform: platformName,
		}
	}

	var argv []string
	if conn.engine == "postgres" {
		argv = postgresArgv(conn, header)
	} else {
		argv = mysqlArgv(conn, header)
	}
	out, e := s.runCommand(ctx, path, argv, clientEnv(conn), ensureTrailingNewline(sql))
	if e != nil {
		return queryResult{}, e
	}
	return parseQueryOutput(conn.engine, out.stdout, out.truncated, header)
}

// listEngines probes the known clients and returns detected engines. A client
// that exists but fails its --version probe is still reported without a
// version. MariaDB and MySQL may share a binary; the mysql binary is reported
// as mariadb when its version output identifies MariaDB.
func (s *Service) listEngines(ctx context.Context) (any, *errs.Error) {
	out := make([]map[string]any, 0, 3)
	seen := map[string]bool{}
	candidates := []struct {
		binary string
		kind   string
	}{
		{"mariadb", "mariadb"},
		{"mysql", "mysql"},
		{"psql", "postgres"},
	}
	for _, cand := range candidates {
		path, ok := s.lookTool(cand.binary)
		if !ok {
			continue
		}
		version := ""
		var argv []string
		if cand.kind == "postgres" {
			argv = []string{"--version"}
		} else {
			argv = []string{"--no-defaults", "--version"}
		}
		res, e := s.runCommand(ctx, path, argv, minimalEnv(), "")
		if e != nil {
			if e.Code == errs.Unsupported {
				// The binary disappeared between lookup and exec.
				continue
			}
			if ctx.Err() != nil {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return nil, timeoutError()
				}
				return nil, canceledError()
			}
		} else {
			raw := res.stdout
			if len(bytes.TrimSpace(raw)) == 0 {
				raw = res.stderr
			}
			version = cleanVersion(raw)
		}

		name := cand.kind
		if cand.kind == "mysql" && strings.Contains(strings.ToLower(version), "mariadb") {
			name = "mariadb"
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		entry := map[string]any{
			"name": name,
			"path": path,
		}
		if version != "" {
			entry["version"] = version
		}
		out = append(out, entry)
	}
	return out, nil
}

// cleanVersion keeps the first line of --version output and strips control
// characters. Version strings are informational only.
func cleanVersion(raw []byte) string {
	text := string(raw)
	if i := strings.IndexAny(text, "\r\n"); i >= 0 {
		text = text[:i]
	}
	var b strings.Builder
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	text = strings.TrimSpace(b.String())
	if len(text) > 256 {
		text = text[:256]
	}
	return text
}

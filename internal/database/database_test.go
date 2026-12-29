package database

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type fakeSpec struct {
	version string
	stdout  string
	stderr  string
	exit    int
}

// writeFake installs an executable sh script that imitates a database client.
// It answers --version from a payload file, records argv/env/stdin into a
// fresh capture directory, then emits the configured stdout/stderr and exit
// code.
func writeFake(t *testing.T, dir, name string, spec fakeSpec) string {
	t.Helper()
	capture := t.TempDir()
	write := func(suffix, content string) string {
		path := filepath.Join(dir, name+"."+suffix)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", suffix, err)
		}
		return path
	}
	versionFile := write("version", spec.version)
	outFile := write("out", spec.stdout)
	errFile := write("err", spec.stderr)

	script := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"--version\" ]; then\n" +
		"    cat " + shellQuote(versionFile) + "\n" +
		"    exit 0\n" +
		"  fi\n" +
		"done\n" +
		"printf '%s\\n' \"$@\" > " + shellQuote(filepath.Join(capture, "argv")) + "\n" +
		"env > " + shellQuote(filepath.Join(capture, "env")) + "\n" +
		"cat > " + shellQuote(filepath.Join(capture, "stdin")) + "\n" +
		"cat " + shellQuote(outFile) + "\n" +
		"cat " + shellQuote(errFile) + " >&2\n" +
		"exit " + strconv.Itoa(spec.exit) + "\n"
	writeScript(t, dir, name, script)
	return capture
}

func writeScript(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return path
}

func writeSleepFake(t *testing.T, dir, name string) {
	t.Helper()
	writeScript(t, dir, name, "#!/bin/sh\nsleep 30\n")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func readCaptureFile(t *testing.T, capture, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(capture, name))
	if err != nil {
		t.Fatalf("read capture %s: %v", name, err)
	}
	return string(data)
}

func captureArgv(t *testing.T, capture string) []string {
	t.Helper()
	raw := strings.TrimSuffix(readCaptureFile(t, capture, "argv"), "\n")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

func captureEnv(t *testing.T, capture string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(readCaptureFile(t, capture, "env"), "\n") {
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		out[line[:idx]] = line[idx+1:]
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func hasPrefix(list []string, prefix string) bool {
	for _, item := range list {
		if strings.HasPrefix(item, prefix) {
			return true
		}
	}
	return false
}

func mustInvoke(t *testing.T, svc *Service, operation string, args map[string]any) any {
	t.Helper()
	res, e := svc.Invoke(context.Background(), operation, args)
	if e != nil {
		t.Fatalf("%s: unexpected error: %v", operation, e)
	}
	return res
}

func invokeErr(t *testing.T, svc *Service, operation string, args map[string]any) *errs.Error {
	t.Helper()
	res, e := svc.Invoke(context.Background(), operation, args)
	if e == nil {
		t.Fatalf("%s: expected error, got result %#v", operation, res)
	}
	return e
}

func strList(t *testing.T, value any) []string {
	t.Helper()
	list, ok := value.([]string)
	if !ok {
		t.Fatalf("expected []string, got %T", value)
	}
	return list
}

func TestEnginesDetection(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36 for Linux on x86_64 (MySQL Community Server - GPL)\n"})
	writeFake(t, dir, "psql", fakeSpec{version: "psql (PostgreSQL) 16.3\n"})

	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	res := mustInvoke(t, svc, "engines", nil)
	engines, ok := res.([]map[string]any)
	if !ok {
		t.Fatalf("expected []map[string]any, got %T", res)
	}
	if len(engines) != 2 {
		t.Fatalf("expected 2 engines, got %d: %#v", len(engines), engines)
	}
	byName := map[string]map[string]any{}
	for _, engine := range engines {
		name, _ := engine["name"].(string)
		byName[name] = engine
	}
	mysql, ok := byName["mysql"]
	if !ok {
		t.Fatalf("missing mysql engine: %#v", engines)
	}
	if mysql["path"] != filepath.Join(dir, "mysql") {
		t.Fatalf("mysql path = %v", mysql["path"])
	}
	if version, _ := mysql["version"].(string); !strings.Contains(version, "8.0.36") {
		t.Fatalf("mysql version = %q", version)
	}
	if _, ok := byName["postgres"]; !ok {
		t.Fatalf("missing postgres engine: %#v", engines)
	}
	if _, ok := byName["mariadb"]; ok {
		t.Fatalf("mysql version should not be reported as mariadb: %#v", engines)
	}
}

func TestEnginesMariaDBSharedBinary(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{
		version: "mysql  Ver 15.1 Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)\n",
		stdout:  "app\n",
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})

	res := mustInvoke(t, svc, "engines", nil)
	engines := res.([]map[string]any)
	if len(engines) != 1 {
		t.Fatalf("expected one shared binary engine, got %#v", engines)
	}
	if engines[0]["name"] != "mariadb" {
		t.Fatalf("shared binary reported as %q", engines[0]["name"])
	}
	if engines[0]["path"] != filepath.Join(dir, "mysql") {
		t.Fatalf("path = %v", engines[0]["path"])
	}
	if version, _ := engines[0]["version"].(string); !strings.Contains(version, "MariaDB") {
		t.Fatalf("version = %q", version)
	}

	conn := map[string]any{"engine": "mariadb", "host": "db.local", "user": "root"}
	if got := strList(t, mustInvoke(t, svc, "databases", map[string]any{"connection": conn})); len(got) != 1 || got[0] != "app" {
		t.Fatalf("mariadb databases = %#v", got)
	}
}

func TestEnginesMissingTools(t *testing.T) {
	svc := New(Options{ToolDirs: []string{t.TempDir()}})
	res := mustInvoke(t, svc, "engines", nil)
	engines, ok := res.([]map[string]any)
	if !ok {
		t.Fatalf("expected []map[string]any, got %T", res)
	}
	if len(engines) != 0 {
		t.Fatalf("expected no engines, got %#v", engines)
	}
}

func TestEnginesVersionFailureStillReportsClient(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "mysql", "#!/bin/sh\nexit 1\n")
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	res := mustInvoke(t, svc, "engines", nil)
	engines := res.([]map[string]any)
	if len(engines) != 1 || engines[0]["name"] != "mysql" {
		t.Fatalf("engines = %#v", engines)
	}
	if _, ok := engines[0]["version"]; ok {
		t.Fatalf("version should be omitted after a failed probe: %#v", engines[0])
	}
}

func TestMissingClientIsUnsupported(t *testing.T) {
	svc := New(Options{ToolDirs: []string{t.TempDir()}})
	conn := map[string]any{"engine": "mysql", "host": "127.0.0.1"}
	for _, operation := range []string{"databases", "tables", "users", "execute"} {
		args := map[string]any{"connection": conn}
		if operation == "execute" {
			args["sql"] = "SELECT 1"
		}
		e := invokeErr(t, svc, operation, args)
		if e.Code != errs.Unsupported {
			t.Fatalf("%s code = %q, want %q", operation, e.Code, errs.Unsupported)
		}
		if strings.Contains(e.Error(), "127.0.0.1") {
			t.Fatalf("error leaked connection value: %v", e)
		}
	}
}

func TestMySQLDatabasesArgsEnvAndStdin(t *testing.T) {
	dir := t.TempDir()
	capture := writeFake(t, dir, "mysql", fakeSpec{
		version: "mysql  Ver 8.0.36 for Linux on x86_64 (MySQL Community Server - GPL)\n",
		stdout:  "app\nmysql\nperformance_schema\n",
	})
	t.Setenv("NEXPANEL_DATABASE_TEST_LEAK", "leak-value")
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})

	conn := map[string]any{
		"engine":   "mysql",
		"host":     "127.0.0.1",
		"port":     float64(3307), // JSON numbers arrive as float64
		"user":     "root",
		"password": "s3cret-pass",
		"database": "shop",
		"ssl_mode": "required",
	}
	got := strList(t, mustInvoke(t, svc, "databases", map[string]any{"connection": conn}))
	want := []string{"app", "mysql", "performance_schema"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("databases = %#v, want %#v", got, want)
	}

	argv := captureArgv(t, capture)
	for _, wantArg := range []string{
		"--no-defaults", "--batch", "--skip-column-names",
		"--host=127.0.0.1", "--port=3307", "--user=root",
		"--database=shop", "--ssl-mode=REQUIRED",
	} {
		if !containsString(argv, wantArg) {
			t.Fatalf("argv %#v missing %q", argv, wantArg)
		}
	}
	joined := strings.Join(argv, " ")
	for _, forbidden := range []string{"s3cret-pass", "SHOW DATABASES"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("argv %#v unexpectedly contains %q", argv, forbidden)
		}
	}
	for _, forbiddenArg := range []string{"--password", "-p"} {
		if containsString(argv, forbiddenArg) {
			t.Fatalf("argv %#v unexpectedly contains %q", argv, forbiddenArg)
		}
	}
	if stdin := strings.TrimSpace(readCaptureFile(t, capture, "stdin")); stdin != "SHOW DATABASES;" {
		t.Fatalf("stdin = %q", stdin)
	}
	env := captureEnv(t, capture)
	if env["MYSQL_PWD"] != "s3cret-pass" {
		t.Fatalf("MYSQL_PWD = %q", env["MYSQL_PWD"])
	}
	if _, ok := env["PGPASSWORD"]; ok {
		t.Fatalf("unexpected PGPASSWORD in env: %#v", env)
	}
	for key := range env {
		if key == "NEXPANEL_DATABASE_TEST_LEAK" {
			t.Fatalf("parent environment leaked into child: %#v", env)
		}
	}
	if env["PATH"] != defaultToolPath || env["LC_ALL"] != "C" {
		t.Fatalf("minimal env not applied: %#v", env)
	}
}

func TestPostgresDatabasesArgsEnvAndStdin(t *testing.T) {
	dir := t.TempDir()
	capture := writeFake(t, dir, "psql", fakeSpec{
		version: "psql (PostgreSQL) 16.3\n",
		stdout:  "postgres\napp\n",
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})

	conn := map[string]any{
		"engine":   "postgres",
		"host":     "db.internal",
		"port":     int64(5433),
		"user":     "appuser",
		"password": "pgsecret",
		"database": "appdb",
		"ssl_mode": "require",
	}
	got := strList(t, mustInvoke(t, svc, "databases", map[string]any{"connection": conn}))
	if strings.Join(got, ",") != "postgres,app" {
		t.Fatalf("databases = %#v", got)
	}

	argv := captureArgv(t, capture)
	for _, wantArg := range []string{
		"-X", "-q", "-v", "ON_ERROR_STOP=1", "--csv", "--no-password",
		"--tuples-only", "--host=db.internal", "--port=5433",
		"--username=appuser", "--dbname=appdb",
	} {
		if !containsString(argv, wantArg) {
			t.Fatalf("argv %#v missing %q", argv, wantArg)
		}
	}
	joined := strings.Join(argv, " ")
	for _, forbidden := range []string{"pgsecret", "datname", "PGPASSWORD", "PGSSLMODE"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("argv %#v unexpectedly contains %q", argv, forbidden)
		}
	}
	wantSQL := "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY datname;"
	if stdin := strings.TrimSpace(readCaptureFile(t, capture, "stdin")); stdin != wantSQL {
		t.Fatalf("stdin = %q", stdin)
	}
	env := captureEnv(t, capture)
	if env["PGPASSWORD"] != "pgsecret" {
		t.Fatalf("PGPASSWORD = %q", env["PGPASSWORD"])
	}
	if env["PGSSLMODE"] != "require" {
		t.Fatalf("PGSSLMODE = %q", env["PGSSLMODE"])
	}
	if env["PGPASSFILE"] != os.DevNull {
		t.Fatalf("PGPASSFILE = %q, want %q", env["PGPASSFILE"], os.DevNull)
	}
	if _, ok := env["MYSQL_PWD"]; ok {
		t.Fatalf("unexpected MYSQL_PWD in env: %#v", env)
	}
}

func TestTablesMySQLAndPostgres(t *testing.T) {
	t.Run("mysql", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "mysql", fakeSpec{
			version: "mysql  Ver 8.0.36\n",
			stdout:  "users\nsessions\n",
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{"engine": "mysql", "host": "127.0.0.1", "database": "app"}
		got := strList(t, mustInvoke(t, svc, "tables", map[string]any{"connection": conn, "database": "other"}))
		if strings.Join(got, ",") != "users,sessions" {
			t.Fatalf("tables = %#v", got)
		}
		argv := captureArgv(t, capture)
		if !containsString(argv, "--database=other") || !containsString(argv, "--skip-column-names") {
			t.Fatalf("argv = %#v", argv)
		}
		if stdin := strings.TrimSpace(readCaptureFile(t, capture, "stdin")); stdin != "SHOW TABLES;" {
			t.Fatalf("stdin = %q", stdin)
		}
	})

	t.Run("postgres", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "psql", fakeSpec{
			version: "psql (PostgreSQL) 16.3\n",
			stdout:  "users\nsessions\n",
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{"engine": "postgres", "host": "db.local", "database": "app"}
		got := strList(t, mustInvoke(t, svc, "tables", map[string]any{"connection": conn, "database": "otherdb"}))
		if strings.Join(got, ",") != "users,sessions" {
			t.Fatalf("tables = %#v", got)
		}
		argv := captureArgv(t, capture)
		if !containsString(argv, "--dbname=otherdb") || !containsString(argv, "--tuples-only") {
			t.Fatalf("argv = %#v", argv)
		}
		stdin := strings.TrimSpace(readCaptureFile(t, capture, "stdin"))
		if !strings.Contains(stdin, "information_schema.tables") ||
			!strings.Contains(stdin, "pg_catalog") ||
			!strings.Contains(stdin, "information_schema") {
			t.Fatalf("stdin = %q", stdin)
		}
	})
}

func TestUsers(t *testing.T) {
	t.Run("mysql", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "mysql", fakeSpec{
			version: "mysql  Ver 8.0.36\n",
			stdout:  "root\tlocalhost\napp\t%\n",
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{"engine": "mysql", "host": "127.0.0.1"}
		got := strList(t, mustInvoke(t, svc, "users", map[string]any{"connection": conn}))
		if strings.Join(got, ",") != "root@localhost,app@%" {
			t.Fatalf("users = %#v", got)
		}
		if stdin := readCaptureFile(t, capture, "stdin"); !strings.Contains(stdin, "SELECT user, host FROM mysql.user") {
			t.Fatalf("stdin = %q", stdin)
		}
	})

	t.Run("postgres", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "psql", fakeSpec{
			version: "psql (PostgreSQL) 16.3\n",
			stdout:  "appuser\npostgres\n",
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{"engine": "postgres", "host": "db.local"}
		got := strList(t, mustInvoke(t, svc, "users", map[string]any{"connection": conn}))
		if strings.Join(got, ",") != "appuser,postgres" {
			t.Fatalf("users = %#v", got)
		}
		if stdin := readCaptureFile(t, capture, "stdin"); !strings.Contains(stdin, "SELECT rolname FROM pg_roles") {
			t.Fatalf("stdin = %q", stdin)
		}
	})
}

func TestSocketAndHostFlags(t *testing.T) {
	t.Run("mysql socket", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: "app\n"})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{"engine": "mysql", "socket": "/run/mysqld/mysqld.sock", "user": "root"}
		if got := strList(t, mustInvoke(t, svc, "databases", map[string]any{"connection": conn})); len(got) != 1 {
			t.Fatalf("databases = %#v", got)
		}
		argv := captureArgv(t, capture)
		if !containsString(argv, "--socket=/run/mysqld/mysqld.sock") {
			t.Fatalf("argv = %#v", argv)
		}
		if hasPrefix(argv, "--host=") {
			t.Fatalf("unexpected host flag: %#v", argv)
		}
	})

	t.Run("postgres socket maps to host", func(t *testing.T) {
		dir := t.TempDir()
		capture := writeFake(t, dir, "psql", fakeSpec{version: "psql (PostgreSQL) 16.3\n", stdout: "app\n"})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		conn := map[string]any{
			"engine": "postgres", "host": "ignored.example", "socket": "/var/run/postgresql",
			"ssl_mode": "verify-full",
		}
		if got := strList(t, mustInvoke(t, svc, "databases", map[string]any{"connection": conn})); len(got) != 1 {
			t.Fatalf("databases = %#v", got)
		}
		argv := captureArgv(t, capture)
		if !containsString(argv, "--host=/var/run/postgresql") {
			t.Fatalf("argv = %#v", argv)
		}
		if containsString(argv, "--host=ignored.example") {
			t.Fatalf("host flag should be replaced by socket: %#v", argv)
		}
		if hasPrefix(argv, "--ssl-mode=") {
			t.Fatalf("postgres SSL mode must not be an argv flag: %#v", argv)
		}
		if env := captureEnv(t, capture); env["PGSSLMODE"] != "verify-full" {
			t.Fatalf("PGSSLMODE = %q", env["PGSSLMODE"])
		}
	})
}

func TestInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	capture := writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: "app\n"})
	writeFake(t, dir, "psql", fakeSpec{version: "psql (PostgreSQL) 16.3\n", stdout: "app\n"})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})

	connWith := func(key string, value any) map[string]any {
		conn := map[string]any{"engine": "mysql", "host": "db.local", "user": "root"}
		conn[key] = value
		return map[string]any{"connection": conn}
	}
	hugeSQL := "SELECT '" + strings.Repeat("x", maxSQLBytes) + "'"

	cases := []struct {
		name      string
		operation string
		args      map[string]any
	}{
		{"unknown operation", "bogus", nil},
		{"missing connection", "databases", nil},
		{"nil connection", "databases", map[string]any{"connection": nil}},
		{"connection not object", "databases", map[string]any{"connection": "mysql"}},
		{"connection string map accepted shape but missing engine", "databases", map[string]any{"connection": map[string]string{"host": "db"}}},
		{"engine missing", "databases", map[string]any{"connection": map[string]any{"host": "db"}}},
		{"engine wrong type", "databases", connWith("engine", 5)},
		{"engine unsupported", "databases", connWith("engine", "oracle")},
		{"engine empty", "databases", connWith("engine", "")},
		{"unknown connection field", "databases", connWith("passwd", "x")},
		{"host newline", "databases", connWith("host", "db\nhost")},
		{"host control", "databases", connWith("host", "db\x01host")},
		{"host nul", "databases", connWith("host", "db\x00host")},
		{"host leading dash", "databases", connWith("host", "-db")},
		{"user leading dash", "databases", connWith("user", "--user")},
		{"user newline", "databases", connWith("user", "ro\noot")},
		{"database leading dash", "databases", connWith("database", "-shop")},
		{"database newline", "databases", connWith("database", "shop\nx")},
		{"socket leading dash", "databases", connWith("socket", "-socket")},
		{"socket control", "databases", connWith("socket", "/tmp/a\x1bb")},
		{"host not string", "databases", connWith("host", 1)},
		{"password not string", "databases", connWith("password", 42)},
		{"password nul", "databases", connWith("password", "a\x00b")},
		{"port string", "databases", connWith("port", "3306")},
		{"port zero", "databases", connWith("port", 0)},
		{"port negative", "databases", connWith("port", -1)},
		{"port too large", "databases", connWith("port", 65536)},
		{"port fractional", "databases", connWith("port", 3306.5)},
		{"port NaN", "databases", connWith("port", "not-a-number")},
		{"ssl mode unknown", "databases", connWith("ssl_mode", "bogus")},
		{"ssl mode unknown for mysql", "databases", connWith("ssl_mode", "verify-full")},
		{"ssl mode newline", "databases", connWith("ssl_mode", "required\nx")},
		{"unexpected top-level arg", "databases", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "extra": true,
		}},
		{"tables database not string", "tables", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "database": 7,
		}},
		{"tables database leading dash", "tables", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "database": "-shop",
		}},
		{"tables database newline", "tables", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "database": "shop\nx",
		}},
		{"execute missing sql", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"},
		}},
		{"execute sql not string", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "sql": 1,
		}},
		{"execute sql blank", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "sql": " \n\t ",
		}},
		{"execute sql nul", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "sql": "SELECT 1\x00",
		}},
		{"execute sql too large", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "sql": hugeSQL,
		}},
		{"execute unexpected arg", "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql"}, "sql": "SELECT 1", "other": 1,
		}},
		{"engines unexpected arg", "engines", map[string]any{"x": 1}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := invokeErr(t, svc, tc.operation, tc.args)
			if e.Code != errs.InvalidArgument {
				t.Fatalf("code = %q, want %q (message %q)", e.Code, errs.InvalidArgument, e.Message)
			}
			if strings.Contains(e.Error(), "password") && strings.Contains(e.Error(), "s3cret") {
				t.Fatalf("error leaked credential: %v", e)
			}
		})
	}
	// None of the invalid calls may have spawned a client.
	if _, err := os.Stat(filepath.Join(capture, "argv")); err == nil {
		t.Fatalf("client was invoked for invalid arguments")
	}
}

func TestInvalidArgumentsDoNotLeakPassword(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: "app\n"})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	secret := "never-echo-this-password"
	args := map[string]any{"connection": map[string]any{
		"engine": "mysql", "host": "-bad", "password": secret,
	}}
	e := invokeErr(t, svc, "databases", args)
	if e.Code != errs.InvalidArgument {
		t.Fatalf("code = %q", e.Code)
	}
	if strings.Contains(e.Error(), secret) || strings.Contains(e.Error(), "-bad") {
		t.Fatalf("error leaked arguments: %v", e)
	}
}

func TestTimeoutAndCancellation(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		dir := t.TempDir()
		writeSleepFake(t, dir, "mysql")
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 100 * time.Millisecond})
		conn := map[string]any{"engine": "mysql", "host": "db.local"}
		start := time.Now()
		e := invokeErr(t, svc, "databases", map[string]any{"connection": conn})
		elapsed := time.Since(start)
		if e.Code != errs.TaskTimeout {
			t.Fatalf("code = %q, want %q", e.Code, errs.TaskTimeout)
		}
		if !e.Retryable {
			t.Fatalf("timeout should be retryable: %#v", e)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("timeout took %v; process group was not killed promptly", elapsed)
		}
	})

	t.Run("caller context canceled", func(t *testing.T) {
		dir := t.TempDir()
		writeSleepFake(t, dir, "psql")
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, e := svc.Invoke(ctx, "databases", map[string]any{
			"connection": map[string]any{"engine": "postgres", "host": "db.local"},
		})
		if e == nil || e.Code != errs.TaskCancelled {
			t.Fatalf("error = %v, want TaskCancelled", e)
		}
	})
}

func TestConnectionStringMapAccepted(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: "app\n"})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	got := strList(t, mustInvoke(t, svc, "databases", map[string]any{
		"connection": map[string]string{"engine": "mysql", "host": "db.local"},
	}))
	if len(got) != 1 || got[0] != "app" {
		t.Fatalf("databases = %#v", got)
	}
}

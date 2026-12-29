package database

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func executeResult(t *testing.T, value any) (columns []string, rows [][]string, rowCount int, truncated bool) {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("execute result is %T, want map[string]any", value)
	}
	columns, ok = m["columns"].([]string)
	if !ok {
		t.Fatalf("columns is %T", m["columns"])
	}
	rows, ok = m["rows"].([][]string)
	if !ok {
		t.Fatalf("rows is %T", m["rows"])
	}
	rowCount, ok = m["row_count"].(int)
	if !ok {
		t.Fatalf("row_count is %T", m["row_count"])
	}
	truncated, ok = m["truncated"].(bool)
	if !ok {
		t.Fatalf("truncated is %T", m["truncated"])
	}
	return columns, rows, rowCount, truncated
}

func TestExecuteMySQL(t *testing.T) {
	dir := t.TempDir()
	stdout := "id\tname\tnote\n" +
		"1\talice\tline1\\nline2\n" +
		"2\tbob\ta\\tb\\nc\\\\d\n" +
		"3\tNULL\t\n"
	capture := writeFake(t, dir, "mysql", fakeSpec{
		version: "mysql  Ver 8.0.36\n",
		stdout:  stdout,
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	sql := "SELECT id, name, note FROM t WHERE name = 'alice'"
	res := mustInvoke(t, svc, "execute", map[string]any{
		"connection": map[string]any{
			"engine": "mysql", "host": "127.0.0.1", "user": "root", "password": "mysql-secret",
		},
		"sql": sql,
	})
	columns, rows, rowCount, truncated := executeResult(t, res)
	if strings.Join(columns, ",") != "id,name,note" {
		t.Fatalf("columns = %#v", columns)
	}
	if rowCount != 3 || len(rows) != 3 || truncated {
		t.Fatalf("row_count=%d rows=%d truncated=%v", rowCount, len(rows), truncated)
	}
	if rows[0][2] != "line1\nline2" {
		t.Fatalf("row 0 note = %q", rows[0][2])
	}
	if rows[1][2] != "a\tb\nc\\d" {
		t.Fatalf("row 1 note = %q", rows[1][2])
	}
	if strings.Join(rows[2], ",") != "3,NULL," {
		t.Fatalf("row 2 = %#v", rows[2])
	}

	argv := captureArgv(t, capture)
	if !containsString(argv, "--batch") {
		t.Fatalf("argv missing --batch: %#v", argv)
	}
	if containsString(argv, "--raw") {
		t.Fatalf("--raw would destroy TSV escaping: %#v", argv)
	}
	if containsString(argv, "--skip-column-names") {
		t.Fatalf("execute needs the column header: %#v", argv)
	}
	joined := strings.Join(argv, " ")
	for _, forbidden := range []string{"mysql-secret", "SELECT", "-e", "--execute"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("argv %#v unexpectedly contains %q", argv, forbidden)
		}
	}
	if stdin := readCaptureFile(t, capture, "stdin"); stdin != sql+"\n" {
		t.Fatalf("stdin = %q, want %q", stdin, sql+"\n")
	}
	if env := captureEnv(t, capture); env["MYSQL_PWD"] != "mysql-secret" {
		t.Fatalf("MYSQL_PWD = %q", env["MYSQL_PWD"])
	}
}

func TestExecuteMySQLNoResultSet(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: ""})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	res := mustInvoke(t, svc, "execute", map[string]any{
		"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
		"sql":        "UPDATE t SET x = 1",
	})
	columns, rows, rowCount, truncated := executeResult(t, res)
	if len(columns) != 0 || len(rows) != 0 || rowCount != 0 || truncated {
		t.Fatalf("columns=%#v rows=%#v row_count=%d truncated=%v", columns, rows, rowCount, truncated)
	}
	if columns == nil || rows == nil {
		t.Fatalf("empty slices must not be nil")
	}
}

func TestExecuteSQLStartingWithDashUsesStdin(t *testing.T) {
	dir := t.TempDir()
	capture := writeFake(t, dir, "mysql", fakeSpec{
		version: "mysql  Ver 8.0.36\n",
		stdout:  "?column?\n1\n",
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	sql := "-- leading SQL comment\nSELECT 1"
	res := mustInvoke(t, svc, "execute", map[string]any{
		"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
		"sql":        sql,
	})
	columns, rows, _, _ := executeResult(t, res)
	if strings.Join(columns, ",") != "?column?" || len(rows) != 1 || rows[0][0] != "1" {
		t.Fatalf("unexpected result columns=%#v rows=%#v", columns, rows)
	}
	if stdin := readCaptureFile(t, capture, "stdin"); stdin != sql+"\n" {
		t.Fatalf("stdin = %q", stdin)
	}
	if strings.Contains(strings.Join(captureArgv(t, capture), " "), "SELECT") {
		t.Fatalf("SQL leaked into argv: %#v", captureArgv(t, capture))
	}
}

func TestExecutePostgresCSV(t *testing.T) {
	dir := t.TempDir()
	stdout := "id,name,note\n" +
		"1,alice,\"line1\nline2\"\n" +
		"2,\"bob, jr\",\"say \"\"hi\"\"\"\n" +
		"3,,\n"
	capture := writeFake(t, dir, "psql", fakeSpec{
		version: "psql (PostgreSQL) 16.3\n",
		stdout:  stdout,
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	sql := "SELECT id, name, note FROM t"
	res := mustInvoke(t, svc, "execute", map[string]any{
		"connection": map[string]any{
			"engine": "postgres", "host": "db.local", "user": "app", "password": "pg-secret",
		},
		"sql": sql,
	})
	columns, rows, rowCount, truncated := executeResult(t, res)
	if strings.Join(columns, ",") != "id,name,note" {
		t.Fatalf("columns = %#v", columns)
	}
	if rowCount != 3 || len(rows) != 3 || truncated {
		t.Fatalf("row_count=%d rows=%d truncated=%v", rowCount, len(rows), truncated)
	}
	if rows[0][2] != "line1\nline2" {
		t.Fatalf("multiline field = %q", rows[0][2])
	}
	if rows[1][1] != "bob, jr" || rows[1][2] != `say "hi"` {
		t.Fatalf("quoted row = %#v", rows[1])
	}
	if rows[2][1] != "" || rows[2][2] != "" {
		t.Fatalf("empty fields row = %#v", rows[2])
	}

	argv := captureArgv(t, capture)
	for _, wantArg := range []string{"-X", "-q", "-v", "ON_ERROR_STOP=1", "--csv", "--no-password"} {
		if !containsString(argv, wantArg) {
			t.Fatalf("argv missing %q: %#v", wantArg, argv)
		}
	}
	if containsString(argv, "--tuples-only") {
		t.Fatalf("execute needs the CSV header: %#v", argv)
	}
	joined := strings.Join(argv, " ")
	for _, forbidden := range []string{"pg-secret", "SELECT", "--command"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("argv %#v unexpectedly contains %q", argv, forbidden)
		}
	}
	if containsString(argv, "-c") {
		t.Fatalf("SQL must not be passed with -c: %#v", argv)
	}
	if stdin := readCaptureFile(t, capture, "stdin"); stdin != sql+"\n" {
		t.Fatalf("stdin = %q", stdin)
	}
	if env := captureEnv(t, capture); env["PGPASSWORD"] != "pg-secret" {
		t.Fatalf("PGPASSWORD = %q", env["PGPASSWORD"])
	}
}

func TestExecuteMySQLTruncation(t *testing.T) {
	out := "a\tb\n" +
		"1\t2222222222\n" +
		"2\t3333333333\n" +
		"3\t4444444444\n"

	t.Run("cut at line boundary", func(t *testing.T) {
		dir := t.TempDir()
		writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: out})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second, MaxOutputBytes: 30})
		columns, rows, rowCount, truncated := executeResult(t, mustInvoke(t, svc, "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
			"sql":        "SELECT a, b FROM t",
		}))
		if strings.Join(columns, ",") != "a,b" {
			t.Fatalf("columns = %#v", columns)
		}
		if !truncated || rowCount != 2 || len(rows) != 2 {
			t.Fatalf("truncated=%v row_count=%d rows=%d", truncated, rowCount, len(rows))
		}
		if strings.Join(rows[1], ",") != "2,3333333333" {
			t.Fatalf("last complete row = %#v", rows)
		}
	})

	t.Run("cut inside a row", func(t *testing.T) {
		dir := t.TempDir()
		writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: out})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second, MaxOutputBytes: 10})
		columns, rows, rowCount, truncated := executeResult(t, mustInvoke(t, svc, "execute", map[string]any{
			"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
			"sql":        "SELECT a, b FROM t",
		}))
		if strings.Join(columns, ",") != "a,b" {
			t.Fatalf("columns = %#v", columns)
		}
		if !truncated || rowCount != 0 || len(rows) != 0 {
			t.Fatalf("partial row must be dropped: truncated=%v rows=%#v", truncated, rows)
		}
	})
}

func TestExecuteMySQLRowCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("n\n")
	for i := 0; i < maxResultRows+5; i++ {
		b.WriteString(strconv.Itoa(i))
		b.WriteByte('\n')
	}
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{version: "mysql  Ver 8.0.36\n", stdout: b.String()})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 5 * time.Second})
	columns, rows, rowCount, truncated := executeResult(t, mustInvoke(t, svc, "execute", map[string]any{
		"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
		"sql":        "SELECT n FROM t",
	}))
	if strings.Join(columns, ",") != "n" {
		t.Fatalf("columns = %#v", columns)
	}
	if !truncated || rowCount != maxResultRows || len(rows) != maxResultRows {
		t.Fatalf("truncated=%v row_count=%d rows=%d", truncated, rowCount, len(rows))
	}
	if rows[0][0] != "0" || rows[len(rows)-1][0] != strconv.Itoa(maxResultRows-1) {
		t.Fatalf("unexpected first/last rows: %#v %#v", rows[0], rows[len(rows)-1])
	}
}

func TestExecutePostgresTruncation(t *testing.T) {
	t.Run("cut inside quoted field", func(t *testing.T) {
		out := "a,b\n" + "1,ok\n" + "2,\"long\nvalue\"\n" + "3,x\n"
		dir := t.TempDir()
		writeFake(t, dir, "psql", fakeSpec{version: "psql (PostgreSQL) 16.3\n", stdout: out})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second, MaxOutputBytes: 18})
		columns, rows, rowCount, truncated := executeResult(t, mustInvoke(t, svc, "execute", map[string]any{
			"connection": map[string]any{"engine": "postgres", "host": "db.local"},
			"sql":        "SELECT a, b FROM t",
		}))
		if strings.Join(columns, ",") != "a,b" {
			t.Fatalf("columns = %#v", columns)
		}
		if !truncated || rowCount != 1 || len(rows) != 1 || strings.Join(rows[0], ",") != "1,ok" {
			t.Fatalf("truncated=%v rows=%#v", truncated, rows)
		}
	})

	t.Run("row cap", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("n\n")
		for i := 0; i < maxResultRows+5; i++ {
			b.WriteString(strconv.Itoa(i))
			b.WriteByte('\n')
		}
		dir := t.TempDir()
		writeFake(t, dir, "psql", fakeSpec{version: "psql (PostgreSQL) 16.3\n", stdout: b.String()})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 5 * time.Second})
		columns, rows, rowCount, truncated := executeResult(t, mustInvoke(t, svc, "execute", map[string]any{
			"connection": map[string]any{"engine": "postgres", "host": "db.local"},
			"sql":        "SELECT n FROM t",
		}))
		if strings.Join(columns, ",") != "n" || !truncated || rowCount != maxResultRows || len(rows) != maxResultRows {
			t.Fatalf("columns=%#v truncated=%v row_count=%d rows=%d", columns, truncated, rowCount, len(rows))
		}
	})
}

func TestMetadataTruncationFails(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "mysql", fakeSpec{
		version: "mysql  Ver 8.0.36\n",
		stdout:  "one\n two\nthree\nfour\nfive\nsix\nseven\neight\n",
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second, MaxOutputBytes: 8})
	e := invokeErr(t, svc, "databases", map[string]any{
		"connection": map[string]any{"engine": "mysql", "host": "127.0.0.1"},
	})
	if e.Code != errs.OSOperationFailed {
		t.Fatalf("code = %q, want %q", e.Code, errs.OSOperationFailed)
	}
	if !strings.Contains(e.Message, "limit") {
		t.Fatalf("message = %q", e.Message)
	}
}

func TestMalformedClientOutput(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, dir, "psql", fakeSpec{
		version: "psql (PostgreSQL) 16.3\n",
		stdout:  "a,b\n\"unterminated\n",
	})
	svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
	e := invokeErr(t, svc, "execute", map[string]any{
		"connection": map[string]any{"engine": "postgres", "host": "db.local"},
		"sql":        "SELECT 1",
	})
	if e.Code != errs.OSOperationFailed {
		t.Fatalf("code = %q, want %q", e.Code, errs.OSOperationFailed)
	}
	if !strings.Contains(e.Message, "malformed") {
		t.Fatalf("message = %q", e.Message)
	}
	if strings.Contains(e.Error(), "unterminated") {
		t.Fatalf("error leaked raw output: %v", e)
	}
}

func TestPasswordNeverInArgvOrErrors(t *testing.T) {
	t.Run("mysql auth failure", func(t *testing.T) {
		dir := t.TempDir()
		secret := "mysql-SUPER-secret"
		capture := writeFake(t, dir, "mysql", fakeSpec{
			version: "mysql  Ver 8.0.36\n",
			stderr:  "ERROR 1045 (28000): Access denied for user 'root'@'localhost' (using password: YES) password=" + secret + "\n",
			exit:    1,
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		e := invokeErr(t, svc, "execute", map[string]any{
			"connection": map[string]any{
				"engine": "mysql", "host": "127.0.0.1", "user": "root", "password": secret,
			},
			"sql": "SELECT 1",
		})
		if e.Code != errs.OSOperationFailed {
			t.Fatalf("code = %q", e.Code)
		}
		if e.NativeCode != 1 {
			t.Fatalf("native code = %#v, want 1", e.NativeCode)
		}
		if e.Message != "database authentication failed" {
			t.Fatalf("message = %q", e.Message)
		}
		for _, forbidden := range []string{secret, "Access denied", "ERROR 1045", "using password"} {
			if strings.Contains(e.Error(), forbidden) {
				t.Fatalf("error leaked %q: %v", forbidden, e)
			}
		}
		argv := captureArgv(t, capture)
		if strings.Contains(strings.Join(argv, " "), secret) {
			t.Fatalf("password leaked into argv: %#v", argv)
		}
		if env := captureEnv(t, capture); env["MYSQL_PWD"] != secret {
			t.Fatalf("MYSQL_PWD = %q", env["MYSQL_PWD"])
		}
	})

	t.Run("postgres auth failure", func(t *testing.T) {
		dir := t.TempDir()
		secret := "pg-SUPER-secret"
		capture := writeFake(t, dir, "psql", fakeSpec{
			version: "psql (PostgreSQL) 16.3\n",
			stderr:  "FATAL:  password authentication failed for user \"app\" password=" + secret + "\n",
			exit:    2,
		})
		svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
		e := invokeErr(t, svc, "execute", map[string]any{
			"connection": map[string]any{
				"engine": "postgres", "host": "db.local", "user": "app", "password": secret,
			},
			"sql": "SELECT 1",
		})
		if e.Code != errs.OSOperationFailed || e.NativeCode != 2 {
			t.Fatalf("code=%q native=%#v", e.Code, e.NativeCode)
		}
		if e.Message != "database authentication failed" {
			t.Fatalf("message = %q", e.Message)
		}
		for _, forbidden := range []string{secret, "FATAL", "password authentication failed"} {
			if strings.Contains(e.Error(), forbidden) {
				t.Fatalf("error leaked %q: %v", forbidden, e)
			}
		}
		argv := captureArgv(t, capture)
		if strings.Contains(strings.Join(argv, " "), secret) {
			t.Fatalf("password leaked into argv: %#v", argv)
		}
		if env := captureEnv(t, capture); env["PGPASSWORD"] != secret {
			t.Fatalf("PGPASSWORD = %q", env["PGPASSWORD"])
		}
	})
}

func TestClientFailureMapping(t *testing.T) {
	cases := []struct {
		name       string
		client     string
		engine     string
		version    string
		stdout     string
		stderr     string
		exit       int
		wantNative int
		wantMsg    string
	}{
		{
			name: "postgres syntax error", client: "psql", engine: "postgres",
			version: "psql (PostgreSQL) 16.3\n", stdout: "junk secret output\n",
			stderr: "ERROR:  syntax error at or near \"FROM\"\n", exit: 3,
			wantNative: 3, wantMsg: "database operation failed",
		},
		{
			name: "mysql generic failure", client: "mysql", engine: "mysql",
			version: "mysql  Ver 8.0.36\n", stdout: "partial row secret\n",
			stderr: "ERROR 1146 (42S02): Table 'db.x' doesn't exist\n", exit: 1,
			wantNative: 1, wantMsg: "database operation failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFake(t, dir, tc.client, fakeSpec{
				version: tc.version, stdout: tc.stdout, stderr: tc.stderr, exit: tc.exit,
			})
			svc := New(Options{ToolDirs: []string{dir}, CommandTimeout: 2 * time.Second})
			e := invokeErr(t, svc, "execute", map[string]any{
				"connection": map[string]any{"engine": tc.engine, "host": "db.local"},
				"sql":        "SELECT 1",
			})
			if e.Code != errs.OSOperationFailed {
				t.Fatalf("code = %q", e.Code)
			}
			if e.NativeCode != tc.wantNative {
				t.Fatalf("native code = %#v, want %d", e.NativeCode, tc.wantNative)
			}
			if e.Message != tc.wantMsg {
				t.Fatalf("message = %q", e.Message)
			}
			for _, forbidden := range []string{"syntax", "secret", "ERROR", "Table"} {
				if strings.Contains(e.Error(), forbidden) {
					t.Fatalf("error leaked raw output %q: %v", forbidden, e)
				}
			}
		})
	}
}

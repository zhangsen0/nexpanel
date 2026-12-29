// Package database implements the core database.client primitive.
//
// The service is a thin, bounded wrapper around the native database command
// line clients (mysql/mariadb and psql). It never links a SQL driver, never
// invokes a shell and never logs credentials. SQL is always sent to the client
// on stdin; passwords are only ever passed through the child environment.
//
// The service accepts arbitrary SQL for execute. It does not decide whether a
// caller is allowed to do so: the broker gates the database.read and
// database.manage capabilities before Invoke is reached.
package database

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	// defaultToolPath is the fixed PATH used for locating clients (unless
	// ToolDirs is supplied) and for the child process environment.
	defaultToolPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

	defaultCommandTimeout = 30 * time.Second
	defaultMaxOutputBytes = 4 * 1024 * 1024

	// maxResultRows caps the number of rows returned by execute even when the
	// byte budget would allow more. It keeps the value small enough to fit
	// comfortably through the plugin/host bridge.
	maxResultRows = 10000

	// maxSQLBytes bounds the SQL text accepted by execute.
	maxSQLBytes = 4 * 1024 * 1024

	// maxNameBytes bounds connection identifiers such as host and user. Socket
	// paths get a larger (but still bounded) allowance.
	maxNameBytes   = 255
	maxSocketBytes = 4096

	platformName = "database"
)

// Options configures a Service. The zero value is usable: ToolDirs defaults to
// the standard system binary directories, CommandTimeout to 30s and
// MaxOutputBytes to 4 MiB.
type Options struct {
	// ToolDirs overrides the directories searched for mysql, mariadb and psql.
	ToolDirs []string

	// CommandTimeout bounds each native client invocation. Zero or negative
	// selects the default.
	CommandTimeout time.Duration

	// MaxOutputBytes bounds the stdout (and a smaller stderr window) captured
	// from a client. Zero or negative selects the default.
	MaxOutputBytes int64
}

// Service is a standalone database client primitive.
type Service struct {
	toolDirs       []string
	commandTimeout time.Duration
	maxOutputBytes int
}

// New builds a Service. It does not probe or connect to any database.
func New(opts Options) *Service {
	toolDirs := opts.ToolDirs
	if len(toolDirs) == 0 {
		toolDirs = strings.Split(defaultToolPath, ":")
	}
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultCommandTimeout
	}
	maxOutput := opts.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}
	maxInt := int64(^uint(0) >> 1)
	if maxOutput > maxInt {
		maxOutput = maxInt
	}
	return &Service{
		toolDirs:       append([]string(nil), toolDirs...),
		commandTimeout: timeout,
		maxOutputBytes: int(maxOutput),
	}
}

// Invoke dispatches a database.client operation.
//
// Operations: engines, databases, tables, users and execute. Every operation
// except engines requires a "connection" object. Validation and client errors
// are returned as *errs.Error; argument values (most importantly passwords)
// are never echoed in errors.
func (s *Service) Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	if s == nil {
		s = New(Options{})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if args == nil {
		args = map[string]any{}
	}

	switch operation {
	case "engines":
		if e := rejectUnknownArgs(args, nil); e != nil {
			return nil, e
		}
		return s.listEngines(ctx)

	case "databases":
		if e := rejectUnknownArgs(args, map[string]bool{"connection": true}); e != nil {
			return nil, e
		}
		conn, e := connectionFromArgs(args)
		if e != nil {
			return nil, e
		}
		return s.listMetadata(ctx, conn, "databases", false)

	case "tables":
		if e := rejectUnknownArgs(args, map[string]bool{"connection": true, "database": true}); e != nil {
			return nil, e
		}
		conn, e := connectionFromArgs(args)
		if e != nil {
			return nil, e
		}
		if raw, ok := args["database"]; ok && raw != nil {
			name, ok := raw.(string)
			if !ok {
				return nil, invalid("database must be a string")
			}
			if e := validateName("database", name, maxNameBytes); e != nil {
				return nil, e
			}
			if name != "" {
				conn.database = name
			}
		}
		return s.listMetadata(ctx, conn, "tables", false)

	case "users":
		if e := rejectUnknownArgs(args, map[string]bool{"connection": true}); e != nil {
			return nil, e
		}
		conn, e := connectionFromArgs(args)
		if e != nil {
			return nil, e
		}
		return s.listMetadata(ctx, conn, "users", true)

	case "execute":
		if e := rejectUnknownArgs(args, map[string]bool{"connection": true, "sql": true}); e != nil {
			return nil, e
		}
		conn, e := connectionFromArgs(args)
		if e != nil {
			return nil, e
		}
		sql, e := sqlArg(args)
		if e != nil {
			return nil, e
		}
		res, e := s.query(ctx, conn, sql, true)
		if e != nil {
			return nil, e
		}
		rows := res.rows
		if rows == nil {
			rows = [][]string{}
		}
		columns := res.columns
		if columns == nil {
			columns = []string{}
		}
		return map[string]any{
			"columns":   columns,
			"rows":      rows,
			"row_count": len(rows),
			"truncated": res.truncated,
		}, nil

	default:
		return nil, invalid("unknown database operation")
	}
}

// listMetadata implements databases, tables and users. Results that exceed the
// output or row bound fail instead of silently returning an incomplete list.
func (s *Service) listMetadata(ctx context.Context, conn connection, operation string, accounts bool) (any, *errs.Error) {
	sql := metadataSQL(conn.engine, operation)
	res, e := s.query(ctx, conn, sql, false)
	if e != nil {
		return nil, e
	}
	if res.truncated {
		return nil, &errs.Error{
			Code:     errs.OSOperationFailed,
			Message:  "database metadata response exceeded the configured limit",
			Platform: platformName,
		}
	}
	out := make([]string, 0, len(res.rows))
	if accounts && (conn.engine == "mysql" || conn.engine == "mariadb") {
		for _, row := range res.rows {
			switch len(row) {
			case 0:
				continue
			case 1:
				out = append(out, row[0])
			default:
				// MySQL account notation user@host.
				out = append(out, row[0]+"@"+row[1])
			}
		}
		return out, nil
	}
	for _, row := range res.rows {
		if len(row) == 0 {
			out = append(out, "")
			continue
		}
		out = append(out, row[0])
	}
	return out, nil
}

// metadataSQL returns the fixed server query for a metadata operation.
func metadataSQL(engine, operation string) string {
	postgres := engine == "postgres"
	switch operation {
	case "databases":
		if postgres {
			return "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY datname;\n"
		}
		return "SHOW DATABASES;\n"
	case "tables":
		if postgres {
			return "SELECT table_name FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog', 'information_schema', 'pg_toast') ORDER BY table_schema, table_name;\n"
		}
		return "SHOW TABLES;\n"
	case "users":
		if postgres {
			return "SELECT rolname FROM pg_roles ORDER BY rolname;\n"
		}
		return "SELECT user, host FROM mysql.user ORDER BY user, host;\n"
	default:
		return ""
	}
}

// sqlArg extracts and validates the execute SQL text.
func sqlArg(args map[string]any) (string, *errs.Error) {
	raw, ok := args["sql"]
	if !ok || raw == nil {
		return "", invalid("sql is required")
	}
	sql, ok := raw.(string)
	if !ok {
		return "", invalid("sql must be a string")
	}
	if strings.TrimSpace(sql) == "" {
		return "", invalid("sql is required")
	}
	if len(sql) > maxSQLBytes {
		return "", invalid("sql is too large")
	}
	if strings.IndexByte(sql, 0) >= 0 {
		return "", invalid("sql contains invalid characters")
	}
	return sql, nil
}

func rejectUnknownArgs(args map[string]any, allowed map[string]bool) *errs.Error {
	for key := range args {
		if !allowed[key] {
			return invalid("unexpected argument")
		}
	}
	return nil
}

func invalid(message string) *errs.Error {
	return errs.New(errs.InvalidArgument, message)
}

// connection is the validated, normalized connection description. Password is
// kept only so it can be placed in the child environment.
type connection struct {
	engine   string // mysql, mariadb or postgres
	host     string
	port     int
	user     string
	password string
	database string
	socket   string
	sslMode  string
}

var connectionFields = map[string]bool{
	"engine":   true,
	"host":     true,
	"port":     true,
	"user":     true,
	"password": true,
	"database": true,
	"socket":   true,
	"ssl_mode": true,
}

func connectionFromArgs(args map[string]any) (connection, *errs.Error) {
	raw, ok := args["connection"]
	if !ok || raw == nil {
		return connection{}, invalid("connection is required")
	}
	return parseConnection(raw)
}

// parseConnection validates every field before any client is spawned. It
// intentionally reports only static field-level messages, never values.
func parseConnection(value any) (connection, *errs.Error) {
	var raw map[string]any
	switch m := value.(type) {
	case map[string]any:
		raw = m
	case map[string]string:
		raw = make(map[string]any, len(m))
		for k, v := range m {
			raw[k] = v
		}
	default:
		return connection{}, invalid("connection must be an object")
	}

	for key := range raw {
		if !connectionFields[key] {
			return connection{}, invalid("connection contains an unknown field")
		}
	}

	var conn connection
	engineRaw, ok := raw["engine"]
	if !ok || engineRaw == nil {
		return connection{}, invalid("connection engine is required")
	}
	engineText, ok := engineRaw.(string)
	if !ok {
		return connection{}, invalid("connection engine must be a string")
	}
	switch strings.ToLower(engineText) {
	case "mysql":
		conn.engine = "mysql"
	case "mariadb":
		conn.engine = "mariadb"
	case "postgres":
		conn.engine = "postgres"
	default:
		return connection{}, invalid("connection engine is not supported")
	}

	strField := func(key string, maxLen int) (string, *errs.Error) {
		rawValue, exists := raw[key]
		if !exists || rawValue == nil {
			return "", nil
		}
		text, ok := rawValue.(string)
		if !ok {
			return "", invalid("connection " + key + " must be a string")
		}
		if text == "" {
			return "", nil
		}
		if key == "password" {
			if strings.IndexByte(text, 0) >= 0 {
				return "", invalid("connection password is invalid")
			}
			return text, nil
		}
		if e := validateName("connection "+key, text, maxLen); e != nil {
			return "", e
		}
		return text, nil
	}

	var e *errs.Error
	if conn.host, e = strField("host", maxNameBytes); e != nil {
		return connection{}, e
	}
	if conn.user, e = strField("user", maxNameBytes); e != nil {
		return connection{}, e
	}
	if conn.password, e = strField("password", 0); e != nil {
		return connection{}, e
	}
	if conn.database, e = strField("database", maxNameBytes); e != nil {
		return connection{}, e
	}
	if conn.socket, e = strField("socket", maxSocketBytes); e != nil {
		return connection{}, e
	}
	sslMode, e := strField("ssl_mode", maxNameBytes)
	if e != nil {
		return connection{}, e
	}

	if rawPort, exists := raw["port"]; exists && rawPort != nil {
		port, e := parsePort(rawPort)
		if e != nil {
			return connection{}, e
		}
		conn.port = port
	}

	if sslMode != "" {
		mode, ok := normalizeSSLMode(conn.engine, sslMode)
		if !ok {
			return connection{}, invalid("connection ssl_mode is not supported")
		}
		conn.sslMode = mode
	}
	return conn, nil
}

// validateName checks identifiers passed on the client command line. Values
// are always passed as --option=value pairs, but leading '-' and control
// characters are rejected anyway so a value can never be mistaken for a flag
// or inject terminal/line-oriented syntax.
func validateName(field, value string, maxLen int) *errs.Error {
	if value == "" {
		return nil
	}
	if maxLen > 0 && len(value) > maxLen {
		return invalid(field + " is too long")
	}
	if strings.HasPrefix(value, "-") {
		return invalid(field + " is invalid")
	}
	if !utf8.ValidString(value) {
		return invalid(field + " is invalid")
	}
	if strings.TrimSpace(value) == "" {
		return invalid(field + " is invalid")
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return invalid(field + " contains control characters")
		}
	}
	return nil
}

func parsePort(value any) (int, *errs.Error) {
	bad := func() (int, *errs.Error) {
		return 0, invalid("connection port must be an integer between 1 and 65535")
	}
	var n int64
	switch v := value.(type) {
	case int:
		n = int64(v)
	case int8:
		n = int64(v)
	case int16:
		n = int64(v)
	case int32:
		n = int64(v)
	case int64:
		n = v
	case uint:
		if uint64(v) > 65535 {
			return bad()
		}
		n = int64(v)
	case uint8:
		n = int64(v)
	case uint16:
		n = int64(v)
	case uint32:
		if uint64(v) > 65535 {
			return bad()
		}
		n = int64(v)
	case uint64:
		if v > 65535 {
			return bad()
		}
		n = int64(v)
	case float32:
		return parseFloatPort(float64(v))
	case float64:
		return parseFloatPort(v)
	case json.Number:
		i, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return bad()
		}
		n = i
	default:
		return bad()
	}
	if n < 1 || n > 65535 {
		return bad()
	}
	return int(n), nil
}

func parseFloatPort(f float64) (int, *errs.Error) {
	bad := func() (int, *errs.Error) {
		return 0, invalid("connection port must be an integer between 1 and 65535")
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return bad()
	}
	if f < 1 || f > 65535 {
		return bad()
	}
	return int(f), nil
}

// normalizeSSLMode enforces a per-engine allowlist and returns the spelling
// expected by the client.
func normalizeSSLMode(engine, value string) (string, bool) {
	switch engine {
	case "mysql", "mariadb":
		mode := strings.ToUpper(value)
		switch mode {
		case "DISABLED", "PREFERRED", "REQUIRED", "VERIFY_CA", "VERIFY_IDENTITY":
			return mode, true
		}
	case "postgres":
		mode := strings.ToLower(value)
		switch mode {
		case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
			return mode, true
		}
	}
	return "", false
}

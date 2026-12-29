package database

import (
	"bytes"
	"encoding/csv"
	"io"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// queryResult is the parsed, bounded result of one query.
type queryResult struct {
	columns   []string
	rows      [][]string
	truncated bool
}

func emptyQueryResult() queryResult {
	return queryResult{columns: []string{}, rows: [][]string{}}
}

func parseQueryOutput(engine string, data []byte, truncated, header bool) (queryResult, *errs.Error) {
	if engine == "postgres" {
		return parseCSVOutput(data, truncated, header)
	}
	return parseMySQLOutput(data, truncated, header), nil
}

// trimPartialLine discards an incomplete trailing line when output was cut by
// the byte budget. Only complete lines are parsed; the caller marks the result
// truncated.
func trimPartialLine(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	if data[len(data)-1] == '\n' {
		return data
	}
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		return data[:i+1]
	}
	return nil
}

// parseMySQLOutput parses `mysql --batch` output. Batch mode escapes tabs,
// newlines, carriage returns, backslashes and NUL inside fields, so a field
// never contains a raw tab or newline. We intentionally do not pass --raw:
// preserving that escaping is what makes the TSV stream parseable.
func parseMySQLOutput(data []byte, truncated bool, header bool) queryResult {
	res := emptyQueryResult()
	res.truncated = truncated
	if truncated {
		data = trimPartialLine(data)
	}
	if len(data) == 0 {
		return res
	}
	lines := strings.Split(string(data), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	start := 0
	if header {
		if len(lines) == 0 {
			return res
		}
		res.columns = splitMySQLFields(lines[0])
		start = 1
	}
	for _, line := range lines[start:] {
		if len(res.rows) >= maxResultRows {
			res.truncated = true
			break
		}
		res.rows = append(res.rows, splitMySQLFields(line))
	}
	return res
}

func splitMySQLFields(line string) []string {
	fields := strings.Split(line, "\t")
	for i := range fields {
		fields[i] = unescapeMySQL(fields[i])
	}
	return fields
}

// unescapeMySQL reverses the batch-mode field escaping produced by the mysql
// and mariadb clients.
func unescapeMySQL(value string) string {
	if !strings.ContainsRune(value, '\\') {
		return value
	}
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' || i+1 >= len(value) {
			b.WriteByte(value[i])
			continue
		}
		i++
		switch value[i] {
		case '0':
			b.WriteByte(0)
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		default:
			// Preserve any escape sequence we do not recognise.
			b.WriteByte('\\')
			b.WriteByte(value[i])
		}
	}
	return b.String()
}

// parseCSVOutput parses psql --csv output. A CSV record may span lines when a
// field contains an embedded newline; encoding/csv handles the quoting. NULL
// is rendered by psql as an empty field by default and is indistinguishable
// from an empty string.
func parseCSVOutput(data []byte, truncated bool, header bool) (queryResult, *errs.Error) {
	res := emptyQueryResult()
	if truncated {
		data = trimPartialLine(data)
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = false
	reader.ReuseRecord = false

	headerPending := header
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			if truncated {
				// The byte cap cut the last record; keep complete records.
				break
			}
			return emptyQueryResult(), &errs.Error{
				Code:     errs.OSOperationFailed,
				Message:  "database client returned malformed output",
				Platform: platformName,
			}
		}
		if headerPending {
			res.columns = append([]string{}, record...)
			headerPending = false
			continue
		}
		if len(res.rows) >= maxResultRows {
			res.truncated = true
			break
		}
		res.rows = append(res.rows, append([]string{}, record...))
	}
	if truncated {
		res.truncated = true
	}
	return res, nil
}

package capability

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const (
	maxLogScanBytes = 4 << 20
	maxLogListLimit = 200
	maxLogReadBytes = 64 << 10
)

type logEntry struct {
	ID      string
	File    string
	Line    int
	Source  string
	Time    string
	Level   string
	Message string
	Raw     string
	Map     map[string]any
}

func (e logEntry) public() map[string]any {
	out := make(map[string]any, len(e.Map)+6)
	for k, v := range e.Map {
		out[k] = v
	}
	out["id"] = e.ID
	out["source"] = e.Source
	out["time"] = e.Time
	out["level"] = e.Level
	out["message"] = e.Message
	return out
}

// logsRead implements the core logs.read capability over the bounded JSON
// log files owned by the panel. It never reads outside Broker.LogDir.
func (b *Broker) logsRead(_ context.Context, operation string, args map[string]any) (any, *errs.Error) {
	dir := strings.TrimSpace(b.LogDir)
	if dir == "" {
		return nil, errs.New(errs.Unsupported, "日志目录未配置")
	}
	dir = filepath.Clean(dir)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, errs.New(errs.Unsupported, "日志目录不可用")
	}
	source := strings.TrimSpace(stringArg(args, "source", ""))
	switch operation {
	case "", "list":
		limit := intArg(args, "limit", 100)
		if limit < 1 {
			limit = 1
		}
		if limit > maxLogListLimit {
			limit = maxLogListLimit
		}
		level := strings.ToLower(strings.TrimSpace(stringArg(args, "level", "")))
		query := strings.ToLower(strings.TrimSpace(stringArg(args, "query", "")))
		entries, e := b.scanLogs(dir, source)
		if e != nil {
			return nil, e
		}
		filtered := make([]logEntry, 0, len(entries))
		for _, en := range entries {
			if level != "" && !logLevelMatch(en.Level, level) {
				continue
			}
			if query != "" {
				hay := strings.ToLower(en.Message + " " + en.Raw + " " + en.Source)
				if !strings.Contains(hay, query) {
					continue
				}
			}
			filtered = append(filtered, en)
		}
		// Return the most recent entries first (bounded page).
		total := len(filtered)
		start := total - limit
		if start < 0 {
			start = 0
		}
		out := make([]map[string]any, 0, total-start)
		for i := total - 1; i >= start; i-- {
			out = append(out, filtered[i].public())
		}
		return map[string]any{"source": source, "entries": out, "total": total, "limit": limit}, nil
	case "read":
		id := strings.TrimSpace(stringArg(args, "id", ""))
		if id != "" {
			entries, e := b.scanLogs(dir, source)
			if e != nil {
				return nil, e
			}
			for i := len(entries) - 1; i >= 0; i-- {
				if entries[i].ID == id {
					return map[string]any{"id": id, "source": entries[i].Source, "entry": entries[i].public()}, nil
				}
			}
			return nil, errs.New(errs.NotFound, "日志条目不存在")
		}
		offset := intArg(args, "offset", 0)
		if offset < 0 {
			offset = 0
		}
		limit := intArg(args, "limit", 100)
		if limit < 1 {
			limit = 1
		}
		if limit > maxLogListLimit {
			limit = maxLogListLimit
		}
		entries, e := b.scanLogs(dir, source)
		if e != nil {
			return nil, e
		}
		// Page from the newest entries, offset counts newest-first.
		out := make([]map[string]any, 0, limit)
		for i := len(entries) - 1 - offset; i >= 0 && len(out) < limit; i-- {
			out = append(out, entries[i].public())
		}
		return map[string]any{"source": source, "entries": out, "offset": offset, "limit": limit, "total": len(entries)}, nil
	default:
		return nil, errs.Invalid("未知日志读取操作")
	}
}

func logLevelMatch(entryLevel, want string) bool {
	l := strings.ToLower(strings.TrimSpace(entryLevel))
	if want == "warning" {
		want = "warn"
	}
	if l == "warning" {
		l = "warn"
	}
	return l == want
}

// scanLogs returns matching log entries in chronological file order. The
// bounded scan reads at most maxLogScanBytes from the tail of each log file.
func (b *Broker) scanLogs(dir, source string) ([]logEntry, *errs.Error) {
	files, e := logFiles(dir, source)
	if e != nil {
		return nil, e
	}
	var out []logEntry
	for _, path := range files {
		base := filepath.Base(path)
		data, baseOffset, err := tailFile(path, maxLogScanBytes)
		if err != nil {
			continue
		}
		lineNo := 0
		// If the first line is a partial line from tail truncation, skip it
		// only when we started mid-file.
		startedMid := len(data) == maxLogScanBytes
		var offset int64
		for offset < int64(len(data)) {
			lineStart := offset
			end := offset
			for end < int64(len(data)) && data[end] != '\n' {
				end++
			}
			lineBytes := data[lineStart:end]
			offset = end
			if offset < int64(len(data)) && data[offset] == '\n' {
				offset++
			}
			line := strings.TrimSpace(string(lineBytes))
			if line == "" {
				continue
			}
			if startedMid && lineStart == 0 && !json.Valid(lineBytes) {
				continue
			}
			// IDs are byte offsets from the start of the file, not relative
			// line numbers inside the bounded tail window. The latter drift
			// whenever a new line is appended after the window is full, which
			// makes list -> read detail requests fail with NOT_FOUND.
			en := parseLogLine(line, base, lineNo+1, baseOffset+lineStart)
			lineNo++
			if en == nil {
				continue
			}
			if source != "" && !strings.EqualFold(source, "all") && !strings.EqualFold(source, "panel") {
				// A plugin id or explicit source filters entries; a direct file
				// name was already resolved by logFiles.
				if filepath.Base(source) != base && !strings.EqualFold(en.Source, source) {
					continue
				}
			}
			out = append(out, *en)
		}
	}
	return out, nil
}

func logFiles(dir, source string) ([]string, *errs.Error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	src := strings.TrimSpace(source)
	if src != "" && !strings.EqualFold(src, "all") && !strings.EqualFold(src, "panel") {
		candidate := filepath.Base(src)
		if candidate != "." && candidate != ".." && !strings.ContainsAny(candidate, `/\`) {
			if st, err := os.Stat(filepath.Join(dir, candidate)); err == nil && st.Mode().IsRegular() {
				return []string{filepath.Join(dir, candidate)}, nil
			}
		}
	}
	var files []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasPrefix(name, "nexpanel.log") && !strings.HasSuffix(name, ".log") {
			continue
		}
		full := filepath.Join(dir, name)
		st, err := os.Stat(full)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		files = append(files, full)
	}
	// Read rotated files oldest -> active so entries stay chronological.
	sort.Slice(files, func(i, j int) bool {
		return logFileOrder(filepath.Base(files[i])) < logFileOrder(filepath.Base(files[j]))
	})
	if len(files) == 0 {
		return nil, errs.New(errs.NotFound, "未找到面板日志文件")
	}
	return files, nil
}

// logFileOrder gives rotated suffixes (nexpanel.log.4) an earlier position
// than the active file (nexpanel.log). Non-rotated log files sort by name.
func logFileOrder(name string) int {
	prefix := "nexpanel.log"
	if name == prefix {
		return 1 << 30
	}
	if strings.HasPrefix(name, prefix+".") {
		if n, err := strconv.Atoi(strings.TrimPrefix(name, prefix+".")); err == nil {
			return (1 << 29) - n
		}
	}
	return 0
}

func tailFile(path string, maxBytes int64) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := st.Size()
	start := int64(0)
	if size > maxBytes {
		start = size - maxBytes
	}
	if _, err := f.Seek(start, 0); err != nil {
		return nil, 0, err
	}
	buf := make([]byte, size-start)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, 0, err
	}
	return buf[:n], start, nil
}

func parseLogLine(line, file string, lineNo int, offset int64) *logEntry {
	id := file + ":" + strconv.FormatInt(offset, 10)
	en := &logEntry{ID: id, File: file, Line: lineNo, Source: "panel", Raw: line}
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err == nil && m != nil {
		en.Map = m
		en.Time = anyString(m["time"], m["ts"], m["timestamp"])
		en.Level = strings.ToLower(strings.TrimSpace(anyString(m["level"])))
		if en.Level == "warning" {
			en.Level = "warn"
		}
		if en.Level == "" {
			en.Level = "info"
		}
		en.Message = anyString(m["msg"], m["message"], m["text"])
		if v := anyString(m["plugin_id"]); v != "" {
			en.Source = v
		} else if v := anyString(m["source"]); v != "" {
			en.Source = v
		}
		return en
	}
	// Plain-text lines (for example plugin stdout) are surfaced as info entries.
	en.Time = time.Time{}.Format(time.RFC3339)
	en.Level = "info"
	en.Message = line
	en.Map = map[string]any{"line": line}
	return en
}

func anyString(vals ...any) string {
	for _, v := range vals {
		switch t := v.(type) {
		case string:
			if t != "" {
				return t
			}
		case float64:
			return strconv.FormatFloat(t, 'f', -1, 64)
		case json.Number:
			return t.String()
		}
	}
	return ""
}

package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func TestOpenValidation(t *testing.T) {
	if _, err := Open("", Options{}); err == nil {
		t.Fatal("Open with empty dir should fail")
	}
	if _, err := Open(t.TempDir(), Options{Level: "verbose"}); err == nil {
		t.Fatal("Open with invalid level should fail")
	}
}

func TestDefaultsAndPermissions(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if l.file.maxSize != DefaultMaxSizeBytes || l.file.maxFiles != DefaultMaxFiles {
		t.Fatalf("defaults = %d bytes x %d files", l.file.maxSize, l.file.maxFiles)
	}
	if DefaultMaxSizeBytes != 5<<20 || DefaultMaxFiles != 5 {
		t.Fatal("default rotation constants changed")
	}
	if l.Level() != slog.LevelInfo {
		t.Fatalf("level = %v", l.Level())
	}
	l.Info("hello", "k", "v")
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	fi, err := os.Stat(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file permissions = %o, want 600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir permissions = %o, want 700", di.Mode().Perm())
	}
	lines := readLines(t, l.Path())
	if len(lines) != 1 || lines[0]["msg"] != "hello" || lines[0]["k"] != "v" {
		t.Fatalf("lines = %v", lines)
	}
	if _, err := l.Write([]byte("after close\n")); err == nil {
		t.Fatal("Write after Close should fail")
	}
}

func TestLevelFiltering(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{Level: "warn"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Debug("debug-msg")
	l.Info("info-msg")
	l.Warn("warn-msg")
	l.Error("error-msg")
	data, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if strings.Contains(s, "debug-msg") || strings.Contains(s, "info-msg") {
		t.Fatalf("low-level records were written: %s", s)
	}
	if !strings.Contains(s, "warn-msg") || !strings.Contains(s, "error-msg") {
		t.Fatalf("high-level records missing: %s", s)
	}
	lines := readLines(t, l.Path())
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	for _, line := range lines {
		if _, ok := line["time"]; !ok {
			t.Fatal("missing time field")
		}
		if _, ok := line["level"]; !ok {
			t.Fatal("missing level field")
		}
	}
}

func TestRedactionInLogs(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Info("login",
		"user", "alice",
		"token", "tok-123",
		"password", "pw-secret",
		"Authorization", "Bearer abc",
		"cookie", "c=1",
		"nested", map[string]any{
			"secret": "s-secret",
			"ok":     "visible",
			"list":   []any{map[string]any{"api_key": "k-secret", "name": "n"}},
		},
	)
	l.Slog().Info("slog", slog.String("access_token", "slog-token"), slog.Any("cfg", map[string]string{"client_secret": "cs-secret", "host": "h"}))

	data, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, secret := range []string{"tok-123", "pw-secret", "Bearer abc", "c=1", "s-secret", "k-secret", "slog-token", "cs-secret"} {
		if strings.Contains(s, secret) {
			t.Fatalf("secret %q leaked into log: %s", secret, s)
		}
	}
	for _, visible := range []string{"alice", "visible", "h"} {
		if !strings.Contains(s, visible) {
			t.Fatalf("non-sensitive value %q missing: %s", visible, s)
		}
	}
	if !strings.Contains(s, RedactedValue) {
		t.Fatalf("redaction marker missing: %s", s)
	}
	lines := readLines(t, l.Path())
	if len(lines) != 2 {
		t.Fatalf("got %d lines", len(lines))
	}
}

func TestRedactHelpers(t *testing.T) {
	for _, key := range []string{"token", "Password", "authorization", "Cookie", "client_secret", "api_key", "private_key", "x-api-key", "session_id"} {
		if !IsSensitiveKey(key) {
			t.Fatalf("IsSensitiveKey(%q) = false", key)
		}
	}
	for _, key := range []string{"user", "plugin_id", "handler", "message", "status"} {
		if IsSensitiveKey(key) {
			t.Fatalf("IsSensitiveKey(%q) = true", key)
		}
	}
	args := Redact("user", "bob", "token", "abc", "nested", map[string]any{"password": "p", "x": 1})
	if args[0] != "user" || args[1] != "bob" || args[3] != RedactedValue {
		t.Fatalf("Redact args = %#v", args)
	}
	nested, ok := args[5].(map[string]any)
	if !ok || nested["password"] != RedactedValue || nested["x"] != 1 {
		t.Fatalf("nested = %#v", args[5])
	}
	res := RedactAny(map[string]any{"token": "t", "deep": []any{map[string]any{"cookie": "c", "n": 1}}})
	m := res.(map[string]any)
	if m["token"] != RedactedValue {
		t.Fatal("token not redacted")
	}
	deep := m["deep"].([]any)[0].(map[string]any)
	if deep["cookie"] != RedactedValue || deep["n"] != 1 {
		t.Fatalf("deep = %#v", deep)
	}
}

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{MaxSizeBytes: 300, MaxFiles: 3})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		l.Info("rotation", "seq", i, "pad", strings.Repeat("x", 160))
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) != 3 {
		t.Fatalf("files after rotation = %v, want 3", names)
	}
	if names[0] != LogFileName || names[1] != LogFileName+".1" || names[2] != LogFileName+".2" {
		t.Fatalf("unexpected rotation names: %v", names)
	}
	for _, name := range names {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() > 300 {
			t.Fatalf("%s size = %d, exceeds max 300", name, fi.Size())
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s permissions = %o", name, fi.Mode().Perm())
		}
	}
	active, err := os.ReadFile(filepath.Join(dir, LogFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(active), `"seq":29`) {
		t.Fatalf("newest record missing from active log: %s", active)
	}
	all := string(active)
	for i := 1; i <= 2; i++ {
		b, err := os.ReadFile(filepath.Join(dir, LogFileName+"."+string(rune('0'+i))))
		if err != nil {
			t.Fatal(err)
		}
		all += string(b)
	}
	if strings.Contains(all, `"seq":0`) {
		t.Fatal("oldest record should have rotated out")
	}
}

func TestRotationSingleFile(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{MaxSizeBytes: 200, MaxFiles: 1})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		l.Info("rotation", "pad", strings.Repeat("y", 150))
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != LogFileName {
		t.Fatalf("unexpected files with MaxFiles=1: %v", entries)
	}
}

func TestReopenAppends(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("first")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	l2.Info("second")
	lines := readLines(t, l2.Path())
	if len(lines) != 2 || lines[0]["msg"] != "first" || lines[1]["msg"] != "second" {
		t.Fatalf("lines = %v", lines)
	}
}

func TestConsoleMirrorAndWriter(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	l, err := Open(dir, Options{Console: true, ConsoleWriter: &buf})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Info("mirror", "k", "v")
	if !strings.Contains(buf.String(), `"msg":"mirror"`) {
		t.Fatalf("console output = %q", buf.String())
	}
	if _, err := l.Writer().Write([]byte("raw-line\n")); err != nil {
		t.Fatalf("Writer.Write: %v", err)
	}
	data, _ := os.ReadFile(l.Path())
	if !strings.Contains(string(data), `"msg":"mirror"`) || !strings.Contains(string(data), "raw-line") {
		t.Fatalf("file output = %q", data)
	}
	if !strings.Contains(buf.String(), "raw-line") {
		t.Fatal("console should mirror raw writes")
	}
}

func TestConcurrentLogging(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, Options{MaxSizeBytes: 1024, MaxFiles: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				l.Info("concurrent", "g", i, "j", j, "token", "must-not-leak")
			}
		}(i)
	}
	wg.Wait()
	data, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "must-not-leak") {
		t.Fatal("token leaked during concurrent logging")
	}
}

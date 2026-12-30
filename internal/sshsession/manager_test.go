//go:build linux

package sshsession

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInteractiveSessionWithPTY(t *testing.T) {
	bin := t.TempDir()
	fake := filepath.Join(bin, "ssh")
	script := "#!/bin/sh\nprintf 'WELCOME\\n'\nwhile IFS= read -r line; do printf 'OUT:%s\\n' \"$line\"; if [ \"$line\" = exit ]; then exit 0; fi; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	m := New()
	defer m.CloseAll()
	ctx := context.Background()
	res, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "open", map[string]any{
		"host": "127.0.0.1", "port": 22, "username": "root", "password": "secret", "cols": 80, "rows": 24,
	})
	if e != nil {
		t.Fatalf("open: %v", e)
	}
	id := res.(map[string]any)["session_id"].(string)
	var out strings.Builder
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "WELCOME") {
		r, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "read", map[string]any{"session_id": id, "timeout_ms": 200})
		if e != nil {
			t.Fatalf("read: %v", e)
		}
		out.WriteString(r.(map[string]any)["data"].(string))
	}
	if !strings.Contains(out.String(), "WELCOME") {
		t.Fatalf("missing welcome output, got %q", out.String())
	}
	if _, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "write", map[string]any{"session_id": id, "data": "hello\n"}); e != nil {
		t.Fatalf("write: %v", e)
	}
	out.Reset()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "OUT:hello") {
		r, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "read", map[string]any{"session_id": id, "timeout_ms": 200})
		if e != nil {
			t.Fatalf("read echo: %v", e)
		}
		out.WriteString(r.(map[string]any)["data"].(string))
	}
	if !strings.Contains(out.String(), "OUT:hello") {
		t.Fatalf("missing echoed output, got %q", out.String())
	}
	if _, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "resize", map[string]any{"session_id": id, "cols": 100, "rows": 30}); e != nil {
		t.Fatalf("resize: %v", e)
	}
	// Another user cannot drive the session.
	if _, e := m.Invoke(ctx, "server.ssh-hosts", "u2", "read", map[string]any{"session_id": id}); e == nil || e.Code != "NOT_FOUND" {
		t.Fatalf("cross-user read err = %v", e)
	}
	if _, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "close", map[string]any{"session_id": id}); e != nil {
		t.Fatalf("close: %v", e)
	}
	if _, e := m.Invoke(ctx, "server.ssh-hosts", "u1", "read", map[string]any{"session_id": id}); e == nil || e.Code != "NOT_FOUND" {
		t.Fatalf("read after close err = %v", e)
	}
}

func TestOpenValidation(t *testing.T) {
	m := New()
	_, e := m.Invoke(context.Background(), "p", "u", "open", map[string]any{"host": "--help", "username": "root", "password": "x"})
	if e == nil || e.Code != "INVALID_ARGUMENT" {
		t.Fatalf("want invalid host, got %v", e)
	}
	_, e = m.Invoke(context.Background(), "p", "u", "open", map[string]any{"host": "127.0.0.1", "username": "root"})
	if e == nil || e.Code != "INVALID_ARGUMENT" {
		t.Fatalf("want credential required, got %v", e)
	}
}

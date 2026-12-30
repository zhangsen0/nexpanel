package capability

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/rbac"
)

func TestLogsReadListFilterAndDetail(t *testing.T) {
	dir := t.TempDir()
	lines := strings.Join([]string{
		`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"panel started"}`,
		`{"time":"2026-01-01T00:00:01Z","level":"WARN","msg":"slow request","plugin_id":"monitor.log-center"}`,
		`{"time":"2026-01-01T00:00:02Z","level":"ERROR","msg":"boom"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "nexpanel.log"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &Broker{LogDir: dir}
	sc := Context{
		PluginID: "monitor.log-center", UserID: "u1", Role: rbac.RoleAdmin,
		Capabilities: map[string]bool{"logs.read": true},
		ApprovedCaps: map[string]bool{"logs.read": true},
	}
	res, e := b.Invoke(context.Background(), sc, "logs.read", "list", map[string]any{"source": "panel", "limit": 2})
	if e != nil {
		t.Fatalf("list: %v", e)
	}
	m := res.(map[string]any)
	entries := m["entries"].([]map[string]any)
	if len(entries) != 2 || entries[0]["message"] != "boom" || entries[1]["message"] != "slow request" {
		t.Fatalf("unexpected entries: %#v", entries)
	}
	res, e = b.Invoke(context.Background(), sc, "logs.read", "list", map[string]any{"level": "warn", "query": "slow"})
	if e != nil {
		t.Fatalf("filter: %v", e)
	}
	entries = res.(map[string]any)["entries"].([]map[string]any)
	if len(entries) != 1 || entries[0]["source"] != "monitor.log-center" {
		t.Fatalf("filter entries: %#v", entries)
	}
	id := entries[0]["id"].(string)
	res, e = b.Invoke(context.Background(), sc, "logs.read", "read", map[string]any{"id": id})
	if e != nil {
		t.Fatalf("read detail: %v", e)
	}
	detail := res.(map[string]any)["entry"].(map[string]any)
	if detail["id"] != id || detail["message"] != "slow request" {
		t.Fatalf("detail: %#v", detail)
	}
	if _, e := b.Invoke(context.Background(), sc, "logs.read", "read", map[string]any{"id": "missing:1"}); e == nil || e.Code != "NOT_FOUND" {
		t.Fatalf("missing id err = %v", e)
	}
}

func TestLogsReadRequiresCapabilityAndSourceCannotEscape(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.log")
	_ = os.WriteFile(secret, []byte(`{"level":"info","msg":"secret"}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "nexpanel.log"), []byte(`{"level":"info","msg":"ok"}`+"\n"), 0o600)
	b := &Broker{LogDir: dir}
	sc := Context{PluginID: "p", UserID: "u", Role: rbac.RoleAdmin,
		Capabilities: map[string]bool{"logs.read": true}, ApprovedCaps: map[string]bool{"logs.read": false}}
	if _, e := b.Invoke(context.Background(), sc, "logs.read", "list", map[string]any{}); e == nil || e.Code != "CAPABILITY_DENIED" {
		t.Fatalf("want capability denied, got %v", e)
	}
	sc.ApprovedCaps["logs.read"] = true
	res, e := b.Invoke(context.Background(), sc, "logs.read", "list", map[string]any{"source": "../secret.log"})
	if e != nil {
		t.Fatalf("traversal source should not read outside dir: %v", e)
	}
	entries := res.(map[string]any)["entries"].([]map[string]any)
	if len(entries) != 0 {
		t.Fatalf("traversal source must not read outside LogDir: %#v", entries)
	}
}

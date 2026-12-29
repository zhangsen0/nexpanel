package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	builtin "github.com/zhangsen0/nexpanel/builtin-plugins"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/osadapter/mock"
	"github.com/zhangsen0/nexpanel/internal/plugin/manager"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/sdk/nexscript"
)

type extraBuiltinProvider struct {
	base  builtin.Provider
	extra []manager.Builtin
}

func (p extraBuiltinProvider) Builtins() ([]manager.Builtin, error) {
	out, err := p.base.Builtins()
	if err != nil {
		return nil, err
	}
	return append(out, p.extra...), nil
}

func compileTestModule(t *testing.T, id, src string) []byte {
	t.Helper()
	mod, err := nexscript.Compile([]byte(src), "source/main.nxs")
	if err != nil {
		t.Fatalf("compile %s: %v", id, err)
	}
	raw, err := nvm.Encode(mod)
	if err != nil {
		t.Fatalf("encode %s: %v", id, err)
	}
	return raw
}

func TestProviderServicePluginsAvailableToConsumerPlugins(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:0"
	cfg.ConfigDir = root
	cfg.DataDir = filepath.Join(root, "data")
	cfg.LogDir = filepath.Join(root, "logs")
	cfg.OfficialMarketRepo = ""
	cfg.UpdateMetadataURL = ""
	cfg.PluginFileRoots = map[string][]string{"core.test-provider-consumer": {"/"}}
	for _, dir := range []string{cfg.DataDir, cfg.LogDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mockOS := mock.New(mock.Options{DataDir: filepath.Join(root, "os"), Profile: "linux-debian"})
	if err := mockOS.SeedFiles(map[string][]byte{"/data/backup.bin": []byte("nexpanel-provider-backup")}); err != nil {
		t.Fatal(err)
	}
	mod := compileTestModule(t, "core.test-provider-consumer", `
import panel.core

export fn list_users(args: map) -> Result {
    return panel.core.invoke("system.user.read", "list", {});
}

export fn hash_file(args: map) -> Result {
    return panel.core.invoke("backup.hash", "hash", {"path": args.path});
}
`)
	consumer := manager.Builtin{
		Manifest: manifest.Manifest{
			SchemaVersion:  1,
			ID:             "core.test-provider-consumer",
			Name:           "Provider consumer test",
			Version:        "1.0.0",
			Description:    "test consumer for provided system capabilities",
			Vendor:         "NexPanel",
			APIVersion:     "1",
			MinCoreVersion: "0.1.0",
			Platforms:      []string{runtime.GOOS + "/" + runtime.GOARCH},
			Entrypoints:    map[string]string{"list_users": "list_users", "hash_file": "hash_file"},
			Capabilities:   []string{"system.user.read", "backup.hash"},
			Requires: []manifest.CapabilityRequirement{
				{Capability: "system.user.read", Version: "1.0.0"},
				{Capability: "backup.hash", Version: "1.0.0"},
			},
		},
		Module: mod,
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	provider := extraBuiltinProvider{
		base:  builtin.Provider{CoreVersion: config.Version, Platform: platform, KnownCaps: rbac.KnownSet()},
		extra: []manager.Builtin{consumer},
	}
	app, err := New(context.Background(), cfg, Options{BuiltinProvider: provider, OS: mockOS, SkipJobWorkers: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(app.Close)

	for cap, want := range map[string]string{
		"container.read":   "core.container-service",
		"database.read":    "core.database-service",
		"system.user.read": "core.user-service",
		"backup.hash":      "core.backup-service",
	} {
		got, _, ok := app.Plugins.ResolveProvider(cap)
		if !ok || got != want {
			t.Fatalf("provider for %s = %q (ok=%v), want %q", cap, got, ok, want)
		}
	}
	user := rbac.User{Username: "owner", Role: rbac.RoleOwner}
	res, e := app.Plugins.Invoke(context.Background(), user, "req-provider-users", "core.test-provider-consumer", "list_users", map[string]any{})
	if e != nil {
		t.Fatalf("list_users via provider: %v", e)
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "root") || !strings.Contains(string(raw), "alice") {
		t.Fatalf("provider users result = %s", raw)
	}
	res, e = app.Plugins.Invoke(context.Background(), user, "req-provider-hash", "core.test-provider-consumer", "hash_file", map[string]any{"path": "/data/backup.bin"})
	if e != nil {
		t.Fatalf("hash_file via provider: %v", e)
	}
	raw, _ = json.Marshal(res)
	if !strings.Contains(string(raw), "sha256") || !strings.Contains(string(raw), "hash") {
		t.Fatalf("provider hash result = %s", raw)
	}
}

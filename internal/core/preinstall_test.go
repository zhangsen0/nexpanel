package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	builtin "github.com/zhangsen0/nexpanel/builtin-plugins"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/rbac"
)

func TestEnsurePreinstalledCorePluginsMarksExistingSet(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:0"
	cfg.ConfigDir = root
	cfg.DataDir = filepath.Join(root, "data")
	cfg.LogDir = filepath.Join(root, "logs")
	cfg.OfficialMarketRepo = ""
	cfg.UpdateMetadataURL = ""
	for _, dir := range []string{cfg.DataDir, cfg.LogDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	provider := builtin.Provider{
		CoreVersion: config.Version,
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		KnownCaps:   rbac.KnownSet(),
	}
	app, err := New(context.Background(), cfg, Options{BuiltinProvider: provider, SkipJobWorkers: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(app.Close)
	if err := app.EnsurePreinstalledCorePlugins(context.Background()); err != nil {
		t.Fatalf("EnsurePreinstalledCorePlugins: %v", err)
	}
	for _, id := range preinstallCorePluginIDs {
		var marker preinstallMarker
		ok, err := app.Store.GetJSON(preinstallMarkerNS, id, &marker)
		if err != nil || !ok || !marker.Completed {
			t.Fatalf("missing completed preinstall marker for %s: ok=%v err=%v", id, ok, err)
		}
	}
	// A second run, with all fixtures already installed and marked, must be a
	// pure local no-op (no market source is configured in this test).
	if err := app.EnsurePreinstalledCorePlugins(context.Background()); err != nil {
		t.Fatalf("second EnsurePreinstalledCorePlugins: %v", err)
	}
}

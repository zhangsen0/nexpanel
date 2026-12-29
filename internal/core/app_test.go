package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/config"
)

func TestNewWiresServicePrimitives(t *testing.T) {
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
	app, err := New(context.Background(), cfg, Options{SkipJobWorkers: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(app.Close)

	if app.Broker == nil {
		t.Fatal("app.Broker is nil")
	}
	if app.FileStream == nil {
		t.Fatal("app.FileStream is nil")
	}
	if app.Broker.FileStream != app.FileStream {
		t.Fatal("broker.FileStream is not the app's stream service")
	}
	if app.Broker.Containers == nil {
		t.Fatal("broker.Containers is nil")
	}
	if app.Broker.Databases == nil {
		t.Fatal("broker.Databases is nil")
	}
	if app.Broker.Providers == nil {
		t.Fatal("broker.Providers is nil")
	}
	if app.Broker.Providers != app.Plugins {
		t.Fatal("broker.Providers is not the plugin manager")
	}
	if app.Plugins == nil {
		t.Fatal("app.Plugins is nil")
	}
}

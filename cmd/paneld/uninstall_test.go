package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUninstallTargets(t *testing.T) {
	got := uninstallTargets("/etc/nexpanel/paneld.json", "/var/lib/nexpanel", "/var/log/nexpanel", false)
	want := map[string]bool{
		"/usr/local/bin/paneld":                false,
		"/etc/systemd/system/nexpanel.service": false,
		"/etc/nexpanel":                        false,
		"/var/lib/nexpanel":                    false,
		"/var/log/nexpanel":                    false,
		"/root/nexpanel-initial-admin.txt":     false,
	}
	for _, p := range got {
		if _, ok := want[p]; ok {
			want[p] = true
		}
		if p == "/" || p == "." {
			t.Fatalf("dangerous target: %q", p)
		}
	}
	for p, found := range want {
		if !found {
			t.Fatalf("missing target %s in %v", p, got)
		}
	}
	keep := uninstallTargets("/etc/nexpanel/paneld.json", "/srv/panel-data", "/srv/panel-logs", true)
	for _, p := range keep {
		if p == "/srv/panel-data" {
			t.Fatalf("keep-data should not remove data dir: %v", keep)
		}
	}
}

func TestUninstallRemovesTempRoot(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	logs := filepath.Join(root, "logs")
	confDir := filepath.Join(root, "etc-nexpanel")
	for _, d := range []string{data, logs, confDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "x"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(confDir, "paneld.json")
	targets := uninstallTargets(cfgPath, data, logs, false)
	for _, p := range targets {
		if p == "/usr/local/bin/paneld" || p == "/etc/nexpanel" || p == "/root/nexpanel-initial-admin.txt" {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			t.Fatalf("remove %s: %v", p, err)
		}
	}
	for _, p := range []string{data, logs, cfgPath} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("path still exists: %s", p)
		}
	}
}

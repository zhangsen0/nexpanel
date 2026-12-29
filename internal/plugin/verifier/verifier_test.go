package verifier

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

func testManifest(withUI bool) *manifest.Manifest {
	m := &manifest.Manifest{
		SchemaVersion:  1,
		ID:             "example.demo",
		Name:           "Demo",
		Version:        "1.0.0",
		Description:    "Demo plugin",
		Vendor:         "Example",
		APIVersion:     "1",
		MinCoreVersion: "1.0.0",
		Platforms:      []string{"linux/amd64", "linux/arm64", "windows/amd64"},
		Entrypoints:    map[string]string{"run": "run"},
		Capabilities:   []string{"system.info.read"},
	}
	if withUI {
		m.UI = &manifest.UISpec{
			Entry: "ui/index.html",
			Navigation: &manifest.Navigation{
				GroupID: "system",
				Items: []manifest.NavItem{
					{ID: "main", Title: "Main", Icon: "box", Route: "main", Order: 100},
				},
			},
			Routes: []string{"main"},
		}
	}
	return m
}

func testModule(t *testing.T, exports map[string]uint16) []byte {
	t.Helper()
	m := &nvm.Module{
		Name:    "example.demo",
		Version: nvm.FormatVersion,
		Functions: []nvm.Function{
			{Name: "run", Args: 0, Locals: 0, Code: []byte{nvm.OpConstNull, nvm.OpRet}},
		},
		Exports: exports,
	}
	raw, err := nvm.Encode(m)
	if err != nil {
		t.Fatalf("encode module: %v", err)
	}
	if _, err := nvm.Decode(raw); err != nil {
		t.Fatalf("decode encoded module: %v", err)
	}
	return raw
}

func writeFile(t *testing.T, dir, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func newPluginDir(t *testing.T, withUI bool) string {
	t.Helper()
	dir := t.TempDir()
	raw, err := json.Marshal(testManifest(withUI))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "plugin.json", raw)
	writeFile(t, dir, "module.nvm", testModule(t, map[string]uint16{"run": 0}))
	if withUI {
		writeFile(t, dir, "ui/index.html", []byte("<!doctype html><div id=app></div>"))
	}
	return dir
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %s, got nil", code)
	}
	var e *errs.Error
	if !errors.As(err, &e) {
		t.Fatalf("expected *errs.Error, got %T: %v", err, err)
	}
	if e.Code != code {
		t.Fatalf("error code = %s, want %s (%v)", e.Code, code, err)
	}
}

func TestVerifyDirSuccess(t *testing.T) {
	dir := newPluginDir(t, true)
	res, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64", KnownCapabilities: map[string]bool{"system.info.read": true}})
	if err != nil {
		t.Fatalf("VerifyDir: %v", err)
	}
	if res.Manifest.ID != "example.demo" || res.Manifest.Version != "1.0.0" {
		t.Fatalf("manifest = %+v", res.Manifest)
	}
	if res.Module == nil || len(res.Module.Exports) != 1 {
		t.Fatalf("module = %+v", res.Module)
	}
	if len(res.Files) != 3 || res.Files[0] != "module.nvm" || res.Files[1] != "plugin.json" || res.Files[2] != "ui/index.html" {
		t.Fatalf("files = %v", res.Files)
	}
	if len(res.Exports) != 1 || res.Exports[0] != "run" {
		t.Fatalf("exports = %v", res.Exports)
	}
	if res.TotalBytes <= 0 || res.FileListVerified {
		t.Fatalf("result = %+v", res)
	}
}

func TestVerifyDirWithoutUI(t *testing.T) {
	dir := newPluginDir(t, false)
	if _, err := VerifyDir(dir, Options{CoreVersion: "1.0.0", Platform: "linux/amd64"}); err != nil {
		t.Fatalf("UI-less plugin rejected: %v", err)
	}
}

func TestVerifyDirMissingModule(t *testing.T) {
	dir := newPluginDir(t, true)
	if err := os.Remove(filepath.Join(dir, "module.nvm")); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirBadModule(t *testing.T) {
	dir := newPluginDir(t, true)
	writeFile(t, dir, "module.nvm", []byte("NVM1garbage"))
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirBadManifest(t *testing.T) {
	dir := newPluginDir(t, true)
	writeFile(t, dir, "plugin.json", []byte(`{"schema_version":1,"id":"Bad ID"}`))
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)

	writeFile(t, dir, "plugin.json", []byte(`not json`))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)

	// Unknown fields in the manifest are rejected.
	raw, _ := json.Marshal(testManifest(true))
	writeFile(t, dir, "plugin.json", append(raw[:len(raw)-1], []byte(`,"unexpected":true}`)...))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirUnknownEntrypoint(t *testing.T) {
	dir := newPluginDir(t, true)
	writeFile(t, dir, "module.nvm", testModule(t, map[string]uint16{"other": 0}))
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirMissingUI(t *testing.T) {
	dir := newPluginDir(t, true)
	if err := os.Remove(filepath.Join(dir, "ui", "index.html")); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirForbiddenFiles(t *testing.T) {
	t.Run("script extension", func(t *testing.T) {
		dir := newPluginDir(t, true)
		writeFile(t, dir, "tools/install.sh", []byte("#!/bin/sh\necho hi\n"))
		_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
		wantCode(t, err, errs.PluginInvalid)
	})
	t.Run("exe extension", func(t *testing.T) {
		dir := newPluginDir(t, true)
		writeFile(t, dir, "bin/helper.EXE", []byte("plain"))
		_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
		wantCode(t, err, errs.PluginInvalid)
	})
	t.Run("elf magic", func(t *testing.T) {
		dir := newPluginDir(t, true)
		writeFile(t, dir, "assets/data.bin", []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0})
		_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
		wantCode(t, err, errs.PluginInvalid)
	})
	t.Run("pe magic", func(t *testing.T) {
		dir := newPluginDir(t, true)
		writeFile(t, dir, "assets/data.bin", []byte{'M', 'Z', 0x90, 0})
		_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
		wantCode(t, err, errs.PluginInvalid)
	})
	t.Run("symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires privileges on Windows")
		}
		dir := newPluginDir(t, true)
		outside := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "ui", "link.txt")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
		wantCode(t, err, errs.PluginInvalid)
	})
}

func TestVerifyDirCompatibility(t *testing.T) {
	dir := newPluginDir(t, true)
	_, err := VerifyDir(dir, Options{CoreVersion: "0.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginIncompatible)
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "windows/amd64"})
	if err != nil {
		// Platform is declared in the test manifest, so this must pass.
		t.Fatalf("declared platform rejected: %v", err)
	}
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "plan9/amd64"})
	wantCode(t, err, errs.PluginIncompatible)
}

func TestVerifyDirUnknownCapability(t *testing.T) {
	dir := newPluginDir(t, true)
	_, err := VerifyDir(dir, Options{
		CoreVersion:       "1.5.0",
		Platform:          "linux/amd64",
		KnownCapabilities: map[string]bool{"other.cap": true},
	})
	wantCode(t, err, errs.PluginInvalid)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFilesJSON(t *testing.T, dir string, entries []FileEntry) {
	t.Helper()
	list := FileList{SchemaVersion: 1, Files: entries}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "files.json", raw)
}

func fileListFor(t *testing.T, dir string, paths ...string) []FileEntry {
	t.Helper()
	var entries []FileEntry
	for _, p := range paths {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, FileEntry{Path: p, SizeBytes: int64(len(data)), SHA256: sha256Hex(data)})
	}
	return entries
}

func TestVerifyDirFileList(t *testing.T) {
	dir := newPluginDir(t, true)
	paths := []string{"plugin.json", "module.nvm", "ui/index.html"}
	writeFilesJSON(t, dir, fileListFor(t, dir, paths...))
	res, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	if err != nil {
		t.Fatalf("valid files.json rejected: %v", err)
	}
	if !res.FileListVerified || len(res.Files) != 4 {
		t.Fatalf("result = %+v", res)
	}

	// Tampered file content.
	writeFile(t, dir, "ui/index.html", []byte("tampered"))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
	writeFile(t, dir, "ui/index.html", []byte("<!doctype html><div id=app></div>"))

	// Extra file not covered by files.json.
	writeFile(t, dir, "extra.txt", []byte("extra"))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
	if err := os.Remove(filepath.Join(dir, "extra.txt")); err != nil {
		t.Fatal(err)
	}

	// Listed file missing on disk.
	writeFilesJSON(t, dir, append(fileListFor(t, dir, paths...), FileEntry{
		Path: "missing.txt", SizeBytes: 1, SHA256: sha256Hex([]byte("x")),
	}))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)

	// Listing itself is rejected.
	writeFilesJSON(t, dir, append(fileListFor(t, dir, paths...), FileEntry{
		Path: FileListName, SizeBytes: 1, SHA256: sha256Hex([]byte("x")),
	}))
	_, err = VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64"})
	wantCode(t, err, errs.PluginInvalid)
}

func TestVerifyDirRequireFileList(t *testing.T) {
	dir := newPluginDir(t, true)
	_, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64", RequireFileList: true})
	wantCode(t, err, errs.PluginInvalid)
	writeFilesJSON(t, dir, fileListFor(t, dir, "plugin.json", "module.nvm", "ui/index.html"))
	if _, err := VerifyDir(dir, Options{CoreVersion: "1.5.0", Platform: "linux/amd64", RequireFileList: true}); err != nil {
		t.Fatalf("RequireFileList with files.json failed: %v", err)
	}
}

func TestVerifyDirInvalidInputs(t *testing.T) {
	if _, err := VerifyDir(filepath.Join(t.TempDir(), "missing"), Options{}); err == nil {
		t.Fatal("missing directory accepted")
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDir(f, Options{}); err == nil {
		t.Fatal("regular file accepted as plugin dir")
	}
	dir := newPluginDir(t, true)
	if _, err := VerifyDir(dir, Options{ManifestPath: "../plugin.json"}); err == nil {
		t.Fatal("traversal manifest path accepted")
	}
	if _, err := VerifyDir(dir, Options{ModulePath: "/module.nvm"}); err == nil {
		t.Fatal("absolute module path accepted")
	}
}

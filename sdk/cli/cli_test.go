package cli

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
	"github.com/zhangsen0/nexpanel/sdk/templates"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := Run(args, &out, &errBuf)
	return code, out.String(), errBuf.String()
}

func mustInit(t *testing.T, templateName string) (dir string) {
	t.Helper()
	parent := t.TempDir()
	id := "dev.example." + templateName
	code, out, errOut := runCLI(t, "plugin", "init", id, "--template", templateName, "--dir", parent)
	if code != 0 {
		t.Fatalf("init %s failed (%d): %s%s", templateName, code, out, errOut)
	}
	return filepath.Join(parent, id)
}

func fileSHA(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestInitBuildPackValidateDoctor(t *testing.T) {
	dir := mustInit(t, "hello")
	if _, err := os.Stat(filepath.Join(dir, "source", "main.nxs")); err != nil {
		t.Fatalf("source/main.nxs missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ui", "index.html")); err != nil {
		t.Fatalf("ui/index.html missing: %v", err)
	}
	rawManifest, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if !strings.Contains(string(rawManifest), `"id": "dev.example.hello"`) {
		t.Fatalf("plugin id not substituted:\n%s", rawManifest)
	}
	if strings.Contains(string(rawManifest), "__PLUGIN") {
		t.Fatalf("unresolved placeholder in manifest")
	}

	// plugin test before build (no artifacts written).
	code, out, errOut := runCLI(t, "plugin", "test", "--dir", dir)
	if code != 0 {
		t.Fatalf("test failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "test ok: dev.example.hello@1.0.0") {
		t.Fatalf("unexpected test output: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Fatalf("plugin test must not create dist/: %v", err)
	}

	code, out, errOut = runCLI(t, "plugin", "build", "--dir", dir)
	if code != 0 {
		t.Fatalf("build failed: %s%s", out, errOut)
	}
	artifact := filepath.Join(dir, "dist", "dev.example.hello-1.0.0.nxp")
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("artifact missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "module.nvm")); err != nil {
		t.Fatalf("module.nvm missing: %v", err)
	}
	sha1 := fileSHA(t, artifact)

	// Reproducible: pack produces byte-identical output.
	code, out, errOut = runCLI(t, "plugin", "pack", "--dir", dir)
	if code != 0 {
		t.Fatalf("pack failed: %s%s", out, errOut)
	}
	if sha2 := fileSHA(t, artifact); sha2 != sha1 {
		t.Fatalf("package is not reproducible: %s != %s", sha1, sha2)
	}

	code, out, errOut = runCLI(t, "plugin", "validate", dir)
	if code != 0 || !strings.Contains(out, "valid directory dev.example.hello@1.0.0") {
		t.Fatalf("validate dir failed: %s%s", out, errOut)
	}
	code, out, errOut = runCLI(t, "plugin", "validate", artifact)
	if code != 0 || !strings.Contains(out, "valid package dev.example.hello@1.0.0") {
		t.Fatalf("validate package failed: %s%s", out, errOut)
	}

	code, out, errOut = runCLI(t, "plugin", "doctor", "--dir", dir)
	if code != 0 {
		t.Fatalf("doctor failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "doctor: all checks passed") {
		t.Fatalf("unexpected doctor output: %s", out)
	}

	// Menu validation and preview.
	code, out, errOut = runCLI(t, "plugin", "menu", "validate", "--dir", dir)
	if code != 0 || !strings.Contains(out, "menu validate: ok") {
		t.Fatalf("menu validate failed: %s%s", out, errOut)
	}
	code, out, errOut = runCLI(t, "plugin", "menu", "preview", "--dir", dir, "--html", "--no-serve")
	if code != 0 {
		t.Fatalf("menu preview failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "<!DOCTYPE html>") || !strings.Contains(out, "dev.example.hello") {
		t.Fatalf("unexpected preview HTML: %s", out)
	}
	code, out, _ = runCLI(t, "plugin", "menu", "preview", "--dir", dir, "--no-serve")
	if code != 0 || !strings.Contains(out, "概览") {
		t.Fatalf("unexpected text menu preview (%d): %s", code, out)
	}
}

func TestInitRefusesToOverwrite(t *testing.T) {
	dir := mustInit(t, "hello")
	src := filepath.Join(dir, "source", "main.nxs")
	original, _ := os.ReadFile(src)
	modified := append(original, []byte("\n// user change\n")...)
	if err := os.WriteFile(src, modified, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "plugin", "init", "dev.example.hello", "--template=hello", "--dir", filepath.Dir(dir))
	if code == 0 {
		t.Fatal("init must refuse to overwrite an existing project")
	}
	if !strings.Contains(errOut, "refusing to overwrite") {
		t.Fatalf("unexpected error: %s", errOut)
	}
	after, _ := os.ReadFile(src)
	if string(after) != string(modified) {
		t.Fatal("existing source file was overwritten")
	}
}

func TestAllTemplatesBuildAndValidate(t *testing.T) {
	for _, name := range templates.Names() {
		t.Run(name, func(t *testing.T) {
			dir := mustInit(t, name)
			code, out, errOut := runCLI(t, "plugin", "build", "--dir", dir)
			if code != 0 {
				t.Fatalf("build failed: %s%s", out, errOut)
			}
			if _, err := os.Stat(filepath.Join(dir, "dist", "dev.example."+name+"-1.0.0.nxp")); err != nil {
				t.Fatalf("artifact missing: %v", err)
			}
			code, out, errOut = runCLI(t, "plugin", "validate", filepath.Join(dir, "dist", "dev.example."+name+"-1.0.0.nxp"))
			if code != 0 {
				t.Fatalf("validate failed: %s%s", out, errOut)
			}
		})
	}
}

func TestBuildRejectsUndeclaredCapability(t *testing.T) {
	dir := mustInit(t, "crud")
	src := filepath.Join(dir, "source", "main.nxs")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	needle := "export fn list(args: map) -> Result {"
	if !strings.Contains(string(raw), needle) {
		t.Fatal("unexpected crud template source")
	}
	updated := strings.Replace(string(raw), needle, needle+"\n    let info = panel.core.invoke(\"system.info.read\", \"identity\", {});", 1)
	if err := os.WriteFile(src, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "plugin", "build", "--dir", dir)
	if code == 0 {
		t.Fatal("build must fail when a capability is used but not declared")
	}
	if !strings.Contains(errOut, "system.info.read") || !strings.Contains(errOut, "not declared") {
		t.Fatalf("unexpected error: %s", errOut)
	}
}

func TestBuildRejectsUnknownHostCall(t *testing.T) {
	dir := mustInit(t, "crud")
	src := filepath.Join(dir, "source", "main.nxs")
	raw, _ := os.ReadFile(src)
	updated := strings.Replace(string(raw), "export fn list(args: map) -> Result {", "export fn list(args: map) -> Result {\n    let x = panel.future.thing(1);", 1)
	if err := os.WriteFile(src, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "plugin", "build", "--dir", dir)
	if code == 0 || !strings.Contains(errOut, "panel.future.thing") {
		t.Fatalf("expected unknown host call error, got code=%d stderr=%s", code, errOut)
	}
}

func TestProviderPluginMayForwardDynamicOperation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "provider")
	if err := os.MkdirAll(filepath.Join(dir, "source"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifestJSON := `{
  "schema_version": 1,
  "id": "dev.example.provider",
  "name": "Example provider",
  "version": "1.0.0",
  "description": "Provider plugin used by SDK tests.",
  "vendor": "NexPanel",
  "api_version": "1",
  "min_core_version": "0.1.0",
  "platforms": ["linux/amd64", "linux/arm64", "windows/amd64"],
  "entrypoints": {"provide": "provide"},
  "capabilities": ["container.runtime"],
  "provides": [
    {"capability": "container.read", "version": "1.0.0", "entrypoint": "provide", "operations": ["status", "list"]}
  ],
  "limits": {}
}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	source := `import panel.core

export fn provide(call: map) -> Result {
    return panel.core.invoke("container.runtime", call.operation, call.args);
}
`
	if err := os.WriteFile(filepath.Join(dir, "source", "main.nxs"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "plugin", "test", "--dir", dir)
	if code != 0 {
		t.Fatalf("provider plugin with literal capability and dynamic operation must pass: %s%s", out, errOut)
	}

	// A dynamic capability is never accepted, even for providers.
	badSource := `import panel.core

export fn provide(call: map) -> Result {
    return panel.core.invoke(call.capability, call.operation, call.args);
}
`
	if err := os.WriteFile(filepath.Join(dir, "source", "main.nxs"), []byte(badSource), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "plugin", "test", "--dir", dir)
	if code == 0 || !strings.Contains(errOut, "string literal capability") {
		t.Fatalf("provider dynamic capability must be rejected, got code=%d stderr=%s", code, errOut)
	}
}

func TestOrdinaryPluginRejectsDynamicOperation(t *testing.T) {
	dir := mustInit(t, "hello")
	source := `import panel.core

export fn hello(args: map) -> Result {
    return panel.core.invoke("system.info.read", args.operation, {});
}
`
	if err := os.WriteFile(filepath.Join(dir, "source", "main.nxs"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "plugin", "test", "--dir", dir)
	if code == 0 || !strings.Contains(errOut, "string literal capability and operation") {
		t.Fatalf("ordinary plugin dynamic operation must be rejected, got code=%d stderr=%s", code, errOut)
	}
}

func TestValidateRejectsStaleModuleAndForbiddenFiles(t *testing.T) {
	dir := mustInit(t, "hello")
	code, out, errOut := runCLI(t, "plugin", "build", "--dir", dir)
	if code != 0 {
		t.Fatalf("build failed: %s%s", out, errOut)
	}
	// Stale module: append a new function without rebuilding.
	src := filepath.Join(dir, "source", "main.nxs")
	raw, _ := os.ReadFile(src)
	if err := os.WriteFile(src, append(raw, []byte("\nfn extra() -> int { return 1; }\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "plugin", "validate", dir)
	if code == 0 || !strings.Contains(errOut, "out of date") {
		t.Fatalf("expected stale module error, got code=%d stderr=%s", code, errOut)
	}
	// Forbidden script in the project directory.
	script := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runCLI(t, "plugin", "validate", dir)
	if code == 0 || !strings.Contains(errOut, "forbidden file type") {
		t.Fatalf("expected forbidden file error, got code=%d stderr=%s", code, errOut)
	}
	_ = os.Remove(script)
}

func TestValidateRejectsUnsafePackagePaths(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.nxp")
	f, err := os.Create(bad)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("escape"))
	zw.Close()
	f.Close()
	code, _, errOut := runCLI(t, "plugin", "validate", bad)
	if code == 0 || !strings.Contains(errOut, "unsafe path") {
		t.Fatalf("expected unsafe path error, got code=%d stderr=%s", code, errOut)
	}

	// A package with a forbidden shell script.
	dir := mustInit(t, "hello")
	code, out, errOut := runCLI(t, "plugin", "build", "--dir", dir)
	if code != 0 {
		t.Fatalf("build failed: %s%s", out, errOut)
	}
	artifact := filepath.Join(dir, "dist", "dev.example.hello-1.0.0.nxp")
	zr, err := zip.OpenReader(artifact)
	if err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(t.TempDir(), "evil.nxp")
	ef, _ := os.Create(evil)
	ew := zip.NewWriter(ef)
	for _, f := range zr.File {
		rc, _ := f.Open()
		var buf bytes.Buffer
		buf.ReadFrom(rc)
		rc.Close()
		w, _ := ew.Create(f.Name)
		w.Write(buf.Bytes())
	}
	w, _ = ew.Create("ui/evil.sh")
	w.Write([]byte("#!/bin/sh\n"))
	ew.Close()
	ef.Close()
	zr.Close()
	code, _, errOut = runCLI(t, "plugin", "validate", evil)
	if code == 0 || !strings.Contains(errOut, "forbidden file type") {
		t.Fatalf("expected forbidden package file error, got code=%d stderr=%s", code, errOut)
	}
}

func TestMenuValidateRejectsBadIcon(t *testing.T) {
	dir := mustInit(t, "hello")
	manifestPath := filepath.Join(dir, "plugin.json")
	raw, _ := os.ReadFile(manifestPath)
	updated := strings.Replace(string(raw), `"icon": "home"`, `"icon": "not-a-real-icon"`, 1)
	if updated == string(raw) {
		t.Fatal("icon not found in template manifest")
	}
	if err := os.WriteFile(manifestPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runCLI(t, "plugin", "menu", "validate", "--dir", dir)
	if code == 0 || !strings.Contains(errOut, "$.ui.navigation.items[0].icon") {
		t.Fatalf("expected icon validation error, got code=%d stderr=%s", code, errOut)
	}
}

func TestAPIListAndExplain(t *testing.T) {
	code, out, errOut := runCLI(t, "plugin", "api", "list")
	if code != 0 {
		t.Fatalf("api list failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "system.info.read") || !strings.Contains(out, "filesystem.write") {
		t.Fatalf("api list missing capabilities: %s", out)
	}
	if !strings.Contains(out, "container.runtime") || !strings.Contains(out, "backup.stream") {
		t.Fatalf("api list missing new capabilities: %s", out)
	}
	code, out, _ = runCLI(t, "plugin", "api", "list", "--json")
	if code != 0 {
		t.Fatalf("api list --json failed")
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("api list --json output is not JSON: %v", err)
	}
	code, out, errOut = runCLI(t, "plugin", "api", "explain", "system.process.signal")
	if code != 0 {
		t.Fatalf("api explain failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "Risk: high") || !strings.Contains(out, "requires confirmation: true") || !strings.Contains(out, "pid") {
		t.Fatalf("unexpected explain output: %s", out)
	}
	code, _, _ = runCLI(t, "plugin", "api", "explain", "no.such.capability")
	if code == 0 {
		t.Fatal("api explain must fail for unknown capability")
	}
	code, out, _ = runCLI(t, "plugin", "api", "explain", "panel.core.invoke")
	if code != 0 || !strings.Contains(out, "panel.core.invoke(capability: string") {
		t.Fatalf("api explain host call failed: %s", out)
	}
	code, out, errOut = runCLI(t, "plugin", "api", "explain", "backup.stream")
	if code != 0 || !strings.Contains(out, "Provider: plugin") || !strings.Contains(out, "open_read") {
		t.Fatalf("api explain provider capability failed: %s%s", out, errOut)
	}
}

func TestMarketPreparePublishUnsignedAndSigned(t *testing.T) {
	dir := mustInit(t, "hello")
	outRecord := filepath.Join(t.TempDir(), "record.json")
	code, out, errOut := runCLI(t, "market", "prepare-publish",
		"--dir", dir,
		"--market=official",
		"--repository", "https://github.com/example/hello",
		"--out", outRecord,
		"--key-id", "official-test")
	if code != 0 {
		t.Fatalf("prepare-publish failed: %s%s", out, errOut)
	}
	raw, err := os.ReadFile(outRecord)
	if err != nil {
		t.Fatalf("record missing: %v", err)
	}
	var rec marketRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("record is not valid JSON: %v", err)
	}
	if rec.SchemaVersion != 1 || rec.ID != "dev.example.hello" || rec.Name == "" || rec.Repository != "https://github.com/example/hello" {
		t.Fatalf("unexpected record header: %+v", rec)
	}
	if len(rec.Versions) != 1 {
		t.Fatalf("expected one version, got %d", len(rec.Versions))
	}
	v := rec.Versions[0]
	if v.Version != "1.0.0" || v.Channel != "stable" || v.ManifestPath != "plugin.json" || v.KeyID != "official-test" {
		t.Fatalf("unexpected version record: %+v", v)
	}
	artifact := filepath.Join(dir, "dist", "dev.example.hello-1.0.0.nxp")
	rawArtifact, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawArtifact)
	if v.SHA256 != hex.EncodeToString(sum[:]) || v.SizeBytes != int64(len(rawArtifact)) {
		t.Fatalf("record hash/size do not match artifact: %+v", v)
	}
	if v.ArchiveURL != "https://github.com/example/hello/releases/download/v1.0.0/dev.example.hello-1.0.0.nxp" {
		t.Fatalf("unexpected archive_url: %s", v.ArchiveURL)
	}
	if v.SignatureURL != "https://github.com/example/hello/releases/download/v1.0.0/dev.example.hello-1.0.0.sig" {
		t.Fatalf("unexpected signature_url: %s", v.SignatureURL)
	}
	if _, err := os.Stat(filepath.Join(dir, "dist", "dev.example.hello-1.0.0.sig.placeholder")); err != nil {
		t.Fatalf("signature placeholder missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "dist", "dev.example.hello-1.0.0.sig")); !os.IsNotExist(err) {
		t.Fatalf("unsigned prepare-publish must not create a real .sig: %v", err)
	}
	if !strings.Contains(errOut, "unsigned") && !strings.Contains(errOut, "NOT signed") {
		t.Fatalf("expected unsigned warning, got: %s", errOut)
	}

	// Signed flow with a generated Ed25519 key.
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(keyFile, []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, "market", "prepare-publish",
		"--dir", dir,
		"--repository", "https://github.com/example/hello",
		"--key-id", "release-key",
		"--key-file", keyFile,
		"--no-build",
		"--out", outRecord)
	if code != 0 {
		t.Fatalf("signed prepare-publish failed: %s%s", out, errOut)
	}
	sigRaw, err := os.ReadFile(filepath.Join(dir, "dist", "dev.example.hello-1.0.0.sig"))
	if err != nil {
		t.Fatalf("signature missing: %v", err)
	}
	sig, err := signature.DecodeSignature(string(sigRaw))
	if err != nil {
		t.Fatalf("signature is not valid base64: %v", err)
	}
	rawArtifact, _ = os.ReadFile(artifact)
	sum = sha256.Sum256(rawArtifact)
	canonical, err := signature.CanonicalJSON(map[string]any{
		"id": "dev.example.hello", "version": "1.0.0", "sha256": hex.EncodeToString(sum[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !signature.Verify(canonical, sig, pub) {
		t.Fatal("signature does not verify")
	}
}

func TestUserCreate(t *testing.T) {
	dataDir := t.TempDir()
	code, out, errOut := runCLI(t, "user", "create", "--data-dir", dataDir, "--username", "admin", "--password", "password123", "--role", "owner")
	if code != 0 {
		t.Fatalf("user create failed: %s%s", out, errOut)
	}
	if !strings.Contains(out, "created user admin with role owner") {
		t.Fatalf("unexpected output: %s", out)
	}
	// Duplicate user fails.
	code, _, _ = runCLI(t, "user", "create", "--data-dir", dataDir, "--username", "admin", "--password", "password123", "--role", "owner")
	if code == 0 {
		t.Fatal("duplicate user create must fail")
	}
	// Invalid role fails.
	code, _, _ = runCLI(t, "user", "create", "--data-dir", dataDir, "--username", "bob", "--password", "password123", "--role", "superuser")
	if code == 0 {
		t.Fatal("invalid role must fail")
	}
	// Verify the user can authenticate with the stored password hash.
	st, err := storage.Open(dataDir, storage.Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer st.Close()
	mgr := auth.NewManager(st, auth.Options{})
	_, sess, err := mgr.Authenticate("test", "admin", "password123", "")
	if err != nil {
		t.Fatalf("authenticate new owner: %v", err)
	}
	if sess.User.Role != rbac.RoleOwner {
		t.Fatalf("role = %s, want owner", sess.User.Role)
	}
}

func TestHelpAndVersion(t *testing.T) {
	code, out, _ := runCLI(t)
	if code != 0 || !strings.Contains(out, "NexPanel developer CLI") {
		t.Fatalf("help failed: %d %s", code, out)
	}
	code, out, _ = runCLI(t, "version")
	if code != 0 || !strings.Contains(out, "nexpanel developer CLI") {
		t.Fatalf("version failed: %d %s", code, out)
	}
	code, _, _ = runCLI(t, "nope")
	if code == 0 {
		t.Fatal("unknown command must fail")
	}
}

func TestValidateRejectsCoreNamespaceWithoutBuiltin(t *testing.T) {
	dir := mustInit(t, "hello")
	raw, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	updated := strings.Replace(string(raw), `"id": "dev.example.hello"`, `"id": "core.hello"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "plugin", "test", "--dir", dir)
	if code == 0 || !strings.Contains(errOut, "reserved") {
		t.Fatalf("expected reserved namespace error, got code=%d out=%s err=%s", code, out, errOut)
	}
}

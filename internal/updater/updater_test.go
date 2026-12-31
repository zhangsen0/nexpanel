package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

func realKeys(t *testing.T) (metaPub ed25519.PublicKey, metaPriv ed25519.PrivateKey, relPub ed25519.PublicKey, relPriv ed25519.PrivateKey) {
	t.Helper()
	metaPub, metaPriv = signature.GenKeyPair()
	relPub, relPriv = signature.GenKeyPair()
	return
}

func makeArtifact(t *testing.T, meta *Metadata, payload []byte, rawURL string, keyID string, artPriv ed25519.PrivateKey) Artifact {
	t.Helper()
	sum := sha256.Sum256(payload)
	a := Artifact{
		OS:        "linux",
		Arch:      "amd64",
		URL:       rawURL,
		SizeBytes: int64(len(payload)),
		SHA256:    hex.EncodeToString(sum[:]),
		KeyID:     keyID,
	}
	canonical, err := CanonicalDescriptor(meta, a)
	if err != nil {
		t.Fatal(err)
	}
	a.Signature = base64.StdEncoding.EncodeToString(signature.Sign(canonical, artPriv))
	return a
}

func newMeta(t *testing.T, version, channel, minSupported string) *Metadata {
	t.Helper()
	m := &Metadata{
		SchemaVersion:       SchemaVersion,
		Channel:             channel,
		Version:             version,
		PublishedAt:         "2026-12-10T00:00:00Z",
		MinSupportedVersion: minSupported,
	}
	return m
}

func makeMetaWithArtifact(t *testing.T, version, channel string, payload []byte, rawURL string, artPriv ed25519.PrivateKey) (*Metadata, Artifact) {
	t.Helper()
	m := newMeta(t, version, channel, "1.0.0")
	a := makeArtifact(t, m, payload, rawURL, "release-2026", artPriv)
	m.Artifacts = []Artifact{a}
	return m, a
}

func signMetadata(t *testing.T, m *Metadata, priv ed25519.PrivateKey) (raw, sig []byte) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := signature.CanonicalJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw, signature.Sign(canonical, priv)
}

func trustKeys(metaPub, relPub ed25519.PublicKey) map[string]ed25519.PublicKey {
	return map[string]ed25519.PublicKey{"update-2026": metaPub, "release-2026": relPub}
}

func TestParseMetadata(t *testing.T) {
	_, metaPriv, relPub, relPriv := realKeys(t)
	_ = relPub
	meta, _ := makeMetaWithArtifact(t, "1.1.0", "stable", []byte("payload"), "https://example.com/nexpanel", relPriv)
	_ = metaPriv
	raw, _ := json.Marshal(meta)
	if _, err := ParseMetadata(raw); err != nil {
		t.Fatalf("valid metadata rejected: %v", err)
	}
	// Unknown fields rejected.
	bad := append([]byte(nil), raw[:len(raw)-1]...)
	bad = append(bad, []byte(`,"extra":true}`)...)
	if _, err := ParseMetadata(bad); err == nil {
		t.Fatal("unknown metadata field accepted")
	}
	mutate := func(fn func(m *Metadata)) error {
		cp := *meta
		cp.Artifacts = append([]Artifact(nil), meta.Artifacts...)
		fn(&cp)
		r, err := json.Marshal(&cp)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ParseMetadata(r)
		return err
	}
	if err := mutate(func(m *Metadata) { m.SchemaVersion = 2 }); err == nil {
		t.Fatal("bad schema accepted")
	}
	if err := mutate(func(m *Metadata) { m.Channel = "nightly" }); err == nil {
		t.Fatal("bad channel accepted")
	}
	if err := mutate(func(m *Metadata) { m.Version = "1.1" }); err == nil {
		t.Fatal("bad version accepted")
	}
	if err := mutate(func(m *Metadata) { m.PublishedAt = "yesterday" }); err == nil {
		t.Fatal("bad published_at accepted")
	}
	if err := mutate(func(m *Metadata) { m.MinSupportedVersion = "x" }); err == nil {
		t.Fatal("bad min_supported_version accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].URL = "http://example.com/x" }); err == nil {
		t.Fatal("http artifact URL accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].SHA256 = strings.ToUpper(m.Artifacts[0].SHA256) }); err == nil {
		t.Fatal("uppercase sha accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].SizeBytes = 0 }); err == nil {
		t.Fatal("zero size accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].Signature = "not-base64!" }); err == nil {
		t.Fatal("bad artifact signature accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].KeyID = "" }); err == nil {
		t.Fatal("empty key id accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts = append(m.Artifacts, m.Artifacts[0]) }); err == nil {
		t.Fatal("duplicate platform accepted")
	}
	if err := mutate(func(m *Metadata) { m.Artifacts[0].OS = "darwin" }); err == nil {
		t.Fatal("unsupported platform accepted")
	}
	if _, err := ParseMetadata(append(raw, []byte("{}")...)); err == nil {
		t.Fatal("trailing metadata accepted")
	}
}

func TestArtifactSignatureBindsVersionAndChannel(t *testing.T) {
	_, _, _, relPriv := realKeys(t)
	payload := []byte("binary")
	meta, a := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/bin", relPriv)
	pub := relPriv.Public().(ed25519.PublicKey)
	if err := VerifyArtifactSignature(meta, a, pub); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	other := *meta
	other.Version = "1.1.1"
	if err := VerifyArtifactSignature(&other, a, pub); err == nil {
		t.Fatal("signature accepted for a different version")
	}
	other = *meta
	other.Channel = "beta"
	if err := VerifyArtifactSignature(&other, a, pub); err == nil {
		t.Fatal("signature accepted for a different channel")
	}
	bad := a
	bad.SHA256 = strings.Repeat("b", 64)
	if err := VerifyArtifactSignature(meta, bad, pub); err == nil {
		t.Fatal("signature accepted for a different hash")
	}
}

func newTestDownloader(t *testing.T, srv *httptest.Server) *proxy.Downloader {
	t.Helper()
	return proxy.NewDownloader(proxy.Config{
		TimeoutSeconds:      5,
		AllowDirectFallback: true,
	}, proxy.DownloaderOptions{
		HTTPClient:   srv.Client(),
		TrustedHosts: []string{"127.0.0.1"},
	})
}

func TestCheck(t *testing.T) {
	metaPub, metaPriv, relPub, relPriv := realKeys(t)
	payload := []byte("update-binary")
	meta, _ := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/nexpanel", relPriv)
	metaRaw, metaSig := signMetadata(t, meta, metaPriv)

	noUpdate, _ := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/nexpanel", relPriv)
	noUpdateRaw, noUpdateSig := signMetadata(t, noUpdate, metaPriv)

	minMeta, _ := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/nexpanel", relPriv)
	minMeta.MinSupportedVersion = "1.2.0"
	minRaw, minSig := signMetadata(t, minMeta, metaPriv)

	betaMeta, _ := makeMetaWithArtifact(t, "1.1.0", "beta", payload, "https://example.com/nexpanel", relPriv)
	betaRaw, betaSig := signMetadata(t, betaMeta, metaPriv)

	unknownKeyMeta, _ := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/nexpanel", relPriv)
	unknownKeyMeta.Artifacts[0].KeyID = "missing-key"
	unknownRaw, unknownSig := signMetadata(t, unknownKeyMeta, metaPriv)

	tamperedMeta := *meta
	tamperedMeta.Version = "1.9.0"
	tamperedRaw, _ := json.Marshal(&tamperedMeta) // not re-signed

	badArtMeta, _ := makeMetaWithArtifact(t, "1.1.0", "stable", payload, "https://example.com/nexpanel", relPriv)
	badArtMeta.Artifacts[0].Signature = base64.StdEncoding.EncodeToString(make([]byte, 64))
	badArtRaw, badArtSig := signMetadata(t, badArtMeta, metaPriv)

	files := map[string][]byte{}
	serve := func(name string, raw, sig []byte) string {
		files["/"+name+".json"] = raw
		files["/"+name+".json.sig"] = []byte(signature.EncodeSignature(sig) + "\n")
		return name + ".json"
	}
	goodPath := serve("update", metaRaw, metaSig)
	serve("noupdate", noUpdateRaw, noUpdateSig)
	serve("minsup", minRaw, minSig)
	serve("beta", betaRaw, betaSig)
	serve("unknown", unknownRaw, unknownSig)
	files["/tampered.json"] = tamperedRaw
	files["/tampered.json.sig"] = files["/update.json.sig"]
	serve("badart", badArtRaw, badArtSig)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv)
	root := t.TempDir()
	keys := trustKeys(metaPub, relPub)

	makeUpdater := func() *Updater {
		u, err := NewUpdater(Options{RootDir: root, BinaryPath: filepath.Join(root, "bin", "nexpanel"), Downloader: dl, TrustedKeys: keys})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	ctx := context.Background()
	sourceFor := func(path, keyID, channel string) Source {
		return Source{URL: srv.URL + "/" + path, TrustKeyID: keyID, Channel: channel}
	}

	u := makeUpdater()
	res, err := u.Check(ctx, sourceFor(goodPath, "update-2026", ""), "1.0.0", "linux/amd64", keys)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.UpdateAvailable || res.Artifact == nil || res.Artifact.SHA256 != meta.Artifacts[0].SHA256 || res.Metadata.Version != "1.1.0" {
		t.Fatalf("result = %+v", res)
	}
	// Current version already up to date.
	res, err = u.Check(ctx, sourceFor(goodPath, "update-2026", ""), "1.1.0", "linux/amd64", keys)
	if err != nil || res.UpdateAvailable {
		t.Fatalf("up-to-date check = %+v err=%v", res, err)
	}
	// Platform with no artifact.
	if _, err := u.Check(ctx, sourceFor(goodPath, "update-2026", ""), "1.0.0", "windows/amd64", keys); err == nil {
		t.Fatal("missing platform accepted")
	} else {
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.NotFound {
			t.Fatalf("platform error = %v", err)
		}
	}
	// Minimum supported version.
	if _, err := u.Check(ctx, sourceFor(servePath("minsup"), "update-2026", ""), "1.0.0", "linux/amd64", keys); err == nil {
		t.Fatal("too-old version accepted")
	}
	// Wrong channel.
	if _, err := u.Check(ctx, sourceFor(servePath("beta"), "update-2026", ""), "1.0.0", "linux/amd64", keys); err == nil {
		t.Fatal("beta metadata accepted for stable source")
	}
	if _, err := u.Check(ctx, sourceFor(servePath("beta"), "update-2026", "beta"), "1.0.0", "linux/amd64", keys); err != nil {
		t.Fatalf("beta metadata rejected for beta source: %v", err)
	}
	// Tampered metadata signature.
	if _, err := u.Check(ctx, sourceFor("tampered.json", "update-2026", ""), "1.0.0", "linux/amd64", keys); err == nil {
		t.Fatal("tampered metadata accepted")
	}
	// Unknown metadata trust key.
	if _, err := u.Check(ctx, sourceFor(goodPath, "missing-key", ""), "1.0.0", "linux/amd64", keys); err == nil {
		t.Fatal("unknown metadata key accepted")
	}
	// Artifact key id not trusted.
	_, err = u.Check(ctx, sourceFor(servePath("unknown"), "update-2026", ""), "1.0.0", "linux/amd64", keys)
	wantErrCode(t, err, errs.PluginSignatureInvalid)
	// Artifact signature invalid even though metadata is validly signed.
	_, err = u.Check(ctx, sourceFor(servePath("badart"), "update-2026", ""), "1.0.0", "linux/amd64", keys)
	wantErrCode(t, err, errs.PluginSignatureInvalid)
}

func servePath(name string) string { return name + ".json" }

func wantErrCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s, got nil", code)
	}
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestDownloadVerifyAndSelfTest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script self-test fixture is Unix only")
	}
	_, _, relPub, relPriv := realKeys(t)
	good := []byte("#!/bin/sh\nexit 0\n")
	bad := []byte("#!/bin/sh\necho boom >&2\nexit 7\n")
	tampered := []byte("#!/bin/sh\nexit 1\n") // same length as good, different hash
	if len(good) != len(tampered) {
		t.Fatalf("fixture lengths differ")
	}
	var mu sync.Mutex
	payload := append([]byte(nil), good...)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		data := append([]byte(nil), payload...)
		mu.Unlock()
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv)
	root := t.TempDir()
	u, err := NewUpdater(Options{RootDir: root, Downloader: dl, TrustedKeys: trustKeys(nil, relPub)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	meta, artifact := makeMetaWithArtifact(t, "1.1.0", "stable", good, srv.URL+"/nexpanel", relPriv)
	staged, err := u.Download(ctx, meta, &artifact, trustKeys(nil, relPub))
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	got, err := os.ReadFile(staged)
	if err != nil || string(got) != string(good) {
		t.Fatalf("staged content mismatch: %q err=%v", got, err)
	}
	fi, err := os.Stat(staged)
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("staged binary not executable: %v", err)
	}

	// Tampered payload (same length): checksum mismatch.
	mu.Lock()
	payload = append([]byte(nil), tampered...)
	mu.Unlock()
	_, err = u.Download(ctx, meta, &artifact, trustKeys(nil, relPub))
	wantErrCode(t, err, errs.ChecksumMismatch)

	// Self-test failure: stage is cleaned up and no final artifact remains.
	badMeta, badArt := makeMetaWithArtifact(t, "1.1.1", "stable", bad, srv.URL+"/nexpanel", relPriv)
	mu.Lock()
	payload = append([]byte(nil), bad...)
	mu.Unlock()
	_, err = u.Download(ctx, badMeta, &badArt, trustKeys(nil, relPub))
	wantErrCode(t, err, errs.UpdateFailed)
	entries, err := os.ReadDir(u.StagingDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".download-") || strings.Contains(e.Name(), "1.1.1") {
			t.Fatalf("failed self-test left staging file %s", e.Name())
		}
	}

	// Self-test timeout.
	slow := []byte("#!/bin/sh\nexec sleep 5\n")
	slowMeta, slowArt := makeMetaWithArtifact(t, "1.1.2", "stable", slow, srv.URL+"/nexpanel", relPriv)
	mu.Lock()
	payload = append([]byte(nil), slow...)
	mu.Unlock()
	fast, err := NewUpdater(Options{RootDir: root, Downloader: dl, TrustedKeys: trustKeys(nil, relPub), SelfTestTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fast.Download(ctx, slowMeta, &slowArt, trustKeys(nil, relPub))
	wantErrCode(t, err, errs.UpdateFailed)

	// Invalid artifact signature fails before download.
	mu.Lock()
	payload = append([]byte(nil), good...)
	mu.Unlock()
	badSigMeta := *meta
	badSigMeta.Artifacts = append([]Artifact(nil), meta.Artifacts...)
	badSigMeta.Artifacts[0].Signature = base64.StdEncoding.EncodeToString(make([]byte, 64))
	badSigArt := badSigMeta.Artifacts[0]
	_, err = u.Download(ctx, &badSigMeta, &badSigArt, trustKeys(nil, relPub))
	wantErrCode(t, err, errs.PluginSignatureInvalid)
}

type auditRecorder struct {
	mu     sync.Mutex
	events []AuditEvent
}

func (a *auditRecorder) Record(_ context.Context, ev AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, ev)
}

func setupInstall(t *testing.T, root, oldContent string) (binaryPath string, store *MemoryStateStore) {
	t.Helper()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binaryPath = filepath.Join(binDir, "nexpanel")
	if err := os.WriteFile(binaryPath, []byte(oldContent), 0o755); err != nil {
		t.Fatal(err)
	}
	store = NewMemoryStateStore()
	if err := store.Save(&Installation{SchemaVersion: 1, CurrentVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	return binaryPath, store
}

func TestApplyAndRollback(t *testing.T) {
	_, _, relPub, relPriv := realKeys(t)
	root := t.TempDir()
	binaryPath, store := setupInstall(t, root, "old-binary")
	staged := filepath.Join(root, "staged-new")
	if err := os.WriteFile(staged, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta, artifact := makeMetaWithArtifact(t, "1.1.0", "stable", []byte("new-binary"), "https://example.com/nexpanel", relPriv)
	audit := &auditRecorder{}
	u, err := NewUpdater(Options{
		RootDir:     filepath.Join(root, "data"),
		BinaryPath:  binaryPath,
		StateStore:  store,
		Audit:       audit,
		TrustedKeys: trustKeys(nil, relPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	inst, err := u.Apply(ctx, staged, meta, &artifact)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if inst.CurrentVersion != "1.1.0" || inst.PreviousVersion != "1.0.0" || inst.ArtifactSHA256 != artifact.SHA256 {
		t.Fatalf("installation = %+v", inst)
	}
	got, _ := os.ReadFile(binaryPath)
	if string(got) != "new-binary" {
		t.Fatalf("binary = %q", got)
	}
	backupPath := filepath.Join(u.RollbackDir(), "1.0.0", "nexpanel")
	got, err = os.ReadFile(backupPath)
	if err != nil || string(got) != "old-binary" {
		t.Fatalf("rollback backup = %q err=%v", got, err)
	}
	if len(audit.events) != 1 || audit.events[0].Action != ActionApply || !audit.events[0].OK {
		t.Fatalf("audit = %+v", audit.events)
	}

	// Saving the same staged artifact again must not downgrade/reapply.
	if _, err := u.Apply(ctx, staged, meta, &artifact); err == nil {
		t.Fatal("re-applying current version accepted")
	}

	// Tampered staging is rejected before any change.
	tamperedStaged := filepath.Join(root, "staged-tampered")
	if err := os.WriteFile(tamperedStaged, []byte("evil-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = u.Apply(ctx, tamperedStaged, meta, &artifact)
	wantErrCode(t, err, errs.ChecksumMismatch)
	if got, _ := os.ReadFile(binaryPath); string(got) != "new-binary" {
		t.Fatalf("binary changed after rejected apply: %q", got)
	}
	// Bad artifact signature is rejected.
	badMeta := *meta
	badMeta.Artifacts = append([]Artifact(nil), meta.Artifacts...)
	badMeta.Artifacts[0].Signature = base64.StdEncoding.EncodeToString(make([]byte, 64))
	badArt := badMeta.Artifacts[0]
	_, err = u.Apply(ctx, staged, &badMeta, &badArt)
	wantErrCode(t, err, errs.PluginSignatureInvalid)

	// Rollback to 1.0.0.
	if err := u.Rollback(ctx, "1.0.0"); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if got, _ := os.ReadFile(binaryPath); string(got) != "old-binary" {
		t.Fatalf("binary after rollback = %q", got)
	}
	st, _ := store.Load()
	if st.CurrentVersion != "1.0.0" || st.PreviousVersion != "1.1.0" {
		t.Fatalf("state after rollback = %+v", st)
	}
	// The rolled-back version was saved, so roll-forward works.
	if err := u.Rollback(ctx, "1.1.0"); err != nil {
		t.Fatalf("roll-forward: %v", err)
	}
	if got, _ := os.ReadFile(binaryPath); string(got) != "new-binary" {
		t.Fatalf("binary after roll-forward = %q", got)
	}
	if err := u.Rollback(ctx, "9.9.9"); err == nil {
		t.Fatal("unknown rollback version accepted")
	}
	if err := u.Rollback(ctx, "1.1.0"); err == nil {
		t.Fatal("rollback to current version accepted")
	}
}

func TestApplyStateSaveFailureRestoresBinary(t *testing.T) {
	_, _, relPub, relPriv := realKeys(t)
	root := t.TempDir()
	binaryPath, _ := setupInstall(t, root, "old-binary")
	staged := filepath.Join(root, "staged-new")
	if err := os.WriteFile(staged, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta, artifact := makeMetaWithArtifact(t, "1.1.0", "stable", []byte("new-binary"), "https://example.com/nexpanel", relPriv)
	store := &failingSaveStore{inst: &Installation{SchemaVersion: 1, CurrentVersion: "1.0.0"}}
	u, err := NewUpdater(Options{
		RootDir:     filepath.Join(root, "data"),
		BinaryPath:  binaryPath,
		StateStore:  store,
		TrustedKeys: trustKeys(nil, relPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Apply(context.Background(), staged, meta, &artifact); err == nil {
		t.Fatal("Apply with failing state save succeeded")
	}
	if got, _ := os.ReadFile(binaryPath); string(got) != "old-binary" {
		t.Fatalf("binary not restored after state failure: %q", got)
	}
	if inst, _ := store.Load(); inst.CurrentVersion != "1.0.0" {
		t.Fatalf("state changed: %+v", inst)
	}
}

type failingSaveStore struct {
	mu   sync.Mutex
	inst *Installation
}

func (f *failingSaveStore) Load() (*Installation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inst.clone(), nil
}

func (f *failingSaveStore) Save(*Installation) error {
	return errors.New("storage unavailable")
}

type blockingSaveStore struct {
	inst    *Installation
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
}

func (b *blockingSaveStore) Load() (*Installation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inst.clone(), nil
}

func (b *blockingSaveStore) Save(inst *Installation) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inst = inst.clone()
	return nil
}

func TestConcurrentApplyConflict(t *testing.T) {
	_, _, relPub, relPriv := realKeys(t)
	root := t.TempDir()
	binaryPath, _ := setupInstall(t, root, "old-binary")
	staged := filepath.Join(root, "staged-new")
	if err := os.WriteFile(staged, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta, artifact := makeMetaWithArtifact(t, "1.1.0", "stable", []byte("new-binary"), "https://example.com/nexpanel", relPriv)
	store := &blockingSaveStore{
		inst:    &Installation{SchemaVersion: 1, CurrentVersion: "1.0.0"},
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	u, err := NewUpdater(Options{
		RootDir:     filepath.Join(root, "data"),
		BinaryPath:  binaryPath,
		StateStore:  store,
		TrustedKeys: trustKeys(nil, relPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	firstErr := make(chan error, 1)
	go func() {
		_, err := u.Apply(context.Background(), staged, meta, &artifact)
		firstErr <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first Apply never reached state save")
	}
	_, err = u.Apply(context.Background(), staged, meta, &artifact)
	wantErrCode(t, err, errs.Conflict)
	close(store.release)
	if err := <-firstErr; err != nil {
		t.Fatalf("first Apply failed: %v", err)
	}
	if got, _ := os.ReadFile(binaryPath); string(got) != "new-binary" {
		t.Fatalf("binary = %q", got)
	}
}

func TestRollbackTamperedBackupRejected(t *testing.T) {
	_, _, relPub, relPriv := realKeys(t)
	root := t.TempDir()
	binaryPath, store := setupInstall(t, root, "old-binary")
	staged := filepath.Join(root, "staged-new")
	if err := os.WriteFile(staged, []byte("new-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta, artifact := makeMetaWithArtifact(t, "1.1.0", "stable", []byte("new-binary"), "https://example.com/nexpanel", relPriv)
	u, err := NewUpdater(Options{RootDir: filepath.Join(root, "data"), BinaryPath: binaryPath, StateStore: store, TrustedKeys: trustKeys(nil, relPub)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Apply(context.Background(), staged, meta, &artifact); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(u.RollbackDir(), "1.0.0", "nexpanel")
	if err := os.WriteFile(backup, []byte("tampered-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = u.Rollback(context.Background(), "1.0.0")
	wantErrCode(t, err, errs.RollbackFailed)
	if got, _ := os.ReadFile(binaryPath); string(got) != "new-binary" {
		t.Fatalf("binary changed after rejected rollback: %q", got)
	}
}

func TestFileStateStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "install.json")
	store := NewFileStateStore(path)
	inst, err := store.Load()
	if err != nil || inst != nil {
		t.Fatalf("empty load = %+v err=%v", inst, err)
	}
	want := &Installation{
		SchemaVersion:   1,
		CurrentVersion:  "1.1.0",
		PreviousVersion: "1.0.0",
		UpdatedAt:       "2026-12-29T00:00:00Z",
		Rollbacks:       []RollbackEntry{{Version: "1.0.0", Path: "/x", SHA256: strings.Repeat("a", 64)}},
	}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentVersion != "1.1.0" || len(got.Rollbacks) != 1 || got.Rollbacks[0].Version != "1.0.0" {
		t.Fatalf("loaded = %+v", got)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v err=%v", fi.Mode(), err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("corrupt state accepted")
	}
}

func TestNewUpdaterValidation(t *testing.T) {
	if _, err := NewUpdater(Options{}); err == nil {
		t.Fatal("updater without directories accepted")
	}
	if _, err := NewUpdater(Options{RootDir: t.TempDir(), StagingDir: "/tmp/x", RollbackDir: "/tmp/y", BinaryPath: filepath.Join(t.TempDir(), "bin")}); err != nil {
		t.Fatalf("explicit updater rejected: %v", err)
	}
}

func TestSyncStateInitializesInstallation(t *testing.T) {
	store := NewMemoryStateStore()
	u, err := NewUpdater(Options{RootDir: t.TempDir(), StateStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if err := u.SyncState("0.1.10"); err != nil {
		t.Fatal(err)
	}
	inst, err := store.Load()
	if err != nil || inst == nil || inst.CurrentVersion != "0.1.10" {
		t.Fatalf("state = %#v, err=%v", inst, err)
	}
	if err := u.SyncState("0.1.11"); err != nil {
		t.Fatal(err)
	}
	inst, _ = store.Load()
	if inst.CurrentVersion != "0.1.11" {
		t.Fatalf("current = %q", inst.CurrentVersion)
	}
	if err := u.SyncState("bad"); err == nil {
		t.Fatal("invalid version accepted")
	}
}

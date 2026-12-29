package github

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

func TestRawURL(t *testing.T) {
	cases := []struct {
		name    string
		repo    string
		ref     string
		path    string
		want    string
		wantErr bool
	}{
		{"github repo", "https://github.com/NexPanel/nexpanel-market", "main", "index.json",
			"https://raw.githubusercontent.com/NexPanel/nexpanel-market/main/index.json", false},
		{"github dot git and slash", "https://github.com/NexPanel/nexpanel-market.git/", "main", "plugins/demo.json",
			"https://raw.githubusercontent.com/NexPanel/nexpanel-market/main/plugins/demo.json", false},
		{"raw base", "https://raw.githubusercontent.com/NexPanel/nexpanel-market/", "main", "index.json",
			"https://raw.githubusercontent.com/NexPanel/nexpanel-market/main/index.json", false},
		{"tag ref", "https://github.com/o/r", "v1.2.3", "docs/index.json",
			"https://raw.githubusercontent.com/o/r/v1.2.3/docs/index.json", false},
		{"branch with slash", "https://github.com/o/r", "feature/foo", "index.json",
			"https://raw.githubusercontent.com/o/r/feature/foo/index.json", false},
		{"commit ref", "https://github.com/o/r", "0123456789abcdef0123456789abcdef01234567", "index.json",
			"https://raw.githubusercontent.com/o/r/0123456789abcdef0123456789abcdef01234567/index.json", false},
		{"escape path", "https://github.com/o/r", "main", "files/a b.json",
			"https://raw.githubusercontent.com/o/r/main/files/a%20b.json", false},
		{"http repo rejected", "http://github.com/o/r", "main", "index.json", "", true},
		{"other host rejected", "https://gitlab.com/o/r", "main", "index.json", "", true},
		{"raw file url rejected", "https://raw.githubusercontent.com/o/r/main/index.json", "main", "index.json", "", true},
		{"userinfo rejected", "https://u:p@github.com/o/r", "main", "index.json", "", true},
		{"bad ref", "https://github.com/o/r", "../main", "index.json", "", true},
		{"bad ref space", "https://github.com/o/r", "a b", "index.json", "", true},
		{"traversal path", "https://github.com/o/r", "main", "../evil.json", "", true},
		{"absolute path", "https://github.com/o/r", "main", "/index.json", "", true},
		{"backslash path", "https://github.com/o/r", "main", "a\\b.json", "", true},
		{"drive path", "https://github.com/o/r", "main", "C:/index.json", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := Source{RepoURL: tc.repo, Ref: tc.ref}
			got, err := RawURL(src, tc.path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestValidateRef(t *testing.T) {
	valid := []string{"main", "v1.2.3", "feature/foo", "refs/heads/main", "0123456789abcdef0123456789abcdef01234567", "release-2026.01"}
	for _, ref := range valid {
		if err := ValidateRef(ref); err != nil {
			t.Errorf("ValidateRef(%q) = %v", ref, err)
		}
	}
	invalid := []string{"", "-main", "/main", "main/", "main..x", "a//b", "a b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a\\b", "@", "main.lock", ".hidden/x", "a/./b", "a/../b", "a\x00b", strings.Repeat("a", 300)}
	for _, ref := range invalid {
		if err := ValidateRef(ref); err == nil {
			t.Errorf("ValidateRef(%q) accepted", ref)
		}
	}
}

func TestIndexSignaturePath(t *testing.T) {
	if got := IndexSignaturePath("index.json"); got != "signatures/index.json.sig" {
		t.Fatalf("got %q", got)
	}
	if got := IndexSignaturePath("docs/index.json"); got != "signatures/docs/index.json.sig" {
		t.Fatalf("got %q", got)
	}
	p, err := RecordSignaturePath("web.nginx-manager", "1.2.0")
	if err != nil || p != "signatures/plugins/web.nginx-manager/1.2.0.json.sig" {
		t.Fatalf("got %q err=%v", p, err)
	}
	if _, err := RecordSignaturePath("../evil", "1.2.0"); err == nil {
		t.Fatal("bad plugin id accepted")
	}
	if _, err := RecordSignaturePath("web.x", "../1.2.0"); err == nil {
		t.Fatal("bad version accepted")
	}
}

func validSource() Source {
	pub, _ := signature.GenKeyPair()
	return Source{
		ID:         "official",
		RepoURL:    "https://github.com/NexPanel/nexpanel-market",
		Ref:        "main",
		IndexPath:  "index.json",
		Enabled:    true,
		TrustKeyID: "official-plugin-2026",
		PublicKey:  signature.PublicKeyBase64(pub),
	}
}

func validIndex() *Index {
	return &Index{
		SchemaVersion: 1,
		MarketID:      "official",
		Name:          "NexPanel Official Market",
		GeneratedAt:   "2026-12-29T00:00:00Z",
		Categories:    "categories.json",
		Plugins: []IndexPlugin{
			{ID: "web.nginx-manager", Name: "Nginx 管理", Category: "web", Record: "plugins/web.nginx-manager.json", LatestStable: "1.2.0", LatestBeta: "1.3.0-beta.1"},
		},
	}
}

func validRecord() *Record {
	return &Record{
		SchemaVersion: 1,
		ID:            "web.nginx-manager",
		Name:          "Nginx 管理",
		Description:   "站点、配置和服务管理插件",
		Author:        "NexPanel Community",
		Repository:    "https://github.com/NexPanel/nexpanel-plugin-nginx",
		Versions: []RecordVersion{
			{
				Version:        "1.2.0",
				Channel:        "stable",
				MinCoreVersion: "1.0.0",
				Platforms:      []string{"linux/amd64", "linux/arm64"},
				ManifestPath:   "plugin.json",
				ArchiveURL:     "https://github.com/NexPanel/nexpanel-plugin-nginx/releases/download/v1.2.0/nginx-manager-1.2.0.nxp",
				SizeBytes:      248000,
				SHA256:         strings.Repeat("a", 64),
				SignatureURL:   "https://github.com/NexPanel/nexpanel-plugin-nginx/releases/download/v1.2.0/nginx-manager-1.2.0.sig",
				KeyID:          "official-plugin-2026",
			},
		},
	}
}

func TestParseIndexAndRecord(t *testing.T) {
	idx := validIndex()
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseIndex(raw)
	if err != nil {
		t.Fatalf("ParseIndex: %v", err)
	}
	if got.MarketID != idx.MarketID || len(got.Plugins) != 1 || got.Plugins[0].Record != "plugins/web.nginx-manager.json" {
		t.Fatalf("parsed index = %+v", got)
	}
	rec := validRecord()
	raw, _ = json.Marshal(rec)
	gotRec, err := ParseRecord(raw)
	if err != nil {
		t.Fatalf("ParseRecord: %v", err)
	}
	if gotRec.ID != rec.ID || len(gotRec.Versions) != 1 || gotRec.Versions[0].ArchiveURL != rec.Versions[0].ArchiveURL {
		t.Fatalf("parsed record = %+v", gotRec)
	}

	// Unknown fields are rejected.
	if _, err := ParseIndex([]byte(`{"schema_version":1,"market_id":"official","name":"x","generated_at":"2026-12-29T00:00:00Z","categories":"c.json","plugins":[],"extra":true}`)); err == nil {
		t.Fatal("unknown index field accepted")
	}
	// Schema and semantic validation.
	badIdx := *idx
	badIdx.SchemaVersion = 2
	if err := badIdx.Validate(); err == nil {
		t.Fatal("bad index schema accepted")
	}
	dup := *idx
	dup.Plugins = append(append([]IndexPlugin{}, idx.Plugins...), idx.Plugins...)
	if err := dup.Validate(); err == nil {
		t.Fatal("duplicate plugin id accepted")
	}
	badRecord := *rec
	badRecord.Versions = append([]RecordVersion{}, rec.Versions...)
	badRecord.Versions[0].SHA256 = strings.ToUpper(rec.Versions[0].SHA256)
	if err := badRecord.Validate(); err == nil {
		t.Fatal("uppercase sha256 accepted")
	}
	badRecord = *rec
	badRecord.Versions = append([]RecordVersion{}, rec.Versions...)
	badRecord.Versions[0].Channel = "nightly"
	if err := badRecord.Validate(); err == nil {
		t.Fatal("bad channel accepted")
	}
	badRecord = *rec
	badRecord.Versions = append([]RecordVersion{}, rec.Versions...)
	badRecord.Versions[0].ArchiveURL = "http://example.com/a.nxp"
	if err := badRecord.Validate(); err == nil {
		t.Fatal("http archive URL accepted")
	}
	badRecord = *rec
	badRecord.Versions = append([]RecordVersion{}, rec.Versions...)
	badRecord.Versions[0].SizeBytes = 0
	if err := badRecord.Validate(); err == nil {
		t.Fatal("zero size accepted")
	}
	badRecord = *rec
	badRecord.Versions = append(append([]RecordVersion{}, rec.Versions...), rec.Versions...)
	if err := badRecord.Validate(); err == nil {
		t.Fatal("duplicate version accepted")
	}
	// Trailing JSON garbage is rejected.
	raw, _ = json.Marshal(rec)
	if _, err := ParseRecord(append(raw, []byte("{}")...)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestSourceValidate(t *testing.T) {
	src := validSource()
	if err := src.Validate(); err != nil {
		t.Fatalf("valid source rejected: %v", err)
	}
	bad := src
	bad.ID = "Bad ID"
	if err := bad.Validate(); err == nil {
		t.Fatal("bad source id accepted")
	}
	bad = src
	bad.RepoURL = "https://gitlab.com/o/r"
	if err := bad.Validate(); err == nil {
		t.Fatal("non-GitHub repo accepted")
	}
	bad = src
	bad.IndexPath = "../index.json"
	if err := bad.Validate(); err == nil {
		t.Fatal("traversal index path accepted")
	}
	bad = src
	bad.Ref = "main..evil"
	if err := bad.Validate(); err == nil {
		t.Fatal("bad ref accepted")
	}
	bad = src
	bad.PublicKey = "not-base64!"
	if err := bad.Validate(); err == nil {
		t.Fatal("bad public key accepted")
	}
	if _, err := NewClient(bad, nil, ClientOptions{}); err == nil {
		t.Fatal("NewClient accepted bad public key")
	}
}

func TestResolveVersion(t *testing.T) {
	rec := &Record{
		SchemaVersion: 1,
		ID:            "web.nginx-manager",
		Name:          "N",
		Description:   "D",
		Author:        "A",
		Repository:    "https://github.com/o/r",
		Versions: []RecordVersion{
			{Version: "0.9.0", Channel: "stable", MinCoreVersion: "0.5.0", Platforms: []string{"linux/amd64"}},
			{Version: "1.0.0", Channel: "stable", MinCoreVersion: "1.0.0", Platforms: []string{"linux/amd64"}},
			{Version: "1.2.0", Channel: "stable", MinCoreVersion: "1.0.0", Platforms: []string{"linux/amd64", "linux/arm64"}},
			{Version: "1.3.0-beta.1", Channel: "beta", MinCoreVersion: "1.0.0", Platforms: []string{"linux/amd64"}},
			{Version: "1.3.0-beta.2", Channel: "beta", MinCoreVersion: "1.0.0", Platforms: []string{"linux/amd64"}},
			{Version: "2.0.0", Channel: "stable", MinCoreVersion: "2.0.0", Platforms: []string{"linux/arm64"}},
			{Version: "1.1.0", Channel: "stable", MinCoreVersion: "1.0.0", Platforms: []string{"windows/amd64"}},
		},
	}
	cases := []struct {
		name string
		opts ResolveOptions
		want string
	}{
		{"default prefers highest stable over newer beta", ResolveOptions{CoreVersion: "1.5.0", Platform: "linux/amd64"}, "1.2.0"},
		{"beta channel explicit", ResolveOptions{CoreVersion: "1.5.0", Platform: "linux/amd64", Channel: "beta"}, "1.3.0-beta.2"},
		{"stable channel explicit", ResolveOptions{CoreVersion: "1.5.0", Platform: "linux/amd64", Channel: "stable"}, "1.2.0"},
		{"pinned version", ResolveOptions{CoreVersion: "1.5.0", Platform: "linux/amd64", Version: "1.0.0"}, "1.0.0"},
		{"pinned beta", ResolveOptions{CoreVersion: "1.5.0", Platform: "linux/amd64", Version: "1.3.0-beta.1"}, "1.3.0-beta.1"},
		{"platform filter", ResolveOptions{CoreVersion: "1.5.0", Platform: "windows/amd64"}, "1.1.0"},
		{"arm64 older core excludes 2.0.0", ResolveOptions{CoreVersion: "1.0.0", Platform: "linux/arm64"}, "1.2.0"},
		{"core exact min", ResolveOptions{CoreVersion: "1.0.0", Platform: "linux/amd64"}, "1.2.0"},
		{"old core", ResolveOptions{CoreVersion: "0.9.0", Platform: "linux/amd64"}, "0.9.0"},
		{"core 2.0 arm64", ResolveOptions{CoreVersion: "2.0.0", Platform: "linux/arm64"}, "2.0.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveVersion(rec, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != tc.want {
				t.Fatalf("got %s want %s", got.Version, tc.want)
			}
		})
	}
	fail := []ResolveOptions{
		{CoreVersion: "0.1.0", Platform: "linux/amd64"},
		{CoreVersion: "1.5.0", Platform: "darwin/arm64"},
		{CoreVersion: "1.5.0", Platform: "linux/amd64", Channel: "stable", Version: "1.3.0-beta.2"},
		{CoreVersion: "1.5.0", Platform: "linux/amd64", Version: "9.9.9"},
		{CoreVersion: "1.5.0", Platform: "linux/amd64", Channel: "nightly"},
	}
	for _, opts := range fail {
		if _, err := ResolveVersion(rec, opts); err == nil {
			t.Errorf("ResolveVersion(%+v) succeeded", opts)
		}
	}
}

func TestVerifyCanonicalOfflineCache(t *testing.T) {
	pub, priv := signature.GenKeyPair()
	src := validSource()
	src.PublicKey = signature.PublicKeyBase64(pub)
	idx := validIndex()
	raw, _ := json.Marshal(idx)
	canonical, err := signature.CanonicalJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	sig := signature.Sign(canonical, priv)

	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, "index.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := signature.WriteSig(filepath.Join(cache, "index.json.sig"), sig); err != nil {
		t.Fatal(err)
	}

	// A downloader whose allowlist rejects raw.githubusercontent.com fails
	// fast without any network access, forcing the cache path.
	dl := proxy.NewDownloader(proxy.Config{
		TimeoutSeconds:      1,
		MaxRedirects:        1,
		AllowDirectFallback: true,
	}, proxy.DownloaderOptions{AllowedHosts: []string{"blocked.invalid"}})
	client, err := NewClient(src, dl, ClientOptions{CacheDir: cache})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.FetchIndex(context.Background())
	if err != nil {
		t.Fatalf("cached index not used: %v", err)
	}
	if !client.LastIndexFromCache() {
		t.Fatal("LastIndexFromCache false")
	}
	if got.MarketID != "official" || len(got.Plugins) != 1 {
		t.Fatalf("cached index = %+v", got)
	}

	// Tampering with the cached index must be rejected, not silently used.
	bad := validIndex()
	bad.MarketID = "other"
	badRaw, _ := json.Marshal(bad)
	if err := os.WriteFile(filepath.Join(cache, "index.json"), badRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	_, fetchErr := client.FetchIndex(context.Background())
	if fetchErr == nil {
		t.Fatal("tampered cached index accepted")
	}
	var e *errs.Error
	if !errors.As(fetchErr, &e) || e.Code != errs.PluginSignatureInvalid {
		t.Fatalf("err = %v", fetchErr)
	}
}

func TestVerifyCanonicalDirect(t *testing.T) {
	pub, priv := signature.GenKeyPair()
	raw := []byte(`{"a":1,"b":{"c":2}}`)
	canonical, _ := signature.CanonicalJSON(raw)
	sig := signature.Sign(canonical, priv)
	c := &Client{pub: pub, hasPub: true}
	if err := c.verifyCanonical(raw, sig); err != nil {
		t.Fatalf("verify failed: %v", err)
	}
	// Reordered but semantically identical JSON verifies.
	reordered := []byte("{\n \"b\": {\"c\": 2}, \"a\": 1 }")
	if err := c.verifyCanonical(reordered, sig); err != nil {
		t.Fatalf("reordered JSON failed verification: %v", err)
	}
	if err := c.verifyCanonical([]byte(`{"a":2}`), sig); err == nil {
		t.Fatal("tampered JSON verified")
	}
	badSig := append([]byte(nil), sig...)
	badSig[0] ^= 0x1
	if err := c.verifyCanonical(raw, badSig); err == nil {
		t.Fatal("bad signature verified")
	}
	noPub := &Client{}
	var e *errs.Error
	if err := noPub.verifyCanonical(raw, sig); !errors.As(err, &e) || e.Code != errs.PluginSignatureInvalid {
		t.Fatalf("missing key err = %v", err)
	}
}

func TestCheckVersionTrust(t *testing.T) {
	src := validSource()
	c := &Client{src: src}
	v := validRecord().Versions[0]
	if err := c.CheckVersionTrust(v); err != nil {
		t.Fatalf("matching key id rejected: %v", err)
	}
	v.KeyID = "other-key"
	var e *errs.Error
	if err := c.CheckVersionTrust(v); !errors.As(err, &e) || e.Code != errs.PluginSignatureInvalid {
		t.Fatalf("mismatched key id err = %v", err)
	}
	c.src.TrustKeyID = ""
	if err := c.CheckVersionTrust(validRecord().Versions[0]); err == nil {
		t.Fatal("empty trust key id accepted")
	}
}

// --- Networked client tests with an injected TLS server for
// raw.githubusercontent.com ---

type mapResolver map[string][]net.IPAddr

func (m mapResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if v, ok := m[strings.ToLower(host)]; ok {
		return v, nil
	}
	return nil, errors.New("no such host")
}

func newTestTLS(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "raw.githubusercontent.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"raw.githubusercontent.com", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func TestClientFetchVerifyAndCache(t *testing.T) {
	pub, priv := signature.GenKeyPair()
	src := validSource()
	src.PublicKey = signature.PublicKeyBase64(pub)
	src.Token = "read-token"

	idx := validIndex()
	indexRaw, _ := json.Marshal(idx)
	indexCanonical, _ := signature.CanonicalJSON(indexRaw)
	indexSig := signature.Sign(indexCanonical, priv)

	rec := validRecord()
	recRaw, _ := json.Marshal(rec)
	recCanonical, _ := signature.CanonicalJSON(recRaw)
	recSig := signature.Sign(recCanonical, priv)

	artifact := []byte("artifact-bytes-123")
	var mu sync.Mutex
	var authHeaders []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/https://raw.githubusercontent.com")
		switch path {
		case "/NexPanel/nexpanel-market/main/index.json":
			_, _ = w.Write(indexRaw)
		case "/NexPanel/nexpanel-market/main/signatures/index.json.sig":
			_, _ = w.Write([]byte(signature.EncodeSignature(indexSig) + "\n"))
		case "/NexPanel/nexpanel-market/main/plugins/web.nginx-manager.json":
			_, _ = w.Write(recRaw)
		case "/NexPanel/nexpanel-market/main/signatures/plugins/web.nginx-manager/1.2.0.json.sig":
			_, _ = w.Write([]byte(signature.EncodeSignature(recSig) + "\n"))
		case "/sig":
			_, _ = w.Write([]byte(signature.EncodeSignature(recSig) + "\n"))
		case "/artifact":
			_, _ = w.Write(artifact)
		default:
			http.NotFound(w, r)
		}
	})
	cert, pool := newTestTLS(t)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	// Route repository requests through the test TLS server as a configured
	// proxy prefix, exercising the same prefix+original URL construction used
	// in production.
	dl := proxy.NewDownloader(proxy.Config{
		TimeoutSeconds:      5,
		AllowDirectFallback: true,
		Proxies: []proxy.Proxy{
			{ID: "test-proxy", Prefix: srv.URL + "/", Enabled: true, Priority: 1},
		},
	}, proxy.DownloaderOptions{
		HTTPClient:   httpClient,
		TrustedHosts: []string{"127.0.0.1"},
		Resolver:     mapResolver{"raw.githubusercontent.com": {{IP: net.ParseIP("127.0.0.1")}}},
	})
	cache := t.TempDir()
	client, err := NewClient(src, dl, ClientOptions{CacheDir: cache})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	gotIdx, err := client.FetchIndex(ctx)
	if err != nil {
		t.Fatalf("FetchIndex: %v", err)
	}
	if gotIdx.MarketID != "official" || client.LastIndexFromCache() {
		t.Fatalf("index = %+v fromCache=%v", gotIdx, client.LastIndexFromCache())
	}
	if _, err := os.Stat(filepath.Join(cache, "index.json")); err != nil {
		t.Fatalf("index not cached: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "index.json.sig")); err != nil {
		t.Fatalf("index signature not cached: %v", err)
	}

	gotRec, err := client.FetchRecord(ctx, "plugins/web.nginx-manager.json")
	if err != nil {
		t.Fatalf("FetchRecord: %v", err)
	}
	if gotRec.ID != "web.nginx-manager" || len(gotRec.Versions) != 1 {
		t.Fatalf("record = %+v", gotRec)
	}
	if _, err := os.Stat(filepath.Join(cache, "records", "plugins", "web.nginx-manager.json")); err != nil {
		t.Fatalf("record not cached: %v", err)
	}

	verified, err := client.VerifyRecordSignature(ctx, recRaw, "web.nginx-manager", "1.2.0")
	if err != nil || verified.ID != "web.nginx-manager" {
		t.Fatalf("VerifyRecordSignature: %v", err)
	}
	if _, err := client.VerifyRecordSignature(ctx, recRaw, "web.nginx-manager", "1.2.1"); err == nil {
		t.Fatal("missing record signature accepted")
	}
	if err := client.VerifyIndexSignature(ctx, indexRaw); err != nil {
		t.Fatalf("VerifyIndexSignature: %v", err)
	}
	sig, err := client.FetchSignature(ctx, srv.URL+"/sig")
	if err != nil || len(sig) != 64 {
		t.Fatalf("FetchSignature: len=%d err=%v", len(sig), err)
	}

	var buf strings.Builder
	res, err := client.FetchArtifact(ctx, srv.URL+"/artifact", &buf, 0)
	if err != nil {
		t.Fatalf("FetchArtifact: %v", err)
	}
	if buf.String() != string(artifact) || res.Bytes != int64(len(artifact)) {
		t.Fatalf("artifact = %q result=%+v", buf.String(), res)
	}
	if err := client.CheckVersionTrust(gotRec.Versions[0]); err != nil {
		t.Fatalf("CheckVersionTrust: %v", err)
	}

	mu.Lock()
	for _, h := range authHeaders {
		if h != "Bearer read-token" {
			mu.Unlock()
			t.Fatalf("metadata request sent Authorization %q", h)
		}
	}
	mu.Unlock()
}

func TestFetchRecordOfflineCache(t *testing.T) {
	src := validSource()
	rec := validRecord()
	raw, _ := json.Marshal(rec)
	cache := t.TempDir()
	target := filepath.Join(cache, "records", "plugins", "web.nginx-manager.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	dl := proxy.NewDownloader(proxy.Config{TimeoutSeconds: 1, AllowDirectFallback: true}, proxy.DownloaderOptions{AllowedHosts: []string{"blocked.invalid"}})
	client, err := NewClient(src, dl, ClientOptions{CacheDir: cache})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.FetchRecord(context.Background(), "plugins/web.nginx-manager.json")
	if err != nil {
		t.Fatalf("cached record not used: %v", err)
	}
	if got.ID != "web.nginx-manager" {
		t.Fatalf("record = %+v", got)
	}
}

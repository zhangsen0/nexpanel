package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type fakeResolver struct {
	ips map[string][]net.IPAddr
}

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if v, ok := f.ips[strings.ToLower(host)]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("no such host %q", host)
}

func ips(ss ...string) []net.IPAddr {
	out := make([]net.IPAddr, 0, len(ss))
	for _, s := range ss {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out
}

func TestValidateURLSchemesAndPrivateIPs(t *testing.T) {
	ctx := context.Background()
	empty := DownloaderOptions{}
	bad := []string{
		"http://example.com/x",
		"file:///etc/passwd",
		"ftp://example.com/x",
		"https://user:pass@example.com/x",
		"https:///nohost",
		"https://127.0.0.1/x",
		"https://10.0.0.1/x",
		"https://172.16.0.1/x",
		"https://192.168.1.10/x",
		"https://169.254.169.254/latest/meta-data/",
		"https://100.64.0.1/x",
		"https://100.100.100.200/x",
		"https://0.0.0.0/x",
		"https://192.0.2.1/x",
		"https://198.18.0.1/x",
		"https://240.0.0.1/x",
		"https://[::1]/x",
		"https://[fc00::1]/x",
		"https://[fd00:ec2::254]/x",
		"https://[fe80::1]/x",
		"https://[::]/x",
		"https://[2001:db8::1]/x",
	}
	for _, raw := range bad {
		if _, err := ValidateURL(ctx, raw, empty); err == nil {
			t.Errorf("ValidateURL(%q) accepted", raw)
		}
	}
	good := []string{
		"https://8.8.8.8/x",
		"https://1.1.1.1:8443/x",
		"https://[2606:4700:4700::1111]/x",
		"https://93.184.216.34/x",
	}
	for _, raw := range good {
		if _, err := ValidateURL(ctx, raw, empty); err != nil {
			t.Errorf("ValidateURL(%q) rejected: %v", raw, err)
		}
	}
}

func TestValidateURLResolverPolicy(t *testing.T) {
	ctx := context.Background()
	res := fakeResolver{ips: map[string][]net.IPAddr{
		"public.example":   ips("93.184.216.34"),
		"private.example":  ips("10.1.2.3"),
		"mixed.example":    ips("93.184.216.34", "192.168.0.1"),
		"metadata.example": ips("169.254.169.254"),
		"v6.example":       ips("2606:4700:4700::1111"),
	}}
	opts := DownloaderOptions{Resolver: res}
	if _, err := ValidateURL(ctx, "https://public.example/index.json", opts); err != nil {
		t.Fatalf("public host rejected: %v", err)
	}
	for _, h := range []string{"private.example", "mixed.example", "metadata.example", "unknown.example"} {
		if _, err := ValidateURL(ctx, "https://"+h+"/x", opts); err == nil {
			t.Errorf("host %s accepted", h)
		}
	}
	if _, err := ValidateURL(ctx, "https://v6.example/x", opts); err != nil {
		t.Fatalf("public IPv6 host rejected: %v", err)
	}

	// Allowlist restricts hosts; wildcards match subdomains only.
	opts.AllowedHosts = []string{"*.example.com", "github.com"}
	if _, err := ValidateURL(ctx, "https://public.example/x", opts); err == nil {
		t.Error("host outside allowlist accepted")
	}
	if _, err := ValidateURL(ctx, "https://example.com/x", opts); err == nil {
		t.Error("wildcard matched apex host")
	}
	res.ips["github.com"] = ips("140.82.112.3")
	if _, err := ValidateURL(ctx, "https://github.com/x", opts); err != nil {
		t.Fatalf("allowlisted host rejected: %v", err)
	}
	// Private IP literal is outside the allowlist even if listed.
	opts.AllowedHosts = []string{"10.0.0.1"}
	if _, err := ValidateURL(ctx, "https://10.0.0.1/x", opts); err == nil {
		t.Error("private allowlisted IP accepted without trust")
	}

	// Trusted hosts bypass the IP restriction but still require HTTPS.
	trusted := DownloaderOptions{Resolver: res, TrustedHosts: []string{"private.example", "127.0.0.1"}}
	if _, err := ValidateURL(ctx, "https://private.example/x", trusted); err != nil {
		t.Fatalf("trusted private host rejected: %v", err)
	}
	if _, err := ValidateURL(ctx, "https://127.0.0.1/x", trusted); err != nil {
		t.Fatalf("trusted loopback rejected: %v", err)
	}
	if _, err := ValidateURL(ctx, "http://127.0.0.1/x", trusted); err == nil {
		t.Error("trusted host over http accepted")
	}
}

func TestBuildCandidates(t *testing.T) {
	orig := "https://github.com/example/plugin/releases/download/v1.0.0/plugin.tar.gz"
	cfg := Config{
		AllowDirectFallback: true,
		Proxies: []Proxy{
			{ID: "late", Prefix: "https://late.example/", Enabled: true, Priority: 200},
			{ID: "off", Prefix: "https://off.example/", Enabled: false, Priority: 50},
			{ID: "early", Prefix: "https://early.example/", Enabled: true, Priority: 100},
			{ID: "direct", Prefix: "", Enabled: true, Priority: 10},
		},
	}
	got, err := BuildCandidates(orig, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("candidates = %+v", got)
	}
	if got[0].URL != orig || got[0].ProxyID != "direct" || !got[0].Direct {
		t.Fatalf("first candidate = %+v", got[0])
	}
	if got[1].URL != "https://early.example/"+orig || got[1].ProxyID != "early" {
		t.Fatalf("second candidate = %+v", got[1])
	}
	if got[2].URL != "https://late.example/"+orig || got[2].ProxyID != "late" {
		t.Fatalf("third candidate = %+v", got[2])
	}

	// Without an explicit direct proxy, fallback appends the original last.
	cfg.Proxies = []Proxy{
		{ID: "p1", Prefix: "https://p1.example/", Enabled: true, Priority: 1},
		{ID: "p2", Prefix: "https://p2.example/", Enabled: true, Priority: 2},
	}
	got, err = BuildCandidates(orig, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].URL != orig || !got[2].Direct {
		t.Fatalf("fallback candidates = %+v", got)
	}
	// Fallback disabled leaves only proxies.
	cfg.AllowDirectFallback = false
	got, err = BuildCandidates(orig, cfg)
	if err != nil || len(got) != 2 {
		t.Fatalf("no-fallback candidates = %+v err=%v", got, err)
	}
	// No proxy and no fallback is an error.
	if _, err := BuildCandidates(orig, Config{}); err == nil {
		t.Fatal("expected error with no candidates")
	}

	// Prefix already applied must not be applied again.
	prefixed := "https://p1.example/" + orig
	cfg.AllowDirectFallback = false
	cfg.Proxies = []Proxy{{ID: "p1", Prefix: "https://p1.example/", Enabled: true, Priority: 1}}
	if _, err := BuildCandidates(prefixed, cfg); err == nil {
		t.Fatal("already-prefixed URL produced a duplicate candidate")
	}
	cfg.AllowDirectFallback = true
	got, err = BuildCandidates(prefixed, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].URL != prefixed || !got[0].Direct {
		t.Fatalf("already-prefixed candidates = %+v", got)
	}

	// Prefix is used verbatim: prefix + original URL, with no normalization.
	origURL := "https://github.com/o/r/releases/download/v1/a.tar.gz"
	cfg2 := Config{Proxies: []Proxy{{ID: "x", Prefix: "https://gh-proxy.org/", Enabled: true, Priority: 1}}}
	got, err = BuildCandidates(origURL, cfg2)
	if err != nil || len(got) != 1 || got[0].URL != "https://gh-proxy.org/"+origURL {
		t.Fatalf("verbatim prefix candidates = %+v err=%v", got, err)
	}
	// Invalid inputs.
	if _, err := BuildCandidates("http://example.com/x", Config{AllowDirectFallback: true}); err == nil {
		t.Fatal("http original accepted")
	}
	if _, err := BuildCandidates("https://example.com/x", Config{Proxies: []Proxy{{ID: "bad", Prefix: "http://proxy/", Enabled: true}}}); err == nil {
		t.Fatal("http proxy prefix accepted")
	}
	if _, err := BuildCandidates("https://example.com/x", Config{Proxies: []Proxy{{ID: "bad", Prefix: "not a url", Enabled: true}}}); err == nil {
		t.Fatal("invalid proxy prefix accepted")
	}
}

func newTestDownloader(t *testing.T, srv *httptest.Server, cfg Config) *Downloader {
	t.Helper()
	if cfg.TimeoutSeconds == 0 {
		cfg.TimeoutSeconds = 5
	}
	if cfg.MaxPackageBytes == 0 {
		cfg.MaxPackageBytes = 8 << 20
	}
	return NewDownloader(cfg, DownloaderOptions{
		HTTPClient:   srv.Client(),
		TrustedHosts: []string{"127.0.0.1"},
	})
}

func TestDownloadSuccessAndChecksum(t *testing.T) {
	payload := bytes.Repeat([]byte("nexpanel-"), 1024)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("Accept-Encoding = %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true})
	var buf bytes.Buffer
	res, err := dl.Download(context.Background(), srv.URL+"/artifact.bin", &buf, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), payload) {
		t.Fatal("downloaded bytes differ")
	}
	sum := sha256.Sum256(payload)
	if res.SHA256 != hex.EncodeToString(sum[:]) || res.Bytes != int64(len(payload)) {
		t.Fatalf("result = %+v", res)
	}
	if !res.Direct || res.FinalURL != srv.URL+"/artifact.bin" {
		t.Fatalf("result = %+v", res)
	}
	if res.ContentType != "application/octet-stream" {
		t.Fatalf("content type = %q", res.ContentType)
	}
}

func TestDownloadHTTPRejected(t *testing.T) {
	dl := NewDownloader(Config{AllowDirectFallback: true}, DownloaderOptions{})
	var buf bytes.Buffer
	if _, err := dl.Download(context.Background(), "http://example.com/x", &buf, 0); err == nil {
		t.Fatal("http download accepted")
	}
}

func TestDownloadSizeLimit(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20))
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true})
	var buf bytes.Buffer
	_, err := dl.Download(context.Background(), srv.URL+"/big", &buf, 1024)
	if err == nil {
		t.Fatal("oversized response accepted")
	}
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.RequestTooLarge {
		t.Fatalf("err = %v", err)
	}
	if int64(buf.Len()) > 1024+1 {
		t.Fatalf("wrote %d bytes past limit", buf.Len())
	}
}

func TestDownloadNon2xxFails(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true})
	var buf bytes.Buffer
	_, err := dl.Download(context.Background(), srv.URL+"/missing", &buf, 0)
	if err == nil {
		t.Fatal("404 accepted")
	}
	e := &errs.Error{}
	if !errors.As(err, &e) || e.Code != errs.DownloadFailed {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadRedirectPolicy(t *testing.T) {
	var hits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("plain"))
	}))
	defer plain.Close()

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/final":
			_, _ = w.Write([]byte("final"))
		case "/redir-ok":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/redir-http":
			http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
		case "/redir-private":
			http.Redirect(w, r, "https://10.0.0.1/x", http.StatusFound)
		case "/redir-metadata":
			http.Redirect(w, r, "https://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/redir-loop":
			http.Redirect(w, r, "/redir-loop", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true, MaxRedirects: 3})

	var buf bytes.Buffer
	res, err := dl.Download(context.Background(), srv.URL+"/redir-ok", &buf, 0)
	if err != nil {
		t.Fatalf("valid redirect failed: %v", err)
	}
	if buf.String() != "final" || res.FinalURL != srv.URL+"/final" {
		t.Fatalf("redirect result = %q %+v", buf.String(), res)
	}
	for _, path := range []string{"/redir-http", "/redir-private", "/redir-metadata", "/redir-loop"} {
		buf.Reset()
		if _, err := dl.Download(context.Background(), srv.URL+path, &buf, 0); err == nil {
			t.Errorf("redirect %s accepted", path)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("redirect to http reached the server %d times", hits.Load())
	}
}

func TestRedirectAuthorizationStrippedAcrossHosts(t *testing.T) {
	var gotAuth atomic.Value
	gotAuth.Store("")
	b := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("b"))
	}))
	defer b.Close()
	var a *httptest.Server
	a = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-b":
			http.Redirect(w, r, b.URL+"/final", http.StatusFound)
		case "/same":
			_, _ = w.Write([]byte(r.Header.Get("Authorization")))
		case "/to-same":
			http.Redirect(w, r, "/same", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer a.Close()
	dl := newTestDownloader(t, a, Config{AllowDirectFallback: true})

	var buf bytes.Buffer
	if _, err := dl.DownloadWithHeaders(context.Background(), a.URL+"/to-b", &buf, 0, map[string]string{"Authorization": "Bearer secret"}); err != nil {
		t.Fatal(err)
	}
	if gotAuth.Load().(string) != "" {
		t.Fatalf("Authorization leaked to redirected host: %q", gotAuth.Load())
	}
	buf.Reset()
	if _, err := dl.DownloadWithHeaders(context.Background(), a.URL+"/to-same", &buf, 0, map[string]string{"Authorization": "Bearer secret"}); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "Bearer secret" {
		t.Fatalf("Authorization lost on same-host redirect: %q", buf.String())
	}
}

func TestProxyChainAndFallback(t *testing.T) {
	payload := []byte("artifact payload")
	orig := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer orig.Close()
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "proxy down", http.StatusBadGateway)
	}))
	defer bad.Close()
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/https://") {
			t.Errorf("proxy did not receive prefix+original path: %q", r.URL.Path)
		}
		_, _ = w.Write(payload)
	}))
	defer good.Close()

	cfg := Config{
		AllowDirectFallback: true,
		Proxies: []Proxy{
			{ID: "bad", Prefix: bad.URL + "/", Enabled: true, Priority: 1},
			{ID: "good", Prefix: good.URL + "/", Enabled: true, Priority: 2},
		},
	}
	dl := newTestDownloader(t, orig, cfg)
	var buf bytes.Buffer
	res, err := dl.Download(context.Background(), orig.URL+"/file.tar.gz", &buf, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.ProxyID != "good" || res.Direct {
		t.Fatalf("result = %+v", res)
	}
	if res.Bytes != int64(len(payload)) || !bytes.Equal(buf.Bytes(), payload) {
		t.Fatalf("payload mismatch: %q", buf.Bytes())
	}
	if len(res.Attempts) != 1 || res.Attempts[0].ProxyID != "bad" {
		t.Fatalf("attempts = %+v", res.Attempts)
	}

	// Both proxies fail: direct fallback is used last.
	cfg.Proxies[1].Prefix = bad.URL + "/p2/"
	dl2 := newTestDownloader(t, orig, cfg)
	buf.Reset()
	res, err = dl2.Download(context.Background(), orig.URL+"/file.tar.gz", &buf, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Direct || res.ProxyID != "" {
		t.Fatalf("fallback result = %+v", res)
	}
	if len(res.Attempts) != 2 {
		t.Fatalf("attempts = %+v", res.Attempts)
	}

	// Without fallback, failure is reported.
	cfg.AllowDirectFallback = false
	dl3 := newTestDownloader(t, orig, cfg)
	buf.Reset()
	if _, err := dl3.Download(context.Background(), orig.URL+"/file.tar.gz", &buf, 0); err == nil {
		t.Fatal("all-proxy failure without fallback succeeded")
	}
}

func TestRetryResetsPartialWriter(t *testing.T) {
	good := []byte("complete payload")
	orig := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(good)
	}))
	defer orig.Close()
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("truncated"))
	}))
	defer bad.Close()
	cfg := Config{
		AllowDirectFallback: true,
		Proxies:             []Proxy{{ID: "bad", Prefix: bad.URL + "/", Enabled: true, Priority: 1}},
	}
	dl := newTestDownloader(t, orig, cfg)
	var buf bytes.Buffer
	res, err := dl.Download(context.Background(), orig.URL+"/x", &buf, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), good) {
		t.Fatalf("buffer = %q", buf.Bytes())
	}
	if !res.Direct {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Attempts) != 1 {
		t.Fatalf("attempts = %+v", res.Attempts)
	}
}

type plainWriter struct{ n int64 }

func (p *plainWriter) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	return len(b), nil
}

func TestNonResettableWriterBlocksRetry(t *testing.T) {
	good := []byte("complete payload")
	orig := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(good)
	}))
	defer orig.Close()
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("truncated"))
	}))
	defer bad.Close()
	cfg := Config{
		AllowDirectFallback: true,
		Proxies:             []Proxy{{ID: "bad", Prefix: bad.URL + "/", Enabled: true, Priority: 1}},
	}
	dl := newTestDownloader(t, orig, cfg)
	w := &plainWriter{}
	if _, err := dl.Download(context.Background(), orig.URL+"/x", w, 0); err == nil {
		t.Fatal("retry into non-resettable writer should fail")
	}
}

func TestTLSVerificationNotSkipped(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	// No custom root CAs: the self-signed certificate must be rejected.
	dl := NewDownloader(Config{AllowDirectFallback: true, TimeoutSeconds: 5}, DownloaderOptions{
		TrustedHosts: []string{"127.0.0.1"},
	})
	var buf bytes.Buffer
	if _, err := dl.Download(context.Background(), srv.URL+"/x", &buf, 0); err == nil {
		t.Fatal("self-signed server certificate accepted")
	}
}

func TestEnvironmentProxyIgnored(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("direct"))
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true})
	var buf bytes.Buffer
	if _, err := dl.Download(context.Background(), srv.URL+"/x", &buf, 0); err != nil {
		t.Fatalf("download consulted environment proxy: %v", err)
	}
	if buf.String() != "direct" {
		t.Fatalf("body = %q", buf.String())
	}
}

func TestMaxConcurrent(t *testing.T) {
	var active, maxActive atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := active.Add(1)
		for {
			m := maxActive.Load()
			if cur <= m || maxActive.CompareAndSwap(m, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		active.Add(-1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	dl := newTestDownloader(t, srv, Config{AllowDirectFallback: true, MaxConcurrent: 1})
	var wg sync.WaitGroup
	errsCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			_, err := dl.Download(context.Background(), srv.URL+"/x", &buf, 0)
			errsCh <- err
		}()
	}
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if maxActive.Load() != 1 {
		t.Fatalf("max concurrency = %d, want 1", maxActive.Load())
	}
}

func TestBuildCandidatesPlaceholderAndHostScope(t *testing.T) {
	cfg := Config{
		AllowDirectFallback: true,
		Proxies: []Proxy{{
			ID: "gh", Prefix: "https://v4.gh-proxy.org/${url}", Enabled: true, Priority: 10,
			Hosts: []string{"github.com", "githubusercontent.com"},
		}},
	}
	got, err := BuildCandidates("https://github.com/a/b/releases/download/v1/x", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].URL != "https://v4.gh-proxy.org/https://github.com/a/b/releases/download/v1/x" {
		t.Fatalf("unexpected candidates: %+v", got)
	}
	if got[1].URL != "https://github.com/a/b/releases/download/v1/x" || !got[1].Direct {
		t.Fatalf("expected direct fallback, got %+v", got[1])
	}
	// Non-GitHub hosts skip the GitHub prefix proxy and only use direct fallback.
	got, err = BuildCandidates("https://example.com/file", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Direct {
		t.Fatalf("expected only direct candidate for non-GitHub host: %+v", got)
	}
	// raw.githubusercontent.com matches the githubusercontent.com suffix.
	got, err = BuildCandidates("https://raw.githubusercontent.com/o/r/main/stable.json", cfg)
	if err != nil || len(got) != 2 || got[0].ProxyID != "gh" {
		t.Fatalf("expected proxy for raw github: %+v err=%v", got, err)
	}
}

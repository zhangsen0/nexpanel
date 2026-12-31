// Package proxy implements the core download manager used by the plugin
// market and the updater.
//
// All traffic is explicit HTTPS. Candidate URLs are built as
// prefix + original_url for enabled proxies in ascending priority order,
// optionally followed by the original URL as a direct fallback. Every request
// (including each redirect hop) is checked against the host policy: HTTPS
// only, host allowlist, and DNS resolution that rejects loopback, private,
// link-local, CGNAT and cloud metadata addresses unless the host was
// explicitly configured as trusted. TLS certificates are always verified and
// environment proxy variables are never consulted.
package proxy

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Defaults applied when Config fields are zero.
const (
	DefaultMaxConcurrent = 1
	DefaultTimeout       = 180 * time.Second
	DefaultMaxRedirects  = 5
	DefaultMaxPackage    = 512 << 20 // 512 MiB
)

// Proxy is one configured download proxy prefix.
type Proxy struct {
	ID       string   `json:"id"`
	Prefix   string   `json:"prefix"`
	Enabled  bool     `json:"enabled"`
	Priority int      `json:"priority"`
	Hosts    []string `json:"hosts,omitempty"`
	Username string   `json:"username,omitempty"`
	Password string   `json:"password,omitempty"`
}

// Config is the market download configuration (architecture section 6.4).
type Config struct {
	MaxConcurrent       int     `json:"max_concurrent"`
	TimeoutSeconds      int     `json:"timeout_seconds"`
	MaxRedirects        int     `json:"max_redirects"`
	MaxPackageBytes     int64   `json:"max_package_bytes"`
	AllowDirectFallback bool    `json:"allow_direct_fallback"`
	Proxies             []Proxy `json:"proxies"`
}

// IPResolver resolves hostnames to IP addresses. *net.Resolver implements it.
type IPResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// DownloaderOptions carries security policy and dependency injection.
type DownloaderOptions struct {
	// AllowedHosts is the host allowlist. An entry is either an exact
	// hostname, an IP literal, or "*.example.com" to match subdomains. When
	// empty, any host that resolves to public addresses is allowed.
	AllowedHosts []string
	// TrustedHosts are explicitly trusted hosts that may resolve to private
	// or loopback addresses (for example a self-hosted mirror). They still
	// require HTTPS and bypass the AllowedHosts list.
	TrustedHosts []string
	// HTTPClient is an optional injectable client (used by tests and callers
	// that need a custom root CA pool). Its transport is cloned, forced to
	// ignore environment proxies, forced to verify TLS certificates and
	// wired to the SSRF-safe dialer.
	HTTPClient *http.Client
	// Resolver overrides DNS resolution; nil uses net.DefaultResolver.
	Resolver IPResolver
	// HTTPProxy is an explicitly configured standard HTTP CONNECT proxy URL
	// (for example http://user:pass@host:port). It is never read from the
	// environment and credentials are never logged. The target URL still
	// undergoes all HTTPS/host/IP validation; only the TCP hop changes.
	HTTPProxy string
}

// Candidate is one URL that may be attempted for a request.
type Candidate struct {
	URL     string `json:"url"`
	ProxyID string `json:"proxy_id,omitempty"`
	Direct  bool   `json:"direct,omitempty"`
}

// Attempt records the outcome of one candidate attempt. Error is a short,
// credential-free description.
type Attempt struct {
	CandidateURL string `json:"candidate_url"`
	ProxyID      string `json:"proxy_id,omitempty"`
	StatusCode   int    `json:"status_code,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Result describes a successful download.
type Result struct {
	RequestedURL string    `json:"requested_url"`
	FinalURL     string    `json:"final_url"`
	CandidateURL string    `json:"candidate_url"`
	ProxyID      string    `json:"proxy_id,omitempty"`
	Direct       bool      `json:"direct"`
	Bytes        int64     `json:"bytes"`
	SHA256       string    `json:"sha256"`
	ContentType  string    `json:"content_type,omitempty"`
	StatusCode   int       `json:"status_code"`
	Attempts     []Attempt `json:"attempts,omitempty"`
}

// Request describes one Download request. Dest receives the streamed body.
type Request struct {
	URL     string
	Dest    io.Writer
	Limit   int64
	Headers map[string]string
}

// Downloader is a concurrency-limited, proxy-aware HTTPS downloader.
type Downloader struct {
	cfg    Config
	policy *hostPolicy
	client *http.Client
	sem    chan struct{}
}

// NewDownloader builds a downloader from cfg. Zero values fall back to the
// documented defaults; AllowDirectFallback is taken literally (false).
func NewDownloader(cfg Config, opts DownloaderOptions) *Downloader {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrent
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = int(DefaultTimeout / time.Second)
	}
	if cfg.MaxRedirects <= 0 {
		cfg.MaxRedirects = DefaultMaxRedirects
	}
	if cfg.MaxPackageBytes <= 0 {
		cfg.MaxPackageBytes = DefaultMaxPackage
	}
	p := newHostPolicy(opts)
	d := &Downloader{
		cfg:    cfg,
		policy: p,
		client: newHTTPClient(opts, p),
		sem:    make(chan struct{}, cfg.MaxConcurrent),
	}
	return d
}

// Config returns the effective configuration.
func (d *Downloader) Config() Config { return d.cfg }

// ValidateURL checks a single URL against the configured host policy.
func (d *Downloader) ValidateURL(ctx context.Context, raw string) (*url.URL, error) {
	return d.policy.validate(ctx, raw)
}

// ValidateURL is the package-level form of Downloader.ValidateURL.
func ValidateURL(ctx context.Context, raw string, opts DownloaderOptions) (*url.URL, error) {
	return newHostPolicy(opts).validate(ctx, raw)
}

func hostMatches(host string, patterns []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(raw, ".")))
		if pat == "" {
			continue
		}
		if pat == "*" {
			return true
		}
		pat = strings.TrimPrefix(pat, "*.")
		if host == pat || strings.HasSuffix(host, "."+pat) {
			return true
		}
	}
	return false
}

// BuildCandidates derives the ordered attempt list for originalURL.
//
// Enabled proxies are sorted by ascending Priority (stable for equal
// priorities). A proxy with an empty prefix acts as an explicit direct
// candidate. A proxy whose prefix the original URL already starts with is
// skipped so the same prefix is never applied twice. When AllowDirectFallback
// is set, the original URL is appended last unless it is already a candidate.
// The configured prefix string is used verbatim as prefix + original URL.
func BuildCandidates(originalURL string, cfg Config) ([]Candidate, error) {
	u, err := url.Parse(originalURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errs.Invalid("original URL must be an absolute https URL without credentials")
	}
	proxies := make([]Proxy, 0, len(cfg.Proxies))
	for _, p := range cfg.Proxies {
		if p.Enabled {
			proxies = append(proxies, p)
		}
	}
	sort.SliceStable(proxies, func(i, j int) bool { return proxies[i].Priority < proxies[j].Priority })

	var out []Candidate
	seen := map[string]bool{}
	add := func(c Candidate) {
		if seen[c.URL] {
			return
		}
		seen[c.URL] = true
		out = append(out, c)
	}
	for _, p := range proxies {
		if p.Prefix == "" {
			add(Candidate{URL: originalURL, ProxyID: p.ID, Direct: true})
			continue
		}
		if len(p.Hosts) > 0 && !hostMatches(u.Hostname(), p.Hosts) {
			continue
		}
		hasPlaceholder := strings.Contains(p.Prefix, "${url}")
		testPrefix := strings.ReplaceAll(p.Prefix, "${url}", "https://github.com/example/release")
		pu, err := url.Parse(testPrefix)
		if err != nil || pu.Scheme != "https" || pu.Host == "" || pu.User != nil {
			return nil, errs.Invalid("proxy %q prefix must be an absolute https URL (use username/password fields for credentials)", p.ID)
		}
		candidateURL := p.Prefix + originalURL
		if hasPlaceholder {
			candidateURL = strings.ReplaceAll(p.Prefix, "${url}", originalURL)
		} else if strings.HasPrefix(originalURL, p.Prefix) {
			// Never re-apply a prefix the original URL already carries.
			continue
		}
		if candidateURL == originalURL {
			continue
		}
		add(Candidate{URL: candidateURL, ProxyID: p.ID})
	}
	if cfg.AllowDirectFallback {
		add(Candidate{URL: originalURL, Direct: true})
	}
	if len(out) == 0 {
		return nil, errs.Invalid("no download candidates: configure an enabled proxy or allow direct fallback")
	}
	return out, nil
}

// Download streams the resource at rawURL into dest, computing SHA-256 as it
// goes. limit caps the response size; values <= 0 use Config.MaxPackageBytes,
// and a larger limit is clamped to Config.MaxPackageBytes. dest must be
// resettable (for example *bytes.Buffer or an *os.File) if more than one
// candidate must be attempted after bytes were already written.
func (d *Downloader) Download(ctx context.Context, rawURL string, dest io.Writer, limit int64) (Result, error) {
	return d.DownloadWithHeaders(ctx, rawURL, dest, limit, nil)
}

// DownloadRequest is the struct form of DownloadWithHeaders.
func (d *Downloader) DownloadRequest(ctx context.Context, req Request) (Result, error) {
	return d.DownloadWithHeaders(ctx, req.URL, req.Dest, req.Limit, req.Headers)
}

// DownloadWithHeaders is Download with extra request headers (for example an
// Authorization header for a private market repository). Authorization and
// Cookie are stripped on redirects that change host or port.
func (d *Downloader) DownloadWithHeaders(ctx context.Context, rawURL string, dest io.Writer, limit int64, headers map[string]string) (Result, error) {
	candidates, err := BuildCandidates(rawURL, d.cfg)
	if err != nil {
		return Result{RequestedURL: rawURL}, err
	}
	if limit <= 0 || limit > d.cfg.MaxPackageBytes {
		limit = d.cfg.MaxPackageBytes
	}
	timeout := time.Duration(d.cfg.TimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case d.sem <- struct{}{}:
	case <-ctx.Done():
		return Result{RequestedURL: rawURL}, errs.New(errs.TaskCancelled, "download cancelled while waiting for a slot")
	}
	defer func() { <-d.sem }()

	var attempts []Attempt
	var written int64
	for i, cand := range candidates {
		if written > 0 {
			if i == 0 {
				// Unreachable; kept for clarity.
			}
			if err := resetWriter(dest, written); err != nil {
				return Result{RequestedURL: rawURL, Attempts: attempts}, errs.New(errs.DownloadFailed, "cannot retry into a non-resettable writer after partial output")
			}
			written = 0
		}
		cw := &countingWriter{w: dest}
		res, err := d.tryCandidate(ctx, cand, cw, limit, headers)
		written = cw.n
		if err == nil {
			res.RequestedURL = rawURL
			res.Attempts = attempts
			return res, nil
		}
		attempts = append(attempts, Attempt{
			CandidateURL: cand.URL,
			ProxyID:      cand.ProxyID,
			Error:        err.Error(),
		})
		if ctx.Err() != nil {
			return Result{RequestedURL: rawURL, Attempts: attempts}, errs.New(errs.TaskCancelled, "download cancelled")
		}
		if i == len(candidates)-1 {
			// Preserve stable error codes (for example REQUEST_TOO_LARGE)
			// from the final attempt.
			var e *errs.Error
			if errors.As(err, &e) && e.Code != "" {
				return Result{RequestedURL: rawURL, Attempts: attempts}, e
			}
			last := errs.New(errs.DownloadFailed, err.Error())
			last.Retryable = true
			return Result{RequestedURL: rawURL, Attempts: attempts}, last
		}
	}
	return Result{RequestedURL: rawURL, Attempts: attempts}, errs.New(errs.DownloadFailed, "no download candidate succeeded")
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func resetWriter(dest io.Writer, written int64) error {
	if written <= 0 {
		return nil
	}
	switch w := dest.(type) {
	case interface{ Reset() }:
		w.Reset()
		return nil
	case interface {
		Truncate(int64) error
		Seek(int64, int) (int64, error)
	}:
		if err := w.Truncate(0); err != nil {
			return err
		}
		_, err := w.Seek(0, io.SeekStart)
		return err
	case interface{ Truncate(int64) error }:
		return w.Truncate(0)
	default:
		return errors.New("writer cannot be reset")
	}
}

func hasHeader(headers map[string]string, name string) bool {
	for k := range headers {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// proxyAuthHeader returns a Basic Authorization header for a prefix proxy
// that was configured with explicit username/password fields.
func (d *Downloader) proxyAuthHeader(proxyID string) string {
	if proxyID == "" {
		return ""
	}
	for _, p := range d.cfg.Proxies {
		if p.ID == proxyID && (p.Username != "" || p.Password != "") {
			token := base64.StdEncoding.EncodeToString([]byte(p.Username + ":" + p.Password))
			return "Basic " + token
		}
	}
	return ""
}

func (d *Downloader) tryCandidate(ctx context.Context, cand Candidate, dest io.Writer, limit int64, headers map[string]string) (Result, error) {
	current, err := d.policy.validate(ctx, cand.URL)
	if err != nil {
		return Result{}, err
	}
	authHost := hostKey(current)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
	if err != nil {
		return Result{}, errs.Invalid("invalid request URL: %v", err)
	}
	currentHeaders := headers
	applyHeaders(req, currentHeaders)
	if credHeader := d.proxyAuthHeader(cand.ProxyID); credHeader != "" && !hasHeader(currentHeaders, "Authorization") {
		req.Header.Set("Authorization", credHeader)
	}
	redirects := 0
	for {
		resp, err := d.client.Do(req)
		if err != nil {
			return Result{}, fmt.Errorf("request failed: %v", sanitizeNetErr(err))
		}
		if isRedirect(resp.StatusCode) {
			loc := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if loc == "" {
				return Result{}, errs.New(errs.DownloadFailed, "redirect response without Location")
			}
			redirects++
			if redirects > d.cfg.MaxRedirects {
				return Result{}, errs.New(errs.DownloadFailed, fmt.Sprintf("too many redirects (max %d)", d.cfg.MaxRedirects))
			}
			next, err := current.Parse(loc)
			if err != nil {
				return Result{}, errs.New(errs.DownloadFailed, "invalid redirect URL")
			}
			next, err = d.policy.validate(ctx, next.String())
			if err != nil {
				return Result{}, err
			}
			// Never forward credentials across hosts/ports, and never
			// restore them later in the same redirect chain.
			dstHost := hostKey(next)
			newHeaders := make(map[string]string, len(currentHeaders))
			for k, v := range currentHeaders {
				if dstHost != authHost && (strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Cookie") || strings.EqualFold(k, "Proxy-Authorization")) {
					continue
				}
				newHeaders[k] = v
			}
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, next.String(), nil)
			if err != nil {
				return Result{}, errs.Invalid("invalid redirect URL: %v", err)
			}
			applyHeaders(req, newHeaders)
			currentHeaders = newHeaders
			current = next
			authHost = dstHost
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return Result{}, errs.New(errs.DownloadFailed, fmt.Sprintf("server returned HTTP %d", resp.StatusCode))
		}
		if resp.ContentLength > limit {
			resp.Body.Close()
			return Result{}, errs.New(errs.RequestTooLarge, fmt.Sprintf("response size %d exceeds limit %d", resp.ContentLength, limit))
		}
		h := sha256.New()
		buf := make([]byte, 64*1024)
		lr := io.LimitReader(resp.Body, limit+1)
		n, copyErr := io.CopyBuffer(io.MultiWriter(dest, h), lr, buf)
		closeErr := resp.Body.Close()
		if copyErr != nil {
			return Result{}, fmt.Errorf("download failed: %v", sanitizeNetErr(copyErr))
		}
		if n > limit {
			return Result{}, errs.New(errs.RequestTooLarge, fmt.Sprintf("response exceeds limit %d", limit))
		}
		if resp.ContentLength >= 0 && n != resp.ContentLength {
			return Result{}, errs.New(errs.DownloadFailed, fmt.Sprintf("incomplete response: got %d of %d bytes", n, resp.ContentLength))
		}
		if closeErr != nil {
			return Result{}, fmt.Errorf("download failed: %v", sanitizeNetErr(closeErr))
		}
		return Result{
			FinalURL:     current.String(),
			CandidateURL: cand.URL,
			ProxyID:      cand.ProxyID,
			Direct:       cand.Direct,
			Bytes:        n,
			SHA256:       hex.EncodeToString(h.Sum(nil)),
			ContentType:  resp.Header.Get("Content-Type"),
			StatusCode:   resp.StatusCode,
		}, nil
	}
}

func applyHeaders(req *http.Request, headers map[string]string) {
	req.Header.Set("User-Agent", "NexPanel/1.0")
	// Ask for the raw artifact bytes; identity prevents transparent
	// decompression so the hash always covers the published bytes.
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		if k == "" || strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
			continue
		}
		req.Header.Set(k, v)
	}
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// sanitizeNetErr strips URL/userinfo details that could contain credentials.
func sanitizeNetErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "request timed out"
		}
		return ue.Err.Error()
	}
	return err.Error()
}

func hostKey(u *url.URL) string {
	return strings.ToLower(u.Hostname()) + ":" + u.Port()
}

// newHTTPClient clones the injected client's transport (or builds a default
// one), disables environment proxies, forces certificate verification and
// installs the SSRF-safe dialer. Redirects are handled manually.
func newHTTPClient(opts DownloaderOptions, p *hostPolicy) *http.Client {
	var transport *http.Transport
	if opts.HTTPClient != nil {
		if t, ok := opts.HTTPClient.Transport.(*http.Transport); ok && t != nil {
			transport = t.Clone()
		}
	}
	if transport == nil {
		transport = &http.Transport{}
	}
	transport.Proxy = nil
	if opts.HTTPProxy != "" {
		if pu, perr := url.Parse(opts.HTTPProxy); perr == nil && (pu.Scheme == "http" || pu.Scheme == "https") && pu.Host != "" {
			transport.Proxy = http.ProxyURL(pu)
			// The dialer connects to the proxy host; allow that host even
			// when it is on a private management network. Target host/IP
			// validation still runs before every request and redirect.
			if ph := pu.Hostname(); ph != "" {
				p.trusted = append(p.trusted, strings.ToLower(ph))
			}
		}
	}
	transport.DisableCompression = true
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 4
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 10 * time.Second
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		cfg := transport.TLSClientConfig.Clone()
		cfg.InsecureSkipVerify = false
		if cfg.MinVersion == 0 {
			cfg.MinVersion = tls.VersionTLS12
		}
		transport.TLSClientConfig = cfg
	}
	transport.DialContext = p.dialContext
	// Remove any injected TLS dial hooks so every connection goes through
	// the SSRF-safe dialer above.
	transport.DialTLS = nil
	transport.DialTLSContext = nil
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return client
}

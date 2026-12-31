package github

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

// ClientOptions configures a market Client.
type ClientOptions struct {
	// CacheDir stores the last successfully verified index and fetched
	// records for offline use. Empty disables caching.
	CacheDir string
}

// Client fetches and verifies a single GitHub market source.
type Client struct {
	src       Source
	dl        *proxy.Downloader
	cacheDir  string
	pub       ed25519.PublicKey
	hasPub    bool
	fromCache atomic.Bool
}

// NewClient validates src and builds a client. If dl is nil a default
// direct-download downloader with sensible limits is used. When src.PublicKey
// is present it is parsed and used as the only trusted verification key.
func NewClient(src Source, dl *proxy.Downloader, opts ClientOptions) (*Client, error) {
	if err := src.Validate(); err != nil {
		return nil, err
	}
	if dl == nil {
		dl = proxy.NewDownloader(proxy.Config{
			MaxConcurrent:       2,
			TimeoutSeconds:      60,
			MaxRedirects:        DefaultMaxRedirects,
			MaxPackageBytes:     512 << 20,
			AllowDirectFallback: true,
		}, proxy.DownloaderOptions{})
	}
	c := &Client{src: src, dl: dl, cacheDir: opts.CacheDir}
	if src.PublicKey != "" {
		pub, err := signature.ParsePublicKey(src.PublicKey)
		if err != nil {
			return nil, errs.Invalid("source public_key: %v", err)
		}
		c.pub = pub
		c.hasPub = true
	}
	return c, nil
}

// DefaultMaxRedirects mirrors the downloader default for documentation.
const DefaultMaxRedirects = 5

// Source returns the client's source configuration.
func (c *Client) Source() Source { return c.src }

// LastIndexFromCache reports whether the most recent FetchIndex returned the
// cached offline copy.
func (c *Client) LastIndexFromCache() bool { return c.fromCache.Load() }

// RefreshInterval returns the effective allowed refresh interval.
func (c *Client) RefreshInterval() time.Duration {
	m := c.src.RefreshIntervalMinutes
	if m <= 0 {
		m = DefaultRefreshIntervalMinutes
	}
	return time.Duration(m) * time.Minute
}

// IndexSignatureURL derives the index signature URL for src.
func IndexSignatureURL(src Source) (string, error) {
	return RawURL(src, IndexSignaturePath(src.IndexPath))
}

// RecordSignatureURL derives the plugin record signature URL for a version.
func RecordSignatureURL(src Source, pluginID, version string) (string, error) {
	p, err := RecordSignaturePath(pluginID, version)
	if err != nil {
		return "", err
	}
	return RawURL(src, p)
}

func (c *Client) reqHeaders() map[string]string {
	if c.src.Token == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + c.src.Token}
}

func (c *Client) fetchSmall(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if !c.src.Enabled {
		return nil, errs.New(errs.InvalidArgument, "market source is disabled")
	}
	var buf bytes.Buffer
	if _, err := c.dl.DownloadWithHeaders(ctx, rawURL, &buf, limit, c.reqHeaders()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// FetchBytes downloads a small metadata file (index/record/categories) from
// the source repository at path, bounded by limit bytes.
func (c *Client) FetchBytes(ctx context.Context, path string, limit int64) ([]byte, error) {
	if err := validateRelativePath(path); err != nil {
		return nil, errs.Invalid("path: %v", err)
	}
	u, err := RawURL(c.src, path)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > MaxIndexBytes {
		limit = MaxIndexBytes
	}
	return c.fetchSmall(ctx, u, limit)
}

// FetchIndex fetches, verifies and parses the market index. On a transport
// failure it falls back to the last successfully verified cached copy; a
// signature failure never falls back.
func (c *Client) FetchIndex(ctx context.Context) (*Index, error) {
	idx, raw, sig, err := c.fetchIndexVerified(ctx)
	if err == nil {
		c.fromCache.Store(false)
		c.writeIndexCache(raw, sig)
		return idx, nil
	}
	if c.cacheDir != "" && isFetchFailure(err) {
		cached, cerr := c.readCachedIndex()
		if cerr == nil {
			c.fromCache.Store(true)
			return cached, nil
		}
		// A cached copy with a bad signature is a security failure, not just
		// a stale cache; surface it instead of the transport error.
		var ce *errs.Error
		if errors.As(cerr, &ce) && ce.Code == errs.PluginSignatureInvalid {
			return nil, cerr
		}
	}
	return nil, err
}

func (c *Client) fetchIndexVerified(ctx context.Context) (*Index, []byte, []byte, error) {
	indexURL, err := RawURL(c.src, c.src.IndexPath)
	if err != nil {
		return nil, nil, nil, err
	}
	sigURL, err := IndexSignatureURL(c.src)
	if err != nil {
		return nil, nil, nil, err
	}
	raw, err := c.fetchSmall(ctx, indexURL, MaxIndexBytes)
	if err != nil {
		return nil, nil, nil, err
	}
	sig, err := c.fetchSignatureBytes(ctx, sigURL)
	if err != nil {
		return nil, nil, nil, err
	}
	idx, err := ParseIndex(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := c.verifyCanonical(raw, sig); err != nil {
		// Prefix proxies may cache index.json and its signature at slightly
		// different times during a publish window, producing a mismatched
		// pair. Retry once with a cache-busting query string before reporting
		// a signature failure.
		raw2, rerr := c.fetchSmall(ctx, cacheBustURL(indexURL), MaxIndexBytes)
		sig2, serr := c.fetchSignatureBytes(ctx, cacheBustURL(sigURL))
		if rerr == nil && serr == nil {
			if idx2, perr := ParseIndex(raw2); perr == nil {
				if verr := c.verifyCanonical(raw2, sig2); verr == nil {
					return idx2, raw2, sig2, nil
				}
			}
		}
		return nil, nil, nil, err
	}
	return idx, raw, sig, nil
}

func cacheBustURL(u string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "nexpanel_ts=" + strconv.FormatInt(time.Now().UnixNano(), 10)
}

// FetchIndexSignature fetches and decodes the index signature file.
func (c *Client) FetchIndexSignature(ctx context.Context) ([]byte, error) {
	u, err := IndexSignatureURL(c.src)
	if err != nil {
		return nil, err
	}
	return c.fetchSignatureBytes(ctx, u)
}

// VerifyIndexSignature verifies raw index JSON against the source's derived
// index signature and trusted key.
func (c *Client) VerifyIndexSignature(ctx context.Context, raw []byte) error {
	sig, err := c.FetchIndexSignature(ctx)
	if err != nil {
		return err
	}
	return c.verifyCanonical(raw, sig)
}

func (c *Client) verifyCanonical(raw, sig []byte) error {
	if !c.hasPub {
		return errs.New(errs.PluginSignatureInvalid, "market source has no trusted public key")
	}
	canonical, err := signature.CanonicalJSON(raw)
	if err != nil {
		return errs.New(errs.InvalidArgument, "metadata is not valid JSON: "+err.Error())
	}
	if !signature.Verify(canonical, sig, c.pub) {
		return errs.New(errs.PluginSignatureInvalid, "market metadata signature verification failed")
	}
	return nil
}

func (c *Client) fetchSignatureBytes(ctx context.Context, rawURL string) ([]byte, error) {
	raw, err := c.fetchSmall(ctx, rawURL, MaxSignatureBytes)
	if err != nil {
		return nil, err
	}
	return signature.DecodeSignature(string(raw))
}

// FetchSignature downloads and decodes a base64 Ed25519 signature file.
func (c *Client) FetchSignature(ctx context.Context, rawURL string) ([]byte, error) {
	if err := validateHTTPSURL(rawURL); err != nil {
		return nil, errs.Invalid("signature_url: %v", err)
	}
	return c.fetchSignatureBytes(ctx, rawURL)
}

// FetchRecord fetches and validates a plugin record at repository path. On a
// transport failure the cached copy is used when available.
func (c *Client) FetchRecord(ctx context.Context, path string) (*Record, error) {
	if err := validateRelativePath(path); err != nil {
		return nil, errs.Invalid("record path: %v", err)
	}
	u, err := RawURL(c.src, path)
	if err != nil {
		return nil, err
	}
	raw, err := c.fetchSmall(ctx, u, MaxRecordBytes)
	if err == nil {
		rec, perr := ParseRecord(raw)
		if perr != nil {
			return nil, perr
		}
		c.writeRecordCache(path, raw)
		return rec, nil
	}
	if c.cacheDir != "" && isFetchFailure(err) {
		if cached, cerr := os.ReadFile(c.recordCachePath(path)); cerr == nil {
			if rec, perr := ParseRecord(cached); perr == nil {
				return rec, nil
			}
		}
	}
	return nil, err
}

// FetchRecordSignature fetches and decodes the signature for a plugin record
// version from its derived path.
func (c *Client) FetchRecordSignature(ctx context.Context, pluginID, version string) ([]byte, error) {
	u, err := RecordSignatureURL(c.src, pluginID, version)
	if err != nil {
		return nil, err
	}
	return c.fetchSignatureBytes(ctx, u)
}

// VerifyRecordSignature verifies raw record JSON against the signature at
// the version's derived signature path. Per the market layout the signature
// signs the canonical JSON of the parsed record.
func (c *Client) VerifyRecordSignature(ctx context.Context, raw []byte, pluginID, version string) (*Record, error) {
	rec, err := ParseRecord(raw)
	if err != nil {
		return nil, err
	}
	sig, err := c.FetchRecordSignature(ctx, pluginID, version)
	if err != nil {
		return nil, err
	}
	if err := c.verifyCanonical(raw, sig); err != nil {
		return nil, err
	}
	return rec, nil
}

// CheckVersionTrust rejects record versions whose key_id does not match the
// source's configured trust_key_id.
func (c *Client) CheckVersionTrust(v RecordVersion) error {
	if c.src.TrustKeyID == "" {
		return errs.New(errs.PluginSignatureInvalid, "market source has no trust_key_id")
	}
	if v.KeyID != c.src.TrustKeyID {
		return errs.New(errs.PluginSignatureInvalid, "record version key_id does not match the trusted source key")
	}
	return nil
}

// FetchArtifact downloads a package artifact into dest through the proxy
// chain and returns the streaming checksum result. limit <= 0 uses the
// downloader's configured maximum.
func (c *Client) FetchArtifact(ctx context.Context, rawURL string, dest io.Writer, limit int64) (proxy.Result, error) {
	if err := validateHTTPSURL(rawURL); err != nil {
		return proxy.Result{}, errs.Invalid("archive_url: %v", err)
	}
	if !c.src.Enabled {
		return proxy.Result{}, errs.New(errs.InvalidArgument, "market source is disabled")
	}
	return c.dl.DownloadWithHeaders(ctx, rawURL, dest, limit, c.reqHeaders())
}

// Downloader exposes the underlying downloader for callers that need direct
// access for related assets.
func (c *Client) Downloader() *proxy.Downloader { return c.dl }

func isFetchFailure(err error) bool {
	var e *errs.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case errs.DownloadFailed, errs.TaskCancelled, errs.TaskTimeout, errs.RequestTooLarge:
		return true
	}
	return false
}

func (c *Client) indexCachePath() string { return filepath.Join(c.cacheDir, "index.json") }
func (c *Client) indexSigCachePath() string {
	return filepath.Join(c.cacheDir, "index.json.sig")
}

func (c *Client) recordCachePath(path string) string {
	return filepath.Join(c.cacheDir, "records", filepath.FromSlash(path))
}

func (c *Client) writeIndexCache(raw, sig []byte) {
	if c.cacheDir == "" {
		return
	}
	if err := os.MkdirAll(c.cacheDir, 0o700); err != nil {
		return
	}
	if err := writeFileAtomic(c.indexCachePath(), raw); err != nil {
		return
	}
	_ = signature.WriteSig(c.indexSigCachePath(), sig)
}

func (c *Client) writeRecordCache(path string, raw []byte) {
	if c.cacheDir == "" {
		return
	}
	target := c.recordCachePath(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return
	}
	_ = writeFileAtomic(target, raw)
}

func (c *Client) readCachedIndex() (*Index, error) {
	raw, err := os.ReadFile(c.indexCachePath())
	if err != nil {
		return nil, err
	}
	sig, err := signature.ReadSig(c.indexSigCachePath())
	if err != nil {
		return nil, err
	}
	idx, err := ParseIndex(raw)
	if err != nil {
		return nil, err
	}
	if err := c.verifyCanonical(raw, sig); err != nil {
		return nil, err
	}
	return idx, nil
}

// writeFileAtomic writes data via a temporary file, fsync and rename.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(name)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

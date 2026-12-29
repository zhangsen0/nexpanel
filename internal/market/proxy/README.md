# market/proxy

Explicit HTTPS download manager with proxy-prefix fallback, SSRF protection,
redirect revalidation and streaming SHA-256.

## API

- `NewDownloader(cfg Config, opts DownloaderOptions) *Downloader`
- `BuildCandidates(originalURL string, cfg Config) ([]Candidate, error)`
- `ValidateURL(ctx, raw string, opts DownloaderOptions) (*url.URL, error)` and
  `(*Downloader).ValidateURL`
- `(*Downloader).Download(ctx, url string, dest io.Writer, limit int64) (Result, error)`
- `Request{URL, Dest, Limit, Headers}` and
  `(*Downloader).DownloadRequest(ctx, Request)`
- `(*Downloader).DownloadWithHeaders(ctx, url, dest, limit, headers)` for
  private repository tokens (Authorization/Cookie stripped across origins)
- `Result{RequestedURL, FinalURL, CandidateURL, ProxyID, Direct, Bytes,
  SHA256, ContentType, StatusCode, Attempts}`

`Config` fields: `MaxConcurrent` (default 1), `TimeoutSeconds` (180),
`MaxRedirects` (5), `MaxPackageBytes` (512 MiB), `AllowDirectFallback`,
`Proxies[]{ID, Prefix, Enabled, Priority}`.

`DownloaderOptions`: `AllowedHosts`, `TrustedHosts`, injectable `HTTPClient`,
injectable `Resolver` (implements `LookupIPAddr`).

## Candidate rules

Enabled proxies are sorted by ascending `Priority` (stable). An empty prefix
is an explicit direct candidate. `candidate = prefix + original_url`, prefix
used verbatim. A prefix the URL already starts with is skipped. If
`AllowDirectFallback` is set the original URL is appended last unless already
a candidate.

## Security rules

- Only HTTPS; no userinfo, opaque URLs or port 0.
- Every hop (including redirects) is validated: scheme, host allowlist
  (`AllowedHosts`, wildcard `*.example.com`, empty = public hosts only),
  DNS resolution rejecting loopback, RFC1918/ULA, link-local, CGNAT
  (100.64/10), cloud metadata, multicast, unspecified, documentation,
  benchmarking and future/reserved ranges. `TrustedHosts` explicitly bypass
  the IP restriction (HTTPS still required).
- The dialer resolves and validates the destination immediately before
  connecting to prevent DNS rebinding; the injected transport is cloned,
  `Proxy` forced to nil (environment proxies ignored), certificate
  verification forced on and minimum TLS 1.2.
- Redirects followed manually with a maximum count; `Authorization`, `Cookie`
  and `Proxy-Authorization` are stripped on any host or port change and never
  restored later in the chain.
- Response size bounded by `limit` (clamped to `MaxPackageBytes`); streaming
  through SHA-256, no `ReadAll`. `Accept-Encoding: identity` avoids
  transparent decompression changing the hashed bytes.
- Candidate retries reset `*bytes.Buffer` and `*os.File` writers; other
  writers that already received bytes cannot be retried and fail loudly.

Error codes: `DOWNLOAD_FAILED` (network/HTTP/redirect/SSRF), `REQUEST_TOO_LARGE`,
`INVALID_ARGUMENT` (URL/candidate construction), `TASK_CANCELLED`.

## Tests

`go test ./internal/market/proxy/` uses `httptest.NewTLSServer` with its
client certificate pool injected (never `InsecureSkipVerify`), fake resolvers
and proxy servers: URL/IP policy, allowlist/trust, candidate ordering and
deduplication, success/checksum, size limits, non-2xx, redirect
scheme/private/metadata/loop rejection, Authorization stripping and same-host
preservation, proxy fallback and direct fallback, partial-write retry reset,
TLS verification failure, environment proxy ignore, and concurrency limit.

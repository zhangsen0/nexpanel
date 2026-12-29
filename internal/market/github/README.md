# market/github

GitHub-backed plugin market source: repository URL resolution, static market
index/record schemas, signature verification, caching and version selection.

## API

- `RawURL(src Source, path string) (string, error)` derives
  `https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>` from a
  GitHub repo URL or raw base URL. `ValidateRef` enforces git ref rules;
  paths reject traversal/backslash/drive/URL-special characters.
- `IndexSignaturePath`, `RecordSignaturePath(pluginID, version)`.
- `ParseIndex`, `ParseRecord`, `(*Index).Validate`, `(*Record).Validate`
  strictly decode JSON (unknown fields rejected) and validate schema,
  SemVer, channels, platforms, HTTPS artifact/signature URLs, lowercase
  SHA-256, positive sizes and key ids.
- `NewClient(src, downloader, ClientOptions{CacheDir})`
  - `FetchIndex(ctx)` fetches index + derived `.sig`, verifies canonical
    JSON with `src.PublicKey`, caches verified bytes, falls back to cache on
    transport failure. A bad signature never falls back and is surfaced.
  - `FetchRecord(ctx, path)` fetches/validates/caches a record with offline
    fallback.
  - `VerifyIndexSignature`, `VerifyRecordSignature`, `FetchSignature`,
    `FetchBytes`, `FetchRecordSignature`.
  - `FetchArtifact(ctx, url, dest, limit)` streams through the proxy chain.
  - `CheckVersionTrust(v)` matches `key_id` against `trust_key_id`.
  - `LastIndexFromCache()`, `RefreshInterval()`.
- `ResolveVersion(record, ResolveOptions{CoreVersion, Platform, Channel, Version})`:
  pinned version exact match; channel stable/beta filter; otherwise stable
  is preferred over newer beta; highest SemVer in the chosen channel; platform
  and `min_core_version` compatibility enforced via shared SemVer comparison.
  `VersionCompatible` is exported.
- `Source` fields: `ID, RepoURL, Ref, IndexPath, Enabled, TrustKeyID,
  PublicKey, RefreshIntervalMinutes, Token` (`Token` never serialized).
  Token is sent as `Authorization: Bearer` for metadata/artifact requests
  and stripped on cross-origin redirects by the downloader.

Offline cache layout: `<cache>/index.json`, `<cache>/index.json.sig`,
`<cache>/records/<record path>`.

## Tests

`go test ./internal/market/github/` covers URL derivation and ref/path
validation, index/record parsing and schema failures, source validation,
version selection matrix, direct canonical verification and signature
failures, offline cache fallback (including tampered cache), and a networked
end-to-end test through an injected TLS server/trusted root and configured
proxy prefix covering fetch/verify/cache/artifact and token headers.

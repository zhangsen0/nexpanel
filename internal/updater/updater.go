package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
)

// AuditEvent is delivered to the AuditSink for update lifecycle actions.
type AuditEvent struct {
	Time    time.Time `json:"time"`
	Action  string    `json:"action"`
	Version string    `json:"version,omitempty"`
	OK      bool      `json:"ok"`
	Message string    `json:"message,omitempty"`
}

// AuditSink receives update audit events. Implementations must not block.
type AuditSink interface {
	Record(ctx context.Context, event AuditEvent)
}

// AuditFunc adapts a function to AuditSink.
type AuditFunc func(ctx context.Context, event AuditEvent)

// Record calls f when non-nil.
func (f AuditFunc) Record(ctx context.Context, event AuditEvent) {
	if f != nil {
		f(ctx, event)
	}
}

type noopAudit struct{}

func (noopAudit) Record(context.Context, AuditEvent) {}

// Options configures an Updater.
type Options struct {
	// RootDir is the data directory; staging defaults to
	// RootDir/updates/staging and rollback to RootDir/updates/rollback.
	RootDir string
	// StagingDir and RollbackDir override the derived directories.
	StagingDir  string
	RollbackDir string
	// BinaryPath is the installed panel binary; empty uses os.Executable().
	BinaryPath string
	// StateStore persists Installation state; empty uses an in-memory store.
	StateStore StateStore
	// Audit receives lifecycle events; empty discards them.
	Audit AuditSink
	// Downloader performs all network fetches through the proxy chain.
	Downloader *proxy.Downloader
	// TrustedKeys maps update signing key ids to Ed25519 public keys.
	// Download and Apply verify artifact signatures against this map.
	TrustedKeys map[string]ed25519.PublicKey
	// SelfTestTimeout bounds the staged binary's --self-test invocation
	// (default 30s).
	SelfTestTimeout time.Duration
}

// Updater performs check, download, apply and rollback operations for one
// installation. Only one mutating operation (apply/rollback) may run at a
// time; concurrent attempts return CONFLICT.
type Updater struct {
	stagingDir      string
	rollbackDir     string
	binaryPath      string
	store           StateStore
	audit           AuditSink
	dl              atomic.Pointer[proxy.Downloader]
	trustedKeys     map[string]ed25519.PublicKey
	selfTestTimeout time.Duration
	mu              sync.Mutex
}

// NewUpdater validates options and constructs an Updater.
func NewUpdater(opts Options) (*Updater, error) {
	staging := opts.StagingDir
	if staging == "" {
		if opts.RootDir == "" {
			return nil, errs.Invalid("updater requires RootDir or an explicit StagingDir")
		}
		staging = filepath.Join(opts.RootDir, "updates", "staging")
	}
	rollback := opts.RollbackDir
	if rollback == "" {
		if opts.RootDir == "" {
			return nil, errs.Invalid("updater requires RootDir or an explicit RollbackDir")
		}
		rollback = filepath.Join(opts.RootDir, "updates", "rollback")
	}
	binary := opts.BinaryPath
	if binary == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, errs.New(errs.UpdateFailed, "cannot determine current executable: "+err.Error())
		}
		binary = exe
	}
	absBin, err := filepath.Abs(binary)
	if err != nil {
		return nil, errs.Invalid("invalid binary path")
	}
	if resolved, err := filepath.EvalSymlinks(absBin); err == nil {
		absBin = resolved
	}
	absStaging, err := filepath.Abs(staging)
	if err != nil {
		return nil, errs.Invalid("invalid staging directory")
	}
	absRollback, err := filepath.Abs(rollback)
	if err != nil {
		return nil, errs.Invalid("invalid rollback directory")
	}
	u := &Updater{
		stagingDir:      absStaging,
		rollbackDir:     absRollback,
		binaryPath:      absBin,
		store:           opts.StateStore,
		audit:           opts.Audit,
		selfTestTimeout: opts.SelfTestTimeout,
	}
	u.dl.Store(opts.Downloader)
	if u.store == nil {
		u.store = NewMemoryStateStore()
	}
	if u.audit == nil {
		u.audit = noopAudit{}
	}
	if u.selfTestTimeout <= 0 {
		u.selfTestTimeout = 30 * time.Second
	}
	if len(opts.TrustedKeys) > 0 {
		u.trustedKeys = make(map[string]ed25519.PublicKey, len(opts.TrustedKeys))
		for id, pub := range opts.TrustedKeys {
			u.trustedKeys[id] = append(ed25519.PublicKey(nil), pub...)
		}
	}
	return u, nil
}

// BinaryPath returns the installed binary path this updater manages.
func (u *Updater) BinaryPath() string { return u.binaryPath }

// StagingDir returns the staging directory.
func (u *Updater) StagingDir() string { return u.stagingDir }

// RollbackDir returns the rollback directory.
func (u *Updater) RollbackDir() string { return u.rollbackDir }

func (u *Updater) auditEvent(ctx context.Context, action, version string, err error, msg string) {
	ev := AuditEvent{Time: time.Now().UTC(), Action: action, Version: version, OK: err == nil}
	if err != nil {
		ev.Message = err.Error()
	} else {
		ev.Message = msg
	}
	u.audit.Record(ctx, ev)
}

// FetchText retrieves optional auxiliary text (for example release notes)
// using the same direct-first fetch path as update metadata.
func (u *Updater) FetchText(ctx context.Context, rawURL string, limit int64) (string, error) {
	b, err := u.fetchBytes(ctx, rawURL, limit, "")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// SetDownloader hot-swaps the downloader used for metadata and artifacts.
func (u *Updater) SetDownloader(dl *proxy.Downloader) {
	u.dl.Store(dl)
}

func (u *Updater) downloader() *proxy.Downloader { return u.dl.Load() }

func (u *Updater) fetchBytes(ctx context.Context, rawURL string, limit int64, token string) ([]byte, error) {
	var headers map[string]string
	if token != "" {
		headers = map[string]string{"Authorization": "Bearer " + token}
	}
	rawMeta := strings.HasPrefix(rawURL, "https://raw.githubusercontent.com/")
	downloadURL := rawURL
	if rawMeta {
		// Add a per-request nonce before going through the configured proxy.
		// gh-proxy/CDN caches keyed by the full URL then treat every check as a
		// MISS, so stable.json, its signature and notes are never paired from
		// different edge versions.
		if u, err := url.Parse(rawURL); err == nil {
			q := u.Query()
			q.Set("_np", strconv.FormatInt(time.Now().UnixNano(), 10))
			u.RawQuery = q.Encode()
			downloadURL = u.String()
		}
	}
	// Prefer the configured downloader/proxy: in many networks direct access
	// to raw.githubusercontent.com is blocked or times out. Fall back to a
	// direct attempt if the proxy is unavailable.
	dl := u.downloader()
	if dl != nil {
		var buf bytes.Buffer
		if _, err := dl.DownloadWithHeaders(ctx, downloadURL, &buf, limit, headers); err == nil {
			return buf.Bytes(), nil
		} else if !rawMeta {
			return nil, err
		}
	}
	if rawMeta {
		if b, ok := directFetchBytes(ctx, rawURL, limit, headers); ok {
			return b, nil
		}
	}
	if u.downloader() == nil {
		return nil, errs.New(errs.DownloadFailed, "update downloader is not configured")
	}
	return nil, errs.New(errs.DownloadFailed, "update metadata download failed")
}

func directFetchBytes(ctx context.Context, rawURL string, limit int64, headers map[string]string) ([]byte, bool) {
	if limit <= 0 {
		return nil, false
	}
	// Use an explicit transport with no environment proxy and a unique query
	// nonce per attempt so a cached edge copy of stable.json can never be
	// paired with a newer/older .sig from another edge.
	transport := &http.Transport{Proxy: nil}
	client := &http.Client{Timeout: 8 * time.Second, Transport: transport}
	for attempt := 0; attempt < 2; attempt++ {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, false
		}
		q := u.Query()
		q.Set("_np", strconv.FormatInt(time.Now().UnixNano(), 10))
		u.RawQuery = q.Encode()
		reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
		if err != nil {
			cancel()
			return nil, false
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("Pragma", "no-cache")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		cancel()
		if rerr == nil && resp.StatusCode == http.StatusOK && int64(len(data)) <= limit {
			return data, true
		}
	}
	return nil, false
}

func (u *Updater) signerKey(keys map[string]ed25519.PublicKey, id string) (ed25519.PublicKey, error) {
	if id != "" {
		pub, ok := keys[id]
		if !ok || len(pub) != ed25519.PublicKeySize {
			return nil, errs.New(errs.PluginSignatureInvalid, fmt.Sprintf("unknown update signing key %q", id))
		}
		return pub, nil
	}
	if len(keys) == 1 {
		for _, pub := range keys {
			if len(pub) != ed25519.PublicKeySize {
				return nil, errs.New(errs.PluginSignatureInvalid, "invalid update signing key")
			}
			return pub, nil
		}
	}
	return nil, errs.New(errs.PluginSignatureInvalid, "update signing key is not configured")
}

// Check fetches and verifies signed update metadata, checks the version and
// upgrade path, and selects the artifact for platform. trustedKeys maps key
// ids to Ed25519 public keys; source.TrustKeyID selects the metadata key.
func (u *Updater) Check(ctx context.Context, source Source, currentVersion, platform string, trustedKeys map[string]ed25519.PublicKey) (*CheckResult, error) {
	if u.downloader() == nil {
		return nil, errs.New(errs.DownloadFailed, "update downloader is not configured")
	}
	if err := source.Validate(); err != nil {
		return nil, err
	}
	if !semverRe.MatchString(currentVersion) {
		return nil, errs.Invalid("current version %q is not SemVer", currentVersion)
	}
	raw, err := u.fetchBytes(ctx, source.URL, MaxMetadataBytes, source.Token)
	if err != nil {
		u.auditEvent(ctx, ActionCheck, "", err, "")
		return nil, err
	}
	sigURL := source.SignatureURL
	if sigURL == "" {
		sigURL = source.URL + ".sig"
	}
	sigRaw, err := u.fetchBytes(ctx, sigURL, MaxSignatureBytes, source.Token)
	if err != nil {
		u.auditEvent(ctx, ActionCheck, "", err, "")
		return nil, err
	}
	sig, err := signature.DecodeSignature(string(sigRaw))
	if err != nil {
		e := errs.New(errs.PluginSignatureInvalid, "update metadata signature encoding is invalid")
		u.auditEvent(ctx, ActionCheck, "", e, "")
		return nil, e
	}
	pub, err := u.signerKey(trustedKeys, source.TrustKeyID)
	if err != nil {
		u.auditEvent(ctx, ActionCheck, "", err, "")
		return nil, err
	}
	if err := VerifyMetadataSignature(raw, sig, pub); err != nil {
		u.auditEvent(ctx, ActionCheck, "", err, "")
		return nil, err
	}
	meta, err := ParseMetadata(raw)
	if err != nil {
		u.auditEvent(ctx, ActionCheck, "", err, "")
		return nil, err
	}
	if meta.Channel != source.EffectiveChannel() {
		e := errs.New(errs.UpdateFailed, fmt.Sprintf("metadata channel %q is not accepted by source channel %q", meta.Channel, source.EffectiveChannel()))
		u.auditEvent(ctx, ActionCheck, meta.Version, e, "")
		return nil, e
	}
	if CompareVersions(currentVersion, meta.MinSupportedVersion) < 0 {
		e := errs.New(errs.UpdateFailed, fmt.Sprintf("current version %s is below the minimum supported version %s", currentVersion, meta.MinSupportedVersion))
		u.auditEvent(ctx, ActionCheck, meta.Version, e, "")
		return nil, e
	}
	result := &CheckResult{Metadata: meta, CurrentVersion: currentVersion}
	if CompareVersions(meta.Version, currentVersion) <= 0 {
		u.auditEvent(ctx, ActionCheck, meta.Version, nil, "no update available")
		return result, nil
	}
	parts := strings.Split(platform, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		e := errs.Invalid("platform must be os/arch")
		u.auditEvent(ctx, ActionCheck, meta.Version, e, "")
		return nil, e
	}
	var selected *Artifact
	for i := range meta.Artifacts {
		a := &meta.Artifacts[i]
		if a.OS == parts[0] && a.Arch == parts[1] {
			cp := *a
			selected = &cp
			break
		}
	}
	if selected == nil {
		e := errs.New(errs.NotFound, fmt.Sprintf("no update artifact for platform %s", platform))
		u.auditEvent(ctx, ActionCheck, meta.Version, e, "")
		return nil, e
	}
	artifactPub, err := u.signerKey(trustedKeys, selected.KeyID)
	if err != nil {
		u.auditEvent(ctx, ActionCheck, meta.Version, err, "")
		return nil, err
	}
	if err := VerifyArtifactSignature(meta, *selected, artifactPub); err != nil {
		u.auditEvent(ctx, ActionCheck, meta.Version, err, "")
		return nil, err
	}
	result.Artifact = selected
	result.UpdateAvailable = true
	u.auditEvent(ctx, ActionCheck, meta.Version, nil, "update available")
	return result, nil
}

// lockMutations attempts the exclusive update mutex. A concurrent apply or
// rollback returns CONFLICT.
func (u *Updater) lockMutations() error {
	if !u.mu.TryLock() {
		return errs.New(errs.Conflict, "an update operation is already in progress")
	}
	return nil
}

// SyncState ensures the persisted installation state matches the currently
// running binary version. Fresh installs (or binaries replaced by an external
// installer) have no or stale state; without this, Apply refuses to run with
// "current installation version is unknown".
func (u *Updater) SyncState(currentVersion string) error {
	if !semverRe.MatchString(currentVersion) {
		return errs.Invalid("current version is not SemVer")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	inst, err := u.loadState()
	if err != nil {
		return err
	}
	if inst.CurrentVersion == currentVersion {
		return nil
	}
	inst.CurrentVersion = currentVersion
	inst.UpdatedAt = nowUTC()
	return u.store.Save(inst)
}

func (u *Updater) loadState() (*Installation, error) {
	inst, err := u.store.Load()
	if err != nil {
		return nil, err
	}
	if inst == nil {
		inst = &Installation{SchemaVersion: SchemaVersion}
	}
	inst.normalize()
	if inst.CurrentVersion != "" && !semverRe.MatchString(inst.CurrentVersion) {
		return nil, errs.New(errs.StorageCorrupted, "installation state has an invalid current version")
	}
	return inst, nil
}

func isSignatureError(err error) bool {
	var e *errs.Error
	return errors.As(err, &e) && e.Code == errs.PluginSignatureInvalid
}

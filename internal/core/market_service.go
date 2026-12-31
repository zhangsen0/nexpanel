package core

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/capability"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/logging"
	"github.com/zhangsen0/nexpanel/internal/market/archive"
	"github.com/zhangsen0/nexpanel/internal/market/github"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
	"github.com/zhangsen0/nexpanel/internal/plugin/manager"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/verifier"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

const marketSourcesNS = "core.market.sources"

// MarketService owns market source configuration, signatures, index/record
// caching and the plugin download/install transaction.
type MarketService struct {
	cfg         config.Config
	st          *storage.Store
	plugins     *manager.Manager
	log         *logging.Logger
	dl          *proxy.Downloader
	coreVersion string
	platform    string
	now         func() time.Time

	mu      sync.RWMutex
	sources map[string]*sourceState
}

type sourceState struct {
	Src         github.Source
	Client      *github.Client
	Pub         ed25519.PublicKey
	Index       *github.Index
	Records     map[string]*github.Record
	RefreshedAt time.Time
	LastError   string
	FromCache   bool
}

// SourceView is the safe API projection of a market source.
type SourceView struct {
	ID                     string     `json:"id"`
	RepoURL                string     `json:"repo_url"`
	Ref                    string     `json:"ref"`
	IndexPath              string     `json:"index_path"`
	Enabled                bool       `json:"enabled"`
	TrustKeyID             string     `json:"trust_key_id"`
	PublicKey              string     `json:"public_key,omitempty"`
	RefreshIntervalMinutes int        `json:"refresh_interval_minutes,omitempty"`
	LastRefresh            *time.Time `json:"last_refresh,omitempty"`
	UpdatedAt              *time.Time `json:"updated_at,omitempty"`
	LastError              string     `json:"last_error,omitempty"`
	Cached                 bool       `json:"cached"`
	Official               bool       `json:"official"`
	Status                 string     `json:"status"`
	TrustFingerprint       string     `json:"trust_fingerprint,omitempty"`
}

// MarketVersionView is one installable version in a plugin record.
type MarketVersionView struct {
	Version        string   `json:"version"`
	Channel        string   `json:"channel"`
	MinCoreVersion string   `json:"min_core_version"`
	Platforms      []string `json:"platforms"`
	SizeBytes      int64    `json:"size_bytes"`
	SHA256         string   `json:"sha256"`
	ArchiveURL     string   `json:"archive_url"`
	SignatureURL   string   `json:"signature_url"`
	KeyID          string   `json:"key_id"`
	Compatible     bool     `json:"compatible"`
	Installed      bool     `json:"installed"`
}

// MarketPluginView is one plugin in the merged market listing.
type MarketPluginView struct {
	SourceID          string              `json:"source_id"`
	SourceName        string              `json:"source_name"`
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	Category          string              `json:"category"`
	Description       string              `json:"description"`
	Author            string              `json:"author"`
	Repository        string              `json:"repository"`
	LatestStable      string              `json:"latest_stable,omitempty"`
	LatestBeta        string              `json:"latest_beta,omitempty"`
	Versions          []MarketVersionView `json:"versions"`
	Platforms         []string            `json:"platforms"`
	SizeBytes         int64               `json:"size_bytes"`
	Capabilities      []string            `json:"capabilities,omitempty"`
	Installed         bool                `json:"installed"`
	InstalledVersion  string              `json:"installed_version,omitempty"`
	SignatureVerified bool                `json:"signature_verified"`
	SourceCached      bool                `json:"source_cached"`
	SourceError       string              `json:"source_error,omitempty"`
}

type RefreshSourceResult struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Plugins int    `json:"plugins"`
	Cached  bool   `json:"cached"`
	Error   string `json:"error,omitempty"`
}

type RefreshResult struct {
	RefreshedAt time.Time             `json:"refreshed_at"`
	Sources     []RefreshSourceResult `json:"sources"`
}

// NewMarketService loads configured sources, seeds the official source on
// first run, and prepares the shared proxy-aware downloader.
func NewMarketService(cfg config.Config, st *storage.Store, plugins *manager.Manager, coreVersion, platform string, log *logging.Logger) (*MarketService, error) {
	dl := newProxyDownloader(cfg)
	s := &MarketService{
		cfg: cfg, st: st, plugins: plugins, log: log, dl: dl,
		coreVersion: coreVersion, platform: platform, now: time.Now,
		sources: map[string]*sourceState{},
	}
	if err := s.loadSources(); err != nil {
		return nil, err
	}
	return s, nil
}

func convertProxies(in []config.Proxy) []proxy.Proxy {
	out := make([]proxy.Proxy, 0, len(in))
	for _, p := range in {
		out = append(out, proxy.Proxy{
			ID: p.ID, Prefix: p.Prefix, Enabled: p.Enabled, Priority: p.Priority,
			Hosts: append([]string(nil), p.Hosts...), Username: p.Username, Password: p.Password,
		})
	}
	return out
}

// UpdateDownloadConfig rebuilds the shared downloader and all market clients
// after the administrator changes download proxy settings.
func (s *MarketService) UpdateDownloadConfig(cfg config.Download) {
	dl := newProxyDownloader(config.Config{Download: cfg})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Download = cfg
	s.dl = dl
	for id, st := range s.sources {
		client, err := github.NewClient(st.Src, dl, github.ClientOptions{CacheDir: s.sourceCacheDir(id)})
		if err != nil {
			s.logError("rebuild market client failed", "source_id", id, "error", err)
			continue
		}
		st.Client = client
	}
}

func (s *MarketService) sourceCacheDir(id string) string {
	return filepath.Join(s.cfg.DataDir, "market", id)
}

func (s *MarketService) logError(msg string, args ...any) {
	if s.log != nil {
		s.log.Error(msg, args...)
	}
}

func (s *MarketService) loadSources() error {
	items, err := s.st.List(marketSourcesNS, "")
	if err != nil {
		return err
	}
	if len(items) == 0 {
		if s.cfg.OfficialMarketRepo != "" {
			if _, e := s.addSourceLocked(github.Source{
				ID: "official", RepoURL: s.cfg.OfficialMarketRepo, Ref: s.cfg.OfficialMarketRef,
				IndexPath: "index.json", Enabled: true, TrustKeyID: s.cfg.OfficialTrustKeyID,
				PublicKey: s.cfg.OfficialPublicKey, RefreshIntervalMinutes: 360,
			}); e != nil {
				return e
			}
		}
		return nil
	}
	for _, it := range items {
		var src github.Source
		if err := json.Unmarshal(it.Value, &src); err != nil {
			return errs.New(errs.StorageCorrupted, "市场源配置损坏").WithPlatform(s.platform, it.Key)
		}
		if src.ID == "official" {
			if src.PublicKey == "" {
				src.PublicKey = s.cfg.OfficialPublicKey
			}
			if src.TrustKeyID == "" {
				src.TrustKeyID = s.cfg.OfficialTrustKeyID
			}
			// The official market is a platform-defined source. Follow the
			// binary's configured URL so an existing installation migrates
			// when the market repository location changes (for example when
			// static market metadata is merged with the plugin monorepo).
			changed := false
			if s.cfg.OfficialMarketRepo != "" && src.RepoURL != s.cfg.OfficialMarketRepo {
				src.RepoURL = s.cfg.OfficialMarketRepo
				changed = true
			}
			if s.cfg.OfficialMarketRef != "" && src.Ref != s.cfg.OfficialMarketRef {
				src.Ref = s.cfg.OfficialMarketRef
				changed = true
			}
			if changed {
				if err := s.st.Put(marketSourcesNS, src.ID, src); err != nil {
					return err
				}
			}
		}
		st, e := s.buildSource(src)
		if e != nil {
			s.logError("market source invalid", "source_id", src.ID, "error", e)
			continue
		}
		s.sources[src.ID] = st
	}
	return nil
}

func (s *MarketService) buildSource(src github.Source) (*sourceState, error) {
	if err := src.Validate(); err != nil {
		return nil, err
	}
	pub, err := signature.ParsePublicKey(src.PublicKey)
	if err != nil {
		return nil, errs.New(errs.PluginSignatureInvalid, "市场源缺少有效的受信任公钥")
	}
	client, err := github.NewClient(src, s.dl, github.ClientOptions{CacheDir: s.sourceCacheDir(src.ID)})
	if err != nil {
		return nil, err
	}
	return &sourceState{Src: src, Client: client, Pub: pub, Records: map[string]*github.Record{}}, nil
}

func (s *MarketService) addSourceLocked(src github.Source) (*sourceState, error) {
	if src.ID == "official" {
		src.TrustKeyID = firstNonEmpty(src.TrustKeyID, s.cfg.OfficialTrustKeyID)
		src.PublicKey = firstNonEmpty(src.PublicKey, s.cfg.OfficialPublicKey)
	}
	if src.IndexPath == "" {
		src.IndexPath = "index.json"
	}
	if src.Ref == "" {
		src.Ref = "main"
	}
	if src.RefreshIntervalMinutes == 0 {
		src.RefreshIntervalMinutes = 360
	}
	if src.ID == "" {
		return nil, errs.Invalid("市场源 ID 不能为空")
	}
	if _, exists := s.sources[src.ID]; exists {
		return nil, errs.New(errs.Conflict, "市场源 ID 已存在")
	}
	st, err := s.buildSource(src)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if err := s.st.Put(marketSourcesNS, src.ID, src); err != nil {
		return nil, errs.Wrap(err)
	}
	s.sources[src.ID] = st
	return st, nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func sourceStatus(st *sourceState) string {
	if st == nil {
		return "disabled"
	}
	if !st.Src.Enabled {
		return "disabled"
	}
	if st.LastError != "" {
		return "error"
	}
	if st.Index == nil {
		return "pending"
	}
	if st.FromCache {
		return "cached"
	}
	return "ok"
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	c := t
	return &c
}

// Sources returns all configured market sources, including last refresh state.
func (s *MarketService) Sources(ctx context.Context) (any, *errs.Error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SourceView, 0, len(s.sources))
	for _, st := range s.sources {
		out = append(out, SourceView{
			ID: st.Src.ID, RepoURL: st.Src.RepoURL, Ref: st.Src.Ref,
			IndexPath: st.Src.IndexPath, Enabled: st.Src.Enabled,
			TrustKeyID: st.Src.TrustKeyID, PublicKey: st.Src.PublicKey,
			RefreshIntervalMinutes: st.Src.RefreshIntervalMinutes,
			LastRefresh:            timePtr(st.RefreshedAt), UpdatedAt: timePtr(st.RefreshedAt), LastError: st.LastError,
			Cached: st.FromCache, Official: st.Src.ID == "official",
			Status: sourceStatus(st), TrustFingerprint: signature.KeyID(st.Pub),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Official != out[j].Official {
			return out[i].Official
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// AddSource adds a market source after validation. Trust on first use requires
// an explicit public key; the CLI/API caller is responsible for confirming its
// fingerprint with the administrator.
func (s *MarketService) AddSource(ctx context.Context, raw map[string]any) (any, *errs.Error) {
	// Accept the UI's trust_public_key alias and generate an id when omitted.
	if _, ok := raw["public_key"]; !ok {
		if v, ok := raw["trust_public_key"]; ok {
			raw["public_key"] = v
		}
	}
	delete(raw, "trust_public_key")
	if id, _ := raw["id"].(string); strings.TrimSpace(id) == "" {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err == nil {
			raw["id"] = "source-" + hex.EncodeToString(b)
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, errs.Invalid("市场源参数无效")
	}
	var src github.Source
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&src); err != nil {
		return nil, errs.Invalid("市场源参数无效: %s", err.Error())
	}
	if src.PublicKey == "" && src.TrustKeyID == s.cfg.OfficialTrustKeyID {
		src.PublicKey = s.cfg.OfficialPublicKey
	}
	if src.PublicKey == "" {
		return nil, errs.New(errs.PluginSignatureInvalid, "首次添加市场源必须提供受信任的 Ed25519 公钥")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, e := s.addSourceLocked(src)
	if e != nil {
		return nil, errs.Wrap(e)
	}
	return map[string]any{"id": st.Src.ID, "trust_key_id": st.Src.TrustKeyID, "public_key": st.Src.PublicKey}, nil
}

// RemoveSource removes a non-official source. Cached files remain on disk.
func (s *MarketService) RemoveSource(ctx context.Context, id string) (any, *errs.Error) {
	if id == "official" {
		return nil, errs.New(errs.Conflict, "官方市场源不可删除")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sources[id]; !ok {
		return nil, errs.New(errs.NotFound, "市场源不存在")
	}
	if err := s.st.Delete(marketSourcesNS, id); err != nil {
		return nil, errs.Wrap(err)
	}
	delete(s.sources, id)
	return map[string]any{"id": id, "removed": true}, nil
}

// Refresh refreshes one or all enabled sources. A refresh failure retains the
// previous index/records and reports the error per source.
func (s *MarketService) Refresh(ctx context.Context, sourceID string) (any, *errs.Error) {
	s.mu.RLock()
	ids := make([]string, 0, len(s.sources))
	if sourceID != "" {
		if _, ok := s.sources[sourceID]; !ok {
			s.mu.RUnlock()
			return nil, errs.New(errs.NotFound, "市场源不存在")
		}
		ids = append(ids, sourceID)
	} else {
		for id, st := range s.sources {
			if st.Src.Enabled {
				ids = append(ids, id)
			}
		}
	}
	s.mu.RUnlock()
	sort.Strings(ids)
	result := RefreshResult{RefreshedAt: s.now().UTC()}
	for _, id := range ids {
		r := s.refreshOne(ctx, id)
		result.Sources = append(result.Sources, r)
	}
	return result, nil
}

func (s *MarketService) refreshOne(ctx context.Context, id string) RefreshSourceResult {
	res := RefreshSourceResult{ID: id}
	s.mu.RLock()
	st := s.sources[id]
	s.mu.RUnlock()
	if st == nil {
		res.Error = "source not found"
		return res
	}
	idx, err := st.Client.FetchIndex(ctx)
	if err != nil {
		s.mu.Lock()
		st.LastError = err.Error()
		s.mu.Unlock()
		res.Error = err.Error()
		return res
	}
	res.Cached = st.Client.LastIndexFromCache()
	records := make(map[string]*github.Record, len(idx.Plugins))
	for _, p := range idx.Plugins {
		rec, rerr := s.fetchVerifiedRecord(ctx, st, p)
		if rerr != nil {
			if s.log != nil {
				s.log.Warn("market record rejected", "source_id", id, "plugin_id", p.ID, "error", rerr)
			}
			// Keep an already verified record when a refresh fails.
			s.mu.RLock()
			if old := st.Records[p.ID]; old != nil {
				records[p.ID] = old
			}
			s.mu.RUnlock()
			continue
		}
		records[p.ID] = rec
	}
	s.mu.Lock()
	st.Index = idx
	st.Records = records
	st.RefreshedAt = s.now().UTC()
	st.LastError = ""
	st.FromCache = res.Cached
	s.mu.Unlock()
	res.OK = true
	res.Plugins = len(records)
	return res
}

// fetchVerifiedRecord downloads (or loads the cached) record and verifies its
// signature with the source's pinned public key.
func (s *MarketService) fetchVerifiedRecord(ctx context.Context, st *sourceState, p github.IndexPlugin) (*github.Record, error) {
	rec, err := st.Client.FetchRecord(ctx, p.Record)
	if err != nil {
		return nil, err
	}
	verifyVersion := p.LatestStable
	if verifyVersion == "" {
		verifyVersion = p.LatestBeta
	}
	if verifyVersion == "" {
		verifyVersion = rec.Versions[0].Version
		for _, v := range rec.Versions[1:] {
			if manifest.CompareSemver(v.Version, verifyVersion) > 0 {
				verifyVersion = v.Version
			}
		}
	}
	sigBytes, serr := s.fetchRecordSignature(ctx, st, p.ID, verifyVersion)
	if serr != nil {
		return nil, serr
	}
	canonical, cerr := signature.CanonicalJSON(rec)
	if cerr != nil {
		return nil, errs.New(errs.InvalidArgument, "插件记录无法规范化")
	}
	if !signature.Verify(canonical, sigBytes, st.Pub) {
		return nil, errs.New(errs.PluginSignatureInvalid, "插件记录签名验证失败")
	}
	return rec, nil
}

func (s *MarketService) sigCachePath(sourceID, pluginID, version string) string {
	return filepath.Join(s.sourceCacheDir(sourceID), "records", pluginID, version+".sig")
}

func (s *MarketService) fetchRecordSignature(ctx context.Context, st *sourceState, pluginID, version string) ([]byte, error) {
	u, err := github.RecordSignatureURL(st.Src, pluginID, version)
	if err != nil {
		return nil, err
	}
	sigBytes, err := st.Client.FetchSignature(ctx, u)
	if err == nil {
		if werr := writeFileAtomicPrivate(s.sigCachePath(st.Src.ID, pluginID, version), []byte(signature.EncodeSignature(sigBytes))); werr != nil && s.log != nil {
			s.log.Warn("cache plugin record signature failed", "source_id", st.Src.ID, "plugin_id", pluginID, "error", werr)
		}
		return sigBytes, nil
	}
	// Signature fetch can succeed from cache even when only the record fetch
	// succeeded; conversely, use our last verified signature when offline.
	if raw, rerr := os.ReadFile(s.sigCachePath(st.Src.ID, pluginID, version)); rerr == nil {
		if cached, derr := signature.DecodeSignature(string(raw)); derr == nil {
			return cached, nil
		}
	}
	return nil, err
}

func writeFileAtomicPrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Plugins returns the merged plugin listing. It lazily refreshes a source
// when its index/records are not yet loaded.
func (s *MarketService) Plugins(ctx context.Context) (any, *errs.Error) {
	s.mu.RLock()
	ids := make([]string, 0, len(s.sources))
	for id := range s.sources {
		ids = append(ids, id)
	}
	s.mu.RUnlock()
	sort.Strings(ids)
	for _, id := range ids {
		s.mu.RLock()
		loaded := s.sources[id] != nil && s.sources[id].Index != nil
		s.mu.RUnlock()
		if !loaded {
			s.refreshOne(ctx, id)
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]MarketPluginView, 0)
	for _, id := range ids {
		st := s.sources[id]
		if st == nil || !st.Src.Enabled || st.Index == nil {
			continue
		}
		for _, ip := range st.Index.Plugins {
			rec := st.Records[ip.ID]
			if rec == nil {
				continue
			}
			view := MarketPluginView{
				SourceID: st.Src.ID, SourceName: st.Index.Name, ID: rec.ID, Name: rec.Name,
				Category: ip.Category, Description: rec.Description, Author: rec.Author,
				Repository: rec.Repository, LatestStable: ip.LatestStable, LatestBeta: ip.LatestBeta,
				SignatureVerified: true, SourceCached: st.FromCache, SourceError: st.LastError,
			}
			installed := ""
			var installedEntry *manager.Entry
			if s.plugins != nil {
				if e, ok := s.plugins.Get(rec.ID); ok {
					installed = e.Manifest.Version
					installedEntry = e
				}
			}
			view.Installed = installed != ""
			view.InstalledVersion = installed
			if installedEntry != nil {
				view.Capabilities = append([]string(nil), installedEntry.Manifest.Capabilities...)
			}
			seenPlatform := map[string]bool{}
			for _, v := range rec.Versions {
				for _, p := range v.Platforms {
					if !seenPlatform[p] {
						seenPlatform[p] = true
						view.Platforms = append(view.Platforms, p)
					}
				}
			}
			if len(rec.Versions) > 0 {
				view.SizeBytes = rec.Versions[0].SizeBytes
			}
			for _, v := range rec.Versions {
				view.Versions = append(view.Versions, MarketVersionView{
					Version: v.Version, Channel: v.Channel, MinCoreVersion: v.MinCoreVersion,
					Platforms: append([]string(nil), v.Platforms...), SizeBytes: v.SizeBytes,
					SHA256: v.SHA256, ArchiveURL: v.ArchiveURL, SignatureURL: v.SignatureURL,
					KeyID:      v.KeyID,
					Compatible: github.VersionCompatible(v, s.coreVersion, s.platform),
					Installed:  v.Version == installed,
				})
			}
			out = append(out, view)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Install downloads, verifies, extracts and activates one plugin version.
// approve must include every capability that is not already granted to an
// installed previous version.
func (s *MarketService) Install(ctx context.Context, sc capability.Context, pluginID, version string, approve []string) (any, *errs.Error) {
	return s.install(ctx, sc, pluginID, version, approve, "")
}

// InstallUpload installs an administrator-uploaded local .nxp package. Local
// uploads intentionally bypass market record signatures, but still go through
// archive extraction checks, manifest validation, core.* namespace protection
// and capability approval. Installed plugins record KeyID "local-upload".
func (s *MarketService) InstallUpload(ctx context.Context, sc capability.Context, filename string, data []byte, approve []string) (any, *errs.Error) {
	if !strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".nxp") {
		return nil, errs.Invalid("仅支持上传 .nxp 插件包")
	}
	if len(data) == 0 {
		return nil, errs.Invalid("插件包内容为空")
	}
	limit := s.cfg.Download.MaxPackageBytes
	if limit <= 0 {
		limit = 128 << 20
	}
	if limit > 128<<20 {
		limit = 128 << 20
	}
	if int64(len(data)) > limit {
		return nil, errs.New(errs.RequestTooLarge, "插件包超过允许的最大大小")
	}
	tmpDir := filepath.Join(s.cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, errs.Wrap(err)
	}
	archiveFile, err := os.CreateTemp(tmpDir, "plugin-upload-*.nxp")
	if err != nil {
		return nil, errs.Wrap(err)
	}
	archivePath := archiveFile.Name()
	if _, err := archiveFile.Write(data); err != nil {
		archiveFile.Close()
		os.Remove(archivePath)
		return nil, errs.Wrap(err)
	}
	if err := archiveFile.Close(); err != nil {
		os.Remove(archivePath)
		return nil, errs.Wrap(err)
	}
	defer os.Remove(archivePath)
	staging, err := os.MkdirTemp(tmpDir, "staging-upload-*")
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer os.RemoveAll(staging)
	if _, err := archive.SafeExtract(archivePath, staging, archive.Options{}); err != nil {
		return nil, errs.Wrap(err)
	}
	vr, verr := verifier.VerifyDir(staging, verifier.Options{
		CoreVersion: s.coreVersion, Platform: s.platform, KnownCapabilities: rbac.KnownSet(),
		AllowCoreNamespace: false,
	})
	if verr != nil {
		return nil, errs.Wrap(verr)
	}
	m := vr.Manifest
	if strings.HasPrefix(m.ID, "core.") {
		return nil, errs.New(errs.Conflict, "core.* 插件只能从官方插件市场安装")
	}
	var existingGranted map[string]bool
	if e, ok := s.plugins.Get(m.ID); ok {
		existingGranted = map[string]bool{}
		for _, c := range e.Granted {
			existingGranted[c] = true
		}
	}
	approveSet := map[string]bool{}
	for _, c := range approve {
		approveSet[c] = true
	}
	approveAll := approveSet["*"]
	var missing []string
	for _, c := range m.Capabilities {
		if existingGranted[c] {
			continue
		}
		if !approveAll && !approveSet[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, &errs.Error{
			Code:    errs.CapabilityDenied,
			Message: "安装前需要管理员批准以下插件权限: " + strings.Join(missing, ", "),
		}
	}
	if approveAll {
		approve = append([]string(nil), m.Capabilities...)
	}
	sum := sha256.Sum256(data)
	rc := hostapi.RequestContext{
		PluginID: m.ID, PluginVer: m.Version, UserID: sc.UserID, Role: string(sc.Role),
		RequestID: sc.RequestID, Capabilities: sc.Capabilities, ApprovedCaps: sc.ApprovedCaps,
	}
	res, ierr := s.plugins.Install(ctx, rc, manager.Candidate{
		Dir: staging, Manifest: *m, ArchiveSHA256: hex.EncodeToString(sum[:]), KeyID: "local-upload",
		Official: false,
	}, approve)
	if ierr != nil {
		return nil, ierr
	}
	res["source_id"] = "upload"
	res["signature_key_id"] = "local-upload"
	res["archive_sha256"] = hex.EncodeToString(sum[:])
	return res, nil
}

// InstallOfficial is the installer-only path for the built-in bootstrap set.
// It refuses to select a record from any source other than the trusted
// official market and is used by first-run core-plugin preinstallation.
func (s *MarketService) InstallOfficial(ctx context.Context, sc capability.Context, pluginID, version string, approve []string) (any, *errs.Error) {
	return s.install(ctx, sc, pluginID, version, approve, "official")
}

func (s *MarketService) install(ctx context.Context, sc capability.Context, pluginID, version string, approve []string, sourceID string) (any, *errs.Error) {
	if strings.TrimSpace(pluginID) == "" {
		return nil, errs.Invalid("plugin_id 不能为空")
	}
	var ids []string
	if sourceID != "" {
		s.mu.RLock()
		st, ok := s.sources[sourceID]
		enabled := ok && st != nil && st.Src.Enabled
		s.mu.RUnlock()
		if !ok {
			return nil, errs.New(errs.NotFound, "市场源不存在")
		}
		if !enabled {
			return nil, errs.New(errs.InvalidArgument, "市场源已禁用")
		}
		ids = []string{sourceID}
	} else {
		s.mu.RLock()
		ids = make([]string, 0, len(s.sources))
		for id, st := range s.sources {
			if st.Src.Enabled {
				ids = append(ids, id)
			}
		}
		s.mu.RUnlock()
	}
	sort.Strings(ids)
	type candidate struct {
		st  *sourceState
		rec *github.Record
		ip  *github.IndexPlugin
	}
	var matches []candidate
	for _, id := range ids {
		s.mu.RLock()
		st := s.sources[id]
		var rec *github.Record
		var ip *github.IndexPlugin
		if st != nil && st.Index != nil {
			rec = st.Records[pluginID]
			for i := range st.Index.Plugins {
				if st.Index.Plugins[i].ID == pluginID {
					ip = &st.Index.Plugins[i]
					break
				}
			}
		}
		s.mu.RUnlock()
		if rec != nil && ip != nil {
			matches = append(matches, candidate{st: st, rec: rec, ip: ip})
		}
	}
	if len(matches) == 0 {
		// Lazy-refresh sources once.
		if _, e := s.Refresh(ctx, sourceID); e != nil {
			return nil, e
		}
		s.mu.RLock()
		for _, id := range ids {
			st := s.sources[id]
			if st == nil || st.Index == nil {
				continue
			}
			if rec := st.Records[pluginID]; rec != nil {
				for i := range st.Index.Plugins {
					if st.Index.Plugins[i].ID == pluginID {
						matches = append(matches, candidate{st: st, rec: rec, ip: &st.Index.Plugins[i]})
						break
					}
				}
			}
		}
		s.mu.RUnlock()
	}
	if len(matches) == 0 {
		return nil, errs.New(errs.NotFound, "市场中不存在该插件")
	}
	if len(matches) > 1 {
		return nil, errs.New(errs.Conflict, "多个市场源提供该插件，请显式指定来源")
	}
	chosen := matches[0]
	rv, rerr := github.ResolveVersion(chosen.rec, github.ResolveOptions{
		CoreVersion: s.coreVersion, Platform: s.platform, Version: version,
	})
	if rerr != nil {
		return nil, errs.Wrap(rerr)
	}
	if err := chosen.st.Client.CheckVersionTrust(*rv); err != nil {
		return nil, errs.Wrap(err)
	}
	if rv.SizeBytes > s.cfg.Download.MaxPackageBytes {
		return nil, errs.New(errs.RequestTooLarge, "插件包超过允许的最大大小")
	}
	if rv.ManifestPath != "plugin.json" {
		return nil, errs.New(errs.PluginInvalid, "插件记录 manifest_path 必须为 plugin.json")
	}
	// The package signature signs the canonical digest descriptor.
	pkgCanonical, cerr := signature.CanonicalJSON(map[string]any{
		"id": pluginID, "version": rv.Version, "sha256": rv.SHA256,
	})
	if cerr != nil {
		return nil, errs.New(errs.Internal, "无法构造包签名载荷")
	}
	// Download the artifact to a private staging file.
	tmpDir := filepath.Join(s.cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, errs.Wrap(err)
	}
	archiveFile, err := os.CreateTemp(tmpDir, "plugin-*.nxp")
	if err != nil {
		return nil, errs.Wrap(err)
	}
	archivePath := archiveFile.Name()
	defer os.Remove(archivePath)
	dlRes, dlErr := chosen.st.Client.FetchArtifact(ctx, rv.ArchiveURL, archiveFile, s.cfg.Download.MaxPackageBytes)
	closeErr := archiveFile.Close()
	if dlErr != nil {
		return nil, errs.Wrap(dlErr)
	}
	if closeErr != nil {
		return nil, errs.Wrap(closeErr)
	}
	if dlRes.Bytes != rv.SizeBytes {
		return nil, errs.New(errs.ChecksumMismatch, "插件包大小与市场记录不一致")
	}
	if !strings.EqualFold(dlRes.SHA256, rv.SHA256) {
		return nil, errs.New(errs.ChecksumMismatch, "插件包 SHA-256 与市场记录不一致")
	}
	sig, sigErr := chosen.st.Client.FetchSignature(ctx, rv.SignatureURL)
	if sigErr != nil {
		return nil, errs.Wrap(sigErr)
	}
	if !signature.Verify(pkgCanonical, sig, chosen.st.Pub) {
		return nil, errs.New(errs.PluginSignatureInvalid, "插件包签名验证失败")
	}
	staging, err := os.MkdirTemp(tmpDir, "staging-*")
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer os.RemoveAll(staging)
	if _, err := archive.SafeExtract(archivePath, staging, archive.Options{}); err != nil {
		return nil, errs.Wrap(err)
	}
	official := chosen.st.Src.ID == "official"
	vr, verr := verifier.VerifyDir(staging, verifier.Options{
		CoreVersion: s.coreVersion, Platform: s.platform, KnownCapabilities: rbac.KnownSet(),
		AllowCoreNamespace: official,
	})
	if verr != nil {
		return nil, errs.Wrap(verr)
	}
	m := vr.Manifest
	if m.ID != pluginID || m.Version != rv.Version {
		return nil, errs.New(errs.PluginInvalid, "插件包 manifest 的 ID/版本与市场记录不一致")
	}
	// Capability approval: initial install needs all; update needs only new.
	var existingGranted map[string]bool
	if e, ok := s.plugins.Get(pluginID); ok {
		existingGranted = map[string]bool{}
		for _, c := range e.Granted {
			existingGranted[c] = true
		}
	}
	approveSet := map[string]bool{}
	for _, c := range approve {
		approveSet[c] = true
	}
	approveAll := approveSet["*"]
	var missing []string
	for _, c := range m.Capabilities {
		if existingGranted[c] {
			continue
		}
		if !approveAll && !approveSet[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, &errs.Error{
			Code:    errs.CapabilityDenied,
			Message: "安装前需要管理员批准以下插件权限: " + strings.Join(missing, ", "),
		}
	}
	if approveAll {
		approve = append([]string(nil), m.Capabilities...)
	}
	rc := hostapi.RequestContext{
		PluginID: pluginID, PluginVer: rv.Version, UserID: sc.UserID, Role: string(sc.Role),
		RequestID: sc.RequestID, Capabilities: sc.Capabilities, ApprovedCaps: sc.ApprovedCaps,
	}
	res, ierr := s.plugins.Install(ctx, rc, manager.Candidate{
		Dir: staging, Manifest: *m, ArchiveSHA256: dlRes.SHA256, KeyID: rv.KeyID,
		Official: official,
	}, approve)
	if ierr != nil {
		return nil, ierr
	}
	res["source_id"] = chosen.st.Src.ID
	res["signature_key_id"] = rv.KeyID
	return res, nil
}

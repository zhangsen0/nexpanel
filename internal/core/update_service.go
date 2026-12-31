package core

import (
	"context"
	"crypto/ed25519"
	"path/filepath"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/audit"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/logging"
	"github.com/zhangsen0/nexpanel/internal/market/signature"
	"github.com/zhangsen0/nexpanel/internal/updater"
)

// UpdateService adapts the updater package to the panel API. It verifies
// signed metadata and artifacts, stages, self-tests, replaces the binary and
// keeps a rollback copy. The running process continues on the old code until
// the service manager restarts it.
type UpdateService struct {
	cfg      config.Config
	version  string
	platform string
	up       *updater.Updater
	source   updater.Source
	keys     map[string]ed25519.PublicKey
	log      *logging.Logger
	mu       sync.Mutex
}

type updateAuditSink struct{ rec *audit.Recorder }

func (s updateAuditSink) Record(ctx context.Context, ev updater.AuditEvent) {
	if s.rec == nil {
		return
	}
	result := "success"
	code := ""
	if !ev.OK {
		result = "failure"
	}
	s.rec.Record(audit.Event{
		Time: time.Now().UTC(), Capability: "update", Operation: ev.Action,
		Target: ev.Version, Result: result, ErrorCode: code,
		Confirmed: true,
	})
}

// NewUpdateService builds the updater from config. It returns nil, nil when
// no update source/key is configured (the API then reports UNSUPPORTED).
func NewUpdateService(cfg config.Config, version, platform string, log *logging.Logger, rec *audit.Recorder) (*UpdateService, error) {
	if cfg.UpdateMetadataURL == "" || cfg.UpdatePublicKey == "" || cfg.UpdateTrustKeyID == "" {
		return nil, nil
	}
	pub, err := signature.ParsePublicKey(cfg.UpdatePublicKey)
	if err != nil {
		if log != nil {
			log.Warn("update disabled: invalid update public key", "error", err)
		}
		return nil, nil
	}
	dl := newProxyDownloader(cfg)
	u, err := updater.NewUpdater(updater.Options{
		RootDir:         cfg.DataDir,
		StateStore:      updater.NewFileStateStore(filepath.Join(cfg.DataDir, "updates", "state.json")),
		Audit:           updateAuditSink{rec: rec},
		Downloader:      dl,
		TrustedKeys:     map[string]ed25519.PublicKey{cfg.UpdateTrustKeyID: pub},
		SelfTestTimeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if err := u.SyncState(version); err != nil && log != nil {
		log.Warn("update state initialization failed", "error", err)
	}
	return &UpdateService{
		cfg: cfg, version: version, platform: platform, up: u,
		source: updater.Source{URL: cfg.UpdateMetadataURL, TrustKeyID: cfg.UpdateTrustKeyID, Channel: cfg.UpdateChannel},
		keys:   map[string]ed25519.PublicKey{cfg.UpdateTrustKeyID: pub}, log: log,
	}, nil
}

// ReloadDownloadConfig hot-swaps the updater downloader after proxy settings change.
func (s *UpdateService) ReloadDownloadConfig(cfg config.Download) {
	if s == nil || s.up == nil {
		return
	}
	dl := newProxyDownloader(config.Config{Download: cfg})
	s.up.SetDownloader(dl)
	s.cfg.Download = cfg
}

// Check fetches and verifies update metadata and selects a compatible
// artifact. It does not download or execute anything.
func (s *UpdateService) Check(ctx context.Context) (any, *errs.Error) {
	if s == nil || s.up == nil {
		return nil, errs.New(errs.Unsupported, "更新器未启用")
	}
	res, err := s.up.Check(ctx, s.source, s.version, s.platform, s.keys)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if res != nil {
		if notes, nerr := s.up.FetchText(ctx, s.source.URL+".notes", 64<<10); nerr == nil {
			res.ReleaseNotes = notes
		}
	}
	return res, nil
}

// Apply downloads, verifies, self-tests and atomically replaces the binary.
// It returns restart_required=true; a service manager or the operator must
// restart the process for the new version to take effect.
func (s *UpdateService) Apply(ctx context.Context, version string) (any, *errs.Error) {
	if s == nil || s.up == nil {
		return nil, errs.New(errs.Unsupported, "更新器未启用")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	check, err := s.up.Check(ctx, s.source, s.version, s.platform, s.keys)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if version != "" && check.Metadata.Version != version {
		return nil, errs.New(errs.Conflict, "请求的版本与当前更新源不一致")
	}
	if !check.UpdateAvailable || check.Artifact == nil {
		return nil, errs.New(errs.Conflict, "当前已是最新版本")
	}
	staged, derr := s.up.Download(ctx, check.Metadata, check.Artifact, s.keys)
	if derr != nil {
		return nil, errs.Wrap(derr)
	}
	inst, aerr := s.up.Apply(ctx, staged, check.Metadata, check.Artifact)
	if aerr != nil {
		return nil, errs.Wrap(aerr)
	}
	return map[string]any{
		"version": inst.CurrentVersion, "previous_version": inst.PreviousVersion,
		"restart_required": true, "sha256": inst.ArtifactSHA256,
	}, nil
}

// Rollback restores a previously saved binary version.
func (s *UpdateService) Rollback(ctx context.Context, version string) (any, *errs.Error) {
	if s == nil || s.up == nil {
		return nil, errs.New(errs.Unsupported, "更新器未启用")
	}
	if err := s.up.Rollback(ctx, version); err != nil {
		return nil, errs.Wrap(err)
	}
	return map[string]any{"version": version, "restart_required": true}, nil
}

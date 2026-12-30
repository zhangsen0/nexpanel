// Package core wires the panel's subsystems together. It is the only package
// that knows about both the plugin runtime and the concrete implementations
// of storage, OS, market and scheduling; plugins see only the Host API.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/audit"
	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/capability"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/containers"
	"github.com/zhangsen0/nexpanel/internal/database"
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/events"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/jobs"
	"github.com/zhangsen0/nexpanel/internal/logging"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
	"github.com/zhangsen0/nexpanel/internal/plugin/manager"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/sshsession"
	"github.com/zhangsen0/nexpanel/internal/storage"
	"github.com/zhangsen0/nexpanel/internal/stream"
)

// Options carries injectable collaborators used by tests and development.
type Options struct {
	// BuiltinProvider is a test/dev fixture hook only. Production paneld leaves
	// it nil; every plugin is installed and updated independently from market.
	BuiltinProvider manager.BuiltinProvider
	OS              osadapter.Adapter
	SkipJobWorkers  bool
}

// App is the full running panel core.
type App struct {
	Cfg   config.Config
	Store *storage.Store
	Log   *logging.Logger
	Bus   *events.Bus
	OS    osadapter.Adapter
	Jobs  *jobs.Manager
	Audit *audit.Recorder
	Auth  *auth.Manager

	Plugins *manager.Manager
	Market  *MarketService
	Broker  *capability.Broker
	Host    *hostapi.CoreBridge
	// FileStream implements the streaming filesystem primitives and serves
	// signed transfer URLs at /api/v1/transfers/{token}.
	FileStream *stream.Service
	// Update is nil when no update source/key is configured.
	Update *UpdateService

	jobMu       sync.Mutex
	jobHandlers map[string]bool
	closeOnce   sync.Once
}

// New opens storage, logging, OS adapters, jobs, plugins and the market.
func New(ctx context.Context, cfg config.Config, opts Options) (*App, error) {
	cfg.Normalize()
	if err := cfg.ValidateSecurity(); err != nil {
		return nil, err
	}
	log, err := logging.Open(cfg.LogDir, logging.Options{Level: "info"})
	if err != nil {
		return nil, fmt.Errorf("open logger: %w", err)
	}
	st, err := storage.Open(cfg.DataDir, storage.Options{SnapshotEvery: 1000})
	if err != nil {
		log.Error("storage open failed", "error", err)
		log.Close()
		return nil, err
	}
	bus := events.New()
	osAdapter := opts.OS
	if osAdapter == nil {
		osAdapter = osadapter.New(osadapter.Options{
			DataDir: cfg.DataDir, AllowPackageInstall: cfg.AllowPackageInstall,
		})
	}
	jm, err := jobs.NewManager(st, bus, jobs.Options{
		JobsDir:  cfg.DataDir + string(osPathSeparator()) + "jobs",
		MaxQueue: 128, Workers: 2, PerPlugin: 1,
		DefaultTimeout: 30 * time.Minute, MaxRetries: 3,
	})
	if err != nil {
		log.Close()
		st.Close()
		return nil, err
	}
	rec := audit.NewRecorder(st, log, bus, cfg.AuditMemoryLimit)
	authMgr := auth.NewManager(st, auth.Options{
		IdleTimeout:     time.Duration(cfg.SessionIdleMinutes) * time.Minute,
		AbsoluteTimeout: 12 * time.Hour,
	})
	app := &App{
		Cfg: cfg, Store: st, Log: log, Bus: bus, OS: osAdapter,
		Jobs: jm, Audit: rec, Auth: authMgr,
		jobHandlers: map[string]bool{},
	}
	sshMgr := sshsession.New()
	broker := &capability.Broker{
		Adapter: osAdapter, Store: st, Jobs: jm,
		SSH:                 sshMgr,
		LogDir:              cfg.LogDir,
		FileRoots:           mergeFileRoots(cfg),
		AllowPackageInstall: cfg.AllowPackageInstall,
	}
	app.Broker = broker
	fileStream := stream.New(osAdapter, broker.AuthorizeFilePath, stream.Options{})
	broker.FileStream = fileStream
	broker.Containers = containers.New(containers.Options{})
	broker.Databases = database.New(database.Options{})
	app.FileStream = fileStream
	host := &hostapi.CoreBridge{
		Broker: broker, Store: st,
		EnqueueJob: app.enqueueJob, PublishEvent: app.publishPluginEvent, WriteLog: app.pluginLog,
		AuditHost: app.auditHostCall,
		HTTP:      &hostapi.HTTPBroker{Profiles: cfg.HTTPProfiles},
	}
	app.Host = host
	provider := opts.BuiltinProvider
	platform := runtime.GOOS + "/" + runtime.GOARCH
	pm, err := manager.New(st, host, manager.Options{
		PluginsDir:  cfg.DataDir + string(osPathSeparator()) + "plugins",
		CoreVersion: config.Version, Platform: platform, KnownCaps: rbac.KnownSet(),
		ProviderCaps: rbac.ProviderSet(),
		Logger:       func(format string, args ...any) { log.Info(fmt.Sprintf(format, args...)) },
	}, provider)
	if err != nil {
		log.Close()
		st.Close()
		return nil, err
	}
	app.Plugins = pm
	broker.Providers = pm
	app.restoreJobHandlers()
	ms, err := NewMarketService(cfg, st, pm, config.Version, platform, log)
	if err != nil {
		log.Close()
		st.Close()
		return nil, err
	}
	app.Market = ms
	broker.Plugins = &pluginOps{app: app}
	broker.Market = ms
	if us, uerr := NewUpdateService(cfg, config.Version, platform, log, rec); uerr != nil {
		log.Warn("update service disabled", "error", uerr)
	} else if us != nil {
		app.Update = us
		broker.Updates = us
	}
	if !opts.SkipJobWorkers {
		jm.Start()
	}
	return app, nil
}

func osPathSeparator() byte {
	if runtime.GOOS == "windows" {
		return '\\'
	}
	return '/'
}

func mergeFileRoots(cfg config.Config) map[string][]string {
	out := map[string][]string{}
	if len(cfg.FileRoots) > 0 {
		out["core.file-manager"] = append([]string(nil), cfg.FileRoots...)
	}
	for id, roots := range cfg.PluginFileRoots {
		out[id] = append([]string(nil), roots...)
	}
	return out
}

// Close shuts down workers, storage and logging. It is idempotent.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		if a.Broker != nil && a.Broker.SSH != nil {
			a.Broker.SSH.CloseAll()
		}
		if a.Jobs != nil {
			_ = a.Jobs.Close()
		}
		if a.Bus != nil {
			a.Bus.Close()
		}
		if a.Store != nil {
			_ = a.Store.Close()
		}
		if a.Log != nil {
			_ = a.Log.Close()
		}
	})
}

// SetBootstrapToken configures one-time first owner creation.
func (a *App) SetBootstrapToken(token string) { a.Auth.SetBootstrapToken(token) }

func (a *App) enqueueJob(ctx context.Context, rc hostapi.RequestContext, handler string, args map[string]any, schedule string) (string, *errs.Error) {
	if handler == "" || len(handler) > 128 {
		return "", errs.Invalid("handler 无效")
	}
	if a.Jobs == nil {
		return "", errs.New(errs.Unsupported, "任务系统不可用")
	}
	e, ok := a.Plugins.Get(rc.PluginID)
	if !ok || e.State != manager.StateActive {
		return "", errs.New(errs.NotFound, "插件不存在或未启用")
	}
	// Register a namespaced handler so two plugins may use the same handler
	// name without replacing each other.
	name := "plugin:" + rc.PluginID + ":" + handler
	if registerErr := a.ensureJobHandler(rc.PluginID, handler); registerErr != nil {
		return "", registerErr
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", errs.Invalid("任务参数无法编码")
	}
	job, err := a.Jobs.Submit(jobs.Spec{
		PluginID: rc.PluginID, UserID: rc.UserID, Handler: name,
		Args: json.RawMessage(raw), RequestID: rc.RequestID, Schedule: schedule,
	})
	if err != nil {
		return "", errs.Wrap(err)
	}
	return job.ID, nil
}

// ensureJobHandler registers the namespaced job handler for a plugin handler
// entrypoint once per process. Recurring jobs are persisted by handler name so
// the same registration is reused after a restart.
func (a *App) ensureJobHandler(pluginID, handler string) *errs.Error {
	name := "plugin:" + pluginID + ":" + handler
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	if a.jobHandlers[name] {
		return nil
	}
	registerErr := a.Jobs.Register(name, func(jctx context.Context, job *jobs.Job, rt jobs.Runtime) error {
		user, uerr := a.Auth.GetUser(job.UserID)
		if uerr != nil || user.Disabled {
			return errors.New("job owner is no longer available")
		}
		var jargs map[string]any
		if len(job.Args) > 0 {
			if err := json.Unmarshal(job.Args, &jargs); err != nil {
				return errs.Invalid("任务参数损坏")
			}
		}
		if jargs == nil {
			jargs = map[string]any{}
		}
		rt.Log("info", "invoking plugin handler")
		if _, e := a.Plugins.Invoke(jctx, user.User, job.RequestID, job.PluginID, handler, jargs); e != nil {
			rt.Log("error", e.Message)
			return e
		}
		rt.Progress(100)
		return nil
	}, pluginID)
	if registerErr != nil {
		return errs.Wrap(registerErr)
	}
	a.jobHandlers[name] = true
	return nil
}

// restoreJobHandlers re-registers plugin job handlers found in persisted jobs
// (including recurring scheduler jobs) before workers start, so restored jobs
// can execute without waiting for the plugin to enqueue another task.
func (a *App) restoreJobHandlers() {
	if a.Jobs == nil || a.Plugins == nil {
		return
	}
	list, err := a.Jobs.List(1000)
	if err != nil {
		return
	}
	for _, job := range list {
		if job.PluginID == "" {
			continue
		}
		prefix := "plugin:" + job.PluginID + ":"
		if !strings.HasPrefix(job.Handler, prefix) {
			continue
		}
		handler := strings.TrimPrefix(job.Handler, prefix)
		if handler == "" {
			continue
		}
		_ = a.ensureJobHandler(job.PluginID, handler)
	}
}

func (a *App) publishPluginEvent(rc hostapi.RequestContext, topic string, payload any) *errs.Error {
	if a.Bus == nil {
		return errs.New(errs.Unsupported, "事件总线不可用")
	}
	a.Bus.Publish(topic, map[string]any{
		"plugin_id": rc.PluginID, "user_id": rc.UserID, "request_id": rc.RequestID, "payload": payload,
	})
	return nil
}

func (a *App) pluginLog(rc hostapi.RequestContext, level, message string, fields map[string]any) *errs.Error {
	if a.Log == nil {
		return nil
	}
	args := []any{
		"plugin_id", rc.PluginID, "plugin_version", rc.PluginVer,
		"user_id", rc.UserID, "request_id", rc.RequestID, "fields", fields,
	}
	switch level {
	case "debug":
		a.Log.Debug(message, args...)
	case "warn", "warning":
		a.Log.Warn(message, args...)
	case "error":
		a.Log.Error(message, args...)
	default:
		a.Log.Info(message, args...)
	}
	return nil
}

func (a *App) auditHostCall(rc hostapi.RequestContext, capabilityName, operation string, args map[string]any, elapsed time.Duration, e *errs.Error) {
	if a.Audit == nil {
		return
	}
	safe := redactAuditArgs(args)
	result := "success"
	code := ""
	if e != nil {
		result = "failure"
		code = e.Code
	}
	a.Audit.Record(audit.Event{
		Time: time.Now().UTC(), RequestID: rc.RequestID, UserID: rc.UserID, Role: rc.Role,
		PluginID: rc.PluginID, PluginVersion: rc.PluginVer, Capability: capabilityName,
		Operation: operation, Params: safe, Result: result, ErrorCode: code,
		DurationMS: elapsed.Milliseconds(),
	})
}

// PluginOpsAdapter exposes plugin lifecycle operations through the broker.
type pluginOps struct{ app *App }

func (p *pluginOps) List(ctx context.Context) (any, *errs.Error) { return p.app.Plugins.List(), nil }
func (p *pluginOps) Get(ctx context.Context, id string) (any, *errs.Error) {
	e, ok := p.app.Plugins.Get(id)
	if !ok {
		return nil, errs.New(errs.NotFound, "插件不存在")
	}
	return e, nil
}
func (p *pluginOps) Rollback(ctx context.Context, sc capability.Context, id string) (any, *errs.Error) {
	return p.app.Plugins.Rollback(ctx, toHostRC(sc), id)
}
func (p *pluginOps) SetEnabled(ctx context.Context, sc capability.Context, id string, enabled bool) (any, *errs.Error) {
	rc := toHostRC(sc)
	rc.PluginID = id
	return p.app.Plugins.SetEnabled(ctx, rc, id, enabled)
}
func (p *pluginOps) Remove(ctx context.Context, id string) (any, *errs.Error) {
	return p.app.Plugins.Remove(ctx, id)
}

func toHostRC(sc capability.Context) hostapi.RequestContext {
	return hostapi.RequestContext{
		PluginID: sc.PluginID, PluginVer: sc.PluginVer, UserID: sc.UserID,
		Role: string(sc.Role), RequestID: sc.RequestID,
		Capabilities: sc.Capabilities, ApprovedCaps: sc.ApprovedCaps,
	}
}

// NavFixed is a shell-owned navigation entry.
type NavFixed struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	Icon                 string   `json:"icon"`
	Order                int      `json:"order"`
	Route                string   `json:"route"`
	RoutePath            string   `json:"route_path"`
	Type                 string   `json:"type"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
}

// Navigation returns fixed entries and plugin-contributed groups filtered by
// the current user's capabilities. The API layer still authorizes every call.
func (a *App) Navigation(user rbac.User) map[string]any {
	caps := rbac.CapabilityMap(user)
	fixed := []NavFixed{
		{ID: "home", Title: "首页", Icon: "home", Order: 0, Route: "/", RoutePath: "/", Type: "shell"},
	}
	if caps["market.read"] {
		fixed = append(fixed, NavFixed{ID: "market", Title: "插件市场", Icon: "store", Order: 900, Route: "/market", RoutePath: "/market", Type: "shell", RequiredCapabilities: []string{"market.read"}})
	}
	if caps["system.settings.read"] {
		fixed = append(fixed, NavFixed{ID: "settings", Title: "设置", Icon: "settings", Order: 1000, Route: "/settings", RoutePath: "/settings", Type: "shell", RequiredCapabilities: []string{"system.settings.read"}})
	}
	// The shell owns the fixed top-level "插件市场" entry. Avoid rendering a
	// second identical item under the system group while keeping the builtin
	// plugin-center's "已安装插件" page.
	groups := a.Plugins.Navigation(caps)
	for gi := range groups {
		items := groups[gi].Items[:0]
		for _, it := range groups[gi].Items {
			if it.PluginID == "core.plugin-center" && it.ID == "market" {
				continue
			}
			items = append(items, it)
		}
		groups[gi].Items = items
	}
	return map[string]any{
		"fixed":  fixed,
		"groups": groups,
	}
}

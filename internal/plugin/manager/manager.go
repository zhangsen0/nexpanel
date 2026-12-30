// Package manager owns plugin discovery, activation state, lazy NVM loading,
// invocation and menu contributions. Plugins never touch the host directly:
// every host call passes through the injected core bridge.
package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

const pluginsNS = "core.plugins"

const (
	StateActive   = "ACTIVE"
	StateDisabled = "DISABLED"
)

// HostCaller is implemented by the core host API bridge.
type HostCaller interface {
	Call(ctx context.Context, rc hostapi.RequestContext, name string, args []nvm.Value) (nvm.Value, *errs.Error)
}

// Builtin is one plugin shipped inside the core binary.
type Builtin struct {
	Manifest manifest.Manifest
	Module   []byte
	FS       fs.FS // rooted at the plugin package directory
}

type BuiltinProvider interface {
	Builtins() ([]Builtin, error)
}

type Previous struct {
	Version    string            `json:"version"`
	Dir        string            `json:"dir"`
	Manifest   manifest.Manifest `json:"manifest"`
	ArchiveSHA string            `json:"archive_sha256,omitempty"`
	KeyID      string            `json:"key_id,omitempty"`
	Granted    []string          `json:"granted_capabilities"`
}

// Entry is both the persistent registry record and the runtime descriptor.
type Entry struct {
	Manifest      manifest.Manifest `json:"manifest"`
	Builtin       bool              `json:"builtin"`
	State         string            `json:"state"`
	Dir           string            `json:"dir,omitempty"`
	Granted       []string          `json:"granted_capabilities"`
	ArchiveSHA256 string            `json:"archive_sha256,omitempty"`
	KeyID         string            `json:"key_id,omitempty"`
	InstalledAt   time.Time         `json:"installed_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Previous      *Previous         `json:"previous,omitempty"`
	module        []byte            `json:"-"`
	pkg           fs.FS             `json:"-"`
	grantedSet    map[string]bool   `json:"-"`
}

type Options struct {
	PluginsDir  string
	CoreVersion string
	Platform    string
	KnownCaps   map[string]bool
	// ProviderCaps is the set of capabilities that plugins may provide
	// through the provider mechanism. Nil skips the manifest membership
	// checks for backward compatibility.
	ProviderCaps map[string]bool
	Logger       func(format string, args ...any)
}

type Manager struct {
	st      *storage.Store
	bridge  HostCaller
	opts    Options
	builtin BuiltinProvider

	mu        sync.RWMutex
	entries   map[string]*Entry
	modules   map[string]*cachedModule
	providers map[string]providerBinding
}

type cachedModule struct {
	mod    *nvm.Module
	loaded time.Time
}

// New loads installed plugins from storage and overlays the embedded builtins.
// Conflicting active providers for the same capability fail startup. A
// consumer whose required provider is missing is still loaded (its persisted
// state is preserved); provider calls fail until a satisfying provider is
// active, and later install/enable/update operations enforce the requirement.
func New(st *storage.Store, bridge HostCaller, opts Options, provider BuiltinProvider) (*Manager, error) {
	if opts.PluginsDir == "" {
		opts.PluginsDir = "plugins"
	}
	m := &Manager{
		st: st, bridge: bridge, opts: opts, builtin: provider,
		entries: map[string]*Entry{}, modules: map[string]*cachedModule{},
		providers: map[string]providerBinding{},
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) load() error {
	items, err := m.st.List(pluginsNS, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		var e Entry
		if err := json.Unmarshal(it.Value, &e); err != nil {
			return errs.New(errs.StorageCorrupted, "插件注册表损坏").WithPlatform(m.opts.Platform, it.Key)
		}
		if e.State != StateActive && e.State != StateDisabled {
			e.State = StateDisabled
		}
		if e.Builtin {
			continue // overlaid below with embedded bytes
		}
		e.grantedSet = toSet(e.Granted)
		if e.Dir != "" {
			e.pkg = os.DirFS(e.Dir)
		}
		m.entries[e.Manifest.ID] = &e
	}
	if m.builtin != nil {
		builtins, err := m.builtin.Builtins()
		if err != nil {
			return err
		}
		for _, b := range builtins {
			id := b.Manifest.ID
			existing := m.entries[id]
			state := StateActive
			if existing != nil && !existing.Builtin {
				return errs.New(errs.Conflict, "内置插件 ID 与已安装插件冲突: "+id)
			}
			if existing != nil && existing.State == StateDisabled {
				state = StateDisabled
			}
			now := time.Now().UTC()
			e := &Entry{
				Manifest: b.Manifest, Builtin: true, State: state,
				Granted: append([]string(nil), b.Manifest.Capabilities...),
				KeyID:   "builtin", InstalledAt: now, UpdatedAt: now,
				module: append([]byte(nil), b.Module...), pkg: b.FS,
				grantedSet: toSet(b.Manifest.Capabilities),
			}
			if existing != nil {
				e.InstalledAt = existing.InstalledAt
				e.Previous = existing.Previous
			}
			m.entries[id] = e
			if err := m.persist(e); err != nil {
				return err
			}
		}
	}
	if perr := m.recomputeProvidersLocked(); perr != nil {
		return perr
	}
	return nil
}

func toSet(xs []string) map[string]bool {
	out := make(map[string]bool, len(xs))
	for _, x := range xs {
		out[x] = true
	}
	return out
}

func (m *Manager) persist(e *Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return m.st.Put(pluginsNS, e.Manifest.ID, json.RawMessage(b))
}

func (m *Manager) logf(format string, args ...any) {
	if m.opts.Logger != nil {
		m.opts.Logger(format, args...)
	}
}

// List returns copies safe for JSON responses.
func (m *Manager) List() []Entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Entry, 0, len(m.entries))
	for _, e := range m.entries {
		c := *e
		c.module = nil
		c.pkg = nil
		c.grantedSet = nil
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.ID < out[j].Manifest.ID })
	return out
}

func (m *Manager) Get(id string) (*Entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[id]
	if !ok {
		return nil, false
	}
	c := *e
	c.module = nil
	c.pkg = nil
	c.grantedSet = nil
	return &c, true
}

func (m *Manager) lookup(id string) (*Entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[id]
	return e, ok
}

// Candidate is a verified, extracted plugin package ready to be activated.
type Candidate struct {
	Dir           string
	Manifest      manifest.Manifest
	ArchiveSHA256 string
	KeyID         string
	// Official is set by the market installer only when the package came from
	// the trusted official market source. It permits the reserved core. prefix.
	Official bool
}

// Install activates a candidate package. For an already installed plugin this
// performs a transactional update and keeps the previous version for rollback.
// approve must include every newly requested capability.
func (m *Manager) Install(ctx context.Context, rc hostapi.RequestContext, cand Candidate, approve []string) (map[string]any, *errs.Error) {
	if cand.Dir == "" {
		return nil, errs.Invalid("缺少解压目录")
	}
	if strings.HasPrefix(cand.Manifest.ID, "core.") && !cand.Official {
		return nil, errs.New(errs.Conflict, "core.* 插件只能从官方插件市场安装")
	}
	issues := cand.Manifest.Validate(manifest.ValidateOptions{
		CoreVersion: m.opts.CoreVersion, Platform: m.opts.Platform, KnownCapabilities: m.opts.KnownCaps,
		ProviderCapabilities: m.opts.ProviderCaps,
		AllowCoreNamespace:   cand.Official,
	})
	if len(issues) > 0 {
		return nil, &errs.Error{Code: errs.PluginInvalid, Message: "插件清单无效: " + issues.Error()}
	}
	approveSet := toSet(approve)
	m.mu.Lock()
	existing := m.entries[cand.Manifest.ID]
	var oldCopy *Entry
	if existing != nil {
		oldCopy = cloneEntry(existing)
	}
	m.mu.Unlock()
	var granted []string
	if existing == nil {
		for _, c := range cand.Manifest.Capabilities {
			if !approveSet[c] {
				return nil, errs.New(errs.CapabilityDenied, "安装前必须批准全部申请的权限: "+c)
			}
			granted = append(granted, c)
		}
	} else {
		oldSet := toSet(existing.Granted)
		for _, c := range cand.Manifest.Capabilities {
			if !oldSet[c] && !approveSet[c] {
				return nil, errs.New(errs.CapabilityDenied, "新版本申请了新的权限，必须重新批准: "+c)
			}
			granted = append(granted, c)
		}
		if oldCopy == nil {
			oldCopy = cloneEntry(existing)
		}
	}
	m.mu.Lock()
	probe := &Entry{Manifest: cand.Manifest, State: StateActive, Granted: granted}
	if aerr := m.checkEntryActivationLocked(probe, m.entries[cand.Manifest.ID]); aerr != nil {
		m.mu.Unlock()
		return nil, aerr
	}
	m.mu.Unlock()

	finalDir := filepath.Join(m.opts.PluginsDir, cand.Manifest.ID, cand.Manifest.Version)
	if _, err := os.Stat(finalDir); err == nil {
		if existing != nil {
			return nil, errs.New(errs.Conflict, "该版本已经存在")
		}
		// Uninstall preserves plugin files for data retention; a fresh install
		// of the same version replaces the stale code directory.
		if err := os.RemoveAll(finalDir); err != nil {
			return nil, errs.Wrap(err)
		}
	} else if !os.IsNotExist(err) {
		return nil, errs.Wrap(err)
	}
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o700); err != nil {
		return nil, errs.Wrap(err)
	}
	if err := moveDir(cand.Dir, finalDir); err != nil {
		return nil, errs.Wrap(err)
	}
	now := time.Now().UTC()
	previous := (*Previous)(nil)
	if oldCopy != nil {
		previous = &Previous{
			Version: oldCopy.Manifest.Version, Dir: oldCopy.Dir, Manifest: oldCopy.Manifest,
			ArchiveSHA: oldCopy.ArchiveSHA256, KeyID: oldCopy.KeyID, Granted: append([]string(nil), oldCopy.Granted...),
		}
	}
	entry := &Entry{
		Manifest: cand.Manifest, State: StateActive, Dir: finalDir, Granted: granted,
		ArchiveSHA256: cand.ArchiveSHA256, KeyID: cand.KeyID, InstalledAt: now, UpdatedAt: now,
		Previous: previous, pkg: os.DirFS(finalDir), grantedSet: toSet(granted),
	}
	modBytes, err := os.ReadFile(filepath.Join(finalDir, "module.nvm"))
	if err != nil {
		_ = os.RemoveAll(finalDir)
		return nil, errs.New(errs.PluginInvalid, "插件包缺少 module.nvm")
	}
	entry.module = modBytes
	m.mu.Lock()
	m.entries[entry.Manifest.ID] = entry
	delete(m.modules, entry.Manifest.ID)
	if perr := m.recomputeProvidersLocked(); perr != nil {
		m.mu.Unlock()
		m.restore(oldCopy, entry.Manifest.ID, finalDir)
		return nil, perr
	}
	m.mu.Unlock()
	if err := m.persist(entry); err != nil {
		m.restore(oldCopy, entry.Manifest.ID, finalDir)
		return nil, errs.Wrap(err)
	}
	// Lifecycle callbacks are sandboxed and failures roll the transaction back.
	lifecycleRC := rc
	lifecycleRC.PluginID = entry.Manifest.ID
	lifecycleRC.PluginVer = entry.Manifest.Version
	lifecycleRC.ApprovedCaps = toSet(granted)
	lifecycle := "on_install"
	if oldCopy != nil {
		lifecycle = "on_upgrade"
	}
	if _, lerr := m.runLifecycle(ctx, entry, lifecycle, lifecycleRC); lerr != nil {
		m.restore(oldCopy, entry.Manifest.ID, finalDir)
		return nil, lerr
	}
	return map[string]any{"id": entry.Manifest.ID, "version": entry.Manifest.Version, "state": entry.State, "granted_capabilities": granted}, nil
}

func cloneEntry(e *Entry) *Entry {
	if e == nil {
		return nil
	}
	c := *e
	c.Granted = append([]string(nil), e.Granted...)
	c.Previous = nil
	c.grantedSet = toSet(c.Granted)
	return &c
}

func (m *Manager) restore(old *Entry, id, newDir string) {
	m.mu.Lock()
	if old == nil {
		delete(m.entries, id)
		_ = m.st.Delete(pluginsNS, id)
	} else {
		old.pkg = nil
		if old.Dir != "" {
			old.pkg = os.DirFS(old.Dir)
		}
		old.grantedSet = toSet(old.Granted)
		m.entries[id] = old
		_ = m.persist(old)
	}
	delete(m.modules, id)
	if perr := m.recomputeProvidersLocked(); perr != nil {
		m.logf("failed to recompute providers after restore: %v", perr)
	}
	m.mu.Unlock()
	if newDir != "" {
		_ = os.RemoveAll(newDir)
	}
}

func (m *Manager) runLifecycle(ctx context.Context, e *Entry, event string, rc hostapi.RequestContext) (any, *errs.Error) {
	fn := e.Manifest.Entrypoints[event]
	if fn == "" {
		return nil, nil
	}
	mod, err := m.ensureModule(e)
	if err != nil {
		return nil, err
	}
	f, ok := findFunction(mod, fn)
	if !ok {
		return nil, &errs.Error{Code: errs.PluginInvalid, Message: fmt.Sprintf("生命周期入口 %s 指向的函数 %s 不存在", event, fn)}
	}
	limits := e.Manifest.Limits.Effective()
	host := func(c context.Context, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
		return m.bridge.Call(c, rc, name, args)
	}
	vm, verr := nvm.New(mod, nvm.Limits{
		Fuel: limits.FuelPerCall, StackDepth: nvm.MaxStack,
		MemoryBytes: limits.MemoryBytes, Timeout: time.Duration(limits.TimeoutMS) * time.Millisecond,
		MaxOutput: limits.MaxOutputBytes,
	}, host)
	if verr != nil {
		return nil, errs.Wrap(verr)
	}
	if f.Args == 0 {
		return vm.Call(ctx, fn, nil)
	}
	if f.Args == 1 {
		return vm.Call(ctx, fn, []nvm.Value{nvm.Map(map[string]nvm.Value{})})
	}
	return vm.Call(ctx, fn, []nvm.Value{nvm.String(event), nvm.Map(map[string]nvm.Value{})})
}

// Update installs a new candidate version (alias with lifecycle semantics).
func (m *Manager) Update(ctx context.Context, rc hostapi.RequestContext, cand Candidate, approve []string) (map[string]any, *errs.Error) {
	return m.Install(ctx, rc, cand, approve)
}

// Rollback switches back to the saved previous version.
func (m *Manager) Rollback(ctx context.Context, rc hostapi.RequestContext, id string) (map[string]any, *errs.Error) {
	m.mu.Lock()
	e := m.entries[id]
	if e == nil {
		m.mu.Unlock()
		return nil, errs.New(errs.NotFound, "插件不存在")
	}
	if e.Builtin {
		m.mu.Unlock()
		return nil, errs.New(errs.Conflict, "内置插件随核心版本回退")
	}
	if e.Previous == nil {
		m.mu.Unlock()
		return nil, errs.New(errs.Conflict, "没有可回滚的版本")
	}
	prev := e.Previous
	current := cloneEntry(e)
	manifestPrev := prev.Manifest
	// The previous version may have been deleted from disk by an operator.
	if _, err := os.Stat(filepath.Join(prev.Dir, "module.nvm")); err != nil {
		m.mu.Unlock()
		return nil, errs.New(errs.RollbackFailed, "上一版本文件不存在")
	}
	modBytes, err := os.ReadFile(filepath.Join(prev.Dir, "module.nvm"))
	if err != nil {
		m.mu.Unlock()
		return nil, errs.New(errs.RollbackFailed, "无法读取上一版本")
	}
	newPrev := &Previous{
		Version: current.Manifest.Version, Dir: current.Dir, Manifest: current.Manifest,
		ArchiveSHA: current.ArchiveSHA256, KeyID: current.KeyID, Granted: append([]string(nil), current.Granted...),
	}
	restored := &Entry{
		Manifest: manifestPrev, State: StateActive, Dir: prev.Dir, Granted: prev.Granted,
		ArchiveSHA256: prev.ArchiveSHA, KeyID: prev.KeyID,
		InstalledAt: e.InstalledAt, UpdatedAt: time.Now().UTC(), Previous: newPrev,
		pkg: os.DirFS(prev.Dir), module: modBytes, grantedSet: toSet(prev.Granted),
	}
	if aerr := m.checkEntryActivationLocked(restored, e); aerr != nil {
		m.mu.Unlock()
		return nil, aerr
	}
	m.entries[id] = restored
	delete(m.modules, id)
	if perr := m.recomputeProvidersLocked(); perr != nil {
		m.entries[id] = e
		_ = m.recomputeProvidersLocked()
		m.mu.Unlock()
		return nil, perr
	}
	m.mu.Unlock()
	if err := m.persist(restored); err != nil {
		return nil, errs.Wrap(err)
	}
	lifecycleRC := rc
	lifecycleRC.PluginID = id
	lifecycleRC.PluginVer = restored.Manifest.Version
	lifecycleRC.ApprovedCaps = toSet(restored.Granted)
	if _, lerr := m.runLifecycle(ctx, restored, "on_upgrade", lifecycleRC); lerr != nil {
		return nil, lerr
	}
	return map[string]any{"id": id, "version": restored.Manifest.Version, "state": restored.State}, nil
}

// SetEnabled toggles a plugin without removing data or files.
func (m *Manager) SetEnabled(ctx context.Context, rc hostapi.RequestContext, id string, enabled bool) (map[string]any, *errs.Error) {
	m.mu.Lock()
	e := m.entries[id]
	if e == nil {
		m.mu.Unlock()
		return nil, errs.New(errs.NotFound, "插件不存在")
	}
	oldState := e.State
	if enabled {
		if oldState != StateActive {
			probe := cloneEntry(e)
			probe.State = StateActive
			if aerr := m.checkEntryActivationLocked(probe, e); aerr != nil {
				m.mu.Unlock()
				return nil, aerr
			}
		}
	} else if oldState == StateActive {
		if dep := m.providerRequiredByLocked(e); dep != nil {
			m.mu.Unlock()
			return nil, errs.New(errs.Conflict, fmt.Sprintf("插件 %s 提供的系统能力仍被插件 %s 使用，不能停用", id, dep.Manifest.ID))
		}
	}
	if enabled {
		e.State = StateActive
	} else {
		e.State = StateDisabled
	}
	e.UpdatedAt = time.Now().UTC()
	if perr := m.recomputeProvidersLocked(); perr != nil {
		e.State = oldState
		_ = m.recomputeProvidersLocked()
		m.mu.Unlock()
		return nil, perr
	}
	m.mu.Unlock()
	if err := m.persist(e); err != nil {
		m.mu.Lock()
		e.State = oldState
		_ = m.recomputeProvidersLocked()
		m.mu.Unlock()
		return nil, errs.Wrap(err)
	}
	event := "on_enable"
	if !enabled {
		event = "on_disable"
	}
	lifecycleRC := rc
	lifecycleRC.PluginID = id
	lifecycleRC.PluginVer = e.Manifest.Version
	lifecycleRC.ApprovedCaps = toSet(e.Granted)
	if _, lerr := m.runLifecycle(ctx, e, event, lifecycleRC); lerr != nil {
		m.mu.Lock()
		e.State = oldState
		_ = m.recomputeProvidersLocked()
		m.mu.Unlock()
		if perr := m.persist(e); perr != nil {
			m.logf("failed to persist enable/disable rollback: %v", perr)
		}
		return nil, lerr
	}
	return map[string]any{"id": id, "state": e.State}, nil
}

// Remove unregisters a plugin. Builtins are protected and dependents block
// removal. Plugin data and files are preserved by default.
func (m *Manager) Remove(ctx context.Context, id string) (map[string]any, *errs.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[id]
	if e == nil {
		return nil, errs.New(errs.NotFound, "插件不存在")
	}
	if e.Builtin || strings.HasPrefix(id, "core.") {
		return nil, errs.New(errs.Conflict, "核心插件不可卸载")
	}
	if dep := m.providerRequiredByLocked(e); dep != nil {
		return nil, errs.New(errs.Conflict, fmt.Sprintf("插件 %s 提供的系统能力仍被插件 %s 使用，不能卸载", id, dep.Manifest.ID))
	}
	for _, other := range m.entries {
		if other.Manifest.ID == id {
			continue
		}
		for _, dep := range other.Manifest.Dependencies {
			if dep.ID == id {
				return nil, errs.New(errs.Conflict, "插件 "+other.Manifest.ID+" 依赖此插件")
			}
		}
	}
	delete(m.entries, id)
	delete(m.modules, id)
	if perr := m.recomputeProvidersLocked(); perr != nil {
		m.entries[id] = e
		_ = m.recomputeProvidersLocked()
		return nil, perr
	}
	if err := m.st.Delete(pluginsNS, id); err != nil {
		m.entries[id] = e
		_ = m.recomputeProvidersLocked()
		return nil, errs.Wrap(err)
	}
	return map[string]any{"id": id, "removed": true, "data_preserved": true}, nil
}

func (m *Manager) ensureModule(e *Entry) (*nvm.Module, *errs.Error) {
	if e.module == nil {
		if e.pkg != nil {
			b, err := fs.ReadFile(e.pkg, "module.nvm")
			if err != nil {
				return nil, errs.New(errs.PluginInvalid, "无法读取 module.nvm")
			}
			e.module = b
		} else {
			return nil, errs.New(errs.PluginInvalid, "插件模块不存在")
		}
	}
	m.mu.RLock()
	c := m.modules[e.Manifest.ID]
	m.mu.RUnlock()
	if c != nil && c.mod != nil {
		return c.mod, nil
	}
	mod, err := nvm.Decode(e.module)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.modules[e.Manifest.ID]; c != nil && c.mod != nil {
		return c.mod, nil
	}
	m.modules[e.Manifest.ID] = &cachedModule{mod: mod, loaded: time.Now()}
	m.evictLocked()
	return mod, nil
}

func (m *Manager) evictLocked() {
	const maxCache = 16
	for id, c := range m.modules {
		if c == nil {
			delete(m.modules, id)
		}
	}
	if len(m.modules) <= maxCache {
		return
	}
	ids := make([]string, 0, len(m.modules))
	for id, c := range m.modules {
		if c != nil {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		return m.modules[ids[i]].loaded.Before(m.modules[ids[j]].loaded)
	})
	evict := len(ids) - maxCache
	if evict <= 0 {
		return
	}
	for _, id := range ids[:evict] {
		delete(m.modules, id)
	}
}

func findFunction(mod *nvm.Module, name string) (nvm.Function, bool) {
	for _, f := range mod.Functions {
		if f.Name == name {
			return f, true
		}
	}
	return nvm.Function{}, false
}

// Invoke calls one plugin entrypoint. The user capability check and approved
// plugin capability check are recomputed for every call.
func (m *Manager) Invoke(ctx context.Context, user rbac.User, requestID, pluginID, method string, args map[string]any) (any, *errs.Error) {
	if !rbac.HasCapability(user, "plugin.invoke") {
		return nil, errs.New(errs.PermissionDenied, "当前用户没有调用插件的能力")
	}
	m.mu.RLock()
	e := m.entries[pluginID]
	var approved map[string]bool
	if e != nil {
		approved = toSet(e.Granted)
	}
	m.mu.RUnlock()
	if e == nil {
		return nil, errs.New(errs.NotFound, "插件不存在")
	}
	if e.State != StateActive {
		return nil, errs.New(errs.PluginIncompatible, "插件当前未启用")
	}
	mod, merr := m.ensureModule(e)
	if merr != nil {
		return nil, merr
	}
	fnName := ""
	useAPI := false
	if v := e.Manifest.Entrypoints[method]; v != "" {
		fnName = v
	} else if _, ok := findFunction(mod, method); ok {
		fnName = method
	} else if v := e.Manifest.Entrypoints["api"]; v != "" {
		fnName = v
		useAPI = true
	}
	if fnName == "" {
		return nil, errs.New(errs.NotFound, "插件方法不存在")
	}
	fn, ok := findFunction(mod, fnName)
	if !ok {
		return nil, errs.New(errs.PluginInvalid, "入口函数不存在: "+fnName)
	}
	rc := hostapi.RequestContext{
		PluginID: pluginID, PluginVer: e.Manifest.Version, UserID: user.Username,
		Role: string(user.Role), RequestID: requestID,
		Capabilities: rbac.CapabilityMap(user), ApprovedCaps: approved,
	}
	var vmArgs []nvm.Value
	argMap := nvm.FromInterface(args)
	switch {
	case fn.Args == 0:
	case fn.Args == 1:
		vmArgs = []nvm.Value{argMap}
	case fn.Args == 2 && useAPI:
		vmArgs = []nvm.Value{nvm.String(method), argMap}
	case fn.Args == 2 && !useAPI:
		vmArgs = []nvm.Value{nvm.String(method), argMap}
	default:
		return nil, errs.New(errs.PluginInvalid, "入口函数参数个数不受支持")
	}
	out, err := m.runEntrypoint(ctx, e, mod, fnName, vmArgs, rc)
	if err != nil {
		if err.Code == errs.PluginRuntimeError || err.Code == errs.PluginHostDenied {
			m.logf("plugin call failed: plugin=%s version=%s method=%s request=%s code=%s", pluginID, e.Manifest.Version, method, requestID, err.Code)
		}
		return nil, err
	}
	return out, nil
}

// runEntrypoint hosts one already-resolved entrypoint function in a fresh VM
// using the plugin manifest limits and the supplied RequestContext. Callers
// must not hold manager locks while it executes.
func (m *Manager) runEntrypoint(ctx context.Context, e *Entry, mod *nvm.Module, fnName string, vmArgs []nvm.Value, rc hostapi.RequestContext) (any, *errs.Error) {
	limits := e.Manifest.Limits.Effective()
	host := func(c context.Context, name string, hargs []nvm.Value) (nvm.Value, *errs.Error) {
		return m.bridge.Call(c, rc, name, hargs)
	}
	vm, verr := nvm.New(mod, nvm.Limits{
		Fuel: limits.FuelPerCall, StackDepth: nvm.MaxStack,
		MemoryBytes: limits.MemoryBytes, Timeout: time.Duration(limits.TimeoutMS) * time.Millisecond,
		MaxOutput: limits.MaxOutputBytes,
	}, host)
	if verr != nil {
		return nil, errs.Wrap(verr)
	}
	out, err := vm.Call(ctx, fnName, vmArgs)
	if err != nil {
		return nil, err
	}
	res := out.Interface()
	if b, jerr := json.Marshal(res); jerr == nil && int64(len(b)) > limits.MaxOutputBytes {
		return nil, errs.New(errs.PluginMemoryLimit, "插件返回数据超过大小限制")
	}
	return res, nil
}

// UIFile returns a file from the active plugin's UI or asset directory.
func (m *Manager) UIFile(pluginID, rel string) (fs.File, string, *errs.Error) {
	e, ok := m.lookup(pluginID)
	if !ok || e.State != StateActive {
		return nil, "", errs.New(errs.NotFound, "插件不存在或未启用")
	}
	if e.pkg == nil {
		return nil, "", errs.New(errs.PluginInvalid, "插件文件不可用")
	}
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
	if rel == "" || rel == "." {
		if e.Manifest.UI != nil {
			rel = e.Manifest.UI.Entry
		}
	}
	if rel == "ui" || strings.HasSuffix(rel, "/") {
		rel = path.Join(rel, "index.html")
	}
	if !strings.HasPrefix(rel, "ui/") && !strings.HasPrefix(rel, "assets/") {
		return nil, "", errs.New(errs.PermissionDenied, "只允许访问插件 UI 静态资源")
	}
	f, err := e.pkg.Open(rel)
	if err != nil {
		return nil, "", errs.New(errs.NotFound, "资源不存在")
	}
	return f, rel, nil
}

// Navigation returns active plugin menu contributions filtered by the current
// user's capabilities and plugin approvals.
type NavGroup struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Icon  string    `json:"icon"`
	Order int       `json:"order"`
	Items []NavItem `json:"items"`
}

type NavItem struct {
	Key                  string   `json:"key"`
	PluginID             string   `json:"plugin_id"`
	PluginVersion        string   `json:"plugin_version"`
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	TitleKey             string   `json:"title_key,omitempty"`
	Icon                 string   `json:"icon"`
	Route                string   `json:"route"`
	RoutePath            string   `json:"route_path"`
	Order                int      `json:"order"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
}

func (m *Manager) Navigation(caps map[string]bool) []NavGroup {
	groups := map[string]*NavGroup{}
	for id, g := range manifest.OfficialGroups {
		groups[id] = &NavGroup{ID: g.ID, Title: g.Title, Icon: g.Icon, Order: g.Order}
	}
	m.mu.RLock()
	entries := make([]*Entry, 0, len(m.entries))
	for _, e := range m.entries {
		if e.State == StateActive {
			entries = append(entries, e)
		}
	}
	m.mu.RUnlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].Manifest.ID < entries[j].Manifest.ID })
	for _, e := range entries {
		if e.Manifest.UI == nil || e.Manifest.UI.Navigation == nil {
			continue
		}
		n := e.Manifest.UI.Navigation
		gid := n.GroupID
		if n.Group != nil {
			gid = n.Group.ID
			if _, exists := groups[gid]; !exists {
				groups[gid] = &NavGroup{ID: n.Group.ID, Title: n.Group.Title, Icon: n.Group.Icon, Order: n.Group.Order}
			}
		}
		g := groups[gid]
		if g == nil {
			continue
		}
		for _, it := range n.Items {
			if !allCaps(caps, it.RequiredCapabilities) {
				continue
			}
			approved := toSet(e.Granted)
			if !allCaps(approved, it.RequiredCapabilities) {
				continue
			}
			g.Items = append(g.Items, NavItem{
				Key: e.Manifest.ID + "/" + it.ID, PluginID: e.Manifest.ID,
				PluginVersion: e.Manifest.Version, ID: it.ID, Title: it.Title, TitleKey: it.TitleKey,
				Icon: it.Icon, Route: it.Route,
				RoutePath: "/plugins/" + e.Manifest.ID + "/" + it.Route,
				Order:     it.Order, RequiredCapabilities: append([]string(nil), it.RequiredCapabilities...),
			})
		}
	}
	out := make([]NavGroup, 0, len(groups))
	for _, g := range groups {
		if len(g.Items) == 0 {
			continue
		}
		sort.SliceStable(g.Items, func(i, j int) bool {
			if g.Items[i].Order != g.Items[j].Order {
				return g.Items[i].Order < g.Items[j].Order
			}
			if g.Items[i].Title != g.Items[j].Title {
				return g.Items[i].Title < g.Items[j].Title
			}
			return g.Items[i].Key < g.Items[j].Key
		})
		out = append(out, *g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func allCaps(have map[string]bool, need []string) bool {
	for _, c := range need {
		if !have[c] {
			return false
		}
	}
	return true
}

func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := copyLimited(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	_ = os.RemoveAll(src)
	return nil
}

func copyLimited(dst *os.File, src *os.File) (int64, error) {
	buf := make([]byte, 64*1024)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}

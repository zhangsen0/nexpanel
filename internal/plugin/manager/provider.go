package manager

import (
	"context"
	"fmt"
	"sort"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

// providerBinding is the active routing record for one provided capability.
// It is immutable once published in Manager.providers.
type providerBinding struct {
	PluginID   string
	Capability string
	Version    string // provider capability version
	Entrypoint string // key in the provider manifest Entrypoints map
	Operations map[string]bool
}

// buildProviderRegistry computes the active provider map from a set of
// entries. Only active entries export capabilities. At most one active plugin
// may provide a capability.
func buildProviderRegistry(entries map[string]*Entry) (map[string]providerBinding, *errs.Error) {
	reg := make(map[string]providerBinding)
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := entries[id]
		if e == nil || e.State != StateActive {
			continue
		}
		for _, p := range e.Manifest.Provides {
			if existing, ok := reg[p.Capability]; ok {
				return nil, errs.New(errs.Conflict, fmt.Sprintf(
					"能力 %s 存在多个启用中的提供者: %s 与 %s", p.Capability, existing.PluginID, e.Manifest.ID))
			}
			ops := make(map[string]bool, len(p.Operations))
			for _, op := range p.Operations {
				ops[op] = true
			}
			reg[p.Capability] = providerBinding{
				PluginID: e.Manifest.ID, Capability: p.Capability, Version: p.Version,
				Entrypoint: p.Entrypoint, Operations: ops,
			}
		}
	}
	return reg, nil
}

// recomputeProvidersLocked rebuilds the active provider routing table. The
// caller must hold Manager.mu for writing.
func (m *Manager) recomputeProvidersLocked() *errs.Error {
	reg, err := buildProviderRegistry(m.entries)
	if err != nil {
		return err
	}
	m.providers = reg
	return nil
}

// checkEntryActivationLocked validates that activating candidate (replacing
// existing, which has the same ID when non-nil) would leave the provider
// registry conflict-free and all affected consumer requirements satisfied.
// The caller must hold Manager.mu for writing.
func (m *Manager) checkEntryActivationLocked(candidate, existing *Entry) *errs.Error {
	prospective := make(map[string]*Entry, len(m.entries)+1)
	for id, e := range m.entries {
		if id == candidate.Manifest.ID {
			continue
		}
		prospective[id] = e
	}
	prospective[candidate.Manifest.ID] = candidate
	reg, err := buildProviderRegistry(prospective)
	if err != nil {
		return err
	}
	// An active consumer must have a satisfying active provider for each of
	// its declared requirements.
	for _, req := range candidate.Manifest.Requires {
		b, ok := reg[req.Capability]
		if !ok {
			return errs.New(errs.PluginIncompatible, fmt.Sprintf(
				"插件 %s 需要提供者能力 %s，当前没有启用中的提供者", candidate.Manifest.ID, req.Capability))
		}
		if !manifest.CapabilitySatisfies(b.Version, req.Version) {
			return errs.New(errs.PluginIncompatible, fmt.Sprintf(
				"插件 %s 需要提供者能力 %s 版本 >= %s，当前提供者 %s 版本为 %s",
				candidate.Manifest.ID, req.Capability, req.Version, b.PluginID, b.Version))
		}
	}
	// When this entry provides capabilities (or used to), active consumers of
	// those capabilities must remain satisfied by the new provider version.
	scope := make(map[string]bool)
	for _, p := range candidate.Manifest.Provides {
		scope[p.Capability] = true
	}
	if existing != nil {
		for _, p := range existing.Manifest.Provides {
			scope[p.Capability] = true
		}
	}
	if len(scope) == 0 {
		return nil
	}
	ids := make([]string, 0, len(m.entries))
	for id := range m.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		other := m.entries[id]
		if other == nil || id == candidate.Manifest.ID || other.State != StateActive {
			continue
		}
		for _, req := range other.Manifest.Requires {
			if !scope[req.Capability] {
				continue
			}
			b, ok := reg[req.Capability]
			if !ok || !manifest.CapabilitySatisfies(b.Version, req.Version) {
				return errs.New(errs.Conflict, fmt.Sprintf(
					"此变更会破坏启用中的消费者 %s 对能力 %s（版本 >= %s）的要求",
					other.Manifest.ID, req.Capability, req.Version))
			}
		}
	}
	return nil
}

// providerRequiredByLocked returns an installed plugin that requires one of
// the capabilities provided by e, or nil. Removal and disabling are blocked
// while any installed consumer (active or disabled) still requires one of the
// capabilities; removal is additionally blocked by dependencies separately.
// The caller must hold Manager.mu.
func (m *Manager) providerRequiredByLocked(e *Entry) *Entry {
	if e == nil || len(e.Manifest.Provides) == 0 {
		return nil
	}
	provided := make(map[string]bool, len(e.Manifest.Provides))
	for _, p := range e.Manifest.Provides {
		provided[p.Capability] = true
	}
	ids := make([]string, 0, len(m.entries))
	for id := range m.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		other := m.entries[id]
		if other == nil || id == e.Manifest.ID {
			continue
		}
		for _, req := range other.Manifest.Requires {
			if provided[req.Capability] {
				return other
			}
		}
	}
	return nil
}

// ResolveProvider reports the active provider plugin and capability version
// for capability. ok is false when no active provider currently serves it.
func (m *Manager) ResolveProvider(capability string) (pluginID, version string, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, found := m.providers[capability]
	if !found {
		return "", "", false
	}
	return b.PluginID, b.Version, true
}

// InvokeProvider routes one provided capability operation to the active
// provider plugin. The outer Broker has already authorized the original user
// and consumer for the provided capability; this call executes with the
// provider plugin's own granted capabilities as service authority while
// retaining the original user identity for audit. fileRootsPluginID selects
// the plugin whose approved filesystem roots apply (empty means the provider
// itself); the caller passes the consumer plugin id so provider forwarders do
// not widen file scope.
func (m *Manager) InvokeProvider(ctx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error) {
	m.mu.RLock()
	binding, ok := m.providers[capability]
	var e *Entry
	active := false
	if ok {
		e = m.entries[binding.PluginID]
		if e != nil {
			active = e.State == StateActive
		}
	}
	m.mu.RUnlock()
	if !ok || e == nil || !active {
		return nil, errs.New(errs.Unsupported, "没有启用中的提供者能力: "+capability)
	}
	if !binding.Operations[operation] {
		return nil, errs.New(errs.CapabilityDenied, fmt.Sprintf(
			"提供者 %s 的能力 %s 未声明操作 %s", e.Manifest.ID, capability, operation))
	}
	if binding.Entrypoint == "" {
		return nil, errs.New(errs.PluginInvalid, "提供者能力未声明入口: "+capability)
	}
	fnName, exists := e.Manifest.Entrypoints[binding.Entrypoint]
	if !exists || fnName == "" {
		return nil, errs.New(errs.PluginInvalid, fmt.Sprintf(
			"提供者 %s 的入口 %s 未声明", e.Manifest.ID, binding.Entrypoint))
	}
	mod, merr := m.ensureModule(e)
	if merr != nil {
		return nil, merr
	}
	fn, found := findFunction(mod, fnName)
	if !found {
		return nil, errs.New(errs.PluginInvalid, "提供者入口函数不存在: "+fnName)
	}
	if fn.Args != 1 {
		return nil, errs.New(errs.PluginInvalid, fmt.Sprintf(
			"提供者入口函数 %s 必须接受一个参数", fnName))
	}
	if args == nil {
		args = map[string]any{}
	}
	payload := map[string]any{
		"capability": capability,
		"operation":  operation,
		"args":       args,
	}
	// Service authority: the provider calls the host with its own approved
	// capabilities. The original user identity and request id are retained
	// for audit, and the caller's file-root scope is preserved via
	// FileRootsPluginID.
	approved := toSet(e.Granted)
	rc := hostapi.RequestContext{
		PluginID:          e.Manifest.ID,
		PluginVer:         e.Manifest.Version,
		FileRootsPluginID: fileRootsPluginID,
		UserID:            userID,
		Role:              role,
		RequestID:         requestID,
		Capabilities:      approved,
		ApprovedCaps:      toSet(e.Granted),
	}
	out, err := m.runEntrypoint(ctx, e, mod, fnName, []nvm.Value{nvm.FromInterface(payload)}, rc)
	if err != nil {
		if err.Code == errs.PluginRuntimeError || err.Code == errs.PluginHostDenied {
			m.logf("provider call failed: provider=%s version=%s capability=%s operation=%s caller=%s request=%s code=%s",
				e.Manifest.ID, e.Manifest.Version, capability, operation, callerPluginID, requestID, err.Code)
		}
		return nil, err
	}
	return out, nil
}

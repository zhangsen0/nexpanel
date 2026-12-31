package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhangsen0/nexpanel/internal/audit"
	"github.com/zhangsen0/nexpanel/internal/capability"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/rbac"
)

const preinstallMarkerNS = "core.plugin_preinstall"

// preinstallCorePluginIDs is the official plugin set installed automatically
// during panel setup. These IDs are preinstalled from the trusted official
// market at the latest stable version; no plugin implementation is embedded
// in the core binary.
var preinstallCorePluginIDs = []string{
	"core.backup-service",
	"core.container-service",
	"core.dashboard",
	"core.database-service",
	"core.file-manager",
	"core.plugin-center",
	"core.process-manager",
	"core.task-center",
	"core.user-service",
}

type preinstallMarker struct {
	Completed bool `json:"completed"`
}

// EnsurePreinstalledCorePlugins installs missing official core plugins from
// the trusted official market. It only auto-installs the bootstrap set on the
// first run (or when a new core plugin ID is introduced). Existing plugins are
// never replaced, so market-selected or previously updated versions persist
// across core updates. A per-plugin completion marker also prevents a plugin
// that the administrator removed later from being silently reinstalled.
func (a *App) EnsurePreinstalledCorePlugins(ctx context.Context) error {
	if a == nil || a.Plugins == nil || a.Market == nil || a.Store == nil {
		return errors.New("core plugin preinstall requires the plugin and market services")
	}
	var missing []string
	for _, id := range preinstallCorePluginIDs {
		var marker preinstallMarker
		completed, err := a.Store.GetJSON(preinstallMarkerNS, id, &marker)
		if err != nil {
			return fmt.Errorf("read preinstall marker for %s: %w", id, err)
		}
		if completed && marker.Completed {
			continue
		}
		if _, installed := a.Plugins.Get(id); installed {
			if err := a.Store.Put(preinstallMarkerNS, id, preinstallMarker{Completed: true}); err != nil {
				return fmt.Errorf("write preinstall marker for %s: %w", id, err)
			}
			continue
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return nil
	}
	if _, e := a.Market.Refresh(ctx, "official"); e != nil {
		return fmt.Errorf("refresh official market for core plugin preinstall: %s", e.Message)
	}
	sc := capability.Context{
		UserID: "system:preinstall", Role: rbac.RoleOwner, RequestID: "preinstall",
		Capabilities: rbac.CapabilityMap(rbac.User{Role: rbac.RoleOwner}),
	}
	var firstErr error
	for _, id := range missing {
		res, e := a.Market.InstallOfficial(ctx, sc, id, "", []string{"*"})
		if e != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("preinstall %s: %s", id, e.Message)
			}
			a.recordPreinstallAudit(id, "failure", e.Code)
			if a.Log != nil {
				a.Log.Warn("core plugin preinstall failed", "plugin", id, "error", e.Message)
			}
			continue
		}
		if err := a.Store.Put(preinstallMarkerNS, id, preinstallMarker{Completed: true}); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("write preinstall marker for %s: %w", id, err)
			}
			continue
		}
		a.recordPreinstallAudit(id, "success", "")
		if a.Log != nil {
			version := ""
			if m, ok := res.(map[string]any); ok {
				if v, ok := m["version"].(string); ok {
					version = v
				}
			}
			a.Log.Info("preinstalled core plugin", "plugin", id, "version", version)
		}
	}
	return firstErr
}

// EnsureUpdatedOfficialCorePlugins upgrades every installed official core
// plugin to the latest compatible stable version from the trusted official
// market. It is called automatically after the panel core version changes
// (for example after an in-panel update), so core plugins stay in lockstep
// with the panel. Administrator-removed plugins are not reinstalled.
func (a *App) EnsureUpdatedOfficialCorePlugins(ctx context.Context) error {
	if a == nil || a.Plugins == nil || a.Market == nil || a.Store == nil {
		return errors.New("core plugin update requires the plugin and market services")
	}
	if _, e := a.Market.Refresh(ctx, "official"); e != nil {
		return fmt.Errorf("refresh official market for core plugin update: %s", e.Message)
	}
	raw, e := a.Market.Plugins(ctx)
	if e != nil {
		return fmt.Errorf("list market plugins: %s", e.Message)
	}
	views, _ := raw.([]MarketPluginView)
	byID := make(map[string]MarketPluginView, len(views))
	for _, v := range views {
		if v.SourceID == "official" {
			byID[v.ID] = v
		}
	}
	sc := capability.Context{
		UserID: "system:core-update", Role: rbac.RoleOwner, RequestID: "core-update",
		Capabilities: rbac.CapabilityMap(rbac.User{Role: rbac.RoleOwner}),
	}
	var firstErr error
	for _, id := range preinstallCorePluginIDs {
		entry, installed := a.Plugins.Get(id)
		if !installed || entry == nil {
			continue
		}
		current := entry.Manifest.Version
		view, ok := byID[id]
		if !ok {
			continue
		}
		latest := ""
		for _, v := range view.Versions {
			if !v.Compatible || v.Channel != "stable" {
				continue
			}
			if latest == "" || manifest.CompareSemver(v.Version, latest) > 0 {
				latest = v.Version
			}
		}
		if latest == "" || manifest.CompareSemver(latest, current) <= 0 {
			continue
		}
		res, ie := a.Market.InstallOfficial(ctx, sc, id, latest, []string{"*"})
		if ie != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("update core plugin %s to %s: %s", id, latest, ie.Message)
			}
			a.recordCoreUpdateAudit(id, latest, "failure", ie.Code)
			if a.Log != nil {
				a.Log.Warn("core plugin auto update failed", "plugin", id, "version", latest, "error", ie.Message)
			}
			continue
		}
		a.recordCoreUpdateAudit(id, latest, "success", "")
		if a.Log != nil {
			version := latest
			if m, ok := res.(map[string]any); ok {
				if v, ok := m["version"].(string); ok && v != "" {
					version = v
				}
			}
			a.Log.Info("auto updated core plugin", "plugin", id, "from", current, "to", version)
		}
	}
	return firstErr
}

func (a *App) recordCoreUpdateAudit(id, version, result, code string) {
	if a.Audit == nil {
		return
	}
	a.Audit.Record(audit.Event{
		Time: time.Now().UTC(), RequestID: "core-update", UserID: "system:core-update",
		Role: string(rbac.RoleOwner), Capability: "plugin.update", Operation: "auto-update",
		Target: id + "@" + version, Result: result, ErrorCode: code,
	})
}

func (a *App) recordPreinstallAudit(id, result, code string) {
	if a.Audit == nil {
		return
	}
	a.Audit.Record(audit.Event{
		Time: time.Now().UTC(), RequestID: "preinstall", UserID: "system:preinstall",
		Role: string(rbac.RoleOwner), Capability: "plugin.install", Operation: "preinstall",
		Target: id, Result: result, ErrorCode: code,
	})
}

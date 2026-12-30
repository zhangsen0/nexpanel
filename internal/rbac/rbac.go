// Package rbac implements NexPanel's fixed role model and capability checks.
package rbac

import "sort"

type Role string

const (
	RoleOwner    Role = "owner"
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
	RoleAuditor  Role = "auditor"
	RoleReadOnly Role = "readonly"
)

// User is the non-secret identity persisted by the auth package.
type User struct {
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name,omitempty"`
	Role        Role     `json:"role"`
	ExtraCaps   []string `json:"extra_capabilities,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
}

// Capabilities understood by the core. Plugins may declare additional
// capabilities for their own use, but only these can reach the core host.
var Capabilities = []string{
	"system.info.read",
	"system.capabilities.read",
	"system.metrics.read",
	"system.disk.read",
	"system.process.read",
	"system.process.signal",
	"system.service.read",
	"system.service.control",
	"system.network.read",
	"system.network.apply",
	"system.firewall.read",
	"system.firewall.apply",
	"system.scheduler.read",
	"system.scheduler.apply",
	"package.query",
	"package.install",
	"filesystem.list",
	"filesystem.stat",
	"filesystem.read",
	"filesystem.write",
	"filesystem.mkdir",
	"filesystem.delete",
	"filesystem.rename",
	"filesystem.permissions.read",
	"filesystem.permissions.write",
	"filesystem.acl.read",
	"filesystem.acl.write",
	"tasks.read",
	"tasks.cancel",
	"logs.read",
	"ssh.session",
	"audit.read",
	"market.read",
	"market.manage",
	"market.refresh",
	"plugin.read",
	"plugin.invoke",
	"plugin.install",
	"plugin.update",
	"update.read",
	"update.apply",
	"system.settings.read",
	"system.settings.write",
	"user.manage",
	// Core service primitives used by official provider plugins.
	"container.runtime",
	"database.client",
	"system.account.read",
	"system.account.write",
	"filesystem.stream",
	"filesystem.archive",
	"filesystem.copy",
	"filesystem.hash",
	"filesystem.transfer",
	// Provider capabilities (implementations are service plugins).
	"container.read",
	"container.control",
	"container.create",
	"database.read",
	"database.manage",
	"system.user.read",
	"system.user.write",
	"system.group.read",
	"system.group.write",
	"backup.stream",
	"backup.archive",
	"backup.transfer",
	"backup.copy",
	"backup.hash",
}

var known = func() map[string]bool {
	m := make(map[string]bool, len(Capabilities))
	for _, c := range Capabilities {
		m[c] = true
	}
	return m
}()

// ProviderCapabilities are Host API capabilities implemented by service
// plugins rather than the core binary. Core still owns their permission names,
// schema and approval checks.
var ProviderCapabilities = []string{
	"container.read",
	"container.control",
	"container.create",
	"database.read",
	"database.manage",
	"system.user.read",
	"system.user.write",
	"system.group.read",
	"system.group.write",
	"backup.stream",
	"backup.archive",
	"backup.transfer",
	"backup.copy",
	"backup.hash",
}

var providerKnown = func() map[string]bool {
	m := make(map[string]bool, len(ProviderCapabilities))
	for _, c := range ProviderCapabilities {
		m[c] = true
	}
	return m
}()

// IsKnown reports whether a capability is known to the core permission model
// (implemented by the core or by a service provider plugin).
func IsKnown(c string) bool { return known[c] }

// IsProviderCapability reports whether a capability is implemented by a
// provider plugin instead of the core.
func IsProviderCapability(c string) bool { return providerKnown[c] }

// ProviderSet returns a copy of the provider capability set.
func ProviderSet() map[string]bool {
	out := make(map[string]bool, len(providerKnown))
	for k, v := range providerKnown {
		out[k] = v
	}
	return out
}

// KnownSet returns a copy suitable for manifest validation.
func KnownSet() map[string]bool {
	out := make(map[string]bool, len(known))
	for k, v := range known {
		out[k] = v
	}
	return out
}

var readOnlyCaps = []string{
	"system.info.read", "system.capabilities.read", "system.metrics.read", "system.process.read",
	"system.disk.read",
	"system.service.read", "system.network.read", "system.firewall.read",
	"system.scheduler.read",
	"package.query", "filesystem.list", "filesystem.stat", "filesystem.read", "tasks.read",
	"filesystem.permissions.read", "filesystem.acl.read",
	"container.read", "database.read", "system.user.read", "system.group.read",
	"backup.hash",
	"logs.read", "market.read", "plugin.read", "plugin.invoke", "update.read",
	"system.settings.read",
}

func setOf(caps ...string) map[string]bool {
	m := make(map[string]bool, len(caps))
	for _, c := range caps {
		m[c] = true
	}
	return m
}

var roleCaps = map[Role]map[string]bool{
	RoleOwner:    nil, // wildcard
	RoleAdmin:    adminCaps(),
	RoleOperator: operatorCaps(),
	RoleAuditor:  auditorCaps(),
	RoleReadOnly: setOf(readOnlyCaps...),
}

func adminCaps() map[string]bool {
	m := setOf(Capabilities...)
	delete(m, "user.manage")
	delete(m, "update.apply")
	return m
}

func operatorCaps() map[string]bool {
	m := setOf(readOnlyCaps...)
	for _, c := range []string{
		"filesystem.write", "filesystem.mkdir", "filesystem.delete", "filesystem.rename",
		"system.process.signal", "system.service.control", "tasks.cancel",
		"container.control",
	} {
		m[c] = true
	}
	return m
}

func auditorCaps() map[string]bool {
	m := setOf(readOnlyCaps...)
	m["audit.read"] = true
	return m
}

// ValidRole reports whether r is a role in the frozen role model.
func ValidRole(r Role) bool {
	_, ok := roleCaps[r]
	return ok
}

// RoleCapabilities returns a sorted copy of the capabilities granted by role.
// Owner is represented by every known core capability.
func RoleCapabilities(r Role) []string {
	if r == RoleOwner {
		out := append([]string(nil), Capabilities...)
		sort.Strings(out)
		return out
	}
	m := roleCaps[r]
	out := make([]string, 0, len(m))
	for c := range m {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// HasCapability checks the fixed role capability set plus user-specific grants.
func HasCapability(u User, capability string) bool {
	if u.Disabled {
		return false
	}
	if u.Role == RoleOwner {
		return true
	}
	if m, ok := roleCaps[u.Role]; ok && m[capability] {
		return true
	}
	for _, c := range u.ExtraCaps {
		if c == capability {
			return true
		}
	}
	return false
}

// CapabilityMap returns a snapshot used by the host API bridge. It is
// recomputed per request, never stored in the plugin manifest.
func CapabilityMap(u User) map[string]bool {
	out := make(map[string]bool)
	if u.Disabled {
		return out
	}
	if u.Role == RoleOwner {
		for _, c := range Capabilities {
			out[c] = true
		}
		for _, c := range u.ExtraCaps {
			out[c] = true
		}
		return out
	}
	for c := range roleCaps[u.Role] {
		out[c] = true
	}
	for _, c := range u.ExtraCaps {
		out[c] = true
	}
	return out
}

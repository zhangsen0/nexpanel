// Package osadapter defines the platform independent operating system
// capability interface. Plugins never see which native mechanism backs a
// capability; unavailable operations must return UNSUPPORTED with a reason.
//
// The frozen types live in the leaf package internal/osadapter/contract so
// that the platform implementations can satisfy the interface without an
// import cycle through the constructors in this package. They are re-exported
// here as type aliases; the API and all method signatures are unchanged.
package osadapter

import (
	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

type (
	OSIdentity       = contract.OSIdentity
	Capability       = contract.Capability
	CapabilityReport = contract.CapabilityReport
	Metrics          = contract.Metrics
	DiskInfo         = contract.DiskInfo
	FileEntry        = contract.FileEntry
	FilePermissions  = contract.FilePermissions
	ACLEntry         = contract.ACLEntry
	ProcessFilter    = contract.ProcessFilter
	ProcessInfo      = contract.ProcessInfo
	ServiceInfo      = contract.ServiceInfo
	InterfaceInfo    = contract.InterfaceInfo
	RouteInfo        = contract.RouteInfo
	FirewallInfo     = contract.FirewallInfo
	ScheduledTask    = contract.ScheduledTask
	PackageManager   = contract.PackageManager
	PackageInfo      = contract.PackageInfo
	UserInfo         = contract.UserInfo
	GroupInfo        = contract.GroupInfo
	UserChange       = contract.UserChange
	GroupChange      = contract.GroupChange
	NetworkPlan      = contract.NetworkPlan
	FirewallRule     = contract.FirewallRule
	FirewallRuleset  = contract.FirewallRuleset
	Adapter          = contract.Adapter
)

// Unsupported builds the canonical error. It must never pretend success.
func Unsupported(platform, capability, reason string) *errs.Error {
	return contract.Unsupported(platform, capability, reason)
}

// Failed wraps a native failure without leaking raw command output into the
// stable API contract.
func Failed(platform, capability string, native any) *errs.Error {
	return contract.Failed(platform, capability, native)
}

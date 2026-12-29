// Package contract holds the frozen, platform independent OS adapter
// interface. It is a leaf package so platform implementations can satisfy the
// interface without an import cycle through osadapter.New. Package osadapter
// re-exports every type as an alias.
package contract

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

type OSIdentity struct {
	OS       string `json:"os"`
	Distro   string `json:"distro"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
	Kernel   string `json:"kernel"`
	IsAdmin  bool   `json:"is_admin"`
}

type Capability struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

type CapabilityReport struct {
	OS           string                `json:"os"`
	Distro       string                `json:"distro"`
	Version      string                `json:"version"`
	Arch         string                `json:"arch"`
	Capabilities map[string]Capability `json:"capabilities"`
}

type Metrics struct {
	Timestamp     time.Time `json:"timestamp"`
	UptimeSeconds uint64    `json:"uptime_seconds"`
	Load1         float64   `json:"load1"`
	Load5         float64   `json:"load5"`
	Load15        float64   `json:"load15"`
	CPUPercent    float64   `json:"cpu_percent"`
	CPUCount      int       `json:"cpu_count"`
	MemTotal      uint64    `json:"mem_total_bytes"`
	MemAvailable  uint64    `json:"mem_available_bytes"`
	MemUsed       uint64    `json:"mem_used_bytes"`
	MemPercent    float64   `json:"mem_percent"`
	SwapTotal     uint64    `json:"swap_total_bytes"`
	SwapUsed      uint64    `json:"swap_used_bytes"`
	DiskTotal     uint64    `json:"disk_total_bytes"`
	DiskUsed      uint64    `json:"disk_used_bytes"`
	DiskPercent   float64   `json:"disk_percent"`
	NetRxBytes    uint64    `json:"net_rx_bytes"`
	NetTxBytes    uint64    `json:"net_tx_bytes"`
	ProcessCount  int       `json:"process_count"`
}

type DiskInfo struct {
	Device     string  `json:"device"`
	MountPoint string  `json:"mount_point"`
	Filesystem string  `json:"filesystem"`
	Total      uint64  `json:"total_bytes"`
	Used       uint64  `json:"used_bytes"`
	Available  uint64  `json:"available_bytes"`
	UsedPct    float64 `json:"used_percent"`
}

type FileEntry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	IsDir     bool      `json:"is_dir"`
	IsSymlink bool      `json:"is_symlink"`
	Size      int64     `json:"size"`
	Mode      string    `json:"mode"`
	ModTime   time.Time `json:"mod_time"`
	Owner     string    `json:"owner,omitempty"`
	Group     string    `json:"group,omitempty"`
	Target    string    `json:"symlink_target,omitempty"`
}

// FilePermissions is the portable permission view of a filesystem object.
// Mode uses octal text (for example "0644"); Owner and Group are account
// names or numeric IDs. On Windows the ACL is the authoritative permission
// model and Mode is a best-effort read-only projection.
type FilePermissions struct {
	Mode  string `json:"mode,omitempty"`
	Owner string `json:"owner,omitempty"`
	Group string `json:"group,omitempty"`
}

// ACLEntry is one access-control entry. Principal uses the platform's native
// principal notation (Linux "u:name"/"g:name"/"m"/"o"/"u"/"g"; Windows account
// name or SID). Permissions is platform ACL permission text (Linux "rwx" and
// Windows icacls-style tokens such as "F", "M", "RX"). Type is "allow" or
// "deny" (Linux has no deny entries). Inherited is true for inherited ACEs.
type ACLEntry struct {
	Principal   string `json:"principal"`
	Type        string `json:"type,omitempty"`
	Permissions string `json:"permissions"`
	Inherited   bool   `json:"inherited,omitempty"`
}

type ProcessFilter struct {
	Query string `json:"query,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type ProcessInfo struct {
	PID        int     `json:"pid"`
	PPID       int     `json:"ppid"`
	Name       string  `json:"name"`
	User       string  `json:"user,omitempty"`
	State      string  `json:"state"`
	CPUPercent float64 `json:"cpu_percent"`
	MemoryRSS  uint64  `json:"memory_rss_bytes"`
	Command    string  `json:"command"`
	StartedAt  string  `json:"started_at,omitempty"`
}

type ServiceInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	State       string `json:"state"`
	Enabled     bool   `json:"enabled"`
	Manager     string `json:"manager"`
	Description string `json:"description,omitempty"`
}

type InterfaceInfo struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac,omitempty"`
	Up        bool     `json:"up"`
	MTU       int      `json:"mtu"`
	Addresses []string `json:"addresses"`
	RxBytes   uint64   `json:"rx_bytes"`
	TxBytes   uint64   `json:"tx_bytes"`
}

type RouteInfo struct {
	Destination string `json:"destination"`
	Gateway     string `json:"gateway,omitempty"`
	Interface   string `json:"interface"`
	Metric      int    `json:"metric,omitempty"`
}

type FirewallInfo struct {
	Backend string `json:"backend"`
	Enabled bool   `json:"enabled"`
	Rules   []any  `json:"rules"`
}

type ScheduledTask struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Command  string `json:"command,omitempty"`
	Enabled  bool   `json:"enabled"`
	Manager  string `json:"manager"`
}

type PackageManager struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type PackageInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Status  string `json:"status"`
	Manager string `json:"manager"`
}

// UserInfo is a local OS account exposed by the account primitive. IDs are
// strings so Windows SIDs and numeric POSIX IDs share the same shape.
type UserInfo struct {
	Username string   `json:"username"`
	UID      string   `json:"uid,omitempty"`
	GID      string   `json:"gid,omitempty"`
	Home     string   `json:"home,omitempty"`
	Shell    string   `json:"shell,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	System   bool     `json:"system,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
}

// GroupInfo is a local OS group. Members are account names when available.
type GroupInfo struct {
	Name    string   `json:"name"`
	GID     string   `json:"gid,omitempty"`
	Members []string `json:"members,omitempty"`
	System  bool     `json:"system,omitempty"`
}

// UserChange is a structured local account mutation. Action is one of:
// create, update, delete, set_password, add_group, remove_group, lock, unlock.
// Password is only used by create/set_password and must never be logged.
type UserChange struct {
	Action     string   `json:"action"`
	Username   string   `json:"username"`
	UID        string   `json:"uid,omitempty"`
	GID        string   `json:"gid,omitempty"`
	Home       string   `json:"home,omitempty"`
	Shell      string   `json:"shell,omitempty"`
	Groups     []string `json:"groups,omitempty"`
	Password   string   `json:"password,omitempty"`
	RemoveHome bool     `json:"remove_home,omitempty"`
	System     bool     `json:"system,omitempty"`
}

// GroupChange is a structured local group mutation. Action is one of:
// create, delete, add_member, remove_member.
type GroupChange struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	GID    string `json:"gid,omitempty"`
	Member string `json:"member,omitempty"`
	System bool   `json:"system,omitempty"`
}

// NetworkPlan is a structured network change. Adapters that cannot apply a
// plan safely report UNSUPPORTED instead of shelling out arbitrary text.
type NetworkPlan struct {
	Interface string   `json:"interface"`
	Addresses []string `json:"addresses,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
	DNS       []string `json:"dns,omitempty"`
	MTU       int      `json:"mtu,omitempty"`
	Comment   string   `json:"comment,omitempty"`
}

type FirewallRule struct {
	Action   string `json:"action"`
	Protocol string `json:"protocol"`
	Port     string `json:"port,omitempty"`
	Source   string `json:"source,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

type FirewallRuleset struct {
	Rules []FirewallRule `json:"rules"`
}

// Adapter is the full OS capability surface. Implementations return *errs.Error
// with UNSUPPORTED for unavailable capabilities.
type Adapter interface {
	Identity(ctx context.Context) (OSIdentity, *errs.Error)
	Capabilities(ctx context.Context) (CapabilityReport, *errs.Error)
	Metrics(ctx context.Context) (Metrics, *errs.Error)

	Disks(ctx context.Context) ([]DiskInfo, *errs.Error)

	FilesystemList(ctx context.Context, dir string) ([]FileEntry, *errs.Error)
	FilesystemStat(ctx context.Context, path string) (FileEntry, *errs.Error)
	FilesystemRead(ctx context.Context, path string, offset, length int64) (io.ReadCloser, *errs.Error)
	FilesystemWrite(ctx context.Context, path string, data io.Reader, mode os.FileMode) *errs.Error
	FilesystemMkdir(ctx context.Context, path string, mode os.FileMode) *errs.Error
	FilesystemDelete(ctx context.Context, path string, recursive bool) *errs.Error
	FilesystemRename(ctx context.Context, oldPath, newPath string) *errs.Error
	FilesystemPermissions(ctx context.Context, path string) (FilePermissions, *errs.Error)
	FilesystemSetPermissions(ctx context.Context, path string, perms FilePermissions) *errs.Error
	FilesystemACLRead(ctx context.Context, path string) ([]ACLEntry, *errs.Error)
	FilesystemACLWrite(ctx context.Context, path string, entries []ACLEntry) *errs.Error

	ProcessList(ctx context.Context, filter ProcessFilter) ([]ProcessInfo, *errs.Error)
	ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error

	ServiceList(ctx context.Context) ([]ServiceInfo, *errs.Error)
	ServiceControl(ctx context.Context, name, action string) *errs.Error

	NetworkInterfaces(ctx context.Context) ([]InterfaceInfo, *errs.Error)
	NetworkRoutes(ctx context.Context) ([]RouteInfo, *errs.Error)
	NetworkApply(ctx context.Context, plan NetworkPlan) (string, *errs.Error)
	NetworkConfirm(ctx context.Context, operationID string) *errs.Error
	NetworkRollback(ctx context.Context, operationID string) *errs.Error

	FirewallStatus(ctx context.Context) (FirewallInfo, *errs.Error)
	FirewallApply(ctx context.Context, rules FirewallRuleset) (string, *errs.Error)
	FirewallConfirm(ctx context.Context, operationID string) *errs.Error
	FirewallRollback(ctx context.Context, operationID string) *errs.Error

	SchedulerList(ctx context.Context) ([]ScheduledTask, *errs.Error)
	SchedulerApply(ctx context.Context, task ScheduledTask) *errs.Error

	PackageManagers(ctx context.Context) ([]PackageManager, *errs.Error)
	PackageQuery(ctx context.Context, name string) (PackageInfo, *errs.Error)
	PackageInstall(ctx context.Context, name string) (string, *errs.Error)

	Users(ctx context.Context) ([]UserInfo, *errs.Error)
	Groups(ctx context.Context) ([]GroupInfo, *errs.Error)
	UserApply(ctx context.Context, change UserChange) *errs.Error
	GroupApply(ctx context.Context, change GroupChange) *errs.Error
}

// Unsupported builds the canonical error. It must never pretend success.
func Unsupported(platform, capability, reason string) *errs.Error {
	return &errs.Error{
		Code:     errs.Unsupported,
		Message:  capability + " is not supported: " + reason,
		Platform: platform,
	}
}

// Failed wraps a native failure without leaking raw command output into the
// stable API contract.
func Failed(platform, capability string, native any) *errs.Error {
	return &errs.Error{
		Code:       errs.OSOperationFailed,
		Message:    capability + " failed",
		Platform:   platform,
		NativeCode: native,
	}
}

package osadapter

import "time"

// Options are the platform independent construction options passed to New.
//
// DataDir is the panel data directory. Adapters may use it as the working
// directory for spawned tools; the mock uses it as its confined filesystem
// root.
//
// AllowPackageInstall enables package.install through the detected supported
// Linux package manager or Windows winget/choco. It is false by default and
// high-risk: installation must still be approved and audited by the core.
//
// CommandTimeout bounds external commands. Zero selects the adapter default.
//
// NetworkRollbackTimeout and FirewallRollbackTimeout bound how long an applied
// network/firewall change waits for explicit confirmation before the adapter
// restores its snapshot. Zero selects the adapter default (120s Linux, 2m
// Windows).
type Options struct {
	DataDir                 string
	AllowPackageInstall     bool
	CommandTimeout          time.Duration
	NetworkRollbackTimeout  time.Duration
	FirewallRollbackTimeout time.Duration
}

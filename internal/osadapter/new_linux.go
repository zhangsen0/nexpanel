//go:build linux

package osadapter

import "github.com/zhangsen0/nexpanel/internal/osadapter/linux"

// New returns the native Linux adapter. The filesystem root defaults to "/"
// and is not configurable through Options; tests construct linux.Adapter
// directly with linux.Options.Root.
func New(opts Options) Adapter {
	return linux.New(linux.Options{
		DataDir:                 opts.DataDir,
		AllowPackageInstall:     opts.AllowPackageInstall,
		CommandTimeout:          opts.CommandTimeout,
		NetworkRollbackTimeout:  opts.NetworkRollbackTimeout,
		FirewallRollbackTimeout: opts.FirewallRollbackTimeout,
	})
}

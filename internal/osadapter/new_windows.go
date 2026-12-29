//go:build windows

package osadapter

import "github.com/zhangsen0/nexpanel/internal/osadapter/windows"

// New returns the native Windows adapter. Capability availability depends on
// the OS APIs and built-in tools detected at runtime; missing tools or
// unsupported operations report UNSUPPORTED with a reason.
func New(opts Options) Adapter {
	return windows.New(windows.Options{
		DataDir:                 opts.DataDir,
		AllowPackageInstall:     opts.AllowPackageInstall,
		CommandTimeout:          opts.CommandTimeout,
		NetworkRollbackTimeout:  opts.NetworkRollbackTimeout,
		FirewallRollbackTimeout: opts.FirewallRollbackTimeout,
	})
}

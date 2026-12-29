//go:build windows

package osadapter

import "github.com/zhangsen0/nexpanel/internal/osadapter/windows"

// New returns the Windows skeleton adapter. Filesystem basics and network
// interface enumeration are implemented; every other capability reports
// UNSUPPORTED.
func New(opts Options) Adapter {
	return windows.New(windows.Options{
		DataDir:             opts.DataDir,
		AllowPackageInstall: opts.AllowPackageInstall,
		CommandTimeout:      opts.CommandTimeout,
	})
}

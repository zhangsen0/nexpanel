//go:build !linux && !windows

package osadapter

import "runtime"

// New returns an adapter that reports UNSUPPORTED for every capability on
// platforms without a native implementation.
func New(opts Options) Adapter {
	return unsupportedAdapter{platform: runtime.GOOS}
}

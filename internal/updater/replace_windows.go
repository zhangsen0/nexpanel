//go:build windows

package updater

import "github.com/zhangsen0/nexpanel/internal/errs"

// replaceBinary cannot overwrite a running executable on Windows. The core
// is expected to use the updater subcommand approach described in
// architecture section 7.2: the main process exits and a separate updater
// invocation performs the replacement and restarts the panel.
func replaceBinary(currentPath, stagedPath string) error {
	return errs.New(errs.UpdateFailed, "cannot replace the running executable on Windows; use the updater subcommand after the main process exits")
}

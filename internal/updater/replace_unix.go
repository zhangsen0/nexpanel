//go:build !windows

package updater

import (
	"io"
	"os"
	"path/filepath"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// replaceBinary atomically replaces currentPath with a copy of stagedPath.
// The staged bytes are copied to a temporary file in currentPath's directory
// (same filesystem), fsynced, marked executable and renamed over currentPath.
func replaceBinary(currentPath, stagedPath string) error {
	src, err := os.Open(stagedPath)
	if err != nil {
		return errs.New(errs.UpdateFailed, "open staged binary: "+err.Error())
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return errs.New(errs.UpdateFailed, "staged binary is missing or not a regular file")
	}
	dir := filepath.Dir(currentPath)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(currentPath)+".new-*")
	if err != nil {
		return errs.New(errs.UpdateFailed, "create replacement binary: "+err.Error())
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	buf := make([]byte, 64*1024)
	if _, err := io.CopyBuffer(tmp, src, buf); err != nil {
		cleanup()
		return errs.New(errs.UpdateFailed, "write replacement binary: "+err.Error())
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return errs.New(errs.UpdateFailed, "sync replacement binary: "+err.Error())
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return errs.New(errs.UpdateFailed, "close replacement binary: "+err.Error())
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		os.Remove(tmpName)
		return errs.New(errs.UpdateFailed, "mark replacement executable: "+err.Error())
	}
	if err := os.Rename(tmpName, currentPath); err != nil {
		os.Remove(tmpName)
		return errs.New(errs.UpdateFailed, "replace current binary: "+err.Error())
	}
	if err := syncDir(dir); err != nil {
		return errs.New(errs.UpdateFailed, "sync binary directory: "+err.Error())
	}
	return nil
}

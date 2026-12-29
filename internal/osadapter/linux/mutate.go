//go:build linux

package linux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

const defaultRollbackTimeout = 120 * time.Second

func invalidArg(format string, args ...any) *errs.Error {
	e := errs.Invalid(format, args...)
	e.Platform = platformName
	return e
}

func operationNotFound(capability string) *errs.Error {
	e := errs.New(errs.NotFound, capability+" operation not found or expired")
	e.Platform = platformName
	return e
}

func notFoundErr(format string, args ...any) *errs.Error {
	e := errs.New(errs.NotFound, fmt.Sprintf(format, args...))
	e.Platform = platformName
	return e
}

func rollbackFailed(capability string) *errs.Error {
	e := errs.New(errs.RollbackFailed, capability+" rollback failed")
	e.Platform = platformName
	return e
}

func newOperationID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return prefix + "-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// writeManagedFile atomically replaces a file that the adapter owns. The
// final path is never followed through a symlink (the symlink itself is
// replaced), and the resolved parent directory must stay within Root.
func (a *Adapter) writeManagedFile(ctx context.Context, capability, virtualPath string, data []byte, mode os.FileMode, createParents bool) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(capability, err)
	}
	if virtualPath == "" || !strings.HasPrefix(virtualPath, "/") || strings.IndexByte(virtualPath, 0) >= 0 {
		return invalidPath("invalid managed file path")
	}
	clean := filepath.Clean(virtualPath)
	if clean == "/" {
		return invalidPath("invalid managed file path")
	}
	physical := a.hostPath(clean)
	if !a.withinRoot(physical) {
		return invalidPath("invalid managed file path")
	}
	parent := filepath.Dir(physical)
	if createParents {
		if e := a.ensureDirWithinRoot(ctx, capability, filepath.ToSlash(filepath.Dir(clean)), 0o755); e != nil {
			return e
		}
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fsErr(capability, err)
	}
	if !a.withinRoot(resolvedParent) {
		return symlinkEscape(capability)
	}
	tmp, err := os.CreateTemp(resolvedParent, ".nexpanel-write-*")
	if err != nil {
		return fsErr(capability, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode.Perm()); err != nil {
		return fsErr(capability, err)
	}
	if len(data) > 0 {
		if _, err := tmp.Write(data); err != nil {
			return fsErr(capability, err)
		}
	}
	if err := tmp.Sync(); err != nil {
		return fsErr(capability, err)
	}
	if err := tmp.Close(); err != nil {
		return fsErr(capability, err)
	}
	if err := os.Rename(tmpName, filepath.Join(resolvedParent, filepath.Base(clean))); err != nil {
		return fsErr(capability, err)
	}
	cleanup = false
	if dir, err := os.Open(resolvedParent); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// removeManagedFile removes a NexPanel-owned file. A missing file (or a
// missing parent directory) is treated as success so removal is idempotent.
func (a *Adapter) removeManagedFile(ctx context.Context, capability, virtualPath string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(capability, err)
	}
	if virtualPath == "" || !strings.HasPrefix(virtualPath, "/") || strings.IndexByte(virtualPath, 0) >= 0 {
		return invalidPath("invalid managed file path")
	}
	clean := filepath.Clean(virtualPath)
	if clean == "/" {
		return invalidPath("invalid managed file path")
	}
	physical := a.hostPath(clean)
	if !a.withinRoot(physical) {
		return invalidPath("invalid managed file path")
	}
	parent := filepath.Dir(physical)
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			return nil
		}
		return fsErr(capability, err)
	}
	if !a.withinRoot(resolvedParent) {
		return symlinkEscape(capability)
	}
	target := filepath.Join(resolvedParent, filepath.Base(physical))
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOENT) {
		return fsErr(capability, err)
	}
	return nil
}

// ensureDirWithinRoot creates a virtual directory (and missing parents) with
// the requested mode after verifying that the nearest existing ancestor
// resolves inside Root.
func (a *Adapter) ensureDirWithinRoot(ctx context.Context, capability, virtualDir string, mode os.FileMode) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(capability, err)
	}
	if virtualDir == "" || !strings.HasPrefix(virtualDir, "/") || strings.IndexByte(virtualDir, 0) >= 0 {
		return invalidPath("invalid directory path")
	}
	clean := filepath.Clean(virtualDir)
	physical := a.hostPath(clean)
	if !a.withinRoot(physical) {
		return invalidPath("invalid directory path")
	}
	existing := physical
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOENT) {
			return fsErr(capability, err)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return fsErr(capability, os.ErrNotExist)
		}
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return fsErr(capability, err)
	}
	if !a.withinRoot(resolved) {
		return symlinkEscape(capability)
	}
	if err := os.MkdirAll(physical, mode); err != nil {
		return fsErr(capability, err)
	}
	final, err := filepath.EvalSymlinks(physical)
	if err != nil {
		return fsErr(capability, err)
	}
	if !a.withinRoot(final) {
		return symlinkEscape(capability)
	}
	if err := os.Chmod(final, mode); err != nil {
		return fsErr(capability, err)
	}
	return nil
}

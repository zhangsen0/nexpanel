package mock

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const maxReadLength = 4 * 1024 * 1024

func (a *Adapter) invalidPath(msg string) *errs.Error {
	return a.errf(errs.InvalidArgument, msg)
}

func (a *Adapter) errf(code, msg string) *errs.Error {
	e := errs.New(code, msg)
	e.Platform = a.platform
	return e
}

func (a *Adapter) mockFailed(capability string, err error) *errs.Error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return a.errf(errs.NotFound, "path not found")
	case errors.Is(err, os.ErrPermission):
		return a.errf(errs.PermissionDenied, "permission denied")
	}
	return a.errf(errs.OSOperationFailed, capability+" failed")
}

func withinRoot(p, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// mapPath converts an absolute virtual path ("/etc/hosts") or an absolute
// physical path inside the root into both representations.
func (a *Adapter) mapPath(p string) (virtual, physical string, e *errs.Error) {
	if p == "" {
		return "", "", a.invalidPath("path must not be empty")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", "", a.invalidPath("path must not contain NUL")
	}
	if filepath.IsAbs(p) {
		clean := filepath.Clean(p)
		if withinRoot(clean, a.root) {
			rel, err := filepath.Rel(a.root, clean)
			if err == nil {
				if rel == "." {
					return "/", a.root, nil
				}
				virtual = path.Clean("/" + filepath.ToSlash(rel))
				return virtual, filepath.Join(a.root, rel), nil
			}
		}
	}
	if !strings.HasPrefix(p, "/") {
		return "", "", a.invalidPath("path must be absolute")
	}
	virtual = path.Clean(p)
	physical = a.physicalPath(virtual)
	return virtual, physical, nil
}

func (a *Adapter) physicalPath(virtual string) string {
	trimmed := strings.TrimPrefix(path.Clean(virtual), "/")
	if trimmed == "" {
		return a.root
	}
	return filepath.Join(a.root, filepath.FromSlash(trimmed))
}

func (a *Adapter) resolveExisting(virtual, physical, capability string) (string, *errs.Error) {
	resolved, err := filepath.EvalSymlinks(physical)
	if err != nil {
		return "", a.mockFailed(capability, err)
	}
	if !withinRoot(resolved, a.root) {
		return "", a.symlinkEscape()
	}
	return resolved, nil
}

func (a *Adapter) resolveParent(virtual, physical, capability string) (parent, base string, e *errs.Error) {
	base = filepath.Base(physical)
	virtualParent := path.Dir(virtual)
	if virtualParent == "." {
		virtualParent = "/"
	}
	parentPhysical := a.physicalPath(virtualParent)
	resolved, err := filepath.EvalSymlinks(parentPhysical)
	if err != nil {
		return "", "", a.mockFailed(capability, err)
	}
	if !withinRoot(resolved, a.root) {
		return "", "", a.symlinkEscape()
	}
	return resolved, base, nil
}

func (a *Adapter) symlinkEscape() *errs.Error {
	return a.errf(errs.PermissionDenied, "path resolves outside the allowed filesystem root")
}

func modeString(m os.FileMode) string {
	return fmt.Sprintf("%04o", uint64(m.Perm()))
}

func (a *Adapter) entryFromInfo(virtualPath string, info os.FileInfo, target string) contract.FileEntry {
	return contract.FileEntry{
		Name:      info.Name(),
		Path:      virtualPath,
		IsDir:     info.IsDir(),
		IsSymlink: info.Mode()&os.ModeSymlink != 0,
		Size:      info.Size(),
		Mode:      modeString(info.Mode()),
		ModTime:   info.ModTime().UTC(),
		Owner:     a.profile.owners[0],
		Group:     a.profile.owners[1],
		Target:    target,
	}
}

// FilesystemList lists a virtual directory. Symlinked entries are reported
// but not followed.
func (a *Adapter) FilesystemList(ctx context.Context, dir string) ([]contract.FileEntry, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemList); e != nil {
		return nil, e
	}
	virtual, physical, e := a.mapPath(dir)
	if e != nil {
		return nil, e
	}
	resolved, e := a.resolveExisting(virtual, physical, contract.CapFilesystemList)
	if e != nil {
		return nil, e
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, a.mockFailed(contract.CapFilesystemList, err)
	}
	if !info.IsDir() {
		return nil, a.invalidPath("path is not a directory")
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, a.mockFailed(contract.CapFilesystemList, err)
	}
	out := make([]contract.FileEntry, 0, len(entries))
	for _, de := range entries {
		full := filepath.Join(resolved, de.Name())
		li, err := os.Lstat(full)
		if err != nil {
			continue
		}
		childVirtual := path.Join(virtual, de.Name())
		target := ""
		if li.Mode()&os.ModeSymlink != 0 {
			target, _ = os.Readlink(full)
		}
		out = append(out, a.entryFromInfo(childVirtual, li, target))
	}
	return out, nil
}

// FilesystemStat reports lstat-style metadata for a virtual path.
func (a *Adapter) FilesystemStat(ctx context.Context, p string) (contract.FileEntry, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemStat); e != nil {
		return contract.FileEntry{}, e
	}
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return contract.FileEntry{}, e
	}
	if virtual == "/" {
		info, err := os.Stat(a.root)
		if err != nil {
			return contract.FileEntry{}, a.mockFailed(contract.CapFilesystemStat, err)
		}
		return a.entryFromInfo("/", info, ""), nil
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemStat)
	if e != nil {
		return contract.FileEntry{}, e
	}
	full := filepath.Join(parent, base)
	info, err := os.Lstat(full)
	if err != nil {
		return contract.FileEntry{}, a.mockFailed(contract.CapFilesystemStat, err)
	}
	target := ""
	if info.Mode()&os.ModeSymlink != 0 {
		target, _ = os.Readlink(full)
	}
	return a.entryFromInfo(virtual, info, target), nil
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}

// FilesystemRead opens a regular file and returns a limited reader. Symlink
// targets are resolved and must stay inside the confined root.
func (a *Adapter) FilesystemRead(ctx context.Context, p string, offset, length int64) (io.ReadCloser, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemRead); e != nil {
		return nil, e
	}
	if offset < 0 {
		return nil, a.invalidPath("offset must not be negative")
	}
	if length < 0 {
		return nil, a.invalidPath("length must not be negative")
	}
	if length > maxReadLength {
		return nil, a.invalidPath(fmt.Sprintf("length exceeds maximum of %d bytes", maxReadLength))
	}
	if length == 0 {
		length = maxReadLength
	}
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return nil, e
	}
	resolved, e := a.resolveExisting(virtual, physical, contract.CapFilesystemRead)
	if e != nil {
		return nil, e
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, a.mockFailed(contract.CapFilesystemRead, err)
	}
	if !info.Mode().IsRegular() {
		return nil, a.invalidPath("path is not a regular file")
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, a.mockFailed(contract.CapFilesystemRead, err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, a.mockFailed(contract.CapFilesystemRead, err)
		}
	}
	return &limitedReadCloser{Reader: io.LimitReader(f, length), Closer: f}, nil
}

// FilesystemWrite writes atomically (temp file, fsync, rename) and preserves
// the existing file mode when mode is zero. Writing through a symlink is
// refused.
func (a *Adapter) FilesystemWrite(ctx context.Context, p string, data io.Reader, mode os.FileMode) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemWrite); e != nil {
		return e
	}
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return e
	}
	if virtual == "/" {
		return a.invalidPath("cannot write to the filesystem root")
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemWrite)
	if e != nil {
		return e
	}
	target := filepath.Join(parent, base)
	existingMode := os.FileMode(0)
	hasExisting := false
	if li, err := os.Lstat(target); err == nil {
		if li.Mode()&os.ModeSymlink != 0 {
			ep := a.errf(errs.PermissionDenied, "refusing to write through a symlink")
			return ep
		}
		if li.IsDir() {
			return a.invalidPath("path is a directory")
		}
		existingMode = li.Mode().Perm()
		hasExisting = true
	}
	effective := mode.Perm()
	if effective == 0 {
		if hasExisting {
			effective = existingMode
		} else {
			effective = 0o644
		}
	}
	tmp, err := os.CreateTemp(parent, ".nexpanel-write-*")
	if err != nil {
		return a.mockFailed(contract.CapFilesystemWrite, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(effective); err != nil {
		return a.mockFailed(contract.CapFilesystemWrite, err)
	}
	if data != nil {
		buf := make([]byte, 32*1024)
		for {
			if err := ctx.Err(); err != nil {
				e := a.errf(errs.TaskCancelled, "filesystem.write was cancelled")
				e.Platform = a.platform
				return e
			}
			n, rerr := data.Read(buf)
			if n > 0 {
				if _, werr := tmp.Write(buf[:n]); werr != nil {
					return a.mockFailed(contract.CapFilesystemWrite, werr)
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return a.mockFailed(contract.CapFilesystemWrite, rerr)
			}
		}
	}
	if err := tmp.Sync(); err != nil {
		return a.mockFailed(contract.CapFilesystemWrite, err)
	}
	if err := tmp.Close(); err != nil {
		return a.mockFailed(contract.CapFilesystemWrite, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return a.mockFailed(contract.CapFilesystemWrite, err)
	}
	cleanup = false
	if dir, err := os.Open(parent); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// FilesystemMkdir creates one directory (the parent must exist) with the
// given mode; zero means 0755.
func (a *Adapter) FilesystemMkdir(ctx context.Context, p string, mode os.FileMode) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemMkdir); e != nil {
		return e
	}
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return e
	}
	if virtual == "/" {
		return nil
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemMkdir)
	if e != nil {
		return e
	}
	target := filepath.Join(parent, base)
	if li, err := os.Lstat(target); err == nil {
		if li.Mode()&os.ModeSymlink != 0 {
			return a.errf(errs.PermissionDenied, "refusing to create a directory through a symlink")
		}
		if li.IsDir() {
			return nil
		}
		return a.errf(errs.Conflict, "path already exists and is not a directory")
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o755
	}
	if err := os.Mkdir(target, perm); err != nil {
		return a.mockFailed(contract.CapFilesystemMkdir, err)
	}
	if err := os.Chmod(target, perm); err != nil {
		return a.mockFailed(contract.CapFilesystemMkdir, err)
	}
	return nil
}

// FilesystemDelete removes a path. Recursive deletion of a directory removes
// its contents; a symlink is removed itself, never its target.
func (a *Adapter) FilesystemDelete(ctx context.Context, p string, recursive bool) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemDelete); e != nil {
		return e
	}
	virtual, physical, e := a.mapPath(p)
	if e != nil {
		return e
	}
	if virtual == "/" {
		return a.errf(errs.PermissionDenied, "refusing to delete the filesystem root")
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemDelete)
	if e != nil {
		return e
	}
	target := filepath.Join(parent, base)
	if target == a.root {
		return a.errf(errs.PermissionDenied, "refusing to delete the filesystem root")
	}
	li, err := os.Lstat(target)
	if err != nil {
		return a.mockFailed(contract.CapFilesystemDelete, err)
	}
	if li.IsDir() {
		if recursive {
			if err := os.RemoveAll(target); err != nil {
				return a.mockFailed(contract.CapFilesystemDelete, err)
			}
			return nil
		}
		entries, err := os.ReadDir(target)
		if err == nil && len(entries) > 0 {
			return a.errf(errs.Conflict, "directory is not empty")
		}
	}
	if err := os.Remove(target); err != nil {
		return a.mockFailed(contract.CapFilesystemDelete, err)
	}
	return nil
}

// FilesystemRename moves a path; both parent directories are confined.
func (a *Adapter) FilesystemRename(ctx context.Context, oldPath, newPath string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFilesystemRename); e != nil {
		return e
	}
	oldVirtual, oldPhysical, e := a.mapPath(oldPath)
	if e != nil {
		return e
	}
	newVirtual, newPhysical, e := a.mapPath(newPath)
	if e != nil {
		return e
	}
	if oldVirtual == "/" || newVirtual == "/" {
		return a.invalidPath("cannot rename the filesystem root")
	}
	oldParent, oldBase, e := a.resolveParent(oldVirtual, oldPhysical, contract.CapFilesystemRename)
	if e != nil {
		return e
	}
	newParent, newBase, e := a.resolveParent(newVirtual, newPhysical, contract.CapFilesystemRename)
	if e != nil {
		return e
	}
	if _, err := os.Lstat(filepath.Join(oldParent, oldBase)); err != nil {
		return a.mockFailed(contract.CapFilesystemRename, err)
	}
	if err := os.Rename(filepath.Join(oldParent, oldBase), filepath.Join(newParent, newBase)); err != nil {
		return a.mockFailed(contract.CapFilesystemRename, err)
	}
	return nil
}

//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func invalidPath(msg string) *errs.Error {
	e := errs.Invalid("%s", msg)
	e.Platform = platformName
	return e
}

func fsErr(capability string, err error) *errs.Error {
	if err == nil {
		return nil
	}
	var perr *os.PathError
	if errors.As(err, &perr) {
		err = perr.Err
	}
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOENT):
		e := errs.New(errs.NotFound, "path not found")
		e.Platform = platformName
		e.NativeCode = int(syscall.ENOENT)
		return e
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		e.NativeCode = int(syscall.EACCES)
		return e
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return contract.Failed(platformName, capability, int(errno))
	}
	return contract.Failed(platformName, capability, "filesystem_error")
}

// hostPath maps a virtual absolute path into the adapter root. When Root is
// "/" the virtual and host paths are identical.
func (a *Adapter) hostPath(p string) string {
	if a.root == "/" {
		return filepath.Clean(p)
	}
	return filepath.Join(a.root, strings.TrimPrefix(filepath.Clean(p), "/"))
}

// mapPath validates an absolute path and maps it to its virtual and physical
// forms. Paths that already point physically under Root are accepted too.
func (a *Adapter) mapPath(p string) (virtual, physical string, e *errs.Error) {
	if p == "" {
		return "", "", invalidPath("path must not be empty")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", "", invalidPath("path must not contain NUL")
	}
	if !filepath.IsAbs(p) {
		return "", "", invalidPath("path must be absolute")
	}
	clean := filepath.Clean(p)
	if a.root != "/" {
		if clean == a.root {
			clean = "/"
		} else if strings.HasPrefix(clean, a.root+string(os.PathSeparator)) {
			clean = "/" + strings.TrimPrefix(clean, a.root+string(os.PathSeparator))
		}
	}
	virtual = filepath.ToSlash(clean)
	physical = a.hostPath(clean)
	return virtual, physical, nil
}

func (a *Adapter) withinRoot(physical string) bool {
	clean := filepath.Clean(physical)
	if a.root == "/" {
		return strings.HasPrefix(clean, "/")
	}
	return clean == a.root || strings.HasPrefix(clean, a.root+string(os.PathSeparator))
}

// resolveExisting resolves symlinks for an existing path and refuses to
// escape the root.
func (a *Adapter) resolveExisting(virtual, physical, capability string) (string, *errs.Error) {
	resolved, err := filepath.EvalSymlinks(physical)
	if err != nil {
		return "", fsErr(capability, err)
	}
	if !a.withinRoot(resolved) {
		return "", symlinkEscape(capability)
	}
	return resolved, nil
}

// resolveParent resolves the parent directory of a target, which must exist,
// and returns the resolved parent plus the clean final component.
func (a *Adapter) resolveParent(virtual, physical, capability string) (parent, base string, e *errs.Error) {
	base = filepath.Base(physical)
	virtualParent := filepath.Dir(virtual)
	if virtualParent == "." {
		virtualParent = "/"
	}
	parentPhysical := a.hostPath(virtualParent)
	resolved, err := filepath.EvalSymlinks(parentPhysical)
	if err != nil {
		return "", "", fsErr(capability, err)
	}
	if !a.withinRoot(resolved) {
		return "", "", symlinkEscape(capability)
	}
	return resolved, base, nil
}

func symlinkEscape(capability string) *errs.Error {
	e := errs.New(errs.PermissionDenied, "path resolves outside the allowed filesystem root")
	e.Platform = platformName
	e.NativeCode = int(syscall.EXDEV)
	return e
}

func modeString(m os.FileMode) string {
	return fmt.Sprintf("%04o", uint64(m.Perm()))
}

func ownerGroup(info os.FileInfo) (owner, group string) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return fmt.Sprintf("%d", st.Uid), fmt.Sprintf("%d", st.Gid)
	}
	return "", ""
}

func entryFromInfo(virtualPath string, info os.FileInfo, linkTarget string) contract.FileEntry {
	owner, group := ownerGroup(info)
	return contract.FileEntry{
		Name:      info.Name(),
		Path:      filepath.ToSlash(virtualPath),
		IsDir:     info.IsDir(),
		IsSymlink: info.Mode()&os.ModeSymlink != 0,
		Size:      info.Size(),
		Mode:      modeString(info.Mode()),
		ModTime:   info.ModTime().UTC(),
		Owner:     owner,
		Group:     group,
		Target:    linkTarget,
	}
}

// FilesystemList lists a directory without following symlinked entries.
func (a *Adapter) FilesystemList(ctx context.Context, dir string) ([]contract.FileEntry, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapFilesystemList, err)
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
		return nil, fsErr(contract.CapFilesystemList, err)
	}
	if !info.IsDir() {
		return nil, invalidPath("path is not a directory")
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, fsErr(contract.CapFilesystemList, err)
	}
	out := make([]contract.FileEntry, 0, len(entries))
	for _, de := range entries {
		fullPhysical := filepath.Join(resolved, de.Name())
		li, err := os.Lstat(fullPhysical)
		if err != nil {
			continue
		}
		childVirtual := filepath.ToSlash(filepath.Join(virtual, de.Name()))
		target := ""
		if li.Mode()&os.ModeSymlink != 0 {
			target, _ = os.Readlink(fullPhysical)
		}
		out = append(out, entryFromInfo(childVirtual, li, target))
	}
	return out, nil
}

// FilesystemStat reports metadata with lstat semantics; symlinks are
// reported, not followed.
func (a *Adapter) FilesystemStat(ctx context.Context, path string) (contract.FileEntry, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.FileEntry{}, a.ctxError(contract.CapFilesystemStat, err)
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return contract.FileEntry{}, e
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemStat)
	if e != nil {
		return contract.FileEntry{}, e
	}
	full := filepath.Join(parent, base)
	info, err := os.Lstat(full)
	if err != nil {
		return contract.FileEntry{}, fsErr(contract.CapFilesystemStat, err)
	}
	target := ""
	if info.Mode()&os.ModeSymlink != 0 {
		target, _ = os.Readlink(full)
	}
	return entryFromInfo(virtual, info, target), nil
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}

// FilesystemRead opens a regular file and returns at most maxReadLength bytes
// starting at offset. Symlink targets are resolved and must stay inside Root.
func (a *Adapter) FilesystemRead(ctx context.Context, path string, offset, length int64) (io.ReadCloser, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapFilesystemRead, err)
	}
	if offset < 0 {
		return nil, invalidPath("offset must not be negative")
	}
	if length < 0 {
		return nil, invalidPath("length must not be negative")
	}
	if length > maxReadLength {
		return nil, invalidPath(fmt.Sprintf("length exceeds maximum of %d bytes", maxReadLength))
	}
	if length == 0 {
		length = maxReadLength
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return nil, e
	}
	resolved, e := a.resolveExisting(virtual, physical, contract.CapFilesystemRead)
	if e != nil {
		return nil, e
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fsErr(contract.CapFilesystemRead, err)
	}
	if !info.Mode().IsRegular() {
		return nil, invalidPath("path is not a regular file")
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, fsErr(contract.CapFilesystemRead, err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, fsErr(contract.CapFilesystemRead, err)
		}
	}
	return &limitedReadCloser{Reader: io.LimitReader(f, length), Closer: f}, nil
}

// FilesystemWrite writes atomically: a temporary file in the target directory
// is written, fsynced, chmodded and renamed over the target. Writing through
// a symlink target is refused. A zero mode preserves an existing file mode or
// defaults to 0644.
func (a *Adapter) FilesystemWrite(ctx context.Context, path string, data io.Reader, mode os.FileMode) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFilesystemWrite, err)
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return e
	}
	if virtual == "/" {
		return invalidPath("cannot write to the filesystem root")
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemWrite)
	if e != nil {
		return e
	}
	target := filepath.Join(parent, base)

	// Determine the effective mode without following a final symlink.
	var existingMode os.FileMode
	hasExisting := false
	if li, err := os.Lstat(target); err == nil {
		if li.Mode()&os.ModeSymlink != 0 {
			ep := errs.New(errs.PermissionDenied, "refusing to write through a symlink")
			ep.Platform = platformName
			return ep
		}
		if li.IsDir() {
			return invalidPath("path is a directory")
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
		return fsErr(contract.CapFilesystemWrite, err)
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
		return fsErr(contract.CapFilesystemWrite, err)
	}
	if data != nil {
		buf := make([]byte, 32*1024)
		for {
			if err := ctx.Err(); err != nil {
				return a.ctxError(contract.CapFilesystemWrite, err)
			}
			n, rerr := data.Read(buf)
			if n > 0 {
				if _, werr := tmp.Write(buf[:n]); werr != nil {
					return fsErr(contract.CapFilesystemWrite, werr)
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return fsErr(contract.CapFilesystemWrite, rerr)
			}
		}
	}
	if err := tmp.Sync(); err != nil {
		return fsErr(contract.CapFilesystemWrite, err)
	}
	if err := tmp.Close(); err != nil {
		return fsErr(contract.CapFilesystemWrite, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fsErr(contract.CapFilesystemWrite, err)
	}
	cleanup = false
	if dir, err := os.Open(parent); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// FilesystemMkdir creates a single directory (its parent must exist) with the
// given mode (default 0755).
func (a *Adapter) FilesystemMkdir(ctx context.Context, path string, mode os.FileMode) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFilesystemMkdir, err)
	}
	virtual, physical, e := a.mapPath(path)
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
			ep := errs.New(errs.PermissionDenied, "refusing to create a directory through a symlink")
			ep.Platform = platformName
			return ep
		}
		if li.IsDir() {
			return nil
		}
		ec := errs.New(errs.Conflict, "path already exists and is not a directory")
		ec.Platform = platformName
		return ec
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o755
	}
	// The parent is already resolved and inside the root, so creating the
	// remaining component cannot traverse symlinks.
	if err := os.Mkdir(target, perm); err != nil {
		return fsErr(contract.CapFilesystemMkdir, err)
	}
	// Apply the exact mode despite umask.
	if err := os.Chmod(target, perm); err != nil {
		return fsErr(contract.CapFilesystemMkdir, err)
	}
	return nil
}

// FilesystemDelete removes a file, symlink or directory. Recursive deletion
// removes the symlink itself, never its target.
func (a *Adapter) FilesystemDelete(ctx context.Context, path string, recursive bool) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFilesystemDelete, err)
	}
	virtual, physical, e := a.mapPath(path)
	if e != nil {
		return e
	}
	if virtual == "/" {
		ep := errs.New(errs.PermissionDenied, "refusing to delete the filesystem root")
		ep.Platform = platformName
		return ep
	}
	parent, base, e := a.resolveParent(virtual, physical, contract.CapFilesystemDelete)
	if e != nil {
		return e
	}
	target := filepath.Join(parent, base)
	if target == a.root || !a.withinRoot(target) {
		ep := errs.New(errs.PermissionDenied, "refusing to delete the filesystem root")
		ep.Platform = platformName
		return ep
	}
	li, err := os.Lstat(target)
	if err != nil {
		return fsErr(contract.CapFilesystemDelete, err)
	}
	if li.IsDir() {
		if recursive {
			if err := os.RemoveAll(target); err != nil {
				return fsErr(contract.CapFilesystemDelete, err)
			}
			return nil
		}
		entries, err := os.ReadDir(target)
		if err == nil && len(entries) > 0 {
			ec := errs.New(errs.Conflict, "directory is not empty")
			ec.Platform = platformName
			return ec
		}
	}
	if err := os.Remove(target); err != nil {
		return fsErr(contract.CapFilesystemDelete, err)
	}
	return nil
}

// FilesystemRename moves a path. Both parents are resolved and confined.
func (a *Adapter) FilesystemRename(ctx context.Context, oldPath, newPath string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFilesystemRename, err)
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
		return invalidPath("cannot rename the filesystem root")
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
		return fsErr(contract.CapFilesystemRename, err)
	}
	if err := os.Rename(filepath.Join(oldParent, oldBase), filepath.Join(newParent, newBase)); err != nil {
		return fsErr(contract.CapFilesystemRename, err)
	}
	for _, dir := range []string{oldParent, newParent} {
		if d, err := os.Open(dir); err == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	}
	return nil
}

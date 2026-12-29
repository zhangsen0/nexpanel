//go:build windows

package windows

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const maxReadLength = 4 * 1024 * 1024

// resolvePath cleans a Windows path. Relative paths are rooted at DataDir when
// configured, otherwise rejected.
func (a *Adapter) resolvePath(p string) (string, *errs.Error) {
	if p == "" {
		return "", errs.New(errs.InvalidArgument, "path must not be empty")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", errs.New(errs.InvalidArgument, "path must not contain NUL")
	}
	if !filepath.IsAbs(p) {
		if a.opts.DataDir != "" {
			p = filepath.Join(a.opts.DataDir, p)
		} else {
			return "", errs.New(errs.InvalidArgument, "path must be absolute")
		}
	}
	return filepath.Clean(p), nil
}

func fsFailed(capability string, err error) *errs.Error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		e := errs.New(errs.NotFound, "path not found")
		e.Platform = platformName
		return e
	case errors.Is(err, os.ErrPermission):
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, "filesystem_error")
}

func modeString(m os.FileMode) string {
	return fmt.Sprintf("%04o", uint64(m.Perm()))
}

func entryFromInfo(p string, info os.FileInfo, target string) contract.FileEntry {
	return contract.FileEntry{
		Name:      info.Name(),
		Path:      p,
		IsDir:     info.IsDir(),
		IsSymlink: info.Mode()&os.ModeSymlink != 0,
		Size:      info.Size(),
		Mode:      modeString(info.Mode()),
		ModTime:   info.ModTime().UTC(),
		Target:    target,
	}
}

// FilesystemList lists a directory. ACLs are not mapped to POSIX owner/group.
func (a *Adapter) FilesystemList(ctx context.Context, dir string) ([]contract.FileEntry, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapFilesystemList, err)
	}
	clean, e := a.resolvePath(dir)
	if e != nil {
		return nil, e
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, fsFailed(contract.CapFilesystemList, err)
	}
	out := make([]contract.FileEntry, 0, len(entries))
	for _, de := range entries {
		full := filepath.Join(clean, de.Name())
		li, err := os.Lstat(full)
		if err != nil {
			continue
		}
		target := ""
		if li.Mode()&os.ModeSymlink != 0 {
			target, _ = os.Readlink(full)
		}
		out = append(out, entryFromInfo(full, li, target))
	}
	return out, nil
}

// FilesystemStat reports lstat-style metadata.
func (a *Adapter) FilesystemStat(ctx context.Context, p string) (contract.FileEntry, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.FileEntry{}, ctxError(contract.CapFilesystemStat, err)
	}
	clean, e := a.resolvePath(p)
	if e != nil {
		return contract.FileEntry{}, e
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return contract.FileEntry{}, fsFailed(contract.CapFilesystemStat, err)
	}
	target := ""
	if info.Mode()&os.ModeSymlink != 0 {
		target, _ = os.Readlink(clean)
	}
	return entryFromInfo(clean, info, target), nil
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}

// FilesystemRead returns at most 4 MiB from offset.
func (a *Adapter) FilesystemRead(ctx context.Context, p string, offset, length int64) (io.ReadCloser, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapFilesystemRead, err)
	}
	if offset < 0 || length < 0 {
		return nil, errs.New(errs.InvalidArgument, "offset and length must not be negative")
	}
	if length > maxReadLength {
		return nil, errs.New(errs.InvalidArgument, fmt.Sprintf("length exceeds maximum of %d bytes", maxReadLength))
	}
	if length == 0 {
		length = maxReadLength
	}
	clean, e := a.resolvePath(p)
	if e != nil {
		return nil, e
	}
	info, err := os.Stat(clean)
	if err != nil {
		return nil, fsFailed(contract.CapFilesystemRead, err)
	}
	if !info.Mode().IsRegular() {
		return nil, errs.New(errs.InvalidArgument, "path is not a regular file")
	}
	f, err := os.Open(clean)
	if err != nil {
		return nil, fsFailed(contract.CapFilesystemRead, err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, fsFailed(contract.CapFilesystemRead, err)
		}
	}
	return &limitedReadCloser{Reader: io.LimitReader(f, length), Closer: f}, nil
}

// FilesystemWrite writes atomically (temp file, fsync, rename), refusing to
// write through a symlink. A zero mode preserves an existing file mode or
// defaults to 0644 (read-only/read-write bits map to the Windows file
// attribute; ACLs are left untouched).
func (a *Adapter) FilesystemWrite(ctx context.Context, p string, data io.Reader, mode os.FileMode) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFilesystemWrite, err)
	}
	clean, e := a.resolvePath(p)
	if e != nil {
		return e
	}
	dir := filepath.Dir(clean)
	effective := mode.Perm()
	if li, err := os.Lstat(clean); err == nil {
		if li.Mode()&os.ModeSymlink != 0 {
			return errs.New(errs.PermissionDenied, "refusing to write through a symlink")
		}
		if li.IsDir() {
			return errs.New(errs.InvalidArgument, "path is a directory")
		}
		if effective == 0 {
			effective = li.Mode().Perm()
		}
	} else if effective == 0 {
		effective = 0o644
	}
	tmp, err := os.CreateTemp(dir, ".nexpanel-write-*")
	if err != nil {
		return fsFailed(contract.CapFilesystemWrite, err)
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
		return fsFailed(contract.CapFilesystemWrite, err)
	}
	if data != nil {
		buf := make([]byte, 32*1024)
		for {
			if err := ctx.Err(); err != nil {
				return ctxError(contract.CapFilesystemWrite, err)
			}
			n, rerr := data.Read(buf)
			if n > 0 {
				if _, werr := tmp.Write(buf[:n]); werr != nil {
					return fsFailed(contract.CapFilesystemWrite, werr)
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return fsFailed(contract.CapFilesystemWrite, rerr)
			}
		}
	}
	if err := tmp.Sync(); err != nil {
		return fsFailed(contract.CapFilesystemWrite, err)
	}
	if err := tmp.Close(); err != nil {
		return fsFailed(contract.CapFilesystemWrite, err)
	}
	if err := os.Rename(tmpName, clean); err != nil {
		return fsFailed(contract.CapFilesystemWrite, err)
	}
	cleanup = false
	return nil
}

// FilesystemMkdir creates a single directory.
func (a *Adapter) FilesystemMkdir(ctx context.Context, p string, mode os.FileMode) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFilesystemMkdir, err)
	}
	clean, e := a.resolvePath(p)
	if e != nil {
		return e
	}
	if li, err := os.Lstat(clean); err == nil {
		if li.Mode()&os.ModeSymlink != 0 {
			return errs.New(errs.PermissionDenied, "refusing to create a directory through a symlink")
		}
		if li.IsDir() {
			return nil
		}
		return errs.New(errs.Conflict, "path already exists and is not a directory")
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o755
	}
	if err := os.Mkdir(clean, perm); err != nil {
		return fsFailed(contract.CapFilesystemMkdir, err)
	}
	if err := os.Chmod(clean, perm); err != nil {
		return fsFailed(contract.CapFilesystemMkdir, err)
	}
	return nil
}

// FilesystemDelete removes a file or directory (recursively when requested).
func (a *Adapter) FilesystemDelete(ctx context.Context, p string, recursive bool) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFilesystemDelete, err)
	}
	clean, e := a.resolvePath(p)
	if e != nil {
		return e
	}
	if filepath.Dir(clean) == clean {
		return errs.New(errs.PermissionDenied, "refusing to delete a volume root")
	}
	li, err := os.Lstat(clean)
	if err != nil {
		return fsFailed(contract.CapFilesystemDelete, err)
	}
	if li.IsDir() {
		if recursive {
			if err := os.RemoveAll(clean); err != nil {
				return fsFailed(contract.CapFilesystemDelete, err)
			}
			return nil
		}
		entries, err := os.ReadDir(clean)
		if err == nil && len(entries) > 0 {
			return errs.New(errs.Conflict, "directory is not empty")
		}
	}
	if err := os.Remove(clean); err != nil {
		return fsFailed(contract.CapFilesystemDelete, err)
	}
	return nil
}

// FilesystemRename moves a file or directory.
func (a *Adapter) FilesystemRename(ctx context.Context, oldPath, newPath string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFilesystemRename, err)
	}
	oldClean, e := a.resolvePath(oldPath)
	if e != nil {
		return e
	}
	newClean, e := a.resolvePath(newPath)
	if e != nil {
		return e
	}
	if _, err := os.Lstat(oldClean); err != nil {
		return fsFailed(contract.CapFilesystemRename, err)
	}
	if err := os.Rename(oldClean, newClean); err != nil {
		return fsFailed(contract.CapFilesystemRename, err)
	}
	return nil
}

// NetworkInterfaces enumerates interfaces using the net package. Per-
// interface byte counters are not available without a Win32 API call, so they
// are reported as zero.
func (a *Adapter) NetworkInterfaces(ctx context.Context) ([]contract.InterfaceInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapNetworkInterfaces, err)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkInterfaces, "net.Interfaces")
	}
	out := make([]contract.InterfaceInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		addresses := make([]string, 0, len(addrs))
		for _, addr := range addrs {
			addresses = append(addresses, addr.String())
		}
		out = append(out, contract.InterfaceInfo{
			Name:      iface.Name,
			MAC:       strings.ToLower(iface.HardwareAddr.String()),
			Up:        iface.Flags&net.FlagUp != 0,
			MTU:       iface.MTU,
			Addresses: addresses,
		})
	}
	return out, nil
}

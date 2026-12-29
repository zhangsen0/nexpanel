package stream

import (
	"context"
	"os"
	"path"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
)

type copyCounts struct {
	files int
	dirs  int
	bytes int64
}

func (s *Service) invokeCopy(ctx context.Context, operation string, args map[string]any, plugin string) (any, *errs.Error) {
	if operation != "copy" {
		return nil, errs.Invalid("unknown filesystem.copy operation")
	}
	rawSource, e := requiredString(args, "source")
	if e != nil {
		return nil, e
	}
	rawDest, e := requiredString(args, "destination")
	if e != nil {
		return nil, e
	}
	recursive, e := boolArg(args, "recursive", false)
	if e != nil {
		return nil, e
	}
	overwrite, e := boolArg(args, "overwrite", false)
	if e != nil {
		return nil, e
	}
	source, e := s.authorizePath(plugin, rawSource, false)
	if e != nil {
		return nil, e
	}
	dest, e := s.authorizePath(plugin, rawDest, true)
	if e != nil {
		return nil, e
	}
	if source == dest {
		return nil, errs.Invalid("source and destination must differ")
	}
	st, e := s.statPath(ctx, source)
	if e != nil {
		return nil, e
	}
	if st.IsSymlink {
		return nil, errs.New(errs.PermissionDenied, "symbolic links are not supported")
	}
	counts := &copyCounts{}
	if st.IsDir {
		if !recursive {
			return nil, errs.Invalid("recursive must be true to copy a directory")
		}
		if underDir(source, dest) {
			return nil, errs.Invalid("destination must not be inside the source directory")
		}
		if e := s.copyDir(ctx, source, dest, st, overwrite, counts, 0); e != nil {
			return nil, e
		}
	} else {
		mode := parseModeString(st.Mode, 0o644)
		if e := s.copyFileTo(ctx, source, dest, st, mode, overwrite, counts); e != nil {
			return nil, e
		}
	}
	return map[string]any{
		"ok":          true,
		"source":      source,
		"destination": dest,
		"files":       counts.files,
		"dirs":        counts.dirs,
		"bytes":       counts.bytes,
	}, nil
}

// copyDir copies a source directory to the exact destination path. When the
// destination directory already exists and overwrite is true the contents are
// merged; existing extra files in the destination are left untouched.
func (s *Service) copyDir(ctx context.Context, source, dest string, st osadapter.FileEntry, overwrite bool, counts *copyCounts, depth int) *errs.Error {
	if depth > maxArchiveDepth {
		return errs.Invalid("directory tree is too deep")
	}
	exists, e := s.checkCopyDest(ctx, dest, true, overwrite)
	if e != nil {
		return e
	}
	if !exists {
		mode := parseModeString(st.Mode, 0o755)
		if e := s.adapter.FilesystemMkdir(ctx, dest, mode); e != nil {
			return e
		}
		counts.dirs++
	}
	entries, e := s.adapter.FilesystemList(ctx, source)
	if e != nil {
		return e
	}
	for _, ent := range entries {
		if !safeCopyName(ent.Name) {
			return errs.Invalid("filesystem entry has an unsupported name")
		}
		if ent.IsSymlink {
			return errs.New(errs.PermissionDenied, "symbolic links are not supported")
		}
		childSource := path.Join(source, ent.Name)
		childDest := path.Join(dest, ent.Name)
		if ent.IsDir {
			if e := s.copyDir(ctx, childSource, childDest, ent, overwrite, counts, depth+1); e != nil {
				return e
			}
			continue
		}
		mode := parseModeString(ent.Mode, 0o644)
		if e := s.copyFileTo(ctx, childSource, childDest, ent, mode, overwrite, counts); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) copyFileTo(ctx context.Context, source, dest string, ent osadapter.FileEntry, mode os.FileMode, overwrite bool, counts *copyCounts) *errs.Error {
	if _, e := s.checkCopyDest(ctx, dest, false, overwrite); e != nil {
		return e
	}
	if ent.Size < 0 {
		return errs.Invalid("source file has an invalid size")
	}
	r := newAdapterReader(ctx, s.adapter, source, ent.Size, s.opts.ChunkSize)
	defer r.Close()
	exact := newExactReader(r, ent.Size)
	if e := s.adapter.FilesystemWrite(ctx, dest, exact, mode); e != nil {
		return e
	}
	counts.files++
	counts.bytes += ent.Size
	return nil
}

// checkCopyDest validates an existing destination without following symlinks.
// A missing destination is fine; the caller creates it.
func (s *Service) checkCopyDest(ctx context.Context, target string, wantDir, overwrite bool) (bool, *errs.Error) {
	st, e := s.statPath(ctx, target)
	if e != nil {
		if e.Code == errs.NotFound {
			return false, nil
		}
		return false, e
	}
	if st.IsSymlink {
		return true, errs.New(errs.PermissionDenied, "refusing to copy onto a symbolic link")
	}
	if wantDir {
		if !st.IsDir {
			return true, errs.New(errs.Conflict, "destination exists and is not a directory")
		}
	} else if st.IsDir {
		return true, errs.New(errs.Conflict, "destination exists and is a directory")
	}
	if !overwrite {
		return true, errs.New(errs.Conflict, "destination already exists")
	}
	return true, nil
}

func safeCopyName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\x00")
}

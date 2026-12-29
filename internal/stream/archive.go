package stream

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
)

type archiveCounts struct {
	entries int
	files   int
	dirs    int
	skipped int
	bytes   int64
}

func (c *archiveCounts) addEntry() bool {
	c.entries++
	return c.entries <= MaxArchiveEntries
}

type extractCounts struct {
	entries int
	files   int
	dirs    int
	skipped int
	bytes   int64
}

type archiveSink struct {
	addDir  func(name string, mode os.FileMode, modTime time.Time) error
	addFile func(ctx context.Context, name, src string, size int64, mode os.FileMode, modTime time.Time) error
}

func (s *Service) invokeArchive(ctx context.Context, operation string, args map[string]any, plugin string) (any, *errs.Error) {
	switch operation {
	case "create":
		return s.archiveCreate(ctx, args, plugin)
	case "extract":
		return s.archiveExtract(ctx, args, plugin)
	default:
		return nil, errs.Invalid("unknown filesystem.archive operation")
	}
}

func resolveArchiveFormat(explicit, reference string) (string, *errs.Error) {
	f := strings.ToLower(strings.TrimSpace(explicit))
	if f != "" {
		switch f {
		case "tar":
			return "tar", nil
		case "tar.gz", "tgz":
			return "tar.gz", nil
		case "zip":
			return "zip", nil
		default:
			return "", errs.Invalid("unsupported archive format")
		}
	}
	lower := strings.ToLower(reference)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "tar.gz", nil
	case strings.HasSuffix(lower, ".zip"):
		return "zip", nil
	default:
		return "tar", nil
	}
}

func underDir(base, target string) bool {
	base = path.Clean(base)
	target = path.Clean(target)
	if base == "/" {
		return strings.HasPrefix(target, "/")
	}
	return target == base || strings.HasPrefix(target, base+"/")
}

func (s *Service) archiveCreate(ctx context.Context, args map[string]any, plugin string) (any, *errs.Error) {
	rawPaths, e := pathsArg(args, "paths")
	if e != nil {
		return nil, e
	}
	rawDest, e := requiredString(args, "destination")
	if e != nil {
		return nil, e
	}
	dest, e := s.authorizePath(plugin, rawDest, true)
	if e != nil {
		return nil, e
	}
	formatArg, e := optionalString(args, "format", "")
	if e != nil {
		return nil, e
	}
	format, e := resolveArchiveFormat(formatArg, dest)
	if e != nil {
		return nil, e
	}

	sources := make([]string, 0, len(rawPaths))
	rootNames := make(map[string]bool, len(rawPaths))
	for _, raw := range rawPaths {
		clean, e := s.authorizePath(plugin, raw, false)
		if e != nil {
			return nil, e
		}
		if clean == "/" {
			return nil, errs.Invalid("cannot archive the filesystem root")
		}
		base := path.Base(clean)
		if base == "" || base == "/" || base == "." || base == ".." {
			return nil, errs.Invalid("invalid archive source path")
		}
		if rootNames[base] {
			return nil, errs.Invalid("duplicate archive entry %q", base)
		}
		rootNames[base] = true
		st, e := s.statPath(ctx, clean)
		if e != nil {
			return nil, e
		}
		if st.IsSymlink {
			return nil, errs.New(errs.PermissionDenied, "symbolic links cannot be archived")
		}
		if clean == dest {
			return nil, errs.Invalid("archive destination must not be a source path")
		}
		if st.IsDir && underDir(clean, dest) {
			return nil, errs.Invalid("archive destination must not be inside a source directory")
		}
		sources = append(sources, clean)
	}

	seen := make(map[string]bool)
	counts := &archiveCounts{}
	writeErr := s.writeFileStreamed(ctx, dest, 0o644, func(w io.Writer) error {
		return s.produceArchive(ctx, w, format, sources, seen, counts)
	})
	if writeErr != nil {
		return nil, writeErr
	}
	return map[string]any{
		"ok":          true,
		"destination": dest,
		"format":      format,
		"entries":     counts.entries,
		"files":       counts.files,
		"dirs":        counts.dirs,
		"skipped":     counts.skipped,
		"bytes":       counts.bytes,
		"size":        counts.bytes,
	}, nil
}

func (s *Service) produceArchive(ctx context.Context, w io.Writer, format string, sources []string, seen map[string]bool, counts *archiveCounts) error {
	switch format {
	case "tar":
		tw := tar.NewWriter(w)
		if err := s.walkArchive(ctx, tarSink(tw, s), sources, seen, counts); err != nil {
			_ = tw.Close()
			return err
		}
		return tw.Close()
	case "tar.gz":
		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)
		if err := s.walkArchive(ctx, tarSink(tw, s), sources, seen, counts); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return err
		}
		if err := tw.Close(); err != nil {
			_ = gz.Close()
			return err
		}
		return gz.Close()
	case "zip":
		zw := zip.NewWriter(w)
		if err := s.walkArchive(ctx, zipSink(zw, s), sources, seen, counts); err != nil {
			_ = zw.Close()
			return err
		}
		return zw.Close()
	default:
		return errs.Invalid("unsupported archive format")
	}
}

func tarSink(tw *tar.Writer, s *Service) archiveSink {
	return archiveSink{
		addDir: func(name string, mode os.FileMode, modTime time.Time) error {
			hdr := &tar.Header{
				Name:     strings.TrimSuffix(name, "/") + "/",
				Typeflag: tar.TypeDir,
				Mode:     int64(mode.Perm()),
				ModTime:  modTime,
				Format:   tar.FormatPAX,
			}
			return tw.WriteHeader(hdr)
		},
		addFile: func(ctx context.Context, name, src string, size int64, mode os.FileMode, modTime time.Time) error {
			hdr := &tar.Header{
				Name:     name,
				Typeflag: tar.TypeReg,
				Mode:     int64(mode.Perm()),
				Size:     size,
				ModTime:  modTime,
				Format:   tar.FormatPAX,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			r := newAdapterReader(ctx, s.adapter, src, size, s.opts.ChunkSize)
			defer r.Close()
			n, err := io.CopyN(tw, r, size)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
			if n != size {
				return io.ErrUnexpectedEOF
			}
			return nil
		},
	}
}

func zipSink(zw *zip.Writer, s *Service) archiveSink {
	return archiveSink{
		addDir: func(name string, mode os.FileMode, modTime time.Time) error {
			hdr := &zip.FileHeader{Name: strings.TrimSuffix(name, "/") + "/", Method: zip.Store}
			hdr.SetMode(os.ModeDir | mode.Perm())
			hdr.Modified = modTime
			_, err := zw.CreateHeader(hdr)
			return err
		},
		addFile: func(ctx context.Context, name, src string, size int64, mode os.FileMode, modTime time.Time) error {
			hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
			hdr.SetMode(mode.Perm())
			hdr.Modified = modTime
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			r := newAdapterReader(ctx, s.adapter, src, size, s.opts.ChunkSize)
			defer r.Close()
			n, err := io.CopyN(w, r, size)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
			if n != size {
				return io.ErrUnexpectedEOF
			}
			return nil
		},
	}
}

func validEntryName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00:")
}

func mapArchiveErr(err error, fallback string) *errs.Error {
	if err == nil {
		return nil
	}
	if ee, ok := err.(*errs.Error); ok {
		return ee
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return errs.New(errs.OSOperationFailed, "source data ended before the declared size")
	}
	return errs.New(errs.OSOperationFailed, fallback)
}

func (s *Service) walkArchive(ctx context.Context, sink archiveSink, sources []string, seen map[string]bool, counts *archiveCounts) error {
	for _, src := range sources {
		st, e := s.statPath(ctx, src)
		if e != nil {
			return e
		}
		if st.IsSymlink {
			return errs.New(errs.PermissionDenied, "symbolic links cannot be archived")
		}
		name := path.Base(src)
		if e := s.walkArchiveEntry(ctx, sink, src, name, st, seen, counts, 0); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) walkArchiveEntry(ctx context.Context, sink archiveSink, src, archiveName string, st osadapter.FileEntry, seen map[string]bool, counts *archiveCounts, depth int) error {
	if depth > maxArchiveDepth {
		return errs.Invalid("directory tree is too deep")
	}
	if !counts.addEntry() {
		return errs.New(errs.RequestTooLarge, "archive contains too many entries")
	}
	if seen[archiveName] {
		return errs.Invalid("duplicate archive entry")
	}
	seen[archiveName] = true
	if st.IsDir {
		mode := parseModeString(st.Mode, 0o755)
		if err := sink.addDir(archiveName, mode, st.ModTime); err != nil {
			return mapArchiveErr(err, "archive creation failed")
		}
		counts.dirs++
		entries, e := s.adapter.FilesystemList(ctx, src)
		if e != nil {
			return e
		}
		for _, ent := range entries {
			if !validEntryName(ent.Name) {
				return errs.Invalid("filesystem entry has an unsupported name")
			}
			if ent.IsSymlink {
				if !counts.addEntry() {
					return errs.New(errs.RequestTooLarge, "archive contains too many entries")
				}
				// Symlinks are never followed or archived.
				counts.skipped++
				continue
			}
			childSrc := path.Join(src, ent.Name)
			childName := path.Join(archiveName, ent.Name)
			if e := s.walkArchiveEntry(ctx, sink, childSrc, childName, ent, seen, counts, depth+1); e != nil {
				return e
			}
		}
		return nil
	}
	if st.IsSymlink {
		counts.skipped++
		return nil
	}
	if st.Size < 0 {
		return errs.Invalid("filesystem entry has an invalid size")
	}
	mode := parseModeString(st.Mode, 0o644)
	if err := sink.addFile(ctx, archiveName, src, st.Size, mode, st.ModTime); err != nil {
		return mapArchiveErr(err, "archive creation failed")
	}
	counts.files++
	counts.bytes += st.Size
	return nil
}

// sanitizeArchiveName validates an archive entry name and returns its clean
// relative path. It rejects absolute paths, "..", backslashes, NUL and drive
// like names. Entries that resolve to the archive root ("." / "./") are
// skipped. Every resulting target is later re-checked against destination.
func sanitizeArchiveName(name string) (clean string, skip bool, e *errs.Error) {
	if name == "" {
		return "", false, errs.Invalid("archive entry has an empty name")
	}
	if strings.IndexByte(name, 0) >= 0 {
		return "", false, errs.Invalid("archive entry name contains NUL")
	}
	if strings.ContainsRune(name, '\\') {
		return "", false, errs.Invalid("archive entry name contains a backslash")
	}
	if strings.HasPrefix(name, "/") {
		return "", false, errs.Invalid("archive entry name is absolute")
	}
	if strings.ContainsRune(name, ':') {
		return "", false, errs.Invalid("archive entry name contains a drive or stream separator")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return "", false, errs.Invalid("archive entry name contains a parent directory component")
		}
	}
	clean = path.Clean(name)
	if clean == "." || clean == "" {
		return "", true, nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false, errs.Invalid("archive entry name escapes the destination")
	}
	return clean, false, nil
}

func (s *Service) archiveExtract(ctx context.Context, args map[string]any, plugin string) (any, *errs.Error) {
	rawArchive, e := requiredString(args, "archive")
	if e != nil {
		return nil, e
	}
	rawDest, e := requiredString(args, "destination")
	if e != nil {
		return nil, e
	}
	formatArg, e := optionalString(args, "format", "")
	if e != nil {
		return nil, e
	}
	format, e := resolveArchiveFormat(formatArg, rawArchive)
	if e != nil {
		return nil, e
	}
	archivePath, e := s.authorizePath(plugin, rawArchive, false)
	if e != nil {
		return nil, e
	}
	dest, e := s.authorizePath(plugin, rawDest, true)
	if e != nil {
		return nil, e
	}
	st, e := s.statPath(ctx, archivePath)
	if e != nil {
		return nil, e
	}
	if st.IsSymlink {
		return nil, errs.New(errs.PermissionDenied, "symbolic links cannot be extracted")
	}
	if st.IsDir {
		return nil, errs.Invalid("archive path is not a regular file")
	}
	if st.Size < 0 {
		return nil, errs.Invalid("archive has an invalid size")
	}
	if e := s.ensureDestination(ctx, dest); e != nil {
		return nil, e
	}

	counts := &extractCounts{}
	switch format {
	case "tar", "tar.gz":
		if e := s.extractTar(ctx, archivePath, st.Size, format, dest, counts); e != nil {
			return nil, e
		}
	case "zip":
		if e := s.extractZip(ctx, archivePath, st.Size, dest, counts); e != nil {
			return nil, e
		}
	default:
		return nil, errs.Invalid("unsupported archive format")
	}
	return map[string]any{
		"ok":          true,
		"archive":     archivePath,
		"destination": dest,
		"format":      format,
		"entries":     counts.entries,
		"files":       counts.files,
		"dirs":        counts.dirs,
		"skipped":     counts.skipped,
		"bytes":       counts.bytes,
		"size":        counts.bytes,
	}, nil
}

func (s *Service) ensureDestination(ctx context.Context, dest string) *errs.Error {
	st, e := s.statPath(ctx, dest)
	if e != nil {
		if e.Code != errs.NotFound {
			return e
		}
		return s.adapter.FilesystemMkdir(ctx, dest, 0o755)
	}
	if st.IsSymlink {
		return errs.New(errs.PermissionDenied, "extraction destination must not be a symbolic link")
	}
	if !st.IsDir {
		return errs.New(errs.Conflict, "extraction destination is not a directory")
	}
	return nil
}

func (s *Service) extractTar(ctx context.Context, archivePath string, size int64, format, dest string, counts *extractCounts) *errs.Error {
	r := newAdapterReader(ctx, s.adapter, archivePath, size, s.opts.ChunkSize)
	defer r.Close()
	var tr *tar.Reader
	if format == "tar.gz" {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return errs.Invalid("invalid tar.gz archive")
		}
		defer gz.Close()
		tr = tar.NewReader(gz)
	} else {
		tr = tar.NewReader(r)
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if ee, ok := err.(*errs.Error); ok {
				return ee
			}
			return errs.Invalid("invalid tar archive")
		}
		if e := s.extractTarEntry(ctx, dest, tr, hdr, counts); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) extractTarEntry(ctx context.Context, dest string, tr *tar.Reader, hdr *tar.Header, counts *extractCounts) *errs.Error {
	isDir := false
	switch hdr.Typeflag {
	case tar.TypeDir:
		isDir = true
	case tar.TypeReg, tar.TypeRegA:
		// regular file
	case tar.TypeSymlink, tar.TypeLink:
		return errs.Invalid("archive contains a link entry")
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return errs.Invalid("archive contains an unsupported special file entry")
	default:
		return errs.Invalid("archive contains an unsupported entry type")
	}
	clean, skip, e := s.planExtraction(dest, hdr.Name, counts)
	if e != nil {
		return e
	}
	if skip {
		return nil
	}
	target := path.Join(dest, clean)
	if isDir {
		mode := os.FileMode(hdr.Mode).Perm()
		if mode == 0 {
			mode = 0o755
		}
		if e := s.ensureParentDirs(ctx, dest, clean); e != nil {
			return e
		}
		if e := s.adapter.FilesystemMkdir(ctx, target, mode); e != nil {
			return e
		}
		counts.dirs++
		return nil
	}
	size := hdr.Size
	if size < 0 {
		return errs.Invalid("archive entry has an invalid size")
	}
	if e := reserveExtractBytes(counts, size); e != nil {
		return e
	}
	mode := os.FileMode(hdr.Mode).Perm()
	if mode == 0 {
		mode = 0o644
	}
	if e := s.ensureParentDirs(ctx, dest, clean); e != nil {
		return e
	}
	produce := func(w io.Writer) error {
		n, err := io.CopyN(w, tr, size)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if n != size {
			return io.ErrUnexpectedEOF
		}
		var one [1]byte
		m, err := tr.Read(one[:])
		if m > 0 {
			return errors.New("archive entry is larger than declared")
		}
		if err != nil && err != io.EOF {
			return err
		}
		return nil
	}
	if e := s.writeExtractedFile(ctx, target, mode, produce); e != nil {
		return e
	}
	counts.files++
	return nil
}

func (s *Service) extractZip(ctx context.Context, archivePath string, size int64, dest string, counts *extractCounts) *errs.Error {
	ra := newAdapterReaderAt(ctx, s.adapter, archivePath, size, s.opts.ChunkSize)
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		if ee, ok := err.(*errs.Error); ok {
			return ee
		}
		return errs.Invalid("invalid zip archive")
	}
	for _, f := range zr.File {
		if e := s.extractZipEntry(ctx, dest, f, counts); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) extractZipEntry(ctx context.Context, dest string, f *zip.File, counts *extractCounts) *errs.Error {
	mode := f.Mode()
	if mode&os.ModeSymlink != 0 {
		return errs.Invalid("archive contains a symbolic link")
	}
	isDir := f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/")
	if !isDir && mode&os.ModeType != 0 {
		return errs.Invalid("archive contains an unsupported special file entry")
	}
	clean, skip, e := s.planExtraction(dest, f.Name, counts)
	if e != nil {
		return e
	}
	if skip {
		return nil
	}
	target := path.Join(dest, clean)
	if isDir {
		perm := mode.Perm()
		if perm == 0 {
			perm = 0o755
		}
		if e := s.ensureParentDirs(ctx, dest, clean); e != nil {
			return e
		}
		if e := s.adapter.FilesystemMkdir(ctx, target, perm); e != nil {
			return e
		}
		counts.dirs++
		return nil
	}
	if f.UncompressedSize64 > uint64(math.MaxInt64) {
		return errs.New(errs.RequestTooLarge, "archive entry is too large")
	}
	size := int64(f.UncompressedSize64)
	if e := reserveExtractBytes(counts, size); e != nil {
		return e
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	if e := s.ensureParentDirs(ctx, dest, clean); e != nil {
		return e
	}
	rc, err := f.Open()
	if err != nil {
		return errs.Invalid("archive contains an unreadable entry")
	}
	produce := func(w io.Writer) error {
		defer rc.Close()
		n, err := io.CopyN(w, rc, size)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if n != size {
			return io.ErrUnexpectedEOF
		}
		// Reading to EOF validates the entry checksum.
		if _, err := io.Copy(io.Discard, rc); err != nil {
			return err
		}
		return nil
	}
	if e := s.writeExtractedFile(ctx, target, perm, produce); e != nil {
		return e
	}
	counts.files++
	return nil
}

func (s *Service) planExtraction(dest, rawName string, counts *extractCounts) (clean string, skip bool, e *errs.Error) {
	counts.entries++
	if counts.entries > MaxArchiveEntries {
		return "", false, errs.New(errs.RequestTooLarge, "archive contains too many entries")
	}
	clean, skip, e = sanitizeArchiveName(rawName)
	if e != nil {
		return "", false, e
	}
	if skip {
		counts.skipped++
		return "", true, nil
	}
	target := path.Join(dest, clean)
	if !underDir(dest, target) {
		return "", false, errs.New(errs.PermissionDenied, "archive entry escapes the destination")
	}
	return clean, false, nil
}

func reserveExtractBytes(counts *extractCounts, size int64) *errs.Error {
	if size < 0 {
		return errs.Invalid("archive entry has an invalid size")
	}
	if size > MaxArchiveBytes-counts.bytes {
		return errs.New(errs.RequestTooLarge, "archive exceeds the maximum uncompressed size")
	}
	counts.bytes += size
	return nil
}

func (s *Service) ensureParentDirs(ctx context.Context, dest, clean string) *errs.Error {
	parts := strings.Split(clean, "/")
	cur := dest
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "" {
			continue
		}
		cur = path.Join(cur, parts[i])
		if !underDir(dest, cur) {
			return errs.New(errs.PermissionDenied, "archive entry escapes the destination")
		}
		if e := s.adapter.FilesystemMkdir(ctx, cur, 0o755); e != nil {
			return e
		}
	}
	return nil
}

func (s *Service) writeExtractedFile(ctx context.Context, target string, mode os.FileMode, produce func(io.Writer) error) *errs.Error {
	st, e := s.statPath(ctx, target)
	if e == nil {
		if st.IsDir {
			return errs.New(errs.Conflict, "refusing to overwrite a directory with a file")
		}
		if st.IsSymlink {
			return errs.New(errs.PermissionDenied, "refusing to write through a symbolic link")
		}
	} else if e.Code != errs.NotFound {
		return e
	}
	return s.writeFileStreamed(ctx, target, mode, produce)
}

// writeFileStreamed runs produce in a goroutine and feeds its output to an
// atomic adapter write. A producer error (short read, bad entry, source
// change) is delivered to the adapter as a pipe error so the temporary file is
// removed instead of committing truncated data.
func (s *Service) writeFileStreamed(ctx context.Context, target string, mode os.FileMode, produce func(io.Writer) error) *errs.Error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := produce(pw)
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
		done <- err
	}()
	writeErr := s.adapter.FilesystemWrite(ctx, target, pr, mode)
	if writeErr != nil {
		_ = pr.CloseWithError(io.ErrClosedPipe)
	}
	prodErr := <-done
	if prodErr != nil {
		return mapArchiveErr(prodErr, "streamed write failed")
	}
	return writeErr
}

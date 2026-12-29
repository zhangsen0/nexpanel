// Package archive implements bounded, safe extraction of plugin packages in
// .zip, .nxp (ZIP container), .tar and .tar.gz/.tgz format.
//
// Extraction is intentionally strict: only regular files and directories are
// accepted, all link and special entry types are rejected, entry names are
// validated against traversal and platform-specific escapes, executable file
// types and executable magic are rejected, and every limit is enforced while
// streaming (nothing is ever read fully into memory).
package archive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Hard extraction limits. Options may lower these values but never raise
// them above the constants.
const (
	MaxArchiveBytes     int64 = 512 << 20 // 512 MiB compressed input
	MaxExtractedBytes   int64 = 512 << 20 // 512 MiB total extracted files
	MaxFiles                  = 5000
	MaxFileBytes        int64 = 128 << 20 // 128 MiB per file
	MaxDepth                  = 32
	MaxCompressionRatio int64 = 200
	// ratioFloor ignores tiny highly-compressible files whose ratio is noise.
	ratioFloor int64 = 4096
)

// Options customizes extraction limits. Zero values select the documented
// defaults. Values above the hard caps are clamped down to the caps.
type Options struct {
	MaxArchiveBytes     int64
	MaxExtractedBytes   int64
	MaxFiles            int
	MaxFileBytes        int64
	MaxDepth            int
	MaxCompressionRatio int64
}

func (o Options) normalize() Options {
	if o.MaxArchiveBytes <= 0 || o.MaxArchiveBytes > MaxArchiveBytes {
		o.MaxArchiveBytes = MaxArchiveBytes
	}
	if o.MaxExtractedBytes <= 0 || o.MaxExtractedBytes > MaxExtractedBytes {
		o.MaxExtractedBytes = MaxExtractedBytes
	}
	if o.MaxFiles <= 0 || o.MaxFiles > MaxFiles {
		o.MaxFiles = MaxFiles
	}
	if o.MaxFileBytes <= 0 || o.MaxFileBytes > MaxFileBytes {
		o.MaxFileBytes = MaxFileBytes
	}
	if o.MaxDepth <= 0 || o.MaxDepth > MaxDepth {
		o.MaxDepth = MaxDepth
	}
	if o.MaxCompressionRatio <= 0 || o.MaxCompressionRatio > MaxCompressionRatio {
		o.MaxCompressionRatio = MaxCompressionRatio
	}
	return o
}

// Entry describes one extracted file or directory.
type Entry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	Dir    bool   `json:"dir,omitempty"`
}

// Manifest is the result of a successful extraction. Entries are sorted by
// path for deterministic output.
type Manifest struct {
	Format       string  `json:"format"`
	ArchiveBytes int64   `json:"archive_bytes"`
	TotalBytes   int64   `json:"total_bytes"`
	Files        int     `json:"files"`
	Entries      []Entry `json:"entries"`
}

// SafeExtract is an alias for Extract.
func SafeExtract(archivePath, destDir string, opts Options) (Manifest, error) {
	return Extract(archivePath, destDir, opts)
}

// Extract safely extracts archivePath into destDir. Supported formats are
// selected by extension: .zip, .nxp (ZIP container), .tar, .tar.gz and .tgz. On failure the
// extraction stops at the first offending entry; files and directories this
// call created are removed, while pre-existing files in destDir are left
// untouched. Callers should still extract into a dedicated staging
// directory.
func Extract(archivePath, destDir string, opts Options) (Manifest, error) {
	opts = opts.normalize()
	format, err := detectFormat(archivePath)
	if err != nil {
		return Manifest{}, err
	}
	info, err := os.Stat(archivePath)
	if err != nil {
		return Manifest{}, errs.New(errs.OSOperationFailed, "stat archive: "+err.Error())
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, errs.New(errs.InvalidArgument, "archive is not a regular file")
	}
	if info.Size() > opts.MaxArchiveBytes {
		return Manifest{}, errs.New(errs.RequestTooLarge, fmt.Sprintf("archive size %d exceeds limit %d", info.Size(), opts.MaxArchiveBytes))
	}

	destAbs, err := prepareDest(destDir)
	if err != nil {
		return Manifest{}, err
	}

	x := &extractor{
		opts:         opts,
		destAbs:      destAbs,
		archiveBytes: info.Size(),
		seen:         make(map[string]bool),
		fileParents:  make(map[string]bool),
	}
	var manifest Manifest
	manifest.Format = format
	manifest.ArchiveBytes = info.Size()

	switch format {
	case "zip":
		err = x.extractZip(archivePath)
	case "tar":
		err = x.extractTar(archivePath, false)
	case "tar.gz":
		err = x.extractTar(archivePath, true)
	default:
		err = errs.New(errs.Unsupported, "unsupported archive format")
	}
	if err != nil {
		x.cleanup()
		return Manifest{}, err
	}
	manifest.TotalBytes = x.totalBytes
	manifest.Files = x.files
	manifest.Entries = x.entries
	sort.Slice(manifest.Entries, func(i, j int) bool { return manifest.Entries[i].Path < manifest.Entries[j].Path })
	return manifest, nil
}

func detectFormat(archivePath string) (string, error) {
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".zip"), strings.HasSuffix(lower, ".nxp"):
		return "zip", nil
	case strings.HasSuffix(lower, ".tar"):
		return "tar", nil
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "tar.gz", nil
	default:
		return "", errs.New(errs.Unsupported, "unsupported archive extension (want .zip, .nxp, .tar, .tar.gz or .tgz)")
	}
}

func prepareDest(destDir string) (string, error) {
	if strings.TrimSpace(destDir) == "" {
		return "", errs.Invalid("destination directory is empty")
	}
	abs, err := filepath.Abs(destDir)
	if err != nil {
		return "", errs.Invalid("invalid destination directory: %v", err)
	}
	// Refuse a destination that is itself a symlink: extraction must not be
	// redirected outside the caller-chosen root.
	if fi, err := os.Lstat(abs); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", errs.Invalid("destination directory must not be a symlink")
		}
		if !fi.IsDir() {
			return "", errs.Invalid("destination exists and is not a directory")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", errs.New(errs.OSOperationFailed, "create destination: "+err.Error())
		}
	} else {
		return "", errs.New(errs.OSOperationFailed, "inspect destination: "+err.Error())
	}
	return abs, nil
}

type extractor struct {
	opts         Options
	destAbs      string
	archiveBytes int64
	entries      []Entry
	files        int
	entriesCount int
	totalBytes   int64
	seen         map[string]bool // files and dirs explicitly or implicitly created
	fileParents  map[string]bool // paths known to be files
	createdFiles []string
	createdDirs  []string
}

func (x *extractor) cleanup() {
	for i := len(x.createdFiles) - 1; i >= 0; i-- {
		_ = os.Remove(x.createdFiles[i])
	}
	for i := len(x.createdDirs) - 1; i >= 0; i-- {
		_ = os.Remove(x.createdDirs[i])
	}
}

func (x *extractor) extractZip(archivePath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return errs.New(errs.OSOperationFailed, "open archive: "+err.Error())
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return errs.New(errs.OSOperationFailed, "stat archive: "+err.Error())
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		return errs.New(errs.InvalidArgument, "invalid zip archive: "+err.Error())
	}
	for _, zf := range zr.File {
		name, isDir, err := x.checkName(zf.Name, zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/"))
		if err != nil {
			return err
		}
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			return errs.Invalid("archive entry %q: symlinks are not allowed", zf.Name)
		}
		if !mode.IsRegular() && !mode.IsDir() {
			return errs.Invalid("archive entry %q: special file types are not allowed", zf.Name)
		}
		if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errs.Invalid("archive entry %q: setuid/setgid/sticky modes are not allowed", zf.Name)
		}
		if zf.Flags&0x1 != 0 {
			return errs.Invalid("archive entry %q: encrypted entries are not allowed", zf.Name)
		}
		if isDir {
			if err := x.addDir(name); err != nil {
				return err
			}
			continue
		}
		if err := x.checkScriptExtension(name); err != nil {
			return err
		}
		if err := x.reserveFile(name); err != nil {
			return err
		}
		uncompressed := int64(zf.UncompressedSize64)
		compressed := int64(zf.CompressedSize64)
		if uncompressed < 0 || compressed < 0 {
			return errs.Invalid("archive entry %q: invalid size", zf.Name)
		}
		if uncompressed > x.opts.MaxFileBytes {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: size %d exceeds per-file limit %d", name, uncompressed, x.opts.MaxFileBytes))
		}
		if x.totalBytes+uncompressed > x.opts.MaxExtractedBytes {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: total extracted size exceeds limit %d", name, x.opts.MaxExtractedBytes))
		}
		if exceedsRatio(uncompressed, compressed, x.opts.MaxCompressionRatio) {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: compression ratio exceeds limit %d", name, x.opts.MaxCompressionRatio))
		}
		rc, err := zf.Open()
		if err != nil {
			return errs.New(errs.InvalidArgument, fmt.Sprintf("open archive entry %q: %v", name, err))
		}
		err = x.writeFile(name, rc, uncompressed)
		closeErr := rc.Close()
		if err == nil && closeErr != nil {
			err = errs.Invalid("archive entry %q: %v", name, closeErr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (x *extractor) extractTar(archivePath string, compressed bool) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return errs.New(errs.OSOperationFailed, "open archive: "+err.Error())
	}
	defer f.Close()
	var r io.Reader = f
	if compressed {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return errs.New(errs.InvalidArgument, "invalid gzip stream: "+err.Error())
		}
		defer gz.Close()
		r = gz
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errs.New(errs.InvalidArgument, "invalid tar archive: "+err.Error())
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
		case tar.TypeDir:
		case tar.TypeSymlink, tar.TypeLink:
			return errs.Invalid("archive entry %q: links are not allowed", hdr.Name)
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return errs.Invalid("archive entry %q: device/FIFO entries are not allowed", hdr.Name)
		case tar.TypeXHeader, tar.TypeXGlobalHeader:
			// PAX metadata headers carry no file payload; skip them.
			continue
		default:
			return errs.Invalid("archive entry %q: unsupported tar entry type %d", hdr.Name, hdr.Typeflag)
		}
		name, isDir, err := x.checkName(hdr.Name, hdr.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		mode := hdr.FileInfo().Mode()
		if mode&os.ModeSymlink != 0 {
			return errs.Invalid("archive entry %q: symlinks are not allowed", hdr.Name)
		}
		if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errs.Invalid("archive entry %q: setuid/setgid/sticky modes are not allowed", hdr.Name)
		}
		if isDir {
			if err := x.addDir(name); err != nil {
				return err
			}
			continue
		}
		if err := x.checkScriptExtension(name); err != nil {
			return err
		}
		if err := x.reserveFile(name); err != nil {
			return err
		}
		if hdr.Size < 0 || hdr.Size > x.opts.MaxFileBytes {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: size %d exceeds limits", name, hdr.Size))
		}
		if x.totalBytes+hdr.Size > x.opts.MaxExtractedBytes {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: total extracted size exceeds limit %d", name, x.opts.MaxExtractedBytes))
		}
		if compressed && exceedsRatio(hdr.Size, x.archiveBytes, x.opts.MaxCompressionRatio) {
			return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: compression ratio exceeds limit %d", name, x.opts.MaxCompressionRatio))
		}
		// The tar reader yields exactly hdr.Size bytes for a regular entry.
		lr := io.LimitReader(tr, hdr.Size)
		if err := x.writeFile(name, lr, hdr.Size); err != nil {
			return err
		}
	}
	return nil
}

// checkName validates an archive entry name and returns a clean slash path.
func (x *extractor) checkName(raw string, isDir bool) (string, bool, error) {
	if raw == "" {
		return "", false, errs.Invalid("archive contains an empty entry name")
	}
	if strings.ContainsRune(raw, 0) {
		return "", false, errs.Invalid("archive entry name contains NUL")
	}
	if strings.Contains(raw, "\\") {
		return "", false, errs.Invalid("archive entry %q: backslashes are not allowed", raw)
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "", false, errs.Invalid("archive entry %q: absolute paths are not allowed", raw)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", false, errs.Invalid("archive entry %q: drive-letter paths are not allowed", raw)
	}
	if !utf8.ValidString(raw) {
		return "", false, errs.Invalid("archive entry %q: name is not valid UTF-8", raw)
	}
	// Directory entries are conventionally written with a trailing slash.
	if strings.HasSuffix(raw, "/") {
		raw = strings.TrimSuffix(raw, "/")
		isDir = true
	}
	if raw == "" {
		return "", false, errs.Invalid("archive contains an empty entry name")
	}
	parts := strings.Split(raw, "/")
	if len(parts) > x.opts.MaxDepth {
		return "", false, errs.Invalid("archive entry %q: exceeds maximum depth %d", raw, x.opts.MaxDepth)
	}
	for _, p := range parts {
		if p == "" {
			return "", false, errs.Invalid("archive entry %q: empty path segment", raw)
		}
		if p == "." || p == ".." {
			return "", false, errs.Invalid("archive entry %q: path traversal is not allowed", raw)
		}
		if err := checkSegmentChars(p); err != nil {
			return "", false, errs.Invalid("archive entry %q: %v", raw, err)
		}
	}
	name := path.Clean(raw)
	if name == "." || strings.HasPrefix(name, "../") || name == ".." {
		return "", false, errs.Invalid("archive entry %q: unsafe path", raw)
	}
	return name, isDir, nil
}

func checkSegmentChars(seg string) error {
	for _, r := range seg {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("control characters are not allowed")
		}
		switch r {
		case ':', '*', '?', '<', '>', '|', '"':
			return fmt.Errorf("invalid character %q in path", r)
		}
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return fmt.Errorf("path segment must not end with a dot or space")
	}
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("reserved device name %q", seg)
	}
	return nil
}

func (x *extractor) checkScriptExtension(name string) error {
	lower := strings.ToLower(path.Base(name))
	for _, ext := range []string{".so", ".dll", ".dylib", ".exe", ".sh", ".bash", ".ps1", ".bat", ".cmd", ".com", ".msi"} {
		if strings.HasSuffix(lower, ext) {
			return errs.Invalid("archive entry %q: executable/script file type %s is not allowed", name, ext)
		}
	}
	return nil
}

// reserveFile checks duplicate and file/directory conflicts and counts the
// entry against MaxFiles.
func (x *extractor) reserveFile(name string) error {
	if err := x.countEntry(); err != nil {
		return err
	}
	if x.seen[name] {
		return errs.Invalid("archive entry %q: duplicate path", name)
	}
	if x.fileParents[name] {
		return errs.Invalid("archive entry %q: path conflicts with a file", name)
	}
	// No ancestor of the new file may already be a file.
	for parent := path.Dir(name); parent != "." && parent != "/"; parent = path.Dir(parent) {
		if x.fileParents[parent] {
			return errs.Invalid("archive entry %q: parent %q is a file", name, parent)
		}
	}
	x.seen[name] = true
	x.fileParents[name] = true
	return nil
}

func (x *extractor) addDir(name string) error {
	if err := x.countEntry(); err != nil {
		return err
	}
	if x.fileParents[name] {
		return errs.Invalid("archive entry %q: directory conflicts with a file", name)
	}
	if x.seen[name] {
		// Repeated directory entries are harmless but still duplicates.
		return errs.Invalid("archive entry %q: duplicate path", name)
	}
	x.seen[name] = true
	_, err := x.ensureDir(name)
	return err
}

func (x *extractor) countEntry() error {
	x.entriesCount++
	if x.entriesCount > x.opts.MaxFiles {
		return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive contains more than %d entries", x.opts.MaxFiles))
	}
	return nil
}

// ensureDir creates name (slash path) under destAbs without following
// symlinks and returns its absolute path.
func (x *extractor) ensureDir(name string) (string, error) {
	parts := strings.Split(name, "/")
	cur := x.destAbs
	for _, p := range parts {
		cur = filepath.Join(cur, p)
		fi, err := os.Lstat(cur)
		switch {
		case err == nil:
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", errs.Invalid("archive entry %q: path traverses a symlink", name)
			}
			if !fi.IsDir() {
				return "", errs.Invalid("archive entry %q: path component is not a directory", name)
			}
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(cur, 0o755); err != nil {
				return "", errs.New(errs.OSOperationFailed, "create directory: "+err.Error())
			}
			x.createdDirs = append(x.createdDirs, cur)
		default:
			return "", errs.New(errs.OSOperationFailed, "inspect path: "+err.Error())
		}
	}
	return cur, nil
}

func (x *extractor) acquireTarget(name string) (string, error) {
	if parent := path.Dir(name); parent != "." {
		if _, err := x.ensureDir(parent); err != nil {
			return "", err
		}
	}
	target := filepath.Join(x.destAbs, filepath.FromSlash(name))
	if !within(x.destAbs, target) {
		return "", errs.Invalid("archive entry %q escapes destination", name)
	}
	// Never write through a dangling or pre-existing file/symlink at target.
	if fi, err := os.Lstat(target); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", errs.Invalid("archive entry %q: destination is a symlink", name)
		}
		return "", errs.Invalid("archive entry %q: destination already exists", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errs.New(errs.OSOperationFailed, "inspect target: "+err.Error())
	}
	return target, nil
}

// writeFile streams r into a fresh file, enforcing per-file and total size
// limits while hashing, and rejects executable magic before committing.
func (x *extractor) writeFile(name string, r io.Reader, declaredSize int64) error {
	target, err := x.acquireTarget(name)
	if err != nil {
		return err
	}
	blockedErr := func(e error) error {
		// The caller cleanup removes whatever was created for the entry.
		return e
	}
	// Reserve against the per-file and total limits. declaredSize is the
	// archive-declared size; the copy itself enforces the same bound in case
	// a header lies (zip streams in particular).
	remainingTotal := x.opts.MaxExtractedBytes - x.totalBytes
	allowed := x.opts.MaxFileBytes
	if remainingTotal < allowed {
		allowed = remainingTotal
	}
	if allowed < 0 {
		return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: total extracted size limit reached", name))
	}
	if declaredSize > allowed {
		return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: exceeds extraction size limits", name))
	}

	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return errs.New(errs.OSOperationFailed, fmt.Sprintf("create %q: %v", name, err))
	}
	x.createdFiles = append(x.createdFiles, target)
	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(target)
		}
	}()

	br := bufio.NewReaderSize(r, 64*1024)
	magic, _ := br.Peek(4)
	if hasExecutableMagic(magic) {
		return blockedErr(errs.Invalid("archive entry %q: executable binary content is not allowed", name))
	}

	h := sha256.New()
	w := io.MultiWriter(f, h)
	buf := make([]byte, 64*1024)
	lr := io.LimitReader(br, allowed+1)
	n, copyErr := io.CopyBuffer(w, lr, buf)
	if copyErr != nil {
		return errs.New(errs.InvalidArgument, fmt.Sprintf("extract %q: %v", name, copyErr))
	}
	if n > allowed {
		return errs.New(errs.RequestTooLarge, fmt.Sprintf("archive entry %q: size exceeds extraction limits", name))
	}
	if declaredSize >= 0 && n != declaredSize {
		return errs.Invalid("archive entry %q: size mismatch (header %d, data %d)", name, declaredSize, n)
	}
	if err := f.Sync(); err != nil {
		return errs.New(errs.OSOperationFailed, fmt.Sprintf("sync %q: %v", name, err))
	}
	if err := f.Close(); err != nil {
		return errs.New(errs.OSOperationFailed, fmt.Sprintf("close %q: %v", name, err))
	}
	committed = true
	x.totalBytes += n
	x.files++
	x.entries = append(x.entries, Entry{
		Path:   name,
		Size:   n,
		SHA256: hex.EncodeToString(h.Sum(nil)),
	})
	return nil
}

func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// hasExecutableMagic reports whether b starts with a known executable format:
// ELF, PE/MZ, Mach-O (32/64-bit, both endiannesses, fat) or Java class files
// sharing the Mach-O fat magic (0xcafebabe).
func hasExecutableMagic(b []byte) bool {
	if len(b) >= 4 {
		switch {
		case b[0] == 0x7f && b[1] == 'E' && b[2] == 'L' && b[3] == 'F':
			return true
		case b[0] == 'M' && b[1] == 'Z':
			return true
		case b[0] == 0xfe && b[1] == 0xed && b[2] == 0xfa && (b[3] == 0xce || b[3] == 0xcf):
			return true
		case b[0] == 0xce && b[1] == 0xfa && b[2] == 0xed && b[3] == 0xfe:
			return true
		case b[0] == 0xcf && b[1] == 0xfa && b[2] == 0xed && b[3] == 0xfe:
			return true
		case b[0] == 0xca && b[1] == 0xfe && b[2] == 0xba && b[3] == 0xbe:
			return true
		case b[0] == 0xca && b[1] == 0xfe && b[2] == 0xba && b[3] == 0xbf:
			return true
		}
	}
	return false
}

// exceedsRatio reports whether uncompressed/compressed exceeds ratio for a
// file large enough for the ratio to be meaningful. A zero compressed size
// with non-trivial uncompressed data counts as exceeding the ratio.
func exceedsRatio(uncompressed, compressed, ratio int64) bool {
	if ratio <= 0 || uncompressed <= ratioFloor {
		return false
	}
	if compressed <= 0 {
		return true
	}
	return uint64(uncompressed) > uint64(compressed)*uint64(ratio)
}

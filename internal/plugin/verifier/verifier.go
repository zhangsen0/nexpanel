// Package verifier validates an extracted plugin directory before it can be
// activated: manifest rules and compatibility, the NVM module and its
// exports, declared entrypoints, UI entry files, forbidden file types and an
// optional file-list digest manifest.
package verifier

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

const (
	// DefaultManifestPath, DefaultModulePath and FileListName are the fixed
	// package layout names.
	DefaultManifestPath = "plugin.json"
	DefaultModulePath   = "module.nvm"
	// FileListName is the optional package file-list manifest. When present
	// it must cover every regular file in the package except itself.
	FileListName = "files.json"

	MaxManifestBytes = 1 << 20
	MaxFiles         = 10000
	MaxFileBytes     = 128 << 20
	MaxTotalBytes    = 512 << 20
)

// Options supplies verification context and optional strictness switches.
type Options struct {
	CoreVersion        string
	Platform           string
	KnownCapabilities  map[string]bool
	AllowCoreNamespace bool
	// ManifestPath and ModulePath default to plugin.json and module.nvm.
	ManifestPath string
	ModulePath   string
	// RequireFileList rejects packages that omit files.json.
	RequireFileList bool
	// MaxFiles caps the number of regular files in the package (default
	// MaxFiles).
	MaxFiles int
}

// Result describes a fully verified package.
type Result struct {
	Dir              string             `json:"dir"`
	Manifest         *manifest.Manifest `json:"manifest"`
	Module           *nvm.Module        `json:"-"`
	Files            []string           `json:"files"`
	Exports          []string           `json:"exports"`
	TotalBytes       int64              `json:"total_bytes"`
	FileListVerified bool               `json:"file_list_verified"`
}

// FileEntry is one entry in files.json.
type FileEntry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// FileList is the files.json schema.
type FileList struct {
	SchemaVersion int         `json:"schema_version"`
	Files         []FileEntry `json:"files"`
}

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

func invalid(format string, args ...any) *errs.Error {
	return errs.New(errs.PluginInvalid, fmt.Sprintf(format, args...))
}

// VerifyDir verifies dir. It returns a *Result on success and a stable
// *errs.Error (PLUGIN_INVALID or PLUGIN_INCOMPATIBLE) on failure.
func VerifyDir(dir string, opts Options) (*Result, error) {
	if opts.ManifestPath == "" {
		opts.ManifestPath = DefaultManifestPath
	}
	if opts.ModulePath == "" {
		opts.ModulePath = DefaultModulePath
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = MaxFiles
	}
	if err := checkRelPath(opts.ManifestPath); err != nil {
		return nil, invalid("manifest path: %v", err)
	}
	if err := checkRelPath(opts.ModulePath); err != nil {
		return nil, invalid("module path: %v", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, invalid("invalid plugin directory: %v", err)
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return nil, invalid("plugin directory is not accessible: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, invalid("plugin directory must be a real directory")
	}

	files, sizes, total, err := scanFiles(abs, opts)
	if err != nil {
		return nil, err
	}

	// Manifest: strict decode plus context validation.
	manifestRaw, err := readBounded(filepath.Join(abs, filepath.FromSlash(opts.ManifestPath)), MaxManifestBytes)
	if err != nil {
		return nil, invalid("read %s: %v", opts.ManifestPath, err)
	}
	m, issues := manifest.Validate(manifestRaw, manifest.ValidateOptions{
		CoreVersion:        opts.CoreVersion,
		Platform:           opts.Platform,
		KnownCapabilities:  opts.KnownCapabilities,
		AllowCoreNamespace: opts.AllowCoreNamespace,
	})
	if len(issues) > 0 {
		code := errs.PluginInvalid
		compatibilityOnly := true
		for _, is := range issues {
			if is.Path == "$.min_core_version" {
				continue
			}
			if is.Path == "$.platforms" && strings.Contains(is.Message, "does not support current platform") {
				continue
			}
			compatibilityOnly = false
		}
		if compatibilityOnly {
			code = errs.PluginIncompatible
		}
		return nil, errs.New(code, "manifest: "+issues.Error())
	}
	if m == nil {
		return nil, invalid("manifest could not be decoded")
	}

	// NVM module: decode and validate (Decode also validates).
	moduleRaw, err := readBounded(filepath.Join(abs, filepath.FromSlash(opts.ModulePath)), nvm.MaxModuleBytes)
	if err != nil {
		return nil, invalid("read %s: %v", opts.ModulePath, err)
	}
	mod, derr := nvm.Decode(moduleRaw)
	if derr != nil {
		return nil, invalid("NVM module: %s", derr.Error())
	}
	if verr := nvm.Validate(mod); verr != nil {
		return nil, invalid("NVM module: %s", verr.Error())
	}

	// Every manifest entrypoint must be an exported NVM function.
	for name, fn := range m.Entrypoints {
		if _, ok := mod.Exports[fn]; !ok {
			return nil, invalid("entrypoint %q references missing NVM export %q", name, fn)
		}
	}

	// UI declaration: the entry file must exist (routes are page ids rendered
	// by the entry UI, not file paths, so no per-route file is required).
	if m.UI != nil {
		entry := m.UI.Entry
		if err := checkRelPath(entry); err != nil {
			return nil, invalid("ui.entry: %v", err)
		}
		entryPath := filepath.Join(abs, filepath.FromSlash(entry))
		if !withinDir(abs, entryPath) {
			return nil, invalid("ui.entry escapes plugin directory")
		}
		efi, err := os.Lstat(entryPath)
		if err != nil {
			return nil, invalid("UI entry %q is missing", entry)
		}
		if efi.Mode()&os.ModeSymlink != 0 || !efi.Mode().IsRegular() {
			return nil, invalid("UI entry %q must be a regular file", entry)
		}
	}

	// Optional files.json package digest manifest.
	fileListVerified := false
	if _, ok := files[FileListName]; ok {
		if err := verifyFileList(abs, files, sizes); err != nil {
			return nil, err
		}
		fileListVerified = true
	} else if opts.RequireFileList {
		return nil, invalid("%s is required but missing", FileListName)
	}

	allFiles := make([]string, 0, len(files))
	for p := range files {
		allFiles = append(allFiles, p)
	}
	sort.Strings(allFiles)
	exports := make([]string, 0, len(mod.Exports))
	for name := range mod.Exports {
		exports = append(exports, name)
	}
	sort.Strings(exports)

	return &Result{
		Dir:              abs,
		Manifest:         m,
		Module:           mod,
		Files:            allFiles,
		Exports:          exports,
		TotalBytes:       total,
		FileListVerified: fileListVerified,
	}, nil
}

// scanFiles walks the package without following symlinks, rejecting links,
// special files, forbidden script/executable types and executable magic.
func scanFiles(root string, opts Options) (map[string]int64, map[string]os.FileInfo, int64, error) {
	files := map[string]int64{}
	sizes := map[string]os.FileInfo{}
	var total int64
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return invalid("package contains a symlink: %s", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return invalid("package contains a special file: %s", rel)
		}
		if len(files) >= opts.MaxFiles {
			return invalid("package contains more than %d files", opts.MaxFiles)
		}
		if info.Size() > MaxFileBytes {
			return invalid("file %s exceeds the maximum file size", rel)
		}
		total += info.Size()
		if total > MaxTotalBytes {
			return invalid("package exceeds the maximum total size")
		}
		if err := checkForbiddenName(rel); err != nil {
			return err
		}
		if err := checkExecutableMagic(p, rel, info.Size()); err != nil {
			return err
		}
		files[rel] = info.Size()
		sizes[rel] = info
		return nil
	})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return nil, nil, 0, e
		}
		return nil, nil, 0, invalid("scan package: %v", err)
	}
	return files, sizes, total, nil
}

func checkForbiddenName(rel string) error {
	lower := strings.ToLower(filepath.Base(rel))
	for _, ext := range []string{".so", ".dll", ".dylib", ".exe", ".sh", ".bash", ".ps1", ".bat", ".cmd", ".com", ".msi"} {
		if strings.HasSuffix(lower, ext) {
			return invalid("forbidden file type %s: %s", ext, rel)
		}
	}
	return nil
}

func checkExecutableMagic(path, rel string, size int64) error {
	if size < 2 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return invalid("open %s: %v", rel, err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return invalid("read %s: %v", rel, err)
	}
	if hasExecutableMagic(buf[:n]) {
		return invalid("forbidden executable content: %s", rel)
	}
	return nil
}

func hasExecutableMagic(b []byte) bool {
	if len(b) < 2 {
		return false
	}
	if b[0] == 'M' && b[1] == 'Z' {
		return true
	}
	if len(b) < 4 {
		return false
	}
	switch {
	case b[0] == 0x7f && b[1] == 'E' && b[2] == 'L' && b[3] == 'F':
		return true
	case b[0] == 0xfe && b[1] == 0xed && b[2] == 0xfa && (b[3] == 0xce || b[3] == 0xcf):
		return true
	case b[0] == 0xce && b[1] == 0xfa && b[2] == 0xed && b[3] == 0xfe:
		return true
	case b[0] == 0xcf && b[1] == 0xfa && b[2] == 0xed && b[3] == 0xfe:
		return true
	case b[0] == 0xca && b[1] == 0xfe && b[2] == 0xba && (b[3] == 0xbe || b[3] == 0xbf):
		return true
	}
	return false
}

func verifyFileList(root string, files map[string]int64, sizes map[string]os.FileInfo) error {
	raw, err := readBounded(filepath.Join(root, FileListName), MaxManifestBytes)
	if err != nil {
		return invalid("read %s: %v", FileListName, err)
	}
	var list FileList
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return invalid("%s: %v", FileListName, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return invalid("%s: trailing data", FileListName)
	}
	if list.SchemaVersion != 1 {
		return invalid("%s: schema_version must be 1", FileListName)
	}
	listed := map[string]bool{}
	for i, e := range list.Files {
		if err := checkRelPath(e.Path); err != nil {
			return invalid("%s files[%d].path: %v", FileListName, i, err)
		}
		if e.Path == FileListName {
			return invalid("%s must not list itself", FileListName)
		}
		if listed[e.Path] {
			return invalid("%s: duplicate path %q", FileListName, e.Path)
		}
		listed[e.Path] = true
		if e.SizeBytes < 0 {
			return invalid("%s: negative size for %q", FileListName, e.Path)
		}
		if !sha256Re.MatchString(e.SHA256) {
			return invalid("%s: invalid sha256 for %q", FileListName, e.Path)
		}
		actualSize, ok := files[e.Path]
		if !ok {
			return invalid("%s lists missing file %q", FileListName, e.Path)
		}
		if actualSize != e.SizeBytes {
			return invalid("size mismatch for %q: manifest %d, disk %d", e.Path, e.SizeBytes, actualSize)
		}
		sum, err := hashFile(filepath.Join(root, filepath.FromSlash(e.Path)))
		if err != nil {
			return invalid("hash %q: %v", e.Path, err)
		}
		if sum != e.SHA256 {
			return invalid("sha256 mismatch for %q", e.Path)
		}
	}
	for p := range files {
		if p == FileListName {
			continue
		}
		if !listed[p] {
			return invalid("file %q is not covered by %s", p, FileListName)
		}
	}
	return nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 64*1024)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	if fi.Size() > limit {
		return nil, fmt.Errorf("file is %d bytes (max %d)", fi.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return data, nil
}

func checkRelPath(p string) error {
	if p == "" || len(p) > 1024 {
		return fmt.Errorf("invalid path")
	}
	if !utf8.ValidString(p) || strings.ContainsRune(p, 0) || strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("path must be relative with forward slashes")
	}
	if len(p) >= 2 && p[1] == ':' {
		return fmt.Errorf("drive-letter paths are not allowed")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("path contains control characters")
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("path contains an empty, '.' or '..' segment")
		}
	}
	return nil
}

func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

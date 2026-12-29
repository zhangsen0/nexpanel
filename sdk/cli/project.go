package cli

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/sdk"
	"github.com/zhangsen0/nexpanel/sdk/nexscript"
)

const (
	maxPackageFiles      = 2000
	maxPackageFileBytes  = 8 << 20
	maxPackageTotalBytes = 32 << 20
	maxPackagePathDepth  = 16
)

// hostPlatform is the OS/arch the developer tool itself runs on.
func hostPlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// currentPlatform is the plugin target platform used for manifest validation.
// On developer machines that are not themselves supported plugin targets (for
// example macOS), the SDK validates against the default linux/amd64 target.
func currentPlatform() string {
	p := hostPlatform()
	switch p {
	case "linux/amd64", "linux/arm64", "windows/amd64":
		return p
	}
	return "linux/amd64"
}

type prepared struct {
	Dir          string
	Manifest     *manifest.Manifest
	RawManifest  []byte
	Sources      []nexscript.Source
	Result       *nexscript.Result
	RawModule    []byte
	Warnings     []string
	UsedCaps     []string
	HostCalls    []nexscript.HostCall
	Builtin      bool
	Platform     string
	Schema       *sdk.HostAPISchema
	GeneratedAt  time.Time
	ReleaseBuild bool
}

// validateOptions builds manifest validation options for the SDK target core
// and the supplied platform.
func validateOptions(schema *sdk.HostAPISchema, platform string, builtin bool) manifest.ValidateOptions {
	return manifest.ValidateOptions{
		CoreVersion:          CoreVersion,
		Platform:             platform,
		KnownCapabilities:    schema.KnownCapabilityIDs(),
		ProviderCapabilities: schema.ProviderCapabilityIDs(),
		// The CLI flag is named --builtin for historical release-tooling
		// compatibility, but its meaning is now "allow the official core.
		// namespace" rather than "this package is embedded in core".
		AllowCoreNamespace: builtin,
	}
}

func loadSources(dir string) ([]nexscript.Source, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "source", "*.nxs"))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no .nxs files found under source/ (expected source/main.nxs)")
	}
	sort.Strings(matches)
	hasMain := false
	sources := make([]nexscript.Source, 0, len(matches))
	for _, p := range matches {
		base := filepath.Base(p)
		if base == "main.nxs" {
			hasMain = true
		}
		content, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		sources = append(sources, nexscript.Source{Name: "source/" + base, Content: content})
	}
	if !hasMain {
		return nil, fmt.Errorf("source/main.nxs is required")
	}
	return sources, nil
}

func checkUIFile(dir string, entry string) error {
	full := filepath.Join(dir, filepath.FromSlash(entry))
	info, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("ui entry %q: %w", entry, err)
	}
	if info.IsDir() {
		return fmt.Errorf("ui entry %q is a directory, expected a file", entry)
	}
	return nil
}

// prepareProject loads and fully checks a source project without writing any
// files. It validates the manifest, compiles all sources, validates the NVM
// module, checks entrypoints/permissions/host calls and the UI entry file.
func prepareProject(dir string, builtin bool) (*prepared, error) {
	dir = filepath.Clean(dir)
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return nil, err
	}
	rawManifest, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, fmt.Errorf("read plugin.json: %w", err)
	}
	platform := currentPlatform()
	m, issues := manifest.Validate(rawManifest, validateOptions(schema, platform, builtin))
	if len(issues) > 0 {
		return nil, fmt.Errorf("plugin.json: %v", issues)
	}
	sources, err := loadSources(dir)
	if err != nil {
		return nil, err
	}
	res, err := nexscript.CompileSources(sources)
	if err != nil {
		return nil, fmt.Errorf("compile failed: %s", nexscript.FormatError(err))
	}
	if verr := nvm.Validate(res.Module); verr != nil {
		return nil, fmt.Errorf("NVM validation failed: %v", verr)
	}
	warnings, err := checkCompiled(m, res, schema)
	if err != nil {
		return nil, err
	}
	if m.UI != nil {
		if err := checkUIFile(dir, m.UI.Entry); err != nil {
			return nil, err
		}
	}
	rawMod, err := nvm.Encode(res.Module)
	if err != nil {
		return nil, fmt.Errorf("encode module: %w", err)
	}
	used := make([]string, 0, len(res.Capabilities))
	used = append(used, res.Capabilities...)
	return &prepared{
		Dir: dir, Manifest: m, RawManifest: rawManifest, Sources: sources, Result: res,
		RawModule: rawMod, Warnings: warnings, UsedCaps: used, HostCalls: res.HostCalls,
		Builtin: builtin, Platform: platform, Schema: schema,
	}, nil
}

// checkCompiled performs static checks on a freshly compiled project:
// entrypoints point at exported functions, host call names exist in the Host
// API schema, panel.core.invoke uses literal capability/operation strings and
// every used capability is declared in the manifest.
func checkCompiled(m *manifest.Manifest, res *nexscript.Result, schema *sdk.HostAPISchema) ([]string, error) {
	for name, fn := range m.Entrypoints {
		if _, ok := res.Module.Exports[fn]; !ok {
			return nil, fmt.Errorf("entrypoint %q references %q, which is not exported (export it with `export fn %s`)", name, fn, fn)
		}
	}
	declared := map[string]bool{}
	for _, c := range m.Capabilities {
		declared[c] = true
	}
	used := map[string]bool{}
	hostNames := schema.HostCallNames()
	knownCaps := schema.KnownCapabilityIDs()
	providerPlugin := len(m.Provides) > 0
	for _, hc := range res.HostCalls {
		if !hostNames[hc.Name] {
			return nil, fmt.Errorf("%s:%d:%d: host call %q is not declared in sdk/host-api.schema.json", hc.File, hc.Line, hc.Col, hc.Name)
		}
		if hc.Name != "panel.core.invoke" {
			continue
		}
		if hc.Capability == "" {
			return nil, fmt.Errorf("%s:%d:%d: panel.core.invoke requires string literal capability and operation arguments so permissions can be checked", hc.File, hc.Line, hc.Col)
		}
		if hc.Operation == "" && !providerPlugin {
			return nil, fmt.Errorf("%s:%d:%d: panel.core.invoke requires string literal capability and operation arguments so permissions can be checked", hc.File, hc.Line, hc.Col)
		}
		if !knownCaps[hc.Capability] {
			return nil, fmt.Errorf("%s:%d:%d: capability %q is not in the Host API schema", hc.File, hc.Line, hc.Col, hc.Capability)
		}
		if !declared[hc.Capability] {
			return nil, fmt.Errorf("%s:%d:%d: capability %q is used but not declared in plugin.json capabilities", hc.File, hc.Line, hc.Col, hc.Capability)
		}
		// Provider plugins forward the dynamic operation they were dispatched
		// by the provider router; the capability itself must still be literal.
		if capDef, ok := schema.Capability(hc.Capability); ok && hc.Operation != "" {
			foundOp := false
			for _, op := range capDef.Operations {
				if op.Name == hc.Operation {
					foundOp = true
					break
				}
			}
			if !foundOp {
				return nil, fmt.Errorf("%s:%d:%d: capability %q has no operation %q in the Host API schema", hc.File, hc.Line, hc.Col, hc.Capability, hc.Operation)
			}
		}
		used[hc.Capability] = true
	}
	var warnings []string
	for _, c := range m.Capabilities {
		if used[c] {
			continue
		}
		if cap, ok := schema.Capability(c); ok && cap.Risk == "high" {
			warnings = append(warnings, fmt.Sprintf("capability %q (high risk) is declared but not used by the source; consider removing it", c))
		}
	}
	return warnings, nil
}

// --- package file collection and reproducible zip creation -----------------

type packFile struct {
	Path    string
	Content []byte
}

func forbiddenExtension(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".so", ".dll", ".dylib", ".exe", ".com", ".msi", ".scr", ".jar", ".class",
		".sh", ".bash", ".zsh", ".fish", ".ps1", ".psm1", ".bat", ".cmd", ".vbs", ".py", ".pl", ".rb":
		return true
	}
	return false
}

func looksLikeNativeBinary(data []byte) bool {
	if len(data) >= 4 && data[0] == 0x7f && data[1] == 'E' && data[2] == 'L' && data[3] == 'F' {
		return true
	}
	if len(data) >= 4 {
		magic := binary.BigEndian.Uint32(data[:4])
		switch magic {
		case 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe, 0xcafebabe:
			if magic == 0xcafebabe {
				// Java class files also start with CAFEBABE; only treat it as
				// a native binary when the extension is not .class (those are
				// already rejected by forbiddenExtension).
				return true
			}
			return true
		}
	}
	if len(data) >= 64 && data[0] == 'M' && data[1] == 'Z' {
		// Accept MZ only when it looks like a PE file; plain text starting
		// with "MZ" is not treated as a binary.
		if off := int(binary.LittleEndian.Uint32(data[0x3c:0x40])); off > 0 && off+4 <= len(data) && string(data[off:off+4]) == "PE\x00\x00" {
			return true
		}
	}
	return false
}

// safePackagePath rejects absolute paths, traversal, backslashes, drive
// prefixes and empty path segments.
func safePackagePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || strings.Contains(p, "\\") {
		return false
	}
	if len(p) >= 2 && p[1] == ':' {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func fileDepth(p string) int { return strings.Count(p, "/") + 1 }

func collectPackage(dir string, m *manifest.Manifest, rawManifest, moduleRaw []byte) ([]packFile, []string, error) {
	var warnings []string
	var files []packFile
	seen := map[string]bool{}
	var total int64
	add := func(p string, content []byte) error {
		if seen[p] {
			return fmt.Errorf("duplicate package file %q", p)
		}
		if !safePackagePath(p) {
			return fmt.Errorf("unsafe package path %q", p)
		}
		if fileDepth(p) > maxPackagePathDepth {
			return fmt.Errorf("package path %q is too deep", p)
		}
		if forbiddenExtension(p) {
			return fmt.Errorf("forbidden file type in package: %q", p)
		}
		if len(content) > maxPackageFileBytes {
			return fmt.Errorf("file %q exceeds %d bytes", p, maxPackageFileBytes)
		}
		if looksLikeNativeBinary(content) {
			return fmt.Errorf("native binary content is not allowed: %q", p)
		}
		total += int64(len(content))
		if total > maxPackageTotalBytes {
			return fmt.Errorf("package exceeds %d bytes", maxPackageTotalBytes)
		}
		if len(files)+1 > maxPackageFiles {
			return fmt.Errorf("package exceeds %d files", maxPackageFiles)
		}
		seen[p] = true
		files = append(files, packFile{Path: p, Content: content})
		return nil
	}
	if err := add("plugin.json", rawManifest); err != nil {
		return nil, nil, err
	}
	if err := add("module.nvm", moduleRaw); err != nil {
		return nil, nil, err
	}
	for _, optional := range []string{"README.md", "SIGNATURE.ed25519"} {
		raw, err := os.ReadFile(filepath.Join(dir, optional))
		if err != nil {
			if os.IsNotExist(err) {
				if optional == "README.md" {
					warnings = append(warnings, "README.md is missing")
				}
				continue
			}
			return nil, nil, fmt.Errorf("read %s: %w", optional, err)
		}
		if err := add(optional, raw); err != nil {
			return nil, nil, err
		}
	}
	addTree := func(name string) error {
		root := filepath.Join(dir, name)
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s must be a directory", name)
		}
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("symbolic links are not allowed in plugin packages: %s", p)
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("special files are not allowed in plugin packages: %s", p)
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			content, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return add(rel, content)
		})
	}
	for _, tree := range []string{"ui", "assets", "migrations"} {
		if err := addTree(tree); err != nil {
			return nil, nil, err
		}
	}
	// A manifest may point ui.entry outside ui/. Support that by adding the
	// entry file explicitly (and warn that sibling assets are not packaged).
	if m.UI != nil && !seen[m.UI.Entry] {
		p := filepath.Join(dir, filepath.FromSlash(m.UI.Entry))
		content, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, fmt.Errorf("ui entry %q: %w", m.UI.Entry, err)
		}
		if err := add(m.UI.Entry, content); err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, fmt.Sprintf("ui entry %q is outside ui/; only the entry file itself was packaged", m.UI.Entry))
	}
	if m.UI != nil && !seen[m.UI.Entry] {
		return nil, nil, fmt.Errorf("ui entry %q is not part of the package", m.UI.Entry)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, warnings, nil
}

// zipPackageBytes writes a reproducible zip: fixed 1980-01-01 timestamps,
// sorted entries, deterministic permissions and deflate compression.
func zipPackageBytes(files []packFile) ([]byte, error) {
	sorted := append([]packFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fixed := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, f := range sorted {
		hdr := &zip.FileHeader{Name: f.Path, Method: zip.Deflate}
		hdr.Modified = fixed
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			return nil, err
		}
		if _, err := w.Write(f.Content); err != nil {
			zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeFileAtomic(dst string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nexpanel-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// --- module inspection ------------------------------------------------------

// scanModule checks the serialized module itself: every CALL_HOST must name a
// documented host call, and every string constant that is a known capability
// id must be declared by the manifest. It is used for packages that do not
// ship source.
func scanModule(mod *nvm.Module, m *manifest.Manifest, schema *sdk.HostAPISchema) (used []string, hostCalls []string, warnings []string, err error) {
	declared := map[string]bool{}
	for _, c := range m.Capabilities {
		declared[c] = true
	}
	hostNames := schema.HostCallNames()
	for fi := range mod.Functions {
		fn := &mod.Functions[fi]
		for pc := 0; pc < len(fn.Code); {
			size, e := nvm.InstructionSize(fn.Code, pc)
			if e != nil {
				return nil, nil, nil, fmt.Errorf("function %q: %w", fn.Name, e)
			}
			if fn.Code[pc] == nvm.OpCallHost {
				idx := int(binary.BigEndian.Uint16(fn.Code[pc+1 : pc+3]))
				if idx >= len(mod.Constants) {
					return nil, nil, nil, fmt.Errorf("function %q: host call constant index %d out of range", fn.Name, idx)
				}
				name := mod.Constants[idx].Str
				if mod.Constants[idx].Kind != nvm.KindString {
					return nil, nil, nil, fmt.Errorf("function %q: host call name is not a string constant", fn.Name)
				}
				if !hostNames[name] {
					return nil, nil, nil, fmt.Errorf("function %q: unknown host call %q", fn.Name, name)
				}
				hostCalls = append(hostCalls, name)
			}
			pc += size
		}
	}
	known := schema.KnownCapabilityIDs()
	usedSet := map[string]bool{}
	for _, c := range mod.Constants {
		if c.Kind != nvm.KindString || !known[c.Str] {
			continue
		}
		if !declared[c.Str] {
			return nil, nil, nil, fmt.Errorf("module uses capability %q but plugin.json does not declare it", c.Str)
		}
		usedSet[c.Str] = true
	}
	for c := range usedSet {
		used = append(used, c)
	}
	sort.Strings(used)
	for _, c := range m.Capabilities {
		if usedSet[c] {
			continue
		}
		if cap, ok := schema.Capability(c); ok && cap.Risk == "high" {
			warnings = append(warnings, fmt.Sprintf("capability %q (high risk) is declared but not referenced by the module; consider removing it", c))
		}
	}
	return used, hostCalls, warnings, nil
}

func checkEntrypoints(m *manifest.Manifest, mod *nvm.Module) error {
	for name, fn := range m.Entrypoints {
		if _, ok := mod.Exports[fn]; !ok {
			return fmt.Errorf("entrypoint %q references %q, which is not an exported NVM function", name, fn)
		}
	}
	return nil
}

func readModuleFile(dir string) (*nvm.Module, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "module.nvm"))
	if err != nil {
		return nil, fmt.Errorf("read module.nvm: %w (run `nexpanel plugin build`)", err)
	}
	mod, err := nvm.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("module.nvm: %w", err)
	}
	if verr := nvm.Validate(mod); verr != nil {
		return nil, fmt.Errorf("module.nvm: %v", verr)
	}
	return mod, nil
}

func scanForbiddenTree(dir string) error {
	root := filepath.Clean(dir)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if forbiddenExtension(rel) {
			return fmt.Errorf("forbidden file type in plugin directory: %s", rel)
		}
		// Inspect a bounded prefix for native binary magic.
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		head := make([]byte, 4096)
		n, _ := io.ReadFull(f, head)
		if looksLikeNativeBinary(head[:n]) {
			return fmt.Errorf("native binary content is not allowed: %s", rel)
		}
		return nil
	})
}

func formatIssues(dir string, issues manifest.Issues) string {
	if len(issues) == 0 {
		return ""
	}
	parts := make([]string, 0, len(issues))
	for _, is := range issues {
		parts = append(parts, path.Join(dir, "plugin.json")+": "+is.Path+": "+is.Message)
	}
	return strings.Join(parts, "; ")
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

package cli

import (
	"archive/zip"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/sdk"
	"github.com/zhangsen0/nexpanel/sdk/templates"
)

var pluginIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,127}$`)

func pluginUsage(w io.Writer) {
	fmt.Fprintln(w, `Plugin commands:
  plugin init <name> [--template=hello] [--dir=.] [--id=...] [--name=...] [--version=...] [--description=...] [--vendor=...]
  plugin dev [--dir=.] [--addr=127.0.0.1:8090] [--os=linux-debian] [--builtin]
  plugin test [--dir=.] [--builtin]
  plugin build [--dir=.] [--release] [--builtin]
  plugin pack [--dir=.] [--release] [--builtin]
  plugin validate <dir|package.nxp> [--builtin]
  plugin menu validate [--dir=.] [--builtin]
  plugin menu preview [--dir=.] [--builtin] [--html] [--no-serve] [--addr=...]
  plugin api list [--json]
  plugin api explain <capability> [--json]
  plugin doctor [--dir=.] [--builtin]`)
}

func runPlugin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		pluginUsage(stderr)
		return 2
	}
	switch args[0] {
	case "init":
		return runPluginInit(args[1:], stdout, stderr)
	case "build":
		return runPluginBuild(args[1:], stdout, stderr, true)
	case "pack":
		return runPluginBuild(args[1:], stdout, stderr, true)
	case "test":
		return runPluginBuild(args[1:], stdout, stderr, false)
	case "validate":
		return runPluginValidate(args[1:], stdout, stderr)
	case "menu":
		return runPluginMenu(args[1:], stdout, stderr)
	case "api":
		return runPluginAPI(args[1:], stdout, stderr)
	case "doctor":
		return runPluginDoctor(args[1:], stdout, stderr)
	case "dev":
		return runPluginDev(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		pluginUsage(stdout)
		return 0
	default:
		return failf(stderr, "unknown plugin command %q (try `nexpanel plugin --help`)", args[0])
	}
}

func validatePluginID(id string) error {
	if !pluginIDRe.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("invalid plugin id %q: use lower-case letters, digits, '-' and '.' (2..128 chars), e.g. web.nginx-manager", id)
	}
	if strings.HasPrefix(id, "core.") {
		return fmt.Errorf("plugin id %q uses the reserved core.* namespace", id)
	}
	return nil
}

func humanizeID(id string) string {
	last := id
	if i := strings.LastIndex(last, "."); i >= 0 {
		last = last[i+1:]
	}
	parts := strings.FieldsFunc(last, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	for i, p := range parts {
		runes := []rune(p)
		if len(runes) > 0 {
			runes[0] = unicode.ToUpper(runes[0])
		}
		parts[i] = string(runes)
	}
	if len(parts) == 0 {
		return id
	}
	return strings.Join(parts, " ")
}

func runPluginInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	template := fs.String("template", "hello", "project template")
	dir := fs.String("dir", ".", "parent directory in which to create the project (or the project directory itself when <name> is '.')")
	idFlag := fs.String("id", "", "plugin id (defaults to <name>)")
	nameFlag := fs.String("name", "", "display name (defaults to a humanized plugin id)")
	version := fs.String("version", "1.0.0", "plugin version (SemVer)")
	description := fs.String("description", "", "plugin description")
	vendor := fs.String("vendor", "example.org", "plugin vendor")
	minCore := fs.String("min-core-version", CoreVersion, "minimum core version")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin init <name> [--template=hello] [--dir=.] [--id=...]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 1 {
		fs.Usage()
		return 2
	}
	arg := positional[0]
	if arg != "." && (arg == ".." || strings.ContainsAny(arg, `/\`)) {
		return failf(stderr, "project name %q must be a simple directory name", arg)
	}
	id := *idFlag
	if id == "" {
		if arg == "." {
			return failf(stderr, "--id is required when initializing into the current directory")
		}
		id = arg
	}
	if err := validatePluginID(id); err != nil {
		return failf(stderr, "%v", err)
	}
	if !templates.Has(*template) {
		return failf(stderr, "unknown template %q (available: %s)", *template, strings.Join(templates.Names(), ", "))
	}
	targetDir := *dir
	if arg != "." {
		targetDir = filepath.Join(*dir, arg)
	}
	targetDir = filepath.Clean(targetDir)
	display := *nameFlag
	if display == "" {
		display = humanizeID(id)
	}
	desc := *description
	if desc == "" {
		desc = fmt.Sprintf("%s — a NexPanel plugin", display)
	}
	files, err := templates.Render(*template, templates.Data{
		ID:             id,
		Name:           display,
		Version:        *version,
		Description:    desc,
		Vendor:         *vendor,
		MinCoreVersion: *minCore,
	})
	if err != nil {
		return failf(stderr, "%v", err)
	}
	// Render a valid manifest before touching the filesystem.
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return failf(stderr, "%v", err)
	}
	for _, f := range files {
		if f.Path != "plugin.json" {
			continue
		}
		if _, issues := manifest.Validate(f.Content, validateOptions(schema, currentPlatform(), false)); len(issues) > 0 {
			return failf(stderr, "plugin.json generated from template %q is invalid: %v", *template, issues)
		}
	}
	if info, err := os.Stat(targetDir); err == nil {
		if !info.IsDir() {
			return failf(stderr, "target %q exists and is not a directory", targetDir)
		}
	} else if !os.IsNotExist(err) {
		return failf(stderr, "%v", err)
	}
	var existing []string
	for _, f := range files {
		dst := filepath.Join(targetDir, filepath.FromSlash(f.Path))
		if _, err := os.Lstat(dst); err == nil {
			existing = append(existing, f.Path)
		} else if !os.IsNotExist(err) {
			return failf(stderr, "%v", err)
		}
	}
	if len(existing) > 0 {
		return failf(stderr, "refusing to overwrite existing file(s) in %s: %s", targetDir, strings.Join(existing, ", "))
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return failf(stderr, "%v", err)
	}
	for _, f := range files {
		dst := filepath.Join(targetDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return failf(stderr, "%v", err)
		}
		if err := os.WriteFile(dst, f.Content, 0o644); err != nil {
			return failf(stderr, "%v", err)
		}
	}
	fmt.Fprintf(stdout, "created plugin %s in %s (template %s)\n", id, filepath.ToSlash(targetDir), *template)
	for _, f := range files {
		fmt.Fprintf(stdout, "  %s\n", f.Path)
	}
	fmt.Fprintf(stdout, "next steps:\n  cd %s\n  nexpanel plugin test\n  nexpanel plugin dev\n", filepath.ToSlash(targetDir))
	return 0
}

type buildOutput struct {
	Artifact  string
	SHA256    string
	Size      int
	Manifest  *manifest.Manifest
	Module    *nvm.Module
	UsedCaps  []string
	Warnings  []string
	Release   bool
	FileCount int
}

func buildProject(dir string, builtin, release bool) (*buildOutput, error) {
	prep, err := prepareProject(dir, builtin)
	if err != nil {
		return nil, err
	}
	files, packWarnings, err := collectPackage(prep.Dir, prep.Manifest, prep.RawManifest, prep.RawModule)
	if err != nil {
		return nil, err
	}
	zipBytes, err := zipPackageBytes(files)
	if err != nil {
		return nil, fmt.Errorf("create package: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(prep.Dir, "module.nvm"), prep.RawModule, 0o644); err != nil {
		return nil, fmt.Errorf("write module.nvm: %w", err)
	}
	artifact := filepath.Join(prep.Dir, "dist", fmt.Sprintf("%s-%s.nxp", prep.Manifest.ID, prep.Manifest.Version))
	if err := writeFileAtomic(artifact, zipBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write package %s: %w", artifact, err)
	}
	warnings := append(append([]string(nil), prep.Warnings...), packWarnings...)
	return &buildOutput{
		Artifact:  artifact,
		SHA256:    sha256Hex(zipBytes),
		Size:      len(zipBytes),
		Manifest:  prep.Manifest,
		Module:    prep.Result.Module,
		UsedCaps:  prep.UsedCaps,
		Warnings:  warnings,
		Release:   release,
		FileCount: len(files),
	}, nil
}

func printWarnings(w io.Writer, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
}

func runPluginBuild(args []string, stdout, stderr io.Writer, write bool) int {
	name := "plugin test"
	if write {
		name = "plugin build"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "plugin project directory")
	release := fs.Bool("release", false, "mark as a release build (package remains reproducible)")
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: nexpanel %s [--dir=.] [--release] [--builtin]\n", name)
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 0 {
		fs.Usage()
		return 2
	}
	if write {
		out, err := buildProject(*dir, *builtin, *release)
		if err != nil {
			return failf(stderr, "%v", err)
		}
		printWarnings(stderr, out.Warnings)
		kind := "package"
		if out.Release {
			kind = "release package"
		}
		fmt.Fprintf(stdout, "built %s@%s\n", out.Manifest.ID, out.Manifest.Version)
		fmt.Fprintf(stdout, "  module:  %s\n", filepath.ToSlash(filepath.Join(filepath.Clean(*dir), "module.nvm")))
		fmt.Fprintf(stdout, "  %s: %s (%d bytes, %d files, sha256 %s)\n", kind, filepath.ToSlash(out.Artifact), out.Size, out.FileCount, out.SHA256)
		return 0
	}
	prep, err := prepareProject(*dir, *builtin)
	if err != nil {
		return failf(stderr, "%v", err)
	}
	files, packWarnings, err := collectPackage(prep.Dir, prep.Manifest, prep.RawManifest, prep.RawModule)
	if err != nil {
		return failf(stderr, "%v", err)
	}
	warnings := append(append([]string(nil), prep.Warnings...), packWarnings...)
	printWarnings(stderr, warnings)
	fmt.Fprintf(stdout, "test ok: %s@%s — %d function(s), %d host call(s), %d capability use(s), %d package file(s)\n",
		prep.Manifest.ID, prep.Manifest.Version, len(prep.Result.Module.Functions), len(prep.HostCalls), len(prep.UsedCaps), len(files))
	fmt.Fprintln(stdout, "checks: manifest, NexScript compile, NVM validation, entrypoints, Host API names, capability declarations, UI entry, package files")
	return 0
}

type validationSummary struct {
	ID        string
	Version   string
	Kind      string
	Functions int
	Files     int
	UsedCaps  []string
	Warnings  []string
}

func runPluginValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin validate <dir|package.nxp> [--builtin]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 1 {
		fs.Usage()
		return 2
	}
	target := positional[0]
	info, err := os.Stat(target)
	if err != nil {
		return failf(stderr, "%v", err)
	}
	var summary *validationSummary
	if info.IsDir() {
		summary, err = validateDirectory(target, *builtin)
	} else {
		if !strings.EqualFold(filepath.Ext(target), ".nxp") {
			return failf(stderr, "validate expects a plugin directory or a .nxp package, got %s", target)
		}
		summary, err = validateNXPPackage(target, *builtin)
	}
	if err != nil {
		return failf(stderr, "%v", err)
	}
	printWarnings(stderr, summary.Warnings)
	fmt.Fprintf(stdout, "valid %s %s@%s — %d function(s), %d file(s), used capabilities: %s\n",
		summary.Kind, summary.ID, summary.Version, summary.Functions, summary.Files, strings.Join(summary.UsedCaps, ", "))
	return 0
}

func validateDirectory(dir string, builtin bool) (*validationSummary, error) {
	dir = filepath.Clean(dir)
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return nil, err
	}
	rawManifest, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, fmt.Errorf("read plugin.json: %w", err)
	}
	m, issues := manifest.Validate(rawManifest, validateOptions(schema, currentPlatform(), builtin))
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s", formatIssues(dir, issues))
	}
	if err := scanForbiddenTree(dir); err != nil {
		return nil, err
	}
	rawModule, err := os.ReadFile(filepath.Join(dir, "module.nvm"))
	if err != nil {
		return nil, fmt.Errorf("read module.nvm: %w (run `nexpanel plugin build`)", err)
	}
	mod, err := nvm.Decode(rawModule)
	if err != nil {
		return nil, fmt.Errorf("module.nvm: %w", err)
	}
	if verr := nvm.Validate(mod); verr != nil {
		return nil, fmt.Errorf("module.nvm: %v", verr)
	}
	if err := checkEntrypoints(m, mod); err != nil {
		return nil, err
	}
	if m.UI != nil {
		if err := checkUIFile(dir, m.UI.Entry); err != nil {
			return nil, err
		}
	}
	files, packWarnings, err := collectPackage(dir, m, rawManifest, rawModule)
	if err != nil {
		return nil, err
	}
	summary := &validationSummary{ID: m.ID, Version: m.Version, Kind: "directory", Functions: len(mod.Functions), Files: len(files)}
	var warnings []string
	warnings = append(warnings, packWarnings...)
	if _, err := os.Stat(filepath.Join(dir, "source", "main.nxs")); err == nil {
		prep, err := prepareProject(dir, builtin)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(prep.Result.Module, mod) {
			return nil, fmt.Errorf("module.nvm is out of date with source; run `nexpanel plugin build`")
		}
		summary.UsedCaps = prep.UsedCaps
		warnings = append(prep.Warnings, warnings...)
	} else {
		used, _, scanWarnings, err := scanModule(mod, m, schema)
		if err != nil {
			return nil, err
		}
		summary.UsedCaps = used
		warnings = append(scanWarnings, warnings...)
	}
	summary.Warnings = warnings
	return summary, nil
}

// readNXPPackage reads a .nxp zip with strict path and size validation.
func readNXPPackage(p string) (map[string][]byte, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, fmt.Errorf("open package: %w", err)
	}
	defer zr.Close()
	files := map[string][]byte{}
	var total int64
	fileCount := 0
	entryCount := 0
	for _, f := range zr.File {
		entryCount++
		if entryCount > maxPackageFiles*2 {
			return nil, fmt.Errorf("package has too many entries (limit %d)", maxPackageFiles*2)
		}
		name := f.Name
		isDir := strings.HasSuffix(name, "/") || f.FileInfo().IsDir()
		clean := strings.TrimSuffix(name, "/")
		if !safePackagePath(clean) {
			return nil, fmt.Errorf("unsafe path in package: %q", name)
		}
		if fileDepth(clean) > maxPackagePathDepth {
			return nil, fmt.Errorf("path too deep in package: %q", name)
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symbolic links are not allowed in packages: %q", name)
		}
		if isDir {
			continue
		}
		if !mode.IsRegular() {
			return nil, fmt.Errorf("special files are not allowed in packages: %q", name)
		}
		if _, dup := files[clean]; dup {
			return nil, fmt.Errorf("duplicate entry in package: %q", clean)
		}
		if forbiddenExtension(clean) {
			return nil, fmt.Errorf("forbidden file type in package: %q", clean)
		}
		if f.UncompressedSize64 > maxPackageFileBytes {
			return nil, fmt.Errorf("file %q exceeds %d bytes", clean, maxPackageFileBytes)
		}
		fileCount++
		if fileCount > maxPackageFiles {
			return nil, fmt.Errorf("package exceeds %d files", maxPackageFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open %q: %w", clean, err)
		}
		content, err := io.ReadAll(io.LimitReader(rc, maxPackageFileBytes+1))
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", clean, err)
		}
		if len(content) > maxPackageFileBytes {
			return nil, fmt.Errorf("file %q exceeds %d bytes", clean, maxPackageFileBytes)
		}
		total += int64(len(content))
		if total > maxPackageTotalBytes {
			return nil, fmt.Errorf("package exceeds %d bytes uncompressed", maxPackageTotalBytes)
		}
		if looksLikeNativeBinary(content) {
			return nil, fmt.Errorf("native binary content is not allowed: %q", clean)
		}
		files[clean] = content
	}
	return files, nil
}

func validateNXPPackage(p string, builtin bool) (*validationSummary, error) {
	files, err := readNXPPackage(p)
	if err != nil {
		return nil, err
	}
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return nil, err
	}
	rawManifest, ok := files["plugin.json"]
	if !ok {
		return nil, fmt.Errorf("package is missing plugin.json")
	}
	m, issues := manifest.Validate(rawManifest, validateOptions(schema, currentPlatform(), builtin))
	if len(issues) > 0 {
		return nil, fmt.Errorf("package plugin.json: %v", issues)
	}
	rawModule, ok := files["module.nvm"]
	if !ok {
		return nil, fmt.Errorf("package is missing module.nvm")
	}
	mod, err := nvm.Decode(rawModule)
	if err != nil {
		return nil, fmt.Errorf("module.nvm: %w", err)
	}
	if verr := nvm.Validate(mod); verr != nil {
		return nil, fmt.Errorf("module.nvm: %v", verr)
	}
	if err := checkEntrypoints(m, mod); err != nil {
		return nil, err
	}
	if m.UI != nil {
		if _, ok := files[m.UI.Entry]; !ok {
			return nil, fmt.Errorf("ui entry %q is missing from the package", m.UI.Entry)
		}
	}
	used, _, warnings, err := scanModule(mod, m, schema)
	if err != nil {
		return nil, err
	}
	if _, ok := files["README.md"]; !ok {
		warnings = append(warnings, "README.md is missing from the package")
	}
	return &validationSummary{
		ID: m.ID, Version: m.Version, Kind: "package", Functions: len(mod.Functions),
		Files: len(files), UsedCaps: used, Warnings: warnings,
	}, nil
}

// --- doctor ----------------------------------------------------------------

func goVersionAtLeast(version string, major, minor int) bool {
	v := strings.TrimPrefix(version, "go")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return false
	}
	ma, err1 := strconv.Atoi(parts[0])
	mi, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	if ma != major {
		return ma > major
	}
	return mi >= minor
}

func runPluginDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "plugin project directory")
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin doctor [--dir=.] [--builtin]")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 0 {
		fs.Usage()
		return 2
	}
	dirPath := filepath.Clean(*dir)
	failed := false
	report := func(ok bool, label, detail string) {
		status := "ok"
		if !ok {
			status = "FAIL"
		}
		fmt.Fprintf(stdout, "[%s] %s", status, label)
		if detail != "" {
			fmt.Fprintf(stdout, ": %s", detail)
		}
		fmt.Fprintln(stdout)
		if !ok {
			failed = true
		}
	}
	report(goVersionAtLeast(runtime.Version(), 1, 24), "Go toolchain", runtime.Version()+" (need >= go1.24); host "+hostPlatform()+", target "+currentPlatform())
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		report(false, "Host API schema", err.Error())
		return 1
	}
	report(true, "Host API schema", fmt.Sprintf("%d capabilities, api_version %s", len(schema.Capabilities), schema.APIVersion))

	var m *manifest.Manifest
	rawManifest, err := os.ReadFile(filepath.Join(dirPath, "plugin.json"))
	if err != nil {
		report(false, "plugin.json", err.Error())
	} else {
		mm, issues := manifest.Validate(rawManifest, validateOptions(schema, currentPlatform(), *builtin))
		if len(issues) > 0 {
			report(false, "plugin.json", issues.Error())
		} else {
			m = mm
			report(true, "plugin.json", fmt.Sprintf("%s@%s", m.ID, m.Version))
		}
	}
	// Source checks.
	if _, err := os.Stat(filepath.Join(dirPath, "source", "main.nxs")); err != nil {
		report(false, "source/main.nxs", err.Error())
	} else {
		report(true, "source/main.nxs", "present")
	}
	var compiled *nvm.Module
	if m != nil {
		prep, err := prepareProject(dirPath, *builtin)
		if err != nil {
			report(false, "compile and static checks", err.Error())
		} else {
			compiled = prep.Result.Module
			report(true, "compile and static checks", fmt.Sprintf("%d function(s), %d host call(s), %d capability use(s)", len(compiled.Functions), len(prep.HostCalls), len(prep.UsedCaps)))
			printWarnings(stdout, prep.Warnings)
		}
	}
	// Module check.
	rawModule, modErr := os.ReadFile(filepath.Join(dirPath, "module.nvm"))
	if modErr != nil {
		report(false, "module.nvm", modErr.Error()+" (run `nexpanel plugin build`)")
	} else if mod, err := nvm.Decode(rawModule); err != nil {
		report(false, "module.nvm", err.Error())
	} else if verr := nvm.Validate(mod); verr != nil {
		report(false, "module.nvm", verr.Error())
	} else if compiled != nil && !reflect.DeepEqual(compiled, mod) {
		report(false, "module.nvm", "out of date with source/main.nxs (run `nexpanel plugin build`)")
	} else {
		report(true, "module.nvm", fmt.Sprintf("%d function(s)", len(mod.Functions)))
	}
	// UI check.
	if m != nil && m.UI != nil {
		if err := checkUIFile(dirPath, m.UI.Entry); err != nil {
			report(false, "ui entry", err.Error())
		} else {
			report(true, "ui entry", m.UI.Entry)
		}
	} else if m != nil {
		report(true, "ui entry", "not declared (background plugin)")
	}
	if _, err := os.Stat(filepath.Join(dirPath, "README.md")); err != nil {
		report(false, "README.md", "missing (recommended)")
	} else {
		report(true, "README.md", "present")
	}
	if failed {
		fmt.Fprintln(stderr, "doctor found problems")
		return 1
	}
	fmt.Fprintln(stdout, "doctor: all checks passed")
	return 0
}

// sortedKeys is a small helper used by report-style outputs.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

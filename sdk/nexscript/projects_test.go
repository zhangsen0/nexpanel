package nexscript

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/sdk"
	"github.com/zhangsen0/nexpanel/sdk/templates"
)

func repoRoot() string { return filepath.Join("..", "..") }

func validateOptions(builtin bool) manifest.ValidateOptions {
	return manifest.ValidateOptions{
		CoreVersion:       "0.1.0",
		Platform:          runtime.GOOS + "/" + runtime.GOARCH,
		KnownCapabilities: sdk.MustHostAPISchema().KnownCapabilityIDs(),
		Builtin:           builtin,
	}
}

func TestBuiltinPluginsCompileAndMatchCommittedModules(t *testing.T) {
	schema := sdk.MustHostAPISchema()
	ids := []string{"dashboard", "file-manager", "process-manager", "task-center", "plugin-center"}
	for _, dir := range ids {
		t.Run(dir, func(t *testing.T) {
			root := filepath.Join(repoRoot(), "builtin-plugins", dir)
			raw, err := os.ReadFile(filepath.Join(root, "plugin.json"))
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			m, issues := manifest.Validate(raw, validateOptions(true))
			if len(issues) != 0 {
				t.Fatalf("manifest issues: %v", issues)
			}
			src, err := os.ReadFile(filepath.Join(root, "source", "main.nxs"))
			if err != nil {
				t.Fatalf("read source: %v", err)
			}
			rel := "source/main.nxs"
			res, err := CompileSources([]Source{{Name: rel, Content: src}})
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if err := nvm.Validate(res.Module); err != nil {
				t.Fatalf("compiled module invalid: %v", err)
			}
			// Every entrypoint must reference an exported NVM function.
			for name, fn := range m.Entrypoints {
				if _, ok := res.Module.Exports[fn]; !ok {
					t.Fatalf("entrypoint %q -> %q is not exported (exports: %v)", name, fn, res.Module.Exports)
				}
			}
			// Every statically discovered capability use must be declared.
			declared := map[string]bool{}
			for _, c := range m.Capabilities {
				declared[c] = true
				if !schema.KnownCapabilityIDs()[c] {
					t.Fatalf("capability %q is not in the Host API schema", c)
				}
			}
			for _, used := range res.Capabilities {
				if !declared[used] {
					t.Fatalf("source uses capability %q that the manifest does not declare", used)
				}
			}
			// The committed module.nvm must be exactly what the compiler emits
			// from the committed source, so stale artifacts are caught in CI.
			rawMod, err := os.ReadFile(filepath.Join(root, "module.nvm"))
			if err != nil {
				t.Fatalf("read module.nvm: %v (run go run ./tools/nxc -o %s/module.nvm %s)", err, filepath.Join("builtin-plugins", dir), rel)
			}
			committed, err := nvm.Decode(rawMod)
			if err != nil {
				t.Fatalf("decode module.nvm: %v", err)
			}
			if err := nvm.Validate(committed); err != nil {
				t.Fatalf("committed module invalid: %v", err)
			}
			if !reflect.DeepEqual(committed, res.Module) {
				t.Fatalf("builtin-plugins/%s/module.nvm is out of date; re-run go run ./tools/nxc -o %s/module.nvm %s", dir, rel, rel)
			}
			if _, err := os.Stat(filepath.Join(root, "README.md")); err != nil {
				t.Fatalf("README.md: %v", err)
			}
		})
	}
}

func TestTemplatesRenderValidateAndCompile(t *testing.T) {
	schema := sdk.MustHostAPISchema()
	names := templates.Names()
	if len(names) < 7 {
		t.Fatalf("expected at least 7 templates, got %v", names)
	}
	want := []string{"hello", "read-only", "crud", "service-manager", "long-task", "scheduled-job", "event-listener"}
	sort.Strings(want)
	got := append([]string(nil), names...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("templates = %v, want %v", names, want)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			files, err := templates.Render(name, templates.Data{
				ID:             "dev.example." + name,
				Name:           "示例 " + name,
				Version:        "1.0.0",
				Description:    "SDK template " + name,
				Vendor:         "example.org",
				MinCoreVersion: "0.1.0",
			})
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			byPath := map[string][]byte{}
			for _, f := range files {
				byPath[f.Path] = f.Content
				if strings.Contains(string(f.Content), "__PLUGIN_") {
					t.Fatalf("unresolved placeholder in %s", f.Path)
				}
			}
			raw, ok := byPath["plugin.json"]
			if !ok {
				t.Fatal("missing plugin.json")
			}
			m, issues := manifest.Validate(raw, validateOptions(false))
			if len(issues) != 0 {
				t.Fatalf("manifest issues: %v", issues)
			}
			src, ok := byPath["source/main.nxs"]
			if !ok {
				t.Fatal("missing source/main.nxs")
			}
			res, err := CompileSources([]Source{{Name: "source/main.nxs", Content: src}})
			if err != nil {
				t.Fatalf("compile template: %v", err)
			}
			if err := nvm.Validate(res.Module); err != nil {
				t.Fatalf("template module invalid: %v", err)
			}
			for ep, fn := range m.Entrypoints {
				if _, ok := res.Module.Exports[fn]; !ok {
					t.Fatalf("entrypoint %q -> %q not exported", ep, fn)
				}
			}
			declared := map[string]bool{}
			for _, c := range m.Capabilities {
				declared[c] = true
				if !schema.KnownCapabilityIDs()[c] {
					t.Fatalf("template declares unknown capability %q", c)
				}
			}
			for _, used := range res.Capabilities {
				if !declared[used] {
					t.Fatalf("template uses capability %q without declaring it", used)
				}
			}
			ui, ok := byPath["ui/index.html"]
			if !ok {
				t.Fatal("missing ui/index.html")
			}
			if !strings.Contains(string(ui), "/static/plugin-bridge.js") {
				t.Fatal("template UI must load the Shell-provided /static/plugin-bridge.js")
			}
			if strings.Contains(string(ui), "window.NexPanel =") {
				t.Fatal("template UI must not define its own window.NexPanel")
			}
			if _, ok := byPath["README.md"]; !ok {
				t.Fatal("missing README.md")
			}
		})
	}
}

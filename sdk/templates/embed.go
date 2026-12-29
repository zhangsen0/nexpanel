// Package templates embeds the official NexScript plugin scaffolds used by
// `nexpanel plugin init`. Every template is a complete, compilable project.
package templates

import (
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// FS holds the raw template directories.
//
//go:embed hello read-only crud service-manager long-task scheduled-job event-listener
var FS embed.FS

// Ordered list of supported template names.
var names = []string{
	"hello",
	"read-only",
	"crud",
	"service-manager",
	"long-task",
	"scheduled-job",
	"event-listener",
}

// Data holds values substituted into a template.
type Data struct {
	ID             string
	Name           string
	Version        string
	Description    string
	Vendor         string
	MinCoreVersion string
}

// File is one rendered project file.
type File struct {
	Path    string
	Content []byte
}

// Names returns the supported template names in a stable order.
func Names() []string {
	out := make([]string, len(names))
	copy(out, names)
	return out
}

// Has reports whether name is a supported template.
func Has(name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return s
	}
	return string(b[1 : len(b)-1])
}

// Render reads a template, applies substitutions and returns sorted files.
// plugin.json.tmpl becomes plugin.json and README.md.tmpl becomes README.md.
func Render(name string, d Data) ([]File, error) {
	if !Has(name) {
		return nil, fmt.Errorf("unknown template %q (available: %s)", name, strings.Join(names, ", "))
	}
	if d.Version == "" {
		d.Version = "1.0.0"
	}
	if d.MinCoreVersion == "" {
		d.MinCoreVersion = "0.1.0"
	}
	if d.Vendor == "" {
		d.Vendor = "example.org"
	}
	if d.Description == "" {
		d.Description = "A NexPanel plugin."
	}
	plainReplacer := strings.NewReplacer(
		"__PLUGIN_ID_JSON__", jsonEscape(d.ID),
		"__PLUGIN_ID__", d.ID,
		"__PLUGIN_NAME_JSON__", jsonEscape(d.Name),
		"__PLUGIN_NAME__", d.Name,
		"__PLUGIN_VERSION_JSON__", jsonEscape(d.Version),
		"__PLUGIN_VERSION__", d.Version,
		"__PLUGIN_DESCRIPTION_JSON__", jsonEscape(d.Description),
		"__PLUGIN_DESCRIPTION__", d.Description,
		"__PLUGIN_VENDOR_JSON__", jsonEscape(d.Vendor),
		"__PLUGIN_VENDOR__", d.Vendor,
		"__PLUGIN_MIN_CORE_VERSION__", d.MinCoreVersion,
	)
	htmlReplacer := strings.NewReplacer(
		"__PLUGIN_ID_JSON__", jsonEscape(d.ID),
		"__PLUGIN_ID__", html.EscapeString(d.ID),
		"__PLUGIN_NAME_JSON__", jsonEscape(d.Name),
		"__PLUGIN_NAME__", html.EscapeString(d.Name),
		"__PLUGIN_VERSION_JSON__", jsonEscape(d.Version),
		"__PLUGIN_VERSION__", html.EscapeString(d.Version),
		"__PLUGIN_DESCRIPTION_JSON__", jsonEscape(d.Description),
		"__PLUGIN_DESCRIPTION__", html.EscapeString(d.Description),
		"__PLUGIN_VENDOR_JSON__", jsonEscape(d.Vendor),
		"__PLUGIN_VENDOR__", html.EscapeString(d.Vendor),
		"__PLUGIN_MIN_CORE_VERSION__", d.MinCoreVersion,
	)
	var out []File
	root := name
	err := fs.WalkDir(FS, root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, root+"/")
		raw, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		target := rel
		switch {
		case rel == "plugin.json.tmpl":
			target = "plugin.json"
		case rel == "README.md.tmpl":
			target = "README.md"
		}
		target = path.Clean(target)
		if target == "." || strings.HasPrefix(target, "../") || strings.HasPrefix(target, "/") {
			return fmt.Errorf("template %s produced an unsafe path %q", name, target)
		}
		replacer := plainReplacer
		if strings.HasSuffix(strings.ToLower(target), ".html") {
			replacer = htmlReplacer
		}
		out = append(out, File{Path: target, Content: []byte(replacer.Replace(string(raw)))})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

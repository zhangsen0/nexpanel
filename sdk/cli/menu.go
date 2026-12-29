package cli

import (
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/sdk"
)

func runPluginMenu(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: nexpanel plugin menu <validate|preview> [flags]")
		return 2
	}
	switch args[0] {
	case "validate":
		return runMenuValidate(args[1:], stdout, stderr)
	case "preview":
		return runMenuPreview(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, "usage: nexpanel plugin menu <validate|preview> [--dir=.] [--builtin]")
		return 0
	default:
		return failf(stderr, "unknown menu command %q", args[0])
	}
}

func loadProjectManifest(dir string, builtin bool) (*manifest.Manifest, *sdk.HostAPISchema, error) {
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Clean(dir), "plugin.json"))
	if err != nil {
		return nil, nil, fmt.Errorf("read plugin.json: %w", err)
	}
	m, issues := manifest.Validate(raw, validateOptions(schema, currentPlatform(), builtin))
	if len(issues) > 0 {
		return m, schema, &menuIssuesError{issues: issues}
	}
	return m, schema, nil
}

type menuIssuesError struct {
	issues manifest.Issues
}

func (e *menuIssuesError) Error() string { return "plugin.json: " + e.issues.Error() }

func printMenuIssues(stderr io.Writer, err error) bool {
	if e, ok := err.(*menuIssuesError); ok {
		fmt.Fprintln(stderr, "plugin.json menu validation failed:")
		for _, is := range e.issues {
			fmt.Fprintf(stderr, "  %s: %s\n", is.Path, is.Message)
		}
		return true
	}
	return false
}

func runMenuValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin menu validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "plugin project directory")
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin menu validate [--dir=.] [--builtin]")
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
	m, _, err := loadProjectManifest(*dir, *builtin)
	if err != nil {
		if printMenuIssues(stderr, err) {
			return 1
		}
		return failf(stderr, "%v", err)
	}
	if m.UI == nil || m.UI.Navigation == nil {
		if m.UI == nil {
			fmt.Fprintln(stdout, "menu validate: no ui declared (background plugin, nothing to validate)")
		} else {
			fmt.Fprintln(stdout, "menu validate: no navigation declared (background plugin, nothing to validate)")
		}
		return 0
	}
	n := m.UI.Navigation
	groupLabel := n.GroupID
	if n.Group != nil {
		groupLabel = n.Group.ID
	}
	items := append([]manifest.NavItem(nil), n.Items...)
	manifest.SortNavigationItems(items)
	fmt.Fprintf(stdout, "menu validate: ok — %d item(s), group %q, routes %s\n", len(items), groupLabel, strings.Join(m.UI.Routes, ", "))
	for _, it := range items {
		fmt.Fprintf(stdout, "  %-20s %-16s order=%-4d icon=%-10s route=%s caps=[%s]\n",
			it.ID, it.Title, it.Order, it.Icon, it.Route, strings.Join(it.RequiredCapabilities, ", "))
	}
	return 0
}

type menuItemView struct {
	manifest.NavItem
}

type menuView struct {
	PluginID   string
	PluginName string
	GroupID    string
	GroupTitle string
	GroupIcon  string
	Items      []manifest.NavItem
}

func buildMenuView(m *manifest.Manifest) *menuView {
	if m.UI == nil || m.UI.Navigation == nil {
		return nil
	}
	n := m.UI.Navigation
	v := &menuView{PluginID: m.ID, PluginName: m.Name}
	if n.Group != nil {
		v.GroupID = n.Group.ID
		v.GroupTitle = n.Group.Title
		v.GroupIcon = n.Group.Icon
	} else {
		v.GroupID = n.GroupID
		if g, ok := manifest.OfficialGroups[n.GroupID]; ok {
			v.GroupTitle = g.Title
			v.GroupIcon = g.Icon
		} else {
			v.GroupTitle = n.GroupID
		}
	}
	v.Items = append([]manifest.NavItem(nil), n.Items...)
	manifest.SortNavigationItems(v.Items)
	return v
}

func menuTreeText(m *manifest.Manifest, v *menuView) string {
	var b strings.Builder
	if v == nil {
		fmt.Fprintf(&b, "%s (%s): no navigation declared\n", m.Name, m.ID)
		return b.String()
	}
	fmt.Fprintf(&b, "%s (%s)\n", m.Name, m.ID)
	fmt.Fprintf(&b, "└─ %s [%s]\n", v.GroupTitle, v.GroupID)
	for i, it := range v.Items {
		branch := "├─"
		if i == len(v.Items)-1 {
			branch = "└─"
		}
		fmt.Fprintf(&b, "   %s %-18s route=%s icon=%s order=%d", branch, it.Title, it.Route, it.Icon, it.Order)
		if len(it.RequiredCapabilities) > 0 {
			fmt.Fprintf(&b, " caps=[%s]", strings.Join(it.RequiredCapabilities, ", "))
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

func menuPreviewHTML(m *manifest.Manifest, v *menuView) string {
	var b strings.Builder
	title := html.EscapeString(m.Name)
	b.WriteString("<!DOCTYPE html>\n<html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	fmt.Fprintf(&b, "<title>%s — menu preview</title>", title)
	b.WriteString(`<style>
body { margin: 0; font-family: system-ui, sans-serif; background: #f1f5f9; color: #0f172a; }
.wrap { display: flex; min-height: 100vh; }
.sidebar { width: 260px; background: #0f172a; color: #e2e8f0; padding: 20px 12px; box-sizing: border-box; }
.brand { font-weight: 700; padding: 0 8px 16px; font-size: 15px; }
.group { display: flex; align-items: center; gap: 8px; padding: 8px; color: #94a3b8; font-size: 13px; }
.item { display: block; padding: 9px 12px 9px 28px; border-radius: 6px; color: #cbd5e1; text-decoration: none; font-size: 14px; }
.item:hover { background: #1e293b; color: #fff; }
.cap { font-size: 11px; color: #64748b; padding: 0 0 0 28px; margin-bottom: 4px; }
.main { flex: 1; padding: 32px; }
.card { background: #fff; border: 1px solid #e2e8f0; border-radius: 10px; padding: 20px; max-width: 720px; }
code { background: #f1f5f9; padding: 2px 5px; border-radius: 4px; }
</style></head><body><div class="wrap">`)
	b.WriteString(`<aside class="sidebar"><div class="brand">NexPanel · menu preview</div>`)
	if v == nil {
		b.WriteString(`<div class="group">no navigation declared</div>`)
	} else {
		fmt.Fprintf(&b, `<div class="group">%s</div>`, html.EscapeString(v.GroupTitle))
		for _, it := range v.Items {
			fmt.Fprintf(&b, `<a class="item" href="#%s">%s</a>`, html.EscapeString(it.Route), html.EscapeString(it.Title))
			if len(it.RequiredCapabilities) > 0 {
				fmt.Fprintf(&b, `<div class="cap">%s</div>`, html.EscapeString(strings.Join(it.RequiredCapabilities, ", ")))
			}
		}
	}
	b.WriteString(`</aside><main class="main"><div class="card">`)
	fmt.Fprintf(&b, `<h2>%s</h2>`, title)
	if v == nil {
		b.WriteString(`<p>This plugin does not declare a UI navigation menu.</p>`)
	} else {
		fmt.Fprintf(&b, `<p>Plugin <code>%s</code> · group <code>%s</code> · %d item(s)</p>`, html.EscapeString(m.ID), html.EscapeString(v.GroupID), len(v.Items))
		b.WriteString(`<p>This local preview is generated from <code>plugin.json</code> only. It does not run plugin code.</p>`)
	}
	b.WriteString(`</div></main></div></body></html>`)
	return b.String()
}

func checkLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address %q: %w", addr, err)
	}
	if host == "" || host == "localhost" {
		if host == "" {
			return fmt.Errorf("refusing to bind %q: specify a loopback host such as 127.0.0.1", addr)
		}
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to bind non-loopback address %q; previews only listen on loopback", addr)
	}
	return nil
}

func runMenuPreview(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin menu preview", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "plugin project directory")
	builtin := fs.Bool("builtin", false, "treat the plugin as a builtin core.* plugin")
	asHTML := fs.Bool("html", false, "print the preview HTML document instead of a text tree")
	noServe := fs.Bool("no-serve", false, "do not start a local preview HTTP server")
	addr := fs.String("addr", "127.0.0.1:8090", "loopback address for the preview server")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel plugin menu preview [--dir=.] [--builtin] [--html] [--no-serve] [--addr=127.0.0.1:8090]")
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
	m, _, err := loadProjectManifest(*dir, *builtin)
	if err != nil {
		if printMenuIssues(stderr, err) {
			return 1
		}
		return failf(stderr, "%v", err)
	}
	view := buildMenuView(m)
	document := menuPreviewHTML(m, view)
	if *asHTML {
		fmt.Fprint(stdout, document)
	} else {
		fmt.Fprint(stdout, menuTreeText(m, view))
	}
	if *noServe {
		return 0
	}
	if err := checkLoopbackAddr(*addr); err != nil {
		return failf(stderr, "%v", err)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return failf(stderr, "listen: %v", err)
	}
	defer ln.Close()
	fmt.Fprintf(stderr, "menu preview: http://%s (Ctrl+C to stop)\n", ln.Addr().String())
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, document)
	})
	srv := &http.Server{Handler: mux}
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return failf(stderr, "preview server: %v", err)
	}
	return 0
}

// sortedItems returns navigation items in shell order for callers that need a
// detached copy.
func sortedItems(items []manifest.NavItem) []manifest.NavItem {
	out := append([]manifest.NavItem(nil), items...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Order < out[j].Order })
	return out
}

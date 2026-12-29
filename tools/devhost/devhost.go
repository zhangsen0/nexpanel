// Package devhost implements the local NexPanel plugin development host. It
// serves a plugin's UI in a sandboxed iframe inside a small Shell preview,
// compiles .nxs files with the real NexScript compiler and executes exported
// functions in the real NVM interpreter with a deterministic in-memory Mock
// Host API. It never runs host commands, opens network connections on behalf
// of a plugin or touches files outside the plugin project.
package devhost

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/sdk"
	"github.com/zhangsen0/nexpanel/sdk/nexscript"
)

const (
	coreVersion   = "0.1.0"
	maxBodyBytes  = 1 << 20
	maxArgsBytes  = 512 << 10
	maxMethodSize = 64
)

// Options configures the development host.
type Options struct {
	ProjectDir string
	Addr       string
	OS         string
	Builtin    bool
	// Stdout receives the startup URL. Defaults to os.Stdout.
	Stdout io.Writer
}

var methodRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// Serve starts the development host and blocks until ctx is cancelled or the
// server fails. It only listens on loopback addresses.
func Serve(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.ProjectDir == "" {
		opts.ProjectDir = "."
	}
	if opts.Addr == "" {
		opts.Addr = "127.0.0.1:8090"
	}
	if opts.OS == "" {
		opts.OS = "linux-debian"
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if err := checkLoopback(opts.Addr); err != nil {
		return err
	}
	schema, err := sdk.LoadHostAPISchema()
	if err != nil {
		return err
	}
	s := &devServer{
		projectDir: filepath.Clean(opts.ProjectDir),
		osName:     opts.OS,
		builtin:    opts.Builtin,
		schema:     schema,
		storage:    map[string]nvm.Value{},
	}
	st := s.state()
	if st.Manifest == nil {
		return fmt.Errorf("dev host: %s", st.Err)
	}
	if st.Module == nil {
		return fmt.Errorf("dev host: %s", st.Err)
	}
	ln, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return fmt.Errorf("dev host listen: %w", err)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv.Shutdown(shutdownCtx)
		case <-done:
		}
	}()
	defer close(done)
	fmt.Fprintf(opts.Stdout, "plugin dev host: http://%s\n", ln.Addr().String())
	fmt.Fprintf(opts.Stdout, "mock OS: deterministic %s data in memory; no host commands, files or sockets are touched\n", opts.OS)
	fmt.Fprintln(opts.Stdout, "edit .nxs or UI files and refresh automatically; press Ctrl+C to stop")
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to bind %q: the dev host only listens on loopback (use 127.0.0.1)", addr)
	}
	return nil
}

type devServer struct {
	projectDir string
	osName     string
	builtin    bool
	schema     *sdk.HostAPISchema

	mu      sync.Mutex
	storage map[string]nvm.Value
	jobSeq  int
}

type compileState struct {
	Version  string
	Manifest *manifest.Manifest
	Module   *nvm.Module
	Err      string
	UIBase   string
	UIPath   string
}

func (s *devServer) loadSources() ([]nexscript.Source, error) {
	matches, err := filepath.Glob(filepath.Join(s.projectDir, "source", "*.nxs"))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no .nxs files under source/")
	}
	sort.Strings(matches)
	hasMain := false
	var sources []nexscript.Source
	for _, p := range matches {
		base := filepath.Base(p)
		if base == "main.nxs" {
			hasMain = true
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		sources = append(sources, nexscript.Source{Name: "source/" + base, Content: raw})
	}
	if !hasMain {
		return nil, fmt.Errorf("source/main.nxs is required")
	}
	return sources, nil
}

func projectFingerprint(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "dist", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "module.nvm" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", rel, len(raw))
		h.Write(raw)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func uiLocation(projectDir string, m *manifest.Manifest) (baseDir, entryURL string, err error) {
	if m.UI == nil || m.UI.Entry == "" {
		return "", "", fmt.Errorf("plugin.json has no ui entry")
	}
	entry := m.UI.Entry
	if strings.HasPrefix(entry, "ui/") {
		base := filepath.Join(projectDir, "ui")
		full := filepath.Join(projectDir, filepath.FromSlash(entry))
		if info, e := os.Stat(full); e != nil || info.IsDir() {
			return "", "", fmt.Errorf("ui entry %q is missing", entry)
		}
		return base, "/ui/" + strings.TrimPrefix(entry, "ui/"), nil
	}
	full := filepath.Join(projectDir, filepath.FromSlash(entry))
	if info, e := os.Stat(full); e != nil || info.IsDir() {
		return "", "", fmt.Errorf("ui entry %q is missing", entry)
	}
	return filepath.Join(projectDir, filepath.Dir(filepath.FromSlash(entry))), "/ui/" + filepath.Base(entry), nil
}

// state reads the project, compiles it and returns a snapshot. Errors are
// reported in compileState.Err so the UI can show them and recover after a
// fix without restarting the dev host.
func (s *devServer) state() *compileState {
	st := &compileState{}
	version, err := projectFingerprint(s.projectDir)
	if err != nil {
		st.Err = "scan project: " + err.Error()
		return st
	}
	st.Version = version
	if len(st.Version) > 16 {
		st.Version = st.Version[:16]
	}
	raw, err := os.ReadFile(filepath.Join(s.projectDir, "plugin.json"))
	if err != nil {
		st.Err = "read plugin.json: " + err.Error()
		return st
	}
	m, issues := manifest.Validate(raw, manifest.ValidateOptions{
		CoreVersion:       coreVersion,
		KnownCapabilities: s.schema.KnownCapabilityIDs(),
		Builtin:           s.builtin,
	})
	if len(issues) > 0 {
		st.Err = "plugin.json: " + issues.Error()
		return st
	}
	st.Manifest = m
	base, entryURL, err := uiLocation(s.projectDir, m)
	if err != nil {
		st.Err = err.Error()
		return st
	}
	st.UIBase = base
	st.UIPath = entryURL
	sources, err := s.loadSources()
	if err != nil {
		st.Err = err.Error()
		return st
	}
	res, err := nexscript.CompileSources(sources)
	if err != nil {
		st.Err = "compile: " + nexscript.FormatError(err)
		return st
	}
	if verr := nvm.Validate(res.Module); verr != nil {
		st.Err = "NVM validation: " + verr.Error()
		return st
	}
	for name, fn := range m.Entrypoints {
		if _, ok := res.Module.Exports[fn]; !ok {
			st.Err = fmt.Sprintf("entrypoint %q references %q, which is not exported", name, fn)
			return st
		}
	}
	st.Module = res.Module
	return st
}

func (s *devServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, shellHTML)
	case r.URL.Path == "/static/plugin-bridge.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, bridgeJS)
	case r.URL.Path == "/__dev/state":
		s.handleState(w, r)
	case r.URL.Path == "/__dev/invoke":
		s.handleInvoke(w, r)
	case strings.HasPrefix(r.URL.Path, "/ui/"):
		s.handleUI(w, r)
	default:
		http.NotFound(w, r)
	}
}

type menuGroup struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Items []menuItem `json:"items"`
}

type menuItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"icon"`
	Route string `json:"route"`
	Order int    `json:"order"`
}

type stateResponse struct {
	Version string      `json:"version"`
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	UI      string      `json:"ui"`
	Menu    []menuGroup `json:"menu"`
	Error   string      `json:"error"`
}

func (s *devServer) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st := s.state()
	resp := stateResponse{Version: st.Version, Error: st.Err}
	if st.Manifest != nil {
		m := st.Manifest
		resp.ID = m.ID
		resp.Name = m.Name
		resp.UI = st.UIPath
		if m.UI != nil && m.UI.Navigation != nil {
			nav := m.UI.Navigation
			title := nav.GroupID
			groupID := nav.GroupID
			if nav.Group != nil {
				title = nav.Group.Title
				groupID = nav.Group.ID
			} else if g, ok := manifest.OfficialGroups[nav.GroupID]; ok {
				title = g.Title
			}
			items := append([]manifest.NavItem(nil), nav.Items...)
			manifest.SortNavigationItems(items)
			g := menuGroup{ID: groupID, Title: title}
			for _, it := range items {
				g.Items = append(g.Items, menuItem{ID: it.ID, Title: it.Title, Icon: it.Icon, Route: it.Route, Order: it.Order})
			}
			resp.Menu = append(resp.Menu, g)
		} else {
			resp.Menu = append(resp.Menu, menuGroup{ID: "plugin", Title: m.Name, Items: []menuItem{{ID: "main", Title: m.Name, Icon: "plug", Route: "main", Order: 10}}})
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(resp)
}

func (s *devServer) handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st := s.state()
	if st.UIBase == "" {
		http.Error(w, "plugin UI is unavailable: "+st.Err, http.StatusNotFound)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/ui/")
	if rel == "" {
		rel = strings.TrimPrefix(st.UIPath, "/ui/")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
		http.Error(w, "invalid UI path", http.StatusBadRequest)
		return
	}
	full := filepath.Join(st.UIBase, clean)
	baseAbs, err1 := filepath.Abs(st.UIBase)
	fullAbs, err2 := filepath.Abs(full)
	if err1 != nil || err2 != nil || !strings.HasPrefix(fullAbs, baseAbs+string(filepath.Separator)) {
		http.Error(w, "invalid UI path", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, full)
}

type invokeRequest struct {
	Method string          `json:"method"`
	Args   json.RawMessage `json:"args"`
}

type invokeResponse struct {
	OK    bool         `json:"ok"`
	Data  any          `json:"data,omitempty"`
	Error *invokeError `json:"error,omitempty"`
}

type invokeError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func writeInvokeJSON(w http.ResponseWriter, status int, resp invokeResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(resp)
}

func (s *devServer) handleInvoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var req invokeRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		writeInvokeJSON(w, http.StatusBadRequest, invokeResponse{OK: false, Error: &invokeError{Code: "INVALID_ARGUMENT", Message: "invalid request body: " + err.Error()}})
		return
	}
	if !methodRe.MatchString(req.Method) || len(req.Method) > maxMethodSize {
		writeInvokeJSON(w, http.StatusBadRequest, invokeResponse{OK: false, Error: &invokeError{Code: "INVALID_ARGUMENT", Message: "invalid method name"}})
		return
	}
	rawArgs := req.Args
	if len(rawArgs) == 0 || string(rawArgs) == "null" {
		rawArgs = json.RawMessage(`{}`)
	}
	if len(rawArgs) > maxArgsBytes {
		writeInvokeJSON(w, http.StatusBadRequest, invokeResponse{OK: false, Error: &invokeError{Code: "REQUEST_TOO_LARGE", Message: "args exceed 512 KiB"}})
		return
	}
	var argsMap map[string]any
	if err := json.Unmarshal(rawArgs, &argsMap); err != nil {
		writeInvokeJSON(w, http.StatusBadRequest, invokeResponse{OK: false, Error: &invokeError{Code: "INVALID_ARGUMENT", Message: "args must be a JSON object"}})
		return
	}
	if argsMap == nil {
		argsMap = map[string]any{}
	}
	st := s.state()
	if st.Manifest == nil || st.Module == nil {
		msg := st.Err
		if msg == "" {
			msg = "plugin failed to compile"
		}
		writeInvokeJSON(w, http.StatusOK, invokeResponse{OK: false, Error: &invokeError{Code: "PLUGIN_INVALID", Message: msg}})
		return
	}
	fnName, callArgs, err := resolveCall(st, req.Method, argsMap)
	if err != nil {
		writeInvokeJSON(w, http.StatusOK, invokeResponse{OK: false, Error: &invokeError{Code: "NOT_FOUND", Message: err.Error()}})
		return
	}
	host := s.hostCall(st.Manifest)
	vm, err := nvm.New(st.Module, nvm.DefaultLimits(), host)
	if err != nil {
		writeInvokeJSON(w, http.StatusOK, invokeResponse{OK: false, Error: &invokeError{Code: "PLUGIN_INVALID", Message: err.Error()}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	val, verr := vm.Call(ctx, fnName, callArgs)
	if verr != nil {
		writeInvokeJSON(w, http.StatusOK, invokeResponse{OK: false, Error: &invokeError{Code: verr.Code, Message: verr.Message, Retryable: verr.Retryable}})
		return
	}
	writeInvokeJSON(w, http.StatusOK, invokeResponse{OK: true, Data: val.Interface()})
}

func findFunction(mod *nvm.Module, name string) (*nvm.Function, bool) {
	for i := range mod.Functions {
		if mod.Functions[i].Name == name {
			return &mod.Functions[i], true
		}
	}
	return nil, false
}

// resolveCall implements the core dispatch convention: manifest entrypoint
// method mapping, then exported function named method, then the api fallback.
// Function arguments follow the argc convention: 0 -> no args, 1 -> args map,
// 2 -> (method string, args map).
func resolveCall(st *compileState, method string, argsMap map[string]any) (string, []nvm.Value, error) {
	argsVal := nvm.FromInterface(argsMap)
	buildArgs := func(fn *nvm.Function) ([]nvm.Value, error) {
		switch fn.Args {
		case 0:
			return nil, nil
		case 1:
			return []nvm.Value{argsVal}, nil
		case 2:
			return []nvm.Value{nvm.String(method), argsVal}, nil
		default:
			return nil, fmt.Errorf("entrypoint %q declares %d parameters; dev host supports 0, 1 or 2", fn.Name, fn.Args)
		}
	}
	if fnName, ok := st.Manifest.Entrypoints[method]; ok {
		fn, found := findFunction(st.Module, fnName)
		if !found {
			return "", nil, fmt.Errorf("entrypoint %q references missing function %q", method, fnName)
		}
		args, err := buildArgs(fn)
		if err != nil {
			return "", nil, err
		}
		return fnName, args, nil
	}
	if idx, ok := st.Module.Exports[method]; ok {
		fn := &st.Module.Functions[idx]
		args, err := buildArgs(fn)
		if err != nil {
			return "", nil, err
		}
		return method, args, nil
	}
	if fnName, ok := st.Manifest.Entrypoints["api"]; ok {
		fn, found := findFunction(st.Module, fnName)
		if !found {
			return "", nil, fmt.Errorf("api entrypoint references missing function %q", fnName)
		}
		args, err := buildArgs(fn)
		if err != nil {
			return "", nil, err
		}
		return fnName, args, nil
	}
	return "", nil, fmt.Errorf("function %q is not exported and no api entrypoint is declared", method)
}

// --- mock Host API ----------------------------------------------------------

func (s *devServer) hostCall(m *manifest.Manifest) nvm.HostCall {
	declared := map[string]bool{}
	for _, c := range m.Capabilities {
		declared[c] = true
	}
	return func(ctx context.Context, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
		switch name {
		case "panel.core.invoke":
			if len(args) != 3 || args[0].Kind != nvm.KindString || args[1].Kind != nvm.KindString || args[2].Kind != nvm.KindMap {
				return nvm.Null(), errs.New(errs.InvalidArgument, "panel.core.invoke expects (capability string, operation string, args map)")
			}
			capID, op := args[0].Str, args[1].Str
			if !declared[capID] {
				return nvm.Null(), errs.New(errs.CapabilityDenied, fmt.Sprintf("capability %q is not declared in plugin.json", capID))
			}
			capDef, ok := s.schema.Capability(capID)
			if !ok {
				return nvm.Null(), errs.New(errs.CapabilityDenied, fmt.Sprintf("capability %q is unknown to the dev host schema", capID))
			}
			knownOp := false
			for _, o := range capDef.Operations {
				if o.Name == op {
					knownOp = true
					break
				}
			}
			if !knownOp {
				return nvm.Null(), errs.New(errs.InvalidArgument, fmt.Sprintf("capability %q has no operation %q", capID, op))
			}
			mArgs := map[string]any{}
			for k, v := range args[2].Map {
				mArgs[k] = v.Interface()
			}
			return s.mockCapability(capID, op, mArgs), nil
		case "panel.storage.get":
			ns, key, err := storageKey(args, 2)
			if err != nil {
				return nvm.Null(), err
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			v, ok := s.storage[ns+"\x00"+key]
			if !ok {
				return nvm.Null(), nil
			}
			return cloneValue(v), nil
		case "panel.storage.put":
			ns, key, err := storageKey(args, 3)
			if err != nil {
				return nvm.Null(), err
			}
			s.mu.Lock()
			s.storage[ns+"\x00"+key] = cloneValue(args[2])
			s.mu.Unlock()
			return nvm.FromInterface(map[string]any{"ok": true}), nil
		case "panel.storage.delete":
			ns, key, err := storageKey(args, 2)
			if err != nil {
				return nvm.Null(), err
			}
			s.mu.Lock()
			_, existed := s.storage[ns+"\x00"+key]
			delete(s.storage, ns+"\x00"+key)
			s.mu.Unlock()
			return nvm.FromInterface(map[string]any{"ok": true, "deleted": existed}), nil
		case "panel.jobs.enqueue":
			if len(args) != 3 || args[0].Kind != nvm.KindString || args[1].Kind != nvm.KindMap || args[2].Kind != nvm.KindString {
				return nvm.Null(), errs.New(errs.InvalidArgument, "panel.jobs.enqueue expects (handler string, args map, schedule string)")
			}
			s.mu.Lock()
			s.jobSeq++
			id := fmt.Sprintf("job-dev-%d", s.jobSeq)
			s.mu.Unlock()
			return nvm.String(id), nil
		case "panel.events.publish":
			if len(args) != 2 || args[0].Kind != nvm.KindString {
				return nvm.Null(), errs.New(errs.InvalidArgument, "panel.events.publish expects (topic string, payload)")
			}
			return nvm.FromInterface(map[string]any{"ok": true, "topic": args[0].Str, "mock": true}), nil
		case "panel.logs.write":
			if len(args) != 3 || args[0].Kind != nvm.KindString || args[1].Kind != nvm.KindString || args[2].Kind != nvm.KindMap {
				return nvm.Null(), errs.New(errs.InvalidArgument, "panel.logs.write expects (level string, message string, fields map)")
			}
			return nvm.FromInterface(map[string]any{"ok": true, "mock": true}), nil
		case "panel.http.request":
			if len(args) != 2 || args[0].Kind != nvm.KindString || args[1].Kind != nvm.KindMap {
				return nvm.Null(), errs.New(errs.InvalidArgument, "panel.http.request expects (profile string, request map)")
			}
			return nvm.FromInterface(map[string]any{
				"status":  200,
				"headers": map[string]any{"content-type": "application/json"},
				"body":    `{"mock":true,"note":"dev host never performs network requests"}`,
				"mock":    true,
			}), nil
		}
		return nvm.Null(), errs.New(errs.PluginHostDenied, fmt.Sprintf("host call %q is not available in the dev host", name))
	}
}

func storageKey(args []nvm.Value, n int) (string, string, *errs.Error) {
	if len(args) < n || args[0].Kind != nvm.KindString || args[1].Kind != nvm.KindString {
		return "", "", errs.New(errs.InvalidArgument, "storage call expects string namespace and key")
	}
	return args[0].Str, args[1].Str, nil
}

func cloneValue(v nvm.Value) nvm.Value {
	if v.Kind != nvm.KindList && v.Kind != nvm.KindMap && v.Kind != nvm.KindBytes {
		return v
	}
	return nvm.FromInterface(v.Interface())
}

func argString(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func argInt(args map[string]any, key string, def int64) int64 {
	if v, ok := args[key]; ok {
		if n, ok := v.(int64); ok {
			return n
		}
	}
	return def
}

func argBool(args map[string]any, key string) bool {
	if v, ok := args[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

// mockCapability returns deterministic, safe data for documented capability
// operations. Operations without a dedicated mock return a generic echo.
func (s *devServer) mockCapability(capID, op string, args map[string]any) nvm.Value {
	echo := func(extra map[string]any) nvm.Value {
		out := map[string]any{"mock": true, "capability": capID, "operation": op, "args": args}
		for k, v := range extra {
			out[k] = v
		}
		return nvm.FromInterface(out)
	}
	switch capID + ":" + op {
	case "system.info.read:identity":
		return nvm.FromInterface(map[string]any{
			"panel": "nexpanel-devhost", "version": "0.1.0", "os": s.osName, "hostname": "devhost", "mock": true,
		})
	case "system.metrics.read:metrics":
		return nvm.FromInterface(map[string]any{
			"cpu_percent": 12.5, "memory": map[string]any{"total": int64(8 << 30), "used": int64(2 << 30)},
			"load": []any{0.15, 0.20, 0.10}, "uptime_seconds": int64(86400), "mock": true,
		})
	case "system.process.read:list":
		return nvm.FromInterface([]any{
			map[string]any{"pid": 1, "name": "systemd", "user": "root", "cpu": 0.1, "memory": int64(12 << 20)},
			map[string]any{"pid": 4242, "name": "nginx", "user": "www-data", "cpu": 0.4, "memory": int64(32 << 20)},
			map[string]any{"pid": 5100, "name": "nexpanel", "user": "root", "cpu": 0.2, "memory": int64(48 << 20)},
		})
	case "system.process.signal:signal":
		return echo(map[string]any{"ok": true})
	case "system.service.read:list":
		return nvm.FromInterface([]any{
			map[string]any{"name": "nginx", "state": "running", "enabled": true},
			map[string]any{"name": "sshd", "state": "running", "enabled": true},
			map[string]any{"name": "cron", "state": "stopped", "enabled": false},
		})
	case "system.service.control:control":
		return echo(map[string]any{"ok": true})
	case "system.network.read:interfaces":
		return nvm.FromInterface([]any{
			map[string]any{"name": "lo", "addresses": []any{"127.0.0.1/8"}},
			map[string]any{"name": "eth0", "addresses": []any{"192.0.2.10/24"}},
		})
	case "system.network.read:routes":
		return nvm.FromInterface([]any{map[string]any{"destination": "0.0.0.0/0", "gateway": "192.0.2.1", "interface": "eth0"}})
	case "system.network.apply:apply", "system.firewall.apply:apply":
		return echo(map[string]any{"ok": true, "applied": true})
	case "system.firewall.read:status":
		return nvm.FromInterface(map[string]any{"backend": "mock", "active": true, "rules": []any{}})
	case "package.query:query":
		return nvm.FromInterface(map[string]any{"name": argString(args, "name"), "installed": false, "version": "1.0.0-mock"})
	case "package.install:install":
		return echo(map[string]any{"ok": true})
	case "filesystem.list:list":
		return nvm.FromInterface([]any{
			map[string]any{"name": "etc", "type": "dir", "size": int64(4096)},
			map[string]any{"name": "home", "type": "dir", "size": int64(4096)},
			map[string]any{"name": "var", "type": "dir", "size": int64(4096)},
			map[string]any{"name": "README.txt", "type": "file", "size": int64(12)},
		})
	case "filesystem.read:read":
		return nvm.FromInterface(map[string]any{
			"path": argString(args, "path"), "offset": argInt(args, "offset", 0),
			"data_base64": base64.StdEncoding.EncodeToString([]byte("devhost mock file content\n")), "mock": true,
		})
	case "filesystem.write:write", "filesystem.mkdir:mkdir", "filesystem.delete:delete", "filesystem.rename:rename":
		return echo(map[string]any{"ok": true})
	case "tasks.read:list":
		return nvm.FromInterface([]any{
			map[string]any{"id": "job-dev-1", "handler": "run_scheduled", "status": "running", "progress": 42},
			map[string]any{"id": "job-dev-2", "handler": "sync", "status": "succeeded", "progress": 100},
		})
	case "tasks.read:get":
		id := argString(args, "id")
		if id == "" {
			id = "job-dev-1"
		}
		return nvm.FromInterface(map[string]any{"id": id, "handler": "run_scheduled", "status": "running", "progress": 42, "mock": true})
	case "tasks.read:logs":
		return nvm.FromInterface(map[string]any{"id": argString(args, "id"), "offset": argInt(args, "offset", 0), "lines": []any{"devhost mock log line 1", "devhost mock log line 2"}, "mock": true})
	case "tasks.cancel:cancel":
		return echo(map[string]any{"ok": true})
	case "logs.read:list", "logs.read:read":
		return nvm.FromInterface(map[string]any{"entries": []any{map[string]any{"level": "info", "message": "devhost mock log entry"}}, "mock": true})
	case "market.read:sources":
		return nvm.FromInterface([]any{map[string]any{"id": "official", "name": "Official (mock)", "url": "https://example.invalid/market"}})
	case "market.read:plugins":
		return nvm.FromInterface([]any{map[string]any{"id": "web.nginx-manager", "name": "Nginx 管理", "latest_stable": "1.2.0"}})
	case "market.read:status":
		return nvm.FromInterface(map[string]any{"refreshed": true, "mock": true})
	case "market.manage:add_source", "market.manage:remove_source", "market.refresh:refresh":
		return echo(map[string]any{"ok": true})
	case "plugin.read:list":
		return nvm.FromInterface([]any{map[string]any{"id": "core.dashboard", "version": "1.0.0", "enabled": true}})
	case "plugin.read:get":
		return nvm.FromInterface(map[string]any{"id": argString(args, "id"), "version": "1.0.0", "enabled": true, "mock": true})
	case "plugin.install:install", "plugin.update:update", "plugin.update:rollback", "update.apply:apply":
		return echo(map[string]any{"ok": true})
	case "update.read:check":
		return nvm.FromInterface(map[string]any{"available": false, "current": "0.1.0", "mock": true})
	}
	return echo(nil)
}

// --- static shell preview and bridge ----------------------------------------

const shellHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>NexPanel plugin dev host</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; font-family: system-ui, sans-serif; background: #f1f5f9; color: #0f172a; }
  .app { display: flex; min-height: 100vh; }
  aside { width: 240px; flex: 0 0 240px; background: #0f172a; color: #e2e8f0; padding: 18px 10px; }
  .brand { font-weight: 700; font-size: 14px; padding: 0 10px 14px; color: #fff; }
  .group { color: #94a3b8; font-size: 12px; padding: 8px 10px; margin-top: 6px; }
  .item { display: block; padding: 9px 12px; margin: 2px 0; border-radius: 6px; color: #cbd5e1; text-decoration: none; font-size: 14px; }
  .item:hover { background: #1e293b; color: #fff; }
  main { flex: 1; padding: 18px; min-width: 0; }
  .banner { background: #fee2e2; color: #991b1b; border: 1px solid #fecaca; border-radius: 8px; padding: 10px 12px; margin-bottom: 12px; white-space: pre-wrap; font-size: 13px; }
  .frame-wrap { background: #fff; border: 1px solid #e2e8f0; border-radius: 10px; overflow: hidden; height: calc(100vh - 56px); }
  iframe { border: 0; width: 100%; height: 100%; background: #fff; }
  .foot { color: #64748b; font-size: 12px; margin-top: 8px; }
</style>
</head>
<body>
<div class="app">
  <aside>
    <div class="brand">NexPanel · dev host</div>
    <div id="menu"></div>
  </aside>
  <main>
    <div id="banner" class="banner" hidden></div>
    <div class="frame-wrap"><iframe id="frame" sandbox="allow-scripts" title="plugin UI"></iframe></div>
    <div class="foot">Mock OS data only. Editing .nxs or UI files reloads this preview automatically.</div>
  </main>
</div>
<script>
(function () {
  var frame = document.getElementById("frame");
  var banner = document.getElementById("banner");
  var menu = document.getElementById("menu");
  var nonce = randomHex(16);
  var state = null;
  function randomHex(n) {
    var b = new Uint8Array(n);
    if (window.crypto && window.crypto.getRandomValues) window.crypto.getRandomValues(b);
    else for (var i = 0; i < b.length; i++) b[i] = Math.floor(Math.random() * 256);
    return Array.prototype.map.call(b, function (x) { return ("0" + x.toString(16)).slice(-2); }).join("");
  }
  function sendInit() {
    if (!state || !state.ui || !frame.contentWindow) return;
    frame.contentWindow.postMessage({protocol: 1, type: "shell.init", nonce: nonce, plugin_id: state.id, route: state.route || "main", user: {username: "dev", role: "owner"}, theme: "light"}, "*");
  }
  function setBanner(text) {
    if (text) { banner.hidden = false; banner.textContent = text; }
    else { banner.hidden = true; banner.textContent = ""; }
  }
  function renderMenu() {
    menu.textContent = "";
    if (!state) return;
    (state.menu || []).forEach(function (g) {
      var title = document.createElement("div");
      title.className = "group";
      title.textContent = g.title || g.id || "plugin";
      menu.appendChild(title);
      (g.items || []).forEach(function (it) {
        var a = document.createElement("a");
        a.className = "item";
        a.href = "#/" + encodeURIComponent(it.route);
        a.textContent = it.title || it.id || it.route;
        a.addEventListener("click", function (ev) {
          ev.preventDefault();
          state.route = it.route;
          frame.src = state.ui + "?route=" + encodeURIComponent(it.route) + "&v=" + encodeURIComponent(state.version);
        });
        menu.appendChild(a);
      });
    });
  }
  function frameURL() {
    return state.ui + "?route=" + encodeURIComponent(state.route || "main") + "&v=" + encodeURIComponent(state.version);
  }
  function loadState() {
    fetch("/__dev/state", {cache: "no-store"}).then(function (r) { return r.json(); }).then(function (s) {
      var first = state === null;
      var changed = first || !state.version || s.version !== state.version;
      if (!s.route && state && state.route) s.route = state.route;
      state = s;
      renderMenu();
      setBanner(s.error || "");
      if (changed && s.ui) frame.src = frameURL();
    }).catch(function (e) { setBanner("dev host state unavailable: " + e); });
  }
  frame.addEventListener("load", sendInit);
  window.addEventListener("message", function (ev) {
    if (!frame.contentWindow || ev.source !== frame.contentWindow) return;
    var msg = ev.data || {};
    if (msg.protocol !== 1) return;
    if (msg.type === "plugin.ready") { sendInit(); return; }
    if (msg.type !== "plugin.invoke") return;
    var reply = function (payload) {
      payload.protocol = 1;
      payload.type = "plugin.result";
      payload.nonce = msg.nonce || nonce;
      payload.request_id = msg.request_id;
      if (!frame.contentWindow) return;
      frame.contentWindow.postMessage(payload, "*");
    };
    if (typeof msg.method !== "string" || !/^[A-Za-z0-9_.-]{1,64}$/.test(msg.method)) {
      reply({ok: false, error: {code: "INVALID_ARGUMENT", message: "invalid method"}});
      return;
    }
    fetch("/__dev/invoke", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({method: msg.method, args: msg.args || {}})
    }).then(function (r) { return r.json(); }).then(function (res) {
      if (res.ok) reply({ok: true, data: res.data});
      else reply({ok: false, error: res.error || {code: "PLUGIN_RUNTIME_ERROR", message: "invocation failed"}});
    }).catch(function (e) {
      reply({ok: false, error: {code: "DEV_HOST_ERROR", message: String(e)}});
    });
  });
  loadState();
  setInterval(loadState, 800);
})();
</script>
</body>
</html>
`

const bridgeJS = `/* Dev-host implementation of the Shell plugin bridge (protocol 1). */
(function () {
  "use strict";
  var state = { ready: false, nonce: "", pluginId: "", route: "main", user: {}, theme: "light" };
  var queue = [];
  var pending = new Map();
  var listeners = { init: [], theme: [], error: [] };
  var readyWaiters = [];
  function emit(name, value) {
    (listeners[name] || []).forEach(function (cb) { try { cb(value); } catch (e) {} });
  }
  function resolveReady() {
    state.ready = true;
    while (readyWaiters.length) readyWaiters.shift()(state);
  }
  function randomID() {
    var b = new Uint8Array(8);
    if (window.crypto && window.crypto.getRandomValues) window.crypto.getRandomValues(b);
    else for (var i = 0; i < b.length; i++) b[i] = Math.floor(Math.random() * 256);
    return Array.prototype.map.call(b, function (x) { return ("0" + x.toString(16)).slice(-2); }).join("");
  }
  function send(msg) {
    try { window.parent.postMessage(msg, "*"); } catch (e) {}
  }
  function flush() {
    if (!state.ready) return;
    var items = queue.splice(0, queue.length);
    items.forEach(function (item) { doInvoke(item.method, item.args, item.resolve, item.reject); });
  }
  function doInvoke(method, args, resolve, reject) {
    var id = "req-" + randomID();
    var timer = setTimeout(function () {
      if (pending.has(id)) {
        pending.delete(id);
        reject(new Error("plugin invoke timed out"));
      }
    }, 30000);
    pending.set(id, { resolve: resolve, reject: reject, timer: timer });
    send({ protocol: 1, type: "plugin.invoke", nonce: state.nonce, request_id: id, plugin_id: state.pluginId, method: method, args: args || {} });
  }
  function invoke(method, args) {
    return new Promise(function (resolve, reject) {
      if (!state.ready) queue.push({ method: method, args: args, resolve: resolve, reject: reject });
      else doInvoke(method, args, resolve, reject);
    });
  }
  function ready() {
    if (state.ready) return Promise.resolve(state);
    return new Promise(function (resolve) { readyWaiters.push(resolve); });
  }
  function on(name, cb) {
    if (listeners[name]) listeners[name].push(cb);
  }
  window.addEventListener("message", function (event) {
    if (event.source !== window.parent) return;
    var msg = event.data || {};
    if (msg.protocol !== 1) return;
    if (msg.type === "shell.init") {
      state.nonce = msg.nonce || "";
      state.pluginId = msg.plugin_id || state.pluginId;
      state.route = msg.route || state.route;
      state.user = msg.user || {};
      state.theme = msg.theme || state.theme;
      state.ready = true;
      resolveReady();
      emit("init", { route: state.route, user: state.user, theme: state.theme, pluginId: state.pluginId });
      flush();
      return;
    }
    if (msg.type === "shell.theme") {
      state.theme = msg.theme || state.theme;
      emit("theme", state.theme);
      return;
    }
    if (msg.type === "plugin.result" && msg.request_id && pending.has(msg.request_id)) {
      var p = pending.get(msg.request_id);
      pending.delete(msg.request_id);
      clearTimeout(p.timer);
      if (msg.ok === false || msg.error) {
        var err = msg.error || {};
        var e = new Error(err.message || err.code || "plugin error");
        e.code = err.code;
        e.request_id = msg.request_id;
        e.retryable = !!err.retryable;
        emit("error", e);
        p.reject(e);
      } else {
        p.resolve({ ok: true, data: msg.data, request_id: msg.request_id });
      }
    }
  });
  var api = window.NexPanel || {};
  api.invoke = api.invoke || invoke;
  api.ready = api.ready || ready;
  api.on = api.on || on;
  api.pluginId = api.pluginId || "";
  api.route = api.route || "main";
  api.user = api.user || {};
  api.theme = api.theme || "light";
  window.NexPanel = api;
  send({ protocol: 1, type: "plugin.ready" });
})();
`

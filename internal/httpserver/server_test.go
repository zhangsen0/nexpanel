package httpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	builtin "github.com/zhangsen0/nexpanel/builtin-plugins"
	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/core"
	"github.com/zhangsen0/nexpanel/internal/httpserver"
	"github.com/zhangsen0/nexpanel/internal/osadapter/mock"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/webui"
)

type testEnv struct {
	t      *testing.T
	app    *core.App
	server *httptest.Server
	client *http.Client
	csrf   string
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:0"
	cfg.ConfigDir = root
	cfg.DataDir = filepath.Join(root, "data")
	cfg.LogDir = filepath.Join(root, "logs")
	cfg.FileRoots = []string{"/"}
	cfg.OfficialMarketRepo = ""
	cfg.UpdateMetadataURL = ""
	for _, d := range []string{cfg.DataDir, cfg.LogDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mockOS := mock.New(mock.Options{DataDir: filepath.Join(root, "os"), Profile: "linux-debian"})
	if err := mockOS.SeedFiles(map[string][]byte{"/hello.txt": []byte("hello world")}); err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	app, err := core.New(context.Background(), cfg, core.Options{
		BuiltinProvider: builtin.Provider{CoreVersion: config.Version, Platform: platform, KnownCaps: rbac.KnownSet()},
		OS:              mockOS,
		SkipJobWorkers:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	app.SetBootstrapToken("bootstrap-secret")
	srv := httptest.NewServer(httpserver.New(app, webui.Static(), config.Version).Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &testEnv{t: t, app: app, server: srv, client: &http.Client{Jar: jar}}
}

type envelope struct {
	OK        bool            `json:"ok"`
	Data      json.RawMessage `json:"data"`
	RequestID string          `json:"request_id"`
	Error     *struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	} `json:"error"`
}

func (e *testEnv) request(method, path, csrf string, body any) (int, envelope) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, e.server.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		e.t.Fatalf("invalid JSON envelope from %s %s: %v: %s", method, path, err, raw)
	}
	return resp.StatusCode, env
}

func (e *testEnv) bootstrap() {
	e.t.Helper()
	code, env := e.request("POST", "/api/v1/auth/bootstrap", "", map[string]any{
		"token": "bootstrap-secret", "username": "admin", "password": "admin-password",
	})
	if code != 200 || !env.OK {
		e.t.Fatalf("bootstrap failed: %d %+v", code, env.Error)
	}
	var data struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(env.Data, &data)
	e.csrf = data.CSRF
	if e.csrf == "" {
		e.t.Fatal("missing csrf token after bootstrap")
	}
}

func TestAuthAndDashboardFlow(t *testing.T) {
	env := newEnv(t)
	// Public bootstrap endpoint must not expose sensitive data.
	code, be := env.request("GET", "/api/v1/bootstrap", "", nil)
	if code != 200 || !be.OK {
		t.Fatalf("bootstrap endpoint: %d %+v", code, be.Error)
	}
	// Unauthenticated API access is rejected.
	code, envl := env.request("GET", "/api/v1/plugins", "", nil)
	if code != 401 || envl.Error == nil || envl.Error.Code != "AUTH_REQUIRED" {
		t.Fatalf("expected AUTH_REQUIRED, got %d %+v", code, envl.Error)
	}
	env.bootstrap()
	// Invocation without CSRF must fail.
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/invoke/get_dashboard", "", map[string]any{})
	if code != 403 || envl.Error == nil || envl.Error.Code != "CSRF_INVALID" {
		t.Fatalf("expected CSRF_INVALID, got %d %+v", code, envl.Error)
	}
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/invoke/get_dashboard", env.csrf, map[string]any{})
	if code != 200 || !envl.OK {
		t.Fatalf("dashboard invoke failed: %d %+v", code, envl.Error)
	}
	var dash map[string]any
	if err := json.Unmarshal(envl.Data, &dash); err != nil {
		t.Fatal(err)
	}
	if _, ok := dash["identity"]; !ok {
		t.Fatalf("dashboard result missing identity: %v", dash)
	}
	if _, ok := dash["metrics"]; !ok {
		t.Fatalf("dashboard result missing metrics: %v", dash)
	}
	// Navigation is dynamic and contains builtin plugin contributions.
	code, envl = env.request("GET", "/api/v1/navigation", "", nil)
	if code != 200 || !strings.Contains(string(envl.Data), "core.file-manager") {
		t.Fatalf("navigation missing builtin contributions: %s", envl.Data)
	}
	// Session endpoint exposes the CSRF token for reload.
	code, envl = env.request("GET", "/api/v1/auth/session", "", nil)
	if code != 200 || !strings.Contains(string(envl.Data), "csrf_token") {
		t.Fatalf("session endpoint: %d %s", code, envl.Data)
	}
}

func TestFileManagerAndPermissionBoundaries(t *testing.T) {
	env := newEnv(t)
	env.bootstrap()
	code, envl := env.request("POST", "/api/v1/plugins/core.file-manager/invoke/list", env.csrf, map[string]any{"path": "/"})
	if code != 200 || !strings.Contains(string(envl.Data), "hello.txt") {
		t.Fatalf("file list: %d %s", code, envl.Data)
	}
	code, envl = env.request("POST", "/api/v1/plugins/core.file-manager/invoke/read", env.csrf, map[string]any{"path": "/hello.txt"})
	if code != 200 || !strings.Contains(string(envl.Data), "hello world") {
		t.Fatalf("file read: %d %s", code, envl.Data)
	}
	// Create a readonly user through the API, then log in as that user.
	code, envl = env.request("POST", "/api/v1/users", env.csrf, map[string]any{
		"username": "viewer", "password": "viewer-password", "role": "readonly",
	})
	if code != 200 || !envl.OK {
		t.Fatalf("create readonly user: %d %+v", code, envl.Error)
	}
	// A new cookie jar simulates a second browser.
	jar, _ := cookiejar.New(nil)
	viewer := &testEnv{t: t, app: env.app, server: env.server, client: &http.Client{Jar: jar}}
	code, envl = viewer.request("POST", "/api/v1/auth/login", "", map[string]any{
		"username": "viewer", "password": "viewer-password",
	})
	if code != 200 || !envl.OK {
		t.Fatalf("viewer login: %d %+v", code, envl.Error)
	}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(envl.Data, &login)
	viewer.csrf = login.CSRF
	// Read is allowed.
	code, envl = viewer.request("POST", "/api/v1/plugins/core.file-manager/invoke/read", viewer.csrf, map[string]any{"path": "/hello.txt"})
	if code != 200 || !envl.OK {
		t.Fatalf("readonly read failed: %d %+v", code, envl.Error)
	}
	// Write must be denied by the core capability check even though the same
	// plugin method is available.
	code, envl = viewer.request("POST", "/api/v1/plugins/core.file-manager/invoke/write", viewer.csrf, map[string]any{
		"path": "/new.txt", "data": "nope",
	})
	if code != 403 || envl.Error == nil || envl.Error.Code != "PERMISSION_DENIED" {
		t.Fatalf("readonly write must be denied, got %d %+v", code, envl.Error)
	}
	// Uninstall of a builtin must be rejected with CONFLICT.
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/uninstall", env.csrf, map[string]any{})
	if code != 409 || envl.Error == nil || envl.Error.Code != "CONFLICT" {
		t.Fatalf("builtin uninstall must conflict, got %d %+v", code, envl.Error)
	}
	// Disable then invoke must be refused.
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/disable", env.csrf, map[string]any{})
	if code != 200 || !envl.OK {
		t.Fatalf("disable: %d %+v", code, envl.Error)
	}
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/invoke/get_dashboard", env.csrf, map[string]any{})
	if envl.OK || envl.Error == nil || envl.Error.Code != "PLUGIN_INCOMPATIBLE" {
		t.Fatalf("disabled invoke should fail, got %d %+v", code, envl.Error)
	}
	code, envl = env.request("POST", "/api/v1/plugins/core.dashboard/enable", env.csrf, map[string]any{})
	if code != 200 || !envl.OK {
		t.Fatalf("enable: %d %+v", code, envl.Error)
	}
}

func TestAuditListing(t *testing.T) {
	env := newEnv(t)
	env.bootstrap()
	code, envl := env.request("GET", "/api/v1/audit", "", nil)
	if code != 200 || !envl.OK {
		t.Fatalf("audit list: %d %+v", code, envl.Error)
	}
	if !strings.Contains(string(envl.Data), "auth.bootstrap") {
		t.Fatalf("audit did not contain bootstrap event: %s", envl.Data)
	}
}

func TestMarketSourceAliasAndDelete(t *testing.T) {
	env := newEnv(t)
	env.bootstrap()
	code, envl := env.request("POST", "/api/v1/market/sources", env.csrf, map[string]any{
		"repo_url": "https://github.com/example/market", "ref": "main",
		"index_path": "index.json", "trust_key_id": "test-2026",
		"trust_public_key": "cjlvnljOCotcA+TssG0NvIX16D+CKbK4o8xNyWoBUwU=",
		"enabled":          true,
	})
	if code != 200 || !envl.OK {
		t.Fatalf("add source: %d %+v", code, envl.Error)
	}
	var added struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(envl.Data, &added)
	if added.ID == "" {
		t.Fatal("source id was not generated")
	}
	code, envl = env.request("GET", "/api/v1/market/sources", "", nil)
	if code != 200 || !strings.Contains(string(envl.Data), added.ID) {
		t.Fatalf("sources list missing added source: %d %s", code, envl.Data)
	}
	code, envl = env.request("DELETE", "/api/v1/market/sources/"+added.ID, env.csrf, nil)
	if code != 200 || !envl.OK {
		t.Fatalf("delete source: %d %+v", code, envl.Error)
	}
}

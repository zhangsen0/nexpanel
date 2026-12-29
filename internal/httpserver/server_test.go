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

func TestTransferTokenRoutes(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()

	created, e := env.app.FileStream.Invoke(ctx, "filesystem.transfer", "create_download",
		map[string]any{"path": "/hello.txt"}, "core.file-manager", "admin")
	if e != nil {
		t.Fatalf("create_download: %v", e)
	}
	m, ok := created.(map[string]any)
	if !ok {
		t.Fatalf("create_download result = %#v", created)
	}
	token, _ := m["token"].(string)
	url, _ := m["url"].(string)
	if token == "" || url != "/api/v1/transfers/"+token {
		t.Fatalf("token/url = %q / %q", token, url)
	}

	// A client with no session cookie and no CSRF token may fetch the signed
	// URL; the token itself is the bearer credential.
	client := &http.Client{}
	resp, err := client.Get(env.server.URL + url)
	if err != nil {
		t.Fatalf("GET transfer: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET transfer status = %d body=%s", resp.StatusCode, body)
	}
	if string(body) != "hello world" {
		t.Fatalf("GET transfer body = %q, want hello world", body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}

	// The transfer token must never be written to the access log.
	logData, err := os.ReadFile(env.app.Log.Path())
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logText := string(logData)
	if strings.Contains(logText, token) {
		t.Fatalf("transfer token leaked into log: %s", logText)
	}
	if strings.Contains(logText, "/api/v1/transfers/"+token) {
		t.Fatalf("unredacted transfer path in log: %s", logText)
	}
	if !strings.Contains(logText, "/api/v1/transfers/[redacted]") {
		t.Fatalf("expected redacted transfer path in log: %s", logText)
	}

	// CORS preflight for the transfer URL is answered by the stream service.
	preflight, err := http.NewRequest(http.MethodOptions, env.server.URL+url, nil)
	if err != nil {
		t.Fatal(err)
	}
	preflight.Header.Set("Origin", "https://plugin.example")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	resp, err = client.Do(preflight)
	if err != nil {
		t.Fatalf("OPTIONS transfer: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS transfer status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("preflight Access-Control-Allow-Origin = %q, want *", got)
	}
	methods := resp.Header.Get("Access-Control-Allow-Methods")
	for _, method := range []string{"GET", "PUT", "OPTIONS"} {
		if !strings.Contains(methods, method) {
			t.Fatalf("preflight methods %q missing %s", methods, method)
		}
	}
	if headers := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(headers, "Authorization") {
		t.Fatalf("preflight headers %q missing Authorization", headers)
	}
	if resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("transfer CORS must not allow credentials")
	}

	// Upload accepts a raw body at the signed PUT URL without JSON parsing,
	// session or CSRF.
	created, e = env.app.FileStream.Invoke(ctx, "filesystem.transfer", "create_upload",
		map[string]any{"path": "/uploaded.txt"}, "core.file-manager", "admin")
	if e != nil {
		t.Fatalf("create_upload: %v", e)
	}
	um, ok := created.(map[string]any)
	if !ok {
		t.Fatalf("create_upload result = %#v", created)
	}
	uploadURL, _ := um["url"].(string)
	uploadReq, err := http.NewRequest(http.MethodPut, env.server.URL+uploadURL, strings.NewReader("payload-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	uploadReq.Header.Set("Content-Type", "application/octet-stream")
	resp, err = client.Do(uploadReq)
	if err != nil {
		t.Fatalf("PUT transfer: %v", err)
	}
	uploadBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT transfer status = %d body=%s", resp.StatusCode, uploadBody)
	}
	rc, e := env.app.OS.FilesystemRead(ctx, "/uploaded.txt", 0, 1024)
	if e != nil {
		t.Fatalf("read uploaded file: %v", e)
	}
	stored, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(stored) != "payload-bytes" {
		t.Fatalf("uploaded content = %q, want payload-bytes", stored)
	}
}

func TestTransferRouteWithoutFileStream(t *testing.T) {
	srv := httptest.NewServer(httpserver.New(&core.App{}, nil, "test").Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/transfers/abc")
	if err != nil {
		t.Fatalf("GET transfer without service: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	var envl envelope
	if err := json.NewDecoder(resp.Body).Decode(&envl); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if envl.OK || envl.Error == nil || envl.Error.Code != "UNSUPPORTED" {
		t.Fatalf("error envelope = %+v, want UNSUPPORTED", envl)
	}
}

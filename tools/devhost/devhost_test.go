package devhost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/sdk/templates"
)

type urlWriter struct {
	once sync.Once
	ch   chan string
}

func (w *urlWriter) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, "plugin dev host: http://") {
		for _, line := range strings.Split(s, "\n") {
			if i := strings.Index(line, "http://"); i >= 0 {
				url := strings.TrimSpace(line[i:])
				w.once.Do(func() { w.ch <- url })
			}
		}
	}
	return len(p), nil
}

func writeProject(t *testing.T, templateName, source string) string {
	t.Helper()
	dir := t.TempDir()
	files, err := templates.Render(templateName, templates.Data{
		ID: "dev.example.test", Name: "Dev Test", Version: "1.0.0",
		Description: "devhost test", Vendor: "example.org", MinCoreVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if source != "" {
		if err := os.WriteFile(filepath.Join(dir, "source", "main.nxs"), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func startServer(t *testing.T, dir string) (baseURL string, cancel func()) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	w := &urlWriter{ch: make(chan string, 1)}
	errc := make(chan error, 1)
	go func() {
		errc <- Serve(ctx, Options{ProjectDir: dir, Addr: "127.0.0.1:0", Stdout: w})
	}()
	select {
	case u := <-w.ch:
		cleanup := func() {
			stop()
			select {
			case err := <-errc:
				if err != nil {
					t.Errorf("dev host returned error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("dev host did not shut down")
			}
		}
		return u, cleanup
	case err := <-errc:
		stop()
		t.Fatalf("dev host exited before listening: %v", err)
		return "", nil
	case <-time.After(5 * time.Second):
		stop()
		t.Fatal("dev host did not start")
		return "", nil
	}
}

func TestDevHostServesUIAndInvokesWithMockHost(t *testing.T) {
	dir := writeProject(t, "hello", "")
	base, cleanup := startServer(t, dir)
	defer cleanup()

	// State endpoint.
	resp, err := http.Get(base + "/__dev/state")
	if err != nil {
		t.Fatal(err)
	}
	var st stateResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if st.ID != "dev.example.test" || st.Error != "" || st.Version == "" || st.UI != "/ui/index.html" {
		t.Fatalf("unexpected state: %+v", st)
	}
	if len(st.Menu) != 1 || st.Menu[0].Title == "" || len(st.Menu[0].Items) == 0 {
		t.Fatalf("unexpected menu: %+v", st.Menu)
	}
	if _, err := os.Stat(filepath.Join(dir, "module.nvm")); !os.IsNotExist(err) {
		t.Fatalf("dev host must not write module.nvm: %v", err)
	}

	// UI and bridge are served.
	uiResp, err := http.Get(base + "/ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	uiBody, _ := io.ReadAll(uiResp.Body)
	uiResp.Body.Close()
	if uiResp.StatusCode != 200 || !strings.Contains(string(uiBody), "/static/plugin-bridge.js") {
		t.Fatalf("unexpected UI response: %d", uiResp.StatusCode)
	}
	bridgeResp, err := http.Get(base + "/static/plugin-bridge.js")
	if err != nil {
		t.Fatal(err)
	}
	bridgeBody, _ := io.ReadAll(bridgeResp.Body)
	bridgeResp.Body.Close()
	if !strings.Contains(string(bridgeBody), "window.NexPanel") {
		t.Fatalf("bridge missing NexPanel")
	}

	// Invoke with the real NVM and the mock Host API.
	invoke := func(method string, args map[string]any) invokeResponse {
		body, _ := json.Marshal(map[string]any{"method": method, "args": args})
		resp, err := http.Post(base+"/__dev/invoke", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out invokeResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := invoke("hello", map[string]any{"name": "dev"})
	if !out.OK {
		t.Fatalf("invoke failed: %+v", out.Error)
	}
	data, _ := out.Data.(map[string]any)
	if data == nil || !strings.Contains(data["message"].(string), "Hello from Dev Test") {
		t.Fatalf("unexpected data: %#v", out.Data)
	}
	identity, _ := data["identity"].(map[string]any)
	if identity == nil || identity["panel"] != "nexpanel-devhost" {
		t.Fatalf("mock identity missing: %#v", data["identity"])
	}
	out = invoke("no_such_method", map[string]any{})
	if out.OK || out.Error == nil || out.Error.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND, got %+v", out)
	}
}

func TestDevHostCapabilityDenied(t *testing.T) {
	// crud template declares no capabilities; add a system.info.read call.
	dir := writeProject(t, "crud", "")
	srcPath := filepath.Join(dir, "source", "main.nxs")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte(`
export fn probe(args: map) -> Result {
    let info = panel.core.invoke("system.info.read", "identity", {});
    return {"info": info};
}
`)...)
	if err := os.WriteFile(srcPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	base, cleanup := startServer(t, dir)
	defer cleanup()
	body, _ := json.Marshal(map[string]any{"method": "probe", "args": map[string]any{}})
	resp, err := http.Post(base+"/__dev/invoke", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out invokeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.OK || out.Error == nil || out.Error.Code != "CAPABILITY_DENIED" {
		t.Fatalf("expected CAPABILITY_DENIED, got %+v", out)
	}
}

func TestDevHostStoresPluginDataAndReloads(t *testing.T) {
	dir := writeProject(t, "crud", "")
	base, cleanup := startServer(t, dir)
	defer cleanup()
	invoke := func(method string, args map[string]any) invokeResponse {
		body, _ := json.Marshal(map[string]any{"method": method, "args": args})
		resp, err := http.Post(base+"/__dev/invoke", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out invokeResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := invoke("save", map[string]any{"id": "a", "name": "Alpha"})
	if !out.OK {
		t.Fatalf("save failed: %+v", out.Error)
	}
	out = invoke("list", map[string]any{})
	if !out.OK {
		t.Fatalf("list failed: %+v", out.Error)
	}
	list, _ := out.Data.(map[string]any)
	items, _ := list["items"].([]any)
	found := false
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["id"] == "a" && m["name"] == "Alpha" {
			found = true
		}
	}
	if !found {
		t.Fatalf("saved record not found: %#v", out.Data)
	}

	// Version changes after a UI edit (live reload fingerprint).
	st1 := fetchState(t, base)
	uiFile := filepath.Join(dir, "ui", "index.html")
	raw, _ := os.ReadFile(uiFile)
	if err := os.WriteFile(uiFile, append(raw, []byte("\n<!-- change -->\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	st2 := fetchState(t, base)
	if st1.Version == st2.Version {
		t.Fatalf("state version did not change after edit: %s", st1.Version)
	}
}

func fetchState(t *testing.T, base string) stateResponse {
	t.Helper()
	resp, err := http.Get(base + "/__dev/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st stateResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestDevHostRefusesNonLoopback(t *testing.T) {
	err := Serve(context.Background(), Options{ProjectDir: t.TempDir(), Addr: "0.0.0.0:8080", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback refusal, got %v", err)
	}
}

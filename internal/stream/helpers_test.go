//go:build linux

package stream

import (
	"context"
	"encoding/base64"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/linux"
)

type authCall struct {
	plugin string
	raw    string
	write  bool
}

// testAuth maps virtual absolute paths into the adapter's temp root. The
// Linux adapter interprets "/" as the temp dir, so normalization plus a
// prefix denial is all the mapping needed.
type testAuth struct {
	mu    sync.Mutex
	calls []authCall
}

func (a *testAuth) Authorize(pluginID, rawPath string, write bool) (string, *errs.Error) {
	a.mu.Lock()
	a.calls = append(a.calls, authCall{plugin: pluginID, raw: rawPath, write: write})
	a.mu.Unlock()
	if rawPath == "" || !strings.HasPrefix(rawPath, "/") || strings.IndexByte(rawPath, 0) >= 0 {
		return "", errs.Invalid("path must be an absolute non-empty path")
	}
	clean := path.Clean(rawPath)
	if clean == "/forbidden" || strings.HasPrefix(clean, "/forbidden/") {
		return "", errs.New(errs.PermissionDenied, "path is not within the approved roots")
	}
	return clean, nil
}

func (a *testAuth) lastCall() (authCall, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.calls) == 0 {
		return authCall{}, false
	}
	return a.calls[len(a.calls)-1], true
}

type testEnv struct {
	t    *testing.T
	dir  string
	adpt *linux.Adapter
	auth *testAuth
	svc  *Service
	opts Options
}

func newEnv(t *testing.T, opts Options) *testEnv {
	t.Helper()
	dir := t.TempDir()
	adapter := linux.New(linux.Options{Root: dir})
	auth := &testAuth{}
	svc := New(adapter, auth.Authorize, opts)
	return &testEnv{t: t, dir: dir, adpt: adapter, auth: auth, svc: svc, opts: opts}
}

// hostPath maps a virtual adapter path to its physical path inside dir.
func (e *testEnv) hostPath(virtual string) string {
	e.t.Helper()
	clean := path.Clean(virtual)
	if clean == "/" {
		return e.dir
	}
	return filepath.Join(e.dir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
}

func (e *testEnv) writeFile(virtual string, data []byte) {
	e.t.Helper()
	p := e.hostPath(virtual)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		e.t.Fatalf("write %s: %v", p, err)
	}
}

func (e *testEnv) mkdir(virtual string) {
	e.t.Helper()
	if err := os.MkdirAll(e.hostPath(virtual), 0o755); err != nil {
		e.t.Fatalf("mkdir %s: %v", virtual, err)
	}
}

func (e *testEnv) symlink(target, virtual string) {
	e.t.Helper()
	p := e.hostPath(virtual)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatalf("mkdir parent: %v", err)
	}
	if err := os.Symlink(target, p); err != nil {
		e.t.Fatalf("symlink %s: %v", virtual, err)
	}
}

func (e *testEnv) readFile(virtual string) []byte {
	e.t.Helper()
	data, err := os.ReadFile(e.hostPath(virtual))
	if err != nil {
		e.t.Fatalf("read %s: %v", virtual, err)
	}
	return data
}

func (e *testEnv) exists(virtual string) bool {
	_, err := os.Lstat(e.hostPath(virtual))
	return err == nil
}

func (e *testEnv) invokeRaw(capability, operation string, args map[string]any, plugin, user string) (any, *errs.Error) {
	return e.svc.Invoke(context.Background(), capability, operation, args, plugin, user)
}

func (e *testEnv) mustInvoke(capability, operation string, args map[string]any) map[string]any {
	e.t.Helper()
	res, er := e.svc.Invoke(context.Background(), capability, operation, args, "plugin-a", "user-1")
	if er != nil {
		e.t.Fatalf("%s.%s failed: %v", capability, operation, er)
	}
	m, ok := res.(map[string]any)
	if !ok {
		e.t.Fatalf("%s.%s returned %T, want map", capability, operation, res)
	}
	return m
}

func (e *testEnv) mustErr(capability, operation string, args map[string]any) *errs.Error {
	e.t.Helper()
	res, er := e.svc.Invoke(context.Background(), capability, operation, args, "plugin-a", "user-1")
	if er == nil {
		e.t.Fatalf("%s.%s unexpectedly succeeded: %#v", capability, operation, res)
	}
	return er
}

func decodeB64(t *testing.T, s string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("invalid base64 returned by service: %v", err)
	}
	return data
}

func makePattern(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*31 + 7) & 0xff)
	}
	return data
}

package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/rbac"
)

func TestEvictLockedHandlesNilEntries(t *testing.T) {
	m := newTestManager(t, testStore(t), &fakeHostCaller{}, testOptions(t))
	now := time.Now()
	m.modules["stale.nil"] = nil
	for i := 0; i < 17; i++ {
		id := fmt.Sprintf("test.cache.%02d", i)
		m.modules[id] = &cachedModule{loaded: now.Add(time.Duration(i) * time.Second)}
	}
	m.evictLocked()
	if _, ok := m.modules["stale.nil"]; ok {
		t.Fatal("nil cache entry was not removed")
	}
	if len(m.modules) > 16 {
		t.Fatalf("module cache not evicted: len=%d", len(m.modules))
	}
}

func TestInstallManyPluginsAndInvokeAcrossEviction(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t))
	user := rbac.User{Username: "alice", Role: rbac.RoleOwner}
	const count = 18
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("test.plugin.%02d", i)
		mf := testManifest(id, "1.0.0", nil, map[string]string{"api": "handle"})
		if e := installCandidate(t, m, mf, handleSource, nil); e != nil {
			t.Fatalf("install %s: %v", id, e)
		}
	}
	m.mu.RLock()
	for id, c := range m.modules {
		if c == nil {
			m.mu.RUnlock()
			t.Fatalf("install left nil module cache entry for %s", id)
		}
	}
	m.mu.RUnlock()
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("test.plugin.%02d", i)
		out, err := m.Invoke(context.Background(), user, "req", id, "api", map[string]any{})
		if err != nil {
			t.Fatalf("invoke %s: %v", id, err)
		}
		mp, ok := out.(map[string]any)
		if !ok || mp["ok"] != true {
			t.Fatalf("invoke %s returned %#v", id, out)
		}
	}
}

func TestReinstallSameVersionAfterUninstall(t *testing.T) {
	m := newTestManager(t, testStore(t), &fakeHostCaller{}, testOptions(t))
	user := rbac.User{Username: "alice", Role: rbac.RoleOwner}
	mf := testManifest("test.reinstall", "1.0.0", nil, map[string]string{"api": "handle"})
	if e := installCandidate(t, m, mf, handleSource, nil); e != nil {
		t.Fatalf("install: %v", e)
	}
	if _, err := m.Invoke(context.Background(), user, "req", mf.ID, "api", map[string]any{}); err != nil {
		t.Fatalf("invoke before remove: %v", err)
	}
	if _, err := m.Remove(context.Background(), mf.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	dir := filepath.Join(m.opts.PluginsDir, mf.ID, mf.Version)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("expected uninstall to preserve plugin dir: %v", err)
	}
	if e := installCandidate(t, m, mf, handleSource, nil); e != nil {
		t.Fatalf("reinstall same version: %v", e)
	}
	if _, err := m.Invoke(context.Background(), user, "req", mf.ID, "api", map[string]any{}); err != nil {
		t.Fatalf("invoke after reinstall: %v", err)
	}
}

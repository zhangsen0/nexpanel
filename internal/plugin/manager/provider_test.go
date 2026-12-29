package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/hostapi"
	"github.com/zhangsen0/nexpanel/internal/plugin/manifest"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
	"github.com/zhangsen0/nexpanel/sdk/nexscript"
)

const providerSource = `
import panel.core

export fn provide(req: map) -> map {
    let echoed = panel.core.invoke("container.runtime", "status", {"request": req});
    return {
        "echo": echoed,
        "capability": req.capability,
        "operation": req.operation,
        "args": req.args
    };
}
`

const handleSource = `
export fn handle(req: map) -> map {
    return {"ok": true};
}
`

const normalSource = `
import panel.core

export fn handle(req: map) -> map {
    let info = panel.core.invoke("system.info.read", "identity", {"req": req});
    return {"info": info, "req": req};
}
`

type recordedCall struct {
	rc   hostapi.RequestContext
	name string
	args []nvm.Value
}

type fakeHostCaller struct {
	mu    sync.Mutex
	calls []recordedCall
	reply nvm.Value
	err   *errs.Error
}

func (f *fakeHostCaller) Call(ctx context.Context, rc hostapi.RequestContext, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := rc
	cp.Capabilities = cloneBoolSet(rc.Capabilities)
	cp.ApprovedCaps = cloneBoolSet(rc.ApprovedCaps)
	f.calls = append(f.calls, recordedCall{
		rc: cp, name: name, args: append([]nvm.Value(nil), args...),
	})
	if f.err != nil {
		return nvm.Null(), f.err
	}
	if f.reply.Kind == nvm.KindNull {
		return nvm.Map(map[string]nvm.Value{"ok": nvm.Bool(true)}), nil
	}
	return f.reply, nil
}

func (f *fakeHostCaller) recorded() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCall(nil), f.calls...)
}

func cloneBoolSet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

type fakeBuiltinProvider struct {
	items []Builtin
	err   error
}

func (f fakeBuiltinProvider) Builtins() ([]Builtin, error) {
	return f.items, f.err
}

func mustModule(t *testing.T, src string) []byte {
	t.Helper()
	mod, err := nexscript.Compile([]byte(src), "main.nxs")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	raw, err := nvm.Encode(mod)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return raw
}

func testManifest(id, pluginVersion string, capabilities []string, entrypoints map[string]string) manifest.Manifest {
	return manifest.Manifest{
		SchemaVersion: 1, ID: id, Name: "Test", Version: pluginVersion,
		Description: "test plugin", Vendor: "test", APIVersion: "1", MinCoreVersion: "0.1.0",
		Platforms: []string{"linux/amd64"}, Entrypoints: entrypoints, Capabilities: capabilities,
	}
}

func testProviderManifest(id, pluginVersion, capVersion string) manifest.Manifest {
	m := testManifest(id, pluginVersion, []string{"container.runtime"}, map[string]string{"provide": "provide"})
	m.Provides = []manifest.ProvidedCapability{{
		Capability: "container.read", Version: capVersion, Entrypoint: "provide",
		Operations: []string{"status", "list"},
	}}
	return m
}

func testConsumerManifest(id, pluginVersion, requiredVersion string) manifest.Manifest {
	m := testManifest(id, pluginVersion, []string{"container.read"}, map[string]string{"api": "handle"})
	m.Requires = []manifest.CapabilityRequirement{{
		Capability: "container.read", Version: requiredVersion,
	}}
	return m
}

func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{
		PluginsDir:  filepath.Join(t.TempDir(), "plugins"),
		CoreVersion: "1.0.0", Platform: "linux/amd64",
		KnownCaps: map[string]bool{
			"container.runtime": true, "container.read": true, "system.info.read": true,
		},
		ProviderCaps: map[string]bool{"container.read": true},
	}
}

func testStore(t *testing.T) *storage.Store {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "data"), storage.Options{})
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newTestManager(t *testing.T, st *storage.Store, bridge HostCaller, opts Options, builtins ...Builtin) *Manager {
	t.Helper()
	m, err := New(st, bridge, opts, fakeBuiltinProvider{items: builtins})
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	return m
}

func builtinProvider(t *testing.T, id, pluginVersion, capVersion, src string) Builtin {
	t.Helper()
	return Builtin{
		Manifest: testProviderManifest(id, pluginVersion, capVersion),
		Module:   mustModule(t, src),
	}
}

func installCandidate(t *testing.T, m *Manager, mf manifest.Manifest, src string, approve []string) *errs.Error {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "candidate")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "module.nvm"), mustModule(t, src), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := m.Install(context.Background(), hostapi.RequestContext{}, Candidate{
		Dir: dir, Manifest: mf, ArchiveSHA256: "sha256:test", KeyID: "test",
	}, approve)
	return err
}

func requireErrorCode(t *testing.T, err *errs.Error, codes ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, c := range codes {
		if err.Code == c {
			return
		}
	}
	t.Fatalf("error code %q not in %v: %v", err.Code, codes, err)
}

func TestProviderRegistrationAndResolution(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t),
		builtinProvider(t, "core.test-provider", "1.2.3", "1.0.0", providerSource))

	id, version, ok := m.ResolveProvider("container.read")
	if !ok || id != "core.test-provider" || version != "1.0.0" {
		t.Fatalf("ResolveProvider = %q, %q, %v", id, version, ok)
	}
	if _, _, ok := m.ResolveProvider("container.control"); ok {
		t.Fatal("unexpected provider for container.control")
	}
}

func TestInvokeProviderServiceAuthorityAndPayload(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t),
		builtinProvider(t, "core.test-provider", "1.2.3", "1.0.0", providerSource))

	out, err := m.InvokeProvider(context.Background(), "container.read", "status",
		map[string]any{"id": "abc"}, "example.consumer", "example.consumer",
		"alice", "viewer", "req-1")
	if err != nil {
		t.Fatalf("InvokeProvider: %v", err)
	}
	res, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("result is %T, want map", out)
	}
	if res["capability"] != "container.read" || res["operation"] != "status" {
		t.Fatalf("unexpected payload result: %+v", res)
	}
	args, ok := res["args"].(map[string]any)
	if !ok || args["id"] != "abc" {
		t.Fatalf("unexpected args result: %+v", res["args"])
	}
	echo, ok := res["echo"].(map[string]any)
	if !ok || echo["ok"] != true {
		t.Fatalf("unexpected echo result: %+v", res["echo"])
	}

	calls := bridge.recorded()
	if len(calls) != 1 {
		t.Fatalf("host calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.name != "panel.core.invoke" {
		t.Fatalf("host call name = %q", c.name)
	}
	if c.rc.PluginID != "core.test-provider" || c.rc.PluginVer != "1.2.3" {
		t.Fatalf("provider identity not used: %+v", c.rc)
	}
	if c.rc.FileRootsPluginID != "example.consumer" {
		t.Fatalf("file roots plugin id = %q, want example.consumer", c.rc.FileRootsPluginID)
	}
	if c.rc.UserID != "alice" || c.rc.Role != "viewer" || c.rc.RequestID != "req-1" {
		t.Fatalf("original user identity not retained: %+v", c.rc)
	}
	if len(c.rc.Capabilities) != 1 || !c.rc.Capabilities["container.runtime"] {
		t.Fatalf("provider capabilities not used as service authority: %v", c.rc.Capabilities)
	}
	if len(c.rc.ApprovedCaps) != 1 || !c.rc.ApprovedCaps["container.runtime"] {
		t.Fatalf("provider approved caps not used: %v", c.rc.ApprovedCaps)
	}
	if c.rc.Capabilities["container.read"] || c.rc.ApprovedCaps["container.read"] {
		t.Fatal("consumer capability leaked into provider authority")
	}
	if len(c.args) != 3 {
		t.Fatalf("host args = %d, want 3", len(c.args))
	}
	if c.args[0].Kind != nvm.KindString || c.args[0].Str != "container.runtime" {
		t.Fatalf("upstream capability = %+v", c.args[0])
	}
	if c.args[1].Kind != nvm.KindString || c.args[1].Str != "status" {
		t.Fatalf("upstream operation = %+v", c.args[1])
	}
	upstream, ok := c.args[2].Map["request"]
	if !ok {
		t.Fatalf("provider payload forwarded incorrectly: %+v", c.args[2])
	}
	if upstream.Map["capability"].Str != "container.read" || upstream.Map["operation"].Str != "status" {
		t.Fatalf("provider payload fields = %+v", upstream)
	}
	if upstream.Map["args"].Map["id"].Str != "abc" {
		t.Fatalf("provider payload args = %+v", upstream.Map["args"])
	}
}

func TestInvokeProviderOperationWhitelist(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t),
		builtinProvider(t, "core.test-provider", "1.0.0", "1.0.0", providerSource))
	for _, op := range []string{"remove", ""} {
		_, err := m.InvokeProvider(context.Background(), "container.read", op,
			nil, "example.consumer", "example.consumer", "alice", "viewer", "req-1")
		requireErrorCode(t, err, errs.CapabilityDenied, errs.InvalidArgument)
	}
	if n := len(bridge.recorded()); n != 0 {
		t.Fatalf("host calls = %d, want 0 for rejected operations", n)
	}
	// Operations that are declared for the capability are accepted.
	_, err := m.InvokeProvider(context.Background(), "container.read", "list",
		nil, "example.consumer", "example.consumer", "alice", "viewer", "req-1")
	if err != nil {
		t.Fatalf("declared operation rejected: %v", err)
	}
}

func TestInvokeProviderEntrypointErrors(t *testing.T) {
	cases := []struct {
		name    string
		builtin Builtin
	}{
		{
			name: "missing entrypoint key",
			builtin: Builtin{
				Manifest: func() manifest.Manifest {
					m := testProviderManifest("core.p1", "1.0.0", "1.0.0")
					m.Provides[0].Entrypoint = "missing"
					return m
				}(),
				Module: mustModule(t, providerSource),
			},
		},
		{
			name: "function not found",
			builtin: Builtin{
				Manifest: func() manifest.Manifest {
					m := testProviderManifest("core.p2", "1.0.0", "1.0.0")
					m.Entrypoints["provide"] = "absent"
					return m
				}(),
				Module: mustModule(t, providerSource),
			},
		},
		{
			name: "wrong argument count",
			builtin: Builtin{
				Manifest: testProviderManifest("core.p3", "1.0.0", "1.0.0"),
				Module:   mustModule(t, `export fn provide() -> map { return {}; }`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &fakeHostCaller{}
			m := newTestManager(t, testStore(t), bridge, testOptions(t), tc.builtin)
			_, err := m.InvokeProvider(context.Background(), "container.read", "status",
				nil, "example.consumer", "example.consumer", "alice", "viewer", "req-1")
			requireErrorCode(t, err, errs.PluginInvalid)
		})
	}
}

func TestInvokeProviderMissingProvider(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t))
	_, err := m.InvokeProvider(context.Background(), "container.read", "status",
		nil, "example.consumer", "example.consumer", "alice", "viewer", "req-1")
	requireErrorCode(t, err, errs.Unsupported, errs.PluginIncompatible)
}

func TestConsumerRequirementGateAndProviderGuards(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t))

	// Missing provider blocks consumer install before commit.
	err := installCandidate(t, m, testConsumerManifest("example.consumer", "1.0.0", "1.0.0"), handleSource, []string{"container.read"})
	requireErrorCode(t, err, errs.PluginIncompatible, errs.Conflict)
	if _, ok := m.Get("example.consumer"); ok {
		t.Fatal("consumer installed despite missing provider")
	}

	err = installCandidate(t, m, testProviderManifest("example.provider", "1.0.0", "1.0.0"), providerSource, []string{"container.runtime"})
	if err != nil {
		t.Fatalf("install provider: %v", err)
	}
	if id, version, ok := m.ResolveProvider("container.read"); !ok || id != "example.provider" || version != "1.0.0" {
		t.Fatalf("provider not resolved after install: %q %q %v", id, version, ok)
	}
	err = installCandidate(t, m, testConsumerManifest("example.consumer", "1.0.0", "1.0.0"), handleSource, []string{"container.read"})
	if err != nil {
		t.Fatalf("install consumer: %v", err)
	}

	// Active consumer blocks disabling and removing the provider.
	if _, e := m.SetEnabled(context.Background(), hostapi.RequestContext{}, "example.provider", false); e == nil || e.Code != errs.Conflict {
		t.Fatalf("disable provider with consumer = %v, want CONFLICT", e)
	}
	if _, e := m.Remove(context.Background(), "example.provider"); e == nil || e.Code != errs.Conflict {
		t.Fatalf("remove provider with consumer = %v, want CONFLICT", e)
	}
	if id, _, ok := m.ResolveProvider("container.read"); !ok || id != "example.provider" {
		t.Fatal("provider lost after rejected disable/remove")
	}

	if _, e := m.Remove(context.Background(), "example.consumer"); e != nil {
		t.Fatalf("remove consumer: %v", e)
	}
	if _, e := m.SetEnabled(context.Background(), hostapi.RequestContext{}, "example.provider", false); e != nil {
		t.Fatalf("disable provider without consumer: %v", e)
	}
	if _, _, ok := m.ResolveProvider("container.read"); ok {
		t.Fatal("disabled provider still resolves")
	}
	if _, e := m.SetEnabled(context.Background(), hostapi.RequestContext{}, "example.provider", true); e != nil {
		t.Fatalf("re-enable provider: %v", e)
	}
	if id, _, ok := m.ResolveProvider("container.read"); !ok || id != "example.provider" {
		t.Fatal("re-enabled provider does not resolve")
	}
	if _, e := m.Remove(context.Background(), "example.provider"); e != nil {
		t.Fatalf("remove provider without consumer: %v", e)
	}
	if _, _, ok := m.ResolveProvider("container.read"); ok {
		t.Fatal("removed provider still resolves")
	}
}

func TestConsumerEnableGateAndStartupMissingProvider(t *testing.T) {
	// A disabled consumer with a missing provider cannot be enabled.
	bridge := &fakeHostCaller{}
	st := testStore(t)
	mf := testConsumerManifest("example.consumer", "1.0.0", "1.0.0")
	seed := Entry{Manifest: mf, State: StateDisabled, Granted: []string{"container.read"}}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(pluginsNS, mf.ID, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, st, bridge, testOptions(t))
	if _, e := m.SetEnabled(context.Background(), hostapi.RequestContext{}, "example.consumer", true); e == nil ||
		(e.Code != errs.PluginIncompatible && e.Code != errs.Conflict) {
		t.Fatalf("enable consumer without provider = %v", e)
	}
	if e, ok := m.Get("example.consumer"); !ok || e.State != StateDisabled {
		t.Fatalf("consumer state changed after rejected enable: %+v %v", e, ok)
	}

	// Startup tolerates an already-active consumer with a missing provider;
	// provider calls fail clearly instead of choosing a provider.
	st2 := testStore(t)
	active := Entry{Manifest: mf, State: StateActive, Granted: []string{"container.read"}}
	raw, err = json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.Put(pluginsNS, mf.ID, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	m2 := newTestManager(t, st2, bridge, testOptions(t))
	if _, _, ok := m2.ResolveProvider("container.read"); ok {
		t.Fatal("unexpected provider for active consumer with missing provider")
	}
	_, ierr := m2.InvokeProvider(context.Background(), "container.read", "status",
		nil, mf.ID, mf.ID, "alice", "viewer", "req-1")
	requireErrorCode(t, ierr, errs.Unsupported, errs.PluginIncompatible)
}

func TestProviderVersionRequirementsAndUpdates(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t))

	err := installCandidate(t, m, testProviderManifest("example.provider", "1.0.0", "1.0.0"), providerSource, []string{"container.runtime"})
	if err != nil {
		t.Fatalf("install provider: %v", err)
	}
	// Consumer requiring a newer capability version is rejected.
	err = installCandidate(t, m, testConsumerManifest("example.consumer", "1.0.0", "1.1.0"), handleSource, []string{"container.read"})
	requireErrorCode(t, err, errs.PluginIncompatible, errs.Conflict)

	// Matching consumer installs.
	err = installCandidate(t, m, testConsumerManifest("example.consumer", "1.0.0", "1.0.0"), handleSource, []string{"container.read"})
	if err != nil {
		t.Fatalf("install consumer: %v", err)
	}
	// Updating the consumer to require a newer provider version is rejected.
	err = installCandidate(t, m, testConsumerManifest("example.consumer", "1.1.0", "2.0.0"), handleSource, []string{"container.read"})
	requireErrorCode(t, err, errs.PluginIncompatible, errs.Conflict)

	// Updating the provider to a capability version that no longer satisfies
	// an active consumer is rejected.
	err = installCandidate(t, m, testProviderManifest("example.provider", "1.1.0", "0.9.0"), providerSource, []string{"container.runtime"})
	requireErrorCode(t, err, errs.Conflict, errs.PluginIncompatible)
	if id, version, ok := m.ResolveProvider("container.read"); !ok || id != "example.provider" || version != "1.0.0" {
		t.Fatalf("provider changed after rejected update: %q %q %v", id, version, ok)
	}
	// A satisfying provider update is accepted.
	err = installCandidate(t, m, testProviderManifest("example.provider", "1.1.0", "2.0.0"), providerSource, []string{"container.runtime"})
	if err != nil {
		t.Fatalf("update provider: %v", err)
	}
	if id, version, ok := m.ResolveProvider("container.read"); !ok || id != "example.provider" || version != "2.0.0" {
		t.Fatalf("provider not updated: %q %q %v", id, version, ok)
	}
}

func TestProviderConflictAtStartup(t *testing.T) {
	bridge := &fakeHostCaller{}
	st := testStore(t)
	opts := testOptions(t)
	b1 := builtinProvider(t, "core.provider1", "1.0.0", "1.0.0", providerSource)
	b2 := builtinProvider(t, "core.provider2", "1.0.0", "1.0.0", providerSource)
	m, err := New(st, bridge, opts, fakeBuiltinProvider{items: []Builtin{b1, b2}})
	if err == nil {
		t.Fatal("New accepted conflicting providers")
	}
	if m != nil {
		t.Fatalf("New returned manager on conflict: %+v", m)
	}
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.Conflict {
		t.Fatalf("conflict error = %v, want CONFLICT", err)
	}
	if !strings.Contains(err.Error(), "core.provider1") || !strings.Contains(err.Error(), "core.provider2") {
		t.Fatalf("conflict error is not clear: %v", err)
	}
}

func TestProviderConflictOnInstallAndEnable(t *testing.T) {
	bridge := &fakeHostCaller{}
	opts := testOptions(t)
	m := newTestManager(t, testStore(t), bridge, opts,
		builtinProvider(t, "core.provider1", "1.0.0", "1.0.0", providerSource))
	// Installing a second active provider for the same capability fails.
	err := installCandidate(t, m, testProviderManifest("example.provider2", "1.0.0", "1.0.0"), providerSource, []string{"container.runtime"})
	requireErrorCode(t, err, errs.Conflict)
	if _, ok := m.Get("example.provider2"); ok {
		t.Fatal("conflicting provider installed")
	}

	// Enabling a disabled provider that conflicts with an active one fails.
	st := testStore(t)
	disabled := Entry{
		Manifest: testProviderManifest("example.provider3", "1.0.0", "1.0.0"),
		State:    StateDisabled, Granted: []string{"container.runtime"},
	}
	raw, jerr := json.Marshal(disabled)
	if jerr != nil {
		t.Fatal(jerr)
	}
	if perr := st.Put(pluginsNS, disabled.Manifest.ID, json.RawMessage(raw)); perr != nil {
		t.Fatal(perr)
	}
	m2 := newTestManager(t, st, bridge, opts,
		builtinProvider(t, "core.provider1", "1.0.0", "1.0.0", providerSource))
	if _, e := m2.SetEnabled(context.Background(), hostapi.RequestContext{}, "example.provider3", true); e == nil || e.Code != errs.Conflict {
		t.Fatalf("enable conflicting provider = %v, want CONFLICT", e)
	}
	if e, ok := m2.Get("example.provider3"); !ok || e.State != StateDisabled {
		t.Fatalf("conflicting provider state changed: %+v %v", e, ok)
	}
}

func TestNormalInvokeUnchanged(t *testing.T) {
	bridge := &fakeHostCaller{}
	plugin := Builtin{
		Manifest: testManifest("core.normal", "1.0.0", []string{"system.info.read"},
			map[string]string{"api": "handle"}),
		Module: mustModule(t, normalSource),
	}
	m := newTestManager(t, testStore(t), bridge, testOptions(t), plugin)
	user := rbac.User{Username: "alice", Role: rbac.RoleOwner}
	out, err := m.Invoke(context.Background(), user, "req-1", "core.normal", "api",
		map[string]any{"x": "hello"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	res, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("result is %T, want map", out)
	}
	info, ok := res["info"].(map[string]any)
	if !ok || info["ok"] != true {
		t.Fatalf("unexpected info result: %+v", res["info"])
	}
	req, ok := res["req"].(map[string]any)
	if !ok || req["x"] != "hello" {
		t.Fatalf("argument not forwarded: %+v", res["req"])
	}
	calls := bridge.recorded()
	if len(calls) != 1 {
		t.Fatalf("host calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.rc.PluginID != "core.normal" || c.rc.PluginVer != "1.0.0" {
		t.Fatalf("plugin identity = %+v", c.rc)
	}
	if c.rc.UserID != "alice" || c.rc.Role != string(rbac.RoleOwner) || c.rc.RequestID != "req-1" {
		t.Fatalf("user identity = %+v", c.rc)
	}
	if c.rc.FileRootsPluginID != "" {
		t.Fatalf("normal invoke set file roots override: %q", c.rc.FileRootsPluginID)
	}
	if !c.rc.Capabilities["plugin.invoke"] || !c.rc.Capabilities["system.info.read"] {
		t.Fatalf("user capabilities = %v", c.rc.Capabilities)
	}
	if len(c.rc.ApprovedCaps) != 1 || !c.rc.ApprovedCaps["system.info.read"] {
		t.Fatalf("approved caps = %v", c.rc.ApprovedCaps)
	}
	if c.name != "panel.core.invoke" || c.args[0].Str != "system.info.read" || c.args[1].Str != "identity" {
		t.Fatalf("unexpected host call: %+v", c)
	}

	disabled := rbac.User{Username: "bob", Role: rbac.RoleOwner, Disabled: true}
	if _, e := m.Invoke(context.Background(), disabled, "req-2", "core.normal", "api", nil); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("disabled user invoke = %v, want PERMISSION_DENIED", e)
	}
}

func TestProviderRemovePreservesDependencyCheck(t *testing.T) {
	bridge := &fakeHostCaller{}
	m := newTestManager(t, testStore(t), bridge, testOptions(t))
	provider := testProviderManifest("example.provider", "1.0.0", "1.0.0")
	provider.Dependencies = []manifest.Dependency{{ID: "example.dep", Version: "1.0.0"}}
	if err := installCandidate(t, m, provider, providerSource, []string{"container.runtime"}); err != nil {
		t.Fatalf("install provider: %v", err)
	}
	consumer := testManifest("example.consumer", "1.0.0", nil, map[string]string{"api": "handle"})
	consumer.Dependencies = []manifest.Dependency{{ID: "example.provider", Version: "1.0.0"}}
	if err := installCandidate(t, m, consumer, handleSource, nil); err != nil {
		t.Fatalf("install consumer: %v", err)
	}
	if _, e := m.Remove(context.Background(), "example.provider"); e == nil || e.Code != errs.Conflict {
		t.Fatalf("remove plugin with dependent = %v, want CONFLICT", e)
	}
}

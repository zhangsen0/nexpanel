package capability

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter"
	"github.com/zhangsen0/nexpanel/internal/osadapter/mock"
	"github.com/zhangsen0/nexpanel/internal/rbac"
)

func newTestBroker(t *testing.T) (*Broker, *mock.Adapter) {
	t.Helper()
	a := mock.New(mock.Options{Profile: "linux-debian"})
	t.Cleanup(func() { _ = a.Close() })
	return &Broker{Adapter: a}, a
}

func capSet(caps ...string) map[string]bool {
	out := make(map[string]bool, len(caps))
	for _, c := range caps {
		out[c] = true
	}
	return out
}

func brokerContext(userCaps, approvedCaps []string) Context {
	return Context{
		PluginID:     "test.plugin",
		PluginVer:    "1.0.0",
		UserID:       "user-1",
		Role:         rbac.RoleOwner,
		RequestID:    "req-1",
		Capabilities: capSet(userCaps...),
		ApprovedCaps: capSet(approvedCaps...),
	}
}

func authorized(capability string) Context {
	return brokerContext([]string{capability}, []string{capability})
}

func TestBrokerDiskAndScheduler(t *testing.T) {
	b, a := newTestBroker(t)
	ctx := context.Background()

	// Disk read.
	res, e := b.Invoke(ctx, authorized("system.disk.read"), "system.disk.read", "list", nil)
	if e != nil {
		t.Fatalf("disk read: %v", e)
	}
	disks, ok := res.([]osadapter.DiskInfo)
	if !ok || len(disks) == 0 {
		t.Fatalf("disk read = %#v, want non-empty []DiskInfo", res)
	}
	if _, e := b.Invoke(ctx, authorized("system.disk.read"), "system.disk.read", "bogus", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("disk read invalid operation = %v, want INVALID_ARGUMENT", e)
	}

	// Scheduler read.
	res, e = b.Invoke(ctx, authorized("system.scheduler.read"), "system.scheduler.read", "list", nil)
	if e != nil {
		t.Fatalf("scheduler read: %v", e)
	}
	tasks, ok := res.([]osadapter.ScheduledTask)
	if !ok || len(tasks) == 0 {
		t.Fatalf("scheduler read = %#v, want non-empty []ScheduledTask", res)
	}
	if _, e := b.Invoke(ctx, authorized("system.scheduler.read"), "system.scheduler.read", "bogus", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("scheduler read invalid operation = %v, want INVALID_ARGUMENT", e)
	}

	// Scheduler apply decodes args["task"] and returns {ok:true}.
	task := map[string]any{
		"id":       "broker-cleanup",
		"name":     "broker cleanup",
		"schedule": "0 2 * * *",
		"command":  "/usr/local/bin/cleanup",
		"enabled":  true,
	}
	res, e = b.Invoke(ctx, authorized("system.scheduler.apply"), "system.scheduler.apply", "apply", map[string]any{"task": task})
	if e != nil {
		t.Fatalf("scheduler apply: %v", e)
	}
	out, ok := res.(map[string]any)
	if !ok || out["ok"] != true {
		t.Fatalf("scheduler apply result = %#v, want {ok:true}", res)
	}
	listed, e := a.SchedulerList(ctx)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, item := range listed {
		if item.ID == "broker-cleanup" && item.Name == "broker cleanup" {
			found = true
		}
	}
	if !found {
		t.Fatalf("scheduler task missing after apply: %+v", listed)
	}
	if _, e := b.Invoke(ctx, authorized("system.scheduler.apply"), "system.scheduler.apply", "apply", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("scheduler apply missing task = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, authorized("system.scheduler.apply"), "system.scheduler.apply", "bogus", map[string]any{"task": task}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("scheduler apply invalid operation = %v, want INVALID_ARGUMENT", e)
	}
}

func TestBrokerNetworkTransaction(t *testing.T) {
	b, a := newTestBroker(t)
	ctx := context.Background()
	sc := authorized("system.network.apply")

	beforeIfaces, e := a.NetworkInterfaces(ctx)
	if e != nil {
		t.Fatal(e)
	}
	beforeRoutes, e := a.NetworkRoutes(ctx)
	if e != nil {
		t.Fatal(e)
	}
	plan := map[string]any{
		"interface": "eth0",
		"addresses": []string{"10.0.2.50/24"},
		"gateway":   "10.0.2.1",
		"mtu":       1400,
	}

	res, e := b.Invoke(ctx, sc, "system.network.apply", "apply", map[string]any{"plan": plan})
	if e != nil {
		t.Fatalf("network apply: %v", e)
	}
	opID, ok := res.(string)
	if !ok || opID == "" {
		t.Fatalf("network apply result = %#v, want operation id string", res)
	}
	changedIfaces, _ := a.NetworkInterfaces(ctx)
	if reflect.DeepEqual(changedIfaces, beforeIfaces) {
		t.Fatal("network apply did not change adapter state")
	}

	// Rollback restores both interfaces and routes.
	res, e = b.Invoke(ctx, sc, "system.network.apply", "rollback", map[string]any{"operation_id": opID})
	if e != nil {
		t.Fatalf("network rollback: %v", e)
	}
	if out, ok := res.(map[string]any); !ok || out["ok"] != true {
		t.Fatalf("network rollback result = %#v, want {ok:true}", res)
	}
	restoredIfaces, _ := a.NetworkInterfaces(ctx)
	restoredRoutes, _ := a.NetworkRoutes(ctx)
	if !reflect.DeepEqual(restoredIfaces, beforeIfaces) || !reflect.DeepEqual(restoredRoutes, beforeRoutes) {
		t.Fatalf("network state after rollback = %+v / %+v, want %+v / %+v", restoredIfaces, restoredRoutes, beforeIfaces, beforeRoutes)
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "rollback", map[string]any{"operation_id": opID}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback of closed operation = %v, want NOT_FOUND", e)
	}

	// A second apply can be confirmed, and confirmation is terminal.
	res, e = b.Invoke(ctx, sc, "system.network.apply", "apply", map[string]any{"plan": plan})
	if e != nil {
		t.Fatalf("second network apply: %v", e)
	}
	opID, _ = res.(string)
	res, e = b.Invoke(ctx, sc, "system.network.apply", "confirm", map[string]any{"operation_id": opID})
	if e != nil {
		t.Fatalf("network confirm: %v", e)
	}
	if out, ok := res.(map[string]any); !ok || out["ok"] != true {
		t.Fatalf("network confirm result = %#v, want {ok:true}", res)
	}
	committed, _ := a.NetworkInterfaces(ctx)
	if reflect.DeepEqual(committed, beforeIfaces) {
		t.Fatal("network confirm reverted adapter state")
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "confirm", map[string]any{"operation_id": opID}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v, want NOT_FOUND", e)
	}

	// Argument validation.
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "confirm", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("confirm without operation_id = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "rollback", map[string]any{"operation_id": "  "}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("rollback blank operation_id = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "bogus", map[string]any{"operation_id": opID}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid network operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "apply", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("apply without plan = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "confirm", map[string]any{"operation_id": "network.apply:eth0:999"}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown operation id = %v, want NOT_FOUND", e)
	}
}

func TestBrokerSystemCapabilitiesAndPackageQuery(t *testing.T) {
	b, _ := newTestBroker(t)
	ctx := context.Background()

	// System capability report (explicit and default operation).
	scCaps := authorized("system.capabilities.read")
	res, e := b.Invoke(ctx, scCaps, "system.capabilities.read", "list", nil)
	if e != nil {
		t.Fatalf("system capabilities: %v", e)
	}
	report, ok := res.(osadapter.CapabilityReport)
	if !ok || len(report.Capabilities) == 0 {
		t.Fatalf("system capabilities = %#v, want non-empty CapabilityReport", res)
	}
	if _, e := b.Invoke(ctx, scCaps, "system.capabilities.read", "", nil); e != nil {
		t.Fatalf("system capabilities default operation: %v", e)
	}
	if _, e := b.Invoke(ctx, scCaps, "system.capabilities.read", "bogus", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid system capabilities operation = %v, want INVALID_ARGUMENT", e)
	}

	// Package manager discovery and legacy default query behavior.
	scPkg := authorized("package.query")
	res, e = b.Invoke(ctx, scPkg, "package.query", "managers", nil)
	if e != nil {
		t.Fatalf("package managers: %v", e)
	}
	managers, ok := res.([]osadapter.PackageManager)
	if !ok || len(managers) == 0 {
		t.Fatalf("package managers = %#v, want non-empty []PackageManager", res)
	}
	res, e = b.Invoke(ctx, scPkg, "package.query", "list", nil)
	if e != nil {
		t.Fatalf("package managers list alias: %v", e)
	}
	if got, ok := res.([]osadapter.PackageManager); !ok || len(got) != len(managers) {
		t.Fatalf("package managers list alias = %#v, want %d entries", res, len(managers))
	}
	for _, op := range []string{"", "query"} {
		res, e = b.Invoke(ctx, scPkg, "package.query", op, map[string]any{"name": "nginx"})
		if e != nil {
			t.Fatalf("package query operation %q: %v", op, e)
		}
		info, ok := res.(osadapter.PackageInfo)
		if !ok || info.Name != "nginx" {
			t.Fatalf("package query operation %q = %#v", op, res)
		}
	}
	if _, e := b.Invoke(ctx, scPkg, "package.query", "", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("package query missing name = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPkg, "package.query", "bogus", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid package query operation = %v, want INVALID_ARGUMENT", e)
	}
}

func TestBrokerFirewallTransaction(t *testing.T) {
	b, a := newTestBroker(t)
	ctx := context.Background()
	sc := authorized("system.firewall.apply")

	before, e := a.FirewallStatus(ctx)
	if e != nil {
		t.Fatal(e)
	}

	applyArgs := map[string]any{"rules": []map[string]any{
		{"action": "allow", "protocol": "tcp", "port": "443", "source": "any"},
		{"action": "deny", "protocol": "udp", "port": "53", "source": "10.0.0.0/8"},
	}}
	res, e := b.Invoke(ctx, sc, "system.firewall.apply", "apply", applyArgs)
	if e != nil {
		t.Fatalf("firewall apply: %v", e)
	}
	opID, ok := res.(string)
	if !ok || opID == "" {
		t.Fatalf("firewall apply result = %#v, want operation id string", res)
	}
	changed, _ := a.FirewallStatus(ctx)
	if len(changed.Rules) != 2 {
		t.Fatalf("firewall rules after apply = %d, want 2", len(changed.Rules))
	}

	// Rollback restores the prior rules and enabled status.
	res, e = b.Invoke(ctx, sc, "system.firewall.apply", "rollback", map[string]any{"operation_id": opID})
	if e != nil {
		t.Fatalf("firewall rollback: %v", e)
	}
	if out, ok := res.(map[string]any); !ok || out["ok"] != true {
		t.Fatalf("firewall rollback result = %#v, want {ok:true}", res)
	}
	restored, _ := a.FirewallStatus(ctx)
	if !reflect.DeepEqual(restored, before) {
		t.Fatalf("firewall status after rollback = %+v, want %+v", restored, before)
	}

	// The legacy nested ruleset shape is also accepted.
	res, e = b.Invoke(ctx, sc, "system.firewall.apply", "apply", map[string]any{
		"rules": map[string]any{"rules": []map[string]any{
			{"action": "allow", "protocol": "tcp", "port": "22", "source": "any"},
		}},
	})
	if e != nil {
		t.Fatalf("nested firewall apply: %v", e)
	}
	opID, _ = res.(string)
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "rollback", map[string]any{"operation_id": opID}); e != nil {
		t.Fatalf("nested firewall rollback: %v", e)
	}

	// An empty ruleset can be confirmed, which disables the firewall.
	res, e = b.Invoke(ctx, sc, "system.firewall.apply", "apply", map[string]any{"rules": []any{}})
	if e != nil {
		t.Fatalf("second firewall apply: %v", e)
	}
	opID, _ = res.(string)
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "confirm", map[string]any{"operation_id": opID}); e != nil {
		t.Fatalf("firewall confirm: %v", e)
	}
	committed, _ := a.FirewallStatus(ctx)
	if committed.Enabled || len(committed.Rules) != 0 {
		t.Fatalf("firewall after confirm = %+v, want disabled with no rules", committed)
	}
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "confirm", map[string]any{"operation_id": opID}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second firewall confirm = %v, want NOT_FOUND", e)
	}

	// Argument validation.
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "confirm", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("firewall confirm without operation_id = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "rollback", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("firewall rollback without operation_id = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "bogus", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid firewall operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "apply", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("firewall apply without rules = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, sc, "system.firewall.apply", "confirm", map[string]any{"operation_id": "firewall.apply:ufw:999"}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown firewall operation id = %v, want NOT_FOUND", e)
	}
}

func TestBrokerAuthorization(t *testing.T) {
	b, _ := newTestBroker(t)
	ctx := context.Background()

	// Unknown capability.
	if _, e := b.Invoke(ctx, brokerContext(
		[]string{"system.unknown.read"}, []string{"system.unknown.read"},
	), "system.unknown.read", "list", nil); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("unknown capability = %v, want CAPABILITY_DENIED", e)
	}

	newCaps := []string{
		"system.capabilities.read",
		"system.disk.read", "system.scheduler.read", "system.scheduler.apply",
		"system.network.apply", "system.firewall.apply",
		"package.query",
		"filesystem.permissions.read", "filesystem.permissions.write",
		"filesystem.acl.read", "filesystem.acl.write", "filesystem.stat",
	}
	for _, capability := range newCaps {
		// Declared by the plugin but not approved by an administrator.
		if _, e := b.Invoke(ctx, brokerContext([]string{capability}, nil), capability, "", nil); e == nil || e.Code != errs.CapabilityDenied {
			t.Errorf("%s without plugin approval = %v, want CAPABILITY_DENIED", capability, e)
		}
		// Approved for the plugin but not granted to the current user.
		if _, e := b.Invoke(ctx, brokerContext(nil, []string{capability}), capability, "", nil); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("%s without user capability = %v, want PERMISSION_DENIED", capability, e)
		}
	}

	// Denials are re-evaluated on every call, not cached at load time.
	sc := authorized("system.network.apply")
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("authorized call should reach argument validation, got %v", e)
	}
	sc.ApprovedCaps = capSet()
	if _, e := b.Invoke(ctx, sc, "system.network.apply", "", nil); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("revoked plugin approval = %v, want CAPABILITY_DENIED", e)
	}
	sc = authorized("system.disk.read")
	sc.Capabilities = capSet()
	if _, e := b.Invoke(ctx, sc, "system.disk.read", "list", nil); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("revoked user capability = %v, want PERMISSION_DENIED", e)
	}

	// No adapter => UNSUPPORTED.
	noAdapter := &Broker{}
	if _, e := noAdapter.Invoke(ctx, authorized("system.disk.read"), "system.disk.read", "list", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("missing adapter = %v, want UNSUPPORTED", e)
	}
}

func TestBrokerFilesystemPermissionsAndACL(t *testing.T) {
	a := mock.New(mock.Options{Profile: "linux-debian"})
	t.Cleanup(func() { _ = a.Close() })
	setup := context.Background()
	if e := a.FilesystemMkdir(setup, "/etc", 0o755); e != nil {
		t.Fatalf("mock mkdir: %v", e)
	}
	if e := a.FilesystemWrite(setup, "/etc/app.conf", strings.NewReader("hello\n"), 0o640); e != nil {
		t.Fatalf("mock write: %v", e)
	}
	b := &Broker{
		Adapter:   a,
		FileRoots: map[string][]string{"test.plugin": {a.DataDir()}},
	}
	ctx := context.Background()
	filePath := filepath.Join(a.DataDir(), "etc", "app.conf")

	// Filesystem stat uses the same read root authorization and symlink
	// resolution as list/read.
	scStat := authorized("filesystem.stat")
	res, e := b.Invoke(ctx, scStat, "filesystem.stat", "stat", map[string]any{"path": filePath})
	if e != nil {
		t.Fatalf("filesystem stat: %v", e)
	}
	entry, ok := res.(osadapter.FileEntry)
	if !ok || entry.IsDir || entry.Path != "/etc/app.conf" || entry.Mode != "0640" {
		t.Fatalf("filesystem stat = %#v, want /etc/app.conf file mode 0640", res)
	}
	if _, e := b.Invoke(ctx, scStat, "filesystem.stat", "", map[string]any{"path": filePath}); e != nil {
		t.Fatalf("filesystem stat default operation: %v", e)
	}
	if _, e := b.Invoke(ctx, scStat, "filesystem.stat", "bogus", map[string]any{"path": filePath}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid filesystem stat operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scStat, "filesystem.stat", "stat", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("filesystem stat missing path = %v, want INVALID_ARGUMENT", e)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if _, e := b.Invoke(ctx, scStat, "filesystem.stat", "stat", map[string]any{"path": outside}); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("filesystem stat outside roots = %v, want CAPABILITY_DENIED", e)
	}

	// Permissions read (explicit operation and default empty operation).
	scPermRead := authorized("filesystem.permissions.read")
	res, e = b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "read", map[string]any{"path": filePath})
	if e != nil {
		t.Fatalf("permissions read: %v", e)
	}
	perms, ok := res.(osadapter.FilePermissions)
	if !ok || perms.Mode != "0640" || perms.Owner != "root" || perms.Group != "root" {
		t.Fatalf("permissions read = %#v, want 0640 root:root", res)
	}
	if _, e := b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "", map[string]any{"path": filePath}); e != nil {
		t.Fatalf("permissions read default operation: %v", e)
	}

	// Permissions write and read-back.
	scPermWrite := authorized("filesystem.permissions.write")
	res, e = b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "write", map[string]any{
		"path": filePath, "mode": "0600", "owner": "app", "group": "www-data",
	})
	if e != nil {
		t.Fatalf("permissions write: %v", e)
	}
	if out, ok := res.(map[string]any); !ok || out["ok"] != true {
		t.Fatalf("permissions write result = %#v, want {ok:true}", res)
	}
	res, e = b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "read", map[string]any{"path": filePath})
	perms, ok = res.(osadapter.FilePermissions)
	if e != nil || !ok || perms.Mode != "0600" || perms.Owner != "app" || perms.Group != "www-data" {
		t.Fatalf("permissions after write = %#v, err=%v", res, e)
	}
	// Partial update keeps the other fields.
	if _, e := b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "write", map[string]any{
		"path": filePath, "mode": "644",
	}); e != nil {
		t.Fatalf("partial permissions write: %v", e)
	}
	res, _ = b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "", map[string]any{"path": filePath})
	perms, _ = res.(osadapter.FilePermissions)
	if perms.Mode != "0644" || perms.Owner != "app" || perms.Group != "www-data" {
		t.Fatalf("partial permissions result = %+v", perms)
	}

	// Invalid permission arguments and operations.
	if _, e := b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "write", map[string]any{"path": filePath}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("all-empty permissions fields = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "write", map[string]any{"mode": "0600"}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("missing permissions path = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "read", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("missing permissions read path = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "write", map[string]any{"path": filePath, "mode": "999"}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("invalid permissions mode = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPermWrite, "filesystem.permissions.write", "bogus", map[string]any{"path": filePath, "mode": "0600"}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("invalid permissions write operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scPermRead, "filesystem.permissions.read", "bogus", map[string]any{"path": filePath}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("invalid permissions read operation = %v, want INVALID_ARGUMENT", e)
	}

	// ACL round-trip.
	scACLRead := authorized("filesystem.acl.read")
	scACLWrite := authorized("filesystem.acl.write")
	res, e = b.Invoke(ctx, scACLRead, "filesystem.acl.read", "read", map[string]any{"path": filePath})
	if e != nil {
		t.Fatalf("acl read: %v", e)
	}
	initial, ok := res.([]osadapter.ACLEntry)
	if !ok || len(initial) != 3 {
		t.Fatalf("default acl = %#v, want 3 entries", res)
	}
	entries := []map[string]any{
		{"principal": "u:alice", "type": "allow", "permissions": "rwx"},
		{"principal": "g:devs", "type": "allow", "permissions": "r-x"},
		{"principal": "m", "type": "allow", "permissions": "rwx"},
	}
	res, e = b.Invoke(ctx, scACLWrite, "filesystem.acl.write", "write", map[string]any{
		"path": filePath, "entries": entries,
	})
	if e != nil {
		t.Fatalf("acl write: %v", e)
	}
	if out, ok := res.(map[string]any); !ok || out["ok"] != true {
		t.Fatalf("acl write result = %#v, want {ok:true}", res)
	}
	res, e = b.Invoke(ctx, scACLRead, "filesystem.acl.read", "", map[string]any{"path": filePath})
	if e != nil {
		t.Fatalf("acl read default operation: %v", e)
	}
	got, ok := res.([]osadapter.ACLEntry)
	if !ok || len(got) != len(entries) {
		t.Fatalf("acl after write = %#v, want %d entries", res, len(entries))
	}
	for i, want := range entries {
		if got[i].Principal != want["principal"] || got[i].Type != want["type"] || got[i].Permissions != want["permissions"] {
			t.Fatalf("acl entry %d = %+v, want %+v", i, got[i], want)
		}
	}

	// Invalid ACL arguments and operations.
	if _, e := b.Invoke(ctx, scACLWrite, "filesystem.acl.write", "write", map[string]any{"path": filePath}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("acl write missing entries = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scACLWrite, "filesystem.acl.write", "write", map[string]any{"entries": entries}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("acl write missing path = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scACLWrite, "filesystem.acl.write", "write", map[string]any{
		"path": filePath,
		"entries": []map[string]any{
			{"principal": "u:alice", "type": "deny", "permissions": "rwx"},
		},
	}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("linux deny acl = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scACLRead, "filesystem.acl.read", "bogus", map[string]any{"path": filePath}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("invalid acl read operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scACLWrite, "filesystem.acl.write", "bogus", map[string]any{"path": filePath, "entries": entries}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("invalid acl write operation = %v, want INVALID_ARGUMENT", e)
	}
	if _, e := b.Invoke(ctx, scACLRead, "filesystem.acl.read", "read", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Errorf("acl read missing path = %v, want INVALID_ARGUMENT", e)
	}

	// Filesystem root authorization is still required for read-only calls.
	noRoots := &Broker{Adapter: a}
	if _, e := noRoots.Invoke(ctx, scPermRead, "filesystem.permissions.read", "read", map[string]any{"path": filePath}); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("permissions read without root = %v, want CAPABILITY_DENIED", e)
	}
}

func TestRBACNewCapabilities(t *testing.T) {
	for _, capability := range []string{
		"system.capabilities.read",
		"system.disk.read", "system.scheduler.read", "system.scheduler.apply",
		"filesystem.stat", "filesystem.permissions.read", "filesystem.permissions.write",
		"filesystem.acl.read", "filesystem.acl.write",
	} {
		if !rbac.IsKnown(capability) {
			t.Errorf("RBAC does not know %s", capability)
		}
	}
	has := func(capability string, list []string) bool {
		for _, item := range list {
			if item == capability {
				return true
			}
		}
		return false
	}
	readonly := rbac.RoleCapabilities(rbac.RoleReadOnly)
	if !has("system.disk.read", readonly) || !has("system.scheduler.read", readonly) {
		t.Errorf("readonly role should include disk and scheduler reads: %v", readonly)
	}
	if !has("filesystem.permissions.read", readonly) || !has("filesystem.acl.read", readonly) {
		t.Errorf("readonly role should include permission and ACL reads: %v", readonly)
	}
	if !has("system.capabilities.read", readonly) || !has("filesystem.stat", readonly) {
		t.Errorf("readonly role should include system capabilities and filesystem stat: %v", readonly)
	}
	if has("filesystem.permissions.write", readonly) || has("filesystem.acl.write", readonly) {
		t.Errorf("readonly role must not include permission or ACL writes: %v", readonly)
	}
	if has("system.scheduler.apply", readonly) {
		t.Errorf("readonly role must not include scheduler apply: %v", readonly)
	}
	admin := rbac.RoleCapabilities(rbac.RoleAdmin)
	if !has("system.scheduler.apply", admin) || !has("system.disk.read", admin) {
		t.Errorf("admin role should include scheduler apply and disk read: %v", admin)
	}
	if !has("filesystem.permissions.write", admin) || !has("filesystem.acl.write", admin) {
		t.Errorf("admin role should include permission and ACL writes: %v", admin)
	}
	owner := rbac.RoleCapabilities(rbac.RoleOwner)
	for _, capability := range []string{"system.disk.read", "system.scheduler.read", "system.scheduler.apply"} {
		if !has(capability, owner) {
			t.Errorf("owner role missing %s", capability)
		}
	}
}

type providerCall struct {
	capability, operation   string
	args                    map[string]any
	callerPluginID          string
	fileRootsPluginID       string
	userID, role, requestID string
	stack                   []string
}

type fakeProviderRouter struct {
	calls  []providerCall
	result any
	err    *errs.Error
	fn     func(ctx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error)
}

func (f *fakeProviderRouter) InvokeProvider(ctx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error) {
	stack, _ := ctx.Value(providerStackKey{}).([]string)
	f.calls = append(f.calls, providerCall{
		capability: capability, operation: operation, args: args,
		callerPluginID: callerPluginID, fileRootsPluginID: fileRootsPluginID,
		userID: userID, role: role, requestID: requestID,
		stack: append([]string(nil), stack...),
	})
	if f.fn != nil {
		return f.fn(ctx, capability, operation, args, callerPluginID, fileRootsPluginID, userID, role, requestID)
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}

func TestBrokerProviderRouting(t *testing.T) {
	ctx := context.Background()
	fake := &fakeProviderRouter{result: map[string]any{"ok": true}}
	b := &Broker{Providers: fake} // Provider capabilities must not need an adapter.
	sc := authorized("container.read")
	sc.PluginID = "consumer.plugin"
	sc.FileRootsPluginID = "roots.plugin"
	args := map[string]any{"id": "abc"}

	out, e := b.Invoke(ctx, sc, "container.read", "inspect", args)
	if e != nil {
		t.Fatalf("provider invoke: %v", e)
	}
	if result, ok := out.(map[string]any); !ok || result["ok"] != true {
		t.Fatalf("provider result = %#v", out)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(fake.calls))
	}
	c := fake.calls[0]
	if c.capability != "container.read" || c.operation != "inspect" {
		t.Fatalf("provider call capability/operation = %q/%q", c.capability, c.operation)
	}
	if !reflect.DeepEqual(c.args, args) {
		t.Fatalf("provider call args = %#v, want %#v", c.args, args)
	}
	if c.callerPluginID != "consumer.plugin" || c.fileRootsPluginID != "roots.plugin" {
		t.Fatalf("provider call plugin scope = %q/%q", c.callerPluginID, c.fileRootsPluginID)
	}
	if c.userID != "user-1" || c.role != string(rbac.RoleOwner) || c.requestID != "req-1" {
		t.Fatalf("provider call identity = %q/%q/%q", c.userID, c.role, c.requestID)
	}
	if !reflect.DeepEqual(c.stack, []string{"container.read"}) {
		t.Fatalf("provider stack = %#v, want [container.read]", c.stack)
	}

	// Without an explicit override the caller plugin's roots apply.
	sc2 := authorized("container.read")
	_, e = b.Invoke(ctx, sc2, "container.read", "status", nil)
	if e != nil {
		t.Fatalf("provider invoke default roots: %v", e)
	}
	if got := fake.calls[len(fake.calls)-1].fileRootsPluginID; got != sc2.PluginID {
		t.Fatalf("default fileRootsPluginID = %q, want %q", got, sc2.PluginID)
	}

	// Provider errors are returned unchanged.
	fake.err = errs.New(errs.Unsupported, "provider error")
	if _, e := b.Invoke(ctx, authorized("container.read"), "container.read", "status", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("provider error = %v, want UNSUPPORTED", e)
	}
}

func TestBrokerProviderRecursionAndDepth(t *testing.T) {
	ctx := context.Background()

	// A provider that turns around and invokes the same capability is a cycle.
	fake := &fakeProviderRouter{}
	b := &Broker{Providers: fake}
	fake.fn = func(callCtx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error) {
		return b.Invoke(callCtx, authorized(capability), capability, operation, args)
	}
	if _, e := b.Invoke(ctx, authorized("container.read"), "container.read", "status", nil); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("provider cycle = %v, want CAPABILITY_DENIED", e)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("cycle provider calls = %d, want 1", len(fake.calls))
	}

	// A chain of distinct provider capabilities is bounded to maxProviderDepth.
	caps := rbac.ProviderCapabilities
	if len(caps) <= maxProviderDepth {
		t.Fatalf("provider capability list too short: %d", len(caps))
	}
	chain := &fakeProviderRouter{}
	var chainBroker *Broker
	chain.fn = func(callCtx context.Context, capability, operation string, args map[string]any, callerPluginID, fileRootsPluginID, userID, role, requestID string) (any, *errs.Error) {
		for i, c := range caps {
			if c == capability {
				next := caps[i+1]
				return chainBroker.Invoke(callCtx, authorized(next), next, "op", map[string]any{})
			}
		}
		return nil, errs.New(errs.Internal, "unexpected provider capability")
	}
	chainBroker = &Broker{Providers: chain}
	_, e := chainBroker.Invoke(ctx, authorized(caps[0]), caps[0], "op", nil)
	if e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("provider depth chain = %v, want CAPABILITY_DENIED", e)
	}
	if len(chain.calls) != maxProviderDepth {
		t.Fatalf("depth provider calls = %d, want %d", len(chain.calls), maxProviderDepth)
	}
	for i, c := range chain.calls {
		if len(c.stack) != i+1 {
			t.Fatalf("provider call %d stack = %#v, want depth %d", i, c.stack, i+1)
		}
	}
}

func TestBrokerProviderMissingAndAuthorization(t *testing.T) {
	ctx := context.Background()
	// Provider capabilities without a router are UNSUPPORTED (not an adapter
	// failure).
	if _, e := (&Broker{}).Invoke(ctx, authorized("container.read"), "container.read", "status", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("missing provider router = %v, want UNSUPPORTED", e)
	}
	// Existing approval and user capability checks still apply first.
	sc := authorized("container.read")
	sc.ApprovedCaps = map[string]bool{}
	if _, e := (&Broker{Providers: &fakeProviderRouter{}}).Invoke(ctx, sc, "container.read", "status", nil); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("provider without plugin approval = %v, want CAPABILITY_DENIED", e)
	}
	sc = authorized("container.read")
	sc.Capabilities = map[string]bool{}
	if _, e := (&Broker{Providers: &fakeProviderRouter{}}).Invoke(ctx, sc, "container.read", "status", nil); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("provider without user capability = %v, want PERMISSION_DENIED", e)
	}
}

type fakeServiceInvoker struct {
	calls     int
	operation string
	args      map[string]any
	result    any
	err       *errs.Error
}

func (f *fakeServiceInvoker) Invoke(ctx context.Context, operation string, args map[string]any) (any, *errs.Error) {
	f.calls++
	f.operation = operation
	f.args = args
	return f.result, f.err
}

type fakeFileStreamService struct {
	calls                  int
	capability, operation  string
	args                   map[string]any
	ownerPlugin, ownerUser string
	result                 any
	err                    *errs.Error
}

func (f *fakeFileStreamService) Invoke(ctx context.Context, capability, operation string, args map[string]any, ownerPlugin, ownerUser string) (any, *errs.Error) {
	f.calls++
	f.capability, f.operation = capability, operation
	f.args = args
	f.ownerPlugin, f.ownerUser = ownerPlugin, ownerUser
	return f.result, f.err
}

func (f *fakeFileStreamService) ServeHTTP(w http.ResponseWriter, r *http.Request) {}

func TestBrokerServicePrimitiveRouting(t *testing.T) {
	ctx := context.Background()

	// container.runtime dispatches to the container service without an adapter.
	containersFake := &fakeServiceInvoker{result: map[string]any{"containers": []any{}}}
	b := &Broker{Containers: containersFake}
	args := map[string]any{"all": true}
	out, e := b.Invoke(ctx, authorized("container.runtime"), "container.runtime", "list", args)
	if e != nil {
		t.Fatalf("container.runtime invoke: %v", e)
	}
	if containersFake.calls != 1 || containersFake.operation != "list" || !reflect.DeepEqual(containersFake.args, args) {
		t.Fatalf("container dispatch = calls:%d op:%q args:%#v", containersFake.calls, containersFake.operation, containersFake.args)
	}
	if out == nil {
		t.Fatal("container.runtime result is nil")
	}
	if _, e := (&Broker{}).Invoke(ctx, authorized("container.runtime"), "container.runtime", "list", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("missing container service = %v, want UNSUPPORTED", e)
	}

	// database.client dispatches to the database service without an adapter.
	dbFake := &fakeServiceInvoker{result: map[string]any{"engines": []any{"mysql"}}}
	b = &Broker{Databases: dbFake}
	args = map[string]any{"connection": map[string]any{"engine": "mysql"}}
	if _, e := b.Invoke(ctx, authorized("database.client"), "database.client", "execute", args); e != nil {
		t.Fatalf("database.client invoke: %v", e)
	}
	if dbFake.calls != 1 || dbFake.operation != "execute" || !reflect.DeepEqual(dbFake.args, args) {
		t.Fatalf("database dispatch = calls:%d op:%q args:%#v", dbFake.calls, dbFake.operation, dbFake.args)
	}
	if _, e := (&Broker{}).Invoke(ctx, authorized("database.client"), "database.client", "engines", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("missing database service = %v, want UNSUPPORTED", e)
	}

	// Filesystem streaming primitives dispatch to the file stream service with
	// the calling plugin and user as the handle owner.
	for _, capability := range []string{
		"filesystem.stream", "filesystem.archive", "filesystem.copy",
		"filesystem.hash", "filesystem.transfer",
	} {
		streamFake := &fakeFileStreamService{result: map[string]any{"ok": true}}
		b := &Broker{FileStream: streamFake}
		sc := authorized(capability)
		streamArgs := map[string]any{"path": "/x"}
		if _, e := b.Invoke(ctx, sc, capability, "op", streamArgs); e != nil {
			t.Fatalf("%s invoke: %v", capability, e)
		}
		if streamFake.calls != 1 || streamFake.capability != capability || streamFake.operation != "op" {
			t.Fatalf("%s dispatch = calls:%d cap:%q op:%q", capability, streamFake.calls, streamFake.capability, streamFake.operation)
		}
		if !reflect.DeepEqual(streamFake.args, streamArgs) {
			t.Fatalf("%s args = %#v", capability, streamFake.args)
		}
		if streamFake.ownerPlugin != sc.PluginID || streamFake.ownerUser != sc.UserID {
			t.Fatalf("%s owner = %q/%q", capability, streamFake.ownerPlugin, streamFake.ownerUser)
		}
		if _, e := (&Broker{}).Invoke(ctx, authorized(capability), capability, "op", nil); e == nil || e.Code != errs.Unsupported {
			t.Fatalf("%s without service = %v, want UNSUPPORTED", capability, e)
		}
	}
}

// accountTestAdapter embeds the mock adapter and overrides only the account
// operations so the broker dispatch can be asserted without touching the host.
type accountTestAdapter struct {
	*mock.Adapter
	users        []osadapter.UserInfo
	groups       []osadapter.GroupInfo
	userChanges  []osadapter.UserChange
	groupChanges []osadapter.GroupChange
}

func (a *accountTestAdapter) Users(ctx context.Context) ([]osadapter.UserInfo, *errs.Error) {
	return a.users, nil
}

func (a *accountTestAdapter) Groups(ctx context.Context) ([]osadapter.GroupInfo, *errs.Error) {
	return a.groups, nil
}

func (a *accountTestAdapter) UserApply(ctx context.Context, change osadapter.UserChange) *errs.Error {
	a.userChanges = append(a.userChanges, change)
	return nil
}

func (a *accountTestAdapter) GroupApply(ctx context.Context, change osadapter.GroupChange) *errs.Error {
	a.groupChanges = append(a.groupChanges, change)
	return nil
}

func TestBrokerAccountPrimitives(t *testing.T) {
	ctx := context.Background()
	base := mock.New(mock.Options{Profile: "linux-debian"})
	t.Cleanup(func() { _ = base.Close() })
	a := &accountTestAdapter{
		Adapter: base,
		users:   []osadapter.UserInfo{{Username: "alice"}},
		groups:  []osadapter.GroupInfo{{Name: "staff"}},
	}
	b := &Broker{Adapter: a}

	out, e := b.Invoke(ctx, authorized("system.account.read"), "system.account.read", "users", nil)
	if e != nil {
		t.Fatalf("account read users: %v", e)
	}
	if users, ok := out.([]osadapter.UserInfo); !ok || len(users) != 1 || users[0].Username != "alice" {
		t.Fatalf("account users = %#v", out)
	}
	out, e = b.Invoke(ctx, authorized("system.account.read"), "system.account.read", "groups", nil)
	if e != nil {
		t.Fatalf("account read groups: %v", e)
	}
	if groups, ok := out.([]osadapter.GroupInfo); !ok || len(groups) != 1 || groups[0].Name != "staff" {
		t.Fatalf("account groups = %#v", out)
	}
	if _, e := b.Invoke(ctx, authorized("system.account.read"), "system.account.read", "bogus", nil); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("account read invalid operation = %v, want INVALID_ARGUMENT", e)
	}

	out, e = b.Invoke(ctx, authorized("system.account.write"), "system.account.write", "user_apply", map[string]any{
		"change": map[string]any{"action": "create", "username": "bob", "password": "s3cret", "groups": []any{"staff"}},
	})
	if e != nil {
		t.Fatalf("user_apply: %v", e)
	}
	if okOut, ok := out.(map[string]any); !ok || okOut["ok"] != true {
		t.Fatalf("user_apply result = %#v, want {ok:true}", out)
	}
	if len(a.userChanges) != 1 {
		t.Fatalf("user change count = %d, want 1", len(a.userChanges))
	}
	if c := a.userChanges[0]; c.Action != "create" || c.Username != "bob" || c.Password != "s3cret" || len(c.Groups) != 1 || c.Groups[0] != "staff" {
		t.Fatalf("decoded UserChange = %#v", c)
	}

	out, e = b.Invoke(ctx, authorized("system.account.write"), "system.account.write", "group_apply", map[string]any{
		"change": map[string]any{"action": "add_member", "name": "staff", "member": "bob"},
	})
	if e != nil {
		t.Fatalf("group_apply: %v", e)
	}
	if okOut, ok := out.(map[string]any); !ok || okOut["ok"] != true {
		t.Fatalf("group_apply result = %#v, want {ok:true}", out)
	}
	if len(a.groupChanges) != 1 || a.groupChanges[0].Action != "add_member" || a.groupChanges[0].Name != "staff" || a.groupChanges[0].Member != "bob" {
		t.Fatalf("decoded GroupChange = %#v", a.groupChanges)
	}

	// Missing or malformed change arguments are INVALID_ARGUMENT and never
	// reach the adapter.
	for _, args := range []map[string]any{
		{},
		{"change": "not-an-object"},
		{"change": nil},
	} {
		if _, e := b.Invoke(ctx, authorized("system.account.write"), "system.account.write", "user_apply", args); e == nil || e.Code != errs.InvalidArgument {
			t.Fatalf("user_apply args %#v = %v, want INVALID_ARGUMENT", args, e)
		}
	}
	if len(a.userChanges) != 1 {
		t.Fatalf("invalid user_apply reached adapter: %d changes", len(a.userChanges))
	}
	if _, e := b.Invoke(ctx, authorized("system.account.write"), "system.account.write", "bogus", map[string]any{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("account write invalid operation = %v, want INVALID_ARGUMENT", e)
	}
	// The account primitives need the adapter.
	if _, e := (&Broker{}).Invoke(ctx, authorized("system.account.read"), "system.account.read", "users", nil); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("account read without adapter = %v, want UNSUPPORTED", e)
	}
}

func TestBrokerAuthorizeFilePath(t *testing.T) {
	root := t.TempDir()
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve root: %v", err)
	}
	b := &Broker{FileRoots: map[string][]string{"test.plugin": {root}}}

	inside := filepath.Join(root, "dir", "file.txt")
	clean, e := b.AuthorizeFilePath("test.plugin", inside, true)
	if e != nil {
		t.Fatalf("authorize inside root: %v", e)
	}
	if clean != filepath.Join(resolvedRoot, "dir", "file.txt") {
		t.Fatalf("authorized path = %q", clean)
	}
	if _, e := b.AuthorizeFilePath("test.plugin", "/etc/passwd", false); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("authorize outside root = %v, want CAPABILITY_DENIED", e)
	}
	if _, e := b.AuthorizeFilePath("unknown.plugin", inside, false); e == nil || e.Code != errs.CapabilityDenied {
		t.Fatalf("authorize plugin without roots = %v, want CAPABILITY_DENIED", e)
	}
	if _, e := b.AuthorizeFilePath("test.plugin", "", false); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("authorize empty path = %v, want INVALID_ARGUMENT", e)
	}
}

type fakePluginOps struct{ removed string }

func (f *fakePluginOps) List(ctx context.Context) (any, *errs.Error)           { return []any{}, nil }
func (f *fakePluginOps) Get(ctx context.Context, id string) (any, *errs.Error) { return nil, nil }
func (f *fakePluginOps) Rollback(ctx context.Context, sc Context, id string) (any, *errs.Error) {
	return nil, nil
}
func (f *fakePluginOps) SetEnabled(ctx context.Context, sc Context, id string, enabled bool) (any, *errs.Error) {
	return nil, nil
}
func (f *fakePluginOps) Remove(ctx context.Context, id string) (any, *errs.Error) {
	f.removed = id
	return map[string]any{"id": id, "removed": true}, nil
}

func TestBrokerPluginUninstallOperation(t *testing.T) {
	b, _ := newTestBroker(t)
	ops := &fakePluginOps{}
	b.Plugins = ops
	res, e := b.Invoke(context.Background(), authorized("plugin.update"), "plugin.update", "uninstall", map[string]any{"plugin_id": "web.site-manager"})
	if e != nil {
		t.Fatalf("plugin.update uninstall: %v", e)
	}
	if ops.removed != "web.site-manager" {
		t.Fatalf("removed = %q, want web.site-manager", ops.removed)
	}
	m, ok := res.(map[string]any)
	if !ok || m["removed"] != true {
		t.Fatalf("uninstall result = %#v", res)
	}
}

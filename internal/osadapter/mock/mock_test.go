package mock

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func newTestAdapter(t *testing.T, profile string, opts Options) *Adapter {
	t.Helper()
	opts.Profile = profile
	a := New(opts)
	if a.DataDir() == "" {
		t.Fatal("mock has no data dir")
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func TestProfilesIdentityAndCapabilities(t *testing.T) {
	cases := []struct {
		profile  string
		osName   string
		distro   string
		wantTrue []string
		wantNot  []string
	}{
		{
			profile: "linux-debian", osName: "linux", distro: "debian",
			wantTrue: []string{contract.CapServiceSystemd, contract.CapPackageApt, contract.CapFirewallNftables, contract.CapSchedulerCron},
			wantNot:  []string{contract.CapServiceOpenRC, contract.CapPackageApk, contract.CapPackageWinget, contract.CapSchedulerSchtasks},
		},
		{
			profile: "linux-ubuntu", osName: "linux", distro: "ubuntu",
			wantTrue: []string{contract.CapServiceSystemd, contract.CapPackageApt, contract.CapFirewallUFW},
			wantNot:  []string{contract.CapPackageApk, contract.CapFirewallFirewalld},
		},
		{
			profile: "linux-alpine", osName: "linux", distro: "alpine",
			wantTrue: []string{contract.CapServiceOpenRC, contract.CapPackageApk, contract.CapFirewallIptables, contract.CapSchedulerCron},
			wantNot:  []string{contract.CapServiceSystemd, contract.CapPackageApt},
		},
		{
			profile: "linux-rhel", osName: "linux", distro: "rhel",
			wantTrue: []string{contract.CapServiceSystemd, contract.CapPackageDnf, contract.CapFirewallFirewalld},
			wantNot:  []string{contract.CapPackageApt, contract.CapPackageApk},
		},
		{
			profile: "windows", osName: "windows", distro: "windows",
			wantTrue: []string{contract.CapServiceSC, contract.CapPackageWinget, contract.CapSchedulerSchtasks},
			wantNot:  []string{contract.CapServiceSystemd, contract.CapSchedulerCron, contract.CapPackageApt},
		},
	}
	for _, tc := range cases {
		t.Run(tc.profile, func(t *testing.T) {
			a := newTestAdapter(t, tc.profile, Options{})
			ctx := context.Background()
			id, e := a.Identity(ctx)
			if e != nil {
				t.Fatalf("Identity: %v", e)
			}
			if id.OS != tc.osName || id.Distro != tc.distro || id.Arch != "amd64" || id.Hostname == "" {
				t.Fatalf("unexpected identity: %+v", id)
			}
			rep, e := a.Capabilities(ctx)
			if e != nil {
				t.Fatalf("Capabilities: %v", e)
			}
			if rep.OS != tc.osName || rep.Distro != tc.distro {
				t.Fatalf("unexpected report header: %+v", rep)
			}
			for _, key := range contract.AllCapabilityKeys() {
				if _, ok := rep.Capabilities[key]; !ok {
					t.Errorf("missing capability key %q", key)
				}
			}
			for _, key := range tc.wantTrue {
				if !rep.Capabilities[key].Supported {
					t.Errorf("%s should be supported: %+v", key, rep.Capabilities[key])
				}
			}
			for _, key := range tc.wantNot {
				if rep.Capabilities[key].Supported {
					t.Errorf("%s should not be supported: %+v", key, rep.Capabilities[key])
				}
			}
			// Mock simulates every operation.
			for _, key := range []string{
				contract.CapMetrics, contract.CapFilesystemWrite, contract.CapProcessList,
				contract.CapServiceControl, contract.CapNetworkApply, contract.CapFirewallApply,
				contract.CapSchedulerApply, contract.CapPackageInstall,
			} {
				if !rep.Capabilities[key].Supported {
					t.Errorf("mock operation %s should be supported: %+v", key, rep.Capabilities[key])
				}
			}
		})
	}
}

func TestDefaultAndUnknownProfile(t *testing.T) {
	for _, profile := range []string{"", "does-not-exist"} {
		a := newTestAdapter(t, profile, Options{})
		id, e := a.Identity(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		if id.Distro != "debian" {
			t.Fatalf("profile %q fell back to %q, want debian", profile, id.Distro)
		}
	}
}

func TestDeterministicMetrics(t *testing.T) {
	a1 := newTestAdapter(t, "linux-debian", Options{})
	a2 := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()
	m1, e := a1.Metrics(ctx)
	if e != nil {
		t.Fatal(e)
	}
	m2, e := a2.Metrics(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("metrics differ between adapters:\n%+v\n%+v", m1, m2)
	}
	if m1.Timestamp.IsZero() || m1.CPUCount == 0 || m1.MemTotal == 0 || m1.DiskTotal == 0 || m1.ProcessCount == 0 {
		t.Fatalf("metrics look incomplete: %+v", m1)
	}
	// Custom clock only changes the timestamp.
	clock := func() time.Time { return time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC) }
	a3 := newTestAdapter(t, "linux-debian", Options{Now: clock})
	m3, e := a3.Metrics(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !m3.Timestamp.Equal(clock()) {
		t.Fatalf("timestamp = %v, want %v", m3.Timestamp, clock())
	}
	m3.Timestamp = m1.Timestamp
	if !reflect.DeepEqual(m1, m3) {
		t.Fatalf("clock affected non-timestamp fields:\n%+v\n%+v", m1, m3)
	}
}

func TestFilesystemLifecycle(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{Files: map[string][]byte{
		"/etc/passwd": []byte("root:x:0:0:root:/root:/bin/sh\n"),
	}})
	ctx := context.Background()

	// Seeded file is visible through the virtual namespace.
	re, e := a.FilesystemRead(ctx, "/etc/passwd", 0, 0)
	if e != nil {
		t.Fatalf("read seeded: %v", e)
	}
	data, _ := io.ReadAll(re)
	re.Close()
	if !strings.HasPrefix(string(data), "root:x:") {
		t.Fatalf("seeded content = %q", data)
	}
	// Host files outside the root are not accessible.
	if _, e := a.FilesystemStat(ctx, "/etc/hostname"); e == nil {
		t.Fatal("expected NotFound for unseeded host path")
	}

	if e := a.FilesystemMkdir(ctx, "/srv", 0o755); e != nil {
		t.Fatalf("mkdir /srv: %v", e)
	}
	if e := a.FilesystemMkdir(ctx, "/srv/app", 0o750); e != nil {
		t.Fatalf("mkdir: %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/srv/app/config.toml", strings.NewReader("a = 1\n"), 0o640); e != nil {
		t.Fatalf("write: %v", e)
	}
	// Verify the physical file lives under the temp root.
	st, err := os.Stat(filepath.Join(a.DataDir(), "srv", "app", "config.toml"))
	if err != nil {
		t.Fatalf("physical file: %v", err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", st.Mode().Perm())
	}
	fe, e := a.FilesystemStat(ctx, "/srv/app/config.toml")
	if e != nil || fe.IsDir || fe.Size != 6 || fe.Mode != "0640" {
		t.Fatalf("stat = %+v, err=%v", fe, e)
	}

	// Range read.
	re, e = a.FilesystemRead(ctx, "/srv/app/config.toml", 2, 3)
	if e != nil {
		t.Fatalf("range read: %v", e)
	}
	data, _ = io.ReadAll(re)
	re.Close()
	if string(data) != "= 1" {
		t.Fatalf("range content = %q", data)
	}
	// Length over the 4 MiB cap is rejected.
	if _, e := a.FilesystemRead(ctx, "/srv/app/config.toml", 0, maxReadLength+1); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("oversize read error = %v", e)
	}

	// Zero mode preserves the existing mode.
	if e := a.FilesystemWrite(ctx, "/srv/app/config.toml", strings.NewReader("b = 2\n"), 0); e != nil {
		t.Fatalf("rewrite: %v", e)
	}
	st, _ = os.Stat(filepath.Join(a.DataDir(), "srv", "app", "config.toml"))
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("mode after rewrite = %o, want 640", st.Mode().Perm())
	}
	// No temporary files are left behind.
	entries, _ := os.ReadDir(filepath.Join(a.DataDir(), "srv", "app"))
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".nexpanel-write-") {
			t.Fatalf("leftover temp file %s", de.Name())
		}
	}

	// List + symlink reporting.
	if err := os.Symlink("config.toml", filepath.Join(a.DataDir(), "srv", "app", "link")); err == nil {
		list, e := a.FilesystemList(ctx, "/srv/app")
		if e != nil {
			t.Fatalf("list: %v", e)
		}
		foundLink := false
		for _, item := range list {
			if item.Name == "link" {
				foundLink = true
				if !item.IsSymlink || item.Target != "config.toml" {
					t.Fatalf("symlink entry = %+v", item)
				}
			}
			if item.Path != "/srv/app/"+item.Name {
				t.Fatalf("entry path = %q", item.Path)
			}
		}
		if !foundLink {
			t.Fatal("symlink missing from list")
		}
	} else {
		t.Logf("symlinks unavailable: %v", err)
	}

	// Rename, then non-recursive delete of a non-empty dir, then recursive.
	if e := a.FilesystemRename(ctx, "/srv/app/config.toml", "/srv/app/config2.toml"); e != nil {
		t.Fatalf("rename: %v", e)
	}
	if _, e := a.FilesystemStat(ctx, "/srv/app/config.toml"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("old path still exists: %v", e)
	}
	// Delete symlink removes only the link.
	if _, err := os.Lstat(filepath.Join(a.DataDir(), "srv", "app", "link")); err == nil {
		if e := a.FilesystemDelete(ctx, "/srv/app/link", false); e != nil {
			t.Fatalf("delete symlink: %v", e)
		}
		if _, err := os.Stat(filepath.Join(a.DataDir(), "srv", "app", "config2.toml")); err != nil {
			t.Fatalf("symlink delete removed target: %v", err)
		}
	}
	if e := a.FilesystemDelete(ctx, "/srv/app", false); e == nil || e.Code != errs.Conflict {
		t.Fatalf("non-recursive delete of non-empty dir = %v", e)
	}
	if e := a.FilesystemDelete(ctx, "/srv/app", true); e != nil {
		t.Fatalf("recursive delete: %v", e)
	}
	if _, e := a.FilesystemStat(ctx, "/srv/app"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("dir still exists: %v", e)
	}

	// Root guard.
	if e := a.FilesystemDelete(ctx, "/", true); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("delete root = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/", strings.NewReader("x"), 0o644); e == nil {
		t.Fatal("write root should fail")
	}

	// Path validation.
	for _, p := range []string{"", "relative/path", "bad\x00path"} {
		if _, e := a.FilesystemStat(ctx, p); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("stat(%q) = %v, want INVALID_ARGUMENT", p, e)
		}
	}
}

func TestFilesystemSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "escape-file")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape-dir")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	a := newTestAdapter(t, "linux-debian", Options{DataDir: root})
	ctx := context.Background()

	if _, e := a.FilesystemRead(ctx, "/escape-file", 0, 0); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("read escaping symlink = %v", e)
	}
	if _, e := a.FilesystemRead(ctx, "/escape-dir/secret", 0, 0); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("read through escaping dir symlink = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/escape-file", strings.NewReader("pwn"), 0o644); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("write through symlink = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/escape-dir/new", strings.NewReader("pwn"), 0o644); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("write into escaping dir = %v", e)
	}
	if e := a.FilesystemMkdir(ctx, "/escape-dir/newdir", 0o755); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("mkdir through escaping dir = %v", e)
	}
	if e := a.FilesystemDelete(ctx, "/escape-dir/new", false); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("delete through escaping dir = %v", e)
	}
	// The outside data is untouched.
	data, err := os.ReadFile(filepath.Join(outside, "secret"))
	if err != nil || string(data) != "top secret" {
		t.Fatalf("outside file changed: %q, %v", data, err)
	}
	// Stat of a symlink reports it instead of following.
	fe, e := a.FilesystemStat(ctx, "/escape-file")
	if e != nil {
		t.Fatalf("stat symlink: %v", e)
	}
	if !fe.IsSymlink || fe.Target == "" {
		t.Fatalf("symlink stat = %+v", fe)
	}
}

func TestMockProcesses(t *testing.T) {
	a := newTestAdapter(t, "linux-ubuntu", Options{})
	ctx := context.Background()
	all, e := a.ProcessList(ctx, contract.ProcessFilter{})
	if e != nil {
		t.Fatal(e)
	}
	if len(all) == 0 {
		t.Fatal("no processes")
	}
	limited, e := a.ProcessList(ctx, contract.ProcessFilter{Limit: 3})
	if e != nil || len(limited) != 3 {
		t.Fatalf("limit list = %d, %v", len(limited), e)
	}
	filtered, e := a.ProcessList(ctx, contract.ProcessFilter{Query: "NGINX"})
	if e != nil || len(filtered) == 0 {
		t.Fatalf("filtered list = %d, %v", len(filtered), e)
	}
	for _, p := range filtered {
		if !strings.Contains(strings.ToLower(p.Name+p.Command+p.User), "nginx") {
			t.Fatalf("filter returned unrelated process: %+v", p)
		}
	}
	if e := a.ProcessSignal(ctx, 1, "KILL"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("signal pid 1 = %v", e)
	}
	if e := a.ProcessSignal(ctx, 999999, "TERM"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("signal missing pid = %v", e)
	}
	if e := a.ProcessSignal(ctx, 641, "BOGUS"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad signal = %v", e)
	}
	if e := a.ProcessSignal(ctx, 821, "KILL"); e != nil {
		t.Fatalf("kill nginx worker: %v", e)
	}
	after, _ := a.ProcessList(ctx, contract.ProcessFilter{})
	if len(after) != len(all)-1 {
		t.Fatalf("process count after kill = %d, want %d", len(after), len(all)-1)
	}
}

func TestMockServices(t *testing.T) {
	a := newTestAdapter(t, "linux-rhel", Options{})
	ctx := context.Background()
	list, e := a.ServiceList(ctx)
	if e != nil || len(list) == 0 {
		t.Fatalf("list = %d, %v", len(list), e)
	}
	found := false
	for _, s := range list {
		if s.Name == "nginx" {
			found = true
			if s.State != "running" || !s.Enabled || s.Manager != "systemd" {
				t.Fatalf("nginx = %+v", s)
			}
		}
	}
	if !found {
		t.Fatal("nginx service missing")
	}
	if e := a.ServiceControl(ctx, "nginx", "stop"); e != nil {
		t.Fatal(e)
	}
	list, _ = a.ServiceList(ctx)
	for _, s := range list {
		if s.Name == "nginx" && s.State != "stopped" {
			t.Fatalf("nginx state = %q", s.State)
		}
	}
	if e := a.ServiceControl(ctx, "nginx", "reload"); e != nil {
		t.Fatal(e)
	}
	if e := a.ServiceControl(ctx, "missing", "start"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing service = %v", e)
	}
	if e := a.ServiceControl(ctx, "nginx", "explode"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad action = %v", e)
	}
}

func TestMockNetwork(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()
	ifaces, e := a.NetworkInterfaces(ctx)
	if e != nil || len(ifaces) == 0 {
		t.Fatalf("interfaces = %d, %v", len(ifaces), e)
	}
	routes, e := a.NetworkRoutes(ctx)
	if e != nil || len(routes) == 0 {
		t.Fatalf("routes = %d, %v", len(routes), e)
	}
	op, e := a.NetworkApply(ctx, contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.2.50/24"},
		Gateway:   "10.0.2.1",
		DNS:       []string{"1.1.1.1", "9.9.9.9"},
		MTU:       1400,
	})
	if e != nil || op == "" {
		t.Fatalf("apply = %q, %v", op, e)
	}
	ifaces, _ = a.NetworkInterfaces(ctx)
	for _, iface := range ifaces {
		if iface.Name == "eth0" {
			if iface.MTU != 1400 || len(iface.Addresses) != 1 || iface.Addresses[0] != "10.0.2.50/24" {
				t.Fatalf("eth0 after apply = %+v", iface)
			}
		}
	}
	routes, _ = a.NetworkRoutes(ctx)
	defaultGW := ""
	for _, r := range routes {
		if r.Destination == "0.0.0.0/0" {
			defaultGW = r.Gateway
		}
	}
	if defaultGW != "10.0.2.1" {
		t.Fatalf("default gateway = %q", defaultGW)
	}
	if _, e := a.NetworkApply(ctx, contract.NetworkPlan{Interface: "nope"}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing iface = %v", e)
	}
	if _, e := a.NetworkApply(ctx, contract.NetworkPlan{Interface: "eth0", Addresses: []string{"not-an-addr"}}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad address = %v", e)
	}
	if _, e := a.NetworkApply(ctx, contract.NetworkPlan{Interface: "eth0", Gateway: "bad"}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad gateway = %v", e)
	}
}

func TestMockFirewall(t *testing.T) {
	a := newTestAdapter(t, "linux-ubuntu", Options{})
	ctx := context.Background()
	fw, e := a.FirewallStatus(ctx)
	if e != nil || fw.Backend != "ufw" || !fw.Enabled || len(fw.Rules) == 0 {
		t.Fatalf("status = %+v, %v", fw, e)
	}
	op, e := a.FirewallApply(ctx, contract.FirewallRuleset{Rules: []contract.FirewallRule{
		{Action: "ALLOW", Protocol: "TCP", Port: "443", Source: "any", Comment: "https"},
		{Action: "deny", Protocol: "udp", Port: "53", Source: "10.0.0.0/8"},
	}})
	if e != nil || op == "" {
		t.Fatalf("apply = %q, %v", op, e)
	}
	fw, _ = a.FirewallStatus(ctx)
	if len(fw.Rules) != 2 {
		t.Fatalf("rules after apply = %d", len(fw.Rules))
	}
	bad := []contract.FirewallRule{
		{Action: "explode", Protocol: "tcp", Port: "22"},
		{Action: "allow", Protocol: "sctp", Port: "22"},
		{Action: "allow", Protocol: "tcp", Port: "99999"},
		{Action: "allow", Protocol: "tcp", Port: "22", Source: "not-a-cidr"},
	}
	for i, rule := range bad {
		if _, e := a.FirewallApply(ctx, contract.FirewallRuleset{Rules: []contract.FirewallRule{rule}}); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("bad rule %d = %v", i, e)
		}
	}
	// A failed apply must not change the current rules.
	fw, _ = a.FirewallStatus(ctx)
	if len(fw.Rules) != 2 {
		t.Fatalf("failed apply changed rules: %+v", fw)
	}
}

func TestMockSchedulerAndPackages(t *testing.T) {
	a := newTestAdapter(t, "linux-alpine", Options{})
	ctx := context.Background()
	tasks, e := a.SchedulerList(ctx)
	if e != nil || len(tasks) == 0 {
		t.Fatalf("tasks = %d, %v", len(tasks), e)
	}
	if e := a.SchedulerApply(ctx, contract.ScheduledTask{ID: "", Name: "x", Schedule: "* * * * *"}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty id = %v", e)
	}
	if e := a.SchedulerApply(ctx, contract.ScheduledTask{
		ID: "cleanup", Name: "cleanup", Schedule: "0 2 * * *", Command: "rm -rf /tmp/cache", Enabled: true,
	}); e != nil {
		t.Fatal(e)
	}
	tasks, _ = a.SchedulerList(ctx)
	if len(tasks) != 3 || tasks[len(tasks)-1].Manager != "cron" {
		t.Fatalf("tasks after apply = %+v", tasks)
	}

	managers, e := a.PackageManagers(ctx)
	if e != nil || len(managers) != 1 || managers[0].Name != "apk" {
		t.Fatalf("managers = %+v, %v", managers, e)
	}
	info, e := a.PackageQuery(ctx, "nginx")
	if e != nil || info.Status != "installed" || info.Manager != "apk" || info.Version == "" {
		t.Fatalf("query installed = %+v, %v", info, e)
	}
	info, e = a.PackageQuery(ctx, "not-there")
	if e != nil || info.Status != "not-installed" {
		t.Fatalf("query missing = %+v, %v", info, e)
	}
	if _, e := a.PackageQuery(ctx, "-bad"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad package name = %v", e)
	}
	op, e := a.PackageInstall(ctx, "htop")
	if e != nil || op == "" {
		t.Fatalf("install = %q, %v", op, e)
	}
	info, _ = a.PackageQuery(ctx, "htop")
	if info.Status != "installed" {
		t.Fatalf("installed package query = %+v", info)
	}
	if _, e := a.PackageInstall(ctx, "bad name"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad install name = %v", e)
	}
}

func TestMockFaultInjection(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()
	denied := &errs.Error{Code: errs.PermissionDenied, Message: "injected denial"}
	unsupported := &errs.Error{Code: errs.Unsupported, Message: "injected unsupported"}
	timeout := &errs.Error{Code: errs.TaskTimeout, Message: "injected timeout", Retryable: true}
	diskFull := &errs.Error{Code: errs.OSOperationFailed, Message: "injected disk full", NativeCode: "ENOSPC"}

	a.SetFault(contract.CapFilesystemWrite, denied)
	if e := a.FilesystemWrite(ctx, "/x", strings.NewReader("x"), 0o644); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("filesystem.write fault = %v", e)
	}
	a.SetFault(contract.CapFilesystemWrite, nil)
	if e := a.FilesystemWrite(ctx, "/x", strings.NewReader("x"), 0o644); e != nil {
		t.Fatalf("write after clearing fault: %v", e)
	}

	a.SetFault(contract.CapProcessList, unsupported)
	if _, e := a.ProcessList(ctx, contract.ProcessFilter{}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("process.list fault = %v", e)
	}
	a.SetFault(contract.CapProcessList, nil)

	a.SetFault("timeout", timeout)
	if e := a.ServiceControl(ctx, "nginx", "restart"); e == nil || e.Code != errs.TaskTimeout || !e.Retryable {
		t.Fatalf("timeout wildcard = %v", e)
	}
	a.SetFault("timeout", nil)

	a.SetFault("disk.full", diskFull)
	if e := a.FilesystemWrite(ctx, "/y", strings.NewReader("y"), 0o644); e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("disk.full write = %v", e)
	}
	if e := a.FilesystemMkdir(ctx, "/dir", 0o755); e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("disk.full mkdir = %v", e)
	}
	// Disk full does not affect reads of unrelated paths.
	a.SetFault("disk.full", nil)

	a.SetFault("denied", denied)
	if _, e := a.Metrics(ctx); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("wildcard denied metrics = %v", e)
	}
	// An operation-specific fault wins over a wildcard.
	a.SetFault(contract.CapMetrics, &errs.Error{Code: errs.Unsupported, Message: "specific"})
	if _, e := a.Metrics(ctx); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("specific fault did not win: %v", e)
	}
	a.SetFault("denied", nil)
	a.SetFault(contract.CapMetrics, nil)
}

func TestMockDataDirManagement(t *testing.T) {
	// Temporary root is created and removed.
	a := New(Options{Profile: "linux-debian"})
	dir := a.DataDir()
	if dir == "" {
		t.Fatal("empty data dir")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("data dir missing: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("temp data dir not removed: %v", err)
	}

	// Caller supplied root is not removed.
	root := t.TempDir()
	b := newTestAdapter(t, "linux-debian", Options{DataDir: root})
	if b.DataDir() != root {
		t.Fatalf("DataDir = %q, want %q", b.DataDir(), root)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("caller data dir removed: %v", err)
	}
}

func TestSeedFiles(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	if e := a.SeedFiles(map[string][]byte{"var/www/index.html": []byte("hello")}); e != nil {
		t.Fatal(e)
	}
	re, e := a.FilesystemRead(context.Background(), "/var/www/index.html", 0, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer re.Close()
	got, _ := io.ReadAll(re)
	if !bytes.Equal(got, []byte("hello")) {
		t.Fatalf("seeded content = %q", got)
	}
	if e := a.SeedFiles(map[string][]byte{"/": []byte("x")}); e == nil {
		t.Fatal("seeding root should fail")
	}
}

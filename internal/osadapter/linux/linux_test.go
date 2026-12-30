//go:build linux

package linux

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func writeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestIdentityAndCapabilities(t *testing.T) {
	a := New(Options{})
	id, e := a.Identity(context.Background())
	if e != nil {
		t.Fatalf("Identity: %v", e)
	}
	if id.OS != "linux" || id.Arch == "" || id.Hostname == "" {
		t.Fatalf("identity = %+v", id)
	}
	rep, e := a.Capabilities(context.Background())
	if e != nil {
		t.Fatalf("Capabilities: %v", e)
	}
	for _, key := range contract.AllCapabilityKeys() {
		if _, ok := rep.Capabilities[key]; !ok {
			t.Errorf("missing capability %q", key)
		}
	}
	for _, key := range []string{
		contract.CapIdentity, contract.CapMetrics, contract.CapProcessList,
		contract.CapFilesystemList, contract.CapFilesystemWrite, contract.CapNetworkInterfaces,
		contract.CapNetworkRoutes, contract.CapFilesystemPermissionsRead,
		contract.CapFilesystemPermissionsWrite,
	} {
		if !rep.Capabilities[key].Supported {
			t.Errorf("%s should be supported: %+v", key, rep.Capabilities[key])
		}
	}
	if rep.Capabilities[contract.CapPackageInstall].Supported {
		t.Error("package.install should be disabled by default")
	}
	// Unsupported capabilities must always explain why.
	for key, c := range rep.Capabilities {
		if !c.Supported && c.Reason == "" {
			t.Errorf("%s is unsupported without a reason", key)
		}
	}
}

func TestCapabilityDetectionWithFakeTools(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "systemctl", "#!/bin/sh\nexit 0\n")
	writeTool(t, tools, "apt-get", "#!/bin/sh\nexit 0\n")
	writeTool(t, tools, "dpkg-query", "#!/bin/sh\nprintf 'install ok installed\\t1.0\\n'\n")
	writeTool(t, tools, "nft", "#!/bin/sh\nprintf '{\"nftables\":[]}\\n'\n")
	writeTool(t, tools, "rc-service", "#!/bin/sh\nexit 0\n")
	writeTool(t, tools, "apk", "#!/bin/sh\nexit 0\n")
	writeTool(t, tools, "pacman", "#!/bin/sh\nexit 0\n")

	a := New(Options{ToolDirs: []string{tools}})
	rep, e := a.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{
		contract.CapServiceSystemd, contract.CapServiceOpenRC,
		contract.CapPackageApt, contract.CapPackageApk, contract.CapPackagePacman,
		contract.CapFirewallNftables, contract.CapPackageQuery,
	} {
		if !rep.Capabilities[key].Supported {
			t.Errorf("%s should be detected: %+v", key, rep.Capabilities[key])
		}
	}
	if rep.Capabilities[contract.CapPackageInstall].Supported {
		t.Error("package.install should be disabled without AllowPackageInstall")
	}
	if !rep.Capabilities[contract.CapPackageApt].Supported || !rep.Capabilities[contract.CapServiceSystemd].Supported {
		t.Fatal("expected apt/systemd detection")
	}
	if !rep.Capabilities[contract.CapFirewallApply].Supported {
		t.Errorf("firewall.apply should be supported with nft: %+v", rep.Capabilities[contract.CapFirewallApply])
	}
	if rep.Capabilities[contract.CapNetworkApply].Supported {
		t.Errorf("network.apply should require the ip tool: %+v", rep.Capabilities[contract.CapNetworkApply])
	}

	// No tools at all: tools backed capabilities are unsupported with reasons.
	empty := New(Options{ToolDirs: []string{t.TempDir()}, Root: t.TempDir()})
	rep, e = empty.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{
		contract.CapServiceSystemd, contract.CapServiceOpenRC, contract.CapServiceSysV,
		contract.CapServiceList, contract.CapServiceControl,
		contract.CapFirewallStatus, contract.CapFirewallNftables,
		contract.CapFirewallApply, contract.CapNetworkApply,
		contract.CapSchedulerApply, contract.CapPackageInstall,
		contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite,
		contract.CapUserList, contract.CapGroupList,
		contract.CapUserApply, contract.CapGroupApply,
		contract.CapPackageManagers, contract.CapPackageQuery,
	} {
		c := rep.Capabilities[key]
		if c.Supported || c.Reason == "" {
			t.Errorf("%s = %+v, want unsupported with reason", key, c)
		}
	}
	if _, e := empty.ServiceList(context.Background()); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("service list without manager = %v", e)
	}
	if _, e := empty.PackageManagers(context.Background()); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("package managers without tools = %v", e)
	}
}

func TestCapabilitiesAllowPackageInstall(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "apt-get", "#!/bin/sh\nexit 0\n")
	a := New(Options{ToolDirs: []string{tools}, AllowPackageInstall: true})
	rep, e := a.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if !rep.Capabilities[contract.CapPackageInstall].Supported {
		t.Fatalf("package.install should be enabled: %+v", rep.Capabilities[contract.CapPackageInstall])
	}
	if !rep.Capabilities[contract.CapPackageApt].Supported {
		t.Fatal("apt should be detected")
	}

	none := New(Options{ToolDirs: []string{t.TempDir()}, AllowPackageInstall: true, Root: t.TempDir()})
	rep, e = none.Capabilities(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if rep.Capabilities[contract.CapPackageInstall].Supported || rep.Capabilities[contract.CapPackageInstall].Reason == "" {
		t.Fatalf("package.install without managers = %+v, want unsupported with reason", rep.Capabilities[contract.CapPackageInstall])
	}
}

func TestMetrics(t *testing.T) {
	a := New(Options{})
	ctx := context.Background()
	m, e := a.Metrics(ctx)
	if e != nil {
		t.Fatalf("Metrics: %v", e)
	}
	if m.Timestamp.IsZero() || m.CPUCount <= 0 || m.MemTotal == 0 || m.UptimeSeconds == 0 || m.ProcessCount <= 0 {
		t.Fatalf("metrics = %+v", m)
	}
	if m.CPUPercent < 0 || m.CPUPercent > 100 {
		t.Fatalf("cpu percent = %v", m.CPUPercent)
	}
	if m.MemUsed > m.MemTotal || m.MemPercent < 0 || m.MemPercent > 100 {
		t.Fatalf("memory = %+v", m)
	}
	if m.SwapUsed > m.SwapTotal {
		t.Fatalf("swap = %+v", m)
	}
	if m.DiskTotal > 0 && (m.DiskUsed > m.DiskTotal || m.DiskPercent < 0 || m.DiskPercent > 100) {
		t.Fatalf("disk = %+v", m)
	}
	// Second call immediately must use the cached CPU sample.
	m2, e := a.Metrics(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if m2.CPUPercent != m.CPUPercent {
		t.Fatalf("cpu percent changed within the sampling window: %v -> %v", m.CPUPercent, m2.CPUPercent)
	}

	disks, e := a.Disks(ctx)
	if e != nil {
		t.Fatalf("Disks: %v", e)
	}
	for _, d := range disks {
		if d.Total == 0 || d.MountPoint == "" || d.Device == "" || d.Filesystem == "" {
			t.Errorf("disk = %+v", d)
		}
		if d.Used > d.Total || d.Available > d.Total || d.UsedPct < 0 || d.UsedPct > 100 {
			t.Errorf("disk numbers = %+v", d)
		}
	}
}

func TestProcessListAndSignalValidation(t *testing.T) {
	a := New(Options{})
	ctx := context.Background()
	list, e := a.ProcessList(ctx, contract.ProcessFilter{Limit: 5})
	if e != nil {
		t.Fatalf("ProcessList: %v", e)
	}
	if len(list) == 0 || len(list) > 5 {
		t.Fatalf("processes = %d", len(list))
	}
	prev := -1
	for _, p := range list {
		if p.PID <= 0 || p.Name == "" || p.State == "" || p.Command == "" {
			t.Errorf("process = %+v", p)
		}
		if p.PID <= prev {
			t.Errorf("processes not sorted by pid")
		}
		prev = p.PID
	}
	if filtered, e := a.ProcessList(ctx, contract.ProcessFilter{Query: "definitely-not-a-process-xyz"}); e != nil || len(filtered) != 0 {
		t.Fatalf("filtered = %d, %v", len(filtered), e)
	}
	if e := a.ProcessSignal(ctx, 0, "TERM"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("pid 0 = %v", e)
	}
	if e := a.ProcessSignal(ctx, 123, "BOGUS"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad signal = %v", e)
	}
	// A very large PID does not exist.
	if e := a.ProcessSignal(ctx, 999999999, "TERM"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing pid = %v", e)
	}
}

func TestFilesystem(t *testing.T) {
	root := t.TempDir()
	a := New(Options{Root: root})
	ctx := context.Background()

	if e := a.FilesystemWrite(ctx, "/hello.txt", strings.NewReader("hello world"), 0o600); e != nil {
		t.Fatalf("write: %v", e)
	}
	st, err := os.Stat(filepath.Join(root, "hello.txt"))
	if err != nil {
		t.Fatalf("physical file: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", st.Mode().Perm())
	}
	fe, e := a.FilesystemStat(ctx, "/hello.txt")
	if e != nil || fe.Name != "hello.txt" || fe.Size != 11 || fe.Mode != "0600" || fe.Path != "/hello.txt" {
		t.Fatalf("stat = %+v, %v", fe, e)
	}

	// Range read and the zero-length default.
	rc, e := a.FilesystemRead(ctx, "/hello.txt", 6, 5)
	if e != nil {
		t.Fatalf("range read: %v", e)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "world" {
		t.Fatalf("range = %q", got)
	}
	rc, e = a.FilesystemRead(ctx, "/hello.txt", 0, 0)
	if e != nil {
		t.Fatal(e)
	}
	all, _ := io.ReadAll(rc)
	rc.Close()
	if string(all) != "hello world" {
		t.Fatalf("full read = %q", all)
	}
	if _, e := a.FilesystemRead(ctx, "/hello.txt", 0, maxReadLength+1); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("oversize read = %v", e)
	}
	if _, e := a.FilesystemRead(ctx, "/hello.txt", -1, 1); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("negative offset = %v", e)
	}

	// Rewrite with mode 0 preserves mode.
	if e := a.FilesystemWrite(ctx, "/hello.txt", strings.NewReader("x"), 0); e != nil {
		t.Fatal(e)
	}
	st, _ = os.Stat(filepath.Join(root, "hello.txt"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode after rewrite = %o", st.Mode().Perm())
	}

	// List, mkdir, rename, delete.
	if e := a.FilesystemMkdir(ctx, "/dir", 0o750); e != nil {
		t.Fatal(e)
	}
	if e := a.FilesystemWrite(ctx, "/dir/f", strings.NewReader("f"), 0o644); e != nil {
		t.Fatal(e)
	}
	list, e := a.FilesystemList(ctx, "/dir")
	if e != nil || len(list) != 1 || list[0].Name != "f" {
		t.Fatalf("list = %+v, %v", list, e)
	}
	if e := a.FilesystemRename(ctx, "/dir/f", "/dir/g"); e != nil {
		t.Fatal(e)
	}
	if _, e := a.FilesystemStat(ctx, "/dir/f"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("old path = %v", e)
	}
	if e := a.FilesystemDelete(ctx, "/dir", false); e == nil || e.Code != errs.Conflict {
		t.Fatalf("delete non-empty = %v", e)
	}
	if e := a.FilesystemDelete(ctx, "/dir", true); e != nil {
		t.Fatalf("delete recursive = %v", e)
	}

	// Physical path within root is accepted and mapped to the virtual path.
	if fe, e := a.FilesystemStat(ctx, filepath.Join(root, "hello.txt")); e != nil || fe.Path != "/hello.txt" {
		t.Fatalf("physical path stat = %+v, %v", fe, e)
	}

	// Validation and containment.
	for _, p := range []string{"", "relative", "a\x00b"} {
		if _, e := a.FilesystemStat(ctx, p); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("stat(%q) = %v", p, e)
		}
	}
	if _, e := a.FilesystemStat(ctx, "/etc/passwd"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("host /etc/passwd leaked through temp root: %v", e)
	}
	if e := a.FilesystemDelete(ctx, "/", true); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("delete root = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/missing-dir/file", strings.NewReader("x"), 0o644); e == nil || e.Code != errs.NotFound {
		t.Fatalf("write missing parent = %v", e)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(root)
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".nexpanel-write-") {
			t.Fatalf("leftover temp file %s", de.Name())
		}
	}
}

func TestFilesystemSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "file-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dir-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	a := New(Options{Root: root})
	ctx := context.Background()

	if _, e := a.FilesystemRead(ctx, "/file-link", 0, 0); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("read escaping link = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/file-link", strings.NewReader("pwn"), 0o644); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("write through link = %v", e)
	}
	if _, e := a.FilesystemRead(ctx, "/dir-link/secret", 0, 0); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("read through dir link = %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/dir-link/new", strings.NewReader("pwn"), 0o644); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("write into dir link = %v", e)
	}
	if e := a.FilesystemMkdir(ctx, "/dir-link/newdir", 0o755); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("mkdir through dir link = %v", e)
	}
	// Stat reports the symlink; list reports it without following.
	fe, e := a.FilesystemStat(ctx, "/file-link")
	if e != nil || !fe.IsSymlink || fe.Target == "" {
		t.Fatalf("stat link = %+v, %v", fe, e)
	}
	list, e := a.FilesystemList(ctx, "/")
	if e != nil {
		t.Fatal(e)
	}
	seen := false
	for _, item := range list {
		if item.Name == "file-link" && item.IsSymlink {
			seen = true
		}
	}
	if !seen {
		t.Fatal("symlink missing from root listing")
	}
	// Deleting the symlink does not remove the outside target.
	if e := a.FilesystemDelete(ctx, "/file-link", false); e != nil {
		t.Fatal(e)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "secret")); err != nil || string(data) != "secret" {
		t.Fatalf("outside target changed: %q, %v", data, err)
	}
	// Deleting a directory symlink removes only the link.
	if e := a.FilesystemDelete(ctx, "/dir-link", true); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
		t.Fatalf("outside directory changed: %v", err)
	}
}

func TestSchedulerParsing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc", "cron.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	crontab := "SHELL=/bin/sh\n# comment\n0 6 * * * root apt-get update\n15 3 * * * root /usr/sbin/logrotate /etc/logrotate.conf\n"
	if err := os.WriteFile(filepath.Join(root, "etc", "crontab"), []byte(crontab), 0o644); err != nil {
		t.Fatal(err)
	}
	job := "*/5 * * * * app /usr/bin/app --tick\n"
	if err := os.WriteFile(filepath.Join(root, "etc", "cron.d", "app"), []byte(job), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root})
	tasks, e := a.SchedulerList(context.Background())
	if e != nil {
		t.Fatalf("SchedulerList: %v", e)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks = %+v", tasks)
	}
	bySchedule := map[string]contract.ScheduledTask{}
	for _, task := range tasks {
		bySchedule[task.Schedule] = task
		if task.Manager != "cron" || !task.Enabled || task.ID == "" || task.Command == "" {
			t.Errorf("task = %+v", task)
		}
	}
	if task, ok := bySchedule["0 6 * * *"]; !ok || task.Command != "apt-get update" {
		t.Errorf("crontab task = %+v", task)
	}
	if task, ok := bySchedule["*/5 * * * *"]; !ok || task.Command != "/usr/bin/app --tick" {
		t.Errorf("cron.d task = %+v", task)
	}

	// No cron configuration in the root: list is unsupported.
	empty := New(Options{Root: t.TempDir(), ToolDirs: []string{t.TempDir()}})
	if _, e := empty.SchedulerList(context.Background()); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("empty scheduler = %v", e)
	}
	if e := empty.SchedulerApply(context.Background(), contract.ScheduledTask{ID: "x"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("scheduler apply without cron support = %v", e)
	}
	// Disabled tasks simply remove a managed file; removing a missing file is
	// a successful no-op.
	if e := a.SchedulerApply(context.Background(), contract.ScheduledTask{ID: "x"}); e != nil {
		t.Fatalf("scheduler remove = %v", e)
	}
}

func TestUnsupportedMutations(t *testing.T) {
	a := New(Options{Root: t.TempDir(), ToolDirs: []string{t.TempDir()}})
	ctx := context.Background()
	if _, e := a.NetworkApply(ctx, contract.NetworkPlan{Interface: "eth0", MTU: 1500}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("network apply = %v", e)
	}
	if _, e := a.FirewallApply(ctx, contract.FirewallRuleset{}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("firewall apply = %v", e)
	}
	if e := a.SchedulerApply(ctx, contract.ScheduledTask{ID: "x"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("scheduler apply = %v", e)
	}
}

func TestNetworkRead(t *testing.T) {
	a := New(Options{})
	ctx := context.Background()
	ifaces, e := a.NetworkInterfaces(ctx)
	if e != nil {
		t.Fatalf("NetworkInterfaces: %v", e)
	}
	if len(ifaces) == 0 {
		t.Fatal("no interfaces")
	}
	routes, e := a.NetworkRoutes(ctx)
	if e != nil {
		t.Fatalf("NetworkRoutes: %v", e)
	}
	for _, r := range routes {
		if r.Interface == "" || r.Destination == "" {
			t.Errorf("route = %+v", r)
		}
	}
}

func TestServiceControlCommandAllowlist(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "systemctl", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n")
	a := New(Options{ToolDirs: []string{tools}})
	ctx := context.Background()

	if e := a.ServiceControl(ctx, "nginx", "restart"); e != nil {
		t.Fatalf("ServiceControl: %v", e)
	}
	data, err := os.ReadFile(filepath.Join(tools, "systemctl.args"))
	if err != nil {
		t.Fatalf("args file: %v", err)
	}
	if string(data) != "restart\nnginx\n--no-pager\n" {
		t.Fatalf("argv = %q", data)
	}

	// Invalid names and actions never execute the tool.
	if err := os.Remove(filepath.Join(tools, "systemctl.args")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nginx; rm -rf /", "--all", "bad name", "", "a/b"} {
		if e := a.ServiceControl(ctx, name, "start"); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("name %q = %v", name, e)
		}
	}
	if e := a.ServiceControl(ctx, "nginx", "explode"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad action = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "systemctl.args")); !os.IsNotExist(err) {
		t.Fatalf("tool executed for invalid input: %v", err)
	}
}

func TestServiceListWithFakeTools(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "systemctl", "#!/bin/sh\n"+
		"printf 'nginx.service loaded active running A high performance web server\\n'\n"+
		"printf 'ssh.service loaded active running OpenBSD Secure Shell server\\n'\n")
	a := New(Options{ToolDirs: []string{tools}})
	list, e := a.ServiceList(context.Background())
	if e != nil {
		t.Fatalf("ServiceList: %v", e)
	}
	if len(list) != 2 || list[0].Name != "nginx" || list[0].State != "running" || list[0].Manager != "systemd" {
		t.Fatalf("services = %+v", list)
	}

	// Non-zero exit becomes OSOperationFailed with the native code.
	failTools := t.TempDir()
	writeTool(t, failTools, "systemctl", "#!/bin/sh\nexit 3\n")
	b := New(Options{ToolDirs: []string{failTools}})
	if _, e := b.ServiceList(context.Background()); e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("exit code error = %v", e)
	} else if v, ok := e.NativeCode.(int); !ok || v != 3 {
		t.Fatalf("native code = %#v", e.NativeCode)
	}
}

func TestCommandTimeoutAndBounds(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "systemctl", "#!/bin/sh\nexec sleep 5\n")
	a := New(Options{ToolDirs: []string{tools}, CommandTimeout: 100 * time.Millisecond})
	start := time.Now()
	if _, e := a.ServiceList(context.Background()); e == nil || e.Code != errs.TaskTimeout {
		t.Fatalf("timeout error = %v", e)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}

	// Context cancellation maps to TASK_CANCELLED.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := a.ServiceList(ctx); e == nil || e.Code != errs.TaskCancelled {
		t.Fatalf("cancel error = %v", e)
	}

	// boundedBuffer truncates at the limit.
	buf := &boundedBuffer{limit: 5}
	if _, err := buf.Write([]byte("abcdefgh")); err != nil {
		t.Fatal(err)
	}
	if string(buf.buf) != "abcde" || !buf.truncated {
		t.Fatalf("bounded buffer = %q truncated=%v", buf.buf, buf.truncated)
	}
}

func TestMinimalEnvironment(t *testing.T) {
	t.Setenv("NEXPANEL_TEST_SECRET", "do-not-leak")
	t.Setenv("LANG", "C.UTF-8")
	env := minimalEnvironment()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "NEXPANEL_TEST_SECRET") {
		t.Fatal("environment leaked sensitive variable")
	}
	if !strings.HasPrefix(env[0], "PATH=") {
		t.Fatalf("PATH missing: %v", env)
	}
	if !strings.Contains(joined, "LANG=C.UTF-8") {
		t.Fatalf("LANG missing: %v", env)
	}
}

func TestPackageInstallDisabledByDefault(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "apt-get", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n")
	a := New(Options{ToolDirs: []string{tools}})
	if _, e := a.PackageInstall(context.Background(), "nginx"); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("disabled install = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "apt-get.args")); !os.IsNotExist(err) {
		t.Fatalf("apt-get ran while disabled: %v", err)
	}
}

func TestPackageInstallAllowlist(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "apt-get", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n")
	writeTool(t, tools, "dpkg-query", "#!/bin/sh\nprintf 'install ok installed\\t1.2.3\\n'\n")
	a := New(Options{ToolDirs: []string{tools}, AllowPackageInstall: true})
	ctx := context.Background()

	op, e := a.PackageInstall(ctx, "nginx")
	if e != nil || op == "" {
		t.Fatalf("install = %q, %v", op, e)
	}
	data, err := os.ReadFile(filepath.Join(tools, "apt-get.args"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "install\n-y\n--no-install-recommends\nnginx\n" {
		t.Fatalf("apt-get argv = %q", data)
	}
	if err := os.Remove(filepath.Join(tools, "apt-get.args")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nginx; id", "-y", "bad name", ""} {
		if _, e := a.PackageInstall(ctx, name); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("package name %q = %v", name, e)
		}
	}
	if _, err := os.Stat(filepath.Join(tools, "apt-get.args")); !os.IsNotExist(err) {
		t.Fatalf("apt-get executed for invalid name: %v", err)
	}

	info, e := a.PackageQuery(ctx, "nginx")
	if e != nil || info.Status != "installed" || info.Version != "1.2.3" || info.Manager != "apt" {
		t.Fatalf("query = %+v, %v", info, e)
	}

	// apk is also supported now.
	apkTools := t.TempDir()
	writeTool(t, apkTools, "apk", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.args\"\n")
	b := New(Options{ToolDirs: []string{apkTools}, AllowPackageInstall: true})
	if _, e := b.PackageInstall(ctx, "nginx"); e != nil {
		t.Fatalf("apk install = %v", e)
	}
	apkArgs, err := os.ReadFile(filepath.Join(apkTools, "apk.args"))
	if err != nil {
		t.Fatal(err)
	}
	if string(apkArgs) != "add\n--no-cache\nnginx\n" {
		t.Fatalf("apk argv = %q", apkArgs)
	}
}

func TestFirewallStatusWithFakeNft(t *testing.T) {
	tools := t.TempDir()
	writeTool(t, tools, "nft", `#!/bin/sh
cat <<'NFT'
table ip filter {
	chain INPUT {
		type filter hook input priority filter; policy accept;
		meta l4proto tcp ip saddr 74.162.106.25 tcp dport 22 counter packets 0 bytes 0 reject
		meta l4proto udp ip saddr 74.162.106.25 udp dport 53 accept comment "dns"
	}
}
NFT
`)
	a := New(Options{ToolDirs: []string{tools}})
	info, e := a.FirewallStatus(context.Background())
	if e != nil {
		t.Fatalf("FirewallStatus: %v", e)
	}
	if info.Backend != "nftables" || !info.Enabled || len(info.Rules) != 2 {
		t.Fatalf("firewall = %+v", info)
	}
	nftRule, ok := info.Rules[0].(map[string]any)
	if !ok || nftRule["action"] != "reject" || nftRule["protocol"] != "tcp" || nftRule["port"] != "22" || nftRule["source"] != "74.162.106.25" || nftRule["chain"] != "INPUT" {
		t.Fatalf("nft parsed rule = %#v", info.Rules[0])
	}
	if second, ok := info.Rules[1].(map[string]any); !ok || second["action"] != "accept" || second["port"] != "53" || second["comment"] != "dns" {
		t.Fatalf("nft parsed second rule = %#v", info.Rules[1])
	}
	// iptables parsing.
	ipTools := t.TempDir()
	writeTool(t, ipTools, "iptables", `#!/bin/sh
printf '%s\n' '-P INPUT ACCEPT' '-A INPUT -p tcp -s 10.0.0.0/8 --dport 22 -j ACCEPT'
`)
	b := New(Options{ToolDirs: []string{ipTools}})
	info, e = b.FirewallStatus(context.Background())
	if e != nil {
		t.Fatalf("iptables status: %v", e)
	}
	if info.Backend != "iptables" || len(info.Rules) != 2 {
		t.Fatalf("iptables firewall = %+v", info)
	}
	rule, ok := info.Rules[1].(map[string]any)
	if !ok || rule["action"] != "ACCEPT" || rule["port"] != "22" || rule["source"] != "10.0.0.0/8" {
		t.Fatalf("parsed rule = %#v", info.Rules[1])
	}
}

func TestPathMapping(t *testing.T) {
	root := t.TempDir()
	a := New(Options{Root: root})
	for _, tc := range []struct{ in, virtual string }{
		{"/", "/"},
		{"/etc/foo", "/etc/foo"},
		{"/a/../b", "/b"},
		{root + "/x/y", "/x/y"},
	} {
		v, p, e := a.mapPath(tc.in)
		if e != nil {
			t.Errorf("mapPath(%q): %v", tc.in, e)
			continue
		}
		if v != tc.virtual {
			t.Errorf("mapPath(%q) virtual = %q, want %q", tc.in, v, tc.virtual)
		}
		if !a.withinRoot(p) {
			t.Errorf("mapPath(%q) physical %q outside root", tc.in, p)
		}
	}
	if a.withinRoot("/etc/passwd") {
		t.Error("root temp dir should not contain /etc/passwd")
	}
}

// compile-time interface assertion check
var _ contract.Adapter = (*Adapter)(nil)

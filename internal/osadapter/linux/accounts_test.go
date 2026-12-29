//go:build linux

package linux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const testPasswd = `root:x:0:0:root:/root:/bin/bash
alice:x:1000:1000:Alice:/home/alice:/bin/bash
bob:x:1001:2000::/home/bob:/usr/sbin/nologin
svc:x:999:999::/var/lib/svc:/usr/sbin/nologin
this line is malformed
badname:x:abc:1000::/home/bad:/bin/sh
dup:x:1002:1002::/home/dup:/bin/sh
dup:x:1003:1003::/home/dup2:/bin/sh
`

const testGroup = `root:x:0:
wheel:x:10:alice
staff:x:1000:alice,bob,bad name
svcgroup:x:999:svc
other:x:2000:
badgroup:x:abc:
`

const testShadow = `root:*:19000:0:99999:7:::
alice:!:19000:0:99999:7:::
bob:$6$hash:19000:0:99999:7:::
svc:!locked:19000:0:99999:7:::
malformed shadow line
`

func newAccountAdapter(t *testing.T, passwd, group, shadow string, tools ...string) (*Adapter, string, string) {
	t.Helper()
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	if err := os.MkdirAll(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if content == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(etc, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("passwd", passwd)
	write("group", group)
	write("shadow", shadow)
	toolDir := t.TempDir()
	for _, tool := range tools {
		writeFakeAccountTool(t, toolDir, tool)
	}
	return New(Options{Root: root, ToolDirs: []string{toolDir}}), root, toolDir
}

func writeFakeAccountTool(t *testing.T, dir, name string) string {
	t.Helper()
	body := `#!/bin/sh
DIR="${0%/*}"
TOOL="${0##*/}"
printf '%s\n' "$*" >> "$0.log"
env > "$DIR/$TOOL.env"
cat > "$DIR/$TOOL.stdin"
exit 0
`
	return writeTool(t, dir, name, body)
}

func writeFailingAccountTool(t *testing.T, dir, name string, code int) string {
	t.Helper()
	body := fmt.Sprintf(`#!/bin/sh
DIR="${0%%/*}"
TOOL="${0##*/}"
printf '%%s\n' "$*" >> "$0.log"
cat > "$DIR/$TOOL.stdin"
echo 'raw failure output secret' >&2
exit %d
`, code)
	return writeTool(t, dir, name, body)
}

func assertNoAccountToolLogs(t *testing.T, toolDir string) {
	t.Helper()
	entries, err := os.ReadDir(toolDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".log") {
			t.Fatalf("tool ran for rejected input: %s\n%s", entry.Name(), readLog(t, filepath.Join(toolDir, entry.Name())))
		}
	}
}

func TestUsersAndGroupsFromRootFiles(t *testing.T) {
	ctx := context.Background()
	a, _, _ := newAccountAdapter(t, testPasswd, testGroup, testShadow)
	users, e := a.Users(ctx)
	if e != nil {
		t.Fatalf("Users: %v", e)
	}
	wantUsers := []contract.UserInfo{
		{Username: "alice", UID: "1000", GID: "1000", Home: "/home/alice", Shell: "/bin/bash", Groups: []string{"staff", "wheel"}, Disabled: true},
		{Username: "bob", UID: "1001", GID: "2000", Home: "/home/bob", Shell: "/usr/sbin/nologin", Groups: []string{"other", "staff"}},
		{Username: "dup", UID: "1002", GID: "1002", Home: "/home/dup", Shell: "/bin/sh", Groups: []string{}},
		{Username: "root", UID: "0", GID: "0", Home: "/root", Shell: "/bin/bash", Groups: []string{"root"}, System: true, Disabled: true},
		{Username: "svc", UID: "999", GID: "999", Home: "/var/lib/svc", Shell: "/usr/sbin/nologin", Groups: []string{"svcgroup"}, System: true, Disabled: true},
	}
	if !reflect.DeepEqual(users, wantUsers) {
		t.Fatalf("Users =\n%#v\nwant\n%#v", users, wantUsers)
	}
	groups, e := a.Groups(ctx)
	if e != nil {
		t.Fatalf("Groups: %v", e)
	}
	wantGroups := []contract.GroupInfo{
		{Name: "other", GID: "2000", Members: []string{}},
		{Name: "root", GID: "0", Members: []string{}, System: true},
		{Name: "staff", GID: "1000", Members: []string{"alice", "bob"}},
		{Name: "svcgroup", GID: "999", Members: []string{"svc"}, System: true},
		{Name: "wheel", GID: "10", Members: []string{"alice"}, System: true},
	}
	if !reflect.DeepEqual(groups, wantGroups) {
		t.Fatalf("Groups =\n%#v\nwant\n%#v", groups, wantGroups)
	}
}

func TestUsersAndGroupsMissingFiles(t *testing.T) {
	ctx := context.Background()
	empty := New(Options{Root: t.TempDir(), ToolDirs: []string{t.TempDir()}})
	if _, e := empty.Users(ctx); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "passwd") {
		t.Fatalf("Users missing passwd = %v", e)
	}
	if _, e := empty.Groups(ctx); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "group") {
		t.Fatalf("Groups missing group = %v", e)
	}
	rep, e := empty.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{contract.CapUserList, contract.CapGroupList} {
		c := rep.Capabilities[key]
		if c.Supported || c.Reason == "" {
			t.Errorf("%s = %+v, want unsupported with reason", key, c)
		}
	}

	// A missing shadow file leaves accounts enabled.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "passwd"), []byte("alice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "group"), []byte("staff:x:1000:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root, ToolDirs: []string{t.TempDir()}})
	users, e := a.Users(ctx)
	if e != nil {
		t.Fatalf("Users without shadow: %v", e)
	}
	if len(users) != 1 || users[0].Disabled || !reflect.DeepEqual(users[0].Groups, []string{"staff"}) {
		t.Fatalf("Users without shadow = %+v", users)
	}

	// A present passwd without a group file still lists users, without group
	// names; group listing itself is unsupported.
	if err := os.Remove(filepath.Join(root, "etc", "group")); err != nil {
		t.Fatal(err)
	}
	users, e = a.Users(ctx)
	if e != nil {
		t.Fatalf("Users without group file: %v", e)
	}
	if len(users) != 1 || len(users[0].Groups) != 0 {
		t.Fatalf("Users without group file = %+v", users)
	}
	if _, e := a.Groups(ctx); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("Groups without group file = %v", e)
	}
}

func TestAccountCapabilities(t *testing.T) {
	ctx := context.Background()
	passwd := "root:x:0:0:root:/root:/bin/bash\n"
	group := "root:x:0:\n"
	noTools := New(Options{Root: t.TempDir(), ToolDirs: []string{t.TempDir()}})
	// Create account files in the root used by noTools.
	if err := os.MkdirAll(filepath.Join(noTools.root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noTools.root, "etc", "passwd"), []byte(passwd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noTools.root, "etc", "group"), []byte(group), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, e := noTools.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{contract.CapUserList, contract.CapGroupList} {
		if !rep.Capabilities[key].Supported {
			t.Errorf("%s = %+v, want supported", key, rep.Capabilities[key])
		}
	}
	for _, key := range []string{contract.CapUserApply, contract.CapGroupApply} {
		c := rep.Capabilities[key]
		if c.Supported || c.Reason == "" || !strings.Contains(c.Reason, "missing required tools") {
			t.Errorf("%s = %+v, want unsupported with missing-tool reason", key, c)
		}
	}

	tools := t.TempDir()
	for _, tool := range []string{"useradd", "usermod", "userdel", "chpasswd", "gpasswd", "groupadd", "groupdel"} {
		writeFakeAccountTool(t, tools, tool)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "passwd"), []byte(passwd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "group"), []byte(group), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	rep, e = a.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range contract.AllCapabilityKeys() {
		if _, ok := rep.Capabilities[key]; !ok {
			t.Errorf("missing capability key %q", key)
		}
	}
	for _, key := range []string{contract.CapUserList, contract.CapGroupList, contract.CapUserApply, contract.CapGroupApply} {
		if !rep.Capabilities[key].Supported {
			t.Errorf("%s = %+v, want supported", key, rep.Capabilities[key])
		}
	}

	// A single missing tool makes the corresponding apply capability false.
	partial := t.TempDir()
	for _, tool := range []string{"useradd", "usermod", "userdel", "chpasswd"} {
		writeFakeAccountTool(t, partial, tool)
	}
	b := New(Options{Root: root, ToolDirs: []string{partial}})
	rep, e = b.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if c := rep.Capabilities[contract.CapUserApply]; c.Supported || !strings.Contains(c.Reason, "gpasswd") {
		t.Fatalf("user.apply without gpasswd = %+v", c)
	}
	if c := rep.Capabilities[contract.CapGroupApply]; c.Supported || !strings.Contains(c.Reason, "groupadd") {
		t.Fatalf("group.apply without tools = %+v", c)
	}
}

func TestUserApplyCreateUpdateDelete(t *testing.T) {
	ctx := context.Background()
	basePasswd := "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/sh\n"
	baseGroup := "root:x:0:\nstaff:x:1000:\nadmins:x:1001:\n"

	t.Run("create", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "useradd", "chpasswd")
		t.Setenv("NEXPANEL_TEST_SECRET", "do-not-leak")
		change := contract.UserChange{
			Action: "create", Username: "newuser", UID: "2001", GID: "1000",
			Home: "/home/newuser", Shell: "/bin/bash", Groups: []string{"staff", "admins"},
			Password: "S3cret!pass",
		}
		if e := a.UserApply(ctx, change); e != nil {
			t.Fatalf("create: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "useradd.log"))); got != "-m -d /home/newuser -s /bin/bash -u 2001 -g 1000 -G staff,admins newuser" {
			t.Fatalf("useradd argv = %q", got)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "chpasswd.log"))); got != "" {
			t.Fatalf("chpasswd argv = %q, want empty", got)
		}
		stdin, err := os.ReadFile(filepath.Join(toolDir, "chpasswd.stdin"))
		if err != nil {
			t.Fatal(err)
		}
		if string(stdin) != "newuser:S3cret!pass\n" {
			t.Fatalf("chpasswd stdin = %q", stdin)
		}
		envData, err := os.ReadFile(filepath.Join(toolDir, "useradd.env"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(envData), "PATH=") || strings.Contains(string(envData), "NEXPANEL_TEST_SECRET") {
			t.Fatalf("useradd env = %q", envData)
		}
		if strings.Contains(readLog(t, filepath.Join(toolDir, "useradd.log")), "S3cret!pass") {
			t.Fatal("password leaked into useradd argv log")
		}
	})

	t.Run("create system without password", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, "", "", "", "useradd")
		if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "svc", System: true}); e != nil {
			t.Fatalf("create system: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "useradd.log"))); got != "-M -r svc" {
			t.Fatalf("useradd argv = %q", got)
		}
	})

	t.Run("create conflict and duplicate uid", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "useradd")
		if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "alice"}); e == nil || e.Code != errs.Conflict {
			t.Fatalf("duplicate user = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob", UID: "1000"}); e == nil || e.Code != errs.Conflict {
			t.Fatalf("duplicate uid = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob", Groups: []string{"missing"}}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("missing group = %v", e)
		}
		assertNoAccountToolLogs(t, toolDir)
	})

	t.Run("create password preflight", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "useradd")
		e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob", Password: "secret"})
		if e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "chpasswd") {
			t.Fatalf("create without chpasswd = %v", e)
		}
		assertNoAccountToolLogs(t, toolDir)
	})

	t.Run("update", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "usermod")
		change := contract.UserChange{
			Action: "update", Username: "alice", UID: "2002", GID: "1001",
			Home: "/srv/alice", Shell: "/bin/sh",
		}
		if e := a.UserApply(ctx, change); e != nil {
			t.Fatalf("update: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "usermod.log"))); got != "-u 2002 -g 1001 -d /srv/alice -s /bin/sh alice" {
			t.Fatalf("usermod argv = %q", got)
		}
		// Groups-only update is also a valid partial update.
		if e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "alice", Groups: []string{"staff"}}); e != nil {
			t.Fatalf("update groups: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "usermod.log"))), "\n")
		if len(log) != 2 || log[1] != "-G staff alice" {
			t.Fatalf("usermod group argv = %q", log)
		}
	})

	t.Run("update validation and target checks", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd+"toor:x:0:0::/root:/bin/sh\n", baseGroup, "", "usermod")
		if e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "alice"}); e == nil || e.Code != errs.InvalidArgument {
			t.Fatalf("empty update = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "root", Home: "/tmp"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("update root = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "toor", Home: "/tmp"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("update uid 0 account = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "missing", Home: "/tmp"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("update missing = %v", e)
		}
		assertNoAccountToolLogs(t, toolDir)
	})

	t.Run("delete", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "userdel")
		if e := a.UserApply(ctx, contract.UserChange{Action: "delete", Username: "alice"}); e != nil {
			t.Fatalf("delete: %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "delete", Username: "alice", RemoveHome: true}); e != nil {
			t.Fatalf("delete remove home: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "userdel.log"))), "\n")
		if len(log) != 2 || log[0] != "alice" || log[1] != "-r alice" {
			t.Fatalf("userdel argv = %q", log)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "delete", Username: "root"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("delete root = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "delete", Username: "missing"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("delete missing = %v", e)
		}
	})
}

func TestUserApplyPasswordGroupsAndLock(t *testing.T) {
	ctx := context.Background()
	basePasswd := "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/sh\n"
	baseGroup := "root:x:0:\nstaff:x:1000:\nadmins:x:1001:\n"

	t.Run("set_password", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "chpasswd")
		if e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "alice", Password: "N3wSecret"}); e != nil {
			t.Fatalf("set_password: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "chpasswd.log"))); got != "" {
			t.Fatalf("chpasswd argv = %q, want empty", got)
		}
		stdin, err := os.ReadFile(filepath.Join(toolDir, "chpasswd.stdin"))
		if err != nil {
			t.Fatal(err)
		}
		if string(stdin) != "alice:N3wSecret\n" {
			t.Fatalf("chpasswd stdin = %q", stdin)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "root", Password: "x"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("root password = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "alice"}); e == nil || e.Code != errs.InvalidArgument {
			t.Fatalf("empty password = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "missing", Password: "x"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("missing user password = %v", e)
		}
	})

	t.Run("add and remove group", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "usermod", "gpasswd")
		if e := a.UserApply(ctx, contract.UserChange{Action: "add_group", Username: "alice", Groups: []string{"staff", "admins"}}); e != nil {
			t.Fatalf("add_group: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "usermod.log"))); got != "-aG staff,admins alice" {
			t.Fatalf("usermod add_group argv = %q", got)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "remove_group", Username: "alice", Groups: []string{"staff", "admins"}}); e != nil {
			t.Fatalf("remove_group: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "gpasswd.log"))), "\n")
		if len(log) != 2 || log[0] != "-d alice staff" || log[1] != "-d alice admins" {
			t.Fatalf("gpasswd remove_group argv = %q", log)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "add_group", Username: "alice", Groups: []string{"root"}}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("add root group = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "add_group", Username: "root", Groups: []string{"staff"}}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("add group to root = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "remove_group", Username: "alice"}); e == nil || e.Code != errs.InvalidArgument {
			t.Fatalf("empty remove_group = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "remove_group", Username: "alice", Groups: []string{"missing"}}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("missing remove_group = %v", e)
		}
	})

	t.Run("lock unlock", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "usermod")
		if e := a.UserApply(ctx, contract.UserChange{Action: "lock", Username: "alice"}); e != nil {
			t.Fatalf("lock: %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "unlock", Username: "alice"}); e != nil {
			t.Fatalf("unlock: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "usermod.log"))), "\n")
		if len(log) != 2 || log[0] != "-L alice" || log[1] != "-U alice" {
			t.Fatalf("usermod lock argv = %q", log)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "lock", Username: "root"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("lock root = %v", e)
		}
		if e := a.UserApply(ctx, contract.UserChange{Action: "unlock", Username: "missing"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("unlock missing = %v", e)
		}
	})
}

func TestUserApplyValidation(t *testing.T) {
	ctx := context.Background()
	tools := t.TempDir()
	for _, tool := range []string{"useradd", "usermod", "userdel", "chpasswd", "gpasswd"} {
		writeFakeAccountTool(t, tools, tool)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "passwd"), []byte("alice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "group"), []byte("staff:x:1000:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root, ToolDirs: []string{tools}})

	bad := []contract.UserChange{
		{Action: "", Username: "alice"},
		{Action: "bogus", Username: "alice"},
		{Action: "create", Username: ""},
		{Action: "create", Username: "bad name"},
		{Action: "create", Username: "-o"},
		{Action: "create", Username: "a/b"},
		{Action: "create", Username: "x;y"},
		{Action: "create", Username: "bad\nname"},
		{Action: "create", Username: strings.Repeat("a", 65)},
		{Action: "create", Username: "new", UID: "abc"},
		{Action: "create", Username: "new", UID: "-1"},
		{Action: "create", Username: "new", GID: "abc"},
		{Action: "create", Username: "new", GID: "4294967295"},
		{Action: "create", Username: "new", Home: "relative"},
		{Action: "create", Username: "new", Home: "/bad\npath"},
		{Action: "create", Username: "new", Home: "/bad:path"},
		{Action: "create", Username: "new", Shell: "bin/sh"},
		{Action: "create", Username: "new", Groups: []string{""}},
		{Action: "create", Username: "new", Groups: []string{"bad group"}},
		{Action: "create", Username: "new", Password: "bad\npass"},
		{Action: "create", Username: "new", Password: "bad\x01pass"},
		{Action: "create", Username: "new", Password: strings.Repeat("a", maxAccountPasswordLength+1)},
		{Action: "update", Username: "alice"},
		{Action: "update", Username: "alice", Password: "x", Home: "/tmp"},
		{Action: "delete", Username: "alice", Password: "x"},
		{Action: "set_password", Username: "alice"},
		{Action: "set_password", Username: "alice", Password: "bad\npass"},
		{Action: "add_group", Username: "alice"},
		{Action: "add_group", Username: "alice", Groups: []string{"staff", "bad group"}},
		{Action: "remove_group", Username: "alice"},
		{Action: "lock", Username: "bad name"},
		{Action: "unlock", Username: "a/b"},
	}
	for _, change := range bad {
		if e := a.UserApply(ctx, change); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("change %+v = %v, want INVALID_ARGUMENT", change, e)
		}
	}
	// Privileged targets are PermissionDenied.
	privileged := []contract.UserChange{
		{Action: "create", Username: "root"},
		{Action: "create", Username: "new", UID: "0"},
		{Action: "create", Username: "new", GID: "0"},
		{Action: "create", Username: "new", Groups: []string{"root"}},
		{Action: "delete", Username: "root"},
		{Action: "set_password", Username: "root", Password: "x"},
		{Action: "lock", Username: "root"},
		{Action: "unlock", Username: "root"},
	}
	for _, change := range privileged {
		if e := a.UserApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("privileged change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}
	assertNoAccountToolLogs(t, tools)
}

func TestUserApplyMissingToolsAndFailureMapping(t *testing.T) {
	ctx := context.Background()
	basePasswd := "alice:x:1000:1000::/home/alice:/bin/sh\n"
	baseGroup := "staff:x:1000:\n"
	cases := []struct {
		name   string
		change contract.UserChange
		tool   string
	}{
		{"create", contract.UserChange{Action: "create", Username: "new"}, "useradd"},
		{"update", contract.UserChange{Action: "update", Username: "alice", Home: "/tmp"}, "usermod"},
		{"delete", contract.UserChange{Action: "delete", Username: "alice"}, "userdel"},
		{"set_password", contract.UserChange{Action: "set_password", Username: "alice", Password: "x"}, "chpasswd"},
		{"add_group", contract.UserChange{Action: "add_group", Username: "alice", Groups: []string{"staff"}}, "usermod"},
		{"remove_group", contract.UserChange{Action: "remove_group", Username: "alice", Groups: []string{"staff"}}, "gpasswd"},
		{"lock", contract.UserChange{Action: "lock", Username: "alice"}, "usermod"},
		{"unlock", contract.UserChange{Action: "unlock", Username: "alice"}, "usermod"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "")
			e := a.UserApply(ctx, tc.change)
			if e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, tc.tool) {
				t.Fatalf("missing tool = %v, want UNSUPPORTED mentioning %s", e, tc.tool)
			}
			assertNoAccountToolLogs(t, toolDir)
		})
	}

	t.Run("failure mapping", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "")
		writeFailingAccountTool(t, toolDir, "usermod", 7)
		e := a.UserApply(ctx, contract.UserChange{Action: "update", Username: "alice", Home: "/tmp"})
		if e == nil || e.Code != errs.OSOperationFailed {
			t.Fatalf("failing usermod = %v", e)
		}
		if v, ok := e.NativeCode.(int); !ok || v != 7 {
			t.Fatalf("native code = %#v", e.NativeCode)
		}
		if strings.Contains(e.Message, "raw failure") {
			t.Fatalf("raw output leaked: %q", e.Message)
		}
	})

	t.Run("password failure does not leak", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "")
		writeFailingAccountTool(t, toolDir, "chpasswd", 4)
		e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "alice", Password: "TopSecret!99"})
		if e == nil || e.Code != errs.OSOperationFailed {
			t.Fatalf("failing chpasswd = %v", e)
		}
		if strings.Contains(e.Message, "TopSecret!99") || strings.Contains(readLog(t, filepath.Join(toolDir, "chpasswd.log")), "TopSecret!99") {
			t.Fatalf("password leaked: %v / %q", e, readLog(t, filepath.Join(toolDir, "chpasswd.log")))
		}
	})
}

func TestGroupApplyActions(t *testing.T) {
	ctx := context.Background()
	basePasswd := "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/sh\n"
	baseGroup := "root:x:0:\nstaff:x:1000:alice\n"

	t.Run("create", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "groupadd")
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "devs", GID: "3000"}); e != nil {
			t.Fatalf("create group: %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "svcgrp", System: true}); e != nil {
			t.Fatalf("create system group: %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "ops", GID: "4000", System: true}); e != nil {
			t.Fatalf("create gid system group: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "groupadd.log"))), "\n")
		want := []string{"-g 3000 devs", "-r svcgrp", "-g 4000 -r ops"}
		if !reflect.DeepEqual(log, want) {
			t.Fatalf("groupadd argv = %q, want %q", log, want)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "staff"}); e == nil || e.Code != errs.Conflict {
			t.Fatalf("duplicate group = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "other", GID: "1000"}); e == nil || e.Code != errs.Conflict {
			t.Fatalf("duplicate gid = %v", e)
		}
	})

	t.Run("delete", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup+"gidzero:x:0:", "", "groupdel")
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "delete", Name: "staff"}); e != nil {
			t.Fatalf("delete group: %v", e)
		}
		if got := strings.TrimSpace(readLog(t, filepath.Join(toolDir, "groupdel.log"))); got != "staff" {
			t.Fatalf("groupdel argv = %q", got)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "delete", Name: "root"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("delete root group = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "delete", Name: "gidzero"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("delete gid 0 group = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "delete", Name: "missing"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("delete missing group = %v", e)
		}
	})

	t.Run("members", func(t *testing.T) {
		a, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "", "gpasswd")
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "staff", Member: "alice"}); e != nil {
			t.Fatalf("add member: %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "remove_member", Name: "staff", Member: "alice"}); e != nil {
			t.Fatalf("remove member: %v", e)
		}
		log := strings.Split(strings.TrimSpace(readLog(t, filepath.Join(toolDir, "gpasswd.log"))), "\n")
		if len(log) != 2 || log[0] != "-a alice staff" || log[1] != "-d alice staff" {
			t.Fatalf("gpasswd member argv = %q", log)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "root", Member: "alice"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("add member to root group = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "staff", Member: "root"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("add root as member = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "missing", Member: "alice"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("add member missing group = %v", e)
		}
		if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "staff", Member: "missing"}); e == nil || e.Code != errs.NotFound {
			t.Fatalf("add missing member = %v", e)
		}
	})
}

func TestGroupApplyValidationAndTools(t *testing.T) {
	ctx := context.Background()
	basePasswd := "alice:x:1000:1000::/home/alice:/bin/sh\n"
	baseGroup := "staff:x:1000:\n"

	tools := t.TempDir()
	for _, tool := range []string{"groupadd", "groupdel", "gpasswd"} {
		writeFakeAccountTool(t, tools, tool)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "passwd"), []byte(basePasswd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "group"), []byte(baseGroup), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	bad := []contract.GroupChange{
		{Action: "", Name: "staff"},
		{Action: "bogus", Name: "staff"},
		{Action: "create", Name: ""},
		{Action: "create", Name: "bad name"},
		{Action: "create", Name: "-o"},
		{Action: "create", Name: "a/b"},
		{Action: "create", Name: "x;y"},
		{Action: "create", Name: "new", GID: "abc"},
		{Action: "create", Name: "new", GID: "-1"},
		{Action: "create", Name: "new", GID: "4294967295"},
		{Action: "create", Name: "new", Member: "alice"},
		{Action: "add_member", Name: "staff", Member: ""},
		{Action: "add_member", Name: "staff", Member: "bad name"},
		{Action: "remove_member", Name: "staff", Member: "a/b"},
	}
	for _, change := range bad {
		if e := a.GroupApply(ctx, change); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("group change %+v = %v, want INVALID_ARGUMENT", change, e)
		}
	}
	privileged := []contract.GroupChange{
		{Action: "create", Name: "root"},
		{Action: "create", Name: "new", GID: "0"},
		{Action: "delete", Name: "root"},
		{Action: "add_member", Name: "root", Member: "alice"},
		{Action: "remove_member", Name: "root", Member: "alice"},
		{Action: "add_member", Name: "staff", Member: "root"},
	}
	for _, change := range privileged {
		if e := a.GroupApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("privileged group change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}
	assertNoAccountToolLogs(t, tools)

	missingTools := []struct {
		name   string
		change contract.GroupChange
		tool   string
	}{
		{"create", contract.GroupChange{Action: "create", Name: "new"}, "groupadd"},
		{"delete", contract.GroupChange{Action: "delete", Name: "staff"}, "groupdel"},
		{"add_member", contract.GroupChange{Action: "add_member", Name: "staff", Member: "alice"}, "gpasswd"},
		{"remove_member", contract.GroupChange{Action: "remove_member", Name: "staff", Member: "alice"}, "gpasswd"},
	}
	for _, tc := range missingTools {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			empty, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "")
			e := empty.GroupApply(ctx, tc.change)
			if e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, tc.tool) {
				t.Fatalf("missing tool = %v", e)
			}
			assertNoAccountToolLogs(t, toolDir)
		})
	}

	t.Run("failure mapping", func(t *testing.T) {
		empty, _, toolDir := newAccountAdapter(t, basePasswd, baseGroup, "")
		writeFailingAccountTool(t, toolDir, "groupadd", 5)
		e := empty.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "new"})
		if e == nil || e.Code != errs.OSOperationFailed {
			t.Fatalf("failing groupadd = %v", e)
		}
		if v, ok := e.NativeCode.(int); !ok || v != 5 {
			t.Fatalf("native code = %#v", e.NativeCode)
		}
		if strings.Contains(e.Message, "raw failure") {
			t.Fatalf("raw output leaked: %q", e.Message)
		}
	})
}

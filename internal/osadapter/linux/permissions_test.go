//go:build linux

package linux

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func expectedUserName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil && u.Username != "" {
		return u.Username
	}
	return strconv.Itoa(uid)
}

func expectedGroupName(gid int) string {
	if g, err := user.LookupGroupId(strconv.Itoa(gid)); err == nil && g.Name != "" {
		return g.Name
	}
	return strconv.Itoa(gid)
}

func TestFilesystemPermissionsRead(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root})
	perms, e := a.FilesystemPermissions(ctx, "/file.txt")
	if e != nil {
		t.Fatalf("FilesystemPermissions: %v", e)
	}
	if perms.Mode != "0640" {
		t.Fatalf("mode = %q, want 0640", perms.Mode)
	}
	if perms.Owner != expectedUserName(os.Getuid()) {
		t.Fatalf("owner = %q, want %q", perms.Owner, expectedUserName(os.Getuid()))
	}
	if perms.Group != expectedGroupName(os.Getgid()) {
		t.Fatalf("group = %q, want %q", perms.Group, expectedGroupName(os.Getgid()))
	}

	// Root itself is a valid target.
	rootPerms, e := a.FilesystemPermissions(ctx, "/")
	if e != nil {
		t.Fatalf("root permissions: %v", e)
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if rootPerms.Mode != modeString(rootInfo.Mode().Perm()) {
		t.Fatalf("root mode = %q, want %q", rootPerms.Mode, modeString(rootInfo.Mode().Perm()))
	}

	// A final symlink is reported with Lstat semantics, not followed.
	linkPath := filepath.Join(root, "file-link")
	if err := os.Symlink(target, linkPath); err == nil {
		linkInfo, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatal(err)
		}
		linkPerms, e := a.FilesystemPermissions(ctx, "/file-link")
		if e != nil {
			t.Fatalf("symlink permissions: %v", e)
		}
		if linkPerms.Mode != modeString(linkInfo.Mode().Perm()) {
			t.Fatalf("symlink mode = %q, want Lstat mode %q", linkPerms.Mode, modeString(linkInfo.Mode().Perm()))
		}
	} else {
		t.Logf("symlink creation skipped: %v", err)
	}

	// A symlinked parent escaping Root is refused.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, e := a.FilesystemPermissions(ctx, "/escape/secret"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping path = %v", e)
	}
	if _, e := a.FilesystemPermissions(ctx, "/missing"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path = %v", e)
	}
	if _, e := a.FilesystemPermissions(ctx, "relative"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("relative path = %v", e)
	}
	if got := userNameForID(4000000000); got != "4000000000" {
		t.Fatalf("numeric user fallback = %q", got)
	}
	if got := groupNameForID(4000000000); got != "4000000000" {
		t.Fatalf("numeric group fallback = %q", got)
	}
}

func TestFilesystemSetPermissions(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Root: root})
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Mode: "0640"}); e != nil {
		t.Fatalf("set mode 0640: %v", e)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode after 0640 = %v, %v", info.Mode().Perm(), err)
	}
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Mode: "640"}); e != nil {
		t.Fatalf("set mode 640: %v", e)
	}
	perms, e := a.FilesystemPermissions(ctx, "/file.txt")
	if e != nil || perms.Mode != "0640" {
		t.Fatalf("round trip = %+v, %v", perms, e)
	}

	// Invalid modes and empty updates never change the file.
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty update = %v", e)
	}
	for _, mode := range []string{"0648", "abc", "07777", "4755", "0o644", "rwxr-xr-x", "888", "77777", "-rwx", "07"} {
		if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Mode: mode}); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("mode %q = %v, want INVALID_ARGUMENT", mode, e)
		}
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode changed by invalid updates = %v, %v", info.Mode().Perm(), err)
	}

	// Owner/group can be set by account name or numeric ID. Using the current
	// user/group keeps the test runnable without root.
	owner := expectedUserName(os.Getuid())
	group := expectedGroupName(os.Getgid())
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Owner: owner, Group: group}); e != nil {
		t.Fatalf("set current owner/group: %v", e)
	}
	perms, e = a.FilesystemPermissions(ctx, "/file.txt")
	if e != nil || perms.Owner != owner || perms.Group != group || perms.Mode != "0640" {
		t.Fatalf("after owner/group update = %+v, %v", perms, e)
	}
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Owner: strconv.Itoa(os.Getuid()), Group: strconv.Itoa(os.Getgid())}); e != nil {
		t.Fatalf("set numeric current owner/group: %v", e)
	}
	if e := a.FilesystemSetPermissions(ctx, "/file.txt", contract.FilePermissions{Mode: "0600"}); e != nil {
		t.Fatalf("partial mode update: %v", e)
	}
	perms, e = a.FilesystemPermissions(ctx, "/file.txt")
	if e != nil || perms.Owner != owner || perms.Group != group || perms.Mode != "0600" {
		t.Fatalf("partial update changed owner/group = %+v, %v", perms, e)
	}

	// Unknown accounts and unsafe names are rejected before touching the file.
	for _, bad := range []contract.FilePermissions{
		{Owner: "definitely-not-a-user-nexpanel"},
		{Owner: "-1"},
		{Owner: "bad name"},
		{Owner: "root;id"},
		{Group: "definitely-not-a-group-nexpanel"},
		{Group: "-1"},
		{Group: "bad/group"},
	} {
		if e := a.FilesystemSetPermissions(ctx, "/file.txt", bad); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("owner/group %+v = %v, want INVALID_ARGUMENT", bad, e)
		}
	}
	if e := a.FilesystemSetPermissions(ctx, "/missing", contract.FilePermissions{Mode: "0644"}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path = %v", e)
	}

	// A final symlink is refused and its target is untouched.
	linkPath := filepath.Join(root, "file-link")
	if err := os.Symlink(target, linkPath); err == nil {
		if e := a.FilesystemSetPermissions(ctx, "/file-link", contract.FilePermissions{Mode: "0777"}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("set through symlink = %v", e)
		}
		if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("symlink target mode changed = %v, %v", info.Mode().Perm(), err)
		}
	} else {
		t.Logf("symlink creation skipped: %v", err)
	}

	// A symlinked parent escaping Root is refused.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if e := a.FilesystemSetPermissions(ctx, "/escape/secret", contract.FilePermissions{Mode: "0777"}); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping set = %v", e)
	}
	if info, err := os.Stat(filepath.Join(outside, "secret")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("outside file mode changed = %v, %v", info.Mode().Perm(), err)
	}
}

func TestFilesystemACLCapabilities(t *testing.T) {
	ctx := context.Background()
	empty := New(Options{ToolDirs: []string{t.TempDir()}, Root: t.TempDir()})
	rep, e := empty.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !rep.Capabilities[contract.CapFilesystemPermissionsRead].Supported ||
		!rep.Capabilities[contract.CapFilesystemPermissionsWrite].Supported {
		t.Fatalf("permission capabilities = %+v", rep.Capabilities)
	}
	for _, key := range []string{contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite} {
		c := rep.Capabilities[key]
		if c.Supported || c.Reason == "" {
			t.Errorf("%s = %+v, want unsupported with reason", key, c)
		}
	}
	if !strings.Contains(rep.Capabilities[contract.CapFilesystemACLRead].Reason, "getfacl") ||
		!strings.Contains(rep.Capabilities[contract.CapFilesystemACLWrite].Reason, "setfacl") {
		t.Fatalf("ACL reasons = %+v", rep.Capabilities)
	}

	getfaclOnly := t.TempDir()
	writeTool(t, getfaclOnly, "getfacl", "#!/bin/sh\nexit 0\n")
	a := New(Options{ToolDirs: []string{getfaclOnly}, Root: t.TempDir()})
	rep, e = a.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !rep.Capabilities[contract.CapFilesystemACLRead].Supported {
		t.Fatalf("acl.read with getfacl = %+v", rep.Capabilities[contract.CapFilesystemACLRead])
	}
	if c := rep.Capabilities[contract.CapFilesystemACLWrite]; c.Supported || !strings.Contains(c.Reason, "setfacl") {
		t.Fatalf("acl.write with getfacl only = %+v", c)
	}

	both := t.TempDir()
	writeTool(t, both, "getfacl", "#!/bin/sh\nexit 0\n")
	writeTool(t, both, "setfacl", "#!/bin/sh\nexit 0\n")
	b := New(Options{ToolDirs: []string{both}, Root: t.TempDir()})
	rep, e = b.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite} {
		if !rep.Capabilities[key].Supported {
			t.Errorf("%s with both tools = %+v", key, rep.Capabilities[key])
		}
	}
	for _, key := range contract.AllCapabilityKeys() {
		if _, ok := rep.Capabilities[key]; !ok {
			t.Errorf("missing capability key %q", key)
		}
	}
}

func TestParseGetfacl(t *testing.T) {
	output := `# file: /tmp/example
# owner: root
# group: root
user::rwx
user:alice:r-x	#effective:r-x
group::r--
group:staff:r-x
mask::r-x
other::---
default:user::rwx
default:user:bob:rwx
user:bad:rwz
not a valid line
`
	entries := parseGetfacl([]byte(output))
	want := []contract.ACLEntry{
		{Principal: "u", Type: "allow", Permissions: "rwx"},
		{Principal: "u:alice", Type: "allow", Permissions: "r-x"},
		{Principal: "g", Type: "allow", Permissions: "r--"},
		{Principal: "g:staff", Type: "allow", Permissions: "r-x"},
		{Principal: "m", Type: "allow", Permissions: "r-x"},
		{Principal: "o", Type: "allow", Permissions: "---"},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %+v, want %+v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, entries[i], want[i])
		}
	}
}

const fakeGetfaclReadScript = `#!/bin/sh
LOG="${0%/*}/acl.log"
printf 'getfacl %s\n' "$*" >> "$LOG"
printf '%s\n' \
'# file: /ignored' \
'user::rwx' \
'user:alice:r-x #effective:r-x' \
'group::r--' \
'group:staff:r-x' \
'mask::r-x' \
'other::---' \
'default:user::rwx' \
'default:user:bob:rwx'
`

func TestFilesystemACLRead(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "getfacl", fakeGetfaclReadScript)
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	entries, e := a.FilesystemACLRead(ctx, "/file.txt")
	if e != nil {
		t.Fatalf("FilesystemACLRead: %v", e)
	}
	if len(entries) != 6 {
		t.Fatalf("entries = %+v", entries)
	}
	want := []contract.ACLEntry{
		{Principal: "u", Type: "allow", Permissions: "rwx"},
		{Principal: "u:alice", Type: "allow", Permissions: "r-x"},
		{Principal: "g", Type: "allow", Permissions: "r--"},
		{Principal: "g:staff", Type: "allow", Permissions: "r-x"},
		{Principal: "m", Type: "allow", Permissions: "r-x"},
		{Principal: "o", Type: "allow", Permissions: "---"},
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, entries[i], want[i])
		}
	}
	log := readLog(t, filepath.Join(tools, "acl.log"))
	wantCall := "getfacl -p --absolute-names " + a.hostPath("/file.txt") + "\n"
	if log != wantCall {
		t.Fatalf("getfacl log = %q, want %q", log, wantCall)
	}

	// Missing getfacl is UNSUPPORTED with a clear reason.
	missingTool := New(Options{Root: root, ToolDirs: []string{t.TempDir()}})
	if _, e := missingTool.FilesystemACLRead(ctx, "/file.txt"); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "getfacl") {
		t.Fatalf("missing getfacl = %v", e)
	}
	// Missing path never runs the tool.
	if err := os.Remove(filepath.Join(tools, "acl.log")); err != nil {
		t.Fatal(err)
	}
	if _, e := a.FilesystemACLRead(ctx, "/missing"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "acl.log")); !os.IsNotExist(err) {
		t.Fatalf("getfacl ran for missing path: %v", err)
	}

	// Escaping parent symlink is refused before running the tool.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, e := a.FilesystemACLRead(ctx, "/escape/secret"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping ACL read = %v", e)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "final-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, e := a.FilesystemACLRead(ctx, "/final-link"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping final symlink ACL read = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "acl.log")); !os.IsNotExist(err) {
		t.Fatalf("getfacl ran for escaping path: %v", err)
	}

	// A failing getfacl surfaces a structured error, not raw output.
	failTools := t.TempDir()
	writeTool(t, failTools, "getfacl", "#!/bin/sh\necho 'secret raw output' >&2\nexit 3\n")
	failing := New(Options{Root: root, ToolDirs: []string{failTools}})
	if _, e := failing.FilesystemACLRead(ctx, "/file.txt"); e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("failing getfacl = %v", e)
	} else {
		if v, ok := e.NativeCode.(int); !ok || v != 3 {
			t.Fatalf("native code = %#v", e.NativeCode)
		}
		if strings.Contains(e.Message, "secret raw output") {
			t.Fatalf("raw output leaked into error: %q", e.Message)
		}
	}
}

func fakeGetfaclSnapshotScript() string {
	return `#!/bin/sh
LOG="${0%/*}/acl.log"
printf 'getfacl %s\n' "$*" >> "$LOG"
printf '%s\n' \
'user::rw-' \
'user:old:r--' \
'group::r--' \
'mask::r--' \
'other::r--'
`
}

func TestFilesystemACLWrite(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "getfacl", fakeGetfaclSnapshotScript())
	writeTool(t, tools, "setfacl", "#!/bin/sh\nLOG=\"${0%/*}/acl.log\"\nprintf 'setfacl %s\\n' \"$*\" >> \"$LOG\"\nexit 0\n")
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	entries := []contract.ACLEntry{
		{Principal: "u", Type: "allow", Permissions: "rw-"},
		{Principal: "u:alice", Permissions: "rwx"},
		{Principal: "g:staff", Type: "allow", Permissions: "r-x"},
		{Principal: "m", Type: "allow", Permissions: "rwx"},
		{Principal: "o", Type: "allow", Permissions: "---"},
	}
	if e := a.FilesystemACLWrite(ctx, "/file.txt", entries); e != nil {
		t.Fatalf("FilesystemACLWrite: %v", e)
	}
	wantLines := []string{
		"getfacl -p --absolute-names " + a.hostPath("/file.txt"),
		"setfacl -b " + a.hostPath("/file.txt"),
		"setfacl -m u::rw- " + a.hostPath("/file.txt"),
		"setfacl -m u:alice:rwx " + a.hostPath("/file.txt"),
		"setfacl -m g:staff:r-x " + a.hostPath("/file.txt"),
		"setfacl -m m::rwx " + a.hostPath("/file.txt"),
		"setfacl -m o::--- " + a.hostPath("/file.txt"),
	}
	log := strings.TrimSpace(readLog(t, filepath.Join(tools, "acl.log")))
	if log != strings.Join(wantLines, "\n") {
		t.Fatalf("ACL write log:\n%s\nwant:\n%s", log, strings.Join(wantLines, "\n"))
	}
}

func TestFilesystemACLWriteClear(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "getfacl", fakeGetfaclSnapshotScript())
	writeTool(t, tools, "setfacl", "#!/bin/sh\nLOG=\"${0%/*}/acl.log\"\nprintf 'setfacl %s\\n' \"$*\" >> \"$LOG\"\n")
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	if e := a.FilesystemACLWrite(ctx, "/file.txt", nil); e != nil {
		t.Fatalf("clear ACL: %v", e)
	}
	want := "getfacl -p --absolute-names " + a.hostPath("/file.txt") + "\n" +
		"setfacl -b " + a.hostPath("/file.txt") + "\n"
	if log := readLog(t, filepath.Join(tools, "acl.log")); log != want {
		t.Fatalf("clear ACL log = %q, want %q", log, want)
	}
}

func TestFilesystemACLWriteWithoutGetfacl(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "setfacl", "#!/bin/sh\nLOG=\"${0%/*}/acl.log\"\nprintf 'setfacl %s\\n' \"$*\" >> \"$LOG\"\n")
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	entries := []contract.ACLEntry{{Principal: "u:alice", Type: "allow", Permissions: "rwx"}}
	if e := a.FilesystemACLWrite(ctx, "/file.txt", entries); e != nil {
		t.Fatalf("ACL write without getfacl: %v", e)
	}
	want := "setfacl -b " + a.hostPath("/file.txt") + "\n" +
		"setfacl -m u:alice:rwx " + a.hostPath("/file.txt") + "\n"
	if log := readLog(t, filepath.Join(tools, "acl.log")); log != want {
		t.Fatalf("log = %q, want %q", log, want)
	}
}

func TestFilesystemACLWriteValidation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "getfacl", fakeGetfaclSnapshotScript())
	writeTool(t, tools, "setfacl", "#!/bin/sh\nLOG=\"${0%/*}/acl.log\"\nprintf 'setfacl %s\\n' \"$*\" >> \"$LOG\"\n")
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	badEntries := [][]contract.ACLEntry{
		{{Principal: "", Permissions: "rwx"}},
		{{Principal: "u:", Permissions: "rwx"}},
		{{Principal: "u:bad name", Permissions: "rwx"}},
		{{Principal: "u:alice;rm", Permissions: "rwx"}},
		{{Principal: "g:x/y", Permissions: "rwx"}},
		{{Principal: "x:foo", Permissions: "rwx"}},
		{{Principal: "m:x", Permissions: "rwx"}},
		{{Principal: "o:x", Permissions: "rwx"}},
		{{Principal: "U:alice", Permissions: "rwx"}},
		{{Principal: "u:" + strings.Repeat("a", 65), Permissions: "rwx"}},
		{{Principal: "u:alice\n", Permissions: "rwx"}},
		{{Principal: "u:alice", Type: "deny", Permissions: "rwx"}},
		{{Principal: "u:alice", Type: "block", Permissions: "rwx"}},
		{{Principal: "u:alice", Permissions: ""}},
		{{Principal: "u:alice", Permissions: "rw"}},
		{{Principal: "u:alice", Permissions: "rwxq"}},
		{{Principal: "u:alice", Permissions: "rw-;"}},
		{{Principal: "u:alice", Permissions: "Rwx"}},
		{{Principal: "u:alice", Permissions: "rwx "}},
	}
	for _, entries := range badEntries {
		if e := a.FilesystemACLWrite(ctx, "/file.txt", entries); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("entries %+v = %v, want INVALID_ARGUMENT", entries, e)
		}
	}
	many := make([]contract.ACLEntry, maxACLEntries+1)
	for i := range many {
		many[i] = contract.ACLEntry{Principal: "u:alice", Type: "allow", Permissions: "rwx"}
	}
	if e := a.FilesystemACLWrite(ctx, "/file.txt", many); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("too many entries = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "acl.log")); !os.IsNotExist(err) {
		t.Fatalf("ACL tools ran for invalid entries: %v", err)
	}

	// Missing setfacl is UNSUPPORTED.
	onlyGetfacl := t.TempDir()
	writeTool(t, onlyGetfacl, "getfacl", fakeGetfaclSnapshotScript())
	noSetfacl := New(Options{Root: root, ToolDirs: []string{onlyGetfacl}})
	if e := noSetfacl.FilesystemACLWrite(ctx, "/file.txt", []contract.ACLEntry{{Principal: "u:alice", Permissions: "rwx"}}); e == nil || e.Code != errs.Unsupported || !strings.Contains(e.Message, "setfacl") {
		t.Fatalf("missing setfacl = %v", e)
	}

	// Missing path, escaping path and symlink are refused before tools run.
	if e := a.FilesystemACLWrite(ctx, "/missing", []contract.ACLEntry{{Principal: "u:alice", Permissions: "rwx"}}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path = %v", e)
	}
	linkPath := filepath.Join(root, "file-link")
	if err := os.Symlink(target, linkPath); err == nil {
		if e := a.FilesystemACLWrite(ctx, "/file-link", []contract.ACLEntry{{Principal: "u:alice", Permissions: "rwx"}}); e == nil || e.Code != errs.PermissionDenied {
			t.Fatalf("symlink ACL write = %v", e)
		}
	} else {
		t.Logf("symlink creation skipped: %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if e := a.FilesystemACLWrite(ctx, "/escape/secret", []contract.ACLEntry{{Principal: "u:alice", Permissions: "rwx"}}); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("escaping ACL write = %v", e)
	}
	if _, err := os.Stat(filepath.Join(tools, "acl.log")); !os.IsNotExist(err) {
		t.Fatalf("ACL tools ran for rejected paths: %v", err)
	}
}

func TestFilesystemACLWriteFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "file.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	writeTool(t, tools, "getfacl", fakeGetfaclSnapshotScript())
	writeTool(t, tools, "setfacl", `#!/bin/sh
LOG="${0%/*}/acl.log"
printf 'setfacl %s\n' "$*" >> "$LOG"
case "$*" in
  *"g:staff:r-x"*) echo 'setfacl: operation failed' >&2; exit 9 ;;
  *) exit 0 ;;
esac
`)
	a := New(Options{Root: root, ToolDirs: []string{tools}})
	entries := []contract.ACLEntry{
		{Principal: "u:alice", Type: "allow", Permissions: "rwx"},
		{Principal: "g:staff", Type: "allow", Permissions: "r-x"},
	}
	e := a.FilesystemACLWrite(ctx, "/file.txt", entries)
	if e == nil || e.Code != errs.OSOperationFailed {
		t.Fatalf("failing ACL write = %v", e)
	}
	if v, ok := e.NativeCode.(int); !ok || v != 9 {
		t.Fatalf("native code = %#v", e.NativeCode)
	}
	if strings.Contains(e.Message, "operation failed") {
		t.Fatalf("raw output leaked into error: %q", e.Message)
	}
	path := a.hostPath("/file.txt")
	wantLines := []string{
		"getfacl -p --absolute-names " + path,
		"setfacl -b " + path,
		"setfacl -m u:alice:rwx " + path,
		"setfacl -m g:staff:r-x " + path,
		"setfacl -b " + path,
		"setfacl -m u::rw- " + path,
		"setfacl -m u:old:r-- " + path,
		"setfacl -m g::r-- " + path,
		"setfacl -m m::r-- " + path,
		"setfacl -m o::r-- " + path,
	}
	log := strings.TrimSpace(readLog(t, filepath.Join(tools, "acl.log")))
	if log != strings.Join(wantLines, "\n") {
		t.Fatalf("failure rollback log:\n%s\nwant:\n%s", log, strings.Join(wantLines, "\n"))
	}
}

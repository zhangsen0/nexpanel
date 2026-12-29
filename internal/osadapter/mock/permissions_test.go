package mock

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func newPermissionTestFile(t *testing.T, profile string) *Adapter {
	t.Helper()
	a := newTestAdapter(t, profile, Options{})
	ctx := context.Background()
	if e := a.FilesystemMkdir(ctx, "/etc", 0o755); e != nil {
		t.Fatalf("mkdir /etc: %v", e)
	}
	if e := a.FilesystemWrite(ctx, "/etc/app.conf", strings.NewReader("x = 1\n"), 0o640); e != nil {
		t.Fatalf("write /etc/app.conf: %v", e)
	}
	return a
}

func TestMockCapabilitiesIncludePermissionsAndACL(t *testing.T) {
	keys := []string{
		contract.CapFilesystemPermissionsRead, contract.CapFilesystemPermissionsWrite,
		contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite,
	}
	for _, profile := range []string{"linux-debian", "windows"} {
		a := newTestAdapter(t, profile, Options{})
		rep, e := a.Capabilities(context.Background())
		if e != nil {
			t.Fatalf("%s capabilities: %v", profile, e)
		}
		for _, key := range keys {
			if !rep.Capabilities[key].Supported {
				t.Errorf("%s: %s should be supported: %+v", profile, key, rep.Capabilities[key])
			}
		}
	}
}

func TestMockPermissions(t *testing.T) {
	a := newPermissionTestFile(t, "linux-debian")
	ctx := context.Background()

	perms, e := a.FilesystemPermissions(ctx, "/etc/app.conf")
	if e != nil {
		t.Fatalf("read permissions: %v", e)
	}
	if perms.Mode != "0640" || perms.Owner != "root" || perms.Group != "root" {
		t.Fatalf("default permissions = %+v, want 0640 root:root", perms)
	}

	// Full update.
	if e := a.FilesystemSetPermissions(ctx, "/etc/app.conf", contract.FilePermissions{
		Mode: "0600", Owner: "app", Group: "www-data",
	}); e != nil {
		t.Fatalf("set permissions: %v", e)
	}
	perms, e = a.FilesystemPermissions(ctx, "/etc/app.conf")
	if e != nil {
		t.Fatalf("read updated permissions: %v", e)
	}
	if perms.Mode != "0600" || perms.Owner != "app" || perms.Group != "www-data" {
		t.Fatalf("updated permissions = %+v", perms)
	}

	// Partial update preserves unspecified fields and normalizes short octal.
	if e := a.FilesystemSetPermissions(ctx, "/etc/app.conf", contract.FilePermissions{Mode: "644"}); e != nil {
		t.Fatalf("partial permissions: %v", e)
	}
	perms, _ = a.FilesystemPermissions(ctx, "/etc/app.conf")
	if perms.Mode != "0644" || perms.Owner != "app" || perms.Group != "www-data" {
		t.Fatalf("partial update = %+v, want 0644 app:www-data", perms)
	}

	// Unknown paths and invalid values.
	if _, e := a.FilesystemPermissions(ctx, "/etc/missing"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path read = %v, want NOT_FOUND", e)
	}
	if e := a.FilesystemSetPermissions(ctx, "/etc/missing", contract.FilePermissions{Mode: "0600"}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing path write = %v, want NOT_FOUND", e)
	}
	for _, perms := range []contract.FilePermissions{
		{},
		{Mode: "999"},
		{Mode: "rwx"},
		{Mode: "00000"},
		{Mode: "1777"},
		{Owner: "bad:name"},
		{Group: "bad/group"},
	} {
		if e := a.FilesystemSetPermissions(ctx, "/etc/app.conf", perms); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("invalid permissions %+v = %v, want INVALID_ARGUMENT", perms, e)
		}
	}
}

func TestMockACL(t *testing.T) {
	a := newPermissionTestFile(t, "linux-debian")
	ctx := context.Background()

	// Default ACL is derived from the effective mode.
	acl, e := a.FilesystemACLRead(ctx, "/etc/app.conf")
	if e != nil {
		t.Fatalf("default acl: %v", e)
	}
	wantDefault := []contract.ACLEntry{
		{Principal: "u", Type: "allow", Permissions: "rw-"},
		{Principal: "g", Type: "allow", Permissions: "r--"},
		{Principal: "o", Type: "allow", Permissions: "---"},
	}
	if !reflect.DeepEqual(acl, wantDefault) {
		t.Fatalf("default acl = %+v, want %+v", acl, wantDefault)
	}

	entries := []contract.ACLEntry{
		{Principal: "u:alice", Type: "allow", Permissions: "rwx"},
		{Principal: "g:devs", Type: "allow", Permissions: "r-x"},
		{Principal: "m", Type: "allow", Permissions: "rwx"},
		{Principal: "o", Type: "allow", Permissions: "r--", Inherited: true},
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", entries); e != nil {
		t.Fatalf("acl write: %v", e)
	}
	got, e := a.FilesystemACLRead(ctx, "/etc/app.conf")
	if e != nil {
		t.Fatalf("acl read: %v", e)
	}
	if !reflect.DeepEqual(got, entries) {
		t.Fatalf("acl round trip = %+v, want %+v", got, entries)
	}

	// Invalid entries are rejected without replacing the stored ACL.
	bad := [][]contract.ACLEntry{
		{{Principal: "", Permissions: "rwx"}},
		{{Principal: "x:alice", Permissions: "rwx"}},
		{{Principal: "u:", Permissions: "rwx"}},
		{{Principal: "u:alice", Type: "deny", Permissions: "rwx"}},
		{{Principal: "u:alice", Type: "maybe", Permissions: "rwx"}},
		{{Principal: "u:alice", Permissions: ""}},
		{{Principal: "u:alice", Permissions: "zwz"}},
		{{Principal: "u:alice", Permissions: "rrr"}},
		{{Principal: "u:alice", Permissions: "rw"}},
	}
	for _, badEntries := range bad {
		if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", badEntries); e == nil || e.Code != errs.InvalidArgument {
			t.Errorf("bad acl %+v = %v, want INVALID_ARGUMENT", badEntries, e)
		}
	}
	got, _ = a.FilesystemACLRead(ctx, "/etc/app.conf")
	if !reflect.DeepEqual(got, entries) {
		t.Fatalf("failed writes changed acl: %+v", got)
	}
	tooMany := make([]contract.ACLEntry, maxMockACLEntries+1)
	for i := range tooMany {
		tooMany[i] = contract.ACLEntry{Principal: "u", Type: "allow", Permissions: "rwx"}
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", tooMany); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("too many acl entries = %v, want INVALID_ARGUMENT", e)
	}

	// Empty write clears explicit entries.
	if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", nil); e != nil {
		t.Fatalf("clear acl: %v", e)
	}
	got, _ = a.FilesystemACLRead(ctx, "/etc/app.conf")
	if len(got) != 0 {
		t.Fatalf("acl after clear = %+v, want empty", got)
	}

	// Unknown paths.
	if _, e := a.FilesystemACLRead(ctx, "/etc/missing"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing acl read = %v, want NOT_FOUND", e)
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/missing", entries); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing acl write = %v, want NOT_FOUND", e)
	}

	// Fault injection uses the new capability keys.
	a.SetFault(contract.CapFilesystemACLRead, &errs.Error{Code: errs.PermissionDenied, Message: "denied"})
	if _, e := a.FilesystemACLRead(ctx, "/etc/app.conf"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("faulted acl read = %v, want PERMISSION_DENIED", e)
	}
	a.SetFault(contract.CapFilesystemACLRead, nil)
}

func TestMockPermissionSymlinks(t *testing.T) {
	a := newPermissionTestFile(t, "linux-debian")
	ctx := context.Background()
	linkPath := filepath.Join(a.DataDir(), "etc", "link")
	if err := os.Symlink("app.conf", linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	// Permission reads follow lstat semantics and report the link itself.
	entry, e := a.FilesystemStat(ctx, "/etc/link")
	if e != nil {
		t.Fatalf("stat link: %v", e)
	}
	perms, e := a.FilesystemPermissions(ctx, "/etc/link")
	if e != nil {
		t.Fatalf("permissions link: %v", e)
	}
	if perms.Mode != entry.Mode {
		t.Fatalf("link mode = %q, want %q", perms.Mode, entry.Mode)
	}
	if e := a.FilesystemSetPermissions(ctx, "/etc/link", contract.FilePermissions{Mode: "0600"}); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("set permissions on symlink = %v, want PERMISSION_DENIED", e)
	}

	// ACL reads follow an in-root symlink, while ACL writes refuse it.
	acl, e := a.FilesystemACLRead(ctx, "/etc/link")
	if e != nil || len(acl) != 3 {
		t.Fatalf("acl through symlink = %+v, %v", acl, e)
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/link", []contract.ACLEntry{
		{Principal: "u:alice", Type: "allow", Permissions: "rwx"},
	}); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("acl write on symlink = %v, want PERMISSION_DENIED", e)
	}
}

func TestMockWindowsACL(t *testing.T) {
	a := newPermissionTestFile(t, "windows")
	ctx := context.Background()

	acl, e := a.FilesystemACLRead(ctx, "/etc/app.conf")
	if e != nil {
		t.Fatalf("default windows acl: %v", e)
	}
	wantDefault := []contract.ACLEntry{
		{Principal: "Administrator", Type: "allow", Permissions: "F"},
		{Principal: "Administrators", Type: "allow", Permissions: "RX"},
	}
	if !reflect.DeepEqual(acl, wantDefault) {
		t.Fatalf("default windows acl = %+v, want %+v", acl, wantDefault)
	}

	entries := []contract.ACLEntry{
		{Principal: "BUILTIN\\Administrators", Type: "allow", Permissions: "F"},
		{Principal: "BUILTIN\\Users", Type: "allow", Permissions: "RX", Inherited: true},
		{Principal: "DOMAIN\\mallory", Type: "deny", Permissions: "W"},
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", entries); e != nil {
		t.Fatalf("windows acl write: %v", e)
	}
	got, _ := a.FilesystemACLRead(ctx, "/etc/app.conf")
	if !reflect.DeepEqual(got, entries) {
		t.Fatalf("windows acl round trip = %+v, want %+v", got, entries)
	}
	if e := a.FilesystemACLWrite(ctx, "/etc/app.conf", []contract.ACLEntry{
		{Principal: "BUILTIN\\Users", Type: "allow", Permissions: "ZZ"},
	}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("bad windows permissions = %v, want INVALID_ARGUMENT", e)
	}
}

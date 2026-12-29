package mock

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func mockFindUser(t *testing.T, users []contract.UserInfo, name string) contract.UserInfo {
	t.Helper()
	for _, user := range users {
		if user.Username == name {
			return user
		}
	}
	t.Fatalf("user %q missing from %+v", name, users)
	return contract.UserInfo{}
}

func mockFindGroup(t *testing.T, groups []contract.GroupInfo, name string) contract.GroupInfo {
	t.Helper()
	for _, group := range groups {
		if group.Name == name {
			return group
		}
	}
	t.Fatalf("group %q missing from %+v", name, groups)
	return contract.GroupInfo{}
}

func TestMockAccountCapabilities(t *testing.T) {
	keys := []string{
		contract.CapUserList, contract.CapUserApply,
		contract.CapGroupList, contract.CapGroupApply,
	}
	for _, profile := range []string{"linux-debian", "windows"} {
		a := newTestAdapter(t, profile, Options{})
		rep, e := a.Capabilities(context.Background())
		if e != nil {
			t.Fatalf("%s capabilities: %v", profile, e)
		}
		for _, key := range contract.AllCapabilityKeys() {
			if _, ok := rep.Capabilities[key]; !ok {
				t.Errorf("%s: missing canonical capability key %q", profile, key)
			}
		}
		for _, key := range keys {
			if !rep.Capabilities[key].Supported {
				t.Errorf("%s: %s should be supported: %+v", profile, key, rep.Capabilities[key])
			}
		}
	}
}

func TestMockAccountSeedAndDeterminism(t *testing.T) {
	ctx := context.Background()

	linux := newTestAdapter(t, "linux-debian", Options{})
	users, e := linux.Users(ctx)
	if e != nil {
		t.Fatalf("linux users: %v", e)
	}
	if len(users) != 2 || users[0].Username != "alice" || users[1].Username != "root" {
		t.Fatalf("linux seeded users = %+v", users)
	}
	root := mockFindUser(t, users, "root")
	if root.UID != "0" || root.GID != "0" || !root.System || !reflect.DeepEqual(root.Groups, []string{"root"}) {
		t.Fatalf("seeded root = %+v", root)
	}
	alice := mockFindUser(t, users, "alice")
	if alice.UID != "1000" || alice.System || len(alice.Groups) != 2 {
		t.Fatalf("seeded alice = %+v", alice)
	}
	groups, e := linux.Groups(ctx)
	if e != nil {
		t.Fatalf("linux groups: %v", e)
	}
	names := make([]string, 0, len(groups))
	for _, group := range groups {
		names = append(names, group.Name)
	}
	if !reflect.DeepEqual(names, []string{"root", "staff", "users", "wheel"}) {
		t.Fatalf("linux seeded groups = %v", names)
	}
	if staff := mockFindGroup(t, groups, "staff"); !reflect.DeepEqual(staff.Members, []string{"alice"}) {
		t.Fatalf("seeded staff = %+v", staff)
	}

	windows := newTestAdapter(t, "windows", Options{})
	winUsers, e := windows.Users(ctx)
	if e != nil {
		t.Fatalf("windows users: %v", e)
	}
	if len(winUsers) != 2 || winUsers[0].Username != "Administrator" || winUsers[1].Username != "alice" {
		t.Fatalf("windows seeded users = %+v", winUsers)
	}
	admin := mockFindUser(t, winUsers, "Administrator")
	if !admin.System || admin.UID == "" || !reflect.DeepEqual(admin.Groups, []string{"Administrators"}) {
		t.Fatalf("seeded Administrator = %+v", admin)
	}
	winGroups, e := windows.Groups(ctx)
	if e != nil {
		t.Fatalf("windows groups: %v", e)
	}
	if grp := mockFindGroup(t, winGroups, "Users"); !reflect.DeepEqual(grp.Members, []string{"alice"}) {
		t.Fatalf("seeded Windows Users = %+v", grp)
	}

	// Two adapters with the same profile produce identical results.
	other := newTestAdapter(t, "linux-debian", Options{})
	otherUsers, _ := other.Users(ctx)
	otherGroups, _ := other.Groups(ctx)
	if !reflect.DeepEqual(users, otherUsers) || !reflect.DeepEqual(groups, otherGroups) {
		t.Fatal("mock account state is not deterministic")
	}

	// Profile-supplied accounts are used when present.
	custom := &profile{
		identity: contract.OSIdentity{OS: "linux"},
		users:    []contract.UserInfo{{Username: "custom", UID: "42"}},
		groups:   []contract.GroupInfo{{Name: "customgrp", GID: "42", Members: []string{"custom"}}},
	}
	seedUsers, seedGroups := seedAccountState(custom)
	if len(seedUsers) != 1 || seedUsers[0].Username != "custom" ||
		len(seedGroups) != 1 || seedGroups[0].Name != "customgrp" {
		t.Fatalf("profile seed = %+v / %+v", seedUsers, seedGroups)
	}
}

func TestMockUserApplyLifecycle(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()

	secret := "S3cret!pass"
	if e := a.UserApply(ctx, contract.UserChange{
		Action: "create", Username: "bob", UID: "2001", GID: "1001",
		Home: "/home/bob", Shell: "/bin/bash", Groups: []string{"staff"}, Password: secret,
	}); e != nil {
		t.Fatalf("create bob: %v", e)
	}
	users, _ := a.Users(ctx)
	bob := mockFindUser(t, users, "bob")
	if bob.UID != "2001" || bob.GID != "1001" || bob.Home != "/home/bob" || bob.Shell != "/bin/bash" {
		t.Fatalf("created bob = %+v", bob)
	}
	if !reflect.DeepEqual(bob.Groups, []string{"staff"}) {
		t.Fatalf("created bob groups = %+v", bob.Groups)
	}
	groups, _ := a.Groups(ctx)
	if staff := mockFindGroup(t, groups, "staff"); !reflect.DeepEqual(staff.Members, []string{"alice", "bob"}) {
		t.Fatalf("staff after create = %+v", staff)
	}
	data, _ := json.Marshal(users)
	if strings.Contains(string(data), secret) || strings.Contains(string(data), `"password"`) {
		t.Fatalf("password leaked in Users output: %s", data)
	}

	// Conflict and validation failures.
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob"}); e == nil || e.Code != errs.Conflict {
		t.Fatalf("duplicate user = %v, want CONFLICT", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "charlie", UID: "2001"}); e == nil || e.Code != errs.Conflict {
		t.Fatalf("duplicate UID = %v, want CONFLICT", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "new", Groups: []string{"missing"}}); e == nil || e.Code != errs.NotFound {
		t.Fatalf("missing group = %v, want NOT_FOUND", e)
	}
	bad := []contract.UserChange{
		{Action: "", Username: "alice"},
		{Action: "bogus", Username: "alice"},
		{Action: "create", Username: ""},
		{Action: "create", Username: "bad name"},
		{Action: "create", Username: "-o"},
		{Action: "create", Username: "a/b"},
		{Action: "create", Username: "x;y"},
		{Action: "create", Username: "bad\nname"},
		{Action: "create", Username: strings.Repeat("a", 129)},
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
		{Action: "create", Username: "new", Password: strings.Repeat("a", maxMockPasswordLength+1)},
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

	privileged := []contract.UserChange{
		{Action: "create", Username: "root"},
		{Action: "create", Username: "new", UID: "0"},
		{Action: "create", Username: "new", GID: "0"},
		{Action: "create", Username: "new", Groups: []string{"root"}},
		{Action: "update", Username: "root", Home: "/tmp"},
		{Action: "delete", Username: "root"},
		{Action: "set_password", Username: "root", Password: "x"},
		{Action: "add_group", Username: "root", Groups: []string{"staff"}},
		{Action: "remove_group", Username: "root", Groups: []string{"staff"}},
		{Action: "lock", Username: "root"},
		{Action: "unlock", Username: "root"},
	}
	for _, change := range privileged {
		if e := a.UserApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("privileged change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}

	// Missing targets.
	for _, change := range []contract.UserChange{
		{Action: "update", Username: "missing", Home: "/tmp"},
		{Action: "delete", Username: "missing"},
		{Action: "set_password", Username: "missing", Password: "x"},
		{Action: "add_group", Username: "missing", Groups: []string{"staff"}},
		{Action: "remove_group", Username: "missing", Groups: []string{"staff"}},
		{Action: "lock", Username: "missing"},
		{Action: "unlock", Username: "missing"},
	} {
		if e := a.UserApply(ctx, change); e == nil || e.Code != errs.NotFound {
			t.Errorf("missing target %+v = %v, want NOT_FOUND", change, e)
		}
	}

	// Update fields, groups and membership.
	if e := a.UserApply(ctx, contract.UserChange{
		Action: "update", Username: "alice", UID: "2002", GID: "1001",
		Home: "/srv/alice", Shell: "/bin/sh", Groups: []string{"wheel"},
	}); e != nil {
		t.Fatalf("update alice: %v", e)
	}
	users, _ = a.Users(ctx)
	alice := mockFindUser(t, users, "alice")
	if alice.UID != "2002" || alice.GID != "1001" || alice.Home != "/srv/alice" || alice.Shell != "/bin/sh" {
		t.Fatalf("updated alice = %+v", alice)
	}
	if !reflect.DeepEqual(alice.Groups, []string{"staff", "wheel"}) {
		t.Fatalf("updated alice groups = %+v", alice.Groups)
	}
	groups, _ = a.Groups(ctx)
	if staff := mockFindGroup(t, groups, "staff"); len(staff.Members) != 1 {
		t.Fatalf("staff after alice group replace = %+v", staff)
	}

	if e := a.UserApply(ctx, contract.UserChange{Action: "remove_group", Username: "alice", Groups: []string{"wheel"}}); e != nil {
		t.Fatalf("remove_group: %v", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "add_group", Username: "alice", Groups: []string{"wheel"}}); e != nil {
		t.Fatalf("add_group: %v", e)
	}

	// Password and lock state.
	if e := a.UserApply(ctx, contract.UserChange{Action: "set_password", Username: "alice", Password: "N3wSecret"}); e != nil {
		t.Fatalf("set_password: %v", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "lock", Username: "alice"}); e != nil {
		t.Fatalf("lock: %v", e)
	}
	users, _ = a.Users(ctx)
	if !mockFindUser(t, users, "alice").Disabled {
		t.Fatal("alice should be disabled after lock")
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "unlock", Username: "alice"}); e != nil {
		t.Fatalf("unlock: %v", e)
	}
	users, _ = a.Users(ctx)
	if mockFindUser(t, users, "alice").Disabled {
		t.Fatal("alice should be enabled after unlock")
	}
	data, _ = json.Marshal(users)
	if strings.Contains(string(data), "N3wSecret") || strings.Contains(string(data), `"password"`) {
		t.Fatalf("password leaked after update: %s", data)
	}

	// Delete removes memberships.
	if e := a.UserApply(ctx, contract.UserChange{Action: "delete", Username: "bob", RemoveHome: true}); e != nil {
		t.Fatalf("delete bob: %v", e)
	}
	users, _ = a.Users(ctx)
	for _, user := range users {
		if user.Username == "bob" {
			t.Fatal("bob still present after delete")
		}
	}
	groups, _ = a.Groups(ctx)
	for _, group := range groups {
		if idx := a.memberIndex(group.Members, "bob"); idx >= 0 {
			t.Fatalf("bob still member of %s", group.Name)
		}
	}
}

func TestMockGroupApplyLifecycle(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()

	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "devs", GID: "3000"}); e != nil {
		t.Fatalf("create devs: %v", e)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "svcgrp", System: true}); e != nil {
		t.Fatalf("create svcgrp: %v", e)
	}
	groups, _ := a.Groups(ctx)
	devs := mockFindGroup(t, groups, "devs")
	if devs.GID != "3000" || len(devs.Members) != 0 || devs.System {
		t.Fatalf("created devs = %+v", devs)
	}
	svcgrp := mockFindGroup(t, groups, "svcgrp")
	if svcgrp.GID == "" || !svcgrp.System {
		t.Fatalf("created svcgrp = %+v", svcgrp)
	}

	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "devs"}); e == nil || e.Code != errs.Conflict {
		t.Fatalf("duplicate group = %v, want CONFLICT", e)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "other", GID: "3000"}); e == nil || e.Code != errs.Conflict {
		t.Fatalf("duplicate GID = %v, want CONFLICT", e)
	}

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
		{Action: "remove_member", Name: "staff", Member: "root"},
	}
	for _, change := range privileged {
		if e := a.GroupApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("privileged group change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}
	for _, change := range []contract.GroupChange{
		{Action: "add_member", Name: "missing", Member: "alice"},
		{Action: "add_member", Name: "staff", Member: "missing"},
		{Action: "delete", Name: "missing"},
	} {
		if e := a.GroupApply(ctx, change); e == nil || e.Code != errs.NotFound {
			t.Errorf("missing group target %+v = %v, want NOT_FOUND", change, e)
		}
	}

	// Membership changes are reflected in Users and Groups.
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "add_member", Name: "devs", Member: "alice"}); e != nil {
		t.Fatalf("add_member: %v", e)
	}
	groups, _ = a.Groups(ctx)
	if devs := mockFindGroup(t, groups, "devs"); !reflect.DeepEqual(devs.Members, []string{"alice"}) {
		t.Fatalf("devs after add_member = %+v", devs)
	}
	users, _ := a.Users(ctx)
	alice := mockFindUser(t, users, "alice")
	found := false
	for _, group := range alice.Groups {
		if group == "devs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("alice groups after add_member = %v", alice.Groups)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "remove_member", Name: "devs", Member: "alice"}); e != nil {
		t.Fatalf("remove_member: %v", e)
	}
	groups, _ = a.Groups(ctx)
	if devs := mockFindGroup(t, groups, "devs"); len(devs.Members) != 0 {
		t.Fatalf("devs after remove_member = %+v", devs)
	}

	if e := a.GroupApply(ctx, contract.GroupChange{Action: "delete", Name: "devs"}); e != nil {
		t.Fatalf("delete devs: %v", e)
	}
	groups, _ = a.Groups(ctx)
	for _, group := range groups {
		if group.Name == "devs" {
			t.Fatal("devs still present after delete")
		}
	}
}

func TestMockWindowsAccountGuards(t *testing.T) {
	a := newTestAdapter(t, "windows", Options{})
	ctx := context.Background()

	for _, change := range []contract.UserChange{
		{Action: "create", Username: "Administrator"},
		{Action: "update", Username: "Administrator", Home: `C:\Temp`},
		{Action: "delete", Username: "Administrator"},
		{Action: "set_password", Username: "Administrator", Password: "x"},
		{Action: "lock", Username: "Administrator"},
		{Action: "unlock", Username: "Administrator"},
		{Action: "add_group", Username: "Administrator", Groups: []string{"Users"}},
		{Action: "remove_group", Username: "Administrator", Groups: []string{"Administrators"}},
	} {
		if e := a.UserApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("Windows protected user change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}
	for _, change := range []contract.GroupChange{
		{Action: "create", Name: "Administrators"},
		{Action: "delete", Name: "Administrators"},
		{Action: "delete", Name: "Users"},
		{Action: "remove_member", Name: "Administrators", Member: "Administrator"},
		{Action: "add_member", Name: "Users", Member: "Administrator"},
	} {
		if e := a.GroupApply(ctx, change); e == nil || e.Code != errs.PermissionDenied {
			t.Errorf("Windows protected group change %+v = %v, want PERMISSION_DENIED", change, e)
		}
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob", System: true}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("Windows system user create = %v, want UNSUPPORTED", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob", UID: "1000"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("Windows UID create = %v, want UNSUPPORTED", e)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "devs", System: true}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("Windows system group create = %v, want UNSUPPORTED", e)
	}
}

func TestMockAccountFaultInjection(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()

	a.SetFault(contract.CapUserList, &errs.Error{Code: errs.PermissionDenied, Message: "denied"})
	if _, e := a.Users(ctx); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("faulted user.list = %v, want PERMISSION_DENIED", e)
	}
	a.SetFault(contract.CapUserList, nil)

	a.SetFault(contract.CapUserApply, &errs.Error{Code: errs.Unsupported, Message: "no accounts"})
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "bob"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("faulted user.apply = %v, want UNSUPPORTED", e)
	}
	a.SetFault(contract.CapUserApply, nil)

	a.SetFault(contract.CapGroupList, &errs.Error{Code: errs.PermissionDenied, Message: "denied"})
	if _, e := a.Groups(ctx); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("faulted group.list = %v, want PERMISSION_DENIED", e)
	}
	a.SetFault(contract.CapGroupList, nil)

	a.SetFault(contract.CapGroupApply, &errs.Error{Code: errs.Unsupported, Message: "no groups"})
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "devs"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("faulted group.apply = %v, want UNSUPPORTED", e)
	}
	a.SetFault(contract.CapGroupApply, nil)
}

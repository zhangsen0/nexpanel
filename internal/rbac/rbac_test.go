package rbac

import "testing"

func TestRoleCapabilities(t *testing.T) {
	owner := User{Username: "o", Role: RoleOwner}
	for _, c := range Capabilities {
		if !HasCapability(owner, c) {
			t.Fatalf("owner missing %s", c)
		}
	}
	admin := User{Username: "a", Role: RoleAdmin}
	if HasCapability(admin, "user.manage") || HasCapability(admin, "update.apply") {
		t.Fatal("admin must not have owner-only capabilities")
	}
	if !HasCapability(admin, "plugin.install") {
		t.Fatal("admin should manage plugins")
	}
	op := User{Username: "p", Role: RoleOperator}
	if !HasCapability(op, "system.process.signal") || HasCapability(op, "plugin.install") {
		t.Fatal("unexpected operator capabilities")
	}
	ro := User{Username: "r", Role: RoleReadOnly}
	if !HasCapability(ro, "system.info.read") || HasCapability(ro, "filesystem.write") {
		t.Fatal("unexpected readonly capabilities")
	}
	ro.Disabled = true
	if HasCapability(ro, "system.info.read") {
		t.Fatal("disabled user must have no capabilities")
	}
	extra := User{Username: "x", Role: RoleReadOnly, ExtraCaps: []string{"filesystem.write"}}
	if !HasCapability(extra, "filesystem.write") {
		t.Fatal("extra capability not granted")
	}
}

func TestCapabilityMapIsSnapshot(t *testing.T) {
	m := CapabilityMap(User{Username: "o", Role: RoleOwner})
	if !m["plugin.install"] {
		t.Fatal("owner map should include plugin.install")
	}
	m["plugin.install"] = false
	if !CapabilityMap(User{Username: "o", Role: RoleOwner})["plugin.install"] {
		t.Fatal("map must be a fresh copy")
	}
}

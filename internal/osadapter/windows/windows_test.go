//go:build windows

package windows

import (
	"context"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func TestWindowsAdapterIdentityAndCapabilities(t *testing.T) {
	a := New(Options{})
	if a == nil {
		t.Fatal("New returned nil")
	}
	ctx := context.Background()
	id, e := a.Identity(ctx)
	if e != nil || id.OS != "windows" || id.Arch == "" {
		t.Fatalf("identity = %+v, %v", id, e)
	}
	rep, e := a.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range contract.AllCapabilityKeys() {
		cap, ok := rep.Capabilities[key]
		if !ok {
			t.Errorf("missing capability %q", key)
			continue
		}
		if !cap.Supported && cap.Reason == "" {
			t.Errorf("unsupported capability %q has no reason", key)
		}
	}
	if !rep.Capabilities[contract.CapFilesystemRead].Supported {
		t.Error("filesystem.read should be supported")
	}
	if !rep.Capabilities[contract.CapProcessList].Supported {
		t.Error("process.list should be supported")
	}
	if !rep.Capabilities[contract.CapServiceList].Supported {
		t.Error("service.list should be supported")
	}
	for _, key := range []string{
		contract.CapFilesystemPermissionsRead, contract.CapFilesystemPermissionsWrite,
		contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite,
		contract.CapUserList, contract.CapGroupList,
	} {
		if c := rep.Capabilities[key]; !c.Supported || c.Reason != "" {
			t.Errorf("capability %s = %+v, want supported without reason", key, c)
		}
	}
	for _, key := range []string{contract.CapUserApply, contract.CapGroupApply} {
		c := rep.Capabilities[key]
		if c.Supported && c.Reason != "" {
			t.Errorf("supported capability %s has reason %q", key, c.Reason)
		}
		if !c.Supported && c.Reason == "" {
			t.Errorf("unsupported capability %s has no reason", key)
		}
	}
}

func TestWindowsProcessSignalValidation(t *testing.T) {
	a := New(Options{})
	ctx := context.Background()
	if e := a.ProcessSignal(ctx, 0, "TERM"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("pid 0 = %v", e)
	}
	if e := a.ProcessSignal(ctx, 123456, "HUP"); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("unsupported signal = %v", e)
	}
	if e := a.ProcessSignal(ctx, 4, "KILL"); e == nil || e.Code != errs.PermissionDenied {
		t.Fatalf("protected pid = %v", e)
	}
}

func TestWindowsApplyValidation(t *testing.T) {
	a := New(Options{})
	ctx := context.Background()
	if _, e := a.NetworkApply(ctx, contract.NetworkPlan{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty network plan = %v", e)
	}
	if _, e := a.FirewallApply(ctx, contract.FirewallRuleset{Rules: []contract.FirewallRule{{Action: "nope", Protocol: "tcp"}}}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid firewall rule = %v", e)
	}
	if _, e := a.PackageQuery(ctx, "bad name/with/slash"); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("invalid package name = %v", e)
	}
	if e := a.SchedulerApply(ctx, contract.ScheduledTask{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty task = %v", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty user change = %v", e)
	}
	if e := a.UserApply(ctx, contract.UserChange{Action: "create", Username: "u", Password: "x", Shell: "/bin/sh"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("unsupported user shell = %v", e)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{}); e == nil || e.Code != errs.InvalidArgument {
		t.Fatalf("empty group change = %v", e)
	}
	if e := a.GroupApply(ctx, contract.GroupChange{Action: "create", Name: "g", GID: "S-1-5-32-544"}); e == nil || e.Code != errs.Unsupported {
		t.Fatalf("group create with gid = %v", e)
	}
}

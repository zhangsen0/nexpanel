package mock

import (
	"context"
	"reflect"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func TestMockNetworkTransaction(t *testing.T) {
	a := newTestAdapter(t, "linux-debian", Options{})
	ctx := context.Background()

	beforeIfaces, e := a.NetworkInterfaces(ctx)
	if e != nil {
		t.Fatal(e)
	}
	beforeRoutes, e := a.NetworkRoutes(ctx)
	if e != nil {
		t.Fatal(e)
	}
	plan := contract.NetworkPlan{
		Interface: "eth0",
		Addresses: []string{"10.0.2.50/24"},
		Gateway:   "10.0.2.1",
		MTU:       1400,
	}

	// Apply registers a pending operation with a deterministic id and mutates
	// the synthetic state immediately.
	op1, e := a.NetworkApply(ctx, plan)
	if e != nil || op1 != "network.apply:eth0:1" {
		t.Fatalf("apply = %q, %v", op1, e)
	}
	changed, _ := a.NetworkInterfaces(ctx)
	if reflect.DeepEqual(changed, beforeIfaces) {
		t.Fatal("apply did not change interface state")
	}

	// Rollback restores the snapshot and removes the pending operation.
	if e := a.NetworkRollback(ctx, op1); e != nil {
		t.Fatalf("rollback: %v", e)
	}
	restoredIfaces, _ := a.NetworkInterfaces(ctx)
	restoredRoutes, _ := a.NetworkRoutes(ctx)
	if !reflect.DeepEqual(restoredIfaces, beforeIfaces) {
		t.Fatalf("interfaces after rollback = %+v, want %+v", restoredIfaces, beforeIfaces)
	}
	if !reflect.DeepEqual(restoredRoutes, beforeRoutes) {
		t.Fatalf("routes after rollback = %+v, want %+v", restoredRoutes, beforeRoutes)
	}
	if e := a.NetworkRollback(ctx, op1); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second rollback = %v, want NOT_FOUND", e)
	}

	// A new apply gets a fresh deterministic id; confirm commits it and drops
	// the pending snapshot.
	op2, e := a.NetworkApply(ctx, plan)
	if e != nil || op2 != "network.apply:eth0:2" {
		t.Fatalf("second apply = %q, %v", op2, e)
	}
	if e := a.NetworkConfirm(ctx, op2); e != nil {
		t.Fatalf("confirm: %v", e)
	}
	committed, _ := a.NetworkInterfaces(ctx)
	if reflect.DeepEqual(committed, beforeIfaces) {
		t.Fatal("confirm reverted interface state")
	}
	if e := a.NetworkConfirm(ctx, op2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v, want NOT_FOUND", e)
	}
	if e := a.NetworkRollback(ctx, op2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback after confirm = %v, want NOT_FOUND", e)
	}
	if e := a.NetworkConfirm(ctx, "network.apply:eth0:999"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown confirm = %v, want NOT_FOUND", e)
	}
	if e := a.NetworkRollback(ctx, "network.apply:eth0:999"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown rollback = %v, want NOT_FOUND", e)
	}
}

func TestMockFirewallTransaction(t *testing.T) {
	a := newTestAdapter(t, "linux-ubuntu", Options{})
	ctx := context.Background()

	before, e := a.FirewallStatus(ctx)
	if e != nil {
		t.Fatal(e)
	}

	op1, e := a.FirewallApply(ctx, contract.FirewallRuleset{Rules: []contract.FirewallRule{
		{Action: "allow", Protocol: "tcp", Port: "443", Source: "any"},
		{Action: "deny", Protocol: "udp", Port: "53", Source: "10.0.0.0/8"},
	}})
	if e != nil || op1 != "firewall.apply:ufw:1" {
		t.Fatalf("apply = %q, %v", op1, e)
	}
	changed, _ := a.FirewallStatus(ctx)
	if len(changed.Rules) != 2 {
		t.Fatalf("rules after apply = %d, want 2", len(changed.Rules))
	}

	// Rollback restores the prior rules and enabled status.
	if e := a.FirewallRollback(ctx, op1); e != nil {
		t.Fatalf("rollback: %v", e)
	}
	restored, _ := a.FirewallStatus(ctx)
	if !reflect.DeepEqual(restored, before) {
		t.Fatalf("status after rollback = %+v, want %+v", restored, before)
	}
	if e := a.FirewallRollback(ctx, op1); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second rollback = %v, want NOT_FOUND", e)
	}

	// An empty ruleset disables the firewall; confirm keeps that state.
	op2, e := a.FirewallApply(ctx, contract.FirewallRuleset{})
	if e != nil || op2 != "firewall.apply:ufw:2" {
		t.Fatalf("second apply = %q, %v", op2, e)
	}
	if e := a.FirewallConfirm(ctx, op2); e != nil {
		t.Fatalf("confirm: %v", e)
	}
	committed, _ := a.FirewallStatus(ctx)
	if committed.Enabled || len(committed.Rules) != 0 {
		t.Fatalf("status after confirm = %+v, want disabled with no rules", committed)
	}
	if e := a.FirewallConfirm(ctx, op2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("second confirm = %v, want NOT_FOUND", e)
	}
	if e := a.FirewallRollback(ctx, op2); e == nil || e.Code != errs.NotFound {
		t.Fatalf("rollback after confirm = %v, want NOT_FOUND", e)
	}
	if e := a.FirewallConfirm(ctx, "firewall.apply:ufw:999"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown confirm = %v, want NOT_FOUND", e)
	}
	if e := a.FirewallRollback(ctx, "firewall.apply:ufw:999"); e == nil || e.Code != errs.NotFound {
		t.Fatalf("unknown rollback = %v, want NOT_FOUND", e)
	}
}

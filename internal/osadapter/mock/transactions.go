package mock

import (
	"context"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// networkSnapshot is the interface/route state captured before a synthetic
// network operation was applied.
type networkSnapshot struct {
	ifaces []contract.InterfaceInfo
	routes []contract.RouteInfo
}

// firewallSnapshot is the firewall status and rule state captured before a
// synthetic firewall operation was applied.
type firewallSnapshot struct {
	enabled bool
	rules   []any
}

// NetworkConfirm commits a pending synthetic network operation by dropping its
// snapshot. Unknown, already confirmed or already rolled back operation ids
// return NOT_FOUND.
func (a *Adapter) NetworkConfirm(ctx context.Context, operationID string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapNetworkApply); e != nil {
		return e
	}
	if _, ok := a.pendingNetwork[operationID]; !ok {
		return a.errf(errs.NotFound, "network operation not found")
	}
	delete(a.pendingNetwork, operationID)
	return nil
}

// NetworkRollback restores the interface and route state captured before the
// pending network operation was applied and drops the snapshot.
func (a *Adapter) NetworkRollback(ctx context.Context, operationID string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapNetworkApply); e != nil {
		return e
	}
	snapshot, ok := a.pendingNetwork[operationID]
	if !ok {
		return a.errf(errs.NotFound, "network operation not found")
	}
	delete(a.pendingNetwork, operationID)
	a.ifaces = cloneInterfaces(snapshot.ifaces)
	a.routes = append([]contract.RouteInfo(nil), snapshot.routes...)
	return nil
}

// FirewallConfirm commits a pending synthetic firewall operation by dropping
// its snapshot. Unknown, already confirmed or already rolled back operation ids
// return NOT_FOUND.
func (a *Adapter) FirewallConfirm(ctx context.Context, operationID string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFirewallApply); e != nil {
		return e
	}
	if _, ok := a.pendingFirewall[operationID]; !ok {
		return a.errf(errs.NotFound, "firewall operation not found")
	}
	delete(a.pendingFirewall, operationID)
	return nil
}

// FirewallRollback restores the firewall rules and enabled status captured
// before the pending operation was applied and drops the snapshot.
func (a *Adapter) FirewallRollback(ctx context.Context, operationID string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFirewallApply); e != nil {
		return e
	}
	snapshot, ok := a.pendingFirewall[operationID]
	if !ok {
		return a.errf(errs.NotFound, "firewall operation not found")
	}
	delete(a.pendingFirewall, operationID)
	a.firewall.Enabled = snapshot.enabled
	a.firewall.Rules = cloneRules(snapshot.rules)
	return nil
}

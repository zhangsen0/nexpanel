package mock

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// NetworkInterfaces returns the profile's synthetic interfaces.
func (a *Adapter) NetworkInterfaces(ctx context.Context) ([]contract.InterfaceInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapNetworkInterfaces); e != nil {
		return nil, e
	}
	return cloneInterfaces(a.ifaces), nil
}

// NetworkRoutes returns the profile's synthetic routes.
func (a *Adapter) NetworkRoutes(ctx context.Context) ([]contract.RouteInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapNetworkRoutes); e != nil {
		return nil, e
	}
	return append([]contract.RouteInfo(nil), a.routes...), nil
}

// NetworkApply simulates a validated, structured network plan. Addresses,
// gateways, MTU and DNS are validated before any state changes; the return
// value is a deterministic operation id. The real Linux adapter reports
// UNSUPPORTED here because it is not backed by the transaction coordinator.
func (a *Adapter) NetworkApply(ctx context.Context, plan contract.NetworkPlan) (string, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapNetworkApply); e != nil {
		return "", e
	}
	if strings.TrimSpace(plan.Interface) == "" {
		return "", a.errf(errs.InvalidArgument, "interface is required")
	}
	idx := -1
	for i := range a.ifaces {
		if a.ifaces[i].Name == plan.Interface {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", a.errf(errs.NotFound, "interface not found")
	}
	for _, addr := range plan.Addresses {
		if _, _, err := net.ParseCIDR(addr); err != nil {
			return "", a.errf(errs.InvalidArgument, "invalid interface address")
		}
	}
	if plan.MTU < 0 {
		return "", a.errf(errs.InvalidArgument, "mtu must not be negative")
	}
	if plan.Gateway != "" {
		if ip := net.ParseIP(plan.Gateway); ip == nil {
			return "", a.errf(errs.InvalidArgument, "invalid gateway")
		}
	}
	for _, dns := range plan.DNS {
		if ip := net.ParseIP(dns); ip == nil || strings.Contains(dns, "/") {
			return "", a.errf(errs.InvalidArgument, "invalid dns server")
		}
	}

	// Validation passed. Capture the prior state so the operation can be
	// rolled back before it is confirmed.
	snapshot := networkSnapshot{
		ifaces: cloneInterfaces(a.ifaces),
		routes: append([]contract.RouteInfo(nil), a.routes...),
	}

	// Apply to the synthetic state.
	if len(plan.Addresses) > 0 {
		a.ifaces[idx].Addresses = append([]string(nil), plan.Addresses...)
	}
	if plan.MTU > 0 {
		a.ifaces[idx].MTU = plan.MTU
	}
	if plan.Gateway != "" {
		found := false
		for i := range a.routes {
			if a.routes[i].Interface == plan.Interface &&
				(a.routes[i].Destination == "0.0.0.0/0" || a.routes[i].Destination == "::/0") {
				a.routes[i].Gateway = plan.Gateway
				found = true
				break
			}
		}
		if !found {
			a.routes = append(a.routes, contract.RouteInfo{
				Destination: "0.0.0.0/0",
				Gateway:     plan.Gateway,
				Interface:   plan.Interface,
				Metric:      100,
			})
		}
	}
	a.revision++
	id := fmt.Sprintf("network.apply:%s:%d", plan.Interface, a.revision)
	if a.pendingNetwork == nil {
		a.pendingNetwork = map[string]networkSnapshot{}
	}
	a.pendingNetwork[id] = snapshot
	return id, nil
}

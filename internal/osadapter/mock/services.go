package mock

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

var controlActions = map[string]bool{
	"start": true, "stop": true, "restart": true, "reload": true,
}

// ServiceList returns the profile's synthetic services.
func (a *Adapter) ServiceList(ctx context.Context) ([]contract.ServiceInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapServiceList); e != nil {
		return nil, e
	}
	return append([]contract.ServiceInfo(nil), a.services...), nil
}

// ServiceControl transitions a synthetic service between running and stopped
// for allowlisted actions only.
func (a *Adapter) ServiceControl(ctx context.Context, name, action string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapServiceControl); e != nil {
		return e
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if !controlActions[action] {
		return a.errf(errs.InvalidArgument, "service action must be one of start, stop, restart, reload")
	}
	if name == "" {
		return a.errf(errs.InvalidArgument, "service name must not be empty")
	}
	for i := range a.services {
		if a.services[i].Name == name {
			if action == "stop" {
				a.services[i].State = "stopped"
			} else {
				a.services[i].State = "running"
			}
			return nil
		}
	}
	return a.errf(errs.NotFound, "service not found")
}

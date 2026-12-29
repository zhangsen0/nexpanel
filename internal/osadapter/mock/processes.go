package mock

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

var signalNames = map[string]bool{
	"TERM": true, "KILL": true, "HUP": true, "INT": true, "USR1": true, "USR2": true,
}

// ProcessList returns the profile's synthetic processes, optionally filtered
// by a case-insensitive substring of name, user or command and limited.
func (a *Adapter) ProcessList(ctx context.Context, filter contract.ProcessFilter) ([]contract.ProcessInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapProcessList); e != nil {
		return nil, e
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	out := make([]contract.ProcessInfo, 0, len(a.processes))
	for _, p := range a.processes {
		if query != "" {
			if !strings.Contains(strings.ToLower(p.Name), query) &&
				!strings.Contains(strings.ToLower(p.User), query) &&
				!strings.Contains(strings.ToLower(p.Command), query) {
				continue
			}
		}
		out = append(out, p)
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

// ProcessSignal delivers one of the allowlisted signals to a synthetic
// process. TERM and KILL remove the process from the list. PID 1 (and the
// Windows System process) is protected.
func (a *Adapter) ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapProcessSignal); e != nil {
		return e
	}
	if pid <= 0 {
		return a.errf(errs.InvalidArgument, "invalid pid")
	}
	signal = strings.ToUpper(strings.TrimSpace(signal))
	if !signalNames[signal] {
		return a.errf(errs.InvalidArgument, "signal must be one of TERM, KILL, HUP, INT, USR1, USR2")
	}
	idx := -1
	for i, p := range a.processes {
		if p.PID == pid {
			idx = i
			break
		}
	}
	if idx < 0 {
		return a.errf(errs.NotFound, "process not found")
	}
	if pid == 1 || (a.platform == "windows" && pid == 4) {
		return a.errf(errs.PermissionDenied, "refusing to signal the protected init process")
	}
	if signal == "KILL" || signal == "TERM" {
		a.processes = append(a.processes[:idx], a.processes[idx+1:]...)
	}
	return nil
}

package mock

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// SchedulerList returns the profile's synthetic scheduled tasks.
func (a *Adapter) SchedulerList(ctx context.Context) ([]contract.ScheduledTask, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapSchedulerList); e != nil {
		return nil, e
	}
	return append([]contract.ScheduledTask(nil), a.tasks...), nil
}

// SchedulerApply adds or replaces a synthetic task by ID.
func (a *Adapter) SchedulerApply(ctx context.Context, task contract.ScheduledTask) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapSchedulerApply); e != nil {
		return e
	}
	if strings.TrimSpace(task.ID) == "" {
		return a.errf(errs.InvalidArgument, "task id is required")
	}
	if strings.TrimSpace(task.Name) == "" {
		return a.errf(errs.InvalidArgument, "task name is required")
	}
	if strings.TrimSpace(task.Schedule) == "" {
		return a.errf(errs.InvalidArgument, "task schedule is required")
	}
	if task.Manager == "" {
		task.Manager = a.profile.schedulerMgr
	}
	for i := range a.tasks {
		if a.tasks[i].ID == task.ID {
			a.tasks[i] = task
			return nil
		}
	}
	a.tasks = append(a.tasks, task)
	return nil
}

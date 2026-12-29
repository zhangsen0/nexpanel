//go:build windows

package windows

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// SchedulerList lists scheduled tasks through `schtasks.exe /Query /FO CSV /V`.
// The CSV columns are parsed by header when English labels are present and by
// the fixed verbose column positions otherwise.
func (a *Adapter) SchedulerList(ctx context.Context) ([]contract.ScheduledTask, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapSchedulerList, err)
	}
	res, e := a.runCommand(ctx, contract.CapSchedulerList, "schtasks.exe",
		[]string{"/Query", "/FO", "CSV", "/V"}, 0)
	if e != nil {
		return nil, e
	}
	tasks := parseSchtasksList(res.Stdout)
	return tasks, nil
}

// SchedulerApply creates or updates the adapter-owned task
// `NexPanel-<ID>`. A task with both an empty schedule and an empty command is
// deleted. Other system tasks are never modified.
func (a *Adapter) SchedulerApply(ctx context.Context, task contract.ScheduledTask) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapSchedulerApply, err)
	}
	if e := validateTaskID(task.ID); e != nil {
		return e
	}
	if e := validateTaskName(task.Name); e != nil {
		return e
	}
	if _, ok := a.lookTool("schtasks.exe"); !ok {
		return contract.Unsupported(platformName, contract.CapSchedulerApply, "schtasks.exe not found")
	}
	taskName := managedTaskName(task.ID)
	if e := a.requireAdmin(contract.CapSchedulerApply); e != nil {
		return e
	}

	if strings.TrimSpace(task.Command) == "" && strings.TrimSpace(task.Schedule) == "" {
		// Delete the managed task.
		if _, e := a.runCommand(ctx, contract.CapSchedulerApply, "schtasks.exe",
			[]string{"/Query", "/TN", taskName, "/FO", "LIST"}, 0); e != nil {
			if isNativeExit(e, 1) {
				err := errs.New(errs.NotFound, "scheduled task not found")
				err.Platform = platformName
				return err
			}
			return e
		}
		_, e := a.runCommand(ctx, contract.CapSchedulerApply, "schtasks.exe",
			[]string{"/Delete", "/TN", taskName, "/F"}, 0)
		return e
	}

	if e := validateTaskCommand(task.Command); e != nil {
		return e
	}
	schedule, e := parseTaskSchedule(task.Schedule)
	if e != nil {
		return e
	}
	if _, e := a.runCommand(ctx, contract.CapSchedulerApply, "schtasks.exe",
		schtasksCreateArgs(taskName, schedule, task.Command), 0); e != nil {
		return e
	}
	change := "/ENABLE"
	if !task.Enabled {
		change = "/DISABLE"
	}
	if _, e := a.runCommand(ctx, contract.CapSchedulerApply, "schtasks.exe",
		[]string{"/Change", "/TN", taskName, change}, 0); e != nil {
		return e
	}
	return nil
}

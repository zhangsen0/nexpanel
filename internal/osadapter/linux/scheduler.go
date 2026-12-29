//go:build linux

package linux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// SchedulerList parses /etc/crontab and /etc/cron.d/* read-only. These files
// use the system crontab format with an explicit user column.
func (a *Adapter) SchedulerList(ctx context.Context) ([]contract.ScheduledTask, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapSchedulerList, err)
	}
	crontabPath := a.hostPath("/etc/crontab")
	cronDPath := a.hostPath("/etc/cron.d")
	if !fileExists(crontabPath) && !dirExists(cronDPath) {
		return nil, contract.Unsupported(platformName, contract.CapSchedulerList, "no cron configuration found")
	}
	out := make([]contract.ScheduledTask, 0, 16)
	if fileExists(crontabPath) {
		if data, err := os.ReadFile(crontabPath); err == nil {
			out = append(out, parseCronFile("crontab", "/etc/crontab", string(data))...)
		}
	}
	if dirExists(cronDPath) {
		entries, _ := os.ReadDir(cronDPath)
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			// Follow only regular files that are readable cron fragments.
			full := filepath.Join(cronDPath, de.Name())
			info, err := os.Lstat(full)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			id := "cron.d/" + de.Name()
			out = append(out, parseCronFile(id, "/etc/cron.d/"+de.Name(), string(data))...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func parseCronFile(prefix, displayPath, content string) []contract.ScheduledTask {
	var out []contract.ScheduledTask
	for i, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// Environment assignments such as SHELL=/bin/sh.
		if strings.Contains(fields[0], "=") {
			continue
		}
		if len(fields) < 7 {
			continue
		}
		schedule := strings.Join(fields[:5], " ")
		command := strings.Join(fields[6:], " ")
		out = append(out, contract.ScheduledTask{
			ID:       fmt.Sprintf("%s:%d", prefix, i+1),
			Name:     displayPath + ":" + fmt.Sprintf("%d", i+1),
			Schedule: schedule,
			Command:  command,
			Enabled:  true,
			Manager:  "cron",
		})
	}
	return out
}

// SchedulerApply is not implemented; cron files are managed explicitly rather
// than rewritten by the adapter.
func (a *Adapter) SchedulerApply(ctx context.Context, task contract.ScheduledTask) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapSchedulerApply, err)
	}
	return contract.Unsupported(platformName, contract.CapSchedulerApply,
		"scheduler changes are disabled in the adapter; edit cron configuration explicitly")
}

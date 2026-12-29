//go:build linux

package linux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	maxCronCommandLength = 4096
	maxCronScheduleLen   = 128
)

var (
	schedulerTaskIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	cronFieldPattern       = regexp.MustCompile(`^[0-9A-Za-z*/,\-]+$`)
)

var cronMacros = map[string]bool{
	"@reboot":   true,
	"@hourly":   true,
	"@daily":    true,
	"@weekly":   true,
	"@monthly":  true,
	"@yearly":   true,
	"@annually": true,
}

var cronMonthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var cronDayNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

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
			out = append(out, parseCronFile("crontab", "/etc/crontab", "", string(data))...)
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
			managedID := ""
			if strings.HasPrefix(de.Name(), "nexpanel-") {
				managedID = strings.TrimPrefix(de.Name(), "nexpanel-")
			}
			out = append(out, parseCronFile(id, "/etc/cron.d/"+de.Name(), managedID, string(data))...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func parseCronFile(prefix, displayPath, managedID, content string) []contract.ScheduledTask {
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
		var schedule, command string
		if strings.HasPrefix(fields[0], "@") {
			if len(fields) < 3 || !cronMacros[fields[0]] {
				continue
			}
			schedule = fields[0]
			command = strings.Join(fields[2:], " ")
		} else {
			if len(fields) < 7 {
				continue
			}
			schedule = strings.Join(fields[:5], " ")
			command = strings.Join(fields[6:], " ")
		}
		id := fmt.Sprintf("%s:%d", prefix, i+1)
		name := displayPath + ":" + fmt.Sprintf("%d", i+1)
		if managedID != "" {
			name = "nexpanel-" + managedID
			if len(out) == 0 {
				id = managedID
			} else {
				id = fmt.Sprintf("%s:%d", managedID, i+1)
			}
		}
		out = append(out, contract.ScheduledTask{
			ID:       id,
			Name:     name,
			Schedule: schedule,
			Command:  command,
			Enabled:  true,
			Manager:  "cron",
		})
	}
	return out
}

func (a *Adapter) schedulerApplySupport() (bool, string) {
	if dirExists(a.hostPath("/etc/cron.d")) {
		return true, ""
	}
	for _, tool := range []string{"cron", "crond", "crontab"} {
		if _, ok := a.lookTool(tool); ok {
			return true, ""
		}
	}
	return false, "cron directory /etc/cron.d not found and no cron tool detected (cron, crond, crontab)"
}

func validateCronValue(raw string, names map[string]int, min, max int) (int, bool) {
	if raw == "" {
		return 0, false
	}
	if names != nil {
		if v, ok := names[strings.ToUpper(raw)]; ok {
			return v, v >= min && v <= max
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return n, n >= min && n <= max
}

func validateCronField(field string, names map[string]int, min, max int) bool {
	if field == "" || len(field) > 64 || !cronFieldPattern.MatchString(field) {
		return false
	}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return false
		}
		base := part
		if idx := strings.Index(part, "/"); idx >= 0 {
			if strings.Count(part, "/") != 1 {
				return false
			}
			base = part[:idx]
			step, err := strconv.Atoi(part[idx+1:])
			if err != nil || step < 1 || step > max {
				return false
			}
		}
		if base == "*" {
			continue
		}
		if dash := strings.Index(base, "-"); dash >= 0 {
			if strings.Count(base, "-") != 1 {
				return false
			}
			lo, ok := validateCronValue(base[:dash], names, min, max)
			if !ok {
				return false
			}
			hi, ok := validateCronValue(base[dash+1:], names, min, max)
			if !ok || lo > hi {
				return false
			}
			continue
		}
		if _, ok := validateCronValue(base, names, min, max); !ok {
			return false
		}
	}
	return true
}

func validateCronSchedule(schedule string) *errs.Error {
	schedule = strings.TrimSpace(schedule)
	if schedule == "" {
		return invalidArg("cron schedule must not be empty")
	}
	if len(schedule) > maxCronScheduleLen || hasControlChars(schedule) {
		return invalidArg("invalid cron schedule")
	}
	if strings.HasPrefix(schedule, "@") {
		if !cronMacros[schedule] {
			return invalidArg("unsupported cron macro %q", schedule)
		}
		return nil
	}
	fields := strings.Fields(schedule)
	if len(fields) != 5 {
		return invalidArg("cron schedule must have exactly 5 fields or a supported @ macro")
	}
	specs := []struct {
		names    map[string]int
		min, max int
	}{
		{nil, 0, 59},
		{nil, 0, 23},
		{nil, 1, 31},
		{cronMonthNames, 1, 12},
		{cronDayNames, 0, 7},
	}
	for i, field := range fields {
		if !validateCronField(field, specs[i].names, specs[i].min, specs[i].max) {
			return invalidArg("invalid cron schedule field %q", field)
		}
	}
	return nil
}

func validateCronCommand(command string) *errs.Error {
	if strings.TrimSpace(command) == "" {
		return invalidArg("cron command must not be empty")
	}
	if len(command) > maxCronCommandLength {
		return invalidArg("cron command exceeds maximum length")
	}
	if hasControlChars(command) {
		return invalidArg("cron command must not contain control characters")
	}
	return nil
}

// SchedulerApply manages NexPanel-owned fragments at
// /etc/cron.d/nexpanel-<id>. Disabled tasks and empty commands remove the
// managed file. Cron is never invoked and the command is never executed.
func (a *Adapter) SchedulerApply(ctx context.Context, task contract.ScheduledTask) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapSchedulerApply, err)
	}
	if !schedulerTaskIDPattern.MatchString(task.ID) {
		return invalidArg("invalid scheduled task id")
	}
	if ok, reason := a.schedulerApplySupport(); !ok {
		return contract.Unsupported(platformName, contract.CapSchedulerApply, reason)
	}
	virtualPath := "/etc/cron.d/nexpanel-" + task.ID
	if !task.Enabled || strings.TrimSpace(task.Command) == "" {
		return a.removeManagedFile(ctx, contract.CapSchedulerApply, virtualPath)
	}
	if e := validateCronSchedule(task.Schedule); e != nil {
		return e
	}
	if e := validateCronCommand(task.Command); e != nil {
		return e
	}
	if e := a.ensureDirWithinRoot(ctx, contract.CapSchedulerApply, "/etc/cron.d", 0o755); e != nil {
		return e
	}
	content := "# Managed by NexPanel. Do not edit.\n" +
		strings.TrimSpace(task.Schedule) + " root " + strings.TrimSpace(task.Command) + "\n"
	return a.writeManagedFile(ctx, contract.CapSchedulerApply, virtualPath, []byte(content), 0o644, false)
}

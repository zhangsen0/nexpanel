//go:build linux

package linux

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

var serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:+-]{0,127}$`)

var serviceActions = map[string]bool{
	"start": true, "stop": true, "restart": true, "reload": true,
	"enable": true, "disable": true, "daemon-reload": true,
}

type serviceBackend struct {
	manager string
	tool    string
}

func (a *Adapter) detectServiceBackend() (serviceBackend, bool) {
	if _, ok := a.lookTool("systemctl"); ok {
		return serviceBackend{manager: "systemd", tool: "systemctl"}, true
	}
	if _, ok := a.lookTool("rc-service"); ok {
		return serviceBackend{manager: "openrc", tool: "rc-service"}, true
	}
	if _, ok := a.lookTool("service"); ok {
		return serviceBackend{manager: "sysv", tool: "service"}, true
	}
	return serviceBackend{}, false
}

// ServiceList lists services using the detected manager (systemd, OpenRC or
// SysV). Enabled is best-effort; systemd listing intentionally does not spawn
// a second command, so Enabled is false there.
func (a *Adapter) ServiceList(ctx context.Context) ([]contract.ServiceInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapServiceList, err)
	}
	backend, ok := a.detectServiceBackend()
	if !ok {
		return nil, contract.Unsupported(platformName, contract.CapServiceList,
			"no supported service manager found (systemctl, rc-service, service)")
	}
	switch backend.manager {
	case "systemd":
		res, e := a.runCommand(ctx, contract.CapServiceList, backend.tool,
			[]string{"list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend"}, 0)
		if e != nil {
			return nil, e
		}
		return parseSystemdUnits(string(res.Stdout)), nil
	case "openrc":
		res, e := a.runCommand(ctx, contract.CapServiceList, backend.tool,
			[]string{"--list"}, 0)
		if e != nil {
			return nil, e
		}
		return a.parseOpenRC(string(res.Stdout)), nil
	default:
		res, e := a.runCommand(ctx, contract.CapServiceList, backend.tool,
			[]string{"--status-all"}, 0)
		if e != nil {
			return nil, e
		}
		return parseSysVServices(string(res.Stdout)), nil
	}
}

func parseSystemdUnits(output string) []contract.ServiceInfo {
	out := make([]contract.ServiceInfo, 0, 32)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 {
			continue
		}
		unit := fields[0]
		if !strings.HasSuffix(unit, ".service") {
			continue
		}
		name := strings.TrimSuffix(unit, ".service")
		if !serviceNamePattern.MatchString(name) {
			continue
		}
		desc := ""
		if len(fields) > 4 {
			desc = strings.Join(fields[4:], " ")
		}
		out = append(out, contract.ServiceInfo{
			Name:        name,
			DisplayName: name,
			State:       fields[3],
			Enabled:     false,
			Manager:     "systemd",
			Description: desc,
		})
	}
	return out
}

func (a *Adapter) parseOpenRC(output string) []contract.ServiceInfo {
	out := make([]contract.ServiceInfo, 0, 32)
	for _, line := range strings.Split(output, "\n") {
		name := strings.TrimSpace(line)
		if name == "" || !serviceNamePattern.MatchString(name) {
			continue
		}
		enabled := len(a.openRCRunlevels(name)) > 0
		out = append(out, contract.ServiceInfo{
			Name:        name,
			DisplayName: name,
			State:       "unknown",
			Enabled:     enabled,
			Manager:     "openrc",
		})
	}
	return out
}

// openRCRunlevels reports the runlevels containing a service, reading the
// host /etc/runlevels directory.
func (a *Adapter) openRCRunlevels(name string) []string {
	matches, _ := filepath.Glob("/etc/runlevels/*/" + name)
	levels := make([]string, 0, len(matches))
	for _, m := range matches {
		levels = append(levels, filepath.Base(filepath.Dir(m)))
	}
	return levels
}

func parseSysVServices(output string) []contract.ServiceInfo {
	out := make([]contract.ServiceInfo, 0, 32)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[") {
			continue
		}
		end := strings.IndexByte(line, ']')
		if end < 0 {
			continue
		}
		mark := strings.TrimSpace(line[1:end])
		name := strings.TrimSpace(line[end+1:])
		if !serviceNamePattern.MatchString(name) {
			continue
		}
		state := "unknown"
		switch mark {
		case "+":
			state = "running"
		case "-":
			state = "stopped"
		}
		out = append(out, contract.ServiceInfo{
			Name:        name,
			DisplayName: name,
			State:       state,
			Enabled:     mark == "+",
			Manager:     "sysv",
		})
	}
	return out
}

// ServiceControl runs an allowlisted action (start, stop, restart, reload)
// against an allowlisted service name. No shell or user supplied arguments
// beyond the validated name are passed.
func (a *Adapter) ServiceControl(ctx context.Context, name, action string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapServiceControl, err)
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if !serviceActions[action] {
		e := errs.Invalid("service action must be one of start, stop, restart, reload, enable, disable, daemon-reload")
		e.Platform = platformName
		return e
	}
	if action == "daemon-reload" {
		backend, ok := a.detectServiceBackend()
		if !ok || backend.manager != "systemd" {
			return contract.Unsupported(platformName, contract.CapServiceControl,
				"daemon-reload is only supported by systemd")
		}
		_, e := a.runCommand(ctx, contract.CapServiceControl, backend.tool, []string{"daemon-reload"}, 0)
		return e
	}
	if action == "enable" || action == "disable" {
		if !serviceNamePattern.MatchString(name) {
			e := errs.Invalid("invalid service name")
			e.Platform = platformName
			return e
		}
		backend, ok := a.detectServiceBackend()
		if !ok || backend.manager != "systemd" {
			return contract.Unsupported(platformName, contract.CapServiceControl,
				"enable/disable is only supported by systemd")
		}
		_, e := a.runCommand(ctx, contract.CapServiceControl, backend.tool, []string{action, name}, 0)
		return e
	}
	if !serviceNamePattern.MatchString(name) {
		e := errs.Invalid("invalid service name")
		e.Platform = platformName
		return e
	}
	backend, ok := a.detectServiceBackend()
	if !ok {
		return contract.Unsupported(platformName, contract.CapServiceControl,
			"no supported service manager found (systemctl, rc-service, service)")
	}
	var args []string
	switch backend.manager {
	case "systemd":
		args = []string{action, name, "--no-pager"}
	case "openrc":
		args = []string{name, action}
	default:
		args = []string{name, action}
	}
	_, e := a.runCommand(ctx, contract.CapServiceControl, backend.tool, args, 0)
	return e
}

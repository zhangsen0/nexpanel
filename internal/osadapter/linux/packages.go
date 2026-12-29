//go:build linux

package linux

import (
	"context"
	"regexp"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

var packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`)

type packageManagerInfo struct {
	Name      string
	Path      string
	QueryTool string
	QueryPath string
}

// detectPackageManagers reports install/query tool availability. Only known
// manager binaries are probed; user supplied names never reach the filesystem.
func (a *Adapter) detectPackageManagers() []packageManagerInfo {
	var out []packageManagerInfo
	if p, ok := a.lookTool("apt-get"); ok {
		q, _ := a.lookTool("dpkg-query")
		out = append(out, packageManagerInfo{Name: "apt", Path: p, QueryTool: "dpkg-query", QueryPath: q})
	}
	if p, ok := a.lookTool("dnf"); ok {
		q, _ := a.lookTool("rpm")
		out = append(out, packageManagerInfo{Name: "dnf", Path: p, QueryTool: "rpm", QueryPath: q})
	}
	if p, ok := a.lookTool("yum"); ok {
		q, _ := a.lookTool("rpm")
		out = append(out, packageManagerInfo{Name: "yum", Path: p, QueryTool: "rpm", QueryPath: q})
	}
	if p, ok := a.lookTool("apk"); ok {
		out = append(out, packageManagerInfo{Name: "apk", Path: p, QueryTool: "apk", QueryPath: p})
	}
	if p, ok := a.lookTool("pacman"); ok {
		out = append(out, packageManagerInfo{Name: "pacman", Path: p, QueryTool: "pacman", QueryPath: p})
	}
	return out
}

// PackageManagers lists detected package managers.
func (a *Adapter) PackageManagers(ctx context.Context) ([]contract.PackageManager, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapPackageManagers, err)
	}
	managers := a.detectPackageManagers()
	if len(managers) == 0 {
		return nil, contract.Unsupported(platformName, contract.CapPackageManagers,
			"no supported package manager found (apt-get, dnf, yum, apk, pacman)")
	}
	out := make([]contract.PackageManager, 0, len(managers))
	for _, m := range managers {
		out = append(out, contract.PackageManager{Name: m.Name, Path: m.Path})
	}
	return out, nil
}

// PackageQuery asks the detected manager's query tool about one package. A
// package that is not installed is reported as status "not-installed" rather
// than as an error.
func (a *Adapter) PackageQuery(ctx context.Context, name string) (contract.PackageInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.PackageInfo{}, a.ctxError(contract.CapPackageQuery, err)
	}
	if !packageNamePattern.MatchString(name) {
		e := errs.Invalid("invalid package name")
		e.Platform = platformName
		return contract.PackageInfo{}, e
	}
	var manager *packageManagerInfo
	managers := a.detectPackageManagers()
	for i := range managers {
		if managers[i].QueryPath != "" {
			manager = &managers[i]
			break
		}
	}
	if manager == nil {
		return contract.PackageInfo{}, contract.Unsupported(platformName, contract.CapPackageQuery,
			"no package query tool found (dpkg-query, rpm, apk, pacman)")
	}
	notInstalled := contract.PackageInfo{Name: name, Status: "not-installed", Manager: manager.Name}

	switch manager.Name {
	case "apt":
		res, e := a.runCommand(ctx, contract.CapPackageQuery, manager.QueryTool,
			[]string{"-W", "-f=${Status}\t${Version}\n", name}, 0)
		if e != nil {
			if isNativeExit(e, 1) {
				return notInstalled, nil
			}
			return contract.PackageInfo{}, e
		}
		fields := strings.Split(strings.TrimSpace(string(res.Stdout)), "\t")
		info := contract.PackageInfo{Name: name, Manager: manager.Name, Status: "not-installed"}
		if len(fields) >= 1 {
			status := strings.TrimSpace(fields[0])
			if strings.Contains(status, "installed") {
				info.Status = "installed"
			}
		}
		if len(fields) >= 2 && info.Status == "installed" {
			info.Version = strings.TrimSpace(fields[1])
		}
		return info, nil
	case "dnf", "yum":
		res, e := a.runCommand(ctx, contract.CapPackageQuery, manager.QueryTool,
			[]string{"-q", "--qf", "%{VERSION}-%{RELEASE}\n", name}, 0)
		if e != nil {
			if isNativeExit(e, 1) {
				return notInstalled, nil
			}
			return contract.PackageInfo{}, e
		}
		version := strings.TrimSpace(strings.Split(string(res.Stdout), "\n")[0])
		info := notInstalled
		info.Status = "installed"
		info.Version = version
		return info, nil
	case "apk":
		res, e := a.runCommand(ctx, contract.CapPackageQuery, manager.QueryTool,
			[]string{"info", "-v", name}, 0)
		if e != nil {
			if isNativeExit(e, 1) {
				return notInstalled, nil
			}
			return contract.PackageInfo{}, e
		}
		line := strings.TrimSpace(strings.Split(string(res.Stdout), "\n")[0])
		version := strings.TrimPrefix(line, name+"-")
		info := notInstalled
		info.Status = "installed"
		info.Version = version
		return info, nil
	default: // pacman
		res, e := a.runCommand(ctx, contract.CapPackageQuery, manager.QueryTool,
			[]string{"-Q", name}, 0)
		if e != nil {
			if isNativeExit(e, 1) {
				return notInstalled, nil
			}
			return contract.PackageInfo{}, e
		}
		fields := strings.Fields(string(res.Stdout))
		info := notInstalled
		info.Status = "installed"
		if len(fields) >= 2 {
			info.Version = fields[1]
		}
		return info, nil
	}
}

func isNativeExit(e *errs.Error, code int) bool {
	if e == nil {
		return false
	}
	switch v := e.NativeCode.(type) {
	case int:
		return v == code
	case int32:
		return int(v) == code
	case int64:
		return int(v) == code
	}
	return false
}

// PackageInstall installs one package using the first detected supported
// manager (apt-get, dnf, yum, apk or pacman). It only runs when
// AllowPackageInstall is enabled. The argv is fixed (no shell) and the name
// must match the package-name grammar.
func (a *Adapter) PackageInstall(ctx context.Context, name string) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", a.ctxError(contract.CapPackageInstall, err)
	}
	if !a.allowPackageInstall {
		return "", contract.Unsupported(platformName, contract.CapPackageInstall,
			"package installation is disabled (AllowPackageInstall=false)")
	}
	if !packageNamePattern.MatchString(name) {
		e := errs.Invalid("invalid package name")
		e.Platform = platformName
		return "", e
	}
	managers := a.detectPackageManagers()
	if len(managers) == 0 {
		return "", contract.Unsupported(platformName, contract.CapPackageInstall,
			"no supported package manager found (apt-get, dnf, yum, apk, pacman)")
	}
	manager := managers[0]
	var tool string
	var args []string
	switch manager.Name {
	case "apt":
		tool = "apt-get"
		args = []string{"install", "-y", "--no-install-recommends", name}
	case "dnf":
		tool = "dnf"
		args = []string{"install", "-y", name}
	case "yum":
		tool = "yum"
		args = []string{"install", "-y", name}
	case "apk":
		tool = "apk"
		args = []string{"add", "--no-cache", name}
	case "pacman":
		tool = "pacman"
		args = []string{"-S", "--noconfirm", name}
	default:
		return "", contract.Unsupported(platformName, contract.CapPackageInstall,
			"no supported package manager found (apt-get, dnf, yum, apk, pacman)")
	}
	timeout := installTimeout
	if a.commandTimeout > timeout {
		timeout = a.commandTimeout
	}
	if _, e := a.runCommand(ctx, contract.CapPackageInstall, tool, args, timeout); e != nil {
		return "", e
	}
	return "package.install:" + name, nil
}

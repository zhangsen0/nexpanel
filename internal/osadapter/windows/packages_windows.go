//go:build windows

package windows

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

type packageManagerInfo struct {
	Name        string
	Path        string
	QueryPath   string
	InstallPath string
}

// wingetNoInstalledPackage is APPINSTALLER_CLI_ERROR_NO_APPLICATIONS_FOUND
// (0x8A150014) which winget returns when `list` finds no match.
const wingetNoInstalledPackage = -1978335212

// detectPackageManagers probes the allowlisted directories for known package
// manager executables. scoop is only a .cmd shim, so it is detected (and
// listed) but never executed because the adapter does not use cmd.exe.
func (a *Adapter) detectPackageManagers() []packageManagerInfo {
	out := make([]packageManagerInfo, 0, 3)
	if p, ok := a.lookTool("winget.exe"); ok {
		out = append(out, packageManagerInfo{Name: "winget", Path: p, QueryPath: p, InstallPath: p})
	}
	if p, ok := a.lookTool("choco.exe"); ok {
		out = append(out, packageManagerInfo{Name: "choco", Path: p, QueryPath: p, InstallPath: p})
	}
	if p, ok := a.lookTool("scoop.cmd"); ok {
		out = append(out, packageManagerInfo{Name: "scoop", Path: p})
	}
	return out
}

// PackageManagers lists the detected package managers.
func (a *Adapter) PackageManagers(ctx context.Context) ([]contract.PackageManager, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapPackageManagers, err)
	}
	managers := a.detectPackageManagers()
	if len(managers) == 0 {
		return nil, contract.Unsupported(platformName, contract.CapPackageManagers,
			"no supported package manager found (winget, choco, scoop)")
	}
	out := make([]contract.PackageManager, 0, len(managers))
	for _, m := range managers {
		out = append(out, contract.PackageManager{Name: m.Name, Path: m.Path})
	}
	return out, nil
}

func (a *Adapter) queryCapableManager() (packageManagerInfo, bool) {
	for _, m := range a.detectPackageManagers() {
		if m.QueryPath != "" && (m.Name == "winget" || m.Name == "choco") {
			return m, true
		}
	}
	return packageManagerInfo{}, false
}

// PackageQuery reports whether an exact package id is installed. A valid
// package that is not installed is reported as status "not-installed".
func (a *Adapter) PackageQuery(ctx context.Context, name string) (contract.PackageInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.PackageInfo{}, ctxError(contract.CapPackageQuery, err)
	}
	if !packageNamePattern.MatchString(name) {
		return contract.PackageInfo{}, invalidArg("invalid package name")
	}
	manager, ok := a.queryCapableManager()
	if !ok {
		reason := "winget.exe and choco.exe not found"
		for _, m := range a.detectPackageManagers() {
			if m.Name == "scoop" {
				reason = "winget.exe and choco.exe not found; scoop requires cmd.exe or PowerShell, which the adapter does not invoke"
				break
			}
		}
		return contract.PackageInfo{}, contract.Unsupported(platformName, contract.CapPackageQuery, reason)
	}
	notInstalled := contract.PackageInfo{Name: name, Status: "not-installed", Manager: manager.Name}

	switch manager.Name {
	case "winget":
		res, e := a.runCommand(ctx, contract.CapPackageQuery, "winget.exe",
			[]string{"list", "--exact", "--id", name, "--disable-interactivity", "--accept-source-agreements"}, 0)
		output := string(res.Stdout)
		if e != nil {
			lower := strings.ToLower(output + "\n" + string(res.Stderr))
			if isNativeExit(e, wingetNoInstalledPackage) ||
				strings.Contains(lower, "no installed package found") ||
				strings.Contains(lower, "no package found") {
				return notInstalled, nil
			}
			return contract.PackageInfo{}, e
		}
		version, found := parseWingetList(output, name)
		if !found {
			return notInstalled, nil
		}
		return contract.PackageInfo{Name: name, Version: version, Status: "installed", Manager: manager.Name}, nil
	default: // choco
		res, e := a.runCommand(ctx, contract.CapPackageQuery, "choco.exe",
			[]string{"list", "--exact", name, "--limit-output"}, 0)
		if e != nil {
			return contract.PackageInfo{}, e
		}
		version, found := parseChocoList(string(res.Stdout), name)
		if !found {
			return notInstalled, nil
		}
		return contract.PackageInfo{Name: name, Version: version, Status: "installed", Manager: manager.Name}, nil
	}
}

// PackageInstall installs one package with winget or choco. It requires
// AllowPackageInstall and uses fixed argv; no shell or user supplied options
// are accepted.
func (a *Adapter) PackageInstall(ctx context.Context, name string) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", ctxError(contract.CapPackageInstall, err)
	}
	if !a.allowPackageInstall {
		return "", contract.Unsupported(platformName, contract.CapPackageInstall,
			"package installation is disabled (AllowPackageInstall=false)")
	}
	if !packageNamePattern.MatchString(name) {
		return "", invalidArg("invalid package name")
	}
	var manager packageManagerInfo
	found := false
	for _, m := range a.detectPackageManagers() {
		if m.InstallPath != "" && (m.Name == "winget" || m.Name == "choco") {
			manager = m
			found = true
			break
		}
	}
	if !found {
		return "", contract.Unsupported(platformName, contract.CapPackageInstall,
			"winget.exe and choco.exe not found; scoop requires cmd.exe or PowerShell, which the adapter does not invoke")
	}
	timeout := installTimeout
	if a.commandTimeout > timeout {
		timeout = a.commandTimeout
	}
	var args []string
	if manager.Name == "winget" {
		args = []string{"install", "--exact", "--id", name, "--silent",
			"--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity"}
	} else {
		args = []string{"install", name, "-y", "--no-progress", "--limit-output"}
	}
	if _, e := a.runCommand(ctx, contract.CapPackageInstall, manager.Name+".exe", args, timeout); e != nil {
		return "", e
	}
	return "package.install:" + name, nil
}

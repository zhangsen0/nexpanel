package mock

import (
	"context"
	"regexp"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

var packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`)

// PackageManagers returns the profile's synthetic package managers.
func (a *Adapter) PackageManagers(ctx context.Context) ([]contract.PackageManager, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapPackageManagers); e != nil {
		return nil, e
	}
	return append([]contract.PackageManager(nil), a.managers...), nil
}

// PackageQuery reports a synthetic installed package, or status
// "not-installed" for a valid unknown name.
func (a *Adapter) PackageQuery(ctx context.Context, name string) (contract.PackageInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapPackageQuery); e != nil {
		return contract.PackageInfo{}, e
	}
	if !packageNamePattern.MatchString(name) {
		return contract.PackageInfo{}, a.errf(errs.InvalidArgument, "invalid package name")
	}
	if p, ok := a.packages[name]; ok {
		return p, nil
	}
	manager := ""
	if len(a.managers) > 0 {
		manager = a.managers[0].Name
	}
	return contract.PackageInfo{Name: name, Status: "not-installed", Manager: manager}, nil
}

// PackageInstall simulates installing a package with the profile's manager.
// The mock always permits it (the real Linux adapter is disabled unless
// explicitly enabled and only supports apt-get).
func (a *Adapter) PackageInstall(ctx context.Context, name string) (string, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapPackageInstall); e != nil {
		return "", e
	}
	if !packageNamePattern.MatchString(name) {
		return "", a.errf(errs.InvalidArgument, "invalid package name")
	}
	if len(a.managers) == 0 {
		return "", contract.Unsupported(a.platform, contract.CapPackageInstall, "no package manager available")
	}
	if _, ok := a.packages[name]; !ok {
		a.packages[name] = contract.PackageInfo{
			Name:    name,
			Version: "1.0.0-mock",
			Status:  "installed",
			Manager: a.managers[0].Name,
		}
	}
	return "package.install:" + name, nil
}

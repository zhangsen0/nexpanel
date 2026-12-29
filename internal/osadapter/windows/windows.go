//go:build windows

// Package windows is the Windows OS adapter skeleton. It compiles for
// GOOS=windows and implements the safe, standard-library-only subset:
// identity, basic filesystem operations and network interface enumeration.
// Every other capability reports UNSUPPORTED with a clear reason so plugins
// can degrade gracefully. Native Win32/SCM/firewall support is future work.
package windows

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const platformName = "windows"

// Options configures the Windows adapter.
type Options struct {
	DataDir             string
	AllowPackageInstall bool
	CommandTimeout      time.Duration
}

// Adapter is the Windows skeleton implementation of contract.Adapter.
type Adapter struct {
	opts Options
}

var _ contract.Adapter = (*Adapter)(nil)

// New constructs the Windows skeleton adapter.
func New(opts Options) *Adapter {
	return &Adapter{opts: opts}
}

func unsupported(capability string) *errs.Error {
	return contract.Unsupported(platformName, capability, "not implemented in this build")
}

// Identity reports basic Windows identity information.
func (a *Adapter) Identity(ctx context.Context) (contract.OSIdentity, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.OSIdentity{}, ctxError(contract.CapIdentity, err)
	}
	hostname, _ := os.Hostname()
	return contract.OSIdentity{
		OS:       runtime.GOOS,
		Distro:   "windows",
		Version:  "unknown",
		Arch:     runtime.GOARCH,
		Hostname: hostname,
		Kernel:   "unknown",
		IsAdmin:  false,
	}, nil
}

// Capabilities reports the subset implemented by the skeleton.
func (a *Adapter) Capabilities(ctx context.Context) (contract.CapabilityReport, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.CapabilityReport{}, ctxError(contract.CapIdentity, err)
	}
	caps := make(map[string]contract.Capability, len(contract.AllCapabilityKeys()))
	for _, key := range contract.AllCapabilityKeys() {
		caps[key] = contract.Capability{Supported: false, Reason: "not implemented in this build"}
	}
	for _, key := range []string{
		contract.CapIdentity,
		contract.CapFilesystemList, contract.CapFilesystemStat, contract.CapFilesystemRead,
		contract.CapFilesystemWrite, contract.CapFilesystemMkdir, contract.CapFilesystemDelete,
		contract.CapFilesystemRename,
		contract.CapNetworkInterfaces,
	} {
		caps[key] = contract.Capability{Supported: true}
	}
	return contract.CapabilityReport{
		OS:           "windows",
		Distro:       "windows",
		Version:      "unknown",
		Arch:         runtime.GOARCH,
		Capabilities: caps,
	}, nil
}

// Metrics is not implemented by the skeleton.
func (a *Adapter) Metrics(ctx context.Context) (contract.Metrics, *errs.Error) {
	return contract.Metrics{}, unsupported(contract.CapMetrics)
}

// Disks is not implemented by the skeleton.
func (a *Adapter) Disks(ctx context.Context) ([]contract.DiskInfo, *errs.Error) {
	return nil, unsupported(contract.CapDisks)
}

func (a *Adapter) ProcessList(ctx context.Context, filter contract.ProcessFilter) ([]contract.ProcessInfo, *errs.Error) {
	return nil, unsupported(contract.CapProcessList)
}

func (a *Adapter) ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error {
	return unsupported(contract.CapProcessSignal)
}

func (a *Adapter) ServiceList(ctx context.Context) ([]contract.ServiceInfo, *errs.Error) {
	return nil, unsupported(contract.CapServiceList)
}

func (a *Adapter) ServiceControl(ctx context.Context, name, action string) *errs.Error {
	return unsupported(contract.CapServiceControl)
}

// NetworkRoutes is not implemented by the skeleton.
func (a *Adapter) NetworkRoutes(ctx context.Context) ([]contract.RouteInfo, *errs.Error) {
	return nil, unsupported(contract.CapNetworkRoutes)
}

func (a *Adapter) NetworkApply(ctx context.Context, plan contract.NetworkPlan) (string, *errs.Error) {
	return "", unsupported(contract.CapNetworkApply)
}

func (a *Adapter) FirewallStatus(ctx context.Context) (contract.FirewallInfo, *errs.Error) {
	return contract.FirewallInfo{}, unsupported(contract.CapFirewallStatus)
}

func (a *Adapter) FirewallApply(ctx context.Context, rules contract.FirewallRuleset) (string, *errs.Error) {
	return "", unsupported(contract.CapFirewallApply)
}

func (a *Adapter) SchedulerList(ctx context.Context) ([]contract.ScheduledTask, *errs.Error) {
	return nil, unsupported(contract.CapSchedulerList)
}

func (a *Adapter) SchedulerApply(ctx context.Context, task contract.ScheduledTask) *errs.Error {
	return unsupported(contract.CapSchedulerApply)
}

func (a *Adapter) PackageManagers(ctx context.Context) ([]contract.PackageManager, *errs.Error) {
	return nil, unsupported(contract.CapPackageManagers)
}

func (a *Adapter) PackageQuery(ctx context.Context, name string) (contract.PackageInfo, *errs.Error) {
	return contract.PackageInfo{}, unsupported(contract.CapPackageQuery)
}

func (a *Adapter) PackageInstall(ctx context.Context, name string) (string, *errs.Error) {
	return "", unsupported(contract.CapPackageInstall)
}

func ctxError(capability string, err error) *errs.Error {
	if err == context.DeadlineExceeded {
		e := errs.New(errs.TaskTimeout, capability+" timed out")
		e.Platform = platformName
		e.Retryable = true
		return e
	}
	e := errs.New(errs.TaskCancelled, capability+" was cancelled")
	e.Platform = platformName
	return e
}

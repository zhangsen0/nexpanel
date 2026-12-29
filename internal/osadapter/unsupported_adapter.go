package osadapter

import (
	"context"
	"io"
	"os"
	"runtime"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// unsupportedAdapter is returned on platforms without a native implementation
// (for example darwin). Every operation reports UNSUPPORTED with the platform.
type unsupportedAdapter struct {
	platform string
}

var _ Adapter = unsupportedAdapter{}

func (a unsupportedAdapter) platformName() string {
	if a.platform == "" {
		return runtime.GOOS
	}
	return a.platform
}

func (a unsupportedAdapter) unsupported(capability string) *errs.Error {
	return Unsupported(a.platformName(), capability, "no adapter build for this platform")
}

func (a unsupportedAdapter) Identity(ctx context.Context) (OSIdentity, *errs.Error) {
	return OSIdentity{}, a.unsupported(contract.CapIdentity)
}

func (a unsupportedAdapter) Capabilities(ctx context.Context) (CapabilityReport, *errs.Error) {
	report := CapabilityReport{
		OS:           a.platformName(),
		Capabilities: map[string]Capability{},
	}
	reason := "no adapter build for this platform"
	for _, key := range contract.AllCapabilityKeys() {
		report.Capabilities[key] = Capability{Supported: false, Reason: reason}
	}
	return report, nil
}

func (a unsupportedAdapter) Metrics(ctx context.Context) (Metrics, *errs.Error) {
	return Metrics{}, a.unsupported(contract.CapMetrics)
}

func (a unsupportedAdapter) Disks(ctx context.Context) ([]DiskInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapDisks)
}

func (a unsupportedAdapter) FilesystemList(ctx context.Context, dir string) ([]FileEntry, *errs.Error) {
	return nil, a.unsupported(contract.CapFilesystemList)
}

func (a unsupportedAdapter) FilesystemStat(ctx context.Context, path string) (FileEntry, *errs.Error) {
	return FileEntry{}, a.unsupported(contract.CapFilesystemStat)
}

func (a unsupportedAdapter) FilesystemRead(ctx context.Context, path string, offset, length int64) (io.ReadCloser, *errs.Error) {
	return nil, a.unsupported(contract.CapFilesystemRead)
}

func (a unsupportedAdapter) FilesystemWrite(ctx context.Context, path string, data io.Reader, mode os.FileMode) *errs.Error {
	return a.unsupported(contract.CapFilesystemWrite)
}

func (a unsupportedAdapter) FilesystemMkdir(ctx context.Context, path string, mode os.FileMode) *errs.Error {
	return a.unsupported(contract.CapFilesystemMkdir)
}

func (a unsupportedAdapter) FilesystemDelete(ctx context.Context, path string, recursive bool) *errs.Error {
	return a.unsupported(contract.CapFilesystemDelete)
}

func (a unsupportedAdapter) FilesystemRename(ctx context.Context, oldPath, newPath string) *errs.Error {
	return a.unsupported(contract.CapFilesystemRename)
}

func (a unsupportedAdapter) FilesystemPermissions(ctx context.Context, path string) (FilePermissions, *errs.Error) {
	return FilePermissions{}, a.unsupported(contract.CapFilesystemPermissionsRead)
}

func (a unsupportedAdapter) FilesystemSetPermissions(ctx context.Context, path string, perms FilePermissions) *errs.Error {
	return a.unsupported(contract.CapFilesystemPermissionsWrite)
}

func (a unsupportedAdapter) FilesystemACLRead(ctx context.Context, path string) ([]ACLEntry, *errs.Error) {
	return nil, a.unsupported(contract.CapFilesystemACLRead)
}

func (a unsupportedAdapter) FilesystemACLWrite(ctx context.Context, path string, entries []ACLEntry) *errs.Error {
	return a.unsupported(contract.CapFilesystemACLWrite)
}

func (a unsupportedAdapter) ProcessList(ctx context.Context, filter ProcessFilter) ([]ProcessInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapProcessList)
}

func (a unsupportedAdapter) ProcessSignal(ctx context.Context, pid int, signal string) *errs.Error {
	return a.unsupported(contract.CapProcessSignal)
}

func (a unsupportedAdapter) ServiceList(ctx context.Context) ([]ServiceInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapServiceList)
}

func (a unsupportedAdapter) ServiceControl(ctx context.Context, name, action string) *errs.Error {
	return a.unsupported(contract.CapServiceControl)
}

func (a unsupportedAdapter) NetworkInterfaces(ctx context.Context) ([]InterfaceInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapNetworkInterfaces)
}

func (a unsupportedAdapter) NetworkRoutes(ctx context.Context) ([]RouteInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapNetworkRoutes)
}

func (a unsupportedAdapter) NetworkApply(ctx context.Context, plan NetworkPlan) (string, *errs.Error) {
	return "", a.unsupported(contract.CapNetworkApply)
}

func (a unsupportedAdapter) NetworkConfirm(ctx context.Context, operationID string) *errs.Error {
	return a.unsupported(contract.CapNetworkApply)
}

func (a unsupportedAdapter) NetworkRollback(ctx context.Context, operationID string) *errs.Error {
	return a.unsupported(contract.CapNetworkApply)
}

func (a unsupportedAdapter) FirewallStatus(ctx context.Context) (FirewallInfo, *errs.Error) {
	return FirewallInfo{}, a.unsupported(contract.CapFirewallStatus)
}

func (a unsupportedAdapter) FirewallApply(ctx context.Context, rules FirewallRuleset) (string, *errs.Error) {
	return "", a.unsupported(contract.CapFirewallApply)
}

func (a unsupportedAdapter) FirewallConfirm(ctx context.Context, operationID string) *errs.Error {
	return a.unsupported(contract.CapFirewallApply)
}

func (a unsupportedAdapter) FirewallRollback(ctx context.Context, operationID string) *errs.Error {
	return a.unsupported(contract.CapFirewallApply)
}

func (a unsupportedAdapter) SchedulerList(ctx context.Context) ([]ScheduledTask, *errs.Error) {
	return nil, a.unsupported(contract.CapSchedulerList)
}

func (a unsupportedAdapter) SchedulerApply(ctx context.Context, task ScheduledTask) *errs.Error {
	return a.unsupported(contract.CapSchedulerApply)
}

func (a unsupportedAdapter) PackageManagers(ctx context.Context) ([]PackageManager, *errs.Error) {
	return nil, a.unsupported(contract.CapPackageManagers)
}

func (a unsupportedAdapter) PackageQuery(ctx context.Context, name string) (PackageInfo, *errs.Error) {
	return PackageInfo{}, a.unsupported(contract.CapPackageQuery)
}

func (a unsupportedAdapter) PackageInstall(ctx context.Context, name string) (string, *errs.Error) {
	return "", a.unsupported(contract.CapPackageInstall)
}

func (a unsupportedAdapter) Users(ctx context.Context) ([]UserInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapUserList)
}

func (a unsupportedAdapter) Groups(ctx context.Context) ([]GroupInfo, *errs.Error) {
	return nil, a.unsupported(contract.CapGroupList)
}

func (a unsupportedAdapter) UserApply(ctx context.Context, change UserChange) *errs.Error {
	return a.unsupported(contract.CapUserApply)
}

func (a unsupportedAdapter) GroupApply(ctx context.Context, change GroupChange) *errs.Error {
	return a.unsupported(contract.CapGroupApply)
}

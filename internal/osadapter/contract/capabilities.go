package contract

// Canonical capability keys reported in CapabilityReport. Every Adapter
// operation has a corresponding key; backend detection keys (for example
// "service.systemd" or "package.apt") are reported alongside them so plugins
// can explain why an operation is unavailable.
const (
	CapIdentity = "system.identity"
	CapMetrics  = "system.metrics"
	CapDisks    = "system.disks"

	CapFilesystemList             = "filesystem.list"
	CapFilesystemStat             = "filesystem.stat"
	CapFilesystemRead             = "filesystem.read"
	CapFilesystemWrite            = "filesystem.write"
	CapFilesystemMkdir            = "filesystem.mkdir"
	CapFilesystemDelete           = "filesystem.delete"
	CapFilesystemRename           = "filesystem.rename"
	CapFilesystemPermissionsRead  = "filesystem.permissions.read"
	CapFilesystemPermissionsWrite = "filesystem.permissions.write"
	CapFilesystemACLRead          = "filesystem.acl.read"
	CapFilesystemACLWrite         = "filesystem.acl.write"

	CapProcessList   = "process.list"
	CapProcessSignal = "process.signal"

	CapServiceList    = "service.list"
	CapServiceControl = "service.control"
	CapServiceSystemd = "service.systemd"
	CapServiceOpenRC  = "service.openrc"
	CapServiceSysV    = "service.sysv"
	CapServiceSC      = "service.sc"

	CapNetworkInterfaces = "network.interfaces"
	CapNetworkRoutes     = "network.routes"
	CapNetworkApply      = "network.apply"

	CapFirewallStatus    = "firewall.status"
	CapFirewallApply     = "firewall.apply"
	CapFirewallNftables  = "firewall.nftables"
	CapFirewallIptables  = "firewall.iptables"
	CapFirewallUFW       = "firewall.ufw"
	CapFirewallFirewalld = "firewall.firewalld"

	CapSchedulerList     = "scheduler.list"
	CapSchedulerApply    = "scheduler.apply"
	CapSchedulerCron     = "scheduler.cron"
	CapSchedulerSchtasks = "scheduler.schtasks"

	CapPackageManagers = "package.managers"
	CapPackageQuery    = "package.query"
	CapPackageInstall  = "package.install"
	CapPackageApt      = "package.apt"
	CapPackageDnf      = "package.dnf"
	CapPackageYum      = "package.yum"
	CapPackageApk      = "package.apk"
	CapPackagePacman   = "package.pacman"
	CapPackageWinget   = "package.winget"

	CapUserList   = "user.list"
	CapUserApply  = "user.apply"
	CapGroupList  = "group.list"
	CapGroupApply = "group.apply"
)

// AllCapabilityKeys returns every canonical capability key in stable order.
func AllCapabilityKeys() []string {
	return []string{
		CapIdentity, CapMetrics, CapDisks,
		CapFilesystemList, CapFilesystemStat, CapFilesystemRead,
		CapFilesystemWrite, CapFilesystemMkdir, CapFilesystemDelete,
		CapFilesystemRename, CapFilesystemPermissionsRead,
		CapFilesystemPermissionsWrite, CapFilesystemACLRead,
		CapFilesystemACLWrite,
		CapProcessList, CapProcessSignal,
		CapServiceList, CapServiceControl, CapServiceSystemd, CapServiceOpenRC,
		CapServiceSysV, CapServiceSC,
		CapNetworkInterfaces, CapNetworkRoutes, CapNetworkApply,
		CapFirewallStatus, CapFirewallApply, CapFirewallNftables,
		CapFirewallIptables, CapFirewallUFW, CapFirewallFirewalld,
		CapSchedulerList, CapSchedulerApply, CapSchedulerCron,
		CapSchedulerSchtasks,
		CapPackageManagers, CapPackageQuery, CapPackageInstall, CapPackageApt,
		CapPackageDnf, CapPackageYum, CapPackageApk, CapPackagePacman,
		CapPackageWinget,
		CapUserList, CapUserApply, CapGroupList, CapGroupApply,
	}
}

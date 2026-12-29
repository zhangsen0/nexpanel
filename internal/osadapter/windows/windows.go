//go:build windows

// Package windows implements the OS adapter for Windows. It uses the Go
// standard library, Win32 APIs (kernel32, advapi32, iphlpapi, psapi, ntdll)
// and a small, strictly allowlisted set of built-in command line tools
// (netsh.exe, schtasks.exe, winget.exe, choco.exe). External tools are always
// invoked with explicit argv through exec.CommandContext; no shell, cmd /c or
// PowerShell is ever used.
package windows

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// Options configures the Windows adapter.
type Options struct {
	// DataDir is used for adapter transaction state (pending network/firewall
	// rollbacks) and as the working directory for spawned tools when it
	// exists.
	DataDir string
	// AllowPackageInstall enables winget/choco installation. Disabled by
	// default; installation must still be approved and audited by the core.
	AllowPackageInstall bool
	// CommandTimeout bounds external commands. Zero means 15 seconds.
	CommandTimeout time.Duration
	// NetworkRollbackTimeout is the automatic rollback deadline for
	// NetworkApply when the caller does not confirm. Zero means 2 minutes.
	NetworkRollbackTimeout time.Duration
	// FirewallRollbackTimeout is the automatic rollback deadline for
	// FirewallApply. Zero means 2 minutes.
	FirewallRollbackTimeout time.Duration
	// ToolDirs overrides the directories searched for external tools. It
	// exists for tests; the default is a fixed set of system and package
	// manager directories.
	ToolDirs []string
}

// Adapter is the Windows implementation of contract.Adapter.
type Adapter struct {
	opts Options

	workDir                 string
	toolDirs                []string
	stateDir                string
	allowPackageInstall     bool
	commandTimeout          time.Duration
	networkRollbackTimeout  time.Duration
	firewallRollbackTimeout time.Duration

	adminOnce sync.Once
	adminVal  bool

	cpuMu   sync.Mutex
	cpuPrev systemTimes
	hasCPU  bool

	mu         sync.Mutex
	netPending map[string]*networkPending
	fwPending  map[string]*firewallPending

	fwManaged       []contract.FirewallRule
	fwManagedLoaded bool
	opSeq           uint64
}

var _ contract.Adapter = (*Adapter)(nil)

// New constructs a Windows adapter.
func New(opts Options) *Adapter {
	toolDirs := opts.ToolDirs
	if len(toolDirs) == 0 {
		toolDirs = defaultToolDirs()
	} else {
		clean := make([]string, 0, len(toolDirs))
		for _, dir := range toolDirs {
			if dir == "" || !filepath.IsAbs(dir) {
				continue
			}
			clean = append(clean, filepath.Clean(dir))
		}
		toolDirs = clean
	}
	workDir := ""
	if opts.DataDir != "" {
		if st, err := os.Stat(opts.DataDir); err == nil && st.IsDir() {
			if abs, err := filepath.Abs(opts.DataDir); err == nil {
				workDir = abs
			}
		}
	}
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultCommandTimeout
	}
	netTimeout := opts.NetworkRollbackTimeout
	if netTimeout <= 0 {
		netTimeout = defaultRollbackTimeout
	}
	fwTimeout := opts.FirewallRollbackTimeout
	if fwTimeout <= 0 {
		fwTimeout = defaultRollbackTimeout
	}
	a := &Adapter{
		opts:                    opts,
		workDir:                 workDir,
		toolDirs:                toolDirs,
		allowPackageInstall:     opts.AllowPackageInstall,
		commandTimeout:          timeout,
		networkRollbackTimeout:  netTimeout,
		firewallRollbackTimeout: fwTimeout,
		netPending:              map[string]*networkPending{},
		fwPending:               map[string]*firewallPending{},
	}
	if opts.DataDir != "" {
		if abs, err := filepath.Abs(opts.DataDir); err == nil {
			a.stateDir = filepath.Join(abs, "osadapter-windows")
		}
	}
	// Restore pending transaction timers from disk. Failures are ignored: the
	// in-memory maps remain authoritative for this process.
	a.loadPendingTransactions()
	return a
}

func (a *Adapter) isAdmin() bool {
	a.adminOnce.Do(func() {
		a.adminVal = currentProcessElevated()
	})
	return a.adminVal
}

// Identity reports the Windows version/build, hostname, architecture and
// elevation status.
func (a *Adapter) Identity(ctx context.Context) (contract.OSIdentity, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.OSIdentity{}, ctxError(contract.CapIdentity, err)
	}
	hostname, _ := os.Hostname()
	v := readWindowsVersion()
	version := formatWinVersion(v.major, v.minor, v.build)
	return contract.OSIdentity{
		OS:       runtime.GOOS,
		Distro:   "windows",
		Version:  version,
		Arch:     runtime.GOARCH,
		Hostname: hostname,
		Kernel:   version,
		IsAdmin:  a.isAdmin(),
	}, nil
}

// Capabilities detects the available tools and reports the capability matrix.
func (a *Adapter) Capabilities(ctx context.Context) (contract.CapabilityReport, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.CapabilityReport{}, ctxError(contract.CapIdentity, err)
	}
	caps := make(map[string]contract.Capability, len(contract.AllCapabilityKeys()))
	set := func(key string, supported bool, reason string) {
		caps[key] = contract.Capability{Supported: supported, Reason: reason}
	}

	// Linux-only backends are never available.
	for _, key := range []string{
		contract.CapServiceSystemd, contract.CapServiceOpenRC, contract.CapServiceSysV,
		contract.CapFirewallNftables, contract.CapFirewallIptables,
		contract.CapFirewallUFW, contract.CapFirewallFirewalld,
		contract.CapSchedulerCron,
		contract.CapPackageApt, contract.CapPackageDnf, contract.CapPackageYum,
		contract.CapPackageApk, contract.CapPackagePacman,
	} {
		set(key, false, "not available on windows")
	}

	// Win32 API backed operations.
	for _, key := range []string{
		contract.CapIdentity, contract.CapMetrics, contract.CapDisks,
		contract.CapFilesystemList, contract.CapFilesystemStat, contract.CapFilesystemRead,
		contract.CapFilesystemWrite, contract.CapFilesystemMkdir, contract.CapFilesystemDelete,
		contract.CapFilesystemRename,
		contract.CapFilesystemPermissionsRead, contract.CapFilesystemPermissionsWrite,
		contract.CapFilesystemACLRead, contract.CapFilesystemACLWrite,
		contract.CapProcessList, contract.CapProcessSignal,
		contract.CapNetworkInterfaces, contract.CapNetworkRoutes,
	} {
		set(key, true, "")
	}
	// Service Control Manager is part of advapi32 and always present.
	set(contract.CapServiceSC, true, "")
	set(contract.CapServiceList, true, "")
	set(contract.CapServiceControl, true, "")

	_, hasNetsh := a.lookTool("netsh.exe")
	if hasNetsh {
		set(contract.CapNetworkApply, true, "")
		set(contract.CapFirewallStatus, true, "")
		set(contract.CapFirewallApply, true, "")
	} else {
		reason := "netsh.exe not found"
		set(contract.CapNetworkApply, false, reason)
		set(contract.CapFirewallStatus, false, reason)
		set(contract.CapFirewallApply, false, reason)
	}

	// Local accounts and groups through netapi32. Listing is generally
	// available to authenticated users; apply operations require an elevated
	// administrator token and are reported unsupported (with a reason) when
	// the current process is not elevated.
	if netapiAvailable() {
		set(contract.CapUserList, true, "")
		set(contract.CapGroupList, true, "")
		if a.isAdmin() {
			set(contract.CapUserApply, true, "")
			set(contract.CapGroupApply, true, "")
		} else {
			reason := "administrator privileges are required"
			set(contract.CapUserApply, false, reason)
			set(contract.CapGroupApply, false, reason)
		}
	} else {
		reason := "netapi32.dll unavailable"
		set(contract.CapUserList, false, reason)
		set(contract.CapGroupList, false, reason)
		set(contract.CapUserApply, false, reason)
		set(contract.CapGroupApply, false, reason)
	}

	_, hasSchtasks := a.lookTool("schtasks.exe")
	if hasSchtasks {
		set(contract.CapSchedulerSchtasks, true, "")
		set(contract.CapSchedulerList, true, "")
		set(contract.CapSchedulerApply, true, "")
	} else {
		set(contract.CapSchedulerSchtasks, false, "schtasks.exe not found")
		set(contract.CapSchedulerList, false, "schtasks.exe not found")
		set(contract.CapSchedulerApply, false, "schtasks.exe not found")
	}

	managers := a.detectPackageManagers()
	found := map[string]bool{}
	queryOK := false
	for _, m := range managers {
		found[m.Name] = true
		if m.Name == "winget" || m.Name == "choco" {
			queryOK = true
		}
	}
	set(contract.CapPackageWinget, found["winget"], toolReason(found["winget"], "winget.exe"))
	if len(managers) > 0 {
		set(contract.CapPackageManagers, true, "")
	} else {
		set(contract.CapPackageManagers, false, "no supported package manager found (winget, choco, scoop)")
	}
	if queryOK {
		set(contract.CapPackageQuery, true, "")
	} else {
		set(contract.CapPackageQuery, false, "winget.exe and choco.exe not found (scoop requires a shell and is not used)")
	}
	switch {
	case !a.allowPackageInstall:
		set(contract.CapPackageInstall, false, "package installation is disabled (AllowPackageInstall=false)")
	case found["winget"] || found["choco"]:
		set(contract.CapPackageInstall, true, "")
	default:
		set(contract.CapPackageInstall, false, "winget.exe and choco.exe not found")
	}

	// Guarantee every canonical key is present even if a new key is added.
	for _, key := range contract.AllCapabilityKeys() {
		if _, ok := caps[key]; !ok {
			set(key, false, "not available on windows")
		}
	}

	v := readWindowsVersion()
	return contract.CapabilityReport{
		OS:           runtime.GOOS,
		Distro:       "windows",
		Version:      formatWinVersion(v.major, v.minor, v.build),
		Arch:         runtime.GOARCH,
		Capabilities: caps,
	}, nil
}

func toolReason(found bool, tool string) string {
	if found {
		return ""
	}
	return tool + " not found"
}

func ctxError(capability string, err error) *errs.Error {
	if errors.Is(err, context.DeadlineExceeded) {
		e := errs.New(errs.TaskTimeout, capability+" timed out")
		e.Platform = platformName
		e.Retryable = true
		return e
	}
	e := errs.New(errs.TaskCancelled, capability+" was cancelled")
	e.Platform = platformName
	return e
}

//go:build linux

// Package linux implements the OS adapter for Linux using /proc, /sys, the Go
// standard library and a small, strictly allowlisted set of external tools.
// External tools are always invoked with explicit argv through
// exec.CommandContext; no shell is ever used.
package linux

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	platformName          = "linux"
	defaultCommandTimeout = 15 * time.Second
	installTimeout        = 10 * time.Minute
	maxCommandOutput      = 256 * 1024
	maxReadLength         = 4 * 1024 * 1024
)

// Options configures the Linux adapter.
type Options struct {
	// Root confines filesystem operations. Empty means "/". All virtual
	// paths are interpreted relative to Root (so "/" maps to Root). When a
	// path is already physically under Root it is accepted as-is as well.
	Root string
	// DataDir is used as the working directory for spawned tools when it
	// exists; otherwise "/" is used.
	DataDir string
	// AllowPackageInstall enables package installation through the detected
	// supported manager. Disabled by default.
	AllowPackageInstall bool
	// CommandTimeout bounds external commands. Zero means 15 seconds.
	CommandTimeout time.Duration
	// ToolDirs overrides the directories searched for external tools. It
	// exists for tests; the default is the fixed system PATH allowlist.
	ToolDirs []string
	// NetworkRollbackTimeout bounds how long an applied network transaction
	// stays active before it is automatically rolled back unless confirmed.
	// Zero falls back to RollbackTimeout, then to 120 seconds.
	NetworkRollbackTimeout time.Duration
	// FirewallRollbackTimeout bounds how long an applied firewall transaction
	// stays active before it is automatically rolled back unless confirmed.
	// Zero falls back to RollbackTimeout, then to 120 seconds.
	FirewallRollbackTimeout time.Duration
	// RollbackTimeout is a convenience default for both network and firewall
	// automatic rollback. Zero means 120 seconds.
	RollbackTimeout time.Duration
}

// Adapter is the Linux implementation of contract.Adapter.
type Adapter struct {
	root                    string
	workDir                 string
	toolDirs                []string
	allowPackageInstall     bool
	commandTimeout          time.Duration
	networkRollbackTimeout  time.Duration
	firewallRollbackTimeout time.Duration

	cpuMu   sync.Mutex
	cpuPrev cpuSample
	hasCPUP bool
	cpuPct  float64

	txMu        sync.Mutex
	networkTxs  map[string]*networkTransaction
	firewallTxs map[string]*firewallTransaction
}

var _ contract.Adapter = (*Adapter)(nil)

// New constructs a Linux adapter.
func New(opts Options) *Adapter {
	root := opts.Root
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	toolDirs := opts.ToolDirs
	if len(toolDirs) == 0 {
		toolDirs = strings.Split(defaultToolPath, ":")
	}
	workDir := "/"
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
	networkTimeout := opts.NetworkRollbackTimeout
	if networkTimeout <= 0 {
		networkTimeout = opts.RollbackTimeout
	}
	if networkTimeout <= 0 {
		networkTimeout = defaultRollbackTimeout
	}
	firewallTimeout := opts.FirewallRollbackTimeout
	if firewallTimeout <= 0 {
		firewallTimeout = opts.RollbackTimeout
	}
	if firewallTimeout <= 0 {
		firewallTimeout = defaultRollbackTimeout
	}
	return &Adapter{
		root:                    root,
		workDir:                 workDir,
		toolDirs:                append([]string(nil), toolDirs...),
		allowPackageInstall:     opts.AllowPackageInstall,
		commandTimeout:          timeout,
		networkRollbackTimeout:  networkTimeout,
		firewallRollbackTimeout: firewallTimeout,
		networkTxs:              map[string]*networkTransaction{},
		firewallTxs:             map[string]*firewallTransaction{},
	}
}

// Identity reads /etc/os-release and kernel/host information.
func (a *Adapter) Identity(ctx context.Context) (contract.OSIdentity, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.OSIdentity{}, a.ctxError(contract.CapIdentity, err)
	}
	rel := a.readOSReleaseFile()
	hostname, _ := os.Hostname()
	kernel := readTrimmed(a.root + "/proc/sys/kernel/osrelease")
	if kernel == "" {
		kernel = "unknown"
	}
	version := rel["VERSION_ID"]
	if version == "" {
		version = rel["BUILD_ID"]
	}
	return contract.OSIdentity{
		OS:       runtime.GOOS,
		Distro:   rel["ID"],
		Version:  version,
		Arch:     runtime.GOARCH,
		Hostname: hostname,
		Kernel:   kernel,
		IsAdmin:  os.Geteuid() == 0,
	}, nil
}

// Capabilities detects installed tools and reports the capability matrix.
func (a *Adapter) Capabilities(ctx context.Context) (contract.CapabilityReport, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.CapabilityReport{}, a.ctxError(contract.CapIdentity, err)
	}
	rel := a.readOSReleaseFile()
	caps := map[string]contract.Capability{}

	set := func(key string, supported bool, reason string) {
		caps[key] = contract.Capability{Supported: supported, Reason: reason}
	}
	// Windows-only backends are never available.
	for _, key := range []string{
		contract.CapServiceSC, contract.CapSchedulerSchtasks, contract.CapPackageWinget,
	} {
		set(key, false, "not available on linux")
	}

	// Core procfs/sysfs backed operations.
	for _, key := range []string{
		contract.CapIdentity, contract.CapMetrics, contract.CapDisks,
		contract.CapFilesystemList, contract.CapFilesystemStat, contract.CapFilesystemRead,
		contract.CapFilesystemWrite, contract.CapFilesystemMkdir, contract.CapFilesystemDelete,
		contract.CapFilesystemRename, contract.CapFilesystemPermissionsRead,
		contract.CapFilesystemPermissionsWrite, contract.CapProcessList, contract.CapProcessSignal,
		contract.CapNetworkInterfaces, contract.CapNetworkRoutes,
	} {
		set(key, true, "")
	}
	_, hasGetfacl := a.lookTool("getfacl")
	_, hasSetfacl := a.lookTool("setfacl")
	set(contract.CapFilesystemACLRead, hasGetfacl, toolReason(hasGetfacl, "getfacl"))
	set(contract.CapFilesystemACLWrite, hasSetfacl, toolReason(hasSetfacl, "setfacl"))

	// Services.
	_, hasSystemctl := a.lookTool("systemctl")
	_, hasOpenRC := a.lookTool("rc-service")
	_, hasSysV := a.lookTool("service")
	set(contract.CapServiceSystemd, hasSystemctl, toolReason(hasSystemctl, "systemctl"))
	set(contract.CapServiceOpenRC, hasOpenRC, toolReason(hasOpenRC, "rc-service"))
	set(contract.CapServiceSysV, hasSysV, toolReason(hasSysV, "service"))
	if hasSystemctl || hasOpenRC || hasSysV {
		set(contract.CapServiceList, true, "")
		set(contract.CapServiceControl, true, "")
	} else {
		reason := "no supported service manager found (systemctl, rc-service, service)"
		set(contract.CapServiceList, false, reason)
		set(contract.CapServiceControl, false, reason)
	}

	// Network changes use the ip tool with JSON snapshots and a
	// confirm/rollback transaction in the adapter.
	if ok, reason := a.networkApplySupport(ctx); ok {
		set(contract.CapNetworkApply, true, "")
	} else {
		set(contract.CapNetworkApply, false, reason)
	}

	// Firewall status detection.
	_, hasNft := a.lookTool("nft")
	_, hasIptables := a.lookTool("iptables")
	_, hasUFW := a.lookTool("ufw")
	_, hasFirewallCmd := a.lookTool("firewall-cmd")
	set(contract.CapFirewallNftables, hasNft, toolReason(hasNft, "nft"))
	set(contract.CapFirewallIptables, hasIptables, toolReason(hasIptables, "iptables"))
	set(contract.CapFirewallUFW, hasUFW, toolReason(hasUFW, "ufw"))
	set(contract.CapFirewallFirewalld, hasFirewallCmd, toolReason(hasFirewallCmd, "firewall-cmd"))
	if hasNft || hasIptables || hasUFW || hasFirewallCmd {
		set(contract.CapFirewallStatus, true, "")
	} else {
		set(contract.CapFirewallStatus, false, "no supported firewall tool found (nft, iptables, ufw, firewall-cmd)")
	}
	backend, hasBackend := a.detectFirewallBackend()
	switch {
	case hasBackend && (backend.name == "nftables" || backend.name == "iptables"):
		set(contract.CapFirewallApply, true, "")
	case hasBackend:
		set(contract.CapFirewallApply, false, "firewall apply supports nftables and iptables only; detected "+backend.name)
	default:
		set(contract.CapFirewallApply, false, "no supported firewall tool found (nft, iptables)")
	}

	// Scheduler: listing parses cron configuration; applying manages
	// NexPanel-owned fragments under /etc/cron.d.
	hasCronConfig := dirExists(a.hostPath("/etc/cron.d")) || fileExists(a.hostPath("/etc/crontab"))
	hasCronTool := false
	for _, tool := range []string{"cron", "crond", "crontab"} {
		if _, ok := a.lookTool(tool); ok {
			hasCronTool = true
			break
		}
	}
	set(contract.CapSchedulerCron, hasCronConfig || hasCronTool, "no cron configuration or cron tool found")
	set(contract.CapSchedulerList, hasCronConfig, "no cron configuration found")
	if ok, reason := a.schedulerApplySupport(); ok {
		set(contract.CapSchedulerApply, true, "")
	} else {
		set(contract.CapSchedulerApply, false, reason)
	}

	// Package managers.
	managers := a.detectPackageManagers()
	hasManager := len(managers) > 0
	queryOK := false
	installOK := false
	found := map[string]bool{}
	for _, m := range managers {
		found[m.Name] = true
		if m.QueryPath != "" {
			queryOK = true
		}
		if m.Path != "" && a.allowPackageInstall {
			installOK = true
		}
	}
	set(contract.CapPackageApt, found["apt"], toolReason(found["apt"], "apt-get"))
	set(contract.CapPackageDnf, found["dnf"], toolReason(found["dnf"], "dnf"))
	set(contract.CapPackageYum, found["yum"], toolReason(found["yum"], "yum"))
	set(contract.CapPackageApk, found["apk"], toolReason(found["apk"], "apk"))
	set(contract.CapPackagePacman, found["pacman"], toolReason(found["pacman"], "pacman"))
	managersReason := "no supported package manager found (apt-get, dnf, yum, apk, pacman)"
	set(contract.CapPackageManagers, hasManager, managersReason)
	set(contract.CapPackageQuery, queryOK, "no package query tool found (dpkg-query, rpm, apk, pacman)")
	if installOK {
		set(contract.CapPackageInstall, true, "")
	} else if !a.allowPackageInstall {
		set(contract.CapPackageInstall, false, "package installation is disabled (AllowPackageInstall=false)")
	} else {
		set(contract.CapPackageInstall, false, managersReason)
	}

	// Local account databases and shadow-utils mutation tools.
	if fileExists(a.hostPath("/etc/passwd")) {
		set(contract.CapUserList, true, "")
	} else {
		set(contract.CapUserList, false, "passwd file not found (/etc/passwd)")
	}
	if fileExists(a.hostPath("/etc/group")) {
		set(contract.CapGroupList, true, "")
	} else {
		set(contract.CapGroupList, false, "group file not found (/etc/group)")
	}
	if missing := a.missingAccountTools(userApplyTools); len(missing) == 0 {
		set(contract.CapUserApply, true, "")
	} else {
		set(contract.CapUserApply, false, accountMissingToolsReason(missing))
	}
	if missing := a.missingAccountTools(groupApplyTools); len(missing) == 0 {
		set(contract.CapGroupApply, true, "")
	} else {
		set(contract.CapGroupApply, false, accountMissingToolsReason(missing))
	}

	return contract.CapabilityReport{
		OS:           runtime.GOOS,
		Distro:       rel["ID"],
		Version:      rel["VERSION_ID"],
		Arch:         runtime.GOARCH,
		Capabilities: caps,
	}, nil
}

func toolReason(found bool, tool string) string {
	if found {
		return ""
	}
	return tool + " binary not found"
}

// readOSReleaseFile reads <root>/etc/os-release, falling back to the host
// file when the confined root does not contain one (useful for tests).
func (a *Adapter) readOSReleaseFile() map[string]string {
	confined := a.hostPath("/etc/os-release")
	if fileExists(confined) {
		return readOSRelease(confined)
	}
	return readOSRelease("/etc/os-release")
}

func readOSRelease(path string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		out[key] = val
	}
	return out
}

func readTrimmed(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func parseUint(s string) uint64 {
	v, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return v
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

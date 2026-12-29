// Package mock provides a deterministic, side-effect free OS adapter for the
// SDK development host, tests and examples. It never touches the real host:
// its filesystem is confined to a temporary root and every other capability
// is backed by synthetic, profile selected data.
package mock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// DefaultProfile is used when Options.Profile is empty.
const DefaultProfile = "linux-debian"

// defaultNow fixes the clock so repeated runs are byte-for-byte deterministic.
var defaultNow = func() time.Time {
	return time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
}

// Options configures the mock adapter.
type Options struct {
	// DataDir is the confined filesystem root. Empty creates a temporary
	// directory that is removed by Close.
	DataDir string
	// Profile selects the simulated OS: linux-debian, linux-ubuntu,
	// linux-alpine, linux-rhel or windows. Unknown values fall back to
	// linux-debian.
	Profile string
	// Now replaces the deterministic clock when set.
	Now func() time.Time
	// Files seeds the confined filesystem with virtual absolute paths.
	Files map[string][]byte
}

// Adapter is a deterministic in-memory OS adapter.
type Adapter struct {
	mu       sync.Mutex
	root     string
	ownsRoot bool
	initErr  *errs.Error

	profile   *profile
	platform  string
	now       func() time.Time
	faults    map[string]*errs.Error
	processes []contract.ProcessInfo
	services  []contract.ServiceInfo
	ifaces    []contract.InterfaceInfo
	routes    []contract.RouteInfo
	disks     []contract.DiskInfo
	firewall  contract.FirewallInfo
	tasks     []contract.ScheduledTask
	managers  []contract.PackageManager
	packages  map[string]contract.PackageInfo
	caps      map[string]contract.Capability
	revision  int

	// Pending transactional mutations created by NetworkApply and
	// FirewallApply. Confirm commits (drops) an entry; rollback restores the
	// captured snapshot and drops it.
	pendingNetwork  map[string]networkSnapshot
	pendingFirewall map[string]firewallSnapshot

	// In-memory permission and ACL overrides keyed by canonical virtual path.
	// Entries that are not present are derived from the underlying mock
	// filesystem entry (mode, owner and group from the selected profile).
	filePermissions map[string]contract.FilePermissions
	fileACLs        map[string][]contract.ACLEntry

	// Deterministic in-memory local accounts. passwords only records whether
	// a password is set; password values are never stored or returned.
	users     []contract.UserInfo
	groups    []contract.GroupInfo
	passwords map[string]bool
}

var _ contract.Adapter = (*Adapter)(nil)

// New constructs a mock adapter for the selected profile.
func New(opts Options) *Adapter {
	a := &Adapter{
		faults: map[string]*errs.Error{},
		now:    opts.Now,
	}
	if a.now == nil {
		a.now = defaultNow
	}
	key := opts.Profile
	if key == "" {
		key = DefaultProfile
	}
	p, ok := buildProfile(key)
	if !ok {
		p, _ = buildProfile(DefaultProfile)
	}
	a.profile = p
	a.platform = p.identity.OS
	a.caps = buildCapabilities(p)

	root := opts.DataDir
	if root == "" {
		dir, err := os.MkdirTemp("", "nexpanel-mock-*")
		if err != nil {
			a.initErr = a.errf(errs.OSOperationFailed, "mock filesystem root unavailable")
			a.initErr.Platform = a.platform
		} else {
			root = dir
			a.ownsRoot = true
		}
	} else {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			a.initErr = a.errf(errs.OSOperationFailed, "mock filesystem root unavailable")
			a.initErr.Platform = a.platform
		}
	}
	if root != "" {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
	}
	a.root = root

	a.processes = cloneProcesses(p.processes)
	a.services = append([]contract.ServiceInfo(nil), p.services...)
	a.ifaces = cloneInterfaces(p.interfaces)
	a.routes = append([]contract.RouteInfo(nil), p.routes...)
	a.disks = append([]contract.DiskInfo(nil), p.disks...)
	a.firewall = contract.FirewallInfo{
		Backend: p.firewall.Backend,
		Enabled: p.firewall.Enabled,
		Rules:   cloneRules(p.firewall.Rules),
	}
	a.tasks = append([]contract.ScheduledTask(nil), p.tasks...)
	a.managers = append([]contract.PackageManager(nil), p.managers...)
	a.packages = make(map[string]contract.PackageInfo, len(p.packages))
	for k, v := range p.packages {
		a.packages[k] = v
	}
	a.filePermissions = map[string]contract.FilePermissions{}
	a.fileACLs = map[string][]contract.ACLEntry{}
	a.users, a.groups = seedAccountState(p)
	a.passwords = map[string]bool{}

	if a.initErr == nil && len(opts.Files) > 0 {
		a.mu.Lock()
		a.initErr = a.seedLocked(opts.Files)
		a.mu.Unlock()
	}
	return a
}

// DataDir returns the confined filesystem root.
func (a *Adapter) DataDir() string { return a.root }

// Close removes a temporary root created by New. It is a no-op when DataDir
// was supplied by the caller.
func (a *Adapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ownsRoot && a.root != "" {
		err := os.RemoveAll(a.root)
		a.ownsRoot = false
		a.root = ""
		return err
	}
	return nil
}

// SetFault injects a fault for an operation name, wildcard ("all", "denied",
// "unsupported", "timeout") or "disk.full" (filesystem writes and mkdir).
// Passing a nil error clears the fault.
func (a *Adapter) SetFault(name string, err *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		delete(a.faults, name)
		return
	}
	cp := *err
	a.faults[name] = &cp
}

func (a *Adapter) faultLocked(op string) *errs.Error {
	if e, ok := a.faults[op]; ok && e != nil {
		cp := *e
		return &cp
	}
	if op == contract.CapFilesystemWrite || op == contract.CapFilesystemMkdir || op == contract.CapFilesystemRename {
		if e, ok := a.faults["disk.full"]; ok && e != nil {
			cp := *e
			return &cp
		}
	}
	for _, key := range []string{"all", "denied", "unsupported", "timeout"} {
		if e, ok := a.faults[key]; ok && e != nil {
			cp := *e
			return &cp
		}
	}
	return nil
}

// Identity returns the synthetic profile identity.
func (a *Adapter) Identity(ctx context.Context) (contract.OSIdentity, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapIdentity); e != nil {
		return contract.OSIdentity{}, e
	}
	return a.profile.identity, nil
}

// Capabilities returns the profile capability matrix.
func (a *Adapter) Capabilities(ctx context.Context) (contract.CapabilityReport, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapIdentity); e != nil {
		return contract.CapabilityReport{}, e
	}
	caps := make(map[string]contract.Capability, len(a.caps))
	for k, v := range a.caps {
		caps[k] = v
	}
	return contract.CapabilityReport{
		OS:           a.profile.identity.OS,
		Distro:       a.profile.identity.Distro,
		Version:      a.profile.identity.Version,
		Arch:         a.profile.identity.Arch,
		Capabilities: caps,
	}, nil
}

func buildCapabilities(p *profile) map[string]contract.Capability {
	caps := make(map[string]contract.Capability, len(contract.AllCapabilityKeys()))
	for _, key := range contract.AllCapabilityKeys() {
		caps[key] = contract.Capability{Supported: false, Reason: "not present in mock profile " + p.key}
	}
	setTrue := func(keys ...string) {
		for _, k := range keys {
			caps[k] = contract.Capability{Supported: true}
		}
	}
	setTrue(
		contract.CapIdentity, contract.CapMetrics, contract.CapDisks,
		contract.CapFilesystemList, contract.CapFilesystemStat, contract.CapFilesystemRead,
		contract.CapFilesystemWrite, contract.CapFilesystemMkdir, contract.CapFilesystemDelete,
		contract.CapFilesystemRename, contract.CapFilesystemPermissionsRead,
		contract.CapFilesystemPermissionsWrite, contract.CapFilesystemACLRead,
		contract.CapFilesystemACLWrite, contract.CapProcessList, contract.CapProcessSignal,
		contract.CapServiceList, contract.CapServiceControl,
		contract.CapNetworkInterfaces, contract.CapNetworkRoutes, contract.CapNetworkApply,
		contract.CapFirewallStatus, contract.CapFirewallApply,
		contract.CapSchedulerList, contract.CapSchedulerApply,
		contract.CapPackageManagers, contract.CapPackageQuery, contract.CapPackageInstall,
		contract.CapUserList, contract.CapUserApply, contract.CapGroupList, contract.CapGroupApply,
	)
	switch p.serviceManager {
	case "systemd":
		setTrue(contract.CapServiceSystemd)
	case "openrc":
		setTrue(contract.CapServiceOpenRC)
	case "sysv":
		setTrue(contract.CapServiceSysV)
	case "sc":
		setTrue(contract.CapServiceSC)
	}
	switch p.firewallBackend {
	case "nftables":
		setTrue(contract.CapFirewallNftables)
	case "iptables":
		setTrue(contract.CapFirewallIptables)
	case "ufw":
		setTrue(contract.CapFirewallUFW)
	case "firewalld":
		setTrue(contract.CapFirewallFirewalld)
	}
	switch p.schedulerMgr {
	case "cron":
		setTrue(contract.CapSchedulerCron)
	case "schtasks":
		setTrue(contract.CapSchedulerSchtasks)
	}
	for _, m := range p.managers {
		switch m.Name {
		case "apt":
			setTrue(contract.CapPackageApt)
		case "dnf":
			setTrue(contract.CapPackageDnf)
		case "yum":
			setTrue(contract.CapPackageYum)
		case "apk":
			setTrue(contract.CapPackageApk)
		case "pacman":
			setTrue(contract.CapPackagePacman)
		case "winget":
			setTrue(contract.CapPackageWinget)
		}
	}
	return caps
}

// Metrics returns deterministic synthetic metrics for the profile. Only the
// timestamp follows the configured clock.
func (a *Adapter) Metrics(ctx context.Context) (contract.Metrics, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapMetrics); e != nil {
		return contract.Metrics{}, e
	}
	m := a.profile.metrics
	m.Timestamp = a.now()
	m.ProcessCount = len(a.processes)
	m.DiskTotal, m.DiskUsed = 0, 0
	for _, d := range a.disks {
		m.DiskTotal += d.Total
		m.DiskUsed += d.Used
	}
	if m.DiskTotal > 0 {
		m.DiskPercent = float64(m.DiskUsed) / float64(m.DiskTotal) * 100
	}
	return m, nil
}

// Disks returns the profile's synthetic disks.
func (a *Adapter) Disks(ctx context.Context) ([]contract.DiskInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapDisks); e != nil {
		return nil, e
	}
	return append([]contract.DiskInfo(nil), a.disks...), nil
}

func (a *Adapter) ctxOrFaultLocked(ctx context.Context, op string) *errs.Error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			e := a.errf(errs.TaskTimeout, op+" timed out")
			e.Retryable = true
			return e
		}
		return a.errf(errs.TaskCancelled, op+" was cancelled")
	}
	return a.faultLocked(op)
}

func cloneProcesses(in []contract.ProcessInfo) []contract.ProcessInfo {
	out := make([]contract.ProcessInfo, len(in))
	copy(out, in)
	return out
}

func cloneInterfaces(in []contract.InterfaceInfo) []contract.InterfaceInfo {
	out := make([]contract.InterfaceInfo, len(in))
	for i, iface := range in {
		out[i] = iface
		out[i].Addresses = append([]string(nil), iface.Addresses...)
	}
	return out
}

func cloneRules(in []any) []any {
	out := make([]any, len(in))
	for i, r := range in {
		if m, ok := r.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for k, v := range m {
				cp[k] = v
			}
			out[i] = cp
		} else {
			out[i] = r
		}
	}
	return out
}

// seedLocked writes initial files into the confined root.
func (a *Adapter) seedLocked(files map[string][]byte) *errs.Error {
	if a.initErr != nil {
		return a.initErr
	}
	for name, data := range files {
		if name == "" {
			continue
		}
		if !strings.HasPrefix(name, "/") {
			name = "/" + name
		}
		virtual, physical, e := a.mapPath(name)
		if e != nil {
			return e
		}
		if virtual == "/" || physical == a.root {
			return a.invalidPath("cannot seed the filesystem root")
		}
		if _, e := a.ensureParentForSeed(filepath.Dir(physical)); e != nil {
			return e
		}
		if err := os.WriteFile(physical, data, 0o644); err != nil {
			return a.mockFailed(contract.CapFilesystemWrite, err)
		}
	}
	return nil
}

// SeedFiles writes files into the confined filesystem. Relative paths are
// treated as virtual paths rooted at "/".
func (a *Adapter) SeedFiles(files map[string][]byte) *errs.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.initErr != nil {
		return a.initErr
	}
	return a.seedLocked(files)
}

func (a *Adapter) ensureParentForSeed(parent string) (string, *errs.Error) {
	parent = filepath.Clean(parent)
	if parent == a.root {
		return parent, nil
	}
	if !withinRoot(parent, a.root) {
		return "", a.invalidPath("path resolves outside the allowed filesystem root")
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", a.mockFailed(contract.CapFilesystemMkdir, err)
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", a.mockFailed(contract.CapFilesystemMkdir, err)
	}
	if !withinRoot(resolved, a.root) {
		return "", a.invalidPath("path resolves outside the allowed filesystem root")
	}
	return resolved, nil
}

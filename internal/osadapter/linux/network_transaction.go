//go:build linux

package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	maxNetworkAddresses = 64
	maxNetworkDNS       = 8
	minNetworkMTU       = 576
	maxNetworkMTU       = 9000
	maxNetworkComment   = 256
)

var interfaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:@-]{0,14}$`)

type ipLinkInfo struct {
	IfName string `json:"ifname"`
	MTU    int    `json:"mtu"`
}

type ipAddrInfo struct {
	Family    string `json:"family"`
	Local     string `json:"local"`
	PrefixLen int    `json:"prefixlen"`
	Scope     string `json:"scope"`
}

type ipAddrDoc struct {
	IfName   string       `json:"ifname"`
	AddrInfo []ipAddrInfo `json:"addr_info"`
}

type ipRouteEntry struct {
	Dst     string `json:"dst"`
	Gateway string `json:"gateway"`
	Dev     string `json:"dev"`
	Metric  int    `json:"metric"`
}

type networkRoute struct {
	Family  int
	Gateway string
	Dev     string
	Metric  int
}

type resolvSnapshot struct {
	Existed    bool
	IsSymlink  bool
	LinkTarget string
	Mode       os.FileMode
	Content    []byte
}

type networkSnapshot struct {
	Interface string
	MTU       int
	Addresses []string
	Routes    []networkRoute
	Resolv    resolvSnapshot
}

type networkTransaction struct {
	snapshot networkSnapshot
	timer    *time.Timer
	done     bool
}

func canonicalCIDR(raw string) (string, bool) {
	ip, ipnet, err := net.ParseCIDR(raw)
	if err != nil {
		return "", false
	}
	ones, bits := ipnet.Mask.Size()
	if bits == 0 || ones < 0 {
		return "", false
	}
	return ip.String() + "/" + strconv.Itoa(ones), true
}

func validateNetworkPlan(plan contract.NetworkPlan) *errs.Error {
	if !interfaceNamePattern.MatchString(plan.Interface) {
		return invalidArg("invalid network interface name")
	}
	if len(plan.Addresses) > maxNetworkAddresses {
		return invalidArg("too many addresses (maximum %d)", maxNetworkAddresses)
	}
	if len(plan.DNS) > maxNetworkDNS {
		return invalidArg("too many DNS servers (maximum %d)", maxNetworkDNS)
	}
	if plan.MTU != 0 && (plan.MTU < minNetworkMTU || plan.MTU > maxNetworkMTU) {
		return invalidArg("MTU must be 0 or between %d and %d", minNetworkMTU, maxNetworkMTU)
	}
	if len(plan.Comment) > maxNetworkComment || hasControlChars(plan.Comment) {
		return invalidArg("invalid network plan comment")
	}
	hasIPv4, hasIPv6 := false, false
	for _, raw := range plan.Addresses {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return invalidArg("invalid address %q: expected CIDR", raw)
		}
		ip, _, err := net.ParseCIDR(raw)
		if err != nil {
			return invalidArg("invalid address %q: expected CIDR", raw)
		}
		if ip.To4() != nil {
			hasIPv4 = true
		} else {
			hasIPv6 = true
		}
	}
	if plan.Gateway != "" {
		ip := net.ParseIP(plan.Gateway)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return invalidArg("invalid gateway IP %q", plan.Gateway)
		}
		if len(plan.Addresses) > 0 {
			if ip.To4() != nil && !hasIPv4 {
				return invalidArg("gateway family does not match any configured address")
			}
			if ip.To4() == nil && !hasIPv6 {
				return invalidArg("gateway family does not match any configured address")
			}
		}
	}
	for _, raw := range plan.DNS {
		ip := net.ParseIP(raw)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return invalidArg("invalid DNS server IP %q", raw)
		}
	}
	if len(plan.Addresses) == 0 && plan.Gateway == "" && len(plan.DNS) == 0 && plan.MTU == 0 {
		return invalidArg("network plan does not specify any change")
	}
	return nil
}

func ipJSONUnsupported(res commandResult) bool {
	msg := strings.ToLower(string(res.Stderr) + "\n" + string(res.Stdout))
	for _, needle := range []string{
		"unknown option", "invalid option", "option \"-j\"", "option -j",
		"unknown command", "usage:",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (a *Adapter) runIP(ctx context.Context, capability string, args ...string) (commandResult, *errs.Error) {
	return a.runCommand(ctx, capability, "ip", args, 0)
}

func (a *Adapter) networkApplySupport(ctx context.Context) (bool, string) {
	if _, ok := a.lookTool("ip"); !ok {
		return false, "ip binary not found"
	}
	res, e := a.runCommand(ctx, contract.CapNetworkApply, "ip", []string{"-j", "link", "show"}, 0)
	if e != nil {
		if ipJSONUnsupported(res) {
			return false, "ip does not support JSON output (-j)"
		}
		if e.Code == errs.Unsupported {
			return false, "ip binary not found"
		}
		return false, "ip JSON capability check failed"
	}
	var links []ipLinkInfo
	if err := json.Unmarshal(res.Stdout, &links); err != nil {
		return false, "ip does not support JSON output (-j)"
	}
	return true, ""
}

func (a *Adapter) captureNetworkSnapshot(ctx context.Context, iface string) (networkSnapshot, *errs.Error) {
	capability := contract.CapNetworkApply
	snap := networkSnapshot{Interface: iface}

	linkRes, e := a.runIP(ctx, capability, "-j", "link", "show")
	if e != nil {
		if ipJSONUnsupported(linkRes) {
			return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
		}
		return networkSnapshot{}, e
	}
	var links []ipLinkInfo
	if err := json.Unmarshal(linkRes.Stdout, &links); err != nil {
		return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
	}
	found := false
	for _, link := range links {
		if link.IfName == iface {
			snap.MTU = link.MTU
			found = true
			break
		}
	}
	if !found {
		return networkSnapshot{}, notFoundErr("network interface %q not found", iface)
	}

	addrRes, e := a.runIP(ctx, capability, "-j", "addr", "show")
	if e != nil {
		if ipJSONUnsupported(addrRes) {
			return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
		}
		return networkSnapshot{}, e
	}
	var addrDocs []ipAddrDoc
	if err := json.Unmarshal(addrRes.Stdout, &addrDocs); err != nil {
		return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
	}
	for _, doc := range addrDocs {
		if doc.IfName != iface {
			continue
		}
		for _, info := range doc.AddrInfo {
			if info.Family != "inet" && info.Family != "inet6" {
				continue
			}
			if info.Scope != "" && info.Scope != "global" {
				continue
			}
			cidr, ok := canonicalCIDR(fmt.Sprintf("%s/%d", info.Local, info.PrefixLen))
			if !ok {
				continue
			}
			snap.Addresses = append(snap.Addresses, cidr)
		}
	}

	for _, req := range []struct {
		family int
		args   []string
	}{
		{4, []string{"-j", "route", "show", "default"}},
		{6, []string{"-j", "-6", "route", "show", "default"}},
	} {
		routeRes, e := a.runIP(ctx, capability, req.args...)
		if e != nil {
			if ipJSONUnsupported(routeRes) {
				return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
			}
			return networkSnapshot{}, e
		}
		var entries []ipRouteEntry
		if err := json.Unmarshal(routeRes.Stdout, &entries); err != nil {
			return networkSnapshot{}, contract.Unsupported(platformName, capability, "ip does not support JSON output (-j)")
		}
		for _, entry := range entries {
			if entry.Dst != "" && entry.Dst != "default" {
				continue
			}
			route := networkRoute{Family: req.family, Dev: entry.Dev, Metric: entry.Metric}
			if entry.Gateway != "" && net.ParseIP(entry.Gateway) != nil {
				route.Gateway = entry.Gateway
			}
			if route.Dev == "" && route.Gateway == "" {
				continue
			}
			if route.Dev != "" && !interfaceNamePattern.MatchString(route.Dev) {
				continue
			}
			snap.Routes = append(snap.Routes, route)
		}
	}

	resolv, e := a.captureResolvSnapshot(capability)
	if e != nil {
		return networkSnapshot{}, e
	}
	snap.Resolv = resolv
	return snap, nil
}

func (a *Adapter) captureResolvSnapshot(capability string) (resolvSnapshot, *errs.Error) {
	path := a.hostPath("/etc/resolv.conf")
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			return resolvSnapshot{}, nil
		}
		return resolvSnapshot{}, fsErr(capability, err)
	}
	snap := resolvSnapshot{Existed: true, Mode: info.Mode().Perm()}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return resolvSnapshot{}, fsErr(capability, err)
		}
		snap.IsSymlink = true
		snap.LinkTarget = target
		return snap, nil
	}
	if !info.Mode().IsRegular() {
		return resolvSnapshot{}, invalidArg("/etc/resolv.conf is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return resolvSnapshot{}, fsErr(capability, err)
	}
	snap.Content = data
	return snap, nil
}

func renderResolvConf(dns []string) []byte {
	var b strings.Builder
	b.WriteString("# Managed by NexPanel. Do not edit.\n")
	for _, server := range dns {
		b.WriteString("nameserver ")
		b.WriteString(server)
		b.WriteString("\n")
	}
	return []byte(b.String())
}

func networkApplyCommands(plan contract.NetworkPlan, snap networkSnapshot) [][]string {
	var cmds [][]string
	if plan.MTU > 0 {
		cmds = append(cmds, []string{"link", "set", "dev", plan.Interface, "mtu", strconv.Itoa(plan.MTU)})
	}
	if len(plan.Addresses) > 0 {
		desired := make([]string, 0, len(plan.Addresses))
		desiredSet := map[string]bool{}
		for _, raw := range plan.Addresses {
			cidr, ok := canonicalCIDR(raw)
			if !ok || desiredSet[cidr] {
				continue
			}
			desiredSet[cidr] = true
			desired = append(desired, cidr)
		}
		for _, cidr := range desired {
			cmds = append(cmds, []string{"addr", "replace", cidr, "dev", plan.Interface})
		}
		for _, old := range snap.Addresses {
			if !desiredSet[old] {
				cmds = append(cmds, []string{"addr", "del", old, "dev", plan.Interface})
			}
		}
	}
	if plan.Gateway != "" {
		ip := net.ParseIP(plan.Gateway)
		if ip != nil && ip.To4() == nil {
			cmds = append(cmds,
				[]string{"-6", "route", "flush", "default"},
				[]string{"-6", "route", "replace", "default", "via", plan.Gateway, "dev", plan.Interface},
			)
		} else {
			cmds = append(cmds,
				[]string{"route", "flush", "default"},
				[]string{"route", "replace", "default", "via", plan.Gateway, "dev", plan.Interface},
			)
		}
	}
	return cmds
}

func networkRouteCommand(r networkRoute) []string {
	var args []string
	if r.Family == 6 {
		args = []string{"-6", "route", "replace", "default"}
	} else {
		args = []string{"route", "replace", "default"}
	}
	if r.Gateway != "" {
		args = append(args, "via", r.Gateway)
	}
	if r.Dev != "" {
		args = append(args, "dev", r.Dev)
	}
	if r.Metric > 0 {
		args = append(args, "metric", strconv.Itoa(r.Metric))
	}
	return args
}

func networkRestoreCommands(snap networkSnapshot) [][]string {
	if snap.Interface == "" {
		return nil
	}
	cmds := [][]string{
		{"-4", "addr", "flush", "dev", snap.Interface, "scope", "global"},
		{"-6", "addr", "flush", "dev", snap.Interface, "scope", "global"},
	}
	for _, addr := range snap.Addresses {
		cmds = append(cmds, []string{"addr", "replace", addr, "dev", snap.Interface})
	}
	cmds = append(cmds,
		[]string{"route", "flush", "default"},
		[]string{"-6", "route", "flush", "default"},
	)
	for _, r := range snap.Routes {
		cmds = append(cmds, networkRouteCommand(r))
	}
	if snap.MTU > 0 {
		cmds = append(cmds, []string{"link", "set", "dev", snap.Interface, "mtu", strconv.Itoa(snap.MTU)})
	}
	return cmds
}

func (a *Adapter) restoreResolvSnapshot(ctx context.Context, snap resolvSnapshot) *errs.Error {
	capability := contract.CapNetworkApply
	virtual := "/etc/resolv.conf"
	if !snap.Existed {
		return a.removeManagedFile(ctx, capability, virtual)
	}
	if snap.IsSymlink {
		physical := a.hostPath(virtual)
		parent := filepath.Dir(physical)
		resolvedParent, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return fsErr(capability, err)
		}
		if !a.withinRoot(resolvedParent) {
			return symlinkEscape(capability)
		}
		target := filepath.Join(resolvedParent, "resolv.conf")
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOENT) {
			return fsErr(capability, err)
		}
		if err := os.Symlink(snap.LinkTarget, target); err != nil {
			return fsErr(capability, err)
		}
		return nil
	}
	mode := snap.Mode.Perm()
	if mode == 0 {
		mode = 0o644
	}
	return a.writeManagedFile(ctx, capability, virtual, snap.Content, mode, false)
}

func (a *Adapter) restoreNetworkSnapshot(ctx context.Context, snap networkSnapshot) *errs.Error {
	var firstErr *errs.Error
	for _, args := range networkRestoreCommands(snap) {
		if _, e := a.runIP(ctx, contract.CapNetworkApply, args...); e != nil && firstErr == nil {
			firstErr = e
		}
	}
	if e := a.restoreResolvSnapshot(ctx, snap.Resolv); e != nil && firstErr == nil {
		firstErr = e
	}
	if firstErr != nil {
		return firstErr
	}
	return nil
}

// NetworkApply validates and applies a structured network plan, snapshots the
// previous state and returns an operation ID. The change stays active until
// NetworkConfirm or until the rollback timer expires. Any apply failure
// restores the snapshot before returning the structured error.
func (a *Adapter) NetworkApply(ctx context.Context, plan contract.NetworkPlan) (string, *errs.Error) {
	capability := contract.CapNetworkApply
	if err := ctx.Err(); err != nil {
		return "", a.ctxError(capability, err)
	}
	if e := validateNetworkPlan(plan); e != nil {
		return "", e
	}
	if _, ok := a.lookTool("ip"); !ok {
		return "", contract.Unsupported(platformName, capability, "ip binary not found")
	}
	snap, e := a.captureNetworkSnapshot(ctx, plan.Interface)
	if e != nil {
		return "", e
	}
	for _, args := range networkApplyCommands(plan, snap) {
		if _, e := a.runIP(ctx, capability, args...); e != nil {
			_ = a.restoreNetworkSnapshot(context.Background(), snap)
			return "", e
		}
	}
	if len(plan.DNS) > 0 {
		mode := os.FileMode(0o644)
		if snap.Resolv.Existed && !snap.Resolv.IsSymlink && snap.Resolv.Mode.Perm() != 0 {
			mode = snap.Resolv.Mode.Perm()
		}
		if e := a.writeManagedFile(ctx, capability, "/etc/resolv.conf", renderResolvConf(plan.DNS), mode, false); e != nil {
			_ = a.restoreNetworkSnapshot(context.Background(), snap)
			return "", e
		}
	}
	id := newOperationID("net")
	tx := &networkTransaction{snapshot: snap}
	a.txMu.Lock()
	if a.networkTxs == nil {
		a.networkTxs = map[string]*networkTransaction{}
	}
	a.networkTxs[id] = tx
	tx.timer = time.AfterFunc(a.networkRollbackTimeout, func() { a.autoRollbackNetwork(id) })
	a.txMu.Unlock()
	return id, nil
}

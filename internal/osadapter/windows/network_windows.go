//go:build windows

package windows

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// NetworkInterfaces enumerates interfaces with the standard net package and
// joins per-interface octet counters from GetIfTable. Counters are the 32-bit
// MIB_IFROW values and can wrap at 4 GiB.
func (a *Adapter) NetworkInterfaces(ctx context.Context) ([]contract.InterfaceInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapNetworkInterfaces, err)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkInterfaces, "net.Interfaces")
	}
	counters := map[uint32]ifRow{}
	if raw, err := getIfTable(); err == nil {
		for _, row := range parseIfTable(raw) {
			counters[row.Index] = row
		}
	}
	out := make([]contract.InterfaceInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		addresses := make([]string, 0, len(addrs))
		for _, addr := range addrs {
			addresses = append(addresses, addr.String())
		}
		c := counters[uint32(iface.Index)]
		out = append(out, contract.InterfaceInfo{
			Name:      iface.Name,
			MAC:       strings.ToLower(iface.HardwareAddr.String()),
			Up:        iface.Flags&net.FlagUp != 0,
			MTU:       iface.MTU,
			Addresses: addresses,
			RxBytes:   uint64(c.InOctets),
			TxBytes:   uint64(c.OutOctets),
		})
	}
	return out, nil
}

// NetworkRoutes lists IPv4 and IPv6 routes with GetIpForwardTable2, which is
// locale independent.
func (a *Adapter) NetworkRoutes(ctx context.Context) ([]contract.RouteInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, ctxError(contract.CapNetworkRoutes, err)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkRoutes, "net.Interfaces")
	}
	names := make(map[uint32]string, len(ifaces))
	for _, iface := range ifaces {
		names[uint32(iface.Index)] = iface.Name
	}
	raw, err := getIpForwardTable2()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkRoutes, nativeError(err))
	}
	return parseForwardTable2(raw, names), nil
}

// netSnapshot is the restorable part of an interface configuration.
type netSnapshot struct {
	Interface string   `json:"interface"`
	MTU       int      `json:"mtu"`
	Addresses []string `json:"addresses"`
	Gateways  []string `json:"gateways"`
	DNS       []string `json:"dns"`
}

// getNetworkSnapshot reads addresses, gateways, DNS servers and MTU for one
// interface via GetAdaptersAddresses.
func getNetworkSnapshot(ifaceName string) (netSnapshot, bool, error) {
	snap := netSnapshot{Interface: ifaceName}
	buf, err := getAdaptersAddresses(afUnspec, gaaFlagIncludePrefix|gaaFlagIncludeGateways|gaaFlagSkipAnycast|gaaFlagSkipMulticast)
	if err != nil {
		return snap, false, err
	}
	defer runtime.KeepAlive(buf)
	if len(buf) < int(unsafe.Sizeof(ipAdapterAddresses{})) {
		return snap, false, errors.New("adapter buffer too small")
	}
	head := (*ipAdapterAddresses)(unsafe.Pointer(&buf[0]))
	seenAdapter := 0
	for aa := head; aa != nil && seenAdapter < 4096; aa = aa.Next {
		seenAdapter++
		name := utf16PtrToString(aa.FriendlyName)
		if name != ifaceName {
			continue
		}
		if aa.Mtu != 0 && aa.Mtu != 0xFFFFFFFF {
			snap.MTU = int(aa.Mtu)
		}
		seenAddr := 0
		for u := aa.FirstUnicastAddress; u != nil && seenAddr < 1024; u = u.Next {
			seenAddr++
			ip, ok := sockaddrIP(u.Address.Sockaddr, u.Address.SockaddrLength)
			if !ok || ip == nil {
				continue
			}
			if ip.IsLinkLocalUnicast() {
				// APIPA/link-local addresses are auto-configured and not
				// meaningful static configuration to snapshot or restore.
				continue
			}
			prefix := int(u.OnLinkPrefixLength)
			bits := 128
			if ip4 := ip.To4(); ip4 != nil {
				ip = ip4
				bits = 32
			}
			if prefix < 0 || prefix > bits {
				continue
			}
			snap.Addresses = append(snap.Addresses, ip.String()+"/"+strconv.Itoa(prefix))
		}
		for d := aa.FirstDnsServerAddress; d != nil; d = d.Next {
			if ip, ok := sockaddrIP(d.Address.Sockaddr, d.Address.SockaddrLength); ok && ip != nil {
				snap.DNS = append(snap.DNS, ip.String())
			}
		}
		for g := aa.FirstGatewayAddress; g != nil; g = g.Next {
			if ip, ok := sockaddrIP(g.Address.Sockaddr, g.Address.SockaddrLength); ok && ip != nil && !ip.IsUnspecified() {
				snap.Gateways = append(snap.Gateways, ip.String())
			}
		}
		return snap, true, nil
	}
	return snap, false, nil
}

func runNetsh(ctx context.Context, a *Adapter, capability string, args ...string) *errs.Error {
	_, e := a.runCommand(ctx, capability, "netsh.exe", args, 0)
	return e
}

type ipPrefix struct {
	IP     net.IP
	Prefix int
	Text   string
}

func parsePrefixList(addrs []string) []ipPrefix {
	out := make([]ipPrefix, 0, len(addrs))
	for _, raw := range addrs {
		ip, ipnet, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err != nil || ip == nil || ipnet == nil {
			continue
		}
		ones, bits := ipnet.Mask.Size()
		if bits == 0 {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			if bits != 32 {
				continue
			}
			ip = v4
		}
		out = append(out, ipPrefix{IP: ip, Prefix: ones, Text: ip.String() + "/" + strconv.Itoa(ones)})
	}
	return out
}

func splitPrefixes(in []ipPrefix) (v4, v6 []ipPrefix) {
	for _, p := range in {
		if p.IP.To4() != nil {
			v4 = append(v4, p)
		} else {
			v6 = append(v6, p)
		}
	}
	return v4, v6
}

func splitIPStrings(in []string) (v4, v6 []net.IP) {
	for _, raw := range in {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			continue
		}
		if v4ip := ip.To4(); v4ip != nil {
			v4 = append(v4, v4ip)
		} else {
			v6 = append(v6, ip)
		}
	}
	return v4, v6
}

func samePrefixSet(list []ipPrefix) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, p := range list {
		set[p.Text] = true
	}
	return set
}

// networkApplyCommands performs the actual mutations for a normalized plan.
// Every value was validated by normalizeNetworkPlan. No shell is involved.
func (a *Adapter) networkApplyCommands(ctx context.Context, plan contract.NetworkPlan, prev netSnapshot) *errs.Error {
	planV4, planV6 := splitPrefixes(parsePrefixList(plan.Addresses))
	prevV4, prevV6 := splitPrefixes(parsePrefixList(prev.Addresses))
	prevGateV4, _ := splitIPStrings(prev.Gateways)
	planIP := net.ParseIP(plan.Gateway)
	planGateV4 := planIP != nil && planIP.To4() != nil
	planGateV6 := planIP != nil && planIP.To4() == nil

	if len(planV4) > 0 {
		gateway := ""
		if planGateV4 {
			gateway = plan.Gateway
		} else if len(prevGateV4) > 0 {
			gateway = prevGateV4[0].String()
		}
		if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetAddressArgs(plan.Interface, planV4[0].IP.String(), planV4[0].Prefix, gateway)...); e != nil {
			return e
		}
		for _, p := range planV4[1:] {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4AddAddressArgs(plan.Interface, p.IP.String(), p.Prefix)...); e != nil {
				return e
			}
		}
		newSet := samePrefixSet(planV4)
		for i, old := range prevV4 {
			if i == 0 || newSet[old.Text] {
				continue
			}
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4DeleteAddressArgs(plan.Interface, old.IP.String())...); e != nil {
				return e
			}
		}
	} else if planGateV4 {
		if len(prevV4) > 0 {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetAddressArgs(plan.Interface, prevV4[0].IP.String(), prevV4[0].Prefix, plan.Gateway)...); e != nil {
				return e
			}
		} else {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshAddDefaultRouteArgs(plan.Interface, "ipv4", plan.Gateway)...); e != nil {
				return e
			}
		}
	}

	if len(planV6) > 0 {
		if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6SetAddressArgs(plan.Interface, planV6[0].Text)...); e != nil {
			return e
		}
		for _, p := range planV6[1:] {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6AddAddressArgs(plan.Interface, p.Text)...); e != nil {
				return e
			}
		}
		newSet := samePrefixSet(planV6)
		for _, old := range prevV6 {
			if newSet[old.Text] {
				continue
			}
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6DeleteAddressArgs(plan.Interface, old.Text)...); e != nil {
				return e
			}
		}
	}
	if planGateV6 {
		if e := runNetsh(ctx, a, contract.CapNetworkApply, netshAddDefaultRouteArgs(plan.Interface, "ipv6", plan.Gateway)...); e != nil {
			return e
		}
	}

	dnsV4, dnsV6 := splitIPStrings(plan.DNS)
	if len(dnsV4) > 0 {
		if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetDNSArgs(plan.Interface, dnsV4[0].String())...); e != nil {
			return e
		}
		for i, d := range dnsV4[1:] {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4AddDNSArgs(plan.Interface, d.String(), i+2)...); e != nil {
				return e
			}
		}
	}
	if len(dnsV6) > 0 {
		if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6SetDNSArgs(plan.Interface, dnsV6[0].String())...); e != nil {
			return e
		}
		for i, d := range dnsV6[1:] {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6AddDNSArgs(plan.Interface, d.String(), i+2)...); e != nil {
				return e
			}
		}
	}
	if plan.MTU > 0 {
		for _, family := range []string{"ipv4", "ipv6"} {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshSetMTUArgs(plan.Interface, family, plan.MTU)...); e != nil {
				return e
			}
		}
	}
	return nil
}

// networkRestoreCommands restores the snapshot captured before the plan was
// applied. The current configuration is read first so a partially applied plan
// can also be rolled back safely.
func (a *Adapter) networkRestoreCommands(ctx context.Context, plan contract.NetworkPlan, prev netSnapshot) *errs.Error {
	cur, ok, err := getNetworkSnapshot(plan.Interface)
	if err != nil || !ok {
		return contract.Failed(platformName, contract.CapNetworkApply, "snapshot_unavailable")
	}
	planV4, planV6 := splitPrefixes(parsePrefixList(plan.Addresses))
	curV4, curV6 := splitPrefixes(parsePrefixList(cur.Addresses))
	prevV4, prevV6 := splitPrefixes(parsePrefixList(prev.Addresses))
	_, prevGateV6 := splitIPStrings(prev.Gateways)
	prevGateV4, _ := splitIPStrings(prev.Gateways)
	planIP := net.ParseIP(plan.Gateway)
	planGateV4 := planIP != nil && planIP.To4() != nil
	planGateV6 := planIP != nil && planIP.To4() == nil

	if len(planV4) > 0 {
		if len(prevV4) > 0 {
			gateway := ""
			if len(prevGateV4) > 0 {
				gateway = prevGateV4[0].String()
			}
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetAddressArgs(plan.Interface, prevV4[0].IP.String(), prevV4[0].Prefix, gateway)...); e != nil {
				return e
			}
			for _, p := range prevV4[1:] {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4AddAddressArgs(plan.Interface, p.IP.String(), p.Prefix)...); e != nil {
					return e
				}
			}
			prevSet := samePrefixSet(prevV4)
			for i, c := range curV4 {
				if i == 0 || prevSet[c.Text] {
					continue
				}
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4DeleteAddressArgs(plan.Interface, c.IP.String())...); e != nil {
					return e
				}
			}
		} else {
			for _, c := range curV4 {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4DeleteAddressArgs(plan.Interface, c.IP.String())...); e != nil {
					return e
				}
			}
		}
	} else if planGateV4 {
		if len(prevV4) > 0 {
			gateway := ""
			if len(prevGateV4) > 0 {
				gateway = prevGateV4[0].String()
			}
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetAddressArgs(plan.Interface, prevV4[0].IP.String(), prevV4[0].Prefix, gateway)...); e != nil {
				return e
			}
		} else {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshDeleteDefaultRouteArgs(plan.Interface, "ipv4", plan.Gateway)...); e != nil {
				return e
			}
			for _, gw := range prevGateV4 {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshAddDefaultRouteArgs(plan.Interface, "ipv4", gw.String())...); e != nil {
					return e
				}
			}
		}
	}

	if len(planV6) > 0 {
		if len(prevV6) > 0 {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6SetAddressArgs(plan.Interface, prevV6[0].Text)...); e != nil {
				return e
			}
			for _, p := range prevV6[1:] {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6AddAddressArgs(plan.Interface, p.Text)...); e != nil {
					return e
				}
			}
			prevSet := samePrefixSet(prevV6)
			for _, c := range curV6 {
				if prevSet[c.Text] {
					continue
				}
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6DeleteAddressArgs(plan.Interface, c.Text)...); e != nil {
					return e
				}
			}
		} else {
			for _, c := range curV6 {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6DeleteAddressArgs(plan.Interface, c.Text)...); e != nil {
					return e
				}
			}
		}
	}
	if planGateV6 {
		// Remove the default route that was added, then restore previous ones.
		_ = runNetsh(ctx, a, contract.CapNetworkApply, netshDeleteDefaultRouteArgs(plan.Interface, "ipv6", plan.Gateway)...)
		for _, gw := range prevGateV6 {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshAddDefaultRouteArgs(plan.Interface, "ipv6", gw.String())...); e != nil {
				return e
			}
		}
	}

	planDNSV4, planDNSV6 := splitIPStrings(plan.DNS)
	prevDNSV4, prevDNSV6 := splitIPStrings(prev.DNS)
	if len(planDNSV4) > 0 {
		if len(prevDNSV4) > 0 {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4SetDNSArgs(plan.Interface, prevDNSV4[0].String())...); e != nil {
				return e
			}
			for i, d := range prevDNSV4[1:] {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV4AddDNSArgs(plan.Interface, d.String(), i+2)...); e != nil {
					return e
				}
			}
		} else {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, "interface", "ipv4", "delete", "dns", "name="+plan.Interface, "address=all"); e != nil {
				return e
			}
		}
	}
	if len(planDNSV6) > 0 {
		if len(prevDNSV6) > 0 {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6SetDNSArgs(plan.Interface, prevDNSV6[0].String())...); e != nil {
				return e
			}
			for i, d := range prevDNSV6[1:] {
				if e := runNetsh(ctx, a, contract.CapNetworkApply, netshV6AddDNSArgs(plan.Interface, d.String(), i+2)...); e != nil {
					return e
				}
			}
		} else {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, "interface", "ipv6", "delete", "dnsservers", "name="+plan.Interface, "address=all"); e != nil {
				return e
			}
		}
	}
	if plan.MTU > 0 && prev.MTU > 0 && prev.MTU != plan.MTU {
		for _, family := range []string{"ipv4", "ipv6"} {
			if e := runNetsh(ctx, a, contract.CapNetworkApply, netshSetMTUArgs(plan.Interface, family, prev.MTU)...); e != nil {
				return e
			}
		}
	}
	return nil
}

// NetworkApply validates a structured plan, snapshots the current interface
// configuration, applies the changes with netsh, and arms an automatic
// rollback timer. Confirm commits; Rollback (or the timer) restores.
func (a *Adapter) NetworkApply(ctx context.Context, plan contract.NetworkPlan) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", ctxError(contract.CapNetworkApply, err)
	}
	norm, e := normalizeNetworkPlan(plan)
	if e != nil {
		return "", e
	}
	if _, ok := a.lookTool("netsh.exe"); !ok {
		return "", contract.Unsupported(platformName, contract.CapNetworkApply, "netsh.exe not found")
	}
	if e := a.requireAdmin(contract.CapNetworkApply); e != nil {
		return "", e
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", contract.Failed(platformName, contract.CapNetworkApply, "net.Interfaces")
	}
	found := false
	var ifaceMTU int
	for _, iface := range ifaces {
		if iface.Name == norm.Interface {
			found = true
			ifaceMTU = iface.MTU
			break
		}
	}
	if !found {
		e := errs.New(errs.NotFound, "interface not found")
		e.Platform = platformName
		return "", e
	}
	snap, ok, err := getNetworkSnapshot(norm.Interface)
	if err != nil {
		return "", contract.Failed(platformName, contract.CapNetworkApply, nativeError(err))
	}
	if !ok {
		snap = netSnapshot{Interface: norm.Interface, MTU: ifaceMTU}
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if e := a.networkApplyCommands(ctx, norm, snap); e != nil {
		rbCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		rbErr := a.networkRestoreCommands(rbCtx, norm, snap)
		cancel()
		if rbErr != nil {
			return "", contract.Failed(platformName, contract.CapNetworkApply, "rollback_incomplete")
		}
		return "", e
	}
	a.opSeq++
	id := fmt.Sprintf("network.apply:%d-%d", time.Now().UnixNano(), a.opSeq)
	pending := &networkPending{
		ID:       id,
		Deadline: time.Now().Add(a.networkRollbackTimeout),
		Plan:     norm,
		Previous: snap,
	}
	a.netPending[id] = pending
	if err := a.persistNetworkPending(pending); err != nil {
		// Persistence is best effort for rollback across restarts; the
		// in-memory timer still protects the live operation.
		_ = err
	}
	a.scheduleNetworkRollback(pending)
	return id, nil
}

// NetworkConfirm commits a pending network operation and cancels its rollback
// timer.
func (a *Adapter) NetworkConfirm(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapNetworkApply, err)
	}
	if !validOperationID(operationID) {
		e := errs.New(errs.NotFound, "network operation not found")
		e.Platform = platformName
		return e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.netPending[operationID]
	if p == nil {
		e := errs.New(errs.NotFound, "network operation not found or already confirmed")
		e.Platform = platformName
		return e
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	delete(a.netPending, operationID)
	a.removeNetworkPending(operationID)
	return nil
}

// NetworkRollback restores the snapshot captured by NetworkApply.
func (a *Adapter) NetworkRollback(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapNetworkApply, err)
	}
	if !validOperationID(operationID) {
		e := errs.New(errs.NotFound, "network operation not found")
		e.Platform = platformName
		return e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.netPending[operationID]
	if p == nil {
		e := errs.New(errs.NotFound, "network operation not found or already confirmed")
		e.Platform = platformName
		return e
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	if e := a.networkRestoreCommands(ctx, p.Plan, p.Previous); e != nil {
		return e
	}
	delete(a.netPending, operationID)
	a.removeNetworkPending(operationID)
	return nil
}

//go:build linux

package linux

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// NetworkInterfaces enumerates interfaces with net.Interfaces and joins
// counters from /proc/net/dev.
func (a *Adapter) NetworkInterfaces(ctx context.Context) ([]contract.InterfaceInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapNetworkInterfaces, err)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkInterfaces, "net.Interfaces")
	}
	stats := readNetDevStats("/proc/net/dev")
	out := make([]contract.InterfaceInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		addresses := make([]string, 0, len(addrs))
		for _, addr := range addrs {
			addresses = append(addresses, addr.String())
		}
		st := stats[iface.Name]
		out = append(out, contract.InterfaceInfo{
			Name:      iface.Name,
			MAC:       strings.ToLower(iface.HardwareAddr.String()),
			Up:        iface.Flags&net.FlagUp != 0,
			MTU:       iface.MTU,
			Addresses: addresses,
			RxBytes:   st.rx,
			TxBytes:   st.tx,
		})
	}
	return out, nil
}

type netDevStat struct {
	rx, tx uint64
}

func readNetDevStats(path string) map[string]netDevStat {
	out := map[string]netDevStat{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for i, line := range strings.Split(string(data), "\n") {
		if i < 2 {
			continue
		}
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		fields := strings.Fields(rest)
		if name == "" || len(fields) < 9 {
			continue
		}
		out[name] = netDevStat{rx: parseUint(fields[0]), tx: parseUint(fields[8])}
	}
	return out
}

// NetworkRoutes parses /proc/net/route into destinations in CIDR form.
func (a *Adapter) NetworkRoutes(ctx context.Context) ([]contract.RouteInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return nil, a.ctxError(contract.CapNetworkRoutes, err)
	}
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, contract.Failed(platformName, contract.CapNetworkRoutes, "read /proc/net/route")
	}
	out := make([]contract.RouteInfo, 0, 8)
	for i, line := range strings.Split(string(data), "\n") {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		dest, ok1 := parseRouteIP(fields[1])
		mask, ok2 := parseRouteIP(fields[7])
		if !ok1 || !ok2 {
			continue
		}
		route := contract.RouteInfo{
			Destination: (&net.IPNet{IP: dest, Mask: net.IPMask(mask)}).String(),
			Interface:   fields[0],
		}
		if gw, ok := parseRouteIP(fields[2]); ok && !gw.Equal(net.IPv4zero) {
			route.Gateway = gw.String()
		}
		route.Metric = int(parseUint(fields[6]))
		out = append(out, route)
	}
	return out, nil
}

// parseRouteIP decodes the little-endian hex IPv4 addresses in /proc/net/route.
func parseRouteIP(hex string) (net.IP, bool) {
	if len(hex) != 8 {
		return nil, false
	}
	var raw uint64
	for _, c := range hex {
		raw <<= 4
		switch {
		case c >= '0' && c <= '9':
			raw |= uint64(c - '0')
		case c >= 'a' && c <= 'f':
			raw |= uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			raw |= uint64(c-'A') + 10
		default:
			return nil, false
		}
	}
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(raw))
	return net.IPv4(b[0], b[1], b[2], b[3]), true
}

// NetworkApply deliberately does not modify host networking. Applying a plan
// safely requires the core transaction coordinator (prepare, apply temporary,
// probe, wait for confirmation, commit or rollback) described in architecture
// section 5.5; an adapter must not silently bypass it.
func (a *Adapter) NetworkApply(ctx context.Context, plan contract.NetworkPlan) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", a.ctxError(contract.CapNetworkApply, err)
	}
	return "", contract.Unsupported(platformName, contract.CapNetworkApply,
		"network changes are disabled in the adapter; they require a transaction with probe and rollback")
}

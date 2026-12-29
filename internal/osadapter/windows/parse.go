package windows

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// This file contains the platform independent half of the Windows adapter:
// validators, structure decoders and output parsers. Everything here is pure
// Go so it can be unit tested on any host; the Win32/command wrappers live in
// the *_windows.go files.

const platformName = "windows"

const (
	managedPrefix           = "NexPanel-"
	maxManagedFirewallRules = 128
	maxPlanAddresses        = 64
	maxPlanDNS              = 16
	maxTaskCommandLength    = 1024
	maxTaskNameLength       = 255
)

// netioaddr offsets for MIB_IPFORWARD_ROW2 / MIB_IFROW. They are fixed by the
// Windows ABI (amd64 and arm64; 32-bit Windows is not a supported target).
const (
	ipForwardRowSize  = 104
	ipForwardTableHdr = 8
	ipForwardIndex    = 8
	ipForwardDest     = 12
	ipForwardPrefix   = 40
	ipForwardNextHop  = 44
	ipForwardMetric   = 84

	ifRowSize       = 860
	ifTableHdr      = 4
	ifRowIndex      = 512
	ifRowMtu        = 520
	ifRowOperStatus = 544
	ifRowInOctets   = 552
	ifRowOutOctets  = 576
)

var (
	serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:+-]{0,127}$`)
	packageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:@-]{0,127}$`)
	taskIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	operationIDPattern = regexp.MustCompile(`^(network|firewall)\.apply:[0-9]{1,20}-[0-9]{1,10}$`)
	commentPattern     = regexp.MustCompile(`^[A-Za-z0-9 .,_:()/#+@-]{0,255}$`)
	dayTokenPattern    = regexp.MustCompile(`^(SUN|MON|TUE|WED|THU|FRI|SAT)(,(SUN|MON|TUE|WED|THU|FRI|SAT))*$`)
	timeOfDayPattern   = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])$`)
)

func invalidArg(msg string) *errs.Error {
	e := errs.New(errs.InvalidArgument, msg)
	e.Platform = platformName
	return e
}

func validateInterfaceName(name string) *errs.Error {
	if name == "" {
		return invalidArg("interface is required")
	}
	if len(name) > 256 {
		return invalidArg("interface name is too long")
	}
	if name != strings.TrimSpace(name) {
		return invalidArg("interface name must not have surrounding whitespace")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '"' || r == '=' || r == '\x00' {
			return invalidArg("invalid interface name")
		}
	}
	return nil
}

func validateNoControl(s string, what string) *errs.Error {
	if !utf8.ValidString(s) {
		return invalidArg(what + " is not valid UTF-8")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return invalidArg(what + " must not contain control characters")
		}
	}
	return nil
}

// normalizeNetworkPlan validates a structured network plan. It never executes
// anything; every value passed to a native tool later comes from the returned
// canonical plan.
func normalizeNetworkPlan(plan contract.NetworkPlan) (contract.NetworkPlan, *errs.Error) {
	out := contract.NetworkPlan{Interface: plan.Interface, MTU: plan.MTU, Comment: plan.Comment}
	if err := validateInterfaceName(plan.Interface); err != nil {
		return out, err
	}
	if len(plan.Addresses) > maxPlanAddresses {
		return out, invalidArg(fmt.Sprintf("at most %d addresses are supported", maxPlanAddresses))
	}
	out.Addresses = make([]string, 0, len(plan.Addresses))
	seenAddr := make(map[string]bool, len(plan.Addresses))
	for _, raw := range plan.Addresses {
		text := strings.TrimSpace(raw)
		ip, ipnet, err := net.ParseCIDR(text)
		if err != nil || ip == nil || ipnet == nil {
			return out, invalidArg("invalid interface address")
		}
		ones, bits := ipnet.Mask.Size()
		if bits == 0 {
			return out, invalidArg("invalid interface address prefix")
		}
		if v4 := ip.To4(); v4 != nil {
			if bits != 32 {
				return out, invalidArg("invalid IPv4 interface address")
			}
			ip = v4
			bits = 32
		} else {
			if bits != 128 {
				return out, invalidArg("invalid IPv6 interface address")
			}
		}
		if ones < 0 || ones > bits {
			return out, invalidArg("invalid interface address prefix length")
		}
		canonical := ip.String() + "/" + strconv.Itoa(ones)
		if !seenAddr[canonical] {
			seenAddr[canonical] = true
			out.Addresses = append(out.Addresses, canonical)
		}
	}
	if plan.Gateway != "" {
		gw := strings.TrimSpace(plan.Gateway)
		if strings.ContainsAny(gw, "/%") {
			return out, invalidArg("invalid gateway")
		}
		ip := net.ParseIP(gw)
		if ip == nil {
			return out, invalidArg("invalid gateway")
		}
		out.Gateway = ip.String()
	}
	if len(plan.DNS) > maxPlanDNS {
		return out, invalidArg(fmt.Sprintf("at most %d DNS servers are supported", maxPlanDNS))
	}
	out.DNS = make([]string, 0, len(plan.DNS))
	seenDNS := make(map[string]bool, len(plan.DNS))
	for _, raw := range plan.DNS {
		text := strings.TrimSpace(raw)
		if strings.ContainsAny(text, "/%") {
			return out, invalidArg("invalid dns server")
		}
		ip := net.ParseIP(text)
		if ip == nil {
			return out, invalidArg("invalid dns server")
		}
		canonical := ip.String()
		if !seenDNS[canonical] {
			seenDNS[canonical] = true
			out.DNS = append(out.DNS, canonical)
		}
	}
	if plan.MTU != 0 && (plan.MTU < 68 || plan.MTU > 65535) {
		return out, invalidArg("mtu must be between 68 and 65535")
	}
	if len(plan.Comment) > 256 {
		return out, invalidArg("comment is too long")
	}
	if err := validateNoControl(plan.Comment, "comment"); err != nil {
		return out, err
	}
	return out, nil
}

type normalizedFirewallRule struct {
	Name     string
	Action   string
	Protocol string
	Port     string
	Source   string
	Comment  string
}

// normalizeFirewallRules validates and canonicalizes a firewall rule set. The
// deterministic NexPanel- names are assigned by position.
func normalizeFirewallRules(rules []contract.FirewallRule) ([]normalizedFirewallRule, *errs.Error) {
	if len(rules) > maxManagedFirewallRules {
		return nil, invalidArg(fmt.Sprintf("at most %d firewall rules are supported", maxManagedFirewallRules))
	}
	out := make([]normalizedFirewallRule, 0, len(rules))
	for i, rule := range rules {
		var n normalizedFirewallRule
		switch strings.ToLower(strings.TrimSpace(rule.Action)) {
		case "allow", "accept":
			n.Action = "allow"
		case "deny", "drop", "block", "reject":
			n.Action = "block"
		default:
			return nil, invalidArg("invalid firewall action (use allow or deny)")
		}
		switch strings.ToLower(strings.TrimSpace(rule.Protocol)) {
		case "", "any":
			n.Protocol = "any"
		case "tcp":
			n.Protocol = "tcp"
		case "udp":
			n.Protocol = "udp"
		case "icmp", "icmpv4":
			n.Protocol = "icmpv4"
		case "icmpv6":
			n.Protocol = "icmpv6"
		default:
			return nil, invalidArg("invalid firewall protocol (use tcp, udp, icmpv4, icmpv6 or any)")
		}
		portText := strings.TrimSpace(rule.Port)
		if portText != "" {
			if n.Protocol != "tcp" && n.Protocol != "udp" {
				return nil, invalidArg("a port is only valid for tcp and udp rules")
			}
			port, ok := normalizePortRange(portText)
			if !ok {
				return nil, invalidArg("invalid firewall port")
			}
			n.Port = port
		}
		sourceText := strings.TrimSpace(rule.Source)
		switch {
		case sourceText == "" || strings.EqualFold(sourceText, "any"):
			n.Source = "any"
		default:
			if ip := net.ParseIP(sourceText); ip != nil {
				n.Source = ip.String()
			} else if _, ipnet, err := net.ParseCIDR(sourceText); err == nil && ipnet != nil {
				n.Source = ipnet.String()
			} else {
				return nil, invalidArg("invalid firewall source (use an IP address, CIDR or any)")
			}
		}
		if len(rule.Comment) > 255 {
			return nil, invalidArg("firewall comment is too long")
		}
		if !commentPattern.MatchString(rule.Comment) {
			return nil, invalidArg("firewall comment contains unsupported characters")
		}
		n.Comment = rule.Comment
		n.Name = fmt.Sprintf("%s%d", managedPrefix, i+1)
		out = append(out, n)
	}
	return out, nil
}

// normalizePortRange accepts "N", "A-B" and (compatibly with the contract's
// mock profile) "A:B".
func normalizePortRange(s string) (string, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ":", "-")
	parts := strings.Split(s, "-")
	if len(parts) == 0 || len(parts) > 2 {
		return "", false
	}
	values := make([]int, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			return "", false
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < 0 || v > 65535 {
			return "", false
		}
		values = append(values, v)
	}
	if len(values) == 2 {
		if values[0] > values[1] {
			return "", false
		}
		if values[0] == values[1] {
			return strconv.Itoa(values[0]), true
		}
		return strconv.Itoa(values[0]) + "-" + strconv.Itoa(values[1]), true
	}
	return strconv.Itoa(values[0]), true
}

// mibIfRow mirrors MIB_IFROW and mibIfTable mirrors MIB_IFTABLE. They are
// used by tests to verify the offsets above.
type mibIfRow struct {
	Name            [256]uint16
	Index           uint32
	Type            uint32
	Mtu             uint32
	Speed           uint32
	PhysAddrLen     uint32
	PhysAddr        [8]byte
	AdminStatus     uint32
	OperStatus      uint32
	LastChange      uint32
	InOctets        uint32
	InUcastPkts     uint32
	InNUcastPkts    uint32
	InDiscards      uint32
	InErrors        uint32
	InUnknownProtos uint32
	OutOctets       uint32
	OutUcastPkts    uint32
	OutNUcastPkts   uint32
	OutDiscards     uint32
	OutErrors       uint32
	OutQLen         uint32
	DescrLen        uint32
	Descr           [256]byte
}

type mibIfTable struct {
	NumEntries uint32
	Table      [1]mibIfRow
}

// mibIPForwardRow2 mirrors MIB_IPFORWARD_ROW2 and is used only to verify the
// layout constants above at runtime (see getIpForwardTable2).
type mibIPForwardRow2 struct {
	InterfaceLuid        uint64
	InterfaceIndex       uint32
	DestinationPrefix    [32]byte
	NextHop              [28]byte
	SitePrefixLength     uint8
	_                    [3]byte
	ValidLifetime        uint32
	PreferredLifetime    uint32
	Metric               uint32
	Protocol             uint32
	Loopback             uint8
	AutoconfigureAddress uint8
	Publish              uint8
	Immortal             uint8
	Age                  uint32
	Origin               uint32
}

type mibIPForwardTable2 struct {
	NumEntries uint32
	_          uint32
	Rows       [1]mibIPForwardRow2
}

// parseSockaddr decodes the leading bytes of a Windows SOCKADDR_INET. Only the
// address family and IP bytes are needed.
func parseSockaddr(b []byte) (net.IP, bool) {
	if len(b) < 2 {
		return nil, false
	}
	switch binary.LittleEndian.Uint16(b[:2]) {
	case 2: // AF_INET
		if len(b) < 8 {
			return nil, false
		}
		return net.IPv4(b[4], b[5], b[6], b[7]), true
	case 23: // AF_INET6
		if len(b) < 24 {
			return nil, false
		}
		ip := make(net.IP, 16)
		copy(ip, b[8:24])
		return ip, true
	default:
		return nil, false
	}
}

// parseForwardTable2 decodes the raw MIB_IPFORWARD_TABLE2 returned by
// GetIpForwardTable2 into CIDR routes.
func parseForwardTable2(data []byte, ifNames map[uint32]string) []contract.RouteInfo {
	out := make([]contract.RouteInfo, 0, 16)
	if len(data) < ipForwardTableHdr {
		return out
	}
	num := binary.LittleEndian.Uint32(data[0:4])
	for i := uint32(0); i < num; i++ {
		off := ipForwardTableHdr + int(i)*ipForwardRowSize
		if off+ipForwardRowSize > len(data) || len(out) >= 65536 {
			break
		}
		row := data[off : off+ipForwardRowSize]
		destIP, ok := parseSockaddr(row[ipForwardDest : ipForwardDest+28])
		if !ok {
			continue
		}
		prefix := int(row[ipForwardPrefix])
		bits := 128
		if len(destIP) == net.IPv4len {
			bits = 32
		}
		if prefix < 0 || prefix > bits {
			continue
		}
		ipnet := net.IPNet{IP: destIP, Mask: net.CIDRMask(prefix, bits)}
		route := contract.RouteInfo{
			Destination: ipnet.String(),
			Interface:   fmt.Sprintf("%d", binary.LittleEndian.Uint32(row[ipForwardIndex:ipForwardIndex+4])),
			Metric:      int(binary.LittleEndian.Uint32(row[ipForwardMetric : ipForwardMetric+4])),
		}
		if iface, ok := ifNames[binary.LittleEndian.Uint32(row[ipForwardIndex:ipForwardIndex+4])]; ok && iface != "" {
			route.Interface = iface
		}
		if gw, ok := parseSockaddr(row[ipForwardNextHop : ipForwardNextHop+28]); ok && !gw.IsUnspecified() {
			route.Gateway = gw.String()
		}
		out = append(out, route)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Interface != out[j].Interface {
			return out[i].Interface < out[j].Interface
		}
		if out[i].Destination != out[j].Destination {
			return out[i].Destination < out[j].Destination
		}
		return out[i].Gateway < out[j].Gateway
	})
	return out
}

type ifRow struct {
	Index      uint32
	Mtu        uint32
	OperStatus uint32
	InOctets   uint32
	OutOctets  uint32
}

// parseIfTable decodes the raw MIB_IFTABLE returned by GetIfTable.
func parseIfTable(data []byte) []ifRow {
	out := make([]ifRow, 0, 16)
	if len(data) < ifTableHdr {
		return out
	}
	num := binary.LittleEndian.Uint32(data[0:4])
	for i := uint32(0); i < num; i++ {
		off := ifTableHdr + int(i)*ifRowSize
		if off+ifRowSize > len(data) || len(out) >= 65536 {
			break
		}
		row := data[off : off+ifRowSize]
		out = append(out, ifRow{
			Index:      binary.LittleEndian.Uint32(row[ifRowIndex : ifRowIndex+4]),
			Mtu:        binary.LittleEndian.Uint32(row[ifRowMtu : ifRowMtu+4]),
			OperStatus: binary.LittleEndian.Uint32(row[ifRowOperStatus : ifRowOperStatus+4]),
			InOctets:   binary.LittleEndian.Uint32(row[ifRowInOctets : ifRowInOctets+4]),
			OutOctets:  binary.LittleEndian.Uint32(row[ifRowOutOctets : ifRowOutOctets+4]),
		})
	}
	return out
}

type systemTimes struct {
	Idle   uint64
	Kernel uint64
	User   uint64
}

// calculateCPUPercent computes the busy share between two GetSystemTimes
// samples. Kernel time includes idle time on Windows.
func calculateCPUPercent(prev, cur systemTimes) (float64, bool) {
	if cur.Idle < prev.Idle || cur.Kernel < prev.Kernel || cur.User < prev.User {
		return 0, false
	}
	dIdle := cur.Idle - prev.Idle
	dKernel := cur.Kernel - prev.Kernel
	dUser := cur.User - prev.User
	total := dKernel + dUser
	if total == 0 {
		return 0, false
	}
	if dIdle > dKernel {
		dIdle = dKernel
	}
	busy := (dKernel - dIdle) + dUser
	pct := float64(busy) / float64(total) * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

// serviceStateName maps SERVICE_STATUS_PROCESS.dwCurrentState to the stable
// adapter vocabulary.
func serviceStateName(state uint32) string {
	switch state {
	case 1:
		return "stopped"
	case 2:
		return "start_pending"
	case 3:
		return "stop_pending"
	case 4:
		return "running"
	case 5:
		return "continue_pending"
	case 6:
		return "pause_pending"
	case 7:
		return "paused"
	default:
		return "unknown"
	}
}

// parseNetshFirewallState extracts the ON/OFF tokens from
// `netsh advfirewall show allprofiles state`. The surrounding labels are
// localized, but ON/OFF are not.
func parseNetshFirewallState(output string) (enabled bool, known bool) {
	for _, field := range strings.Fields(output) {
		switch strings.ToUpper(strings.Trim(field, ".,;:\r")) {
		case "ON":
			return true, true
		case "OFF":
			known = true
		}
	}
	return false, known
}

// parseManagedRuleNames finds NexPanel- managed rule names in netsh output.
func parseManagedRuleNames(output string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 8)
	for i := 0; i+len(managedPrefix) <= len(output); {
		idx := strings.Index(output[i:], managedPrefix)
		if idx < 0 {
			break
		}
		start := i + idx
		j := start + len(managedPrefix)
		for j < len(output) {
			c := output[j]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
				j++
				continue
			}
			break
		}
		if j > start+len(managedPrefix) {
			name := output[start:j]
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
		i = j
		if j == start {
			i++
		}
	}
	return out
}

// parsedSchedule is a validated schtasks /Create schedule.
type parsedSchedule struct {
	SC        string
	MO        string
	Day       string
	ST        string
	Canonical string
}

func parseTimeOfDay(s string) (string, bool) {
	m := timeOfDayPattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return fmt.Sprintf("%02d:%02d", h, min), true
}

func parseTaskSchedule(spec string) (parsedSchedule, *errs.Error) {
	raw := strings.TrimSpace(spec)
	if raw == "" {
		return parsedSchedule{}, invalidArg("task schedule is required")
	}
	lower := strings.ToLower(raw)
	body := strings.TrimSpace(strings.TrimPrefix(lower, "@"))
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return parsedSchedule{}, invalidArg("task schedule is required")
	}
	// Reject cron expressions explicitly so callers do not believe cron
	// syntax works on Windows.
	if looksLikeCron(fields) {
		return parsedSchedule{}, invalidArg("cron expressions are not supported on windows; use @hourly, @daily [HH:MM], @weekly [DAY] [HH:MM] or @every <duration>")
	}
	switch fields[0] {
	case "hourly":
		if len(fields) != 1 {
			return parsedSchedule{}, invalidArg("hourly schedule takes no arguments")
		}
		return parsedSchedule{SC: "HOURLY", MO: "1", ST: "00:00", Canonical: "@hourly"}, nil
	case "daily":
		st := "00:00"
		if len(fields) > 2 {
			return parsedSchedule{}, invalidArg("daily schedule accepts at most one time (HH:MM)")
		}
		if len(fields) == 2 {
			t, ok := parseTimeOfDay(fields[1])
			if !ok {
				return parsedSchedule{}, invalidArg("invalid time of day (use HH:MM, 24-hour)")
			}
			st = t
		}
		return parsedSchedule{SC: "DAILY", MO: "1", ST: st, Canonical: "@daily " + st}, nil
	case "weekly":
		if len(fields) > 3 {
			return parsedSchedule{}, invalidArg("weekly schedule accepts an optional day and time (HH:MM)")
		}
		day := "SUN"
		st := "00:00"
		rest := fields[1:]
		if len(rest) > 0 {
			if t, ok := parseTimeOfDay(rest[0]); ok {
				st = t
				rest = rest[1:]
			}
		}
		if len(rest) > 0 {
			day = strings.ToUpper(rest[0])
			if !dayTokenPattern.MatchString(day) {
				return parsedSchedule{}, invalidArg("invalid weekly day (use SUN..SAT, comma separated)")
			}
			rest = rest[1:]
		}
		if len(rest) > 0 {
			t, ok := parseTimeOfDay(rest[0])
			if !ok {
				return parsedSchedule{}, invalidArg("invalid time of day (use HH:MM, 24-hour)")
			}
			st = t
		}
		return parsedSchedule{SC: "WEEKLY", MO: "1", Day: day, ST: st, Canonical: "@weekly " + day + " " + st}, nil
	case "every":
		if len(fields) != 2 {
			return parsedSchedule{}, invalidArg("every schedule requires exactly one duration")
		}
		d, err := time.ParseDuration(fields[1])
		if err != nil || d < time.Minute || d%time.Minute != 0 {
			return parsedSchedule{}, invalidArg("invalid duration; use a whole number of minutes, hours or days (for example 15m, 2h, 1d)")
		}
		if d%(24*time.Hour) == 0 {
			days := int(d / (24 * time.Hour))
			if days > 365 {
				return parsedSchedule{}, invalidArg("duration is too long; schtasks supports at most 365 days")
			}
			return parsedSchedule{SC: "DAILY", MO: strconv.Itoa(days), ST: "00:00", Canonical: "@every " + strconv.Itoa(days) + "d"}, nil
		}
		if d < 24*time.Hour && d%time.Hour == 0 {
			hours := int(d / time.Hour)
			if hours <= 23 {
				return parsedSchedule{SC: "HOURLY", MO: strconv.Itoa(hours), ST: "00:00", Canonical: "@every " + strconv.Itoa(hours) + "h"}, nil
			}
		}
		minutes := int(d / time.Minute)
		if minutes < 1 || minutes > 1439 {
			return parsedSchedule{}, invalidArg("duration is not representable by schtasks (use 1m-1439m, 1h-23h or 1d-365d)")
		}
		return parsedSchedule{SC: "MINUTE", MO: strconv.Itoa(minutes), ST: "00:00", Canonical: "@every " + strconv.Itoa(minutes) + "m"}, nil
	default:
		return parsedSchedule{}, invalidArg("unsupported schedule; use @hourly, @daily [HH:MM], @weekly [DAY] [HH:MM] or @every <duration>")
	}
}

func looksLikeCron(fields []string) bool {
	if len(fields) < 5 {
		return false
	}
	for _, f := range fields[:5] {
		if f == "" {
			return false
		}
		for _, c := range f {
			if (c >= '0' && c <= '9') || c == '*' || c == '/' || c == ',' || c == '-' || c == '?' {
				continue
			}
			return false
		}
	}
	return true
}

// parseSchtasksTime normalizes the Start Time column of schtasks /FO CSV /V.
func parseSchtasksTime(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	upper := strings.ToUpper(s)
	for _, layout := range []string{"3:04:05 PM", "3:04 PM", "15:04:05", "15:04"} {
		if t, err := time.Parse(layout, upper); err == nil {
			return t.Format("15:04"), true
		}
	}
	return "", false
}

// normalizeSchtasksSchedule converts the schedule columns produced by
// schtasks into the adapter's canonical schedule vocabulary where possible.
func normalizeSchtasksSchedule(schedType, startTime, days string) string {
	st, stOK := parseSchtasksTime(startTime)
	t := strings.ToLower(strings.TrimSpace(schedType))
	switch {
	case t == "":
		return "unknown"
	case strings.Contains(t, "daily"):
		if stOK {
			return "@daily " + st
		}
		return "@daily"
	case strings.Contains(t, "weekly"):
		day := normalizeSchtasksDays(days)
		switch {
		case day != "" && stOK:
			return "@weekly " + day + " " + st
		case day != "":
			return "@weekly " + day
		case stOK:
			return "@weekly " + st
		default:
			return "@weekly"
		}
	case strings.Contains(t, "hourly"):
		return "@every 1h"
	case strings.Contains(t, "minute"):
		return "@every 1m"
	default:
		if stOK {
			return t + " " + st
		}
		return t
	}
}

func normalizeSchtasksDays(days string) string {
	fields := strings.Split(days, ",")
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		key := strings.ToUpper(strings.TrimSpace(f))
		switch key {
		case "SUN", "SUNDAY":
			out = append(out, "SUN")
		case "MON", "MONDAY":
			out = append(out, "MON")
		case "TUE", "TUESDAY":
			out = append(out, "TUE")
		case "WED", "WEDNESDAY":
			out = append(out, "WED")
		case "THU", "THURSDAY":
			out = append(out, "THU")
		case "FRI", "FRIDAY":
			out = append(out, "FRI")
		case "SAT", "SATURDAY":
			out = append(out, "SAT")
		default:
			return ""
		}
	}
	return strings.Join(out, ",")
}

// parseSchtasksList parses `schtasks /Query /FO CSV /V` and the fallback
// `schtasks /Query /FO CSV /NH` output. Header labels are localized by
// schtasks; when the English header is not recognized and the row is wide
// enough the fixed verbose column positions are used instead.
func parseSchtasksList(data []byte) []contract.ScheduledTask {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	var records [][]string
	for {
		rec, err := reader.Read()
		if err != nil {
			break
		}
		records = append(records, rec)
	}
	if len(records) == 0 {
		return nil
	}

	col := map[string]int{}
	headerMode := false
	verbosePos := false
	for i, h := range records[0] {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF")))
		key = strings.Join(strings.Fields(key), " ")
		if key == "taskname" {
			headerMode = true
		}
		col[key] = i
	}
	if !headerMode && len(records[0]) >= 20 {
		verbosePos = true
	}
	start := 0
	if headerMode || verbosePos {
		start = 1
	}

	cell := func(rec []string, name string, fallback int) string {
		idx, ok := col[name]
		if !ok {
			idx = fallback
		}
		if idx < 0 || idx >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[idx])
	}
	out := make([]contract.ScheduledTask, 0, len(records))
	for _, rec := range records[start:] {
		if len(rec) == 0 {
			continue
		}
		name := strings.TrimSpace(rec[0])
		if verbosePos {
			// In verbose output column 0 is the host name, not the task.
			if len(rec) > 1 {
				name = strings.TrimSpace(rec[1])
			}
		}
		if verbosePos && len(rec) <= 1 {
			continue
		}
		if name == "" || name == `\` {
			continue
		}
		status := ""
		state := ""
		cmd := ""
		schedType := ""
		startTime := ""
		days := ""
		if headerMode {
			status = cell(rec, "status", 2)
			state = cell(rec, "scheduled task state", 10)
			cmd = cell(rec, "task to run", 7)
			schedType = cell(rec, "schedule type", 23)
			startTime = cell(rec, "start time", 24)
			days = cell(rec, "days", 26)
		} else if verbosePos {
			// schtasks /Query /FO CSV /V columns (0-based):
			// 0 HostName, 1 TaskName, 2 Next Run Time, 3 Status, ...
			// 8 Task To Run, 11 Scheduled Task State, 24 Schedule Type,
			// 25 Start Time, 27 Days.
			if len(rec) >= 26 {
				name = strings.TrimSpace(rec[1])
				status = strings.TrimSpace(rec[3])
				state = strings.TrimSpace(rec[11])
				cmd = strings.TrimSpace(rec[8])
				schedType = strings.TrimSpace(rec[24])
				startTime = strings.TrimSpace(rec[25])
			}
			if len(rec) > 27 {
				days = strings.TrimSpace(rec[27])
			}
		} else if len(rec) >= 3 {
			status = strings.TrimSpace(rec[2])
		}
		enabled := !strings.EqualFold(status, "disabled") && !strings.EqualFold(state, "disabled")
		schedule := normalizeSchtasksSchedule(schedType, startTime, days)
		if schedule == "unknown" && !verbosePos && !headerMode {
			schedule = "unknown"
		}
		id := strings.TrimPrefix(name, `\`)
		out = append(out, contract.ScheduledTask{
			ID:       id,
			Name:     id,
			Schedule: schedule,
			Command:  cmd,
			Enabled:  enabled,
			Manager:  "schtasks",
		})
	}
	return out
}

// parseWingetList finds an exact package id in `winget list` output and
// returns the following column (the installed version).
func parseWingetList(output, id string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		for i, f := range fields {
			if strings.EqualFold(f, id) {
				if i+1 < len(fields) {
					return fields[i+1], true
				}
				return "", true
			}
		}
	}
	return "", false
}

// parseChocoList parses `choco list --limit-output` (name|version lines).
func parseChocoList(output, id string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(fields[0]), id) {
			return strings.TrimSpace(fields[1]), true
		}
	}
	return "", false
}

func validateTaskCommand(cmd string) *errs.Error {
	if strings.TrimSpace(cmd) == "" {
		return invalidArg("task command is required")
	}
	if len(cmd) > maxTaskCommandLength {
		return invalidArg(fmt.Sprintf("task command exceeds %d bytes", maxTaskCommandLength))
	}
	return validateNoControl(cmd, "task command")
}

func validateTaskName(name string) *errs.Error {
	if strings.TrimSpace(name) == "" {
		return invalidArg("task name is required")
	}
	if len(name) > maxTaskNameLength {
		return invalidArg("task name is too long")
	}
	return validateNoControl(name, "task name")
}

func validateTaskID(id string) *errs.Error {
	if !taskIDPattern.MatchString(id) {
		return invalidArg("invalid task id (use 1-64 letters, digits, dot, underscore or hyphen)")
	}
	return nil
}

func validOperationID(id string) bool {
	return operationIDPattern.MatchString(id)
}

// managedTaskName maps a task id to its deterministic, adapter-owned
// schtasks name. Callers only ever mutate tasks carrying this prefix.
func managedTaskName(id string) string {
	return managedPrefix + id
}

func v4Mask(prefix int) string {
	return net.IP(net.CIDRMask(prefix, 32)).String()
}

func netshV4SetAddressArgs(iface, ip string, prefix int, gateway string) []string {
	args := []string{"interface", "ipv4", "set", "address", "name=" + iface, "source=static", "address=" + ip, "mask=" + v4Mask(prefix)}
	if gateway != "" {
		args = append(args, "gateway="+gateway, "gwmetric=1")
	}
	return args
}

func netshV4AddAddressArgs(iface, ip string, prefix int) []string {
	return []string{"interface", "ipv4", "add", "address", "name=" + iface, "address=" + ip, "mask=" + v4Mask(prefix)}
}

func netshV4DeleteAddressArgs(iface, ip string) []string {
	return []string{"interface", "ipv4", "delete", "address", "name=" + iface, "address=" + ip}
}

func netshV6SetAddressArgs(iface, cidr string) []string {
	return []string{"interface", "ipv6", "set", "address", "interface=" + iface, "address=" + cidr}
}

func netshV6AddAddressArgs(iface, cidr string) []string {
	return []string{"interface", "ipv6", "add", "address", "interface=" + iface, "address=" + cidr}
}

func netshV6DeleteAddressArgs(iface, cidr string) []string {
	return []string{"interface", "ipv6", "delete", "address", "interface=" + iface, "address=" + cidr}
}

func netshV4SetDNSArgs(iface, server string) []string {
	return []string{"interface", "ipv4", "set", "dns", "name=" + iface, "source=static", "address=" + server, "register=primary"}
}

func netshV4AddDNSArgs(iface, server string, index int) []string {
	return []string{"interface", "ipv4", "add", "dns", "name=" + iface, "address=" + server, "index=" + strconv.Itoa(index)}
}

func netshV6SetDNSArgs(iface, server string) []string {
	return []string{"interface", "ipv6", "set", "dnsservers", "name=" + iface, "source=static", "address=" + server, "register=primary"}
}

func netshV6AddDNSArgs(iface, server string, index int) []string {
	return []string{"interface", "ipv6", "add", "dnsservers", "name=" + iface, "address=" + server, "index=" + strconv.Itoa(index)}
}

func netshSetMTUArgs(iface, family string, mtu int) []string {
	return []string{"interface", family, "set", "subinterface", "interface=" + iface, "mtu=" + strconv.Itoa(mtu), "store=persistent"}
}

func netshAddDefaultRouteArgs(iface, family, gateway string) []string {
	prefix := "0.0.0.0/0"
	if family == "ipv6" {
		prefix = "::/0"
	}
	return []string{"interface", family, "add", "route", "prefix=" + prefix, "interface=" + iface, "nexthop=" + gateway, "metric=1", "store=persistent"}
}

func netshDeleteDefaultRouteArgs(iface, family, gateway string) []string {
	prefix := "0.0.0.0/0"
	if family == "ipv6" {
		prefix = "::/0"
	}
	args := []string{"interface", family, "delete", "route", "prefix=" + prefix, "interface=" + iface}
	if gateway != "" {
		args = append(args, "nexthop="+gateway)
	}
	args = append(args, "store=persistent")
	return args
}

func schtasksCreateArgs(taskName string, schedule parsedSchedule, command string) []string {
	args := []string{
		"/Create",
		"/TN", taskName,
		"/TR", command,
		"/SC", schedule.SC,
		"/MO", schedule.MO,
		"/ST", schedule.ST,
	}
	if schedule.Day != "" {
		args = append(args, "/D", schedule.Day)
	}
	// Tasks run as SYSTEM so they work without an interactive logon. Creating
	// such a task requires administrator privileges, which is checked before
	// the command is run.
	args = append(args, "/RU", "SYSTEM", "/F")
	return args
}

func firewallRuleArgs(name string, rule normalizedFirewallRule) []string {
	args := []string{
		"advfirewall", "firewall", "add", "rule",
		"name=" + name,
		"dir=in",
		"action=" + rule.Action,
		"profile=any",
		"enable=yes",
	}
	if rule.Protocol != "any" {
		args = append(args, "protocol="+rule.Protocol)
	}
	if rule.Port != "" {
		args = append(args, "localport="+rule.Port)
	}
	if rule.Source != "any" {
		args = append(args, "remoteip="+rule.Source)
	}
	if rule.Comment != "" {
		args = append(args, "comment="+rule.Comment)
	}
	return args
}

func firewallDeleteArgs(name string) []string {
	return []string{"advfirewall", "firewall", "delete", "rule", "name=" + name}
}

func firewallRuleFromNormalized(rule normalizedFirewallRule) contract.FirewallRule {
	return contract.FirewallRule{
		Action:   rule.Action,
		Protocol: rule.Protocol,
		Port:     rule.Port,
		Source:   rule.Source,
		Comment:  rule.Comment,
	}
}

func firewallRuleToNormalized(rule contract.FirewallRule, name string) normalizedFirewallRule {
	return normalizedFirewallRule{
		Name:     name,
		Action:   rule.Action,
		Protocol: rule.Protocol,
		Port:     rule.Port,
		Source:   rule.Source,
		Comment:  rule.Comment,
	}
}

// ---------------------------------------------------------------------------
// File permissions and ACL helpers
// ---------------------------------------------------------------------------

const (
	maxACLEntries = 256

	// ACCESS_MASK bits used by file objects.
	accessMaskFileReadData        uint32 = 0x00000001
	accessMaskFileWriteData       uint32 = 0x00000002
	accessMaskFileAppendData      uint32 = 0x00000004
	accessMaskFileReadEA          uint32 = 0x00000008
	accessMaskFileWriteEA         uint32 = 0x00000010
	accessMaskFileExecute         uint32 = 0x00000020
	accessMaskFileDeleteChild     uint32 = 0x00000040
	accessMaskFileReadAttributes  uint32 = 0x00000080
	accessMaskFileWriteAttributes uint32 = 0x00000100
	accessMaskDelete              uint32 = 0x00010000
	accessMaskReadControl         uint32 = 0x00020000
	accessMaskWriteDAC            uint32 = 0x00040000
	accessMaskWriteOwner          uint32 = 0x00080000
	accessMaskSynchronize         uint32 = 0x00100000
	accessMaskSystemSecurity      uint32 = 0x01000000
	accessMaskGenericAll          uint32 = 0x10000000
	accessMaskGenericExecute      uint32 = 0x20000000
	accessMaskGenericWrite        uint32 = 0x40000000
	accessMaskGenericRead         uint32 = 0x80000000

	// Frequently used composite file access masks.
	accessMaskFileFull        uint32 = 0x001F01FF // F
	accessMaskFileModify      uint32 = 0x001301BF // M
	accessMaskFileReadExecute uint32 = 0x001200A9 // RX
	accessMaskFileRead        uint32 = 0x00120089 // R
	accessMaskFileWrite       uint32 = 0x00120116 // W
	accessMaskFileDelete      uint32 = 0x00010000 // D
)

type maskToken struct {
	token string
	mask  uint32
}

// maskTokens lists the icacls-style specific rights. Simple tokens (F, M, RX,
// R, W, D, N) are handled separately because they are composite masks.
var maskTokens = []maskToken{
	{"DE", accessMaskDelete},
	{"RC", accessMaskReadControl},
	{"WDAC", accessMaskWriteDAC},
	{"WO", accessMaskWriteOwner},
	{"S", accessMaskSynchronize},
	{"AS", accessMaskSystemSecurity},
	{"RD", accessMaskFileReadData},
	{"WD", accessMaskFileWriteData},
	{"AD", accessMaskFileAppendData},
	{"REA", accessMaskFileReadEA},
	{"WEA", accessMaskFileWriteEA},
	{"X", accessMaskFileExecute},
	{"DC", accessMaskFileDeleteChild},
	{"RA", accessMaskFileReadAttributes},
	{"WA", accessMaskFileWriteAttributes},
	{"GA", accessMaskGenericAll},
	{"GR", accessMaskGenericRead},
	{"GW", accessMaskGenericWrite},
	{"GE", accessMaskGenericExecute},
}

// accessMaskToTokens renders an ACCESS_MASK in a documented icacls-style form:
// a simple token (F, M, RX, R, W, D, N), a comma-separated list of specific
// tokens in maskTokens order, or 0xXXXXXXXX when bits outside that vocabulary
// are present. The result round-trips through tokensToAccessMask.
func accessMaskToTokens(mask uint32) string {
	switch mask {
	case 0:
		return "N"
	case accessMaskFileFull:
		return "F"
	case accessMaskFileModify:
		return "M"
	case accessMaskFileReadExecute:
		return "RX"
	case accessMaskFileRead:
		return "R"
	case accessMaskFileWrite:
		return "W"
	case accessMaskFileDelete:
		return "D"
	}
	tokens := make([]string, 0, 8)
	var known uint32
	for _, t := range maskTokens {
		if mask&t.mask != 0 {
			tokens = append(tokens, t.token)
			known |= t.mask
		}
	}
	if mask&^known != 0 {
		return fmt.Sprintf("0x%08X", mask)
	}
	if len(tokens) == 0 {
		return "N"
	}
	return strings.Join(tokens, ",")
}

// tokensToAccessMask parses the inverse of accessMaskToTokens. It is strict:
// unknown tokens, empty elements and out-of-range hex values are rejected.
func tokensToAccessMask(text string) (uint32, bool) {
	s := strings.TrimSpace(text)
	if s == "" || len(s) > 256 {
		return 0, false
	}
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		if len(s) == 2 {
			return 0, false
		}
		v, err := strconv.ParseUint(s[2:], 16, 32)
		if err != nil {
			return 0, false
		}
		return uint32(v), true
	}
	parts := strings.Split(s, ",")
	var mask uint32
	sawNoAccess := false
	for _, part := range parts {
		token := strings.ToUpper(strings.TrimSpace(part))
		if token == "" {
			return 0, false
		}
		switch token {
		case "N":
			sawNoAccess = true
		case "F":
			mask |= accessMaskFileFull
		case "M":
			mask |= accessMaskFileModify
		case "RX":
			mask |= accessMaskFileReadExecute
		case "R":
			mask |= accessMaskFileRead
		case "W":
			mask |= accessMaskFileWrite
		case "D":
			mask |= accessMaskFileDelete
		default:
			found := false
			for _, t := range maskTokens {
				if t.token == token {
					mask |= t.mask
					found = true
					break
				}
			}
			if !found {
				return 0, false
			}
		}
	}
	if sawNoAccess {
		if len(parts) != 1 {
			return 0, false
		}
		return 0, true
	}
	return mask, true
}

// aceHeader mirrors ACE_HEADER.
type aceHeader struct {
	AceType  uint8
	AceFlags uint8
	AceSize  uint16
}

// parseACE decodes a basic ACCESS_ALLOWED_ACE or ACCESS_DENIED_ACE from raw
// bytes. It returns the raw SID bytes (valid only while data is alive) and
// rejects malformed ACEs.
func parseACE(data []byte) (aceType, aceFlags uint8, mask uint32, sid []byte, ok bool) {
	if len(data) < 8 {
		return 0, 0, 0, nil, false
	}
	size := int(binary.LittleEndian.Uint16(data[2:4]))
	if size < 8 || size > len(data) {
		return 0, 0, 0, nil, false
	}
	sid = data[8:size]
	if len(sid) < 8 { // sizeof(SID): revision+count+authority = 8 bytes
		return 0, 0, 0, nil, false
	}
	return data[0], data[1], binary.LittleEndian.Uint32(data[4:8]), sid, true
}

type normalizedACLEntry struct {
	Principal string
	Type      string
	Mask      uint32
}

func validatePrincipal(principal string) *errs.Error {
	if principal == "" {
		return invalidArg("ACL principal is required")
	}
	if len(principal) > 256 {
		return invalidArg("ACL principal is too long")
	}
	if principal != strings.TrimSpace(principal) {
		return invalidArg("ACL principal must not have surrounding whitespace")
	}
	if err := validateNoControl(principal, "ACL principal"); err != nil {
		return err
	}
	if strings.ContainsAny(principal, `"`) {
		return invalidArg("invalid ACL principal")
	}
	return nil
}

// validateACLEntries validates a replacement DACL before any native call.
// Type must be allow or deny (empty is rejected). The Inherited flag is
// advisory on write: Windows computes inheritance, so every supplied entry is
// installed as an explicit ACE and the flag is ignored.
func validateACLEntries(entries []contract.ACLEntry) ([]normalizedACLEntry, *errs.Error) {
	if len(entries) > maxACLEntries {
		return nil, invalidArg(fmt.Sprintf("too many ACL entries (maximum %d)", maxACLEntries))
	}
	out := make([]normalizedACLEntry, 0, len(entries))
	for _, entry := range entries {
		principal := strings.TrimSpace(entry.Principal)
		if e := validatePrincipal(principal); e != nil {
			return nil, e
		}
		entryType := strings.ToLower(strings.TrimSpace(entry.Type))
		if entryType != "allow" && entryType != "deny" {
			return nil, invalidArg("ACL entry type must be allow or deny")
		}
		mask, ok := tokensToAccessMask(entry.Permissions)
		if !ok {
			return nil, invalidArg("invalid ACL permissions; use F, M, RX, R, W, D, N, specific tokens such as RD,WD, or 0xXXXXXXXX")
		}
		out = append(out, normalizedACLEntry{Principal: principal, Type: entryType, Mask: mask})
	}
	return out, nil
}

var octalModePattern = regexp.MustCompile(`^[0-7]{3,4}$`)

// normalizeWindowsMode parses an octal mode and projects it onto the Windows
// read-only attribute. Windows has no POSIX owner/group/other bits: a mode
// without any write bit (0222) becomes read-only, and a mode with at least one
// write bit clears read-only. The remaining bits are not represented and are
// documented as a lossy projection; ACLs are the authoritative model.
func normalizeWindowsMode(mode string) (readOnly bool, canonical string, e *errs.Error) {
	mode = strings.TrimSpace(mode)
	if !octalModePattern.MatchString(mode) {
		return false, "", invalidArg("mode must be a 3 or 4 digit octal permission string without special bits")
	}
	v, err := strconv.ParseUint(mode, 8, 32)
	if err != nil || v > 0o777 {
		return false, "", invalidArg("mode must be a 3 or 4 digit octal permission string without special bits")
	}
	canonical = fmt.Sprintf("%04o", v)
	return v&0o222 == 0, canonical, nil
}

// TRUSTEE_W and EXPLICIT_ACCESS_W layouts (64-bit ABI, verified by tests).
type trusteeW struct {
	MultipleTrustee          unsafe.Pointer
	MultipleTrusteeOperation uint32
	TrusteeForm              uint32
	TrusteeType              uint32
	Name                     unsafe.Pointer
}

type explicitAccessW struct {
	AccessPermissions uint32
	AccessMode        uint32
	Inheritance       uint32
	Trustee           trusteeW
}

const (
	trusteeFormSID     = 0 // TRUSTEE_IS_SID
	trusteeTypeUnknown = 0 // TRUSTEE_IS_UNKNOWN
	accessModeGrant    = 1 // GRANT_ACCESS
	accessModeDeny     = 3 // DENY_ACCESS
	aclInheritanceNone = 0 // NO_INHERITANCE
	aceFlagInherited   = 0x10
	aceTypeAllowed     = 0
	aceTypeDenied      = 1
)

// ---------------------------------------------------------------------------
// Local account and group helpers
// ---------------------------------------------------------------------------

const (
	maxWindowsUsernameRunes  = 20
	maxWindowsGroupNameBytes = 256
	maxWindowsPasswordRunes  = 256
	maxWindowsHomeBytes      = 1024
	maxUserGroupNames        = 128

	ufScript         uint32 = 0x0001
	ufAccountDisable uint32 = 0x0002
	ufNormalAccount  uint32 = 0x0200

	builtinAdministratorsSID = "S-1-5-32-544"
	builtinSystemSID         = "S-1-5-18"

	nerrGroupNotFound     uint32 = 2220
	nerrUserNotFound      uint32 = 2221
	nerrGroupExists       uint32 = 2223
	nerrUserExists        uint32 = 2224
	nerrPasswordTooShort  uint32 = 2245
	nerrPasswordTooRecent uint32 = 2246

	errNoSuchAlias      uint32 = 1376
	errMemberNotInAlias uint32 = 1377
	errMemberInAlias    uint32 = 1378
	errAliasExists      uint32 = 1375
	errNoSuchMember     uint32 = 1387
	errPasswordRestrict uint32 = 1325
)

var sidStringPattern = regexp.MustCompile(`^[Ss]-[0-9A-Za-z-]{1,183}$`)

func validateWindowsUsername(name string) *errs.Error {
	if name == "" {
		return invalidArg("username is required")
	}
	if name != strings.TrimSpace(name) {
		return invalidArg("username must not have surrounding whitespace")
	}
	if utf8.RuneCountInString(name) > maxWindowsUsernameRunes {
		return invalidArg("username exceeds the 20 character Windows account name limit")
	}
	if err := validateNoControl(name, "username"); err != nil {
		return err
	}
	if strings.ContainsAny(name, "\"/\\[]:;|=,+*?<>@") {
		return invalidArg("username contains characters that are not allowed in a Windows account name")
	}
	if strings.HasSuffix(name, ".") || strings.Trim(name, ". ") == "" {
		return invalidArg("invalid username")
	}
	return nil
}

func validateWindowsGroupName(name string) *errs.Error {
	if name == "" {
		return invalidArg("group name is required")
	}
	if name != strings.TrimSpace(name) {
		return invalidArg("group name must not have surrounding whitespace")
	}
	if len(name) > maxWindowsGroupNameBytes {
		return invalidArg("group name is too long")
	}
	if err := validateNoControl(name, "group name"); err != nil {
		return err
	}
	if strings.ContainsAny(name, "\"/\\[]:;|=,+*?<>@") {
		return invalidArg("group name contains characters that are not allowed in a Windows local group name")
	}
	if strings.HasSuffix(name, ".") || strings.Trim(name, ". ") == "" {
		return invalidArg("invalid group name")
	}
	return nil
}

// validateWindowsPassword rejects empty/control-containing passwords without
// ever including the password in the returned error.
func validateWindowsPassword(password string) *errs.Error {
	if password == "" {
		return invalidArg("password is required")
	}
	if !utf8.ValidString(password) {
		return invalidArg("password is not valid UTF-8")
	}
	if utf8.RuneCountInString(password) > maxWindowsPasswordRunes {
		return invalidArg("password is too long")
	}
	for _, r := range password {
		if r == 0 || unicode.IsControl(r) {
			return invalidArg("password must not contain control characters")
		}
	}
	return nil
}

func validateWindowsHome(home string) *errs.Error {
	if home == "" {
		return nil
	}
	if home != strings.TrimSpace(home) {
		return invalidArg("home path must not have surrounding whitespace")
	}
	if len(home) > maxWindowsHomeBytes {
		return invalidArg("home path is too long")
	}
	return validateNoControl(home, "home path")
}

func validateSIDString(gid string) *errs.Error {
	if !sidStringPattern.MatchString(gid) {
		return invalidArg("invalid SID")
	}
	return nil
}

func normalizeGroupNameList(groups []string, required bool) ([]string, *errs.Error) {
	if len(groups) > maxUserGroupNames {
		return nil, invalidArg(fmt.Sprintf("too many groups (maximum %d)", maxUserGroupNames))
	}
	out := make([]string, 0, len(groups))
	seen := map[string]bool{}
	for _, raw := range groups {
		name := strings.TrimSpace(raw)
		if e := validateWindowsGroupName(name); e != nil {
			return nil, e
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	if required && len(out) == 0 {
		return nil, invalidArg("at least one group is required")
	}
	return out, nil
}

var userChangeActions = map[string]bool{
	"create": true, "update": true, "delete": true, "set_password": true,
	"add_group": true, "remove_group": true, "lock": true, "unlock": true,
}

var groupChangeActions = map[string]bool{
	"create": true, "delete": true, "add_member": true, "remove_member": true,
}

// normalizeUserChange validates a UserChange before any Win32 account API is
// called. Password material is never included in an error message.
func normalizeUserChange(change contract.UserChange) (contract.UserChange, *errs.Error) {
	out := contract.UserChange{}
	action := strings.ToLower(strings.TrimSpace(change.Action))
	if !userChangeActions[action] {
		return out, invalidArg("user action must be one of create, update, delete, set_password, add_group, remove_group, lock, unlock")
	}
	out.Action = action
	username := strings.TrimSpace(change.Username)
	if e := validateWindowsUsername(username); e != nil {
		return out, e
	}
	out.Username = username

	if strings.TrimSpace(change.Shell) != "" {
		return out, contract.Unsupported(platformName, contract.CapUserApply,
			"Windows local accounts do not have a login shell field; shell cannot be set")
	}
	if change.RemoveHome {
		return out, contract.Unsupported(platformName, contract.CapUserApply,
			"removing a user's home directory is not supported; use filesystem.delete")
	}
	home := strings.TrimSpace(change.Home)
	if e := validateWindowsHome(home); e != nil {
		return out, e
	}
	uid := strings.TrimSpace(change.UID)
	gid := strings.TrimSpace(change.GID)
	password := change.Password

	switch action {
	case "create":
		if uid != "" {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"Windows assigns account SIDs automatically; uid cannot be set")
		}
		if gid != "" {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"Windows local accounts do not have a settable primary group; use groups on create or add_group later")
		}
		if change.System {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"creating built-in/system accounts is not supported")
		}
		if e := validateWindowsPassword(password); e != nil {
			return out, e
		}
		groups, e := normalizeGroupNameList(change.Groups, false)
		if e != nil {
			return out, e
		}
		out.Password = password
		out.Home = home
		out.Groups = groups
	case "update":
		if uid != "" {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"Windows account SIDs are immutable; uid cannot be set")
		}
		if gid != "" {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"primary group assignment is not supported; use add_group/remove_group")
		}
		if len(change.Groups) > 0 {
			return out, contract.Unsupported(platformName, contract.CapUserApply,
				"use add_group/remove_group to change group membership")
		}
		if password != "" {
			return out, invalidArg("password is only accepted by create and set_password")
		}
		if home == "" {
			return out, invalidArg("update requires a home path")
		}
		out.Home = home
	case "delete":
		if password != "" || home != "" || len(change.Groups) > 0 || uid != "" || gid != "" {
			return out, invalidArg("delete accepts only a username")
		}
	case "set_password":
		if password == "" {
			return out, invalidArg("password is required for set_password")
		}
		if e := validateWindowsPassword(password); e != nil {
			return out, e
		}
		if home != "" || len(change.Groups) > 0 || uid != "" || gid != "" {
			return out, invalidArg("set_password accepts only a username and password")
		}
		out.Password = password
	case "add_group", "remove_group":
		if password != "" || home != "" || uid != "" || gid != "" {
			return out, invalidArg(action + " accepts only a username and groups")
		}
		groups, e := normalizeGroupNameList(change.Groups, true)
		if e != nil {
			return out, e
		}
		out.Groups = groups
	case "lock", "unlock":
		if password != "" || home != "" || len(change.Groups) > 0 || uid != "" || gid != "" {
			return out, invalidArg(action + " accepts only a username")
		}
	}
	return out, nil
}

// normalizeGroupChange validates a GroupChange before any Win32 group API is
// called.
func normalizeGroupChange(change contract.GroupChange) (contract.GroupChange, *errs.Error) {
	out := contract.GroupChange{}
	action := strings.ToLower(strings.TrimSpace(change.Action))
	if !groupChangeActions[action] {
		return out, invalidArg("group action must be one of create, delete, add_member, remove_member")
	}
	out.Action = action
	name := strings.TrimSpace(change.Name)
	gid := strings.TrimSpace(change.GID)
	member := strings.TrimSpace(change.Member)

	if action == "create" {
		if gid != "" {
			return out, contract.Unsupported(platformName, contract.CapGroupApply,
				"Windows assigns group SIDs automatically; gid cannot be set")
		}
		if change.System {
			return out, contract.Unsupported(platformName, contract.CapGroupApply,
				"creating built-in/system groups is not supported")
		}
		if e := validateWindowsGroupName(name); e != nil {
			return out, e
		}
		if member != "" {
			return out, invalidArg("create accepts only a group name")
		}
		out.Name = name
		return out, nil
	}
	if name == "" && gid == "" {
		return out, invalidArg("group name or gid is required")
	}
	if name != "" {
		if e := validateWindowsGroupName(name); e != nil {
			return out, e
		}
	}
	if gid != "" {
		if e := validateSIDString(gid); e != nil {
			return out, e
		}
	}
	if action == "delete" {
		if member != "" {
			return out, invalidArg("delete accepts only a group name or gid")
		}
	} else {
		if member == "" {
			return out, invalidArg("member is required")
		}
		if e := validatePrincipal(member); e != nil {
			return out, e
		}
		out.Member = member
	}
	out.Name = name
	out.GID = gid
	return out, nil
}

func sidLastRID(sid string) (uint32, bool) {
	i := strings.LastIndexByte(sid, '-')
	if i < 0 || i+1 >= len(sid) {
		return 0, false
	}
	v, err := strconv.ParseUint(sid[i+1:], 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

// sidIsBuiltinUser reports whether a SID belongs to a built-in local user
// account (Administrator/Guest/DefaultAccount/WDAGUtilityAccount/krbtgt) or a
// well-known system identity. It is a safety heuristic, not an authorization
// decision.
func sidIsBuiltinUser(sid string) bool {
	switch sid {
	case builtinSystemSID, "S-1-5-19", "S-1-5-20":
		return true
	}
	if !strings.HasPrefix(sid, "S-1-5-21-") {
		return false
	}
	rid, ok := sidLastRID(sid)
	return ok && rid >= 500 && rid <= 504
}

// sidIsBuiltinGroup reports whether a SID is a built-in/system local group.
func sidIsBuiltinGroup(sid string) bool {
	if strings.HasPrefix(sid, "S-1-5-32-") {
		return true
	}
	if strings.HasPrefix(sid, "S-1-5-21-") {
		if rid, ok := sidLastRID(sid); ok && rid < 1000 {
			return true
		}
	}
	return sid == builtinSystemSID
}

func sidIsBuiltinAdministrator(sid string) bool {
	if sid == builtinSystemSID {
		return true
	}
	if !strings.HasPrefix(sid, "S-1-5-21-") {
		return false
	}
	rid, ok := sidLastRID(sid)
	return ok && rid == 500
}

// replaceSIDLastSubAuthority returns a copy of a binary SID with its last
// sub-authority replaced by rid. It is used to derive a primary-group SID
// from a user SID and USER_INFO_4.primary_group_id.
func replaceSIDLastSubAuthority(sid []byte, rid uint32) ([]byte, bool) {
	if len(sid) < 8 {
		return nil, false
	}
	count := int(sid[1])
	if count <= 0 || len(sid) < 8+count*4 {
		return nil, false
	}
	out := append([]byte(nil), sid...)
	off := 8 + (count-1)*4
	binary.LittleEndian.PutUint32(out[off:off+4], rid)
	return out, true
}

// accountStatusError converts a NetAPI32 status code into a stable adapter
// error. It never includes OS-provided message text.
func accountStatusError(capability string, status uint32) *errs.Error {
	if status == 0 {
		return nil
	}
	switch status {
	case 5:
		e := errs.New(errs.PermissionDenied, "permission denied")
		e.Platform = platformName
		return e
	case nerrUserNotFound, nerrGroupNotFound, errNoSuchAlias, errNoSuchMember, 1317:
		e := errs.New(errs.NotFound, "account or group not found")
		e.Platform = platformName
		return e
	case errMemberNotInAlias:
		e := errs.New(errs.NotFound, "member is not in the group")
		e.Platform = platformName
		return e
	case nerrUserExists, nerrGroupExists, errAliasExists:
		e := errs.New(errs.Conflict, "account or group already exists")
		e.Platform = platformName
		return e
	case errMemberInAlias:
		e := errs.New(errs.Conflict, "member is already in the group")
		e.Platform = platformName
		return e
	case 87, 123, 1337, 1388:
		e := errs.New(errs.InvalidArgument, "invalid account name, SID, or parameter")
		e.Platform = platformName
		return e
	case errPasswordRestrict, nerrPasswordTooShort, nerrPasswordTooRecent:
		e := errs.New(errs.InvalidArgument, "password does not meet the local password policy")
		e.Platform = platformName
		return e
	}
	return contract.Failed(platformName, capability, int(status))
}

// NetAPI32 structure mirrors (64-bit ABI, verified by host layout tests).
// USER_INFO_1 is used by NetUserEnum level 1 and NetUserAdd level 1.
type userInfo1 struct {
	Name        *uint16
	Password    *uint16
	PasswordAge uint32
	Priv        uint32
	HomeDir     *uint16
	Comment     *uint16
	Flags       uint32
	ScriptPath  *uint16
}

// userInfo4 mirrors USER_INFO_4. Only PrimaryGroupID is read; pointer fields
// are represented as uintptr because they are never dereferenced here.
type userInfo4 struct {
	Name            uintptr
	Password        uintptr
	PasswordAge     uint32
	Priv            uint32
	HomeDir         uintptr
	Comment         uintptr
	Flags           uint32
	_               uint32
	ScriptPath      uintptr
	AuthFlags       uint32
	_               uint32
	FullName        uintptr
	UsrComment      uintptr
	Parms           uintptr
	Workstations    uintptr
	LastLogon       uint32
	LastLogoff      uint32
	AcctExpires     uint32
	MaxStorage      uint32
	UnitsPerWeek    uint32
	_               uint32
	LogonHours      uintptr
	BadPwCount      uint32
	NumLogons       uint32
	LogonServer     uintptr
	CountryCode     uint32
	CodePage        uint32
	UserSID         uintptr
	PrimaryGroupID  uint32
	_               uint32
	Profile         uintptr
	HomeDirDrive    uintptr
	PasswordExpired uint32
	_               uint32
}

type localGroupInfo0 struct {
	Name *uint16
}

type localGroupInfo1 struct {
	Name    *uint16
	Comment *uint16
}

// userInfo1002 / userInfo1003 / userInfo1004 are the fixed single-field
// buffers used with NetUserSetInfo levels 1002 (flags), 1003 (password) and
// 1004 (home directory).
type userInfo1002 struct {
	Flags uint32
}

type userInfo1003 struct {
	Password *uint16
}

type userInfo1004 struct {
	HomeDir *uint16
}

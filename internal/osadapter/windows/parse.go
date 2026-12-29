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

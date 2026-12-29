//go:build linux

package linux

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

const (
	iptablesChain      = "NEXPANEL"
	nftTable           = "nexpanel"
	maxFirewallRules   = 256
	maxFirewallComment = 128
)

var firewallCommentPattern = regexp.MustCompile(`^[A-Za-z0-9 _.,:/@+-]{0,128}$`)

type normalizedFirewallRule struct {
	Action     string // accept, drop or reject
	Protocol   string // tcp, udp, icmp, icmpv6 or all
	HasPort    bool
	PortStart  int
	PortEnd    int
	HasSource  bool
	Source     string
	SourceIPv6 bool
	Comment    string
}

type iptablesJump struct {
	Position int
	Args     []string
}

type firewallSnapshot struct {
	Backend string

	// nftables: raw previous managed table text (empty when absent).
	NFTExisted   bool
	NFTTableText []byte

	// iptables: managed chain rules and jumps from INPUT.
	ChainExisted bool
	ChainRules   [][]string
	InputJumps   []iptablesJump
}

type firewallTransaction struct {
	snapshot firewallSnapshot
	timer    *time.Timer
	done     bool
}

func normalizeFirewallAction(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "accept", "allow":
		return "accept", true
	case "drop", "deny":
		return "drop", true
	case "reject":
		return "reject", true
	default:
		return "", false
	}
}

func normalizeFirewallProtocol(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "any":
		return "all", true
	case "tcp", "udp", "icmp", "icmpv6", "ipv6-icmp":
		if strings.ToLower(strings.TrimSpace(raw)) == "ipv6-icmp" {
			return "icmpv6", true
		}
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func parseFirewallPort(raw string) (start, end int, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, false
	}
	sep := ""
	if strings.Contains(raw, ":") {
		sep = ":"
	} else if strings.Contains(raw, "-") {
		sep = "-"
	}
	parseOne := func(s string) (int, bool) {
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 65535 {
			return 0, false
		}
		return n, true
	}
	if sep == "" {
		n, ok := parseOne(raw)
		return n, n, ok
	}
	parts := strings.Split(raw, sep)
	if len(parts) != 2 {
		return 0, 0, false
	}
	a, ok1 := parseOne(parts[0])
	b, ok2 := parseOne(parts[1])
	if !ok1 || !ok2 || a > b {
		return 0, 0, false
	}
	return a, b, true
}

func canonicalFirewallSource(raw string) (source string, ipv6 bool, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, false
	}
	if ip := net.ParseIP(raw); ip != nil {
		if ip.To4() != nil {
			return ip.String() + "/32", false, true
		}
		return ip.String() + "/128", true, true
	}
	_, ipnet, err := net.ParseCIDR(raw)
	if err != nil {
		return "", false, false
	}
	return ipnet.String(), ipnet.IP.To4() == nil, true
}

func validateFirewallRuleset(ruleset contract.FirewallRuleset, backend string) ([]normalizedFirewallRule, *errs.Error) {
	if len(ruleset.Rules) > maxFirewallRules {
		return nil, invalidArg("too many firewall rules (maximum %d)", maxFirewallRules)
	}
	out := make([]normalizedFirewallRule, 0, len(ruleset.Rules))
	for _, rule := range ruleset.Rules {
		action, ok := normalizeFirewallAction(rule.Action)
		if !ok {
			return nil, invalidArg("invalid firewall action %q", rule.Action)
		}
		protocol, ok := normalizeFirewallProtocol(rule.Protocol)
		if !ok {
			return nil, invalidArg("invalid firewall protocol %q", rule.Protocol)
		}
		normalized := normalizedFirewallRule{Action: action, Protocol: protocol}
		if strings.TrimSpace(rule.Port) != "" {
			start, end, ok := parseFirewallPort(rule.Port)
			if !ok {
				return nil, invalidArg("invalid firewall port %q", rule.Port)
			}
			if protocol != "tcp" && protocol != "udp" {
				return nil, invalidArg("firewall port requires tcp or udp protocol")
			}
			normalized.HasPort = true
			normalized.PortStart = start
			normalized.PortEnd = end
		}
		sourceRaw := strings.TrimSpace(rule.Source)
		if sourceRaw != "" && !strings.EqualFold(sourceRaw, "any") {
			source, ipv6, ok := canonicalFirewallSource(sourceRaw)
			if !ok {
				return nil, invalidArg("invalid firewall source %q", rule.Source)
			}
			normalized.HasSource = true
			normalized.Source = source
			normalized.SourceIPv6 = ipv6
		}
		if rule.Comment != "" {
			if !firewallCommentPattern.MatchString(rule.Comment) {
				return nil, invalidArg("invalid firewall comment")
			}
			normalized.Comment = rule.Comment
		}
		if normalized.HasSource {
			if protocol == "icmp" && normalized.SourceIPv6 {
				return nil, invalidArg("icmp protocol requires an IPv4 source")
			}
			if protocol == "icmpv6" && !normalized.SourceIPv6 {
				return nil, invalidArg("icmpv6 protocol requires an IPv6 source")
			}
		}
		if backend == "iptables" {
			if normalized.HasSource && normalized.SourceIPv6 {
				return nil, invalidArg("iptables backend supports IPv4 sources only")
			}
			if protocol == "icmpv6" {
				return nil, invalidArg("iptables backend does not support icmpv6")
			}
		}
		out = append(out, normalized)
	}
	return out, nil
}

func iptablesRuleArgs(rule normalizedFirewallRule) []string {
	args := []string{"-w", "-A", iptablesChain}
	if rule.HasSource {
		args = append(args, "-s", rule.Source)
	}
	if rule.Protocol != "all" {
		args = append(args, "-p", rule.Protocol)
	}
	if rule.HasPort {
		if rule.PortStart == rule.PortEnd {
			args = append(args, "--dport", strconv.Itoa(rule.PortStart))
		} else {
			args = append(args, "--dport", fmt.Sprintf("%d:%d", rule.PortStart, rule.PortEnd))
		}
	}
	if rule.Comment != "" {
		args = append(args, "-m", "comment", "--comment", rule.Comment)
	}
	switch rule.Action {
	case "drop":
		args = append(args, "-j", "DROP")
	case "reject":
		args = append(args, "-j", "REJECT")
	default:
		args = append(args, "-j", "ACCEPT")
	}
	return args
}

func nftRuleExpression(rule normalizedFirewallRule) string {
	var parts []string
	if rule.HasSource {
		if rule.SourceIPv6 {
			parts = append(parts, "ip6 saddr "+rule.Source)
		} else {
			parts = append(parts, "ip saddr "+rule.Source)
		}
	}
	switch rule.Protocol {
	case "tcp", "udp":
		parts = append(parts, rule.Protocol)
		if rule.HasPort {
			if rule.PortStart == rule.PortEnd {
				parts = append(parts, "dport "+strconv.Itoa(rule.PortStart))
			} else {
				parts = append(parts, fmt.Sprintf("dport %d-%d", rule.PortStart, rule.PortEnd))
			}
		}
	case "icmp":
		parts = append(parts, "meta l4proto icmp")
	case "icmpv6":
		parts = append(parts, "meta l4proto ipv6-icmp")
	}
	switch rule.Action {
	case "drop":
		parts = append(parts, "drop")
	case "reject":
		parts = append(parts, "reject")
	default:
		parts = append(parts, "accept")
	}
	if rule.Comment != "" {
		parts = append(parts, `comment "`+rule.Comment+`"`)
	}
	return strings.Join(parts, " ")
}

func buildNFTScript(rules []normalizedFirewallRule) []byte {
	var b strings.Builder
	b.WriteString("table inet " + nftTable + " {\n")
	b.WriteString("\tchain input {\n")
	b.WriteString("\t\ttype filter hook input priority 0; policy accept;\n")
	for _, rule := range rules {
		b.WriteString("\t\t")
		b.WriteString(nftRuleExpression(rule))
		b.WriteString("\n")
	}
	b.WriteString("\t}\n")
	b.WriteString("}\n")
	return []byte(b.String())
}

func tokenizeIptablesLine(line string) ([]string, bool) {
	var tokens []string
	var b strings.Builder
	inQuote := false
	escaped := false
	hasToken := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			hasToken = true
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			hasToken = true
			continue
		}
		if !inQuote && (c == ' ' || c == '\t') {
			if hasToken {
				tokens = append(tokens, b.String())
				b.Reset()
				hasToken = false
			}
			continue
		}
		b.WriteByte(c)
		hasToken = true
	}
	if escaped || inQuote {
		return nil, false
	}
	if hasToken {
		tokens = append(tokens, b.String())
	}
	return tokens, true
}

func iptablesResourceMissing(res commandResult) bool {
	msg := strings.ToLower(string(res.Stderr) + "\n" + string(res.Stdout))
	for _, needle := range []string{"no chain", "does not exist", "no such file", "bad rule"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func nftTableMissing(res commandResult) bool {
	msg := strings.ToLower(string(res.Stderr) + "\n" + string(res.Stdout))
	for _, needle := range []string{"no such file or directory", "does not exist", "not found", "no such table"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (a *Adapter) captureIptablesSnapshot(ctx context.Context) (firewallSnapshot, *errs.Error) {
	capability := contract.CapFirewallApply
	snap := firewallSnapshot{Backend: "iptables"}
	res, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-S", iptablesChain}, 0)
	if e != nil {
		if isNativeExit(e, 1) && iptablesResourceMissing(res) {
			snap.ChainExisted = false
		} else {
			return firewallSnapshot{}, e
		}
	} else {
		snap.ChainExisted = true
		for _, line := range strings.Split(string(res.Stdout), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			tokens, ok := tokenizeIptablesLine(line)
			if !ok {
				return firewallSnapshot{}, contract.Failed(platformName, capability, "unparseable_iptables_rule")
			}
			if len(tokens) >= 2 && tokens[0] == "-A" && tokens[1] == iptablesChain {
				snap.ChainRules = append(snap.ChainRules, append([]string(nil), tokens[2:]...))
			}
		}
	}
	inputRes, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-S", "INPUT"}, 0)
	if e != nil {
		return firewallSnapshot{}, e
	}
	ruleIndex := 0
	for _, line := range strings.Split(string(inputRes.Stdout), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		tokens, ok := tokenizeIptablesLine(line)
		if !ok {
			return firewallSnapshot{}, contract.Failed(platformName, capability, "unparseable_iptables_rule")
		}
		if len(tokens) < 2 || tokens[0] != "-A" || tokens[1] != "INPUT" {
			continue
		}
		position := ruleIndex
		ruleIndex++
		for i := 2; i+1 < len(tokens); i++ {
			if tokens[i] == "-j" && tokens[i+1] == iptablesChain {
				snap.InputJumps = append(snap.InputJumps, iptablesJump{
					Position: position,
					Args:     append([]string(nil), tokens[2:]...),
				})
				break
			}
		}
	}
	return snap, nil
}

func (a *Adapter) captureNFTSnapshot(ctx context.Context) (firewallSnapshot, *errs.Error) {
	capability := contract.CapFirewallApply
	snap := firewallSnapshot{Backend: "nftables"}
	res, e := a.runCommand(ctx, capability, "nft", []string{"list", "table", "inet", nftTable}, 0)
	if e != nil {
		if nftTableMissing(res) {
			return snap, nil
		}
		return firewallSnapshot{}, e
	}
	snap.NFTExisted = true
	snap.NFTTableText = append([]byte(nil), res.Stdout...)
	return snap, nil
}

func (a *Adapter) runNFTFile(ctx context.Context, capability string, script []byte) *errs.Error {
	f, err := os.CreateTemp("", "nexpanel-nft-*")
	if err != nil {
		return contract.Failed(platformName, capability, "create_temp_file")
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return contract.Failed(platformName, capability, "temp_file_chmod")
	}
	if _, err := f.Write(script); err != nil {
		f.Close()
		return contract.Failed(platformName, capability, "temp_file_write")
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return contract.Failed(platformName, capability, "temp_file_sync")
	}
	if err := f.Close(); err != nil {
		return contract.Failed(platformName, capability, "temp_file_close")
	}
	_, e := a.runCommand(ctx, capability, "nft", []string{"-f", name}, 0)
	return e
}

func (a *Adapter) applyNFTFirewall(ctx context.Context, snap firewallSnapshot, rules []normalizedFirewallRule) *errs.Error {
	capability := contract.CapFirewallApply
	if snap.NFTExisted {
		if _, e := a.runCommand(ctx, capability, "nft", []string{"delete", "table", "inet", nftTable}, 0); e != nil {
			return e
		}
	}
	return a.runNFTFile(ctx, capability, buildNFTScript(rules))
}

func (a *Adapter) applyIptablesFirewall(ctx context.Context, snap firewallSnapshot, rules []normalizedFirewallRule) *errs.Error {
	capability := contract.CapFirewallApply
	if snap.ChainExisted {
		if _, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-F", iptablesChain}, 0); e != nil {
			return e
		}
	} else {
		if _, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-N", iptablesChain}, 0); e != nil {
			return e
		}
	}
	for _, rule := range rules {
		if _, e := a.runCommand(ctx, capability, "iptables", iptablesRuleArgs(rule), 0); e != nil {
			return e
		}
	}
	res, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-C", "INPUT", "-j", iptablesChain}, 0)
	if e != nil {
		if !isNativeExit(e, 1) && !iptablesResourceMissing(res) {
			return e
		}
		if _, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-I", "INPUT", "1", "-j", iptablesChain}, 0); e != nil {
			return e
		}
	}
	return nil
}

func (a *Adapter) restoreFirewallSnapshot(ctx context.Context, snap firewallSnapshot) *errs.Error {
	capability := contract.CapFirewallApply
	if snap.Backend == "nftables" {
		res, e := a.runCommand(ctx, capability, "nft", []string{"delete", "table", "inet", nftTable}, 0)
		if e != nil && !nftTableMissing(res) {
			return e
		}
		if snap.NFTExisted {
			return a.runNFTFile(ctx, capability, snap.NFTTableText)
		}
		return nil
	}

	// Remove every jump to the managed chain before deleting the chain.
	for i := 0; i < 64; i++ {
		res, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-D", "INPUT", "-j", iptablesChain}, 0)
		if e != nil {
			if isNativeExit(e, 1) || iptablesResourceMissing(res) {
				break
			}
			return e
		}
	}
	for _, args := range [][]string{
		{"-w", "-F", iptablesChain},
		{"-w", "-X", iptablesChain},
	} {
		res, e := a.runCommand(ctx, capability, "iptables", args, 0)
		if e != nil && !isNativeExit(e, 1) && !iptablesResourceMissing(res) {
			return e
		}
	}
	if snap.ChainExisted {
		if _, e := a.runCommand(ctx, capability, "iptables", []string{"-w", "-N", iptablesChain}, 0); e != nil {
			return e
		}
		for _, ruleArgs := range snap.ChainRules {
			args := append([]string{"-w", "-A", iptablesChain}, ruleArgs...)
			if _, e := a.runCommand(ctx, capability, "iptables", args, 0); e != nil {
				return e
			}
		}
	}
	for _, jump := range snap.InputJumps {
		args := []string{"-w", "-I", "INPUT", strconv.Itoa(jump.Position + 1)}
		args = append(args, jump.Args...)
		if _, e := a.runCommand(ctx, capability, "iptables", args, 0); e != nil {
			return e
		}
	}
	return nil
}

// FirewallApply applies a validated ruleset to a dedicated managed chain
// (iptables NEXPANEL + INPUT jump) or table/chain (nftables inet nexpanel /
// input). Previous managed state is snapshotted so failures and timeouts can
// roll back without touching unrelated rules.
func (a *Adapter) FirewallApply(ctx context.Context, rules contract.FirewallRuleset) (string, *errs.Error) {
	capability := contract.CapFirewallApply
	if err := ctx.Err(); err != nil {
		return "", a.ctxError(capability, err)
	}
	backend, ok := a.detectFirewallBackend()
	if !ok {
		return "", contract.Unsupported(platformName, capability,
			"no supported firewall tool found (nft, iptables, ufw, firewall-cmd)")
	}
	if backend.name != "nftables" && backend.name != "iptables" {
		return "", contract.Unsupported(platformName, capability,
			"firewall apply supports nftables and iptables only; detected "+backend.name)
	}
	normalized, e := validateFirewallRuleset(rules, backend.name)
	if e != nil {
		return "", e
	}
	var snap firewallSnapshot
	if backend.name == "nftables" {
		snap, e = a.captureNFTSnapshot(ctx)
	} else {
		snap, e = a.captureIptablesSnapshot(ctx)
	}
	if e != nil {
		return "", e
	}
	if backend.name == "nftables" {
		e = a.applyNFTFirewall(ctx, snap, normalized)
	} else {
		e = a.applyIptablesFirewall(ctx, snap, normalized)
	}
	if e != nil {
		_ = a.restoreFirewallSnapshot(context.Background(), snap)
		return "", e
	}
	id := newOperationID("fw")
	tx := &firewallTransaction{snapshot: snap}
	a.txMu.Lock()
	if a.firewallTxs == nil {
		a.firewallTxs = map[string]*firewallTransaction{}
	}
	a.firewallTxs[id] = tx
	tx.timer = time.AfterFunc(a.firewallRollbackTimeout, func() { a.autoRollbackFirewall(id) })
	a.txMu.Unlock()
	return id, nil
}

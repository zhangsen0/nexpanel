//go:build linux

package linux

import (
	"context"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

type firewallBackend struct {
	name string
	tool string
}

func (a *Adapter) detectFirewallBackend() (firewallBackend, bool) {
	for _, b := range []firewallBackend{
		{name: "nftables", tool: "nft"},
		{name: "iptables", tool: "iptables"},
		{name: "ufw", tool: "ufw"},
		{name: "firewalld", tool: "firewall-cmd"},
	} {
		if _, ok := a.lookTool(b.tool); ok {
			return b, true
		}
	}
	return firewallBackend{}, false
}

// FirewallStatus reports firewall state read-only using the first detected
// backend. Rules are parsed into structured maps; raw command output is never
// returned.
func (a *Adapter) FirewallStatus(ctx context.Context) (contract.FirewallInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.FirewallInfo{}, a.ctxError(contract.CapFirewallStatus, err)
	}
	backend, ok := a.detectFirewallBackend()
	if !ok {
		return contract.FirewallInfo{}, contract.Unsupported(platformName, contract.CapFirewallStatus,
			"no supported firewall tool found (nft, iptables, ufw, firewall-cmd)")
	}
	switch backend.name {
	case "nftables":
		res, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"list", "ruleset"}, 0)
		if e != nil {
			return contract.FirewallInfo{}, e
		}
		rules := parseNftRuleset(string(res.Stdout))
		return contract.FirewallInfo{Backend: "nftables", Enabled: len(rules) > 0, Rules: rules}, nil
	case "iptables":
		res, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"-S"}, 0)
		if e != nil {
			return contract.FirewallInfo{}, e
		}
		rules := parseIptablesRules(string(res.Stdout))
		return contract.FirewallInfo{Backend: "iptables", Enabled: len(rules) > 0, Rules: rules}, nil
	case "ufw":
		res, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"status"}, 0)
		if e != nil {
			return contract.FirewallInfo{}, e
		}
		return parseUFWStatus(string(res.Stdout)), nil
	default: // firewalld
		stateRes, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"--state"}, 0)
		if e != nil {
			// A stopped firewalld exits non-zero with "not running"; report
			// it as disabled rather than failing the status call.
			if strings.Contains(strings.ToLower(string(stateRes.Stdout)), "not running") {
				return contract.FirewallInfo{Backend: "firewalld", Enabled: false, Rules: []any{}}, nil
			}
			return contract.FirewallInfo{}, e
		}
		enabled := strings.Contains(strings.ToLower(string(stateRes.Stdout)), "running")
		res, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"--list-all"}, 0)
		if e != nil {
			return contract.FirewallInfo{}, e
		}
		rules := parseFirewalldList(string(res.Stdout))
		return contract.FirewallInfo{Backend: "firewalld", Enabled: enabled, Rules: rules}, nil
	}
}

// parseNftRuleset converts human-readable `nft list ruleset` output into a
// flat, backend-neutral summary. Older nft releases (notably 0.9.8) emit
// unusable "xt": null entries for xt-compat rules in JSON mode, so the text
// form is parsed instead; raw command output is never exposed as an API value.
func parseNftRuleset(output string) []any {
	rules := make([]any, 0, 16)
	family, table, chain := "", "", ""
	depth := 0
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "table ") && strings.HasSuffix(line, "{") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				family, table = fields[1], fields[2]
			}
			depth++
			continue
		}
		if strings.HasPrefix(line, "chain ") && strings.HasSuffix(line, "{") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				chain = fields[1]
			}
			depth++
			continue
		}
		if strings.HasSuffix(line, "{") {
			depth++
			continue
		}
		if line == "}" || strings.HasPrefix(line, "}") {
			if depth > 0 {
				depth--
			}
			if depth <= 1 {
				chain = ""
			}
			if depth == 0 {
				family, table = "", ""
			}
			continue
		}
		if chain == "" || strings.HasPrefix(line, "type ") || strings.HasPrefix(line, "policy ") {
			continue
		}
		rule := parseNFTRuleLine(line)
		if family != "" {
			rule["family"] = family
		}
		if table != "" {
			rule["table"] = table
		}
		rule["chain"] = chain
		rules = append(rules, rule)
	}
	return rules
}

func parseNFTRuleLine(line string) map[string]any {
	rule := map[string]any{}
	fields := strings.Fields(line)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		switch f {
		case "l4proto":
			if i+1 < len(fields) {
				rule["protocol"] = strings.ToLower(strings.Trim(fields[i+1], "{},;"))
				i++
			}
		case "ip", "ip6":
			if i+2 < len(fields) && (fields[i+1] == "saddr" || fields[i+1] == "daddr") {
				key := "source"
				if fields[i+1] == "daddr" {
					key = "destination"
				}
				val, next := nftTokenValue(fields, i+2)
				if val != "" {
					rule[key] = val
				}
				i = next
			}
		case "tcp", "udp", "icmp", "icmpv6", "sctp":
			if _, ok := rule["protocol"]; !ok {
				rule["protocol"] = f
			}
			if i+1 < len(fields) && (fields[i+1] == "dport" || fields[i+1] == "sport") {
				val, next := nftTokenValue(fields, i+2)
				if val != "" {
					rule["port"] = val
				}
				i = next
			}
		case "dport", "sport":
			val, next := nftTokenValue(fields, i+1)
			if val != "" {
				rule["port"] = val
			}
			i = next
		case "accept", "drop", "reject", "return", "masquerade", "queue":
			rule["action"] = f
		case "jump", "goto":
			if i+1 < len(fields) {
				rule["action"] = f
				rule["target"] = strings.Trim(fields[i+1], ";")
				i++
			}
		case "comment":
			if i+1 < len(fields) {
				rest := strings.Join(fields[i+1:], " ")
				if strings.HasPrefix(rest, "\"") {
					if end := strings.Index(rest[1:], "\""); end >= 0 {
						rule["comment"] = rest[1 : end+1]
						i = len(fields)
					}
				}
			}
		}
	}
	return rule
}

func nftTokenValue(fields []string, idx int) (string, int) {
	if idx >= len(fields) {
		return "", idx
	}
	if fields[idx] == "{" {
		var parts []string
		j := idx + 1
		for ; j < len(fields); j++ {
			tok := fields[j]
			if strings.Contains(tok, "}") {
				tok = strings.Trim(tok, "},;")
				if tok != "" {
					parts = append(parts, tok)
				}
				break
			}
			parts = append(parts, strings.Trim(tok, ","))
		}
		return strings.Join(parts, ","), j
	}
	return strings.Trim(fields[idx], "{};,()"), idx
}

func parseIptablesRules(output string) []any {
	rules := make([]any, 0, 16)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		rule := map[string]any{}
		switch fields[0] {
		case "-P":
			if len(fields) >= 3 {
				rule["type"] = "policy"
				rule["chain"] = fields[1]
				rule["action"] = fields[2]
			}
		case "-N":
			if len(fields) >= 2 {
				rule["type"] = "chain"
				rule["chain"] = fields[1]
			}
		case "-A":
			if len(fields) >= 2 {
				rule["type"] = "rule"
				rule["chain"] = fields[1]
			}
			for i := 2; i < len(fields); i++ {
				switch fields[i] {
				case "-p":
					if i+1 < len(fields) {
						rule["protocol"] = fields[i+1]
						i++
					}
				case "-s":
					if i+1 < len(fields) {
						rule["source"] = fields[i+1]
						i++
					}
				case "-d":
					if i+1 < len(fields) {
						rule["destination"] = fields[i+1]
						i++
					}
				case "-i":
					if i+1 < len(fields) {
						rule["interface"] = fields[i+1]
						i++
					}
				case "-o":
					if i+1 < len(fields) {
						rule["out_interface"] = fields[i+1]
						i++
					}
				case "--dport":
					if i+1 < len(fields) {
						rule["port"] = fields[i+1]
						i++
					}
				case "-j":
					if i+1 < len(fields) {
						rule["action"] = fields[i+1]
						i++
					}
				}
			}
		default:
			continue
		}
		rules = append(rules, rule)
	}
	return rules
}

func parseUFWStatus(output string) contract.FirewallInfo {
	info := contract.FirewallInfo{Backend: "ufw", Rules: []any{}}
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "status:") {
			info.Enabled = strings.Contains(lower, "active")
			continue
		}
		if strings.HasPrefix(lower, "to ") || strings.HasPrefix(lower, "--") {
			continue
		}
		fields := strings.Fields(trimmed)
		actionIdx := -1
		for i, f := range fields {
			switch strings.ToUpper(f) {
			case "ALLOW", "DENY", "REJECT", "LIMIT":
				actionIdx = i
			}
			if actionIdx >= 0 {
				break
			}
		}
		if actionIdx > 0 && actionIdx+1 < len(fields) {
			info.Rules = append(info.Rules, map[string]any{
				"to":     strings.Join(fields[:actionIdx], " "),
				"action": fields[actionIdx],
				"from":   strings.Join(fields[actionIdx+1:], " "),
			})
		}
	}
	return info
}

func parseFirewalldList(output string) []any {
	rules := make([]any, 0, 8)
	for _, line := range strings.Split(output, "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" {
			continue
		}
		rules = append(rules, map[string]any{"option": key, "value": val})
	}
	return rules
}

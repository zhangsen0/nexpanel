//go:build linux

package linux

import (
	"context"
	"encoding/json"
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
		res, e := a.runCommand(ctx, contract.CapFirewallStatus, backend.tool, []string{"-j", "list", "ruleset"}, 0)
		if e != nil {
			return contract.FirewallInfo{}, e
		}
		rules := parseNftRuleset(res.Stdout)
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

func parseNftRuleset(data []byte) []any {
	var doc struct {
		Nftables []json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return []any{}
	}
	rules := make([]any, 0, len(doc.Nftables))
	for _, raw := range doc.Nftables {
		var item any
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		// Skip metainfo objects; they are not rules.
		if m, ok := item.(map[string]any); ok {
			if _, meta := m["metainfo"]; meta {
				continue
			}
		}
		rules = append(rules, item)
	}
	return rules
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

// FirewallApply deliberately does not modify host firewall state. Safe changes
// require the core transaction coordinator, temporary rules, a connectivity
// probe and rollback on failure.
func (a *Adapter) FirewallApply(ctx context.Context, rules contract.FirewallRuleset) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", a.ctxError(contract.CapFirewallApply, err)
	}
	return "", contract.Unsupported(platformName, contract.CapFirewallApply,
		"firewall changes are disabled in the adapter; they require a transaction with rollback")
}

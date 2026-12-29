package mock

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// FirewallStatus returns the profile's synthetic firewall state.
func (a *Adapter) FirewallStatus(ctx context.Context) (contract.FirewallInfo, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFirewallStatus); e != nil {
		return contract.FirewallInfo{}, e
	}
	return contract.FirewallInfo{
		Backend: a.firewall.Backend,
		Enabled: a.firewall.Enabled,
		Rules:   cloneRules(a.firewall.Rules),
	}, nil
}

var firewallActions = map[string]bool{
	"allow": true, "accept": true, "deny": true, "drop": true, "reject": true,
}

var firewallProtocols = map[string]bool{
	"": true, "tcp": true, "udp": true, "icmp": true, "any": true,
}

// FirewallApply validates and replaces the synthetic firewall ruleset.
func (a *Adapter) FirewallApply(ctx context.Context, ruleset contract.FirewallRuleset) (string, *errs.Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.ctxOrFaultLocked(ctx, contract.CapFirewallApply); e != nil {
		return "", e
	}
	normalized := make([]any, 0, len(ruleset.Rules))
	for _, rule := range ruleset.Rules {
		action := strings.ToLower(strings.TrimSpace(rule.Action))
		if !firewallActions[action] {
			return "", a.errf(errs.InvalidArgument, "invalid firewall action")
		}
		protocol := strings.ToLower(strings.TrimSpace(rule.Protocol))
		if !firewallProtocols[protocol] {
			return "", a.errf(errs.InvalidArgument, "invalid firewall protocol")
		}
		port := strings.TrimSpace(rule.Port)
		if port != "" {
			if !validPortSpec(port) {
				return "", a.errf(errs.InvalidArgument, "invalid firewall port")
			}
		}
		source := strings.TrimSpace(rule.Source)
		if source != "" && source != "any" {
			if net.ParseIP(source) == nil {
				if _, _, err := net.ParseCIDR(source); err != nil {
					return "", a.errf(errs.InvalidArgument, "invalid firewall source")
				}
			}
		}
		normalized = append(normalized, map[string]any{
			"action":   action,
			"protocol": protocol,
			"port":     port,
			"source":   source,
			"comment":  rule.Comment,
		})
	}
	// Capture the prior firewall status and rules so the change can be
	// rolled back before it is confirmed.
	snapshot := firewallSnapshot{
		enabled: a.firewall.Enabled,
		rules:   cloneRules(a.firewall.Rules),
	}
	a.firewall.Rules = normalized
	a.firewall.Enabled = len(normalized) > 0
	a.revision++
	id := fmt.Sprintf("firewall.apply:%s:%d", a.firewall.Backend, a.revision)
	if a.pendingFirewall == nil {
		a.pendingFirewall = map[string]firewallSnapshot{}
	}
	a.pendingFirewall[id] = snapshot
	return id, nil
}

func validPortSpec(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) > 2 {
		return false
	}
	values := make([]int, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			return false
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < 0 || v > 65535 {
			return false
		}
		values = append(values, v)
	}
	if len(values) == 2 && values[0] > values[1] {
		return false
	}
	return true
}

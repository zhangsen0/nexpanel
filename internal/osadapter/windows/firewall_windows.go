//go:build windows

package windows

import (
	"context"
	"fmt"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

func expectedFirewallNames(rules []contract.FirewallRule) []string {
	out := make([]string, 0, len(rules))
	for i := range rules {
		out = append(out, fmt.Sprintf("%s%d", managedPrefix, i+1))
	}
	return out
}

func (a *Adapter) managedFirewallNames(ctx context.Context, capability string) ([]string, *errs.Error) {
	res, e := a.runCommand(ctx, capability, "netsh.exe",
		[]string{"advfirewall", "firewall", "show", "rule", "name=all"}, 0)
	if e != nil {
		return nil, e
	}
	return parseManagedRuleNames(string(res.Stdout)), nil
}

func (a *Adapter) firewallRuleExists(ctx context.Context, name string) (bool, *errs.Error) {
	_, e := a.runCommand(ctx, contract.CapFirewallApply, "netsh.exe",
		[]string{"advfirewall", "firewall", "show", "rule", "name=" + name}, 0)
	if e == nil {
		return true, nil
	}
	if isNativeExit(e, 1) {
		return false, nil
	}
	return false, e
}

// FirewallStatus reports the Windows Firewall state and the NexPanel managed
// rules. Labels in netsh output are localized; only ON/OFF tokens and the
// deterministic NexPanel- names are parsed.
func (a *Adapter) FirewallStatus(ctx context.Context) (contract.FirewallInfo, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return contract.FirewallInfo{}, ctxError(contract.CapFirewallStatus, err)
	}
	if _, ok := a.lookTool("netsh.exe"); !ok {
		return contract.FirewallInfo{}, contract.Unsupported(platformName, contract.CapFirewallStatus, "netsh.exe not found")
	}
	res, e := a.runCommand(ctx, contract.CapFirewallStatus, "netsh.exe",
		[]string{"advfirewall", "show", "allprofiles", "state"}, 0)
	if e != nil {
		return contract.FirewallInfo{}, e
	}
	enabled, known := parseNetshFirewallState(string(res.Stdout))
	if !known {
		return contract.FirewallInfo{}, contract.Failed(platformName, contract.CapFirewallStatus, "unrecognized_state")
	}
	names, e := a.managedFirewallNames(ctx, contract.CapFirewallStatus)
	if e != nil {
		return contract.FirewallInfo{}, e
	}

	a.mu.Lock()
	a.loadFirewallManagedLocked()
	detail := map[string]contract.FirewallRule{}
	source := a.fwManaged
	// If a change is awaiting confirmation, describe the rules currently
	// installed rather than the previous committed set.
	for _, p := range a.fwPending {
		source = p.Applied
		break
	}
	for i, rule := range source {
		detail[fmt.Sprintf("%s%d", managedPrefix, i+1)] = rule
	}
	a.mu.Unlock()

	rules := make([]any, 0, len(names))
	for _, name := range names {
		entry := map[string]any{"name": name, "managed": true}
		if d, ok := detail[name]; ok {
			entry["action"] = d.Action
			entry["protocol"] = d.Protocol
			if d.Port != "" {
				entry["port"] = d.Port
			}
			if d.Source != "" {
				entry["source"] = d.Source
			}
			if d.Comment != "" {
				entry["comment"] = d.Comment
			}
		}
		rules = append(rules, entry)
	}
	return contract.FirewallInfo{
		Backend: "windows-firewall",
		Enabled: enabled,
		Rules:   rules,
	}, nil
}

// firewallRestoreCommands removes all current NexPanel- managed rules and
// re-adds the previous rule set. It is used by rollback and by a failed apply.
func (a *Adapter) firewallRestoreCommands(ctx context.Context, current, previous []contract.FirewallRule) *errs.Error {
	names, e := a.managedFirewallNames(ctx, contract.CapFirewallApply)
	lenient := false
	if e != nil {
		names = expectedFirewallNames(current)
		lenient = true
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
		if e := runNetsh(ctx, a, contract.CapFirewallApply, firewallDeleteArgs(name)...); e != nil && !lenient {
			return e
		}
	}
	for _, name := range expectedFirewallNames(current) {
		if seen[name] {
			continue
		}
		// Best effort: the bounded discovery may have omitted this name.
		_, _ = a.runCommand(ctx, contract.CapFirewallApply, "netsh.exe", firewallDeleteArgs(name), 0)
	}
	for i, rule := range previous {
		name := fmt.Sprintf("%s%d", managedPrefix, i+1)
		norm := firewallRuleToNormalized(rule, name)
		if e := runNetsh(ctx, a, contract.CapFirewallApply, firewallRuleArgs(name, norm)...); e != nil {
			return e
		}
	}
	return nil
}

// FirewallApply validates a rule set, snapshots the currently managed
// NexPanel- rules, replaces them and arms an automatic rollback timer.
func (a *Adapter) FirewallApply(ctx context.Context, ruleset contract.FirewallRuleset) (string, *errs.Error) {
	if err := ctx.Err(); err != nil {
		return "", ctxError(contract.CapFirewallApply, err)
	}
	normalized, e := normalizeFirewallRules(ruleset.Rules)
	if e != nil {
		return "", e
	}
	if _, ok := a.lookTool("netsh.exe"); !ok {
		return "", contract.Unsupported(platformName, contract.CapFirewallApply, "netsh.exe not found")
	}
	if e := a.requireAdmin(contract.CapFirewallApply); e != nil {
		return "", e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fwPending) > 0 {
		err := errs.New(errs.Conflict, "a firewall change is awaiting confirmation")
		err.Platform = platformName
		return "", err
	}
	a.loadFirewallManagedLocked()

	discovered, e := a.managedFirewallNames(ctx, contract.CapFirewallApply)
	if e != nil {
		return "", e
	}
	expected := map[string]bool{}
	for _, name := range expectedFirewallNames(a.fwManaged) {
		expected[name] = true
	}
	for _, name := range discovered {
		if !expected[name] {
			err := errs.New(errs.Conflict, "untracked NexPanel- firewall rules exist; remove them before applying")
			err.Platform = platformName
			return "", err
		}
	}
	// The show output is bounded; verify every name we would overwrite even
	// if it was cut off from the listing.
	for _, rule := range normalized {
		if expected[rule.Name] {
			continue
		}
		exists, e := a.firewallRuleExists(ctx, rule.Name)
		if e != nil {
			return "", e
		}
		if exists {
			err := errs.New(errs.Conflict, "untracked NexPanel- firewall rules exist; remove them before applying")
			err.Platform = platformName
			return "", err
		}
	}

	previous := append([]contract.FirewallRule(nil), a.fwManaged...)
	discoveredSet := map[string]bool{}
	for _, name := range discovered {
		discoveredSet[name] = true
		if e := runNetsh(ctx, a, contract.CapFirewallApply, firewallDeleteArgs(name)...); e != nil {
			return "", e
		}
	}
	// Delete tracked rules that were cut off from the bounded listing. Missing
	// rules are ignored because the state file may be ahead of a manual edit.
	for _, name := range expectedFirewallNames(previous) {
		if discoveredSet[name] {
			continue
		}
		_, _ = a.runCommand(ctx, contract.CapFirewallApply, "netsh.exe", firewallDeleteArgs(name), 0)
	}
	applied := make([]contract.FirewallRule, 0, len(normalized))
	for _, rule := range normalized {
		if e := runNetsh(ctx, a, contract.CapFirewallApply, firewallRuleArgs(rule.Name, rule)...); e != nil {
			// Put the previous rule set back before reporting the failure.
			rbCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			rbErr := a.firewallRestoreCommands(rbCtx, applied, previous)
			cancel()
			if rbErr != nil {
				return "", contract.Failed(platformName, contract.CapFirewallApply, "rollback_incomplete")
			}
			return "", e
		}
		applied = append(applied, firewallRuleFromNormalized(rule))
	}

	a.opSeq++
	id := fmt.Sprintf("firewall.apply:%d-%d", time.Now().UnixNano(), a.opSeq)
	pending := &firewallPending{
		ID:       id,
		Deadline: time.Now().Add(a.firewallRollbackTimeout),
		Previous: previous,
		Applied:  applied,
	}
	a.fwPending[id] = pending
	_ = a.persistFirewallPending(pending)
	a.scheduleFirewallRollback(pending)
	return id, nil
}

// FirewallConfirm commits the pending firewall change.
func (a *Adapter) FirewallConfirm(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFirewallApply, err)
	}
	if !validOperationID(operationID) {
		e := errs.New(errs.NotFound, "firewall operation not found")
		e.Platform = platformName
		return e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.fwPending[operationID]
	if p == nil {
		e := errs.New(errs.NotFound, "firewall operation not found or already confirmed")
		e.Platform = platformName
		return e
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	delete(a.fwPending, operationID)
	a.fwManaged = append([]contract.FirewallRule(nil), p.Applied...)
	a.persistFirewallManagedLocked()
	a.removeFirewallPending(operationID)
	return nil
}

// FirewallRollback restores the managed rule set that existed before apply.
func (a *Adapter) FirewallRollback(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return ctxError(contract.CapFirewallApply, err)
	}
	if !validOperationID(operationID) {
		e := errs.New(errs.NotFound, "firewall operation not found")
		e.Platform = platformName
		return e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.fwPending[operationID]
	if p == nil {
		e := errs.New(errs.NotFound, "firewall operation not found or already confirmed")
		e.Platform = platformName
		return e
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	if e := a.firewallRestoreCommands(ctx, p.Applied, p.Previous); e != nil {
		return e
	}
	a.fwManaged = append([]contract.FirewallRule(nil), p.Previous...)
	a.persistFirewallManagedLocked()
	delete(a.fwPending, operationID)
	a.removeFirewallPending(operationID)
	return nil
}

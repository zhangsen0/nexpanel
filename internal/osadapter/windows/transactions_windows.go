//go:build windows

package windows

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// networkPending is a network change awaiting user confirmation. It is kept
// in memory and, when DataDir is configured, on disk so a panel restart can
// still roll the change back.
type networkPending struct {
	ID       string               `json:"id"`
	Deadline time.Time            `json:"deadline"`
	Plan     contract.NetworkPlan `json:"plan"`
	Previous netSnapshot          `json:"previous"`
	timer    *time.Timer          `json:"-"`
}

// firewallPending is a firewall rule-set change awaiting confirmation.
type firewallPending struct {
	ID       string                  `json:"id"`
	Deadline time.Time               `json:"deadline"`
	Previous []contract.FirewallRule `json:"previous"`
	Applied  []contract.FirewallRule `json:"applied"`
	timer    *time.Timer             `json:"-"`
}

type firewallDiskState struct {
	Rules []contract.FirewallRule `json:"rules"`
}

func (a *Adapter) networkPendingFile(id string) string {
	name := strings.ReplaceAll(id, ":", "_") + ".json"
	return filepath.Join(a.stateDir, "network", name)
}

func (a *Adapter) firewallPendingFile(id string) string {
	name := strings.ReplaceAll(id, ":", "_") + ".json"
	return filepath.Join(a.stateDir, "firewall", name)
}

func (a *Adapter) firewallStateFile() string {
	return filepath.Join(a.stateDir, "firewall-state.json")
}

func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nexpanel-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (a *Adapter) persistNetworkPending(p *networkPending) error {
	if a.stateDir == "" || p == nil {
		return nil
	}
	return writeJSONAtomic(a.networkPendingFile(p.ID), p)
}

func (a *Adapter) removeNetworkPending(id string) {
	if a.stateDir == "" {
		return
	}
	_ = os.Remove(a.networkPendingFile(id))
}

func (a *Adapter) persistFirewallPending(p *firewallPending) error {
	if a.stateDir == "" || p == nil {
		return nil
	}
	return writeJSONAtomic(a.firewallPendingFile(p.ID), p)
}

func (a *Adapter) removeFirewallPending(id string) {
	if a.stateDir == "" {
		return
	}
	_ = os.Remove(a.firewallPendingFile(id))
}

func (a *Adapter) persistFirewallManagedLocked() {
	if a.stateDir == "" {
		return
	}
	_ = writeJSONAtomic(a.firewallStateFile(), firewallDiskState{Rules: a.fwManaged})
}

// loadFirewallManagedLocked reads the last committed managed rule set. The
// caller must hold a.mu (or be New before the adapter is shared).
func (a *Adapter) loadFirewallManagedLocked() {
	if a.fwManagedLoaded {
		return
	}
	a.fwManagedLoaded = true
	if a.stateDir == "" {
		return
	}
	data, err := os.ReadFile(a.firewallStateFile())
	if err != nil {
		return
	}
	var state firewallDiskState
	if err := json.Unmarshal(data, &state); err != nil {
		return
	}
	a.fwManaged = state.Rules
}

func (a *Adapter) scheduleNetworkRollback(p *networkPending) {
	delay := time.Until(p.Deadline)
	if delay < 0 {
		delay = 0
	}
	id := p.ID
	p.timer = time.AfterFunc(delay, func() { a.autoRollbackNetwork(id) })
}

func (a *Adapter) scheduleFirewallRollback(p *firewallPending) {
	delay := time.Until(p.Deadline)
	if delay < 0 {
		delay = 0
	}
	id := p.ID
	p.timer = time.AfterFunc(delay, func() { a.autoRollbackFirewall(id) })
}

func (a *Adapter) autoRollbackNetwork(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.netPending[id]
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if e := a.networkRestoreCommands(ctx, p.Plan, p.Previous); e != nil {
		// Keep the pending record for a manual rollback; do not spin.
		p.timer = nil
		return
	}
	delete(a.netPending, id)
	a.removeNetworkPending(id)
}

func (a *Adapter) autoRollbackFirewall(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.fwPending[id]
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if e := a.firewallRestoreCommands(ctx, p.Applied, p.Previous); e != nil {
		p.timer = nil
		return
	}
	a.fwManaged = append([]contract.FirewallRule(nil), p.Previous...)
	a.persistFirewallManagedLocked()
	delete(a.fwPending, id)
	a.removeFirewallPending(id)
}

// loadPendingTransactions restores pending timers and committed firewall state
// from DataDir. Corrupt or unreadable files are ignored; they never cause the
// adapter to fabricate state.
func (a *Adapter) loadPendingTransactions() {
	if a.stateDir == "" {
		return
	}
	a.loadFirewallManagedLocked()
	load := func(kind string, handle func(name string, data []byte)) {
		dir := filepath.Join(a.stateDir, kind)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, de := range entries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, de.Name()))
			if err != nil {
				continue
			}
			handle(de.Name(), data)
		}
	}
	load("network", func(name string, data []byte) {
		var p networkPending
		if err := json.Unmarshal(data, &p); err != nil {
			return
		}
		if !validOperationID(p.ID) || !strings.HasPrefix(p.ID, "network.apply:") {
			return
		}
		p.timer = nil
		ptr := &p
		a.netPending[p.ID] = ptr
		a.scheduleNetworkRollback(ptr)
	})
	load("firewall", func(name string, data []byte) {
		var p firewallPending
		if err := json.Unmarshal(data, &p); err != nil {
			return
		}
		if !validOperationID(p.ID) || !strings.HasPrefix(p.ID, "firewall.apply:") {
			return
		}
		p.timer = nil
		ptr := &p
		a.fwPending[p.ID] = ptr
		a.scheduleFirewallRollback(ptr)
	})
}

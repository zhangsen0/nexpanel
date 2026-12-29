//go:build linux

package linux

import (
	"context"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/osadapter/contract"
)

// NetworkConfirm commits a pending network operation and cancels its
// automatic rollback timer. Unknown or expired operation IDs return NOT_FOUND.
func (a *Adapter) NetworkConfirm(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapNetworkApply, err)
	}
	a.txMu.Lock()
	tx, ok := a.networkTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return operationNotFound(contract.CapNetworkApply)
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.networkTxs, operationID)
	a.txMu.Unlock()
	return nil
}

// NetworkRollback restores the snapshot captured by NetworkApply immediately
// and cancels the automatic rollback timer. The restore itself runs on a
// detached context so a cancelled request cannot leave networking half
// applied.
func (a *Adapter) NetworkRollback(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapNetworkApply, err)
	}
	a.txMu.Lock()
	tx, ok := a.networkTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return operationNotFound(contract.CapNetworkApply)
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.networkTxs, operationID)
	a.txMu.Unlock()
	if e := a.restoreNetworkSnapshot(context.Background(), tx.snapshot); e != nil {
		return rollbackFailed(contract.CapNetworkApply)
	}
	return nil
}

func (a *Adapter) autoRollbackNetwork(operationID string) {
	a.txMu.Lock()
	tx, ok := a.networkTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.networkTxs, operationID)
	a.txMu.Unlock()
	_ = a.restoreNetworkSnapshot(context.Background(), tx.snapshot)
}

// FirewallConfirm commits a pending firewall operation and cancels its
// automatic rollback timer. Unknown or expired operation IDs return NOT_FOUND.
func (a *Adapter) FirewallConfirm(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFirewallApply, err)
	}
	a.txMu.Lock()
	tx, ok := a.firewallTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return operationNotFound(contract.CapFirewallApply)
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.firewallTxs, operationID)
	a.txMu.Unlock()
	return nil
}

// FirewallRollback restores the managed chain/table snapshot immediately and
// cancels the automatic rollback timer. The restore runs on a detached
// context so a cancelled request cannot leave firewall rules half applied.
func (a *Adapter) FirewallRollback(ctx context.Context, operationID string) *errs.Error {
	if err := ctx.Err(); err != nil {
		return a.ctxError(contract.CapFirewallApply, err)
	}
	a.txMu.Lock()
	tx, ok := a.firewallTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return operationNotFound(contract.CapFirewallApply)
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.firewallTxs, operationID)
	a.txMu.Unlock()
	if e := a.restoreFirewallSnapshot(context.Background(), tx.snapshot); e != nil {
		return rollbackFailed(contract.CapFirewallApply)
	}
	return nil
}

func (a *Adapter) autoRollbackFirewall(operationID string) {
	a.txMu.Lock()
	tx, ok := a.firewallTxs[operationID]
	if !ok || tx.done {
		a.txMu.Unlock()
		return
	}
	tx.done = true
	if tx.timer != nil {
		tx.timer.Stop()
	}
	delete(a.firewallTxs, operationID)
	a.txMu.Unlock()
	_ = a.restoreFirewallSnapshot(context.Background(), tx.snapshot)
}

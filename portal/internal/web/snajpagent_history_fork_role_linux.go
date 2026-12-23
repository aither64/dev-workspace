//go:build linux

package web

import (
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func snajpagentHistoryForkRoleOrigin(receipt snajpagentCreationReceipt, ref ownerlaunch.ForkRoleRef) (*history.ForkPageOrigin, error) {
	if receipt.Schema != snajpagentWholeForkReceiptSchema || ref.IsZero() {
		return nil, sessionlaunch.ErrHeld
	}
	role := receipt.Request.WholeFork.role(ref.Address)
	if role == nil || role.Ref != ref {
		return nil, sessionlaunch.ErrHeld
	}
	origin, err := history.NewForkRolePageOrigin(ref, role.Seed)
	if err != nil {
		return nil, err
	}
	return &origin, nil
}

// The caller retains its admitted live or stopped Team scope. The persisted
// writer proof independently identifies the selected original role.
func readSnajpagentMemberHistoryFork(scope SnajpagentReceiptScope, receiptID, receiptSHA256,
	address string, owner ownerlaunch.Owner, proof sessionlaunch.WriterContinuity,
) (*history.ForkPageOrigin, error) {
	ref := proof.ForkOrigin.Role
	if ref.IsZero() {
		return nil, nil
	}
	if ref.Address != address || ref.Child != owner.SessionID || proof.Owner != owner ||
		proof.Startup == nil || !proof.Startup.Valid() {
		return nil, sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || receipt.ReceiptID != receiptID || planDigest(string(raw)) != receiptSHA256 {
		return nil, sessionlaunch.ErrHeld
	}
	return snajpagentHistoryForkRoleOrigin(receipt, ref)
}

func snajpagentHistoryForkRoleSHA256(origin *history.ForkPageOrigin) string {
	if origin == nil {
		return ""
	}
	return origin.RoleRef().SHA256
}

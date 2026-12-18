//go:build linux

package web

import (
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func TestSnajpagentHistoryForkRoleUsesExactAcceptedSeed(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	roles := receipt.Request.WholeFork.Roles
	for _, role := range roles {
		origin, err := snajpagentHistoryForkRoleOrigin(receipt, role.Ref)
		if err != nil || origin.RoleRef() != role.Ref || snajpagentHistoryForkRoleSHA256(origin) != role.Ref.SHA256 {
			t.Fatalf("admitted role %s was lost: %v", role.Ref.Address, err)
		}
	}
	lead, peer := roles[0].Ref, roles[1].Ref
	for _, crossed := range []ownerlaunch.ForkRoleRef{
		{
			Address: peer.Address, Child: lead.Child, Source: peer.Source,
			Watermark: peer.Watermark, Operation: peer.Operation, SHA256: peer.SHA256, Bytes: peer.Bytes,
		},
		{
			Address: peer.Address, Child: peer.Child, Source: peer.Source,
			Watermark: peer.Watermark, Operation: peer.Operation, SHA256: strings.Repeat("a", 64), Bytes: peer.Bytes,
		},
	} {
		if origin, err := snajpagentHistoryForkRoleOrigin(receipt, crossed); err == nil || origin != nil {
			t.Fatalf("admitted an unrelated retained proof: %+v", crossed)
		}
	}
	roles[1].Seed.Rows = roles[0].Seed.Rows
	if origin, err := snajpagentHistoryForkRoleOrigin(receipt, peer); err == nil || origin != nil {
		t.Fatal("accepted lead text with the original empty peer digest")
	}
}

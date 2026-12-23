package web

import (
	"context"
	"errors"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentCommandIssuerRechecksAuthority(t *testing.T) {
	scope := SnajpagentReceiptScope{Workspace: "/fixture/workspace", Slug: "fixture"}
	var denied = errors.New("ordinary admission changed")
	allowed, calls := true, 0
	provider := func(got SnajpagentReceiptScope, receipt string) sessionlaunch.ReadRecoveryWriterBoundaries {
		if got != scope || receipt != "fixture-original-receipt" {
			t.Fatal("terminal callback received a different receipt scope")
		}
		return func(context.Context, sessionlaunch.ManagedRecoveryResumeSource, sessionlaunch.ManagedResumeRecord) ([]sessionlaunch.RecoveryWriterBoundary, error) {
			calls++
			allowed = false
			return []sessionlaunch.RecoveryWriterBoundary{{Boundary: sessionview.DirectWatermark{Sequence: 11}}}, nil
		}
	}
	check := func(ctx context.Context) error {
		if !allowed {
			return denied
		}
		return ctx.Err()
	}
	read := snajpagentCommandBoundaries(provider, scope, "fixture-original-receipt", check)
	var source sessionlaunch.ManagedRecoveryResumeSource
	var arm sessionlaunch.ManagedResumeRecord
	if rows, err := read(t.Context(), source, arm); !errors.Is(err, denied) || rows != nil || calls != 1 {
		t.Fatalf("changed authority during boundary read exposed a result: %v", err)
	}
	if rows, err := read(t.Context(), source, arm); err == nil || rows != nil || calls != 1 {
		t.Fatal("an already disallowed boundary read consulted terminal proof")
	}
}

func TestSnajpagentIssuerProofDoesNotAdmitLegacyDrainPage(t *testing.T) {
	writers := sessionlaunch.WriterContinuity{Intervals: []sessionlaunch.WriterInterval{
		{RecoveryBoundary: &sessionview.DirectWatermark{Sequence: 11}},
		{},
	}}
	if err := proveSnajpagentStoppedProtectedPage(t.Context(), agentbackend.ConversationRef{},
		ownerlaunch.StoppedJournalSnapshot{}, writers, 0, "", nil, func(context.Context) error {
			t.Fatal("the legacy protected reader reached admission across a recovery arm")
			return nil
		}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("legacy protected page accepted command issuer evidence: %v", err)
	}
}

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentRetainedPackageGate(t *testing.T) {
	fixture := newArchiveFixture(t)
	scope := fixture.audience.receipt
	var writerChecks int
	admitting := true
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if !admitting || selected != scope {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return fixture.admitted, ctx.Err()
	}
	checkWriter := func(ctx context.Context, app string) error {
		writerChecks++
		if app != fixture.lead.Spec.Descriptor.AppStorePath {
			t.Fatalf("ordinary writer checked with crossed app %q", app)
		}
		return ctx.Err()
	}
	verify := func(context.Context, SnajpagentReceiptScope, string, sessionlaunch.ManagedRecoveryResumeSource, sessionlaunch.ManagedResumeRecord) error {
		t.Fatal("ordinary custody reached the release verifier")
		return nil
	}
	checkRecovery := func(context.Context, string) error {
		t.Fatal("ordinary custody reached the recovered package gate")
		return nil
	}
	if packages, err := checkSnajpagentRetainedPackage(t.Context(), scope, fixture.lead, admit, verify, checkWriter, checkRecovery); err != nil || len(packages.Recovery) != 0 {
		t.Fatalf("proved ordinary custody held: %v, %v", packages, err)
	}
	crossed := fixture.lead
	crossed.Owner.InstanceID = strings.Repeat("9", 32)
	if _, err := checkSnajpagentRetainedPackage(t.Context(), scope, crossed, admit, verify, checkWriter, checkRecovery); err == nil {
		t.Fatal("crossed custody passed the retained package gate")
	}
	if _, err := checkSnajpagentRetainedPackage(t.Context(), scope, fixture.lead, admit, nil, checkWriter, checkRecovery); err == nil {
		t.Fatal("incomplete installed recovery authority fell back")
	}
	admitting = false
	if _, err := checkSnajpagentRetainedPackage(t.Context(), scope, fixture.lead, admit, verify, checkWriter, checkRecovery); err == nil {
		t.Fatal("revoked scope reached the retained package gate")
	}
	if writerChecks != 1 {
		t.Fatalf("ordinary package checked %d times, want one", writerChecks)
	}
}

func TestSnajpagentRecoveredHistoryRequiresAwareClientAndReader(t *testing.T) {
	installed := &SnajpagentNewServices{
		OpenRecoveryHistory: func(context.Context, SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error) {
			t.Fatal("an incomplete reader selection opened recovered custody")
			return nil, nil
		},
	}
	server := &Server{config: Config{SnajpagentNew: installed}}
	seat := SnajpagentRecoveryHistorySeat{recovered: true}
	if _, err := server.openSnajpagentRecoveryHistory(t.Context(), seat, true); err == nil {
		t.Fatal("uninstalled interval reader left a fallback route")
	}
	installed.OpenRecoveryIntervalReader = func(context.Context, string, string) (string, error) {
		t.Fatal("an earlier client selected an interval reader")
		return "", nil
	}
	if _, err := server.openSnajpagentRecoveryHistory(t.Context(), seat, false); err == nil {
		t.Fatal("earlier client opened recovered custody")
	}
}

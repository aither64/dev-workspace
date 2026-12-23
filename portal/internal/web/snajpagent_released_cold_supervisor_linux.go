package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// SnajpagentReleasedColdSupervisorPlan selects a retained viewer from the
// exact saved target and its immediate predecessor. The result routes
// composition only. It grants no read, worker launch, or Room operation.
func SnajpagentReleasedColdSupervisorPlan(ctx context.Context, scope SnajpagentReceiptScope, current supervisor.Descriptor,
	check func(context.Context) error,
) (SnajpagentRecoveryInstalledPlan, sessionlaunch.ManagedRecoveryResumeLink, bool, error) {
	var empty SnajpagentRecoveryInstalledPlan
	var noLink sessionlaunch.ManagedRecoveryResumeLink
	a, err := openSnajpagentColdAdmission(ctx, scope, check)
	if err != nil {
		return empty, noLink, false, err
	}
	link, _, known, lookupErr := a.controller.CurrentColdLink(ctx, a.original)
	if lookupErr != nil || !known {
		return empty, noLink, false, lookupErr
	}
	cold, err := readSnajpagentColdSource(ctx, scope, link)
	if err != nil {
		return empty, noLink, true, err
	}
	if cold.Released == nil {
		return empty, noLink, false, nil
	}
	verifiedLink, _, known, err := a.controller.CurrentColdTarget(ctx, a.original, current)
	if err != nil || !known || verifiedLink != link || a.roster == nil ||
		cold.ReceiptID != a.proof.ExpectedReceiptID || cold.ReceiptSHA256 != a.proof.ExpectedReceiptSHA256 ||
		cold.Source.Host.Predecessor.RequestID != current.ReplacesRequestID ||
		cold.Source.Cut.Lead.Worker.Host.Descriptor.AppStorePath != current.AppStorePath ||
		cold.Source.Cut.BindingSHA256 != inputdelivery.Digest(a.original.Binding) || !cold.matchesRoster(a.roster) {
		return empty, noLink, true, sessionlaunch.ErrHeld
	}
	release := *cold.Released
	linked, err := readSnajpagentLinkedRecoverySource(ctx, scope, release)
	if err != nil || linked.ReceiptSHA256 != cold.ReceiptSHA256 || linked.Source.TargetApp != current.AppStorePath ||
		linked.Source.SourceApp != a.original.Spec.Descriptor.AppStorePath {
		return empty, noLink, true, sessionlaunch.ErrHeld
	}
	directory, err := openSnajpagentRecoveryAttempt(scope, release)
	if err != nil {
		return empty, noLink, true, err
	}
	defer directory.Close()
	attempt, err := openRetainedSnajpagentDirectory(directory.Name(), "attempt")
	if err != nil {
		return empty, noLink, true, err
	}
	defer attempt.Close()
	plan, err := ReadSnajpagentRecoveryInstalledPlan(attempt, scope, release.StoppedSHA256)
	if err != nil || plan.Pair.SourceApp != linked.Source.SourceApp || plan.Pair.TargetApp != current.AppStorePath ||
		a.check(ctx) != nil {
		return empty, noLink, true, sessionlaunch.ErrHeld
	}
	return plan, release, true, ctx.Err()
}

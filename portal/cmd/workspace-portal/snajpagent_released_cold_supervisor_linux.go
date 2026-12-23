package main

import (
	"context"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

// Later Cold selects the retained viewer without the first operation's
// borrower. The returned verifier alone does not grant worker effects.
func installedSnajpagentReleasedColdSupervisor(ctx context.Context, authority snajpagentNewAuthority,
	paths snajpagentTeamPaths, options serveOptions, scope portalweb.SnajpagentReceiptScope, current supervisor.Descriptor,
	checkBase func(context.Context) error,
) (*portalServingSelection, portalweb.SnajpagentReleasedRecoveryCheck, bool, error) {
	plan, link, known, err := portalweb.SnajpagentReleasedColdSupervisorPlan(ctx, scope, current, checkBase)
	if err != nil || !known {
		return nil, nil, known, err
	}
	viewer := filepath.Join(plan.Pair.ViewerApp, "bin", "workspace-portal")
	resolved, err := filepath.EvalSymlinks(viewer)
	if err != nil || resolved != viewer || checkPortalServingReader(viewer, authority.HostHelper) != nil {
		return nil, nil, true, sessionlaunch.ErrHeld
	}
	selected, err := readRecoverySupervisorViewer(options, plan.Pair)
	if err != nil || selected == nil || selected.executable != viewer ||
		selected.recoveryPackage != current.AppStorePath || selected.updateHost != plan.Pair.UpdateHost {
		return nil, nil, true, sessionlaunch.ErrHeld
	}
	options.servingLinksHome = authority.OwnerHome
	if err := bindPortalServingLinks(options, selected); err != nil {
		return nil, nil, true, err
	}
	check := func(ctx context.Context) error {
		if err := checkBase(ctx); err != nil {
			return err
		}
		return checkInstalledSnajpagentRecoveryPair(ctx, authority, paths, options, selected, scope, plan.Pair)
	}
	if err := check(ctx); err != nil {
		return nil, nil, true, err
	}
	finish := portalweb.SnajpagentRecoveryFinishCheck(func(ctx context.Context, supplied portalweb.SnajpagentReceiptScope,
		release sessionlaunch.ManagedRecoveryResumeLink,
	) (portalweb.SnajpagentRecoveryFinishAuthority, error) {
		if supplied != scope || release != link || check(ctx) != nil {
			return portalweb.SnajpagentRecoveryFinishAuthority{}, sessionlaunch.ErrHeld
		}
		return openInstalledSnajpagentRecoveryFinish(ctx, authority, paths, options, selected, scope, release)
	})
	return selected, finish, true, nil
}

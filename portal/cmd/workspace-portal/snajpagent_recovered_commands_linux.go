package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

type snajpagentCommandRecovery struct {
	selection *portalServingSelection
	options   serveOptions
	authority snajpagentNewAuthority
	finish    portalweb.SnajpagentRecoveryFinishOpen
}

func (p snajpagentCommandRecovery) writerBoundaries(scope portalweb.SnajpagentReceiptScope, digest string) sessionlaunch.ReadRecoveryWriterBoundaries {
	return portalweb.SnajpagentRecoveryFinishBoundaries(p.finish, scope, digest)
}

// checkSnajpagentRecoveredCommandPackages is also used by the installed
// successor constructor. It qualifies immutable roles while the caller owns
// either the holder or ordinary admission. It does not prove handback.
func checkSnajpagentRecoveredCommandPackages(ctx context.Context, selection *portalServingSelection,
	options serveOptions, authority snajpagentNewAuthority, source, target string,
) error {
	if err := selection.checkRecoveryPackageRoles(options.packageRoot, source, target); err != nil {
		return err
	}
	pair := snajpagentCommandRecovery{selection: selection, options: options, authority: authority}
	if err := pair.checkPackage(ctx, source); err != nil {
		return err
	}
	return pair.checkPackage(ctx, target)
}

func (s *portalServingSelection) checkRecoveryPackageRoles(runtime, source, target string) error {
	if s == nil || s.recoveryPackage == "" || target != s.recoveryPackage || source == "" || source == target ||
		source != runtime && !s.includesPairedPackage(source) {
		return errPortalServingSelection
	}
	return nil
}

func (p snajpagentCommandRecovery) checkPackage(ctx context.Context, app string) error {
	s := p.selection
	if app == "" || s == nil || s.check == nil || s.check() != nil {
		return errPortalServingSelection
	}
	if app != s.recoveryPackage {
		return checkInstalledSnajpagentWriter(ctx, p.options, p.authority, s, app)
	}
	check := func(ctx context.Context) error {
		pair, err := readSnajpagentRecoveryPackage(app, p.authority)
		if err != nil || !pair.managedSessionV1 || pair.native != s.recoveryWriter {
			return errPortalServingSelection
		}
		return ctx.Err()
	}
	ok, err := portalweb.CheckSnajpagentRoomRecoveryPackage(ctx, app, check)
	if err != nil || !ok {
		return errors.Join(err, errPortalServingSelection)
	}
	return ctx.Err()
}

// Only the installed lasting viewer binds this predicate. Each call checks
// the current package with the same authority and the selected passive reader.
func (p snajpagentCommandRecovery) checkDurableSend(ctx context.Context, app, reader string) error {
	s := p.selection
	if s == nil || app == "" || app != s.recoveryPackage || reader == "" || reader != s.recoveryReader {
		return errPortalServingSelection
	}
	return p.checkPackage(ctx, app)
}

func (p snajpagentCommandRecovery) checkPackages(ctx context.Context, selected portalweb.SnajpagentRecoveryPackages) error {
	// Each historical arm already passed verify, including both roots.
	if err := p.checkPackage(ctx, selected.OriginalApp); err != nil {
		return err
	}
	if selected.CurrentApp != selected.OriginalApp {
		return p.checkPackage(ctx, selected.CurrentApp)
	}
	return ctx.Err()
}

// Keep the checked package roles inside every terminal arm verification,
// including the historical arms consulted by Stop and paired inventory.
func (p snajpagentCommandRecovery) verify(check func(context.Context) error,
	finish portalweb.SnajpagentReleasedRecoveryCheck,
) portalweb.SnajpagentReleasedRecoveryCheck {
	return func(ctx context.Context, scope portalweb.SnajpagentReceiptScope, receipt string,
		source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord,
	) error {
		if finish == nil || check == nil || check(ctx) != nil ||
			scope.Workspace != p.options.workspace || scope.WorkspaceName != p.options.workspaceName ||
			scope.UserStateRoot != p.options.userStateRoot ||
			arm.Request.Spec.Descriptor.AppStorePath != source.TargetApp {
			return errPortalServingSelection
		}
		if err := checkSnajpagentRecoveredCommandPackages(ctx, p.selection, p.options, p.authority, source.SourceApp, source.TargetApp); err != nil {
			return err
		}
		if err := finish(ctx, scope, receipt, source, arm); err != nil {
			return err
		}
		return check(ctx)
	}
}

func composeSnajpagentCommandRecovery(options serveOptions, authority snajpagentNewAuthority,
	selection *portalServingSelection, check func(context.Context) error,
) (snajpagentCommandRecovery, portalweb.SnajpagentReleasedRecoveryCheck, error) {
	pair := snajpagentCommandRecovery{selection: selection, options: options, authority: authority}
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil || paths.UserStateRoot != options.userStateRoot || paths.HostProfile != options.hostProfile ||
		options.authorityDir != "" && paths.AuthorityDir != options.authorityDir ||
		options.registrationMarker != "" && paths.Registry != options.registrationMarker ||
		options.transitionLock != filepath.Join(paths.UserStateRoot, "transition.lock") {
		return pair, nil, errPortalServingSelection
	}
	// The common opener owns ordered original-seat proof and the terminal
	// pins. The command keeps its existing ordinary lock and authority check.
	pair.finish = func(ctx context.Context, scope portalweb.SnajpagentReceiptScope,
		link sessionlaunch.ManagedRecoveryResumeLink,
	) (portalweb.SnajpagentRecoveryFinishAuthority, error) {
		var zero portalweb.SnajpagentRecoveryFinishAuthority
		if check == nil || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		opened, err := openInstalledSnajpagentRecoveryFinish(ctx, authority, paths, options, selection, scope, link)
		if err != nil || opened.Check == nil || check(ctx) != nil {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		recheck := opened.Check
		opened.Check = func(ctx context.Context) error {
			if err := check(ctx); err != nil {
				return err
			}
			return recheck(ctx)
		}
		return opened, nil
	}
	return pair, pair.verify(check, portalweb.SnajpagentRecoveryFinishCheck(pair.finish)), nil
}

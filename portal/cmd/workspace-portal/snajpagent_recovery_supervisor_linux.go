package main

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

// installedSnajpagentRecoverySupervisor selects the one held recovery arm
// from the actual launch credential. The target does not borrow the holder's
// descriptors and cannot qualify itself as the serving viewer.
func installedSnajpagentRecoverySupervisor(ctx context.Context, authority snajpagentNewAuthority,
	paths snajpagentTeamPaths, options serveOptions, descriptor supervisor.Descriptor, app string,
) (*portalServingSelection, func(context.Context, supervisor.Observation) (portalweb.SnajpagentRecoverySupervisorProof, bool, error),
	portalweb.SnajpagentReleasedRecoveryCheck, bool, error) {
	if descriptor.ReplacesRequestID == "" || descriptor.AppStorePath != app || descriptor.Workspace != authority.WorkspaceRoot {
		return nil, nil, nil, false, nil
	}
	scope := portalweb.SnajpagentReceiptScope{
		WorkspaceName: authority.WorkspaceName, Workspace: authority.WorkspaceRoot, UserStateRoot: paths.UserStateRoot, Slug: descriptor.Slug,
	}
	checkBase := func(ctx context.Context) error {
		current, err := loadInstalledSnajpagentNewAuthority()
		if err != nil || current != authority {
			return sessionlaunch.ErrHeld
		}
		reopened, err := readSnajpagentTeamPaths(authority.HostHelper)
		if err != nil || reopened != paths {
			return sessionlaunch.ErrHeld
		}
		return workspaceRegistrationCheck(paths.Registry)(ctx, scope.WorkspaceName, scope.Workspace)
	}
	link, found, err := portalweb.SnajpagentHeldRecoveryLink(ctx, scope, descriptor, checkBase)
	if err != nil {
		return nil, nil, nil, found, err
	}
	if !found {
		selected, finish, known, err := installedSnajpagentReleasedColdSupervisor(ctx, authority, paths, options, scope, descriptor, checkBase)
		return selected, nil, finish, known, err
	}
	folder := filepath.Join(userstate.WorkspaceDirectory(paths.UserStateRoot, "snajpagent", scope.Workspace), "recovery", link.OperationID)
	open := func() (*snajpagentRecoveryBorrow, portalweb.SnajpagentRecoveryInstalledPlan, error) {
		var zero portalweb.SnajpagentRecoveryInstalledPlan
		root, err := snajpagentRecoveryDirectory(unix.AT_FDCWD, folder)
		if err != nil {
			return nil, zero, err
		}
		defer root.Close()
		reservation, err := snajpagentRecoveryMember(root, "reservation.json", "")
		if err != nil {
			return nil, zero, err
		}
		holder, err := snajpagentRecoveryMember(root, "holder.json", "")
		if err != nil {
			return nil, zero, err
		}
		borrow, err := openSnajpagentRecoveryBorrow(authority, paths, snajpagentRecoveryContinuePins{
			operation: link.OperationID, stopped: link.StoppedSHA256,
			reservation: snajpagentRecoverySHA(reservation), holder: snajpagentRecoverySHA(holder),
		})
		if err != nil {
			return nil, zero, err
		}
		plan, err := portalweb.ReadSnajpagentRecoveryInstalledPlan(borrow.attempt, scope, link.StoppedSHA256)
		if err != nil || plan.Pair.TargetApp != app || borrow.slug != scope.Slug || borrow.stopped.TargetApp != app {
			borrow.close()
			return nil, zero, sessionlaunch.ErrHeld
		}
		return borrow, plan, nil
	}
	bound, plan, err := open()
	if err != nil {
		return nil, nil, nil, true, err
	}
	defer bound.close()
	viewer := filepath.Join(plan.Pair.ViewerApp, "bin", "workspace-portal")
	selected, err := selectInstalledSnajpagentRecovery(ctx, authority, paths, options, bound, viewer)
	if err != nil {
		return nil, nil, nil, true, err
	}
	check := func(ctx context.Context) error {
		if err := checkBase(ctx); err != nil {
			return err
		}
		return checkInstalledSnajpagentRecoveryPair(ctx, authority, paths, options, selected, scope, plan.Pair)
	}
	openRecovery := func(ctx context.Context, host supervisor.Observation) (portalweb.SnajpagentRecoverySupervisorProof, bool, error) {
		var zero portalweb.SnajpagentRecoverySupervisorProof
		if host.Descriptor != descriptor || check(ctx) != nil {
			return zero, true, sessionlaunch.ErrHeld
		}
		borrow, current, err := open()
		if err != nil {
			return zero, true, err
		}
		defer borrow.close()
		if !reflect.DeepEqual(current, plan) || borrow.pins != bound.pins {
			return zero, true, sessionlaunch.ErrHeld
		}
		var terminal unix.Stat_t
		if err := unix.Fstatat(int(borrow.root.Fd()), "released.json", &terminal, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			// Ordinary admission must independently verify terminal bytes.
			// A terminal-looking name itself supplies no Worker or Room grant.
			return zero, false, nil
		} else if err != unix.ENOENT {
			return zero, true, err
		}
		generation, err := borrow.readGeneration(ctx)
		if err != nil {
			return zero, true, err
		}
		observation, err := snajpagentRecoveryMember(borrow.attempt, fmt.Sprintf("successor.%d.json", generation), "")
		if err != nil {
			return zero, true, err
		}
		borrower := portalweb.SnajpagentRecoveryBorrower{Directory: folder,
			ReservationSHA256: borrow.pins.reservation, HolderSHA256: borrow.pins.holder, StoppedSHA256: link.StoppedSHA256,
			Generation: generation, ObservationSHA256: snajpagentRecoverySHA(observation),
		}
		proof, err := portalweb.OpenSnajpagentHeldSupervisorProgress(ctx, scope, host, link, borrower, check)
		return proof, true, err
	}
	finish := portalweb.SnajpagentRecoveryFinishCheck(func(ctx context.Context, selectedScope portalweb.SnajpagentReceiptScope,
		recovery sessionlaunch.ManagedRecoveryResumeLink,
	) (portalweb.SnajpagentRecoveryFinishAuthority, error) {
		if selectedScope != scope || recovery != link {
			return portalweb.SnajpagentRecoveryFinishAuthority{}, sessionlaunch.ErrHeld
		}
		return openInstalledSnajpagentRecoveryFinish(ctx, authority, paths, options, selected, scope, link)
	})
	return selected, openRecovery, finish, true, nil
}

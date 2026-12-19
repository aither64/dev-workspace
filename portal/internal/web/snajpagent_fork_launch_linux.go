//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var errSnajpagentWholeForkSourceRequired = errors.New("unissued whole-session Fork requires its frozen source")

func (s *Server) runSnajpagentWholeForkLocked(ctx context.Context, controller *sessionlaunch.Controller,
	receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, runtime snajpagentNewRuntime, dotdir string,
	locks snajpagentTrackingLocks, receiptSHA string, transition *os.File,
) (progress sessionlaunch.Progress, err error) {
	fork := receipt.Request.WholeFork
	role := fork.role("lead")
	if role == nil || runtime.gatewayTurns != GatewayTurnsWrite || transition == nil || runtime.PackageRoot == nil ||
		!matchesSnajpagentSpec(receipt, spec) || runtime.managedPolicy == nil || runtime.managedPolicy(ctx, receipt) != nil {
		return progress, sessionlaunch.ErrHeld
	}
	progress, missing, err := inspectSnajpagentNewProgress(controller, spec)
	if err != nil {
		return progress, err
	}
	if progress.Phase == sessionlaunch.Ready {
		return s.finishSnajpagentForkTracking(ctx, controller, receipt, spec, progress, nil, locks)
	}
	possibleWorker := snajpagentMayHaveWorker(progress.Phase)
	if !possibleWorker {
		// HostIssued is already a possible Start. Do not recover it through
		// the pre-issue path, which could create a lead on a later invocation.
		if !missing && progress.Phase != sessionlaunch.Accepted {
			if receipt.Request.Team != nil {
				err := controller.InspectWholeTeamForkHost(ctx, spec)
				return progress, errors.Join(sessionlaunch.ErrHeld, err)
			}
			return progress, sessionlaunch.ErrHeld
		}
		if grant := runtime.provision; grant == nil || grant.server != s || grant.receiptSHA != receiptSHA {
			return progress, errSnajpagentWholeForkSourceRequired
		}
	}
	enrollment, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil {
		return progress, err
	}
	if enrollment != nil {
		defer enrollment.Close()
	}
	action := s.snajpagentActionController(controller, receipt, runtime.managedPolicy, enrollment)
	if !possibleWorker {
		action.WholeTeamForkHost = runtime.wholeTeamForkHostCheck
	}
	ref := agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}
	admit := func() error { return action.Admit(ctx, ref, receipt.ReceiptID) }
	if err := admit(); err != nil {
		return progress, err
	}
	if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, func(context.Context) error { return admit() }); err != nil {
		return progress, err
	}
	if !possibleWorker {
		config, err := snajpagentAcceptedProvider(runtime.Provider, receipt, runtime.SelectionMenu)
		if err != nil {
			return progress, err
		}
		create := missing && runtime.provision.claim(s, receiptSHA)
		if missing && !create {
			return progress, sessionlaunch.ErrHeld
		}
		if locks.transition != nil {
			if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
				return progress, err
			}
		}
		if err := checkSnajpagentNewPaths(spec); err != nil {
			return progress, err
		}
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, create, admit); err != nil {
			return progress, err
		}
		if err := admit(); err != nil {
			return progress, err
		}
		if err := supervisor.StageForkRoleSeed(spec.InstanceDirectory, spec.Worker, role.Seed); err != nil {
			return progress, err
		}
	} else if err := verifySnajpagentNewRoot(ctx, runtime, spec, false); err != nil {
		return progress, err
	}
	progress, err = action.Continue(ctx, spec)
	if err != nil {
		return progress, err
	}
	verify := func(ctx context.Context, ref sessionlaunch.ForkRef) error {
		if ref.OperationID != role.Ref.Operation || ref.ForkRole != role.Ref || ref.Owner != progress.Lead {
			return sessionlaunch.ErrHeld
		}
		return verifySnajpagentWholeForkImport(ctx, spec.Descriptor.AppStorePath, dotdir, progress.Observed.ControlGroup,
			ref.Conversation, ref.Owner, sessionview.StartupAnchor{}, *role, spec.Worker.GoalPolicyV1, enrollment)
	}
	progress, err = action.PublishForkReady(ctx, spec, verify)
	return s.finishSnajpagentForkTracking(ctx, controller, receipt, spec, progress, err, locks)
}

func verifySnajpagentWholeForkImport(ctx context.Context, app, dotdir, group string, ref agentbackend.ConversationRef,
	owner ownerlaunch.Owner, startup sessionview.StartupAnchor, role snajpagentWholeForkRole, goals bool, enrollment *SnajpagentEnrollmentPin,
) error {
	if role.Ref.Address != ref.Member || role.Ref.Child != ref.NativeID || owner.SessionID != ref.NativeID || group == "" {
		return sessionlaunch.ErrHeld
	}
	pin, state, err := ownerlaunch.PinJournalWithState(ctx, dotdir, filepath.Join(app, "bin", "snajpagent"), owner, group)
	if err != nil {
		return err
	}
	defer pin.Close()
	if state.Startup != startup || enrollment != nil && !enrollment.matches(state) ||
		goals && (!snajpagentGoalIdle(state, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) ||
			state.ActiveGoals.ActiveGoalCount != 0 || state.GoalPolicy != (sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld})) {
		return sessionlaunch.ErrHeld
	}
	pool := history.NewHelperPool()
	defer pool.Close()
	err = pool.VerifyForkRoleImport(ctx, history.ForkProtectedAdmission{
		Conversation: ref, Pin: pin, PolicyRevision: "protected-fork-import-v3", Startup: startup,
	}, role.Ref, role.Seed)
	return errors.Join(err, pin.Recheck(ctx))
}

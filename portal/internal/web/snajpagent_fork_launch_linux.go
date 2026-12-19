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
	if progress.Phase == sessionlaunch.Ready &&
		(!receipt.Snajpagent.GoalPolicyV1 || snajpagentNewTeamLeadTracked(receipt)) {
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
	if progress.Phase != sessionlaunch.Ready {
		progress, err = action.Continue(ctx, spec)
		if err != nil {
			return progress, err
		}
	}
	verify := func(ctx context.Context, ref sessionlaunch.ForkRef) error {
		if ref.OperationID != role.Ref.Operation || ref.ForkRole != role.Ref || ref.Owner != progress.Lead {
			return sessionlaunch.ErrHeld
		}
		return verifySnajpagentWholeForkImport(ctx, spec.Descriptor.AppStorePath, dotdir, progress.Observed.ControlGroup,
			ref.Conversation, ref.Owner, sessionview.StartupAnchor{}, *role, spec.Worker.GoalPolicyV1, enrollment)
	}
	progress, err = action.PublishForkReady(ctx, spec, verify)
	if err != nil {
		return progress, err
	}
	if receipt.Snajpagent.GoalPolicyV1 {
		if progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 ||
			progress.Lead.SessionID != role.Ref.Child || progress.Input != (sessionview.Receipt{}) ||
			progress.Observed.ControlGroup == "" {
			return progress, sessionlaunch.ErrHeld
		}
		executable := filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent")
		passive := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
			return ownerlaunch.ConnectView(ctx, dotdir, executable, progress.Lead, progress.Observed.ControlGroup)
		}
		connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
			if err := ownerlaunch.VerifyDetached(ctx, dotdir, executable, progress.Lead); err != nil {
				return nil, nil, err
			}
			return passive(ctx)
		}
		gate := func(ctx context.Context) error {
			if err := action.Admit(ctx, ref, receipt.ReceiptID); err != nil {
				return err
			}
			return s.checkSnajpagentWholeForkGoalPolicy(ctx, receipt)
		}
		owner := sessionview.Identity{SessionID: progress.Lead.SessionID, InstanceID: progress.Lead.InstanceID}
		if err := s.applySnajpagentWholeForkGoalPolicy(ctx, receipt, owner, enrollment, connect, passive, gate); err != nil {
			return progress, wholeForkHold("destination-goal-policy", err)
		}
	}
	return s.finishSnajpagentForkTracking(ctx, controller, receipt, spec, progress, nil, locks)
}

func (s *Server) checkSnajpagentWholeForkGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt) error {
	if !receipt.Snajpagent.GoalPolicyV1 {
		return ctx.Err()
	}
	installed := s.config.SnajpagentNew
	if s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalPolicy == nil ||
		installed.CheckGoalPolicy(ctx) != nil || receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// The durable ForkProved record already seals the held, inert import. This
// step can finish that child's policy after an interrupted return without
// restaging the worker or writing an initial input.
func (s *Server) applySnajpagentWholeForkGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt, owner sessionview.Identity,
	enrollment *SnajpagentEnrollmentPin, connect, passive snajpagentGoalConnection, gate func(context.Context) error,
) error {
	store := s.snajpagentGoalStore()
	saved, err := store.Load(snajpagentGoalPreference(receipt, owner.SessionID))
	enabled := receipt.Request.AutomaticGoal
	if err != nil || saved.Schema != 0 && saved.Enabled != enabled || gate(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	state, err := observeSnajpagentGoal(ctx, passive, gate)
	if err != nil || !snajpagentGoalIdle(state, owner) || state.ActiveGoals.ActiveGoalCount != 0 ||
		state.GoalPolicy.Selectable || enrollment != nil && !enrollment.matches(state) {
		return sessionlaunch.ErrHeld
	}
	if saved.Schema != 0 && snajpagentGoalEffective(saved, enabled, state.GoalPolicy) {
		return nil
	}
	if state.GoalPolicy.Phase == sessionview.GoalPolicyActive ||
		(state.GoalPolicy.Phase != sessionview.GoalPolicyHeld || state.GoalPolicy.Generation != 0) && state.GoalPolicy.Enabled != enabled {
		return sessionlaunch.ErrHeld
	}
	return reconcileSnajpagentGoalPolicy(ctx, store, saved, enabled, connect, passive, true, true, gate)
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

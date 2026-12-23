package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func recoveryGoalPolicyActions(policy sessionview.ManagedGoalPolicy, enabled bool) ([]sessionview.GoalAction, error) {
	if policy.Selectable || policy.Generation != 0 && policy.Enabled != enabled {
		return nil, sessionlaunch.ErrHeld
	}
	switch policy.Phase {
	case sessionview.GoalPolicyHeld:
		if policy.Generation == 0 {
			if policy.Enabled {
				return nil, sessionlaunch.ErrHeld
			}
			return []sessionview.GoalAction{sessionview.GoalHoldPolicy, sessionview.GoalInstall, sessionview.GoalActivate}, nil
		}
		return []sessionview.GoalAction{sessionview.GoalInstall, sessionview.GoalActivate}, nil
	case sessionview.GoalPolicyInstalled:
		if policy.Generation > 0 {
			return []sessionview.GoalAction{sessionview.GoalActivate}, nil
		}
	case sessionview.GoalPolicyActive:
		if policy.Generation > 0 {
			return nil, nil
		}
	}
	return nil, sessionlaunch.ErrHeld
}

// restoreSnajpagentRecoveryGoalPolicy is the fixed lead's pre-PREPARE policy
// step. It restores the existing preference on the held successor and does
// not dispatch input, wake a Goal, or publish a Room.
func restoreSnajpagentRecoveryGoalPolicy(ctx context.Context, scope SnajpagentReceiptScope, source snajpagentRecoverySource,
	resume sessionlaunch.ManagedResumeRecord, lead sessionlaunch.LeadCustody,
	check, allowGoalPolicy func(context.Context) error,
) error {
	worker := lead.Spec.Worker
	if resume.Request.Recovery == nil || !worker.GoalPolicyV1 || !worker.FixedPrimarySelection || worker.AllowPrimarySelection ||
		!worker.IRCControl || check == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || len(raw) == 0 || planDigest(string(raw)) != source.ReceiptSHA256 ||
		!receipt.Snajpagent.GoalPolicyV1 || receipt.Request.Team == nil || !matchesSnajpagentLeadCommitment(lead, receipt) {
		return sessionlaunch.ErrHeld
	}
	store := userstate.GoalPolicyStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	preference := snajpagentGoalPreference(receipt, lead.Owner.SessionID)
	saved, err := store.Load(preference)
	if err != nil || saved.Pending || saved.Schema == 0 && receipt.Request.AutomaticGoal ||
		saved.Enabled && (allowGoalPolicy == nil || allowGoalPolicy(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	gate := func(ctx context.Context) error {
		current, err := store.Load(preference)
		if err != nil || current != saved || check(ctx) != nil || saved.Enabled && allowGoalPolicy(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	pinned, err := pinSnajpagentRecoveryInterval(ctx, scope, source, *resume.Request.Recovery, resume, lead, "lead", false, gate)
	if err != nil {
		return err
	}
	defer pinned.Pin.Close()
	if pinned.Recovery.Status != "held" || pinned.Watermark != pinned.Recovery.Boundary {
		return sessionlaunch.ErrHeld
	}
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return connectSnajpagentRecoverySeat(ctx, pinned, lead)
	}
	return restoreSnajpagentHeldGoalPolicy(ctx, connect, pinned.Recheck, pinned.Recovery, saved.Enabled)
}

// Restore only the retained preference while the native owner remains held.
// This is shared by the first transfer and later exact Cold startup.
func restoreSnajpagentHeldGoalPolicy(ctx context.Context, connect snajpagentGoalConnection,
	recheck func(context.Context) error, recovery sessionview.ContextRecovery, enabled bool,
) error {
	client, peer, err := connect(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	sameScope := func(state sessionview.State) bool {
		return state.ContextRecovery == recovery && snajpagentGoalIdle(state, client.Identity()) &&
			state.ActiveGoals.ActiveGoalCount == 0
	}
	state, err := client.NextState(ctx)
	if err != nil || !sameScope(state) || peer(ctx) != nil || recheck(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	actions, err := recoveryGoalPolicyActions(state.GoalPolicy, enabled)
	if err != nil || len(actions) == 0 {
		return err
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return err
	}
	checked := func(ctx context.Context) error {
		if peer(ctx) != nil || recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	revision := state.ActiveGoals.GoalSetRevision
	for _, action := range actions {
		id, err := snajpagentGoalRequestID()
		if err != nil || checked(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		request := sessionview.GoalRequest{Owner: client.Identity(), RequestID: id, GoalSetRevision: revision,
			PolicyGeneration: state.GoalPolicy.Generation, Action: action, Enabled: enabled}
		result, err := issueSnajpagentGoal(ctx, client, controller, request, connect, checked)
		if err != nil || result.Status != sessionview.Committed || result.Sequence != 0 {
			return sessionlaunch.ErrHeld
		}
		state, err = observeSnajpagentGoal(ctx, connect, checked)
		if err != nil || !sameScope(state) || state.ActiveGoals.GoalSetRevision != revision || state.GoalPolicy != result.Policy {
			return sessionlaunch.ErrHeld
		}
	}
	if state.GoalPolicy.Phase != sessionview.GoalPolicyActive || state.GoalPolicy.Enabled != enabled || checked(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := client.Detach(ctx, controller); err != nil {
		return err
	}
	return recheck(ctx)
}

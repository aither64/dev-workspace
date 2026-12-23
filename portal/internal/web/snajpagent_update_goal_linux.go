//go:build linux

package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// Only the first confirmed job owns this state. A saved restart receipt has
// no authorization to acquire a Resume controller or issue a goal request.
type snajpagentRestartGoal struct {
	expected        bool
	resumed         bool
	considered      bool
	accepted        lifecycleOperation
	cutSHA256       string
	nativeOperation string
	stop            stop.Settled
	reservation     *sessionview.UpdateDrain
	owner           ownerlaunch.Owner
	policy          sessionview.ManagedGoalPolicy
	proof           *sessionview.UpdateGoalPauseProof
}

func (goal *snajpagentRestartGoal) matchesCut(op lifecycleOperation, prior sessionlaunch.LeadCustody, cut ownerlaunch.StoppedJournalSnapshot) bool {
	return goal != nil && goal.expected && goal.proof != nil && sameLifecycleRequest(goal.accepted, op) &&
		goal.stop == (stop.Settled{}) && goal.owner == prior.Owner && goal.owner == cut.Owner &&
		goal.proof.Watermark == archiveShutdownWatermark(cut)
}

func snajpagentRestartGoalForTransfer(goal *snajpagentRestartGoal, admitted bool, op lifecycleOperation,
	prior sessionlaunch.LeadCustody, source snajpagentColdSource,
) *snajpagentRestartGoal {
	if !admitted || source.Update == nil || source.operationID() != op.Options.JournalID ||
		!goal.matchesCut(op, prior, source.cut().Lead.Journal) {
		return nil
	}
	goal.cutSHA256 = snajpagentUpdateSourceAdmissionSHA256(source)
	return goal
}

func (s *Server) checkSnajpagentUpdateGoalAuthority(ctx context.Context, a *snajpagentColdAdmission, worker supervisor.WorkerRequest) error {
	installed := s.config.SnajpagentNew
	if !s.snajpagentGoalLaunchQualified() || worker.Member != "lead" || !worker.GoalPolicyV1 ||
		installed.CheckGoalWrite == nil || installed.CheckGoalWrite(ctx) != nil ||
		installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil ||
		a.receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return a.check(ctx)
}

// Only the addressed paused row may continue. For the source, require a
// complete view of at most the ordinary page so ambiguous selection holds.
func readSnajpagentRestartGoal(ctx context.Context, client *sessionview.Client, scope sessionview.GoalReadScope,
	id string, status sessionview.GoalStatus,
) (sessionview.GoalRow, bool) {
	page, err := client.ReadGoalAccountingPage(ctx, scope, nil)
	if err != nil {
		return sessionview.GoalRow{}, false
	}
	var selected sessionview.GoalRow
	for _, row := range page.Goals {
		if id != "" && row.ID != id || row.Status != status {
			continue
		}
		if selected.ID != "" {
			return sessionview.GoalRow{}, false
		}
		selected = row
	}
	return selected, (id != "" || page.Next == nil) && restartGoalHasBudget(selected)
}

func restartGoalHasBudget(row sessionview.GoalRow) bool {
	return row.ID != "" && !row.Locked && row.Accounting != nil && row.Accounting.TokensUsed != nil &&
		(row.Accounting.TokenBudget == nil || *row.Accounting.TokensUsed < *row.Accounting.TokenBudget)
}

// Keep this original release controller across the all-seat and Room checks.
// A detached or reconciled release can complete the restart without Resume.
type snajpagentUpdateGoalRelease struct {
	client     *sessionview.Client
	controller sessionview.Controller
	peer       func(context.Context) error
	state      sessionview.State
}

func (s *Server) resumeSnajpagentUpdateGoal(ctx context.Context, a *snajpagentColdAdmission, seat snajpagentUpdateSeat,
	executable, group string, goal *snajpagentRestartGoal, release *snajpagentUpdateGoalRelease, checkSource func(context.Context) error,
) bool {
	if goal.considered || !release.client.Supports(sessionview.UpdateGoalResumeCapability) {
		return false
	}
	goal.considered = true
	projection := seat.worker.ManagedResume
	target := seat.target()
	check := func(ctx context.Context) error {
		op, found, err := readSnajpagentUpdateReceipt(a.scope)
		if err != nil || !found || op.State != "running" || op.Phase != "stopping" || !op.Options.JournalExpected ||
			!sameLifecycleRequest(op, goal.accepted) || op.Options.JournalEvidence != goal.cutSHA256 {
			return sessionlaunch.ErrHeld
		}
		if checkSource(ctx) != nil || release.peer(ctx) != nil || s.checkSnajpagentUpdateGoalAuthority(ctx, a, seat.worker) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return ownerlaunch.ConnectView(ctx, seat.seal.Journal.Dotdir, executable, seat.owner, group)
	}
	if projection.Owner != goal.owner || projection.UpdateOperationID != goal.accepted.Options.JournalID ||
		goal.nativeOperation != target.OperationID || target.Cut != goal.proof.Watermark || check(ctx) != nil {
		return false
	}
	client, peer, err := connect(ctx)
	if err != nil {
		return false
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil || !snajpagentRestartGoalSuccessor(state, release.state, target, goal.policy) ||
		s.checkSnajpagentUpdateGoalPolicy(ctx, a.receipt, seat, state, true) != nil {
		return false
	}
	watermark := sessionview.DirectWatermark(snajpagentStopBound(state))
	revision := state.ActiveGoals.GoalSetRevision
	scope := sessionview.GoalReadScope{Owner: target.Owner, GoalSetRevision: revision, Policy: state.GoalPolicy}
	row, ok := readSnajpagentRestartGoal(ctx, client, scope, goal.proof.GoalID, sessionview.GoalPaused)
	if !ok || row.Revision != goal.proof.Revision {
		return false
	}
	page, err := client.ReadQueuePage(ctx, target.Owner, nil)
	if err != nil || page.Armed || !archiveQueueEmpty(page, watermark) ||
		client.GoalSnapshotReady(ctx, watermark, revision) != nil || peer(ctx) != nil || check(ctx) != nil {
		return false
	}
	id, err := snajpagentGoalRequestID()
	if err != nil {
		return false
	}
	request := sessionview.GoalRequest{Owner: target.Owner, RequestID: id, Action: sessionview.GoalResume,
		GoalID: row.ID, GoalSetRevision: revision, PolicyGeneration: state.GoalPolicy.Generation, UpdateWatermark: watermark}
	return issueSnajpagentRestartGoal(ctx, release.client, release.controller, request, connect, check)
}

func issueSnajpagentRestartGoal(ctx context.Context, client *sessionview.Client, control sessionview.Controller,
	request sessionview.GoalRequest, connect snajpagentGoalConnection, check func(context.Context) error,
) bool {
	if request.UpdateWatermark == (sessionview.DirectWatermark{}) {
		return false
	}
	result, err := issueSnajpagentGoal(ctx, client, control, request, connect, check)
	return err == nil && result.Scoped && result.Status == sessionview.Committed &&
		result.Request == request && result.Event == "goal_resumed"
}

func snajpagentRestartGoalSuccessor(state, before sessionview.State, target sessionview.UpdateResumeTarget, policy sessionview.ManagedGoalPolicy) bool {
	return state.UpdateResume.Matches(target) && state.UpdateResume.Status == sessionview.UpdateResumeReleased &&
		!state.Active && state.ActiveTurnID == "" && state.ActiveGoals.Owner == target.Owner && state.ActiveGoals.TurnID == "" &&
		state.ActiveGoals.ActiveGoalCount == 0 && state.ActiveGoals.GoalSetRevision == target.Cut.Sequence &&
		state.GoalPolicy == before.GoalPolicy && state.GoalPolicy.Phase == sessionview.GoalPolicyActive &&
		state.GoalPolicy.Enabled && state.GoalPolicy.Enabled == policy.Enabled && state.GoalPolicy.Selectable == policy.Selectable &&
		snajpagentStopBound(state) == snajpagentStopBound(before)
}

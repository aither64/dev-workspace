//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// Keep the advertised interruption point. A worker can take tens of
// seconds to close a running command before the team can prove readiness.
func (i *snajpagentRestartInterruption) arm(deadline time.Time) time.Time {
	i.cutoff = deadline.Add(-15 * time.Second)
	return deadline.Add(time.Minute)
}

const snajpagentRestartPossibleEffects = "The update may have interrupted work. Commands may already have taken effect."

var errSnajpagentRestartInterrupted = errors.New(snajpagentRestartPossibleEffects + " Active goals that were paused stay paused.")

type snajpagentRestartInterruption struct {
	cutoff              time.Time
	attempted, possible bool
	goal                *snajpagentRestartGoal
}

func (i *snajpagentRestartInterruption) waitDeadline(deadline time.Time) time.Time {
	if !i.cutoff.IsZero() && !i.attempted {
		return i.cutoff
	}
	return deadline
}

func (i *snajpagentRestartInterruption) wait(ctx context.Context, deadline time.Time, now func() time.Time,
	wait func(context.Context, time.Duration) error, sample func(context.Context) (bool, error), interrupt func(context.Context) (bool, error),
) error {
	until := i.waitDeadline(deadline)
	quiet := false
	if err := waitSnajpagentRestart(ctx, until, now, wait, func(ctx context.Context) (bool, error) {
		var err error
		quiet, err = sample(ctx)
		return quiet, err
	}); err != nil {
		return err
	}
	if quiet || until == deadline || !now().Before(deadline) {
		return ctx.Err()
	}
	i.attempted = true
	probe, cancel := context.WithTimeout(ctx, deadline.Sub(now()))
	possible, err := interrupt(probe)
	i.possible = possible
	cancel()
	if err != nil && !possible {
		return err
	}
	return waitSnajpagentRestart(ctx, deadline, now, wait, sample)
}

func (s *Server) interruptSnajpagentRestart(ctx context.Context, op lifecycleOperation, cohort *snajpagentRestartCohort, goal *snajpagentRestartGoal) (bool, error) {
	if op.Attempt != 1 || op.Phase != "starting" || len(cohort.seats) == 0 || len(cohort.drain) != len(cohort.seats) {
		return false, sessionlaunch.ErrHeld
	}
	for _, seat := range cohort.drain {
		if !seat.reservation.SupportsInterrupt() {
			return false, sessionlaunch.ErrHeld
		}
	}
	possible := false
	err := s.withSnajpagentUpdate(ctx, op.Slug, op.Options.JournalID, op.Options.TargetID, func(a *snajpagentColdAdmission,
		_ SnajpagentArchivePreflightOptions, host *hostcontroller.Controller, target string, _ func(),
	) error {
		lead, err := a.openLead(ctx, a.original.Binding, false)
		if err != nil {
			return err
		}
		source := lead.Spec.Descriptor.AppStorePath
		if lead.Running.BootID != s.snajpagentRecoveryBoot() ||
			snajpagentUpdateTargetID(a, lead, a.roster, target) != op.Options.TargetID ||
			s.checkSnajpagentGracefulRestart(ctx, source, target) != nil ||
			s.requireSnajpagentWriter(ctx, source) != nil || host.CheckUpdateHelper(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if err := proveSnajpagentRestartLive(ctx, a, lead, host); err != nil {
			return err
		}
		version := s.config.SnajpagentNew.deliveryStoreVersion()
		seats, err := readSnajpagentRestartSeats(ctx, a, lead, version)
		if err != nil || !cohort.matches(lead, seats) {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		checkState, closeEnrollment, err := s.openSnajpagentRestartStateCheck(ctx, a, lead, seats)
		if err != nil {
			return err
		}
		defer closeEnrollment()
		settled, err := snajpagentUpdateSettledStop(a, lead)
		if err != nil {
			return err
		}
		if err := s.checkSnajpagentInterruptBlockers(ctx, a, lead, version); err != nil {
			return err
		}
		goalEligible := goal != nil && settled == (stop.Settled{}) && cohort.drain[0].reservation.SupportsGoalPause() &&
			s.checkSnajpagentUpdateGoalAuthority(ctx, a, lead.Spec.Worker) == nil
		if err := cohort.checkDrain(ctx); err != nil {
			return err
		}
		executable := filepath.Join(source, "bin", "snajpagent")
		possible, err = interruptSnajpagentRestartSeats(ctx, len(seats), func(i int) (snajpagentRestartInterruptTarget, error) {
			return observeSnajpagentRestartInterrupt(ctx, executable, lead.Supervisor.ControlGroup, seats[i], i == 0 && goalEligible, func(client *sessionview.Client, state sessionview.State) error {
				return checkState(ctx, i, client, state, nil)
			})
		}, func(expectGoal bool) error {
			if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); err != nil {
				return err
			}
			if err := a.check(ctx); err != nil {
				return err
			}
			if err := s.recordSnajpagentInterruptPossibility(ctx, op); err != nil {
				return err
			}
			if expectGoal {
				goal.expected = true
			}
			return snajpagentRestartAdmissionError(ctx)
		}, func(i int, target snajpagentRestartInterruptTarget) error {
			if err := snajpagentRestartAdmissionError(ctx); err != nil {
				return err
			}
			reservation := cohort.drain[i].reservation
			if target.goalID == "" {
				return reservation.Interrupt(ctx, target.turn, target.revision)
			}
			proof, err := reservation.InterruptGoal(ctx, target.revision)
			if err == nil && proof != nil && proof.GoalID == target.goalID && proof.Revision == target.wording &&
				proof.PolicyGeneration == target.policy.Generation && proof.Watermark.Sequence > target.watermark.Sequence &&
				proof.Watermark.End > target.watermark.End {
				goal.accepted, goal.owner, goal.policy, goal.proof = op, lead.Owner, target.policy, proof
				goal.reservation, goal.stop = reservation, settled
				goal.nativeOperation = (supervisor.ManagedResumeProjection{UpdateOperationID: op.Options.JournalID}).NativeUpdateOperationID()
			}
			return err
		})
		return err
	})
	if err != nil && possible {
		s.config.Logger.Printf("Snajpagent update cutoff acknowledgement unproved for %s", op.Slug)
	}
	return possible, err
}

// Check the independent mutation and custody blockers that can be read while
// owners are busy. Final admission still verifies the complete settled cut.
func (s *Server) checkSnajpagentInterruptBlockers(ctx context.Context, a *snajpagentColdAdmission,
	lead sessionlaunch.LeadCustody, version int,
) (result error) {
	ref, err := snajpagentUpdateLeadRef(a, lead)
	if err != nil {
		return err
	}
	if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); err != nil {
		return err
	}
	comms, err := communication.NewStore(a.scope.UserStateRoot, a.scope.Workspace)
	if err != nil {
		return err
	}
	communicationCut, err := comms.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || communicationCut.Active || communicationCut.DisconnectPending {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, version, a.check)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	if version == 2 {
		pending, err := store.SelectionPending(ctx)
		if err != nil || pending {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
	}
	settled := func(row inputdelivery.ManagedAttempt) bool {
		return row.InputIssued && archiveTeamTerminal(row) || !row.InputIssued && row.Retired
	}
	if err := store.ReadDirect(ctx, ref.Session, settled); err != nil {
		return err
	}
	if err := store.ReadCommunication(ctx, ref.Session, settled); err != nil {
		return err
	}
	if err := store.ReadComposer(ctx, ref.Session, settled); err != nil {
		return err
	}
	if a.roster == nil {
		pending, err := store.HasMemberAttempts(ctx, ref.Session)
		if err != nil || pending {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
	} else {
		for _, kind := range []inputdelivery.ManagedKind{inputdelivery.ManagedAssignment, inputdelivery.ManagedPeerStartup,
			inputdelivery.ManagedReport, inputdelivery.ManagedIRC} {
			if err := store.ReadTeamLifecycle(ctx, ref.Session, kind, func(row inputdelivery.ManagedAttempt) bool {
				return settled(row) || kind == inputdelivery.ManagedPeerStartup &&
					row.WorkerIssued && row.ReadyPublished && !row.InputIssued
			}); err != nil {
				return err
			}
		}
	}
	return a.check(ctx)
}

func snajpagentUpdateSettledStop(a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody) (stop.Settled, error) {
	ref, err := snajpagentUpdateLeadRef(a, lead)
	if err != nil {
		return stop.Settled{}, err
	}
	issued := lead.Binding.Revision
	if a.roster != nil {
		issued = a.initialBinding.Revision
	}
	target := stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: ref, Generation: lead.Owner.InstanceID},
		OriginalRoot: lead.Owner.SessionID, BindingRevision: issued, Owner: lead.Owner}
	return (stop.Store{Root: a.scope.UserStateRoot}).ReadSettled(target)
}

func (s *Server) snajpagentUpdateGoalStopUnchanged(a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody, prior stop.Settled) bool {
	settled, err := snajpagentUpdateSettledStop(a, lead)
	return err == nil && settled == prior
}

type snajpagentRestartInterruptTarget struct {
	turn      string
	revision  uint64
	needed    bool
	goalID    string
	wording   uint64
	policy    sessionview.ManagedGoalPolicy
	watermark sessionview.DirectWatermark
}

func observeSnajpagentRestartInterrupt(ctx context.Context, executable, group string,
	seat snajpagentRestartSeat, goalProof bool, checkState func(*sessionview.Client, sessionview.State) error,
) (snajpagentRestartInterruptTarget, error) {
	var zero snajpagentRestartInterruptTarget
	client, peer, err := ownerlaunch.ConnectView(ctx, seat.dotdir, executable, seat.Owner, group)
	if err != nil {
		return zero, err
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil || state.Active != (state.ActiveTurnID != "") || state.ActiveGoals.Owner != client.Identity() ||
		state.ActiveGoals.TurnID != state.ActiveTurnID || state.ActiveGoals.ActiveGoalCount != 0 && state.ActiveGoals.GoalSetRevision == 0 ||
		ownerlaunch.VerifyDetached(ctx, seat.dotdir, executable, seat.Owner) != nil || checkState(client, state) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	watermark := sessionview.DirectWatermark(snajpagentStopBound(state))
	if err := verifySnajpagentRestartQueue(ctx, client, watermark); err != nil {
		return zero, err
	}

	target := snajpagentRestartInterruptTarget{turn: state.ActiveTurnID, revision: state.ActiveGoals.GoalSetRevision,
		needed: state.Active || state.ActiveGoals.ActiveGoalCount != 0}
	if goalProof && !state.Active && state.ActiveGoals.ActiveGoalCount == 1 && state.GoalPolicy.Enabled {
		scope := sessionview.GoalReadScope{Owner: client.Identity(), GoalSetRevision: target.revision, Policy: state.GoalPolicy}
		if row, ok := readSnajpagentRestartGoal(ctx, client, scope, "", sessionview.GoalActive); ok {
			target.goalID, target.wording, target.policy, target.watermark = row.ID, row.Revision, state.GoalPolicy, watermark
		}
	}
	return target, peer(ctx)
}

func interruptSnajpagentRestartSeats(ctx context.Context, count int,
	observe func(int) (snajpagentRestartInterruptTarget, error), check func(bool) error,
	issue func(int, snajpagentRestartInterruptTarget) error,
) (bool, error) {
	targets := make([]snajpagentRestartInterruptTarget, count)
	if err := parallelSnajpagentRestartDrain(ctx, count, func(i int) error {
		var err error
		return observeSnajpagentStableQueue(ctx, func() error {
			targets[i], err = observe(i)
			return err
		})
	}); err != nil {
		return false, err
	}
	needed := 0
	for _, target := range targets {
		if target.needed {
			needed++
		}
	}
	if needed == 0 {
		return false, nil
	}
	expectGoal := needed == 1 && targets[0].needed && targets[0].turn == "" && targets[0].goalID != ""
	if !expectGoal {
		targets[0].goalID = ""
	}
	if err := check(expectGoal); err != nil {
		return false, err
	}
	// The native owner compares the turn and goal revision again at issue.
	// Even a lost or refused response can follow a partial cohort effect.
	return true, parallelSnajpagentRestartDrain(ctx, count, func(i int) error {
		if target := targets[i]; target.needed {
			return issue(i, target)
		}
		return nil
	})
}

//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type snajpagentUpdateSeat struct {
	seal    sessionlaunch.SealedResumeWriter
	owner   ownerlaunch.Owner
	worker  supervisor.WorkerRequest
	startup *sessionview.StartupAnchor
}

type snajpagentUpdateRoomPhase uint8

const (
	snajpagentUpdateBeforeRoom snajpagentUpdateRoomPhase = iota
	snajpagentUpdateRoomPublished
	snajpagentUpdateRoomRunning
)

func (phase snajpagentUpdateRoomPhase) admits(full bool, status sessionview.UpdateResumeStatus) bool {
	if !full {
		return phase == snajpagentUpdateBeforeRoom && (status == sessionview.UpdateResumeHeld || status == sessionview.UpdateResumeReleased)
	}
	switch phase {
	case snajpagentUpdateBeforeRoom:
		return status == sessionview.UpdateResumeHeld
	case snajpagentUpdateRoomPublished:
		return status == sessionview.UpdateResumeHeld || status == sessionview.UpdateResumeJoining || status == sessionview.UpdateResumeReleased
	case snajpagentUpdateRoomRunning:
		return status == sessionview.UpdateResumeJoining || status == sessionview.UpdateResumeReleased
	}
	return false
}

func (seat snajpagentUpdateSeat) target() sessionview.UpdateResumeTarget {
	return sessionview.UpdateResumeTarget{
		Owner:       sessionview.Identity{SessionID: seat.owner.SessionID, InstanceID: seat.owner.InstanceID},
		OperationID: seat.worker.ManagedResume.NativeUpdateOperationID(),
		Cut:         archiveShutdownWatermark(seat.seal.Journal),
	}
}

func snajpagentUpdateCohort(source snajpagentColdSource, result sessionlaunch.LeadCustody) ([]snajpagentUpdateSeat, error) {
	cut := source.cut()
	if source.Update == nil || result.Running.InvocationRef == source.Update.Predecessor ||
		result.Running.InvocationID == source.Update.Predecessor.InvocationID ||
		result.Spec.Descriptor.AppStorePath != source.Update.TargetApp || len(cut.Members) != len(result.Members) {
		return nil, sessionlaunch.ErrHeld
	}
	seats := []snajpagentUpdateSeat{{seal: cut.Lead, owner: result.Owner, worker: result.Spec.Worker}}
	for i, member := range result.Members {
		seal := cut.Members[i]
		if seal.Worker.Worker.Member != member.Worker.Member || member.Spec.Startup == nil || member.Ready.PreviousOwner != seal.Journal.Owner {
			return nil, sessionlaunch.ErrHeld
		}
		seats = append(seats, snajpagentUpdateSeat{seal: seal, owner: member.Ready.Owner, worker: member.Spec.Request, startup: member.Spec.Startup})
	}
	return seats, nil
}

// Use the original sealed files, exact linked stage, and fresh owner even
// after release has appended. A control reply alone is never completion.
func (s *Server) visitSnajpagentUpdateSeat(ctx context.Context, receipt snajpagentCreationReceipt, source snajpagentColdSource,
	seat snajpagentUpdateSeat, group, boot string, room snajpagentUpdateRoomPhase,
	enrollment *SnajpagentEnrollmentPin, check func(context.Context) error, release bool, goalRelease *snajpagentUpdateGoalRelease,
) (sessionview.UpdateResumeStatus, error) {
	old := seat.seal.Journal
	projection := seat.worker.ManagedResume
	if source.Update == nil || boot == "" || seat.owner.BootID != boot ||
		seat.owner.SessionID != old.Owner.SessionID || seat.owner.InstanceID == old.Owner.InstanceID ||
		projection.Owner != old.Owner || projection.Predecessor != seat.seal.Worker ||
		projection.ReadySHA256 != seat.seal.ReadySHA256 || projection.UpdateOperationID != source.operationID() ||
		release && source.Room != nil && room != snajpagentUpdateRoomRunning || check(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	executable := filepath.Join(source.Update.TargetApp, "bin", "snajpagent")
	target := seat.target()
	observe := func(ctx context.Context, issue bool) (sessionview.UpdateResumeStatus, error) {
		client, peer, err := ownerlaunch.ConnectView(ctx, old.Dotdir, executable, seat.owner, group)
		if err != nil {
			return "", err
		}
		var keep *snajpagentUpdateGoalRelease
		if issue {
			keep = goalRelease
		}
		status, err := s.checkSnajpagentUpdateSeat(ctx, receipt, client, peer, target, old, seat, executable, group, enrollment,
			check, source, room, issue, keep)
		if keep == nil || keep.client != client {
			_ = client.Close()
		}
		return status, err
	}
	status, err := observe(ctx, release)
	if !release || status != sessionview.UpdateResumeHeld && status != sessionview.UpdateResumeJoining {
		return status, err
	}
	now, proofErr := observe(ctx, false)
	if proofErr == nil && now == sessionview.UpdateResumeReleased {
		return now, nil
	}
	return "", errors.Join(err, proofErr, sessionlaunch.ErrHeld)
}

func (s *Server) checkSnajpagentUpdateSeat(ctx context.Context, receipt snajpagentCreationReceipt,
	client *sessionview.Client, peer func(context.Context) error,
	target sessionview.UpdateResumeTarget, old ownerlaunch.StoppedJournalSnapshot, seat snajpagentUpdateSeat, executable, group string,
	enrollment *SnajpagentEnrollmentPin, check func(context.Context) error, source snajpagentColdSource, room snajpagentUpdateRoomPhase, issue bool, goalRelease *snajpagentUpdateGoalRelease,
) (sessionview.UpdateResumeStatus, error) {
	full := source.Room != nil
	state, err := client.NextState(ctx)
	marker := state.UpdateResume
	if err != nil || !marker.Matches(target) || !room.admits(full, marker.Status) ||
		seat.startup != nil && (state.Startup != *seat.startup || !state.ManagedNewOffV1 || state.ManagedNewSelectV1) ||
		(seat.worker.NativeDirect || seat.worker.NativeTeamFallback) && (enrollment == nil || !enrollment.matches(state)) ||
		!snajpagentGoalMarkerMatches(state, seat.worker.GoalPolicyV1, seat.worker.AllowPrimarySelection) {
		return "", errors.Join(err, sessionlaunch.ErrHeld)
	}
	if err := s.checkSnajpagentUpdateGoalPolicy(ctx, receipt, seat, state, room != snajpagentUpdateBeforeRoom); err != nil {
		return "", err
	}
	current, sampled, err := ownerlaunch.SnapshotLiveTransferJournal(ctx, old.Dotdir, executable, seat.owner, group)
	if err != nil || current.Directory != old.Directory || current.Lock != old.Lock || current.Journal != old.Journal ||
		!sampled.UpdateResume.Matches(target) || sampled.UpdateResume.Status != marker.Status {
		return "", errors.Join(err, sessionlaunch.ErrHeld)
	}
	proof := func(ctx context.Context, candidate string) error {
		if candidate != executable || peer(ctx) != nil || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	var openVerifier func(context.Context) (string, error)
	if full && source.Update != nil {
		openVerifier = func(ctx context.Context) (string, error) {
			return s.openSnajpagentUpdateRoomVerifier(ctx, source.Update.SourceApp, source.Update.TargetApp)
		}
	}
	if marker.Status == sessionview.UpdateResumeReleased {
		return marker.Status, stop.VerifyUpdateJournalPrefix(ctx, old, current, group, proof, openVerifier)
	}
	if sampled.GoalPolicy != state.GoalPolicy || sampled.Active || sampled.ActiveTurnID != "" ||
		sampled.ActiveGoals.ActiveGoalCount != 0 ||
		ownerlaunch.VerifyDetached(ctx, old.Dotdir, executable, seat.owner) != nil || proof(ctx, executable) != nil {
		return "", sessionlaunch.ErrHeld
	}
	if marker.Status == sessionview.UpdateResumeJoining {
		// The qualified native writer attests to the membership-only suffix
		// in Joining. Confirm the same head and pin the original prefix.
		// Native release rechecks the full suffix and live Room custody.
		if snajpagentStopBound(sampled) != snajpagentStopBound(state) {
			return "", sessionlaunch.ErrHeld
		}
		if err := stop.VerifyUpdateJournalPrefix(ctx, old, current, group, proof, openVerifier); err != nil {
			return "", err
		}
	} else if archiveShutdownWatermark(current) != target.Cut {
		return "", sessionlaunch.ErrHeld
	}
	if !issue {
		return marker.Status, nil
	}
	controller, err := client.AcquireController(ctx)
	if err != nil || proof(ctx, executable) != nil {
		return "", errors.Join(err, sessionlaunch.ErrHeld)
	}
	committed, err := client.ReleaseUpdate(ctx, controller, target)
	if committed && err == nil && goalRelease != nil && !controller.UnroutedDrafts {
		*goalRelease = snajpagentUpdateGoalRelease{client: client, controller: controller, peer: peer, state: sampled}
	}
	return marker.Status, err
}

// A restart never chooses or changes a preference. Native work stays held
// through staging. An active policy, including after release, must match the
// saved and currently authorized consent for this exact lead.
func (s *Server) checkSnajpagentUpdateGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt,
	seat snajpagentUpdateSeat, state sessionview.State, roomPublished bool,
) error {
	if !seat.worker.GoalPolicyV1 {
		return nil
	}
	installed := s.config.SnajpagentNew
	if !s.snajpagentGoalLaunchQualified() || installed == nil || seat.worker.Member != "lead" ||
		receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	saved, err := s.snajpagentGoalStore().Load(snajpagentGoalPreference(receipt, seat.owner.SessionID))
	if err != nil || saved.Pending ||
		saved.Enabled && (installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil) ||
		(roomPublished || state.UpdateResume.Status == sessionview.UpdateResumeReleased || state.GoalPolicy.Phase == sessionview.GoalPolicyActive) &&
			!snajpagentGoalEffective(saved, false, state.GoalPolicy) {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return ctx.Err()
}

// Restore only the already saved preference on the inert successor. These
// three native policy controls do not edit a goal or advance the journal.
// The Update latch stays closed across every control, including activation.
func (s *Server) restoreSnajpagentUpdateGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt,
	source snajpagentColdSource, seat snajpagentUpdateSeat, group string, check func(context.Context) error,
) error {
	if !seat.worker.GoalPolicyV1 {
		return nil
	}
	target := seat.target()
	scope := snajpagentGoalPreference(receipt, seat.owner.SessionID)
	saved, err := s.snajpagentGoalStore().Load(scope)
	if err != nil || saved.Pending {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return ownerlaunch.ConnectView(ctx, seat.seal.Journal.Dotdir, source.updateVerifier(), seat.owner, group)
	}
	client, peer, err := connect(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	gate := func(ctx context.Context) error {
		current, err := s.snajpagentGoalStore().Load(scope)
		if err != nil || current != saved || peer(ctx) != nil || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	verify := func(ctx context.Context, state sessionview.State) error {
		if !state.UpdateResume.Matches(target) || state.UpdateResume.Status != sessionview.UpdateResumeHeld ||
			!snajpagentGoalIdle(state, target.Owner) || state.ActiveGoals.ActiveGoalCount != 0 ||
			state.GoalPolicy.Selectable != seat.worker.AllowPrimarySelection || gate(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return s.checkSnajpagentUpdateGoalPolicy(ctx, receipt, seat, state, false)
	}
	state, err := client.NextState(ctx)
	if err != nil || verify(ctx, state) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	if snajpagentGoalEffective(saved, false, state.GoalPolicy) {
		return gate(ctx)
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return err
	}
	goalRevision := state.ActiveGoals.GoalSetRevision
	for range 3 {
		if snajpagentGoalEffective(saved, false, state.GoalPolicy) {
			break
		}
		action := snajpagentUpdateGoalPolicyAction(state.GoalPolicy, saved.Enabled)
		if action == "" || gate(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		id := inputdelivery.Digest([]any{"snajpagent-restart-inert-policy-v1", source.operationID(), target.Owner,
			action, state.GoalPolicy.Generation, goalRevision, saved.Enabled})
		request := sessionview.GoalRequest{Owner: target.Owner, RequestID: id[:32], GoalSetRevision: goalRevision,
			PolicyGeneration: state.GoalPolicy.Generation, Action: action, Enabled: saved.Enabled}
		ack, err := issueSnajpagentGoal(ctx, client, controller, request, connect, gate)
		if err != nil || ack.Status != sessionview.Committed {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		state, err = observeSnajpagentGoal(ctx, connect, gate)
		if err != nil || verify(ctx, state) != nil || state.GoalPolicy != ack.Policy || state.ActiveGoals.GoalSetRevision != goalRevision {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	if !snajpagentGoalEffective(saved, false, state.GoalPolicy) {
		return sessionlaunch.ErrHeld
	}
	return gate(ctx)
}

func snajpagentUpdateGoalPolicyAction(policy sessionview.ManagedGoalPolicy, enabled bool) sessionview.GoalAction {
	if policy.Phase == sessionview.GoalPolicyHeld && policy.Generation == 0 {
		return sessionview.GoalHoldPolicy
	}
	if policy.Generation == 0 || policy.Enabled != enabled {
		return ""
	}
	switch policy.Phase {
	case sessionview.GoalPolicyHeld:
		return sessionview.GoalInstall
	case sessionview.GoalPolicyInstalled:
		return sessionview.GoalActivate
	default:
		return ""
	}
}

// Check the entire cohort before issuing any individual control.
func readSnajpagentUpdateReleases(ctx context.Context, seats []snajpagentUpdateSeat,
	visit func(context.Context, snajpagentUpdateSeat, bool) (sessionview.UpdateResumeStatus, error),
) ([]snajpagentUpdateSeat, error) {
	pending := make([]snajpagentUpdateSeat, 0, len(seats))
	for _, seat := range seats {
		status, err := visit(ctx, seat, false)
		if err != nil {
			return nil, err
		}
		switch status {
		case sessionview.UpdateResumeHeld, sessionview.UpdateResumeJoining:
			pending = append(pending, seat)
		case sessionview.UpdateResumeReleased:
		default:
			return nil, sessionlaunch.ErrHeld
		}
	}
	return pending, ctx.Err()
}

// Re-entry only releases seats still held on the same issued owner.
func releaseSnajpagentUpdateSeats(ctx context.Context, pending []snajpagentUpdateSeat,
	visit func(context.Context, snajpagentUpdateSeat, bool) (sessionview.UpdateResumeStatus, error),
) error {
	for _, seat := range pending {
		status, err := visit(ctx, seat, true)
		if err != nil || status != sessionview.UpdateResumeReleased {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	return ctx.Err()
}

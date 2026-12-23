package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// SnajpagentRecoveryFinishAuthority supplies the previously selected custody
// seals and original ordered seats from the admitted stopped source. Check
// uses ordinary current authority and can verify later supported lifecycle.
type SnajpagentRecoveryFinishAuthority struct {
	Binding       recoveryfinish.Binding
	OriginalSeats []recoveryfinish.OriginalSeat
	Check         func(context.Context) error
}

type SnajpagentRecoveryFinishOpen func(context.Context, SnajpagentReceiptScope, sessionlaunch.ManagedRecoveryResumeLink) (SnajpagentRecoveryFinishAuthority, error)

// SnajpagentRecoveryFinishCheck is the one retained-source gate shared by the
// selected viewer, Team and lifecycle commands, and paired release inventory.
func SnajpagentRecoveryFinishCheck(open SnajpagentRecoveryFinishOpen) SnajpagentReleasedRecoveryCheck {
	if open == nil {
		return nil
	}
	return func(ctx context.Context, scope SnajpagentReceiptScope, digest string,
		source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord,
	) error {
		_, err := verifySnajpagentRecoveryFinish(ctx, open, scope, digest, source, arm, false)
		return err
	}
}

// SnajpagentRecoveryFinishBoundaries supplies the exact native B for an
// already admitted command issuer. It uses the same canonical verifier.
func SnajpagentRecoveryFinishBoundaries(open SnajpagentRecoveryFinishOpen, scope SnajpagentReceiptScope,
	digest string,
) sessionlaunch.ReadRecoveryWriterBoundaries {
	if open == nil {
		return nil
	}
	return func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord) ([]sessionlaunch.RecoveryWriterBoundary, error) {
		verified, err := verifySnajpagentRecoveryFinish(ctx, open, scope, digest, source, arm, true)
		if err != nil {
			return nil, err
		}
		boundaries := make([]sessionlaunch.RecoveryWriterBoundary, len(verified))
		for i, boundary := range verified {
			boundaries[i] = sessionlaunch.RecoveryWriterBoundary(boundary)
		}
		return boundaries, nil
	}
}

func verifySnajpagentRecoveryFinish(ctx context.Context, open SnajpagentRecoveryFinishOpen,
	scope SnajpagentReceiptScope, digest string, source sessionlaunch.ManagedRecoveryResumeSource,
	arm sessionlaunch.ManagedResumeRecord, boundaries bool,
) ([]recoveryfinish.VerifiedBoundary, error) {
	if !scope.valid() || arm.Request.Recovery == nil || !arm.Complete() {
		return nil, sessionlaunch.ErrHeld
	}
	link := *arm.Request.Recovery
	authority, err := open(ctx, scope, link)
	if err != nil || authority.Binding.Link != link || authority.Binding.ReceiptSHA256 != digest || authority.Check == nil {
		return nil, sessionlaunch.ErrHeld
	}
	dir, err := openSnajpagentRecoveryAttempt(scope, link)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	check := func(ctx context.Context) (recoveryfinish.Current, error) {
		if err := authority.Check(ctx); err != nil {
			return recoveryfinish.Current{}, err
		}
		return recoveryfinish.Current{OriginalSeats: authority.OriginalSeats, Source: source, Continuation: arm.Progress()}, ctx.Err()
	}
	if boundaries {
		return recoveryfinish.VerifyWithBoundaries(ctx, dir, authority.Binding, check)
	}
	return nil, recoveryfinish.Verify(ctx, dir, authority.Binding, check)
}

func prepareSnajpagentRecoveryRoomEpoch(ctx context.Context, config SnajpagentTeamConfig, store *teamruntime.Store,
	roster teamruntime.SnajpagentRoster, revoked teamruntime.SnajpagentIRCRoom, grant supervisor.IRCRoomGrant,
	source snajpagentRecoverySource, resume sessionlaunch.ManagedResumeRecord, lead sessionlaunch.LeadCustody,
	reader string, check func(context.Context) error, roomAdmission *snajpagentRecoveryRoomAdmission,
) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	if roomAdmission == nil || check == nil || config.CheckRoomRecoveryPackage == nil || len(grant.Owners) != len(lead.Members)+1 ||
		len(roster.Members) != len(lead.Members) || !sessionlaunch.ValidRecoveryMemberCount(len(lead.Members)) || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	for i, member := range lead.Members {
		owner := grant.Owners[i+1]
		if owner.Ref != member.Worker || owner.Owner != member.Ready.Owner || owner.Ref.Member != roster.Members[i].Selection.Address {
			return zero, sessionlaunch.ErrHeld
		}
	}
	verify := func(ctx context.Context) error {
		if ok, err := config.CheckRoomRecoveryPackage(ctx, lead.Spec.Descriptor.AppStorePath); err != nil || !ok {
			return sessionlaunch.ErrHeld
		}
		if err := CheckSnajpagentRoomRecoveryCohort(ctx, lead, grant, config.RoomRecoveryAuthDirectory); err != nil {
			return err
		}
		return check(ctx)
	}
	next, err := newSnajpagentIRCRoom(roster, lead.Supervisor, grant)
	if err != nil || verify(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if roster.RoomIRC != nil && roster.RoomIRC.State == "enabled" {
		current, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
		if err == nil && current.RoomIRC != nil && current.RoomIRC.Recovery != nil &&
			current.RoomIRC.Recovery.Epoch == 1 && current.RoomIRC.Recovery.Desired == teamruntime.SnajpagentRoomDesired &&
			bindSnajpagentRoomEpoch(current, lead.Supervisor, &grant) && verify(ctx) == nil {
			return current, ctx.Err()
		}
		return zero, sessionlaunch.ErrHeld
	}
	if roster.RoomIRC == nil || !reflect.DeepEqual(*roster.RoomIRC, revoked) || revoked.State != "revoked" {
		return zero, sessionlaunch.ErrHeld
	}
	if err := restoreSnajpagentRecoveryGoalPolicy(ctx, config.Scope, source, resume, lead, verify, config.CheckGoalPolicy); err != nil {
		return zero, err
	}
	link := *resume.Request.Recovery
	checkInterval := func(ctx context.Context, address string) error {
		policy := planDigest(strings.Join([]string{"p43-held-v1", link.OperationID, source.Source.TargetSHA256,
			source.Source.StoppedSHA256, source.ReceiptSHA256, address}, "\x00"))
		return checkSnajpagentHeldInterval(ctx, config.Scope, source, link, resume, lead, address, check,
			func(ctx context.Context, proof snajpagentRecoveryInterval) error {
				admission := history.ProtectedIntervalAdmission{
					Conversation: proof.Conversation, Pin: proof.Pin, Owner: proof.Owner, Reader: reader,
					Policy: policy, Check: proof.Recheck, InitialSeq: proof.Initial.Sequence, InitialID: proof.Initial.RequestID,
					Operation: proof.Recovery.Operation, Predecessor: proof.Recovery.Predecessor, ConfigSHA256: proof.Recovery.ConfigSHA256,
					Cut: history.Watermark(proof.Recovery.Cut), Boundary: history.Watermark(proof.Recovery.Boundary),
				}
				if proof.Startup != nil {
					admission.Startup = *proof.Startup
				}
				return history.VerifyHeldProtectedInterval(ctx, admission)
			})
	}
	current, err := roomAdmission.publish(ctx, store, roster, revoked, next, checkInterval, verify)
	if err != nil {
		return zero, err
	}
	if current.RoomIRC == nil || current.RoomIRC.State != "enabled" || current.RoomIRC.Recovery == nil ||
		current.RoomIRC.Recovery.Epoch != 1 || current.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomDesired ||
		!bindSnajpagentRoomEpoch(current, lead.Supervisor, &grant) || verify(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return current, ctx.Err()
}

func openSnajpagentRecoveryAttempt(scope SnajpagentReceiptScope, link sessionlaunch.ManagedRecoveryResumeLink) (*os.File, error) {
	if !scope.valid() || !link.Valid() {
		return nil, sessionlaunch.ErrHeld
	}
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace))
	return openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key, "recovery", link.OperationID)
}

// finishSnajpagentRecoveryCohort stays in the synchronous successor borrower.
// check reopens the currently joined protected epoch, original seats, custody
// and all ordinary prerequisites without asking the holder for another borrow.
func finishSnajpagentRecoveryCohort(ctx context.Context, scope SnajpagentReceiptScope,
	binding recoveryfinish.Binding, source snajpagentRecoverySource, resume sessionlaunch.ManagedResumeRecord,
	lead sessionlaunch.LeadCustody, original []recoveryfinish.OriginalSeat,
	check func(context.Context) (recoveryfinish.Room, error),
) error {
	if check == nil || resume.Request.Recovery == nil || binding.Link != *resume.Request.Recovery ||
		binding.ReceiptSHA256 != source.ReceiptSHA256 || !resume.Complete() {
		return sessionlaunch.ErrHeld
	}
	dir, err := openSnajpagentRecoveryAttempt(scope, binding.Link)
	if err != nil {
		return err
	}
	defer dir.Close()
	attempt, err := openRetainedSnajpagentDirectory(dir.Name(), "attempt")
	if err != nil {
		return err
	}
	defer attempt.Close()
	room, err := check(ctx)
	if err != nil || !room.JoinedProtected || room.Epoch == 0 {
		return sessionlaunch.ErrHeld
	}
	guard := func(ctx context.Context) error {
		fresh, err := check(ctx)
		if err != nil || !reflect.DeepEqual(fresh, room) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	seats, err := releaseSnajpagentRecoveryCohort(ctx, attempt, scope, source, resume, lead, room.Generation, room.Epoch, guard)
	if err != nil {
		return err
	}
	return recoveryfinish.Publish(ctx, dir, binding, func(ctx context.Context) (recoveryfinish.Checked, error) {
		var zero recoveryfinish.Checked
		if err := guard(ctx); err != nil {
			return zero, err
		}
		current := recoveryfinish.Current{OriginalSeats: original, Source: source.Source, Continuation: resume.Progress()}
		checked := recoveryfinish.Checked{Current: current, Room: room, Releases: make([]recoveryfinish.SeatRelease, 0, len(seats))}
		for _, seat := range seats {
			intent := seat.Intent
			result, err := checkSnajpagentRecoverySeatRelease(ctx, scope, source, resume, lead, intent.Worker.Member, intent, guard)
			if err != nil || result != seat {
				return zero, errors.Join(err, sessionlaunch.ErrHeld)
			}
			checked.Releases = append(checked.Releases, recoveryfinish.SeatRelease{
				Worker: intent.Worker, Owner: intent.Owner, ReceiptID: intent.Release.RequestID,
				ControllerGeneration: intent.Release.Generation, Epoch: intent.Epoch, RoomGeneration: intent.RoomGeneration,
				Target: intent.Release.Recovery, Outcome: sessionview.Committed, Released: result.Released,
			})
		}
		return checked, guard(ctx)
	})
}

func checkSnajpagentRecoveryGoalBeforeRoom(ctx context.Context, config SnajpagentTeamConfig, proof SnajpagentRecoverySupervisorProof) error {
	current, old := proof.Progress, proof.Source.Cut.Lead.Journal
	spec := current.Request.Spec
	worker := spec.Worker
	if !worker.GoalPolicyV1 || !worker.FixedPrimarySelection || worker.AllowPrimarySelection || proof.Check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	receipt, _, err := readSnajpagentLifecycleReceipt(config.Scope)
	if err != nil || receipt.ReceiptID != spec.ReceiptID || receipt.Snajpagent.ConfigDigest != worker.ConfigDigest ||
		!receipt.Snajpagent.GoalPolicyV1 || receipt.Request.Team == nil {
		return sessionlaunch.ErrHeld
	}
	store := userstate.GoalPolicyStore{Root: config.Scope.UserStateRoot, Workspace: config.Scope.Workspace}
	scope := snajpagentGoalPreference(receipt, current.Owner.SessionID)
	saved, err := store.Load(scope)
	if err != nil || saved.Pending || saved.Schema == 0 && receipt.Request.AutomaticGoal ||
		saved.Enabled && (config.CheckGoalPolicy == nil || config.CheckGoalPolicy(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	view, peer, err := ownerlaunch.ConnectView(ctx, old.Dotdir, filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent"), current.Owner, current.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer view.Close()
	state, err := view.NextState(ctx)
	cut := sessionview.DirectWatermark{Sequence: old.Sequence, End: old.End, SHA256: old.SHA256}
	binding := state.ContextRecovery
	if err != nil || !snajpagentGoalIdle(state, view.Identity()) || state.ActiveGoals.ActiveGoalCount != 0 ||
		state.GoalPolicy.Selectable || state.GoalPolicy.Generation == 0 || state.GoalPolicy.Phase != sessionview.GoalPolicyActive ||
		state.GoalPolicy.Enabled != saved.Enabled || binding.Operation != proof.Source.Operation || binding.Predecessor != old.Owner.InstanceID ||
		binding.Role != "lead" || binding.ConfigSHA256 != worker.ConfigDigest || binding.Cut != cut || peer(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	unchanged, err := store.Load(scope)
	if err != nil || unchanged != saved || proof.Check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// SnajpagentRecoveryContinueRun is supplied by the single installed successor
// borrower, with scope, selected packages and original evidence checked
// independently of command input. The runner never closes borrowed flocks.
type SnajpagentRecoveryContinueRun struct {
	Scope           SnajpagentReceiptScope
	Borrowed        [4]*os.File
	Controller      *sessionlaunch.Controller
	Original        sessionlaunch.LeadCustody
	Request         sessionlaunch.ManagedResumeSpec
	Finish          recoveryfinish.Binding
	OriginalSeats   []recoveryfinish.OriginalSeat
	Check           func(context.Context) error
	BindObservation func(context.Context, supervisor.Observation) error
	ReleaseStopped  func() error
	PrepareRoom     func(context.Context, sessionlaunch.LeadCustody, sessionlaunch.ManagedResumeRecord) error
	CheckRoom       func(context.Context) (recoveryfinish.Room, error)

	inspectIssuedHost *hostcontroller.RequestRef
}

// RunSnajpagentRecoveryContinue continues only the reserved same-boot operation.
// A successful return seals checked handback evidence for the holder; only
// its independent approval and released record authorize ordinary ingress.
func RunSnajpagentRecoveryContinue(ctx context.Context, run SnajpagentRecoveryContinueRun) error {
	c := run.Controller
	if !run.Scope.valid() || c == nil || c.ResumeRecovery == nil || c.VerifyRecovery != nil || run.Request.Recovery == nil ||
		run.Finish.Link != *run.Request.Recovery || !run.Finish.Link.Valid() || run.Finish.BorrowGeneration == 0 ||
		!messageDigestPattern.MatchString(run.Finish.ReceiptSHA256) || run.Check == nil || run.BindObservation == nil ||
		run.ReleaseStopped == nil || run.PrepareRoom == nil || run.CheckRoom == nil {
		return sessionlaunch.ErrHeld
	}
	link := run.Finish.Link
	gate := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, file := range run.Borrowed {
			if file == nil {
				return sessionlaunch.ErrHeld
			}
			info, err := file.Stat()
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
				return sessionlaunch.ErrHeld
			}
		}
		return run.Check(ctx)
	}
	if gate(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	linked, err := readSnajpagentLinkedRecoverySource(ctx, run.Scope, link)
	if err != nil || linked.ReceiptSHA256 != run.Finish.ReceiptSHA256 ||
		len(run.OriginalSeats) != len(linked.Source.Cut.Members)+1 ||
		run.OriginalSeats[0] != (recoveryfinish.OriginalSeat{Address: "lead", Owner: linked.Source.Cut.Lead.Journal.Owner}) {
		return sessionlaunch.ErrHeld
	}
	for i, member := range linked.Source.Cut.Members {
		if run.OriginalSeats[i+1] != (recoveryfinish.OriginalSeat{Address: member.Worker.Worker.Member, Owner: member.Journal.Owner}) {
			return sessionlaunch.ErrHeld
		}
	}
	controller := *c
	controller.ResumeRecovery = func(ctx context.Context, selected sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
		if selected != link || gate(ctx) != nil {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		source, err := c.ResumeRecovery(ctx, selected)
		if err != nil || !reflect.DeepEqual(source, linked.Source) {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		return source, gate(ctx)
	}
	controller.BindRecoveryObservation = func(ctx context.Context, observation supervisor.Observation) error {
		if err := gate(ctx); err != nil {
			return err
		}
		return run.BindObservation(ctx, observation)
	}
	releaseStopped := func() error {
		if err := gate(ctx); err != nil {
			return err
		}
		return run.ReleaseStopped()
	}
	var lead sessionlaunch.LeadCustody
	if run.inspectIssuedHost != nil {
		lead, err = controller.InspectIssuedManagedRecovery(ctx, run.Original, run.Request, *run.inspectIssuedHost, releaseStopped)
	} else {
		lead, err = controller.ResumeManagedRecovery(ctx, run.Original, run.Request, releaseStopped)
	}
	if err != nil {
		return err
	}
	arm, err := controller.CompletedResume(ctx, lead)
	if err != nil || arm == nil || !reflect.DeepEqual(arm.Request, run.Request) || gate(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := run.PrepareRoom(ctx, lead, *arm); err != nil {
		return err
	}
	return finishSnajpagentRecoveryCohort(ctx, run.Scope, run.Finish, linked, *arm, lead, run.OriginalSeats,
		func(ctx context.Context) (recoveryfinish.Room, error) {
			if err := gate(ctx); err != nil {
				return recoveryfinish.Room{}, err
			}
			return run.CheckRoom(ctx)
		})
}

// prepareSnajpagentHeldRoomEpoch is the room publication step for the bound
// synchronous driver. The caller retains independent custody and all pins.
func prepareSnajpagentHeldRoomEpoch(ctx context.Context, config SnajpagentTeamConfig, roster teamruntime.SnajpagentRoster,
	revoked teamruntime.SnajpagentIRCRoom, grant supervisor.IRCRoomGrant, resume sessionlaunch.ManagedResumeRecord,
	lead sessionlaunch.LeadCustody, reader string, check func(context.Context) error, roomAdmission *snajpagentRecoveryRoomAdmission,
) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	if check == nil || resume.Request.Recovery == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	scope := config.Scope
	source, err := readSnajpagentLinkedRecoverySource(ctx, scope, *resume.Request.Recovery)
	if err != nil {
		return zero, err
	}
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return zero, err
	}
	unlock, err := store.LockOperation(ctx, scope.Slug)
	if err != nil {
		return zero, err
	}
	defer unlock()
	current, err := store.LoadSnajpagent(scope.Slug)
	if err != nil || !reflect.DeepEqual(current, roster) {
		return zero, sessionlaunch.ErrHeld
	}
	return prepareSnajpagentRecoveryRoomEpoch(ctx, config, store, roster, revoked, grant, source, resume, lead, reader, check, roomAdmission)
}

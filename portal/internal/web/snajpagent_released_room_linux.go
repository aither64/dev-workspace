package web

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// releasedRoomDesired verifies persisted desire for this exact creator and
// epoch. It does not attest that any native owner completed RUN.
func releasedRoomDesired(creation string, room teamruntime.SnajpagentIRCRoom) bool {
	recovery := room.Recovery
	if recovery == nil || recovery.Desired != teamruntime.SnajpagentRoomDesired || recovery.Epoch == 0 ||
		room.Generation != teamruntime.SnajpagentIRCRoomEpochGeneration(creation, room.SupervisorSHA256, recovery.Epoch) {
		return false
	}
	switch room.State {
	case "enabled", "closing", "revoked":
	default:
		return false
	}
	if recovery.Epoch == 1 {
		return recovery.PreviousGeneration == ""
	}
	return recovery.PreviousGeneration == teamruntime.SnajpagentIRCRoomEpochGeneration(creation, room.SupervisorSHA256, recovery.Epoch-1)
}

// The two callers prove different retirement paths under the Team operation
// lock. Cold keeps joined desire across a proved old-boot cut. Revive must
// establish its own Archive's joint Release and withdrawal before calling.
func validateReleasedRoomRetirement(creation string, frozen, retired teamruntime.SnajpagentIRCRoom) bool {
	if !releasedRoomDesired(creation, frozen) || retired.State != "revoked" || retired.Recovery == nil ||
		(retired.Recovery.Desired != teamruntime.SnajpagentRoomDesired && retired.Recovery.Desired != teamruntime.SnajpagentRoomWithdrawn) {
		return false
	}
	want, recovery := retired, *retired.Recovery
	recovery.Desired = teamruntime.SnajpagentRoomDesired
	want.State, want.Recovery = frozen.State, &recovery
	return reflect.DeepEqual(want, frozen)
}

// releasedColdRoomRetirement accepts only remaining steps on the frozen
// joined-desire epoch. In particular a voluntary withdrawal cannot be
// reinterpreted as a result of a transport cut.
func releasedColdRoomRetirement(creation string, frozen, current teamruntime.SnajpagentIRCRoom,
) ([]teamruntime.SnajpagentIRCRoom, bool) {
	if !releasedRoomDesired(creation, frozen) || !releasedRoomDesired(creation, current) {
		return nil, false
	}
	closing, revoked := frozen, frozen
	closing.State, revoked.State = "closing", "revoked"
	switch {
	case reflect.DeepEqual(current, revoked):
		return nil, true
	case frozen.State != "revoked" && reflect.DeepEqual(current, closing):
		return []teamruntime.SnajpagentIRCRoom{revoked}, true
	case frozen.State == "enabled" && reflect.DeepEqual(current, frozen):
		return []teamruntime.SnajpagentIRCRoom{closing, revoked}, true
	default:
		return nil, false
	}
}

func releasedRoomSuccessor(roster teamruntime.SnajpagentRoster, retired, next teamruntime.SnajpagentIRCRoom,
) (teamruntime.SnajpagentIRCRoom, error) {
	if next.Recovery != nil || next.State != "enabled" || retired.State != "revoked" ||
		next.Endpoint != retired.Endpoint || next.SupervisorSHA256 == retired.SupervisorSHA256 ||
		!recoveryRoomSeatsMatchRoster(roster, retired) || !recoveryRoomSeatsMatchRoster(roster, next) {
		return teamruntime.SnajpagentIRCRoom{}, sessionlaunch.ErrHeld
	}
	for i, owner := range next.Owners {
		prior := retired.Owners[i]
		if owner.Address != prior.Address || owner.Session != prior.Session ||
			owner.Instance == prior.Instance || owner.WorkerSHA256 == prior.WorkerSHA256 {
			return teamruntime.SnajpagentIRCRoom{}, sessionlaunch.ErrHeld
		}
	}
	next.Generation = teamruntime.SnajpagentIRCRoomEpochGeneration(roster.RootCreationID, next.SupervisorSHA256, 1)
	next.Recovery = &teamruntime.SnajpagentIRCRoomRecovery{Epoch: 1, Desired: teamruntime.SnajpagentRoomDesired}
	candidate := roster
	candidate.RoomIRC = &next
	if candidate.Validate() != nil {
		return teamruntime.SnajpagentIRCRoom{}, sessionlaunch.ErrHeld
	}
	return next, nil
}

// publishSnajpagentReleasedRoom is shared by Cold and Revive. The caller
// retains Team EX, proves retirement and current owners in check, and
// releases Team exclusion before the actual JOIN/RUN exchange.
func publishSnajpagentReleasedRoom(ctx context.Context, store *teamruntime.Store, roster teamruntime.SnajpagentRoster,
	frozen, retired, next teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	if store == nil || check == nil || roster.RoomIRC == nil || check(ctx) != nil ||
		!validateReleasedRoomRetirement(roster.RootCreationID, frozen, retired) {
		return zero, sessionlaunch.ErrHeld
	}
	want, err := releasedRoomSuccessor(roster, retired, next)
	if err != nil {
		return zero, err
	}
	current, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
	if err != nil || !reflect.DeepEqual(current, roster) {
		return zero, sessionlaunch.ErrHeld
	}
	if reflect.DeepEqual(*roster.RoomIRC, want) {
		return roster, check(ctx)
	}
	if !reflect.DeepEqual(*roster.RoomIRC, retired) {
		return zero, sessionlaunch.ErrHeld
	}
	published, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, next, check)
	if err != nil {
		return zero, err
	}
	current, err = store.LoadSnajpagentRoomRecovery(roster.Slug)
	if err != nil || !reflect.DeepEqual(current, published) || !reflect.DeepEqual(current.RoomIRC, &want) {
		return zero, sessionlaunch.ErrHeld
	}
	// The caller now rechecks against this exact published roster.
	return current, ctx.Err()
}

func publishSnajpagentReleasedColdRoom(ctx context.Context, a *snajpagentColdAdmission,
	source snajpagentColdSource, next teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
) (teamruntime.SnajpagentIRCRoom, error) {
	var zero teamruntime.SnajpagentIRCRoom
	if a == nil || a.roster == nil || source.Room == nil || source.Released == nil || check == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	current, err := a.teams.LoadSnajpagentRoomRecovery(a.scope.Slug)
	if err != nil || current.RoomIRC == nil || inputdelivery.Digest(current) != inputdelivery.Digest(*a.roster) {
		return zero, sessionlaunch.ErrHeld
	}
	frozen := source.frozenRoom()
	retired := frozen
	retired.State = "revoked"
	want, err := releasedRoomSuccessor(current, retired, next)
	if err != nil {
		return zero, err
	}
	update := func(aware teamruntime.SnajpagentRoster) {
		current = aware
		canonical := *aware.RoomIRC
		canonical.Recovery = nil
		a.roster.RoomIRC = &canonical
	}
	if !reflect.DeepEqual(*current.RoomIRC, want) {
		steps, ok := releasedColdRoomRetirement(current.RootCreationID, frozen, *current.RoomIRC)
		if !ok {
			return zero, sessionlaunch.ErrHeld
		}
		for _, room := range steps {
			retiring, err := a.teams.WriteSnajpagentIRCRoomRecovery(ctx, current, room, check)
			if err != nil {
				return zero, err
			}
			update(retiring)
		}
	}
	published, err := publishSnajpagentReleasedRoom(ctx, a.teams, current, frozen, retired, next, check)
	if err != nil {
		return zero, err
	}
	update(published)
	return *published.RoomIRC, check(ctx)
}

func snajpagentReleasedColdRoomOwners(ctx context.Context, a *snajpagentColdAdmission, source snajpagentColdSource,
	successor sessionlaunch.LeadCustody, check func(context.Context) error,
) (_ supervisor.IRCRoomGrant, finalErr error) {
	var zero supervisor.IRCRoomGrant
	if a.roster == nil || a.recovery == nil || a.boundaries == nil || source.Released == nil ||
		!sessionlaunch.ValidRecoveryMemberCount(len(a.roster.Members)) ||
		len(successor.Members) != len(a.roster.Members) || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	// A single packet can recheck every Startup's Ready against the
	// same terminal handback. Reuse that exact checked proof inside this
	// locked admission, with a scope recheck at each use.
	controller := snajpagentContinuityReadController(a.scope)
	controller.ResumeRecovery = a.controller.ResumeRecovery
	sourceLink := source.Released
	var boundSource sessionlaunch.ManagedRecoveryResumeSource
	var boundArm sessionlaunch.ManagedResumeRecord
	var boundaries []sessionlaunch.RecoveryWriterBoundary
	read := func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord,
	) ([]sessionlaunch.RecoveryWriterBoundary, error) {
		if arm.Request.Recovery == nil || *arm.Request.Recovery != *sourceLink || check(ctx) != nil {
			return nil, sessionlaunch.ErrHeld
		}
		if boundaries != nil {
			if !reflect.DeepEqual(boundSource, source) || !reflect.DeepEqual(boundArm, arm) {
				return nil, sessionlaunch.ErrHeld
			}
			return boundaries, nil
		}
		rows, err := a.boundaries(ctx, source, arm)
		if err != nil || len(rows) != len(a.roster.Members)+1 {
			return nil, sessionlaunch.ErrHeld
		}
		boundSource, boundArm, boundaries = source, arm, rows
		return boundaries, ctx.Err()
	}
	controller.VerifyRecovery = func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord) error {
		_, err := read(ctx, source, arm)
		return err
	}
	original, transfers, err := controller.ReadRecoveryLaunchPackages(ctx, successor, nil)
	if err != nil || original != a.original.Spec.Descriptor.AppStorePath || len(transfers) != 1 ||
		transfers[0].Link != *source.Released || transfers[0].TargetApp != successor.Spec.Descriptor.AppStorePath {
		return zero, sessionlaunch.ErrHeld
	}
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, 2, check)
	if err != nil {
		return zero, err
	}
	defer func() { finalErr = errors.Join(finalErr, store.Close(context.WithoutCancel(ctx))) }()
	roster := *a.roster
	grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(roster),
		Owners: []supervisor.IRCRoomOwner{{Ref: successor.Worker, Owner: successor.Owner}}}
	for i, member := range roster.Members {
		_, ready, _, err := readSnajpagentCommandMember(ctx, &controller, store, roster, successor,
			member, nil, a.receipt.Request.WholeFork, read)
		if err != nil || ready.Startup == nil || ready.WorkerRef != successor.Members[i].Worker ||
			ready.Worker != successor.Members[i].Ready {
			return zero, sessionlaunch.ErrHeld
		}
		grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: ready.WorkerRef, Owner: ready.Worker.Owner})
	}
	return grant, check(ctx)
}

func restoreSnajpagentReleasedColdGoalPolicy(ctx context.Context, a *snajpagentColdAdmission,
	source snajpagentColdSource, link sessionlaunch.ManagedColdResumeLink, successor sessionlaunch.LeadCustody,
	check, allowGoalPolicy func(context.Context) error,
) error {
	worker := successor.Spec.Worker
	if !worker.GoalPolicyV1 || !snajpagentFixedGatewayFallback(worker, a.receipt) ||
		!matchesSnajpagentLeadCommitment(successor, a.receipt) || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	_, prior, err := a.openSource(ctx, link)
	if err != nil {
		return err
	}
	selected, err := releasedColdSeat(ctx, a, source, prior, "lead", check)
	if err != nil {
		return err
	}
	ref, err := successor.Binding.Resolve("lead")
	if err != nil {
		return err
	}
	admission, err := projectSnajpagentReleasedInterval(ref, selected, worker.ConfigDigest)
	if err != nil {
		return err
	}
	old := source.Source.Cut.Lead.Journal
	pin, err := ownerlaunch.PinJournal(ctx, old.Dotdir, old.Executable, successor.Owner, successor.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer pin.Close()
	recovery := sessionview.ContextRecovery{Operation: admission.Operation, Predecessor: admission.Predecessor,
		ConfigSHA256: admission.ConfigSHA256, Role: "lead", Status: "held",
		Cut: sessionview.DirectWatermark(admission.Cut), Boundary: sessionview.DirectWatermark(admission.Boundary)}
	saved, checkPreference, err := snajpagentReleasedColdGoalPreference(ctx, a, successor.Owner.SessionID, allowGoalPolicy)
	if err != nil {
		return err
	}
	recheck := func(ctx context.Context) error {
		if check(ctx) != nil || checkPreference(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		state, err := pin.RecheckReleasedRecoveryState(ctx, old)
		if err != nil || state.ContextRecovery != recovery || state.Active ||
			state.Sequence != old.Sequence || state.End != old.End || state.SHA256 != old.SHA256 {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return ownerlaunch.ConnectView(ctx, old.Dotdir, old.Executable, successor.Owner, successor.Supervisor.ControlGroup)
	}
	return restoreSnajpagentHeldGoalPolicy(ctx, connect, recheck, recovery, saved.Enabled)
}

// Freeze the saved choice under the caller's runtime exclusion. A Ready
// retry and the eventual Room publication must see the same preference.
func snajpagentReleasedColdGoalPreference(ctx context.Context, a *snajpagentColdAdmission,
	nativeID string, allowGoalPolicy func(context.Context) error,
) (userstate.GoalPolicy, func(context.Context) error, error) {
	store := userstate.GoalPolicyStore{Root: a.scope.UserStateRoot, Workspace: a.scope.Workspace}
	preference := snajpagentGoalPreference(a.receipt, nativeID)
	saved, err := store.Load(preference)
	if err != nil || saved.Pending || saved.Schema == 0 && a.receipt.Request.AutomaticGoal ||
		saved.Enabled && (allowGoalPolicy == nil || allowGoalPolicy(ctx) != nil) || ctx.Err() != nil {
		return userstate.GoalPolicy{}, nil, sessionlaunch.ErrHeld
	}
	recheck := func(ctx context.Context) error {
		current, err := store.Load(preference)
		if err != nil || current != saved || saved.Enabled && allowGoalPolicy(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return saved, recheck, nil
}

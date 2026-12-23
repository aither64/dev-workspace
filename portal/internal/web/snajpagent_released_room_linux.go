package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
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

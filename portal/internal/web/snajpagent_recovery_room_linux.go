package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// The caller holds the exact Team, creation and runtime fences and proves
// retirement through check. An original enabled or crossed closing grant
// has no path into this recovery.
func revokeSnajpagentRecoveryRoom(ctx context.Context, store *teamruntime.Store, roster teamruntime.SnajpagentRoster,
	closing teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	if roster.RoomIRC == nil || closing.State != "closing" || check == nil ||
		!recoveryRoomSeatsMatchRoster(roster, closing) || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	revoked := closing
	revoked.State = "revoked"
	if reflect.DeepEqual(*roster.RoomIRC, revoked) {
		return roster, ctx.Err()
	}
	if !reflect.DeepEqual(*roster.RoomIRC, closing) {
		return zero, sessionlaunch.ErrHeld
	}
	return store.WriteSnajpagentIRCRoom(ctx, roster, revoked, check)
}

// A successor may prepare Room streams under the held native policy and
// continuing administrative exclusion. Publishing the grant and Room RUN
// leave that exclusion in force through the independent release proof.
func publishSnajpagentRecoveryRoom(ctx context.Context, roster teamruntime.SnajpagentRoster,
	revoked, next teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
	writeInitial func(context.Context, teamruntime.SnajpagentRoster, teamruntime.SnajpagentIRCRoom, func(context.Context) error) (teamruntime.SnajpagentRoster, error),
) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	if roster.RoomIRC == nil || revoked.State != "revoked" || next.State != "enabled" ||
		next.Generation == revoked.Generation || next.SupervisorSHA256 == revoked.SupervisorSHA256 ||
		next.Endpoint != revoked.Endpoint || next.RosterRevision != revoked.RosterRevision ||
		!recoveryRoomSeatsMatchRoster(roster, revoked) || !recoveryRoomSeatsMatchRoster(roster, next) ||
		writeInitial == nil || check == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	for i, owner := range next.Owners {
		prior := revoked.Owners[i]
		if owner.Address != prior.Address || owner.Session != prior.Session ||
			owner.Instance == prior.Instance || owner.WorkerSHA256 == prior.WorkerSHA256 {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if !reflect.DeepEqual(*roster.RoomIRC, revoked) {
		return zero, sessionlaunch.ErrHeld
	}
	return writeInitial(ctx, roster, next, check)
}

func recoveryRoomSeatsMatchRoster(roster teamruntime.SnajpagentRoster, room teamruntime.SnajpagentIRCRoom) bool {
	if !sessionlaunch.ValidRecoveryMemberCount(len(roster.Members)) || len(room.Owners) != len(roster.Members)+1 ||
		room.Owners[0].Address != "lead" || room.RosterRevision != roster.Revision {
		return false
	}
	for i, m := range roster.Members {
		owner := room.Owners[i+1]
		if m.Ready == nil || owner.Address != m.Selection.Address || owner.Session != m.Ready.SessionID {
			return false
		}
	}
	return true
}

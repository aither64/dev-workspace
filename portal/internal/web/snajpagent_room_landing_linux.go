//go:build linux

package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentRoomLandingEpoch struct {
	Epoch              uint64
	Generation         string
	PreviousGeneration string
	Phase              string
}

// admittedSnajpagentRoomLandingEpoch supplies only Room truth for an already
// admitted landing. The caller retains independent general continuity and
// supplies both full Status and fresh signed access under the same scope.
// A desire or an enabled roster can only yield "joining" on its own.
func admittedSnajpagentRoomLandingEpoch(ctx context.Context, roster teamruntime.SnajpagentRoster, host supervisor.Observation,
	roomProof func(context.Context, supervisor.IRCWireRequest) (supervisor.IRCWireReply, error),
) (snajpagentRoomLandingEpoch, error) {
	room := roster.RoomIRC
	if room == nil || room.Recovery == nil || roster.Validate() != nil {
		return snajpagentRoomLandingEpoch{}, teamruntime.ErrSnajpagentTeamHeld
	}
	epoch := supervisor.IRCRoomRecoveryEpoch{Generation: room.Generation, Epoch: room.Recovery.Epoch}
	if !matchesSnajpagentRoomEpoch(roster, host, epoch) {
		return snajpagentRoomLandingEpoch{}, teamruntime.ErrSnajpagentTeamHeld
	}
	result := snajpagentRoomLandingEpoch{Epoch: epoch.Epoch, Generation: epoch.Generation,
		PreviousGeneration: room.Recovery.PreviousGeneration, Phase: room.State}
	switch {
	case room.Recovery.Desired == teamruntime.SnajpagentRoomWithdrawn:
		result.Phase = "withdrawn"
	case room.State == "enabled":
		result.Phase = "joining"
		if roomProof != nil {
			request := supervisor.IRCWireRequest{Version: 2, Host: host.WorkerHost(), Operation: supervisor.IRCRoomStatus,
				Generation: epoch.Generation}
			reply, err := roomProof(ctx, request)
			if err == nil && reply.Request == request && reply.Outcome == "running" {
				result.Phase = "ready"
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return snajpagentRoomLandingEpoch{}, err
	}
	return result, nil
}

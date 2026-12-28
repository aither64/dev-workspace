package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// The canonical roster omits Recovery. Only accept its generation with
// the corresponding joined epoch or the exact ordinary derivation.
func snajpagentUpdateRoomBinding(store *teamruntime.Store, roster teamruntime.SnajpagentRoster) (teamruntime.SnajpagentRoster, error) {
	current, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
	if err != nil || current.RoomIRC == nil {
		return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
	}
	room := *current.RoomIRC
	if room.Recovery != nil {
		if !releasedRoomDesired(current.RootCreationID, room) {
			return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
		}
	} else if room.Generation != snajpagentLegacyRoomGeneration(current.RootCreationID, room.SupervisorSHA256) {
		return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
	}
	canonical := current
	room.Recovery = nil
	canonical.RoomIRC = &room
	if !reflect.DeepEqual(canonical, roster) {
		return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
	}
	return current, nil
}

// A closing automatic Room is still owned by its recovery loop.
// Exclude it before offering a restart or allowing a drain or interrupt.
func checkSnajpagentRestartRoom(store *teamruntime.Store, roster teamruntime.SnajpagentRoster) error {
	current, err := snajpagentUpdateRoomBinding(store, roster)
	if err != nil {
		return err
	}
	room := current.RoomIRC
	if room.State == "enabled" || room.State == "closing" && room.Recovery == nil {
		return nil
	}
	return sessionlaunch.ErrHeld
}

func publishSnajpagentUpdateRoom(ctx context.Context, store *teamruntime.Store, roster *teamruntime.SnajpagentRoster,
	old, next teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
) error {
	current, err := snajpagentUpdateRoomBinding(store, *roster)
	if err != nil {
		return err
	}
	if current.RoomIRC.Recovery == nil {
		return publishSnajpagentColdRoom(ctx, store, roster, old, next, check)
	}
	old.Recovery = current.RoomIRC.Recovery
	steps, ok := releasedColdRoomRetirement(current.RootCreationID, old, *current.RoomIRC)
	if !ok {
		return sessionlaunch.ErrHeld
	}
	for _, step := range steps {
		current, err = store.WriteSnajpagentIRCRoomRecovery(ctx, current, step, check)
		if err != nil {
			return err
		}
		canonical := step
		canonical.Recovery = nil
		roster.RoomIRC = &canonical
	}
	published, err := store.ReplaceSnajpagentUpdateRoom(ctx, current, next, check)
	if err != nil {
		return err
	}
	*roster = published
	return check(ctx)
}

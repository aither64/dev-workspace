package teamruntime

import (
	"context"
	"math"
	"reflect"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
)

const (
	SnajpagentRoomDesired   = "joined"
	SnajpagentRoomWithdrawn = "withdrawn"
)

// SnajpagentIRCRoomRecovery records the desired Room independently of the
// current grant. Missing Recovery means the legacy, terminal-cut protocol.
type SnajpagentIRCRoomRecovery struct {
	Epoch              uint64 `json:"epoch"`
	Desired            string `json:"desired"`
	PreviousGeneration string `json:"previousGeneration,omitempty"`
}

func (g SnajpagentIRCRoom) validRecovery(creation string) bool {
	recovery := g.Recovery
	if recovery.Epoch == 0 || g.Generation != SnajpagentIRCRoomEpochGeneration(creation, g.SupervisorSHA256, recovery.Epoch) ||
		!(recovery.Desired == SnajpagentRoomDesired || recovery.Desired == SnajpagentRoomWithdrawn && g.State != "enabled") {
		return false
	}
	if recovery.Epoch == 1 {
		return recovery.PreviousGeneration == ""
	}
	return g.Generation != recovery.PreviousGeneration &&
		recovery.PreviousGeneration == SnajpagentIRCRoomEpochGeneration(creation, g.SupervisorSHA256, recovery.Epoch-1)
}

// SnajpagentIRCRoomEpochGeneration derives a generation from already admitted
// immutable creator and creation IDs. It grants no Room or cursor authority.
func SnajpagentIRCRoomEpochGeneration(creation, supervisor string, epoch uint64) string {
	return inputdelivery.Digest([]string{"full-team-irc-epoch-v1", creation, supervisor, strconv.FormatUint(epoch, 10)})[:32]
}

// NextSnajpagentIRCRoomEpoch derives the first opted-in grant or a successor
// from an exactly retired, still-desired grant. It confers no authority.
func NextSnajpagentIRCRoomEpoch(roster SnajpagentRoster, grant SnajpagentIRCRoom) (SnajpagentIRCRoom, error) {
	if roster.Validate() != nil || roster.IRC != nil || grant.State != "enabled" || grant.Recovery != nil ||
		!grant.valid(roster) {
		return SnajpagentIRCRoom{}, errSnajpagentRosterConflict
	}
	recovery := &SnajpagentIRCRoomRecovery{Epoch: 1, Desired: SnajpagentRoomDesired}
	if previous := roster.RoomIRC; previous != nil {
		if previous.State != "revoked" || previous.Recovery == nil ||
			previous.Recovery.Desired != SnajpagentRoomDesired || previous.Recovery.Epoch == math.MaxUint64 {
			return SnajpagentIRCRoom{}, errSnajpagentRosterConflict
		}
		want := *previous
		want.State, want.Generation, want.Recovery = grant.State, grant.Generation, nil
		if !reflect.DeepEqual(want, grant) {
			return SnajpagentIRCRoom{}, errSnajpagentRosterConflict
		}
		recovery.Epoch = previous.Recovery.Epoch + 1
		recovery.PreviousGeneration = previous.Generation
	}
	grant.Recovery = recovery
	grant.Generation = SnajpagentIRCRoomEpochGeneration(roster.RootCreationID, grant.SupervisorSHA256, recovery.Epoch)
	if !grant.valid(roster) {
		return SnajpagentIRCRoom{}, errSnajpagentRosterConflict
	}
	return grant, nil
}

// WriteInitialSnajpagentIRCRoomRecovery starts epoch one for a qualified
// launch. An explicit fresh successor may replace the exact revoked room;
// this is distinct from automatic same-creator recovery.
func (s *Store) WriteInitialSnajpagentIRCRoomRecovery(ctx context.Context, roster SnajpagentRoster, grant SnajpagentIRCRoom,
	check func(context.Context) error,
) (SnajpagentRoster, error) {
	if check == nil || roster.Workspace != s.workspace || roster.Validate() != nil ||
		roster.IRC != nil || grant.State != "enabled" || grant.Recovery != nil || !grant.valid(roster) {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	if previous := roster.RoomIRC; previous != nil && (previous.State != "revoked" ||
		previous.SupervisorSHA256 == grant.SupervisorSHA256 || previous.Endpoint != grant.Endpoint) {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	grant.Generation = SnajpagentIRCRoomEpochGeneration(roster.RootCreationID, grant.SupervisorSHA256, 1)
	grant.Recovery = &SnajpagentIRCRoomRecovery{Epoch: 1, Desired: SnajpagentRoomDesired}
	if !grant.valid(roster) {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	return s.compareSnajpagentIRCRoom(ctx, roster, grant, check)
}

// SnajpagentOrdinaryRoomGeneration binds a non-epoch Room to its creator.
func SnajpagentOrdinaryRoomGeneration(creation, host string) string {
	return inputdelivery.Digest([]string{"full-team-irc-v2", creation, host})[:32]
}

// ReplaceSnajpagentUpdateRoom hands a retired epoch to the detached
// Update supervisor. Its managed resume protocol uses an ordinary grant.
// The caller proves the stopped source and the successor's exact owners
// under Team exclusion. Keep both bindings until the roster commits.
func (s *Store) ReplaceSnajpagentUpdateRoom(ctx context.Context, roster SnajpagentRoster, next SnajpagentIRCRoom, check func(context.Context) error) (SnajpagentRoster, error) {
	old := roster.RoomIRC
	if check == nil || roster.Workspace != s.workspace || roster.Validate() != nil || roster.IRC != nil ||
		old == nil || old.State != "revoked" || old.Recovery == nil || old.Recovery.Desired != SnajpagentRoomDesired ||
		next.State != "enabled" || next.Recovery != nil || !next.valid(roster) || next.Endpoint != old.Endpoint ||
		next.SupervisorSHA256 == old.SupervisorSHA256 || next.Generation == old.Generation ||
		next.Generation != SnajpagentOrdinaryRoomGeneration(roster.RootCreationID, next.SupervisorSHA256) {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	for i, owner := range next.Owners {
		previous := old.Owners[i]
		if owner.Address != previous.Address || owner.Session != previous.Session ||
			owner.Instance == previous.Instance || owner.WorkerSHA256 == previous.WorkerSHA256 {
			return SnajpagentRoster{}, errSnajpagentRosterConflict
		}
	}
	return s.compareSnajpagentIRCRoom(ctx, roster, next, check)
}

// WriteSnajpagentIRCRoomRecovery is separate from ordinary replacement.
// Callers hold the Team operation lock. The verifier binds the negotiated
// launch for the initial grant, authenticated joint Release for retirement,
// and independent fresh Full admission and creator custody for a successor.
func (s *Store) WriteSnajpagentIRCRoomRecovery(ctx context.Context, roster SnajpagentRoster, next SnajpagentIRCRoom, check func(context.Context) error) (SnajpagentRoster, error) {
	if check == nil || roster.Workspace != s.workspace || roster.Validate() != nil || roster.IRC != nil ||
		next.Recovery == nil || !next.valid(roster) || !validSnajpagentRoomRecoveryChange(roster, next) {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	return s.compareSnajpagentIRCRoom(ctx, roster, next, check)
}

func validSnajpagentRoomRecoveryChange(roster SnajpagentRoster, next SnajpagentIRCRoom) bool {
	previous := roster.RoomIRC
	if next.State == "enabled" {
		grant := next
		grant.Recovery = nil
		want, err := NextSnajpagentIRCRoomEpoch(roster, grant)
		return err == nil && reflect.DeepEqual(want, next)
	}
	if previous == nil || previous.Recovery == nil {
		return false
	}
	withdraw := previous.Recovery.Desired == SnajpagentRoomDesired && next.Recovery.Desired == SnajpagentRoomWithdrawn
	if withdraw {
		// Desire is visible as soon as the private slots are synced.
		// First commit closing, then withdraw that same closed epoch.
		if previous.State == "enabled" || next.State != previous.State {
			return false
		}
	} else if !(previous.State == "enabled" && next.State == "closing" ||
		previous.State == "closing" && next.State == "revoked") {
		return false
	}
	want, recovery := *previous, *previous.Recovery
	want.State, want.Recovery = next.State, &recovery
	if withdraw {
		recovery.Desired = SnajpagentRoomWithdrawn
	}
	return reflect.DeepEqual(want, next)
}

package teamruntime

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"golang.org/x/sys/unix"
)

// SnajpagentIRCRoom is the durable authority for a Full Team's single room.
// Live membership, descriptors and release acknowledgments belong to the exact
// supervisor. A saved room alone supplies no live admission.
type SnajpagentIRCRoom struct {
	Generation       string                     `json:"generation"`
	State            string                     `json:"state"`
	Endpoint         string                     `json:"endpoint"`
	RosterRevision   uint64                     `json:"rosterRevision"`
	SupervisorSHA256 string                     `json:"supervisorSha256"`
	Owners           []SnajpagentIRCRoomOwner   `json:"owners"`
	Recovery         *SnajpagentIRCRoomRecovery `json:"-"` // aware projection only
}

type SnajpagentIRCRoomOwner struct {
	Address      string `json:"address"`
	WorkerSHA256 string `json:"workerSha256"`
	Session      string `json:"session"`
	Instance     string `json:"instance"`
}

func (g SnajpagentIRCRoom) valid(r SnajpagentRoster) bool {
	// While the final Add is starting, only the previously ready prefix
	// owns the room. Ready publishes the new owner with the binding change.
	count, revision := len(r.Members), r.Revision
	if count > 0 && r.Members[count-1].Ready == nil {
		last := r.Members[count-1]
		if g.State != "enabled" || last.HostContextSHA256 == "" || last.PriorRosterRevision+1 != revision {
			return false
		}
		count--
		revision--
	}
	if !messageIDPattern.MatchString(g.Generation) || !strings.HasPrefix(g.Endpoint, "team/") ||
		!snajpagentNativeID.MatchString(strings.TrimPrefix(g.Endpoint, "team/")) || !digestPattern.MatchString(g.SupervisorSHA256) ||
		(g.State != "enabled" && g.State != "closing" && g.State != "revoked") ||
		g.RosterRevision != revision || len(g.Owners) != count+1 || len(g.Owners) < 2 || g.Owners[0].Address != "lead" {
		return false
	}
	sessions := make(map[string]bool, len(g.Owners))
	instances := make(map[string]bool, len(g.Owners))
	for i, owner := range g.Owners {
		if !digestPattern.MatchString(owner.WorkerSHA256) || !snajpagentNativeID.MatchString(owner.Session) ||
			!snajpagentNativeID.MatchString(owner.Instance) || sessions[owner.Session] || instances[owner.Instance] {
			return false
		}
		sessions[owner.Session], instances[owner.Instance] = true, true
		if i > 0 {
			member := r.Members[i-1]
			if member.Ready == nil || owner.Address != member.Selection.Address || owner.Session != member.Ready.SessionID {
				return false
			}
			if g.Recovery != nil && member.Ready.Startup == nil {
				return false
			}
		}
	}
	return g.Recovery == nil || g.validRecovery(r.RootCreationID)
}

// WriteSnajpagentIRCRoom changes authority under the same CAS as legacy Team
// IRC. Callers hold the appropriate operation guards and independently check
// actual owners. A revoked room can be succeeded by a new supervisor only.
func (s *Store) WriteSnajpagentIRCRoom(ctx context.Context, roster SnajpagentRoster, next SnajpagentIRCRoom, check func(context.Context) error) (SnajpagentRoster, error) {
	var zero SnajpagentRoster
	if check == nil || roster.Workspace != s.workspace || roster.Validate() != nil || roster.IRC != nil ||
		next.Recovery != nil || !next.valid(roster) {
		return zero, errSnajpagentRosterConflict
	}
	previous := roster.RoomIRC
	if previous != nil && previous.Recovery != nil {
		return zero, errSnajpagentRosterConflict
	}
	if previous == nil || previous.State == "revoked" {
		if next.State != "enabled" || previous != nil && (next.Generation == previous.Generation ||
			next.SupervisorSHA256 == previous.SupervisorSHA256 || next.Endpoint != previous.Endpoint) {
			return zero, errSnajpagentRosterConflict
		}
	} else {
		prior := *previous
		if !(prior.State == "enabled" && next.State == "closing" || prior.State == "closing" && next.State == "revoked") {
			return zero, errSnajpagentRosterConflict
		}
		prior.State = next.State
		if !reflect.DeepEqual(prior, next) {
			return zero, errSnajpagentRosterConflict
		}
	}
	return s.compareSnajpagentIRCRoom(ctx, roster, next, check)
}

func (s *Store) compareSnajpagentIRCRoom(ctx context.Context, roster SnajpagentRoster, next SnajpagentIRCRoom, check func(context.Context) error) (SnajpagentRoster, error) {
	var zero SnajpagentRoster
	if err := check(ctx); err != nil {
		return zero, err
	}
	release, err := lockTeamFile(ctx, s.lockPath(roster.Slug), unix.LOCK_EX)
	if err != nil {
		return zero, err
	}
	defer release()
	// The aware projection protects capable grants even when an ordinary
	// caller supplies the canonical roster instead.
	current, err := s.LoadSnajpagentRoomRecovery(roster.Slug)
	if err != nil || !reflect.DeepEqual(current, roster) {
		return zero, errors.Join(err, errSnajpagentRosterConflict)
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	before := roster
	roster.RoomIRC = &next
	if next.Recovery != nil || before.RoomIRC != nil && before.RoomIRC.Recovery != nil {
		if err := s.stageSnajpagentRoomRecovery(before, roster); err != nil {
			return zero, err
		}
	} else if err := s.checkSnajpagentRoomLegacyWrite(before, roster); err != nil {
		return zero, err
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	if err := monitoroperation.WritePiRecord(s.path(roster.Slug), roster, maxRosterBytes); err != nil {
		return zero, err
	}
	return roster, nil
}

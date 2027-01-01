package teamruntime

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

const maxSnajpagentRoomBindingBytes = 2048

// The canonical roster is the commit selector. Two bounded slots let the
// committed roster keep selecting its old binding if publication stops
// between syncing the private record and committing the canonical roster.
type snajpagentRoomBindings struct {
	Schema   int                   `json:"schema"`
	Prior    snajpagentRoomBinding `json:"prior"`
	Prepared snajpagentRoomBinding `json:"prepared"`
}

type snajpagentRoomBinding struct {
	RosterSHA256 string                     `json:"rosterSha256"`
	Generation   string                     `json:"generation,omitempty"`
	Epoch        *SnajpagentIRCRoomRecovery `json:"epoch,omitempty"`
}

func snajpagentRoomBindingFor(roster SnajpagentRoster) snajpagentRoomBinding {
	var binding snajpagentRoomBinding
	if room := roster.RoomIRC; room != nil {
		binding.Generation, binding.Epoch = room.Generation, room.Recovery
		// The phase remains canonical. A legacy lifecycle coordinator can
		// advance that phase without replacing the creator or generation.
		immutable := *room
		immutable.State = ""
		roster.RoomIRC = &immutable
	}
	binding.RosterSHA256 = inputdelivery.Digest(roster)
	return binding
}

func (s *Store) snajpagentRoomBindingPath(roster SnajpagentRoster) string {
	return filepath.Join(userstate.WorkspaceDirectory(s.stateRoot, "snajpagent-room-recovery", s.workspace), roster.Slug+"."+roster.RootCreationID+".json")
}

func (s *Store) readSnajpagentRoomBindings(roster SnajpagentRoster) (snajpagentRoomBindings, error) {
	var record snajpagentRoomBindings
	if err := monitoroperation.ReadPiRecord(s.snajpagentRoomBindingPath(roster), &record, maxSnajpagentRoomBindingBytes); err != nil {
		return record, err
	}
	if !record.valid() {
		return record, errSnajpagentRosterConflict
	}
	return record, nil
}

func (r snajpagentRoomBindings) valid() bool {
	prior, prepared := r.Prior, r.Prepared
	if r.Schema != 1 || !prior.valid() || !prepared.valid() {
		return false
	}
	if prior.Generation == prepared.Generation && prior.Generation != "" {
		// An append changes the roster hash while keeping the same
		// room and epoch. The roster CAS verifies the exact prior prefix.
		if reflect.DeepEqual(prior.Epoch, prepared.Epoch) {
			return true
		}
		return prior.RosterSHA256 == prepared.RosterSHA256 && prior.Epoch != nil && prepared.Epoch != nil &&
			prior.Epoch.Epoch == prepared.Epoch.Epoch &&
			prior.Epoch.PreviousGeneration == prepared.Epoch.PreviousGeneration &&
			prior.Epoch.Desired == SnajpagentRoomDesired && prepared.Epoch.Desired == SnajpagentRoomWithdrawn
	}
	if prior.RosterSHA256 == prepared.RosterSHA256 && prior.Generation != prepared.Generation {
		return false
	}
	return prepared.Epoch == nil || prepared.Epoch.Epoch == 1 ||
		prior.Epoch != nil && prior.Epoch.Epoch == prepared.Epoch.Epoch-1 &&
			prior.Epoch.Desired == SnajpagentRoomDesired && prior.Generation == prepared.Epoch.PreviousGeneration
}

func (b snajpagentRoomBinding) valid() bool {
	if !digestPattern.MatchString(b.RosterSHA256) ||
		b.Generation != "" && !messageIDPattern.MatchString(b.Generation) {
		return false
	}
	if b.Epoch == nil {
		return true
	}
	return b.Generation != "" && b.Epoch.Epoch != 0 &&
		(b.Epoch.Desired == SnajpagentRoomDesired || b.Epoch.Desired == SnajpagentRoomWithdrawn) &&
		(b.Epoch.Epoch == 1 && b.Epoch.PreviousGeneration == "" ||
			b.Epoch.Epoch > 1 && messageIDPattern.MatchString(b.Epoch.PreviousGeneration))
}

func (s *Store) projectSnajpagentRoomRecovery(roster SnajpagentRoster) (SnajpagentRoster, error) {
	record, err := s.readSnajpagentRoomBindings(roster)
	if errors.Is(err, os.ErrNotExist) {
		return roster, nil
	}
	if err != nil {
		return SnajpagentRoster{}, err
	}
	canonical := snajpagentRoomBindingFor(roster)
	for _, binding := range []snajpagentRoomBinding{record.Prepared, record.Prior} {
		if binding.RosterSHA256 != canonical.RosterSHA256 || binding.Generation != canonical.Generation {
			continue
		}
		if binding.Epoch != nil {
			room := *roster.RoomIRC
			room.Recovery = binding.Epoch
			roster.RoomIRC = &room
		}
		if err := roster.Validate(); err != nil {
			return SnajpagentRoster{}, err
		}
		return roster, nil
	}
	return SnajpagentRoster{}, errSnajpagentRosterConflict
}

func (s *Store) stageSnajpagentRoomRecovery(before, next SnajpagentRoster) error {
	prior, prepared := snajpagentRoomBindingFor(before), snajpagentRoomBindingFor(next)
	return s.writeSnajpagentRoomBindings(before, snajpagentRoomBindings{Schema: 1, Prior: prior, Prepared: prepared})
}

func (s *Store) checkSnajpagentRoomLegacyWrite(before, next SnajpagentRoster) error {
	_, err := s.readSnajpagentRoomBindings(before)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Ordinary lifecycle still uses its existing canonical format. Keep any
	// unpublished initial candidate fenced rather than carrying it forward.
	return s.writeSnajpagentRoomBindings(before, snajpagentRoomBindings{
		Schema: 1, Prior: snajpagentRoomBindingFor(before), Prepared: snajpagentRoomBindingFor(next),
	})
}

func (s *Store) writeSnajpagentRoomBindings(roster SnajpagentRoster, record snajpagentRoomBindings) error {
	path := s.snajpagentRoomBindingPath(roster)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := monitoroperation.WritePiRecord(path, record, maxSnajpagentRoomBindingBytes); err != nil {
		return err
	}
	// The atomic writer syncs the file and leaf directory. Sync both parent
	// entries as well before the first canonical grant can select the file.
	for _, parent := range []string{filepath.Dir(dir), s.stateRoot} {
		fd, err := os.Open(parent)
		if err != nil {
			return err
		}
		if err := errors.Join(fd.Sync(), fd.Close()); err != nil {
			return err
		}
	}
	return nil
}

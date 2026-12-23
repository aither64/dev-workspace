package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type creationOccupancy uint8

const (
	creationHeld creationOccupancy = iota
	creationFree
	creationSameReservation
	creationOccupied
)

type creationOccupancyResult struct {
	State    creationOccupancy
	Epoch    string
	Reserved bool
	// Legacy replay and retirement remain the ordinary writer's decision.
	OrdinaryReceipt *creationReceipt
	ManagedReceipt  *snajpagentCreationReceipt
}

type creationOccupancyHold string

func (reason creationOccupancyHold) Error() string {
	return "creation destination held (" + string(reason) + ")"
}

const (
	creationScopeHeld     creationOccupancyHold = "scope"
	creationAdmissionHeld creationOccupancyHold = "admission"
	creationFilesHeld     creationOccupancyHold = "files"
	creationIdentityHeld  creationOccupancyHold = "identity"
)

// readCreationOccupancy observes one exact destination. The caller retains
// transition and destination ownership through use, and admit passively checks
// current generation and registration. expected, if present, is the frozen
// reservation for this slug. Any error holds the destination and request.
func (s *Server) readCreationOccupancy(ctx context.Context, slug string, expected *sessionPreparation, admit func(context.Context, string) error) (creationOccupancyResult, error) {
	return s.readCreationOccupancyFrom(ctx, slug, expected, admit, nil)
}

// Naming can reuse one preliminary active-directory scan. That observation
// can skip a positive collision. Only a fresh locked read admits publication.
func (s *Server) readCreationOccupancyFrom(ctx context.Context, slug string, expected *sessionPreparation, admit func(context.Context, string) error, records map[string]sessionPreparation) (creationOccupancyResult, error) {
	var zero creationOccupancyResult
	// Retained ordinary receipts can have an undated legacy slug. New names
	// and managed reservations have already passed their destination validators.
	if !session.ValidSlug(slug) || s.operationStore == nil ||
		s.operationStore.workspace != s.config.Workspace ||
		!filepath.IsAbs(s.config.Workspace) || filepath.Clean(s.config.Workspace) != s.config.Workspace ||
		!filepath.IsAbs(s.config.AuthorityDir) || filepath.Clean(s.config.AuthorityDir) != s.config.AuthorityDir ||
		!filepath.IsAbs(s.config.UserStateRoot) || filepath.Clean(s.config.UserStateRoot) != s.config.UserStateRoot {
		return zero, creationScopeHeld
	}
	if expected != nil && (expected.Slug != slug || expected.State == "terminal" ||
		validatePreparation(*expected, s.config.Workspace) != nil) {
		return zero, creationIdentityHeld
	}
	check := func() (string, error) {
		if admit == nil || ctx.Err() != nil || admit(ctx, slug) != nil || ctx.Err() != nil {
			return "", creationAdmissionHeld
		}
		if pending, err := session.PendingLifecycle(s.config.Workspace, slug); err != nil || pending != "" {
			return "", creationFilesHeld
		}
		if err := session.RequireNoPendingRemoval(s.config.Workspace, slug, s.config.UserStateRoot); err != nil {
			return "", creationFilesHeld
		}
		epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
		if err != nil {
			return "", creationFilesHeld
		}
		if expected != nil && expected.Epoch != epoch {
			return "", creationIdentityHeld
		}
		return epoch, nil
	}
	epoch, err := check()
	if err != nil {
		return zero, err
	}
	result, err := s.inspectCreationFiles(ctx, slug, epoch, expected, records)
	if err != nil {
		return zero, err
	}
	if current, err := check(); err != nil || current != epoch {
		if err != nil {
			return zero, err
		}
		return zero, creationIdentityHeld
	}
	result.Epoch = epoch
	return result, nil
}

func (s *Server) inspectCreationFiles(ctx context.Context, slug, epoch string, expected *sessionPreparation, records map[string]sessionPreparation) (creationOccupancyResult, error) {
	var zero creationOccupancyResult
	preparation, err := s.readCreationReservation(ctx, slug, expected, records)
	if err != nil {
		return zero, err
	}
	if preparation != nil && preparation.Epoch != epoch {
		return zero, creationIdentityHeld
	}
	receipt, err := s.readCreationSlot(slug)
	if err != nil {
		return zero, err
	}
	if receipt.epoch() != "" && receipt.epoch() != epoch {
		return zero, creationIdentityHeld
	}
	if preparation != nil {
		if receipt.present() && !receipt.matches(*preparation) ||
			!receipt.present() && preparation.State == "handed_off" {
			return zero, creationIdentityHeld
		}
	}
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	binding, err := store.LoadRetained(slug)
	bound := err == nil
	if err != nil && !errors.Is(err, agentbackend.ErrNotBound) {
		return zero, creationFilesHeld
	}
	if bound && (receipt.present() && !receipt.matchesBinding(binding) || !receipt.present() && preparation != nil) {
		return zero, creationIdentityHeld
	}
	other, err := s.remainingCreationOccupancy(slug, epoch, receipt, binding)
	if err != nil {
		return zero, err
	}
	if expected != nil && preparation != nil && preparation.RequestID == expected.RequestID {
		if other {
			// This reader does not establish that later destination artifacts
			// belong to the same creation. Leave that to the retained owner.
			return zero, creationIdentityHeld
		}
		return creationOccupancyResult{State: creationSameReservation, Reserved: true, OrdinaryReceipt: receipt.ordinary, ManagedReceipt: receipt.managed}, nil
	}
	if preparation != nil || receipt.present() || bound || other {
		return creationOccupancyResult{State: creationOccupied, Reserved: preparation != nil, OrdinaryReceipt: receipt.ordinary, ManagedReceipt: receipt.managed}, nil
	}
	return creationOccupancyResult{State: creationFree}, nil
}

func (s *Server) scanCreationReservations(ctx context.Context) (map[string]sessionPreparation, error) {
	if err := privatePreparationDirectory(s.operationStore.directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, creationFilesHeld
	}
	records, err := readPreparationDirectories(ctx, s.operationStore.directory, s.config.Workspace, []bool{false})
	if err != nil {
		return nil, creationFilesHeld
	}
	return records, nil
}

func (s *Server) readCreationReservation(ctx context.Context, slug string, expected *sessionPreparation, records map[string]sessionPreparation) (*sessionPreparation, error) {
	if records == nil {
		var err error
		records, err = s.scanCreationReservations(ctx)
		if err != nil {
			return nil, err
		}
	}
	if expected != nil {
		// Compact mappings own the UUID and never reserve a destination. An
		// expected active owner cannot attach to or replace such a mapping.
		if current, ok := records[expected.RequestID]; ok {
			if current.State == "terminal" || !sameCreationReservation(current, *expected) {
				return nil, creationIdentityHeld
			}
		}
		directory := s.preparationDirectory(true)
		if err := privatePreparationDirectory(directory); err == nil {
			if _, err := os.Lstat(s.preparationPath(expected.RequestID, true)); err == nil {
				return nil, creationIdentityHeld
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, creationFilesHeld
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, creationFilesHeld
		}
	}
	var selected *sessionPreparation
	for _, record := range records {
		if record.State == "terminal" || record.Slug != slug {
			continue
		}
		if selected != nil {
			return nil, creationIdentityHeld
		}
		selected = &record
	}
	return selected, nil
}

func sameCreationReservation(left, right sessionPreparation) bool {
	return left.Schema == right.Schema && left.InputVersion == right.InputVersion &&
		left.Workspace == right.Workspace && left.Slug == right.Slug && left.RequestID == right.RequestID &&
		left.ReceiptID == right.ReceiptID && left.Epoch == right.Epoch &&
		left.InputDigest == right.InputDigest && left.SnapshotDigest == right.SnapshotDigest &&
		reflect.DeepEqual(left.Managed, right.Managed) && (left.Managed == nil || left.StartedAt == right.StartedAt)
}

type creationSlot struct {
	ordinary *creationReceipt
	managed  *snajpagentCreationReceipt
	raw      []byte
}

func (slot creationSlot) present() bool {
	return slot.ordinary != nil || slot.managed != nil
}

func (slot creationSlot) epoch() string {
	if slot.ordinary != nil {
		return slot.ordinary.DeletionHistorySHA256
	}
	if slot.managed != nil {
		return slot.managed.DeletionHistorySHA256
	}
	return ""
}

func (slot creationSlot) matches(record sessionPreparation) bool {
	if record.managedNew() {
		if slot.managed == nil {
			return false
		}
		want, err := record.managedReceipt().encode()
		return err == nil && bytes.Equal(want, slot.raw)
	}
	return slot.ordinary != nil && preparationReceiptMatches(record, *slot.ordinary)
}

func (slot creationSlot) matchesBinding(binding session.BackendBinding) bool {
	if receipt := slot.managed; receipt != nil {
		identity := receipt.Snajpagent
		if binding.Backend != snajpagentNewBackend || binding.CreationReceiptID != receipt.ReceiptID ||
			binding.BackendContract != identity.BackendContract || binding.SessionIncarnation != identity.SessionIncarnation ||
			len(binding.Conversations) == 0 || binding.Conversations[0].Address != "lead" ||
			binding.Conversations[0].Incarnation != identity.LeadIncarnation {
			return false
		}
		if len(binding.Conversations) == 1 {
			return true
		}
		// Occupancy can recognize the ordered Full startup prefix. Action
		// admission still reopens the original lead and exact Team proof.
		team, members := receipt.Request.Team, binding.Conversations[1:]
		if team == nil || binding.State != "ready" || len(members) > len(team.Preset.Members) {
			return false
		}
		for i, member := range members {
			if member.Address != team.Preset.Members[i].Address {
				return false
			}
		}
		return true
	}
	receipt := slot.ordinary
	if receipt == nil || receipt.Pi == nil || binding.Backend != agentbackend.Pi ||
		binding.CreationReceiptID != receipt.ReceiptID ||
		binding.BackendContract != receipt.Pi.BackendContract || binding.SessionIncarnation != receipt.Pi.SessionIncarnation {
		return false
	}
	// Later Pi roster additions can leave the original members in place.
	for _, original := range receipt.Pi.Conversations {
		matched := false
		for _, current := range binding.Conversations {
			if current.Address == original.Address && current.Incarnation == original.Incarnation {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (s *Server) readCreationSlot(slug string) (creationSlot, error) {
	var zero creationSlot
	if err := privatePreparationDirectory(s.creationDirectory()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return zero, nil
		}
		return zero, creationFilesHeld
	}
	data, err := readCreationOccupancyFile(s.creationPath(slug), maxCreationReceiptBytes)
	if errors.Is(err, os.ErrNotExist) {
		return zero, nil
	}
	if err != nil {
		return zero, creationFilesHeld
	}
	var raw map[string]json.RawMessage
	if err := decodeCreationJSON(data, &raw); err != nil {
		return zero, creationFilesHeld
	}
	var schema int
	if json.Unmarshal(raw["schema"], &schema) != nil {
		return zero, creationFilesHeld
	}
	if schema == snajpagentNewReceiptSchema || schema == snajpagentForkReceiptSchema || schema == snajpagentPlanReceiptSchema ||
		schema == snajpagentTeamNewReceiptSchema || schema == snajpagentWholeForkReceiptSchema {
		receipt, err := decodeSnajpagentCreationReceipt(data, s.config.WorkspaceName, s.config.Workspace, slug)
		if err != nil {
			return zero, creationFilesHeld
		}
		return creationSlot{managed: &receipt, raw: data}, nil
	}
	var receipt creationReceipt
	if validateCreationReceiptShape(raw) != nil || decodeCreationJSON(data, &receipt) != nil ||
		validateOrdinaryCreationReceipt(receipt, s.config.Workspace, slug) != nil {
		return zero, creationFilesHeld
	}
	return creationSlot{ordinary: &receipt}, nil
}

func readCreationOccupancyFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || info.Size() < 1 || info.Size() > limit {
		return nil, creationFilesHeld
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) == 0 || int64(len(data)) > limit || !utf8.Valid(data) {
		return nil, creationFilesHeld
	}
	return data, nil
}

func (s *Server) remainingCreationOccupancy(slug, epoch string, receipt creationSlot, binding session.BackendBinding) (bool, error) {
	workspace := s.config.Workspace
	occupied := false
	for _, root := range []string{"work", "archive", "worktrees"} {
		info, err := os.Lstat(filepath.Join(workspace, root, slug))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false, creationFilesHeld
		}
		occupied = true
	}
	// Start and fork journals require their own recovery. A pathname alone
	// cannot establish a safely skippable collision.
	for _, path := range []string{
		filepath.Join(workspace, "worktrees", ".locks", slug+".start.json"),
		filepath.Join(workspace, "worktrees", ".locks", slug+".fork.json"),
		filepath.Join(s.config.AuthorityDir, slug+".start.json"),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false, creationFilesHeld
		}
	}
	journalPath := filepath.Join(workspace, "worktrees", ".locks", slug+".creation.json")
	if data, err := readCreationOccupancyFile(journalPath, agentteams.MaxCreationJournalBytes); err == nil {
		journal, err := agentteams.DecodeCreationJournal(data, slug)
		if err != nil {
			return false, creationFilesHeld
		}
		if !creationJournalMatchesScope(journal, workspace, epoch, receipt, binding) {
			return false, creationIdentityHeld
		}
		occupied = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, creationFilesHeld
	}
	if info, err := os.Lstat(filepath.Join(s.config.AuthorityDir, slug+".json")); err == nil {
		if !info.Mode().IsRegular() {
			return false, creationFilesHeld
		}
		if _, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, slug, workspace); err != nil {
			return false, creationFilesHeld
		}
		occupied = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, creationFilesHeld
	}
	rosterPath := filepath.Join(userstate.WorkspaceDirectory(s.config.UserStateRoot, "codex-teams", workspace), slug+".json")
	if data, err := readCreationOccupancyFile(rosterPath, 256<<10); err == nil {
		if rejectDuplicateCreationJSONKeys(data) != nil {
			return false, creationFilesHeld
		}
		roster, err := teamruntime.DecodeRosterRecord(data)
		if err != nil || roster.Legacy != nil && (roster.Legacy.Workspace != workspace || roster.Legacy.Slug != slug) ||
			roster.Pi != nil && (roster.Pi.Workspace != workspace || roster.Pi.Slug != slug) {
			return false, creationFilesHeld
		}
		occupied = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, creationFilesHeld
	}
	return occupied, nil
}

func creationJournalMatchesScope(journal agentteams.CreationJournal, workspace, epoch string, receipt creationSlot, binding session.BackendBinding) bool {
	if journal.Pi == nil {
		return receipt.managed == nil && (receipt.ordinary == nil || receipt.ordinary.Pi == nil) && binding.Revision == 0
	}
	pi := journal.Pi
	if pi.Workspace != workspace || pi.DeletionHistorySHA256 != epoch || receipt.managed != nil {
		return false
	}
	if receipt.ordinary != nil {
		intent, err := receipt.ordinary.piIntent()
		if err != nil || !reflect.DeepEqual(intent, pi.PiCreationIntent) {
			return false
		}
	}
	return binding.Revision == 0 || (binding.Backend == pi.Backend && binding.BackendContract == pi.BackendContract &&
		binding.SessionIncarnation == pi.SessionIncarnation && binding.CreationReceiptID == pi.ReceiptID)
}

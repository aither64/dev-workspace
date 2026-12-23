//go:build linux

package sessionlifecycle

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

const (
	archiveDrainSchema = 6
	archiveDrainLimit  = 64 << 10
)

// ArchiveRequest selects the existing explicit archive operation and its
// trusted accepted creation receipt.
type ArchiveRequest struct {
	OperationID string
	Mode        string
	Creation    sessionlaunch.CreationRef
}

// ArchiveOwnership comes from the lifecycle owner under transition SH,
// generation verification, creation EX, and session EX. Current must be
// established independently of a historical host stop receipt.
type ArchiveOwnership struct {
	Binding       session.BackendBinding
	Current       hostcontroller.InvocationRef
	AdmitLeadRead sessionlaunch.ReadAdmission
}

// ArchiveAdmission rechecks the explicit operation, coordination fence,
// retained binding, and current original invocation. It must refuse pending
// transfer and conflicting private recovery. The caller holds its existing
// ownership locks through both journal writes and the host call.
type ArchiveAdmission func(context.Context, ArchiveRequest) (ArchiveOwnership, error)

type LeadCustodyReader interface {
	OpenLead(context.Context, sessionlaunch.CreationRef, session.BackendBinding, sessionlaunch.ReadAdmission) (sessionlaunch.LeadCustody, error)
}

type archiveDrainJournal struct {
	Schema      int         `json:"schema"`
	Workspace   string      `json:"workspace"`
	Slug        string      `json:"slug"`
	OperationID string      `json:"operation_id"`
	Phase       string      `json:"phase"`
	Mode        string      `json:"mode"`
	Target      StopTarget  `json:"snajpagent_stop_target"`
	Drained     *StopTarget `json:"snajpagent_drained,omitempty"`
}

// DrainArchive is the internal prepared-phase checkpoint. It retains a host
// drain receipt while leaving stopped history, cleanup, and archive completion
// to the lifecycle owner.
func (c Controller) DrainArchive(ctx context.Context, request ArchiveRequest, admit ArchiveAdmission, lead LeadCustodyReader) (DrainProof, error) {
	return c.drainArchive(ctx, request, admit, lead, writeArchiveDrainJournal)
}

func (c Controller) drainArchive(ctx context.Context, request ArchiveRequest, admit ArchiveAdmission, lead LeadCustodyReader,
	persist func(string, archiveDrainJournal, bool) error,
) (DrainProof, error) {
	ref := request.Creation.Session
	if !filepath.IsAbs(ref.Workspace) || filepath.Clean(ref.Workspace) != ref.Workspace || ref.Workspace == "/" || !session.ValidSlug(ref.Slug) ||
		!validArchiveID(request.OperationID) || request.Mode != "archived" || c.Host == nil || admit == nil || lead == nil {
		return DrainProof{}, ErrHeld
	}
	if err := ctx.Err(); err != nil {
		return DrainProof{}, err
	}
	directory := filepath.Join(ref.Workspace, "worktrees", ".locks")
	path := filepath.Join(directory, ref.Slug+".archive.json")
	if err := archiveJournalAvailable(ref.Workspace, ref.Slug, directory); err != nil {
		return DrainProof{}, err
	}
	journal, err := readArchiveDrainJournal(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return DrainProof{}, fmt.Errorf("%w: inspect existing archive journal: %w", ErrHeld, err)
	}
	first := errors.Is(err, os.ErrNotExist)
	if !first && (journal.Workspace != ref.Workspace || journal.Slug != ref.Slug || journal.OperationID != request.OperationID) {
		return DrainProof{}, fmt.Errorf("%w: archive journal belongs to another operation", ErrHeld)
	}

	owner, err := admit(ctx, request)
	if err != nil {
		return DrainProof{}, fmt.Errorf("%w: archive admission: %w", ErrHeld, err)
	}
	if owner.Binding.State != "ready" || owner.Binding.Revision != 3 || owner.AdmitLeadRead == nil {
		return DrainProof{}, fmt.Errorf("%w: original ready binding required for archive", ErrHeld)
	}
	custody, err := lead.OpenLead(ctx, request.Creation, owner.Binding, owner.AdmitLeadRead)
	if err != nil {
		return DrainProof{}, fmt.Errorf("%w: reopen original lead: %w", ErrHeld, err)
	}
	if custody.Phase != sessionlaunch.InputProved || custody.Running.InvocationRef != owner.Current || custody.Host != owner.Current.RequestRef {
		return DrainProof{}, fmt.Errorf("%w: original invocation is no longer the approved archive target", ErrHeld)
	}
	current := Retained{Binding: custody.Binding, Descriptor: custody.Spec.Descriptor, Invocation: owner.Current}
	target, err := current.Target()
	if err != nil {
		return DrainProof{}, err
	}
	if target.Session != ref || (!first && journal.Target != target) {
		return DrainProof{}, fmt.Errorf("%w: archive stop target changed", ErrHeld)
	}

	if err := ctx.Err(); err != nil {
		return DrainProof{}, err
	}
	if first {
		journal = archiveDrainJournal{Schema: archiveDrainSchema, Workspace: ref.Workspace, Slug: ref.Slug,
			OperationID: request.OperationID, Phase: "prepared", Mode: "archived", Target: target}
		if err := persist(path, journal, true); err != nil {
			return DrainProof{}, fmt.Errorf("%w: persist archive stop intent: %w", ErrHeld, err)
		}
	} else {
		// Confirm durability if publication was visible before its directory sync.
		if err := syncArchiveDirectory(directory); err != nil {
			return DrainProof{}, fmt.Errorf("%w: sync retained archive checkpoint: %w", ErrHeld, err)
		}
		if journal.Drained != nil {
			return DrainProof{target: *journal.Drained}, nil
		}
	}

	proof, err := c.Stop(ctx, current, journal.Target)
	if err != nil {
		return DrainProof{}, err
	}
	ack := proof.Target()
	if ack != journal.Target {
		return DrainProof{}, fmt.Errorf("%w: archive drain did not match its issued target", ErrHeld)
	}
	journal.Drained = &ack
	if err := persist(path, journal, false); err != nil {
		return DrainProof{}, fmt.Errorf("%w: persist archive drain acknowledgment: %w", ErrHeld, err)
	}
	return proof, nil
}

func validArchiveID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 32 && strings.ToLower(id) == id
}

func archiveJournalAvailable(workspace, slug, directory string) error {
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil || canonical != directory {
		return fmt.Errorf("%w: archive journal directory unavailable or noncanonical", ErrHeld)
	}
	pending, err := session.PendingLifecycle(workspace, slug)
	if err != nil {
		return fmt.Errorf("%w: inspect lifecycle fences: %w", ErrHeld, err)
	}
	if pending != "" && pending != "archive" {
		return fmt.Errorf("%w: conflicting lifecycle operation", ErrHeld)
	}
	for _, suffix := range []string{".archive-cleanup.json", ".services-cleanup.json", ".start.json", ".fork.json", ".creation.json", session.AgentTeamRegistration().MigrationJournalSuffix} {
		if _, err := os.Lstat(filepath.Join(directory, slug+suffix)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: existing or unverified %s fence", ErrHeld, suffix)
		}
	}
	return nil
}

func readArchiveDrainJournal(path string) (archiveDrainJournal, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return archiveDrainJournal{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return archiveDrainJournal{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 || stat.Uid != uint32(os.Geteuid()) || stat.Size > archiveDrainLimit {
		return archiveDrainJournal{}, fmt.Errorf("%w: unsafe archive journal", ErrHeld)
	}
	data, err := io.ReadAll(io.LimitReader(file, archiveDrainLimit+1))
	if err != nil {
		return archiveDrainJournal{}, err
	}
	var journal archiveDrainJournal
	if len(data) > archiveDrainLimit || json.Unmarshal(data, &journal) != nil {
		return archiveDrainJournal{}, fmt.Errorf("%w: invalid archive journal", ErrHeld)
	}
	canonical, err := archiveDrainBytes(journal)
	if err != nil || !bytes.Equal(canonical, data) || journal.Schema != archiveDrainSchema ||
		journal.Mode != "archived" || journal.Phase != "prepared" || !validArchiveID(journal.OperationID) ||
		journal.Target.Session.Workspace != journal.Workspace || journal.Target.Session.Slug != journal.Slug ||
		(journal.Drained != nil && *journal.Drained != journal.Target) {
		return archiveDrainJournal{}, fmt.Errorf("%w: unsupported or mismatched archive checkpoint", ErrHeld)
	}
	return journal, nil
}

func archiveDrainBytes(journal archiveDrainJournal) ([]byte, error) {
	data, err := json.Marshal(journal)
	if err != nil {
		return nil, err
	}
	if len(data) >= archiveDrainLimit {
		return nil, fmt.Errorf("%w: archive checkpoint exceeds journal limit", ErrHeld)
	}
	return append(data, '\n'), nil
}

func writeArchiveDrainJournal(path string, journal archiveDrainJournal, first bool) error {
	if !first {
		previous, err := readArchiveDrainJournal(path)
		if err != nil {
			return err
		}
		target := journal
		target.Drained = nil
		if previous != target || journal.Drained == nil || *journal.Drained != target.Target {
			return fmt.Errorf("%w: archive journal changed before acknowledgement", ErrHeld)
		}
	}
	data, err := archiveDrainBytes(journal)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, ".archive-drain-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if first {
		if err := os.Link(file.Name(), path); err != nil {
			return err
		}
		if err := os.Remove(file.Name()); err != nil {
			return err
		}
	} else if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncArchiveDirectory(directory)
}

func syncArchiveDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

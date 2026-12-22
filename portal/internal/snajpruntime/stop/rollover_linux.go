package stop

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"golang.org/x/sys/unix"
)

const retiredStopSuffix = ".retired"

func stopRetiredPath(active string) string {
	return strings.TrimSuffix(active, ".json") + retiredStopSuffix
}

func (s Store) RetiredDirectory(ref agentbackend.ConversationRef) (string, error) {
	active, err := s.path(ref)
	if err != nil {
		return "", err
	}
	return stopRetiredPath(active), nil
}

func retiredStopNames(intent Intent) [3]string {
	return [3]string{"pause-" + intent.PauseID, "cancel-" + intent.CancelID, "operation-" + intent.OperationID}
}

func (s Store) loadRetired(ref agentbackend.ConversationRef, name string) (Intent, error) {
	dir, err := s.RetiredDirectory(ref)
	if err != nil {
		return Intent{}, err
	}
	if err := privateDirectory(dir); err != nil {
		return Intent{}, err
	}
	intent, err := loadStopRecord(filepath.Join(dir, name), ref)
	if err != nil {
		return Intent{}, err
	}
	names := retiredStopNames(intent)
	if !intent.settled() || name != names[0] && name != names[1] && name != names[2] {
		return Intent{}, ErrConflict
	}
	return intent, nil
}

// LoadRetiredEntry proves all aliases of the same retired operation. The
// inventory supplies independently discovered names from RetiredDirectory.
func (s Store) LoadRetiredEntry(ref agentbackend.ConversationRef, name string) (Intent, error) {
	kind, id, ok := strings.Cut(name, "-")
	if !ok || !lowerHex(id, 32) || kind != "operation" && kind != "pause" && kind != "cancel" {
		return Intent{}, ErrConflict
	}
	intent, err := s.loadRetired(ref, name)
	if err != nil {
		return Intent{}, err
	}
	dir, err := s.RetiredDirectory(ref)
	if err != nil {
		return Intent{}, err
	}
	primary, err := os.Lstat(filepath.Join(dir, name))
	if err != nil || !primary.Mode().IsRegular() {
		return Intent{}, ErrConflict
	}
	for _, alias := range retiredStopNames(intent) {
		info, err := os.Lstat(filepath.Join(dir, alias))
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, primary) {
			return Intent{}, ErrConflict
		}
	}
	return intent, nil
}

// RetiredOperation identifies an already superseded selector. It grants no
// permission to reconcile against the current slot.
func (s Store) RetiredOperation(target Target, operationID string) (bool, error) {
	if !target.valid() || !lowerHex(operationID, 32) {
		return false, ErrConflict
	}
	intent, err := s.LoadRetiredEntry(target.Execution.Conversation, "operation-"+operationID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !sameTargetScope(intent.Target, target) {
		return false, ErrConflict
	}
	return true, nil
}

// CheckRetiredNativeIDs checks only indexed aliases for the candidates.
func (s Store) CheckRetiredNativeIDs(target Target, ids ...string) error {
	ref := target.Execution.Conversation
	for _, id := range ids {
		if !lowerHex(id, 32) {
			return ErrConflict
		}
		for _, prefix := range []string{"pause-", "cancel-"} {
			_, err := s.loadRetired(ref, prefix+id)
			if !errors.Is(err, os.ErrNotExist) {
				return ErrConflict
			}
		}
	}
	return nil
}

// checkUnfinishedRollover refuses a current slot with any of its own retired
// aliases. In that case the predecessor file has not yet been replaced.
func (s Store) checkUnfinishedRollover(current Intent) error {
	ref := current.Target.Execution.Conversation
	dir, err := s.RetiredDirectory(ref)
	if err != nil {
		return err
	}
	if err = privateDirectory(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	file, err := os.OpenFile(dir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	names, err := file.Readdirnames(1)
	if len(names) == 0 || err != nil && !errors.Is(err, io.EOF) {
		return ErrHeld
	}
	for _, name := range retiredStopNames(current) {
		if _, err := s.loadRetired(ref, name); !errors.Is(err, os.ErrNotExist) {
			return ErrHeld
		}
	}
	return nil
}

func (s Store) rollover(prior, next Intent) error {
	ref := prior.Target.Execution.Conversation
	active, err := s.path(ref)
	if err != nil || !prior.settled() || !next.valid() || !sameTargetScope(next.Target, prior.Target) ||
		next.OperationID == prior.OperationID || next.PauseID == prior.PauseID || next.PauseID == prior.CancelID ||
		next.CancelID == prior.PauseID || next.CancelID == prior.CancelID ||
		next.Pause.Stage != Unissued || next.Cancel.Stage != Unissued {
		return ErrConflict
	}
	if s.CheckRetiredNativeIDs(prior.Target, next.PauseID, next.CancelID) != nil {
		return ErrConflict
	}
	if exists, err := s.RetiredOperation(prior.Target, next.OperationID); exists || err != nil {
		return ErrConflict
	}
	current, err := s.Load(ref)
	if err != nil || current != prior || s.checkUnfinishedRollover(prior) != nil {
		return ErrConflict
	}
	retired := stopRetiredPath(active)
	if err := os.Mkdir(retired, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateDirectory(retired); err != nil {
		return err
	}
	if err := s.confirm(ref); err != nil {
		return err
	}
	for _, name := range retiredStopNames(prior) {
		if err := os.Link(active, filepath.Join(retired, name)); err != nil {
			return err
		}
	}
	if err := s.sync(retired); err != nil {
		return err
	}
	return s.saveIntent(&prior, next, true)
}

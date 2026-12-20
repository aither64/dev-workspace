package stop

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// RetainedDirectory locates the private Stop directory for this slug.
// It does not inspect records or establish absence.
func (s Store) RetainedDirectory(ref agentbackend.ConversationRef) (string, error) {
	path, err := s.path(ref)
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

// LoadRetainedEntry verifies an independently discovered filename before
// reading the original Stop intent. An alternate slot cannot claim custody.
func (s Store) LoadRetainedEntry(ref agentbackend.ConversationRef, name string) (Intent, error) {
	path, err := s.path(ref)
	if err != nil || filepath.Base(path) != name {
		return Intent{}, ErrConflict
	}
	return s.Load(ref)
}

// Settled contains the native claims and idle boundary of a confirmed Stop.
// The zero value from ReadSettled denotes proved absence in the held scope.
type Settled struct {
	OperationID, PauseID, CancelID string
	FinalIdle                      Bound
	GoalSetRevision                uint64
	Issuer                         Target
}

// ReadSettled checks the one canonical Stop slot while the caller excludes
// writers for target. The caller must independently verify the same idle cut
// and goal revision on the original live owner before relying on the result.
func (s Store) ReadSettled(target Target) (Settled, error) {
	return s.readSettled(context.Background(), target, nil)
}

// ReadSettledVerified admits a prior issuer only under the caller's held
// destination exclusion and proof of the complete original intent. The
// verifier must cover the file continuity and the exact issuing interval.
func (s Store) ReadSettledVerified(ctx context.Context, target Target, verify func(context.Context, Intent) error) (Settled, error) {
	if verify == nil {
		return Settled{}, ErrHeld
	}
	return s.readSettled(ctx, target, verify)
}

func (s Store) readSettled(ctx context.Context, target Target, verify func(context.Context, Intent) error) (Settled, error) {
	if ctx.Err() != nil {
		return Settled{}, ctx.Err()
	}
	intent, err := s.readCurrent(target, verify == nil)
	if errors.Is(err, os.ErrNotExist) {
		return Settled{}, ctx.Err()
	}
	if err != nil || !intent.settled() || s.confirm(target.Execution.Conversation) != nil {
		return Settled{}, ErrHeld
	}
	result := Settled{OperationID: intent.OperationID, PauseID: intent.PauseID, CancelID: intent.CancelID, FinalIdle: intent.FinalIdle,
		GoalSetRevision: intent.Pause.Receipt.GoalSetRevision}
	if verify != nil {
		if err := verify(ctx, intent); err != nil {
			return Settled{}, errors.Join(ErrHeld, err)
		}
		result.Issuer = intent.Target
	}
	if ctx.Err() != nil {
		return Settled{}, ctx.Err()
	}
	return result, nil
}

// ReadCurrent verifies the active slot and refuses unfinished rollover. The
// caller owns destination exclusion and supplies the exact current target.
func (s Store) ReadCurrent(target Target) (Intent, error) {
	return s.readCurrent(target, true)
}

func (s Store) readCurrent(target Target, exact bool) (Intent, error) {
	var zero Intent
	if !target.valid() {
		return zero, ErrHeld
	}
	ref := target.Execution.Conversation
	path, err := s.RetainedDirectory(ref)
	if err != nil {
		return zero, ErrHeld
	}
	relative, err := filepath.Rel(s.Root, path)
	if err != nil {
		return zero, ErrHeld
	}
	if root, err := filepath.EvalSymlinks(s.Root); err != nil || root != s.Root {
		return zero, ErrHeld
	}
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	directory, err := os.OpenFile(s.Root, flags, 0)
	if err != nil {
		return zero, ErrHeld
	}
	defer func() { directory.Close() }()
	var stat unix.Stat_t
	if unix.Fstat(int(directory.Fd()), &stat) != nil || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0022 != 0 {
		return zero, ErrHeld
	}
	for _, name := range strings.Split(relative, "/") {
		fd, err := unix.Openat(int(directory.Fd()), name, flags, 0)
		if errors.Is(err, os.ErrNotExist) {
			return zero, os.ErrNotExist
		}
		if err != nil {
			return zero, ErrHeld
		}
		directory.Close()
		directory = os.NewFile(uintptr(fd), name)
		if unix.Fstat(fd, &stat) != nil || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0777 != 0700 {
			return zero, ErrHeld
		}
	}

	names, err := directory.Readdirnames(3)
	if len(names) == 0 && errors.Is(err, io.EOF) {
		return zero, os.ErrNotExist
	}
	if len(names) > 2 || err != nil && !errors.Is(err, io.EOF) {
		return zero, ErrHeld
	}
	active, err := s.path(ref)
	if err != nil {
		return zero, ErrHeld
	}
	found := false
	for _, name := range names {
		switch name {
		case filepath.Base(active):
			found = true
		case filepath.Base(stopRetiredPath(active)):
		default:
			return zero, ErrHeld
		}
	}
	intent, err := s.Load(ref)
	if !found || err != nil || !sameTargetScope(intent.Target, target) || exact && intent.Target != target || s.checkUnfinishedRollover(intent) != nil {
		return zero, ErrHeld
	}
	return intent, nil
}

func sameTargetScope(issuer, current Target) bool {
	return issuer.Execution.Conversation == current.Execution.Conversation &&
		issuer.OriginalRoot == current.OriginalRoot && issuer.BindingRevision == current.BindingRevision
}

func (i Intent) settled() bool {
	if !i.pauseComplete() || i.Cancel.Problem != "" || i.Reconcile != "" || i.Conflict != "" || i.FinalIdle == (Bound{}) {
		return false
	}
	switch i.Cancel.Stage {
	case Unissued:
		return i.Goals.TurnID == "" || i.Terminal.natural()
	case Resolved:
		return i.Cancel.Receipt.Status == sessionview.Committed &&
			(i.interruptionProved() || i.Terminal.natural() && i.Terminal.Sequence > i.Cancel.Receipt.Sequence)
	default:
		return false
	}
}

// ObserveIntakeBarrier returns the locally saved settled operation identity,
// or an empty identity for an absent slot. The intake mutation caller owns
// the reciprocal writer exclusion. The worker must separately prove native
// continuity under destination exclusion before relying on this observation.
func (s Store) ObserveIntakeBarrier(target Target) (string, error) {
	intent, err := s.readCurrent(target, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !intent.settled() {
		return "", ErrHeld
	}
	return intent.OperationID, nil
}

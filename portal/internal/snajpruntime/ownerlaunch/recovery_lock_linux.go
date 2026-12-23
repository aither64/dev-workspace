package ownerlaunch

import (
	"context"
	"errors"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const recoveryLockName = "lock.recovery"

// FenceLegacyWriters installs the recovery-only lock alias on the exact
// stopped inode. The caller must hold lifecycle exclusion and verify all
// restore and rollback paths before calling. It must keep that admission
// through worker issue. A failed operation may have created the link.
// Reconcile it on the same pin and never undo it as part of recovery.
func (pin *StoppedJournalPin) FenceLegacyWriters(ctx context.Context) error {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.dir == nil {
		return errJournalCustody
	}
	if err := pin.admit(ctx); err != nil {
		return err
	}
	if !pin.currentNames() {
		return errJournalCustody
	}
	var lock, alias unix.Stat_t
	dir := int(pin.dir.Fd())
	if unix.Fstat(int(pin.lock.Fd()), &lock) != nil || !pin.isRecoveryLock(&lock) {
		return errJournalCustody
	}
	switch err := unix.Fstatat(dir, recoveryLockName, &alias, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, os.ErrNotExist) && lock.Nlink == 1 && !pin.legacyWritersFenced:
		if err := unix.Linkat(dir, "lock", dir, recoveryLockName, 0); err != nil {
			return err
		}
	case err != nil:
		return errJournalCustody
	}
	pin.legacyWritersFenced = true
	if !pin.matchesRecoveryLockPair() {
		return errJournalCustody
	}
	if err := pin.lock.Sync(); err != nil {
		return err
	}
	if err := pin.dir.Sync(); err != nil {
		return err
	}
	return pin.recheckRecoveryLockPair(ctx)
}

// RequireRecoveryLockPair reopens the existing fence without recreating
// either name. Use this on continuation and restore admission. Unlinked or
// independently restored lock files cannot protect the current journal.
func (pin *StoppedJournalPin) RequireRecoveryLockPair(ctx context.Context) error {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.dir == nil {
		return errJournalCustody
	}
	pin.legacyWritersFenced = true
	return pin.recheckRecoveryLockPair(ctx)
}

func (pin *StoppedJournalPin) recheckRecoveryLockPair(ctx context.Context) error {
	if err := pin.admit(ctx); err != nil {
		return err
	}
	if !pin.currentNames() || !pin.matchesRecoveryLockPair() {
		return errJournalCustody
	}
	return ctx.Err()
}

func (pin *StoppedJournalPin) matchesRecoveryLockPair() bool {
	dir := int(pin.dir.Fd())
	for _, name := range []string{"lock", recoveryLockName} {
		var stat unix.Stat_t
		if unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			!pin.isRecoveryLock(&stat) || stat.Nlink != 2 {
			return false
		}
	}
	return true
}

func (pin *StoppedJournalPin) isRecoveryLock(stat *unix.Stat_t) bool {
	return exactRecoveryLock(stat, pin.snapshot.Lock)
}

func exactRecoveryLock(stat *unix.Stat_t, id JournalFileID) bool {
	return privateJournalStat(stat, unix.S_IFREG) && stat.Mode == unix.S_IFREG|0o600 &&
		stat.Size == 0 && journalFileID(stat) == id
}

// RecheckRecoveryState verifies the exact live successor on the preserved
// two-name lock. The caller separately admits the operation and its scope.
func (pin *JournalPin) RecheckRecoveryState(ctx context.Context, predecessor StoppedJournalSnapshot) (sessionview.State, error) {
	return pin.recheckRecoveryState(ctx, predecessor, false)
}

// RecheckReleasedRecoveryState is for a separately admitted subsequent Cold
// or Revive. The exact predecessor seal must use the current executable.
// Changed-boot custody is checked by the caller's lifecycle chain.
func (pin *JournalPin) RecheckReleasedRecoveryState(ctx context.Context, predecessor StoppedJournalSnapshot) (sessionview.State, error) {
	return pin.recheckRecoveryState(ctx, predecessor, true)
}

func (pin *JournalPin) recheckRecoveryState(ctx context.Context, predecessor StoppedJournalSnapshot,
	released bool,
) (sessionview.State, error) {
	var zero sessionview.State
	state, err := pin.RecheckState(ctx)
	if err != nil {
		return zero, err
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	source := pin.journalSource
	if source == nil || !source.currentNames() || source.snapshot.Owner.SessionID != predecessor.Owner.SessionID ||
		source.snapshot.Owner.InstanceID == predecessor.Owner.InstanceID ||
		!released && source.snapshot.Owner.BootID != predecessor.Owner.BootID ||
		released && (source.snapshot.Executable != predecessor.Executable || source.snapshot.Dotdir != predecessor.Dotdir) ||
		source.snapshot.Directory != predecessor.Directory || source.snapshot.Journal != predecessor.Journal {
		return zero, errJournalCustody
	}
	dir := int(source.directory.Fd())
	for _, name := range []string{"lock", recoveryLockName} {
		var stat unix.Stat_t
		if unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			!exactRecoveryLock(&stat, predecessor.Lock) || stat.Nlink != 2 {
			return zero, errJournalCustody
		}
	}
	info, err := source.journal.Stat()
	if err != nil || info.Size() != int64(state.End) || !source.currentWriter(ctx) {
		return zero, journalRefusal(ctx)
	}
	return state, ctx.Err()
}

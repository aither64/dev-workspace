package ownerlaunch

import (
	"context"
	"math"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// DiscoverStoppedJournal acquires the original writer lock before the offline
// reader determines the committed frontier. The caller must independently
// prove the exact host loss in check and verify protected coverage on the pin.
func DiscoverStoppedJournal(ctx context.Context, owner Owner, dotdir, executable string,
	check func(context.Context) error,
	read func(context.Context, StoppedJournalSnapshot) (sessionview.DirectWatermark, error),
) (*StoppedJournalPin, StoppedJournalSnapshot, error) {
	return discoverStoppedJournal(ctx, owner, dotdir, executable, check, read, false)
}

// DiscoverReleasedStoppedJournal requires the existing recovery lock pair
// under the same OFD before reading native EOF. It never recreates either name.
func DiscoverReleasedStoppedJournal(ctx context.Context, owner Owner, dotdir, executable string,
	check func(context.Context) error,
	read func(context.Context, StoppedJournalSnapshot) (sessionview.DirectWatermark, error),
) (*StoppedJournalPin, StoppedJournalSnapshot, error) {
	return discoverStoppedJournal(ctx, owner, dotdir, executable, check, read, true)
}

func discoverStoppedJournal(ctx context.Context, owner Owner, dotdir, executable string,
	check func(context.Context) error,
	read func(context.Context, StoppedJournalSnapshot) (sessionview.DirectWatermark, error), released bool,
) (*StoppedJournalPin, StoppedJournalSnapshot, error) {
	var zero StoppedJournalSnapshot
	if check == nil || read == nil || !nativeID(owner.SessionID) || !nativeID(owner.InstanceID) ||
		owner.PID <= 0 || owner.StartTicks == 0 || owner.BootID == "" ||
		!filepath.IsAbs(dotdir) || filepath.Clean(dotdir) != dotdir ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return nil, zero, errJournalCustody
	}
	if err := check(ctx); err != nil {
		return nil, zero, err
	}
	snapshot := StoppedJournalSnapshot{JournalSnapshot: JournalSnapshot{Dotdir: dotdir, Executable: executable, Owner: owner}}
	directory, err := openStoppedSessionDir(snapshot)
	if err != nil {
		return nil, zero, err
	}
	defer directory.Close()
	if snapshot.Directory, err = privateJournalFD(directory, unix.S_IFDIR); err != nil {
		return nil, zero, err
	}
	for _, entry := range []struct {
		name string
		id   *JournalFileID
	}{{"lock", &snapshot.Lock}, {"journal.bin", &snapshot.Journal}} {
		var stat unix.Stat_t
		if unix.Fstatat(int(directory.Fd()), entry.name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			!privateJournalStat(&stat, unix.S_IFREG) {
			return nil, zero, errJournalCustody
		}
		*entry.id = journalFileID(&stat)
	}
	if snapshot.Directory == snapshot.Lock || snapshot.Directory == snapshot.Journal || snapshot.Lock == snapshot.Journal {
		return nil, zero, errJournalCustody
	}
	pin := &StoppedJournalPin{snapshot: snapshot, check: func(ctx context.Context, _ StoppedJournalSnapshot) error { return check(ctx) }}
	if err := pin.open(); err != nil {
		pin.Close()
		return nil, zero, err
	}
	if released {
		if !pin.matchesRecoveryLockPair() || check(ctx) != nil {
			pin.Close()
			return nil, zero, journalRefusal(ctx)
		}
		pin.legacyWritersFenced = true
	}
	bound, err := read(ctx, snapshot)
	if err != nil || bound.Sequence == 0 || bound.Sequence > math.MaxInt64 || bound.End == 0 || bound.End > math.MaxInt64 ||
		!lowerHex(bound.SHA256, 64) {
		pin.Close()
		return nil, zero, journalRefusal(ctx)
	}
	snapshot.Sequence, snapshot.End, snapshot.SHA256 = bound.Sequence, bound.End, bound.SHA256
	pin.snapshot = snapshot
	if err := pin.Recheck(ctx); err != nil {
		pin.Close()
		return nil, zero, err
	}
	return pin, snapshot, nil
}

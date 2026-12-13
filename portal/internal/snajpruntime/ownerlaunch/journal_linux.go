package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const maxWriterDescriptors = 256

var errJournalCustody = errors.New("original native journal custody is unavailable")

// JournalFileID identifies an open Linux file without giving permission to open it.
type JournalFileID struct {
	Device uint64
	Inode  uint64
}

// JournalSnapshot binds the open journal and directory to the exact original
// idle owner, its executable and one committed SV/1 bound.
type JournalSnapshot struct {
	Dotdir, Executable string
	Owner              Owner
	Directory, Journal JournalFileID
	Sequence, End      uint64
	SHA256             string
}

// JournalPin retains read-only descriptors for one original live source.
// The caller retains independent authority over the session, worker and
// supervisor. A pin cannot certify a stopped source.
type JournalPin struct {
	mu sync.Mutex
	*journalSource
}

type journalSource struct {
	snapshot     JournalSnapshot
	controlGroup string
	sessionDir   string
	directory    *os.File
	journal      *os.File
}

// PinJournal acquires a live, idle journal pin without taking control or
// opening the terminal socket. The paths, original owner and supervisor cgroup
// must come from the same admitted worker.
func PinJournal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (*JournalPin, error) {
	pin, _, err := PinJournalWithState(ctx, dotdir, executable, expected, controlGroup)
	return pin, err
}

// PinJournalWithState also returns the already verified initial idle state.
// It makes the same passive observations as PinJournal.
func PinJournalWithState(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (*JournalPin, sessionview.State, error) {
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, false)
	if err != nil {
		return nil, sessionview.State{}, err
	}
	return &JournalPin{journalSource: source}, state, nil
}

// OpenStopJournal transfers read-only files for one original live, active or
// idle owner. The caller must close both files on every path and retain its
// separate Stop authority and exclusion through publication. Recheck borrows
// these same files and takes one fresh observation with the same bound, turn
// and goal summary. The files must remain open until Recheck returns.
func OpenStopJournal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (
	*os.File, *os.File, sessionview.State, func(context.Context) error, error,
) {
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, true)
	if err != nil {
		return nil, nil, sessionview.State{}, nil, err
	}
	recheck := func(ctx context.Context) error {
		current, err := source.observe(ctx, true)
		if err != nil {
			return err
		}
		if !source.sameBound(current) || current.Active != state.Active ||
			current.ActiveTurnID != state.ActiveTurnID || current.ActiveGoals != state.ActiveGoals {
			return errJournalCustody
		}
		return nil
	}
	return source.directory, source.journal, state, recheck, nil
}

func openJournalSource(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string, stop bool) (*journalSource, sessionview.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, sessionview.State{}, err
	}
	if verifyOwnerBoot(expected) != nil || !filepath.IsAbs(dotdir) || filepath.Clean(dotdir) != dotdir ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable ||
		controlGroup == "/" || !filepath.IsAbs(controlGroup) || filepath.Clean(controlGroup) != controlGroup {
		return nil, sessionview.State{}, errJournalCustody
	}
	sessionDir := filepath.Join(dotdir, "sessions", expected.SessionID)
	dir, err := openPrivateDir(sessionDir)
	if err != nil {
		return nil, sessionview.State{}, errJournalCustody
	}
	fd, err := unix.Openat(int(dir.Fd()), "journal.bin", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		dir.Close()
		return nil, sessionview.State{}, errJournalCustody
	}
	source := &journalSource{
		sessionDir: sessionDir, controlGroup: controlGroup, directory: dir,
		journal:  os.NewFile(uintptr(fd), "native journal"),
		snapshot: JournalSnapshot{Dotdir: dotdir, Executable: executable, Owner: expected},
	}
	snapshot := &source.snapshot
	snapshot.Directory, err = privateJournalFD(dir, unix.S_IFDIR)
	if err == nil {
		snapshot.Journal, err = privateJournalFD(source.journal, unix.S_IFREG)
	}
	if err != nil {
		source.close()
		return nil, sessionview.State{}, errJournalCustody
	}
	state, err := source.observe(ctx, stop)
	if err != nil {
		source.close()
		return nil, sessionview.State{}, err
	}
	snapshot.Sequence, snapshot.End, snapshot.SHA256 = state.Sequence, state.End, state.SHA256
	return source, state, nil
}

// Snapshot returns the coordinates frozen by PinJournal. Recheck establishes
// whether they still describe the admitted live source.
func (pin *JournalPin) Snapshot() (JournalSnapshot, error) {
	if pin == nil {
		return JournalSnapshot{}, errJournalCustody
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource == nil {
		return JournalSnapshot{}, errJournalCustody
	}
	return pin.snapshot, nil
}

// Recheck repeats the passive writer and name join at the exact same idle bound.
// Keep the pin and the caller's authority through publication.
func (pin *JournalPin) Recheck(ctx context.Context) error {
	_, err := pin.RecheckState(ctx)
	return err
}

// RecheckState returns the observation from the same exact-bound check.
// Each recheck uses a fresh passive connection to the original owner.
func (pin *JournalPin) RecheckState(ctx context.Context) (sessionview.State, error) {
	if err := ctx.Err(); err != nil {
		return sessionview.State{}, err
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource == nil {
		return sessionview.State{}, errJournalCustody
	}
	state, err := pin.observe(ctx, false)
	if err != nil {
		return sessionview.State{}, err
	}
	if !pin.sameBound(state) {
		return sessionview.State{}, errJournalCustody
	}
	return state, nil
}

// Close releases both descriptors. It is safe to call again.
func (pin *JournalPin) Close() {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource != nil {
		pin.journalSource.close()
		pin.journalSource = nil
	}
}

func (source *journalSource) close() {
	source.journal.Close()
	source.directory.Close()
}

func (source *journalSource) sameBound(state sessionview.State) bool {
	want := source.snapshot
	return state.Sequence == want.Sequence && state.End == want.End && state.SHA256 == want.SHA256
}

func (source *journalSource) observe(ctx context.Context, stop bool) (sessionview.State, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return sessionview.State{}, err
	}
	want := source.snapshot
	if verifyOwnerBoot(want.Owner) != nil || !source.currentNames() {
		return sessionview.State{}, errJournalCustody
	}
	identity := sessionview.Identity{SessionID: want.Owner.SessionID, InstanceID: want.Owner.InstanceID}
	client, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(source.sessionDir, "view.sock"),
		identity)
	if err != nil {
		return sessionview.State{}, journalRefusal(ctx)
	}
	defer client.Close()
	if peer.PID != want.Owner.PID || !source.currentWriter(ctx) {
		return sessionview.State{}, journalRefusal(ctx)
	}
	state, err := client.NextState(ctx)
	if err != nil || state.Sequence == 0 || state.End == 0 || !stop && state.Active ||
		stop && (state.ActiveGoals.Owner != identity || state.Active != (state.ActiveTurnID != "") ||
			state.ActiveGoals.TurnID != state.ActiveTurnID) ||
		!source.currentWriter(ctx) || !source.currentNames() {
		return sessionview.State{}, journalRefusal(ctx)
	}
	stat, err := source.journal.Stat()
	if err != nil || stat.Size() < int64(state.End) {
		return sessionview.State{}, errJournalCustody
	}
	if err := ctx.Err(); err != nil {
		return sessionview.State{}, err
	}
	return state, nil
}

func journalRefusal(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errJournalCustody
}

func (source *journalSource) currentNames() bool {
	var directory, journal unix.Stat_t
	return unix.Lstat(source.sessionDir, &directory) == nil &&
		privateJournalStat(&directory, unix.S_IFDIR) &&
		journalFileID(&directory) == source.snapshot.Directory &&
		unix.Fstatat(int(source.directory.Fd()), "journal.bin", &journal, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		privateJournalStat(&journal, unix.S_IFREG) &&
		journalFileID(&journal) == source.snapshot.Journal
}

func privateJournalFD(file *os.File, kind uint32) (JournalFileID, error) {
	var stat unix.Stat_t
	if unix.Fstat(int(file.Fd()), &stat) != nil || !privateJournalStat(&stat, kind) || stat.Ino == 0 {
		return JournalFileID{}, errJournalCustody
	}
	return journalFileID(&stat), nil
}

func privateJournalStat(stat *unix.Stat_t, kind uint32) bool {
	return stat.Mode&unix.S_IFMT == kind && stat.Uid == uint32(os.Geteuid()) && stat.Mode&0o077 == 0
}

func journalFileID(stat *unix.Stat_t) JournalFileID {
	return JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
}

func (source *journalSource) currentWriter(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	want := source.snapshot
	proc, err := os.Open(fmt.Sprintf("/proc/%d", want.Owner.PID))
	if err != nil {
		return false
	}
	defer proc.Close()
	group, err := workerCgroup(want.Owner.PID)
	return err == nil && group == source.controlGroup && hasWriterDescriptors(ctx, proc, want.Directory, want.Journal) &&
		verifyLiveWriter(source.sessionDir, want.Executable, want.Owner) == nil
}

func hasWriterDescriptors(ctx context.Context, proc *os.File, directory, journal JournalFileID) bool {
	procFD := int(proc.Fd())
	fd, err := unix.Openat(procFD, "fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	fds := os.NewFile(uintptr(fd), "native writer descriptors")
	defer fds.Close()
	names, err := fds.Readdirnames(maxWriterDescriptors + 1)
	if (err != nil && err != io.EOF) || len(names) > maxWriterDescriptors {
		return false
	}
	var directoryOpen, journalWritable bool
	for _, name := range names {
		if ctx.Err() != nil {
			return false
		}
		path := "fd/" + name
		var stat unix.Stat_t
		if err := unix.Fstatat(procFD, path, &stat, 0); err != nil {
			return false
		}
		switch journalFileID(&stat) {
		case directory:
			if stat.Mode&unix.S_IFMT == unix.S_IFDIR {
				directoryOpen = true
			}
		case journal:
			flags, ok := writerDescriptorFlags(procFD, name)
			if !ok || unix.Fstatat(procFD, path, &stat, 0) != nil || journalFileID(&stat) != journal {
				return false
			}
			if stat.Mode&unix.S_IFMT == unix.S_IFREG && flags&unix.O_PATH == 0 &&
				(flags&unix.O_ACCMODE == unix.O_RDWR || flags&unix.O_ACCMODE == unix.O_WRONLY) {
				journalWritable = true
			}
		}
	}
	// Terminal and view listeners can hold duplicates of the directory, and
	// native history can duplicate the writable journal. The join is to the
	// pinned files on the same writer, independent of descriptor cardinality.
	return directoryOpen && journalWritable
}

func writerDescriptorFlags(procFD int, name string) (uint64, bool) {
	const infoLimit = 4096
	fd, err := unix.Openat(procFD, "fdinfo/"+name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false
	}
	info := os.NewFile(uintptr(fd), "native writer descriptor metadata")
	defer info.Close()
	data, err := io.ReadAll(io.LimitReader(info, infoLimit+1))
	if err != nil || len(data) > infoLimit {
		return 0, false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "flags:"); ok {
			flags, err := strconv.ParseUint(strings.TrimSpace(value), 8, 64)
			return flags, err == nil
		}
	}
	return 0, false
}

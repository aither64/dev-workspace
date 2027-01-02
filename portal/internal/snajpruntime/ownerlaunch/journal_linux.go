package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const maxWriterDescriptors = 256

var errJournalCustody = errors.New("original native journal custody is unavailable")

// ErrJournalBoundaryChanged means the authenticated writer is active or has
// advanced past its pinned idle frontier. It conveys no new readiness proof.
var ErrJournalBoundaryChanged = fmt.Errorf("%w: idle boundary changed", errJournalCustody)

// ErrRoomBoundaryAdvanced means the same live writer and joined route attest
// a later cut that cannot publish the older Room page.
var ErrRoomBoundaryAdvanced = fmt.Errorf("%w: room boundary advanced", errJournalCustody)

// JournalFileID identifies an open Linux file without giving permission to open it.
type JournalFileID struct {
	Device uint64
	Inode  uint64
}

// JournalSnapshot binds the open journal and directory to the exact original
// owner, its executable and one committed SV/1 bound.
type JournalSnapshot struct {
	Dotdir, Executable string
	Owner              Owner
	Directory, Journal JournalFileID
	Sequence, End      uint64
	SHA256             string
}

// StoppedJournalSnapshot is the exact journal and writer lock frozen before
// the original owner stopped. The caller retains independent evidence of
// that stop and supplies the same snapshot on every subsequent read.
type StoppedJournalSnapshot struct {
	JournalSnapshot
	Lock JournalFileID
}

// StoppedJournalPin holds the original writer lock against a POSIX writer.
// The caller retains lifecycle exclusion and read access through use.
type StoppedJournalPin struct {
	mu                  sync.Mutex
	snapshot            StoppedJournalSnapshot
	check               func(context.Context, StoppedJournalSnapshot) error
	dir, lock, journal  *os.File
	legacyWritersFenced bool
}

// SnapshotStoppedJournal captures the private lock identity while the exact
// original writer is still live. The returned coordinates grant nothing; a
// caller must later prove the host stop and use OpenStoppedJournal under its
// own lifecycle and read admission.
func SnapshotStoppedJournal(ctx context.Context, expected JournalSnapshot, controlGroup string) (StoppedJournalSnapshot, error) {
	var zero StoppedJournalSnapshot
	source, state, err := openJournalSource(ctx, expected.Dotdir, expected.Executable, expected.Owner, controlGroup, journalStop)
	if err != nil {
		return zero, fmt.Errorf("%w: open stopped snapshot source: %v", journalRefusal(ctx), err)
	}
	defer source.close()
	if source.snapshot != expected || state.Active || !source.sameBound(state) {
		return zero, fmt.Errorf("%w: stopped snapshot changed", journalRefusal(ctx))
	}
	return source.snapshotWriterLock(ctx)
}

// SnapshotLiveTransferJournal captures file and lock identity during passive
// restart admission. The writer may advance; only the later stopped proof may
// authenticate final EOF and authorize opening the successor.
func SnapshotLiveTransferJournal(ctx context.Context, dotdir, executable string,
	owner Owner, controlGroup string,
) (StoppedJournalSnapshot, sessionview.State, error) {
	source, state, err := openJournalSource(ctx, dotdir, executable, owner, controlGroup, journalHistory)
	if err != nil {
		return StoppedJournalSnapshot{}, sessionview.State{}, err
	}
	defer source.close()
	snapshot, err := source.snapshotWriterLock(ctx)
	return snapshot, state, err
}

func (source *journalSource) snapshotWriterLock(ctx context.Context) (StoppedJournalSnapshot, error) {
	var zero StoppedJournalSnapshot
	expected := source.snapshot
	if !source.currentWriter(ctx) {
		return zero, fmt.Errorf("%w: stopped snapshot lost its writer", journalRefusal(ctx))
	}
	lock, err := openStoppedAt(source.directory, "lock", unix.O_RDWR|unix.O_NONBLOCK)
	if err != nil {
		return zero, fmt.Errorf("%w: open stopped snapshot lock: %v", journalRefusal(ctx), err)
	}
	defer lock.Close()
	identity, err := privateJournalFD(lock, unix.S_IFREG)
	if err != nil {
		return zero, fmt.Errorf("%w: identify stopped snapshot lock: %v", journalRefusal(ctx), err)
	}
	var named unix.Stat_t
	claim := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if unix.Fstatat(int(source.directory.Fd()), "lock", &named, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		!privateJournalStat(&named, unix.S_IFREG) || journalFileID(&named) != identity {
		return zero, fmt.Errorf("%w: stopped snapshot lock changed", journalRefusal(ctx))
	}
	if err := unix.FcntlFlock(lock.Fd(), unix.F_GETLK, &claim); err != nil {
		return zero, fmt.Errorf("%w: inspect stopped snapshot writer lock: %v", journalRefusal(ctx), err)
	}
	if claim.Type != unix.F_WRLCK || claim.Pid != expected.Owner.PID {
		return zero, fmt.Errorf("%w: stopped snapshot writer lock changed", journalRefusal(ctx))
	}
	if !source.currentWriter(ctx) || !source.currentNames() {
		return zero, fmt.Errorf("%w: stopped snapshot changed after lock inspection", journalRefusal(ctx))
	}
	return StoppedJournalSnapshot{JournalSnapshot: expected, Lock: identity}, nil
}

// OpenStoppedJournal opens existing private files only. Check must freshly
// prove the exact current stopped invocation and read access under the
// caller's lifecycle exclusion. Neither the files nor a free lock can prove
// that admission. The protected reader verifies the frozen hash.
func OpenStoppedJournal(ctx context.Context, want StoppedJournalSnapshot, check func(context.Context, StoppedJournalSnapshot) error) (*StoppedJournalPin, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner := want.Owner
	if check == nil || !nativeID(owner.SessionID) || !nativeID(owner.InstanceID) ||
		owner.PID <= 0 || owner.StartTicks == 0 || owner.BootID == "" ||
		!filepath.IsAbs(want.Dotdir) || filepath.Clean(want.Dotdir) != want.Dotdir ||
		!filepath.IsAbs(want.Executable) || filepath.Clean(want.Executable) != want.Executable ||
		want.Directory.Inode == 0 || want.Lock.Inode == 0 || want.Journal.Inode == 0 ||
		want.Directory == want.Lock || want.Directory == want.Journal || want.Lock == want.Journal ||
		want.Sequence == 0 || want.Sequence > math.MaxInt64 || want.End == 0 || want.End > math.MaxInt64 ||
		!lowerHex(want.SHA256, 64) {
		return nil, errJournalCustody
	}
	pin := &StoppedJournalPin{snapshot: want, check: check}
	if err := pin.admit(ctx); err != nil {
		return nil, err
	}
	if err := pin.open(); err != nil {
		pin.Close()
		return nil, journalRefusal(ctx)
	}
	if err := pin.Recheck(ctx); err != nil {
		pin.Close()
		return nil, err
	}
	return pin, nil
}

func (pin *StoppedJournalPin) open() error {
	want := pin.snapshot
	var err error
	pin.dir, err = openStoppedSessionDir(want)
	if err != nil {
		return err
	}
	if id, err := privateJournalFD(pin.dir, unix.S_IFDIR); err != nil || id != want.Directory {
		return errJournalCustody
	}
	for _, entry := range []struct {
		name string
		file **os.File
		id   JournalFileID
	}{{"lock", &pin.lock, want.Lock}, {"journal.bin", &pin.journal, want.Journal}} {
		*entry.file, err = openStoppedAt(pin.dir, entry.name, unix.O_NONBLOCK)
		if err != nil {
			return err
		}
		if id, err := privateJournalFD(*entry.file, unix.S_IFREG); err != nil || id != entry.id {
			return errJournalCustody
		}
	}
	// A zero length covers the entire file, including future growth. The OFD
	// lock survives closing metadata descriptors and conflicts with F_SETLK.
	return unix.FcntlFlock(pin.lock.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: unix.F_RDLCK, Whence: io.SeekStart})
}

func (pin *StoppedJournalPin) admit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := pin.check(ctx, pin.snapshot); err != nil {
		return journalRefusal(ctx)
	}
	return ctx.Err()
}

// Recheck refreshes stopped admission and compares the existing names and
// exact EOF after that observation. Keep the pin through use of the result.
func (pin *StoppedJournalPin) Recheck(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.dir == nil {
		return errJournalCustody
	}
	if err := pin.admit(ctx); err != nil {
		return err
	}
	if !pin.currentNames() || pin.legacyWritersFenced && !pin.matchesRecoveryLockPair() {
		return journalRefusal(ctx)
	}
	return ctx.Err()
}

func (pin *StoppedJournalPin) currentNames() bool {
	want := pin.snapshot
	dir, err := openStoppedSessionDir(want)
	if err != nil {
		return false
	}
	defer dir.Close()
	id, err := privateJournalFD(dir, unix.S_IFDIR)
	var lock, journal unix.Stat_t
	return err == nil && id == want.Directory &&
		unix.Fstatat(int(dir.Fd()), "lock", &lock, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		privateJournalStat(&lock, unix.S_IFREG) && journalFileID(&lock) == want.Lock &&
		unix.Fstatat(int(dir.Fd()), "journal.bin", &journal, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		privateJournalStat(&journal, unix.S_IFREG) && journalFileID(&journal) == want.Journal &&
		journal.Size == int64(want.End)
}

func openStoppedSessionDir(want StoppedJournalSnapshot) (*os.File, error) {
	dotdir, err := openPrivateDir(want.Dotdir)
	if err != nil {
		return nil, err
	}
	defer dotdir.Close()
	sessions, err := openStoppedAt(dotdir, "sessions", unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	defer sessions.Close()
	if _, err := privateJournalFD(sessions, unix.S_IFDIR); err != nil {
		return nil, err
	}
	return openStoppedAt(sessions, want.Owner.SessionID, unix.O_DIRECTORY)
}

func openStoppedAt(parent *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, flags|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// EvidenceFiles duplicates the admitted read-only descriptors. The caller
// keeps this pin and its stopped writer exclusion through all evidence reads.
func (pin *StoppedJournalPin) EvidenceFiles() (*os.File, *os.File, error) {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.dir == nil || pin.journal == nil || pin.lock == nil {
		return nil, nil, errJournalCustody
	}
	return duplicateJournalEvidence(pin.dir, pin.journal)
}

func duplicateJournalEvidence(dir, source *os.File) (*os.File, *os.File, error) {
	duplicate := func(file *os.File) (*os.File, error) {
		fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), file.Name()), nil
	}
	directory, err := duplicate(dir)
	if err != nil {
		return nil, nil, err
	}
	journal, err := duplicate(source)
	if err != nil {
		directory.Close()
		return nil, nil, err
	}
	return directory, journal, nil
}

// Close releases the journal and directory, then the OFD lock. It is safe to
// call again, including after a partially failed open.
func (pin *StoppedJournalPin) Close() {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	for _, file := range []*os.File{pin.journal, pin.dir, pin.lock} {
		if file != nil {
			file.Close()
		}
	}
	pin.dir, pin.lock, pin.journal = nil, nil, nil
}

// JournalPin retains read-only descriptors for one original live source.
// The caller retains independent authority over the session, worker and
// supervisor. A pin cannot certify a stopped source.
type JournalPin struct {
	mu sync.Mutex
	*journalSource
}

// ActiveJournalPin retains an appendable source and its frozen watermark.
// Snapshot still needs the native History helper to verify journal ancestry.
type ActiveJournalPin struct {
	pin  JournalPin
	last sessionview.State
}

type journalObservation uint8

const (
	journalIdle journalObservation = iota
	journalStop
	journalHistory
)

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
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, journalIdle)
	if err != nil {
		return nil, sessionview.State{}, err
	}
	return &JournalPin{journalSource: source}, state, nil
}

// PinHistoryJournal observes the original owner once and returns the matching
// idle or active pin. A working pin is only for the passive protected reader.
func PinHistoryJournal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (
	*JournalPin, *ActiveJournalPin, sessionview.State, error,
) {
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, journalHistory)
	if err != nil {
		return nil, nil, sessionview.State{}, err
	}
	if state.Active {
		return nil, &ActiveJournalPin{pin: JournalPin{journalSource: source}, last: state}, state, nil
	}
	return &JournalPin{journalSource: source}, nil, state, nil
}

// PinActivityJournal permits a passive Team sample to outlive a journal
// append even while the worker is idle (for example, an IRC event). The
// caller must verify the frozen prefix and never infer later events from it.
func PinActivityJournal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (*ActiveJournalPin, sessionview.State, error) {
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, journalHistory)
	if err != nil {
		return nil, sessionview.State{}, err
	}
	return &ActiveJournalPin{pin: JournalPin{journalSource: source}, last: state}, state, nil
}

// ExactHistoryJournalPin holds the same owner and exact cut for a live room
// read, including the underlying evidence files for a qualified passive reader.
type ExactHistoryJournalPin struct {
	Idle   *JournalPin
	Active *ActiveJournalPin
	State  sessionview.State

	// Protected by the underlying pin's mutex. Only a joined prefix
	// recheck can advance this observation.
	room       sessionview.IRCObservation
	roomCut    sessionview.DirectWatermark
	roomSchema uint64
}

// ConnectRoomHistory pins the authenticated passive view's first cut. The
// caller keeps this same client for the exact native Room read and closes
// both the pin and client. No controller is acquired.
func ConnectRoomHistory(ctx context.Context, dotdir, executable string, owner Owner, cgroup string) (
	*ExactHistoryJournalPin, *sessionview.Client, func(context.Context) error, error,
) {
	source, err := openJournalFiles(ctx, dotdir, executable, owner, cgroup)
	if err != nil {
		return nil, nil, nil, err
	}
	client, checkPeer, err := ConnectView(ctx, dotdir, executable, owner, cgroup)
	if err != nil {
		source.close()
		return nil, nil, nil, err
	}
	state, err := source.observeView(ctx, client, journalHistory, nil)
	if err != nil {
		client.Close()
		source.close()
		return nil, nil, nil, err
	}
	source.freeze(state)
	pin := &ExactHistoryJournalPin{State: state}
	if state.Active {
		pin.Active = &ActiveJournalPin{pin: JournalPin{journalSource: source}, last: state}
	} else {
		pin.Idle = &JournalPin{journalSource: source}
	}
	return pin, client, checkPeer, nil
}

// PinExactHistoryJournal keeps a passive room read at one cut even if its
// owner is working. Both the initial and later observations must match it.
func PinExactHistoryJournal(ctx context.Context, dotdir, executable string, owner Owner, cgroup string,
	cut sessionview.DirectWatermark,
) (*ExactHistoryJournalPin, error) {
	idle, active, state, err := PinHistoryJournal(ctx, dotdir, executable, owner, cgroup)
	if err != nil {
		return nil, err
	}
	pin := &ExactHistoryJournalPin{Idle: idle, Active: active, State: state}
	if state.Sequence != cut.Sequence || state.End != cut.End || state.SHA256 != cut.SHA256 {
		pin.Close()
		return nil, errJournalCustody
	}
	return pin, nil
}

func (pin *ExactHistoryJournalPin) Recheck(ctx context.Context) error {
	observe := pin.Idle.RecheckState
	if pin.Active != nil {
		observe = pin.Active.RecheckState
	}
	state, err := observe(ctx)
	if err != nil {
		return err
	}
	if state.Sequence != pin.State.Sequence || state.End != pin.State.End || state.SHA256 != pin.State.SHA256 {
		return errJournalCustody
	}
	return nil
}

// RecheckRoom reobserves the joined route and cut on one fresh connection to
// the existing writer, including for a settled owner with no new STATE frame.
func (pin *ExactHistoryJournalPin) RecheckRoom(ctx context.Context, room sessionview.IRCObservation) error {
	return pin.recheckRoom(ctx, room, false)
}

// RecheckRoomPrefix keeps a Room read at its original cut. Only a reader that
// proves that cut can use this recheck while the same open turn appends.
func (pin *ExactHistoryJournalPin) RecheckRoomPrefix(ctx context.Context, room sessionview.IRCObservation) error {
	return pin.recheckRoom(ctx, room, true)
}

// RoomPrefixObservation returns the most recent successful prefix check for
// this exact route. It does not open a new passive connection.
func (pin *ExactHistoryJournalPin) RoomPrefixObservation(room sessionview.IRCObservation) (sessionview.DirectWatermark, uint64, error) {
	selected := pin.Idle
	if pin.Active != nil {
		selected = &pin.Active.pin
	}
	selected.mu.Lock()
	defer selected.mu.Unlock()
	if selected.journalSource == nil || pin.roomSchema == 0 || pin.room != room {
		return sessionview.DirectWatermark{}, 0, errJournalCustody
	}
	return pin.roomCut, pin.roomSchema, nil
}

func (pin *ExactHistoryJournalPin) recheckRoom(ctx context.Context, room sessionview.IRCObservation, allowAppend bool) error {
	selected, observation := pin.Idle, journalIdle
	if pin.Active != nil {
		selected, observation = &pin.Active.pin, journalHistory
	}
	if allowAppend {
		observation = journalHistory
	}
	selected.mu.Lock()
	defer selected.mu.Unlock()
	if selected.journalSource == nil {
		return errJournalCustody
	}
	state, err := selected.journalSource.observeWith(ctx, observation, func(ctx context.Context, client *sessionview.Client, _ sessionview.State) error {
		routes, err := client.IRCRoutes(ctx, room.Endpoint)
		if err != nil || !slices.Contains(routes, room) {
			return journalRefusal(ctx)
		}
		return nil
	})
	if err != nil {
		return err
	}
	last := pin.State
	if pin.Active != nil {
		last = pin.Active.last
	}
	if state.AuthDirectory != last.AuthDirectory || state.Schema < max(last.Schema, pin.roomSchema) {
		return errJournalCustody
	}
	advanced := state.Sequence > last.Sequence && state.End > last.End
	if state.Active != pin.State.Active || state.ActiveTurnID != pin.State.ActiveTurnID {
		if allowAppend && advanced {
			return ErrRoomBoundaryAdvanced
		}
		return errJournalCustody
	}
	if allowAppend && pin.Active != nil {
		same := state.Sequence == last.Sequence && state.End == last.End && state.SHA256 == last.SHA256
		if !same && !advanced {
			return errJournalCustody
		}
		pin.Active.last = state
	} else if !selected.journalSource.sameBound(state) {
		if allowAppend && advanced {
			return ErrRoomBoundaryAdvanced
		}
		return errJournalCustody
	}
	if allowAppend {
		pin.room = room
		pin.roomCut = sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		pin.roomSchema = state.Schema
	}
	return nil
}

func (pin *ExactHistoryJournalPin) Close() {
	if pin.Active != nil {
		pin.Active.Close()
	} else {
		pin.Idle.Close()
	}
}

// OpenStopJournal transfers read-only files for one original live, active or
// idle owner. The caller must close both files on every path and retain its
// separate Stop authority and exclusion through publication. Recheck borrows
// these same files and takes one fresh observation with the same bound, turn
// and goal summary. The files must remain open until Recheck returns.
func OpenStopJournal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (
	*os.File, *os.File, sessionview.State, func(context.Context) error, error,
) {
	source, state, err := openJournalSource(ctx, dotdir, executable, expected, controlGroup, journalStop)
	if err != nil {
		return nil, nil, sessionview.State{}, nil, err
	}
	recheck := func(ctx context.Context) error {
		current, err := source.observe(ctx, journalStop)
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

// PrepareShutdown joins one already journaled request to the exact live writer.
// Fresh is true only for the first invocation after the lifecycle owner has
// durably stored the request. Recovery performs the passive original-ID lookup
// and never reserves a controller or repeats the action.
func PrepareShutdown(ctx context.Context, expected JournalSnapshot, controlGroup string,
	request sessionview.PrepareShutdownRequest, fresh bool,
	bind func(context.Context, sessionview.PrepareShutdownRequest) error,
) (sessionview.PrepareShutdownRequest, sessionview.PrepareShutdownReceipt, error) {
	unknown := sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Unknown}
	source, state, err := openJournalSource(ctx, expected.Dotdir, expected.Executable, expected.Owner, controlGroup, journalStop)
	if err != nil {
		return request, unknown, err
	}
	defer source.close()
	if source.snapshot != expected || state.Active || state.Sequence != request.Watermark.Sequence ||
		state.End != request.Watermark.End || state.SHA256 != request.Watermark.SHA256 ||
		request.Owner != (sessionview.Identity{SessionID: expected.Owner.SessionID, InstanceID: expected.Owner.InstanceID}) {
		return request, unknown, errJournalCustody
	}
	socket := filepath.Join(expected.Dotdir, "sessions", expected.Owner.SessionID, "view.sock")
	client, peer, err := sessionview.DialWithPeer(ctx, socket, request.Owner)
	if err != nil {
		return request, unknown, journalRefusal(ctx)
	}
	defer client.Close()
	if peer.PID != expected.Owner.PID || !source.currentNames() || !source.currentWriter(ctx) {
		return request, unknown, journalRefusal(ctx)
	}
	observed, err := client.NextState(ctx)
	if err != nil || observed.Active || observed.Sequence != request.Watermark.Sequence ||
		observed.End != request.Watermark.End || observed.SHA256 != request.Watermark.SHA256 {
		return request, unknown, journalRefusal(ctx)
	}
	var receipt sessionview.PrepareShutdownReceipt
	if fresh {
		if request.Generation != 0 || bind == nil {
			return request, unknown, errJournalCustody
		}
		controller, err := client.AcquireController(ctx)
		if err != nil {
			return request, unknown, journalRefusal(ctx)
		}
		request.Generation = controller.Generation
		unknown.Request = request
		if err := bind(ctx, request); err != nil {
			return request, unknown, err
		}
		receipt, err = client.PrepareShutdown(ctx, controller, request)
		if err == nil && receipt.Status == sessionview.Pending {
			receipt, err = client.AwaitPrepareShutdownReceipt(ctx, request)
		}
	} else {
		if request.Generation == 0 || bind != nil {
			return request, unknown, errJournalCustody
		}
		receipt, err = client.LookupPrepareShutdownReceipt(ctx, request)
	}
	if err != nil || !source.currentNames() || !source.currentWriter(ctx) {
		return request, unknown, journalRefusal(ctx)
	}
	return request, receipt, nil
}

func openJournalSource(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string, observation journalObservation) (*journalSource, sessionview.State, error) {
	source, err := openJournalFiles(ctx, dotdir, executable, expected, controlGroup)
	if err != nil {
		return nil, sessionview.State{}, err
	}
	state, err := source.observe(ctx, observation)
	if err != nil {
		source.close()
		return nil, sessionview.State{}, err
	}
	source.freeze(state)
	return source, state, nil
}

func openJournalFiles(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (*journalSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if verifyOwnerBoot(expected) != nil || !filepath.IsAbs(dotdir) || filepath.Clean(dotdir) != dotdir ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable ||
		controlGroup == "/" || !filepath.IsAbs(controlGroup) || filepath.Clean(controlGroup) != controlGroup {
		return nil, errJournalCustody
	}
	sessionDir := filepath.Join(dotdir, "sessions", expected.SessionID)
	dir, err := openPrivateDir(sessionDir)
	if err != nil {
		return nil, errJournalCustody
	}
	fd, err := unix.Openat(int(dir.Fd()), "journal.bin", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		dir.Close()
		return nil, errJournalCustody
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
		return nil, errJournalCustody
	}
	return source, nil
}

func (source *journalSource) freeze(state sessionview.State) {
	source.snapshot.Sequence, source.snapshot.End, source.snapshot.SHA256 = state.Sequence, state.End, state.SHA256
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

// EvidenceFiles duplicates the files of the still-admitted live pin. The
// caller retains this pin and its authority through the native chain proof.
func (pin *JournalPin) EvidenceFiles() (*os.File, *os.File, error) {
	if pin == nil {
		return nil, nil, errJournalCustody
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource == nil || !pin.currentNames() {
		return nil, nil, errJournalCustody
	}
	return duplicateJournalEvidence(pin.directory, pin.journal)
}

// Recheck repeats the passive writer and name join at the exact same idle bound.
// Keep the pin and the caller's authority through publication.
func (pin *JournalPin) Recheck(ctx context.Context) error {
	_, err := pin.RecheckState(ctx)
	return err
}

// RecheckFiles keeps the local file identities and the pinned prefix available.
// Callers still need RecheckState at boundaries requiring fresh writer proof.
func (pin *JournalPin) RecheckFiles(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource == nil || !pin.currentNames() {
		return errJournalCustody
	}
	stat, err := pin.journal.Stat()
	if err != nil || stat.Size() < int64(pin.snapshot.End) {
		return errJournalCustody
	}
	return ctx.Err()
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
	state, err := pin.observe(ctx, journalIdle)
	if err != nil {
		return sessionview.State{}, err
	}
	if !pin.sameBound(state) {
		if state.Sequence > pin.snapshot.Sequence && state.End > pin.snapshot.End {
			return sessionview.State{}, ErrJournalBoundaryChanged
		}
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

// Snapshot returns the initially captured watermark even after the owner advances.
func (pin *ActiveJournalPin) Snapshot() (JournalSnapshot, error) {
	if pin == nil {
		return JournalSnapshot{}, errJournalCustody
	}
	return pin.pin.Snapshot()
}

// EvidenceFiles duplicates the same frozen files as the active snapshot.
func (pin *ActiveJournalPin) EvidenceFiles() (*os.File, *os.File, error) {
	if pin == nil {
		return nil, nil, errJournalCustody
	}
	return pin.pin.EvidenceFiles()
}

// Recheck repeats the original writer, named file and SV/1 custody checks.
func (pin *ActiveJournalPin) Recheck(ctx context.Context) error {
	_, err := pin.RecheckState(ctx)
	return err
}

// RecheckFiles verifies the original frozen prefix between passive scan
// slices. Only RecheckState can supply the fresh writer observation.
func (pin *ActiveJournalPin) RecheckFiles(ctx context.Context) error {
	return pin.pin.RecheckFiles(ctx)
}

// RecheckState permits the original writer to append, finish the turn or
// start another. The reader must still prove the frozen watermark in the journal.
func (pin *ActiveJournalPin) RecheckState(ctx context.Context) (sessionview.State, error) {
	if err := ctx.Err(); err != nil {
		return sessionview.State{}, err
	}
	if pin == nil {
		return sessionview.State{}, errJournalCustody
	}
	pin.pin.mu.Lock()
	defer pin.pin.mu.Unlock()
	if pin.pin.journalSource == nil {
		return sessionview.State{}, errJournalCustody
	}
	state, err := pin.pin.observe(ctx, journalHistory)
	if err != nil {
		return sessionview.State{}, err
	}
	last := pin.last
	sameBound := state.Sequence == last.Sequence
	if state.Sequence < last.Sequence || state.End < last.End || state.Schema < last.Schema ||
		sameBound != (state.End == last.End) ||
		sameBound && (state.SHA256 != last.SHA256 || state.ActiveTurnID != last.ActiveTurnID) {
		return sessionview.State{}, errJournalCustody
	}
	pin.last = state
	return state, nil
}

// ReadDirectTail observes only the original active cut through the pinned
// owner's passive view. A moved or closed turn has no tail at this cut.
func (pin *ActiveJournalPin) ReadDirectTail(ctx context.Context) (sessionview.DirectTail, bool, error) {
	var tail sessionview.DirectTail
	if pin == nil {
		return tail, false, errJournalCustody
	}
	pin.pin.mu.Lock()
	defer pin.pin.mu.Unlock()
	source := pin.pin.journalSource
	if source == nil {
		return tail, false, errJournalCustody
	}
	var present bool
	_, err := source.observeWith(ctx, journalHistory, func(ctx context.Context, client *sessionview.Client, state sessionview.State) error {
		if !source.sameBound(state) || !state.Active || state.ActiveTurnID != pin.last.ActiveTurnID ||
			!client.Supports(sessionview.DirectTailCapability) {
			return nil
		}
		cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		var err error
		tail, present, err = client.ReadDirectTail(ctx, client.Identity(), cut)
		if err == nil && (!source.currentNames() || !source.currentWriter(ctx)) {
			return journalRefusal(ctx)
		}
		return err
	})
	if err != nil {
		return sessionview.DirectTail{}, false, err
	}
	return tail, present, nil
}

// Close releases both descriptors. It is safe to call again.
func (pin *ActiveJournalPin) Close() {
	pin.pin.Close()
}

func (source *journalSource) close() {
	source.journal.Close()
	source.directory.Close()
}

func (source *journalSource) sameBound(state sessionview.State) bool {
	want := source.snapshot
	return state.Sequence == want.Sequence && state.End == want.End && state.SHA256 == want.SHA256
}

func (source *journalSource) observe(ctx context.Context, observation journalObservation) (sessionview.State, error) {
	return source.observeWith(ctx, observation, nil)
}

func (source *journalSource) observeWith(ctx context.Context, observation journalObservation,
	read func(context.Context, *sessionview.Client, sessionview.State) error,
) (sessionview.State, error) {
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
	return source.observeView(ctx, client, observation, read)
}

func (source *journalSource) observeView(ctx context.Context, client *sessionview.Client, observation journalObservation,
	read func(context.Context, *sessionview.Client, sessionview.State) error,
) (sessionview.State, error) {
	state, err := client.NextState(ctx)
	if err != nil {
		refusal := journalRefusal(ctx)
		// NextState uses the caller's deadline on its socket. That deadline
		// can fire before the context's own timer records the same expiry.
		if refusal == errJournalCustody && errors.Is(err, os.ErrDeadlineExceeded) {
			return sessionview.State{}, context.DeadlineExceeded
		}
		return sessionview.State{}, refusal
	}
	if state.Sequence == 0 || state.End == 0 ||
		state.Active != (state.ActiveTurnID != "") ||
		observation == journalStop && (state.ActiveGoals.Owner != client.Identity() ||
			state.ActiveGoals.TurnID != state.ActiveTurnID) ||
		!source.currentWriter(ctx) || !source.currentNames() {
		return sessionview.State{}, journalRefusal(ctx)
	}
	if read != nil {
		if err := read(ctx, client, state); err != nil {
			return sessionview.State{}, err
		}
	}
	stat, err := source.journal.Stat()
	if err != nil || stat.Size() < int64(state.End) {
		return sessionview.State{}, errJournalCustody
	}
	if err := ctx.Err(); err != nil {
		return sessionview.State{}, err
	}
	if observation == journalIdle && state.Active {
		return sessionview.State{}, ErrJournalBoundaryChanged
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
			// A connection can close after the directory listing. Only
			// descriptors positively joined below count towards custody.
			if errors.Is(err, unix.ENOENT) {
				continue
			}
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

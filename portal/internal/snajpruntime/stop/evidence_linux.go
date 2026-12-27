package stop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const (
	evidenceFrameLimit = 2048
	evidenceTimeout    = 6 * time.Second // The native reader cooperates for five seconds.
	evidencePipeDelay  = 100 * time.Millisecond
	evidencePrefixMax  = 32 << 20
	evidenceRangeMax   = 4 << 20
	evidenceRecordsMax = 100
)

// EvidenceSource is the original journal admitted for one Stop read. Admit
// transfers ownership of both read-only descriptors to the reader. The caller
// retains the execution exclusion and source custody until the read returns.
//
// Live requires an authenticated original-owner state. Its committed bound
// must be joined to the current ready-lead host and supervisor invocation and
// to the actual journal descriptor of the verified writer. A lock PID or
// matching pathname by itself supplies no such join.
//
// StoppedThrough instead requires independent proof that the original
// invocation stopped, a complete tail, and exclusion of replacement,
// transfer and concurrent writers. Failed observation is insufficient.
// Recheck must freshly confirm the same admission, including authority, the
// selected closure and the applicable live or stopped source proof.
type EvidenceSource struct {
	Target         Target
	Dotdir         string
	Executable     string
	Directory      *os.File
	Journal        *os.File
	Live           *sessionview.State
	StoppedThrough Bound
	Recheck        func(context.Context) error
}

// EvidenceReader supplies the passive Stop callbacks. VerifyHelper must
// positively identify the trusted immutable selected executable as supporting
// internal Stop evidence v1. The caller cannot qualify an older executable by
// probing it with the private command.
type EvidenceReader struct {
	Admit        func(context.Context, Target) (EvidenceSource, error)
	VerifyHelper func(context.Context, string) error
	// AdmitPredecessor applies only to a sealed transfer from a different
	// executable. The caller must have verified the exact writer interval.
	AdmitPredecessor func(ownerlaunch.StoppedJournalSnapshot) bool
}

// VerifyChain verifies exact committed coordinates on the admitted source.
// This is structural chain evidence. Legacy JSONL starts at the caller's
// authenticated lower record and does not establish earlier replay.
func (r EvidenceReader) VerifyChain(ctx context.Context, target Target, from, through Bound) error {
	if !validBound(from) || !follows(from, through) {
		return ErrConflict
	}
	_, err := r.read(ctx, target, from, through, "")
	return err
}

// VerifyTransferChain compares the seals of admitted predecessor writers on
// the current writer's already admitted files. A zero through uses the
// authenticated ceiling. Each distinct seal is verified on those descriptors.
func (r EvidenceReader) VerifyTransferChain(ctx context.Context, target Target, from Bound,
	seals []ownerlaunch.StoppedJournalSnapshot, through Bound,
) error {
	if !target.valid() || !validBound(from) || len(seals) == 0 || r.Admit == nil || r.VerifyHelper == nil {
		return ErrHeld
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := r.Admit(ctx, target)
	if source.Directory != nil {
		defer source.Directory.Close()
	}
	if source.Journal != nil {
		defer source.Journal.Close()
	}
	if err != nil || source.Target != target || source.Live == nil || source.Recheck == nil ||
		!absoluteEvidencePath(source.Dotdir) || !absoluteEvidencePath(source.Executable) {
		return evidenceHold(ctx)
	}
	ceiling, ok := source.ceiling()
	if !ok {
		return ErrHeld
	}
	if through == (Bound{}) {
		through = ceiling
	}
	pins, ok := source.pins(ceiling)
	if !ok {
		return ErrHeld
	}
	var lock unix.Stat_t
	if unix.Fstatat(int(source.Directory.Fd()), "lock", &lock, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return ErrHeld
	}
	lockID, ok := evidenceFileIdentity(lock, unix.S_IFREG)
	if !ok {
		return ErrHeld
	}
	previous := from
	for _, seal := range seals {
		cut := Bound{Sequence: seal.Sequence, End: seal.End, SHA256: seal.SHA256}
		if seal.Owner.SessionID != target.Owner.SessionID || seal.Dotdir != source.Dotdir ||
			seal.Executable != source.Executable && (r.AdmitPredecessor == nil || !r.AdmitPredecessor(seal)) ||
			evidenceIdentity(seal.Directory) != pins.directory ||
			evidenceIdentity(seal.Journal) != pins.journal || evidenceIdentity(seal.Lock) != lockID ||
			!follows(previous, cut) || !follows(cut, through) {
			return ErrConflict
		}
		if previous != cut {
			if _, err := readEvidenceSource(ctx, source, previous, cut, ceiling, "", r.VerifyHelper); err != nil {
				return err
			}
			previous = cut
		}
	}
	if previous != through || previous == from {
		if _, err := readEvidenceSource(ctx, source, previous, through, ceiling, "", r.VerifyHelper); err != nil {
			return err
		}
	}
	if unix.Fstatat(int(source.Directory.Fd()), "lock", &lock, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return ErrHeld
	}
	if current, ok := evidenceFileIdentity(lock, unix.S_IFREG); !ok || current != lockID {
		return ErrConflict
	}
	return ctx.Err()
}

// ReadTerminal verifies the selected turn transition through a freshly
// admitted upper bound. The caller supplies the original observed active turn
// at initial. Full semantic replay and ingress attribution require other
// evidence. Unsupported legacy shapes leave Stop held.
func (r EvidenceReader) ReadTerminal(ctx context.Context, target Target, turn string, initial Bound) (Terminal, error) {
	if !validBound(initial) || !lowerHex(turn, 32) {
		return Terminal{}, ErrConflict
	}
	return r.read(ctx, target, initial, Bound{}, turn)
}

func (r EvidenceReader) read(ctx context.Context, target Target, from, through Bound, turn string) (Terminal, error) {
	if !target.valid() || r.Admit == nil || r.VerifyHelper == nil {
		return Terminal{}, ErrHeld
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Terminal{}, err
	}
	source, err := r.Admit(ctx, target)
	if source.Directory != nil {
		defer source.Directory.Close()
	}
	if source.Journal != nil {
		defer source.Journal.Close()
	}
	if err != nil || source.Target != target || source.Recheck == nil ||
		!absoluteEvidencePath(source.Dotdir) || !absoluteEvidencePath(source.Executable) {
		return Terminal{}, evidenceHold(ctx)
	}
	ceiling, ok := source.ceiling()
	if !ok {
		return Terminal{}, ErrHeld
	}
	if turn != "" {
		through = ceiling
	}
	return readEvidenceSource(ctx, source, from, through, ceiling, turn, r.VerifyHelper)
}

// VerifyIdleJournalChain proves that the exact sampled cut precedes the final
// cut on the same live writer. The lifecycle caller owns admission throughout.
// This helper establishes structural continuity only.
func VerifyIdleJournalChain(ctx context.Context, sampled, final ownerlaunch.StoppedJournalSnapshot,
	controlGroup string, check func(context.Context, string) error,
) error {
	from := Bound{Sequence: sampled.Sequence, End: sampled.End, SHA256: sampled.SHA256}
	through := Bound{Sequence: final.Sequence, End: final.End, SHA256: final.SHA256}
	original := sampled
	original.Sequence, original.End, original.SHA256 = final.Sequence, final.End, final.SHA256
	if original != final || !validBound(from) || !follows(from, through) || check == nil {
		return ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	if err := check(ctx, final.Executable); err != nil {
		return evidenceHold(ctx)
	}
	directory, journal, state, recheck, err := ownerlaunch.OpenStopJournal(ctx, final.Dotdir, final.Executable, final.Owner, controlGroup)
	if err != nil {
		return evidenceHold(ctx)
	}
	defer directory.Close()
	defer journal.Close()
	target := Target{Owner: final.Owner}
	bound, valid := target.observation(state)
	if !valid || state.Active || bound != through {
		return ErrConflict
	}
	checkSource := func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		dirID, _, dirOK := evidenceDescriptor(directory, unix.S_IFDIR)
		fileID, _, fileOK := evidenceDescriptor(journal, unix.S_IFREG)
		if !dirOK || !fileOK || dirID != evidenceIdentity(final.Directory) || fileID != evidenceIdentity(final.Journal) {
			return ErrConflict
		}
		current, err := ownerlaunch.SnapshotStoppedJournal(ctx, final.JournalSnapshot, controlGroup)
		if err != nil || current != final {
			return ErrConflict
		}
		return check(ctx, final.Executable)
	}
	if err := checkSource(ctx); err != nil {
		return err
	}
	source := EvidenceSource{Target: target, Dotdir: final.Dotdir, Executable: final.Executable,
		Directory: directory, Journal: journal, Recheck: checkSource}
	_, err = readEvidenceSource(ctx, source, from, through, through, "", check)
	return err
}

// VerifyUpdateJournalPrefix checks the sealed cut on the live successor's
// actual files even if work has appended since release. The caller has
// already proved the exact held/released Update identity.
func VerifyUpdateJournalPrefix(ctx context.Context, sealed, current ownerlaunch.StoppedJournalSnapshot,
	controlGroup string, check func(context.Context, string) error, openVerifier func(context.Context) (string, error),
) error {
	from := Bound{Sequence: sealed.Sequence, End: sealed.End, SHA256: sealed.SHA256}
	if sealed.Owner.SessionID != current.Owner.SessionID || sealed.Owner.InstanceID == current.Owner.InstanceID ||
		sealed.Dotdir != current.Dotdir || sealed.Directory != current.Directory ||
		sealed.Lock != current.Lock || sealed.Journal != current.Journal || !validBound(from) || check == nil {
		return ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	if err := check(ctx, current.Executable); err != nil {
		return err
	}
	idle, active, state, err := ownerlaunch.PinHistoryJournal(ctx, current.Dotdir, current.Executable, current.Owner, controlGroup)
	if err != nil {
		return err
	}
	var pin interface {
		EvidenceFiles() (*os.File, *os.File, error)
		Close()
	} = idle
	recheck := idle.RecheckFiles
	if active != nil {
		pin, recheck = active, active.Recheck
	}
	defer pin.Close()
	directory, journal, err := pin.EvidenceFiles()
	if err != nil {
		return err
	}
	defer directory.Close()
	defer journal.Close()
	target := Target{Owner: current.Owner}
	ceiling, valid := target.observation(state)
	if !valid || !follows(from, ceiling) {
		return ErrConflict
	}
	recheckCut := func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		dirID, _, dirOK := evidenceDescriptor(directory, unix.S_IFDIR)
		fileID, _, fileOK := evidenceDescriptor(journal, unix.S_IFREG)
		var lock unix.Stat_t
		if !dirOK || !fileOK || dirID != evidenceIdentity(sealed.Directory) || fileID != evidenceIdentity(sealed.Journal) ||
			unix.Fstatat(int(directory.Fd()), "lock", &lock, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return ErrConflict
		}
		lockID, ok := evidenceFileIdentity(lock, unix.S_IFREG)
		if !ok || lockID != evidenceIdentity(sealed.Lock) {
			return ErrConflict
		}
		return check(ctx, current.Executable)
	}
	source := EvidenceSource{Target: target, Dotdir: current.Dotdir, Executable: current.Executable,
		Directory: directory, Journal: journal, Recheck: recheckCut}
	return readUpdateJournalPrefix(ctx, source, from, ceiling, check, openVerifier)
}

// The ordinary Stop reader caps even a single sealed boundary. Only a
// qualified Full update can use the passive verifier for a larger binary
// journal. Its executable never supplies the live worker's identity.
func readUpdateJournalPrefix(ctx context.Context, source EvidenceSource, from, ceiling Bound,
	check func(context.Context, string) error, openVerifier func(context.Context) (string, error),
) error {
	if from.End <= evidencePrefixMax {
		_, err := readEvidenceSource(ctx, source, from, from, ceiling, "", check)
		return err
	}
	if !validBound(from) || !follows(from, ceiling) {
		return ErrConflict
	}
	if openVerifier == nil || check(ctx, source.Executable) != nil {
		return ErrHeld
	}
	verifier, err := openVerifier(ctx)
	if err != nil || !absoluteEvidencePath(verifier) {
		return errors.Join(ErrHeld, err)
	}
	pins, ok := source.pins(ceiling)
	if !ok || pins.name != "journal.bin" {
		return ErrConflict
	}
	source.Executable = verifier
	_, err = readPinnedEvidence(ctx, source, pins, from, from, ceiling, "")
	return err
}

func readEvidenceSource(ctx context.Context, source EvidenceSource, from, through, ceiling Bound, turn string,
	verifyHelper func(context.Context, string) error,
) (Terminal, error) {
	if !follows(from, through) || !follows(through, ceiling) {
		return Terminal{}, ErrConflict
	}
	if from.End > evidencePrefixMax || through.End-from.End > evidenceRangeMax ||
		through.Sequence-from.Sequence > evidenceRecordsMax {
		return Terminal{}, ErrHeld
	}
	if err := verifyHelper(ctx, source.Executable); err != nil {
		return Terminal{}, evidenceHold(ctx)
	}
	pins, ok := source.pins(ceiling)
	if !ok {
		return Terminal{}, ErrConflict
	}
	return readPinnedEvidence(ctx, source, pins, from, through, ceiling, turn)
}

func readPinnedEvidence(ctx context.Context, source EvidenceSource, pins evidencePins, from, through, ceiling Bound, turn string) (Terminal, error) {
	req := evidenceRequest{Directory: pins.directory, Journal: pins.journal,
		From: wireEvidenceBound(from), Through: wireEvidenceBound(through), TurnID: turn}
	result, err := runEvidence(ctx, source, req, from, through)
	if err != nil {
		return Terminal{}, err
	}
	if err := source.Recheck(ctx); err != nil {
		return Terminal{}, evidenceHold(ctx)
	}
	if current, ok := source.pins(ceiling); !ok || current != pins {
		return Terminal{}, ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return Terminal{}, err
	}
	return result, nil
}

func (s EvidenceSource) ceiling() (Bound, bool) {
	if s.Live != nil {
		if s.StoppedThrough != (Bound{}) {
			return Bound{}, false
		}
		return s.Target.observation(*s.Live)
	}
	return s.StoppedThrough, validBound(s.StoppedThrough)
}

func absoluteEvidencePath(path string) bool {
	return path != "/" && filepath.IsAbs(path) && filepath.Clean(path) == path
}

type evidenceIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type evidencePins struct {
	directory evidenceIdentity
	journal   evidenceIdentity
	name      string
}

func evidenceFileIdentity(stat unix.Stat_t, kind uint32) (evidenceIdentity, bool) {
	id := evidenceIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}
	// The native JSON decoder accepts signed 64-bit integers only.
	return id, id.Device <= math.MaxInt64 && id.Inode > 0 && id.Inode <= math.MaxInt64 &&
		stat.Mode&unix.S_IFMT == kind && stat.Mode&0o077 == 0 &&
		stat.Uid == uint32(os.Geteuid())
}

func evidenceDescriptor(file *os.File, kind uint32) (evidenceIdentity, unix.Stat_t, bool) {
	var stat unix.Stat_t
	if file == nil {
		return evidenceIdentity{}, stat, false
	}
	fd := file.Fd()
	flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil || flags&(unix.O_ACCMODE|unix.O_PATH) != unix.O_RDONLY ||
		unix.Fstat(int(fd), &stat) != nil {
		return evidenceIdentity{}, stat, false
	}
	id, ok := evidenceFileIdentity(stat, kind)
	return id, stat, ok
}

func (s EvidenceSource) pins(ceiling Bound) (evidencePins, bool) {
	var pins evidencePins
	dir, _, ok := evidenceDescriptor(s.Directory, unix.S_IFDIR)
	if !ok {
		return pins, false
	}
	journal, file, ok := evidenceDescriptor(s.Journal, unix.S_IFREG)
	if !ok || file.Size < int64(ceiling.End) {
		return pins, false
	}
	var named unix.Stat_t
	path := filepath.Join(s.Dotdir, "sessions", s.Target.Owner.SessionID)
	if unix.Lstat(path, &named) != nil {
		return pins, false
	}
	if id, valid := evidenceFileIdentity(named, unix.S_IFDIR); !valid || id != dir {
		return pins, false
	}
	name := "journal.bin"
	dfd := int(s.Directory.Fd())
	err := unix.Fstatat(dfd, name, &named, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		name = "events.jsonl"
		err = unix.Fstatat(dfd, name, &named, unix.AT_SYMLINK_NOFOLLOW)
	}
	id, valid := evidenceFileIdentity(named, unix.S_IFREG)
	if err != nil || !valid || id != journal {
		return pins, false
	}
	return evidencePins{dir, journal, name}, true
}

type wireEvidenceBound struct {
	Sequence uint64 `json:"seq"`
	End      uint64 `json:"end"`
	SHA256   string `json:"sha256"`
}

type evidenceRequest struct {
	Directory evidenceIdentity  `json:"directory"`
	Journal   evidenceIdentity  `json:"journal"`
	From      wireEvidenceBound `json:"from"`
	Through   wireEvidenceBound `json:"through"`
	TurnID    string            `json:"turn_id,omitempty"`
}

type evidenceFrame struct {
	data     [evidenceFrameLimit]byte
	used     int
	overflow bool
}

func (f *evidenceFrame) Write(p []byte) (int, error) {
	if len(p) > len(f.data)-f.used {
		f.overflow = true
		return 0, io.ErrShortWrite
	}
	f.used += copy(f.data[f.used:], p)
	return len(p), nil
}

func evidenceHold(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrHeld
}

func runEvidence(ctx context.Context, source EvidenceSource, req evidenceRequest, from, through Bound) (Terminal, error) {
	input, err := json.Marshal(req)
	if err != nil || len(input) > evidenceFrameLimit {
		return Terminal{}, ErrConflict
	}
	var output evidenceFrame
	cmd := exec.CommandContext(ctx, source.Executable, "--internal-stop-evidence-v1",
		source.Dotdir, source.Target.Owner.SessionID)
	cmd.Dir, cmd.Env = "/", []string{}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &output
	// Leave stderr on the null device. Wait reaps the child, and WaitDelay
	// bounds cleanup even if a stray pipe holder survives the process exit.
	cmd.WaitDelay = evidencePipeDelay
	err = cmd.Run()
	if ctx.Err() != nil {
		return Terminal{}, ctx.Err()
	}
	if output.overflow {
		return Terminal{}, ErrHeld
	}
	frame := output.data[:output.used]
	if !utf8.Valid(frame) || len(frame) == 0 || frame[len(frame)-1] != '\n' ||
		bytes.ContainsAny(frame[:len(frame)-1], "\r\n") {
		return Terminal{}, ErrHeld
	}
	fields := evidenceObject(frame)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 && len(fields) == 2 &&
			evidenceValue[string](fields["type"]) == "error" {
			switch evidenceValue[string](fields["code"]) {
			case "custody", "invalid_chain":
				return Terminal{}, ErrConflict
			case "absent", "unsupported", "limit":
				return Terminal{}, ErrHeld
			}
		}
		return Terminal{}, ErrHeld
	}
	return decodeEvidence(fields, source.Target.Owner.SessionID, req, from, through)
}

func decodeEvidence(fields map[string]json.RawMessage, id string, req evidenceRequest, from, through Bound) (Terminal, error) {
	size := 6
	if req.TurnID != "" {
		size++
	}
	if len(fields) != size || evidenceValue[string](fields["type"]) != "verified" ||
		evidenceValue[string](fields["session_id"]) != id ||
		!sameEvidenceIdentity(fields["directory"], req.Directory) ||
		!sameEvidenceIdentity(fields["journal"], req.Journal) ||
		!sameEvidenceBound(fields["from"], req.From) ||
		!sameEvidenceBound(fields["through"], req.Through) {
		return Terminal{}, ErrConflict
	}
	if req.TurnID == "" {
		return Terminal{}, nil
	}
	terminal := evidenceObject(fields["terminal"])
	if len(terminal) != 5 || !evidenceString(terminal["origin"]) || !evidenceString(terminal["reason"]) {
		return Terminal{}, ErrConflict
	}
	result := Terminal{TurnID: evidenceValue[string](terminal["turn_id"]),
		Kind: evidenceValue[TerminalKind](terminal["kind"]), Sequence: evidenceValue[uint64](terminal["sequence"]),
		Through: through, Origin: evidenceValue[string](terminal["origin"]), Reason: evidenceValue[string](terminal["reason"])}
	if !result.valid(req.TurnID, from) {
		return Terminal{}, ErrConflict
	}
	return result, nil
}

func sameEvidenceIdentity(raw json.RawMessage, id evidenceIdentity) bool {
	f := evidenceObject(raw)
	var device *uint64
	return len(f) == 2 && json.Unmarshal(f["device"], &device) == nil && device != nil &&
		*device == id.Device && evidenceValue[uint64](f["inode"]) == id.Inode
}

func sameEvidenceBound(raw json.RawMessage, b wireEvidenceBound) bool {
	f := evidenceObject(raw)
	return len(f) == 3 && evidenceValue[uint64](f["seq"]) == b.Sequence &&
		evidenceValue[uint64](f["end"]) == b.End && evidenceValue[string](f["sha256"]) == b.SHA256
}

func evidenceValue[T ~string | uint64](raw json.RawMessage) T {
	var value T
	if json.Unmarshal(raw, &value) != nil {
		var zero T
		return zero
	}
	return value
}

func evidenceString(raw json.RawMessage) bool {
	var value *string
	return json.Unmarshal(raw, &value) == nil && value != nil
}

// Decode case-sensitive keys and reject duplicates, including inside the
// admission identities and terminal. Each caller requires the exact shape.
func evidenceObject(raw []byte) map[string]json.RawMessage {
	return evidenceObjectLimit(raw, 8)
}

func evidenceObjectLimit(raw []byte, limit int) map[string]json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[key] != nil || len(fields) == limit || dec.Decode(&value) != nil {
			return nil
		}
		fields[key] = value
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return fields
}

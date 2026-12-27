package stop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const evidenceCanary = "private journal or child diagnostic"

type evidenceFixture struct {
	t          *testing.T
	root       string
	directory  string
	journal    string
	executable string
	requestLog string
	from       Bound
	through    Bound
	target     Target
	calls      [3]int
	files      []*os.File
}

func newEvidenceFixture(t *testing.T) *evidenceFixture {
	t.Helper()
	f := &evidenceFixture{t: t, root: t.TempDir(), target: fixtureTarget(t),
		from: boundary(10), through: boundary(12)}
	f.directory = filepath.Join(f.root, "sessions", f.target.Owner.SessionID)
	f.journal = filepath.Join(f.directory, "journal.bin")
	f.executable, f.requestLog = filepath.Join(f.root, "helper"), filepath.Join(f.root, "request")
	if err := os.MkdirAll(f.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.journal, bytes.Repeat([]byte{0}, 2000), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *evidenceFixture) open(path string) *os.File {
	f.t.Helper()
	file, err := os.Open(path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.files = append(f.files, file)
	f.t.Cleanup(func() { _ = file.Close() })
	return file
}

func (f *evidenceFixture) source() EvidenceSource {
	return EvidenceSource{Target: f.target, Dotdir: f.root, Executable: f.executable,
		Directory: f.open(f.directory), Journal: f.open(f.journal),
		Live: &sessionview.State{Sequence: f.through.Sequence, End: f.through.End, SHA256: f.through.SHA256,
			ActiveGoals: sessionview.ActiveGoals{Owner: f.target.native()}},
		Recheck: func(context.Context) error {
			f.calls[2]++
			return nil
		}}
}

func (f *evidenceFixture) reader() EvidenceReader {
	return EvidenceReader{
		Admit: func(_ context.Context, target Target) (EvidenceSource, error) {
			f.calls[0]++
			if target != f.target {
				f.t.Fatal("adapter requested a different target")
			}
			return f.source(), nil
		},
		VerifyHelper: func(_ context.Context, path string) error {
			f.calls[1]++
			if path != f.executable {
				f.t.Fatal("adapter selected a different executable")
			}
			return nil
		},
	}
}

func (f *evidenceFixture) script(body string) {
	f.t.Helper()
	// Temp paths created by the test runner need no interpolation by the shell.
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := "#!/bin/sh\n" +
		"[ \"$#\" = 3 ] && [ \"$1\" = --internal-stop-evidence-v1 ] && " +
		"[ \"$2\" = " + quote(f.root) + " ] && [ \"$3\" = " + quote(f.target.Owner.SessionID) + " ] || exit 3\n" +
		"IFS= read -r input || :\n" +
		"printf '%s' \"$input\" > " + quote(f.requestLog) + "\n" +
		"printf '%s\\n' " + quote(evidenceCanary) + " >&2\n" + body + "\n"
	if err := os.WriteFile(f.executable, []byte(script), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

func pathIdentity(t *testing.T, path string) evidenceIdentity {
	t.Helper()
	var info unix.Stat_t
	if err := unix.Stat(path, &info); err != nil {
		t.Fatal(err)
	}
	return evidenceIdentity{Device: uint64(info.Dev), Inode: info.Ino}
}

func (f *evidenceFixture) response(targetTurn string, through Bound) map[string]any {
	result := map[string]any{"type": "verified", "session_id": f.target.Owner.SessionID,
		"directory": pathIdentity(f.t, f.directory), "journal": pathIdentity(f.t, f.journal),
		"from": wireEvidenceBound(f.from), "through": wireEvidenceBound(through)}
	if targetTurn != "" {
		result["terminal"] = map[string]any{"turn_id": targetTurn, "kind": TurnInterrupted,
			"sequence": f.from.Sequence + 1, "origin": "user", "reason": "cancelled"}
	}
	return result
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func (f *evidenceFixture) reply(frame string, exit int) {
	f.t.Helper()
	f.script("printf '%s\\n' '" + strings.ReplaceAll(frame, "'", "'\\''") +
		"'\nexit " + strconv.Itoa(exit))
}

func (f *evidenceFixture) assertClosed() {
	f.t.Helper()
	for _, file := range f.files {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			f.t.Errorf("adapter left an admitted descriptor open: %v", err)
		}
	}
}

func TestEvidenceCallbacksScopeAndCeiling(t *testing.T) {
	f := newEvidenceFixture(t)
	reader := f.reader()
	cut := boundary(11)
	f.reply(string(mustJSON(t, f.response("", cut))), 0)
	if err := reader.VerifyChain(t.Context(), f.target, f.from, cut); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(f.requestLog)
	var sent evidenceRequest
	if err != nil || json.Unmarshal(raw, &sent) != nil {
		t.Fatal("missing chain request")
	}
	if sent != (evidenceRequest{Directory: pathIdentity(t, f.directory), Journal: pathIdentity(t, f.journal),
		From: wireEvidenceBound(f.from), Through: wireEvidenceBound(cut)}) {
		t.Fatal("chain request did not retain the exact interval")
	}
	f.reply(string(mustJSON(t, f.response(turn, f.through))), 0)
	got, err := reader.ReadTerminal(t.Context(), f.target, turn, f.from)
	want := Terminal{TurnID: turn, Kind: TurnInterrupted, Sequence: 11,
		Through: f.through, Origin: "user", Reason: "cancelled"}
	if err != nil || got != want {
		t.Fatalf("read terminal = %+v, %v", got, err)
	}
	raw, err = os.ReadFile(f.requestLog)
	if err != nil || json.Unmarshal(raw, &sent) != nil ||
		sent.TurnID != turn || sent.Through != wireEvidenceBound(f.through) {
		t.Fatal("terminal request did not freeze the original turn and fresh ceiling")
	}
	if f.calls != ([3]int{2, 2, 2}) {
		t.Fatalf("admission, compatibility, recheck calls = %v", f.calls)
	}
	f.assertClosed()
}

func TestEvidencePreflightAndFinalCustody(t *testing.T) {
	for _, name := range []string{
		"admission denial", "missing compatibility", "predecessor", "wrong target",
		"no custody", "ambiguous custody", "successor live state", "foreign descriptor",
		"writable descriptor", "ceiling below request", "caller final denial",
		"journal replaced", "directory replaced",
	} {
		t.Run(name, func(t *testing.T) {
			f := newEvidenceFixture(t)
			f.reply(string(mustJSON(t, f.response(turn, f.through))), 0)
			reader := f.reader()
			admit := reader.Admit
			reader.Admit = func(ctx context.Context, target Target) (EvidenceSource, error) {
				source, err := admit(ctx, target)
				switch name {
				case "admission denial":
					return source, errors.New(evidenceCanary)
				case "wrong target":
					source.Target.BindingRevision++
				case "no custody":
					source.Live = nil
				case "ambiguous custody":
					source.StoppedThrough = f.through
				case "successor live state":
					source.Live.ActiveGoals.Owner.InstanceID = strings.Repeat("0", 32)
				case "foreign descriptor":
					source.Journal = source.Directory
					_ = f.files[1].Close()
				case "writable descriptor":
					_ = source.Journal.Close()
					source.Journal, err = os.OpenFile(f.journal, os.O_RDWR, 0)
					if err != nil {
						t.Fatal(err)
					}
					f.files = append(f.files, source.Journal)
				case "caller final denial", "journal replaced", "directory replaced":
					source.Recheck = func(context.Context) error {
						f.calls[2]++
						switch name {
						case "caller final denial":
							return errors.New(evidenceCanary)
						case "journal replaced":
							copyFixtureJournal(t, f.journal)
						case "directory replaced":
							if err := os.Rename(f.directory, f.directory+".original"); err != nil {
								t.Fatal(err)
							}
							if err := os.Mkdir(f.directory, 0o700); err != nil {
								t.Fatal(err)
							}
						}
						return nil
					}
				}
				return source, err
			}
			if name == "missing compatibility" {
				reader.VerifyHelper = nil
			}
			if name == "predecessor" {
				reader.VerifyHelper = func(context.Context, string) error { return errors.New(evidenceCanary) }
			}
			var terminal Terminal
			var err error
			if name == "ceiling below request" {
				err = reader.VerifyChain(t.Context(), f.target, f.from, boundary(13))
			} else {
				terminal, err = reader.ReadTerminal(t.Context(), f.target, turn, f.from)
			}
			if terminal != (Terminal{}) || err == nil || strings.Contains(err.Error(), evidenceCanary) {
				t.Fatalf("unproved evidence = %+v, %v", terminal, err)
			}
			final := name == "caller final denial" || name == "journal replaced" || name == "directory replaced"
			if _, err := os.Stat(f.requestLog); (final && err != nil) || (!final && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("wrong child execution count: %v", err)
			}
			f.assertClosed()
		})
	}
}

func copyFixtureJournal(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceRejectsReplyShapesAndPrivateDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(string) string
		exit int
	}{
		{"second frame", func(s string) string { return s + "\n" + s }, 0},
		{"partial", func(s string) string { return s[:len(s)-1] }, 0},
		{"oversize", func(s string) string { return s + strings.Repeat(" ", evidenceFrameLimit) }, 0},
		{"extra field", func(s string) string { return s[:len(s)-1] + ",\"message\":\"private\"}" }, 0},
		{"duplicate", func(s string) string { return `{"type":"verified",` + s[1:] }, 0},
		{"nested duplicate", func(s string) string { return strings.Replace(s, `"reason":`, `"reason":"cancelled","reason":`, 1) }, 0},
		{"foreign turn", func(s string) string { return strings.Replace(s, turn, strings.Repeat("0", 32), 1) }, 0},
		{"foreign bound", func(s string) string { return strings.Replace(s, `"end":1200`, `"end":1201`, 1) }, 0},
		{"null origin", func(s string) string { return strings.Replace(s, `"origin":"user"`, `"origin":null`, 1) }, 0},
		{"private kind", func(s string) string { return strings.Replace(s, string(TurnInterrupted), evidenceCanary, 1) }, 0},
		{"successful frame on error", func(s string) string { return s }, 2},
		{"unsupported shape", func(string) string { return `{"type":"error","code":"unsupported"}` }, 2},
		{"unsupported error detail", func(string) string {
			return `{"type":"error","code":"unsupported","detail":"` + evidenceCanary + `"}`
		}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newEvidenceFixture(t)
			f.reply(test.edit(string(mustJSON(t, f.response(turn, f.through)))), test.exit)
			got, err := f.reader().ReadTerminal(t.Context(), f.target, turn, f.from)
			if got != (Terminal{}) || err == nil || strings.Contains(err.Error(), evidenceCanary) ||
				f.calls != ([3]int{1, 1, 0}) {
				t.Fatalf("unproved reply = %+v, %v, calls %v", got, err, f.calls)
			}
			f.assertClosed()
		})
	}
}

func TestEvidenceRejectsUnrepresentableAndOverBudgetInputs(t *testing.T) {
	f := newEvidenceFixture(t)
	reader := f.reader()
	tooLarge := f.from
	tooLarge.Sequence = math.MaxInt64 + 1
	if err := reader.VerifyChain(t.Context(), f.target, tooLarge, tooLarge); err == nil || f.calls[0] != 0 {
		t.Fatal("unrepresentable bound attempted admission")
	}
	if _, ok := evidenceFileIdentity(unix.Stat_t{Dev: 1, Ino: math.MaxInt64 + 1,
		Uid: uint32(os.Geteuid()), Mode: unix.S_IFREG | 0o600}, unix.S_IFREG); ok {
		t.Fatal("unrepresentable inode qualified")
	}
	f.through = boundary(f.from.Sequence + evidenceRecordsMax + 1)
	if _, err := reader.ReadTerminal(t.Context(), f.target, turn, f.from); !errors.Is(err, ErrHeld) ||
		f.calls != ([3]int{1, 0, 0}) {
		t.Fatalf("record limit did not hold before execution: %v", err)
	}
	f.assertClosed()
}

func TestUpdatePrefixUsesQualifiedReaderOnlyAboveStopLimit(t *testing.T) {
	ctx := t.Context()
	f := newEvidenceFixture(t)
	f.from.End = evidencePrefixMax
	f.through.End = evidencePrefixMax + 4096
	if err := os.Truncate(f.journal, int64(f.through.End)); err != nil {
		t.Fatal(err)
	}
	source := f.source()
	check := f.reader().VerifyHelper
	f.reply(string(mustJSON(t, f.response("", f.from))), 0)
	if err := readUpdateJournalPrefix(ctx, source, f.from, f.through, check, nil); err != nil {
		t.Fatal(err)
	}
	f.from.End++
	if err := readUpdateJournalPrefix(ctx, source, f.from, f.through, check, nil); !errors.Is(err, ErrHeld) {
		t.Fatalf("unqualified large prefix: %v", err)
	}
	if err := f.reader().VerifyChain(ctx, f.target, f.from, f.from); !errors.Is(err, ErrHeld) {
		t.Fatalf("changed ordinary Stop limit: %v", err)
	}
	verifier := filepath.Join(f.root, "verifier")
	open := func(context.Context) (string, error) { return verifier, nil }
	f.reply(string(mustJSON(t, f.response("", f.from))), 0)
	if err := os.Rename(f.executable, verifier); err != nil {
		t.Fatal(err)
	}
	if err := readUpdateJournalPrefix(ctx, source, f.from, f.through, check, open); err != nil {
		t.Fatal(err)
	}
	var request evidenceRequest
	raw, err := os.ReadFile(f.requestLog)
	if err != nil || json.Unmarshal(raw, &request) != nil || request.From != wireEvidenceBound(f.from) ||
		request.From != request.Through || request.TurnID != "" || f.calls[2] != 2 {
		t.Fatal("expected the exact sealed cut and a fresh custody check")
	}
	crossed := f.from
	crossed.End++
	if err := readUpdateJournalPrefix(ctx, source, crossed, f.through, check, open); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted a crossed receipt: %v", err)
	}
	source.Recheck = func(context.Context) error { return ErrConflict }
	if err := readUpdateJournalPrefix(ctx, source, f.from, f.through, check, open); !errors.Is(err, ErrHeld) {
		t.Fatalf("lost custody after read: %v", err)
	}
	if err := os.Rename(f.journal, filepath.Join(f.directory, "events.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := readUpdateJournalPrefix(ctx, source, f.from, f.through, check, open); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted large legacy journal: %v", err)
	}
}

func TestEvidenceDeadlineReapsChild(t *testing.T) {
	f := newEvidenceFixture(t)
	pidPath := filepath.Join(f.root, "pid")
	f.script("printf '%s' \"$$\" > '" + pidPath + "'\nwhile :; do :; done")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := f.reader().ReadTerminal(ctx, f.target, turn, f.from)
	if got != (Terminal{}) || !errors.Is(err, context.DeadlineExceeded) || f.calls[2] != 0 {
		t.Fatalf("deadline = %+v, %v, calls %v", got, err, f.calls)
	}
	pid, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(string(pid))
	if err != nil || p <= 0 || !errors.Is(unix.Kill(p, 0), unix.ESRCH) {
		t.Fatal("helper process still exists after the adapter returned")
	}
	f.assertClosed()
}

func TestEvidencePublishedNativeHelper(t *testing.T) {
	executable, seeder := os.Getenv("SNAG_TEST_STOP_EVIDENCE_HELPER"), os.Getenv("SNAG_TEST_STOP_EVIDENCE_STORE")
	if executable == "" && seeder == "" {
		t.Skip("set exact native Stop helper and store fixture executable for parity check")
	}
	if !absoluteEvidencePath(executable) || !absoluteEvidencePath(seeder) {
		t.Fatal("both native fixture executables must be supplied as exact absolute paths")
	}
	f := newEvidenceFixture(t)
	dotdir := filepath.Join(f.root, "legacy")
	cmd := exec.CommandContext(t.Context(), seeder, "--create-legacy", dotdir, f.root,
		"default", "fixture", "medium")
	cmd.Env = []string{}
	created, err := cmd.Output()
	if err != nil {
		t.Fatalf("create disposable original source: %v", err)
	}
	id := strings.TrimSpace(string(created))
	f.target.Owner.SessionID, f.target.Execution.Conversation.NativeID = id, id
	f.root, f.executable = dotdir, executable
	f.directory = filepath.Join(dotdir, "sessions", id)
	f.journal = filepath.Join(f.directory, "events.jsonl")
	f.from = appendEvidenceLegacy(t, f.journal, "turn_started", map[string]any{
		"turn_id": turn, "turn_number": 1, "text": evidenceCanary, "cwd": filepath.Dir(dotdir),
		"input_kind": "direct", "queue_id": nil, "queue_seq": nil, "read_only": false,
		"instructions": []string{},
		"config": map[string]any{"provider": "default", "model": "fixture", "effort": "medium",
			"max_parallel_commands": 4, "parallel_tool_calls": true},
	})
	f.through = appendEvidenceLegacy(t, f.journal, "turn_failed", map[string]any{
		"turn_id": turn, "class": "provider", "message": evidenceCanary,
	})
	baseline, err := os.ReadFile(f.journal)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := os.ReadDir(f.directory)
	if err != nil {
		t.Fatal(err)
	}
	reader := f.reader()
	admit := reader.Admit
	reader.Admit = func(ctx context.Context, target Target) (EvidenceSource, error) {
		source, err := admit(ctx, target)
		// In this disposable fixture we own every writer and closed the seed.
		source.Live, source.StoppedThrough = nil, f.through
		return source, err
	}
	if err := reader.VerifyChain(t.Context(), f.target, f.from, f.through); err != nil {
		t.Fatal(err)
	}
	got, err := reader.ReadTerminal(t.Context(), f.target, turn, f.from)
	if got != (Terminal{TurnID: turn, Kind: TurnFailed, Sequence: f.through.Sequence, Through: f.through}) || err != nil {
		t.Fatalf("real helper result = %+v, %v", got, err)
	}
	after, err := os.ReadFile(f.journal)
	names, listErr := os.ReadDir(f.directory)
	if err != nil || listErr != nil || !bytes.Equal(after, baseline) || !reflect.DeepEqual(entryNames(names), entryNames(inventory)) {
		t.Fatal("passive helper changed the original fixture")
	}
	f.through = appendEvidenceLegacy(t, f.journal, "future_turn_metadata",
		map[string]any{"message": evidenceCanary})
	got, err = reader.ReadTerminal(t.Context(), f.target, turn, f.from)
	if got != (Terminal{}) || !errors.Is(err, ErrHeld) {
		t.Fatalf("real helper returned unsupported legacy proof: %+v, %v", got, err)
	}
	f.assertClosed()
}

func appendEvidenceLegacy(t *testing.T, path, kind string, data map[string]any) Bound {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	records := bytes.Split(bytes.TrimSuffix(before, []byte{'\n'}), []byte{'\n'})
	var last struct {
		Sequence   uint64  `json:"seq"`
		Session    string  `json:"session_id"`
		Hash       string  `json:"event_sha256"`
		Time       uint64  `json:"time_ms"`
		Version    uint64  `json:"v"`
		Checkpoint *uint64 `json:"checkpoint_offset"`
	}
	if err := json.Unmarshal(records[len(records)-1], &last); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{"type": kind, "data": data, "seq": last.Sequence + 1,
		"session_id": last.Session, "prev_sha256": last.Hash, "time_ms": last.Time + 1, "v": last.Version}
	if last.Checkpoint != nil {
		event["checkpoint_offset"] = *last.Checkpoint
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(mustJSON(t, event)))
	event["event_sha256"] = digest
	after := append(append(before, mustJSON(t, event)...), '\n')
	if err := os.WriteFile(path, after, 0o600); err != nil {
		t.Fatal(err)
	}
	return Bound{Sequence: last.Sequence + 1, End: uint64(len(after)), SHA256: digest}
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

func TestEvidenceTransferChainKeepsOneCurrentAdmission(t *testing.T) {
	f := newEvidenceFixture(t)
	lock := filepath.Join(f.directory, "lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	sealAt := func(ownerID string, cut Bound) ownerlaunch.StoppedJournalSnapshot {
		owner := f.target.Owner
		owner.InstanceID = ownerID
		return ownerlaunch.StoppedJournalSnapshot{
			JournalSnapshot: ownerlaunch.JournalSnapshot{
				Owner: owner, Dotdir: f.root, Executable: f.executable, Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256,
				Directory: ownerlaunch.JournalFileID(pathIdentity(t, f.directory)),
				Journal:   ownerlaunch.JournalFileID(pathIdentity(t, f.journal)),
			},
			Lock: ownerlaunch.JournalFileID(pathIdentity(t, lock)),
		}
	}
	cut := boundary(11)
	seals := []ownerlaunch.StoppedJournalSnapshot{sealAt(strings.Repeat("a", 32), cut), sealAt(strings.Repeat("b", 32), cut)}
	chain := func(from, through Bound) string {
		req := evidenceRequest{Directory: pathIdentity(t, f.directory), Journal: pathIdentity(t, f.journal),
			From: wireEvidenceBound(from), Through: wireEvidenceBound(through)}
		reply := f.response("", through)
		reply["from"] = wireEvidenceBound(from)
		return fmt.Sprintf("'%s') printf '%%s\n' '%s' ;;", mustJSON(t, req), mustJSON(t, reply))
	}
	f.script("case \"$input\" in\n" + chain(f.from, cut) + "\n" + chain(cut, f.through) + "\n*) exit 7 ;;\nesac")
	reader := f.reader()
	if err := reader.VerifyTransferChain(t.Context(), f.target, f.from, seals, f.through); err != nil {
		t.Fatal(err)
	}
	if f.calls != ([3]int{1, 2, 2}) {
		t.Fatalf("same-file A to B to C should check two distinct segments under one admission: %v", f.calls)
	}
	if err := reader.VerifyTransferChain(t.Context(), f.target, f.from, seals, cut); err != nil {
		t.Fatal(err)
	}
	if f.calls != ([3]int{2, 3, 3}) {
		t.Fatalf("unchanged terminal cut repeated a helper call: %v", f.calls)
	}
	seals[0].Executable = filepath.Join(f.root, "predecessor")
	if err := reader.VerifyTransferChain(t.Context(), f.target, f.from, seals, f.through); !errors.Is(err, ErrConflict) {
		t.Fatalf("unadmitted predecessor executable accepted: %v", err)
	}
	verified := seals[0]
	reader.AdmitPredecessor = func(seal ownerlaunch.StoppedJournalSnapshot) bool { return seal == verified }
	if err := reader.VerifyTransferChain(t.Context(), f.target, f.from, seals, f.through); err != nil {
		t.Fatalf("verified predecessor on the same journal held: %v", err)
	}
	seals[1].Lock.Inode++
	if err := reader.VerifyTransferChain(t.Context(), f.target, f.from, seals, f.through); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong writer lock accepted: %v", err)
	}
	if f.calls != ([3]int{5, 6, 6}) {
		t.Fatalf("a mismatched source reached more than the independently verified segment: %v", f.calls)
	}
	f.assertClosed()
}

func TestReadSettledVerifiedSameOwnerLaterIdle(t *testing.T) {
	stopped := newFixture(t, "", 1)
	ctx := t.Context()
	if _, err := stopped.coordinator.Stop(ctx, stopped.target); err != nil {
		t.Fatal(err)
	}
	saved := stopped.load()
	evidence := newEvidenceFixture(t)
	evidence.target = stopped.target
	evidence.from = saved.FinalIdle
	evidence.through = boundary(saved.FinalIdle.Sequence + 2)
	if err := os.Truncate(evidence.journal, int64(evidence.through.End)); err != nil {
		t.Fatal(err)
	}
	evidence.reply(string(mustJSON(t, evidence.response("", evidence.through))), 0)
	reader := evidence.reader()
	release, err := stopped.coordinator.Lock(ctx, stopped.target.Execution.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got, err := stopped.coordinator.Store.ReadSettledVerified(ctx, stopped.target, func(ctx context.Context, prior Intent) error {
		if prior != saved {
			return ErrConflict
		}
		return reader.VerifyChain(ctx, prior.Target, prior.FinalIdle, evidence.through)
	})
	if err != nil || got.Issuer != stopped.target || got.OperationID != saved.OperationID ||
		got.FinalIdle != saved.FinalIdle || stopped.load() != saved || len(stopped.mutations) != 1 {
		t.Fatalf("later idle read changed or lost the settled Stop: %+v, %v", got, err)
	}
	req := evidenceRequest{Directory: pathIdentity(t, evidence.directory), Journal: pathIdentity(t, evidence.journal),
		From: wireEvidenceBound(saved.FinalIdle), Through: wireEvidenceBound(evidence.through)}
	wire, err := os.ReadFile(evidence.requestLog)
	if err != nil || !bytes.Equal(wire, mustJSON(t, req)) {
		t.Fatalf("later idle proof did not use the exact same-owner journal range: %v", err)
	}
	evidence.assertClosed()
}

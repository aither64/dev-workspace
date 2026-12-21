package history

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

func pagingTestBound(seq uint64) Watermark {
	return Watermark{Sequence: seq, End: 64*1024*1024 + seq*100, SHA256: fmt.Sprintf("%064x", seq)}
}

const (
	firstProtectedFixtureInstance  = "55555555555555555555555555555555"
	secondProtectedFixtureInstance = "66666666666666666666666666666666"
)

func pagingFixtureSeals(snapshot ownerlaunch.StoppedJournalSnapshot, second uint64) []ownerlaunch.StoppedJournalSnapshot {
	seals := []ownerlaunch.StoppedJournalSnapshot{snapshot, snapshot}
	for i, seq := range []uint64{11, second} {
		bound := pagingTestBound(seq)
		seal := &seals[i]
		seal.Sequence, seal.End, seal.SHA256 = bound.Sequence, bound.End, bound.SHA256
	}
	seals[0].Owner.InstanceID = firstProtectedFixtureInstance
	seals[1].Owner.InstanceID = secondProtectedFixtureInstance
	return seals
}

func TestProtectedPagingAcrossRepeatedWriters(t *testing.T) {
	for _, scenario := range []string{"live", "stopped", "unchanged-writer"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			var reader *Reader
			var admission HelperAdmission
			if scenario == "live" {
				admission = fakeAdmission(t, "paging-continuity")
				scope := fakeProtectedScope(admission)
				bound := pagingTestBound(40)
				scope.paging = true
				scope.source.Sequence, scope.source.End, scope.source.SHA256 = bound.Sequence, bound.End, bound.SHA256
				seals := pagingFixtureSeals(ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: scope.source,
					Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 5}}, 21)
				continuity, err := NewProtectedContinuity(seals)
				if err != nil || scope.bindContinuity(continuity) != nil {
					t.Fatalf("live continuity was not admitted: %v", err)
				}
				source, err := pool.protectedSource(admission.Conversation, "policy-1", scope)
				if err != nil {
					t.Fatal(err)
				}
				source.continuity = continuity
				source.checkPagingPin = func(ctx context.Context) error { return ctx.Err() }
				view := testView()
				view.Conversation, view.Watermark = admission.Conversation, bound
				reader, err = NewReader(view, &ProtectedSource{source: source}, continuity.CursorKey(testCursorKey))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				name, second := "continuity", uint64(21)
				if scenario == "unchanged-writer" {
					name, second = scenario, 11
				}
				fixture, stopped, check := stoppedPagingFixture(t, name)
				admission = fixture
				continuity, err := NewProtectedContinuity(pagingFixtureSeals(stopped.Journal, second))
				if err != nil {
					t.Fatal(err)
				}
				original := stopped
				stopped.Continuity = continuity
				opened, err := pool.OpenStoppedProtectedReader(t.Context(), stopped, testCursorKey,
					func(ctx context.Context, supplied StoppedProtectedAdmission) error {
						if supplied != stopped {
							return ErrSourceLost
						}
						return check(ctx, original)
					})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(opened.Close)
				reader = opened.Reader
			}
			ctx, id := t.Context(), reader.view.Identity
			newest, err := reader.ReadPage(ctx, id, "")
			if err != nil || newest.OlderCursor == nil || len(newest.Entries) != 2 || newest.Entries[1].Text != "[masked assistant]" {
				t.Fatalf("newest masked page = %+v, %v", newest, err)
			}
			for range 2 {
				older, err := reader.ReadPage(ctx, id, *newest.OlderCursor)
				if err != nil || older.HasOlder || len(older.Entries) != 4 || older.Entries[0].Text != "[masked user]" {
					t.Fatalf("older masked page = %+v, %v", older, err)
				}
			}
			if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != 3 {
				t.Fatalf("unbounded or restarted page exchange: %q", log)
			}
		})
	}
}

func TestProtectedPagingRefusesWrongIssuerOrCrossedSeal(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(40)
	seals := pagingFixtureSeals(ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: protectedInstance},
	}, Lock: ownerlaunch.JournalFileID{Inode: 9}}, 21)
	for _, cut := range []struct {
		name   string
		modify func(map[string]any, []map[string]any)
	}{
		{"normal", nil},
		{"wrong older issuer", func(_ map[string]any, p []map[string]any) { p[0]["instance"] = secondProtectedFixtureInstance }},
		{"wrong current issuer", func(_ map[string]any, p []map[string]any) { p[2]["instance"] = secondProtectedFixtureInstance }},
		{"close crosses seal", func(_ map[string]any, p []map[string]any) {
			p[1]["terminal"], p[1]["receipt"] = helperWatermark(pagingTestBound(20)), helperWatermark(pagingTestBound(21))
		}},
		{"missing seal echo", func(page map[string]any, _ []map[string]any) {
			echo := page["request"].(protectedPagingRequest)
			echo.Sealed = helperWatermark{}
			page["request"] = echo
		}},
	} {
		t.Run(cut.name, func(t *testing.T) {
			continuity, err := NewProtectedContinuity(seals)
			if err != nil {
				t.Fatal(err)
			}
			req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
				Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Through: 40,
				Sealed: helperWatermark(pagingTestBound(21)), continuity: continuity,
				Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
			}
			page, proofs, _ := pagingTestPage(ref.NativeID, req, 2, 12, 24)
			proofs[0]["instance"], proofs[1]["instance"] = firstProtectedFixtureInstance, secondProtectedFixtureInstance
			if cut.modify != nil {
				cut.modify(page, proofs)
			}
			result, err := new(protectedPagingState).accept(protectedTestFields(t, page), ref, req, bound)
			if cut.modify == nil && (err != nil || len(result.page.Rows) != 6) ||
				cut.modify != nil && (!errors.Is(err, ErrSourceLost) || len(result.page.Rows) != 0) {
				t.Fatalf("continuity result = %+v, %v", result, err)
			}
		})
	}
}

func TestProtectedContinuationCacheIdentity(t *testing.T) {
	admission := fakeAdmission(t, "paging-continuity")
	scope := fakeProtectedScope(admission)
	bound := pagingTestBound(40)
	scope.paging = true
	scope.source.Sequence, scope.source.End, scope.source.SHA256 = bound.Sequence, bound.End, bound.SHA256
	seals := pagingFixtureSeals(ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: scope.source,
		Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 5}}, 21)
	first, err := NewProtectedContinuity(seals)
	if err != nil {
		t.Fatal(err)
	}
	same, err := NewProtectedContinuity(seals)
	if err != nil {
		t.Fatal(err)
	}
	seals[0].Owner.InstanceID = strings.Repeat("d", 32)
	changed, err := NewProtectedContinuity(seals)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewHelperPool()
	defer pool.Close()
	key := func(c *ProtectedContinuity) helperKey {
		t.Helper()
		boundScope := scope
		if err := boundScope.bindContinuity(c); err != nil {
			t.Fatal(err)
		}
		source, err := pool.protectedSource(admission.Conversation, "policy-1", boundScope)
		if err != nil {
			t.Fatal(err)
		}
		return source.key
	}
	if key(first) != key(same) || key(first) == key(changed) || key(first).protected.sealed != key(changed).protected.sealed ||
		first.CursorKey(testCursorKey) != same.CursorKey(testCursorKey) || first.CursorKey(testCursorKey) == changed.CursorKey(testCursorKey) {
		t.Fatal("an earlier issuer change did not invalidate both cache identities")
	}
}

func pagingTestSource(t *testing.T, pool *HelperPool, admission HelperAdmission, bound Watermark) *helperSource {
	t.Helper()
	scope := fakeProtectedScope(admission)
	scope.source.Sequence, scope.source.End, scope.source.SHA256 = bound.Sequence, bound.End, bound.SHA256
	scope.paging = true
	source, err := pool.protectedSource(admission.Conversation, "policy-1", scope)
	if err != nil {
		t.Fatal(err)
	}
	source.checkPagingPin = func(ctx context.Context) error { return ctx.Err() }
	return source
}

func pagingTestReader(t *testing.T, source *helperSource) (*Reader, View) {
	t.Helper()
	view := testView()
	view.Conversation = source.key.ref
	view.Watermark = source.pagingBound
	return testReader(t, view, &ProtectedSource{source: source}), view
}

func stoppedPagingFixture(t *testing.T, scenario string) (HelperAdmission, StoppedProtectedAdmission, func(context.Context, StoppedProtectedAdmission) error) {
	t.Helper()
	admission := fakeAdmission(t, "paging-stopped-"+scenario)
	dir := filepath.Join(admission.Dotdir, "sessions", admission.Conversation.NativeID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := os.OpenFile(filepath.Join(admission.Dotdir, "lifecycle"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lifecycle.Close() })
	if err := unix.Flock(int(lifecycle.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	bound := pagingTestBound(40)
	journalPath, lockPath := filepath.Join(dir, "journal.bin"), filepath.Join(dir, "lock")
	if scenario == "fork-seed" {
		bound = pagingTestBound(2)
	}
	journal, err := os.OpenFile(journalPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(journal.Truncate(int64(bound.End)), journal.Close()); err != nil {
		t.Fatal(err)
	}
	bound.SHA256, err = pagingFixtureDigest(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, admission.Executable, "-test.run=^TestPagingFixtureWriterProcess$")
	child.Env = []string{"SNAJP_PAGING_LOCK=" + lockPath}
	child.Stderr = os.Stderr
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var stopped bool
	defer func() {
		if !stopped {
			_ = input.Close()
			_ = child.Wait()
		}
	}()
	signal, err := bufio.NewReader(output).ReadByte()
	if err != nil || signal != 'R' {
		t.Fatalf("writer fixture did not acquire its POSIX lock: %v", err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	// Field 22 follows the command name and the 19 fields starting at 3.
	fields := strings.Fields(string(proc[bytes.LastIndexByte(proc, ')')+1:]))
	if len(fields) <= 19 {
		t.Fatal("writer birth is unavailable")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || ticks == 0 {
		t.Fatalf("writer birth is invalid: %v", err)
	}
	id := func(path string) ownerlaunch.JournalFileID {
		var stat unix.Stat_t
		if err := unix.Lstat(path, &stat); err != nil {
			t.Fatal(err)
		}
		return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
	}
	scope := StoppedProtectedAdmission{
		Conversation: admission.Conversation, Identity: testView().Identity, PolicyRevision: "policy-1",
		InitialSequence: 2, InitialID: protectedInitialID,
		Journal: ownerlaunch.StoppedJournalSnapshot{
			Lock: id(lockPath),
			JournalSnapshot: ownerlaunch.JournalSnapshot{
				Dotdir: admission.Dotdir, Executable: admission.Executable, Directory: id(dir), Journal: id(journalPath),
				Owner: ownerlaunch.Owner{SessionID: admission.Conversation.NativeID, InstanceID: protectedInstance,
					PID: int32(child.Process.Pid), StartTicks: ticks, BootID: strings.TrimSpace(string(boot))},
				Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
			},
		},
	}
	_ = input.Close()
	_, readErr := io.Copy(io.Discard, output)
	waitErr := child.Wait()
	stopped = true
	if err := errors.Join(readErr, waitErr); err != nil {
		t.Fatal(err)
	}
	return admission, scope, func(ctx context.Context, supplied StoppedProtectedAdmission) error {
		if child.ProcessState == nil || !child.ProcessState.Success() || supplied != scope {
			return ErrSourceLost
		}
		return ctx.Err()
	}
}

func pagingFixtureDigest(path string) (string, error) {
	journal, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer journal.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, journal); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func TestPagingFixtureWriterProcess(t *testing.T) {
	path := os.Getenv("SNAJP_PAGING_LOCK")
	if path == "" {
		t.Skip("subprocess fixture")
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString("R"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func assertPagingWriterLock(t *testing.T, scope StoppedProtectedAdmission, blocked bool) {
	t.Helper()
	path := filepath.Join(scope.Journal.Dotdir, "sessions", scope.Conversation.NativeID, "lock")
	lock, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart})
	if blocked {
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EACCES) {
			t.Fatalf("active reader did not exclude a writer: %v", err)
		}
	} else if err != nil {
		t.Fatalf("released reader retained the writer lock: %v", err)
	}
}

func TestStoppedProtectedReaderFrozenMaskedPages(t *testing.T) {
	admission, scope, check := stoppedPagingFixture(t, "progress")
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	ctx := t.Context()
	id := scope.Identity
	if reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, nil); reader != nil || !errors.Is(err, ErrSourceLost) {
		t.Fatalf("missing stopped proof: %v", err)
	}
	crossed := scope
	crossed.InitialID = protectedInstance
	if crossed, err := pool.OpenStoppedProtectedReader(ctx, crossed, testCursorKey, check); crossed != nil || !errors.Is(err, ErrSourceLost) {
		t.Fatalf("crossed original input: %v", err)
	}
	allowed := true
	open := func() *StoppedProtectedReader {
		t.Helper()
		reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, func(ctx context.Context, supplied StoppedProtectedAdmission) error {
			if !allowed {
				return ErrSourceLost
			}
			return check(ctx, supplied)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reader.Close)
		return reader
	}
	for i := 1; i <= 3; i++ {
		reader := open()
		if page, err := reader.ReadPage(ctx, id, ""); !errors.Is(err, ErrHelperUnavailable) || !reflect.DeepEqual(page, backend.TranscriptPage{}) {
			t.Fatalf("cold progress disclosed a page: %+v, %v", page, err)
		}
		assertPagingWriterLock(t, scope, true)
		reader.Close()
		assertPagingWriterLock(t, scope, false)
		if got := strings.Count(traffic(t, admission), "paging-read"); got != i {
			t.Fatalf("progress ran %d requests, want %d", got, i)
		}
	}
	reader := open()
	page, err := reader.ReadPage(ctx, id, "")
	if err != nil || !page.HasOlder || page.OlderCursor == nil || len(page.Entries) != 4 ||
		page.Entries[0].Text != "[masked user]" || page.Entries[1].Text != "[masked assistant]" {
		t.Fatalf("stopped newest page: %+v, %v", page, err)
	}
	if err := reader.Recheck(ctx); err != nil {
		t.Fatal(err)
	}
	retained := *page.OlderCursor
	// A live cursor can cover the same original conversation and final W.
	live := testReader(t, reader.view, reader.Reader.source)
	// The production live view uses the same scope before its mode changes.
	liveCursor := live.encodeCursor(reader.view.Watermark, 22, 0)
	if liveCursor == retained {
		t.Fatal("stopped cursor reused the live scope")
	}
	projected, err := reader.ReadPage(ctx, id, liveCursor)
	assertCursorError(t, projected, err, "transcript_reset_required")
	reader.Close()
	reader = open()
	older, err := reader.ReadPage(ctx, id, retained)
	if err != nil || older.HasOlder || older.OlderCursor != nil || len(older.Entries) != 4 ||
		older.Entries[0].ItemID != "event/2/input_received" {
		t.Fatalf("stopped older page: %+v, %v", older, err)
	}
	prior := pagingTestBound(30)
	cursor := reader.encodeCursor(prior, 22, 0)
	projected, err = reader.ReadPage(ctx, id, cursor)
	assertCursorError(t, projected, err, "transcript_reset_required")
	allowed = false
	if err := reader.Recheck(ctx); !errors.Is(err, ErrSourceLost) || reader.source.slot.ctx.Err() == nil {
		t.Fatalf("final stopped proof loss did not retire the lane: %v", err)
	}
	reader.Close()
	assertPagingWriterLock(t, scope, false)
	if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != 5 {
		t.Fatalf("stopped warm reuse or proof cuts: %q", log)
	}
	path := filepath.Join(admission.Dotdir, "sessions", scope.Conversation.NativeID, "journal.bin")
	if digest, err := pagingFixtureDigest(path); err != nil || digest != scope.Journal.SHA256 {
		t.Fatalf("stopped pager changed the original bytes: %v", err)
	}
}

func TestArchiveProtectedPageCompletesInOneHelper(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		name := "live"
		if stopped {
			name = "stopped"
		}
		t.Run(name, func(t *testing.T) {
			var authorityChecks int
			pool := NewArchiveProofHelperPool(func(ctx context.Context) error {
				authorityChecks++
				return ctx.Err()
			})
			t.Cleanup(pool.Close)
			ctx := t.Context()
			var admission HelperAdmission
			var reader *Reader
			var id backend.Identity
			var pinChecks int
			if stopped {
				input, scope, check := stoppedPagingFixture(t, "archive-progress")
				admission = input
				id = scope.Identity
				opened, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, func(ctx context.Context, supplied StoppedProtectedAdmission) error {
					pinChecks++
					return check(ctx, supplied)
				})
				if err != nil {
					t.Fatal(err)
				}
				defer opened.Close()
				assertPagingWriterLock(t, scope, true)
				reader = opened.Reader
			} else {
				admission = fakeAdmission(t, "paging-archive-progress")
				source := pagingTestSource(t, pool, admission, pagingTestBound(40))
				source.checkPagingPin = func(ctx context.Context) error { pinChecks++; return ctx.Err() }
				opened, view := pagingTestReader(t, source)
				reader, id = opened, view.Identity
			}
			page, err := reader.ReadPage(ctx, id, "")
			if err != nil || len(page.Entries) != 4 || !page.HasOlder || page.OlderCursor == nil ||
				page.Entries[0].Text != "[masked user]" || page.Entries[1].Text != "[masked assistant]" {
				t.Fatalf("exact final page missing: %+v, %v", page, err)
			}
			if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 ||
				strings.Count(log, "paging-read 40 40 0\n") != 4 || strings.Contains(log, "changed-request") {
				t.Fatalf("read left the same-helper request: %q", log)
			}
			if pinChecks < 5 || !stopped && (pinChecks != 5 || authorityChecks != 3) ||
				stopped && authorityChecks != 0 {
				t.Fatalf("pin rechecks %d, live authority rechecks %d", pinChecks, authorityChecks)
			}
		})
	}
}

func TestArchiveProtectedPageHoldsOnInvalidProgress(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		want          error
		reads         int
	}{
		{"repeated progress", "stalled", ErrSourceLost, 2},
		{"regressing counters", "archive-regress", ErrSourceLost, 2},
		{"crossed echo", "archive-echo", ErrSourceLost, 2},
		{"rows in progress", "archive-rows", ErrSourceLost, 2},
		{"generic unavailable", "archive-unavailable", ErrHelperUnavailable, 2},
		{"native limit", "archive-limit", ErrHelperLimit, 2},
		{"native unsupported", "archive-unsupported", ErrProtectedUnsupported, 2},
		{"pin loss", "archive-progress", ErrSourceLost, 1},
		{"authority loss", "archive-progress", ErrSourceLost, 1},
		{"cancellation", "archive-progress", context.Canceled, 1},
		{"helper deadline", "archive-progress", context.DeadlineExceeded, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pool := NewArchiveProofHelperPool(func(ctx context.Context) error {
				if tc.name == "authority loss" {
					return ErrSourceLost
				}
				return ctx.Err()
			})
			defer pool.Close()
			if tc.name == "helper deadline" {
				pool.timeout = time.Second
			}
			admission := fakeAdmission(t, "paging-"+tc.fixture)
			source := pagingTestSource(t, pool, admission, pagingTestBound(40))
			var pinChecks int
			source.checkPagingPin = func(ctx context.Context) error {
				pinChecks++
				if pinChecks == 2 {
					switch tc.name {
					case "pin loss":
						return ErrSourceLost
					case "cancellation":
						cancel()
					case "helper deadline":
						<-ctx.Done()
					}
				}
				return ctx.Err()
			}
			reader := &ProtectedSource{source: source}
			page, err := reader.ReadHistoryPage(ctx, PageRequest{
				Target: source.key.ref, Watermark: source.pagingBound, Before: source.pagingBound.Sequence + 1,
			})
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(page, NativePage{}) {
				t.Fatalf("held page = %+v, %v, want %v", page, err, tc.want)
			}
			log := traffic(t, admission)
			if strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != tc.reads ||
				len(pool.running) != 0 {
				t.Fatalf("failed proof repeated or retained a child: %q", log)
			}
		})
	}
}

func TestStoppedProtectedForkReader(t *testing.T) {
	for _, scenario := range []string{"fork-seed", "fork-rotated"} {
		t.Run(scenario, func(t *testing.T) {
			admission, original, check := stoppedPagingFixture(t, scenario)
			scope := original
			origin := pagingFixtureForkOrigin()
			scope.Fork = &origin
			scope.InitialSequence, scope.InitialID = 0, ""
			if scenario == "fork-rotated" {
				seals := pagingFixtureSeals(scope.Journal, 11)
				seal := pagingTestBound(2)
				seals[0].Sequence, seals[0].End, seals[0].SHA256 = seal.Sequence, seal.End, seal.SHA256
				var err error
				scope.Continuity, err = NewProtectedContinuity(seals)
				if err != nil {
					t.Fatal(err)
				}
			}
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admit := func(ctx context.Context, supplied StoppedProtectedAdmission) error {
				if supplied != scope {
					return ErrSourceLost
				}
				return check(ctx, original)
			}
			crossed := scope
			crossed.InitialSequence, crossed.InitialID = original.InitialSequence, original.InitialID
			if opened, err := pool.OpenStoppedProtectedReader(t.Context(), crossed, testCursorKey, func(context.Context, StoppedProtectedAdmission) error {
				return nil
			}); opened != nil || !errors.Is(err, ErrSourceLost) {
				t.Fatalf("Fork with a Submit origin = %v, %v", opened, err)
			}
			reader, err := pool.OpenStoppedProtectedReader(t.Context(), scope, testCursorKey, admit)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			ctx, id := t.Context(), scope.Identity
			page, err := reader.ReadPage(ctx, id, "")
			if err != nil {
				t.Fatalf("newest page: %v, helper traffic: %q", err, traffic(t, admission))
			}
			wantRows, wantReads := 2, 1
			if scenario == "fork-rotated" {
				if page.OlderCursor == nil || len(page.Entries) != 2 || page.Entries[0].ItemID != "event/22/input_received" {
					t.Fatalf("current writer's newest page = %+v", page)
				}
				page, err = reader.ReadPage(ctx, id, *page.OlderCursor)
				if err != nil || len(page.Entries) != 4 || page.Entries[2].ItemID != "event/4/input_received" {
					t.Fatalf("middle writer's page = %+v, %v", page, err)
				}
				wantRows, wantReads = 4, 2
			}
			if page.HasOlder || len(page.Entries) != wantRows ||
				page.Entries[0].ItemID != "fork/"+strings.Repeat("3", 32)+"/user" ||
				page.Entries[1].ItemID != "fork/"+strings.Repeat("6", 32)+"/assistant" {
				t.Fatalf("inherited pair = %+v", page)
			}
			if err := reader.Recheck(ctx); err != nil {
				t.Fatal(err)
			}
			if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != wantReads {
				t.Fatalf("unexpected helper work: %q", log)
			}
			reader.Close()
			assertPagingWriterLock(t, scope, false)
			path := filepath.Join(admission.Dotdir, "sessions", scope.Conversation.NativeID, "journal.bin")
			if digest, err := pagingFixtureDigest(path); err != nil || digest != scope.Journal.SHA256 {
				t.Fatalf("stopped pager changed the original bytes: %v", err)
			}
		})
	}
}

func TestStoppedProtectedReaderDeniedReopenRetiresWarmSlot(t *testing.T) {
	admission, scope, check := stoppedPagingFixture(t, "ready")
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	ctx := t.Context()
	id := scope.Identity
	open := func() *StoppedProtectedReader {
		t.Helper()
		reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, check)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reader.Close)
		return reader
	}
	first := open()
	page, err := first.ReadPage(ctx, id, "")
	if err != nil || page.OlderCursor == nil {
		t.Fatalf("warm newest: %+v, %v", page, err)
	}
	oldCursor := *page.OlderCursor
	warm := first.source.slot
	first.Close()
	if warm.ctx.Err() != nil {
		t.Fatal("ordinary close retired healthy custody")
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	if denied, err := pool.OpenStoppedProtectedReader(canceled, scope, testCursorKey,
		func(ctx context.Context, _ StoppedProtectedAdmission) error { cancel(); return ctx.Err() }); denied != nil ||
		!errors.Is(err, context.Canceled) || warm.ctx.Err() != nil {
		t.Fatalf("request cancellation retired warm custody or returned the wrong error: %v", err)
	}
	if denied, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey,
		func(context.Context, StoppedProtectedAdmission) error { return ErrSourceLost }); denied != nil || !errors.Is(err, ErrSourceLost) {
		t.Fatalf("denied stopped reopen: %v", err)
	}
	restored := open()
	held, err := restored.ReadPage(ctx, id, oldCursor)
	assertCursorError(t, held, err, "transcript_cursor_expired")
	if warm.ctx.Err() == nil {
		t.Fatal("denied reopen retained the exact previous helper")
	}
	page, err = restored.ReadPage(ctx, id, "")
	if err != nil || page.OlderCursor == nil || restored.source.slot == warm {
		t.Fatalf("restored newest did not rebuild the helper: %+v, %v", page, err)
	}
	if log := traffic(t, admission); strings.Count(log, "protected-start") != 2 || strings.Count(log, "paging-read") != 2 {
		t.Fatalf("denied reopen or old cursor exchanged: %q", log)
	}
}

func TestStoppedProtectedReaderDeniedReopenPreservesNewerLease(t *testing.T) {
	admission, scope, check := stoppedPagingFixture(t, "ready")
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(t.Context(), defaultHelperTimeout)
	defer cancel()
	id := scope.Identity
	open := func() *StoppedProtectedReader {
		t.Helper()
		reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, check)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reader.Close)
		return reader
	}
	first := open()
	page, err := first.ReadPage(ctx, id, "")
	if err != nil || page.OlderCursor == nil {
		t.Fatalf("warm newest: %+v, %v", page, err)
	}
	cursor := *page.OlderCursor
	warm := first.source.slot
	first.Close()

	entered, refuse := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, func(ctx context.Context, _ StoppedProtectedAdmission) error {
			close(entered)
			select {
			case <-refuse:
				return ErrSourceLost
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if reader != nil {
			reader.Close()
		}
		finished <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("older reopen did not enter its stopped check")
	case <-time.After(5 * time.Second):
		t.Fatal("older reopen did not reach admission")
	}
	newer := open()
	older, err := newer.ReadPage(ctx, id, cursor)
	if err != nil || len(older.Entries) != 4 || newer.source.slot != warm {
		t.Fatalf("newer authorized lease failed to reuse the held scope: %+v, %v", older, err)
	}
	close(refuse)
	if err := <-finished; !errors.Is(err, ErrSourceLost) || warm.ctx.Err() != nil {
		t.Fatalf("older denial retired the newer lease: %v", err)
	}
	if next, err := newer.ReadPage(ctx, id, cursor); err != nil || !reflect.DeepEqual(next, older) {
		t.Fatalf("older denial disturbed the newer cursor: %+v, %v", next, err)
	}
	if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != 3 {
		t.Fatalf("denied reopen changed the newer helper: %q", log)
	}
}

func TestStoppedProtectedReaderDeniedLeasePreservesOtherHelper(t *testing.T) {
	for _, mode := range []string{"same member live", "other idle protected at capacity"} {
		t.Run(mode, func(t *testing.T) {
			admission, scope, check := stoppedPagingFixture(t, "ready")
			pool := newHelperPool(1, defaultHelperTimeout)
			t.Cleanup(pool.Close)
			ctx := t.Context()
			live := fakeAdmission(t, "paging-ready")
			if mode == "other idle protected at capacity" {
				live.Conversation.Member = "other"
			}
			source := pagingTestSource(t, pool, live, pagingTestBound(40))
			reader, view := pagingTestReader(t, source)
			first, err := reader.ReadPage(ctx, view.Identity, "")
			if err != nil || first.OlderCursor == nil {
				t.Fatalf("live newest: %+v, %v", first, err)
			}
			warm := source.slot
			allowed := true
			stopped, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, func(ctx context.Context, supplied StoppedProtectedAdmission) error {
				if !allowed {
					if !pool.mu.TryLock() {
						t.Error("stopped admission ran under the pool mutex")
					} else {
						pool.mu.Unlock()
					}
					return ErrSourceLost
				}
				return check(ctx, supplied)
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stopped.Close()
			allowed = false
			result, err := stopped.ReadPage(ctx, scope.Identity, "")
			assertCursorError(t, result, err, "transcript_reset_required")
			if denied, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey,
				func(context.Context, StoppedProtectedAdmission) error { return ErrSourceLost }); denied != nil || !errors.Is(err, ErrSourceLost) {
				t.Fatalf("denied stopped reopen against other custody: %v", err)
			}
			if _, err := os.Stat(filepath.Join(admission.Dotdir, "traffic")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied stopped read started a helper: %v", err)
			}
			if warm.ctx.Err() != nil || stopped.source.slot != nil {
				t.Fatal("denied stopped read modified the prior pool lane")
			}
			older, err := reader.ReadPage(ctx, view.Identity, *first.OlderCursor)
			if err != nil || len(older.Entries) != 4 || older.Entries[0].ItemID != "event/2/input_received" {
				t.Fatalf("denied stopped read disturbed the live cursor: %+v, %v", older, err)
			}
			if log := traffic(t, live); strings.Count(log, "protected-start") != 1 || strings.Count(log, "paging-read") != 2 {
				t.Fatalf("prior helper was replaced or reused by the wrong scope: %q", log)
			}
		})
	}
}

func TestStoppedProtectedReaderRechecksAfterWaits(t *testing.T) {
	for _, cut := range []string{"capacity", "ready", "reply", "canceled"} {
		t.Run(cut, func(t *testing.T) {
			scenario := "ready"
			if cut == "canceled" {
				scenario = "blocked"
			}
			admission, scope, check := stoppedPagingFixture(t, scenario)
			pool := newHelperPool(1, defaultHelperTimeout)
			t.Cleanup(pool.Close)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var checks atomic.Int32
			var withdrawn atomic.Bool
			beforeCapacity := make(chan struct{})
			reader, err := pool.OpenStoppedProtectedReader(ctx, scope, testCursorKey, func(ctx context.Context, supplied StoppedProtectedAdmission) error {
				if err := check(ctx, supplied); err != nil {
					return err
				}
				lost := withdrawn.Load()
				if cut == "capacity" && checks.Add(1) == 4 {
					close(beforeCapacity)
				}
				if cut == "ready" || cut == "reply" {
					log, _ := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
					marker := "protected-start"
					if cut == "reply" {
						marker = "paging-read"
					}
					lost = bytes.Contains(log, []byte(marker))
				}
				if lost {
					return ErrSourceLost
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if cut == "capacity" {
				pool.running <- struct{}{}
			}
			type result struct {
				page backend.TranscriptPage
				err  error
			}
			done := make(chan result, 1)
			go func() {
				page, err := reader.ReadPage(ctx, scope.Identity, "")
				done <- result{page, err}
			}()
			if cut == "capacity" {
				select {
				case <-beforeCapacity:
				case <-time.After(5 * time.Second):
					t.Fatal("reader did not reach the full capacity lane")
				}
				withdrawn.Store(true)
				<-pool.running
			}
			if cut == "canceled" {
				awaitPagingTest(t, func() bool {
					log, _ := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
					return bytes.Contains(log, []byte("paging-read"))
				})
				cancel()
			}
			got := <-done
			if cut == "canceled" {
				if !errors.Is(got.err, context.Canceled) || !reflect.DeepEqual(got.page, backend.TranscriptPage{}) {
					t.Fatalf("canceled exchange = %+v, %v", got.page, got.err)
				}
			} else {
				assertCursorError(t, got.page, got.err, "transcript_reset_required")
			}
			log, logErr := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
			if cut == "capacity" && !errors.Is(logErr, os.ErrNotExist) ||
				cut == "ready" && string(log) != "protected-start\n" ||
				(cut == "reply" || cut == "canceled") && strings.Count(string(log), "paging-read") != 1 ||
				len(pool.running) != 0 {
				t.Fatalf("cut exchanged or retained a helper: %q, %v, running %d", log, logErr, len(pool.running))
			}
			reader.Close()
			assertPagingWriterLock(t, scope, false)
		})
	}
}

func TestProtectedPagingColdWarmAndOlderAfterAppend(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "paging-progress")
	if _, err := pool.newProtectedPagingSource(ProtectedAdmission{Conversation: admission.Conversation}); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("paging constructor accepted a missing pin: %v", err)
	}
	initial := pagingTestBound(40)
	var pinChecks int
	bind := func(bound Watermark) (*Reader, View) {
		source := pagingTestSource(t, pool, admission, bound)
		source.checkPagingPin = func(ctx context.Context) error { pinChecks++; return ctx.Err() }
		return pagingTestReader(t, source)
	}
	for step := 1; step <= 3; step++ {
		reader, view := bind(initial)
		page, err := reader.ReadPage(t.Context(), view.Identity, "")
		if !errors.Is(err, ErrHelperUnavailable) || len(page.Entries) != 0 || page.OlderCursor != nil ||
			strings.Count(traffic(t, admission), "paging-read") != step || pinChecks != 2*step {
			t.Fatalf("progress %d: %+v, %v, pin checks %d", step, page, err, pinChecks)
		}
	}
	reader, view := bind(initial)
	first, err := reader.ReadPage(t.Context(), view.Identity, "")
	if err != nil || !first.HasOlder || first.OlderCursor == nil || len(first.Entries) != 4 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	if warm, err := reader.ReadPage(t.Context(), view.Identity, ""); err != nil || !reflect.DeepEqual(warm, first) {
		t.Fatalf("warm page differs: %+v %v", warm, err)
	}
	older, err := reader.ReadPage(t.Context(), view.Identity, *first.OlderCursor)
	if err != nil || older.HasOlder || older.OlderCursor != nil || len(older.Entries) != 4 ||
		older.Entries[0].ItemID != "event/2/input_received" || first.Entries[0].ItemID != "event/22/input_received" {
		t.Fatalf("oldest page: %+v %v", older, err)
	}
	advanced := pagingTestBound(60)
	reader, view = bind(advanced)
	if page, err := reader.ReadPage(t.Context(), view.Identity, *first.OlderCursor); !errors.Is(err, ErrHelperUnavailable) || len(page.Entries) != 0 {
		t.Fatalf("append check did not hold older result: %+v %v", page, err)
	}
	reader, view = bind(advanced)
	if got, err := reader.ReadPage(t.Context(), view.Identity, *first.OlderCursor); err != nil || !reflect.DeepEqual(got, older) {
		t.Fatalf("older ancestor differs: %+v %v", got, err)
	}
	if newest, err := reader.ReadPage(t.Context(), view.Identity, ""); err != nil || len(newest.Entries) != 4 ||
		newest.Entries[0].ItemID != "event/42/input_received" || !newest.HasOlder {
		t.Fatalf("appended newest: %+v %v", newest, err)
	}
	if log := traffic(t, admission); strings.Count(log, "protected-start") != 1 ||
		strings.Count(log, "paging-read 60 40 22\n") != 2 || strings.Count(log, "paging-read") != 9 || pinChecks != 18 {
		t.Fatalf("unexpected reuse or uncancelled work: %q, pin checks %d", log, pinChecks)
	}
}

func TestProtectedPagingExpiredSlotCannotBootstrapOlder(t *testing.T) {
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "paging-ready")
	bound := pagingTestBound(40)
	first := pagingTestSource(t, pool, admission, bound)
	reader, view := pagingTestReader(t, first)
	page, err := reader.ReadPage(t.Context(), view.Identity, "")
	if err != nil || page.OlderCursor == nil {
		t.Fatalf("initial page: %+v %v", page, err)
	}
	oldCursor := *page.OlderCursor
	other := fakeAdmission(t, "paging-ready")
	other.Conversation.Member = "other"
	replacer, replacement := pagingTestReader(t, pagingTestSource(t, pool, other, bound))
	if _, err := replacer.ReadPage(t.Context(), replacement.Identity, ""); err != nil {
		t.Fatal(err)
	}
	fresh := pagingTestSource(t, pool, admission, pagingTestBound(60))
	reader, view = pagingTestReader(t, fresh)
	result, err := reader.ReadPage(t.Context(), view.Identity, oldCursor)
	assertCursorError(t, result, err, "transcript_cursor_expired")
	if strings.Count(traffic(t, admission), "protected-start") != 1 {
		t.Fatal("an evicted cursor created a process")
	}
	if _, err := reader.ReadPage(t.Context(), view.Identity, ""); err != nil {
		t.Fatal(err)
	}
	result, err = reader.ReadPage(t.Context(), view.Identity, oldCursor)
	assertCursorError(t, result, err, "transcript_cursor_expired")
	if _, err := reader.ReadPage(t.Context(), view.Identity, ""); err != nil {
		t.Fatal("expired cursor retired the successor", err)
	}
	if got := traffic(t, admission); strings.Count(got, "protected-start") != 2 || strings.Count(got, "paging-read") != 3 {
		t.Fatalf("expiry exchanged a stale cursor: %q", got)
	}
}

func TestProtectedPagingFailuresRetireChild(t *testing.T) {
	for _, scenario := range []string{"old", "stalled", "after-page", "unframed", "oversized", "hold"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admission := fakeAdmission(t, "paging-"+scenario)
			source := pagingTestSource(t, pool, admission, pagingTestBound(40))
			reader, view := pagingTestReader(t, source)
			if scenario == "stalled" || scenario == "after-page" {
				_, err := reader.ReadPage(t.Context(), view.Identity, "")
				if (scenario == "stalled" && !errors.Is(err, ErrHelperUnavailable)) || (scenario == "after-page" && err != nil) {
					t.Fatalf("initial exchange: %v", err)
				}
			}
			page, err := reader.ReadPage(t.Context(), view.Identity, "")
			if scenario == "hold" {
				if !errors.Is(err, ErrProtectedCoverage) || len(page.Entries) != 0 || page.OlderCursor != nil {
					t.Fatalf("coverage was published: %+v %v", page, err)
				}
			} else {
				assertCursorError(t, page, err, "transcript_reset_required")
			}
			if len(pool.running) != 0 {
				t.Fatal("bad exchange did not join the child")
			}
			before := traffic(t, admission)
			page, err = reader.ReadPage(t.Context(), view.Identity, "")
			assertCursorError(t, page, err, "transcript_reset_required")
			if got := traffic(t, admission); got != before {
				t.Fatalf("retired admission tried a second exchange: %q", got)
			}
		})
	}
}

func TestProtectedPagingRechecksPinInLane(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "paging-ready")
	bound := pagingTestBound(40)
	first, waiting := pagingTestSource(t, pool, admission, bound), pagingTestSource(t, pool, admission, bound)
	afterReply, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var checks atomic.Int32
	first.checkPagingPin = func(ctx context.Context) error {
		if checks.Add(1) == 2 {
			close(afterReply)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return ctx.Err()
	}
	latePin := make(chan struct{})
	waiting.checkPagingPin = func(context.Context) error { close(latePin); return ErrSourceLost }
	firstResult, secondResult := make(chan error, 1), make(chan error, 1)
	request := PageRequest{Target: first.key.ref, Watermark: bound, Before: 41}
	go func() { _, err := first.readProtectedPaging(ctx, request); firstResult <- err }()
	select {
	case <-afterReply:
	case err := <-firstResult:
		t.Fatalf("first exchange did not reach its publication check: %v", err)
	}
	go func() { _, err := waiting.readProtectedPaging(ctx, request); secondResult <- err }()
	awaitPagingTest(t, func() bool {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return waiting.slot != nil && waiting.slot.waiting == 2
	})
	select {
	case <-latePin:
		t.Fatal("another caller rechecked its pin while the exchange was in flight")
	default:
	}
	close(release)
	if err := <-firstResult; err != nil {
		t.Fatal(err)
	}
	if err := <-secondResult; !errors.Is(err, ErrSourceLost) {
		t.Fatalf("stale pin while waiting: %v", err)
	}
	if log := traffic(t, admission); strings.Count(log, "paging-read") != 1 || len(pool.running) != 0 {
		t.Fatalf("stale pin exchanged or retained a child: %q", log)
	}

	last := pagingTestSource(t, pool, admission, bound)
	last.checkPagingPin = func(context.Context) error {
		if checks.Add(1) == 4 {
			return ErrSourceLost
		}
		return nil
	}
	page, err := last.readProtectedPaging(t.Context(), request)
	if !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 || page.More || len(pool.running) != 0 {
		t.Fatalf("pin changed at publication: %+v %v", page, err)
	}
}

func awaitPagingTest(t *testing.T, ready func() bool) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("paging fixture did not reach the expected exchange boundary")
		}
	}
}

func TestProtectedPagingInterruptionJoinsChild(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "paging-blocked")
	source := pagingTestSource(t, pool, admission, pagingTestBound(40))
	reader, view := pagingTestReader(t, source)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		page, err := reader.ReadPage(ctx, view.Identity, "")
		if !reflect.DeepEqual(page, backend.TranscriptPage{}) {
			err = fmt.Errorf("interruption exposed a page: %d rows", len(page.Entries))
		}
		finished <- err
	}()
	awaitPagingTest(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
		return strings.Contains(string(data), "paging-read")
	})
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) || len(pool.running) != 0 {
		t.Fatalf("canceled paging child survived: %v", err)
	}
	page, err := reader.ReadPage(t.Context(), view.Identity, "")
	assertCursorError(t, page, err, "transcript_reset_required")
}

func TestProtectedPagingTypedReplyValidation(t *testing.T) {
	ref := testView().Conversation
	current, ancestor := pagingTestBound(60), pagingTestBound(40)
	req := protectedPagingRequest{Watermark: helperWatermark(current), Instance: protectedInstance,
		Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: 40, Before: 32}
	for _, test := range []struct {
		name   string
		mutate func(map[string]any, []map[string]any, []map[string]string)
	}{
		{"wrong-session", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			page["session"] = protectedInstance
		}},
		{"wrong-origin", func(_ map[string]any, proofs []map[string]any, _ []map[string]string) {
			proofs[0]["input"] = map[string]any{"seq": 2, "source": "terminal"}
		}},
		{"wrong-bound", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			page["page_watermark"] = req.Watermark
		}},
		{"wrong-ancestor-end", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			bad := helperWatermark(ancestor)
			bad.End++
			page["page_watermark"] = bad
		}},
		{"wrong-ancestor-digest", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			bad := helperWatermark(ancestor)
			bad.SHA256 = current.SHA256
			page["page_watermark"] = bad
		}},
		{"duplicate-request-member", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			data, _ := json.Marshal(req)
			page["request"] = json.RawMessage(`{"before":32,` + string(data[1:]))
		}},
		{"wrong-echo", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			bad := req
			bad.Before--
			page["request"] = bad
		}},
		{"truncated-pair", func(page map[string]any, _ []map[string]any, rows []map[string]string) {
			page["rows"] = rows[:len(rows)-1]
		}},
		{"extra-proof", func(page map[string]any, proofs []map[string]any, _ []map[string]string) {
			page["proofs"] = append(proofs, proofs[0])
		}},
		{"duplicate-turn", func(_ map[string]any, proofs []map[string]any, _ []map[string]string) {
			proofs[2]["turn"] = proofs[1]["turn"]
		}},
		{"duplicate-response", func(_ map[string]any, proofs []map[string]any, _ []map[string]string) {
			proofs[2]["response"] = proofs[1]["response"]
		}},
		{"repeat-original-submit", func(_ map[string]any, proofs []map[string]any, _ []map[string]string) {
			proofs[2]["input"] = map[string]any{"seq": 22, "source": "submit", "request": protectedInitialID}
		}},
		{"missing-close-room", func(_ map[string]any, proofs []map[string]any, _ []map[string]string) {
			proofs[2]["terminal"], proofs[2]["receipt"] = helperWatermark(pagingTestBound(30)), helperWatermark(pagingTestBound(31))
		}},
		{"wrong-role", func(_ map[string]any, _ []map[string]any, rows []map[string]string) { rows[1]["role"] = "tool" }},
		{"oversized-row", func(_ map[string]any, _ []map[string]any, rows []map[string]string) {
			rows[1]["text"] = strings.Repeat("q", helperTextBytes+1)
		}},
		{"continuation-after-origin", func(page map[string]any, _ []map[string]any, _ []map[string]string) {
			page["more"], page["next_before"] = true, 2
		}},
		{"wrong-continuation-cut", func(page map[string]any, proofs []map[string]any, rows []map[string]string) {
			page["more"], page["next_before"], page["proofs"], page["rows"] = true, 22, proofs[1:], rows[2:]
		}},
		{"cursor-on-terminal-page", func(page map[string]any, _ []map[string]any, _ []map[string]string) { page["next_before"] = 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			page, proofs, rows := pagingTestPage(ref.NativeID, req, 2, 12, 22)
			test.mutate(page, proofs, rows)
			state := protectedPagingState{}
			if got, err := state.accept(protectedTestFields(t, page), ref, req, ancestor); !errors.Is(err, ErrSourceLost) ||
				got.page.Rows != nil || state != (protectedPagingState{}) {
				t.Fatalf("accepted malformed page: %+v %v, %+v", got, err, state)
			}
		})
	}
	for _, counters := range [][2]uint64{{0, 0}, {61, 0}, {20, 21}} {
		state := protectedPagingState{}
		progress := pagingTestProgress(ref.NativeID, req, counters[0], counters[1])
		if _, err := state.accept(protectedTestFields(t, progress), ref, req, ancestor); !errors.Is(err, ErrSourceLost) || state != (protectedPagingState{}) {
			t.Fatalf("accepted invalid counters %v: %v", counters, err)
		}
	}
	state := protectedPagingState{current: current, staged: 30, checked: 20}
	for _, counters := range [][2]uint64{{30, 20}, {29, 21}, {31, 19}} {
		progress := pagingTestProgress(ref.NativeID, req, counters[0], counters[1])
		if _, err := state.accept(protectedTestFields(t, progress), ref, req, ancestor); !errors.Is(err, ErrSourceLost) {
			t.Fatalf("accepted stalled or regressed counters %v", counters)
		}
	}
	progress := pagingTestProgress(ref.NativeID, req, 31, 21)
	progress["rows"] = []string{"unpublished"}
	if _, err := state.accept(protectedTestFields(t, progress), ref, req, ancestor); !errors.Is(err, ErrSourceLost) {
		t.Fatal("published rows in a progress frame")
	}
	delete(progress, "rows")
	progress["next_before"] = 22
	if _, err := state.accept(protectedTestFields(t, progress), ref, req, ancestor); !errors.Is(err, ErrSourceLost) {
		t.Fatal("accepted a cursor from progress")
	}
}

func TestProtectedPagingLimits(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(600)
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: 600}
	var inputs []uint64
	for i := 0; i < 51; i++ {
		inputs = append(inputs, uint64(2+i*10))
	}
	for _, count := range []int{1, 50, 51} {
		state := protectedPagingState{}
		reply, _, _ := pagingTestPage(ref.NativeID, req, inputs[:count]...)
		result, err := state.accept(protectedTestFields(t, reply), ref, req, bound)
		if count <= 50 && (err != nil || len(result.page.Rows) != count*2) || count == 51 && (!errors.Is(err, ErrSourceLost) || len(result.page.Rows) != 0) {
			t.Fatalf("reply with %d pairs: %d rows, %v", count, len(result.page.Rows), err)
		}
	}

	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "paging-escaped")
	reader, view := pagingTestReader(t, pagingTestSource(t, pool, admission, pagingTestBound(40)))
	page, err := reader.ReadPage(t.Context(), view.Identity, "")
	if !errors.Is(err, ErrInvalidPage) || !reflect.DeepEqual(page, backend.TranscriptPage{}) {
		t.Fatalf("escaped shared page exceeded its limit: %d entries, %v", len(page.Entries), err)
	}
}

func pagingFixtureForkOrigin() ForkPageOrigin {
	return ForkPageOrigin{Source: strings.Repeat("1", 32), Watermark: pagingTestBound(40),
		Operation: strings.Repeat("2", 32), SnapshotSHA256: ForkSnapshotSHA256("fork user", "fork assistant")}
}

func pagingFixtureForkPair() (map[string]any, []map[string]string) {
	request, turn, response, item := strings.Repeat("3", 32), strings.Repeat("4", 32), strings.Repeat("5", 32), strings.Repeat("6", 32)
	return map[string]any{"fork": 1, "seq": 2, "request_id": request, "turn_id": turn,
			"response_id": response, "item_id": item},
		[]map[string]string{
			{"id": "fork/" + request + "/user", "role": "user", "text": "fork user"},
			{"id": "fork/" + item + "/assistant", "role": "assistant", "text": "fork assistant"},
		}
}

func TestProtectedForkPagingUsesInheritedPairWithoutRelabeling(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(20)
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Fork:      pagingFixtureForkOrigin().protectedFork(),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"}, Through: 20}
	body, err := json.Marshal(req)
	if err != nil || len(body)+1 > forkRequestBytes {
		t.Fatalf("fork request = %s, %v", body, err)
	}
	fields := readProtectedObject(body, 7)
	if len(fields) != 7 || fields["fork"] == nil || fields["initial"] != nil ||
		fields["sealed"] != nil || fields["snapshot"] != nil {
		t.Fatalf("fork request keys = %s", body)
	}
	var roundTrip protectedPagingRequest
	if err := json.Unmarshal(body, &roundTrip); err != nil || roundTrip != req {
		t.Fatalf("fork request round trip = %+v, %v", roundTrip, err)
	}

	forkRequest, forkTurn, forkItem := strings.Repeat("3", 32), strings.Repeat("4", 32), strings.Repeat("6", 32)
	seedProof, seedRows := pagingFixtureForkPair()
	reply := map[string]any{"type": "protected_pairs_page", "session": ref.NativeID, "request": req,
		"page_watermark": helperWatermark(bound), "proofs": []any{seedProof}, "rows": seedRows,
		"next_before": 0, "more": false}
	state := protectedPagingState{}
	result, err := state.accept(protectedTestFields(t, reply), ref, req, bound)
	if err != nil || result.page.More || result.page.NextBefore != 0 || len(result.page.Rows) != 2 ||
		result.page.Rows[0].ID != "fork/"+forkRequest+"/user" || result.page.Rows[0].TurnID != forkTurn ||
		result.page.Rows[1].ID != "fork/"+forkItem+"/assistant" || result.page.Rows[1].TurnID != forkTurn {
		t.Fatalf("seed page = %+v, %v", result.page, err)
	}

	realTurn, realResponse := strings.Repeat("7", 32), strings.Repeat("8", 32)
	realProof := map[string]any{"policy": 1, "instance": req.Instance,
		"input": map[string]any{"seq": 10, "source": "terminal"}, "turn": realTurn, "response": realResponse,
		"terminal": helperWatermark(pagingTestBound(13)), "receipt": helperWatermark(pagingTestBound(14))}
	realRows := []map[string]string{
		{"id": "event/10/input_received", "role": "user", "text": "local user"},
		{"id": realResponse + "/0", "role": "assistant", "text": "local assistant"},
	}
	reply["proofs"] = []any{seedProof, realProof}
	reply["rows"] = append(slices.Clone(seedRows), realRows...)
	state = protectedPagingState{}
	result, err = state.accept(protectedTestFields(t, reply), ref, req, bound)
	if err != nil || result.page.More || len(result.page.Rows) != 4 || result.page.Rows[2].TurnID != realTurn {
		t.Fatalf("seed and local page = %+v, %v", result.page, err)
	}

	for name, mutate := range map[string]func(map[string]any){
		"wrong digest": func(v map[string]any) {
			v["rows"].([]map[string]string)[0]["text"] = "changed"
		},
		"relabelled row": func(v map[string]any) {
			v["rows"].([]map[string]string)[0]["id"] = "event/2/input_received"
		},
		"receipt proof": func(v map[string]any) {
			v["proofs"].([]any)[0].(map[string]any)["input"] = map[string]any{"seq": 2, "source": "submit", "request": forkRequest}
		},
		"wrong operation echo": func(v map[string]any) {
			echo := req
			echo.Fork.Operation = forkRequest
			v["request"] = echo
		},
		"operation as display id": func(v map[string]any) {
			v["proofs"].([]any)[0].(map[string]any)["request_id"] = req.Fork.Operation
			v["rows"].([]map[string]string)[0]["id"] = "fork/" + req.Fork.Operation + "/user"
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := map[string]any{"type": "protected_pairs_page", "session": ref.NativeID, "request": req,
				"page_watermark": helperWatermark(bound), "proofs": []any{maps.Clone(seedProof)},
				"rows":        []map[string]string{maps.Clone(seedRows[0]), maps.Clone(seedRows[1])},
				"next_before": 0, "more": false}
			mutate(bad)
			state := protectedPagingState{}
			got, err := state.accept(protectedTestFields(t, bad), ref, req, bound)
			if !errors.Is(err, ErrSourceLost) || len(got.page.Rows) != 0 {
				t.Fatalf("invalid fork page = %+v, %v", got.page, err)
			}
		})
	}
}

func TestProtectedForkSealedRequestAndCursor(t *testing.T) {
	origin := pagingFixtureForkOrigin()
	origin.SeedSHA256 = strings.Repeat("f", 64)
	watermark := Watermark{Sequence: 1234567890123456789, End: 2234567890123456789, SHA256: strings.Repeat("a", 64)}
	origin.Watermark = watermark
	bound := watermark
	bound.Sequence++
	bound.End++
	ref := testView().Conversation
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Sequence: watermark.Sequence, End: watermark.End, SHA256: watermark.SHA256,
		Owner: ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: firstProtectedFixtureInstance},
	}, Lock: ownerlaunch.JournalFileID{Inode: 9}}
	continuity, err := NewProtectedContinuity([]ownerlaunch.StoppedJournalSnapshot{seal})
	if err != nil {
		t.Fatal(err)
	}
	file := protectedFileID{"18446744073709551615", "18446744073709551615"}
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Fork: origin.protectedFork(), Sealed: helperWatermark(watermark), Directory: file, Journal: file,
		Through: bound.Sequence, Turns: 1, Final: 1, continuity: continuity}
	body, err := json.Marshal(req)
	if err != nil || len(body)+1 <= forkRequestBytes || len(body)+1 > sealedForkRequestBytes || req.requestLimit() != sealedForkRequestBytes {
		t.Fatalf("sealed Fork request limit = %d bytes, body %d bytes, %v", req.requestLimit(), len(body)+1, err)
	}
	if fields := readProtectedObject(body, 10); len(fields) != 10 || fields["sealed"] == nil ||
		fields["fork"] == nil || fields["initial"] != nil || !echoesProtectedPaging(body, req) {
		t.Fatalf("sealed Fork request = %s", body)
	}
	unsealed := req
	unsealed.Sealed = helperWatermark{}
	if unsealed.requestLimit() != forkRequestBytes {
		t.Fatal("ordinary Fork acquired the combination budget")
	}
	ordinary := req
	ordinary.Fork, ordinary.Initial = protectedFork{}, protectedInitial{Sequence: 2, ID: protectedInitialID}
	if ordinary.requestLimit() != sealedRequestBytes || (protectedPagingRequest{}).requestLimit() != helperRequestBytes {
		t.Fatal("ordinary New request budgets changed")
	}
	for _, changed := range []protectedPagingRequest{unsealed, ordinary} {
		body, err := json.Marshal(changed)
		if err != nil || echoesProtectedPaging(body, req) {
			t.Fatalf("changed echo = %s, %v", body, err)
		}
	}
	tooEarly := req
	tooEarly.Sealed = helperWatermark(pagingTestBound(1))
	if _, err := json.Marshal(tooEarly); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("seal before the Fork event = %v", err)
	}
	key := ProtectedPageCursorKey(testCursorKey, &origin, continuity)
	changed := origin
	changed.Operation = protectedInitialID
	changedPair := origin
	changedPair.SnapshotSHA256 = strings.Repeat("c", 64)
	seal.SHA256 = strings.Repeat("b", 64)
	otherContinuity, err := NewProtectedContinuity([]ownerlaunch.StoppedJournalSnapshot{seal})
	if err != nil {
		t.Fatal(err)
	}
	if key == ProtectedPageCursorKey(testCursorKey, &changed, continuity) ||
		key == ProtectedPageCursorKey(testCursorKey, &changedPair, continuity) ||
		key == ProtectedPageCursorKey(testCursorKey, &origin, otherContinuity) ||
		key == ProtectedPageCursorKey(testCursorKey, &origin, nil) ||
		ProtectedPageCursorKey(testCursorKey, nil, continuity) != continuity.CursorKey(testCursorKey) {
		t.Fatal("cursor did not distinguish the original Fork and seal")
	}
}

func pagingTestProgress(session string, req protectedPagingRequest, staged, checked uint64) map[string]any {
	return map[string]any{"type": "protected_progress", "session": session, "request": req,
		"staged": staged, "checked": checked, "rows": []string{}}
}

func pagingTestPage(session string, req protectedPagingRequest, inputs ...uint64) (map[string]any, []map[string]any, []map[string]string) {
	proofs := make([]map[string]any, 0, len(inputs))
	rows := make([]map[string]string, 0, 2*len(inputs))
	for _, seq := range inputs {
		input := map[string]any{"seq": seq, "source": "terminal"}
		if seq == req.Initial.Sequence {
			input["source"], input["request"] = "submit", req.Initial.ID
		}
		turn, response := fmt.Sprintf("%032x", seq), fmt.Sprintf("%032x", seq+1000)
		proofs = append(proofs, map[string]any{"policy": 1, "instance": req.Instance, "input": input, "turn": turn,
			"response": response, "terminal": helperWatermark(pagingTestBound(seq + 3)), "receipt": helperWatermark(pagingTestBound(seq + 4))})
		rows = append(rows, map[string]string{"id": fmt.Sprintf("event/%d/input_received", seq), "role": "user", "text": "[masked user]"},
			map[string]string{"id": response + "/0", "role": "assistant", "text": "[masked assistant]"})
	}
	var next uint64
	if inputs[0] != req.Initial.Sequence {
		next = inputs[0]
	}
	return map[string]any{"type": "protected_pairs_page", "session": session, "request": req,
		"page_watermark": helperWatermark(pagingTestBound(req.Through)), "proofs": proofs, "rows": rows,
		"next_before": next, "more": next != 0}, proofs, rows
}

func fakeProtectedPager(scanner *bufio.Scanner, out *json.Encoder, log *os.File, scenario, session string) int {
	out.SetEscapeHTML(false)
	directory, journal := protectedFileID{"1", "2"}, protectedFileID{"1", "18446744073709551615"}
	var stoppedDigest string
	if stopped, ok := strings.CutPrefix(scenario, "paging-stopped-"); ok {
		dir := filepath.Join(filepath.Dir(log.Name()), "sessions", session)
		path := filepath.Join(dir, "journal.bin")
		var stats [2]unix.Stat_t
		if unix.Lstat(dir, &stats[0]) != nil || unix.Lstat(path, &stats[1]) != nil {
			return 2
		}
		var err error
		stoppedDigest, err = pagingFixtureDigest(path)
		if err != nil {
			return 2
		}
		fileID := func(stat unix.Stat_t) protectedFileID {
			return protectedIdentity(ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino})
		}
		directory, journal = fileID(stats[0]), fileID(stats[1])
		scenario = "paging-" + stopped
	}
	var reads int
	var latest uint64
	var archiveRequest []byte
	for scanner.Scan() {
		var req protectedPagingRequest
		dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		dec.DisallowUnknownFields()
		err := dec.Decode(&req)
		bound := pagingTestBound(req.Watermark.Sequence)
		if stoppedDigest != "" {
			bound.SHA256 = stoppedDigest
		}
		wantInitial := protectedInitial{Sequence: 2, ID: protectedInitialID}
		var wantFork protectedFork
		var wantSeal helperWatermark
		fork := scenario == "paging-fork-seed" || scenario == "paging-fork-rotated"
		if fork {
			wantInitial, wantFork = protectedInitial{}, pagingFixtureForkOrigin().protectedFork()
			if scenario == "paging-fork-rotated" {
				wantSeal = helperWatermark(pagingTestBound(11))
			}
		}
		if err != nil || !echoesProtectedPaging(scanner.Bytes(), req) ||
			req.Instance != protectedInstance || req.Initial != wantInitial || req.Fork != wantFork ||
			fork && req.Sealed != wantSeal ||
			req.Directory != directory || req.Journal != journal ||
			req.Watermark != helperWatermark(bound) ||
			(req.Before == 0 && req.Through != req.Watermark.Sequence) || (req.Before != 0 && req.Before != 22) {
			fmt.Fprintln(log, "invalid-request")
			return 2
		}
		fmt.Fprintf(log, "paging-read %d %d %d\n", req.Watermark.Sequence, req.Through, req.Before)
		reads++
		var reply map[string]any
		switch scenario {
		case "paging-fork-seed", "paging-fork-rotated":
			reply, _, _ = pagingTestPage(session, req, 22)
			if scenario == "paging-fork-seed" || req.Before != 0 {
				seed, seedRows := pagingFixtureForkPair()
				proofs, rows := []map[string]any{seed}, seedRows
				if req.Before != 0 {
					_, localProofs, localRows := pagingTestPage(session, req, 4)
					localProofs[0]["instance"] = secondProtectedFixtureInstance
					proofs, rows = append(proofs, localProofs...), append(rows, localRows...)
				}
				reply["proofs"], reply["rows"], reply["more"], reply["next_before"] = proofs, rows, false, 0
			}
		case "paging-continuity", "paging-unchanged-writer":
			sealSeq := uint64(21)
			if scenario == "paging-unchanged-writer" {
				sealSeq = 11
			}
			if req.Sealed != helperWatermark(pagingTestBound(sealSeq)) {
				fmt.Fprintln(log, "invalid-seal")
				return 2
			}
			page, proofs, _ := pagingTestPage(session, req, 22)
			if req.Before != 0 {
				page, proofs, _ = pagingTestPage(session, req, 2, 12)
				proofs[0]["instance"] = firstProtectedFixtureInstance
				if scenario == "paging-continuity" {
					proofs[1]["instance"] = secondProtectedFixtureInstance
				}
			}
			reply = page
		case "paging-old":
			reply = map[string]any{"type": "protected_direct_page", "rows": []string{}}
		case "paging-stalled":
			reply = pagingTestProgress(session, req, 20, 10)
		case "paging-after-page":
			if reads > 1 {
				reply = pagingTestProgress(session, req, 40, 40)
			}
		case "paging-unframed":
			fmt.Fprint(os.Stdout, `{"type":"protected_progress"`)
			return 0
		case "paging-blocked":
			time.Sleep(time.Hour)
			return 2
		case "paging-oversized":
			fmt.Fprintln(os.Stdout, strings.Repeat("x", MaxPageBytes))
			return 0
		case "paging-hold":
			reply = map[string]any{"type": "coverage_hold", "reason": "contradiction", "rows": []string{}}
		case "paging-escaped":
			page, _, rows := pagingTestPage(session, req, 2, 12, 22)
			for _, row := range rows {
				row["text"] = strings.Repeat("<", helperTextBytes)
			}
			reply = page
		case "paging-archive-regress", "paging-archive-echo", "paging-archive-rows",
			"paging-archive-unavailable", "paging-archive-limit", "paging-archive-unsupported":
			reply = pagingTestProgress(session, req, 20, 10)
			if reads > 1 {
				switch scenario {
				case "paging-archive-regress":
					reply = pagingTestProgress(session, req, 40, 9)
				case "paging-archive-echo":
					req.Through--
					reply = pagingTestProgress(session, req, 40, 20)
				case "paging-archive-rows":
					reply = pagingTestProgress(session, req, 40, 20)
					reply["rows"] = []string{"unexpected"}
				case "paging-archive-unavailable":
					reply = map[string]any{"type": "error", "code": "unavailable"}
				case "paging-archive-limit":
					reply = map[string]any{"type": "coverage_hold", "reason": "limit", "rows": []string{}}
				case "paging-archive-unsupported":
					reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []string{}}
				}
			}
		case "paging-archive-progress":
			if archiveRequest == nil {
				archiveRequest = bytes.Clone(scanner.Bytes())
			} else if !bytes.Equal(archiveRequest, scanner.Bytes()) {
				fmt.Fprintln(log, "changed-request")
				return 2
			}
			fallthrough
		case "paging-progress":
			switch {
			case reads == 1:
				reply = pagingTestProgress(session, req, 20, 10)
			case reads == 2:
				reply = pagingTestProgress(session, req, 40, 39)
			case reads == 3:
				reply = pagingTestProgress(session, req, 40, 40)
			case req.Watermark.Sequence == 60 && latest != 60:
				reply = pagingTestProgress(session, req, 50, 40)
			}
		}
		if reply == nil {
			if req.Before != 0 {
				reply, _, _ = pagingTestPage(session, req, 2, 12)
			} else {
				reply, _, _ = pagingTestPage(session, req, req.Through-18, req.Through-8)
			}
		}
		if stoppedDigest != "" && reply["type"] == "protected_pairs_page" {
			reply["page_watermark"] = req.Watermark
		}
		latest = req.Watermark.Sequence
		if out.Encode(reply) != nil {
			return 2
		}
	}
	return 0
}

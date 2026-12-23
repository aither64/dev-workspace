//go:build linux

package history

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestProtectedReleasedIntervalOwnerCuts(t *testing.T) {
	req := intervalTestRequest()
	ref := testView().Conversation
	lock := ownerlaunch.JournalFileID{Device: 2, Inode: 9}
	snapshot := ownerlaunch.JournalSnapshot{
		Dotdir: "/fixture/state", Executable: "/fixture/writer",
		Owner:     ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: req.Instance},
		Directory: ownerlaunch.JournalFileID{Device: 2, Inode: 7}, Journal: ownerlaunch.JournalFileID{Device: 2, Inode: 8},
		Sequence: req.Watermark.Sequence, End: req.Watermark.End, SHA256: req.Watermark.SHA256,
	}
	old := snapshot
	old.Owner.InstanceID = strings.Repeat("b", 32)
	old.Sequence, old.End, old.SHA256 = 29, 2900, strings.Repeat("8", 64)
	idle := old
	idle.Owner.InstanceID = strings.Repeat("c", 32)
	chain := ReleasedIntervalChain{BoundaryOwner: old.Owner, Lock: lock, Seals: []ownerlaunch.StoppedJournalSnapshot{
		{JournalSnapshot: old, Lock: lock}, {JournalSnapshot: idle, Lock: lock},
	}}
	admission := ProtectedIntervalAdmission{
		Conversation: ref, Owner: snapshot.Owner, Reader: "/fixture/reader", Policy: strings.Repeat("a", 64),
		Check: func(ctx context.Context) error { return ctx.Err() },
		Pin:   recoveryIntervalFixturePin{snapshot: snapshot}, Chain: &chain,
		Operation: req.Interval.Operation, Predecessor: req.Interval.Predecessor, ConfigSHA256: req.Interval.ConfigSHA256,
		InitialSeq: req.Initial.Sequence, InitialID: req.Initial.ID,
		Cut: Watermark{Sequence: 21, End: 2100, SHA256: strings.Repeat("d", 64)}, Boundary: Watermark(req.Interval.Boundary),
	}
	pool := NewHelperPool()
	defer pool.Close()
	live, err := pool.ProtectedIntervalSource(admission)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := pool.protectedIntervalSource(admission, snapshot, lock, admission.Pin.Recheck)
	if err != nil {
		t.Fatal(err)
	}
	key := [32]byte{1}
	if live.CursorKey(key) == stopped.CursorKey(key) || live.source.key == stopped.source.key {
		t.Fatal("live and stopped scopes collided")
	}
	req = live.request
	wire, err := json.Marshal(req)
	if err != nil || req.Interval.Version != 2 || !req.echoed(wire) {
		t.Fatalf("invalid v2 request: %v", err)
	}
	tampered := strings.Replace(string(wire), idle.Owner.InstanceID, old.Owner.InstanceID, 1)
	if req.echoed([]byte(tampered)) {
		t.Fatal("crossed issuer echo accepted")
	}
	groups := protectedPagingRequest{Instance: req.Instance, continuity: req.continuity}
	if groups.producer(24).instance != old.Owner.InstanceID || groups.producer(30).instance != req.Instance {
		t.Fatal("idle owner incorrectly assigned a turn")
	}
	response := strings.Repeat("6", 32)
	proof := map[string]any{
		"v": 4, "policy": 1, "turn": strings.Repeat("5", 32), "instance": old.Owner.InstanceID,
		"start": 24, "kind": "direct", "outcome": "turn_completed",
		"input": map[string]any{"seq": 24, "source": "submit", "request": strings.Repeat("7", 32)},
		"items": []map[string]any{
			{"seq": 24, "role": "user", "id": "event/24/input_received"},
			{"seq": 27, "role": "assistant", "id": response + "/0"},
		},
		"close":   helperWatermark{28, 2800, strings.Repeat("9", 64)},
		"receipt": helperWatermark{29, 2900, old.SHA256},
	}
	reply := map[string]any{
		"type": "protected_interval_page", "session": ref.NativeID, "request": req, "gap": true,
		"page_watermark": helperWatermark(req.Watermark), "more": false, "next_before": 0,
		"proofs": []any{proof}, "rows": []map[string]any{
			{"role": "user", "id": "event/24/input_received", "text": "input"},
			{"role": "assistant", "id": response + "/0", "text": "answer"},
		},
	}
	decode := func() (protectedIntervalResult, error) {
		raw, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		return decodeProtectedInterval(readProtectedObject(raw, 12), ref, req, pagingProgress{}, nil)
	}
	if result, err := decode(); err != nil || len(result.page.Rows) != 2 {
		t.Fatalf("proved earlier issuer: %v", err)
	}
	submit := proof["input"]
	proof["input"] = map[string]any{"seq": 24, "source": "terminal"}
	result, err := decode()
	if err != nil || len(result.page.Rows) != 2 {
		t.Fatalf("proved terminal-origin group: rows=%d err=%v", len(result.page.Rows), err)
	}
	if input := result.page.Rows[0].Input; input != (ProtectedTurnInput{Sequence: 24}) {
		t.Fatalf("terminal-origin group carried Submit metadata: %+v", input)
	}
	proof["input"] = map[string]any{"seq": 24, "source": "terminal", "request": strings.Repeat("7", 32)}
	if _, err := decode(); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("terminal-origin group accepted a fabricated Submit receipt: %v", err)
	}
	proof["input"] = submit
	proof["instance"] = req.Instance
	if _, err := decode(); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("crossed receipt issuer: %v", err)
	}
	proof["instance"] = old.Owner.InstanceID
	proof["close"], proof["receipt"] = helperWatermark{30, 3000, old.SHA256}, helperWatermark{31, 3100, old.SHA256}
	if _, err := decode(); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("turn crossed a seal: %v", err)
	}
	chain.Seals[0].Lock.Inode++
	if _, err := pool.ProtectedIntervalSource(admission); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("crossed lock: %v", err)
	}
	if req.continuity.seals[0].Lock != lock {
		t.Fatal("issued source retained caller-mutable seals")
	}
}

func TestProtectedReleasedIntervalFrameLimit(t *testing.T) {
	req := intervalTestRequest()
	req.Interval.Version = 2
	for i := 10; i < 50; i++ {
		req.Interval.Prior = append(req.Interval.Prior, protectedIntervalIssuer{
			Instance: fmt.Sprintf("%032x", i), Through: req.Interval.Boundary,
		})
	}
	if !req.valid() {
		t.Fatal("idle chain failed coordinate validation")
	}
	if _, err := req.MarshalJSON(); !errors.Is(err, ErrHelperLimit) {
		t.Fatalf("oversized chain: %v", err)
	}
}

func TestProtectedReleasedIntervalStoppedProgress(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		want  error
	}{
		{"settled", 3, nil},
		{"stalled", 2, ErrSourceLost},
		{"crossed", 2, ErrSourceLost},
		{"withdrew", 1, ErrSourceLost},
		{"pin-lost", 1, ErrSourceLost},
		{"canceled", 1, context.Canceled},
		{"stream-canceled", 0, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, stopped, admissionCheck := stoppedPagingFixture(t, "interval-"+tc.name)
			snapshot := stopped.Journal
			alias := filepath.Join(snapshot.Dotdir, "sessions", snapshot.Owner.SessionID, "lock.recovery")
			if err := os.Link(filepath.Join(filepath.Dir(alias), "lock"), alias); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			pin, err := ownerlaunch.OpenStoppedJournal(ctx, snapshot, func(ctx context.Context, now ownerlaunch.StoppedJournalSnapshot) error {
				candidate := stopped
				candidate.Journal = now
				return admissionCheck(ctx, candidate)
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pin.Close()
			pool := NewHelperPool()
			defer pool.Close()
			checks, afterFirst := 0, 0
			req := intervalTestRequest()
			chain := &ReleasedIntervalChain{BoundaryOwner: snapshot.Owner, Lock: snapshot.Lock}
			if tc.name == "stream-canceled" {
				cut := Watermark(req.Interval.Boundary)
				for i := 1; i <= 55; i++ {
					seal := snapshot
					seal.Owner.InstanceID = fmt.Sprintf("%032x", i)
					seal.Sequence, seal.End, seal.SHA256 = cut.Sequence, cut.End, cut.SHA256
					chain.Seals = append(chain.Seals, seal)
				}
				chain.BoundaryOwner = chain.Seals[0].Owner
				go func() {
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
							log, _ := os.ReadFile(filepath.Join(fixture.Dotdir, "traffic"))
							if strings.Contains(string(log), "prior-upload") {
								cancel()
								return
							}
						}
					}
				}()
			}
			source, err := pool.StoppedProtectedIntervalSource(ctx, ProtectedIntervalAdmission{
				Conversation: fixture.Conversation, Owner: snapshot.Owner, Reader: fixture.Executable,
				Policy: strings.Repeat("a", 64), Chain: chain,
				InitialSeq: req.Initial.Sequence, InitialID: req.Initial.ID, Operation: req.Interval.Operation,
				Predecessor: req.Interval.Predecessor, ConfigSHA256: req.Interval.ConfigSHA256,
				Cut: Watermark{Sequence: 21, End: 2100, SHA256: strings.Repeat("9", 64)}, Boundary: Watermark(req.Interval.Boundary),
				Check: func(ctx context.Context) error {
					checks++
					log, err := os.ReadFile(filepath.Join(fixture.Dotdir, "traffic"))
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					if strings.Count(string(log), "interval-read") == 1 {
						afterFirst++
					}
					if afterFirst == 2 {
						switch tc.name {
						case "withdrew":
							return ErrSourceLost
						case "pin-lost":
							if err := os.Remove(alias); err != nil {
								t.Fatal(err)
							}
						case "canceled":
							cancel()
						}
					}
					return ctx.Err()
				},
			}, pin)
			if err != nil {
				t.Fatal(err)
			}
			bound := source.Watermark()
			page, err := source.ReadHistoryPage(ctx, PageRequest{Target: fixture.Conversation, Watermark: bound, Before: bound.Sequence + 1})
			if !errors.Is(err, tc.want) || len(page.Rows) != 0 || tc.want == nil && (page.More || page.Watermark != bound || checks < 7) {
				t.Fatalf("stopped progress page: %+v, checks=%d: %v", page, checks, err)
			}
			log := traffic(t, fixture)
			if strings.Count(log, "protected-start") != 1 || strings.Count(log, "interval-read") != tc.reads {
				t.Fatalf("unexpected stopped helper exchanges: %q", log)
			}
			if tc.name == "stream-canceled" && strings.Count(log, "prior-upload") != 1 {
				t.Fatal("cancellation did not interrupt the first issuer acknowledgement")
			}
		})
	}
}

func fakeStoppedIntervalPager(input *bufio.Scanner, output *json.Encoder, log *os.File, scenario, session string) int {
	if strings.HasSuffix(scenario, "-stream-canceled") {
		if !input.Scan() || output.Encode(map[string]any{
			"type": "protected_interval_prior_ready", "session": session, "request": json.RawMessage(input.Bytes()),
		}) != nil || !input.Scan() {
			return 2
		}
		fmt.Fprintln(log, "prior-upload")
		// Hold this acknowledgement until cancellation closes the pipe. A
		// later frame means the producer wrote ahead of the acknowledgement.
		if input.Scan() {
			fmt.Fprintln(log, "interval-read")
			return 2
		}
		return 0
	}
	var first string
	for reads := 1; input.Scan(); reads++ {
		if reads == 1 {
			first = input.Text()
		} else if input.Text() != first {
			return 2
		}
		var frame map[string]json.RawMessage
		if json.Unmarshal(input.Bytes(), &frame) != nil {
			return 2
		}
		fmt.Fprintln(log, "interval-read")
		reply := map[string]any{"session": session, "request": frame, "rows": []string{}}
		if reads < 3 {
			advance := reads
			if strings.HasSuffix(scenario, "-stalled") {
				advance = 1
			}
			if reads == 2 && strings.HasSuffix(scenario, "-crossed") {
				frame["before"] = json.RawMessage("30")
			}
			reply["type"], reply["staged"], reply["checked"] = "protected_progress", 10*advance, 8*advance
		} else {
			reply["type"], reply["gap"], reply["page_watermark"] = "protected_interval_page", true, frame["watermark"]
			reply["more"], reply["next_before"], reply["proofs"] = false, 0, []any{}
		}
		if output.Encode(reply) != nil {
			return 2
		}
	}
	return 0
}

type releasedIntervalCase struct {
	Role         string
	Session      string
	Cut          helperWatermark
	MemberDirect MemberDirectInputs `json:"member_direct"`
	Request      struct {
		Instance  string
		Initial   protectedInitial
		Startup   sessionview.StartupAnchor
		Interval  protectedIntervalScope
		Watermark helperWatermark
	}
}

func readReleasedIntervalCases(t *testing.T, fixture string) []releasedIntervalCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []releasedIntervalCase
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) != 2 ||
		cases[0].Role != "lead" || cases[1].Role != "startup" {
		t.Fatalf("invalid paired fixture: %v", err)
	}
	return cases
}

func openReleasedIntervalFixture(t *testing.T, fixture, reader string, c releasedIntervalCase,
) (ProtectedIntervalAdmission, *ownerlaunch.StoppedJournalPin, ownerlaunch.JournalSnapshot) {
	t.Helper()
	req := c.Request
	dotdir := t.TempDir()
	if err := os.Chmod(dotdir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dotdir, "sessions", c.Session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"journal.bin", "history.idx"} {
		payload, err := os.ReadFile(filepath.Join(fixture, c.Role, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lock := filepath.Join(dir, "lock")
	alias := filepath.Join(dir, "lock.recovery")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(lock, alias); err != nil {
		t.Fatal(err)
	}
	fileID := func(path string) ownerlaunch.JournalFileID {
		t.Helper()
		var stat unix.Stat_t
		if err := unix.Lstat(path, &stat); err != nil {
			t.Fatal(err)
		}
		return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
	}
	ref := testView().Conversation
	ref.NativeID = c.Session
	want := ownerlaunch.StoppedJournalSnapshot{
		Lock: fileID(lock),
		JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner:  ownerlaunch.Owner{SessionID: c.Session, InstanceID: req.Instance, PID: 1, StartTicks: 1, BootID: "fixture"},
			Dotdir: dotdir, Executable: reader, Directory: fileID(dir), Journal: fileID(filepath.Join(dir, "journal.bin")),
			Sequence: req.Watermark.Sequence, End: req.Watermark.End, SHA256: req.Watermark.SHA256,
		},
	}
	check := func(ctx context.Context, selected ownerlaunch.StoppedJournalSnapshot) error {
		if selected != want {
			return ErrSourceLost
		}
		return ctx.Err()
	}
	ctx := t.Context()
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, want, check)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pin.Close() })
	chain := &ReleasedIntervalChain{Lock: want.Lock}
	for _, owner := range req.Interval.Prior {
		seal := want
		seal.Owner.InstanceID = owner.Instance
		seal.Sequence, seal.End, seal.SHA256 = owner.Through.Sequence, owner.Through.End, owner.Through.SHA256
		chain.Seals = append(chain.Seals, seal)
	}
	chain.BoundaryOwner = chain.Seals[0].Owner
	return ProtectedIntervalAdmission{
		Conversation: ref, Owner: want.Owner, Reader: reader, Policy: strings.Repeat("a", 64),
		Check: func(ctx context.Context) error { return ctx.Err() }, Chain: chain,
		InitialSeq: req.Initial.Sequence, InitialID: req.Initial.ID, Startup: req.Startup,
		MemberDirect: &c.MemberDirect,
		Operation:    req.Interval.Operation, Predecessor: req.Interval.Predecessor, ConfigSHA256: req.Interval.ConfigSHA256,
		Cut: Watermark(c.Cut), Boundary: Watermark(req.Interval.Boundary),
	}, pin, want.JournalSnapshot
}

func TestProtectedReleasedIntervalStoppedHelper(t *testing.T) {
	fixture, reader := os.Getenv("SNAG_TEST_RELEASED_INTERVAL_FIXTURES"), os.Getenv("SNAG_TEST_RELEASED_INTERVAL_READER")
	if fixture == "" || reader == "" {
		t.Skip("requires the paired passive reader and codec fixtures")
	}
	c := readReleasedIntervalCases(t, fixture)[0]
	admission, pin, snapshot := openReleasedIntervalFixture(t, fixture, reader, c)
	pool := NewHelperPool()
	defer pool.Close()
	ctx := t.Context()
	source, err := pool.StoppedProtectedIntervalSource(ctx, admission, pin)
	if err != nil {
		t.Fatal(err)
	}
	bound := source.Watermark()
	request := PageRequest{Target: admission.Conversation, Watermark: bound, Before: bound.Sequence + 1}
	newest, err := source.ReadHistoryPage(ctx, request)
	if err != nil || len(newest.Rows) != 100 || !newest.More {
		t.Fatalf("stopped newest: %d rows: %v", len(newest.Rows), err)
	}
	request.Before = newest.NextBefore
	older, err := source.ReadHistoryPage(ctx, request)
	if err != nil || len(older.Rows) != 2 || older.More {
		t.Fatalf("stopped older: %d rows: %v", len(older.Rows), err)
	}
	alias := filepath.Join(snapshot.Dotdir, "sessions", snapshot.Owner.SessionID, "lock.recovery")
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if page, err := source.ReadHistoryPage(ctx, request); !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
		t.Fatalf("lost stopped lock pair released rows: %d: %v", len(page.Rows), err)
	}
}

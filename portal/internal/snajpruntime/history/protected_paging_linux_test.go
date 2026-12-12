package history

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
)

func pagingTestBound(seq uint64) Watermark {
	return Watermark{Sequence: seq, End: 64*1024*1024 + seq*100, SHA256: fmt.Sprintf("%064x", seq)}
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
	var reads int
	var latest uint64
	for scanner.Scan() {
		var req protectedPagingRequest
		dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || !echoesProtectedPaging(scanner.Bytes(), req) ||
			req.Instance != protectedInstance || req.Initial != (protectedInitial{Sequence: 2, ID: protectedInitialID}) ||
			req.Directory != (protectedFileID{"1", "2"}) || req.Journal != (protectedFileID{"1", "18446744073709551615"}) ||
			req.Watermark != helperWatermark(pagingTestBound(req.Watermark.Sequence)) ||
			(req.Before == 0 && req.Through != req.Watermark.Sequence) || (req.Before != 0 && req.Before != 22) {
			fmt.Fprintln(log, "invalid-request")
			return 2
		}
		fmt.Fprintf(log, "paging-read %d %d %d\n", req.Watermark.Sequence, req.Through, req.Before)
		reads++
		var reply map[string]any
		switch scenario {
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
		latest = req.Watermark.Sequence
		if out.Encode(reply) != nil {
			return 2
		}
	}
	return 0
}

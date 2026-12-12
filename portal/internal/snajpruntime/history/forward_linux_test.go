package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fakeForwardHistory(input *bufio.Scanner, output *json.Encoder, log *os.File, scenario, session string) int {
	ready := "forward_ready"
	if scenario == "reverse-handshake" {
		ready = "ready"
	}
	if output.Encode(map[string]string{"type": ready, "session": session}) != nil {
		return 1
	}
	responseID := strings.Repeat("a", 32)
	var baseline uint64
	requests := 0
	for input.Scan() {
		fields := readHelperObject(input.Bytes())
		bound, ok := readHelperWatermark(fields["watermark"])
		if !ok || len(fields) != 1 {
			return 2
		}
		fmt.Fprintf(log, "preview %d\n", bound.Sequence)
		if requests == 0 {
			baseline = bound.Sequence
		}
		requests++
		row := map[string]any{"id": responseID + "/0", "role": "assistant", "text": "safe fragment", "clipped": false}
		reply := map[string]any{
			"type": "preview", "session": session, "watermark": helperWatermark(bound),
			"status": "ok", "durable_seq": baseline, "rows": []map[string]any{row},
		}
		switch scenario {
		case "forward-blocked":
			time.Sleep(time.Hour)
			return 2
		case "oversized":
			fmt.Fprintln(os.Stdout, strings.Repeat("x", MaxPageBytes))
			return 0
		case "truncated":
			fmt.Fprint(os.Stdout, "{\"type\":\"preview\"")
			return 0
		case "reset", "limit-error", "expired":
			if requests > 1 {
				code := strings.TrimSuffix(scenario, "-error")
				output.Encode(map[string]string{"type": "error", "code": code})
				return 0
			}
		case "gap":
			if requests > 1 {
				reply["status"], reply["durable_seq"], reply["rows"] = "gap", bound.Sequence, []PreviewRow{}
			}
		case "limit":
			if requests > 1 {
				reply["status"], reply["durable_seq"], reply["rows"] = "limit", bound.Sequence, []PreviewRow{}
			}
		case "changed-target":
			reply["session"] = strings.Repeat("b", 32)
		case "changed-bound":
			reply["watermark"] = helperWatermark{bound.Sequence, bound.End + 1, bound.SHA256}
		case "unknown-status":
			reply["status"] = "pending"
		case "bootstrap-behind":
			reply["durable_seq"] = bound.Sequence - 1
		case "durable-future":
			reply["durable_seq"] = bound.Sequence + 1
		case "durable-regression":
			if requests > 1 {
				reply["durable_seq"] = baseline - 1
			}
		case "same-bound-change":
			if requests > 1 {
				row["text"] = "different fragment"
			}
		case "nonempty-gap":
			reply["status"] = "gap"
		case "limit-behind":
			reply["status"], reply["durable_seq"], reply["rows"] = "limit", bound.Sequence-1, []PreviewRow{}
		case "null-rows":
			reply["rows"] = nil
		case "too-many":
			rows := make([]map[string]any, MaxEntries+1)
			for i := range rows {
				rows[i] = map[string]any{"id": fmt.Sprintf("%s/%d", responseID, i), "role": "assistant", "text": "x", "clipped": false}
			}
			reply["rows"] = rows
		case "role":
			row["role"] = "tool"
		case "ordinal":
			row["id"] = responseID + "/00"
		case "other-response":
			reply["rows"] = []map[string]any{row, {"id": strings.Repeat("b", 32) + "/1", "role": "assistant", "text": "x", "clipped": false}}
		case "duplicate-field":
			fmt.Fprintf(os.Stdout, "{\"type\":\"preview\",\"type\":\"preview\"}\n")
			return 0
		case "extra-row-field":
			row["turn_id"] = "unknown"
		case "control":
			row["text"] = "bad\x1b"
		case "oversized-text":
			row["text"] = strings.Repeat("x", helperTextBytes+1)
		case "clipped-missing":
			delete(row, "clipped")
		case "clipped-wrong":
			row["clipped"] = true
		case "clipped":
			row["clipped"] = true
			row["text"] = strings.Repeat("x", helperTextBytes-len(previewClippedSuffix)-3) + previewClippedSuffix
		}
		if output.Encode(reply) != nil {
			return 1
		}
	}
	return 0
}

func forwardFixture(t *testing.T, pool *HelperPool, admission HelperAdmission) *ForwardSource {
	t.Helper()
	source, err := pool.ForwardFixture(admission)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func advancedPreviewBound(initial Watermark) Watermark {
	return Watermark{Sequence: initial.Sequence + 1, End: initial.End + 20, SHA256: strings.Repeat("e", 64)}
}

func TestForwardFixtureExactRetractionsAndImmutableSetup(t *testing.T) {
	for _, scenario := range []string{"gap", "limit", "clipped"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admission := fakeAdmission(t, scenario)
			source := forwardFixture(t, pool, admission)
			admission.Redactions[0] = "changed"
			bound := testView().Watermark
			first, err := source.ReadPreview(t.Context(), bound)
			if err != nil || first.Target != admission.Conversation || first.Watermark != bound ||
				first.DurableSequence != bound.Sequence || first.Status != PreviewOK || len(first.Rows) != 1 ||
				first.Rows[0].Clipped != (scenario == "clipped") {
				t.Fatalf("first preview = %+v, %v", first, err)
			}
			// A caller mutating rows cannot modify another equal-bound reply.
			first.Rows[0].Text = "mutated locally"
			bound = advancedPreviewBound(bound)
			next, err := source.ReadPreview(t.Context(), bound)
			want := PreviewStatus(scenario)
			if scenario == "clipped" {
				want = PreviewOK
			}
			if err != nil || next.Status != want || next.Watermark != bound {
				t.Fatalf("advance = %+v, %v", next, err)
			}
			if want != PreviewOK && (next.Rows == nil || len(next.Rows) != 0 || next.DurableSequence != bound.Sequence) {
				t.Fatalf("certified retraction = %+v", next)
			}
			repeat, err := source.ReadPreview(t.Context(), bound)
			if err != nil || !reflect.DeepEqual(repeat, next) {
				t.Fatalf("repeat = %+v, %v", repeat, err)
			}
			log := traffic(t, admission)
			if strings.Count(log, "start ") != 1 || !strings.Contains(log, " forward fixture-token\n") || strings.Count(log, "preview ") != 3 {
				t.Fatalf("unexpected child exchanges: %s", log)
			}
		})
	}
}

func TestForwardRefusesMalformedFramesAndRetires(t *testing.T) {
	for _, scenario := range []string{"reverse-handshake", "bad-ready", "oversized", "truncated", "changed-target",
		"changed-bound", "unknown-status", "bootstrap-behind", "durable-future", "nonempty-gap", "limit-behind",
		"null-rows", "too-many", "role", "ordinal", "other-response", "duplicate-field", "extra-row-field",
		"control", "oversized-text", "clipped-missing", "clipped-wrong",
		"same-bound-change", "durable-regression", "reset", "limit-error", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			source := forwardFixture(t, pool, fakeAdmission(t, scenario))
			bound := testView().Watermark
			result, err := source.ReadPreview(t.Context(), bound)
			switch scenario {
			case "same-bound-change", "durable-regression", "reset", "limit-error", "expired":
				if err != nil {
					t.Fatalf("bootstrap = %v", err)
				}
				if scenario != "same-bound-change" {
					bound = advancedPreviewBound(bound)
				}
				result, err = source.ReadPreview(t.Context(), bound)
			}
			want := ErrSourceLost
			if scenario == "limit-error" {
				want = ErrHelperLimit
			}
			if !errors.Is(err, want) || len(result.Rows) != 0 || len(pool.running) != 0 {
				t.Fatalf("invalid reply escaped or child retained: %+v, %v", result, err)
			}
			if _, err := source.ReadPreview(t.Context(), bound); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("retired projection reopened: %v", err)
			}
		})
	}
}

func TestForwardAdmissionChangeFencesBothLanes(t *testing.T) {
	pool := newHelperPool(2, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	admission.Redactions = []string{}
	view := testView()
	request := newestRequest(view)
	older := request
	older.Before = 7
	reverse := bindHelper(t, pool, admission)
	if _, err := reverse.ReadHistoryPage(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	forward := forwardFixture(t, pool, admission)
	if _, err := forward.ReadPreview(t.Context(), view.Watermark); err != nil {
		t.Fatal(err)
	}
	if _, err := reverse.ReadHistoryPage(t.Context(), older); err != nil {
		t.Fatalf("forward disturbed the older cursor: %v", err)
	}
	if log := traffic(t, admission); strings.Count(log, "start ") != 2 || !strings.Contains(log, " forward \n") {
		t.Fatalf("distinct live lanes with known empty setup: %s", log)
	}
	unused := forwardFixture(t, pool, admission)
	admission.RedactionRevision = "new-protection"
	changed := forwardFixture(t, pool, admission)
	if _, err := changed.ReadPreview(t.Context(), view.Watermark); err != nil {
		t.Fatal(err)
	}
	for _, old := range []*ForwardSource{forward, unused} {
		if _, err := old.ReadPreview(t.Context(), view.Watermark); !errors.Is(err, ErrSourceLost) {
			t.Fatalf("stale forward replaced current authority: %v", err)
		}
	}
	if _, err := reverse.ReadHistoryPage(t.Context(), older); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("old reverse cursor survived changed authority: %v", err)
	}
	forward.Close()
	if _, err := changed.ReadPreview(t.Context(), view.Watermark); err != nil {
		t.Fatalf("old close affected successor: %v", err)
	}
	newReverse := bindHelper(t, pool, admission)
	if _, err := newReverse.ReadHistoryPage(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	changed.Close()
	if _, err := changed.ReadPreview(t.Context(), view.Watermark); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("closed forward reopened: %v", err)
	}
	if _, err := newReverse.ReadHistoryPage(t.Context(), older); err != nil {
		t.Fatalf("forward close retired reverse under unchanged authority: %v", err)
	}
}

func TestForwardSharesCapacityWithoutEvictingReverse(t *testing.T) {
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	request := newestRequest(testView())
	forward := forwardFixture(t, pool, admission)
	if _, err := forward.ReadPreview(t.Context(), request.Watermark); err != nil {
		t.Fatal(err)
	}
	reverse := bindHelper(t, pool, admission)
	if _, err := reverse.ReadHistoryPage(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := forward.ReadPreview(t.Context(), request.Watermark); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("reverse failed to reclaim capacity: %v", err)
	}
	other := forwardFixture(t, pool, admission)
	if _, err := other.ReadPreview(t.Context(), request.Watermark); !errors.Is(err, ErrHelperUnavailable) {
		t.Fatalf("forward evicted the existing reverse cursor: %v", err)
	}
	request.Before = 7
	if _, err := reverse.ReadHistoryPage(t.Context(), request); err != nil || len(pool.running) != 1 {
		t.Fatalf("older page after refusal = %v", err)
	}
}

func TestForwardActiveLossKeepsReverseCursor(t *testing.T) {
	pool := newHelperPool(2, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "forward-blocked")
	request := newestRequest(testView())
	reverse := bindHelper(t, pool, admission)
	if _, err := reverse.ReadHistoryPage(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	forward := forwardFixture(t, pool, admission)
	done := make(chan error, 1)
	go func() {
		_, err := forward.ReadPreview(t.Context(), request.Watermark)
		done <- err
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(5 * time.Second)
	for !strings.Contains(traffic(t, admission), "preview 10\n") {
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("forward exchange did not start")
		}
	}
	forward.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ErrSourceLost) || len(pool.running) != 1 {
			t.Fatalf("lost forward exchange did not join its child: %v", err)
		}
	case <-deadline:
		t.Fatal("lost forward exchange did not finish")
	}
	request.Before = 7
	if _, err := reverse.ReadHistoryPage(t.Context(), request); err != nil {
		t.Fatalf("forward loss disturbed reverse cursor: %v", err)
	}
}

func TestForwardRequiresCommittedLiveBound(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	admission.Stopped, admission.LiveOwner = true, ""
	if _, err := pool.ForwardFixture(admission); !errors.Is(err, ErrHelperUnavailable) {
		t.Fatalf("stopped forward admission = %v", err)
	}
	admission.Stopped, admission.LiveOwner, admission.Redactions = false, "owner", nil
	if _, err := pool.ForwardFixture(admission); !errors.Is(err, ErrHelperUnavailable) {
		t.Fatalf("unspecified redaction admission = %v", err)
	}
	admission.Redactions = []string{}
	source := forwardFixture(t, pool, admission)
	if _, err := source.ReadPreview(t.Context(), Watermark{}); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("unproved watermark = %v", err)
	}
	if _, err := os.Stat(filepath.Join(admission.Dotdir, "traffic")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid admission launched a child: %v", err)
	}

	source = forwardFixture(t, pool, admission)
	bound := testView().Watermark
	if _, err := source.ReadPreview(t.Context(), bound); err != nil {
		t.Fatal(err)
	}
	changed := bound
	changed.End++
	if _, err := source.ReadPreview(t.Context(), changed); !errors.Is(err, ErrSourceLost) ||
		len(pool.running) != 0 || strings.Count(traffic(t, admission), "preview ") != 1 {
		t.Fatalf("contradictory bound reached the child or did not close it: %v", err)
	}
}

func TestForwardNativeFixture(t *testing.T) {
	binary, seeder := os.Getenv("SNAJPAGENT_FORWARD_FIXTURE_BINARY"), os.Getenv("SNAJPAGENT_FORWARD_FIXTURE_SEEDER")
	if binary == "" || seeder == "" {
		t.Skip("requires the built native history fixture")
	}
	root := t.TempDir()
	dotdir := filepath.Join(root, "state")
	command := exec.CommandContext(t.Context(), seeder, "--seed-history-helper", dotdir, root)
	command.Env = []string{"SNAG_TEST_FORWARD_HISTORY=1"}
	var bounds strings.Builder
	command.Stderr = &bounds
	result, err := command.Output()
	if err != nil {
		t.Fatal(err, bounds.String())
	}
	cuts := make(map[string]Watermark)
	scanner := bufio.NewScanner(strings.NewReader(bounds.String()))
	for scanner.Scan() {
		var cut struct {
			Name string
			helperWatermark
		}
		if err := json.Unmarshal(scanner.Bytes(), &cut); err != nil {
			t.Fatal(err)
		}
		cuts[cut.Name] = Watermark(cut.helperWatermark)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	admission := HelperAdmission{
		Conversation: testView().Conversation, Executable: binary, Dotdir: dotdir,
		LiveOwner: "fixture-owner", RedactionRevision: "native-fixture", Redactions: []string{"credential-marker"},
	}
	admission.Conversation.NativeID = strings.TrimSpace(string(result))
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	source := forwardFixture(t, pool, admission)
	get := func(name string) NativePreview {
		t.Helper()
		value, err := source.ReadPreview(t.Context(), cuts[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return value
	}
	first, split, limit, terminal := get("first"), get("split"), get("long_gap"), get("failed")
	if len(first.Rows) != 1 || first.Rows[0].Text != "Fixture answer <redacted:secret>" ||
		len(split.Rows) != 1 || split.Rows[0].ID != first.Rows[0].ID || split.Rows[0].Text != "Fixture answer <redacted:secret> ✓" ||
		split.DurableSequence != first.DurableSequence ||
		limit.Status != PreviewLimit || len(limit.Rows) != 0 || limit.DurableSequence != limit.Watermark.Sequence ||
		terminal.Status != PreviewOK || len(terminal.Rows) != 0 || terminal.DurableSequence != terminal.Watermark.Sequence {
		t.Fatalf("unexpected native preview sequence: %+v %+v %+v %+v", first, split, limit, terminal)
	}
	reverse := bindHelper(t, pool, admission)
	page, err := reverse.ReadHistoryPage(t.Context(), PageRequest{
		Target: admission.Conversation, Watermark: terminal.Watermark, Before: terminal.Watermark.Sequence + 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range page.Rows {
		if row.ID == split.Rows[0].ID && row.Text == split.Rows[0].Text {
			return
		}
	}
	t.Fatal("terminal reverse page did not overlap the original forward row")
}

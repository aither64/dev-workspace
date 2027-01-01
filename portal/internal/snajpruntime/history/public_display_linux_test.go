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

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestPublicDisplayPageBindsFrozenPrefixAndPublicRows(t *testing.T) {
	ref := testView().Conversation
	frozen := pagingTestBound(21)
	req := publicDisplayRequest{Watermark: helperWatermark(pagingTestBound(27)),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"}, Through: frozen.Sequence, Before: 19,
		InputSHA: strings.Repeat("b", 64)}
	for _, name := range []string{
		"exact", "null final", "missing final", "empty final", "wrong final type",
		"user final", "tool final", "off-page final", "duplicate final row",
		"changed bound", "changed request", "wrong input digest", "proof field",
		"legacy empty user", "proved file-only", "wrong file caption", "files on steer",
		"tool payload", "cursor at cut", "row timestamp", "empty row timestamp", "timed newest", "missing timing",
		"wrong timing echo", "unsolicited timing", "steering", "initial steering",
		"empty steering", "duplicate steering sequence", "queued user",
		"activity newest", "activity adjunct", "missing activity", "unsolicited activity",
	} {
		t.Run(name, func(t *testing.T) {
			rows := []Row{
				{ID: "event/10/input_received", Role: "user", Text: "Accepted prompt [masked]"},
				{ID: "event/12/tool_finished", Role: "tool", Text: "Tool finished"},
				{ID: strings.Repeat("a", 32) + "/0", Role: "assistant", Text: "Answer [masked]"},
				{ID: strings.Repeat("b", 32) + "/0", Role: "assistant", Text: "Later public row"},
			}
			// Older helpers omit the optional lower-case timestamp field.
			wireRows := make([]map[string]string, len(rows))
			for i, row := range rows {
				wireRows[i] = map[string]string{"id": row.ID, "role": row.Role, "text": row.Text}
			}
			reply := map[string]any{
				"type": "protected_public_page", "session": ref.NativeID, "request": req,
				"page_watermark": helperWatermark(frozen), "rows": wireRows, "next_before": 12, "more": true,
				"final_id": rows[2].ID,
			}
			wantFinal := rows[2].ID
			var wantTiming TurnTiming
			var wantActivity TurnActivity
			var captionBytes map[uint64]int
			localRequest := req
			switch name {
			case "steering", "empty steering", "duplicate steering sequence", "queued user":
				wireRows[1] = map[string]string{"id": "event/12/steering_added", "role": "user", "text": "Steer [masked]"}
				switch name {
				case "empty steering":
					wireRows[1]["text"] = ""
				case "duplicate steering sequence":
					wireRows[1]["id"] = "event/10/steering_added"
				case "queued user":
					wireRows[1]["id"] = "event/12/future_turn_queued"
				}
			case "initial steering":
				wireRows[0]["id"] = "event/2/steering_added"
			case "row timestamp":
				rows[2].Timestamp = "2026-12-18T10:12:34.125Z"
				wireRows[2]["timestamp"] = rows[2].Timestamp
			case "empty row timestamp":
				wireRows[2]["timestamp"] = ""
			case "timed newest", "missing timing", "wrong timing echo":
				localRequest.Before, localRequest.Timing = 0, 1
				reply["request"] = localRequest
				wantTiming = TurnTiming{TurnID: strings.Repeat("d", 32), StartedAtMS: 123}
				reply["timing"] = map[string]any{
					"turn_id": wantTiming.TurnID, "started_at_ms": 123, "completed_at_ms": nil,
				}
				if name == "missing timing" {
					delete(reply, "timing")
				} else if name == "wrong timing echo" {
					changed := localRequest
					changed.Timing = 0
					reply["request"] = changed
				}
			case "unsolicited timing":
				reply["timing"] = nil
			case "activity newest", "activity adjunct", "missing activity":
				localRequest.Before, localRequest.Activity, localRequest.Watermark = 0, 1, helperWatermark(frozen)
				reply["request"] = localRequest
				wantActivity = TurnActivity{TurnID: strings.Repeat("d", 32), Messages: 3, ToolCalls: 1}
				if name != "missing activity" {
					toolRows := []any{}
					if name == "activity adjunct" {
						toolRows = append(toolRows, wireRows[1])
					}
					reply["activity"] = map[string]any{"turn_id": wantActivity.TurnID, "assistant_messages": 3,
						"tool_calls": 1, "tool_rows": toolRows}
				}
			case "unsolicited activity":
				reply["activity"] = nil

			case "null final":
				reply["final_id"] = nil
				wantFinal = ""
			case "missing final":
				delete(reply, "final_id")
			case "empty final":
				reply["final_id"] = ""
			case "wrong final type":
				reply["final_id"] = 2
			case "user final":
				reply["final_id"] = rows[0].ID
			case "tool final":
				reply["final_id"] = rows[1].ID
			case "off-page final":
				reply["final_id"] = strings.Repeat("c", 32) + "/0"
			case "duplicate final row":
				wireRows[3]["id"] = rows[2].ID
			case "changed bound":
				reply["page_watermark"] = req.Watermark
			case "changed request":
				changed := req
				changed.Through++
				reply["request"] = changed
			case "wrong input digest":
				changed := req
				changed.InputSHA = strings.Repeat("c", 64)
				reply["request"] = changed
			case "proof field":
				reply["final"] = nil
			case "legacy empty user":
				wireRows[0]["text"] = ""
			case "proved file-only", "wrong file caption", "files on steer":
				captionBytes = map[uint64]int{10: 0}
				if name != "wrong file caption" {
					rows[0].Text, wireRows[0]["text"] = "", ""
				}
				if name == "files on steer" {
					wireRows[0]["id"] = "event/10/steering_added"
				}
			case "tool payload":
				wireRows[1]["text"] = "Unapproved payload"
			case "cursor at cut":
				reply["next_before"] = req.Before
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			page, err := decodePublicDisplayPage(readProtectedObject(wire, 11), ref, frozen, localRequest, 2, false, captionBytes, "", nil)
			if name == "exact" || name == "null final" || name == "timed newest" || name == "row timestamp" || name == "steering" || name == "activity newest" || name == "proved file-only" {
				if err != nil || len(page.Rows) != 4 || page.Rows[0].Input.Sequence != 10 || page.Rows[0].Text != rows[0].Text || page.Rows[2] != rows[2] ||
					!page.More || page.NextBefore != 12 || page.Watermark != frozen ||
					page.DisplayFinalID != wantFinal || page.Timing != wantTiming || page.Activity != wantActivity || page.final != nil {
					t.Fatalf("public page = %+v, %v", page, err)
				}
				entries, err := projectRows(page.Rows)
				if err != nil || entries[2].Timestamp != rows[2].Timestamp || entries[0].Timestamp != "" {
					t.Fatalf("public timestamp projection = %+v, %v", entries, err)
				}
				if name == "steering" && (page.Rows[1].Input != (ProtectedTurnInput{Sequence: 12}) ||
					entries[1].ItemID != wireRows[1]["id"] || entries[1].Kind != "userMessage" || entries[1].Text != wireRows[1]["text"]) {
					t.Fatal("proved steering row did not project as an ordinary user message")
				}
				encoded, err := json.Marshal(page)
				if err != nil || strings.Contains(string(encoded), "DisplayFinalID") ||
					strings.Contains(string(encoded), "final_id") {
					t.Fatalf("display final ID escaped into JSON: %v", err)
				}
			} else if !errors.Is(err, ErrSourceLost) {
				t.Fatalf("unexpected result for a rejected display page: %v", err)
			}
		})
	}
}

func TestPublicDisplayNativePlainRow(t *testing.T) {
	ref := testView().Conversation
	ref.Member = "lead"
	bound := pagingTestBound(44)
	for _, tc := range []struct {
		name       string
		id         string
		managed    []uint64
		timerWakes uint8
		caption    map[uint64]int
		allowed    bool
	}{
		{name: "qualified", id: "event/10/input_received", managed: []uint64{}, timerWakes: 1, allowed: true},
		{name: "legacy", id: "event/10/input_received", timerWakes: 1},
		{name: "without wakes", id: "event/10/input_received", managed: []uint64{}},
		{name: "initial", id: "event/2/input_received", managed: []uint64{}, timerWakes: 1},
		{name: "managed", id: "event/10/input_received", managed: []uint64{10}, timerWakes: 1},
		{name: "private caption", id: "event/10/input_received", managed: []uint64{}, timerWakes: 1, caption: map[uint64]int{10: 4}},
		{name: "steer", id: "event/10/steering_added", managed: []uint64{}, timerWakes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := publicDisplayRequest{Watermark: helperWatermark(bound), Through: bound.Sequence,
				Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
				InputSHA: strings.Repeat("b", 64), TimerWakes: tc.timerWakes}
			reply, err := json.Marshal(map[string]any{
				"type": "protected_public_page", "session": ref.NativeID, "request": req,
				"page_watermark": helperWatermark(bound), "rows": []map[string]string{{
					"id": tc.id, "role": "user", "text": "Masked fixture input", "source": "native_plain",
				}}, "next_before": 0, "more": false, "final_id": nil,
			})
			if err != nil {
				t.Fatal(err)
			}
			page, err := decodePublicDisplayPage(readProtectedObject(reply, 11), ref, bound, req, 2, false, tc.caption, "", tc.managed)
			if !tc.allowed {
				if !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
					t.Fatalf("unqualified plain input escaped: %v", err)
				}
				return
			}
			if err != nil || len(page.Rows) != 1 || page.Rows[0].Input != (ProtectedTurnInput{Sequence: 10, NativePlain: true}) {
				t.Fatalf("qualified plain input rejected or supplied a receipt: %v", err)
			}
			entries, err := projectRows(page.Rows)
			if err != nil || entries[0].Kind != "userMessage" || entries[0].Text != "Masked fixture input" {
				t.Fatalf("plain input did not project as an ordinary user row: %v", err)
			}
		})
	}
}

func TestPublicDisplayManagedPlainSetup(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "public-plain")
	bound := pagingTestBound(44)
	var legacy helperKey
	for _, tc := range []struct {
		name      string
		sequences []uint64
		want      string
	}{
		{name: "legacy"},
		{name: "empty opt-in", sequences: []uint64{}, want: "[]"},
		{name: "ordered opt-in", sequences: []uint64{7, 21}, want: "[7,21]"},
		{name: "duplicate", sequences: []uint64{7, 7}},
		{name: "earlier than initial", sequences: []uint64{1}},
		{name: "beyond cut", sequences: []uint64{45}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admission := PublicDisplayAdmission{
				ProtectedAdmission: ProtectedAdmission{Conversation: fixture.Conversation, InitialSequence: 2},
				TimerWakes:         true, ManagedPlain: tc.sequences,
			}
			admission.Conversation.Member = "lead"
			source, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission, nil)
			if tc.sequences != nil && tc.want == "" {
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("invalid managed inventory accepted: %v", err)
				}
				return
			}
			var setup map[string]json.RawMessage
			if err != nil || json.Unmarshal(source.helper.startup, &setup) != nil || string(setup["managed_plain"]) != tc.want {
				t.Fatalf("wrong private setup shape: %v", err)
			}
			if tc.sequences == nil {
				legacy = source.helper.key
			} else if source.helper.key == legacy {
				t.Fatal("opted-in source reused a legacy helper key")
			}
		})
	}
}

func TestPublicDisplayManagedPlainSetupOverflow(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "public-plain-overflow")
	managed := make([]uint64, helperSetupBytes/4)
	for i := range managed {
		managed[i] = uint64(i) + 1000
	}
	bound := pagingTestBound(managed[len(managed)-1])
	admission := PublicDisplayAdmission{
		ProtectedAdmission: ProtectedAdmission{Conversation: fixture.Conversation, InitialSequence: 2},
		TimerWakes:         true, InputSHA256: strings.Repeat("a", 64),
		PrivateInputs: []PublicDisplayPrivateInput{{
			Sequence: 10, PrivateInput: sessionview.PrivateInput{VisibleBytes: 4, Literals: []string{"/test/private"}},
		}},
	}
	admission.Conversation.Member = "lead"
	prepare := func(admission PublicDisplayAdmission) (publicDisplaySource, error) {
		return preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission, nil)
	}
	legacy, err := prepare(admission)
	if err != nil {
		t.Fatal(err)
	}
	admission.ManagedPlain = managed
	fallback, err := prepare(admission)
	if err != nil {
		t.Fatalf("oversized optional inventory prevented legacy display: %v", err)
	}
	if fallback.managedPlain != nil || fallback.inputSHA256 != admission.InputSHA256 ||
		fallback.helper.key != legacy.helper.key || string(fallback.helper.startup) != string(legacy.helper.startup) ||
		fallback.captionBytes[10] != 4 {
		t.Fatal("fallback did not retain the exact legacy setup, digest, decoder and file caption")
	}
	last := len(managed) - 1
	managed[last] = managed[last-1]
	if _, err := prepare(admission); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("overflow hid an invalid inventory entry: %v", err)
	}
	managed[last] = bound.Sequence
	admission.PrivateInputs[0].PrivateInput.Literals[0] = strings.Repeat("x", helperSetupBytes)
	if _, err := prepare(admission); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("oversized required setup was accepted: %v", err)
	}
}

func TestPublicDisplayPrivateInputSetupBindsHelperReuse(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "public-files")
	bound := pagingTestBound(44)
	admission := PublicDisplayAdmission{
		ProtectedAdmission: ProtectedAdmission{Conversation: fixture.Conversation, InitialSequence: 2},
		InputSHA256:        strings.Repeat("a", 64),
		PrivateInputs: []PublicDisplayPrivateInput{
			{Sequence: 10, PrivateInput: sessionview.PrivateInput{VisibleBytes: 0, Literals: []string{"/test/path-one"}}},
			{Sequence: 17, PrivateInput: sessionview.PrivateInput{VisibleBytes: 7, Literals: []string{"/test/path-two"}}},
		},
	}
	admission.Conversation.Member = "lead"
	first, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission, nil)
	if err != nil {
		t.Fatal(err)
	}
	var setup publicDisplaySetup
	if err := json.Unmarshal(first.helper.startup, &setup); err != nil || len(setup.PrivateInputs) != 2 ||
		setup.PrivateInputs[0].Sequence != 10 || first.captionBytes[10] != 0 || first.captionBytes[17] != 7 {
		t.Fatalf("private setup sequence or caption bounds differ: %v", err)
	}
	admission.PrivateInputs[1].PrivateInput.Literals[0] = "/test/changed-path"
	changed, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission, nil)
	if err != nil || changed.helper.key == first.helper.key {
		t.Fatalf("changed file mask reused the earlier helper: %v", err)
	}
	if _, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission,
		&publicDisplayRoomSetup{}); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("Room accepted private Messages setup: %v", err)
	}
	admission.PrivateInputs[1].Sequence = admission.PrivateInputs[0].Sequence
	if _, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, bound), admission, nil); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("duplicate private input sequence was accepted: %v", err)
	}
}

func TestPublicRoomDisplayUsesSeparateHelperAndCurrentCutForOlder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		advertise bool
		scope     bool
	}{
		{name: "legacy", scope: true},
		{name: "timer unqualified", advertise: true},
		{name: "timer qualified", advertise: true, scope: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			scenario := "public-room"
			if tc.advertise {
				scenario = "public-room-timer"
			}
			fixture := fakeAdmission(t, scenario)
			bound := pagingTestBound(44)
			bind := func(room *publicDisplayRoomSetup) publicDisplaySource {
				t.Helper()
				helper := pagingTestSource(t, pool, fixture, bound)
				source, err := preparePublicDisplayScope(helper, PublicDisplayAdmission{
					InputSHA256: strings.Repeat("a", 64), ProtectedAdmission: ProtectedAdmission{InitialSequence: 2},
				}, room)
				if err != nil {
					t.Fatal(err)
				}
				return source
			}
			room := sessionview.IRCRoute{Endpoint: "team/" + strings.Repeat("1", 32), Room: "#team", Identity: "operator",
				Generation: 1, Connection: strings.Repeat("2", 32), Conversation: strings.Repeat("3", 32), Membership: strings.Repeat("4", 32)}
			owner := sessionview.Identity{SessionID: fixture.Conversation.NativeID, InstanceID: protectedInstance}
			messageRequest := PageRequest{Target: fixture.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			readMessages := func() {
				t.Helper()
				if _, err := bind(nil).ReadHistoryPage(t.Context(), messageRequest); err != nil {
					t.Fatal(err)
				}
			}
			readRoom := func(before uint64) sessionview.IRCPage {
				t.Helper()
				page, err := bind(&publicDisplayRoomSetup{Instance: owner.InstanceID, Route: room.WireFields()}).readRoom(t.Context(), owner, room, before, tc.scope)
				if tc.advertise && !tc.scope {
					if !errors.Is(err, ErrProtectedUnsupported) || len(page.Rows) != 0 {
						t.Fatalf("unqualified timer projection returned %d rows: %v", len(page.Rows), err)
					}
					return page
				}
				if err != nil || len(page.Rows) != 1 || page.Rows[0].Text != "Team [masked]" {
					t.Fatalf("room read returned %d rows: %v", len(page.Rows), err)
				}
				return page
			}
			readMessages()
			newest := readRoom(0)
			if tc.advertise && !tc.scope {
				return
			}
			if !newest.More || newest.NextBefore != 20 {
				t.Fatalf("room cursor: %d, %t", newest.NextBefore, newest.More)
			}
			readMessages()
			if older := readRoom(newest.NextBefore); older.More || older.Rows[0].Seq >= newest.NextBefore {
				t.Fatal("older room page used a different journal cut")
			}
			room.Generation++
			readRoom(newest.NextBefore)
			log := traffic(t, fixture)
			if tc.advertise && strings.Count(log, "room-timer-request\n") != 3 {
				t.Fatalf("timer opt-in missing on Newest or Older: %q", log)
			}
			if strings.Count(log, "display-messages\n") != 1 || strings.Count(log, "display-room\n") != 2 ||
				strings.Count(log, "public-read 44 20\n") != 2 {
				t.Fatalf("unexpected helper starts or misses: %q", log)
			}
		})
	}
}

func TestPublicDisplayPageCeilingUsesExactWatermarkWithCurrentPin(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "public-room") // Uses the same private display wire fixture.
	current, ceiling, earlier := pagingTestBound(44), pagingTestBound(31), pagingTestBound(25)
	helper := pagingTestSource(t, pool, fixture, current)
	var checks int
	helper.checkPagingPin = func(ctx context.Context) error {
		checks++
		if helper.pagingBound != current {
			return ErrSourceLost
		}
		return ctx.Err()
	}
	source, err := preparePublicDisplayScope(helper, PublicDisplayAdmission{
		InputSHA256: strings.Repeat("a", 64), ProtectedAdmission: ProtectedAdmission{InitialSequence: 2},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	source.displayCeiling = ceiling
	for _, req := range []PageRequest{
		{Target: fixture.Conversation, Watermark: ceiling, Before: ceiling.Sequence + 1},
		{Target: fixture.Conversation, Watermark: ceiling, Before: 22},
		{Target: fixture.Conversation, Watermark: earlier, Before: 20},
	} {
		page, err := source.ReadHistoryPage(t.Context(), req)
		if err != nil || page.Watermark != req.Watermark {
			t.Fatalf("clipped request did not prove its page cut: %v", err)
		}
	}
	if _, err := source.ReadHistoryPage(t.Context(), PageRequest{Target: fixture.Conversation, Watermark: current, Before: 22}); !errors.Is(err, ErrSourceLost) {
		t.Fatal("an Older request past the held prefix was accepted")
	}
	if _, err := source.ReadHistoryPage(t.Context(), PageRequest{Target: fixture.Conversation, Watermark: ceiling,
		Before: ceiling.Sequence + 1, Timing: true}); !errors.Is(err, ErrSourceLost) {
		t.Fatal("a clipped page supplied live timing")
	}
	log := traffic(t, fixture)
	if checks != 6 || strings.Count(log, "public-watermark 31\n") != 3 || !strings.Contains(log, "public-read 25 20\n") {
		t.Fatalf("request watermark or live pin verification drift: %q, checks=%d", log, checks)
	}
	// The reader independently refuses a bad prefix digest on the same live name.
	source.displayCeiling.SHA256 = strings.Repeat("b", 64)
	if _, err := source.ReadHistoryPage(t.Context(), PageRequest{Target: fixture.Conversation, Watermark: source.displayCeiling,
		Before: source.displayCeiling.Sequence + 1}); !errors.Is(err, ErrProtectedUnsupported) {
		t.Fatalf("the bad prefix digest was not refused: %v", err)
	}
}

func TestReadStepRoomCarriesPublishedLiveCutAcrossPins(t *testing.T) {
	frozen, published := pagingTestBound(44), pagingTestBound(46)
	crossed := published
	crossed.SHA256 = strings.Repeat("b", 64)
	oneCoordinate := pagingTestBound(47)
	oneCoordinate.End = published.End
	for _, tc := range []struct {
		name    string
		live    Watermark
		schema  uint64
		active  bool
		turn    string
		discard bool
	}{
		{name: "active append", live: pagingTestBound(47), schema: 4, active: true, turn: "turn"},
		{name: "unchanged idle", live: frozen, schema: 4},
		{name: "rollback above frozen cut", live: pagingTestBound(45), schema: 4, active: true, turn: "turn"},
		{name: "same coordinates crossed digest", live: crossed, schema: 4, active: true, turn: "turn"},
		{name: "only sequence advanced", live: oneCoordinate, schema: 4, active: true, turn: "turn"},
		{name: "schema regressed", live: published, schema: 3, active: true, turn: "turn"},
		{name: "turn changed", live: published, schema: 4, active: true, turn: "other"},
		{name: "idle advance", live: pagingTestBound(47), schema: 4},
		{name: "crossed Room echo", live: published, schema: 4, active: true, turn: "turn"},
		{name: "publication lost", active: true, discard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			scenario := "public-room-probe"
			if tc.name == "crossed Room echo" {
				scenario = "public-room-probe-cross"
			}
			fixture := fakeAdmission(t, scenario)
			scope := [32]byte{1}
			owner := sessionview.Identity{SessionID: fixture.Conversation.NativeID, InstanceID: protectedInstance}
			room := sessionview.IRCRoute{Endpoint: "team/" + strings.Repeat("1", 32), Room: "#team", Identity: "operator",
				Generation: 1, Connection: strings.Repeat("2", 32), Conversation: strings.Repeat("3", 32), Membership: strings.Repeat("4", 32)}
			read := func(step *ReadStep, current Watermark, schema uint64, active bool, turn string) (sessionview.IRCPage, error) {
				t.Helper()
				source, err := preparePublicDisplayScope(pagingTestSource(t, pool, fixture, current), PublicDisplayAdmission{
					InputSHA256: strings.Repeat("a", 64), ProtectedAdmission: ProtectedAdmission{InitialSequence: 2},
					ReadSteps: true,
				}, &publicDisplayRoomSetup{Instance: owner.InstanceID, Route: room.WireFields()})
				if err != nil {
					t.Fatal(err)
				}
				return source.readSteppedRoom(t.Context(), owner, room, 20, false, readStepCursor{
					cut: current, roomLive: roomReadObservation{bound: current, schema: schema}, active: active, turn: turn,
				}, step)
			}
			turn := ""
			latest := frozen
			if tc.active {
				turn, latest = "turn", published
			}
			_, err := read(beginFixtureReadStep(t, pool, "1", scope), frozen, 3, tc.active, turn)
			advance := requireFixtureProgress(t, err)
			if advance.step.cursor.result != (pagingProgress{staged: 44, checked: 30, roomChecked: 5}) {
				t.Fatalf("first Room probe did not latch its prefix: %+v", advance.step.cursor.result)
			}
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := pool.BeginReadStep(canceled, advance.Continuation, scope); !errors.Is(err, context.Canceled) {
				t.Fatalf("continuation escaped before guarded flush: %v", err)
			}
			if tc.discard {
				advance.Discard()
				if _, err := pool.BeginReadStep(t.Context(), advance.Continuation, scope); !errors.Is(err, ErrReadStepDenied) {
					t.Fatalf("failed publication kept continuation: %v", err)
				}
				return
			}
			advance.roomObservation = func() (roomReadObservation, error) {
				return roomReadObservation{bound: latest, schema: 4}, nil
			}
			if err := advance.FinishPublication(); err != nil {
				t.Fatal(err)
			}

			step := beginFixtureReadStep(t, pool, advance.Continuation, scope)
			if step.Cut() != frozen {
				t.Fatalf("publication advanced helper cut to %+v", step.Cut())
			}
			_, err = read(step, tc.live, tc.schema, tc.active, tc.turn)
			if tc.name == "crossed Room echo" {
				if !errors.Is(err, ErrSourceLost) || len(pool.running) != 0 {
					t.Fatalf("crossed Room progress did not retire the child: %v", err)
				}
				return
			}
			wantsPage := tc.name == "active append" || tc.name == "unchanged idle"
			if !wantsPage {
				if !errors.Is(err, ErrReadStepDenied) || strings.Count(traffic(t, fixture), "public-read") != 1 {
					t.Fatalf("unproved live cut reached native child: %v", err)
				}
				return
			}
			advance = requireFixtureProgress(t, err)
			if advance.step.cursor.result != (pagingProgress{staged: 44, checked: 30, roomChecked: 12}) {
				t.Fatalf("Room probe did not advance at the same candidate: %+v", advance.step.cursor.result)
			}
			advance.roomObservation = func() (roomReadObservation, error) {
				return roomReadObservation{bound: tc.live, schema: 4}, nil
			}
			if err := advance.FinishPublication(); err != nil {
				t.Fatal(err)
			}
			page, err := read(beginFixtureReadStep(t, pool, advance.Continuation, scope), tc.live, 4, tc.active, tc.turn)
			log := traffic(t, fixture)
			if err != nil || len(page.Rows) != 1 || page.Rows[0].Seq != 11 || page.More ||
				strings.Count(log, "display-room\n") != 1 || strings.Count(log, "public-read 44 20\n") != 3 {
				t.Fatalf("Room Older changed the frozen cut or child: %+v, %v, %q", page, err, log)
			}
		})
	}
}

func fakePublicRoomDisplay(dotdir, session string) int {
	input, output := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	var setup publicDisplaySetup
	if !input.Scan() || json.Unmarshal(input.Bytes(), &setup) != nil {
		return 2
	}
	log, err := os.OpenFile(filepath.Join(dotdir, "traffic"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 2
	}
	defer log.Close()
	if setup.Room == nil {
		fmt.Fprintln(log, "display-messages")
	} else {
		fmt.Fprintln(log, "display-room")
	}
	timerRoom := setup.Room != nil && filepath.Base(dotdir) == "public-room-timer"
	ready := map[string]any{"type": "display_ready", "session": session}
	if timerRoom || setup.ManagedPlainWindow != nil {
		ready["timer_wakes"] = 1
	}
	if setup.ReadSteps == 1 {
		ready["read_steps"] = 1
	}
	scenario := filepath.Base(dotdir)
	var reads uint64
	var windowState fixtureInputWindowState
	windowed := setup.ManagedPlainWindow != nil || setup.PrivateInputsWindow != nil
	if output.Encode(ready) != nil {
		return 2
	}
	for input.Scan() {
		if scenario, ok := strings.CutPrefix(filepath.Base(dotdir), "failed-direct-"); ok {
			fmt.Fprintln(log, input.Text())
			var proof publicFailedDirectRequest
			if json.Unmarshal(input.Bytes(), &proof) != nil {
				return 2
			}
			if scenario == "hold" {
				if output.Encode(map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []Row{}}) != nil {
					return 2
				}
				continue
			}
			failed := proof.Watermark.Sequence - 1
			switch scenario {
			case "crossed-request":
				proof.FailedDirect.RequestID = strings.Repeat("e", 32)
			case "crossed-instance":
				proof.FailedDirect.InstanceID = strings.Repeat("e", 32)
			case "stripped-pair":
				proof.FailedDirect.RequestID, proof.FailedDirect.InstanceID = "", ""
			case "no-room-for-receipt":
				failed++
			}
			if output.Encode(map[string]any{"type": "protected_failed_direct", "session": session, "request": proof,
				"page_watermark": proof.Watermark, "turn_id": strings.Repeat("f", 32), "failed_seq": failed}) != nil {
				return 2
			}
			continue
		}
		var req publicDisplayRequest
		if json.Unmarshal(input.Bytes(), &req) != nil || req.Through > req.Watermark.Sequence ||
			setup.Room != nil && req.Through != req.Watermark.Sequence || req.Timing != 0 {
			return 2
		}
		fmt.Fprintf(log, "public-read %d %d\n", req.Through, req.Before)
		reads++
		if setup.ReadSteps == 1 && reads == 2 && scenario == "public-step-cancel" {
			time.Sleep(time.Hour)
			return 2
		}
		if windowed && !windowState.read(input, output, log, setup, scenario, session, req, reads) {
			return 0
		}
		if setup.ReadSteps == 1 && (!windowed && reads <= 2 || scenario == "public-step-older" && req.Before != 0 && reads <= 5 || scenario == "public-step-long" && reads <= 8 || scenario == "public-step-bounded" && reads <= 17 || windowed && reads == 1 && scenario != "window-premature") {
			checked := reads
			if scenario == "public-step-stall" {
				checked = 1
			}
			echo := req
			if scenario == "public-step-cross" {
				echo.Through--
			}
			if scenario == "public-room-probe-cross" && reads == 2 {
				echo.Before--
			}
			progress := map[string]any{"type": "protected_progress", "session": session, "request": echo,
				"rows": []Row{}, "staged": checked, "checked": checked}
			if strings.HasPrefix(scenario, "public-room-probe") {
				progress["staged"], progress["checked"], progress["room_checked"] = req.Watermark.Sequence, 30, 5+7*(reads-1)
			}
			if output.Encode(progress) != nil {
				return 2
			}
			continue
		}
		if setup.Room == nil {
			fmt.Fprintf(log, "public-watermark %d\n", req.Watermark.Sequence)
			if req.Watermark != helperWatermark(pagingTestBound(req.Watermark.Sequence)) {
				if output.Encode(map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []Row{}}) != nil {
					return 2
				}
				continue
			}
			if output.Encode(map[string]any{"type": "protected_public_page", "session": session, "request": req,
				"page_watermark": helperWatermark(pagingTestBound(req.Through)), "rows": []Row{}, "next_before": 0, "more": false, "final_id": nil}) != nil {
				return 2
			}
			continue
		}
		if req.TimerWakes != 0 {
			if !timerRoom || req.TimerWakes != 1 {
				return 2
			}
			fmt.Fprintln(log, "room-timer-request")
		} else if timerRoom {
			// A timer wake in this synthetic prefix requires the Room opt-in.
			if output.Encode(map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []Row{}}) != nil {
				return 2
			}
			continue
		}
		row := sessionview.IRCRow{Seq: 20, Kind: "message", Stream: strings.Repeat("a", 32),
			Sequence: 2, Nick: "lead", Text: "Team [masked]", Direction: "incoming", State: "none"}
		var next uint64 = 20
		if req.Before != 0 {
			row.Seq, row.Sequence, next = 11, 1, 0
		}
		if output.Encode(map[string]any{"type": "irc_read", "status": "ok", "session": session, "instance": setup.Room.Instance,
			"route": setup.Room.Route, "watermark": req.Watermark, "rows": []sessionview.IRCRow{row},
			"next_before": next, "more": next != 0}) != nil {
			return 2
		}
	}
	return 0
}

func TestPublicDisplayStartupPeerWire(t *testing.T) {
	frozen := pagingTestBound(21)
	request := publicDisplayRequest{Watermark: helperWatermark(pagingTestBound(27)),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
		Through: frozen.Sequence, Before: 19, InputSHA: emptyPublicDisplayInputSHA256}
	ref := testView().Conversation
	assistant := map[string]string{"id": strings.Repeat("a", 32) + "/0", "role": "assistant", "text": "Public answer [masked]"}
	tool := map[string]string{"id": "event/12/tool_finished", "role": "tool", "text": "Tool finished"}
	reply := map[string]any{"type": "protected_public_page", "session": ref.NativeID, "request": request,
		"page_watermark": helperWatermark(frozen), "rows": []map[string]string{tool, assistant},
		"next_before": 12, "more": true, "final_id": nil}
	decode := func() (NativePage, error) {
		wire, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		return decodePublicDisplayPage(readProtectedObject(wire, 11), ref, frozen, request, 1, true, nil, "", nil)
	}
	page, err := decode()
	if err != nil || len(page.Rows) != 2 || page.Watermark != frozen || page.NextBefore != 12 || page.DisplayFinalID != "" {
		t.Fatal("startup peer did not return masked assistant and tool rows at the frozen cut")
	}
	reply["rows"] = []map[string]string{{"id": "event/14/steering_added", "role": "user", "text": "private fixture"}, assistant}
	if _, err := decode(); !errors.Is(err, ErrSourceLost) {
		t.Fatal("startup peer accepted a user row")
	}

	startup := sessionview.StartupAnchor{Sequence: 1, End: 144,
		SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	helper := &helperSource{}
	witness := sessionview.DirectWatermark(pagingTestBound(4))
	_, err = preparePublicDisplayScope(helper, PublicDisplayAdmission{
		ProtectedAdmission: ProtectedAdmission{Startup: startup}, StartupWitness: witness,
	}, nil)
	var setup map[string]json.RawMessage
	if err != nil || json.Unmarshal(helper.startup, &setup) != nil || setup["initial_seq"] != nil || setup["room"] != nil {
		t.Fatal("startup setup fabricated a lead origin or Room request")
	}
	var echo sessionview.StartupAnchor
	if json.Unmarshal(setup["startup"], &echo) != nil || echo != startup {
		t.Fatal("startup setup did not send the exact anchor")
	}
	var echoWitness sessionview.DirectWatermark
	if json.Unmarshal(setup["witness"], &echoWitness) != nil || echoWitness != witness {
		t.Fatal("startup setup did not send the separate auth witness")
	}
}

func TestProtectedUnsupportedRefusesOnlyEmptyCoverage(t *testing.T) {
	for _, test := range []struct {
		wire string
		want bool
	}{
		{`{"type":"coverage_hold","reason":"unsupported","rows":[]}`, true},
		{`{"type":"coverage_hold","reason":"unsupported","rows":[{}]}`, false},
		{`{"type":"coverage_hold","reason":"contradiction","rows":[]}`, false},
		{`{"type":"coverage_hold","reason":"limit","rows":[]}`, false},
	} {
		err := protectedRefusal(readProtectedObject([]byte(test.wire), 3), "coverage_hold")
		if errors.Is(err, ErrProtectedUnsupported) != test.want || test.want && !errors.Is(err, ErrProtectedCoverage) {
			t.Fatalf("unsupported discriminator for %s: %v", test.wire, err)
		}
	}
}

func TestPublicDisplayParticipantIRC(t *testing.T) {
	frozen := pagingTestBound(21)
	request := publicDisplayRequest{Watermark: helperWatermark(frozen),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
		Through: frozen.Sequence, Before: 19, InputSHA: emptyPublicDisplayInputSHA256}
	ref := testView().Conversation
	ref.Member = "implementer0"
	stream := strings.Repeat("a", 32)
	room := "team/" + strings.Repeat("b", 32)
	row := func(id string, sequence uint64) map[string]any {
		return map[string]any{"id": id, "role": "team", "text": "Same fixture text",
			"irc": map[string]any{"endpoint": room, "stream": stream, "sequence": sequence, "nick": "Fixture operator"}}
	}
	first := row("event/12/irc_admitted/9", 3)
	second := row("event/12/irc_admitted/11", 4)
	authored := row("event/16/irc_authored", 6)
	decode := func(rows []map[string]any, endpoint string, peer bool) (NativePage, error) {
		t.Helper()
		wire, err := json.Marshal(map[string]any{"type": "protected_public_page", "session": ref.NativeID, "request": request,
			"page_watermark": helperWatermark(frozen), "rows": rows, "next_before": 12, "more": true, "final_id": nil})
		if err != nil {
			t.Fatal(err)
		}
		return decodePublicDisplayPage(readProtectedObject(wire, 11), ref, frozen, request, 1, peer, nil, endpoint, nil)
	}
	page, err := decode([]map[string]any{first, second, authored}, room, true)
	if err != nil || len(page.Rows) != 3 || page.NextBefore != 12 {
		t.Fatalf("participant group: %d rows, next %d, error %v", len(page.Rows), page.NextBefore, err)
	}
	entries, err := projectRows(page.Rows)
	if err != nil || len(entries) != 3 {
		t.Fatalf("participant projection: %d entries, error %v", len(entries), err)
	}
	for i, suffix := range []string{"3", "4", "6"} {
		entry := entries[i]
		if entry.Kind != "teamMessage" || entry.ItemID != "team-irc:"+stream+":"+suffix || entry.Text != "Same fixture text" ||
			entry.Communication == nil || entry.Communication.Kind != "team" || entry.Communication.From != "Fixture operator" {
			t.Fatalf("invalid participant entry %d: %+v", i, entry)
		}
	}
	for _, tc := range []struct {
		name, endpoint string
		peer           bool
		rows           []map[string]any
	}{
		{"lead", room, false, []map[string]any{first}},
		{"no bound endpoint", "", true, []map[string]any{first}},
		{"different endpoint", "team/" + strings.Repeat("c", 32), true, []map[string]any{first}},
		{"duplicate presentation ID", room, true, []map[string]any{first, row("event/13/irc_admitted/10", 3)}},
		{"reversed admission group", room, true, []map[string]any{second, first}},
		{"source after admission", room, true, []map[string]any{row("event/12/irc_admitted/13", 3)}},
		{"old source outside page group", room, true, []map[string]any{row("event/11/irc_admitted/9", 3)}},
		{"authored after cutoff", room, true, []map[string]any{row("event/19/irc_authored", 3)}},
		{"zero stream sequence", room, true, []map[string]any{row("event/12/irc_admitted/9", 0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decode(tc.rows, tc.endpoint, tc.peer); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("unexpected result %v", err)
			}
		})
	}
	wire, err := json.Marshal([]map[string]any{first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readHelperRowsWithTools(wire, true, true); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("unscoped row decoder accepted participant presentation: %v", err)
	}
}

func TestPublicDisplayTimerDueOnlyOnExactTimedNewest(t *testing.T) {
	ref := testView().Conversation
	ref.Member = "lead"
	const future = int64(1797777341000)
	frozen := pagingTestBound(21)
	for _, tc := range []struct {
		name     string
		optedIn  bool
		timing   uint8
		before   uint64
		clipped  bool
		member   bool
		noWakes  bool
		field    string
		want     int64
		accepted bool
	}{
		{name: "paired", optedIn: true, timing: 1, field: "1797777341000", want: future, accepted: true},
		{name: "startup member", member: true, noWakes: true, optedIn: true, timing: 1, field: "1797777341000", want: future, accepted: true},
		{name: "lead without wake coverage", noWakes: true, optedIn: true, timing: 1, field: "1797777341000"},
		{name: "legacy", timing: 1, accepted: true},
		{name: "no pending timer", optedIn: true, timing: 1, accepted: true},
		{name: "unsolicited", timing: 1, field: "1797777341000"},
		{name: "untimed", optedIn: true, field: "1797777341000"},
		{name: "older", optedIn: true, timing: 1, before: 12, field: "1797777341000"},
		{name: "clipped", optedIn: true, timing: 1, clipped: true, field: "1797777341000"},
		{name: "null", optedIn: true, timing: 1, field: "null"},
		{name: "zero", optedIn: true, timing: 1, field: "0"},
		{name: "negative", optedIn: true, timing: 1, field: "-1"},
		{name: "fraction", optedIn: true, timing: 1, field: "1.5"},
		{name: "unsafe integer", optedIn: true, timing: 1, field: "9007199254740992"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := publicDisplayRequest{Watermark: helperWatermark(frozen), Through: frozen.Sequence, Before: tc.before,
				Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
				InputSHA: strings.Repeat("b", 64), Timing: tc.timing, timerDue: tc.optedIn}
			ref := ref
			if tc.member {
				ref.Member = "worker"
			}
			if !tc.noWakes {
				req.TimerWakes = 1
			}
			if tc.clipped {
				req.Watermark = helperWatermark(pagingTestBound(frozen.Sequence + 1))
			}
			reply := map[string]any{
				"type": "protected_public_page", "session": ref.NativeID, "request": req,
				"page_watermark": helperWatermark(frozen), "rows": []Row{}, "next_before": 0, "more": false, "final_id": nil,
			}
			if tc.timing == 1 {
				reply["timing"] = nil
			}
			if tc.field != "" {
				reply["timer_due_ms"] = json.RawMessage(tc.field)
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			page, err := decodePublicDisplayPage(readProtectedObject(wire, 11), ref, frozen, req, 2, tc.member, nil, "", nil)
			if !tc.accepted {
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("out-of-scope timer accepted: %v", err)
				}
				return
			}
			if err != nil || page.TimerDueMS != tc.want {
				t.Fatalf("timer due %d, want %d: %v", page.TimerDueMS, tc.want, err)
			}
			wire, err = json.Marshal(page)
			if err != nil || strings.Contains(string(wire), "1797777341000") {
				t.Fatal("private timer metadata escaped the native page")
			}
		})
	}
}

func TestPublicDisplayReadyBindsTimerDueOptIn(t *testing.T) {
	const session = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	prefix := `{"type":"display_ready","session":"` + session + `"`
	for _, tc := range []struct {
		name, fields string
		optedIn, ok  bool
	}{
		{name: "old reader", ok: true},
		{name: "matched pair", fields: `,"timer_due":1,"timer_wakes":1`, optedIn: true, ok: true},
		{name: "missing echo", optedIn: true},
		{name: "unsolicited echo", fields: `,"timer_due":1`},
		{name: "incorrect echo", fields: `,"timer_due":0`, optedIn: true},
		{name: "unexpected field", fields: `,"timer_due":1,"other":1`, optedIn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := os.CreateTemp(t.TempDir(), "setup")
			if err != nil {
				t.Fatal(err)
			}
			defer setup.Close()
			child := historyChild{input: setup, output: bufio.NewReader(strings.NewReader(prefix + tc.fields + "}\n"))}
			err = child.readyPublicDisplay([]byte("{}\n"), session, tc.optedIn, false)
			if (err == nil) != tc.ok {
				t.Fatalf("display ready accepted=%t, want %t: %v", err == nil, tc.ok, err)
			}
		})
	}
}

func TestRetiredSubscriptionTokenMask(t *testing.T) {
	for _, input := range []string{"Bearer old-opaque.access", `"access_token":"synthetic-room-access"`, "refresh_token=opaque-new"} {
		if strings.Contains(maskRetiredSubscriptionTokens(input), "opaque") || strings.Contains(maskRetiredSubscriptionTokens(input), "synthetic") {
			t.Fatal("unmasked credential")
		}
	}
	if maskRetiredSubscriptionTokens("a eyJx.a-b_c.d_e-f b eyJx.txt") != "a [redacted] b eyJx.txt" {
		t.Fatal("retired subscription mask")
	}
}

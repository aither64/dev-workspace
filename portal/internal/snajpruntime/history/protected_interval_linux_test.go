package history

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func intervalTestRequest() protectedIntervalRequest {
	return protectedIntervalRequest{
		Instance: strings.Repeat("1", 32), Initial: protectedInitial{Sequence: 4, ID: strings.Repeat("2", 32)},
		Directory: protectedFileID{Device: "2", Inode: "7"}, Journal: protectedFileID{Device: "2", Inode: "8"},
		Watermark: Watermark{Sequence: 32, End: 3200, SHA256: strings.Repeat("a", 64)},
		Interval: protectedIntervalScope{
			Version: 1, Operation: strings.Repeat("3", 32), Predecessor: strings.Repeat("4", 32),
			ConfigSHA256: strings.Repeat("b", 64), Boundary: helperWatermark{22, 2200, strings.Repeat("c", 64)},
		},
	}
}

func TestProtectedRecoveryIntervalRequest(t *testing.T) {
	req := intervalTestRequest()
	for _, startup := range []bool{false, true} {
		if startup {
			req.Initial = protectedInitial{}
			req.Startup = sessionview.StartupAnchor{Sequence: 1, End: math.MaxInt64 - 6000,
				SHA256: strings.Repeat("d", 64), ContextSHA256: strings.Repeat("e", 64)}
		} else {
			req.Initial.Sequence = math.MaxInt64 - 40
		}
		req.Interval.Boundary.Sequence, req.Interval.Boundary.End = math.MaxInt64-20, math.MaxInt64-3000
		req.Watermark.Sequence, req.Watermark.End = math.MaxInt64, math.MaxInt64
		req.Before = math.MaxInt64 - 3
		req.Directory = protectedFileID{"18446744073709551615", "18446744073709551614"}
		req.Journal = protectedFileID{"18446744073709551615", "18446744073709551615"}
		body, err := json.Marshal(req)
		if err != nil || len(body)+1 > protectedIntervalRequestBytes || !req.echoed(body) {
			t.Fatalf("startup=%t: invalid maximum-width request of %d bytes: %v", startup, len(body), err)
		}
		for _, replacement := range [][2]string{
			{`"version":1`, `"version":1,"version":1`},
			{`"version":1`, `"version":1,"extra":false`},
			{`"turns":1`, `"turns":1,"live":1`},
			{`"dev":"18446744073709551615"`, `"dev":"18446744073709551615","dev":"0"`},
			{`"context_sha256":"` + req.Startup.ContextSHA256, `"context_sha256":"` + strings.Repeat("f", 64)},
		} {
			altered := strings.Replace(string(body), replacement[0], replacement[1], 1)
			if altered != string(body) && req.echoed([]byte(altered)) {
				t.Fatalf("startup=%t: changed echo accepted (%s)", startup, replacement[0])
			}
		}
	}
}

func TestProtectedRecoveryIntervalPage(t *testing.T) {
	for _, scenario := range []string{
		"newest", "older", "empty at boundary", "empty after passive suffix", "startup empty", "startup Direct", "startup Direct wrong owner", "startup Direct unproved", "progress",
		"no gap", "false gap", "old page", "crossed session", "crossed boundary", "crossed owner",
		"crossed operation", "crossed configuration", "crossed first input", "extra progress rows", "stalled progress",
		"later head", "expired cursor", "cursor names old row", "cursor skips group", "crossed receipt owner",
		"nonadjacent receipt", "old group", "legacy group", "old steering source", "old queue source", "goal turn",
		"hold", "old helper error",
	} {
		t.Run(scenario, func(t *testing.T) {
			ref, req := testView().Conversation, intervalTestRequest()
			wantRequest := req
			turn, response := strings.Repeat("5", 32), strings.Repeat("6", 32)
			user, answer := "event/24/input_received", response+"/0"
			input := map[string]any{"seq": 24, "source": "submit", "request": strings.Repeat("7", 32)}
			receipt := helperWatermark{29, 2900, strings.Repeat("8", 64)}
			items := []map[string]any{{"seq": 24, "role": "user", "id": user}, {"seq": 27, "role": "assistant", "id": answer}}
			proof := map[string]any{"v": 4, "policy": 1, "turn": turn, "instance": req.Instance, "start": 24,
				"kind": "direct", "outcome": "turn_completed", "input": input, "items": items,
				"close": helperWatermark{28, 2800, strings.Repeat("9", 64)}, "receipt": receipt}
			rows := []map[string]any{{"role": "user", "id": user, "text": "input"}, {"role": "assistant", "id": answer, "text": "answer"}}
			reply := map[string]any{"type": "protected_interval_page", "session": ref.NativeID, "gap": true,
				"page_watermark": helperWatermark(req.Watermark), "proofs": []any{proof}, "rows": rows, "more": true, "next_before": 24}
			var prior pagingProgress
			var memberDirect *MemberDirectInputs
			wantRows := -1
			switch scenario {
			case "newest":
				wantRows = 2
			case "older":
				req.Before, wantRequest.Before, wantRows = 30, 30, 2
				reply["more"], reply["next_before"] = false, 0
			case "empty at boundary", "empty after passive suffix", "startup empty":
				wantRows = 0
				if scenario == "empty at boundary" {
					req.Watermark = Watermark(req.Interval.Boundary)
					reply["page_watermark"] = req.Interval.Boundary
				}
				if scenario == "startup empty" {
					req.Initial = protectedInitial{}
					req.Startup = sessionview.StartupAnchor{Sequence: 1, End: 100, SHA256: strings.Repeat("d", 64), ContextSHA256: strings.Repeat("e", 64)}
				}
				wantRequest = req
				reply["proofs"], reply["rows"], reply["more"], reply["next_before"] = []any{}, []any{}, false, 0
			case "startup Direct", "startup Direct wrong owner", "startup Direct unproved":
				req.Initial = protectedInitial{}
				req.Startup = sessionview.StartupAnchor{Sequence: 1, End: 100,
					SHA256: strings.Repeat("d", 64), ContextSHA256: strings.Repeat("e", 64)}
				wantRequest = req
				reply["more"], reply["next_before"] = false, 0
				if scenario == "startup Direct" {
					wantRows = 2
					memberDirect = &MemberDirectInputs{24: {Request: input["request"].(string), Instance: req.Instance}}
				} else if scenario == "startup Direct wrong owner" {
					memberDirect = &MemberDirectInputs{24: {Request: input["request"].(string), Instance: req.Interval.Predecessor}}
				}
			case "progress", "extra progress rows", "stalled progress":
				prior = pagingProgress{staged: 23, checked: 1}
				reply = map[string]any{"type": "protected_progress", "session": ref.NativeID,
					"staged": 24, "checked": 1, "rows": []any{}}
				if scenario == "extra progress rows" {
					reply["rows"] = rows
				} else if scenario == "stalled progress" {
					reply["staged"] = 23
				}
			case "no gap":
				delete(reply, "gap")
			case "false gap":
				reply["gap"] = false
			case "old page":
				reply["type"] = "protected_turns_page"
			case "crossed session":
				reply["session"] = strings.Repeat("f", 32)
			case "crossed boundary":
				wantRequest.Interval.Boundary.SHA256 = strings.Repeat("f", 64)
			case "crossed owner":
				wantRequest.Instance = strings.Repeat("f", 32)
			case "crossed operation":
				wantRequest.Interval.Operation = strings.Repeat("f", 32)
			case "crossed configuration":
				wantRequest.Interval.ConfigSHA256 = strings.Repeat("f", 64)
			case "crossed first input":
				wantRequest.Initial.ID = strings.Repeat("f", 32)
			case "later head":
				reply["page_watermark"] = helperWatermark{33, 3300, req.Watermark.SHA256}
			case "expired cursor":
				req.Before, wantRequest.Before = 29, 29
			case "cursor names old row":
				reply["next_before"] = req.Interval.Boundary.Sequence
			case "cursor skips group":
				reply["next_before"] = 25
			case "crossed receipt owner":
				proof["instance"] = req.Interval.Predecessor
			case "nonadjacent receipt":
				receipt.Sequence++
				proof["receipt"] = receipt
			case "old group":
				proof["start"], input["seq"] = 21, 21
				items[0]["seq"], items[0]["id"], rows[0]["id"] = 21, "event/21/input_received", "event/21/input_received"
			case "legacy group":
				delete(proof, "v")
			case "old steering source":
				items = append(items[:1:1], map[string]any{"seq": 26, "role": "user", "id": "event/21/steering_added"}, items[1])
				rows = append(rows[:1:1], map[string]any{"role": "user", "id": "event/21/steering_added", "text": "old"}, rows[1])
				proof["items"], reply["rows"] = items, rows
			case "old queue source":
				proof["kind"] = "queued"
				delete(proof, "input")
				items[0]["id"], rows[0]["id"] = "event/21/future_turn_queued", "event/21/future_turn_queued"
			case "goal turn":
				proof["kind"], proof["items"], reply["rows"] = "goal", items[1:], rows[1:]
				delete(proof, "input")
			case "hold":
				reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []any{}}
			case "old helper error":
				reply = map[string]any{"type": "error", "code": "invalid"}
			}
			if scenario != "hold" && scenario != "old helper error" {
				reply["request"] = wantRequest
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			result, err := decodeProtectedInterval(readProtectedObject(wire, 12), ref, req, prior, memberDirect)
			if scenario == "progress" {
				if err != nil || result.gap || result.progress != (pagingProgress{staged: 24, checked: 1}) || len(result.page.Rows) != 0 {
					t.Fatalf("invalid progress: %v", err)
				}
			} else if wantRows >= 0 {
				if err != nil || !result.gap || result.page.Watermark != req.Watermark || len(result.page.Rows) != wantRows {
					t.Fatalf("invalid interval page: %d rows: %v", len(result.page.Rows), err)
				}
			} else if !errors.Is(err, ErrSourceLost) || result.gap || len(result.page.Rows) != 0 || result.progress != (pagingProgress{}) {
				t.Fatalf("invalid refusal: %v", err)
			}
		})
	}
}

type recoveryIntervalFixturePin struct {
	snapshot ownerlaunch.JournalSnapshot
}

func (p recoveryIntervalFixturePin) Snapshot() (ownerlaunch.JournalSnapshot, error) {
	return p.snapshot, nil
}

func (recoveryIntervalFixturePin) Recheck(ctx context.Context) error { return ctx.Err() }

func TestProtectedRecoveryIntervalCursorScope(t *testing.T) {
	pool := NewHelperPool()
	defer pool.Close()
	view := testView()
	req := intervalTestRequest()
	view.Watermark = req.Watermark
	pin := recoveryIntervalFixturePin{snapshot: ownerlaunch.JournalSnapshot{
		Dotdir: "/fixture/state", Executable: "/fixture/writer",
		Owner:     ownerlaunch.Owner{SessionID: view.Conversation.NativeID, InstanceID: req.Instance},
		Directory: ownerlaunch.JournalFileID{Device: 2, Inode: 7}, Journal: ownerlaunch.JournalFileID{Device: 2, Inode: 8},
		Sequence: req.Watermark.Sequence, End: req.Watermark.End, SHA256: req.Watermark.SHA256,
	}}
	admission := ProtectedIntervalAdmission{Conversation: view.Conversation, Pin: pin, Owner: pin.snapshot.Owner,
		Reader: "/fixture/reader", Policy: strings.Repeat("a", 64), Check: func(ctx context.Context) error { return ctx.Err() },
		InitialSeq: req.Initial.Sequence, InitialID: req.Initial.ID, Operation: req.Interval.Operation,
		Predecessor: req.Interval.Predecessor, ConfigSHA256: req.Interval.ConfigSHA256,
		Cut: Watermark{Sequence: 21, End: 2100, SHA256: strings.Repeat("9", 64)}, Boundary: Watermark(req.Interval.Boundary)}
	key := [32]byte{1}
	base, err := pool.ProtectedIntervalSource(admission)
	if err != nil {
		t.Fatal(err)
	}
	original, err := NewReader(view, base, base.CursorKey(key))
	if err != nil {
		t.Fatal(err)
	}
	intervalCursor := original.encodeCursor(view.Watermark, 24, 0)
	legacy, err := NewReader(view, base, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*ProtectedIntervalAdmission)
	}{
		{name: "operation", change: func(a *ProtectedIntervalAdmission) { a.Operation = strings.Repeat("d", 32) }},
		{name: "configuration", change: func(a *ProtectedIntervalAdmission) { a.ConfigSHA256 = strings.Repeat("d", 64) }},
		{name: "audience", change: func(a *ProtectedIntervalAdmission) { a.Policy = strings.Repeat("d", 64) }},
		{name: "boundary", change: func(a *ProtectedIntervalAdmission) { a.Boundary.SHA256 = strings.Repeat("d", 64) }},
		{name: "head", change: func(a *ProtectedIntervalAdmission) {
			changed := pin
			changed.snapshot.Sequence++
			changed.snapshot.End++
			a.Pin = changed
		}},
		{name: "owner", change: func(a *ProtectedIntervalAdmission) {
			changed := pin
			changed.snapshot.Owner.InstanceID = strings.Repeat("d", 32)
			a.Pin, a.Owner = changed, changed.snapshot.Owner
		}},
		{name: "startup context", change: func(a *ProtectedIntervalAdmission) {
			a.InitialSeq, a.InitialID = 0, ""
			a.Startup = sessionview.StartupAnchor{Sequence: 1, End: 100, SHA256: strings.Repeat("d", 64), ContextSHA256: strings.Repeat("e", 64)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := admission
			tc.change(&other)
			source, err := pool.ProtectedIntervalSource(other)
			if err != nil {
				t.Fatal(err)
			}
			current := view
			current.Watermark = source.Watermark()
			reader, err := NewReader(current, source, source.CursorKey(key))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadPage(t.Context(), view.Identity, intervalCursor); err == nil {
				t.Fatal("foreign cursor reached the source")
			}
		})
	}
	if _, err := original.ReadPage(t.Context(), view.Identity, legacy.encodeCursor(view.Watermark, 24, 0)); err == nil {
		t.Fatal("legacy cursor reached the interval")
	}
	beforeBoundary := PageRequest{Target: view.Conversation, Watermark: view.Watermark, Before: req.Interval.Boundary.Sequence}
	if _, err := base.ReadHistoryPage(t.Context(), beforeBoundary); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("pre-boundary cursor: %v", err)
	}
	if len(pool.slots) != 0 {
		t.Fatal("inadmissible cursor created a native helper")
	}
}

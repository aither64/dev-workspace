//go:build linux

package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		"legacy empty user", "tool payload", "cursor at cut", "row timestamp", "empty row timestamp", "timed newest", "missing timing",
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
			case "tool payload":
				wireRows[1]["text"] = "Unapproved payload"
			case "cursor at cut":
				reply["next_before"] = req.Before
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			page, err := decodePublicDisplayPage(readProtectedObject(wire, 11), ref, frozen, localRequest, 2)
			if name == "exact" || name == "null final" || name == "timed newest" || name == "row timestamp" || name == "steering" || name == "activity newest" {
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

func TestPublicRoomDisplayUsesSeparateHelperAndCurrentCutForOlder(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fixture := fakeAdmission(t, "public-room")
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
		page, err := bind(&publicDisplayRoomSetup{Instance: owner.InstanceID, Route: room.WireFields()}).readRoom(t.Context(), owner, room, before)
		if err != nil || len(page.Rows) != 1 || page.Rows[0].Text != "Team [masked]" {
			t.Fatalf("room read returned %d rows: %v", len(page.Rows), err)
		}
		return page
	}
	readMessages()
	newest := readRoom(0)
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
	if strings.Count(log, "display-messages\n") != 1 || strings.Count(log, "display-room\n") != 2 ||
		strings.Count(log, "public-read 44 20\n") != 2 {
		t.Fatalf("unexpected helper starts or misses: %q", log)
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
	if output.Encode(map[string]any{"type": "display_ready", "session": session}) != nil {
		return 2
	}
	for input.Scan() {
		var req publicDisplayRequest
		if json.Unmarshal(input.Bytes(), &req) != nil || req.Through != req.Watermark.Sequence || req.Timing != 0 {
			return 2
		}
		fmt.Fprintf(log, "public-read %d %d\n", req.Through, req.Before)
		if setup.Room == nil {
			if output.Encode(map[string]any{"type": "protected_public_page", "session": session, "request": req,
				"page_watermark": req.Watermark, "rows": []Row{}, "next_before": 0, "more": false, "final_id": nil}) != nil {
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

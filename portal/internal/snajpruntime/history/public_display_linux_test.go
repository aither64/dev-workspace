//go:build linux

package history

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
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
		"wrong timing echo", "unsolicited timing",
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
			localRequest := req
			switch name {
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
			if name == "exact" || name == "null final" || name == "timed newest" || name == "row timestamp" {
				if err != nil || len(page.Rows) != 4 || page.Rows[0].Input.Sequence != 10 || page.Rows[0].Text != rows[0].Text || page.Rows[2] != rows[2] ||
					!page.More || page.NextBefore != 12 || page.Watermark != frozen ||
					page.DisplayFinalID != wantFinal || page.Timing != wantTiming || page.final != nil {
					t.Fatalf("public page = %+v, %v", page, err)
				}
				entries, err := projectRows(page.Rows)
				if err != nil || entries[2].Timestamp != rows[2].Timestamp || entries[0].Timestamp != "" {
					t.Fatalf("public timestamp projection = %+v, %v", entries, err)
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

//go:build linux

package history

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestProtectedActivityKeepsToolsOutsideSealedGroups(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(24)
	turn := strings.Repeat("d", 32)
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: bound.Sequence, Turns: 1, Live: 1, Timing: 1, Activity: 1}
	tools := []map[string]string{
		{"id": "event/20/tool_started", "role": "tool", "text": "Tool started", "timestamp": "2026-12-18T18:09:10Z"},
		{"id": "event/21/tool_finished", "role": "tool", "text": "Tool finished", "timestamp": "2026-12-18T18:09:11Z"},
	}
	for _, name := range []string{"exact", "unavailable", "zero", "no sample", "wrong echo", "wrong turn", "wrong cut", "bad label", "negative", "count outside prefix", "older"} {
		t.Run(name, func(t *testing.T) {
			want := req
			activity := map[string]any{"turn_id": turn, "assistant_messages": 1, "tool_calls": 1, "tool_rows": tools}
			echo := want
			page := map[string]any{
				"type": "protected_turns_page", "session": ref.NativeID, "request": echo,
				"page_watermark": helperWatermark(bound), "proofs": []any{}, "rows": []any{},
				"next_before": 0, "more": false, "activity": activity,
				"timing": map[string]any{"turn_id": turn, "started_at_ms": 123, "completed_at_ms": nil},
			}
			switch name {
			case "unavailable":
				page["activity"] = nil
			case "zero":
				activity["assistant_messages"], activity["tool_calls"], activity["tool_rows"] = 0, 0, []any{}
			case "no sample":
				delete(page, "activity")
			case "wrong echo":
				echo.Activity = 0
				page["request"] = echo
			case "wrong turn":
				activity["turn_id"] = strings.Repeat("7", 32)
			case "wrong cut":
				page["page_watermark"] = helperWatermark(pagingTestBound(bound.Sequence - 1))
			case "bad label":
				activity["tool_rows"] = []any{map[string]string{"id": "event/20/tool_started", "role": "tool", "text": "raw arguments"}}
			case "negative":
				activity["assistant_messages"] = -1
			case "count outside prefix":
				// An incomplete boundary cannot claim more calls than the whole prefix.
				activity["tool_calls"] = bound.Sequence + 1
			case "older":
				want.Before = bound.Sequence
				if _, err := json.Marshal(want); !errors.Is(err, ErrSourceLost) {
					t.Fatalf("Earlier requested counts: %v", err)
				}
				return
			}
			wire, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			got, err := new(protectedPagingState).accept(readProtectedObject(wire, 11), ref, want, bound)
			switch name {
			case "exact":
				entryRows, projectErr := projectRows(got.page.Rows)
				if err != nil || projectErr != nil || len(entryRows) != 2 || entryRows[0].Kind != "tool" || entryRows[0].TurnID != turn ||
					entryRows[0].TurnStatus != "" || entryRows[1].Activity == nil || got.page.Activity != (TurnActivity{turn, 1, 1}) || got.page.More {
					t.Fatalf("strict live Activity: %+v, decode %v, projection %v", got, err, projectErr)
				}
			case "unavailable":
				if err != nil || got.page.Activity != (TurnActivity{}) {
					t.Fatalf("unavailable Activity: %+v, %v", got, err)
				}
			case "zero":
				if err != nil || got.page.Activity != (TurnActivity{TurnID: turn}) {
					t.Fatalf("proved zero Activity: %+v, %v", got, err)
				}
			default:
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("invalid Activity accepted: %+v, %v", got, err)
				}
			}
		})
	}
}

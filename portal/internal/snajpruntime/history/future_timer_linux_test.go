package history

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestPublicFutureTimerBindsExactCut(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(27)
	req := publicFutureTimerRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: helperWatermark(bound),
			Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
			Through: bound.Sequence, InputSHA: strings.Repeat("b", 64)},
		FutureTimer: 1,
	}
	for _, mode := range []string{"future", "settled", "null", "negative", "other owner", "other cut", "missing echo", "unsolicited payload"} {
		t.Run(mode, func(t *testing.T) {
			reply := map[string]any{"type": "protected_future_timer", "session": ref.NativeID,
				"request": req, "page_watermark": helperWatermark(bound), "due_ms": 1900000000000}
			switch mode {
			case "settled":
				reply["due_ms"] = 0
			case "null":
				reply["due_ms"] = nil
			case "negative":
				reply["due_ms"] = -1
			case "other owner":
				reply["session"] = strings.Repeat("e", 32)
			case "other cut":
				reply["page_watermark"] = helperWatermark(pagingTestBound(bound.Sequence + 1))
			case "missing echo":
				reply["request"] = req.publicDisplayRequest
			case "unsolicited payload":
				reply["timer"] = "not a permitted proof field"
			}
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			due, err := decodePublicFutureTimer(readProtectedObject(raw, 6), ref.NativeID, req)
			switch mode {
			case "future":
				if err != nil || due.UnixMilli() != 1900000000000 {
					t.Fatalf("future deadline = %v, %v", due, err)
				}
			case "settled":
				if err != nil || !due.IsZero() {
					t.Fatalf("settled deadline = %v, %v", due, err)
				}
			default:
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("invalid proof accepted: %v, %v", due, err)
				}
			}
		})
	}
}

func TestPublicTimerWakePageRemainsDisplayOnly(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(27)
	req := publicDisplayRequest{Watermark: helperWatermark(bound), Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: bound.Sequence, InputSHA: strings.Repeat("b", 64), TimerWakes: 1}
	for _, mode := range []string{"newest", "older", "missing echo", "timer user row"} {
		t.Run(mode, func(t *testing.T) {
			local := req
			if mode == "older" {
				local.Before = 24
			}
			rows := []Row{{ID: strings.Repeat("a", 32) + "/0", Role: "assistant", Text: "Masked scheduled result"}}
			echo := local
			if mode == "missing echo" {
				echo.TimerWakes = 0
			}
			if mode == "timer user row" {
				rows[0] = Row{ID: "event/20/timer_input_received", Role: "user", Text: "internal timer text"}
			}
			wireRows := make([]map[string]string, len(rows))
			for i, row := range rows {
				wireRows[i] = map[string]string{"id": row.ID, "role": row.Role, "text": row.Text}
			}
			raw, err := json.Marshal(map[string]any{"type": "protected_public_page", "session": ref.NativeID,
				"request": echo, "page_watermark": helperWatermark(bound), "rows": wireRows,
				"more": false, "next_before": 0, "final_id": nil})
			if err != nil {
				t.Fatal(err)
			}
			page, err := decodePublicDisplayPage(readProtectedObject(raw, 9), ref, bound, local, 1, false, nil, "", nil)
			if mode == "newest" || mode == "older" {
				if err != nil || len(page.Rows) != 1 || page.Rows[0].Role != "assistant" {
					t.Fatalf("verified timer display page: %+v, %v", page, err)
				}
			} else if !errors.Is(err, ErrSourceLost) {
				t.Fatalf("unproved timer display accepted: %+v, %v", page, err)
			}
		})
	}
}

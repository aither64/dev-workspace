package history

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPublicDisplayObjectiveReply(t *testing.T) {
	bound := helperWatermark{Sequence: 11, End: 512, SHA256: strings.Repeat("a", 64)}
	req := goalObjectiveRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: bound, Through: bound.Sequence, InputSHA: strings.Repeat("b", 64)},
		Selection:            goalObjectiveSelection{ID: strings.Repeat("1", 32), GoalSetRevision: 10, Revision: 2, Status: "active"},
	}
	timerReq := req
	timerReq.TimerWakes = 1
	owner := strings.Repeat("2", 32)
	const objective = "  selected objective\n"
	for _, tc := range []struct {
		name, field string
		change      any
		timerWakes  bool
	}{
		{name: "exact"},
		{name: "exact timer opt-in", timerWakes: true},
		{name: "missing timer echo", field: "request", change: req, timerWakes: true},
		{name: "unexpected timer echo", field: "request", change: timerReq},
		{name: "legacy reply", field: "type", change: "protected_public_page"},
		{name: "wrong owner", field: "session", change: strings.Repeat("3", 32)},
		{name: "wrong bound", field: "page_watermark", change: helperWatermark{Sequence: 10, End: bound.End, SHA256: bound.SHA256}},
		{name: "wrong request echo", field: "request", change: req.publicDisplayRequest},
		{name: "additional result rows", field: "rows", change: []any{}},
		{name: "null", field: "objective"},
		{name: "embedded nul", field: "objective", change: "wrong\x00value"},
		{name: "over native preview bound", field: "objective", change: strings.Repeat("a", helperTextBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := req
			if tc.timerWakes {
				sent = timerReq
			}
			reply := map[string]any{"type": "protected_goal_objective", "session": owner,
				"request": sent, "page_watermark": bound, "objective": objective}
			if tc.field != "" {
				reply[tc.field] = tc.change
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			text, err := decodePublicGoalObjective(readProtectedObject(wire, 6), owner, sent)
			if tc.field == "" {
				if err != nil || text != objective {
					t.Fatalf("exact reply = %q, %v", text, err)
				}
			} else if err == nil || text != "" {
				t.Fatal("malformed helper reply published a value")
			}
		})
	}
}

package history

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
			text, err := decodePublicGoalField(readProtectedObject(wire, 6), owner, sent)
			if tc.field == "" {
				if err != nil || text == nil || *text != objective {
					t.Fatalf("exact reply did not preserve the objective: %v", err)
				}
			} else if err == nil || text != nil {
				t.Fatal("malformed helper reply published a value")
			}
		})
	}
}

func TestPublicDisplayOptionalGoalFieldReply(t *testing.T) {
	bound := helperWatermark{Sequence: 11, End: 512, SHA256: strings.Repeat("a", 64)}
	req := goalObjectiveRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: bound, Through: bound.Sequence, TimerWakes: 1, InputSHA: strings.Repeat("b", 64)},
		Selection:            goalObjectiveSelection{ID: strings.Repeat("1", 32), GoalSetRevision: 10, Revision: 2, Status: sessionview.GoalBlocked},
		GoalField:            sessionview.GoalBlocker,
	}
	wrongField, wrongRevision := req, req
	wrongField.GoalField = sessionview.GoalWaitFor
	wrongRevision.Selection.Revision++
	owner := strings.Repeat("2", 32)
	const literal = "  selected reason\n"
	for _, tc := range []struct {
		name, key string
		field     sessionview.GoalField
		value     any
		succeed   bool
	}{
		{name: "blocker", field: sessionview.GoalBlocker, succeed: true},
		{name: "wait literal", field: sessionview.GoalWaitFor, succeed: true},
		{name: "wait absent", field: sessionview.GoalWaitFor, key: "value", succeed: true},
		{name: "null blocker", field: sessionview.GoalBlocker, key: "value"},
		{name: "omitted wait", field: sessionview.GoalWaitFor, key: "missing"},
		{name: "crossed selector", field: sessionview.GoalBlocker, key: "request", value: wrongField},
		{name: "crossed revision", field: sessionview.GoalBlocker, key: "request", value: wrongRevision},
		{name: "crossed owner", field: sessionview.GoalBlocker, key: "session", value: strings.Repeat("3", 32)},
		{name: "crossed cut", field: sessionview.GoalWaitFor, key: "page_watermark", value: helperWatermark{Sequence: 10, End: bound.End, SHA256: bound.SHA256}},
		{name: "wrong kind", field: sessionview.GoalBlocker, key: "type", value: "protected_goal_objective"},
		{name: "extra sibling", field: sessionview.GoalWaitFor, key: "blocker", value: literal},
		{name: "empty", field: sessionview.GoalBlocker, key: "value", value: ""},
		{name: "boolean", field: sessionview.GoalWaitFor, key: "value", value: false},
		{name: "embedded nul", field: sessionview.GoalBlocker, key: "value", value: "wrong\x00value"},
		{name: "oversized", field: sessionview.GoalWaitFor, key: "value", value: strings.Repeat("a", helperTextBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := req
			sent.GoalField = tc.field
			reply := map[string]any{"type": "protected_goal_field", "session": owner,
				"request": sent, "page_watermark": bound, "value": literal}
			switch tc.key {
			case "":
			case "missing":
				delete(reply, "value")
			default:
				reply[tc.key] = tc.value
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodePublicGoalField(readProtectedObject(wire, 6), owner, sent)
			switch {
			case !tc.succeed:
				if err != ErrSourceLost || got != nil {
					t.Fatal("invalid field reply did not hold")
				}
			case tc.key == "value":
				if err != nil || got != nil {
					t.Fatal("explicit null did not prove absent waiting information")
				}
			default:
				if err != nil || got == nil || *got != literal {
					t.Fatal("valid field reply lost the literal")
				}
			}
		})
	}
}

func TestPublicGoalFieldsExactBundleAndEscaping(t *testing.T) {
	bound := helperWatermark{Sequence: 11, End: 512, SHA256: strings.Repeat("a", 64)}
	req := publicGoalFieldsRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: bound, Through: bound.Sequence, InputSHA: strings.Repeat("b", 64)},
	}
	for _, digit := range []string{"1", "2"} {
		row := goalObjectiveSelection{ID: strings.Repeat(digit, 32), Revision: 2, GoalSetRevision: 10, Status: sessionview.GoalBlocked}
		for _, field := range []sessionview.GoalField{sessionview.GoalObjective, sessionview.GoalBlocker, sessionview.GoalWaitFor} {
			req.Fields = append(req.Fields, publicGoalFieldSelection{row, field})
		}
	}
	owner := strings.Repeat("3", 32)
	literal := strings.Repeat("\"\\", helperTextBytes/2)
	values := []any{literal, literal, nil, literal, literal, "result"}
	crossed := req
	crossed.Fields = append([]publicGoalFieldSelection(nil), req.Fields...)
	crossed.Fields[0], crossed.Fields[1] = crossed.Fields[1], crossed.Fields[0]
	for _, tc := range []struct {
		name, change string
		value        any
	}{
		{name: "exact escaped literals"},
		{name: "crossed order", change: "request", value: crossed},
		{name: "crossed owner", change: "session", value: strings.Repeat("4", 32)},
		{name: "short", change: "values", value: values[:5]},
		{name: "extra", change: "values", value: append(append([]any(nil), values...), "extra")},
		{name: "not scalar", change: "values", value: []any{[]int{}, literal, nil, literal, literal, "x"}},
		{name: "null blocker", change: "values", value: []any{literal, nil, nil, literal, literal, "x"}},
		{name: "long blocker", change: "values", value: []any{literal, literal + "z", nil, literal, literal, "x"}},
		{name: "extra key", change: "rows", value: []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := map[string]any{"type": "protected_goal_fields", "session": owner, "request": req,
				"page_watermark": bound, "values": values}
			if tc.change != "" {
				reply[tc.change] = tc.value
			}
			wire, err := json.Marshal(reply)
			if err != nil || len(wire)+1 > MaxPageBytes {
				t.Fatalf("test fixture does not fit the reply frame: %d bytes, %v", len(wire)+1, err)
			}
			got, err := decodePublicGoalFields(readProtectedObject(wire, 6), owner, req)
			if tc.change != "" {
				if err == nil || got != nil {
					t.Fatal("invalid bundle exposed a value")
				}
				return
			}
			if err != nil || len(got) != 6 || got[2] != nil || got[0] == nil || *got[0] != literal || got[5] == nil || *got[5] != "result" {
				t.Fatalf("terminal values did not retain the exact order and literals: %v", err)
			}
		})
	}
}

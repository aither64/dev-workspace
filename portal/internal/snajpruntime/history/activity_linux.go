//go:build linux

package history

import (
	"bytes"
	"encoding/json"
)

const (
	activityRequestBytes = len(`,"activity":1`)
	maxOpenToolRows      = 16
)

// The response is private to the qualified History read. Tool rows are a
// display adjunct to a live strict prefix and do not enter any turn proof.
func readTurnActivity(raw json.RawMessage, requested uint8, through uint64) (TurnActivity, []Row, bool) {
	var activity TurnActivity
	if requested == 0 {
		return activity, nil, raw == nil
	}
	if requested != 1 || raw == nil {
		return activity, nil, false
	}
	if bytes.Equal(raw, []byte("null")) {
		return activity, nil, true
	}

	fields := readProtectedObject(raw, 4)
	if len(fields) != 4 || !fields.read("turn_id", &activity.TurnID) || !lowerHex(activity.TurnID, 32) ||
		!fields.read("assistant_messages", &activity.Messages) || activity.Messages < 0 || int64(activity.Messages) >= 1<<53 ||
		!fields.read("tool_calls", &activity.ToolCalls) || activity.ToolCalls < 0 || int64(activity.ToolCalls) >= 1<<53 || uint64(activity.ToolCalls) > through {
		return TurnActivity{}, nil, false
	}
	rows, err := readHelperRowsWithTools(fields["tool_rows"], true, true)
	if err != nil || len(rows) > maxOpenToolRows {
		return TurnActivity{}, nil, false
	}
	var previous uint64
	var starts int
	for i := range rows {
		row := &rows[i]
		sequence, event, ok := protectedTurnEventID(row.ID)
		if !ok || sequence <= previous || sequence > through || row.Role != "tool" ||
			!(event == "tool_started" && row.Text == "Tool started" || event == "tool_finished" && row.Text == "Tool finished") {
			return TurnActivity{}, nil, false
		}
		if event == "tool_started" {
			starts++
		}
		row.TurnID = activity.TurnID
		previous = sequence
	}
	return activity, rows, starts <= activity.ToolCalls
}

func (a TurnActivity) matchesTiming(timing TurnTiming) bool {
	return a.TurnID == "" || timing.TurnID == "" || a.TurnID == timing.TurnID
}

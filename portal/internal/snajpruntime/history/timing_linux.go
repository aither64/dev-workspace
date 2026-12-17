//go:build linux

package history

import (
	"bytes"
	"encoding/json"
)

const timingRequestBytes = len(`,"timing":1`)

func readTurnTiming(raw json.RawMessage, requested uint8) (TurnTiming, bool) {
	var timing TurnTiming
	if requested == 0 {
		return timing, raw == nil
	}
	if requested != 1 || raw == nil {
		return timing, false
	}
	if bytes.Equal(raw, []byte("null")) {
		return timing, true
	}

	fields := readProtectedObject(raw, 3)
	var completed *int64
	if len(fields) != 3 || !fields.read("turn_id", &timing.TurnID) || !lowerHex(timing.TurnID, 32) ||
		!fields.read("started_at_ms", &timing.StartedAtMS) || timing.StartedAtMS <= 0 ||
		json.Unmarshal(fields["completed_at_ms"], &completed) != nil {
		return TurnTiming{}, false
	}
	if completed != nil {
		if *completed < timing.StartedAtMS {
			return TurnTiming{}, false
		}
		timing.CompletedAtMS = *completed
	}
	return timing, true
}

//go:build linux

package history

import (
	"bytes"
	"encoding/json"
)

const (
	timingRequestBytes   = len(`,"timing":1`)
	sessionTimingVersion = 2
	maxTimingMS          = 1<<53 - 1
)

func timingFieldCount(requested uint8) int {
	if requested != 0 {
		return 1
	}
	return 0
}

func readTurnTiming(raw json.RawMessage, requested uint8) (TurnTiming, bool) {
	var timing TurnTiming
	if requested == 0 {
		return timing, raw == nil
	}
	if (requested != 1 && requested != sessionTimingVersion) || raw == nil {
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

func readSessionTiming(raw json.RawMessage, requested uint8, latest TurnTiming) (*SessionTiming, bool) {
	if raw == nil {
		return nil, true
	}
	if requested != sessionTimingVersion {
		return nil, false
	}
	fields := readProtectedObject(raw, 10)
	var timing SessionTiming
	switch len(fields) {
	case 7:
	case 10:
		var counts SessionCounts
		if !fields.read("sent", &counts.Sent) || !fields.read("received", &counts.Received) ||
			!fields.read("tools", &counts.Tools) || min(counts.Sent, counts.Received, counts.Tools) < 0 ||
			int64(max(counts.Sent, counts.Received, counts.Tools)) > maxTimingMS {
			return nil, false
		}
		timing.Counts = &counts
	default:
		return nil, false
	}
	if !fields.read("coverage_start_ms", &timing.CoverageStartMS) ||
		!fields.read("complete", &timing.Complete) || !fields.read("working_ms", &timing.WorkingMS) ||
		!fields.read("idle_ms", &timing.IdleMS) || !fields.read("unclassified_ms", &timing.UnclassifiedMS) ||
		!fields.read("tail", &timing.Tail) || !fields.read("tail_at_ms", &timing.TailAtMS) ||
		timing.CoverageStartMS <= 0 || timing.CoverageStartMS > maxTimingMS ||
		timing.WorkingMS < 0 || timing.IdleMS < 0 || timing.UnclassifiedMS < 0 ||
		timing.WorkingMS > maxTimingMS || timing.IdleMS > maxTimingMS || timing.UnclassifiedMS > maxTimingMS ||
		(timing.Complete && timing.UnclassifiedMS != 0) {
		return nil, false
	}
	sum := timing.WorkingMS + timing.IdleMS + timing.UnclassifiedMS
	if sum > maxTimingMS-timing.CoverageStartMS {
		return nil, false
	}
	switch timing.Tail {
	case "working", "unclassified":
		if latest.TurnID == "" || latest.CompletedAtMS != 0 || latest.StartedAtMS != timing.TailAtMS ||
			(timing.Tail == "unclassified" && timing.Complete) {
			return nil, false
		}
	case "idle":
		if latest.TurnID != "" && latest.CompletedAtMS != timing.TailAtMS {
			return nil, false
		}
	case "none":
		if timing.Complete || sum == 0 {
			return nil, false
		}
	default:
		return nil, false
	}
	if timing.TailAtMS > maxTimingMS || timing.TailAtMS < timing.CoverageStartMS+sum ||
		(timing.Complete && timing.TailAtMS != timing.CoverageStartMS+sum) {
		return nil, false
	}
	return &timing, true
}

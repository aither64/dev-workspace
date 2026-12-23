//go:build linux

package history

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTurnTimingDecodesOnlyExactSamples(t *testing.T) {
	turn := strings.Repeat("a", 32)
	sample := `{"turn_id":"` + turn + `","started_at_ms":10,"completed_at_ms":`
	for _, tc := range []struct {
		name      string
		requested uint8
		wire      json.RawMessage
		want      TurnTiming
		valid     bool
	}{
		{"unrequested", 0, nil, TurnTiming{}, true},
		{"unsolicited", 0, json.RawMessage("null"), TurnTiming{}, false},
		{"unmeasured", 1, json.RawMessage("null"), TurnTiming{}, true},
		{"missing", 1, nil, TurnTiming{}, false},
		{"working", 1, json.RawMessage(sample + "null}"), TurnTiming{turn, 10, 0}, true},
		{"closed", 1, json.RawMessage(sample + "11}"), TurnTiming{turn, 10, 11}, true},
		{"negative", 1, json.RawMessage(sample + "-1}"), TurnTiming{}, false},
		{"reversed", 1, json.RawMessage(sample + "9}"), TurnTiming{}, false},
		{"missing close field", 1, json.RawMessage(`{"turn_id":"` + turn + `","started_at_ms":10}`), TurnTiming{}, false},
		{"unknown field", 1, json.RawMessage(sample + `null,"other":true}`), TurnTiming{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, valid := readTurnTiming(tc.wire, tc.requested)
			if got != tc.want || valid != tc.valid {
				t.Fatalf("timing = %+v, %v", got, valid)
			}
		})
	}
}

package sessionview

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompletedProviderObservationRequiresLocalIDsAndCommittedBoundary(t *testing.T) {
	id := strings.Repeat("a", 32)
	row := map[string]any{"turn_id": id, "response_id": strings.Repeat("b", 32), "seq": 7,
		"provider": "codex", "model": "model", "effort": "high", "fallback": true}
	wire, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if route := decodeCompletedResponseRoute(wire, 7); route.Provider != "codex" || route.Turn != id ||
		!route.Fallback || route.Sequence != 7 {
		t.Fatalf("lost completed route: %+v", route)
	}
	if route := decodeCompletedResponseRoute(wire, 6); route != (CompletedResponseRoute{}) {
		t.Fatal("future response projected as complete")
	}
	row["response_id"] = "external-id"
	wire, _ = json.Marshal(row)
	if route := decodeCompletedResponseRoute(wire, 7); route != (CompletedResponseRoute{}) {
		t.Fatal("unproved response identity projected as complete")
	}
	daybreak := []byte(`{"turn_id":"` + id + `","response_id":null,"status":"checking","program":null}`)
	if observed := decodeFallbackDaybreakObservation(daybreak); observed.Turn != id || observed.Status != "checking" || observed.Program != "" {
		t.Fatalf("lost nullable fallback observation: %+v", observed)
	}
}

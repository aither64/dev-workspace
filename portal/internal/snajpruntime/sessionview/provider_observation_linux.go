package sessionview

import "encoding/json"

// CompletedResponseRoute is tied to one acknowledged response in the live
// writer. A zero value means absent or unproved.
type CompletedResponseRoute struct {
	Turn, Response, Provider, Model, Effort string
	Sequence                                uint64
	Fallback                                bool
}

type FallbackDaybreakObservation struct {
	Turn, Response, Status, Program string
}

func decodeCompletedResponseRoute(raw []byte, watermark uint64) CompletedResponseRoute {
	fields, err := decodeObject(raw)
	var route CompletedResponseRoute
	if err != nil || len(fields) != 7 ||
		!fields.read("turn_id", &route.Turn) || !lowerHex(route.Turn, 32) ||
		!fields.read("response_id", &route.Response) || !lowerHex(route.Response, 32) ||
		!fields.read("seq", &route.Sequence) || route.Sequence == 0 || route.Sequence > watermark ||
		!fields.read("provider", &route.Provider) || !fields.read("model", &route.Model) ||
		!fields.read("effort", &route.Effort) || !fields.read("fallback", &route.Fallback) ||
		!(PrimarySettings{Provider: route.Provider, Model: route.Model, Effort: route.Effort}).valid() {
		return CompletedResponseRoute{}
	}
	return route
}

func decodeFallbackDaybreakObservation(raw []byte) FallbackDaybreakObservation {
	fields, err := decodeObject(raw)
	var observation FallbackDaybreakObservation
	var response, program *string
	if err != nil || len(fields) != 4 ||
		!fields.read("turn_id", &observation.Turn) || !lowerHex(observation.Turn, 32) ||
		!fields.read("status", &observation.Status) || json.Unmarshal(fields["response_id"], &response) != nil ||
		json.Unmarshal(fields["program"], &program) != nil {
		return FallbackDaybreakObservation{}
	}
	switch observation.Status {
	case "checking", "unavailable", "interrupted", "requested", "failed", "accepted":
	default:
		return FallbackDaybreakObservation{}
	}
	if response != nil {
		if !lowerHex(*response, 32) {
			return FallbackDaybreakObservation{}
		}
		observation.Response = *response
	}
	if program != nil {
		if *program != "daybreak_blue" && *program != "daybreak_red" {
			return FallbackDaybreakObservation{}
		}
		observation.Program = *program
	}
	return observation
}

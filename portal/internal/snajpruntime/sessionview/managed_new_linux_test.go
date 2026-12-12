package sessionview

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestManagedNewOffV1IsExactAndImmutable(t *testing.T) {
	base := `{"seq":0,"end":0,"schema":4,"sha256":"` + strings.Repeat("0", 64) +
		`","active":false,"provider":"fixture","model":"none","effort":"low","service_tier":""`
	state := func(suffix string, previous State) (State, error) {
		return decodeState(message{"type": json.RawMessage(`"state"`),
			"state": json.RawMessage(base + suffix + "}")}, previous, Identity{}, false)
	}
	for name, suffix := range map[string]string{
		"absent": "", "integer": `,"managed_new_off_v1":1`,
		"zero": `,"managed_new_off_v1":0`, "string": `,"managed_new_off_v1":"1"`,
		"bool": `,"managed_new_off_v1":true`, "null": `,"managed_new_off_v1":null`,
		"decimal": `,"managed_new_off_v1":1.0`, "duplicate": `,"managed_new_off_v1":1,"managed_new_off_v1":1`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := state(suffix, State{})
			switch name {
			case "absent", "integer":
				if err != nil || got.ManagedNewOffV1 != (name == "integer") {
					t.Fatalf("managed policy = %+v, %v", got, err)
				}
				if _, err := state(suffix, got); err != nil {
					t.Fatal(err)
				}
				if name == "absent" {
					suffix = `,"managed_new_off_v1":1`
				} else {
					suffix = ""
				}
				if _, err := state(suffix, got); !errors.Is(err, ErrProtocol) {
					t.Fatalf("changed managed policy returned %v", err)
				}
			default:
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("invalid managed policy returned %v", err)
				}
			}
		})
	}
}

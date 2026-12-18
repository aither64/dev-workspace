//go:build linux

package web

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func TestSnajpagentWholeForkJoinsOriginalUserEventsBeforeSeeding(t *testing.T) {
	hash := inputdelivery.ManagedTextSHA256
	initialID, directID, steerID, turn := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32), strings.Repeat("4", 32)
	input := func(seq uint64, event, id, text string) history.ForkTransferRow {
		return history.ForkTransferRow{Role: "user", Text: text,
			Input: &history.ForkTransferInput{Sequence: seq, Event: event, TurnID: turn, RequestID: id}}
	}
	rows := []history.ForkTransferRow{
		input(2, "input_received", initialID, "First"), {Role: "assistant", Text: "First reply"},
		input(8, "input_received", directID, "Second"), input(10, "steering_added", steerID, "Refine second"),
		{Role: "assistant", Text: "Second reply"},
	}
	proof := snajpagentForkInputs{initialSequence: 2, initialID: initialID, initialSHA256: hash("First"),
		inputs: map[uint64]snajpagentPublicInput{
			8:  {claim: inputdelivery.ManagedClaim{RequestID: directID}, textSHA256: hash("Second")},
			10: {claim: inputdelivery.ManagedClaim{RequestID: steerID}, textSHA256: hash("Refine second"), steerTurn: turn},
		}}
	for _, test := range []struct {
		name     string
		retained bool
		change   func([]history.ForkTransferRow) []history.ForkTransferRow
		accepted bool
	}{
		{name: "strict", accepted: true},
		{name: "retained bare Direct", retained: true, accepted: true, change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Input.RequestID = ""
			return rows
		}},
		{name: "strict cannot omit Direct ID", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Input.RequestID = ""
			return rows
		}},
		{name: "crossed text", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Text = "Another seat"
			return rows
		}},
		{name: "crossed steering turn", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[3].Input.TurnID = strings.Repeat("5", 32)
			return rows
		}},
		{name: "missing accepted row", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			return slices.Delete(rows, 2, 3)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			local := slices.Clone(rows)
			for i := range local {
				if local[i].Input != nil {
					copy := *local[i].Input
					local[i].Input = &copy
				}
			}
			if test.change != nil {
				local = test.change(local)
			}
			expected := proof
			expected.inputs = maps.Clone(proof.inputs)
			seed, err := joinSnajpagentForkSourceRows(local, expected, test.retained)
			if (err == nil) != test.accepted {
				t.Fatalf("source join returned %v", err)
			}
			if !test.accepted {
				return
			}
			want := []ownerlaunch.ForkRoleRow{{Role: "user", Text: "First"}, {Role: "assistant", Text: "First reply"},
				{Role: "user", Text: "Second"}, {Role: "user", Text: "Refine second"}, {Role: "assistant", Text: "Second reply"}}
			if !reflect.DeepEqual(seed, want) {
				t.Fatal("seed order or role changed")
			}
		})
	}
	empty, err := joinSnajpagentForkSourceRows([]history.ForkTransferRow{}, snajpagentForkInputs{}, false)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("proved empty peer was not retained", err)
	}
}

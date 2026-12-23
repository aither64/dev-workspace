package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentGoalDetailsUsesOneOrderedNativeFallback(t *testing.T) {
	left := sessionview.GoalRow{ID: strings.Repeat("1", 32), Revision: 8, Status: sessionview.GoalBlocked}
	right := sessionview.GoalRow{ID: strings.Repeat("2", 32), Revision: 4, Status: sessionview.GoalBlocked}
	fields := []snajpagentGoalFieldSelection{
		{left, backend.GoalDirectoryObjective}, {right, backend.GoalDirectoryObjective},
		{left, backend.GoalDirectoryBlocker}, {right, backend.GoalDirectoryBlocker},
		{left, backend.GoalDirectoryWaitFor}, {right, backend.GoalDirectoryWaitFor},
	}
	for _, name := range []string{"mixed", "changed direct", "crossed arity", "null blocker", "typed conflict", "unqualified refusal", "progress"} {
		t.Run(name, func(t *testing.T) {
			directCalls, fallbackCalls := 0, 0
			text, changed := "fixture literal", "changed fixture literal"
			progress := &backend.ReadProgress{Continuation: strings.Repeat("a", 64)}
			reads := make([]int, len(fields))
			values, proof, err := readSnajpagentGoalDetails(t.Context(), fields, func(_ context.Context,
				selection snajpagentGoalFieldSelection,
			) (*string, error) {
				directCalls++
				index := slices.Index(fields, selection)
				reads[index]++
				if index == 1 && name == "typed conflict" {
					return nil, sessionview.ErrGoalConflict
				}
				if index == 1 && name == "unqualified refusal" {
					return nil, fmt.Errorf("unrecognized failure: %w", sessionview.ErrGoalUnavailable)
				}
				if index == 1 || index == 2 || index == 5 {
					return nil, sessionview.ErrGoalUnavailable
				}
				if index == 0 && reads[index] == 2 && name == "changed direct" {
					return &changed, nil
				}
				return &text, nil
			}, func(_ context.Context, missing []snajpagentGoalFieldSelection) (snajpagentGoalDetailsProof, error) {
				fallbackCalls++
				if !slices.Equal(missing, []snajpagentGoalFieldSelection{fields[1], fields[2], fields[5]}) {
					t.Fatalf("fallback changed field order or identity: %v", missing)
				}
				values := []*string{&text, &text, nil}
				switch name {
				case "crossed arity":
					values = values[:2]
				case "null blocker":
					values[1] = nil
				case "progress":
					return snajpagentGoalDetailsProof{close: func() {}}, progress
				}
				return snajpagentGoalDetailsProof{values: values, close: func() {}}, nil
			})
			switch name {
			case "mixed":
				if err != nil || len(values) != len(fields) || fallbackCalls != 1 || directCalls != 9 {
					t.Fatalf("mixed read: values=%d, direct=%d, fallback=%d, err=%v", len(values), directCalls, fallbackCalls, err)
				}
				for i, value := range values {
					if (value == nil) != (i == 5) || value != nil && *value != text {
						t.Fatalf("invalid value %d", i)
					}
				}
			case "typed conflict", "unqualified refusal":
				expected := error(backend.ErrGoalStale)
				if name == "unqualified refusal" {
					expected = backend.ErrGoalUnavailable
				}
				if err != expected || values != nil || fallbackCalls != 0 || directCalls != 2 {
					t.Fatalf("unexpected fallback on non-SV/1 unavailable: %v, %d/%d", err, directCalls, fallbackCalls)
				}
			case "progress":
				if err != progress || values != nil || proof.close == nil || fallbackCalls != 1 || directCalls != 6 {
					t.Fatalf("progress lost proof or exposed fields: %v, %d/%d", err, directCalls, fallbackCalls)
				}
			default:
				expected := error(backend.ErrGoalUnavailable)
				if name == "changed direct" {
					expected = backend.ErrGoalStale
				}
				if err != expected || values != nil || proof.close == nil || fallbackCalls != 1 {
					t.Fatalf("invalid fallback published: %v, %d", err, fallbackCalls)
				}
			}
		})
	}
}

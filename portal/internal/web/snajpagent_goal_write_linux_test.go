package web

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentGoalEditUsesCompleteObjectiveProof(t *testing.T) {
	const revision = 7
	const edited = "Edited objective reviewed by the operator"
	goal := strings.Repeat("1", 32)
	policy := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Generation: 1, Enabled: true}
	for _, tc := range []struct {
		name                 string
		incomplete           bool
		withdraw             int
		revokeWriteOnRelease bool
	}{
		{name: "complete proof released before issue"},
		{name: "incomplete proof holds before reserve", incomplete: true},
		{name: "proof withdrawn before reserve", withdraw: 1},
		{name: "proof withdrawn after bind", withdraw: 2},
		{name: "write revoked when releasing proof", revokeWriteOnRelease: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := snajpagentGoalFixture()
			d.managed = true
			var releases atomic.Int32
			d.write = func(ctx context.Context, _ backend.Identity, _ sessionview.State, _ backend.GoalAction) error {
				if tc.revokeWriteOnRelease && releases.Load() != 0 {
					return backend.ErrGoalUnavailable
				}
				return ctx.Err()
			}
			var reads, checks, publications int
			d.publish = func(ctx context.Context, _ backend.Identity) error {
				publications++
				return ctx.Err()
			}
			scope := d.observationAt(revision, policy)
			d.fallback = func(_ context.Context, read snajpagentGoalRead, row sessionview.GoalRow,
				field backend.GoalDirectoryField, reader string,
			) (snajpagentGoalFieldProof, error) {
				reads++
				if read.scope != scope || read.native.Owner != d.owner || read.native.GoalSetRevision != revision ||
					row.ID != goal || row.Revision != 2 || row.Status != sessionview.GoalPaused ||
					field != backend.GoalDirectoryObjective || reader != "" {
					t.Fatal("Edit selected a different objective proof")
				}
				if tc.incomplete {
					return snajpagentGoalFieldProof{}, backend.ErrGoalUnavailable
				}
				original := "Complete retained objective"
				return snajpagentGoalFieldProof{value: &original, close: func() { releases.Add(1) }, check: func(ctx context.Context) error {
					checks++
					if checks == tc.withdraw || releases.Load() != 0 {
						return backend.ErrGoalUnavailable
					}
					return ctx.Err()
				}}, nil
			}
			owner := d.owner
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
					"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
					"features": []string{"observe", "control", "receipts", sessionview.GoalPolicyCapability,
						sessionview.GoalReadCapability, sessionview.GoalMutateCapability},
				}); err != nil {
					return err
				}
				state := snajpagentGoalState(revision, false)
				state["state"].(initialInputFrame)[sessionview.GoalPolicyMarker] = initialInputFrame{
					"phase": "active", "policy_generation": 1, "enabled": true, "selectable": false,
				}
				if err := w.reply(state); err != nil {
					return err
				}
				field := snajpagentGoalWire(owner, "goal_field", revision)
				field["goal_id"], field["field"] = goal, "objective"
				unavailable := snajpagentGoalWire(owner, "goal_field", revision)
				unavailable["status"] = "unavailable"
				if err := w.exchange(field, unavailable); err != nil {
					return err
				}
				page := snajpagentGoalWire(owner, "goal_read", revision)
				page["after"], page["accounting"] = nil, true
				rows := snajpagentGoalWire(owner, "goal_page", revision)
				rows["status"], rows["next"] = "ok", nil
				rows["goals"] = []initialInputFrame{{"id": goal, "status": "paused", "revision": 2,
					"locked": false, "turns": 0, "parent": nil, "replaced_by": nil}}
				if err := w.exchange(page, rows); err != nil || tc.incomplete || tc.withdraw == 1 {
					if err != nil {
						return err
					}
					return w.closed()
				}
				if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 3}); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "commit", "generation": 3}, initialInputFrame{
					"type": "bound", "generation": 3, "unrouted_drafts": false,
				}); err != nil || tc.withdraw == 2 || tc.revokeWriteOnRelease {
					if err != nil {
						return err
					}
					return w.closed()
				}
				request, err := w.read()
				if err != nil {
					return err
				}
				id, _ := request["id"].(string)
				if !snajpagentNativeID.MatchString(id) || request["type"] != "goal_mutate" || request["action"] != "edit" ||
					request["goal_id"] != goal || request["objective"] != edited || releases.Load() != 1 {
					return fmt.Errorf("Edit did not release its scoped objective proof before the native mutation")
				}
				expected := snajpagentGoalWire(owner, "goal_mutate", revision)
				delete(expected, "type")
				expected["goal_id"], expected["action"], expected["policy_generation"] = goal, "edit", 1
				expected["objective_sha256"] = planDigest(edited)
				if err := w.reply(initialInputFrame{"type": "result", "id": id, "operation": "goal_mutate", "status": "committed",
					"expected": expected, "draft_cleared": 0, "event": "goal_reworded", "goal_id": goal, "goal_set_revision": 10,
					"seq": 10, "watermark": initialInputFrame{"seq": 10, "end": 1000, "sha256": strings.Repeat("f", 64)}}); err != nil {
					return err
				}
				return w.closed()
			})
			d.connect = func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
				client, err := sessionview.Dial(ctx, socket, owner)
				return client, func(ctx context.Context) error { return ctx.Err() }, err
			}
			objective := edited
			result, err := d.MutateGoalDirectory(t.Context(), d.identity, backend.GoalDirectoryMutation{
				Action: backend.GoalEdit, Scope: scope, ID: goal, Objective: &objective,
			})
			awaitInitialInputPeer(t, done)
			if reads != 1 || tc.incomplete && releases.Load() != 0 || !tc.incomplete && releases.Load() != 1 {
				t.Fatalf("objective proof lifetime: reads=%d releases=%d", reads, releases.Load())
			}
			if tc.incomplete || tc.withdraw != 0 || tc.revokeWriteOnRelease {
				if err != backend.ErrGoalUnavailable || result.ID != "" || publications != 0 {
					t.Fatalf("unproved edit: result=%+v error=%v publications=%d", result, err, publications)
				}
				return
			}
			if err != nil || result.ID != goal || result.Scope != d.observationAt(10, policy) || checks != 2 || publications != 1 {
				t.Fatalf("proved edit: result=%+v error=%v checks=%d publications=%d", result, err, checks, publications)
			}
		})
	}
}

package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestManagedGoalPolicyCheckpointsFollowNativeHoldAndInstall(t *testing.T) {
	root := t.TempDir()
	store := userstate.GoalPolicyStore{Root: root, Workspace: root}
	scope := userstate.GoalPolicyScope{Workspace: root, Slug: "goals", Root: "original", Thread: "writer"}
	original, err := store.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	features := []string{"observe", "control", "receipts", "goal_read", "goal_mutate", "goal_policy"}
	wirePolicy := func(g uint64, enabled bool, phase string) initialInputFrame {
		return initialInputFrame{"selectable": false, "policy_generation": g, "enabled": enabled, "phase": phase}
	}
	observations := []initialInputFrame{wirePolicy(0, false, "active"), wirePolicy(1, true, "held"),
		wirePolicy(1, true, "installed"), wirePolicy(1, true, "active")}
	clients := 0
	var completion []<-chan error
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		index := clients
		clients++
		if index >= len(observations) {
			return nil, nil, errors.New("unexpected reconnect")
		}
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
			}); err != nil {
				return err
			}
			state := snajpagentGoalState(10, false)
			state["state"].(initialInputFrame)["managed_goal_policy_v1"] = observations[index]
			if err := w.reply(state); err != nil {
				return err
			}
			if index != 0 {
				return w.closed()
			}
			if err := w.exchange(initialInputFrame{"type": "reserve"},
				initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
				return err
			}
			if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7},
				initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": false}); err != nil {
				return err
			}
			for phase, action := range []string{"hold", "install", "activate"} {
				got, err := w.read()
				if err != nil {
					return err
				}
				pref, err := store.Load(scope)
				if err != nil || (phase == 0 && pref != original) ||
					(phase > 0 && (pref.Schema != 1 || !pref.Enabled || pref.Pending != (phase == 1))) {
					return fmt.Errorf("unexpected preference at %s: %+v, %v", action, pref, err)
				}
				id, ok := got["id"].(string)
				generation := float64(0)
				if phase > 0 {
					generation = 1
				}
				if len(got) != 9 || !ok || !snajpagentNativeID.MatchString(id) || got["action"] != action ||
					got["policy_generation"] != generation || got["goal_set_revision"] != float64(10) ||
					got["session"] != owner.SessionID || got["instance"] != owner.InstanceID ||
					got["type"] != "goal_policy" || got["generation"] != float64(7) || got["enabled"] != true {
					return fmt.Errorf("unexpected native phase %s", action)
				}
				delete(got, "generation")
				delete(got, "id")
				delete(got, "type")
				if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "committed",
					"operation": "goal_policy", "expected": got, "draft_cleared": 0, "seq": 0, "event": "",
					"goal_set_revision": 10, "watermark": initialInputFrame{"seq": 12, "end": 1200, "sha256": strings.Repeat("f", 64)},
					"managed_goal_policy_v1": observations[phase+1]}); err != nil {
					return err
				}
			}
			return w.closed()
		})
		completion = append(completion, done)
		client, err := sessionview.Dial(ctx, socket, owner)
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	if err := reconcileSnajpagentGoalPolicy(t.Context(), store, original, true, connect,
		func(ctx context.Context) error { return ctx.Err() }); err != nil {
		t.Fatal(err)
	}
	for _, done := range completion {
		awaitInitialInputPeer(t, done)
	}
	after, err := store.Load(scope)
	if err != nil || clients != 4 || after.Pending || !after.Enabled {
		t.Fatalf("completed preference = %+v after %d connections: %v", after, clients, err)
	}
	if snajpagentGoalEffective(after, false, sessionview.ManagedGoalPolicy{Generation: 1, Enabled: true, Phase: sessionview.GoalPolicyInstalled}) {
		t.Fatal("cleared pending preference admitted an unactivated owner")
	}
}

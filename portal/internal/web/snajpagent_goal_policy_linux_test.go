package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentFullLeadGoalPolicyFencesPendingWork(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	available := func(ctx context.Context) error { return ctx.Err() }
	s.config.SnajpagentNew = &SnajpagentNewServices{
		ManagedSessionV1: true, GatewayTurns: GatewayTurnsWrite,
		CheckNativeTeamGoals: available, CheckGoalPolicy: available,
	}
	receipt := snajpagentCreationReceipt{Workspace: s.config.Workspace,
		Request:    snajpagentNewRequest{Slug: "full-goals", Team: &snajpagentNewTeam{}},
		Snajpagent: snajpagentCreationIdentity{SessionIncarnation: strings.Repeat("a", 64), GoalPolicyV1: true},
	}
	var lead sessionlaunch.LeadCustody
	lead.Owner.SessionID = strings.Repeat("b", 32)
	lead.Spec.Worker.GoalPolicyV1 = true
	active := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive}
	check := func(initial bool, policy sessionview.ManagedGoalPolicy, want error) {
		t.Helper()
		err := s.checkSnajpagentLeadGoalPolicy(t.Context(), receipt, lead, initial, sessionview.State{GoalPolicy: policy})
		if !errors.Is(err, want) {
			t.Fatalf("initial=%t policy=%+v: got %v, want %v", initial, policy, err, want)
		}
	}
	check(false, active, nil)
	check(true, active, sessionlaunch.ErrHeld)
	held := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld}
	check(false, held, sessionlaunch.ErrHeld)

	saved := userstate.GoalPolicy{Schema: 1, Scope: snajpagentGoalPreference(receipt, lead.Owner.SessionID), Enabled: true, Pending: true}
	store := s.snajpagentGoalStore()
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	active.Enabled = true
	check(true, active, sessionlaunch.ErrHeld)
	saved.Pending = false
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}
	check(true, held, sessionlaunch.ErrHeld)
	check(true, active, nil)
	s.config.SnajpagentNew.CheckGoalPolicy = nil
	check(true, active, sessionlaunch.ErrHeld)
	s.config.SnajpagentNew.CheckNativeTeamGoals = nil
	check(false, active, sessionlaunch.ErrHeld)
}

func TestManagedGoalPolicyCheckpointsFollowNativeHoldAndInstall(t *testing.T) {
	testSnajpagentGoalPolicyActivation(t, false, true, false)
}

func TestSnajpagentWholeForkGoalPolicyBeforeRoom(t *testing.T) {
	t.Run("default off", func(t *testing.T) { testSnajpagentGoalPolicyActivation(t, true, false, false) })
	t.Run("explicitly enabled", func(t *testing.T) { testSnajpagentGoalPolicyActivation(t, true, true, false) })
	t.Run("active import held", func(t *testing.T) { testSnajpagentGoalPolicyActivation(t, true, false, true) })
}

func testSnajpagentGoalPolicyActivation(t *testing.T, fork, enabled, activeImport bool) {
	t.Helper()
	root := t.TempDir()
	store := userstate.GoalPolicyStore{Root: root, Workspace: root}
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	receipt := snajpagentCreationReceipt{Workspace: root, Request: snajpagentNewRequest{
		Slug: "destination", AutomaticGoal: enabled, Team: &snajpagentNewTeam{},
	}, Snajpagent: snajpagentCreationIdentity{SessionIncarnation: strings.Repeat("c", 64), GoalPolicyV1: true}}
	scope := snajpagentGoalPreference(receipt, owner.SessionID)
	original, err := store.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	features := []string{"observe", "control", "receipts", "goal_read", "goal_mutate", "goal_policy"}
	wirePolicy := func(g uint64, enabled bool, phase string) initialInputFrame {
		return initialInputFrame{"selectable": false, "policy_generation": g, "enabled": enabled, "phase": phase}
	}
	initial := wirePolicy(0, false, "active")
	if fork {
		initial = wirePolicy(0, false, "held")
	}
	observations := []initialInputFrame{initial, wirePolicy(1, enabled, "held"),
		wirePolicy(1, enabled, "installed"), wirePolicy(1, enabled, "active")}
	controlIndex := 0
	if fork {
		// First read the inert import. A repeat after the same child has
		// activated only observes the existing policy.
		observations = append([]initialInputFrame{initial}, observations...)
		observations = append(observations, observations[len(observations)-1])
		controlIndex = 1
	}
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
			if activeImport {
				state["state"].(initialInputFrame)["active_goal_count"] = 1
			}
			if err := w.reply(state); err != nil {
				return err
			}
			if index != controlIndex {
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
					(phase > 0 && (pref.Schema != 1 || pref.Enabled != enabled || pref.Pending != (phase == 1))) {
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
					got["type"] != "goal_policy" || got["generation"] != float64(7) || got["enabled"] != enabled {
					return fmt.Errorf("unexpected native phase %s", action)
				}
				delete(got, "generation")
				delete(got, "id")
				delete(got, "type")
				if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "committed",
					"operation": "goal_policy", "expected": got, "draft_cleared": 0, "seq": 0, "event": "",
					"goal_set_revision": 10, "watermark": initialInputFrame{"seq": 12, "end": 1200, "sha256": strings.Repeat("f", 64)},
					"managed_goal_policy_v1": observations[controlIndex+phase+1]}); err != nil {
					return err
				}
			}
			return w.closed()
		})
		completion = append(completion, done)
		client, err := sessionview.Dial(ctx, socket, owner)
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	gate := func(ctx context.Context) error { return ctx.Err() }
	s := &Server{config: Config{Workspace: root, UserStateRoot: root, SnajpagentNew: &SnajpagentNewServices{
		ManagedSessionV1: true, GatewayTurns: GatewayTurnsWrite, CheckGoalPolicy: gate, CheckNativeTeamGoals: gate,
	}}}
	if fork {
		err = s.applySnajpagentWholeForkGoalPolicy(t.Context(), receipt, owner, nil, connect, connect, gate)
		if activeImport {
			awaitInitialInputPeer(t, completion[0])
			if after, readErr := store.Load(scope); !errors.Is(err, sessionlaunch.ErrHeld) || readErr != nil || after != original || clients != 1 {
				t.Fatalf("active import advanced policy: connections=%d, error=%v, read=%v", clients, err, readErr)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := s.applySnajpagentWholeForkGoalPolicy(t.Context(), receipt, owner, nil, connect, connect, gate); err != nil {
			t.Fatal("proved child retry", err)
		}
		var lead sessionlaunch.LeadCustody
		lead.Owner.SessionID = owner.SessionID
		lead.Spec.Worker.GoalPolicyV1 = true
		state := sessionview.State{GoalPolicy: sessionview.ManagedGoalPolicy{Generation: 1, Enabled: enabled, Phase: sessionview.GoalPolicyActive}}
		if err := s.checkSnajpagentLeadGoalPolicy(t.Context(), receipt, lead, receipt.Request.AutomaticGoal, state); err != nil {
			t.Fatal("Room rejected effective child policy", err)
		}
	} else if err := reconcileSnajpagentGoalPolicy(t.Context(), store, original, enabled, connect, connect, false, false, gate); err != nil {
		t.Fatal(err)
	}
	for _, done := range completion {
		awaitInitialInputPeer(t, done)
	}
	after, err := store.Load(scope)
	if err != nil || clients != len(observations) || after.Pending || after.Enabled != enabled {
		t.Fatalf("completed preference = %+v after %d connections: %v", after, clients, err)
	}
	if snajpagentGoalEffective(after, false, sessionview.ManagedGoalPolicy{Generation: 1, Enabled: enabled, Phase: sessionview.GoalPolicyInstalled}) {
		t.Fatal("cleared pending preference admitted an unactivated owner")
	}
}

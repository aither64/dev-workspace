package sessionview

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func managedGoalState(policy ManagedGoalPolicy) wireObject {
	reply := goalState(25, 10, 0, nil)
	reply["state"].(wireObject)[GoalPolicyMarker] = wireObject{
		"selectable": policy.Selectable, "policy_generation": policy.Generation,
		"enabled": policy.Enabled, "phase": policy.Phase,
	}
	return reply
}

func TestManagedGoalPolicyChangesAtSameWatermark(t *testing.T) {
	active := ManagedGoalPolicy{Phase: GoalPolicyActive}
	held := ManagedGoalPolicy{Generation: 1, Enabled: true, Phase: GoalPolicyHeld}
	installed, effective := held, held
	installed.Phase, effective.Phase = GoalPolicyInstalled, GoalPolicyActive
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability, GoalMutateCapability, GoalPolicyCapability)
		for _, policy := range []ManagedGoalPolicy{active, held, installed, effective, held} {
			o.reply(managedGoalState(policy))
		}
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	for _, policy := range []ManagedGoalPolicy{active, held, installed, effective} {
		state, err := client.NextState(t.Context())
		if err != nil || state.Sequence != 25 || state.GoalPolicy != policy {
			t.Fatalf("same-watermark policy = %+v, %v", state.GoalPolicy, err)
		}
	}
	if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatalf("same-generation regression = %v", err)
	}
}

func TestManagedGoalMutationRetainsExactResult(t *testing.T) {
	const objective = "new wording 🌲\nexact"
	g := GoalRequest{Owner: testIdentity, RequestID: testRequest, GoalSetRevision: 10,
		PolicyGeneration: 3, Action: GoalEdit, GoalID: testQueue, Objective: objective,
		Budget: GoalBudget{Present: true, Unlimited: true}}
	scope := wireObject{"session": testSession, "instance": testInstance, "goal_set_revision": 10,
		"policy_generation": 3, "action": "edit", "goal_id": testQueue, "token_budget": nil}
	scope["objective_sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(objective)))
	reply := func(status ReceiptStatus) wireObject {
		return wireObject{"type": "result", "id": testRequest, "status": status, "operation": "goal_mutate", "expected": scope}
	}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability, GoalMutateCapability, GoalPolicyCapability, "control", "receipts")
		o.bind()
		o.want(wireObject{"type": "goal_mutate", "id": testRequest, "generation": 7,
			"session": testSession, "instance": testInstance, "goal_set_revision": 10,
			"policy_generation": 3, "action": "edit", "goal_id": testQueue,
			"token_budget": nil, "objective": objective})
		o.reply(reply(Pending))
		got := reply(Committed)
		got["draft_cleared"], got["seq"], got["event"] = 0, 27, "goal_reworded"
		got["goal_id"], got["goal_set_revision"] = testQueue, 27
		got["watermark"] = wireObject{"seq": 27, "end": 5700, "sha256": strings.Repeat("b", 64)}
		o.reply(got)
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := client.ApplyGoal(t.Context(), controller, g)
	if err != nil || accepted.Status != Pending || !accepted.Scoped {
		t.Fatalf("admission = %+v, %v", accepted, err)
	}
	if _, err := client.AwaitReceipt(t.Context(), g.RequestID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ordinary await consumed a typed goal receipt: %v", err)
	}
	changed := g
	changed.Objective += " "
	if _, err := client.AwaitGoalReceipt(t.Context(), changed); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("changed await = %v", err)
	}
	got, err := client.AwaitGoalReceipt(t.Context(), g)
	if err != nil || got.Status != Committed || got.GoalID != testQueue ||
		got.GoalSetRevision != 27 || got.Watermark.Sequence != 27 {
		t.Fatalf("mutation = %+v, %v", got, err)
	}
}

func TestManagedGoalAccountingDoesNotBecomeLegacyBudget(t *testing.T) {
	policy := ManagedGoalPolicy{Generation: 1, Phase: GoalPolicyActive}
	scope := GoalReadScope{Owner: testIdentity, GoalSetRevision: 10, Policy: policy}
	row := goalWireRow(testQueue, GoalBudgetLimited)
	row["token_budget"], row["tokens_used"], row["active_ms"] = 400, nil, 12
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability, GoalMutateCapability, GoalPolicyCapability)
		o.reply(managedGoalState(policy))
		request := goalReadRequest(scope, nil)
		request["accounting"] = true
		o.want(request)
		o.reply(goalPageReply(scope, []wireObject{row, goalWireRow(testRequest, GoalPaused)}, nil))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	page, err := client.ReadGoalAccountingPage(t.Context(), scope, nil)
	if err != nil || len(page.Goals) != 2 || page.Goals[0].Accounting == nil ||
		*page.Goals[0].Accounting.TokenBudget != 400 || page.Goals[0].Accounting.TokensUsed != nil ||
		*page.Goals[0].Accounting.ActiveMS != 12 || page.Goals[1].Accounting != nil {
		t.Fatalf("accounting page = %+v, %v", page, err)
	}
}

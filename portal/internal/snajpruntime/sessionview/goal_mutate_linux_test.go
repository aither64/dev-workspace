package sessionview

import (
	"crypto/sha256"
	"encoding/json"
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

func TestManagedGoalPolicySelectionModeIsIndependentOfVerb(t *testing.T) {
	const seq = 25
	revision := strings.Repeat("a", 64)
	for _, test := range []struct {
		name                               string
		selectable, capability, offer, bad bool
	}{
		{name: "fixed without verb"},
		{name: "fixed with verb", capability: true},
		{name: "selectable with verb", selectable: true, capability: true, offer: true},
		{name: "selectable without verb", selectable: true, bad: true},
		{name: "fixed with guarded offer", capability: true, offer: true, bad: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			features := []string{GoalReadCapability, GoalMutateCapability, GoalPolicyCapability}
			if test.capability {
				features = append(features, SelectPrimaryCapability)
			}
			policy := ManagedGoalPolicy{Selectable: test.selectable, Phase: GoalPolicyActive}
			state := managedGoalState(policy)
			inner := state["state"].(wireObject)
			if test.capability {
				inner["settings_revision"] = revision
			}
			if test.offer {
				inner["protected_direct_revision"] = revision
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(features...)
				o.reply(state)
				if !test.bad && test.capability {
					// The same verb cannot change the actual owner mode.
					inner[GoalPolicyMarker] = wireObject{
						"selectable": !policy.Selectable, "policy_generation": 1,
						"enabled": false, "phase": GoalPolicyHeld,
					}
					delete(inner, "protected_direct_revision")
					o.reply(state)
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			got, err := client.NextState(t.Context())
			if test.bad {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("crossed selection evidence returned %v", err)
				}
				return
			}
			if err != nil || got.GoalPolicy != policy || got.Sequence != seq ||
				(got.SettingsRevision == revision) != test.capability ||
				(got.ProtectedDirectRevision == revision) != test.offer {
				t.Fatalf("state settings/policy = %+v, %v", got, err)
			}
			if test.capability {
				if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
					t.Fatalf("changed owner mode returned %v", err)
				}
			}
		})
	}
}

func TestManagedGoalPolicyReceiptMatchesObservedSelectionMode(t *testing.T) {
	request := GoalRequest{Owner: testIdentity, RequestID: testRequest, GoalSetRevision: 10,
		PolicyGeneration: 1, Action: GoalHoldPolicy, Enabled: true}
	for _, test := range []struct {
		name                                       string
		known, observed, receipt, capability, good bool
	}{
		{name: "fixed with verb", known: true, capability: true, good: true},
		{name: "fixed without verb", known: true, good: true},
		{name: "selectable with verb", known: true, observed: true, receipt: true, capability: true, good: true},
		{name: "fixed before state", capability: true, good: true},
		{name: "selectable before state", receipt: true, capability: true, good: true},
		{name: "selectable without verb", receipt: true},
		{name: "selectable receipt on fixed owner", known: true, receipt: true, capability: true},
		{name: "fixed receipt on selectable owner", known: true, observed: true, capability: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy := ManagedGoalPolicy{Selectable: test.receipt, Generation: 2, Enabled: true, Phase: GoalPolicyHeld}
			raw, err := json.Marshal(wireObject{
				"type": "result", "id": testRequest, "status": Committed, "operation": GoalPolicyCapability,
				"expected": request.fields(true), "draft_cleared": 0, "seq": 0, "event": "", "goal_set_revision": 10,
				"watermark": wireObject{"seq": 25, "end": 5000, "sha256": strings.Repeat("b", 64)},
				GoalPolicyMarker: wireObject{"selectable": policy.Selectable, "policy_generation": policy.Generation,
					"enabled": policy.Enabled, "phase": policy.Phase},
			})
			if err != nil {
				t.Fatal(err)
			}
			reply, err := decodeObject(raw)
			if err != nil {
				t.Fatal(err)
			}
			client := Client{features: map[string]bool{SelectPrimaryCapability: test.capability}}
			if test.known {
				client.state.GoalPolicy = ManagedGoalPolicy{Selectable: test.observed, Generation: 3, Phase: GoalPolicyActive}
			}
			got, err := client.decodeGoalReceipt(reply, request, true)
			if test.good {
				if err != nil || got.Status != Committed || !got.Scoped || got.Policy != policy {
					t.Fatalf("policy receipt = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrProtocol) {
				t.Fatalf("crossed policy receipt returned %v", err)
			}
		})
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

func TestUpdateGoalResumeRequiresCapabilityAndExactReceiptWatermark(t *testing.T) {
	request := GoalRequest{Owner: testIdentity, RequestID: testRequest, GoalSetRevision: 10,
		PolicyGeneration: 3, Action: GoalResume, GoalID: testQueue,
		UpdateWatermark: DirectWatermark{Sequence: 14, End: 2700, SHA256: strings.Repeat("a", 64)}}
	for _, tc := range []struct {
		name      string
		watermark any
		sequence  uint64
		want      error
	}{
		{name: "exact result and subsequent checkpoint", watermark: request.UpdateWatermark, sequence: 15},
		{name: "result crossed head", watermark: request.UpdateWatermark, sequence: 16, want: ErrProtocol},
		{name: "crossed seq", watermark: wireObject{"seq": 15, "end": 2700, "sha256": request.UpdateWatermark.SHA256}, sequence: 15, want: ErrProtocol},
		{name: "crossed end", watermark: wireObject{"seq": 14, "end": 2701, "sha256": request.UpdateWatermark.SHA256}, sequence: 15, want: ErrProtocol},
		{name: "crossed digest", watermark: wireObject{"seq": 14, "end": 2700, "sha256": strings.Repeat("b", 64)}, sequence: 15, want: ErrProtocol},
		{name: "extra field", watermark: wireObject{"seq": 14, "end": 2700, "sha256": request.UpdateWatermark.SHA256, "extra": true}, sequence: 15, want: ErrProtocol},
		{name: "missing watermark", sequence: 15, want: ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(GoalReadCapability, GoalMutateCapability, GoalPolicyCapability, UpdateGoalResumeCapability, "control")
				o.bind()
				scope := wireObject{"session": testSession, "instance": testInstance, "goal_set_revision": 10,
					"policy_generation": 3, "action": "resume", "goal_id": testQueue, "update_watermark": request.UpdateWatermark}
				scope["type"], scope["id"], scope["generation"] = "goal_mutate", testRequest, 7
				o.want(scope)
				delete(scope, "type")
				delete(scope, "id")
				delete(scope, "generation")
				if tc.watermark == nil {
					delete(scope, "update_watermark")
				} else {
					scope["update_watermark"] = tc.watermark
				}
				o.reply(wireObject{"type": "result", "id": testRequest, "status": Committed, "operation": "goal_mutate", "expected": scope,
					"draft_cleared": 0, "seq": tc.sequence, "event": "goal_resumed", "goal_id": testQueue,
					"goal_set_revision": tc.sequence, "watermark": wireObject{"seq": 16, "end": 3000, "sha256": strings.Repeat("e", 64)}})
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			controller, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := client.ApplyGoal(t.Context(), controller, request)
			if !errors.Is(err, tc.want) || tc.want == nil && (!receipt.Scoped || receipt.Sequence != tc.sequence || receipt.Watermark.Sequence != 16) {
				t.Fatalf("receipt = %+v, %v; want %v", receipt, err, tc.want)
			}
		})
	}
	t.Run("older peer receives only ordinary Resume", func(t *testing.T) {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello(GoalReadCapability, GoalMutateCapability, GoalPolicyCapability, "control")
			o.bind()
			scope := wireObject{"session": testSession, "instance": testInstance, "goal_set_revision": 10,
				"policy_generation": 3, "action": "resume", "goal_id": testQueue}
			scope["type"], scope["id"], scope["generation"] = "goal_mutate", testRequest, 7
			o.want(scope)
			delete(scope, "type")
			delete(scope, "id")
			delete(scope, "generation")
			o.reply(wireObject{"type": "result", "id": testRequest, "status": Committed, "operation": "goal_mutate", "expected": scope,
				"draft_cleared": 0, "seq": 16, "event": "goal_resumed", "goal_id": testQueue,
				"goal_set_revision": 16, "watermark": wireObject{"seq": 16, "end": 3000, "sha256": strings.Repeat("e", 64)}})
			o.wantClose()
		})
		client := dialTestOwner(t, socket)
		controller, err := client.AcquireController(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.ApplyGoal(t.Context(), controller, request); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("guarded request on older peer = %v", err)
		}
		ordinary := request
		ordinary.UpdateWatermark = DirectWatermark{}
		if receipt, err := client.ApplyGoal(t.Context(), controller, ordinary); err != nil || receipt.Status != Committed {
			t.Fatalf("ordinary Resume = %+v, %v", receipt, err)
		}
	})
}

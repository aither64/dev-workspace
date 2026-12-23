package sessionview

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

var pauseTarget = GoalPauseRequest{Owner: testIdentity, RequestID: testRequest, TurnID: testTurn, GoalSetRevision: 25}

func goalState(seq, revision, count int, turn any) wireObject {
	value := nativeState(seq, seq*200, strings.Repeat("a", 64), turn != nil)
	fields := value["state"].(wireObject)
	fields["active_turn_id"], fields["goal_set_revision"], fields["active_goal_count"] = turn, revision, count
	return value
}

func pauseExpected(target GoalPauseRequest) wireObject {
	expected := wireObject{"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"turn_id": nil, "goal_set_revision": target.GoalSetRevision}
	if target.TurnID != "" {
		expected["turn_id"] = target.TurnID
	}
	return expected
}

func pauseWireRequest(target GoalPauseRequest) wireObject {
	value := pauseExpected(target)
	value["type"], value["id"], value["generation"] = GoalPauseCapability, target.RequestID, 7
	return value
}

func pauseResult(target GoalPauseRequest, status ReceiptStatus) wireObject {
	value := result(target.RequestID, status)
	value["operation"], value["expected"] = GoalPauseCapability, pauseExpected(target)
	return value
}

func pausePrefix(target GoalPauseRequest, status ReceiptStatus, count, seq int) wireObject {
	value := pauseResult(target, status)
	value["draft_cleared"], value["paused_count"] = 0, count
	value["watermark"] = wireObject{"seq": seq, "end": 15000, "sha256": strings.Repeat("b", 64)}
	return value
}

func pauseComplete(target GoalPauseRequest, status ReceiptStatus, count, seq, revision int) wireObject {
	value := pausePrefix(target, status, count, seq)
	value["active_goal_count"], value["goal_set_revision"] = 0, revision
	return value
}

func TestPauseStateCapabilityAndPassiveProgress(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalPauseCapability)
		o.reply(goalState(25, 25, 2, testTurn))
		o.reply(goalState(26, 25, 2, testTurn))
		o.reply(goalState(29, 28, 0, nil))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	for _, want := range []ActiveGoals{
		{Owner: testIdentity, TurnID: testTurn, GoalSetRevision: 25, ActiveGoalCount: 2},
		{Owner: testIdentity, TurnID: testTurn, GoalSetRevision: 25, ActiveGoalCount: 2},
		{Owner: testIdentity, GoalSetRevision: 28},
	} {
		got, err := client.NextState(t.Context())
		if err != nil || got.ActiveGoals != want {
			t.Fatalf("goal observation = %+v, %v", got, err)
		}
	}
}

func TestPauseStateRequiresExactTypedFields(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(wireObject)
	}{
		{"missing idle", func(m wireObject) { delete(m, "active_turn_id") }},
		{"missing count", func(m wireObject) { delete(m, "active_goal_count") }},
		{"null revision", func(m wireObject) { m["goal_set_revision"] = nil }},
		{"future revision", func(m wireObject) { m["goal_set_revision"] = 28 }},
		{"regressed revision", func(m wireObject) { m["goal_set_revision"] = 24 }},
		{"changed count without revision", func(m wireObject) { m["active_goal_count"] = 1 }},
		{"negative count", func(m wireObject) { m["active_goal_count"] = -1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(GoalPauseCapability)
				o.reply(goalState(25, 25, 2, testTurn))
				next := goalState(27, 25, 2, nil)
				test.change(next["state"].(wireObject))
				o.reply(next)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if _, err := client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("invalid goal state: %v", err)
			}
		})
	}
}

func TestPauseUnsupportedOwnerRetainsLegacyOperations(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "receipts", "submit")
		// Unadvertised fields cannot authorize a goal operation.
		o.reply(goalState(25, 25, 2, testTurn))
		o.bind()
		o.want(wireObject{"type": "submit", "generation": 7, "id": testRequest, "text": "ordinary"})
		o.reply(terminalResult(testRequest, Committed, 26, "steering_added"))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	state, err := client.NextState(t.Context())
	if err != nil || state.ActiveGoals != (ActiveGoals{}) || state.ActiveTurnID != testTurn {
		t.Fatalf("legacy observation = %+v, %v", state, err)
	}
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PauseActiveGoals(t.Context(), controller, pauseTarget); err != ErrUnsupported {
		t.Fatalf("unsupported dispatch: %v", err)
	}
	if got, err := client.LookupGoalPauseReceipt(t.Context(), pauseTarget); err != ErrUnsupported || got.Status != Unknown {
		t.Fatalf("unsupported lookup: %+v, %v", got, err)
	}
	if got, err := client.Submit(t.Context(), controller, testRequest, "ordinary"); err != nil || got.Status != Committed {
		t.Fatalf("legacy submission: %+v, %v", got, err)
	}
}

func TestPauseExactDispatchAndAwait(t *testing.T) {
	idle := pauseTarget
	idle.RequestID, idle.TurnID, idle.GoalSetRevision = testQueue, "", 28
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalPauseCapability, "control", "cancel_turn", "receipts")
		o.bind()
		o.want(pauseWireRequest(pauseTarget))
		o.reply(pauseResult(pauseTarget, Pending))
		// A state read can consume and retain the terminal result.
		o.reply(pauseComplete(pauseTarget, Committed, 2, 29, 28))
		o.reply(goalState(29, 28, 0, nil))
		o.want(pauseWireRequest(idle))
		o.reply(pauseComplete(idle, Noop, 0, 29, 28))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stale := controller
	stale.Generation--
	if _, err := client.PauseActiveGoals(t.Context(), stale, pauseTarget); err != ErrStaleController {
		t.Fatalf("stale controller: %v", err)
	}
	foreign := controller
	foreign.client = nil
	if _, err := client.PauseActiveGoals(t.Context(), foreign, pauseTarget); err != ErrStaleController {
		t.Fatalf("foreign controller: %v", err)
	}
	changed := pauseTarget
	changed.GoalSetRevision = uint64(math.MaxInt64) + 1
	if _, err := client.PauseActiveGoals(t.Context(), controller, changed); err != ErrInvalidInput {
		t.Fatalf("out-of-range revision: %v", err)
	}
	if got, err := client.PauseActiveGoals(t.Context(), controller, pauseTarget); err != nil || got.Status != Pending {
		t.Fatalf("pending: %+v, %v", got, err)
	}
	if _, err := client.CancelTurn(t.Context(), controller, exactTarget); err != ErrPendingReceipt {
		t.Fatalf("exact cancel while pause pending: %v", err)
	}
	if _, err := client.AwaitReceipt(t.Context(), pauseTarget.RequestID); err != ErrInvalidInput {
		t.Fatalf("legacy waiter consumed goal receipt: %v", err)
	}
	changed.GoalSetRevision = pauseTarget.GoalSetRevision - 1
	if _, err := client.AwaitGoalPauseReceipt(t.Context(), changed); err != ErrInvalidInput {
		t.Fatalf("changed expectation consumed goal receipt: %v", err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.ActiveGoals.GoalSetRevision != 28 {
		t.Fatalf("interleaved state: %+v, %v", state, err)
	}
	want := GoalPauseReceipt{Request: pauseTarget, Status: Committed, PausedCount: 2, GoalSetRevision: 28,
		Watermark: GoalPauseWatermark{Sequence: 29, End: 15000, SHA256: strings.Repeat("b", 64)}}
	if got, err := client.AwaitGoalPauseReceipt(t.Context(), pauseTarget); err != nil || got != want {
		t.Fatalf("committed receipt: %+v, %v", got, err)
	}
	if got, err := client.PauseActiveGoals(t.Context(), controller, idle); err != nil ||
		got.Status != Noop || got.Request != idle || got.GoalSetRevision != idle.GoalSetRevision {
		t.Fatalf("idle no-op: %+v, %v", got, err)
	}
}

func TestPausePassiveLookupValidatesExactReceiptShapes(t *testing.T) {
	for _, test := range []struct {
		name   string
		status ReceiptStatus
		seq    int
		count  int
		change func(wireObject) wireObject
		valid  bool
	}{
		{name: "verified partial", status: Partial, seq: 28, count: 1, valid: true, change: func(m wireObject) wireObject {
			m["detail"] = "originating controller detached"
			return m
		}},
		{name: "uncertain verified prefix", status: Unknown, seq: 28, count: 1, valid: true, change: func(m wireObject) wireObject {
			m["detail"] = "native write not durably acknowledged"
			return m
		}},
		{name: "uncertain zero prefix", status: Unknown, seq: 27, valid: true},
		{name: "structured refusal", status: Rejected, seq: 27, valid: true},
		{name: "lookup miss", status: Unknown, valid: true, change: func(wireObject) wireObject {
			return result(testRequest, Unknown)
		}},
		{name: "pending", status: Pending, valid: true, change: func(wireObject) wireObject {
			return pauseResult(pauseTarget, Pending)
		}},
		{name: "retained refusal", status: Rejected, valid: true, change: func(wireObject) wireObject {
			value := pauseResult(pauseTarget, Rejected)
			value["seq"], value["event"], value["draft_cleared"] = 0, "stale goal pause observation", 0
			return value
		}},
		{name: "retained unknown", status: Unknown, valid: true, change: func(wireObject) wireObject {
			value := pauseResult(pauseTarget, Unknown)
			value["seq"], value["event"], value["draft_cleared"] = 0, "cannot retain goal pause result", 0
			return value
		}},
		{name: "foreign witness", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["expected"].(wireObject)["instance"] = testSession
			return m
		}},
		{name: "stale witness revision", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["expected"].(wireObject)["goal_set_revision"] = 24
			return m
		}},
		{name: "idle witness for active turn", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["expected"].(wireObject)["turn_id"] = nil
			return m
		}},
		{name: "legacy receipt for same ID", change: func(wireObject) wireObject {
			return terminalResult(testRequest, Committed, 28, "steering_added")
		}},
		{name: "wrong request ID", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["id"] = testQueue
			return m
		}},
		{name: "wrong operation", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["operation"] = string(TurnCancel)
			return m
		}},
		{name: "partial without prefix", status: Partial, seq: 28},
		{name: "refusal claims pause", status: Rejected, seq: 28, count: 1},
		{name: "prefix exceeds possible sequence", status: Partial, seq: 26, count: 2},
		{name: "partial claims settled state", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["active_goal_count"], m["goal_set_revision"] = 0, 28
			return m
		}},
		{name: "commit without paused goals", change: func(wireObject) wireObject {
			return pauseComplete(pauseTarget, Committed, 0, 28, 28)
		}},
		{name: "no-op changes goal revision", change: func(wireObject) wireObject {
			return pauseComplete(pauseTarget, Noop, 0, 28, 28)
		}},
		{name: "invalid bound digest", status: Unknown, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["watermark"].(wireObject)["sha256"] = "invalid"
			return m
		}},
		{name: "goal pause claims draft change", status: Partial, seq: 28, count: 1, change: func(m wireObject) wireObject {
			m["draft_cleared"] = 1
			return m
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(GoalPauseCapability, "receipts")
				o.want(wireObject{"type": "receipt", "id": testRequest})
				value := pausePrefix(pauseTarget, test.status, test.count, test.seq)
				if test.change != nil {
					value = test.change(value)
				}
				o.reply(value)
				o.wantClose()
			})
			got, err := dialTestOwner(t, socket).LookupGoalPauseReceipt(t.Context(), pauseTarget)
			if !test.valid {
				want := GoalPauseReceipt{Request: pauseTarget, Status: Unknown}
				if !errors.Is(err, ErrProtocol) || got != want {
					t.Fatalf("invalid pause receipt: %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Request != pauseTarget || got.Status != test.status ||
				got.Watermark.Sequence != uint64(test.seq) || got.PausedCount != uint64(test.count) {
				t.Fatalf("lookup receipt: %+v, %v", got, err)
			}
		})
	}
}

func TestPauseLostReplyAndReplacementSendNothing(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalPauseCapability, "control", "receipts")
		o.bind()
		o.want(pauseWireRequest(pauseTarget))
		o.reply(pauseResult(pauseTarget, Pending))
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.PauseActiveGoals(t.Context(), controller, pauseTarget); err != nil || got.Status != Pending {
		t.Fatalf("pending before loss: %+v, %v", got, err)
	}
	if got, err := client.AwaitGoalPauseReceipt(t.Context(), pauseTarget); !errors.Is(err, io.EOF) || got.Status != Unknown {
		t.Fatalf("await after loss: %+v, %v", got, err)
	}

	socket = startOwner(t, func(o ownerFixture) {
		o.hello(GoalPauseCapability, "receipts")
		o.reply(goalState(32, 30, 0, nil))
		o.want(wireObject{"type": "receipt", "id": testRequest})
		o.reply(pauseComplete(pauseTarget, Committed, 2, 29, 28))
		o.wantClose()
	})
	observer := dialTestOwner(t, socket)
	if got, err := observer.LookupGoalPauseReceipt(t.Context(), pauseTarget); err != nil ||
		got.Status != Committed || got.GoalSetRevision != 28 || got.Watermark.Sequence != 29 {
		t.Fatalf("original witness after later state: %+v, %v", got, err)
	}

	successor := Identity{SessionID: testSession, InstanceID: testSession}
	socket = startOwner(t, func(o ownerFixture) {
		o.want(wireObject{"type": "hello", "version": 1})
		o.reply(wireObject{"type": "capabilities", "version": 1, "session": successor.SessionID,
			"instance": successor.InstanceID, "features": []string{"observe", "receipts", GoalPauseCapability}})
		o.wantClose()
	})
	client, err = Dial(t.Context(), socket, successor)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if got, err := client.LookupGoalPauseReceipt(t.Context(), pauseTarget); err != ErrIdentity || got.Status != Unknown {
		t.Fatalf("lookup with successor: %+v, %v", got, err)
	}
	if got, err := client.PauseActiveGoals(t.Context(), controller, pauseTarget); err != ErrIdentity || got.Status != Unknown {
		t.Fatalf("dispatch with successor: %+v, %v", got, err)
	}
}

func TestPauseLookupCancellationDoesNotRetry(t *testing.T) {
	lookup := make(chan struct{})
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalPauseCapability, "receipts")
		o.want(wireObject{"type": "receipt", "id": testRequest})
		close(lookup)
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-lookup:
			cancel()
		case <-ctx.Done():
		}
	}()
	if got, err := client.LookupGoalPauseReceipt(ctx, pauseTarget); err != context.Canceled || got.Status != Unknown {
		t.Fatalf("lookup cancellation: %+v, %v", got, err)
	}
}

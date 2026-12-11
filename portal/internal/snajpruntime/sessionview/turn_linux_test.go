package sessionview

import (
	"errors"
	"io"
	"strings"
	"testing"
)

const testTurn = "f0123456789abcdef0123456789abcde"

var exactTarget = TurnRequest{Owner: testIdentity, RequestID: testRequest, TurnID: testTurn}

func withTurn(value wireObject, turn any) wireObject {
	value["turn_id"] = turn
	return value
}

func TestActiveTurnStateIsOptionalAndConsistent(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for _, test := range []struct {
		name    string
		present bool
		active  bool
		turn    any
		want    string
		invalid bool
	}{
		{name: "old owner active", active: true},
		{name: "old owner idle"},
		{name: "published active", present: true, active: true, turn: testTurn, want: testTurn},
		{name: "published idle", present: true},
		{name: "active null", present: true, active: true, invalid: true},
		{name: "idle with turn", present: true, turn: testTurn, invalid: true},
		{name: "bad turn", present: true, active: true, turn: "bad", invalid: true},
		{name: "bad type", present: true, active: true, turn: 123, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello()
				state := nativeState(1, 200, hash, test.active)
				if test.present {
					state["state"].(wireObject)["active_turn_id"] = test.turn
				}
				o.reply(state)
				o.wantClose()
			})
			state, err := dialTestOwner(t, socket).NextState(t.Context())
			if test.invalid {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("invalid state returned: %+v, %v", state, err)
				}
				return
			}
			if err != nil || state.Active != test.active || state.ActiveTurnID != test.want {
				t.Fatalf("state = %+v, %v", state, err)
			}
		})
	}
}

func TestExactTurnAdmissionKeepsOperationAndPendingIdentity(t *testing.T) {
	cancel := exactTarget
	cancel.RequestID = testQueue
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "steer", "cancel_turn", "receipts")
		o.bind()
		o.want(withTurn(wireObject{"type": "steer", "generation": 7, "id": testRequest, "text": "//literal correction"}, testTurn))
		o.reply(withTurn(result(testRequest, Pending), testTurn))
		// NextState may consume and retain the terminal result.
		o.reply(withTurn(terminalResult(testRequest, Committed, 12, "steering_added"), testTurn))
		state := nativeState(12, 432, strings.Repeat("a", 64), true)
		state["state"].(wireObject)["active_turn_id"] = testTurn
		o.reply(state)
		o.want(withTurn(wireObject{"type": "cancel_turn", "generation": 7, "id": testQueue}, testTurn))
		o.reply(withTurn(terminalResult(testQueue, Committed, 13, "turn_cancel_requested"), testTurn))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stale := controller
	stale.Generation--
	if _, err := client.Steer(t.Context(), stale, exactTarget, "text"); err != ErrStaleController {
		t.Fatalf("stale controller: %v", err)
	}
	foreign := exactTarget
	foreign.Owner.InstanceID = testSession
	if _, err := client.CancelTurn(t.Context(), controller, foreign); err != ErrIdentity {
		t.Fatalf("replacement owner: %v", err)
	}
	foreign = exactTarget
	foreign.TurnID = strings.ToUpper(testTurn)
	if _, err := client.CancelTurn(t.Context(), controller, foreign); err != ErrInvalidInput {
		t.Fatalf("invalid target turn: %v", err)
	}
	if _, err := client.Steer(t.Context(), controller, exactTarget, "/command"); err != ErrInvalidInput {
		t.Fatalf("slash command admitted as steer: %v", err)
	}
	got, err := client.Steer(t.Context(), controller, exactTarget, "//literal correction")
	if err != nil || got != (TurnReceipt{exactTarget, TurnSteer, Receipt{RequestID: testRequest, Status: Pending}}) {
		t.Fatalf("steer pending: %+v, %v", got, err)
	}
	if _, err := client.CancelTurn(t.Context(), controller, cancel); err != ErrPendingReceipt {
		t.Fatalf("second mutation with pending admission: %v", err)
	}
	if _, err := client.AwaitReceipt(t.Context(), testRequest); err != ErrInvalidInput {
		t.Fatalf("ordinary receipt consumed exact result: %v", err)
	}
	if _, err := client.AwaitTurnReceipt(t.Context(), exactTarget, TurnCancel); err != ErrInvalidInput {
		t.Fatalf("different operation consumed exact result: %v", err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.ActiveTurnID != testTurn {
		t.Fatalf("state while waiting: %+v, %v", state, err)
	}
	got, err = client.AwaitTurnReceipt(t.Context(), exactTarget, TurnSteer)
	if err != nil || got != (TurnReceipt{exactTarget, TurnSteer, Receipt{RequestID: testRequest, Status: Committed, Sequence: 12, Event: "steering_added"}}) {
		t.Fatalf("steer committed: %+v, %v", got, err)
	}
	got, err = client.CancelTurn(t.Context(), controller, cancel)
	if err != nil || got != (TurnReceipt{cancel, TurnCancel, Receipt{RequestID: testQueue, Status: Committed, Sequence: 13, Event: "turn_cancel_requested"}}) {
		t.Fatalf("cancel intent: %+v, %v", got, err)
	}
}

func TestOldOwnerNeverReceivesExactTurnOperations(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "submit", "cancel", "receipts")
		o.bind()
		o.want(wireObject{"type": "submit", "generation": 7, "id": testRequest, "text": "ordinary"})
		o.reply(terminalResult(testRequest, Committed, 4, "input_received"))
		o.want(wireObject{"type": "cancel", "generation": 7})
		o.reply(wireObject{"type": "control", "intent": "cancel"})
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Steer(t.Context(), controller, exactTarget, "text"); err != ErrUnsupported {
		t.Fatalf("old steer: %v", err)
	}
	if _, err := client.CancelTurn(t.Context(), controller, exactTarget); err != ErrUnsupported {
		t.Fatalf("old cancel: %v", err)
	}
	if got, err := client.LookupTurnReceipt(t.Context(), exactTarget, TurnCancel); err != ErrUnsupported || got.Status != Unknown {
		t.Fatalf("old exact lookup: %+v, %v", got, err)
	}
	if got, err := client.Submit(t.Context(), controller, testRequest, "ordinary"); err != nil || got.Status != Committed {
		t.Fatalf("ordinary submit: %+v, %v", got, err)
	}
	if err := client.RequestCancel(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
}

func TestExactTurnCancelRejectsUnboundRepliesAndPreservesUncertainty(t *testing.T) {
	for _, test := range []struct {
		name  string
		value wireObject
		want  ReceiptStatus
		err   error
	}{
		{"stale target", withTurn(terminalResult(testRequest, Rejected, 0, "target turn is no longer active"), testTurn), Rejected, nil},
		{"active goal", withTurn(terminalResult(testRequest, Rejected, 0, "cancellation would pause an active goal"), testTurn), Rejected, nil},
		{"retained unknown", withTurn(terminalResult(testRequest, Unknown, 0, "journal write uncertain"), testTurn), Unknown, nil},
		{"mismatched turn", withTurn(terminalResult(testRequest, Committed, 3, "turn_cancel_requested"), testSession), Unknown, ErrProtocol},
		{"mismatched pending turn", withTurn(result(testRequest, Pending), testSession), Unknown, ErrProtocol},
		{"legacy shape", terminalResult(testRequest, Committed, 3, "turn_cancel_requested"), Unknown, ErrProtocol},
		{"interruption witness", withTurn(terminalResult(testRequest, Committed, 3, "turn_interrupted"), testTurn), Unknown, ErrProtocol},
		{"goal pause witness", withTurn(terminalResult(testRequest, Committed, 3, "goal_paused"), testTurn), Unknown, ErrProtocol},
		{"lost reply", nil, Unknown, io.EOF},
		{"request conflict", wireObject{"type": "error", "id": testRequest, "message": "request ID already used"}, Unknown, ErrRefused},
		{"remote stale controller", wireObject{"type": "error", "id": testRequest, "message": "stale controller generation"}, Unknown, ErrStaleController},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", "cancel_turn")
				o.bind()
				o.want(withTurn(wireObject{"type": "cancel_turn", "generation": 7, "id": testRequest}, testTurn))
				if test.value != nil {
					o.reply(test.value)
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			controller, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.CancelTurn(t.Context(), controller, exactTarget)
			if !errors.Is(err, test.err) || got.Status != test.want || got.Request != exactTarget {
				t.Fatalf("cancel result: %+v, %v", got, err)
			}
			if test.err == ErrStaleController {
				if _, err := client.CancelTurn(t.Context(), controller, exactTarget); err != ErrStaleController {
					t.Fatalf("owner-invalidated controller reused: %v", err)
				}
			}
		})
	}
}

func TestExactTurnLookupIsPassiveAndMatchesOriginalEvent(t *testing.T) {
	for _, test := range []struct {
		name  string
		value wireObject
		want  ReceiptStatus
		err   error
	}{
		{"miss", result(testRequest, Unknown), Unknown, nil},
		{"retained unknown", withTurn(terminalResult(testRequest, Unknown, 0, "write uncertain"), testTurn), Unknown, nil},
		{"retained pending", withTurn(result(testRequest, Pending), testTurn), Pending, nil},
		{"retained committed", withTurn(terminalResult(testRequest, Committed, 13, "steering_added"), testTurn), Committed, nil},
		{"retained refusal", withTurn(terminalResult(testRequest, Rejected, 0, "stale turn"), testTurn), Rejected, nil},
		{"wrong event", withTurn(terminalResult(testRequest, Committed, 13, "turn_cancel_requested"), testTurn), Unknown, ErrProtocol},
		{"wrong turn", withTurn(terminalResult(testRequest, Committed, 13, "steering_added"), testSession), Unknown, ErrProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("steer", "receipts")
				o.want(wireObject{"type": "receipt", "id": testRequest})
				o.reply(test.value)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			old := exactTarget
			old.Owner.InstanceID = testSession
			if got, err := client.LookupTurnReceipt(t.Context(), old, TurnSteer); err != ErrIdentity || got.Status != Unknown {
				t.Fatalf("lookup switched owners: %+v, %v", got, err)
			}
			got, err := client.LookupTurnReceipt(t.Context(), exactTarget, TurnSteer)
			if !errors.Is(err, test.err) || got.Status != test.want || got.Request != exactTarget {
				t.Fatalf("lookup result: %+v, %v", got, err)
			}
		})
	}
}

func TestExactTurnPendingCanSettleUnknown(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "cancel_turn")
		o.bind()
		o.want(withTurn(wireObject{"type": "cancel_turn", "generation": 7, "id": testRequest}, testTurn))
		o.reply(withTurn(result(testRequest, Pending), testTurn))
		o.reply(withTurn(terminalResult(testRequest, Unknown, 0, "write uncertain"), testTurn))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.CancelTurn(t.Context(), controller, exactTarget)
	if err != nil || got.Status != Pending {
		t.Fatalf("initial receipt: %+v, %v", got, err)
	}
	got, err = client.AwaitTurnReceipt(t.Context(), exactTarget, TurnCancel)
	if err != nil || got.Status != Unknown || got.Sequence != 0 || got.Event != "" {
		t.Fatalf("uncertain receipt: %+v, %v", got, err)
	}
}

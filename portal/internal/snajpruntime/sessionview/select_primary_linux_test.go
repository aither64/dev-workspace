package sessionview

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

var selectTarget = SelectPrimaryRequest{
	Owner: testIdentity, RequestID: testRequest,
	ExpectedSettingsRevision: strings.Repeat("a", 64),
	Target:                   PrimarySettings{Provider: "approved", Model: "configured-model", Effort: "high"},
}

func selectionState(seq int, revision string) wireObject {
	value := goalState(seq, 0, 0, nil)
	value["state"].(wireObject)["settings_revision"] = revision
	return value
}

func selectionExpected(target SelectPrimaryRequest) wireObject {
	return wireObject{
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"settings_revision": target.ExpectedSettingsRevision,
		"provider":          target.Target.Provider, "model": target.Target.Model, "effort": target.Target.Effort,
	}
}

func selectionWireRequest(target SelectPrimaryRequest) wireObject {
	fields := selectionExpected(target)
	fields["expected_settings_revision"] = fields["settings_revision"]
	delete(fields, "settings_revision")
	fields["type"], fields["id"], fields["generation"] = SelectPrimaryCapability, target.RequestID, 7
	return fields
}

func selectionResult(target SelectPrimaryRequest, status ReceiptStatus) wireObject {
	value := result(target.RequestID, status)
	value["operation"], value["expected"] = SelectPrimaryCapability, selectionExpected(target)
	return value
}

func selectionProof(target SelectPrimaryRequest, changed bool) wireObject {
	value := selectionResult(target, Committed)
	value["changed"], value["draft_cleared"] = changed, 0
	value["seq"], value["event"], value["settings_revision"] = 0, "", target.ExpectedSettingsRevision
	if changed {
		value["seq"], value["event"], value["settings_revision"] = 28, "model_selection_changed", strings.Repeat("b", 64)
	}
	value["applied"] = wireObject{
		"provider": target.Target.Provider, "model": target.Target.Model, "effort": target.Target.Effort,
	}
	value["boundary"] = wireObject{"seq": 29, "end": 5800, "sha256": strings.Repeat("a", 64)}
	return value
}

func TestSelectPrimaryPassiveStateOnSameConnection(t *testing.T) {
	// Exactly one hello and no subsequent requests, even for revision-only
	// changes at an unchanged position, with both scoped features enabled.
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(SelectPrimaryCapability, GoalPauseCapability)
		o.reply(selectionState(25, strings.Repeat("a", 64)))
		o.reply(selectionState(25, strings.Repeat("b", 64)))
		o.reply(selectionState(26, strings.Repeat("b", 64)))
		o.reply(selectionState(27, strings.Repeat("c", 64)))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	for index, revision := range []string{"a", "b", "b", "c"} {
		state, err := client.NextState(t.Context())
		if err != nil || state.SettingsRevision != strings.Repeat(revision, 64) ||
			state.ActiveGoals.Owner != testIdentity || state.Provider != "fixture" ||
			state.Model != "model" || state.Effort != "high" {
			t.Fatalf("state %d: %+v, %v", index, state, err)
		}
	}
}

func TestSelectPrimaryStateRejectsContradictions(t *testing.T) {
	changed := selectionState(26, strings.Repeat("a", 64))
	changed["state"].(wireObject)["model"] = "different-model"
	for name, next := range map[string]wireObject{
		"malformed revision":             selectionState(25, strings.Repeat("B", 64)),
		"changed model without revision": changed,
		"missing revision":               goalState(25, 0, 0, nil),
	} {
		t.Run(name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(SelectPrimaryCapability)
				o.reply(selectionState(25, strings.Repeat("a", 64)))
				o.reply(next)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if _, err := client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("contradictory observation: %v", err)
			}
		})
	}
}

func TestSelectPrimaryDispatchAndAwait(t *testing.T) {
	const ordinaryID = "34567890abcdef1234567890abcdef12"
	noop := selectTarget
	noop.RequestID, noop.ExpectedSettingsRevision = testQueue, strings.Repeat("b", 64)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(SelectPrimaryCapability, GoalPauseCapability, "control", "receipts", "submit", "cancel_turn")
		o.bind()
		o.want(selectionWireRequest(selectTarget))
		o.reply(selectionResult(selectTarget, Pending))
		o.reply(selectionProof(selectTarget, true))
		state := selectionState(29, noop.ExpectedSettingsRevision)
		fields := state["state"].(wireObject)
		fields["provider"], fields["model"], fields["effort"] =
			selectTarget.Target.Provider, selectTarget.Target.Model, selectTarget.Target.Effort
		o.reply(state)
		o.want(selectionWireRequest(noop))
		o.reply(selectionResult(noop, Pending))
		o.reply(selectionProof(noop, false))
		o.want(wireObject{"type": "submit", "generation": 7, "id": ordinaryID, "text": "ordinary"})
		o.reply(terminalResult(ordinaryID, Committed, 30, "input_received"))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stale := controller
	stale.Generation++
	if _, err := client.SelectPrimary(t.Context(), stale, selectTarget); err != ErrStaleController {
		t.Fatalf("stale controller: %v", err)
	}
	invalid := selectTarget
	invalid.Target.Model = strings.Repeat("x", 256)
	if _, err := client.SelectPrimary(t.Context(), controller, invalid); err != ErrInvalidInput {
		t.Fatalf("oversized target: %v", err)
	}
	wantPending := SelectPrimaryReceipt{Request: selectTarget, Status: Pending}
	if got, err := client.SelectPrimary(t.Context(), controller, selectTarget); err != nil || got != wantPending {
		t.Fatalf("pending: %+v, %v", got, err)
	}
	if _, err := client.SelectPrimary(t.Context(), controller, noop); err != ErrPendingReceipt {
		t.Fatalf("second select while pending: %v", err)
	}
	if _, err := client.Submit(t.Context(), controller, testQueue, "ordinary"); err != ErrPendingReceipt {
		t.Fatalf("legacy submit while pending: %v", err)
	}
	if _, err := client.PauseActiveGoals(t.Context(), controller, pauseTarget); err != ErrPendingReceipt {
		t.Fatalf("goal pause while pending: %v", err)
	}
	if _, err := client.CancelTurn(t.Context(), controller, exactTarget); err != ErrPendingReceipt {
		t.Fatalf("exact cancel while pending: %v", err)
	}
	if _, err := client.AwaitReceipt(t.Context(), selectTarget.RequestID); err != ErrInvalidInput {
		t.Fatalf("legacy waiter consumed selection: %v", err)
	}
	different := selectTarget
	different.Target.Effort = "medium"
	if _, err := client.AwaitSelectPrimaryReceipt(t.Context(), different); err != ErrInvalidInput {
		t.Fatalf("altered expectation consumed selection: %v", err)
	}
	if _, err := client.LookupSelectPrimaryReceipt(t.Context(), selectTarget); err != ErrPendingReceipt {
		t.Fatalf("lookup on a pending controller: %v", err)
	}

	state, err := client.NextState(t.Context())
	if err != nil || state.SettingsRevision != noop.ExpectedSettingsRevision || state.Model != selectTarget.Target.Model {
		t.Fatalf("interleaved state: %+v, %v", state, err)
	}
	want := SelectPrimaryReceipt{
		Request: selectTarget, Status: Committed, Changed: true, Sequence: 28,
		Event: "model_selection_changed", Applied: selectTarget.Target,
		SettingsRevision: noop.ExpectedSettingsRevision,
		Boundary:         SelectionBoundary{Sequence: 29, End: 5800, SHA256: strings.Repeat("a", 64)},
	}
	if got, err := client.AwaitSelectPrimaryReceipt(t.Context(), selectTarget); err != nil || got != want {
		t.Fatalf("changed: %+v, %v", got, err)
	}
	want.Request, want.Sequence, want.Event, want.Changed = noop, 0, "", false
	if got, err := client.SelectPrimary(t.Context(), controller, noop); err != nil || got.Status != Pending {
		t.Fatalf("pending no-op: %+v, %v", got, err)
	}
	if got, err := client.AwaitSelectPrimaryReceipt(t.Context(), noop); err != nil || got != want {
		t.Fatalf("no-op: %+v, %v", got, err)
	}
	if got, err := client.Submit(t.Context(), controller, ordinaryID, "ordinary"); err != nil || got.Status != Committed {
		t.Fatalf("legacy submit after selection: %+v, %v", got, err)
	}
}

func TestSelectPrimaryLostReplyAndOriginalLookup(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(SelectPrimaryCapability, "control", "receipts")
		o.bind()
		o.want(selectionWireRequest(selectTarget))
		o.reply(selectionResult(selectTarget, Pending))
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := client.SelectPrimary(t.Context(), controller, selectTarget); err != nil || pending.Status != Pending {
		t.Fatalf("dispatch before loss: %+v, %v", pending, err)
	}
	if lost, err := client.AwaitSelectPrimaryReceipt(t.Context(), selectTarget); !errors.Is(err, io.EOF) ||
		lost != (SelectPrimaryReceipt{Request: selectTarget, Status: Unknown}) {
		t.Fatalf("loss: %+v, %v", lost, err)
	}
	socket = startOwner(t, func(o ownerFixture) {
		o.hello(SelectPrimaryCapability, "receipts")
		o.reply(selectionState(35, strings.Repeat("c", 64)))
		o.want(wireObject{"type": "receipt", "id": testRequest})
		o.reply(selectionProof(selectTarget, true))
		o.wantClose()
	})
	observer := dialTestOwner(t, socket)
	if got, err := observer.LookupSelectPrimaryReceipt(t.Context(), selectTarget); err != nil ||
		got.Status != Committed || got.Sequence != 28 || got.Boundary.Sequence != 29 ||
		got.SettingsRevision != strings.Repeat("b", 64) || got.Applied != selectTarget.Target {
		t.Fatalf("original proof after later state: %+v, %v", got, err)
	}
}

func TestSelectPrimaryLookupDoesNotQueryReplacementOrLegacyOwner(t *testing.T) {
	for _, test := range []struct {
		name, instance string
		features       []string
		want           error
	}{
		{"replacement", testSession, []string{"observe", "receipts", SelectPrimaryCapability}, ErrIdentity},
		{"older owner", testInstance, []string{"observe", "receipts"}, ErrUnsupported},
	} {
		t.Run(test.name, func(t *testing.T) {
			identity := Identity{SessionID: testSession, InstanceID: test.instance}
			socket := startOwner(t, func(o ownerFixture) {
				o.want(wireObject{"type": "hello", "version": 1})
				o.reply(wireObject{"type": "capabilities", "version": 1, "session": identity.SessionID,
					"instance": identity.InstanceID, "features": test.features})
				if test.want == ErrUnsupported {
					o.reply(selectionState(25, strings.Repeat("a", 64)))
				}
				o.wantClose()
			})
			client, err := Dial(t.Context(), socket, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if test.want == ErrUnsupported {
				state, err := client.NextState(t.Context())
				if err != nil || state.SettingsRevision != "" || state.Provider != "fixture" {
					t.Fatalf("legacy state: %+v, %v", state, err)
				}
			}
			if got, err := client.LookupSelectPrimaryReceipt(t.Context(), selectTarget); err != test.want || got.Status != Unknown {
				t.Fatalf("lookup: %+v, %v", got, err)
			}
		})
	}
}

func TestSelectPrimaryReceiptShapes(t *testing.T) {
	for _, test := range []struct {
		name   string
		status ReceiptStatus
		lookup bool
		edit   func(wireObject) wireObject
	}{
		{"verified change", Committed, false, nil},
		{"verified no-op", Committed, true, func(wireObject) wireObject { return selectionProof(selectTarget, false) }},
		{"pending", Pending, false, func(wireObject) wireObject { return selectionResult(selectTarget, Pending) }},
		{"lookup miss", Unknown, true, func(wireObject) wireObject { return result(testRequest, Unknown) }},
		{"bare dispatch unknown", "", false, func(wireObject) wireObject { return result(testRequest, Unknown) }},
		{"wrong request ID", "", true, func(m wireObject) wireObject { m["id"] = testQueue; return m }},
		{"wrong operation", "", true, func(m wireObject) wireObject { m["operation"] = GoalPauseCapability; return m }},
		{"wrong owner", "", true, func(m wireObject) wireObject { m["expected"].(wireObject)["instance"] = testSession; return m }},
		{"wrong expectation", "", true, func(m wireObject) wireObject {
			m["expected"].(wireObject)["settings_revision"] = m["settings_revision"]
			return m
		}},
		{"wrong target", "", true, func(m wireObject) wireObject { m["expected"].(wireObject)["provider"] = "other"; return m }},
		{"wrong applied", "", true, func(m wireObject) wireObject { m["applied"].(wireObject)["effort"] = "low"; return m }},
		{"draft cleared", "", false, func(m wireObject) wireObject { m["draft_cleared"] = 2; return m }},
		{"event after boundary", "", false, func(m wireObject) wireObject { m["seq"] = 31; return m }},
		{"wrong event", "", false, func(m wireObject) wireObject { m["event"] = "input_received"; return m }},
		{"changed without append", "", false, func(m wireObject) wireObject { m["seq"] = 0; return m }},
		{"no-op with append", "", true, func(m wireObject) wireObject { m["changed"] = false; return m }},
		{"invalid boundary", "", true, func(m wireObject) wireObject { m["boundary"].(wireObject)["end"] = 0; return m }},
		{"changed retains revision", "", true, func(m wireObject) wireObject {
			m["settings_revision"] = selectTarget.ExpectedSettingsRevision
			return m
		}},
		{"no-op changes revision", "", true, func(wireObject) wireObject {
			m := selectionProof(selectTarget, false)
			m["settings_revision"] = strings.Repeat("b", 64)
			return m
		}},
		{"legacy receipt", "", true, func(wireObject) wireObject { return terminalResult(testRequest, Committed, 28, "input_received") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := selectionProof(selectTarget, true)
			if test.edit != nil {
				value = test.edit(value)
			}
			receipt, err := decodeSelectPrimaryReceipt(selectionMessage(t, value), selectTarget, test.lookup)
			if test.status == "" {
				if !errors.Is(err, ErrProtocol) || receipt != (SelectPrimaryReceipt{}) {
					t.Fatalf("contradictory receipt: %+v, %v", receipt, err)
				}
			} else if err != nil || receipt.Status != test.status || receipt.Request != selectTarget {
				t.Fatalf("valid receipt: %+v, %v", receipt, err)
			}
		})
	}
}

func TestSelectPrimaryStatusAndRefusalStayDistinct(t *testing.T) {
	for _, status := range []ReceiptStatus{Rejected, Unknown} {
		t.Run(string(status), func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(SelectPrimaryCapability, "receipts")
				o.want(wireObject{"type": "receipt", "id": testRequest})
				value := selectionResult(selectTarget, status)
				value["seq"], value["event"], value["draft_cleared"] = 0, "owner diagnostic", 0
				o.reply(value)
				o.wantClose()
			})
			got, err := dialTestOwner(t, socket).LookupSelectPrimaryReceipt(t.Context(), selectTarget)
			want := SelectPrimaryReceipt{Request: selectTarget, Status: status, Detail: "owner diagnostic"}
			if err != nil || got != want {
				t.Fatalf("attributed result: %+v, %v", got, err)
			}
		})
	}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(SelectPrimaryCapability, "control")
		o.bind()
		o.want(selectionWireRequest(selectTarget))
		o.reply(wireObject{"type": "error", "id": testRequest, "message": "request ID already used"})
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.SelectPrimary(t.Context(), controller, selectTarget)
	if err != ErrRefused || got != (SelectPrimaryReceipt{Request: selectTarget, Status: Unknown}) {
		t.Fatalf("protocol refusal: %+v, %v", got, err)
	}
}

func selectionMessage(t *testing.T, value wireObject) message {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := decodeObject(data)
	if err != nil {
		t.Fatal(err)
	}
	return fields
}

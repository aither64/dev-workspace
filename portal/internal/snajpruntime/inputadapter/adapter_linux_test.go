package inputadapter

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	sessionID = "0123456789abcdef0123456789abcdef"
	ownerID   = "11111111111111111111111111111111"
	otherID   = "22222222222222222222222222222222"
	requestID = "33333333333333333333333333333333"
	prompt    = "One immutable composer input\nwith Unicode 日本語."
)

var identity = backend.Identity{
	BackendID: "snajpagent", ScopeKey: "fixture-scope", ConversationID: sessionID,
	Directory: "/workspace/session", Generation: "workspace-generation-one",
}

func bindFixture(t *testing.T, socket, delivery string) *Adapter {
	t.Helper()
	a, err := Bind(Target{Identity: identity, OwnerInstance: ownerID, SocketPath: socket}, Attempt{
		Identity: identity, OwnerInstance: ownerID,
		Request: backend.SendRequest{Message: prompt, ClientUserMessageID: requestID, Delivery: delivery},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDispatchKeepsControlUntilExactAdmission(t *testing.T) {
	for _, test := range []struct {
		name, mode, action, event string
		steered                   bool
	}{
		{"new turn", "", "submit", "input_received", false},
		{"native steer", "", "submit", "steering_added", true},
		{"native deferred submit", "", "submit", "future_turn_queued", false},
		{"follow up", "followUp", "queue", "future_turn_queued", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startPeer(t, func(p peer) {
				p.hello(ownerID)
				p.bind()
				p.want(wire{"type": test.action, "generation": generation, "id": requestID, "text": prompt})
				p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
				p.reply(terminal("committed", test.event, 12))
				p.wantClose()
			})
			result, err := bindFixture(t, socket, test.mode).Dispatch(t.Context(), identity)
			if result.Outcome != backend.Accepted || result.Retryable || err != nil ||
				result.Receipt != (backend.SendReceipt{ClientUserMessageID: requestID, Steered: test.steered}) ||
				result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed, Sequence: 12, Event: test.event}) {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
		})
	}
}

func TestLookupIsPassiveAndPreservesNativeDispositions(t *testing.T) {
	for _, test := range []struct {
		status  sessionview.ReceiptStatus
		outcome backend.SendOutcome
	}{
		{sessionview.Pending, backend.Pending},
		{sessionview.Committed, backend.Accepted},
		{sessionview.Rejected, backend.NotSubmitted},
		{sessionview.Discarded, backend.NotSubmitted},
		{sessionview.Unknown, backend.Unknown},
	} {
		t.Run(string(test.status), func(t *testing.T) {
			socket := startPeer(t, func(p peer) {
				p.hello(ownerID)
				p.want(wire{"type": "receipt", "id": requestID})
				switch test.status {
				case sessionview.Committed:
					p.reply(terminal(string(test.status), "input_received", 12))
				case sessionview.Rejected, sessionview.Discarded:
					p.reply(terminal(string(test.status), "", 0))
				default:
					p.reply(wire{"type": "result", "id": requestID, "status": test.status})
				}
				p.wantClose()
			})
			a := bindFixture(t, socket, "")
			result, err := a.Lookup(t.Context(), identity)
			if result.Outcome != test.outcome || result.Retryable || err != nil ||
				result.Native.RequestID != requestID || result.Native.Status != test.status {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
		})
	}
}

func TestSharedRetryChecksImmutableAttemptAndOnlyLooksUp(t *testing.T) {
	socket := startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.want(wire{"type": "receipt", "id": requestID})
		p.reply(terminal("committed", "future_turn_queued", 12))
		p.wantClose()
	})
	a := bindFixture(t, socket, "followUp")
	var sender backend.Sender = a
	for _, edit := range []func(*backend.SendRequest){
		func(r *backend.SendRequest) { r.Delivery = "" },
		func(r *backend.SendRequest) { r.Message += " changed" },
		func(r *backend.SendRequest) { r.ClientUserMessageID = otherID },
		func(r *backend.SendRequest) { r.ActionContext = "changed" },
	} {
		request := a.original.Request
		request.Retry = true
		edit(&request)
		result, err := sender.Send(t.Context(), identity, request)
		if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrBindingConflict) {
			t.Fatalf("changed request result = %+v, error = %v", result, err)
		}
	}
	request := a.original.Request
	request.Retry = true
	result, err := sender.Send(t.Context(), identity, request)
	if result.Outcome != backend.Accepted || result.Receipt != (backend.SendReceipt{ClientUserMessageID: requestID}) || err != nil {
		t.Fatalf("original request result = %+v, error = %v", result, err)
	}
}

func TestOwnerAndGenerationAreIndependentRecoveryBoundaries(t *testing.T) {
	t.Run("same owner changed execution generation", func(t *testing.T) {
		socket := startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.want(wire{"type": "receipt", "id": requestID})
			p.reply(terminal("committed", "input_received", 12))
			p.wantClose()
		})
		a := bindFixture(t, socket, "")
		a.target.Identity.Generation = "replacement-execution-generation"
		result, err := a.Dispatch(t.Context(), a.target.Identity)
		if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrStaleExecution) {
			t.Fatalf("dispatch = %+v, error = %v", result, err)
		}
		result, err = a.Lookup(t.Context(), a.target.Identity)
		if result.Outcome != backend.Accepted || err != nil {
			t.Fatalf("lookup = %+v, error = %v", result, err)
		}
	})
	t.Run("known replacement", func(t *testing.T) {
		a := bindFixture(t, "", "")
		a.target.OwnerInstance = otherID
		for _, call := range []func(context.Context, backend.Identity) (Result, error){a.Dispatch, a.Lookup} {
			result, err := call(t.Context(), identity)
			if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrStaleExecution) {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
		}
	})
	t.Run("replacement at original socket", func(t *testing.T) {
		socket := startPeer(t, func(p peer) { p.hello(otherID); p.wantClose() })
		result, err := bindFixture(t, socket, "").Lookup(t.Context(), identity)
		if result.Outcome != backend.Unknown || !errors.Is(err, sessionview.ErrIdentity) {
			t.Fatalf("lookup = %+v, error = %v", result, err)
		}
	})
	t.Run("replacement at dispatch", func(t *testing.T) {
		socket := startPeer(t, func(p peer) { p.hello(otherID); p.wantClose() })
		result, err := bindFixture(t, socket, "").Dispatch(t.Context(), identity)
		if result.Outcome != backend.Unknown || !errors.Is(err, sessionview.ErrIdentity) {
			t.Fatalf("dispatch = %+v, error = %v", result, err)
		}
	})
}

func TestDispatchFailurePreservesAdmissionEvidence(t *testing.T) {
	for _, test := range []struct {
		name      string
		responses []wire
		want      sessionview.ReceiptStatus
		wantErr   error
	}{
		{"lost initial response", nil, sessionview.Unknown, io.EOF},
		{"lost after pending", []wire{{"type": "result", "id": requestID, "status": "pending"}}, sessionview.Pending, io.EOF},
		{"unrelated receipt ID", []wire{{"type": "result", "id": otherID, "status": "pending"}}, sessionview.Unknown, sessionview.ErrProtocol},
		{"unexpected queue-edit admission", []wire{terminal("committed", "future_turn_edited", 13)}, sessionview.Committed, ErrUnexpectedAdmission},
		{"native refusal after attempt", []wire{{"type": "error", "id": requestID, "message": "request ID already used"}}, sessionview.Unknown, sessionview.ErrRefused},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startPeer(t, func(p peer) {
				p.hello(ownerID)
				p.bind()
				p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
				for _, response := range test.responses {
					p.reply(response)
				}
				if test.wantErr != io.EOF {
					p.wantClose()
				}
			})
			result, err := bindFixture(t, socket, "").Dispatch(t.Context(), identity)
			if result.Outcome != backend.Unknown || result.Retryable || result.Native.RequestID != requestID ||
				result.Native.Status != test.want || !errors.Is(err, test.wantErr) {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
		})
	}
}

func TestPreDispatchRefusalsHaveNoInputEffect(t *testing.T) {
	t.Run("terminal controller holds lease", func(t *testing.T) {
		socket := startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.want(wire{"type": "reserve"})
			p.reply(wire{"type": "error", "message": "session already has a controller or reservation"})
			p.wantClose()
		})
		result, err := bindFixture(t, socket, "").Dispatch(t.Context(), identity)
		if result.Outcome != backend.NotSubmitted || result.Retryable || !errors.Is(err, sessionview.ErrControllerBusy) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
	})
	t.Run("explicit steer", func(t *testing.T) {
		result, err := bindFixture(t, "", "steer").Dispatch(t.Context(), identity)
		if result.Outcome != backend.NotSubmitted || result.Retryable || !errors.Is(err, sessionview.ErrUnsupported) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
	})
	t.Run("missing queue capability", func(t *testing.T) {
		socket := startPeer(t, func(p peer) {
			p.helloFeatures(ownerID, "control", "submit", "receipts")
			p.wantClose()
		})
		result, err := bindFixture(t, socket, "followUp").Dispatch(t.Context(), identity)
		if result.Outcome != backend.NotSubmitted || result.Retryable || !errors.Is(err, sessionview.ErrUnsupported) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
	})
	t.Run("never rewrite UUID", func(t *testing.T) {
		original := Attempt{Identity: identity, OwnerInstance: ownerID, Request: backend.SendRequest{
			ClientUserMessageID: "33333333-3333-3333-3333-333333333333", Message: prompt,
		}}
		if _, err := Bind(Target{Identity: identity, OwnerInstance: ownerID}, original); !errors.Is(err, sessionview.ErrInvalidInput) {
			t.Fatalf("bind error = %v", err)
		}
	})
}

package inputadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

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

func dialFixture(t *testing.T, socket, instance string) *sessionview.Client {
	t.Helper()
	client, err := sessionview.Dial(t.Context(), socket,
		sessionview.Identity{SessionID: sessionID, InstanceID: instance})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func closeFixtureClient(t *testing.T, client *sessionview.Client) {
	t.Helper()
	if err := client.Close(); err != nil {
		t.Fatalf("caller close: %v", err)
	}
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

func TestDispatchClientUsesOneAttestedConnection(t *testing.T) {
	socket := startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.bind()
		p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
		p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
		p.reply(terminal("committed", "input_received", 12))
		p.wantClose()
	})
	client := dialFixture(t, socket, ownerID)
	checks := 0
	result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
		func(context.Context) error { checks++; return nil })
	if result.Outcome != backend.Accepted || result.Retryable || err != nil || checks != 4 ||
		result.Receipt != (backend.SendReceipt{ClientUserMessageID: requestID}) ||
		result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed,
			Sequence: 12, Event: "input_received"}) {
		t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
	}
	closeFixtureClient(t, client)
}

func TestDispatchClientWithPendingCheckpointsBeforeTerminalWait(t *testing.T) {
	saved := make(chan struct{})
	socket := startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.bind()
		p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
		p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
		<-saved
		p.reply(terminal("committed", "input_received", 12))
		p.wantClose()
	})
	client := dialFixture(t, socket, ownerID)
	checks, checkpoints := 0, 0
	result, err := bindFixture(t, "", "").DispatchClientWithPending(t.Context(), identity, client,
		func(context.Context) error { checks++; return nil }, func(_ context.Context, pending Result) error {
			checkpoints++
			if pending.Outcome != backend.Pending || pending.Native != (sessionview.Receipt{
				RequestID: requestID, Status: sessionview.Pending}) {
				return fmt.Errorf("pending = %+v", pending)
			}
			close(saved)
			return nil
		})
	if err != nil || result.Outcome != backend.Accepted ||
		result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed,
			Sequence: 12, Event: "input_received"}) || checks != 5 || checkpoints != 1 {
		t.Fatalf("result = %+v, error = %v, checks = %d, checkpoints = %d",
			result, err, checks, checkpoints)
	}
	closeFixtureClient(t, client)
}

func TestDispatchClientWithPendingStopsAfterCheckpointFailureOrWithdrawal(t *testing.T) {
	t.Run("checkpoint required before control", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.wantClose()
		}), ownerID)
		result, err := bindFixture(t, "", "").DispatchClientWithPending(t.Context(), identity, client,
			func(context.Context) error { return nil }, nil)
		if result.Outcome != backend.NotSubmitted || !errors.Is(err, agentbackend.ErrStaleExecution) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
		closeFixtureClient(t, client)
	})

	t.Run("checkpoint failure", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
			p.wantClose()
		}), ownerID)
		interrupted := errors.New("fixture pending checkpoint interrupted")
		checks, checkpoints := 0, 0
		result, err := bindFixture(t, "", "").DispatchClientWithPending(t.Context(), identity, client,
			func(context.Context) error { checks++; return nil }, func(context.Context, Result) error {
				checkpoints++
				return interrupted
			})
		if result.Outcome != backend.Unknown || result.Native != (sessionview.Receipt{
			RequestID: requestID, Status: sessionview.Pending}) || !errors.Is(err, interrupted) ||
			checks != 3 || checkpoints != 1 {
			t.Fatalf("result = %+v, error = %v, checks = %d, checkpoints = %d",
				result, err, checks, checkpoints)
		}
		closeFixtureClient(t, client)
	})

	t.Run("withdrawn after checkpoint", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
			p.wantClose()
		}), ownerID)
		withdrawn := errors.New("fixture admission withdrawn")
		checks, checkpoints := 0, 0
		result, err := bindFixture(t, "", "").DispatchClientWithPending(t.Context(), identity, client,
			func(context.Context) error {
				checks++
				if checks == 4 {
					return withdrawn
				}
				return nil
			}, func(context.Context, Result) error { checkpoints++; return nil })
		if result.Outcome != backend.Unknown || result.Native != (sessionview.Receipt{
			RequestID: requestID, Status: sessionview.Pending}) || !errors.Is(err, withdrawn) ||
			checks != 4 || checkpoints != 1 {
			t.Fatalf("result = %+v, error = %v, checks = %d, checkpoints = %d",
				result, err, checks, checkpoints)
		}
		closeFixtureClient(t, client)
	})
}

func TestDispatchClientRechecksEveryEffectBoundary(t *testing.T) {
	changed := errors.New("fixture admission changed")
	for _, test := range []struct {
		name       string
		failAt     int
		peer       func(peer)
		want       backend.SendOutcome
		wantNative sessionview.Receipt
	}{
		{"before control", 1, func(p peer) { p.hello(ownerID); p.wantClose() },
			backend.NotSubmitted, sessionview.Receipt{}},
		{"after control", 2, func(p peer) { p.hello(ownerID); p.bind(); p.wantClose() },
			backend.NotSubmitted, sessionview.Receipt{}},
		{"after submit", 3, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
			p.wantClose()
		}, backend.Unknown, sessionview.Receipt{RequestID: requestID, Status: sessionview.Pending}},
		{"after terminal", 4, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
			p.reply(terminal("committed", "input_received", 12))
			p.wantClose()
		}, backend.Unknown, sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed,
			Sequence: 12, Event: "input_received"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := dialFixture(t, startPeer(t, test.peer), ownerID)
			checks := 0
			result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
				func(context.Context) error {
					checks++
					if checks == test.failAt {
						return changed
					}
					return nil
				})
			if result.Outcome != test.want || result.Retryable || result.Native != test.wantNative ||
				result.Receipt != (backend.SendReceipt{}) || !errors.Is(err, changed) || checks != test.failAt {
				t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
			}
			closeFixtureClient(t, client)
		})
	}
}

func TestDispatchClientCancellationAndLostReplyStayUncertain(t *testing.T) {
	t.Run("cancel terminal wait", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "result", "id": requestID, "status": "pending"})
			p.wantClose()
		}), ownerID)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		result, err := bindFixture(t, "", "").DispatchClient(ctx, identity, client,
			func(context.Context) error { return nil })
		if result.Outcome != backend.Unknown || result.Retryable ||
			result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Pending}) ||
			!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
		_ = client.Close()
	})
	t.Run("lost submit reply", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
		}), ownerID)
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
			func(context.Context) error { return nil })
		if result.Outcome != backend.Unknown || result.Retryable ||
			result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Unknown}) ||
			!errors.Is(err, io.EOF) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
		_ = client.Close()
	})
	t.Run("native refusal", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.bind()
			p.want(wire{"type": "submit", "generation": generation, "id": requestID, "text": prompt})
			p.reply(wire{"type": "error", "id": requestID, "message": "request ID already used"})
			p.wantClose()
		}), ownerID)
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
			func(context.Context) error { return nil })
		if result.Outcome != backend.Unknown || result.Retryable ||
			result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Unknown}) ||
			!errors.Is(err, sessionview.ErrRefused) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
		closeFixtureClient(t, client)
	})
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

func TestLookupClientIsPassiveOnTheAttestedOwner(t *testing.T) {
	socket := startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.want(wire{"type": "receipt", "id": requestID})
		p.reply(terminal("committed", "input_received", 12))
		p.wantClose()
	})
	client := dialFixture(t, socket, ownerID)
	checks := 0
	result, err := bindFixture(t, "", "").LookupClient(t.Context(), identity, client,
		func(context.Context) error { checks++; return nil })
	if result.Outcome != backend.Accepted || result.Retryable || err != nil || checks != 2 ||
		result.Receipt != (backend.SendReceipt{ClientUserMessageID: requestID}) ||
		result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed,
			Sequence: 12, Event: "input_received"}) {
		t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
	}
	closeFixtureClient(t, client)
}

func TestLookupClientDoesNotPromoteAfterAdmissionChanges(t *testing.T) {
	changed := errors.New("fixture admission changed")
	client := dialFixture(t, startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.want(wire{"type": "receipt", "id": requestID})
		p.reply(terminal("committed", "input_received", 12))
		p.wantClose()
	}), ownerID)
	checks := 0
	result, err := bindFixture(t, "", "").LookupClient(t.Context(), identity, client,
		func(context.Context) error {
			checks++
			if checks == 2 {
				return changed
			}
			return nil
		})
	if result.Outcome != backend.Unknown || result.Retryable ||
		result.Receipt != (backend.SendReceipt{}) ||
		result.Native != (sessionview.Receipt{RequestID: requestID, Status: sessionview.Committed,
			Sequence: 12, Event: "input_received"}) || !errors.Is(err, changed) {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	closeFixtureClient(t, client)
}

func TestClientMethodsRejectChangedBindingsWithoutEffects(t *testing.T) {
	t.Run("foreign native owner", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) { p.hello(otherID); p.wantClose() }), otherID)
		checks := 0
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
			func(context.Context) error { checks++; return nil })
		if result.Outcome != backend.Unknown || !errors.Is(err, sessionview.ErrIdentity) || checks != 0 {
			t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
		}
		closeFixtureClient(t, client)
	})
	t.Run("correct peer wrapped identity recheck", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) { p.hello(ownerID); p.wantClose() }), ownerID)
		checks := 0
		wrapped := fmt.Errorf("writer identity changed: %w", sessionview.ErrIdentity)
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client,
			func(context.Context) error { checks++; return wrapped })
		if result.Outcome != backend.NotSubmitted || result.Retryable || result.Native != (sessionview.Receipt{}) ||
			!errors.Is(err, sessionview.ErrIdentity) || checks != 1 {
			t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
		}
		closeFixtureClient(t, client)
	})
	t.Run("dispatch generation", func(t *testing.T) {
		changedIdentity := identity
		changedIdentity.Generation = "changed-generation"
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), changedIdentity, nil,
			func(context.Context) error { t.Fatal("unexpected recheck"); return nil })
		if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrStaleExecution) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
	})
	t.Run("missing recheck", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) { p.hello(ownerID); p.wantClose() }), ownerID)
		result, err := bindFixture(t, "", "").DispatchClient(t.Context(), identity, client, nil)
		if result.Outcome != backend.NotSubmitted || !errors.Is(err, agentbackend.ErrStaleExecution) {
			t.Fatalf("result = %+v, error = %v", result, err)
		}
		closeFixtureClient(t, client)
	})
}

func TestDispatchClientPreflightFailureSurvivesLaterRecheckFailure(t *testing.T) {
	client := dialFixture(t, startPeer(t, func(p peer) {
		p.hello(ownerID)
		p.bind()
		p.wantClose() // Submit rejects the oversized text before writing a frame.
	}), ownerID)
	oversized := strings.Repeat("x", 1<<20+1)
	a, err := Bind(Target{Identity: identity, OwnerInstance: ownerID}, Attempt{
		Identity: identity, OwnerInstance: ownerID,
		Request: backend.SendRequest{Message: oversized, ClientUserMessageID: requestID},
	})
	if err != nil {
		t.Fatalf("oversized fixture must remain Bind-valid: %v", err)
	}
	changed := errors.New("fixture admission changed after preflight refusal")
	checks := 0
	result, err := a.DispatchClient(t.Context(), identity, client, func(context.Context) error {
		checks++
		if checks == 3 {
			return changed
		}
		return nil
	})
	if result.Outcome != backend.NotSubmitted || result.Retryable || result.Native != (sessionview.Receipt{}) ||
		result.Receipt != (backend.SendReceipt{}) || !errors.Is(err, sessionview.ErrInvalidInput) ||
		!errors.Is(err, changed) || checks != 3 {
		t.Fatalf("result = %+v, error = %v, checks = %d", result, err, checks)
	}
	closeFixtureClient(t, client)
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
	t.Run("connected lookup keeps original owner across generation", func(t *testing.T) {
		client := dialFixture(t, startPeer(t, func(p peer) {
			p.hello(ownerID)
			p.want(wire{"type": "receipt", "id": requestID})
			p.reply(terminal("committed", "input_received", 12))
			p.wantClose()
		}), ownerID)
		a := bindFixture(t, "", "")
		a.target.Identity.Generation = "replacement-execution-generation"
		result, err := a.LookupClient(t.Context(), a.target.Identity, client,
			func(context.Context) error { return nil })
		if result.Outcome != backend.Accepted || err != nil {
			t.Fatalf("lookup = %+v, error = %v", result, err)
		}
		closeFixtureClient(t, client)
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

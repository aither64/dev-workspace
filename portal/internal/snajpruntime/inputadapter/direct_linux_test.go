package inputadapter

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func directAdapterFixture(t *testing.T, target backend.Identity, lease uint64, revision ...string) *DirectAdapter {
	t.Helper()
	a, err := BindDirect(Target{Identity: target, OwnerInstance: ownerID}, Attempt{
		Identity: identity, OwnerInstance: ownerID,
		Request: backend.SendRequest{ClientUserMessageID: requestID, Message: prompt},
	}, lease, sessionview.DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}, revision...)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func directBoundary() wire {
	return wire{"seq": 11, "end": 1500, "sha256": strings.Repeat("a", 64)}
}

func directSubmitFrame() wire {
	return wire{"type": "submit_direct", "generation": generation, "id": requestID, "session": sessionID,
		"instance": ownerID, "watermark": directBoundary(), "text": prompt}
}

func directSubmitFrameFor(a *DirectAdapter) wire {
	frame := directSubmitFrame()
	if a.request.ProtectedDirectRevision != "" {
		frame["protected_direct_revision"] = a.request.ProtectedDirectRevision
	}
	return frame
}

func directReply(a *DirectAdapter, status sessionview.ReceiptStatus, seq uint64, event string) wire {
	expected := wire{
		"session": sessionID, "instance": ownerID, "generation": a.request.Generation,
		"watermark": directBoundary(), "text_sha256": a.request.TextSHA256,
	}
	if a.request.ProtectedDirectRevision != "" {
		expected["protected_direct_revision"] = a.request.ProtectedDirectRevision
	}
	reply := wire{"type": "result", "id": requestID, "operation": "submit_direct", "status": status,
		"expected": expected}
	if status != sessionview.Pending {
		reply["seq"], reply["event"], reply["draft_cleared"] = seq, event, 0
	}
	return reply
}

func directState(revision, offer string) wire {
	state := wire{"seq": 11, "end": 1500, "sha256": strings.Repeat("a", 64), "schema": 4,
		"active": false, "provider": "fixture", "model": "model", "effort": "high", "service_tier": "",
		"settings_revision": revision, "managed_new_select_v1": 1}
	if offer != "" {
		state["protected_direct_revision"] = offer
	}
	return wire{"type": "state", "state": state}
}

func directController(t *testing.T, client *sessionview.Client) sessionview.Controller {
	t.Helper()
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func TestDirectAdapterRechecksSendAndSeparateWait(t *testing.T) {
	changed := errors.New("fixture admission withdrawn")
	for _, test := range []struct {
		name   string
		failAt int
	}{
		{"accepted", 0}, {"before send", 1}, {"after pending", 2}, {"before wait", 3}, {"after settlement", 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := directAdapterFixture(t, identity, generation)
			socket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "control", "receipts", "submit", "queue", "submit_direct")
				p.bind()
				if test.failAt != 1 {
					p.want(directSubmitFrame())
					p.reply(directReply(a, sessionview.Pending, 0, ""))
				}
				if test.failAt == 0 || test.failAt == 4 {
					p.reply(directReply(a, sessionview.Committed, 12, "input_received"))
				}
				p.wantClose()
			})
			client := dialFixture(t, socket, ownerID)
			controller := directController(t, client)
			checks := 0
			recheck := func(context.Context) error {
				checks++
				if checks == test.failAt {
					return changed
				}
				return nil
			}
			got, err := a.DispatchClient(t.Context(), identity, client, controller, recheck)
			pending := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Pending, Scoped: true}
			switch test.failAt {
			case 1:
				if !errors.Is(err, changed) || got != directResultOf(backend.NotSubmitted) || checks != 1 {
					t.Fatalf("pre-send withdrawal = %+v, %v, checks=%d", got, err, checks)
				}
			case 2:
				if !errors.Is(err, changed) || got.Outcome != backend.Unknown || got.Native != pending || checks != 2 {
					t.Fatalf("post-send withdrawal = %+v, %v, checks=%d", got, err, checks)
				}
			default:
				if err != nil || got.Outcome != backend.Pending || got.Native != pending || checks != 2 {
					t.Fatalf("separately observable pending = %+v, %v, checks=%d", got, err, checks)
				}
				got, err = a.AwaitClient(t.Context(), identity, client, got.Native, recheck)
				wantOutcome, wantProof, wantChecks := backend.Accepted, sessionview.Committed, 4
				if test.failAt == 3 {
					wantOutcome, wantProof, wantChecks = backend.Unknown, sessionview.Pending, 3
				}
				if test.failAt == 4 {
					wantOutcome = backend.Unknown
				}
				if errors.Is(err, changed) != (test.failAt != 0) || got.Outcome != wantOutcome ||
					got.Native.Status != wantProof || checks != wantChecks ||
					got.Retryable || !got.Native.ScopedFor(a.request) {
					t.Fatalf("wait = %+v, %v, checks=%d", got, err, checks)
				}
				if got.Outcome == backend.Accepted &&
					(got.Native.Event != "input_received" || got.Native.Sequence != 12 ||
						got.Receipt != (backend.SendReceipt{ClientUserMessageID: requestID})) {
					t.Fatalf("wrong acceptance: %+v", got)
				}
			}
			closeFixtureClient(t, client)
		})
	}
}

func TestDirectAdapterSeparatesStaleRefusalAndLostSettlement(t *testing.T) {
	a := directAdapterFixture(t, identity, generation)
	for _, mode := range []string{"stale frontier", "lost settlement", "skipped sequence"} {
		t.Run(mode, func(t *testing.T) {
			socket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "control", "receipts", "submit", "submit_direct")
				p.bind()
				p.want(directSubmitFrame())
				p.reply(directReply(a, sessionview.Pending, 0, ""))
				switch mode {
				case "stale frontier":
					p.reply(directReply(a, sessionview.Rejected, 0, "watermark changed"))
					p.wantClose()
				case "skipped sequence":
					p.reply(directReply(a, sessionview.Committed, 13, "input_received"))
					p.wantClose()
				}
			})
			client := dialFixture(t, socket, ownerID)
			controller := directController(t, client)
			permit := func(context.Context) error { return nil }
			pending, err := a.DispatchClient(t.Context(), identity, client, controller, permit)
			if err != nil || pending.Outcome != backend.Pending {
				t.Fatalf("pending = %+v, %v", pending, err)
			}
			got, err := a.AwaitClient(t.Context(), identity, client, pending.Native, permit)
			if mode == "stale frontier" {
				if err != nil || got.Outcome != backend.NotSubmitted || got.Retryable ||
					got.Native.Status != sessionview.Rejected || got.Native.Detail != "watermark changed" {
					t.Fatalf("stale refusal = %+v, %v", got, err)
				}
				closeFixtureClient(t, client)
				return
			}
			wantErr := io.EOF
			if mode == "skipped sequence" {
				wantErr = sessionview.ErrProtocol
			}
			if !errors.Is(err, wantErr) || got.Outcome != backend.Unknown || got.Native != pending.Native || got.Retryable {
				t.Fatalf("unproved settlement = %+v, %v", got, err)
			}
		})
	}
}

func TestDirectAdapterLookupKeepsStrongerEvidence(t *testing.T) {
	newGeneration := withGeneration(identity, "workspace-generation-two")
	a := directAdapterFixture(t, newGeneration, generation)
	pending := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Pending, Scoped: true}
	accepted := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Committed, Scoped: true,
		Sequence: 12, Event: "input_received"}
	unknown := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Unknown, Scoped: true, Detail: "append uncertain"}
	refused := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Rejected, Scoped: true, Detail: "frontier changed"}
	miss := wire{"type": "result", "id": requestID, "status": "unknown"}
	wrongLease := directReply(a, sessionview.Committed, 12, "input_received")
	wrongLease["expected"].(wire)["generation"] = generation + 1
	withdrawn := errors.New("fixture passive admission withdrawn")
	for _, test := range []struct {
		name    string
		saved   sessionview.DirectReceipt
		reply   wire
		proof   sessionview.DirectReceipt
		outcome backend.SendOutcome
		err     error
	}{
		{"pending survives a bare miss", pending, miss, pending, backend.Unknown, nil},
		{"accepted survives a bare miss", accepted, miss, accepted, backend.Unknown, nil},
		{"refused survives a bare miss", refused, miss, refused, backend.Unknown, nil},
		{"scoped unknown advances pending", pending, directReply(a, sessionview.Unknown, 0, unknown.Detail), unknown, backend.Unknown, nil},
		{"scoped unknown cannot replace acceptance", accepted, directReply(a, sessionview.Unknown, 0, unknown.Detail), accepted, backend.Unknown, nil},
		{"proved acceptance", pending, directReply(a, sessionview.Committed, 12, "input_received"), accepted, backend.Accepted, nil},
		{"wrong lease on lookup", pending, wrongLease, pending, backend.Unknown, sessionview.ErrProtocol},
		{"unchanged sequence on lookup", pending, directReply(a, sessionview.Committed, 11, "input_received"), pending, backend.Unknown, sessionview.ErrProtocol},
		{"lower sequence on lookup", pending, directReply(a, sessionview.Committed, 10, "input_received"), pending, backend.Unknown, sessionview.ErrProtocol},
		{"overflow sequence on lookup", pending, directReply(a, sessionview.Committed, math.MaxInt64+1, "input_received"), pending, backend.Unknown, sessionview.ErrProtocol},
		{"skipped sequence on lookup", pending, directReply(a, sessionview.Committed, 13, "input_received"), pending, backend.Unknown, sessionview.ErrProtocol},
		{"contradictory terminal proof", accepted, directReply(a, sessionview.Rejected, 0, refused.Detail), accepted, backend.Unknown, agentbackend.ErrBindingConflict},
		{"withdrawal after lookup", pending, directReply(a, sessionview.Committed, 12, "input_received"), accepted, backend.Unknown, withdrawn},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "receipts", "submit_direct")
				p.want(wire{"type": "receipt", "id": requestID})
				p.reply(test.reply)
				p.wantClose()
			})
			client := dialFixture(t, socket, ownerID)
			checks := 0
			got, err := a.LookupClient(t.Context(), newGeneration, client, test.saved, func(context.Context) error {
				checks++
				if checks == 2 && test.err == withdrawn {
					return withdrawn
				}
				return nil
			})
			if !errors.Is(err, test.err) || got.Outcome != test.outcome || got.Native != test.proof ||
				checks != 2 || got.Retryable {
				t.Fatalf("lookup = %+v, %v, checks=%d", got, err, checks)
			}
			if test.err != sessionview.ErrProtocol {
				closeFixtureClient(t, client)
			}
		})
	}
}

func TestDirectAdapterLookupBeforeAdmission(t *testing.T) {
	a := directAdapterFixture(t, identity, generation)
	miss := wire{"type": "result", "id": requestID, "status": "unknown"}
	malformed := wire{"type": "result", "id": requestID, "status": "unknown", "event": ""}
	statusFailure := errors.New("fixture STATUS unavailable")
	changed := errors.New("fixture owner changed")
	for _, test := range []struct {
		name        string
		reply       wire
		attached    bool
		statusErr   error
		finalErr    error
		notAdmitted bool
		outcome     backend.SendOutcome
		scoped      sessionview.ReceiptStatus
		err         error
	}{
		{name: "detached then bare miss", reply: miss, notAdmitted: true, outcome: backend.Unknown},
		{name: "attached then bare miss", reply: miss, attached: true, outcome: backend.Unknown},
		{name: "failed status then bare miss", reply: miss, statusErr: statusFailure, outcome: backend.Unknown},
		{name: "malformed miss", reply: malformed, outcome: backend.Unknown, err: sessionview.ErrProtocol},
		{name: "detached then scoped unknown", reply: directReply(a, sessionview.Unknown, 0, "append uncertain"),
			outcome: backend.Unknown, scoped: sessionview.Unknown},
		{name: "detached then pending", reply: directReply(a, sessionview.Pending, 0, ""),
			outcome: backend.Pending, scoped: sessionview.Pending},
		{name: "detached then refusal", reply: directReply(a, sessionview.Rejected, 0, "owner busy"),
			outcome: backend.NotSubmitted, scoped: sessionview.Rejected},
		{name: "old frame committed before detach", reply: directReply(a, sessionview.Committed, 12, "input_received"),
			outcome: backend.Accepted, scoped: sessionview.Committed},
		{name: "failed status then commit", reply: directReply(a, sessionview.Committed, 12, "input_received"),
			statusErr: statusFailure, outcome: backend.Accepted, scoped: sessionview.Committed},
		{name: "custody changes after bare miss", reply: miss, finalErr: changed, outcome: backend.Unknown, err: changed},
	} {
		t.Run(test.name, func(t *testing.T) {
			statusReturned := make(chan struct{})
			client := dialFixture(t, startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "receipts", "submit_direct")
				p.want(wire{"type": "receipt", "id": requestID})
				select {
				case <-statusReturned:
				default:
					t.Error("receipt request arrived before STATUS returned")
				}
				p.reply(test.reply)
				p.wantClose()
			}), ownerID)
			checks := 0
			got, notAdmitted, err := a.LookupClientBeforeAdmission(t.Context(), identity, client,
				func(context.Context) (bool, error) {
					close(statusReturned)
					return test.attached, test.statusErr
				},
				func(context.Context) error {
					checks++
					if checks == 2 {
						return test.finalErr
					}
					return nil
				})
			if !errors.Is(err, test.err) || notAdmitted != test.notAdmitted || got.Outcome != test.outcome ||
				got.Native.Status != test.scoped || got.Native.Scoped != (test.scoped != "") || got.Retryable || checks != 2 {
				t.Fatalf("lookup = %+v, not admitted=%v, err=%v, checks=%d", got, notAdmitted, err, checks)
			}
			if test.err != sessionview.ErrProtocol {
				closeFixtureClient(t, client)
			}
		})
	}
}

func TestDirectAdapterLookupBeforeAdmissionRejectsWrongInstance(t *testing.T) {
	a := directAdapterFixture(t, identity, generation)
	other := strings.Repeat("2", 32)
	client := dialFixture(t, startPeer(t, func(p peer) {
		p.helloFeatures(other, "receipts", "submit_direct")
		p.wantClose()
	}), other)
	got, notAdmitted, err := a.LookupClientBeforeAdmission(t.Context(), identity, client,
		func(context.Context) (bool, error) {
			t.Error("STATUS called for a different native instance")
			return false, nil
		},
		func(context.Context) error { return nil })
	if !errors.Is(err, sessionview.ErrIdentity) || notAdmitted || got != directResultOf(backend.Unknown) {
		t.Fatalf("wrong instance = %+v, not admitted=%v, err=%v", got, notAdmitted, err)
	}
	closeFixtureClient(t, client)
}

func TestDirectAdapterRejectsInvalidSavedCommitBeforeLookup(t *testing.T) {
	for _, test := range []struct {
		name     string
		frontier uint64
		sequence uint64
	}{
		{"unchanged", 11, 11},
		{"lower", 11, 10},
		{"skipped", 11, 13},
		{"unchanged at signed limit", math.MaxInt64, math.MaxInt64},
		{"overflow", math.MaxInt64, math.MaxInt64 + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := directAdapterFixture(t, identity, generation)
			a.request.Watermark.Sequence = test.frontier
			saved := sessionview.DirectReceipt{Request: a.request, Status: sessionview.Committed, Scoped: true,
				Sequence: test.sequence, Event: "input_received"}
			socket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "receipts", "submit_direct")
				p.wantClose()
			})
			client := dialFixture(t, socket, ownerID)
			got, err := a.LookupClient(t.Context(), identity, client, saved, func(context.Context) error {
				t.Error("invalid saved proof reached admission")
				return nil
			})
			if !errors.Is(err, sessionview.ErrInvalidInput) || got != directResultOf(backend.Unknown) {
				t.Fatalf("invalid saved proof = %+v, %v", got, err)
			}
			closeFixtureClient(t, client)
		})
	}
}

func TestDirectAdapterRefusesReplacementAndStaleLease(t *testing.T) {
	permit := func(context.Context) error { return nil }
	for _, mode := range []string{"replacement owner", "stale lease", "capability absent"} {
		t.Run(mode, func(t *testing.T) {
			instance, lease := ownerID, uint64(generation)
			wantOutcome, wantErr := backend.Unknown, sessionview.ErrIdentity
			switch mode {
			case "replacement owner":
				instance = otherID
			case "stale lease":
				lease++
				wantOutcome, wantErr = backend.NotSubmitted, sessionview.ErrStaleController
			case "capability absent":
				wantOutcome, wantErr = backend.NotSubmitted, sessionview.ErrUnsupported
			}
			a := directAdapterFixture(t, identity, lease)
			socket := startPeer(t, func(p peer) {
				if mode == "capability absent" {
					p.helloFeatures(instance, "control", "receipts", "submit", "queue")
				} else {
					p.helloFeatures(instance, "control", "receipts", "submit_direct")
				}
				if mode != "replacement owner" {
					p.bind()
				}
				p.wantClose()
			})
			client := dialFixture(t, socket, instance)
			var controller sessionview.Controller
			if mode != "replacement owner" {
				controller = directController(t, client)
			}
			got, err := a.DispatchClient(t.Context(), identity, client, controller, permit)
			if !errors.Is(err, wantErr) || got != directResultOf(wantOutcome) {
				t.Fatalf("refusal = %+v, %v", got, err)
			}
			closeFixtureClient(t, client)
		})
	}
}

func TestGuardedDirectAdapterRecoversWithoutCurrentOffer(t *testing.T) {
	revision := strings.Repeat("c", 64)
	withdrawn := errors.New("fixture guarded admission withdrawn")
	for _, mode := range []string{"authority lost after pending", "reply lost"} {
		t.Run(mode, func(t *testing.T) {
			a := directAdapterFixture(t, identity, generation, revision)
			socket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "control", "receipts", "submit", "submit_direct", "select_primary")
				p.reply(directState(revision, revision))
				p.bind()
				p.want(directSubmitFrameFor(a))
				if mode == "authority lost after pending" {
					p.reply(directReply(a, sessionview.Pending, 0, ""))
					p.wantClose()
				}
			})
			client := dialFixture(t, socket, ownerID)
			state, err := client.NextState(t.Context())
			if err != nil || state.ProtectedDirectRevision != revision || state.Sequence != 11 {
				t.Fatalf("initial protected offer = %+v, %v", state, err)
			}
			controller := directController(t, client)
			checks := 0
			result, err := a.DispatchClient(t.Context(), identity, client, controller, func(context.Context) error {
				checks++
				if mode == "authority lost after pending" && checks == 2 {
					return withdrawn
				}
				return nil
			})
			var saved sessionview.DirectReceipt
			if mode == "authority lost after pending" {
				saved = sessionview.DirectReceipt{Request: a.request, Status: sessionview.Pending, Scoped: true}
				if !errors.Is(err, withdrawn) || result.Outcome != backend.Unknown || result.Native != saved || checks != 2 {
					t.Fatalf("withdrawn dispatch = %+v, %v, checks=%d", result, err, checks)
				}
				closeFixtureClient(t, client)
			} else if !errors.Is(err, io.EOF) || result != directResultOf(backend.Unknown) || checks != 2 {
				t.Fatalf("lost guarded reply = %+v, %v, checks=%d", result, err, checks)
			}

			lookupSocket := startPeer(t, func(p peer) {
				p.helloFeatures(ownerID, "receipts", "submit_direct")
				p.want(wire{"type": "receipt", "id": requestID})
				p.reply(directReply(a, sessionview.Committed, 12, "input_received"))
				p.wantClose()
			})
			lookup := dialFixture(t, lookupSocket, ownerID)
			lookupChecks := 0
			result, err = a.LookupClient(t.Context(), identity, lookup, saved, func(context.Context) error {
				lookupChecks++
				return nil
			})
			if err != nil || result.Outcome != backend.Accepted || result.Native.Request != a.request ||
				result.Native.Status != sessionview.Committed || result.Native.Sequence != 12 ||
				result.Native.Event != "input_received" || lookupChecks != 2 {
				t.Fatalf("guarded passive recovery = %+v, %v, checks=%d", result, err, lookupChecks)
			}
			closeFixtureClient(t, lookup)
		})
	}
}

func TestGuardedDirectAdapterRejectsChangedSavedRevisionBeforeIO(t *testing.T) {
	revision := strings.Repeat("c", 64)
	a := directAdapterFixture(t, identity, generation, revision)
	changed := a.request
	changed.ProtectedDirectRevision = strings.Repeat("d", 64)
	saved := sessionview.DirectReceipt{Request: changed, Status: sessionview.Pending, Scoped: true}
	socket := startPeer(t, func(p peer) {
		p.helloFeatures(ownerID, "receipts", "submit_direct")
		p.wantClose()
	})
	client := dialFixture(t, socket, ownerID)
	result, err := a.LookupClient(t.Context(), identity, client, saved, func(context.Context) error {
		t.Fatal("mismatched saved revision reached admission")
		return nil
	})
	if !errors.Is(err, sessionview.ErrInvalidInput) || result != directResultOf(backend.Unknown) {
		t.Fatalf("mismatched saved revision = %+v, %v", result, err)
	}
	closeFixtureClient(t, client)
}

func TestBindDirectRequiresStrictOptionalRevision(t *testing.T) {
	target := Target{Identity: identity, OwnerInstance: ownerID}
	attempt := Attempt{Identity: identity, OwnerInstance: ownerID,
		Request: backend.SendRequest{ClientUserMessageID: requestID, Message: prompt}}
	watermark := sessionview.DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
	for _, revisions := range [][]string{{""}, {strings.Repeat("A", 64)}, {strings.Repeat("a", 63)},
		{revisionForTest(), revisionForTest()}} {
		if got, err := BindDirect(target, attempt, generation, watermark, revisions...); !errors.Is(err, sessionview.ErrInvalidInput) || got != nil {
			t.Fatalf("invalid revisions %q = %+v, %v", revisions, got, err)
		}
	}
}

func revisionForTest() string { return strings.Repeat("c", 64) }

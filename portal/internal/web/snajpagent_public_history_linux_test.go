//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const (
	publicGatewayCanary = "gateway-fixture-canary"
	publicLoginCanary   = "login-fixture-canary"
)

func TestSnajpagentPublicHistoryNativePlainIsDisplayOnly(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		qualified, typed, managed bool
		seq                       uint64
		allowed                   bool
	}{
		{name: "qualified plain", qualified: true, typed: true, seq: 10, allowed: true},
		{name: "unknown user", qualified: true, seq: 10},
		{name: "legacy cannot label", typed: true, seq: 10},
		{name: "cannot relabel managed", qualified: true, typed: true, managed: true, seq: 10},
		{name: "cannot relabel initial", qualified: true, typed: true, seq: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := history.Row{ID: fmt.Sprintf("event/%d/input_received", tc.seq), Role: "user", Text: "Masked fixture input",
				Input: history.ProtectedTurnInput{Sequence: tc.seq, NativePlain: tc.typed}}
			source := snajpagentPublicHistorySource{initialSequence: 2, nativePlain: tc.qualified,
				Source: protectedHistorySourceFunc(func(context.Context, history.PageRequest) (history.NativePage, error) {
					return history.NativePage{Rows: []history.Row{row}}, nil
				}),
			}
			if tc.managed {
				source.inputs = map[uint64]snajpagentPublicInput{tc.seq: {}}
			}
			page, err := source.ReadHistoryPage(t.Context(), history.PageRequest{})
			if tc.allowed {
				if err != nil || len(page.Rows) != 1 || page.Rows[0] != row {
					t.Fatalf("proved masked row rejected: %v", err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || len(page.Rows) != 0 {
				t.Fatalf("unproved or relabeled row escaped: %v", err)
			}
		})
	}
}

func TestSnajpagentUpdateHistoryBeforeFirstSuccessorTurn(t *testing.T) {
	var lead snajpagentHistoryLead
	var state sessionview.State
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{Sequence: 11}}
	for _, kind := range []snajpagentPublicWitnessKind{snajpagentPublicHistoryStartup, snajpagentPublicRoomStartup} {
		lead.publicWriters = nil
		if lead.hasPublicStartup(kind, state, 5) {
			t.Fatal("original launch still needs a completed turn")
		}
		lead.publicWriters = &sessionlaunch.WriterContinuity{Incoming: &seal, FirstInput: sessionview.Receipt{Sequence: 5}}
		if !lead.hasPublicStartup(kind, state, 5) || lead.hasPublicStartup(kind, state, 6) {
			t.Fatal("the predecessor must cover the exact original Submit")
		}
		lead.publicWriters.Incoming = nil
		if lead.hasPublicStartup(kind, state, 5) {
			t.Fatal("missing handoff admitted")
		}
	}
}

func TestSnajpagentPublicInputWitnessBindsAcceptedOrdinarySend(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 1, StartTicks: 1, BootID: "12345678-2222-4222-8222-123456789012"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-fixture", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: owner.SessionID,
	}
	lead := &snajpagentHistoryLead{
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref},
			receiptSHA256: strings.Repeat("c", 64)},
		custody: sessionlaunch.LeadCustody{Owner: owner},
		receipt: snajpagentCreationReceipt{ReceiptID: strings.Repeat("d", 64)},
	}
	delivery := snajpagentDirectDelivery{
		key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: "12345678-2222-4222-8222-123456789012"},
		access: snajpagentDirectAccess{Owner: owner},
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
			ExpectedReceiptSHA256: lead.audience.receiptSHA256},
		intent: snajpagentDirectIntent{
			Recipient: ref, BrowserID: "12345678-2222-4222-8222-123456789012", Text: "Later synthetic input " + publicGatewayCanary + " and " + publicLoginCanary,
			Selection: strings.Repeat("a", 64),
			Frontier:  sessionview.DirectWatermark{Sequence: 125, End: 6400, SHA256: strings.Repeat("e", 64)},
		},
	}
	row := delivery.reservation(strings.Repeat("1", 32), 7)
	row.InputIssued = true
	request, err := delivery.directRequest(row, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	row.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{
		Request: request, Status: sessionview.Committed, Scoped: true, Sequence: 126, Event: "input_received",
	}, request)
	if err != nil {
		t.Fatal(err)
	}
	_, receipt, err := snajpagentPublicDirectReceipt(lead, row)
	input, seq := snajpagentPublicPlainDirectInput(row), receipt.Sequence
	if err != nil || seq != 126 || input.claim != *row.Claim || input.predecessor != row.Intent.Frontier {
		t.Fatalf("committed later input evidence: seq=%d, error=%v", seq, err)
	}
	t.Run("sealed predecessor", func(t *testing.T) {
		current := owner
		current.InstanceID = strings.Repeat("c", 32)
		current.PID++
		seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: owner, Sequence: 126, End: 6800, SHA256: strings.Repeat("f", 64),
		}}
		resumed := *lead
		resumed.custody.Owner = current
		if _, _, err := snajpagentPublicDirectReceipt(&resumed, row); err == nil {
			t.Fatal("old input attributed to successor")
		}
		resumed.publicWriters = &sessionlaunch.WriterContinuity{Owner: current, FirstOwner: owner, Incoming: &seal,
			Intervals: []sessionlaunch.WriterInterval{{Owner: owner, Outgoing: &seal}, {Owner: current, Incoming: &seal}}}
		for i := 0; i < 2; i++ {
			_, got, err := snajpagentPublicDirectReceipt(&resumed, row)
			if err != nil || got != receipt {
				t.Fatal("settled predecessor input did not retain its receipt")
			}
		}
		pending := row
		pending.InputProof = inputdelivery.ManagedInputProof{}
		if _, _, err := snajpagentPublicDirectReceipt(&resumed, pending); err == nil {
			t.Fatal("unsettled predecessor lookup admitted")
		}
		seal.Sequence, seal.End, seal.SHA256 = 125, 6400, row.Intent.Frontier.SHA256
		if _, _, err := snajpagentPublicDirectReceipt(&resumed, row); err == nil {
			t.Fatal("old issuer crossed the handoff")
		}
	})
	first := inputdelivery.ManagedTextSHA256("Initial synthetic input " + publicGatewayCanary + " and " + publicLoginCanary)
	want := planDigest(fmt.Sprintf("3:%s\n126:6400:%s:%s\n127:6800:%s:%s\n", first,
		row.Intent.Frontier.SHA256, row.Intent.TextSHA256, strings.Repeat("f", 64), strings.Repeat("b", 64)))
	later := snajpagentPublicInput{predecessor: inputdelivery.ManagedFrontier{End: 6800, SHA256: strings.Repeat("f", 64)},
		textSHA256: strings.Repeat("b", 64)}
	if got := snajpagentPublicInputDigest(3, first, map[uint64]snajpagentPublicInput{127: later, seq: input}); got != want {
		t.Fatal("input witness does not bind the exact canonical ordered prefix")
	}
	t.Run("mounted masked inputs and source publication", func(t *testing.T) {
		testSnajpagentPublicMaskedInputsHTTP(t, ref, row, input)
	})
	lead.custody = sessionlaunch.LeadCustody{Owner: owner, Phase: sessionlaunch.InputProved,
		Input: sessionview.Receipt{RequestID: row.Claim.RequestID, Status: sessionview.Committed, Event: "input_received", Sequence: 3},
		Spec:  sessionlaunch.Spec{InitialOperationID: row.Claim.RequestID}}
	lead.originalBinding.Revision = 3
	lead.receipt.Request = snajpagentNewRequest{Kind: "new", InitialInput: snajpagentInitialInput{
		Text: "Synthetic initial input", WireSHA256: planDigest("Synthetic initial input"),
	}}
	t.Run("delivery outside public coverage", func(t *testing.T) {
		for _, kind := range []string{"files", "composer", "wrong owner"} {
			t.Run(kind, func(t *testing.T) {
				ctx := t.Context()
				root := t.TempDir()
				if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(root, ref.Session.Workspace)), 0700); err != nil {
					t.Fatal(err)
				}
				store, err := inputdelivery.ProvisionManaged(ctx, root, inputdelivery.ManagedProvisionScope{
					WorkspaceName: "fixture", Workspace: ref.Session.Workspace, StoreVersion: 2,
				}, func(_ context.Context, run func() error) error { return run() },
					func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close(context.WithoutCancel(ctx))
				fixture := delivery
				fixture.intent.Files = &snajpagentDirectFiles{PrivateInputSHA256: strings.Repeat("d", 64),
					CaptionSHA256: strings.Repeat("e", 64), IDs: []string{"fixture-file"}}
				if kind == "wrong owner" {
					fixture.access.Owner.PID++
				}
				reserved := fixture.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
				if kind == "composer" {
					reserved.Key.Kind, reserved.Intent.Mode = inputdelivery.ManagedComposer, inputdelivery.ManagedComposer
					reserved.Intent.ComposerAction = inputdelivery.ComposerEnqueue
					reserved.Intent.Detail, err = json.Marshal(snajpagentComposerDetail{Schema: 1,
						Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
						ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256})
					if err != nil {
						t.Fatal(err)
					}
				}
				issued := reserved
				issued.InputIssued = true
				admit := func(context.Context, inputdelivery.ManagedAttempt) error { return nil }
				if won, err := store.CAS(ctx, nil, reserved, admit); err != nil || !won {
					t.Fatalf("reserve fixture delivery: %v", err)
				}
				if won, err := store.CAS(ctx, &reserved, issued, admit); err != nil || !won {
					t.Fatalf("issue fixture delivery: %v", err)
				}
				accepted := issued
				if kind == "composer" {
					accepted.InputProof = inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted,
						RequestID: issued.Claim.RequestID, Sequence: 127, Event: "future_turn_queued",
						Detail: json.RawMessage(`{"diagnostic":"","schema":1}`)}
				} else {
					request, err := fixture.directRequest(issued, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
					if err != nil {
						t.Fatal(err)
					}
					accepted.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{
						Request: request, Status: sessionview.Committed, Scoped: true, Sequence: 126, Event: "input_received",
					}, request)
					if err != nil {
						t.Fatal(err)
					}
				}
				if won, err := store.CAS(ctx, &issued, accepted, admit); err != nil || !won {
					t.Fatalf("accept fixture delivery: %v", err)
				}
				_, _, err = readSnajpagentPublicInputs(ctx, lead, history.Watermark{Sequence: 131}, store, nil)
				if outside := errors.Is(err, errSnajpagentPublicHistoryDelivery); outside != (kind != "wrong owner") || err == nil {
					t.Fatalf("wrong refusal classification: %v", err)
				}
			})
		}
	})
	t.Run("pending plain Direct after a lost reply", func(t *testing.T) {
		testSnajpagentPublicPendingDirect(t, lead, row, request)
	})
	row.InputProof.Sequence++
	if _, _, err := snajpagentPublicDirectReceipt(lead, row); err == nil {
		t.Fatal("commit at a different frontier was accepted")
	}
}

func testSnajpagentPublicPendingDirect(t *testing.T, lead *snajpagentHistoryLead, accepted inputdelivery.ManagedAttempt, request sessionview.DirectRequest) {
	t.Helper()
	ctx := t.Context()
	ref := lead.audience.handle.Conversation
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(root, ref.Session.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := inputdelivery.ProvisionManaged(ctx, root, inputdelivery.ManagedProvisionScope{
		WorkspaceName: "fixture", Workspace: ref.Session.Workspace, StoreVersion: 2,
	}, func(_ context.Context, run func() error) error { return run() },
		func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
		t.Helper()
		if won, err := store.CAS(ctx, prior, next, func(context.Context, inputdelivery.ManagedAttempt) error { return nil }); err != nil || !won {
			t.Fatalf("save fixture: won=%t error=%v", won, err)
		}
	}
	issued := accepted
	issued.InputProof = inputdelivery.ManagedInputProof{}
	reserved := issued
	reserved.InputIssued = false
	save(nil, reserved)
	save(&reserved, issued)
	pending := issued
	pending.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{
		Request: request, Status: sessionview.Pending, Scoped: true,
	}, request)
	if err != nil {
		t.Fatal(err)
	}
	save(&issued, pending)
	bound := history.Watermark{Sequence: 131, End: 7800, SHA256: strings.Repeat("d", 64)}
	initialDigest := planDigest(fmt.Sprintf("3:%s\n", lead.receipt.Request.InitialInput.WireSHA256))
	commitDigest := planDigest(fmt.Sprintf("3:%s\n126:6400:%s:%s\n", lead.receipt.Request.InitialInput.WireSHA256,
		request.Watermark.SHA256, request.TextSHA256))
	var recovered snajpagentPublicInputRecovery
	for _, tc := range []struct {
		name, digest  string
		status        sessionview.ReceiptStatus
		wrongCut      bool
		atPredecessor bool
	}{
		{"committed exact input", commitDigest, sessionview.Committed, false, false},
		{"native still pending", initialDigest, sessionview.Pending, false, false},
		{"missing native receipt", initialDigest, sessionview.Unknown, false, false},
		{"changed predecessor", "", sessionview.Committed, true, false},
		{"commit outside the cut", initialDigest, sessionview.Committed, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
					initialInputFrame{"type": "capabilities", "version": 1, "session": request.Owner.SessionID, "instance": request.Owner.InstanceID,
						"features": []string{"observe", "receipts", sessionview.DirectSubmitCapability}}); err != nil {
					return err
				}
				reply := initialInputFrame{"type": "result", "id": request.RequestID, "status": tc.status}
				if tc.status != sessionview.Unknown {
					watermark := request.Watermark
					if tc.wrongCut {
						watermark.End++
					}
					reply["operation"] = sessionview.DirectSubmitCapability
					reply["expected"] = initialInputFrame{"session": request.Owner.SessionID, "instance": request.Owner.InstanceID,
						"generation": request.Generation, "watermark": watermark, "text_sha256": request.TextSHA256}
				}
				if tc.status == sessionview.Committed {
					reply["seq"], reply["event"], reply["draft_cleared"] = 126, "input_received", 0
				}
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": request.RequestID}, reply); err != nil {
					return err
				}
				return w.closed()
			})
			recovery := snajpagentPublicInputRecovery{connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
				client, err := sessionview.Dial(ctx, socket, request.Owner)
				return client, context.Context.Err, err
			}}
			cut := bound
			if tc.atPredecessor {
				cut = history.Watermark(request.Watermark)
			}
			inputs, digest, err := readSnajpagentPublicInputs(ctx, lead, cut, store, &recovery)
			awaitInitialInputPeer(t, done)
			if tc.wrongCut {
				if err == nil {
					t.Fatal("mismatched original frontier proved a public input")
				}
				return
			}
			if err != nil || digest != tc.digest || (len(inputs) == 1) != (tc.digest == commitDigest) {
				t.Fatalf("passive Direct digest: rows=%d error=%v", len(inputs), err)
			}
			if current, err := store.Claimed(ctx, *pending.Claim); err != nil || !reflect.DeepEqual(current, pending) {
				t.Fatalf("History changed the original Direct attempt: %v", err)
			}
			if tc.digest == commitDigest {
				recovered = recovery
			}
		})
	}
	proof := recovered.proofs[*pending.Claim]
	if !proof.matches(pending) || !proof.matches(accepted) {
		t.Fatal("the pending claim or identical promotion did not bind to publication")
	}
	changed := accepted
	changed.Intent.ControllerGeneration++
	if proof.matches(changed) {
		t.Fatal("a changed Direct attempt bound to the recovered proof")
	}
}

func TestSnajpagentPublicInputWitnessBindsAcceptedSteer(t *testing.T) {
	ctx := t.Context()
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32), PID: 13,
		StartTicks: 99, BootID: "12345678-2222-4222-8222-123456789012"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-fixture", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: owner.SessionID,
	}
	origin, requestID, turn := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	config := strings.Repeat("a", 64)
	lead := &snajpagentHistoryLead{
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref}, receiptSHA256: strings.Repeat("c", 64)},
		custody: sessionlaunch.LeadCustody{Owner: owner, Phase: sessionlaunch.InputProved,
			Input: sessionview.Receipt{RequestID: origin, Status: sessionview.Committed, Event: "input_received", Sequence: 3},
			Spec:  sessionlaunch.Spec{InitialOperationID: origin, Worker: supervisor.WorkerRequest{ConfigDigest: config}}},
		receipt: snajpagentCreationReceipt{ReceiptID: strings.Repeat("d", 64),
			Request: snajpagentNewRequest{Kind: "new", HostProvider: "gateway-fixture", Profile: providerconfig.Gateway, Model: "test-model", Effort: "high",
				InitialInput: snajpagentInitialInput{Text: "Synthetic initial input", WireSHA256: planDigest("Synthetic initial input")}}},
	}
	lead.originalBinding.Revision = 4
	detail, err := json.Marshal(snajpagentComposerDetail{Schema: 1, Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
		ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256,
		Settings: snajpagentSavedSelection{ConfigDigest: config, HostProvider: "gateway-fixture", Provider: string(providerconfig.Gateway),
			Model: "test-model", Effort: "high"}})
	if err != nil {
		t.Fatal(err)
	}
	const wire = "//fixture command"
	const external = "23456789-2222-4222-8222-123456789012"
	reserved := inputdelivery.ManagedAttempt{
		Schema: 1, Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: external},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: requestID},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: inputdelivery.ComposerSteer,
			Caller: ref.Member, Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: 4, ControllerGeneration: 7,
			Selection: strings.Repeat("b", 64), Operation: external, Wire: wire, TurnID: turn, TextSHA256: planDigest(wire), Detail: detail,
			Frontier: inputdelivery.ManagedFrontier{Sequence: 11, End: 6400, SHA256: strings.Repeat("e", 64)}},
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(root, ref.Session.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := inputdelivery.ProvisionManaged(ctx, root, inputdelivery.ManagedProvisionScope{
		WorkspaceName: "fixture", Workspace: ref.Session.Workspace, StoreVersion: 2,
	}, func(_ context.Context, run func() error) error { return run() },
		func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	admit := func(context.Context, inputdelivery.ManagedAttempt) error { return nil }
	save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
		t.Helper()
		if won, err := store.CAS(ctx, prior, next, admit); err != nil || !won {
			t.Fatalf("save fixture: won=%t error=%v", won, err)
		}
	}
	save(nil, reserved)
	issued := reserved
	issued.InputIssued = true
	save(&reserved, issued)
	bound := history.Watermark{Sequence: 20, End: 8000, SHA256: strings.Repeat("d", 64)}
	if _, _, err := readSnajpagentPublicInputs(ctx, lead, bound, store, nil); err == nil {
		t.Fatal("unproved Steer supplied public history")
	}
	accepted := issued
	accepted.InputProof, err = snajpagentComposerProof(issued, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
		RequestID: requestID, Status: sessionview.Committed, Sequence: 15, Event: "steering_added",
	}})
	if err != nil {
		t.Fatal(err)
	}
	pending := issued
	pending.InputProof, err = snajpagentComposerProof(issued, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
		RequestID: requestID, Status: sessionview.Pending,
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := planDigest(fmt.Sprintf("3:%s\nsteer:15:%s:%s:%s\n", lead.receipt.Request.InitialInput.WireSHA256, turn, requestID, planDigest(wire[1:])))
	initialDigest := planDigest(fmt.Sprintf("3:%s\n", lead.receipt.Request.InitialInput.WireSHA256))
	var recovered snajpagentPublicInputRecovery
	pendingSaved := false
	for _, tc := range []struct {
		name, ownerInstance, replyTurn string
		status                         sessionview.ReceiptStatus
		seq                            uint64
		digest                         string
		issuedOnly                     bool
	}{
		{"committed before Pending saved", owner.InstanceID, turn, sessionview.Committed, 15, want, true},
		{"missing before Pending saved", owner.InstanceID, "", sessionview.Unknown, 0, initialDigest, true},
		{"committed", owner.InstanceID, turn, sessionview.Committed, 15, want, false},
		{"definitely pending", owner.InstanceID, turn, sessionview.Pending, 0, initialDigest, false},
		{"after pinned cut", owner.InstanceID, turn, sessionview.Committed, 21, initialDigest, false},
		{"wrong turn", owner.InstanceID, origin, sessionview.Committed, 15, "", false},
		{"wrong owner", origin, turn, sessionview.Committed, 15, "", false},
		{"missing proof", owner.InstanceID, "", sessionview.Unknown, 0, "", false},
	} {
		saved := pending
		if tc.issuedOnly {
			saved = issued
		} else if !pendingSaved {
			save(&issued, pending)
			pendingSaved = true
		}
		t.Run(tc.name, func(t *testing.T) {
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
					initialInputFrame{"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": tc.ownerInstance,
						"features": []string{"observe", "receipts", "steer"}}); err != nil {
					return err
				}
				if tc.ownerInstance != owner.InstanceID {
					return w.closed()
				}
				reply := initialInputFrame{"type": "result", "id": requestID, "status": tc.status}
				if tc.replyTurn != "" {
					reply["turn_id"] = tc.replyTurn
				}
				if tc.status == sessionview.Committed {
					reply["seq"], reply["event"], reply["draft_cleared"] = tc.seq, "steering_added", 0
				}
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": requestID}, reply); err != nil {
					return err
				}
				return w.closed()
			})
			connects := 0
			recovery := snajpagentPublicInputRecovery{
				connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
					connects++
					current, err := store.Claimed(ctx, *saved.Claim)
					if err != nil || !reflect.DeepEqual(current, saved) {
						return nil, nil, fmt.Errorf("lookup did not use the closed scan's original claim: %v", err)
					}
					client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
					return client, context.Context.Err, err
				},
			}
			inputs, digest, err := readSnajpagentPublicInputs(ctx, lead, bound, store, &recovery)
			if connects != 1 {
				t.Fatalf("expected one passive lookup connection, got %d: %v", connects, err)
			}
			awaitInitialInputPeer(t, done)
			if tc.digest == "" {
				if err == nil {
					t.Fatal("an inexact passive proof was accepted")
				}
				return
			}
			if err != nil || digest != tc.digest || (len(inputs) == 1) != (tc.digest == want) {
				t.Fatalf("passive Steer digest: rows=%d error=%v", len(inputs), err)
			}
			if current, err := store.Claimed(ctx, *saved.Claim); err != nil || !reflect.DeepEqual(current, saved) {
				t.Fatalf("History changed the original pending claim: %v", err)
			}
			if tc.digest == want {
				proof := recovery.proofs[*saved.Claim]
				if !proof.matches(saved) || !proof.matches(accepted) {
					t.Fatal("original claim or identical promotion did not bind to publication")
				}
				if !tc.issuedOnly {
					recovered = recovery
				}
			}
		})
	}
	for _, ownerChanged := range []bool{false, true} {
		name := "timed out exact lookup"
		if ownerChanged {
			name = "timed out lookup after owner loss"
		}
		t.Run(name, func(t *testing.T) {
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
					initialInputFrame{"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
						"features": []string{"observe", "receipts", "steer"}}); err != nil {
					return err
				}
				if err := w.expect(initialInputFrame{"type": "receipt", "id": requestID}); err != nil {
					return err
				}
				return w.closed()
			})
			checks := 0
			recovery := snajpagentPublicInputRecovery{connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
				client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
				return client, func(ctx context.Context) error {
					checks++
					if ownerChanged && checks > 1 {
						return sessionview.ErrIdentity
					}
					return ctx.Err()
				}, err
			}}
			inputs, digest, err := readSnajpagentPublicInputs(ctx, lead, bound, store, &recovery)
			if checks == 0 {
				t.Fatalf("no exact peer admitted: %v", err)
			}
			awaitInitialInputPeer(t, done)
			if len(inputs) != 0 || digest != "" || checks != 2 || ctx.Err() != nil {
				t.Fatal("lookup timeout supplied input evidence or escaped its own deadline")
			}
			proof := recovery.proofs[*pending.Claim]
			if ownerChanged {
				if !errors.Is(err, sessionview.ErrIdentity) || errors.Is(err, errSnajpagentPublicHistoryLookupTimeout) {
					t.Fatalf("owner loss was marked retryable: %v", err)
				}
				return
			}
			if !errors.Is(err, errSnajpagentPublicHistoryLookupTimeout) || !proof.matches(pending) || proof.matches(accepted) {
				t.Fatalf("timeout did not retain only the original proof: %v", err)
			}
		})
	}
	if len(recovered.proofs) == 0 {
		// The committed Pending subtest may be excluded by -run.
		return
	}
	inputs := map[uint64]snajpagentPublicInput{}
	input, err := snajpagentPublicSteerInput(lead, accepted)
	if err != nil {
		t.Fatal(err)
	}
	inputs[15] = input
	t.Run("Steer after a team model change", func(t *testing.T) {
		changed := *lead
		changed.receipt.Request.Model = "launch-model"
		changed.receipt.Request.Effort = "low"
		changed.publicLaunchConfig = []byte("[agent]\n[model-limit codex-lb/test-model]\nreasoning_efforts = [\"high\"]\n")
		if _, err := snajpagentPublicSteerInput(&changed, accepted); err == nil {
			t.Fatal("unselectable worker accepted a change")
		}
		changed.custody.Spec.Worker.FixedPrimarySelection = true
		if got, err := snajpagentPublicSteerInput(&changed, accepted); err != nil || got != input {
			t.Fatal("lost the verified selection", err)
		}
		for _, mismatch := range []string{"codex-lb/other", "codex/test-model", "codex-lb/test-model"} {
			changed.publicLaunchConfig = []byte("[agent]\n[model-limit " + mismatch + "]\nreasoning_efforts = [\"low\"]\n")
			if _, err := snajpagentPublicSteerInput(&changed, accepted); err == nil {
				t.Fatal("out-of-menu steer accepted")
			}
		}
	})

	native := history.Row{ID: "event/15/steering_added", Role: "user", Text: "Masked native Steer",
		Input: history.ProtectedTurnInput{Sequence: 15}}
	source := snajpagentPublicHistorySource{Source: protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
		return history.NativePage{Target: req.Target, Watermark: req.Watermark, Rows: []history.Row{
			{ID: "event/3/input_received", Role: "user", Text: "Masked original input", Input: history.ProtectedTurnInput{Sequence: 3}},
			native,
		}}, nil
	}), store: store, lead: lead, inputs: inputs, initialSequence: 3, recovered: recovered.proofs}
	read := func(wantOK bool) {
		t.Helper()
		page, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: bound})
		if wantOK && (err != nil || len(page.Rows) != 2 || page.Rows[1] != native || page.Rows[0].Text != "Masked original input") {
			t.Fatalf("exact masked Steer unavailable: %v", err)
		}
		if !wantOK && err == nil {
			t.Fatal("changed claim supplied public History")
		}
	}
	read(true)
	native.ID = "event/15/input_received"
	read(false)
	native.ID = "event/15/steering_added"
	save(&pending, accepted)
	read(true) // Check delivery promoted precisely the same proof during the read.
	retired := accepted
	retired.Retired = true
	save(&accepted, retired)
	read(false)
	for name, mutate := range map[string]func(*inputdelivery.ManagedAttempt){
		"wrong turn":    func(r *inputdelivery.ManagedAttempt) { r.InputProof.TurnID = strings.Repeat("4", 32) },
		"wrong binding": func(r *inputdelivery.ManagedAttempt) { r.Intent.BindingRevision++ },
		"wrong owner": func(r *inputdelivery.ManagedAttempt) {
			claim := *r.Claim
			claim.InstanceID = strings.Repeat("4", 32)
			r.Claim = &claim
		},
		"before frontier": func(r *inputdelivery.ManagedAttempt) { r.InputProof.Sequence = 9 },
		"queued":          func(r *inputdelivery.ManagedAttempt) { r.Intent.ComposerAction = inputdelivery.ComposerEnqueue },
	} {
		t.Run(name, func(t *testing.T) {
			crossed := accepted
			mutate(&crossed)
			if _, err := snajpagentPublicSteerInput(lead, crossed); err == nil {
				t.Fatal("crossed Steer accepted")
			}
		})
	}
}

func testSnajpagentPublicMaskedInputsHTTP(t *testing.T, ref agentbackend.ConversationRef, row inputdelivery.ManagedAttempt, input snajpagentPublicInput) {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedPath(root, ref.Session.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := inputdelivery.CreateManaged(ctx, root, ref.Session.Workspace, func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	reserved, issued := row, row
	reserved.InputIssued, reserved.InputProof = false, inputdelivery.ManagedInputProof{}
	issued.InputProof = inputdelivery.ManagedInputProof{}
	admit := func(context.Context, inputdelivery.ManagedAttempt) error { return nil }
	for i, step := range []struct {
		prior *inputdelivery.ManagedAttempt
		next  inputdelivery.ManagedAttempt
	}{{nil, reserved}, {&reserved, issued}, {&issued, row}} {
		if won, err := store.CAS(ctx, step.prior, step.next, admit); err != nil || !won {
			t.Fatalf("store exact committed delivery at step %d: won=%t, err=%v", i, won, err)
		}
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
	view := history.View{Identity: id, Conversation: ref, Status: "idle",
		Watermark: history.Watermark{Sequence: 131, End: 6800, SHA256: strings.Repeat("d", 64)}}
	strict, err := history.NewReader(view, protectedHistorySourceFunc(func(context.Context, history.PageRequest) (history.NativePage, error) {
		return history.NativePage{}, history.ErrProtectedCoverage
	}), [32]byte{1})
	if err != nil {
		t.Fatal(err)
	}
	// The paired native reader supplies these masked strings after validating
	// the exact input digest. Keep the synthetic raw Direct wire in the store.
	const maskedInitial = "Initial synthetic input <redacted:secret> and <redacted:secret>"
	const maskedDirect = "Later synthetic input <redacted:secret> and <redacted:secret>"
	publicSource := snajpagentPublicHistorySource{Source: protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
		return history.NativePage{Target: req.Target, Watermark: req.Watermark, Rows: []history.Row{
			{ID: "event/3/input_received", Role: "user", Text: maskedInitial, Input: history.ProtectedTurnInput{Sequence: 3}},
			{ID: "event/126/input_received", Role: "user", Text: maskedDirect, Input: history.ProtectedTurnInput{Sequence: 126}},
		}}, nil
	}), store: store, inputs: map[uint64]snajpagentPublicInput{126: input}, initialSequence: 3}
	for _, change := range []string{"unchanged", "config replacement", "login replacement", "preferred login appeared", "gateway replacement", "gateway target replacement", "witness replacement", "strict selected during public read"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			server := &Server{config: Config{AuthorityDir: root}}
			grant := &snajpagentHistoryGrant{ctx: t.Context()}
			auth := filepath.Join(root, "auth")
			if err := os.Mkdir(auth, 0700); err != nil {
				t.Fatal(err)
			}
			var stat unix.Stat_t
			if err := unix.Lstat(auth, &stat); err != nil {
				t.Fatal(err)
			}
			dir := sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino}
			config, login := filepath.Join(root, "frozen.ini"), filepath.Join(auth, "codex.json")
			gatewayFile := filepath.Join(root, "gateway-key")
			gatewayPath := gatewayFile
			if change == "gateway target replacement" {
				gatewayPath = filepath.Join(root, "gateway-link")
				if err := os.Symlink(gatewayFile, gatewayPath); err != nil {
					t.Fatal(err)
				}
			}
			reader := snajpagentPublicHistoryReader{executable: "/fixture/reader", witness: snajpagentPublicHistoryWitness{
				Schema: 1, OwnerSHA256: strings.Repeat("e", 64), AuthRevisionSHA256: strings.Repeat("f", 64)}}
			witness, err := json.Marshal(reader.witness)
			if err != nil {
				t.Fatal(err)
			}
			const syntheticGateway = "synthetic gateway"
			for path, data := range map[string][]byte{config: []byte("synthetic configuration"), login: []byte("synthetic login"),
				gatewayFile: []byte(syntheticGateway),
				filepath.Join(root, snajpagentPublicHistoryWitnessName): append(witness, '\n')} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			public, err := history.NewReader(view, publicSource, snajpagentPublicHistoryCursorKey([32]byte{1}, reader))
			if err != nil {
				t.Fatal(err)
			}
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			transport := newSnajpagentHistoryTransport(w)
			var files snajpagentPublicHistoryFiles
			var selected bool
			page := &snajpagentProtectedHistoryPage{Reader: strict, ctx: ctx, paging: true, turns: true,
				readPublic: func(_ context.Context, cursor backend.HistoryCursor, _ *history.ReadStep) (backend.TranscriptPage, error) {
					files, err = sampleSnajpagentPublicHistoryFiles(config, gatewayPath, auth, dir)
					if err != nil {
						return backend.TranscriptPage{}, err
					}
					page, err := public.ReadPage(ctx, id, cursor)
					selected = err == nil
					return page, err
				}, publish: func(_ bool, _ *backend.TranscriptPage) error {
					path := map[string]string{"config replacement": config, "login replacement": login,
						"preferred login appeared": filepath.Join(auth, "codex.chatgpt.json"),
						"gateway replacement":      gatewayFile, "gateway target replacement": gatewayFile,
						"witness replacement": filepath.Join(root, snajpagentPublicHistoryWitnessName)}[change]
					if path != "" {
						data := "synthetic replacement"
						if path == gatewayFile {
							// Use the original length so a size comparison alone cannot reject the replacement.
							data = strings.Repeat("x", len(syntheticGateway))
						}
						if err := os.WriteFile(path+".pending", []byte(data), 0600); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(path+".pending", path); err != nil {
							t.Fatal(err)
						}
					}
					if change == "strict selected during public read" {
						grant.publicReader.Store(snajpagentStrictHistorySelection)
					}
					if err := transport.boundJSON(ctx); err != nil {
						return err
					}
					server.bindSnajpagentPublicHistoryPublication(transport, grant, reader, files,
						func(context.Context) (snajpagentPublicHistoryWitness, error) {
							return readSnajpagentPublicHistoryWitness(server.config.AuthorityDir, reader.witness.OwnerSHA256)
						})
					transport.Header().Set(snajpagentSendFrontierHeader, "synthetic idle offer")
					return nil
				}}
			const origin = "https://fixture.example"
			handler, err := conversation.NewBackendHandler(conversation.BackendOptions{AllowedOrigins: []string{origin}, Resolver: conversation.BackendResolverFunc(
				func(context.Context, conversation.ResolveRequest) (conversation.BackendTarget, error) {
					return conversation.BackendTarget{Identity: id, Capabilities: conversation.Capabilities{Read: true},
						Operations: backend.Operations{Verify: strict, Page: page}, Release: transport.finish}, nil
				})})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, origin+"/codex/conversations/"+ref.Session.Slug+"/thread/page", nil)
			req.Header.Set("Origin", origin)
			aborted := recordProtectedHistoryAbort(handler, transport, req)
			if !selected || grant.ctx.Err() != nil {
				t.Fatal("public source did not return a page under the same grant")
			}
			if change != "unchanged" {
				var expected *snajpagentPublicHistoryReader
				if change == "strict selected during public read" {
					expected = snajpagentStrictHistorySelection
				}
				if !aborted || w.Body.Len() != 0 || w.flushes != 0 || grant.publicReader.Load() != expected ||
					w.Header().Get(snajpagentPublicHistoryHeader) != "" || w.Header().Get(snajpagentSendFrontierHeader) != "" {
					t.Fatal("source replacement was published or adopted")
				}
				return
			}
			var result backend.TranscriptPage
			if aborted || w.Code != http.StatusOK || grant.publicReader.Load() == nil ||
				w.Header().Get(snajpagentPublicHistoryHeader) != snajpagentPublicHistoryVersion ||
				w.Header().Get(snajpagentSendFrontierHeader) == "" || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
				len(result.Entries) != 2 || result.Entries[0].Text != maskedInitial || result.Entries[1].Text != maskedDirect ||
				strings.Contains(w.Body.String(), publicGatewayCanary) || strings.Contains(w.Body.String(), publicLoginCanary) {
				t.Fatal("HTTP history did not preserve the masked New and Direct input text")
			}
		})
	}
}

func TestSnajpagentPrimaryLeadDisplayScope(t *testing.T) {
	installed := &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{PackageRoot: "/primary"},
		RetainedPairedWriter: &SnajpagentPairedWriter{PackageRoot: "/retained"}}
	s := &Server{}
	s.config.SnajpagentNew = installed
	lead := &snajpagentHistoryLead{}
	lead.custody.Spec.Descriptor.AppStorePath = installed.PairedWriter.PackageRoot
	lead.custody.Spec.Worker = supervisor.WorkerRequest{Member: "lead", Action: supervisor.WorkerStart,
		FixedPrimarySelection: true, NativeTeamFallback: true, ConfigDigest: planDigest("fixture config")}
	lead.receipt.Request = snajpagentNewRequest{Kind: "new", Profile: providerconfig.Gateway, Team: &snajpagentNewTeam{}}
	lead.receipt.Snajpagent = snajpagentCreationIdentity{FixedPrimarySelection: true, NativeTeamFallback: true,
		ConfigDigest: lead.custody.Spec.Worker.ConfigDigest}
	plan := &snajpagentPlanPageSource{}
	if !s.prefersSnajpagentPrimaryLeadDisplay(lead, plan) {
		t.Fatal("original idle primary without Plan did not prefer masked display")
	}
	installed.CheckPlanTransfer = func(ctx context.Context) error { return ctx.Err() }
	if s.prefersSnajpagentPrimaryLeadDisplay(lead, plan) {
		t.Fatal("primary display preference displaced strict Plan coverage")
	}
	installed.CheckPlanTransfer = nil
	installed.PreviousPrimaryWriter = installed.PairedWriter
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: "/fresh"}
	if !s.prefersSnajpagentPrimaryLeadDisplay(lead, plan) {
		t.Fatal("previous primary lost masked display after selecting a new writer")
	}
	installed.SupportsHistoryTimerWakes = func(reader string) bool { return reader == "/reader" }
	lead.custody.Phase = sessionlaunch.InputProved
	lead.binding.State = "ready"
	for _, writer := range []*SnajpagentPairedWriter{installed.PreviousPrimaryWriter, installed.PairedWriter} {
		lead.custody.Spec.Descriptor.AppStorePath = writer.PackageRoot
		if !s.snajpagentTimerDisplayScope(lead, "/reader") || s.snajpagentTimerDisplayScope(lead, "/unqualified") {
			t.Fatalf("primary timer display lost its exact reader check for %s", writer.PackageRoot)
		}
	}
	lead.custody.Spec.Descriptor.AppStorePath = installed.RetainedPairedWriter.PackageRoot
	if s.prefersSnajpagentPrimaryLeadDisplay(lead, plan) || s.snajpagentTimerDisplayScope(lead, "/reader") {
		t.Fatal("idle retained writer received the primary preference")
	}
}

func TestSnajpagentPublicHistoryReaderSelection(t *testing.T) {
	ctx := t.Context()
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: strings.Repeat("a", 32),
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
	view := history.View{Identity: id, Conversation: ref, Status: "idle",
		Watermark: history.Watermark{Sequence: 10, End: 6400, SHA256: strings.Repeat("b", 64)}}
	strictKey := [32]byte{1}
	strictReads, publicReads := 0, 0
	strictErr := history.ErrProtectedCoverage
	stub := func(reads *int, readError *error) protectedHistorySourceFunc {
		return func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			(*reads)++
			if readError != nil && *readError != nil {
				return history.NativePage{}, *readError
			}
			page := history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{
				{ID: strings.Repeat("c", 32) + "/0", Role: "assistant", Text: "Synthetic answer [masked]"},
			}}
			if req.Before == view.Watermark.Sequence+1 {
				page.More, page.NextBefore = true, 6
			}
			return page, nil
		}
	}
	strict, err := history.NewReader(view, stub(&strictReads, &strictErr), strictKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := history.NewReader(view, stub(&publicReads, nil), snajpagentPublicHistoryCursorKey(strictKey, snajpagentPublicHistoryReader{executable: "/fixture/reader"}))
	if err != nil {
		t.Fatal(err)
	}
	readPublic := func(_ context.Context, cursor backend.HistoryCursor, _ *history.ReadStep) (backend.TranscriptPage, error) {
		return public.ReadPage(ctx, id, cursor)
	}
	page := &snajpagentProtectedHistoryPage{Reader: strict, ctx: ctx, paging: true, turns: true,
		readPublic: readPublic, publish: func(bool, *backend.TranscriptPage) error { return nil }}

	// A first closed turn can lose its v4 projection before any strict page
	// was primed. Only the typed coverage result permits public Newest.
	newest, err := page.ReadPage(ctx, id, "")
	if err != nil || newest.OlderCursor == nil || strictReads != 1 || publicReads != 1 {
		t.Fatalf("first coverage hold did not select public Newest: strict=%d, public=%d, err=%v", strictReads, publicReads, err)
	}
	if _, err := page.ReadPage(ctx, id, *newest.OlderCursor); err == nil || publicReads != 1 {
		t.Fatalf("unselected public Older reached its reader: %v", err)
	}
	page.preferPublic = true
	wrong := id
	wrong.ScopeKey = "another-scope"
	if _, err := page.ReadPage(ctx, wrong, ""); err == nil || publicReads != 1 {
		t.Fatalf("wrong scope reached the selected public reader: %v", err)
	}
	if older, err := page.ReadPage(ctx, id, *newest.OlderCursor); err != nil || older.HasOlder || publicReads != 2 || strictReads != 1 {
		t.Fatalf("selected public Older lost its cursor: strict=%d, public=%d, err=%v", strictReads, publicReads, err)
	}
	strictErr = nil
	strictPage, err := strict.ReadPage(ctx, id, "")
	if err != nil || strictPage.OlderCursor == nil {
		t.Fatalf("strict cursor fixture: %v", err)
	}
	if _, err := page.ReadPage(ctx, id, *strictPage.OlderCursor); err == nil || publicReads != 2 || strictReads != 2 {
		t.Fatalf("strict cursor reached the selected public reader: %v", err)
	}

	page.readPublic = func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, errSnajpagentPublicHistoryDelivery
	}
	if _, err := page.ReadPage(ctx, id, *newest.OlderCursor); !errors.Is(err, errSnajpagentPublicHistoryDelivery) || strictReads != 2 {
		t.Fatalf("public Older fell back to the strict reader: %v", err)
	}
	if next, err := page.ReadPage(ctx, id, ""); err != nil || !page.strictFallback ||
		next.OlderCursor == nil || *next.OlderCursor != *strictPage.OlderCursor || strictReads != 3 {
		t.Fatalf("unsupported delivery kept Newest pinned to the public reader: %v", err)
	}
	page.readPublic = func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, sessionlaunch.ErrHeld
	}
	if _, err := page.ReadPage(ctx, id, ""); !errors.Is(err, sessionlaunch.ErrHeld) || page.strictFallback || strictReads != 3 {
		t.Fatalf("public authority loss fell back to the strict reader: %v", err)
	}
	page.readPublic = readPublic
	page.preferPublic = false
	strictErr = history.ErrSourceLost
	if _, err := page.ReadPage(ctx, id, ""); err == nil || publicReads != 2 || strictReads != 4 {
		t.Fatalf("malformed strict result retried as public: %v", err)
	}
	strictErr = nil
	page.tryPublicNewest = true
	page.readPublic = func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, history.ErrSourceLost
	}
	if _, err := page.ReadPage(ctx, id, ""); !errors.Is(err, history.ErrSourceLost) || strictReads != 4 {
		t.Fatalf("malformed public result retried as strict: %v", err)
	}
	page.readPublic = func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, history.ErrProtectedCoverage
	}
	if _, err := page.ReadPage(ctx, id, ""); err != nil || strictReads != 5 {
		t.Fatalf("working prefix without public proof lost its strict projection: %v", err)
	}
	page.tryPublicNewest = false
	page.readOrdinaryHold = func() (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, errSnajpagentPublicHistoryOrdinaryPending
	}
	if _, err := page.ReadPage(ctx, id, ""); !errors.Is(err, errSnajpagentPublicHistoryOrdinaryPending) || strictReads != 5 {
		t.Fatalf("idle reload fell back during ordinary receipt settlement: %v", err)
	}
	page.readOrdinaryHold = func() (backend.TranscriptPage, error) { return readPublic(ctx, "", nil) }
	if next, err := page.ReadPage(ctx, id, ""); err != nil || next.OlderCursor == nil || strictReads != 5 {
		t.Fatalf("settled ordinary reload did not select its public prefix: %v", err)
	}
	page.readOrdinaryHold = func() (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, errSnajpagentPublicHistoryOutsideScope
	}
	if _, err := page.ReadPage(ctx, id, ""); err != nil || strictReads != 6 {
		t.Fatalf("idle Newest without an ordinary hold stopped using strict History: %v", err)
	}
}

func TestSnajpagentPublicHistoryHeaderOnlyOnSuccess(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("single=%t/status=%d", single, status), func(t *testing.T) {
				w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				transport := newSnajpagentHistoryTransport(w)
				if err := transport.boundWrite(t.Context()); err != nil {
					t.Fatal(err)
				}
				transport.single = single
				transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
				transport.WriteHeader(status)
				if single {
					// Check the final write fence if the header reappears after status.
					transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
				}
				if _, err := transport.Write([]byte("{}\n")); err != nil {
					t.Fatal(err)
				}
				transport.finish()
				want := ""
				if status == http.StatusOK {
					want = snajpagentPublicHistoryVersion
				}
				if got := w.Result().Header.Get(snajpagentPublicHistoryHeader); got != want {
					t.Fatalf("projection header = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestSnajpagentPublicHistoryWitnessExactOwner(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, snajpagentPublicHistoryWitnessName)
	ref := agentbackend.ConversationRef{
		Session:     agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Incarnation: strings.Repeat("e", 64),
	}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 123, StartTicks: 456, BootID: "12345678-2222-4222-8222-123456789012"}
	login := sessionview.ManagedAuthDirectory{Device: 1, Inode: 23}
	key := func(owner ownerlaunch.Owner) string {
		return snajpagentPublicHistoryOwnerKey(ref, strings.Repeat("c", 64), owner, strings.Repeat("d", 64), "/fixture/login", login)
	}
	const ownerSHA256 = "f8368958ca92cf006da980f420723b7f69bfebea6acd5f354565b630c6861394"
	if got := key(owner); got != ownerSHA256 {
		t.Fatalf("canonical owner digest = %s, want %s", got, ownerSHA256)
	}
	want := snajpagentPublicHistoryWitness{Schema: 1, OwnerSHA256: ownerSHA256, AuthRevisionSHA256: strings.Repeat("9", 64)}
	body := fmt.Sprintf("{\"schema\":1,\"owner_sha256\":%q,\"auth_revision_sha256\":%q}\n", ownerSHA256, want.AuthRevisionSHA256)
	if _, err := readSnajpagentPublicHistoryWitness(directory, ownerSHA256); !errors.Is(err, errSnajpagentPublicHistoryOutsideScope) {
		t.Fatalf("absent witness result: %v", err)
	}
	for _, tc := range []struct {
		name, body, ownerSHA string
		mode                 os.FileMode
		valid                bool
	}{
		{"exact", body, ownerSHA256, 0600, true},
		{"wrong original owner", body, key(ownerlaunch.Owner{SessionID: owner.SessionID, InstanceID: owner.InstanceID, PID: owner.PID + 1,
			StartTicks: owner.StartTicks, BootID: owner.BootID}), 0600, false},
		{"too broad mode", body, ownerSHA256, 0644, false},
		{"missing newline", strings.TrimSuffix(body, "\n"), ownerSHA256, 0600, false},
		{"duplicate field", strings.Replace(body, `"schema":1`, `"schema":1,"schema":1`, 1), ownerSHA256, 0600, false},
		{"missing original revision", strings.Replace(body, want.AuthRevisionSHA256, "", 1), ownerSHA256, 0600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.mode); err != nil {
				t.Fatal(err)
			}
			got, err := readSnajpagentPublicHistoryWitness(directory, tc.ownerSHA)
			if tc.valid && (err != nil || got != want) || !tc.valid && !errors.Is(err, errSnajpagentPublicHistoryOutsideScope) {
				t.Fatalf("witness validity=%t, result error=%v", tc.valid, err)
			}
		})
	}
}

func TestSnajpagentRecentMessages(t *testing.T) {
	root := t.TempDir()
	var stat unix.Stat_t
	if err := unix.Lstat(root, &stat); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "gateway", "codex.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := sampleSnajpagentPublicHistoryFiles(filepath.Join(root, "config"), filepath.Join(root, "gateway"), root, sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino})
	if err != nil {
		t.Fatal(err)
	}
	grant := &snajpagentHistoryGrant{ctx: t.Context()}
	reader := snajpagentPublicHistoryReader{executable: "/fixture"}
	grant.audience.sensitive = true
	grant.publicReader.Store(&reader)
	var entries []backend.TranscriptEntry
	for i := range 40 {
		entries = append(entries, backend.TranscriptEntry{Kind: "agentMessage", Text: fmt.Sprint(i), TurnID: "omit"})
	}
	entries = append(entries, backend.TranscriptEntry{Kind: "tool", Text: "omit"})
	current := history.Watermark{Sequence: 44, End: 200}
	grant.recent.remember(current, reader, files, entries)
	grant.recent.remember(history.Watermark{Sequence: 43, End: 180}, reader, files, entries[:1])
	checks := 0
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	transport := newSnajpagentHistoryTransport(response)
	if err := transport.boundWrite(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer transport.abortUnfinished()
	transport.checkPublication = func(ctx context.Context) error { checks++; return ctx.Err() }
	preview := grant.bindRecentMessages(transport)
	transport.WriteHeader(http.StatusOK)
	if preview == nil || checks != 1 {
		t.Fatal("missing initial check")
	}
	body := preview()
	checked := false
	response.before = func() {
		checked = true
		if grant.recent.publication.TryLock() {
			grant.recent.publication.Unlock()
			t.Fatal("strict selection can race the preview write")
		}
	}
	if _, err := transport.Write([]byte(body)); err != nil || !checked || response.Body.String() != body {
		t.Fatal("missing protected write")
	}
	response.before = nil
	var rows []backend.TranscriptEntry
	if json.Unmarshal([]byte(body), &rows) != nil || len(rows) != 32 || rows[0].Text != "8" || rows[31].Text != "39" || strings.Contains(body, "omit") {
		t.Fatalf("unexpected preview %q", body)
	}
	other := &snajpagentHistoryGrant{ctx: t.Context()}
	other.publicReader.Store(&reader)
	if other.bindRecentMessages(&snajpagentHistoryTransport{}) != nil {
		t.Fatal("preview crossed grants")
	}
	pending := &snajpagentHistoryTransport{}
	read := grant.bindRecentMessages(pending)
	grant.selectStrictHistory()
	if pending.checkPublication(t.Context()) != nil || read() != "" {
		t.Fatal("withdrawn projection should fall back to the loading frame")
	}
	if transport.checkPublication(t.Context()) == nil || checks != 2 {
		t.Fatal("allowed stale preview through flush")
	}
	transport.checkPublication = nil
	transport.finish()
	grant.publicReader.Store(&reader)
	grant.recent.remember(current, reader, files, []backend.TranscriptEntry{{Kind: "userMessage", Text: strings.Repeat("x", 128<<10)}})
	if grant.bindRecentMessages(&snajpagentHistoryTransport{}) != nil {
		t.Fatal("oversized preview")
	}
	grant.recent.remember(current, reader, files, entries)
	response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	pending = newSnajpagentHistoryTransport(response)
	if err := pending.boundWrite(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer pending.abortUnfinished()
	read = grant.bindRecentMessages(pending)
	pending.WriteHeader(http.StatusOK)
	// Rotate the login after the template gets its value and before
	// html/template can escape and write it.
	tmpl := template.Must(template.New("preview").Parse(`<div data-recent-messages="{{call .}}">Loading</div>`))
	err = tmpl.Execute(pending, func() (string, error) {
		value := read()
		if value == "" {
			t.Fatal("no preview before withdrawal")
		}
		return value, os.WriteFile(filepath.Join(root, "codex.chatgpt.json"), []byte("new"), 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	pending.finish()
	if got := response.Body.String(); got != `<div data-recent-messages="">Loading</div>` {
		t.Fatal("withdrew preview after writing it")
	}
}

func TestSnajpagentColdStartupScope(t *testing.T) {
	var grant, other snajpagentHistoryGrant
	reader := snajpagentPublicHistoryReader{executable: "reader"}
	snapshot := ownerlaunch.JournalSnapshot{Sequence: 300}
	calls := 0
	verify := func() error { calls++; return nil }
	check := func(g *snajpagentHistoryGrant, want int) {
		t.Helper()
		if err := g.verifyColdStartup(t.Context(), reader, snapshot, verify); err != nil || calls != want {
			t.Fatalf("verification count %d, want %d, err %v", calls, want, err)
		}
	}
	for range 8 {
		check(&grant, 1)
	}
	if grant.publicReader.Load() != nil {
		t.Fatal("startup alone published a reader")
	}
	check(&other, 2)
	snapshot.Journal.Inode++
	check(&grant, 3)
	snapshot.Sequence++
	check(&grant, 4)
	reader.witness.startup.Startup.SHA256 = "changed"
	check(&grant, 5)
	reader.executable = "other"
	check(&grant, 6)
	grant.publicReader.Store(snajpagentStrictHistorySelection)
	check(&grant, 7)
}

// The waiter signals once it has observed the first in-flight proof.
type coldStartupWaiter struct {
	context.Context
	waiting chan struct{}
}

func (w coldStartupWaiter) Done() <-chan struct{} {
	select {
	case w.waiting <- struct{}{}:
	default:
	}
	return w.Context.Done()
}

func TestSnajpagentColdStartupRetry(t *testing.T) {
	var grant snajpagentHistoryGrant
	reader := snajpagentPublicHistoryReader{executable: "reader"}
	snapshot := ownerlaunch.JournalSnapshot{Sequence: 300}
	run := func(ctx context.Context, verify func() error) error {
		return grant.verifyColdStartup(ctx, reader, snapshot, verify)
	}
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), func() error {
			close(started)
			<-release
			return sessionlaunch.ErrHeld
		})
	}()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	waiter := coldStartupWaiter{ctx, make(chan struct{}, 1)}
	cancelled := make(chan error, 1)
	go func() { cancelled <- run(waiter, func() error { return nil }) }()
	select {
	case <-waiter.waiting:
		cancel()
	case <-cancelled:
		cancel()
		close(release)
		t.Fatal("duplicate verification while the first was running")
	}
	err := <-cancelled
	close(release)
	if first := <-done; first != sessionlaunch.ErrHeld || err != context.Canceled {
		t.Fatalf("first %v, cancelled waiter %v", first, err)
	}
	calls := 0
	for range 2 {
		if err := run(t.Context(), func() error { calls++; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("failed verification must retry once, got %d calls", calls)
	}
}

func TestSnajpagentRecentColdLanding(t *testing.T) {
	root := t.TempDir()
	var stat unix.Stat_t
	if err := unix.Lstat(root, &stat); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "gateway", "codex.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("private"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := sampleSnajpagentPublicHistoryFiles(filepath.Join(root, "config"), filepath.Join(root, "gateway"), root, sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino})
	if err != nil {
		t.Fatal(err)
	}
	newGrant := func() *snajpagentHistoryGrant {
		g := &snajpagentHistoryGrant{ctx: t.Context()}
		g.audience.handle.Generation = "worker"
		g.audience.sensitive = true
		g.recent.slot = filepath.Join(root, "slot")
		return g
	}
	reader := snajpagentPublicHistoryReader{executable: "/reader"}
	warm := newGrant()
	warm.publicReader.Store(&reader)
	warm.recent.remember(history.Watermark{Sequence: 5, End: 55}, reader, files, []backend.TranscriptEntry{{Kind: "agentMessage", Text: "shown"}, {Kind: "tool", Text: "hidden"}})
	warm.saveRecent()
	raw, err := os.ReadFile(warm.recent.slot)
	if err != nil || strings.Contains(string(raw), root) || strings.Contains(string(raw), "hidden") {
		t.Fatal("preview was not limited to published fields", err)
	}
	resolve := func() (string, snajpagentPublicHistoryFiles, error) { return reader.executable, files, nil }
	for _, change := range []func(*snajpagentHistoryGrant){
		func(g *snajpagentHistoryGrant) { g.audience.handle.Generation = "other" },
		func(g *snajpagentHistoryGrant) { g.audience.receipt.Slug = "other" },
		func(g *snajpagentHistoryGrant) { g.audience.sensitive = false },
		func(g *snajpagentHistoryGrant) { g.audience.policyRevision = "other" },
		func(g *snajpagentHistoryGrant) { g.audience.deletionEpoch = "other" },
	} {
		g := newGrant()
		change(g)
		g.restoreRecent(resolve)
		if g.recent.latest.Load() != nil {
			t.Fatal("accepted another audience")
		}
	}
	info, err := os.Stat(warm.recent.slot)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("cache file is not private")
	}
	expired := time.Now().Add(-13 * time.Hour)
	if err = os.Chtimes(warm.recent.slot, expired, expired); err != nil {
		t.Fatal(err)
	}
	cold := newGrant()
	cold.restoreRecent(func() (string, snajpagentPublicHistoryFiles, error) {
		t.Fatal("resolved expired preview")
		return "", files, nil
	})
	if err = os.Chtimes(warm.recent.slot, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	cold.restoreRecent(func() (string, snajpagentPublicHistoryFiles, error) { return "/other", files, nil })
	changed := files
	changed.login.inode++
	cold.restoreRecent(func() (string, snajpagentPublicHistoryFiles, error) { return reader.executable, changed, nil })
	if cold.recent.latest.Load() != nil {
		t.Fatal("accepted changed launch")
	}
	cold.restoreRecent(resolve)
	tx := &snajpagentHistoryTransport{}
	preview := cold.bindRecentMessages(tx)
	if preview == nil || preview() != warm.recent.latest.Load().rows || cold.publicReader.Load() != nil || cold.recent.latest.Load().bound != (history.Watermark{}) {
		t.Fatal("cold landing must restore only inert rows")
	}
	if !cold.claimStrictHistory() || tx.checkPublication(t.Context()) != nil || preview() != "" {
		t.Fatal("strict selection retained preview")
	}
	if _, err := os.Stat(warm.recent.slot); !os.IsNotExist(err) {
		t.Fatal("strict selection left a reusable preview")
	}
	raw[0] ^= 1
	if err := os.WriteFile(warm.recent.slot, raw, 0600); err != nil {
		t.Fatal(err)
	}
	bad := newGrant()
	bad.restoreRecent(resolve)
	if bad.recent.latest.Load() != nil {
		t.Fatal("accepted corrupt preview")
	}
}

func TestPublicHistoryLoginRenewal(t *testing.T) {
	dir := t.TempDir()
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	scope := sessionview.ManagedAuthDirectory{Device: uint64(st.Dev), Inode: st.Ino}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, nil, 0600); err != nil {
		t.Fatal(err)
	}
	replace := func(tag string) snajpagentPublicHistoryFiles {
		f := filepath.Join(dir, "next")
		if err := os.WriteFile(f, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := unix.Setxattr(f, "user.snajpagent.auth-revision", []byte(tag), 0); err != nil {
			if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EPERM) {
				t.Skip("test filesystem disallows login revision xattrs")
			}
			t.Fatal(err)
		}
		if err := os.Rename(f, filepath.Join(dir, "codex.json")); err != nil {
			t.Fatal(err)
		}
		files, err := sampleSnajpagentPublicHistoryFiles(config, config, dir, scope)
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	old := replace(strings.Repeat("a", 32))
	launch := old.displayMaskRevision(planDigest("launch"))
	tag := strings.Repeat("b", 32)
	fresh := replace(tag)
	login := fresh.login
	want := planDigest(fmt.Sprintf("%s.%d.%d.%d.%d", tag, login.device, login.inode, login.ctime.Sec, login.ctime.Nsec))
	if want == launch || fresh.displayMaskRevision(launch) != want || old.unchanged() || old.displayMaskRevision(launch) != launch || fresh.displayMaskRevision("") != "" {
		t.Fatal("login renewal changed launch evidence or used stale mask")
	}
	scope.Inode++
	if _, err := sampleSnajpagentPublicHistoryFiles(config, config, dir, scope); err == nil {
		t.Fatal("accepted a different login directory")
	}
}

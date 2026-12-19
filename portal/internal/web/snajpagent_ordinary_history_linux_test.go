package web

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentOrdinaryHistoryInventory(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 1, StartTicks: 1, BootID: "12345678-2222-4222-8222-123456789012"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-fixture", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: owner.SessionID,
	}
	initialID, initialText := strings.Repeat("9", 32), "Synthetic initial input"
	lead := &snajpagentHistoryLead{
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref}, receiptSHA256: strings.Repeat("c", 64)},
		custody: sessionlaunch.LeadCustody{Owner: owner, Phase: sessionlaunch.InputProved,
			Input: sessionview.Receipt{RequestID: initialID, Status: sessionview.Committed, Event: "input_received", Sequence: 3},
			Spec:  sessionlaunch.Spec{InitialOperationID: initialID}},
		receipt: snajpagentCreationReceipt{ReceiptID: strings.Repeat("d", 64), Request: snajpagentNewRequest{
			Kind: "new", InitialInput: snajpagentInitialInput{Text: initialText, WireSHA256: planDigest(initialText)},
		}},
	}
	lead.originalBinding.Revision = 3
	newDelivery := func(ordinary bool, id string, cut uint64) snajpagentDirectDelivery {
		return snajpagentDirectDelivery{
			key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
				Member: ref.Member, Conversation: ref.Incarnation, ExternalID: id},
			access: snajpagentDirectAccess{Owner: owner},
			admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
				ExpectedReceiptSHA256: lead.audience.receiptSHA256},
			intent: snajpagentDirectIntent{Ordinary: ordinary, Recipient: ref, BrowserID: id, Text: "Synthetic input",
				Selection: strings.Repeat("a", 64), Frontier: sessionview.DirectWatermark{
					Sequence: cut, End: cut * 50, SHA256: strings.Repeat("e", 64),
				}},
		}
	}
	for _, tc := range []struct {
		name, event       string
		status            sessionview.ReceiptStatus
		seq               uint64
		crossed, wantHold bool
	}{
		{name: "next input then Direct", status: sessionview.Committed, event: "input_received", seq: 126},
		{name: "crossed process", status: sessionview.Committed, event: "input_received", seq: 126, crossed: true, wantHold: true},
		{name: "off frontier", status: sessionview.Committed, event: "input_received", seq: 127, wantHold: true},
		{name: "raced steering", status: sessionview.Committed, event: "steering_added", seq: 127, wantHold: true},
		{name: "raced queue", status: sessionview.Committed, event: "future_turn_queued", seq: 127, wantHold: true},
		{name: "unsettled", status: sessionview.Pending, wantHold: true},
		{name: "discarded", status: sessionview.Discarded},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			save := func(row inputdelivery.ManagedAttempt, proof inputdelivery.ManagedInputProof) {
				t.Helper()
				issued, settled := row, row
				issued.InputIssued, settled.InputIssued, settled.InputProof = true, true, proof
				admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
				for _, step := range []struct {
					prior *inputdelivery.ManagedAttempt
					next  inputdelivery.ManagedAttempt
				}{{nil, row}, {&row, issued}, {&issued, settled}} {
					if won, err := store.CAS(ctx, step.prior, step.next, admit); err != nil || !won {
						t.Fatalf("save typed fixture: won=%t error=%v", won, err)
					}
				}
			}
			delivery := newDelivery(true, "11111111-2222-4222-8222-123456789012", 125)
			if tc.crossed {
				delivery.access.Owner.StartTicks++
			}
			row := delivery.reservation(strings.Repeat("1", 32), 7)
			proof, err := snajpagentOrdinaryInputProof(row, sessionview.Receipt{
				RequestID: row.Claim.RequestID, Status: tc.status, Event: tc.event, Sequence: tc.seq,
			})
			if err != nil {
				t.Fatal(err)
			}
			save(row, proof)
			cut := history.Watermark{Sequence: 131, End: 6800, SHA256: strings.Repeat("d", 64)}
			if tc.status == sessionview.Pending {
				recovery := &snajpagentPublicInputRecovery{}
				atCut := history.Watermark(row.Intent.Frontier)
				inputs, _, err := readSnajpagentPublicInputs(ctx, lead, atCut, store, recovery)
				if err != nil || len(inputs) != 0 || len(recovery.proofs) != 1 {
					t.Fatal("same-cut pending ordinary claim failed to fence the offer")
				}
			}
			if tc.wantHold {
				if got, _, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil); err == nil || len(got) != 0 {
					t.Fatal("unproved ordinary input entered the inventory")
				}
				return
			}
			if tc.status == sessionview.Discarded {
				if got, _, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil); err != nil || len(got) != 0 {
					t.Fatalf("discarded no-effect receipt changed History: %v", err)
				}
				return
			}
			later := newDelivery(false, "22222222-2222-4222-8222-123456789012", 130)
			direct := later.reservation(strings.Repeat("2", 32), 8)
			request, err := later.directRequest(direct, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
			if err != nil {
				t.Fatal(err)
			}
			directProof, err := snajpagentDirectProof(sessionview.DirectReceipt{
				Request: request, Status: sessionview.Committed, Scoped: true, Sequence: 131, Event: "input_received",
			}, request)
			if err != nil {
				t.Fatal(err)
			}
			save(direct, directProof)
			inputs, digest, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil)
			want := planDigest(fmt.Sprintf("3:%s\n126:6250:%s:%s\n131:6500:%s:%s\n", planDigest(initialText),
				row.Intent.Frontier.SHA256, row.Intent.TextSHA256, direct.Intent.Frontier.SHA256, direct.Intent.TextSHA256))
			if err != nil || digest != want || len(inputs) != 2 || !inputs[126].ordinary || inputs[131].ordinary {
				t.Fatalf("ordinary and later Direct inventory did not compose: %v", err)
			}
			masked := history.Row{ID: "event/126/input_received", Role: "user", Text: "<redacted:secret>",
				Input: history.ProtectedTurnInput{Sequence: 126}}
			source := snajpagentPublicHistorySource{store: store, lead: lead, inputs: inputs, initialSequence: 3,
				Source: protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
					return history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{masked}}, nil
				})}
			for _, before := range []uint64{132, 130} {
				got, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: cut, Before: before})
				if err != nil || len(got.Rows) != 1 || got.Rows[0].ID != masked.ID || got.Rows[0].Text != masked.Text {
					t.Fatalf("masked input at before=%d did not survive recheck: %v", before, err)
				}
			}
		})
	}
}

func TestSnajpagentOrdinaryHistoryOfferHeaders(t *testing.T) {
	direct := strings.Repeat("d", 64)
	ordinary := snajpagentOrdinarySendFrontier([32]byte{1}, direct)
	if ordinary == direct || !messageDigestPattern.MatchString(ordinary) || snajpagentOrdinarySendFrontier([32]byte{1}, "") != "" {
		t.Fatal("ordinary intent did not use a distinct signing purpose")
	}
	for _, afterWrite := range []bool{false, true} {
		w := &snajpagentHistoryTransport{ResponseWriter: httptest.NewRecorder()}
		var scopeChecks, actionChecks int
		w.checkPublication = func(context.Context) error { scopeChecks++; return nil }
		bindSnajpagentOrdinaryHistoryOffer(w, ordinary, func(context.Context) error {
			actionChecks++
			if actionChecks == 1 {
				return nil
			}
			return sessionlaunch.ErrHeld
		})
		if err := w.checkPublication(t.Context()); err != nil || w.Header().Get(snajpagentSendFrontierHeader) != ordinary ||
			w.Header().Get(snajpagentOrdinarySendHeader) != "1" {
			t.Fatalf("proved ordinary header pair: %v", err)
		}
		w.wrote = afterWrite
		err := w.checkPublication(t.Context())
		if scopeChecks != 2 || afterWrite && !errors.Is(err, sessionlaunch.ErrHeld) ||
			!afterWrite && (err != nil || w.Header().Get(snajpagentSendFrontierHeader) != "" || w.Header().Get(snajpagentOrdinarySendHeader) != "") {
			t.Fatalf("ordinary action authority loss after write=%t: %v", afterWrite, err)
		}
	}
}

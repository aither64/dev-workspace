package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentOrdinaryAdmissionAfterEarlierOrdinary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     sessionview.ReceiptStatus
		generation uint64
		sequence   uint64
		edit       func(*inputdelivery.ManagedAttempt)
		gap        bool
		earlier    bool
		attached   bool
		wantHeld   bool
	}{
		{name: "accepted", status: sessionview.Committed, generation: 7, sequence: 11},
		{name: "newer plain candidate replaces prior claim", status: sessionview.Committed, generation: 7, sequence: 11, earlier: true},
		{name: "newer attached candidate clears prior claim", status: sessionview.Committed, generation: 7, sequence: 11, earlier: true, attached: true, wantHeld: true},
		{name: "refused", status: sessionview.Rejected, generation: 7},
		{name: "discarded", status: sessionview.Discarded, generation: 7},
		{name: "pending", status: sessionview.Pending, generation: 7, wantHeld: true},
		{name: "issued-without-reply", generation: 7, wantHeld: true},
		{name: "after-candidate-generation", status: sessionview.Rejected, generation: 9, wantHeld: true},
		{name: "effect-crosses-candidate", status: sessionview.Committed, generation: 7, sequence: 22, wantHeld: true},
		{name: "wrong-candidate-cut", status: sessionview.Rejected, generation: 7, wantHeld: true,
			edit: func(row *inputdelivery.ManagedAttempt) {
				row.Intent.Frontier.Sequence = 20
				row.Intent.Frontier.End = 200
			}},
		{name: "crossed-issuer", status: sessionview.Rejected, generation: 7, wantHeld: true,
			edit: func(row *inputdelivery.ManagedAttempt) { row.Claim.InstanceID = fmt.Sprintf("%032x", 123) }},
		{name: "crossed-intent-incarnation", status: sessionview.Rejected, generation: 7, wantHeld: true,
			edit: func(row *inputdelivery.ManagedAttempt) { row.Intent.Incarnation = planDigest("another conversation") }},
		{name: "later-generation-gap", status: sessionview.Committed, generation: 7, sequence: 11, gap: true, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			ref, owner := f.claim.Recipient, f.claim.Owner
			lead := &snajpagentHistoryLead{
				audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref},
					receiptSHA256: planDigest("fixture receipt")},
				custody: sessionlaunch.LeadCustody{Owner: owner},
				receipt: snajpagentCreationReceipt{ReceiptID: planDigest("fixture receipt id")},
			}
			lead.originalBinding.Revision = 3
			cut := func(seq uint64) history.Watermark {
				return history.Watermark{Sequence: seq, End: seq * 10, SHA256: planDigest(fmt.Sprintf("fixture cut %d", seq))}
			}
			bound := cut(30)
			err := f.withManagedStore(ctx, true, func(_ *os.File, store *inputdelivery.ManagedStore) error {
				save := func(index, generation uint64, frontier history.Watermark, status sessionview.ReceiptStatus,
					event string, sequence uint64, ordinary bool, edit func(*inputdelivery.ManagedAttempt)) {
					t.Helper()
					key, intent := f.key(), f.intent
					key.ExternalID = fmt.Sprintf("00000000-0000-4000-8000-%012x", index)
					intent.BrowserID, intent.Ordinary = key.ExternalID, ordinary
					intent.Frontier = sessionview.DirectWatermark(frontier)
					if tc.attached && generation == 8 {
						intent.Files = &snajpagentDirectFiles{
							PrivateInputSHA256: planDigest("private input"), CaptionSHA256: planDigest("caption"),
							IDs: []string{"11111111-2222-4222-8222-123456789012"},
						}
					}
					delivery := snajpagentDirectDelivery{key: key, intent: intent,
						access: snajpagentDirectAccess{Owner: owner},
						admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
							ExpectedReceiptSHA256: lead.audience.receiptSHA256}}
					id := fmt.Sprintf("%032x", index)
					row := delivery.reservation(id, generation)
					if edit != nil {
						edit(&row)
					}
					issued := row
					issued.InputIssued = true
					var proof inputdelivery.ManagedInputProof
					var err error
					switch {
					case status == "":
					case ordinary:
						proof, err = snajpagentOrdinaryInputProof(row, sessionview.Receipt{
							RequestID: id, Status: status, Event: event, Sequence: sequence,
						})
					default:
						request, requestErr := delivery.directRequest(row, sessionview.Identity{
							SessionID: owner.SessionID, InstanceID: owner.InstanceID,
						})
						if requestErr != nil {
							t.Fatal(requestErr)
						}
						proof, err = snajpagentDirectProof(sessionview.DirectReceipt{
							Request: request, Scoped: true, Status: status, Event: event, Sequence: sequence,
						}, request)
					}
					if err != nil {
						t.Fatal(err)
					}
					persist := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
						t.Helper()
						if saved, err := store.CAS(ctx, prior, next,
							func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !saved {
							t.Fatalf("seed admission fixture: saved=%t err=%v", saved, err)
						}
					}
					persist(nil, row)
					persist(&row, issued)
					if proof.State != "" {
						settled := issued
						settled.InputProof = proof
						persist(&issued, settled)
					}
				}
				event := ""
				if tc.sequence != 0 {
					event = "input_received"
				}
				// Key order deliberately differs from controller order.
				save(3, tc.generation, cut(10), tc.status, event, tc.sequence, true, tc.edit)
				if tc.earlier {
					save(0, 6, cut(5), sessionview.Committed, "input_received", 6, false, nil)
				}
				save(1, 8, cut(20), sessionview.Committed, "input_received", 21, false, nil)
				last := uint64(9)
				if tc.gap {
					last++
				}
				save(2, last, bound, sessionview.Rejected, "", 0, false, nil)
				admission, err := readSnajpagentOrdinaryAdmission(ctx, lead, store, bound)
				if tc.wantHeld {
					if !errors.Is(err, sessionlaunch.ErrHeld) || admission != (snajpagentOrdinaryAdmission{}) {
						t.Fatalf("unproved admission was accepted: %+v, %v", admission, err)
					}
					return nil
				}
				want := snajpagentOrdinaryAdmission{LastGeneration: last, ProofInput: snajpagentOrdinaryFailedDirect{
					Sequence: 21, Predecessor: cut(20), WireSHA256: inputdelivery.ManagedTextSHA256(f.intent.Text),
					RequestID: fmt.Sprintf("%032x", 1), InstanceID: owner.InstanceID,
				}}
				if err != nil || admission != want {
					t.Fatalf("later Direct admission = %+v, %v; want %+v", admission, err, want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentOrdinarySendKeepsActualAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		event     string
		sequence  uint64
		proof     inputdelivery.ManagedProofState
		lastLease uint64
		drafts    bool
	}{
		{"next-input", "input_received", 5, inputdelivery.ManagedProofAccepted, 6, false},
		{"later-input", "input_received", 6, inputdelivery.ManagedProofUnexpected, 6, false},
		{"joined", "steering_added", 7, inputdelivery.ManagedProofUnexpected, 6, false},
		{"queued", "future_turn_queued", 7, inputdelivery.ManagedProofUnexpected, 6, false},
		{"generation-gap", "", 0, "", 5, false},
		{"unrouted-draft", "", 0, "", 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			f.intent.Ordinary = true
			ctx := t.Context()
			if err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				id := f.claim.RequestID
				resultFrame := initialInputFrame{
					"type": "result", "id": id, "status": "committed", "seq": tc.sequence,
					"event": tc.event, "draft_cleared": 0,
				}
				access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
					if err := w.exchange(initialInputFrame{"type": "reserve"},
						initialInputFrame{"type": "reserved", "generation": directFixtureGeneration}); err != nil {
						return err
					}
					if err := w.exchange(initialInputFrame{"type": "commit", "generation": directFixtureGeneration},
						initialInputFrame{"type": "bound", "generation": directFixtureGeneration, "unrouted_drafts": tc.drafts}); err != nil {
						return err
					}
					if tc.event == "" {
						return w.closed()
					}
					for range 3 {
						if err := f.lookupMiss(w); err != nil {
							return err
						}
					}
					if err := w.expect(initialInputFrame{
						"type": "submit", "id": id, "generation": directFixtureGeneration, "text": f.intent.Text,
					}); err != nil {
						return err
					}
					saved, err := store.Load(ctx, f.key())
					if err != nil || !saved.InputIssued || saved.InputProof.State != "" {
						return fmt.Errorf("submit lacks a fresh durable issue: %v", err)
					}
					if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "pending"}); err != nil {
						return err
					}
					if err := f.awaitPending(ctx, store); err != nil {
						return err
					}
					if err := w.reply(resultFrame); err != nil {
						return err
					}
					return w.closed()
				})
				issue.ordinary = func(ctx context.Context, _ snajpagentDirectPin, _ *inputdelivery.ManagedStore) (snajpagentOrdinaryAdmission, error) {
					return snajpagentOrdinaryAdmission{LastGeneration: tc.lastLease}, ctx.Err()
				}
				var marked, inputEvent string
				access.inputEvent = &inputEvent
				access.ordinaryEvent = func(event string) { marked = event }
				got, sendErr := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				awaitInitialInputPeer(t, live.done)
				if tc.event == "" {
					if sendErr == nil || got.Outcome != backend.Unknown || marked != "" || inputEvent != "" {
						t.Fatalf("unsafe ordinary Send was not held: %+v, %v", got, sendErr)
					}
					if _, err := store.Load(ctx, f.key()); err != inputdelivery.ErrNotFound {
						t.Fatalf("held bind reserved a key: %v", err)
					}
					return nil
				}
				if sendErr != nil || got.Outcome != backend.Accepted || marked != tc.event ||
					got.Receipt != (backend.SendReceipt{ClientUserMessageID: f.intent.BrowserID, Steered: tc.event == "steering_added"}) {
					t.Fatalf("ordinary outcome = %+v, event %s, error %v", got, marked, sendErr)
				}
				if want := fmt.Sprintf("event/%d/%s", tc.sequence, tc.event); inputEvent != want {
					t.Fatalf("ordinary event anchor = %q, want %q", inputEvent, want)
				}
				row, err := store.Load(ctx, f.key())
				if err != nil || row.InputProof.State != tc.proof || live.connections != 1 {
					t.Fatalf("ordinary ledger proof was not retained: %+v, %v", row.InputProof, err)
				}
				saved, ordinary, err := snajpagentSavedOrdinaryReceipt(row)
				if err != nil || !ordinary || saved != (sessionview.Receipt{
					RequestID: id, Status: sessionview.Committed, Sequence: tc.sequence, Event: tc.event,
				}) {
					t.Fatalf("ordinary saved receipt = %+v, %v", saved, err)
				}
				if _, err := snajpagentSavedDirectReceipt(row.InputProof, sessionview.DirectRequest{}); err == nil {
					t.Fatal("ordinary row decoded as Direct")
				}
				again, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				if err == nil || again.Outcome != backend.Unknown || live.connections != 1 {
					t.Fatalf("second fresh issue was not fenced: %+v, %v", again, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentOrdinarySendLostFailureProofPrecedesReservation(t *testing.T) {
	f := newSnajpagentDirectFixture(t)
	f.intent.Ordinary = true
	ctx := t.Context()
	err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		access, issue, live := f.live(t, transition, nil)
		issue.native.connect = func(context.Context, string, string, ownerlaunch.Owner, string) (*sessionview.Client, func(context.Context) error, error) {
			t.Error("lost passive proof reached the native input connection")
			return nil, nil, sessionlaunch.ErrHeld
		}
		calls := 0
		issue.ordinary = func(context.Context, snajpagentDirectPin, *inputdelivery.ManagedStore) (snajpagentOrdinaryAdmission, error) {
			calls++
			return snajpagentOrdinaryAdmission{}, history.ErrProtectedCoverage
		}
		got, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
		if calls != 1 || !errors.Is(err, history.ErrProtectedCoverage) || got.Outcome != backend.Unknown || live.connections != 0 {
			t.Fatalf("lost proof did not hold before controller admission: %d calls, %+v, %v", calls, got, err)
		}
		if _, err := store.Load(ctx, f.key()); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("lost proof reserved a Send key: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentOrdinarySendLostReceiptLooksUpOriginal(t *testing.T) {
	f := newSnajpagentDirectFixture(t)
	f.intent.Ordinary = true
	ctx := t.Context()
	if err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		id := f.claim.RequestID
		access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "reserve"},
				initialInputFrame{"type": "reserved", "generation": directFixtureGeneration}); err != nil {
				return err
			}
			if err := w.exchange(initialInputFrame{"type": "commit", "generation": directFixtureGeneration},
				initialInputFrame{"type": "bound", "generation": directFixtureGeneration, "unrouted_drafts": false}); err != nil {
				return err
			}
			for range 3 {
				if err := f.lookupMiss(w); err != nil {
					return err
				}
			}
			if err := w.expect(initialInputFrame{
				"type": "submit", "id": id, "generation": directFixtureGeneration, "text": f.intent.Text,
			}); err != nil {
				return err
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "pending"}); err != nil {
				return err
			}
			return f.awaitPending(ctx, store)
		})
		issue.ordinary = func(ctx context.Context, _ snajpagentDirectPin, _ *inputdelivery.ManagedStore) (snajpagentOrdinaryAdmission, error) {
			return snajpagentOrdinaryAdmission{LastGeneration: directFixtureGeneration - 1}, ctx.Err()
		}
		sent, sendErr := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
		awaitInitialInputPeer(t, live.done)
		if sendErr == nil || sent.Outcome != backend.Unknown {
			t.Fatalf("lost ordinary receipt = %+v, %v", sent, sendErr)
		}
		row, err := store.Load(ctx, f.key())
		if err != nil || !row.InputIssued || row.InputProof.State != inputdelivery.ManagedProofPending {
			t.Fatalf("lost response discarded the issued barrier: %+v, %v", row.InputProof, err)
		}
		lookup, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, initialInputFrame{
				"type": "result", "id": id, "status": "committed", "seq": f.intent.Frontier.Sequence + 1,
				"event": "input_received", "draft_cleared": 0,
			}); err != nil {
				return err
			}
			return w.closed()
		})
		var event, inputEvent string
		lookup.inputEvent = &inputEvent
		lookup.ordinaryEvent = func(got string) { event = got }
		delivery := snajpagentDirectDelivery{access: lookup, store: store, intent: f.intent,
			checkRead: lookup.Recheck, recheck: lookup.Recheck}
		recovered, err := delivery.recoverOrdinary(ctx, row)
		_ = lookup.Client.Close()
		awaitInitialInputPeer(t, done)
		if err != nil || recovered.Outcome != backend.Accepted || event != "input_received" ||
			recovered.Receipt.ClientUserMessageID != f.intent.BrowserID {
			t.Fatalf("original ordinary lookup = %+v, %s, %v", recovered, event, err)
		}
		if want := fmt.Sprintf("event/%d/input_received", f.intent.Frontier.Sequence+1); inputEvent != want {
			t.Fatalf("ordinary lookup event anchor = %q, want %q", inputEvent, want)
		}
		saved, err := store.Load(ctx, f.key())
		if err != nil || saved.InputProof.State != inputdelivery.ManagedProofAccepted {
			t.Fatalf("ordinary lookup did not settle the original row: %+v, %v", saved.InputProof, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

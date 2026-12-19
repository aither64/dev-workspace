package web

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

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
				var marked string
				access.ordinaryEvent = func(event string) { marked = event }
				got, sendErr := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				awaitInitialInputPeer(t, live.done)
				if tc.event == "" {
					if sendErr == nil || got.Outcome != backend.Unknown || marked != "" {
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
		var event string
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
		saved, err := store.Load(ctx, f.key())
		if err != nil || saved.InputProof.State != inputdelivery.ManagedProofAccepted {
			t.Fatalf("ordinary lookup did not settle the original row: %+v, %v", saved.InputProof, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

//go:build linux

package web

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentPriorDurableReceiptUsesThePostBoundaryIssuer(t *testing.T) {
	for _, status := range []sessionview.ReceiptStatus{sessionview.Committed, sessionview.Rejected, sessionview.Pending} {
		t.Run(string(status), func(t *testing.T) {
			ctx := t.Context()
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
			if err != nil {
				t.Fatal(err)
			}
			defer lead.release()
			dest := durableComposerFixtureDestination(lead)
			issuer := lead.custody.Owner
			lead.custody.Owner.InstanceID = strings.Repeat("a", 32)
			lead.custody.Owner.StartTicks++
			ref := lead.audience.handle.Conversation
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			original := lead.originalBinding
			b := sessionview.DirectWatermark{Sequence: 120, End: 2120, SHA256: planDigest("handoff")}
			w := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
				Owner: issuer, Sequence: 124, End: 2420, SHA256: planDigest("sealed prior")},
			}
			writers := sessionlaunch.WriterContinuity{Owner: lead.custody.Owner, Incoming: &w, Intervals: []sessionlaunch.WriterInterval{
				{Owner: issuer, Binding: original, Outgoing: &w, RecoveryBoundary: &b},
				{Owner: lead.custody.Owner, Binding: original, Incoming: &w},
			}}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				intent := inputdelivery.ManagedIntakeRequest{
					Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: planDigest("saved plain offer"),
				}
				row, err := store.AdmitIntake(ctx, key, dest, intent, context.Context.Err)
				if err != nil {
					return err
				}
				attemptKey := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
					Member: ref.Member, Conversation: ref.Incarnation, ExternalID: inputdelivery.ManagedIntakeAttemptID(row)}
				delivery := snajpagentDirectDelivery{
					key: attemptKey, access: snajpagentDirectAccess{Owner: issuer}, bindingRevision: original.Revision,
					intent: snajpagentDirectIntent{Recipient: ref, BrowserID: attemptKey.ExternalID, Text: intent.Message,
						Selection: intent.SelectionSHA256, Frontier: b},
					admission: SnajpagentReceiptAdmission{ExpectedReceiptID: dest.ReceiptID, ExpectedReceiptSHA256: dest.ReceiptSHA256},
				}
				issued := delivery.reservation(strings.Repeat("b", 32), 7)
				issued.InputIssued = true
				allow := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
				if won, err := store.IssueIntake(ctx, row, issued, allow); err != nil || !won {
					t.Fatalf("seed exact intake issue: %t, %v", won, err)
				}
				request, err := delivery.directRequest(issued, sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID})
				if err != nil {
					return err
				}
				receipt := sessionview.DirectReceipt{Request: request, Status: status, Scoped: true}
				if status == sessionview.Committed {
					receipt.Event, receipt.Sequence = "input_received", b.Sequence+1
				}
				saved := issued
				saved.InputProof, err = encodeSnajpagentDirectProof(receipt, request)
				if err != nil {
					return err
				}
				if won, err := store.CAS(ctx, &issued, saved, allow); err != nil || !won {
					t.Fatalf("seed exact typed receipt: %t, %v", won, err)
				}
				row, err = store.LoadIntake(ctx, key)
				if err != nil {
					return err
				}
				if status == sessionview.Rejected {
					if won, err := store.ReconcileIntake(ctx, row, 1); err != nil || !won {
						t.Fatalf("seed durable terminal refusal: %t, %v", won, err)
					}
					row, err = store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
				}
				got, err := readSnajpagentPriorDurableReceipt(ctx, lead, store, row, writers, context.Context.Err)
				if status == sessionview.Pending {
					if err == nil || got != (sessionview.DirectReceipt{}) {
						t.Fatal("pending evidence became a terminal result")
					}
				} else if err != nil || got != receipt {
					t.Fatalf("exact prior receipt = %+v, %v", got, err)
				}
				reject := func(delivery inputdelivery.ManagedIntake, chain sessionlaunch.WriterContinuity, check func(context.Context) error) {
					t.Helper()
					got, err := readSnajpagentPriorDurableReceipt(ctx, lead, store, delivery, chain, check)
					if err == nil || got != (sessionview.DirectReceipt{}) {
						t.Fatal("crossed or withdrawn evidence returned a receipt")
					}
				}
				crossed := row
				crossed.Key.ID = "35353535-3535-4535-8535-353535353535"
				reject(crossed, writers, context.Context.Err)
				crossed = row
				crossed.Destination.ReceiptSHA256 = planDigest("other creation")
				reject(crossed, writers, context.Context.Err)
				crossedChain := writers
				crossedChain.Intervals = append([]sessionlaunch.WriterInterval{}, writers.Intervals...)
				wrongB := b
				wrongB.SHA256 = planDigest("other handback")
				crossedChain.Intervals[0].RecoveryBoundary = &wrongB
				reject(row, crossedChain, context.Context.Err)
				crossedChain.Intervals[0].RecoveryBoundary = &b
				crossedChain.Intervals[0].Owner.PID++
				reject(row, crossedChain, context.Context.Err)
				checks := 0
				reject(row, writers, func(context.Context) error {
					checks++
					if checks == 1 {
						return nil
					}
					return errors.New("publication authority withdrawn")
				})
				after, err := store.LoadIntake(ctx, key)
				if err != nil || !reflect.DeepEqual(after, row) || f.connects.Load() != 0 {
					t.Fatal("passive read changed the row or contacted native")
				}
				return nil
			})
		})
	}
}

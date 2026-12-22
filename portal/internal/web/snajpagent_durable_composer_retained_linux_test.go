package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDurableComposerSettlesOriginalClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode inputdelivery.ManagedIntakeMode
		want inputdelivery.ManagedIntakeState
	}{
		{"accepted Steer", inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeSent},
		{"accepted Queue", inputdelivery.ManagedIntakeQueue, inputdelivery.ManagedIntakeSent},
		{"legacy local refusal", inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeNotSent},
		{"ambiguous issue", inputdelivery.ManagedIntakeQueue, inputdelivery.ManagedIntakeDispatching},
		{"canceled adapter Steer", inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeQueued},
		{"canceled adapter Queue", inputdelivery.ManagedIntakeQueue, inputdelivery.ManagedIntakeQueued},
		{"crossed selection", inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeDispatching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			ref := f.audience.handle.Conversation
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			followerKey := key
			followerKey.ID = "35353535-3535-4535-8535-353535353535"
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
				if err != nil {
					return err
				}
				custody, dest := lead.custody, durableComposerFixtureDestination(lead)
				owner := custody.Owner
				detail, err := json.Marshal(snajpagentComposerDetail{Schema: 1, Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
					ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256, Settings: savedSnajpagentComposerSelection(lead.selection)})
				lead.release()
				if err != nil {
					return err
				}
				request := inputdelivery.ManagedIntakeRequest{Mode: tc.mode, Message: directHTTPText, SelectionSHA256: planDigest("original signed offer")}
				if tc.mode == inputdelivery.ManagedIntakeSteer {
					request.TurnID = strings.Repeat("a", 32)
				}
				row, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
				if err != nil {
					return err
				}
				if _, err := store.AdmitIntake(ctx, followerKey, dest, request, context.Context.Err); err != nil {
					return err
				}
				id := inputdelivery.ManagedIntakeAttemptID(row)
				selection := request.SelectionSHA256
				if tc.name == "crossed selection" {
					selection = planDigest("another offer")
				}
				attempt := inputdelivery.ManagedAttempt{Schema: 1, InputIssued: true,
					Key:   inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: id},
					Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: strings.Repeat("b", 32)},
					Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: snajpagentDurableComposerAction(tc.mode, request.TurnID),
						Caller: ref.Member, Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: dest.BindingRevision, Selection: selection,
						Operation: id, Wire: request.Message, TurnID: request.TurnID, ControllerGeneration: 7,
						Frontier: inputdelivery.ManagedFrontier{Sequence: 120, End: 2120, SHA256: planDigest("120")}, TextSHA256: inputdelivery.ManagedTextSHA256(request.Message), Detail: detail},
				}
				allow := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
				if won, err := store.IssueIntake(ctx, row, attempt, allow); err != nil || !won {
					return fmt.Errorf("issue fixture: %v", err)
				}
				if tc.want == inputdelivery.ManagedIntakeQueued {
					return checkCanceledComposerAdapter(t, f, store, row, attempt, request, custody)
				}
				saved := attempt
				switch tc.name {
				case "legacy local refusal":
					saved.InputProof = snajpagentIssuedNonissueProof(attempt)
				case "ambiguous issue":
				default:
					event := "future_turn_queued"
					if request.TurnID != "" {
						event = "steering_added"
					}
					saved.InputProof, err = snajpagentComposerProof(attempt, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
						RequestID: attempt.Claim.RequestID, Status: sessionview.Committed, Sequence: 121, Event: event}})
					if err != nil {
						return err
					}
				}
				if saved.InputProof.State != "" {
					if won, err := store.CAS(ctx, &attempt, saved, allow); err != nil || !won {
						return fmt.Errorf("save fixture: %v", err)
					}
				}
				original, err := store.LoadIntake(ctx, key)
				if err != nil {
					return err
				}
				lock := filepath.Join(f.config.AuthorityDir, f.audience.receipt.Slug+".lock")
				if err := os.Rename(lock, lock+".hidden"); err != nil {
					return err
				}
				t.Cleanup(func() { _ = os.Rename(lock+".hidden", lock) })
				f.server.processSnajpagentDurableSend(ctx, store, original)
				result, err := store.LoadIntake(ctx, key)
				if err != nil || result.State != tc.want || result.Sequence != original.Sequence || result.Attempt != original.Attempt {
					return fmt.Errorf("retained settlement = %s, want %s: %v", result.State, tc.want, err)
				}
				follower, err := store.LoadIntake(ctx, followerKey)
				if err != nil || follower.Head != (tc.want != inputdelivery.ManagedIntakeDispatching) || follower.Attempt != 0 || f.connects.Load() != 0 {
					return fmt.Errorf("retained settlement changed follower or contacted native: %v", err)
				}
				return nil
			})
		})
	}
}

func checkCanceledComposerAdapter(t *testing.T, f *protectedDirectHTTPFixture, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt, request inputdelivery.ManagedIntakeRequest,
	custody sessionlaunch.LeadCustody,
) error {
	t.Helper()
	ctx := t.Context()
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	installDurableComposerPeer(t, f, "", false, features, func(w *initialInputWirePeer) error {
		if err := f.directFixture(request.Message).bindWire(w); err != nil {
			return err
		}
		return w.closed()
	})
	client, read, _, err := f.server.connectSnajpagentProtectedOwner(ctx, custody)
	if err != nil {
		return err
	}
	defer client.Close()
	controller, err := client.AcquireControllerWithReserveRefusal(ctx)
	if err != nil {
		return err
	}
	exchange, err := bindSnajpagentComposerNative(client, attempt, snajpagentComposerDetail{})
	if err != nil {
		return err
	}
	pass, cancel := context.WithCancel(ctx)
	cancel()
	delivery := snajpagentDirectDelivery{key: attempt.Key, store: store, checkRead: read}
	issueErr := f.server.dispatchSnajpagentIssuedComposer(pass, store, row, attempt, delivery, exchange, controller)
	if err := client.Close(); err != nil {
		return err
	}
	awaitInitialInputPeer(t, f.done)
	current, err := store.LoadIntake(ctx, row.Key)
	if err != nil || !errors.Is(issueErr, context.Canceled) || current.State != inputdelivery.ManagedIntakeQueued ||
		!current.Head || current.Attempt != 1 || current.Native == nil || *current.Native != *attempt.Claim {
		return fmt.Errorf("adapter exited before its gate and did not queue the same attempt: %s (%v, %v)", current.State, issueErr, err)
	}
	saved, err := store.LoadIntakeAttempt(ctx, current)
	if err != nil || !snajpagentIssuedNonissue(saved) {
		return fmt.Errorf("adapter exit did not retain the exact proof: %v", err)
	}
	return nil
}

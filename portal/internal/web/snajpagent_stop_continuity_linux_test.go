package web

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

func TestSnajpagentSealedDeliveryReadsOriginalClaimWithoutAction(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	lead, err := f.reciprocalLead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ref, original := f.claim.Recipient, lead.Binding
	team := original
	team.Revision += 2
	team.Conversations = append(append([]session.BackendConversation(nil), original.Conversations...),
		session.BackendConversation{Address: "member", Incarnation: planDigest("member"), NativeID: strings.Repeat("a", 32), State: "ready"})
	first, second, current := f.claim.Owner, f.claim.Owner, f.claim.Owner
	second.InstanceID, current.InstanceID = strings.Repeat("b", 32), strings.Repeat("c", 32)
	second.StartTicks++
	current.StartTicks += 2
	seal := func(owner ownerlaunch.Owner, seq uint64) *ownerlaunch.StoppedJournalSnapshot {
		return &ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: owner, Sequence: seq, End: seq * 100, SHA256: planDigest(owner.InstanceID),
		}}
	}
	firstCut, secondCut := seal(first, 18), seal(second, 20)
	continuity := sessionlaunch.WriterContinuity{Owner: current, Incoming: secondCut, Intervals: []sessionlaunch.WriterInterval{
		{Owner: first, Binding: original, Outgoing: firstCut},
		{Owner: second, Binding: team, Incoming: firstCut, Outgoing: secondCut},
		{Owner: current, Binding: team, Incoming: secondCut},
	}}
	tests := []struct {
		kind     inputdelivery.ManagedKind
		action   inputdelivery.ComposerAction
		issuer   ownerlaunch.Owner
		frontier inputdelivery.ManagedFrontier
		proof    inputdelivery.ManagedInputProof
		want     backend.SendOutcome
	}{
		{kind: inputdelivery.ManagedDirect, issuer: first,
			frontier: inputdelivery.ManagedFrontier{Sequence: 17, End: 1700, SHA256: planDigest("prior input")},
			proof:    inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, Sequence: 18, Event: "input_received"},
			want:     backend.Accepted},
		{kind: inputdelivery.ManagedComposer, action: inputdelivery.ComposerEnqueue, issuer: second,
			frontier: inputdelivery.ManagedFrontier{Sequence: firstCut.Sequence, End: firstCut.End, SHA256: firstCut.SHA256},
			proof:    inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofRefused}, want: backend.NotSubmitted},
	}
	err = f.withProvisionedManagedStore(ctx, unix.LOCK_EX, true, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
		for i, test := range tests {
			t.Run(string(test.kind), func(t *testing.T) {
				key := inputdelivery.ManagedKey{Kind: test.kind, Session: ref.Session, Member: ref.Member,
					Conversation: ref.Incarnation, ExternalID: strings.Repeat(string(rune('1'+i)), 32)}
				const text = "original request"
				row := inputdelivery.ManagedAttempt{
					Schema: 1, Key: key,
					Claim: &inputdelivery.ManagedClaim{SessionID: test.issuer.SessionID, InstanceID: test.issuer.InstanceID, RequestID: f.claim.RequestID},
					Intent: inputdelivery.ManagedIntent{Mode: test.kind, ComposerAction: test.action, Caller: ref.Member,
						Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: 3, Selection: planDigest("original offer"),
						Operation: key.ExternalID, Wire: text, TextSHA256: inputdelivery.ManagedTextSHA256(text), ControllerGeneration: 7,
						Frontier: test.frontier, Detail: []byte("{}")},
				}
				save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
					t.Helper()
					if won, err := store.managed.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !won {
						t.Fatalf("seed saved attempt: %v, %v", won, err)
					}
				}
				save(nil, row)
				issued := row
				issued.InputIssued = true
				save(&row, issued)
				row = issued
				row.InputProof = test.proof
				row.InputProof.RequestID = row.Claim.RequestID
				row.InputProof.Detail = []byte("{}")
				save(&issued, row)
				read := func(ctx context.Context) error { return ctx.Err() }
				got, err := readSnajpagentSealedDelivery(ctx, continuity, original, ref, store.managed, row, test.issuer, read)
				if err != nil || got.Outcome != test.want ||
					test.want == backend.Accepted && got.Receipt.ClientUserMessageID != row.Key.ExternalID {
					t.Fatalf("read-only recovery = %+v, %v", got, err)
				}
				wrong := test.issuer
				wrong.StartTicks++
				if got, err := readSnajpagentSealedDelivery(ctx, continuity, original, ref, store.managed, row, wrong, read); err == nil || got.Outcome != backend.Unknown {
					t.Fatalf("wrong issuer recovery = %+v, %v", got, err)
				}
				crossed := continuity
				crossed.Intervals = append([]sessionlaunch.WriterInterval(nil), continuity.Intervals...)
				if test.kind == inputdelivery.ManagedDirect {
					cut := *firstCut
					cut.Sequence, cut.End = row.Intent.Frontier.Sequence, row.Intent.Frontier.End
					cut.SHA256 = row.Intent.Frontier.SHA256
					crossed.Intervals[0].Outgoing = &cut
				} else {
					// A changed digest at the same incoming W is a different cut.
					cut := *firstCut
					cut.SHA256 = planDigest("different cut")
					crossed.Intervals[1].Incoming = &cut
				}
				if got, err := readSnajpagentSealedDelivery(ctx, crossed, original, ref, store.managed, row, test.issuer, read); err == nil || got.Outcome != backend.Unknown {
					t.Fatalf("crossed seal recovery = %+v, %v", got, err)
				}
				revoked := func(context.Context) error { return sessionlaunch.ErrHeld }
				if got, err := readSnajpagentSealedDelivery(ctx, continuity, original, ref, store.managed, row, test.issuer, revoked); !errors.Is(err, sessionlaunch.ErrHeld) || got.Outcome != backend.Unknown {
					t.Fatalf("revoked read recovery = %+v, %v", got, err)
				}
				if after, err := store.managed.Load(ctx, key); err != nil || !reflect.DeepEqual(after, row) {
					t.Fatalf("passive recovery changed the immutable row: %v", err)
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

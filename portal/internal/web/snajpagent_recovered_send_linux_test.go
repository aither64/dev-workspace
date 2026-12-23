package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentRecoveredSendIntake(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite, func(installed *SnajpagentNewServices) {
		installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	})
	s := f.server
	s.config.SnajpagentNew.DurableSend = true
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	if landing.Code != 200 {
		t.Fatalf("fixture landing returned %d", landing.Code)
	}
	f.grant, _ = s.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if f.grant == nil {
		t.Fatal("fixture has no admitted lead")
	}
	ctx, nativeConnections := t.Context(), f.connects.Load()
	lead, err := s.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	if _, err := s.openSnajpagentRecoveredSend(ctx, lead); err == nil {
		t.Fatal("ordinary custody opened recovered Send")
	}

	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			t.Fatal(err)
		}
		runtime := s.snajpagentHistory
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		// Isolate the admission/status/worker seam from installed chain
		// selection. The matching chain is covered by the recovery donor.
		roomWithdrawn := false
		proof := &snajpagentRecoveredSend{
			writers:   sessionlaunch.WriterContinuity{Owner: lead.custody.Owner},
			boundary:  sessionview.DirectWatermark{Sequence: 10, End: 100, SHA256: planDigest("fixture B")},
			operation: planDigest("released operation"), check: func(ctx context.Context) error { return ctx.Err() },
			checkRoom: func(ctx context.Context) error {
				if roomWithdrawn {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			},
		}
		newRequest := func() *snajpagentDurableSendRequest {
			return &snajpagentDurableSendRequest{
				server: s, runtime: runtime, grant: f.grant, lead: lead, store: store, ctx: ctx,
				publicationHeld: true, recoveredSend: proof,
				transport: newSnajpagentHistoryTransport(&protectedDirectHTTPResponse{
					&protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()},
				}),
			}
		}
		op := newRequest()
		dest, err := op.destination(ctx)
		if err != nil {
			t.Fatal(err)
		}
		selected, err := op.selectDestination(ctx, dest)
		if err != nil {
			t.Fatal(err)
		}
		input := backend.DeliveryRequestV2{
			Version: 2, ClientUserMessageID: "10000000-0000-4000-8000-000000000001",
			Message: "new plain input", Mode: backend.DeliverySend, Selection: snajpagentDurableSendSelection(selected),
		}
		admit := func(input backend.DeliveryRequestV2) (backend.DeliveryStatusV2, error) {
			op := newRequest()
			if err := op.Lock(ctx); err != nil {
				t.Fatal(err)
			}
			defer op.Unlock()
			out, err := op.AdmitDeliveryV2(ctx, backend.Identity{}, input)
			if op.transport.deadline != nil {
				_ = op.transport.deadline.end(false)
			}
			return out, err
		}
		for name, altered := range map[string]backend.DeliveryRequestV2{
			"steer": {Mode: backend.DeliverySteer, Message: input.Message},
			"queue": {Mode: backend.DeliveryQueue, Message: input.Message},
			"file":  {Mode: backend.DeliverySend, Message: input.Message, AttachmentIDs: []string{"fixture"}},
			"slash": {Mode: backend.DeliverySend, Message: "/help"},
			"turn":  {Mode: backend.DeliverySend, Message: input.Message, TurnID: strings.Repeat("a", 32)},
		} {
			t.Run(name, func(t *testing.T) {
				altered.ClientUserMessageID, altered.Selection = input.ClientUserMessageID, input.Selection
				if out, err := admit(altered); err == nil || out.State != "" {
					t.Fatalf("invalid recovered send obtained delivery state %q", out.State)
				}
			})
		}
		old := selected
		old.Handle.Generation, old.OwnerInstance = strings.Repeat("a", 32), strings.Repeat("a", 32)
		oldKey := op.key("10000000-0000-4000-8000-000000000002")
		request := inputdelivery.ManagedIntakeRequest{
			Mode: inputdelivery.ManagedIntakeSend, Message: "saved old head", SelectionSHA256: planDigest("old selection"),
		}
		prior, err := store.AdmitIntake(ctx, oldKey, old, request, func(ctx context.Context) error { return ctx.Err() })
		if err != nil || !prior.Head {
			t.Fatalf("could not seed precise old head: %v", err)
		}
		if out, err := admit(input); err == nil || out.State != "" {
			t.Fatalf("fresh input overtook held head: %v %v", out.State, err)
		}
		if _, err := store.LoadIntake(ctx, op.key(input.ClientUserMessageID)); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("failed admission persisted a new row: %v", err)
		}
		if _, err := store.DropIntake(ctx, oldKey, selected, func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, inputdelivery.ErrConflict) {
			t.Fatalf("current custody could withdraw older head: %v", err)
		}
		if _, err := op.status(ctx, prior, true); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("old unresolved head entered the new inbox: %v", err)
		}
		collection := newRequest()
		listed, err := collection.DeliveriesV2(ctx, backend.Identity{})
		if collection.transport.deadline != nil {
			_ = collection.transport.deadline.end(false)
		}
		if err != nil || listed.CanEnqueue || listed.Selection != "" || len(listed.Entries) != 0 {
			t.Fatalf("held head changed collection access or advertised admission: %+v %v", listed, err)
		}

		// Independently settle the old fixture under its own custody. The
		// recovered request and repeated same-ID request keep one WAL row.
		if _, err := store.DropIntake(ctx, oldKey, old, func(ctx context.Context) error { return ctx.Err() }); err != nil {
			t.Fatal(err)
		}
		queued, err := admit(input)
		if err != nil || queued.State != backend.DeliveryQueued || queued.Receipt != nil {
			t.Fatalf("plain Send was not durably queued: %q %v", queued.State, err)
		}
		roomWithdrawn = true
		if got, err := admit(input); err != nil || got != queued {
			t.Fatalf("exact same ID did not return the saved receipt after withdrawal: %q %v", got.State, err)
		}
		stale := input
		stale.ClientUserMessageID = "10000000-0000-4000-8000-000000000003"
		if out, err := admit(stale); err == nil || out.State != "" {
			t.Fatalf("withdrawing Room admitted a fresh input: %q %v", out.State, err)
		}
		roomWithdrawn = false
		stale.Selection = planDigest("stale selector")
		if out, err := admit(stale); err != nil || out.State != backend.DeliveryNotSent || out.Receipt != nil {
			t.Fatalf("stale selector did not retain definitive nonissue: %q %v", out.State, err)
		}
		if _, err := store.DropIntake(ctx, op.key(input.ClientUserMessageID), selected, context.Context.Err); err != nil {
			return err
		}
		oldKey.ID = "10000000-0000-4000-8000-000000000004"
		prior, err = store.AdmitIntake(ctx, oldKey, old, request, context.Context.Err)
		if err != nil || !prior.Head {
			t.Fatalf("seed prior owner's physical head: %v", err)
		}
		issuer := lead.custody.Owner
		issuer.InstanceID = old.OwnerInstance
		issuer.StartTicks--
		boundary := proof.boundary
		outgoing := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: issuer, Sequence: boundary.Sequence + 3, End: boundary.End + 300, SHA256: planDigest("sealed prior"),
		}}
		proof.writers.Incoming = &outgoing
		proof.writers.Intervals = []sessionlaunch.WriterInterval{
			{Owner: issuer, Binding: lead.originalBinding, Outgoing: &outgoing, RecoveryBoundary: &boundary},
			{Owner: lead.custody.Owner, Binding: lead.originalBinding, Incoming: &outgoing},
		}
		key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: oldKey.Session,
			Member: oldKey.Member, Conversation: oldKey.Conversation, ExternalID: inputdelivery.ManagedIntakeAttemptID(prior)}
		delivery := snajpagentDirectDelivery{
			key: key, access: snajpagentDirectAccess{Owner: issuer}, bindingRevision: old.BindingRevision,
			intent: snajpagentDirectIntent{Recipient: old.Handle.Conversation, BrowserID: key.ExternalID,
				Text: request.Message, Selection: request.SelectionSHA256, Frontier: boundary},
			admission: SnajpagentReceiptAdmission{ExpectedReceiptID: old.ReceiptID, ExpectedReceiptSHA256: old.ReceiptSHA256},
		}
		issued := delivery.reservation(strings.Repeat("d", 32), 7)
		issued.InputIssued = true
		allow := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
		if won, err := store.IssueIntake(ctx, prior, issued, allow); err != nil || !won {
			t.Fatalf("seed exact issue: %t %v", won, err)
		}
		prior, err = store.LoadIntake(ctx, oldKey)
		if err != nil || !prior.Head || prior.State != inputdelivery.ManagedIntakeDispatching {
			t.Fatalf("issue lost its physical head: %v", err)
		}
		lead.recovered = true
		if held := s.processSnajpagentDurableSendWithHead(ctx, store, prior, func(_ context.Context, _ SnajpagentReceiptScope,
			due inputdelivery.ManagedIntake, _ func(*snajpagentHistoryLead, *inputdelivery.ManagedStore, inputdelivery.ManagedIntake) error,
		) error {
			return checkSnajpagentDurableHeadOwner(lead, due)
		}); !held {
			t.Fatal("worker did not hold the prior generation for the normal scan cadence")
		}
		if current, err := store.LoadIntake(ctx, oldKey); err != nil || !reflect.DeepEqual(current, prior) {
			t.Fatalf("worker changed prior head revision or due time: %v", err)
		}
		lookup := func() (backend.DeliveryStatusV2, error) {
			op := newRequest()
			out, err := op.DeliveryV2(ctx, backend.Identity{}, oldKey.ID)
			if op.transport.deadline != nil {
				_ = op.transport.deadline.end(false)
			}
			return out, err
		}
		if out, err := lookup(); err == nil || out.State != "" {
			t.Fatalf("unconfirmed prior claim exposed a terminal receipt: %q %v", out.State, err)
		}
		req, err := delivery.directRequest(issued, sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID})
		if err != nil {
			return err
		}
		committed := sessionview.DirectReceipt{Request: req, Status: sessionview.Committed,
			Sequence: boundary.Sequence + 1, Event: "input_received", Scoped: true}
		saved := issued
		saved.InputProof, err = encodeSnajpagentDirectProof(committed, req)
		if err != nil {
			return err
		}
		if won, err := store.CAS(ctx, &issued, saved, allow); err != nil || !won {
			t.Fatalf("seed committed native evidence: %t %v", won, err)
		}
		if out, err := lookup(); err != nil || out.State != backend.DeliverySent || out.Receipt == nil ||
			out.Receipt.EventSequence != committed.Sequence || out.ClientUserMessageID != oldKey.ID {
			t.Fatalf("exact prior GET did not verify native input: %q %v", out.State, err)
		}
		if current, err := store.LoadIntake(ctx, oldKey); err != nil || !reflect.DeepEqual(current, prior) {
			t.Fatalf("exact GET changed the predecessor's physical row: %v", err)
		}
		if f.connects.Load() != nativeConnections {
			t.Fatal("durable HTTP intake opened a native connection")
		}
		return nil
	})
}

func TestSnajpagentRecoveredSendDoesNotRetireLanding(t *testing.T) {
	audience := snajpagentHistoryAudience{recovered: true}
	data := pageData{ProtectedRecoveryInterval: true, ProtectedStop: true, GoalReadSupported: true, ProtectedTeam: true}
	before := snajpagentLandingContinuity(audience, &data)
	data.ProtectedDurableDelivery = true
	data.ProtectedRecoveredDeliveryKey = planDigest("recovered Send")
	if after := snajpagentLandingContinuity(audience, &data); after != before {
		t.Fatal("changing recovered Send availability retired independent page authority")
	}
}

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type legacyComposerAttempt struct {
	name, delivery, frame, header, event string
}

func TestSnajpagentDurableHeadExcludesLegacyComposerHTTP(t *testing.T) {
	for _, mode := range []legacyComposerAttempt{
		{"Steer", "steer", "steer", snajpagentSteerFrontierHeader, "steering_added"},
		{"Queue", "followUp", "queue", snajpagentQueueFrontierHeader, "future_turn_queued"},
	} {
		for _, phase := range []string{"waiting", "raced reservation", "raced issue", "same ID"} {
			t.Run(mode.name+"/"+phase, func(t *testing.T) {
				testSnajpagentDurableHeadExcludesLegacyComposerHTTP(t, mode, phase)
			})
		}
	}
}

func testSnajpagentDurableHeadExcludesLegacyComposerHTTP(t *testing.T, mode legacyComposerAttempt, phase string) {
	t.Helper()
	ctx := t.Context()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	s := f.server
	services := s.snajpagentHistory.services.protected
	services.turns = true
	installed := s.config.SnajpagentNew
	installed.CheckOperator = context.Context.Err
	installed.DurableSend = true
	installed.PairedWriter = &SnajpagentPairedWriter{
		PackageRoot: f.config.PackageRoot, AllowsDirectReadmission: true,
	}
	// Queue through the real HTTP route while keeping the worker paused.
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	store, err := s.openSnajpagentDurableStore(ctx, s.inputDeliveryDatabaseGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = s.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil ||
		!strings.Contains(landing.Body.String(), "data-protected-composer") ||
		!strings.Contains(landing.Body.String(), `data-durable-delivery="2"`) {
		t.Fatalf("protected Composer and durable inbox were not both available: HTTP %d", landing.Code)
	}
	scope := f.grant.scope
	base := "/codex/conversations/" + f.audience.receipt.Slug
	inbox := func(method, suffix, body string) *protectedHistoryResponse {
		req := httptest.NewRequestWithContext(ctx, method, f.config.BaseURL+base+"/deliveries"+suffix, strings.NewReader(body))
		req.Header.Set("Origin", f.config.BaseURL)
		req.Header.Set(snajpagentConversationScopeHeader, scope)
		if method != http.MethodPost {
			req.Body = http.NoBody
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		s.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, req)
		return response
	}
	var collection backend.DeliveryCollectionV2
	reply := inbox(http.MethodGet, "", "")
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &collection) != nil || !collection.CanEnqueue {
		t.Fatalf("durable inbox collection not writable: %d %s", reply.Code, reply.Body)
	}
	const triedID = "7e3ed09b-9e48-4936-b063-9bb4ed3af9fd"
	const finalID = "6714a298-d58a-4914-8e38-87fe9f2608d6"
	const draft = "Keep this exact Composer draft."
	intakeID := "9fd5c31f-ae45-4fef-a0c9-d4977f38879d"
	if phase == "same ID" {
		intakeID = triedID
	}
	ref := f.audience.handle.Conversation
	intakeKey := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: intakeID}
	deliveryKey := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer,
		Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: triedID}
	body, err := json.Marshal(backend.DeliveryRequestV2{
		Version: 2, ClientUserMessageID: intakeID, Message: "Durable FIFO head.",
		Selection: collection.Selection, Mode: backend.DeliverySend,
	})
	if err != nil {
		t.Fatal(err)
	}
	admit := func() error {
		reply := inbox(http.MethodPost, "", string(body))
		var status backend.DeliveryStatusV2
		if reply.Code != http.StatusAccepted || json.Unmarshal(reply.Body.Bytes(), &status) != nil ||
			status.ClientUserMessageID != intakeID || status.State != backend.DeliveryQueued || status.Receipt != nil {
			return fmt.Errorf("durable Send was not queued: %d %s", reply.Code, reply.Body)
		}
		return nil
	}

	const seq = 120
	turn := strings.Repeat("a", 32)
	watermark := initialInputFrame{"seq": seq, "end": 4096, "sha256": planDigest("working cut")}
	observe := (*initialInputWirePeer).closed
	nextExchange := observe
	f.native.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		run := nextExchange
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", "control", "receipts", "queue", "steer", "queue_read"},
			}); err != nil {
				return err
			}
			if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"schema": 4, "seq": seq, "end": 4096, "sha256": watermark["sha256"],
				"active": true, "active_turn_id": turn, "managed_new_off_v1": 1,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
			}}); err != nil {
				return err
			}
			return run(w)
		})
		f.done = done
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, context.Context.Err, err
	}
	offer := func() string {
		t.Helper()
		response := f.mountedRequest(t, base+"/activity", scope, nil)
		awaitInitialInputPeer(t, f.done)
		selector := response.Header().Get(mode.header)
		if response.Code != http.StatusOK || !messageDigestPattern.MatchString(selector) {
			t.Fatalf("working Activity lacked a signed %s offer: %d %s", mode.name, response.Code, response.Body)
		}
		return selector
	}
	selector := offer()
	if phase == "waiting" || phase == "same ID" {
		if err := admit(); err != nil {
			t.Fatal(err)
		}
	}

	var atProbe atomic.Bool
	var probedID atomic.Pointer[string]
	if phase == "raced issue" {
		// Admit inside the ordinary action guard immediately after
		// the legacy reservation is visible and before its issue CAS.
		admitSend := services.admitSend
		services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
			if err := admitSend(ctx, scope, lead, selection); err != nil || !atProbe.Load() {
				return err
			}
			reserved, err := store.Load(ctx, deliveryKey)
			if errors.Is(err, inputdelivery.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if reserved.InputIssued || reserved.Retired || reserved.Claim == nil || reserved.Claim.RequestID != *probedID.Load() {
				return errors.New("racing admission missed the unissued legacy reservation")
			}
			atProbe.Store(false)
			return admit()
		}
	}
	wire := func(w *initialInputWirePeer, allowIssue bool) error {
		if err := f.directFixture(draft).bindWire(w); err != nil {
			return err
		}
		owner := f.host.owner
		if mode.frame == "queue" {
			if err := w.exchange(initialInputFrame{
				"type": "queue_read", "session": owner.SessionID, "instance": owner.InstanceID, "after": 0,
			}, initialInputFrame{
				"type": "queue_page", "status": "ok", "session": owner.SessionID, "instance": owner.InstanceID,
				"watermark": watermark, "armed": false, "more": false, "entries": []initialInputFrame{},
			}); err != nil {
				return err
			}
		}
		lookup, err := w.read()
		id, _ := lookup["id"].(string)
		if err != nil || len(lookup) != 2 || lookup["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
			return fmt.Errorf("expected pre-issue receipt probe: %v", err)
		}
		if !allowIssue {
			probedID.Store(&id)
			switch phase {
			case "raced reservation":
				// The draft passed Activity, scope, and native
				// controller binding. The durable POST now wins.
				if err := admit(); err != nil {
					return err
				}
			case "raced issue":
				atProbe.Store(true)
			}
		}
		if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
			return err
		}
		if !allowIssue {
			return w.closed()
		}
		command := initialInputFrame{"type": mode.frame, "generation": directFixtureGeneration, "id": id, "text": draft}
		reply := initialInputFrame{"type": "result", "id": id, "status": sessionview.Committed,
			"seq": seq + 10, "event": mode.event, "draft_cleared": 0}
		if mode.frame == "steer" {
			command["turn_id"], reply["turn_id"] = turn, turn
		}
		if err := w.exchange(command, reply); err != nil {
			return err
		}
		return w.closed()
	}
	post := func(id, selected string) *protectedHistoryResponse {
		t.Helper()
		data, err := json.Marshal(map[string]any{
			"clientUserMessageId": id, "message": draft, "delivery": mode.delivery, "retry": false,
		})
		if err != nil {
			t.Fatal(err)
		}
		return f.post(t, scope, selected, string(data), nil, nil)
	}
	nextExchange = func(w *initialInputWirePeer) error { return wire(w, false) }
	f.done = nil
	blocked := post(triedID, selector)
	if f.done != nil {
		awaitInitialInputPeer(t, f.done)
	}
	var rejection struct {
		Code                        string
		NotSent, Retryable, Pending bool
	}
	if err := json.Unmarshal(blocked.Body.Bytes(), &rejection); err != nil {
		t.Fatal(err)
	}
	if phase == "same ID" {
		if blocked.Code != http.StatusConflict || rejection.Code != "message_delivery_unknown" || rejection.NotSent {
			t.Errorf("same UUID conflict lost its ambiguity: %d %s", blocked.Code, blocked.Body)
		}
	} else if blocked.Code != http.StatusServiceUnavailable || rejection.Code != "message_not_sent" ||
		!rejection.NotSent || rejection.Retryable || rejection.Pending {
		t.Errorf("pre-issue head conflict did not return control to the draft: %d %s", blocked.Code, blocked.Body)
	}
	for _, header := range []string{snajpagentSendRenewalHeader, snajpagentInputEventHeader, "X-Workspace-Controller-Busy"} {
		if blocked.Header().Get(header) != "" {
			t.Errorf("untouched draft received %s=%q", header, blocked.Header().Get(header))
		}
	}

	current, err := store.LoadIntake(ctx, intakeKey)
	if err != nil || !current.Head || current.State != inputdelivery.ManagedIntakeQueued ||
		current.Attempt != 0 || current.Native != nil || current.Revision != 1 {
		t.Fatalf("legacy POST changed or missed durable head: %+v %v", current, err)
	}
	attempt, err := store.Load(ctx, deliveryKey)
	if phase == "raced issue" {
		if err != nil || attempt.InputIssued || !attempt.Retired || attempt.Claim == nil ||
			probedID.Load() == nil || attempt.Claim.RequestID != *probedID.Load() || attempt.InputProof.State != "" {
			t.Errorf("pre-issue loser: issued=%t retired=%t proof=%q err=%v",
				attempt.InputIssued, attempt.Retired, attempt.InputProof.State, err)
		}
	} else if !errors.Is(err, inputdelivery.ErrNotFound) {
		t.Errorf("pre-reservation refusal left a Composer row: %v", err)
	}
	deliveryKey.Kind = inputdelivery.ManagedDirect
	if _, err := store.Load(ctx, deliveryKey); !errors.Is(err, inputdelivery.ErrNotFound) {
		t.Errorf("legacy draft switched to Direct: %v", err)
	}
	if strings.HasPrefix(phase, "raced") && probedID.Load() == nil {
		t.Fatal("late conflict did not reach the native pre-issue probe")
	}

	// Settle the fixture's already-proved no-effect durable head.
	// The regular store transition frees its FIFO slot.
	won, err := store.RefuseIntake(ctx, current, context.Context.Err)
	if err != nil || !won {
		t.Fatalf("settling the durable head: %t %v", won, err)
	}
	reply = inbox(http.MethodGet, "/"+intakeID, "")
	var status backend.DeliveryStatusV2
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil || status.State != backend.DeliveryNotSent {
		t.Fatalf("settled head did not publish its terminal status: %d %s", reply.Code, reply.Body)
	}
	nextExchange = observe
	selector = offer()
	nextExchange = func(w *initialInputWirePeer) error { return wire(w, true) }
	ok := post(finalID, selector)
	awaitInitialInputPeer(t, f.done)
	var received backend.SendReceipt
	if ok.Code != http.StatusAccepted || json.Unmarshal(ok.Body.Bytes(), &received) != nil ||
		received.ClientUserMessageID != finalID || received.Steered != (mode.frame == "steer") ||
		ok.Header().Get(snajpagentInputEventHeader) != fmt.Sprintf("event/%d/%s", seq+10, mode.event) {
		t.Fatalf("same draft could not issue after settlement: %d %s", ok.Code, ok.Body)
	}
	deliveryKey.Kind, deliveryKey.ExternalID = inputdelivery.ManagedComposer, finalID
	issued, err := store.Load(ctx, deliveryKey)
	if err != nil || !issued.InputIssued || issued.Intent.Wire != draft ||
		issued.InputProof.State != inputdelivery.ManagedProofAccepted || issued.InputProof.Event != mode.event {
		t.Fatalf("one successful original-mode issue was not retained: %+v %v", issued, err)
	}
}

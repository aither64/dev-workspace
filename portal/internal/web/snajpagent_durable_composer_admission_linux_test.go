package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

func TestSnajpagentDurableComposerAdmissionDuringNativeReply(t *testing.T) {
	ctx := t.Context()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	configureDurableComposerRoute(f)
	f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })
	f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if grant == nil {
		t.Fatal("protected landing did not issue a grant")
	}
	basePath := "/codex/conversations/" + f.audience.receipt.Slug
	turn := strings.Repeat("a", 32)
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
	activity := f.mountedRequest(t, basePath+"/activity", grant.scope, nil)
	awaitInitialInputPeer(t, f.done)
	offer := activity.Header().Get(snajpagentSteerFrontierHeader)
	if activity.Code != http.StatusOK || offer == "" {
		t.Fatal("Activity did not sign a Steer offer")
	}
	collectionResponse := f.mountedRequest(t, basePath+"/deliveries", grant.scope, nil)
	var collection backend.DeliveryCollectionV2
	if err := json.Unmarshal(collectionResponse.Body.Bytes(), &collection); err != nil ||
		collectionResponse.Code != http.StatusOK || !collection.CanEnqueue {
		t.Fatalf("collection did not advertise plain Send: %d %v", collectionResponse.Code, err)
	}
	post := func(ctx context.Context, input backend.DeliveryRequestV2) *protectedHistoryResponse {
		return postDurableComposerFixture(t, ctx, f, grant.scope, input)
	}
	queued := func(response *protectedHistoryResponse, input backend.DeliveryRequestV2) (backend.DeliveryStatusV2, error) {
		var status backend.DeliveryStatusV2
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || response.Code != http.StatusAccepted ||
			status.State != backend.DeliveryQueued || status.ClientUserMessageID != input.ClientUserMessageID || status.Mode != input.Mode {
			return status, fmt.Errorf("%s admission: HTTP %d %s", input.Mode, response.Code, response.Body)
		}
		return status, nil
	}
	first := backend.DeliveryRequestV2{Version: 2, ClientUserMessageID: directHTTPBrowserID, Mode: backend.DeliverySteer,
		TurnID: turn, Message: directHTTPText, Selection: offer}
	installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
	firstStatus, err := queued(post(ctx, first), first)
	if err != nil {
		t.Fatal(err)
	}
	awaitInitialInputPeer(t, f.done)

	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		ref := f.audience.handle.Conversation
		key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: first.ClientUserMessageID}
		row, err := store.LoadIntake(ctx, key)
		if err != nil {
			return err
		}
		frameReceived, releaseReply, workerDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
		installDurableComposerPeer(t, f, turn, true, features, func(w *initialInputWirePeer) error {
			if err := f.directFixture(first.Message).bindWire(w); err != nil {
				return err
			}
			probe, err := w.read()
			if err != nil {
				return err
			}
			nativeID, _ := probe["id"].(string)
			if probe["type"] != "receipt" || !snajpagentNativeID.MatchString(nativeID) {
				return errors.New("worker did not check the original native receipt")
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": nativeID, "status": "unknown"}); err != nil {
				return err
			}
			if err := w.expect(initialInputFrame{"type": "steer", "id": nativeID, "generation": 7, "text": first.Message, "turn_id": turn}); err != nil {
				return err
			}
			close(frameReceived)
			select {
			case <-releaseReply:
			case <-ctx.Done():
				return ctx.Err()
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": nativeID, "status": "committed", "seq": 121,
				"event": "steering_added", "turn_id": turn, "draft_cleared": 0}); err != nil {
				return err
			}
			return w.closed()
		})
		go func() {
			defer close(workerDone)
			f.server.processSnajpagentDurableSend(ctx, store, row)
		}()
		defer func() {
			close(releaseReply)
			<-workerDone
		}()
		select {
		case <-frameReceived:
		case <-workerDone:
			return errors.New("worker exited before the first native frame")
		case <-time.After(3 * time.Second):
			return errors.New("first native frame did not arrive")
		}
		firstPeer := f.done
		t.Cleanup(func() { awaitInitialInputPeer(t, firstPeer) })
		inFlight, err := store.LoadIntake(ctx, key)
		if err != nil || inFlight.State != inputdelivery.ManagedIntakeDispatching {
			return fmt.Errorf("first row not in flight: %v", err)
		}

		plain := backend.DeliveryRequestV2{Version: 2, ClientUserMessageID: "24242424-2424-4424-8424-242424242424",
			Mode: backend.DeliverySend, Message: "plain control", Selection: collection.Selection}
		plainCtx, cancelPlain := context.WithTimeout(ctx, 1200*time.Millisecond)
		plainStatus, err := queued(post(plainCtx, plain), plain)
		cancelPlain()
		if err != nil || plainStatus.Sequence <= firstStatus.Sequence {
			return fmt.Errorf("plain Send blocked on the same exclusion: %v", err)
		}
		t.Log("plain Send accepted while the first native reply was held")

		second := first
		second.ClientUserMessageID, second.Message = "35353535-3535-4535-8535-353535353535", "second Steer"
		installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
		secondCtx, cancelSecond := context.WithTimeout(ctx, 1200*time.Millisecond)
		secondStatus, err := queued(post(secondCtx, second), second)
		cancelSecond()
		if err != nil {
			return fmt.Errorf("second targeted POST waited for preceding native reply: %w", err)
		}
		awaitInitialInputPeer(t, f.done)
		key.ID = second.ClientUserMessageID
		saved, err := store.LoadIntake(ctx, key)
		if err != nil || saved.Head || saved.Native != nil || secondStatus.Sequence <= plainStatus.Sequence {
			return fmt.Errorf("later admission overtook original FIFO or issued a native frame: %v", err)
		}
		return nil
	})
}

func TestSnajpagentDurableComposerAdmitsBehindWaitingSend(t *testing.T) {
	ctx := t.Context()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	configureDurableComposerRoute(f)
	f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })

	base := "/codex/conversations/" + f.audience.receipt.Slug
	f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if grant == nil {
		t.Fatal("protected landing did not issue a grant")
	}
	w := f.mountedRequest(t, base+"/deliveries", grant.scope, nil)
	var collection backend.DeliveryCollectionV2
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &collection) != nil || !collection.CanEnqueue {
		t.Fatalf("scoped collection: HTTP %d", w.Code)
	}
	post := func(request backend.DeliveryRequestV2) backend.DeliveryStatusV2 {
		t.Helper()
		w := postDurableComposerFixture(t, ctx, f, grant.scope, request)
		var status backend.DeliveryStatusV2
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &status) != nil ||
			status.ClientUserMessageID != request.ClientUserMessageID ||
			status.State != backend.DeliveryQueued || status.Mode != request.Mode {
			t.Fatalf("%s admission: HTTP %d %s", request.Mode, w.Code, w.Body)
		}
		return status
	}
	statuses := []backend.DeliveryStatusV2{post(backend.DeliveryRequestV2{
		Version: 2, ClientUserMessageID: directHTTPBrowserID, Mode: backend.DeliverySend,
		Message: directHTTPText, Selection: collection.Selection,
	})}
	if f.connects.Load() != 0 {
		t.Fatal("plain admission reached the native peer")
	}

	turn := strings.Repeat("a", 32)
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
	activity := f.mountedRequest(t, base+"/activity", grant.scope, nil)
	awaitInitialInputPeer(t, f.done)
	if activity.Code != http.StatusOK {
		t.Fatalf("scoped Activity: HTTP %d", activity.Code)
	}
	for _, request := range []backend.DeliveryRequestV2{
		{Version: 2, ClientUserMessageID: "24242424-2424-4424-8424-242424242424", Mode: backend.DeliverySteer,
			TurnID: turn, Message: "steer after Send", Selection: activity.Header().Get(snajpagentSteerFrontierHeader)},
		{Version: 2, ClientUserMessageID: "35353535-3535-4535-8535-353535353535", Mode: backend.DeliveryQueue,
			Message: "queue after Send", Selection: activity.Header().Get(snajpagentQueueFrontierHeader)},
	} {
		if request.Selection == "" {
			t.Fatalf("Activity did not sign the %s offer", request.Mode)
		}
		installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
		statuses = append(statuses, post(request))
		awaitInitialInputPeer(t, f.done)
	}
	if statuses[0].Sequence >= statuses[1].Sequence || statuses[1].Sequence >= statuses[2].Sequence {
		t.Fatal("HTTP admission changed the order of the three requests")
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		ref := f.audience.handle.Conversation
		for i, status := range statuses {
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member,
				Conversation: ref.Incarnation, ID: status.ClientUserMessageID}
			row, err := store.LoadIntake(ctx, key)
			if err != nil {
				return err
			}
			if row.Head != (i == 0) || row.State != inputdelivery.ManagedIntakeQueued ||
				row.Attempt != 0 || row.Native != nil || row.Request == nil ||
				row.Request.Mode != inputdelivery.ManagedIntakeMode(status.Mode) {
				return fmt.Errorf("%s unexpectedly became issuable or changed mode: state=%s head=%t attempt=%d",
					status.Mode, row.State, row.Head, row.Attempt)
			}
		}
		return nil
	})
}

func postDurableComposerFixture(t *testing.T, ctx context.Context, f *protectedDirectHTTPFixture, scope string,
	input backend.DeliveryRequestV2,
) *protectedHistoryResponse {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, f.config.BaseURL+"/codex/conversations/"+f.audience.receipt.Slug+"/deliveries", strings.NewReader(string(body)))
	request.Header.Set("Origin", f.config.BaseURL)
	request.Header.Set(snajpagentConversationScopeHeader, scope)
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	func() {
		defer func() {
			if caught := recover(); caught == http.ErrAbortHandler {
				response.Code = 0
			} else if caught != nil {
				panic(caught)
			}
		}()
		f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, request)
	}()
	return response
}

func TestSnajpagentDurableComposerAdmissionRechecksAfterObservation(t *testing.T) {
	for _, change := range []string{"Drop", "Stop", "grant loss", "authority drift"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })
			f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
			grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
			if grant == nil {
				t.Fatal("protected landing did not issue a grant")
			}
			basePath := "/codex/conversations/" + f.audience.receipt.Slug
			turn := strings.Repeat("a", 32)
			features := []string{"observe", "control", "receipts", "steer"}
			installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
			activity := f.mountedRequest(t, basePath+"/activity", grant.scope, nil)
			awaitInitialInputPeer(t, f.done)
			offer := activity.Header().Get(snajpagentSteerFrontierHeader)
			if activity.Code != http.StatusOK || offer == "" {
				t.Fatal("Activity did not sign a Steer offer")
			}
			readStarted, resume := make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			}()
			installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed, func(initialInputFrame) {
				close(readStarted)
				<-resume
			})
			postCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			result := make(chan *protectedHistoryResponse, 1)
			input := backend.DeliveryRequestV2{Version: 2, ClientUserMessageID: directHTTPBrowserID,
				Mode: backend.DeliverySteer, TurnID: turn, Message: directHTTPText, Selection: offer}
			go func() { result <- postDurableComposerFixture(t, postCtx, f, grant.scope, input) }()
			select {
			case <-readStarted:
			case <-postCtx.Done():
				t.Fatal("passive observation did not reach the owner")
			}
			ref := f.audience.handle.Conversation
			switch change {
			case "Drop":
				drop := f.mountedRequest(t, basePath+"/deliveries/"+input.ClientUserMessageID, grant.scope, func(request *http.Request) {
					request.Method = http.MethodDelete
					request.Header.Set("Origin", f.config.BaseURL)
				})
				if drop.Code != http.StatusOK || !strings.Contains(drop.Body.String(), `"state":"withdrawn"`) {
					t.Fatalf("Drop did not win during the passive read: %d %s", drop.Code, drop.Body)
				}
			case "Stop":
				stopStore := stop.Store{Root: f.config.UserStateRoot}
				dir, err := stopStore.RetainedDirectory(ref)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				writeDeliveryClaimStop(t, deliveryClaimFixture{server: f.server, stopDir: dir, claim: f.directFixture(input.Message).claim}, false)
			case "grant loss":
				f.server.snajpagentHistory.retireHistoryGrant(grant)
			case "authority drift":
				f.send.Store(false)
			}
			close(resume)
			select {
			case response := <-result:
				if change == "Drop" {
					if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"state":"withdrawn"`) {
						t.Fatalf("POST resurrected Drop: %d %s", response.Code, response.Body)
					}
				} else if response.Code == http.StatusAccepted {
					t.Fatalf("POST admitted after %s", change)
				}
			case <-postCtx.Done():
				t.Fatal("POST did not finish after releasing observation")
			}
			awaitInitialInputPeer(t, f.done)
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: input.ClientUserMessageID}
				row, err := store.LoadIntake(ctx, key)
				if change == "Drop" {
					if err == nil && row.State == inputdelivery.ManagedIntakeDropped && row.Attempt == 0 {
						return nil
					}
				} else if errors.Is(err, inputdelivery.ErrNotFound) {
					return nil
				}
				return fmt.Errorf("invalid retained state after %s: %s (%v)", change, row.State, err)
			})
		})
	}
}

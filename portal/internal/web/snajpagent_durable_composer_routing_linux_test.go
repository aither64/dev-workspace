package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDurableComposerRouting(t *testing.T) {
	for _, test := range []struct {
		name, event string
		mode        backend.DeliveryMode
		ended       bool
	}{
		{"Steer succeeds", "steering_added", backend.DeliverySteer, false},
		{"Steer ends", "", backend.DeliverySteer, true},
		{"Queue survives lost response", "future_turn_queued", backend.DeliveryQueue, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })

			active := strings.Repeat("a", 32)
			features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
			browserScope := ""
			landing := func() {
				t.Helper()
				w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
				grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
				if w.Code != http.StatusOK || grant == nil {
					t.Fatalf("durable landing status: %d", w.Code)
				}
				browserScope = grant.scope
			}
			landing()
			call := func(method, suffix string, input *backend.DeliveryRequestV2, loseReply bool, receiptHeaders ...string) *protectedHistoryResponse {
				t.Helper()
				var body string
				if input != nil {
					b, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					body = string(b)
				}
				path := f.config.BaseURL + "/codex/conversations/" + f.audience.receipt.Slug + "/deliveries" + suffix
				r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
				r.Header.Set("Origin", f.config.BaseURL)
				r.Header.Set(snajpagentConversationScopeHeader, browserScope)
				for _, value := range receiptHeaders {
					r.Header.Add("X-Workspace-Delivery-Receipts", value)
				}
				if input == nil {
					r.Body = http.NoBody
				}
				w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				if loseReply {
					w.before = func() { panic(http.ErrAbortHandler) }
				}
				func() {
					defer func() {
						if caught := recover(); caught != nil && caught != http.ErrAbortHandler {
							panic(caught)
						}
					}()
					f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{w}, r)
				}()
				return w
			}
			modes := func(want ...backend.DeliveryMode) {
				t.Helper()
				w := call(http.MethodGet, "", nil, false)
				var got backend.DeliveryCollectionV2
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
					!got.CanEnqueue || !slices.Equal(got.Modes, want) || !messageDigestPattern.MatchString(got.Selection) {
					t.Fatalf("scoped delivery modes: HTTP %d, modes %v", w.Code, got.Modes)
				}
			}
			f.server.config.SnajpagentNew.DurableSendComposer = false
			modes(backend.DeliverySend)
			id := directHTTPBrowserID
			input := backend.DeliveryRequestV2{Version: 2, ClientUserMessageID: id, Mode: test.mode,
				Message: directHTTPText, Selection: planDigest("unqualified offer")}
			header := snajpagentQueueFrontierHeader
			if test.mode == backend.DeliverySteer {
				input.TurnID, header = active, snajpagentSteerFrontierHeader
			}
			if w := call(http.MethodPost, "", &input, false); w.Code != http.StatusBadRequest {
				t.Fatalf("disabled targeted POST = %d", w.Code)
			}
			f.server.config.SnajpagentNew.DurableSendComposer = true
			modes(backend.DeliverySend, backend.DeliverySteer, backend.DeliveryQueue)
			if f.connects.Load() != 0 {
				t.Fatal("collection or disabled POST called the native peer")
			}

			awaitPeer := func() {
				t.Helper()
				select {
				case err := <-f.done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(4 * time.Second):
					t.Fatal("expected scoped native observation did not finish")
				}
			}
			installDurableComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
			activity := f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", browserScope, nil)
			awaitPeer()
			offer := activity.Header().Get(header)
			if activity.Code != http.StatusOK || offer == "" {
				t.Fatal("existing Activity did not sign the targeted offer")
			}

			installDurableComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
			stale := call(http.MethodPost, "", &input, false)
			awaitPeer()
			if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "delivery_selection_changed") {
				t.Fatalf("stale signed offer was not held: HTTP %d, %s", stale.Code, stale.Body)
			}
			ref := f.audience.handle.Conversation
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if _, err := store.LoadIntake(ctx, key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("stale offer created a row: %v", err)
				}
				return nil
			})
			input.Selection = offer
			installDurableComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
			lost := call(http.MethodPost, "", &input, true)
			awaitPeer()
			if lost.Body.Len() != 0 {
				t.Fatal("did not lose the acknowledged HTTP response")
			}

			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			// A browser grant and the operator are not required by the worker.
			operator := f.server.config.SnajpagentNew.CheckOperator
			f.server.config.SnajpagentNew.CheckOperator = func(context.Context) error { return sessionlaunch.ErrHeld }
			f.withStore(t, func(discovery *inputdelivery.ManagedStore) error {
				load := func() inputdelivery.ManagedIntake {
					t.Helper()
					row, err := discovery.LoadIntake(ctx, key)
					if err != nil {
						t.Fatal(err)
					}
					return row
				}
				queued := load()
				if queued.State != inputdelivery.ManagedIntakeQueued || queued.Request == nil ||
					queued.Request.SelectionSHA256 != offer || queued.Request.TurnID != input.TurnID || !queued.Head {
					t.Fatal("cold store lost the frozen targeted admission")
				}
				var nativeID string
				issueTurn := active
				if test.ended {
					issueTurn = ""
				}
				installDurableComposerPeer(t, f, issueTurn, true, features, func(w *initialInputWirePeer) error {
					if test.ended {
						return w.closed()
					}
					if err := f.directFixture(input.Message).bindWire(w); err != nil {
						return err
					}
					if test.mode == backend.DeliveryQueue {
						if err := w.exchange(initialInputFrame{"type": "queue_read", "session": ref.NativeID,
							"instance": queued.Destination.OwnerInstance, "after": 0},
							initialInputFrame{"type": "queue_page", "status": "ok", "session": ref.NativeID,
								"instance": queued.Destination.OwnerInstance, "watermark": initialInputFrame{
									"seq": 120, "end": 2120, "sha256": planDigest("120")},
								"armed": false, "more": false, "entries": []initialInputFrame{{
									"queue_id": strings.Repeat("b", 32), "queue_seq": 15, "text_seq": 19,
									"text": input.Message, "editable": true,
								}}}); err != nil {
							return err
						}
					}
					probe, err := w.read()
					if err != nil {
						return err
					}
					nativeID, _ = probe["id"].(string)
					if probe["type"] != "receipt" || len(probe) != 2 || !snajpagentNativeID.MatchString(nativeID) {
						return sessionlaunch.ErrConflict
					}
					if err := w.reply(initialInputFrame{"type": "result", "id": nativeID, "status": "unknown"}); err != nil {
						return err
					}
					frame := initialInputFrame{"type": string(test.mode), "id": nativeID, "generation": 7, "text": input.Message}
					if input.TurnID != "" {
						frame["turn_id"] = input.TurnID
					}
					if err := w.expect(frame); err != nil {
						return err
					}
					// Stop may now wait for the real destination fence, but cannot
					// cancel a Composer frame that has passed the write callback.
					releaseStop := f.server.snajpagentPlainSendPriority.awaitStop(f.audience.handle)
					defer releaseStop()
					current := load()
					if current.Native == nil || current.Native.RequestID != nativeID ||
						current.State != inputdelivery.ManagedIntakeDispatching || current.AttemptKey().ExternalID == id {
						return errors.New("Composer frame preceded the verified private SQL issue")
					}
					if test.mode == backend.DeliveryQueue {
						// No response reached the worker, and the queued row can
						// already be consumed before the receipt is recovered.
						return nil
					}
					reply := initialInputFrame{"type": "result", "id": nativeID, "status": "committed",
						"seq": 121, "event": test.event, "turn_id": input.TurnID, "draft_cleared": 0}
					if err := w.reply(reply); err != nil {
						return err
					}
					return w.closed()
				})
				f.server.processSnajpagentDurableSend(ctx, discovery, queued)
				awaitPeer()
				current := load()
				if test.ended {
					if current.State != inputdelivery.ManagedIntakeNotSent || current.Native != nil || current.Attempt != 0 {
						return errors.New("exact ended turn did not retire the unissued original")
					}
					return nil
				}
				if test.mode == backend.DeliveryQueue {
					if current.State != inputdelivery.ManagedIntakeDispatching || current.Native.RequestID != nativeID {
						return errors.New("lost native acknowledgement lost the original linked queue request")
					}
					for _, status := range []sessionview.ReceiptStatus{sessionview.Unknown, sessionview.Committed} {
						installDurableComposerPeer(t, f, "", false, []string{"observe", "receipts", "queue"}, func(w *initialInputWirePeer) error {
							reply := initialInputFrame{"type": "result", "id": nativeID, "status": status}
							if status == sessionview.Committed {
								reply["seq"], reply["event"], reply["draft_cleared"] = 121, test.event, 0
							}
							if err := w.exchange(initialInputFrame{"type": "receipt", "id": nativeID}, reply); err != nil {
								return err
							}
							return w.closed()
						})
						f.server.processSnajpagentDurableSend(ctx, discovery, current)
						awaitPeer()
						current = load()
						if current.Native == nil || current.Native.RequestID != nativeID || current.Attempt != 1 ||
							(status == sessionview.Unknown && current.State != inputdelivery.ManagedIntakeDispatching) {
							return errors.New("passive lookup changed or retired an ambiguous queue claim")
						}
					}
				}
				attempt, err := discovery.LoadIntakeAttempt(ctx, current)
				if err != nil || current.State != inputdelivery.ManagedIntakeSent || attempt.InputProof.Event != test.event ||
					attempt.InputProof.Sequence != 121 || attempt.InputProof.TurnID != input.TurnID {
					return fmt.Errorf("worker did not settle the exact original native event: %w", err)
				}
				return nil
			})
			f.server.config.SnajpagentNew.CheckOperator = operator
			landing()
			before := f.connects.Load()
			lookup := call(http.MethodGet, "/"+id, nil, false)
			duplicate := call(http.MethodPost, "", &input, false)
			var got, again backend.DeliveryStatusV2
			if lookup.Code != http.StatusOK || duplicate.Code != http.StatusAccepted ||
				json.Unmarshal(lookup.Body.Bytes(), &got) != nil || json.Unmarshal(duplicate.Body.Bytes(), &again) != nil ||
				!reflect.DeepEqual(got, again) || got.Sequence == 0 || got.Mode != test.mode ||
				strings.Contains(duplicate.Body.String(), input.Message) || f.connects.Load() != before {
				t.Fatalf("saved receipt lookup/duplicate changed the durable result: GET %d POST %d", lookup.Code, duplicate.Code)
			}
			if test.ended {
				if got.State != backend.DeliveryNotSent || got.Receipt != nil {
					t.Fatal("ended Steer did not publish the exact terminal refusal")
				}
			} else if got.State != backend.DeliverySent || got.Receipt == nil ||
				got.Receipt.EventKind != test.event || got.Receipt.EventSequence != 121 ||
				got.Receipt.TurnID != input.TurnID || got.Receipt.QueueID != "" {
				t.Fatal("published receipt did not preserve the exact event and turn/queue contract")
			}

			// Switch off fresh targeted admission while all saved rows are
			// terminal. The serving pair must still recover those receipts.
			f.server.config.SnajpagentNew.DurableSendComposer = false
			list := func(values ...string) backend.DeliveryCollectionV2 {
				t.Helper()
				response := call(http.MethodGet, "", nil, false, values...)
				var collection backend.DeliveryCollectionV2
				if err := json.Unmarshal(response.Body.Bytes(), &collection); err != nil || response.Code != http.StatusOK ||
					!collection.CanEnqueue || !slices.Equal(collection.Modes, []backend.DeliveryMode{backend.DeliverySend}) {
					t.Fatalf("disabled Composer receipt read: HTTP %d %s", response.Code, response.Body)
				}
				return collection
			}
			current := list("queue-sequence")
			if !reflect.DeepEqual(current.Entries, []backend.DeliveryStatusV2{got}) {
				t.Fatal("compatible collection lost the retained exact terminal outcome")
			}
			oldEntries := current.Entries
			if got.Receipt != nil && got.Mode == backend.DeliveryQueue {
				oldEntries = nil
			}
			for _, headers := range [][]string{nil, {"other"}, {"queue-sequence", "queue-sequence"}, {"queue-sequence, other"}} {
				old := list(headers...)
				if !slices.EqualFunc(old.Entries, oldEntries, func(a, b backend.DeliveryStatusV2) bool { return reflect.DeepEqual(a, b) }) {
					t.Fatal("legacy collection did not omit only incompatible terminal Queue")
				}
			}
			if test.mode != backend.DeliveryQueue {
				return
			}
			for _, method := range []string{http.MethodGet, http.MethodDelete} {
				response := call(method, "/"+id, nil, false)
				var exact backend.DeliveryStatusV2
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &exact) != nil || !reflect.DeepEqual(exact, got) {
					t.Fatalf("%s lost exact terminal receipt: HTTP %d %s", method, response.Code, response.Body)
				}
			}
			plain := backend.DeliveryRequestV2{Version: 2, ClientUserMessageID: "24242424-2424-4424-8424-242424242424",
				Mode: backend.DeliverySend, Message: "plain control", Selection: current.Selection}
			response := call(http.MethodPost, "", &plain, false)
			var outstanding backend.DeliveryStatusV2
			if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &outstanding) != nil || outstanding.State != backend.DeliveryQueued {
				t.Fatalf("plain follower was not accepted: HTTP %d %s", response.Code, response.Body)
			}
			if legacy := list(); !reflect.DeepEqual(legacy.Entries, []backend.DeliveryStatusV2{outstanding}) {
				t.Fatal("legacy collection lost an outstanding row")
			}
			if compatible := list("queue-sequence"); !reflect.DeepEqual(compatible.Entries, []backend.DeliveryStatusV2{got, outstanding}) {
				t.Fatal("compatible collection lost the original FIFO order")
			}

		})
	}
}

func configureDurableComposerRoute(f *protectedDirectHTTPFixture) {
	s := f.server
	installed := s.config.SnajpagentNew
	installed.DurableSend, installed.DurableSendComposer, installed.CheckOperator = true, true, context.Context.Err
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot, AllowsDirectReadmission: true}
	s.snajpagentHistory.services.protected.turns = true
	s.installedTeams = &agentteams.Installed{}
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
}

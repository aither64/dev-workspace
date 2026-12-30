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
	"golang.org/x/sys/unix"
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
			f := newDurableFullComposerFixture(t)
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
			modes := func(want ...backend.DeliveryMode) backend.DeliveryCollectionV2 {
				t.Helper()
				w := call(http.MethodGet, "", nil, false)
				var got backend.DeliveryCollectionV2
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
					!got.CanEnqueue || !slices.Equal(got.Modes, want) || !messageDigestPattern.MatchString(got.Selection) {
					t.Fatalf("scoped delivery modes: HTTP %d, modes %v", w.Code, got.Modes)
				}
				return got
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
			originalScope := modes(backend.DeliverySend, backend.DeliverySteer, backend.DeliveryQueue).Scope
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
			installDurableFullComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
			activity := f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", browserScope, nil)
			awaitPeer()
			offer := activity.Header().Get(header)
			if activity.Code != http.StatusOK || offer == "" {
				t.Fatal("existing Activity did not sign the targeted offer")
			}

			installDurableFullComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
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
			// A missing lookup is provisional. Resolution durably closes the
			// original ID even if the late POST carries a still-valid offer.
			missing := input
			missing.ClientUserMessageID = "aeaeaeae-0000-4000-8000-000000000001"
			missing.Selection = offer
			if test.mode == backend.DeliverySteer {
				missing.AttachmentIDs = []string{"12345678-0000-4000-8000-000000000057"}
			}
			var resolved backend.DeliveryStatusV2
			for _, suffix := range []string{"?resolve=missing", ""} {
				response := call(http.MethodPost, suffix, &missing, false)
				if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &resolved) != nil ||
					resolved.ClientUserMessageID != missing.ClientUserMessageID || resolved.State != backend.DeliveryNotSent {
					t.Fatalf("unissued %s: %d %s", suffix, response.Code, response.Body)
				}
			}
			mismatched := missing
			mismatched.Message += " changed"
			if response := call(http.MethodPost, "?resolve=missing", &mismatched, false); response.Code != http.StatusConflict {
				t.Fatalf("changed resolution payload: %d", response.Code)
			}
			input.Selection = offer
			installDurableFullComposerPeer(t, f, active, true, features, (*initialInputWirePeer).closed)
			lost := call(http.MethodPost, "", &input, true)
			awaitPeer()
			if lost.Body.Len() != 0 {
				t.Fatal("did not lose the acknowledged HTTP response")
			}

			installed, teams := *f.server.config.SnajpagentNew, f.server.installedTeams
			// Start the fixture without its background worker and restore
			// the serving flags after reopening using the test worker entry.
			installed.DurableSend, installed.DurableSendComposer = false, false
			pair := *installed.PairedWriter
			pair.AllowsFreshDurableComposer = false
			installed.PairedWriter = &pair
			f.reopenPaired(t, GatewayTurnsWrite, func(next *SnajpagentNewServices) { *next = installed })
			f.server.installedTeams = teams
			configureDurableComposerRoute(f)
			landing()
			if currentScope := modes(backend.DeliverySend).Scope; currentScope != originalScope {
				t.Fatal("permission removal changed the delivery scope")
			}
			beforeReplay := f.connects.Load()
			replay := call(http.MethodPost, "?resolve=missing", &input, false)
			var pending backend.DeliveryStatusV2
			if replay.Code != http.StatusAccepted || json.Unmarshal(replay.Body.Bytes(), &pending) != nil ||
				pending.Scope != originalScope || pending.ClientUserMessageID != id ||
				pending.State != backend.DeliveryQueued || pending.Mode != test.mode || pending.Sequence == 0 {
				t.Fatalf("permission-off retry lost the original: HTTP %d %s", replay.Code, replay.Body)
			}
			changed := input
			changed.Message += " changed"
			conflict := call(http.MethodPost, "", &changed, false)
			if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "delivery_conflict") ||
				f.connects.Load() != beforeReplay {
				t.Fatalf("permission-off retry accepted changed input or contacted native: HTTP %d %s", conflict.Code, conflict.Body)
			}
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
				installDurableFullComposerPeer(t, f, issueTurn, true, features, func(w *initialInputWirePeer) error {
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
			if !reflect.DeepEqual(current.Entries, []backend.DeliveryStatusV2{resolved, got}) {
				t.Fatal("compatible collection lost the retained exact terminal outcome")
			}
			oldEntries := current.Entries
			if got.Receipt != nil && got.Mode == backend.DeliveryQueue {
				oldEntries = []backend.DeliveryStatusV2{resolved}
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
			if legacy := list(); !reflect.DeepEqual(legacy.Entries, []backend.DeliveryStatusV2{resolved, outstanding}) {
				t.Fatal("legacy collection lost an outstanding row")
			}
			if compatible := list("queue-sequence"); !reflect.DeepEqual(compatible.Entries, []backend.DeliveryStatusV2{resolved, got, outstanding}) {
				t.Fatal("compatible collection lost the original FIFO order")
			}

		})
	}
}

func TestSnajpagentDurableComposerFreshWriterScope(t *testing.T) {
	for _, name := range []string{"older Full writer", "qualified writer with Solo", "qualified Full Drop"} {
		t.Run(name, func(t *testing.T) {
			allowed := name == "qualified Full Drop"
			var f *protectedDirectHTTPFixture
			if name == "qualified writer with Solo" {
				f = newProtectedDirectHTTPFixture(t, true)
				f.reopenPaired(t, GatewayTurnsWrite)
				configureDurableComposerRoute(f)
				f.server.config.SnajpagentNew.PairedWriter.AllowsFreshDurableComposer = true
			} else {
				f = newDurableFullComposerFixture(t)
				f.server.config.SnajpagentNew.PairedWriter.AllowsFreshDurableComposer = allowed
			}
			ctx := t.Context()
			f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })
			slug := f.audience.receipt.Slug
			f.mountedRequest(t, "/"+slug+"/", "", nil)
			grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
			if grant == nil {
				t.Fatal("protected lead did not receive a grant")
			}
			base := "/codex/conversations/" + slug
			w := f.mountedRequest(t, base+"/deliveries", grant.scope, nil)
			var collection backend.DeliveryCollectionV2
			want := []backend.DeliveryMode{backend.DeliverySend}
			if name == "qualified writer with Solo" {
				want = append(want, backend.DeliverySteer)
			}
			if allowed {
				want = append(want, backend.DeliverySteer, backend.DeliveryQueue)
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &collection) != nil ||
				!collection.CanEnqueue || !slices.Equal(collection.Modes, want) {
				t.Fatalf("delivery modes for %s: HTTP %d %v", name, w.Code, collection.Modes)
			}

			turn := strings.Repeat("a", 32)
			features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
			peer := installDurableFullComposerPeer
			if name == "qualified writer with Solo" {
				peer = installDurableComposerPeer
			}
			peer(t, f, turn, true, features, (*initialInputWirePeer).closed)
			activity := f.mountedRequest(t, base+"/activity", grant.scope, nil)
			awaitInitialInputPeer(t, f.done)
			steer, queue := activity.Header().Get(snajpagentSteerFrontierHeader), activity.Header().Get(snajpagentQueueFrontierHeader)
			if activity.Code != http.StatusOK || !messageDigestPattern.MatchString(steer) || !messageDigestPattern.MatchString(queue) {
				t.Fatalf("legacy Activity offers changed: HTTP %d", activity.Code)
			}
			for _, input := range []backend.DeliveryRequestV2{
				{Version: 2, ClientUserMessageID: directHTTPBrowserID, Mode: backend.DeliverySteer,
					Message: "same turn", TurnID: turn, Selection: steer},
				{Version: 2, ClientUserMessageID: "24242424-2424-4424-8424-242424242424", Mode: backend.DeliveryQueue,
					Message: "after this turn", Selection: queue},
			} {
				allowed := allowed || name == "qualified writer with Solo" && input.Mode == backend.DeliverySteer
				before := f.connects.Load()
				if allowed {
					peer(t, f, turn, true, features, (*initialInputWirePeer).closed)
				}
				response := postDurableComposerFixture(t, ctx, f, grant.scope, input)
				if allowed {
					awaitInitialInputPeer(t, f.done)
					if response.Code != http.StatusAccepted {
						t.Fatalf("qualified fresh %s: HTTP %d %s", input.Mode, response.Code, response.Body)
					}
				} else if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "delivery_forbidden") ||
					f.connects.Load() != before {
					t.Fatalf("excluded fresh %s: HTTP %d %s", input.Mode, response.Code, response.Body)
				}
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					ref := grant.audience.handle.Conversation
					key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member,
						Conversation: ref.Incarnation, ID: input.ClientUserMessageID}
					saved, err := store.LoadIntake(ctx, key)
					if allowed && err == nil && saved.State == inputdelivery.ManagedIntakeQueued && saved.Native == nil ||
						!allowed && errors.Is(err, inputdelivery.ErrNotFound) {
						return nil
					}
					return fmt.Errorf("%s unexpected intake state %s: %v", input.Mode, saved.State, err)
				})
				if !allowed {
					continue
				}
				pair := f.server.config.SnajpagentNew.PairedWriter
				pair.AllowsFreshDurableComposer = false
				drop := f.mountedRequest(t, base+"/deliveries/"+input.ClientUserMessageID, grant.scope, func(request *http.Request) {
					request.Method = http.MethodDelete
					request.Header.Set("Origin", f.config.BaseURL)
				})
				retry := postDurableComposerFixture(t, ctx, f, grant.scope, input)
				if drop.Code != http.StatusOK || retry.Code != http.StatusAccepted ||
					!strings.Contains(drop.Body.String(), `"state":"withdrawn"`) ||
					!reflect.DeepEqual(drop.Body.Bytes(), retry.Body.Bytes()) || f.connects.Load() != before+1 {
					t.Fatalf("permission-off Drop or same-ID retry changed %s: DELETE %d %s, POST %d %s",
						input.Mode, drop.Code, drop.Body, retry.Code, retry.Body)
				}
				pair.AllowsFreshDurableComposer = true
			}
		})
	}
}

func newDurableFullComposerFixture(t *testing.T) *protectedDirectHTTPFixture {
	t.Helper()
	f := retainedFullComposerFixture(t)
	configureDurableComposerRoute(f)
	f.server.config.SnajpagentNew.PairedWriter.AllowsFreshDurableComposer = true
	return f
}

func installDurableFullComposerPeer(t *testing.T, f *protectedDirectHTTPFixture, turn string, observe bool, features []string,
	exchange func(*initialInputWirePeer) error, enrich ...func(initialInputFrame),
) {
	t.Helper()
	var auth unix.Stat_t
	if err := unix.Lstat(f.server.config.SnajpagentNew.AuthDirectory, &auth); err != nil {
		t.Fatal(err)
	}
	features = append(features, sessionview.SelectPrimaryCapability)
	installDurableComposerPeer(t, f, turn, observe, features, exchange, append([]func(initialInputFrame){func(state initialInputFrame) {
		state["settings_revision"] = planDigest("fixed composer selection")
		state["managed_auth_directory_v1"] = initialInputFrame{"dev": fmt.Sprint(auth.Dev), "ino": fmt.Sprint(auth.Ino)}
	}}, enrich...)...)
}

func configureDurableComposerRoute(f *protectedDirectHTTPFixture) {
	s := f.server
	installed := s.config.SnajpagentNew
	installed.DurableSend, installed.DurableSendComposer, installed.CheckOperator = true, true, context.Context.Err
	if installed.PairedWriter == nil {
		installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot}
	}
	installed.PairedWriter.AllowsDirectReadmission = true
	s.snajpagentHistory.services.protected.turns = true
	if s.installedTeams == nil {
		s.installedTeams = &agentteams.Installed{}
	}
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
}

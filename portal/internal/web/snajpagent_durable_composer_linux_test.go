//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
)

func installDurableComposerPeer(t *testing.T, f *protectedDirectHTTPFixture, turn string, observe bool, features []string,
	exchange func(*initialInputWirePeer) error, enrich ...func(initialInputFrame),
) {
	t.Helper()
	f.server.snajpagentHistory.services.protected.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		f.connects.Add(1)
		if owner != f.host.owner {
			return nil, nil, sessionlaunch.ErrConflict
		}
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
			}); err != nil {
				return err
			}
			if !observe {
				return exchange(w)
			}
			state := initialInputFrame{"seq": 120, "end": 2120, "sha256": planDigest("120"), "schema": 4,
				"active": turn != "", "active_turn_id": nil, "managed_new_off_v1": 1,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": ""}
			if turn != "" {
				state["active_turn_id"] = turn
			}
			for _, add := range enrich {
				add(state)
			}
			if err := w.reply(initialInputFrame{"type": "state", "state": state}); err != nil {
				return err
			}
			return exchange(w)
		})
		f.done = done
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, context.Context.Err, err
	}
}

func durableComposerFixtureDestination(lead *snajpagentHistoryLead) inputdelivery.ManagedIntakeDestination {
	return inputdelivery.ManagedIntakeDestination{
		Handle: lead.audience.handle, ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256,
		BindingRevision: lead.originalBinding.Revision, DeletionEpoch: lead.audience.deletionEpoch, OwnerInstance: lead.custody.Owner.InstanceID,
		SettingsSHA256: planDigest("fixture settings"), PolicySHA256: planDigest("fixture policy"),
	}
}

func TestSnajpagentDurableComposerOffer(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	f.server.config.SnajpagentNew.CheckOperator = context.Context.Err
	f.server.snajpagentHistory.services.protected.turns = true
	f.server.installedTeams = &agentteams.Installed{}
	turn := strings.Repeat("a", 32)
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || grant == nil {
		t.Fatal("fixture did not mount the protected lead")
	}
	activity := f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", grant.scope, nil)
	if err := <-f.done; err != nil {
		t.Fatal(err)
	}
	steer, queue := activity.Header().Get(snajpagentSteerFrontierHeader), activity.Header().Get(snajpagentQueueFrontierHeader)
	if activity.Code != http.StatusOK || steer == "" || queue == "" {
		t.Fatalf("Activity did not supply stock Composer offers: %d", activity.Code)
	}
	lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	dest := durableComposerFixtureDestination(lead)
	target, err := snajpagentDurableComposerTarget(lead, dest)
	if err != nil {
		t.Fatal(err)
	}
	projection := snajpagentQueueProjection{key: f.server.snajpagentHistory.key, grant: grant, target: target,
		selection: lead.selection, revision: lead.binding.Revision}
	wrongAuthority, wrongCatalog, wrongSelection, wrongBinding := projection, projection, projection, projection
	wrongAuthority.selection.AuthorityRevision = planDigest("another authority")
	wrongCatalog.selection.CatalogRevision = planDigest("another catalog")
	wrongSelection.selection.Selectable = !lead.selection.Selectable
	wrongBinding.revision++
	for _, test := range []struct {
		name        string
		mode        backend.DeliveryMode
		turn, offer string
		features    []string
		observe, ok bool
	}{
		{"signed Steer", backend.DeliverySteer, turn, steer, features, true, true},
		{"signed Queue", backend.DeliveryQueue, "", queue, features, true, true},
		{"crossed mode", backend.DeliverySteer, turn, queue, features, true, false},
		{"changed turn", backend.DeliverySteer, strings.Repeat("b", 32), steer, features, true, false},
		{"changed authority", backend.DeliverySteer, turn, wrongAuthority.offer(inputdelivery.ComposerSteer, turn), features, true, false},
		{"changed catalog", backend.DeliverySteer, turn, wrongCatalog.offer(inputdelivery.ComposerSteer, turn), features, true, false},
		{"changed selection flag", backend.DeliverySteer, turn, wrongSelection.offer(inputdelivery.ComposerSteer, turn), features, true, false},
		{"changed full binding", backend.DeliverySteer, turn, wrongBinding.offer(inputdelivery.ComposerSteer, turn), features, true, false},
		{"missing receipt capability", backend.DeliverySteer, turn, steer, []string{"observe", "control", "steer"}, false, false},
		{"missing queue-read capability", backend.DeliveryQueue, "", queue, []string{"observe", "control", "receipts", "queue"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			installDurableComposerPeer(t, f, turn, test.observe, test.features, (*initialInputWirePeer).closed)
			err := f.server.verifySnajpagentDurableComposerOffer(t.Context(), lead, grant, dest, test.mode, test.turn, test.offer, context.Context.Err)
			if peerErr := <-f.done; peerErr != nil {
				t.Fatal(peerErr)
			}
			if (err == nil) != test.ok {
				t.Fatalf("offer verification = %v, accepted = %v", err, test.ok)
			}
		})
	}
}

func TestSnajpagentDurableComposerIssueAndLookup(t *testing.T) {
	const text = "synthetic Composer input"
	turn := strings.Repeat("a", 32)
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	for _, test := range []struct {
		name, activeTurn, event, stopState string
		mode                               inputdelivery.ManagedIntakeMode
		unissued                           error
	}{
		{"ended Steer", "", "", "", inputdelivery.ManagedIntakeSteer, errSnajpagentDurableComposerTargetEnded},
		{"different active turn", strings.Repeat("b", 32), "", "", inputdelivery.ManagedIntakeSteer, errSnajpagentDurableComposerTargetEnded},
		{"idle Queue holds", "", "", "", inputdelivery.ManagedIntakeQueue, sessionlaunch.ErrHeld},
		{"settled Stop supersedes Steer", "", "", "settled", inputdelivery.ManagedIntakeSteer, errSnajpagentDurableComposerStopChanged},
		{"settled Stop supersedes Queue", "", "", "settled", inputdelivery.ManagedIntakeQueue, errSnajpagentDurableComposerStopChanged},
		{"unresolved Stop holds ended Steer", "", "", "pending", inputdelivery.ManagedIntakeSteer, stop.ErrHeld},
		{"missing saved Stop holds ended Steer", "", "", "missing", inputdelivery.ManagedIntakeSteer, sessionlaunch.ErrHeld},
		{"cancel before frame with file", turn, "steering_added", "", inputdelivery.ManagedIntakeSteer, nil},
		{"pending Steer with file", turn, "steering_added", "", inputdelivery.ManagedIntakeSteer, nil},
		{"lost Steer with file", turn, "steering_added", "", inputdelivery.ManagedIntakeSteer, nil},
		{"pending Steer", turn, "steering_added", "", inputdelivery.ManagedIntakeSteer, nil},
		{"pending Queue", turn, "future_turn_queued", "", inputdelivery.ManagedIntakeQueue, nil},
		{"lost Steer reply", turn, "steering_added", "", inputdelivery.ManagedIntakeSteer, nil},
		{"lost Queue reply without current Queue read", turn, "future_turn_queued", "", inputdelivery.ManagedIntakeQueue, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			host := newSnajpagentCompositionPeer()
			host.owner.PID = int32(os.Getpid())
			f := newProtectedDirectHTTPFixtureWithPeer(t, true, host)
			f.reopenPaired(t, GatewayTurnsWrite)
			var operatorCalls atomic.Int32
			f.server.config.SnajpagentNew.CheckOperator = func(context.Context) error {
				operatorCalls.Add(1)
				return sessionlaunch.ErrHeld
			}
			f.server.snajpagentHistory.services.protected.turns = true
			f.server.installedTeams = &agentteams.Installed{}
			lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
			if err != nil {
				t.Fatal(err)
			}
			defer lead.release()
			dest := durableComposerFixtureDestination(lead)
			if test.stopState == "missing" {
				dest.StopOperationID = strings.Repeat("e", 32)
			}
			ref := dest.Handle.Conversation
			unlock, err := lead.lockDeliveryDestination(ctx, f.server, ref)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			admit := func(ctx context.Context) error {
				current, err := lead.reopen(ctx, lead.audience.receipt)
				if err != nil || !reflect.DeepEqual(current, lead.custody) {
					return sessionlaunch.ErrHeld
				}
				return f.server.config.SnajpagentNew.CheckAuthority(ctx)
			}
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			request := inputdelivery.ManagedIntakeRequest{Mode: test.mode, Message: text, SelectionSHA256: planDigest("verified offer digest")}
			if test.mode == inputdelivery.ManagedIntakeSteer {
				request.TurnID = turn
			}
			wire := text
			if strings.HasSuffix(test.name, "with file") {
				services := f.server.snajpagentHistory.services.protected
				allow := func(ctx context.Context) error { return ctx.Err() }
				services.checkUpload, services.checkFileRecovery, services.checkFileDownload = allow, allow, allow
				scope, err := f.server.uploadStore.SessionScope(ctx, ref.Session.Slug, snajpagentUploadThread(ref), dest.DeletionEpoch)
				if err != nil {
					t.Fatal(err)
				}
				files := uploads.Backend{Store: f.server.uploadStore, ScopeID: scope.ID}
				const content = "steer file contents"
				file, err := files.Create(ctx, conversation.UploadRequest{ClientID: "00000000-0000-4000-8000-000000000057", Name: "Attached file selection sample.png", Size: int64(len(content))})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := files.Append(ctx, file.ID, 0, planDigest(content), strings.NewReader(content)); err != nil {
					t.Fatal(err)
				}
				if _, err := files.Complete(ctx, file.ID); err != nil {
					t.Fatal(err)
				}
				request.AttachmentIDs = []string{file.ID}
				// Native Steer removes one slash, which would change the saved wire.
				for _, caption := range []string{"//escaped", " //escaped", "padding "} {
					invalid := request
					invalid.Message = caption
					if f.server.previewSteerFiles(ctx, lead, key.ID, &invalid) == nil {
						t.Fatal("accepted noncanonical file caption")
					}
				}
				if err := f.server.previewSteerFiles(ctx, lead, key.ID, &request); err != nil {
					t.Fatal(err)
				}
				claim, err := f.server.steerFileClaim(ctx, lead, key.ID, &request)
				if err != nil {
					t.Fatal(err)
				}
				claim.Wire, err = f.server.uploadStore.PreviewSend(ctx, claim)
				if err != nil {
					t.Fatal(err)
				}
				wire = uploads.SteerPrompt(claim)
				if f.server.uploadStore.ValidateInitialText(wire) == nil {
					t.Fatal("unclaimed file footer accepted")
				}
				if !strings.Contains(wire, file.ID+"/file.png") {
					t.Fatal("missing image path")
				}
				services.checkUpload = nil
				if f.server.previewSteerFiles(ctx, lead, key.ID, &request) == nil {
					t.Fatal("accepted after revocation")
				}
				services.checkUpload = allow
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				queued, err := store.AdmitIntake(ctx, key, dest, request, admit)
				if err != nil {
					return err
				}
				duplicate, err := store.AdmitIntake(ctx, key, dest, request, admit)
				if err != nil || !reflect.DeepEqual(duplicate, queued) {
					return fmt.Errorf("lost admission reply did not resolve to the original row: %w", err)
				}
				changed := request
				changed.Message += " changed"
				if _, err := store.AdmitIntake(ctx, key, dest, changed, admit); !errors.Is(err, inputdelivery.ErrConflict) {
					return fmt.Errorf("changed content reused the original request identity: %v", err)
				}
				if test.stopState == "settled" || test.stopState == "pending" {
					stopStore := stop.Store{Root: f.config.UserStateRoot}
					dir, err := stopStore.RetainedDirectory(ref)
					if err != nil {
						return err
					}
					if err := os.MkdirAll(dir, 0700); err != nil {
						return err
					}
					claim := f.directFixture(text).claim
					completed := test.stopState == "settled"
					path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: f.server, stopDir: dir, claim: claim}, completed)
					if completed {
						saved, err := stopStore.Load(ref)
						if err != nil {
							return err
						}
						bound := stop.Bound{Sequence: 120, End: 2120, SHA256: planDigest("120")}
						saved.Initial, saved.FinalIdle, saved.Pause.Receipt.Watermark = bound, bound, bound
						data, err := json.Marshal(saved)
						if err != nil {
							return err
						}
						if err := os.WriteFile(path, data, 0600); err != nil {
							return err
						}
					}
				}
				expected := lead.selection
				verifySelection := func(ctx context.Context, selection snajpagentFrontierSelection) error {
					if selection != expected {
						return sessionlaunch.ErrConflict
					}
					return ctx.Err()
				}
				cancelFile := test.name == "cancel before frame with file"
				issueCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				if cancelFile {
					f.server.snajpagentHistory.services.protected.checkUpload = func(checkCtx context.Context) error {
						if saved, err := store.LoadIntake(checkCtx, key); err == nil && saved.State == inputdelivery.ManagedIntakeDispatching {
							cancel()
							return context.Canceled
						}
						return checkCtx.Err()
					}
				}
				var nativeID string
				installDurableComposerPeer(t, f, test.activeTurn, true, features, func(w *initialInputWirePeer) error {
					if test.unissued != nil {
						return w.closed()
					}
					if err := f.directFixture(text).bindWire(w); err != nil {
						return err
					}
					if test.mode == inputdelivery.ManagedIntakeQueue {
						owner := lead.custody.Owner
						if err := w.exchange(initialInputFrame{"type": "queue_read", "session": owner.SessionID, "instance": owner.InstanceID, "after": 0},
							initialInputFrame{"type": "queue_page", "status": "ok", "session": owner.SessionID, "instance": owner.InstanceID,
								"watermark": initialInputFrame{"seq": 120, "end": 2120, "sha256": planDigest("120")},
								"armed":     false, "more": false, "entries": []initialInputFrame{
									{"queue_id": strings.Repeat("b", 32), "queue_seq": 15, "text_seq": 19, "text": text, "editable": true},
								}}); err != nil {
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
					if cancelFile {
						return w.closed()
					}
					frame := initialInputFrame{"type": string(test.mode), "id": nativeID, "generation": 7, "text": wire}
					if request.TurnID != "" {
						frame["turn_id"] = request.TurnID
					}
					if err := w.expect(frame); err != nil {
						return err
					}
					inFlight, err := store.LoadIntake(ctx, key)
					if err != nil || inFlight.State != inputdelivery.ManagedIntakeDispatching ||
						inFlight.Native == nil || inFlight.Native.RequestID != nativeID || inFlight.AttemptKey().ExternalID == key.ID {
						return fmt.Errorf("native frame lacks exact precommitted private issue: %w", err)
					}
					if strings.HasPrefix(test.name, "pending ") {
						reply := initialInputFrame{"type": "result", "id": nativeID, "status": "pending"}
						if request.TurnID != "" {
							reply["turn_id"] = request.TurnID
						}
						if err := w.reply(reply); err != nil {
							return err
						}
						reply["status"], reply["seq"], reply["event"], reply["draft_cleared"] = "committed", 121, test.event, 0
						return w.reply(reply)
					}
					// Drop the first native reply after receiving the one frame.
					return nil
				})
				issueErr := f.server.executeSnajpagentDurableComposer(issueCtx, lead, store, queued, admit, verifySelection)
				if err := <-f.done; err != nil {
					return fmt.Errorf("issue peer: %w", err)
				}
				current, err := store.LoadIntake(ctx, key)
				if err != nil {
					return err
				}
				if cancelFile {
					attempt, err := store.LoadIntakeAttempt(ctx, current)
					if err != nil || !snajpagentIssuedNonissue(attempt) || issueErr == nil || !errors.Is(issueCtx.Err(), context.Canceled) {
						return fmt.Errorf("lost cancellation proof: %v / %v", issueErr, err)
					}
					return f.server.settleSteerFiles(ctx, current, attempt)
				}
				if test.unissued != nil {
					if !errors.Is(issueErr, test.unissued) || !reflect.DeepEqual(current, queued) {
						return fmt.Errorf("unissued observation changed the head: %v", issueErr)
					}
					return nil
				}
				if strings.HasPrefix(test.name, "pending ") {
					attempt, err := store.LoadIntakeAttempt(ctx, current)
					if len(request.AttachmentIDs) != 0 {
						if err := f.server.settleSteerFiles(ctx, current, attempt); err != nil {
							t.Fatal(err)
						}
						var page backend.TranscriptPage
						page.Entries = []backend.TranscriptEntry{{Kind: "userMessage", ItemID: "event/121/steering_added", Text: wire}}
						if snajpagentForkPlainSteer(attempt) {
							t.Fatal("fork accepted a file-bearing steer")
						}
						var recovery backend.TranscriptPage
						recovery.Entries = []backend.TranscriptEntry{page.Entries[0]}
						f.server.presentSteerFiles(ctx, &snajpagentHistoryGrant{audience: lead.audience}, nil, &recovery)
						if recovery.Entries[0].Text != text {
							t.Fatal("recovery exposed steer paths")
						}
						f.server.presentSteerFiles(ctx, &snajpagentHistoryGrant{audience: lead.audience, scope: planDigest("scope")}, lead, &page)
						if entry := page.Entries[0]; entry.Text != text || len(entry.Attachments) != 1 || entry.Attachments[0].ID != request.AttachmentIDs[0] {
							t.Fatal("failed to restore caption and attachment")
						}
						page.Entries[0] = backend.TranscriptEntry{Kind: "userMessage", ItemID: "event/122/steering_added", Text: wire}
						f.server.presentSteerFiles(ctx, &snajpagentHistoryGrant{audience: lead.audience}, lead, &page)
						if page.Entries[0].Text != wire || len(page.Entries[0].Attachments) > 0 {
							t.Fatal("modified unrelated plain steer")
						}
					}
					if issueErr != nil || err != nil || attempt.InputProof.State != inputdelivery.ManagedProofAccepted ||
						attempt.InputProof.Sequence != 121 || attempt.InputProof.Event != test.event || attempt.InputProof.RequestID != nativeID {
						return fmt.Errorf("terminal receipt lost after pending: %v, %v, %s", issueErr, err, attempt.InputProof.State)
					}
					return nil
				}
				if issueErr == nil || current.State != inputdelivery.ManagedIntakeDispatching || current.Native.RequestID != nativeID {
					return fmt.Errorf("lost reply no longer has the original dispatching identity: %v", issueErr)
				}
				if err := f.server.executeSnajpagentDurableComposer(ctx, lead, store, current, admit, verifySelection); !errors.Is(err, sessionlaunch.ErrHeld) {
					return fmt.Errorf("issued head can reenter fresh execution: %v", err)
				}
				if request.TurnID != "" {
					installDurableComposerPeer(t, f, "", false, []string{"observe", "receipts", "steer"}, func(w *initialInputWirePeer) error {
						return w.exchange(initialInputFrame{"type": "receipt", "id": nativeID},
							initialInputFrame{"type": "result", "id": nativeID, "status": "committed", "seq": 121,
								"event": test.event, "turn_id": strings.Repeat("d", 32), "draft_cleared": 0})
					})
					err := f.server.lookupSnajpagentDurableComposer(ctx, lead, store, current, admit)
					if peerErr := <-f.done; peerErr != nil || err == nil {
						return fmt.Errorf("crossed turn receipt check = %v, peer = %v", err, peerErr)
					}
					linked, err := store.LoadIntakeAttempt(ctx, current)
					if err != nil || linked.InputProof.State != "" {
						return fmt.Errorf("crossed turn receipt strengthened the saved attempt: %v", err)
					}
				}
				for _, status := range []sessionview.ReceiptStatus{sessionview.Unknown, sessionview.Pending, sessionview.Committed} {
					installDurableComposerPeer(t, f, "", false, []string{"observe", "receipts", "steer"}, func(w *initialInputWirePeer) error {
						reply := initialInputFrame{"type": "result", "id": nativeID, "status": status}
						if request.TurnID != "" && status != sessionview.Unknown {
							reply["turn_id"] = request.TurnID
						}
						if status == sessionview.Committed {
							reply["seq"], reply["event"], reply["draft_cleared"] = 121, test.event, 0
						}
						if err := w.exchange(initialInputFrame{"type": "receipt", "id": nativeID}, reply); err != nil {
							return err
						}
						return w.closed()
					})
					err := f.server.lookupSnajpagentDurableComposer(ctx, lead, store, current, admit)
					if peerErr := <-f.done; peerErr != nil || err != nil {
						return errors.Join(peerErr, err)
					}
					won, err := store.ReconcileIntake(ctx, current, time.Now().Add(time.Second).UnixMilli())
					if err != nil || !won {
						return fmt.Errorf("reconcile linked receipt: %v", err)
					}
					current, err = store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
					if status != sessionview.Committed && current.State != inputdelivery.ManagedIntakeDispatching {
						return errors.New("inconclusive lookup settled the original head")
					}
				}
				final, err := store.LoadIntakeAttempt(ctx, current)
				if err != nil || current.State != inputdelivery.ManagedIntakeSent || current.Attempt != 1 ||
					final.InputProof.RequestID != nativeID || final.InputProof.Event != test.event ||
					final.InputProof.Sequence != 121 || final.InputProof.TurnID != request.TurnID {
					return fmt.Errorf("receipt did not preserve the exact original event: %w", err)
				}
				return nil
			})
			if operatorCalls.Load() != 0 {
				t.Fatal("worker depended on operator or browser authority")
			}
		})
	}
}

func TestSnajpagentDurableComposerQueueOriginAfterEdit(t *testing.T) {
	const sequence = 121
	enqueued := sessionview.QueueTarget{QueueID: strings.Repeat("a", 32), QueueSeq: sequence, TextSeq: sequence}
	edited := enqueued
	edited.TextSeq = sequence + 10
	unrelated := sessionview.QueueTarget{QueueID: strings.Repeat("b", 32), QueueSeq: sequence + 20, TextSeq: sequence + 20}
	receipt := inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted,
		Event: "future_turn_queued", Sequence: sequence}
	projection := snajpagentQueueProjection{grant: &snajpagentHistoryGrant{scope: "fixture grant"}}
	rows, sequences, err := snajpagentQueueRows([]snajpagentQueuedInput{
		{row: backend.QueueEntry{ID: projection.entryID(edited), Text: "equal content"}, target: edited},
		{row: backend.QueueEntry{ID: projection.entryID(unrelated), Text: "equal content"}, target: unrelated},
	})
	if err != nil || len(rows) != 2 || sequences != fmt.Sprintf("%d,%d", receipt.Sequence, unrelated.QueueSeq) ||
		rows[0].ID == enqueued.QueueID || rows[0].ID == projection.entryID(enqueued) || rows[0].ID == rows[1].ID {
		t.Fatal("edited entry lost original sequence or leaked a native queue identity")
	}
	rows, sequences, err = snajpagentQueueRows([]snajpagentQueuedInput{{row: rows[1], target: unrelated}})
	if err != nil || len(rows) != 1 || sequences != fmt.Sprint(unrelated.QueueSeq) {
		t.Fatal("consumed entry was incorrectly matched to a later equal-text entry")
	}
}

func TestSnajpagentDurableComposerRetainedFullQueueHold(t *testing.T) {
	f := retainedFullComposerFixture(t)
	f.server.snajpagentHistory.services.protected.turns = true
	installed := f.server.config.SnajpagentNew
	installed.RetainedPairedWriter = installed.PairedWriter
	installed.CheckOperator = context.Context.Err
	lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	dest := durableComposerFixtureDestination(lead)
	grant := &snajpagentHistoryGrant{audience: lead.audience}
	err = f.server.verifySnajpagentDurableComposerOffer(t.Context(), lead, grant, dest, backend.DeliveryQueue,
		"", planDigest("older Queue offer"), context.Context.Err)
	if !errors.Is(err, sessionlaunch.ErrHeld) || f.connects.Load() != 0 {
		t.Fatalf("retained Full Queue veto = %v, native contacts = %d", err, f.connects.Load())
	}
}

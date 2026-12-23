package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

func TestSnajpagentDurableComposerNonissueAdvancesOnReopen(t *testing.T) {
	for _, reason := range []string{"settings superseded", "policy superseded", "action veto", "enrollment veto", "action veto then Drop", "action veto then ended Steer", "action veto then Stop", "action veto from same-lead Stop"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			turn := strings.Repeat("a", 32)
			features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
			ref := f.audience.handle.Conversation
			firstKey := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			followerKey := firstKey
			followerKey.ID = "35353535-3535-4535-8535-353535353535"
			request := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeSteer,
				TurnID: turn, Message: directHTTPText, SelectionSHA256: planDigest("fixture offer")}
			lateVeto := strings.HasPrefix(reason, "action veto") || reason == "enrollment veto"
			if reason == "enrollment veto" {
				request.Mode, request.TurnID = inputdelivery.ManagedIntakeQueue, ""
			}
			followerRequest := request
			followerRequest.Message = "a distinct FIFO follower"
			if reason == "action veto then ended Steer" {
				followerRequest.TurnID = strings.Repeat("b", 32)
			}
			var vetoCalls int
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
				if err != nil {
					return err
				}
				dest := durableComposerFixtureDestination(lead)
				dest.SettingsSHA256, dest.PolicySHA256, _, err = f.server.snajpagentDurableLeadFingerprints(ctx, lead, store)
				lead.release()
				if err != nil {
					return err
				}
				old := dest
				switch reason {
				case "settings superseded":
					old.SettingsSHA256 = planDigest("original settings")
				case "policy superseded":
					old.PolicySHA256 = planDigest("original policy")
				}
				first, err := store.AdmitIntake(ctx, firstKey, old, request, context.Context.Err)
				if err != nil {
					return err
				}
				if _, err := store.AdmitIntake(ctx, followerKey, dest, followerRequest, context.Context.Err); err != nil {
					return err
				}
				isIssued := func(ctx context.Context) bool {
					row, err := store.LoadIntake(ctx, firstKey)
					return err == nil && row.State == inputdelivery.ManagedIntakeDispatching && row.Native != nil
				}
				enrich := func(initialInputFrame) {}
				if strings.HasPrefix(reason, "action veto") {
					services := f.server.snajpagentHistory.services.protected
					admit := services.admitSend
					services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
						selection snajpagentFrontierSelection) error {
						if isIssued(ctx) {
							vetoCalls++
							if reason == "action veto from same-lead Stop" {
								release := f.server.snajpagentPlainSendPriority.awaitStop(f.audience.handle)
								defer release()
								return ctx.Err()
							}
							return sessionlaunch.ErrHeld
						}
						return admit(ctx, scope, lead, selection)
					}
				}
				if reason == "enrollment veto" {
					installed := f.server.config.SnajpagentNew
					installed.SelectionMenu = &providerconfig.LaunchMenu{Fallback: &providerconfig.SubscriptionFallback{}}
					installed.AuthDirectory = t.TempDir()
					if err := os.Chmod(installed.AuthDirectory, 0700); err != nil {
						return err
					}
					var stat unix.Stat_t
					if err := unix.Stat(installed.AuthDirectory, &stat); err != nil {
						return err
					}
					enrich = func(state initialInputFrame) {
						state["managed_auth_directory_v1"] = initialInputFrame{"dev": fmt.Sprint(stat.Dev), "ino": fmt.Sprint(stat.Ino)}
					}
					installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
						if isIssued(ctx) {
							vetoCalls++
							return EnrollmentAbsent, nil
						}
						return EnrollmentValid, ctx.Err()
					}
				}
				installDurableComposerPeer(t, f, turn, true, features, func(w *initialInputWirePeer) error {
					if lateVeto {
						if _, err := acceptDurableComposerProbe(w, f.directFixture(request.Message), request.Mode); err != nil {
							return err
						}
					}
					return w.closed()
				}, enrich)
				f.server.processSnajpagentDurableSend(ctx, store, first)
				if f.connects.Load() != 0 {
					awaitInitialInputPeer(t, f.done)
				}
				if lateVeto && vetoCalls != 1 {
					return fmt.Errorf("post-issue veto did not run exactly once: %d", vetoCalls)
				}
				return nil
			})

			f.reopenPaired(t, GatewayTurnsWrite)
			configureDurableComposerRoute(f)
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				first, err := store.LoadIntake(ctx, firstKey)
				if err != nil {
					return err
				}
				if lateVeto {
					if first.State != inputdelivery.ManagedIntakeQueued || !first.Head || first.Attempt != 1 || first.Native == nil ||
						first.Request == nil || !reflect.DeepEqual(*first.Request, request) || first.NextAttemptMS <= 0 {
						return fmt.Errorf("temporary veto lost the queued original on reopen: %s", first.State)
					}
					attempt, err := store.LoadIntakeAttempt(ctx, first)
					proof := attempt.InputProof
					if err != nil || !attempt.InputIssued || attempt.Retired || proof.State != inputdelivery.ManagedProofRefused ||
						proof.Sequence != 0 || proof.Event != "" || proof.TurnID != request.TurnID || proof.RequestID != first.Native.RequestID ||
						string(proof.Detail) != `{"portal_no_frame":true,"schema":1}` {
						return fmt.Errorf("original did not retain the scoped local proof: %v", err)
					}
					lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
					if err != nil {
						return err
					}
					scope := archiveComposerScope{ref: ref, owner: lead.custody.Owner, binding: lead.originalBinding.Revision,
						configDigest: lead.selection.ConfigDigest, provider: lead.selection.HostProvider,
						receipt: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID, ExpectedReceiptSHA256: lead.audience.receiptSHA256}}
					lead.release()
					if !scope.matches(attempt) {
						return errors.New("Archive rejected the exact local proof")
					}
					attempt.InputProof.Detail = json.RawMessage(`{"portal_no_frame":false,"schema":1}`)
					if scope.matches(attempt) {
						return errors.New("Archive accepted an altered local proof")
					}
					due, err := store.DueIntake(ctx, time.Now().Add(3*time.Second).UnixMilli(), inputdelivery.ManagedIntakeCursor{}, 3)
					if err != nil || len(due) != 1 || due[0].Key != firstKey {
						return fmt.Errorf("original is not the next due head: %v", err)
					}
					switch reason {
					case "action veto then Drop":
						if dropped, err := store.DropIntake(ctx, firstKey, first.Destination, context.Context.Err); err != nil || dropped.State != inputdelivery.ManagedIntakeDropped {
							return fmt.Errorf("Drop did not withdraw a requeued original: %v", err)
						}
						before := f.connects.Load()
						f.server.processSnajpagentDurableSend(ctx, store, due[0])
						if f.connects.Load() != before {
							return errors.New("stale worker contacted native after Drop")
						}
					case "action veto then Stop":
						stopStore := stop.Store{Root: f.config.UserStateRoot}
						dir, err := stopStore.RetainedDirectory(ref)
						if err != nil {
							return err
						}
						if err := os.MkdirAll(dir, 0700); err != nil {
							return err
						}
						path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: f.server, stopDir: dir, claim: f.directFixture(request.Message).claim}, true)
						intent, err := stopStore.Load(ref)
						if err != nil {
							return err
						}
						bound := stop.Bound{Sequence: 120, End: 2120, SHA256: planDigest("120")}
						intent.Initial, intent.FinalIdle, intent.Pause.Receipt.Watermark = bound, bound, bound
						data, err := json.Marshal(intent)
						if err != nil {
							return err
						}
						if err := os.WriteFile(path, data, 0600); err != nil {
							return err
						}
						installDurableComposerPeer(t, f, "", true, features, (*initialInputWirePeer).closed)
						f.server.processSnajpagentDurableSend(ctx, store, due[0])
						awaitInitialInputPeer(t, f.done)
						final, err := store.LoadIntake(ctx, firstKey)
						if err != nil || final.State != inputdelivery.ManagedIntakeNotSent || final.Attempt != 1 {
							return fmt.Errorf("settled Stop did not supersede the exact requeued head: %v", err)
						}
					case "action veto then ended Steer":
						turn = followerRequest.TurnID
						installDurableComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
						f.server.processSnajpagentDurableSend(ctx, store, due[0])
						awaitInitialInputPeer(t, f.done)
						final, err := store.LoadIntake(ctx, firstKey)
						if err != nil || final.State != inputdelivery.ManagedIntakeNotSent || final.Attempt != 1 {
							return fmt.Errorf("ended original was not retired without retargeting: %v", err)
						}
					default:
						installDurableComposerPeer(t, f, turn, true, features, func(w *initialInputWirePeer) error {
							return commitDurableComposerFixture(w, f.directFixture(request.Message), request, first.Native.RequestID, 121)
						})
						f.server.processSnajpagentDurableSend(ctx, store, due[0])
						awaitInitialInputPeer(t, f.done)
						final, err := store.LoadIntake(ctx, firstKey)
						if err != nil || final.State != inputdelivery.ManagedIntakeSent || final.Attempt != 2 || final.Sequence != first.Sequence {
							return fmt.Errorf("reopen did not deliver the original before its follower: %v", err)
						}
					}
				} else if first.State != inputdelivery.ManagedIntakeNotSent || first.Head || first.Attempt != 0 || first.Native != nil || f.connects.Load() != 0 {
					return errors.New("proved pre-issue supersession attempted native contact or still blocks FIFO")
				}
				follower, err := store.LoadIntake(ctx, followerKey)
				if err != nil || !follower.Head || follower.Attempt != 0 {
					return fmt.Errorf("reopen did not promote the original follower: %v", err)
				}
				if reason == "action veto then Stop" {
					// The follower had the same old Stop selector. The new
					// barrier must govern its own pass as well.
					return nil
				}
				installDurableComposerPeer(t, f, turn, true, features, func(w *initialInputWirePeer) error {
					return commitDurableComposerFixture(w, f.directFixture(followerRequest.Message), followerRequest, "", 122)
				})
				f.server.processSnajpagentDurableSend(ctx, store, follower)
				awaitInitialInputPeer(t, f.done)
				follower, err = store.LoadIntake(ctx, followerKey)
				if err != nil || follower.State != inputdelivery.ManagedIntakeSent || follower.Attempt != 1 {
					return fmt.Errorf("follower did not complete once: %v", err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentDurableComposerExpiredSteerReleasesQueue(t *testing.T) {
	ctx := t.Context()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	configureDurableComposerRoute(f)
	installed := f.server.config.SnajpagentNew
	installed.SelectionMenu = &providerconfig.LaunchMenu{Fallback: &providerconfig.SubscriptionFallback{}}
	installed.AuthDirectory = t.TempDir()
	if err := os.Chmod(installed.AuthDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	var auth unix.Stat_t
	if err := unix.Stat(installed.AuthDirectory, &auth); err != nil {
		t.Fatal(err)
	}
	enrich := func(state initialInputFrame) {
		state["managed_auth_directory_v1"] = initialInputFrame{"dev": fmt.Sprint(auth.Dev), "ino": fmt.Sprint(auth.Ino)}
	}
	enrollmentChecks := 0
	var enrollmentErr error
	installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
		enrollmentChecks++
		if enrollmentChecks == 1 {
			// With Inspect, the existing owner delays total 5.4s. The old
			// snapshot pass expires during this enrollment callback.
			for range 2 {
				if err := waitDurableFixtureInspect(ctx); err != nil {
					enrollmentErr = err
					return "", err
				}
			}
		}
		return EnrollmentValid, ctx.Err()
	}
	f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		return fresh, waitDurableFixtureInspect(ctx)
	}
	services := f.server.snajpagentHistory.services.protected
	admit := services.admitSend
	var actionChecks int
	services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
		selection snajpagentFrontierSelection) error {
		actionChecks++
		return admit(ctx, scope, lead, selection)
	}

	ref := f.audience.handle.Conversation
	steerKey := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
	queueKey := steerKey
	queueKey.ID = "35353535-3535-4535-8535-353535353535"
	steer := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeSteer,
		TurnID: strings.Repeat("a", 32), Message: directHTTPText, SelectionSHA256: planDigest("steer offer")}
	queue := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeQueue,
		Message: "the original queued follower", SelectionSHA256: planDigest("queue offer")}
	currentTurn := strings.Repeat("b", 32)
	features := []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
		if err != nil {
			return err
		}
		dest := durableComposerFixtureDestination(lead)
		dest.SettingsSHA256, dest.PolicySHA256, _, err = f.server.snajpagentDurableLeadFingerprints(ctx, lead, store)
		lead.release()
		if err != nil {
			return err
		}
		first, err := store.AdmitIntake(ctx, steerKey, dest, steer, context.Context.Err)
		if err != nil {
			return err
		}
		follower, err := store.AdmitIntake(ctx, queueKey, dest, queue, context.Context.Err)
		if err != nil {
			return err
		}
		installDurableComposerPeer(t, f, currentTurn, true, features, (*initialInputWirePeer).closed, enrich)
		f.server.processSnajpagentDurableSend(ctx, store, first)
		awaitInitialInputPeer(t, f.done)
		expired, err := store.LoadIntake(ctx, steerKey)
		if err != nil || expired.State != inputdelivery.ManagedIntakeNotSent || expired.Attempt != 0 || expired.Native != nil || expired.Head {
			return fmt.Errorf("different-turn Steer did not retire before issue: state=%s due=%d enrollment=%v store=%v",
				expired.State, expired.NextAttemptMS, enrollmentErr, err)
		}
		if enrollmentChecks != 1 || actionChecks != 4 {
			return fmt.Errorf("Steer expiry checks: enrollment=%d action=%d", enrollmentChecks, actionChecks)
		}
		promoted, err := store.LoadIntake(ctx, queueKey)
		if err != nil || !promoted.Head || promoted.Attempt != 0 || promoted.Sequence != follower.Sequence {
			return fmt.Errorf("original Queue did not advance: %v", err)
		}
		f.host.inspect = nil
		installDurableComposerPeer(t, f, currentTurn, true, features, func(w *initialInputWirePeer) error {
			return commitDurableComposerFixture(w, f.directFixture(queue.Message), queue, "", 121)
		}, enrich)
		f.server.processSnajpagentDurableSend(ctx, store, promoted)
		awaitInitialInputPeer(t, f.done)
		final, err := store.LoadIntake(ctx, queueKey)
		if err != nil || final.State != inputdelivery.ManagedIntakeSent || final.Attempt != 1 || final.Sequence != follower.Sequence {
			return fmt.Errorf("Queue follower did not settle once: %v", err)
		}
		proof, err := store.LoadIntakeAttempt(ctx, final)
		if err != nil || proof.InputProof.Event != "future_turn_queued" || proof.InputProof.Sequence != 121 {
			return fmt.Errorf("Queue did not retain the exact creation proof: %v", err)
		}
		if enrollmentChecks != 4 || actionChecks != 12 {
			return fmt.Errorf("paired Queue checks: enrollment=%d action=%d", enrollmentChecks-1, actionChecks-4)
		}

		laterKey := queueKey
		laterKey.ID = "46464646-4646-4646-8464-464646464646"
		later, err := store.AdmitIntake(ctx, laterKey, dest, queue, context.Context.Err)
		if err != nil {
			return err
		}
		before := f.connects.Load()
		f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
			release := f.server.snajpagentPlainSendPriority.awaitStop(f.audience.handle)
			defer release()
			return fresh, ctx.Err()
		}
		f.server.processSnajpagentDurableSend(ctx, store, later)
		held, err := store.LoadIntake(ctx, laterKey)
		if err != nil || held.State != inputdelivery.ManagedIntakeQueued || held.Attempt != 0 || !held.Head ||
			held.NextAttemptMS == 0 || f.connects.Load() != before {
			return fmt.Errorf("Stop during Inspect did not hold before native contact: %v", err)
		}
		return nil
	})
}

func acceptDurableComposerProbe(w *initialInputWirePeer, fixture snajpagentDirectFixture, mode inputdelivery.ManagedIntakeMode) (string, error) {
	if err := fixture.bindWire(w); err != nil {
		return "", err
	}
	if mode == inputdelivery.ManagedIntakeQueue {
		claim := fixture.claim
		if err := w.exchange(initialInputFrame{"type": "queue_read", "session": claim.Owner.SessionID, "instance": claim.Owner.InstanceID, "after": 0},
			initialInputFrame{"type": "queue_page", "status": "ok", "session": claim.Owner.SessionID, "instance": claim.Owner.InstanceID,
				"watermark": initialInputFrame{"seq": 120, "end": 2120, "sha256": planDigest("120")},
				"armed":     false, "more": false, "entries": []initialInputFrame{}}); err != nil {
			return "", err
		}
	}
	probe, err := w.read()
	if err != nil {
		return "", err
	}
	id, _ := probe["id"].(string)
	if probe["type"] != "receipt" || len(probe) != 2 || !snajpagentNativeID.MatchString(id) {
		return "", errors.New("worker did not check the original native receipt")
	}
	return id, w.reply(initialInputFrame{"type": "result", "id": id, "status": sessionview.Unknown})
}

func commitDurableComposerFixture(w *initialInputWirePeer, wire snajpagentDirectFixture, request inputdelivery.ManagedIntakeRequest, prior string, seq int) error {
	id, err := acceptDurableComposerProbe(w, wire, request.Mode)
	if err != nil {
		return err
	}
	if id == prior {
		return errors.New("fresh attempt reused the prior native claim")
	}
	frame := initialInputFrame{"type": string(request.Mode), "id": id, "generation": 7, "text": request.Message}
	reply := initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": seq, "event": "future_turn_queued", "draft_cleared": 0}
	if request.Mode == inputdelivery.ManagedIntakeSteer {
		frame["turn_id"], reply["turn_id"], reply["event"] = request.TurnID, request.TurnID, "steering_added"
	}
	if err := w.exchange(frame, reply); err != nil {
		return err
	}
	return w.closed()
}

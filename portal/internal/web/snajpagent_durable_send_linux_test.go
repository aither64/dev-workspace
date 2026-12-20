//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"encoding/json"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

func TestSnajpagentDurableSendWorker(t *testing.T) {
	for _, outcome := range []string{
		"lost native reply", "qualified transient refusal", "policy drift", "stop drift",
		"H issued empty", "H scoped unknown", "D timer hold", "active goal hold",
		"saved commit after custody loss", "empty attempt after custody loss", "waiting after custody loss",
	} {
		t.Run(outcome, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			ctx := t.Context()
			isD := outcome == "D timer hold"
			f.snapshotReady = isD
			var operatorCalls atomic.Int32
			configure := func() {
				installed := f.server.config.SnajpagentNew
				installed.DurableSend = true
				installed.CheckOperator = func(context.Context) error {
					operatorCalls.Add(1)
					return sessionlaunch.ErrHeld
				}
				installed.PairedWriter = &SnajpagentPairedWriter{
					PackageRoot: f.config.PackageRoot, AllowsDirectReadmission: !isD, DurableDirectSnapshotReady: isD,
				}
				f.server.installedTeams = &agentteams.Installed{}
			}
			configure()
			if err := f.server.startSnajpagentDurableSend(ctx); err == nil || f.server.snajpagentDurableSendReady() {
				t.Fatal("startup accepted an unprovisioned intake")
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if available, err := store.IntakeAvailable(ctx); err != nil || available {
					return fmt.Errorf("startup recreated the missing companion: %v", err)
				}
				return nil
			})
			// This route-independent peer never reads a browser grant.
			f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
				pinned, err := f.config.SnajpagentHistory.protected.open(ctx, nil, snajpagentProtectedSourceRequest{
					dotdir: dotdir, executable: executable, cgroup: group, owner: owner, ref: f.audience.handle.Conversation,
					initialID: f.initialID, initialSequence: f.initialSeq, paging: true,
				})
				if err != nil {
					return snajpagentDirectPin{}, err
				}
				state, err := pinned.observe(ctx)
				pins := f.pins.Add(1)
				if outcome == "active goal hold" && pins == 1 {
					state.ActiveGoals.ActiveGoalCount = 1
				}
				if err != nil {
					pinned.close()
					return snajpagentDirectPin{}, err
				}
				return snajpagentDirectPin{snapshot: pinned.snapshot, initial: state, observe: pinned.observe, close: pinned.close}, nil
			}
			lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
			if err != nil {
				t.Fatal(err)
			}
			var settings, policy string
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				var err error
				settings, policy, _, err = f.server.snajpagentDurableLeadFingerprints(ctx, lead, store)
				return err
			})
			if outcome == "policy drift" {
				policy = planDigest("synthetic previous policy")
			}
			ref := lead.audience.handle.Conversation
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			destination := inputdelivery.ManagedIntakeDestination{
				Handle: lead.audience.handle, ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256,
				BindingRevision: lead.originalBinding.Revision, DeletionEpoch: lead.audience.deletionEpoch, OwnerInstance: lead.custody.Owner.InstanceID,
				SettingsSHA256: settings, PolicySHA256: policy,
			}
			owner := lead.custody.Owner
			lead.release()
			wire := f.directFixture(directHTTPText)
			lostCustody := outcome == "saved commit after custody loss" || outcome == "empty attempt after custody loss" ||
				outcome == "waiting after custody loss"
			seedIssued := outcome == "H issued empty" || outcome == "H scoped unknown" || lostCustody && outcome != "waiting after custody loss"

			// Explicit offline provisioning precedes admission. Startup below
			// must reopen this exact table, and may not depend on a tab or GET.
			request := inputdelivery.ManagedIntakeRequest{
				Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText,
				SelectionSHA256: planDigest("synthetic local selection"),
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if err := store.InitializeIntake(ctx); err != nil {
					return err
				}
				var row inputdelivery.ManagedIntake
				for range 2 {
					var err error
					row, err = store.AdmitIntake(ctx, key, destination, request, context.Context.Err)
					if err != nil || row.State != inputdelivery.ManagedIntakeQueued || row.Attempt != 0 {
						return fmt.Errorf("did not durably admit exactly one waiting request: %w", err)
					}
				}
				if !seedIssued {
					return nil
				}
				intent := snajpagentDirectIntent{Recipient: ref, BrowserID: inputdelivery.ManagedIntakeAttemptID(row),
					Text: request.Message, Selection: request.SelectionSHA256, Frontier: wire.intent.Frontier}
				delivery := snajpagentDirectDelivery{
					intent: intent, key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect,
						Session: key.Session, Member: key.Member, Conversation: key.Conversation, ExternalID: intent.BrowserID},
					access:          snajpagentDirectAccess{Owner: owner},
					admission:       SnajpagentReceiptAdmission{ExpectedReceiptID: destination.ReceiptID, ExpectedReceiptSHA256: destination.ReceiptSHA256},
					bindingRevision: destination.BindingRevision,
				}
				wire.claim.RequestID = "9c2a91053b884692a2316ab1328d8e57"
				attempt := delivery.reservation(wire.claim.RequestID, directFixtureGeneration-1)
				attempt.InputIssued = true
				won, err := store.IssueIntake(ctx, row, attempt, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
				if err != nil || !won {
					return fmt.Errorf("could not seed issued head: %v", err)
				}
				if outcome == "saved commit after custody loss" {
					nativeRequest, err := delivery.directRequest(attempt,
						sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
					if err != nil {
						return err
					}
					proved := attempt
					proved.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{
						Request: nativeRequest, Status: sessionview.Committed, Scoped: true,
						Sequence: wire.intent.Frontier.Sequence + 1, Event: "input_received",
					}, nativeRequest)
					if err != nil {
						return err
					}
					won, err := store.CAS(ctx, &attempt, proved, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
					if err != nil || !won {
						return fmt.Errorf("could not save terminal receipt: %v", err)
					}
				}
				return nil
			})
			if outcome == "stop drift" {
				store := stop.Store{Root: f.config.UserStateRoot}
				dir, err := store.RetainedDirectory(ref)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: f.server, stopDir: dir, claim: wire.claim}, true)
				saved, err := store.Load(ref)
				if err != nil {
					t.Fatal(err)
				}
				bound := stop.Bound(wire.intent.Frontier)
				saved.Initial, saved.FinalIdle, saved.Pause.Receipt.Watermark = bound, bound, bound
				raw, err := json.Marshal(saved)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if f.connects.Load() != 0 || f.pins.Load() != 0 {
				t.Fatal("admission inspected native readiness")
			}

			f.reopenPaired(t, GatewayTurnsWrite)
			configure()
			if lostCustody {
				path := filepath.Join(f.server.config.AuthorityDir, f.audience.receipt.Slug+".lock")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			var nativeEffects, submitFrames, detachedReads, snapshotReads atomic.Int32
			var firstID atomic.Pointer[string]
			var lastPeerError atomic.Pointer[error]
			f.native.readAttached = func(ctx context.Context, _ string, _ string, current ownerlaunch.Owner, _ string) (bool, error) {
				if current != owner {
					return true, errors.New("wrong owner in STATUS")
				}
				detachedReads.Add(1)
				return false, ctx.Err()
			}
			runPeer := func(w *initialInputWirePeer) error {
				if isD {
					bound := wire.intent.Frontier
					frame := initialInputFrame{"type": sessionview.SnapshotReadyCapability, "session": owner.SessionID,
						"instance": owner.InstanceID, "watermark": initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}}
					if snapshotReads.Add(1) == 1 {
						if err := w.exchange(frame, initialInputFrame{"type": sessionview.SnapshotReadyCapability, "status": "busy"}); err != nil {
							return err
						}
						return w.closed()
					}
					reply := initialInputFrame{"type": frame["type"], "session": frame["session"], "instance": frame["instance"],
						"watermark": frame["watermark"], "status": "ok"}
					if err := w.exchange(frame, reply); err != nil {
						return err
					}
				}
				if seedIssued {
					if f.connects.Load() == 1 || outcome == "H scoped unknown" {
						if err := w.expect(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}); err != nil {
							return err
						}
						if detachedReads.Load() == 0 {
							return errors.New("receipt requested before detached STATUS")
						}
						reply := initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}
						if outcome == "H scoped unknown" {
							reply = wire.reply(sessionview.Unknown, 0, "append uncertain")
							reply["expected"].(initialInputFrame)["generation"] = directFixtureGeneration - 1
						}
						if err := w.reply(reply); err != nil {
							return err
						}
						return w.closed()
					}
					if err := wire.allowSend(w); err != nil {
						return err
					}
					if err := w.expect(wire.submit()); err != nil {
						return err
					}
					submitFrames.Add(1)
					nativeEffects.Add(1)
					if err := w.reply(wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
						return err
					}
					return w.closed()
				}
				if outcome == "lost native reply" && submitFrames.Load() == 1 {
					wire.claim.RequestID = *firstID.Load()
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
						wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
						return err
					}
					return w.closed()
				}
				proved, err := acceptDurableWorkerDirect(w, wire)
				if err != nil {
					return err
				}
				frame := submitFrames.Add(1)
				if frame == 1 {
					firstID.Store(&proved.claim.RequestID)
					if outcome == "qualified transient refusal" {
						if err := w.reply(proved.reply(sessionview.Rejected, 0, "owner is busy")); err != nil {
							return err
						}
						return w.closed()
					}
					nativeEffects.Add(1)
					if outcome == "lost native reply" {
						return nil // Native committed, but this connection lost its reply.
					}
				}
				if frame != 1 {
					if frame != 2 || proved.claim.RequestID == *firstID.Load() || outcome != "qualified transient refusal" {
						return errors.New("native issue repeated without a qualified fresh private attempt")
					}
					nativeEffects.Add(1)
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}

			f.peer = func(w *initialInputWirePeer) error {
				err := runPeer(w)
				if err != nil {
					lastPeerError.Store(&err)
				}
				return err
			}
			if err := f.server.startSnajpagentDurableSend(ctx); err != nil {
				t.Fatal(err)
			}
			waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for {
					if peerErr := lastPeerError.Load(); peerErr != nil {
						return *peerErr
					}
					row, err := store.LoadIntake(waitCtx, key)
					if err != nil {
						return err
					}
					if (outcome == "policy drift" || outcome == "stop drift") && row.State == inputdelivery.ManagedIntakeNotSent {
						return nil
					}
					if outcome == "H scoped unknown" && row.Revision >= 4 && row.State == inputdelivery.ManagedIntakeDispatching &&
						row.Attempt == 1 && row.Native != nil && row.Native.RequestID == wire.claim.RequestID {
						native, err := store.LoadIntakeAttempt(waitCtx, row)
						if err != nil || native.InputProof.State != inputdelivery.ManagedProofUnknown ||
							detachedReads.Load() != 1 || f.connects.Load() < 2 {
							return fmt.Errorf("scoped unknown was not preserved across reconciliation: %v", err)
						}
						return nil
					}
					if outcome == "waiting after custody loss" && row.Revision >= 2 &&
						row.State == inputdelivery.ManagedIntakeQueued && row.Attempt == 0 {
						return nil
					}
					if outcome == "empty attempt after custody loss" && row.Revision >= 3 &&
						row.State == inputdelivery.ManagedIntakeDispatching && row.Attempt == 1 && row.Native != nil &&
						row.Native.RequestID == wire.claim.RequestID {
						return nil
					}
					if row.State == inputdelivery.ManagedIntakeSent {
						if outcome == "policy drift" || outcome == "stop drift" || outcome == "H scoped unknown" ||
							outcome == "empty attempt after custody loss" || outcome == "waiting after custody loss" {
							return errors.New("changed authority reached native execution")
						}
						native, err := store.Load(waitCtx, row.AttemptKey())
						if err != nil || native.InputProof.State != inputdelivery.ManagedProofAccepted ||
							native.InputProof.Sequence != wire.intent.Frontier.Sequence+1 {
							return fmt.Errorf("sent intake lacks its indexed native evidence: %w", err)
						}
						generation := uint64(directFixtureGeneration)
						if lostCustody {
							generation--
						}
						if seedIssued && (row.Attempt != 1 || native.Claim.RequestID != wire.claim.RequestID ||
							native.Intent.ControllerGeneration != generation) {
							return errors.New("H readmission changed the linked ID or failed to fence the old controller")
						}
						return nil
					}
					select {
					case <-waitCtx.Done():
						return fmt.Errorf("worker remained in %s: %w", row.State, waitCtx.Err())
					case <-tick.C:
					}
				}
			})
			f.server.Close()
			if peerErr := lastPeerError.Load(); peerErr != nil {
				t.Fatal(*peerErr)
			}
			if isD && snapshotReads.Load() != 2 {
				t.Fatalf("D timer proof observations = %d, want busy then positive", snapshotReads.Load())
			}
			if outcome == "active goal hold" && f.pins.Load() < 2 {
				t.Fatal("worker never reobserved the job held by an active goal")
			}
			if operatorCalls.Load() != 0 {
				t.Fatal("worker borrowed an ingress operator")
			}
			wantFrames, wantEffects := int32(1), int32(1)
			switch outcome {
			case "qualified transient refusal":
				wantFrames = 2
			case "policy drift", "stop drift", "H scoped unknown",
				"saved commit after custody loss", "empty attempt after custody loss", "waiting after custody loss":
				wantFrames, wantEffects = 0, 0
			}
			if lostCustody && f.connects.Load() != 0 {
				t.Fatal("terminal receipt recovery contacted a native owner")
			}
			if submitFrames.Load() != wantFrames || nativeEffects.Load() != wantEffects {
				t.Fatalf("native frames=%d effects=%d, want frames=%d effects=%d", submitFrames.Load(), nativeEffects.Load(), wantFrames, wantEffects)
			}
		})
	}
}

func acceptDurableWorkerDirect(w *initialInputWirePeer, wire snajpagentDirectFixture) (snajpagentDirectFixture, error) {
	if err := wire.bindWire(w); err != nil {
		return wire, err
	}
	frame, err := w.read()
	id, _ := frame["id"].(string)
	if err != nil || len(frame) != 2 || frame["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
		return wire, fmt.Errorf("durable first receipt: %v", err)
	}
	wire.claim.RequestID = id
	if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
		return wire, err
	}
	if err := wire.lookupMiss(w); err != nil {
		return wire, err
	}
	return wire, w.expect(wire.submit())
}

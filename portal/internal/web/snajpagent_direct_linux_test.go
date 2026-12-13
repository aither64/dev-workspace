package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const directFixtureGeneration = 7

type snajpagentDirectFixture struct {
	deliveryClaimFixture
	intent snajpagentDirectIntent
}

func newSnajpagentDirectFixture(t *testing.T) snajpagentDirectFixture {
	t.Helper()
	f := newDeliveryClaimFixture(t, true)
	row := managedLeadReservation(f.claim)
	return snajpagentDirectFixture{f, snajpagentDirectIntent{
		Recipient: f.claim.Recipient, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
		Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier),
	}}
}

func (f snajpagentDirectFixture) key() inputdelivery.ManagedKey {
	return managedLeadReservation(f.claim).Key
}

func (f snajpagentDirectFixture) provisionScope(version int) inputdelivery.ManagedProvisionScope {
	config := f.server.config
	return inputdelivery.ManagedProvisionScope{
		WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: version,
	}
}

// Direct tests use the real provisioned v1 pair. Independent claim/store
// fixtures retain deliveryClaimFixture.withManagedStore and its raw v1 store.
func (f snajpagentDirectFixture) withManagedStore(ctx context.Context, create bool,
	run func(*os.File, *inputdelivery.ManagedStore) error,
) (err error) {
	transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer release()
	gate := func(_ context.Context, call func() error) error { return call() }
	scope := f.provisionScope(1)
	var store *inputdelivery.ManagedStore
	if create {
		store, err = inputdelivery.ProvisionManaged(ctx, f.server.config.UserStateRoot, scope, gate,
			func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
				if got != scope {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
	} else {
		store, err = inputdelivery.OpenProvisionedManaged(ctx, f.server.config.UserStateRoot, scope, gate)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close(context.WithoutCancel(ctx))) }()
	return run(transition, store)
}

func (f snajpagentDirectFixture) withProvisionedStore(t *testing.T,
	run func(*os.File, inputdelivery.ManagedProvisionScope) error,
) {
	t.Helper()
	ctx := t.Context()
	transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	config := f.server.config
	scope := f.provisionScope(2)
	gate := func(_ context.Context, call func() error) error { return call() }
	store, err := inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, scope, gate,
		func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
			if got != scope {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	if err := run(transition, scope); err != nil {
		t.Fatal(err)
	}
}

func (f snajpagentDirectFixture) openProvisioned(t *testing.T, scope inputdelivery.ManagedProvisionScope) *inputdelivery.ManagedStore {
	t.Helper()
	store, err := inputdelivery.OpenProvisionedManaged(t.Context(), f.server.config.UserStateRoot, scope,
		func(_ context.Context, call func() error) error { return call() })
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func (f snajpagentDirectFixture) connect(t *testing.T, transition *os.File,
	run func(*initialInputWirePeer) error,
) (snajpagentDirectAccess, <-chan error) {
	t.Helper()
	owner := f.claim.Owner
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
			"features": []string{"observe", "control", "receipts", sessionview.DirectSubmitCapability},
		}); err != nil {
			return err
		}
		return run(w)
	})
	client, err := sessionview.Dial(t.Context(), socket, sessionview.Identity{
		SessionID: owner.SessionID, InstanceID: owner.InstanceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return snajpagentDirectAccess{Transition: transition, Provision: f.provisionScope(1), Owner: owner, Client: client, Read: f.admit,
		Recheck: func(ctx context.Context) error { return ctx.Err() }}, done
}

type directLiveFixture struct {
	pins, observations, connections, pinCloses int
	observe                                    func(context.Context, int, sessionview.State) (sessionview.State, error)
	done                                       <-chan error
}

func (f snajpagentDirectFixture) live(t *testing.T, transition *os.File, run func(*initialInputWirePeer) error,
) (snajpagentDirectAccess, *snajpagentDirectIssue, *directLiveFixture) {
	t.Helper()
	calls := &directLiveFixture{}
	state := sessionview.State{
		Sequence: f.intent.Frontier.Sequence, End: f.intent.Frontier.End, SHA256: f.intent.Frontier.SHA256,
		ManagedNewOffV1: true, Provider: "gateway", Model: "fixture", Effort: "high",
		ActiveGoals: sessionview.ActiveGoals{Owner: sessionview.Identity{SessionID: f.claim.Owner.SessionID, InstanceID: f.claim.Owner.InstanceID}},
	}
	issue := &snajpagentDirectIssue{
		RequestID: f.claim.RequestID,
		host:      f.server.snajpagentHistory.services.protected.host,
		action: func(ctx context.Context, intent snajpagentDirectIntent) error {
			if intent != f.intent {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
		selection: func(ctx context.Context, intent snajpagentDirectIntent, snapshot ownerlaunch.JournalSnapshot, initial sessionview.State) error {
			if intent != f.intent || snapshot.Owner != f.claim.Owner || initial != state || calls.connections != 0 {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	issue.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
		calls.pins++
		if owner != f.claim.Owner {
			return snajpagentDirectPin{}, sessionlaunch.ErrHeld
		}
		return snajpagentDirectPin{
			snapshot: ownerlaunch.JournalSnapshot{Owner: owner, Dotdir: dotdir, Executable: executable,
				Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
			initial: state,
			observe: func(ctx context.Context) (sessionview.State, error) {
				calls.observations++
				if calls.observe != nil {
					return calls.observe(ctx, calls.observations, state)
				}
				return state, ctx.Err()
			},
			close: func() { calls.pinCloses++ },
		}, nil
	}
	issue.native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		calls.connections++
		access, done := f.connect(t, transition, run)
		calls.done = done
		return access.Client, access.Recheck, ctx.Err()
	}
	return snajpagentDirectAccess{Transition: transition, Provision: f.provisionScope(1), Owner: f.claim.Owner, Read: f.admit}, issue, calls
}

func (f snajpagentDirectFixture) bindWire(w *initialInputWirePeer) error {
	if err := w.exchange(initialInputFrame{"type": "reserve"},
		initialInputFrame{"type": "reserved", "generation": directFixtureGeneration}); err != nil {
		return err
	}
	return w.exchange(initialInputFrame{"type": "commit", "generation": directFixtureGeneration},
		initialInputFrame{"type": "bound", "generation": directFixtureGeneration, "unrouted_drafts": true})
}

func (f snajpagentDirectFixture) lookupMiss(w *initialInputWirePeer) error {
	return w.exchange(initialInputFrame{"type": "receipt", "id": f.claim.RequestID},
		initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": "unknown"})
}

func (f snajpagentDirectFixture) allowSend(w *initialInputWirePeer) error {
	if err := f.bindWire(w); err != nil {
		return err
	}
	for range 3 {
		if err := f.lookupMiss(w); err != nil {
			return err
		}
	}
	return nil
}

func (f snajpagentDirectFixture) submit() initialInputFrame {
	return initialInputFrame{"type": sessionview.DirectSubmitCapability, "id": f.claim.RequestID, "generation": directFixtureGeneration,
		"session": f.claim.Owner.SessionID, "instance": f.claim.Owner.InstanceID,
		"watermark": initialInputFrame{"seq": f.intent.Frontier.Sequence, "end": f.intent.Frontier.End, "sha256": f.intent.Frontier.SHA256}, "text": f.intent.Text}
}

func (f snajpagentDirectFixture) reply(status sessionview.ReceiptStatus, seq uint64, event string) initialInputFrame {
	frame := initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": status, "operation": sessionview.DirectSubmitCapability,
		"expected": initialInputFrame{"session": f.claim.Owner.SessionID, "instance": f.claim.Owner.InstanceID,
			"generation": directFixtureGeneration, "watermark": f.intent.Frontier, "text_sha256": inputdelivery.ManagedTextSHA256(f.intent.Text)}}
	if status != sessionview.Pending {
		frame["seq"], frame["event"], frame["draft_cleared"] = seq, event, 0
	}
	return frame
}

func (f snajpagentDirectFixture) awaitPending(ctx context.Context, store *inputdelivery.ManagedStore) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		row, err := store.Load(ctx, f.key())
		if err != nil || !row.InputIssued || row.Claim == nil || row.Claim.RequestID != f.claim.RequestID {
			return fmt.Errorf("direct dispatch lacked its durable issue: %v", err)
		}
		if row.InputProof.State == inputdelivery.ManagedProofPending {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("terminal reply waited for durable Pending")
		case <-tick.C:
		}
	}
}

func TestSnajpagentDirectStoresOnlyExactSettlement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		terminal  sessionview.ReceiptStatus
		seq       uint64
		event     string
		pending   bool
		want      backend.SendOutcome
		wantProof inputdelivery.ManagedProofState
		wantErr   error
	}{
		{"successor", sessionview.Committed, 5, "input_received", true, backend.Accepted, inputdelivery.ManagedProofAccepted, nil},
		{"refused", sessionview.Rejected, 0, "stale direct input frontier", false, backend.NotSubmitted, inputdelivery.ManagedProofRefused, nil},
		{"skipped", sessionview.Committed, 6, "input_received", false, backend.Unknown, "", sessionview.ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
					if err := f.allowSend(w); err != nil {
						return err
					}
					if err := w.expect(f.submit()); err != nil {
						return err
					}
					row, err := store.Load(ctx, f.key())
					if err != nil || !row.InputIssued || row.InputProof.State != "" {
						return fmt.Errorf("unexpected durable admission at dispatch: %v", err)
					}
					if tc.pending {
						if err := w.reply(f.reply(sessionview.Pending, 0, "")); err != nil {
							return err
						}
						if err := f.awaitPending(ctx, store); err != nil {
							return err
						}
					}
					if err := w.reply(f.reply(tc.terminal, tc.seq, tc.event)); err != nil {
						return err
					}
					return w.closed()
				})
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				awaitInitialInputPeer(t, live.done)
				if live.pins != 1 || live.pinCloses != 1 || live.connections != 1 || live.observations != 3 {
					t.Fatalf("unexpected live exchanges: %+v", live)
				}
				if !errors.Is(err, tc.wantErr) || result.Outcome != tc.want {
					t.Fatalf("direct result = %+v, %v", result, err)
				}
				if tc.want == backend.Accepted && result.Receipt != (backend.SendReceipt{ClientUserMessageID: f.intent.BrowserID}) {
					t.Fatalf("unexpected browser result: %+v", result.Receipt)
				}
				row, err := store.Load(ctx, f.key())
				if err != nil || !row.InputIssued || row.InputProof.State != tc.wantProof ||
					(tc.want == backend.Accepted && row.InputProof.Sequence != tc.seq) {
					t.Fatalf("durable proof = %+v, %v", row.InputProof, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentDirectProvisionedV2ReciprocalGuard(t *testing.T) {
	t.Run("fresh off-mode delivery", func(t *testing.T) {
		f := newSnajpagentDirectFixture(t)
		f.withProvisionedStore(t, func(transition *os.File, scope inputdelivery.ManagedProvisionScope) error {
			access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
				if err := f.allowSend(w); err != nil {
					return err
				}
				if err := w.expect(f.submit()); err != nil {
					return err
				}
				if err := w.reply(f.reply(sessionview.Committed, 5, "input_received")); err != nil {
					return err
				}
				return w.closed()
			})
			access.Provision = scope
			result, err := f.server.deliverSnajpagentDirect(t.Context(), f.intent, access, issue)
			awaitInitialInputPeer(t, live.done)
			if err != nil || result.Outcome != backend.Accepted || live.pins != 1 || live.connections != 1 || live.pinCloses != 1 {
				return fmt.Errorf("v2 direct = %+v, %v live=%+v", result, err, live)
			}
			passive, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
				if err := w.expect(initialInputFrame{"type": "receipt", "id": f.claim.RequestID}); err != nil {
					return err
				}
				if err := w.reply(f.reply(sessionview.Committed, 5, "input_received")); err != nil {
					return err
				}
				return w.closed()
			})
			passive.Provision = scope
			result, err = f.server.deliverSnajpagentDirect(t.Context(), f.intent, passive, nil)
			_ = passive.Client.Close()
			awaitInitialInputPeer(t, done)
			if err != nil || result.Outcome != backend.Accepted {
				return fmt.Errorf("v2 passive direct = %+v, %v", result, err)
			}
			return nil
		})
	})

	t.Run("unresolved selection holds before native", func(t *testing.T) {
		f := newSnajpagentDirectFixture(t)
		f.withProvisionedStore(t, func(transition *os.File, scope inputdelivery.ManagedProvisionScope) error {
			store := f.openProvisioned(t, scope)
			seedSnajpagentSelection(t, t.Context(), store, f.claim.Recipient, f.claim.Owner,
				"91111111-1111-4111-8111-111111111111", strings.Repeat("a", 32), false)
			if err := store.Close(t.Context()); err != nil {
				return err
			}
			access, issue, live := f.live(t, transition, (*initialInputWirePeer).closed)
			access.Provision = scope
			result, err := f.server.deliverSnajpagentDirect(t.Context(), f.intent, access, issue)
			if !errors.Is(err, errSnajpagentDeliveryClaimCollision) || result.Outcome != backend.Unknown ||
				live.pins != 0 || live.connections != 0 || live.observations != 0 {
				return fmt.Errorf("pending selection reached direct native work: %+v, %v live=%+v", result, err, live)
			}
			return nil
		})
	})

	t.Run("wrong version never falls back", func(t *testing.T) {
		f := newSnajpagentDirectFixture(t)
		f.withProvisionedStore(t, func(transition *os.File, scope inputdelivery.ManagedProvisionScope) error {
			access, issue, live := f.live(t, transition, (*initialInputWirePeer).closed)
			access.Provision = scope
			access.Provision.StoreVersion = 1
			result, err := f.server.deliverSnajpagentDirect(t.Context(), f.intent, access, issue)
			if err == nil || result.Outcome != backend.Unknown || live.pins != 0 || live.connections != 0 {
				return fmt.Errorf("wrong-version direct = %+v, %v live=%+v", result, err, live)
			}
			return nil
		})
	})

	t.Run("failed close withholds success", func(t *testing.T) {
		f := newSnajpagentDirectFixture(t)
		f.withProvisionedStore(t, func(transition *os.File, scope inputdelivery.ManagedProvisionScope) error {
			access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
				if err := f.allowSend(w); err != nil {
					return err
				}
				if err := w.expect(f.submit()); err != nil {
					return err
				}
				if err := w.reply(f.reply(sessionview.Committed, 5, "input_received")); err != nil {
					return err
				}
				return w.closed()
			})
			access.Provision = scope
			closeFailure := errors.New("fixture managed close failed")
			access.closeStore = func(ctx context.Context, store *inputdelivery.ManagedStore) error {
				return errors.Join(store.Close(ctx), closeFailure)
			}
			result, err := f.server.deliverSnajpagentDirect(t.Context(), f.intent, access, issue)
			awaitInitialInputPeer(t, live.done)
			if !errors.Is(err, closeFailure) || result.Outcome != backend.Unknown || live.connections != 1 || live.pinCloses != 1 {
				return fmt.Errorf("failed close exposed direct success: %+v, %v live=%+v", result, err, live)
			}
			return nil
		})
	})
}

func TestSnajpagentDirectRequiresProvisionedV1Pair(t *testing.T) {
	t.Run("raw store cannot authorize fresh delivery", func(t *testing.T) {
		f := newSnajpagentDirectFixture(t)
		err := f.deliveryClaimFixture.withManagedStore(t.Context(), true,
			func(transition *os.File, store *inputdelivery.ManagedStore) error {
				access, issue, live := f.live(t, transition, (*initialInputWirePeer).closed)
				result, err := f.server.deliverSnajpagentDirect(t.Context(), f.intent, access, issue)
				if err == nil || result.Outcome != backend.Unknown || live.pins != 0 || live.connections != 0 {
					return fmt.Errorf("raw v1 authorized direct delivery: %+v, %v live=%+v", result, err, live)
				}
				if _, loadErr := store.Load(t.Context(), f.key()); !errors.Is(loadErr, inputdelivery.ErrNotFound) {
					return fmt.Errorf("raw refusal changed the logical key: %v", loadErr)
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
	})

	for _, fault := range []string{"wrong supplied identity", "missing record", "wrong record"} {
		t.Run(fault, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			if err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				scope := f.server.snajpagentHistoryScope(f.intent.Recipient.Session.Slug)
				proof, err := f.admit(ctx, scope)
				if err != nil {
					return err
				}
				access := snajpagentDirectAccess{Transition: transition, Provision: f.provisionScope(1),
					Owner: f.claim.Owner, Read: f.admit}
				delivery := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store}
				return delivery.save(ctx, nil, delivery.reservation(f.claim.RequestID, directFixtureGeneration))
			}); err != nil {
				t.Fatal(err)
			}
			provisionPath := inputdelivery.ManagedProvisionPath(f.server.config.UserStateRoot, f.server.config.Workspace)
			switch fault {
			case "missing record":
				if err := os.Remove(provisionPath); err != nil {
					t.Fatal(err)
				}
			case "wrong record":
				wrong, err := json.Marshal(map[string]any{
					"workspaceName": "wrong-workspace", "workspace": f.server.config.Workspace, "storeVersion": 1,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(provisionPath, wrong, 0600); err != nil {
					t.Fatalf("write wrong provision record: %v", err)
				}
			}
			transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			access, done := f.connect(t, transition, (*initialInputWirePeer).closed)
			if fault == "wrong supplied identity" {
				access.Provision.WorkspaceName = "wrong-workspace"
			}
			result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, nil)
			_ = access.Client.Close()
			awaitInitialInputPeer(t, done)
			if err == nil || errors.Is(err, errSnajpagentDirectReserved) || result.Outcome != backend.Unknown {
				t.Fatalf("%s passive pair = %+v, %v", fault, result, err)
			}
		})
	}
}

func TestSnajpagentDirectAdmissionAndCASLosersDoNotSend(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cut     int
		misses  int
		row     bool
		issued  bool
		wantErr error
	}{
		{"missing-action", 0, 0, false, false, sessionlaunch.ErrHeld},
		{"missing-read", 0, 0, false, false, sessionlaunch.ErrHeld},
		{"displayed-selection", 0, 0, false, false, sessionlaunch.ErrHeld},
		{"contention", 0, 0, false, false, sessionview.ErrControllerBusy},
		{"foreign-generation", 0, 0, false, false, sessionview.ErrProtocol},
		{"before-reserve", 1, 0, false, false, sessionlaunch.ErrHeld},
		{"before-issue", 2, 1, true, false, sessionlaunch.ErrHeld},
		{"before-dispatch", 3, 2, true, true, sessionlaunch.ErrHeld},
		{"advanced-idle", 2, 1, true, false, sessionlaunch.ErrHeld},
		{"changed-settings", 2, 1, true, false, sessionlaunch.ErrHeld},
		{"missing-goal-proof", 1, 0, false, false, sessionlaunch.ErrHeld},
		{"positive-active-goals", 1, 0, false, false, sessionlaunch.ErrHeld},
		{"collision", 0, 0, false, false, sessionlaunch.ErrHeld},
		{"lost-reserve-reply", 0, 0, false, false, sessionlaunch.ErrHeld},
		{"lost-issue-reply", 0, 1, true, false, sessionlaunch.ErrHeld},
		{"lost-dispatch-reply", 0, 2, true, true, sessionlaunch.ErrHeld},
		{"withdrawn-after-reply", 0, 1, false, false, sessionlaunch.ErrHeld},
		{"lost-reservation", 1, 1, true, false, inputdelivery.ErrConflict},
		{"lost-issuance", 2, 2, true, true, inputdelivery.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				var withdrawn atomic.Bool
				access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
					switch tc.name {
					case "contention":
						return w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "error", "message": "session already has a controller or reservation"})
					case "foreign-generation":
						if err := w.exchange(initialInputFrame{"type": "reserve"},
							initialInputFrame{"type": "reserved", "generation": directFixtureGeneration}); err != nil {
							return err
						}
						return w.exchange(initialInputFrame{"type": "commit", "generation": directFixtureGeneration},
							initialInputFrame{"type": "bound", "generation": directFixtureGeneration + 1, "unrouted_drafts": true})
					}
					if err := f.bindWire(w); err != nil {
						return err
					}
					for range tc.misses {
						if tc.name == "withdrawn-after-reply" {
							if err := w.expect(initialInputFrame{"type": "receipt", "id": f.claim.RequestID}); err != nil {
								return err
							}
							withdrawn.Store(true)
							if err := w.reply(initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": "unknown"}); err != nil {
								return err
							}
							continue
						}
						if err := f.lookupMiss(w); err != nil {
							return err
						}
					}
					switch tc.name {
					case "collision":
						if err := w.exchange(initialInputFrame{"type": "receipt", "id": f.claim.RequestID},
							f.reply(sessionview.Pending, 0, "")); err != nil {
							return err
						}
					case "lost-reserve-reply", "lost-issue-reply", "lost-dispatch-reply":
						return w.expect(initialInputFrame{"type": "receipt", "id": f.claim.RequestID})
					}
					return w.closed()
				})
				live.observe = func(ctx context.Context, cut int, state sessionview.State) (sessionview.State, error) {
					if cut != tc.cut {
						return state, nil
					}
					switch tc.name {
					case "before-reserve", "before-issue", "before-dispatch":
						return state, sessionlaunch.ErrHeld
					case "advanced-idle":
						state.Sequence++
					case "changed-settings":
						state.Effort = "low"
					case "missing-goal-proof":
						state.ActiveGoals = sessionview.ActiveGoals{}
					case "positive-active-goals":
						state.ActiveGoals.ActiveGoalCount++
					case "lost-reservation":
						scope := f.server.snajpagentHistoryScope(f.intent.Recipient.Session.Slug)
						proof, err := f.admit(ctx, scope)
						if err != nil {
							return state, err
						}
						d := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store}
						return state, d.save(ctx, nil, d.reservation(issue.RequestID, directFixtureGeneration))
					case "lost-issuance":
						row, err := store.Load(ctx, f.key())
						if err != nil {
							return state, err
						}
						next := row
						next.InputIssued = true
						d := snajpagentDirectDelivery{key: f.key(), store: store}
						return state, d.save(ctx, &row, next)
					}
					return state, nil
				}
				switch tc.name {
				case "missing-action":
					issue.action = nil
				case "missing-read":
					access.Read = nil
				case "displayed-selection":
					issue.selection = func(context.Context, snajpagentDirectIntent, ownerlaunch.JournalSnapshot, sessionview.State) error {
						return sessionlaunch.ErrHeld
					}
				case "withdrawn-after-reply":
					issue.action = func(context.Context, snajpagentDirectIntent) error {
						if withdrawn.Load() {
							return sessionlaunch.ErrHeld
						}
						return nil
					}
				}
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				if live.done != nil {
					awaitInitialInputPeer(t, live.done)
				}
				if result.Outcome != backend.Unknown || !errors.Is(err, tc.wantErr) {
					t.Fatalf("no-effect result = %+v, %v", result, err)
				}
				if live.pins != live.pinCloses {
					t.Fatal("leaked original pin")
				}
				if (tc.name == "missing-read" || tc.name == "missing-action" || tc.name == "displayed-selection") && live.connections != 0 {
					t.Fatal("unadmitted operation connected to the owner")
				}
				row, err := store.Load(ctx, f.key())
				if !tc.row {
					if !errors.Is(err, inputdelivery.ErrNotFound) {
						t.Fatalf("refusal reserved a row: %v", err)
					}
					return nil
				}
				if err != nil || row.InputIssued != tc.issued || row.InputProof.State != "" {
					t.Fatalf("unexpected admission state: issued=%v, proof=%v, error=%v", row.InputIssued, row.InputProof.State, err)
				}
				if !tc.issued {
					cold, done := f.connect(t, transition, (*initialInputWirePeer).closed)
					_, err := f.server.deliverSnajpagentDirect(ctx, f.intent, cold, nil)
					_ = cold.Client.Close()
					awaitInitialInputPeer(t, done)
					if !errors.Is(err, errSnajpagentDirectReserved) {
						t.Fatalf("cold unissued reservation did not hold: %v", err)
					}
					if tc.name == "before-issue" {
						cold, done := f.connect(t, transition, (*initialInputWirePeer).closed)
						checks := 0
						cold.Read = func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
							checks++
							if checks == 2 {
								return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
							}
							return f.admit(ctx, scope)
						}
						_, err := f.server.deliverSnajpagentDirect(ctx, f.intent, cold, nil)
						_ = cold.Client.Close()
						awaitInitialInputPeer(t, done)
						if !errors.Is(err, sessionlaunch.ErrHeld) || errors.Is(err, errSnajpagentDirectReserved) {
							t.Fatalf("withdrawn read disclosed unissued reservation: %v", err)
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentDirectColdLookupRetainsStrongestProof(t *testing.T) {
	f := newSnajpagentDirectFixture(t)
	ctx := t.Context()
	err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
			if err := f.allowSend(w); err != nil {
				return err
			}
			if err := w.exchange(f.submit(), f.reply(sessionview.Pending, 0, "")); err != nil {
				return err
			}
			// Lose the pushed settlement only after witnessing durable Pending.
			return f.awaitPending(ctx, store)
		})
		result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
		awaitInitialInputPeer(t, live.done)
		if result.Outcome != backend.Unknown || err == nil {
			t.Fatalf("disconnect after Pending = %+v, %v", result, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Subsequent operation custody holds fresh delivery, while retained read
	// authority can still resolve the original issued request.
	if err := os.MkdirAll(f.stopDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeDeliveryClaimStop(t, f.deliveryClaimFixture, true)

	t.Run("changed-intent", func(t *testing.T) {
		err := f.withManagedStore(ctx, false, func(transition *os.File, store *inputdelivery.ManagedStore) error {
			for _, mutate := range []func(*snajpagentDirectIntent, *snajpagentDirectAccess){
				func(intent *snajpagentDirectIntent, _ *snajpagentDirectAccess) { intent.Text += "different" },
				func(intent *snajpagentDirectIntent, _ *snajpagentDirectAccess) {
					intent.Selection = planDigest("other selection")
				},
				func(intent *snajpagentDirectIntent, _ *snajpagentDirectAccess) { intent.Frontier.Sequence++ },
				func(_ *snajpagentDirectIntent, access *snajpagentDirectAccess) { access.Owner.StartTicks++ },
			} {
				access, done := f.connect(t, transition, (*initialInputWirePeer).closed)
				intent := f.intent
				mutate(&intent, &access)
				result, err := f.server.deliverSnajpagentDirect(ctx, intent, access, nil)
				_ = access.Client.Close()
				awaitInitialInputPeer(t, done)
				if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrBindingConflict) {
					t.Fatalf("changed original intent reached recovery: %+v, %v", result, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	// The cold operation has read authority but no action grant or controller.
	for _, tc := range []struct {
		name    string
		reply   initialInputFrame
		before  inputdelivery.ManagedProofState
		after   inputdelivery.ManagedProofState
		outcome backend.SendOutcome
		wantErr error
	}{
		{"miss", initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": "unknown"}, inputdelivery.ManagedProofPending, inputdelivery.ManagedProofPending, backend.Unknown, nil},
		{"scoped-unknown", f.reply(sessionview.Unknown, 0, "lost native result"), inputdelivery.ManagedProofPending, inputdelivery.ManagedProofPending, backend.Unknown, nil},
		{"withdrawn", f.reply(sessionview.Committed, 5, "input_received"), inputdelivery.ManagedProofPending, inputdelivery.ManagedProofPending, backend.Unknown, sessionlaunch.ErrHeld},
		{"accept", f.reply(sessionview.Committed, 5, "input_received"), inputdelivery.ManagedProofPending, inputdelivery.ManagedProofAccepted, backend.Accepted, nil},
		{"contradiction", f.reply(sessionview.Rejected, 0, "stale frontier"), inputdelivery.ManagedProofAccepted, inputdelivery.ManagedProofAccepted, backend.Unknown, agentbackend.ErrBindingConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.withManagedStore(ctx, false, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				before, err := store.Load(ctx, f.key())
				if err != nil || !before.InputIssued || before.InputProof.State != tc.before {
					t.Fatalf("before cold lookup = %+v, %v", before.InputProof, err)
				}
				var revoked atomic.Bool
				access, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
					if err := w.expect(initialInputFrame{"type": "receipt", "id": f.claim.RequestID}); err != nil {
						return err
					}
					revoked.Store(tc.name == "withdrawn")
					if err := w.reply(tc.reply); err != nil {
						return err
					}
					return w.closed()
				})
				access.Read = func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
					if revoked.Load() {
						return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
					}
					return f.admit(ctx, scope)
				}
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, nil)
				_ = access.Client.Close()
				awaitInitialInputPeer(t, done)
				if result.Outcome != tc.outcome || !errors.Is(err, tc.wantErr) {
					t.Fatalf("cold lookup = %+v, %v", result, err)
				}
				after, err := store.Load(ctx, f.key())
				if err != nil || after.InputProof.State != tc.after || (tc.before == tc.after && !reflect.DeepEqual(before, after)) {
					t.Fatalf("after cold lookup = %+v, %v", after.InputProof, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentDirectRechecksKeyBeforeAcquiringController(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%t", v2), func(t *testing.T) {
			t.Run("found", func(t *testing.T) { checkSnajpagentDirectLateKey(t, false, v2) })
			t.Run("unreadable", func(t *testing.T) { checkSnajpagentDirectLateKey(t, true, v2) })
		})
	}
}

func checkSnajpagentDirectLateKey(t *testing.T, unreadable, v2 bool) {
	t.Helper()
	f := newSnajpagentDirectFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	run := func(transition *os.File, store *inputdelivery.ManagedStore, provision inputdelivery.ManagedProvisionScope) error {
		targets, err := teamruntime.NewStore(f.server.config.UserStateRoot, f.server.config.Workspace)
		if err != nil {
			return err
		}
		ref := f.claim.Recipient
		releaseTeam, err := targets.LockOperationShared(ctx, ref.Session.Slug)
		if err != nil {
			return err
		}
		defer releaseTeam()
		release, err := targets.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
		if err != nil {
			return err
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
		beforeLock := make(chan struct{})
		registry := f.server.config.CheckWorkspaceRegistration
		calls := 0
		f.server.config.CheckWorkspaceRegistration = func(ctx context.Context, name, workspace string) error {
			calls++
			if calls == 2 {
				// The first Load missed. The destination is still held here.
				close(beforeLock)
			}
			return registry(ctx, name, workspace)
		}
		access, issue, live := f.live(t, transition, (*initialInputWirePeer).closed)
		access.Provision = provision
		finished := make(chan error, 1)
		go func() {
			result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
			matches := errors.Is(err, inputdelivery.ErrConflict)
			if unreadable {
				matches = errors.Is(err, inputdelivery.ErrInvalid) && !errors.Is(err, inputdelivery.ErrConflict)
			}
			if result.Outcome != backend.Unknown || result.Receipt != (backend.SendReceipt{}) || !matches {
				finished <- fmt.Errorf("late lookup result = %+v, %v", result, err)
				return
			}
			finished <- nil
		}()
		defer func() {
			if release != nil {
				release()
				release = nil
			}
			cancel()
			if finished != nil {
				<-finished
			}
		}()
		select {
		case <-beforeLock:
		case <-ctx.Done():
			return ctx.Err()
		}
		scope := f.server.snajpagentHistoryScope(ref.Session.Slug)
		proof, err := f.admit(ctx, scope)
		if err != nil {
			return err
		}
		d := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store}
		winner := d.reservation(f.claim.RequestID, directFixtureGeneration)
		if err := d.save(ctx, nil, winner); err != nil {
			return err
		}
		if unreadable {
			// Damage the one disposable row between the two real Loads.
			config := f.server.config
			db, err := sql.Open("sqlite", inputdelivery.ManagedPath(config.UserStateRoot, config.Workspace))
			if err != nil {
				return err
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, "UPDATE managed_attempts SET body = ?", []byte("{}")); err != nil {
				return err
			}
		}
		release()
		release = nil
		err = <-finished
		finished = nil
		if err != nil {
			return err
		}
		if live.pins != 0 || live.connections != 0 {
			t.Fatal("waiter reached native acquisition")
		}
		row, err := store.Load(ctx, f.key())
		if unreadable {
			if !errors.Is(err, inputdelivery.ErrInvalid) {
				t.Fatalf("unreadable row changed: %v", err)
			}
		} else if err != nil || !reflect.DeepEqual(row, winner) {
			t.Fatalf("winner changed: %v", err)
		}
		return nil
	}
	var err error
	if v2 {
		err = f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, nil,
			func(transition *os.File, guarded snajpagentDeliveryStore) error {
				return run(transition, guarded.managed, guarded.scope)
			})
	} else {
		err = f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
			return run(transition, store, f.provisionScope(1))
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentDirectRetainsReceiptAfterSendWithdrawal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    sessionview.ReceiptStatus
		sequence  uint64
		event     string
		proof     inputdelivery.ManagedProofState
		loseRead  bool
		loseOwner bool
	}{
		{name: "pending", status: sessionview.Pending, proof: inputdelivery.ManagedProofPending},
		{name: "immediate-accepted", status: sessionview.Committed, sequence: 5, event: "input_received", proof: inputdelivery.ManagedProofAccepted},
		{name: "immediate-refused", status: sessionview.Rejected, event: "stale frontier", proof: inputdelivery.ManagedProofRefused},
		{name: "read-withdrawn", status: sessionview.Pending, loseRead: true},
		{name: "owner-changed", status: sessionview.Committed, sequence: 5, event: "input_received", loseOwner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			var saved inputdelivery.ManagedAttempt
			actionDenied := errors.New("fixture Send authority withdrawn")
			err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				var submitted atomic.Bool
				access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
					if err := f.allowSend(w); err != nil {
						return err
					}
					if err := w.expect(f.submit()); err != nil {
						return err
					}
					submitted.Store(true)
					if err := w.reply(f.reply(tc.status, tc.sequence, tc.event)); err != nil {
						return err
					}
					// Pending never settles on this client. Refusal to await
					// must close the original stream without another request.
					return w.closed()
				})
				host := issue.host.(*protectedHistoryHostFixture)
				issue.action = func(ctx context.Context, _ snajpagentDirectIntent) error {
					if !submitted.Load() {
						return ctx.Err()
					}
					host.replaced.Store(tc.loseOwner)
					return actionDenied
				}
				access.Read = func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
					if tc.loseRead && submitted.Load() {
						return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
					}
					return f.admit(ctx, scope)
				}
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				awaitInitialInputPeer(t, live.done)
				wantErr := actionDenied
				if tc.loseRead {
					wantErr = sessionlaunch.ErrHeld
				}
				if !errors.Is(err, wantErr) || result != (backend.SendResult{Outcome: backend.Unknown}) {
					t.Fatalf("withdrawn Send returned %+v, %v", result, err)
				}

				saved, err = store.Load(ctx, f.key())
				if err != nil || !saved.InputIssued || saved.InputProof.State != tc.proof ||
					(saved.InputProof.State != "" && saved.InputProof.Sequence != tc.sequence) {
					t.Fatalf("saved proof = %+v, issued=%v, error=%v", saved.InputProof, saved.InputIssued, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			err = f.withManagedStore(ctx, false, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				access, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
					if err := f.lookupMiss(w); err != nil {
						return err
					}
					return w.closed()
				})
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, nil)
				_ = access.Client.Close()
				awaitInitialInputPeer(t, done)
				if err != nil || result != (backend.SendResult{Outcome: backend.Unknown}) {
					t.Fatalf("cold miss = %+v, %v", result, err)
				}
				after, err := store.Load(ctx, f.key())
				if err != nil || !reflect.DeepEqual(saved, after) {
					t.Fatalf("cold miss changed retained proof: %+v, %v", after.InputProof, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

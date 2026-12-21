package web

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const directFixtureGeneration = 7

type snajpagentDirectFixture struct {
	deliveryClaimFixture
	intent          snajpagentDirectIntent
	authDirectory   sessionview.ManagedAuthDirectory
	primaryProvider string
}

func newSnajpagentDirectFixture(t *testing.T) snajpagentDirectFixture {
	t.Helper()
	f := newDeliveryClaimFixture(t, true)
	row := managedLeadReservation(f.claim)
	return snajpagentDirectFixture{deliveryClaimFixture: f, intent: snajpagentDirectIntent{
		Recipient: f.claim.Recipient, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
		Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier),
	}}
}

func provisionSnajpagentDirectFixture(ctx context.Context, s *Server) (err error) {
	config := s.config
	transition, release, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(config.UserStateRoot, config.Workspace)), 0700); err != nil {
		return err
	}
	scope := inputdelivery.ManagedProvisionScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: 2}
	store, err := inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, scope,
		func(ctx context.Context, run func() error) error {
			if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
				return err
			}
			return run()
		}, func(ctx context.Context, current inputdelivery.ManagedProvisionScope) error {
			if current != scope {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
	if err != nil {
		return err
	}
	return store.Close(context.WithoutCancel(ctx))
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
			"features": []string{"observe", "control", "receipts", "submit", sessionview.DirectSubmitCapability},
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
	provider := f.primaryProvider
	if provider == "" {
		provider = "gateway"
	}
	state := sessionview.State{
		Sequence: f.intent.Frontier.Sequence, End: f.intent.Frontier.End, SHA256: f.intent.Frontier.SHA256,
		ManagedNewOffV1: true, Provider: provider, Model: "fixture", Effort: "high",
		AuthDirectory: f.authDirectory,
		ActiveGoals:   sessionview.ActiveGoals{Owner: sessionview.Identity{SessionID: f.claim.Owner.SessionID, InstanceID: f.claim.Owner.InstanceID}},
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
	frame := initialInputFrame{"type": sessionview.DirectSubmitCapability, "id": f.claim.RequestID, "generation": directFixtureGeneration,
		"session": f.claim.Owner.SessionID, "instance": f.claim.Owner.InstanceID,
		"watermark": initialInputFrame{"seq": f.intent.Frontier.Sequence, "end": f.intent.Frontier.End, "sha256": f.intent.Frontier.SHA256}, "text": f.intent.Text}
	if f.intent.ProtectedDirectRevision != "" {
		frame["protected_direct_revision"] = f.intent.ProtectedDirectRevision
	}
	if private := f.intent.PrivateInput; private != nil {
		frame["private_input"] = initialInputFrame{"visible_bytes": private.VisibleBytes, "literals": private.Literals}
	}
	return frame
}

func (f snajpagentDirectFixture) reply(status sessionview.ReceiptStatus, seq uint64, event string) initialInputFrame {
	frame := initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": status, "operation": sessionview.DirectSubmitCapability,
		"expected": initialInputFrame{"session": f.claim.Owner.SessionID, "instance": f.claim.Owner.InstanceID,
			"generation": directFixtureGeneration, "watermark": f.intent.Frontier, "text_sha256": inputdelivery.ManagedTextSHA256(f.intent.Text)}}
	if f.intent.ProtectedDirectRevision != "" {
		frame["expected"].(initialInputFrame)["protected_direct_revision"] = f.intent.ProtectedDirectRevision
	}
	if f.intent.Files != nil {
		frame["expected"].(initialInputFrame)["private_input_sha256"] = f.intent.Files.PrivateInputSHA256
	}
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

func TestMixedDirectRechecksEnrollmentBeforeSubmit(t *testing.T) {
	testAuthBoundDirectRechecksEnrollment(t, false)
}

func TestSubscriptionDirectRechecksEnrollmentBeforeSubmit(t *testing.T) {
	testAuthBoundDirectRechecksEnrollment(t, true)
}

func testAuthBoundDirectRechecksEnrollment(t *testing.T, subscription bool) {
	t.Helper()
	for _, change := range []string{"unchanged", "renewed", "replaced", "withdrawn", "withdrawn after Submit"} {
		t.Run(change, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			f.primaryProvider = "gateway"
			if subscription {
				f.primaryProvider = "codex"
			}
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "auth")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			auth, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer auth.Close()
			directory, err := fixtureEnrollmentIdentity(auth)
			if err != nil {
				t.Fatal(err)
			}
			f.authDirectory = directory
			allowed := change == "unchanged" || change == "renewed" || change == "withdrawn after Submit"
			err = f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				scope := f.server.snajpagentHistoryScope(f.claim.Recipient.Session.Slug)
				proof, err := f.admit(ctx, scope)
				if err != nil {
					return err
				}
				access, issue, wire := f.live(t, transition, func(w *initialInputWirePeer) error {
					if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
						"seq": f.intent.Frontier.Sequence, "end": f.intent.Frontier.End, "sha256": f.intent.Frontier.SHA256,
						"schema": 4, "active": false, "active_turn_id": nil, "provider": f.primaryProvider, "model": "fixture",
						"effort": "high", "service_tier": "", "active_goal_count": 0, "goal_set_revision": 0, "managed_new_off_v1": 1,
						"managed_auth_directory_v1": initialInputFrame{"dev": fmt.Sprint(directory.Device), "ino": fmt.Sprint(directory.Inode)},
					}}); err != nil {
						return err
					}
					if err := f.bindWire(w); err != nil {
						return err
					}
					for range 2 {
						if err := f.lookupMiss(w); err != nil {
							return err
						}
					}
					if err := w.expect(initialInputFrame{"type": "receipt", "id": f.claim.RequestID}); err != nil {
						return err
					}
					// The final durable issuance exists. The native peer
					// holds the last lookup reply while the path changes.
					switch change {
					case "renewed":
						if err := os.WriteFile(filepath.Join(path, "renewed"), []byte("fixture"), 0600); err != nil {
							return err
						}
					case "replaced", "withdrawn":
						if err := os.Rename(path, path+"-old"); err != nil {
							return err
						}
						if change == "replaced" {
							if err := os.Mkdir(path, 0700); err != nil {
								return err
							}
						}
					}
					if err := w.reply(initialInputFrame{"type": "result", "id": f.claim.RequestID, "status": "unknown"}); err != nil {
						return err
					}
					if !allowed {
						return w.closed()
					}
					if err := w.expect(f.submit()); err != nil {
						return err
					}
					if change == "withdrawn after Submit" {
						if err := os.Rename(path, path+"-old"); err != nil {
							return err
						}
					}
					if err := w.reply(f.reply(sessionview.Committed, 5, "input_received")); err != nil {
						return err
					}
					return w.closed()
				})
				samples := 0
				issue.enrollment = func(ctx context.Context, state sessionview.State) (string, error) {
					samples++
					if !ownerlaunch.MatchesManagedAuthDirectory(path, state.AuthDirectory) {
						return "", sessionlaunch.ErrHeld
					}
					return path, ctx.Err()
				}
				d := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store,
					checkRead: context.Context.Err}
				openLead := func(ctx context.Context) (sessionlaunch.LeadCustody, error) {
					lead, err := d.readyLead(ctx, scope, f.admit)
					lead.Spec.Worker.NativeTeamFallback = !subscription
					lead.Spec.Worker.NativeDirect = subscription
					return lead, err
				}
				live, err := openSnajpagentDirectLive(ctx, &d.intent, *issue, d.checkRead, openLead)
				if err != nil {
					return err
				}
				d.access.Client, d.recheck = live.client, live.recheck
				result, sendErr := d.issue(ctx, *issue, live, nil)
				live.close()
				awaitInitialInputPeer(t, wire.done)
				if samples != 1 {
					t.Fatalf("enrollment sampled %d times", samples)
				}
				row, err := store.Load(ctx, f.key())
				if err != nil || !row.InputIssued {
					t.Fatalf("original issuance missing: %+v, %v", row, err)
				}
				if allowed {
					if sendErr != nil || result.Outcome != backend.Accepted || row.InputProof.State != inputdelivery.ManagedProofAccepted {
						t.Fatalf("exact Send result = %+v, %v", result, sendErr)
					}
				} else if !errors.Is(sendErr, sessionlaunch.ErrHeld) || result.Outcome != backend.Unknown || row.InputProof.State != "" {
					t.Fatalf("changed enrollment result = %+v, %v", result, sendErr)
				}
				if !allowed {
					passive, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
						if err := f.lookupMiss(w); err != nil {
							return err
						}
						return w.closed()
					})
					passiveResult, err := f.server.deliverSnajpagentDirect(ctx, f.intent, passive, nil)
					passive.Client.Close()
					awaitInitialInputPeer(t, done)
					if err != nil || passiveResult.Outcome != backend.Unknown {
						t.Fatalf("passive recovery changed after withdrawal: %+v, %v", passiveResult, err)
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
				delivery := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store, checkRead: context.Context.Err}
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
						d := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store, checkRead: context.Context.Err}
						return state, d.save(ctx, nil, d.reservation(issue.RequestID, directFixtureGeneration))
					case "lost-issuance":
						row, err := store.Load(ctx, f.key())
						if err != nil {
							return state, err
						}
						next := row
						next.InputIssued = true
						d := snajpagentDirectDelivery{key: f.key(), store: store, checkRead: context.Context.Err}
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

func TestSnajpagentPlanDirectRecoveryKeepsItsOwnContext(t *testing.T) {
	f := newSnajpagentDirectFixture(t)
	ctx := t.Context()
	f.intent.Text = "Implement the plan."
	f.intent.PlanContext = "plan:" + strings.Repeat("a", 32) + ":" + planDigest("original answer")
	f.intent.ProtectedDirectRevision = planDigest("guarded direct revision")
	err := f.withManagedStore(ctx, true, func(_ *os.File, store *inputdelivery.ManagedStore) error {
		admission, err := f.admit(ctx, f.server.snajpagentHistoryScope(f.claim.Recipient.Session.Slug))
		if err != nil {
			return err
		}
		delivery := snajpagentDirectDelivery{
			intent: f.intent, key: f.key(), access: snajpagentDirectAccess{Owner: f.claim.Owner},
			admission: admission, store: store, checkRead: func(ctx context.Context) error { return ctx.Err() },
		}
		row := delivery.reservation(f.claim.RequestID, directFixtureGeneration)
		if err := delivery.save(ctx, nil, row); err != nil {
			return err
		}
		issued := row
		issued.InputIssued = true
		return delivery.save(ctx, &row, issued)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = f.withManagedStore(ctx, false, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		for _, action := range []string{"", "plan:" + strings.Repeat("a", 32) + ":" + planDigest("superseded answer")} {
			mismatch := f.intent
			mismatch.PlanContext = action
			access, done := f.connect(t, transition, (*initialInputWirePeer).closed)
			result, err := f.server.deliverSnajpagentDirect(ctx, mismatch, access, nil)
			_ = access.Client.Close()
			awaitInitialInputPeer(t, done)
			if result.Outcome != backend.Unknown || !errors.Is(err, agentbackend.ErrBindingConflict) {
				t.Fatalf("mismatched Plan context entered the native lookup: %+v, %v", result, err)
			}
		}
		access, done := f.connect(t, transition, func(w *initialInputWirePeer) error {
			return w.exchange(initialInputFrame{"type": "receipt", "id": f.claim.RequestID}, f.reply(sessionview.Committed, 5, "input_received"))
		})
		retry := f.intent
		retry.ProtectedDirectRevision = ""
		result, err := f.server.deliverSnajpagentDirect(ctx, retry, access, nil)
		_ = access.Client.Close()
		awaitInitialInputPeer(t, done)
		if err != nil || result.Outcome != backend.Accepted || result.Receipt.ClientUserMessageID != retry.BrowserID {
			t.Fatalf("original protected Plan lookup = %+v, %v", result, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentPlanDirectRefusesMissingOrChangedRevisionBeforeControl(t *testing.T) {
	f := newSnajpagentDirectFixture(t)
	ctx := t.Context()
	f.intent.Text = "Implement the plan."
	f.intent.PlanContext = "plan:" + strings.Repeat("a", 32) + ":" + planDigest("original answer")
	returned := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		for _, revision := range []string{"", planDigest("revision from a different owner cut")} {
			f.intent.ProtectedDirectRevision = revision
			access, issue, live := f.live(t, transition, (*initialInputWirePeer).closed)
			if _, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue); !errors.Is(err, errSnajpagentDirectSelection) {
				t.Fatalf("fresh unguarded Plan did not refuse: %v", err)
			}
			if live.pins != 1 || live.pinCloses != 1 || live.connections != 0 {
				t.Fatalf("fresh unguarded Plan reached connection or leaked pin: %+v", live)
			}
			if _, err := store.Load(ctx, f.key()); !errors.Is(err, inputdelivery.ErrNotFound) {
				t.Fatalf("fresh unguarded Plan wrote a delivery claim: %v", err)
			}
		}
		return nil
	})
	if returned != nil {
		t.Fatal(returned)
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
		d := snajpagentDirectDelivery{intent: f.intent, key: f.key(), access: access, admission: proof, store: store, checkRead: context.Context.Err}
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

type protectedDirectHTTPFixture struct {
	*privateProtectedPagingFixture
	native        snajpagentDirectNative
	snapshotReady bool
	activeAtPin   atomic.Bool
	connects      atomic.Int32
	pins          atomic.Int32
	peer          func(*initialInputWirePeer) error
	done          <-chan error
}

func newProtectedDirectHTTPFixture(t *testing.T, provisioned bool) *protectedDirectHTTPFixture {
	t.Helper()
	return newProtectedDirectHTTPFixtureWithPeer(t, provisioned, newSnajpagentCompositionPeer())
}

func newProtectedDirectHTTPFixtureWithPeer(t *testing.T, provisioned bool, peer *snajpagentCompositionPeer) *protectedDirectHTTPFixture {
	t.Helper()
	f := &protectedDirectHTTPFixture{privateProtectedPagingFixture: newPrivateProtectedPagingFixtureWithPeer(t, "", peer)}
	f.send.Store(true)
	f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
		f.pins.Add(1)
		if f.activeAtPin.Load() {
			// A CLI turn began after Newest. The passive production pin
			// reports a custody error before it returns any snapshot.
			return snajpagentDirectPin{}, errors.New("native journal custody is unavailable")
		}
		pinned, err := f.config.SnajpagentHistory.protected.open(ctx, nil, snajpagentProtectedSourceRequest{
			dotdir: dotdir, executable: executable, cgroup: group, owner: owner, ref: f.audience.handle.Conversation,
			policyRevision: f.grant.policyRevision, initialID: f.initialID, initialSequence: f.initialSeq, paging: true,
		})
		if err != nil {
			return snajpagentDirectPin{}, err
		}
		state, err := pinned.observe(ctx)
		if err != nil {
			pinned.close()
			return snajpagentDirectPin{}, err
		}
		return snajpagentDirectPin{snapshot: pinned.snapshot, initial: state, observe: pinned.observe, close: pinned.close}, nil
	}
	f.native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		f.connects.Add(1)
		if f.peer == nil || owner != f.host.owner || executable != filepath.Join(f.config.PackageRoot, "bin", "snajpagent") ||
			!strings.HasPrefix(group, "/system.slice/workspace-snajpagent-session@") ||
			filepath.Base(dotdir) != "dotdir" {
			return nil, nil, errors.New("unexpected direct owner connection")
		}
		id := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
		peer := f.peer
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			features := []string{"observe", "control", "receipts", sessionview.DirectSubmitCapability}
			if f.selected.Load() {
				features = append(features, sessionview.SelectPrimaryCapability)
			}
			if f.snapshotReady {
				features = append(features, sessionview.SnapshotReadyCapability)
			}
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": id.SessionID, "instance": id.InstanceID,
				"features": features,
			}); err != nil {
				return err
			}
			if f.selected.Load() {
				bound := f.directFixture(directHTTPText).intent.Frontier
				revision := strings.Repeat("d", 64)
				if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
					"seq": bound.Sequence, "end": bound.End, "schema": 4, "sha256": bound.SHA256, "active": false,
					"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
					"settings_revision": revision, "managed_new_select_v1": 1, "protected_direct_revision": revision,
				}}); err != nil {
					return err
				}
			}
			return peer(w)
		})
		f.done = done
		client, err := sessionview.Dial(ctx, socket, id)
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	f.config.SnajpagentHistory.protected.direct = &f.native
	f.config.SnajpagentHistory.protected.lookupSend = true
	f.config.SnajpagentHistory.protected.storeVersion = 2
	f.reopenDirect(t)
	if provisioned {
		if err := provisionSnajpagentDirectFixture(t.Context(), f.server); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *protectedDirectHTTPFixture) reopenDirect(t *testing.T) {
	f.openMounted(t, func(ctx context.Context) error {
		if !f.pair.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}, func(ctx context.Context) error { return ctx.Err() })
}

func (f *protectedDirectHTTPFixture) withStore(t *testing.T, run func(*inputdelivery.ManagedStore) error) {
	t.Helper()
	transition, release, err := f.server.acquireTransitionContext(t.Context(), unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_ = transition
	scope := inputdelivery.ManagedProvisionScope{
		WorkspaceName: f.config.WorkspaceName, Workspace: f.config.Workspace, StoreVersion: 2,
	}
	store, err := inputdelivery.OpenProvisionedManaged(t.Context(), f.config.UserStateRoot, scope,
		func(_ context.Context, call func() error) error { return call() })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	}()
	if err := run(store); err != nil {
		t.Fatal(err)
	}
}

// Use the installed constructor and startup slot. Replace only the endpoint
// ports after startup so the retained Ready and store are real fixture state.
func (f *protectedDirectHTTPFixture) reopenPaired(t *testing.T, mode GatewayTurnsMode, configure ...func(*SnajpagentNewServices)) {
	t.Helper()
	f.server.Close()
	config := f.config
	fixture := config.SnajpagentHistory
	config.SnajpagentHistory = nil
	config.SnajpagentNew = &SnajpagentNewServices{
		HostStateRoot:    fixture.HostStateRoot,
		HostHelper:       "/nix/store/" + strings.Repeat("a", 32) + "-fixture/bin/workspace-snajpagent-host",
		GatewayProvider:  "fixture-gateway",
		GatewayTurns:     mode,
		ManagedSessionV1: true,
		CheckHistoryPair: fixture.protected.checkPair,
		CheckAuthority: func(ctx context.Context) error {
			f.sendChecks.Add(1)
			if !f.send.Load() {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	for _, apply := range configure {
		apply(config.SnajpagentNew)
	}
	cold := 0
	config.CheckSnajpagentColdAdmission = func(ctx context.Context, transition *os.File) error {
		cold++
		if !sameSnajpagentHistoryLock(transition, config.TransitionLock) ||
			config.CheckWorkspaceRegistration(ctx, config.WorkspaceName, config.Workspace) != nil {
			return sessionlaunch.ErrHeld
		}
		store, err := inputdelivery.OpenProvisionedManaged(ctx, config.UserStateRoot, inputdelivery.ManagedProvisionScope{
			WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: 2,
		}, func(_ context.Context, run func() error) error { return run() })
		if err != nil {
			return err
		}
		return store.Close(context.WithoutCancel(ctx))
	}
	s, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	issuer := s.snajpagentHistoryIssuer()
	if cold != 1 || issuer == nil || !s.snajpagentProtectedDirect() ||
		(issuer.services.protected.admitSend != nil) != (mode == GatewayTurnsWrite) {
		t.Fatal("paired services did not enter through cold admission and the installed constructor")
	}
	issuer.services.protected.host = f.host
	issuer.services.protected.open = fixture.protected.open
	issuer.services.protected.direct = &f.native
	f.server = s
	f.grant = nil
}

type protectedDirectHTTPResponse struct{ *protectedHistoryResponse }

func (*protectedDirectHTTPResponse) SetReadDeadline(time.Time) error { return nil }

func (f *protectedDirectHTTPFixture) directLanding(t *testing.T) string {
	t.Helper()
	w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if w.Code != http.StatusOK || f.grant == nil || !strings.Contains(w.Body.String(), `id="message-form"`) ||
		strings.Contains(w.Body.String(), `id="message-queue"`) || w.flushes != 1 {
		t.Fatalf("private direct landing did not offer just the shared form: status %d", w.Code)
	}
	return f.grant.scope
}

func (f *protectedDirectHTTPFixture) post(t *testing.T, scope, frontier, body string, edit func(*http.Request), before func()) (response *protectedHistoryResponse) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f.config.BaseURL+"/codex/conversations/"+f.audience.receipt.Slug+"/message", strings.NewReader(body))
	req.Header.Set("Origin", f.config.BaseURL)
	req.Header.Set(snajpagentConversationScopeHeader, scope)
	req.Header.Set(snajpagentSendFrontierHeader, frontier)
	if edit != nil {
		edit(req)
	}
	response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: before}
	defer func() {
		if caught := recover(); caught != nil && caught != http.ErrAbortHandler {
			panic(caught)
		}
	}()
	f.server.Handler().ServeHTTP(&protectedDirectHTTPResponse{response}, req)
	return response
}

func (f *protectedDirectHTTPFixture) newestFrontier(t *testing.T, scope string) string {
	t.Helper()
	w := f.mountedRequest(t, f.path, scope, nil)
	frontier := w.Header().Get(snajpagentSendFrontierHeader)
	if w.Code != http.StatusOK || !messageDigestPattern.MatchString(frontier) {
		t.Fatalf("no admitted frontier: status=%d", w.Code)
	}
	return frontier
}

func (f *protectedDirectHTTPFixture) directFixture(text string) snajpagentDirectFixture {
	bound := history.Watermark{Sequence: f.initialSeq + 17, End: 4096, SHA256: snajpagentHistoryTestDigest}
	if f.checkpoint.Load() {
		bound = history.Watermark{Sequence: bound.Sequence + 1, End: 4160, SHA256: strings.Repeat("c", 64)}
	}
	claim := snajpagentDeliveryClaim{Recipient: f.audience.handle.Conversation, Owner: f.host.owner}
	intent := snajpagentDirectIntent{Text: text, Frontier: sessionview.DirectWatermark(bound)}
	if f.selected.Load() {
		intent.ProtectedDirectRevision = strings.Repeat("d", 64)
	}
	return snajpagentDirectFixture{deliveryClaimFixture: deliveryClaimFixture{server: f.server, claim: claim}, intent: intent}
}

type resumedDirectPeer struct {
	*snajpagentCompositionPeer
	previous ownerlaunch.Owner
}

func (p resumedDirectPeer) ExchangeWorker(ctx context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	reply, err := p.snajpagentCompositionPeer.ExchangeWorker(ctx, fresh, ready, uid, op, ref)
	if err == nil {
		reply.Receipt.PreviousOwner = p.previous
	}
	return reply, err
}

func TestSnajpagentProtectedDirectHTTPRecoversAcrossResume(t *testing.T) {
	app := os.Getenv("SNAG_TEST_RESUME_APP_STORE_PATH")
	if app == "" {
		t.Skip("set an existing application store path for the exact Resume descriptor")
	}
	originalPeer := newSnajpagentCompositionPeer()
	originalPeer.launchAppStorePath = app
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, originalPeer)
	// Keep the fixture's service definitions. Match its profile and launch
	// to a real store path so the supervisor can validate the predecessor.
	profile := filepath.Join(t.TempDir(), "host-profile")
	if err := os.Symlink(app, profile); err != nil {
		t.Fatal(err)
	}
	profileIdentity, err := readHostProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	f.config.HostProfile, f.config.PackageRoot = profile, app
	f.server.config.HostProfile, f.server.config.PackageRoot = profile, app
	f.server.hostProfile = profileIdentity
	landingKeys := func() (string, string) {
		t.Helper()
		w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		attribute := func(prefix string) string {
			_, tail, found := strings.Cut(w.Body.String(), prefix)
			value, _, end := strings.Cut(tail, `"`)
			if !found || !end || !messageDigestPattern.MatchString(value) {
				t.Fatal("the admitted landing lacks its expected proof")
			}
			return value
		}
		return attribute(`<meta name="protected-conversation-binding" content="`), attribute(`data-protected-direct-key="`)
	}
	scope := f.directLanding(t)
	originalOwner, directKey := landingKeys()
	frontier := f.newestFrontier(t, scope)
	wire := f.directFixture(directHTTPText)
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		if err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	sent := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	if sent.Code != http.StatusAccepted {
		t.Fatalf("seed Send = %d %s", sent.Code, sent.Body)
	}
	awaitInitialInputPeer(t, f.done)

	ctx, custodyScope := t.Context(), f.audience.receipt
	receipt, raw, err := f.server.readSnajpagentCreationReceipt(custodyScope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	controller := snajpagentContinuityController(custodyScope)
	binding, err := controller.Bindings.LoadRetained(custodyScope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: receipt.DeletionHistorySHA256,
		ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw))}
	original, err := OpenSnajpagentReadyLead(ctx, custodyScope, binding,
		func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if scope != custodyScope {
				t.Fatal("replacement read a different receipt scope")
			}
			return admission, ctx.Err()
		})
	if err != nil {
		t.Fatal(err)
	}

	spec := original.Spec
	spec.Descriptor.ReplacesRequestID = spec.Descriptor.RequestID
	spec.Descriptor.RequestID = "9bd4e916-3d4b-46a1-82be-9934eb3c2303"
	spec.PackageRoot = filepath.Join(spec.InstanceDirectory, "requests", spec.Descriptor.RequestID, "package-root")
	worker := &spec.Worker
	worker.PreviousRequestID, worker.ID = worker.ID, "9bd4e916-3d4b-46a1-82be-9934eb3c2304"
	worker.Action, worker.Name, worker.SessionID = supervisor.WorkerResume, "", original.Owner.SessionID
	worker.ManagedResume = supervisor.ManagedResumeProjection{
		Predecessor: supervisor.ManagedResumePredecessor{Host: original.Supervisor, Worker: original.Worker,
			EnvironmentDigest: planDigest("original environment")},
		Owner: original.Owner, ReadySHA256: inputdelivery.Digest(original),
		Cut: fmt.Sprintf("1:2:1:3:1:4:%d:%d:%s:%d:%s", wire.intent.Frontier.Sequence+2,
			wire.intent.Frontier.End+128, planDigest("sealed after delivery"), original.Input.Sequence, original.Input.RequestID),
	}
	peer := resumedDirectPeer{snajpagentCompositionPeer: f.host.snajpagentCompositionPeer, previous: original.Owner}
	peer.owner.InstanceID, peer.owner.PID = strings.Repeat("d", 32), peer.owner.PID+1
	controller.Host, controller.Worker = peer, peer
	controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if ref != f.audience.handle.Conversation.Session || id != receipt.ReceiptID {
			return sessionlaunch.ErrConflict
		}
		return ctx.Err()
	}
	current, err := controller.ResumeManaged(ctx, original,
		sessionlaunch.ManagedResumeSpec{OperationID: planDigest("resume after delivery"), Spec: spec}, func() error { return nil })
	if err != nil || current.Owner != peer.owner || current.Input != original.Input {
		t.Fatalf("replacement custody = %+v, %v", current, err)
	}

	// Reopen the ordinary protected route on the published successor. Only
	// supervisor Inspect is needed to recover the old terminal Send.
	f.server.snajpagentHistory.services.protected.host = peer
	currentScope := f.directLanding(t)
	successorOwner, successorDirectKey := landingKeys()
	if currentScope == scope || f.grant.audience.handle.Generation != current.Owner.InstanceID ||
		successorOwner == originalOwner || successorDirectKey != directKey {
		t.Fatal("the mounted route kept the previous writer grant")
	}
	f.send.Store(false)
	pins, connections := f.pins.Load(), f.connects.Load()
	recovered := f.post(t, currentScope, frontier, directHTTPBody(true), nil, nil)
	wantInputEvent := fmt.Sprintf("event/%d/input_received", wire.intent.Frontier.Sequence+1)
	if got := recovered.Header().Get("X-Workspace-Input-Event"); got != wantInputEvent {
		t.Fatalf("sealed lookup event anchor = %q, want %q", got, wantInputEvent)
	}
	if recovered.Code != http.StatusAccepted || !strings.Contains(recovered.Body.String(), directHTTPBrowserID) ||
		f.pins.Load() != pins || f.connects.Load() != connections {
		t.Fatalf("passive recovery = %d %s, pins %d→%d, connections %d→%d",
			recovered.Code, recovered.Body, pins, f.pins.Load(), connections, f.connects.Load())
	}

	f.send.Store(true)
	f.checkpoint.Store(true)
	freshFrontier := f.newestFrontier(t, currentScope)
	freshWire := f.directFixture("First fresh Send on the successor.")
	const freshID = "22222222-2222-4222-8222-222222222222"
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := freshWire.acceptWebSubmit(w)
		if err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, freshWire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	fresh := f.post(t, currentScope, freshFrontier, directHTTPMessage(freshID, freshWire.intent.Text, false), nil, nil)
	if fresh.Code != http.StatusAccepted || !strings.Contains(fresh.Body.String(), freshID) ||
		f.pins.Load() != pins+1 || f.connects.Load() != connections+1 {
		t.Fatalf("fresh successor Send = %d %s, pins %d→%d, connections %d→%d",
			fresh.Code, fresh.Body, pins, f.pins.Load(), connections, f.connects.Load())
	}
	awaitInitialInputPeer(t, f.done)
}

func TestSnajpagentProtectedSelectedDirectHTTPRecovery(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.selected.Store(true)
	scope := f.directLanding(t)
	if got := f.mountedRequest(t, f.path, scope, nil).Header().Get(snajpagentSendFrontierHeader); got != "" {
		t.Fatalf("selectable owner without its launch binding received a frontier: %q", got)
	}
	f.server.snajpagentHistory.services.protected.selectedDirectBound = true
	frontier := f.newestFrontier(t, scope)
	wire := f.directFixture(directHTTPText)
	var directID string
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		directID = proved.claim.RequestID
		return err
	}
	response := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	if f.done == nil {
		t.Fatalf("guarded Send did not reach its owner: %d %s (pins %d, connects %d, observations %d, checks %d)",
			response.Code, response.Body, f.pins.Load(), f.connects.Load(), f.observations.Load(), f.sendChecks.Load())
	}
	awaitInitialInputPeer(t, f.done)
	if response.Code != http.StatusConflict || directID == "" || f.pins.Load() != 1 || f.connects.Load() != 1 {
		t.Fatalf("guarded Send did not retain its lost result: %d %s", response.Code, response.Body)
	}

	// Passive recovery keeps the original guard by value and does not need a
	// current offer or another journal pin.
	f.selected.Store(false)
	wire.claim.RequestID = directID
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": directID},
			wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	response = f.post(t, scope, frontier, directHTTPBody(true), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if response.Code != http.StatusAccepted || f.pins.Load() != 1 || f.connects.Load() != 2 {
		t.Fatalf("guarded passive recovery = %d %s, pins %d, connections %d",
			response.Code, response.Body, f.pins.Load(), f.connects.Load())
	}
}

func (f snajpagentDirectFixture) acceptWebSubmit(w *initialInputWirePeer) (snajpagentDirectFixture, error) {
	if err := f.bindWire(w); err != nil {
		return f, err
	}
	frame, err := w.read()
	if err != nil {
		return f, err
	}
	id, _ := frame["id"].(string)
	if len(frame) != 2 || frame["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
		return f, fmt.Errorf("unexpected first direct check: %#v", frame)
	}
	f.claim.RequestID = id
	if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
		return f, err
	}
	for i := 0; i < 2; i++ {
		if err := f.lookupMiss(w); err != nil {
			return f, err
		}
	}
	return f, w.expect(f.submit())
}

const directHTTPBrowserID = "11111111-1111-4111-8111-111111111111"
const directHTTPText = "Direct fixture message."

func directHTTPBody(retry bool) string {
	return directHTTPMessage(directHTTPBrowserID, directHTTPText, retry)
}

func directHTTPMessage(id, message string, retry bool) string {
	body, _ := json.Marshal(map[string]any{
		"clientUserMessageId": id, "message": message, "retry": retry,
	})
	return string(body)
}

func TestSnajpagentProtectedDirectHTTPControllerBusy(t *testing.T) {
	for _, grantLost := range []bool{false, true} {
		t.Run(fmt.Sprintf("grant-lost=%t", grantLost), func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.peer = func(w *initialInputWirePeer) error {
				if err := w.expect(initialInputFrame{"type": "reserve"}); err != nil {
					return err
				}
				if grantLost {
					f.send.Store(false)
				}
				if err := w.reply(initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
					return err
				}
				return w.closed()
			}
			f.server.config.SnajpagentNew = &SnajpagentNewServices{
				ManagedSessionV1: true,
				CheckOperator:    func(ctx context.Context) error { return ctx.Err() },
				PairedWriter:     &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
			}
			runtime := f.server.snajpagentHistory
			runtime.services.protected.turns = true
			landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
			f.grant, _ = runtime.observedHistoryGrant(f.audience.receipt)
			if landing.Code != http.StatusOK || f.grant == nil {
				t.Fatalf("controller-busy landing = %d", landing.Code)
			}
			scope := f.grant.scope
			frontier := f.newestFrontier(t, scope)
			reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
			if f.connects.Load() == 0 {
				t.Fatalf("controller-busy attempt did not reach owner: %d %v %s", reply.Code, reply.Header(), reply.Body)
			}
			awaitInitialInputPeer(t, f.done)
			status, code, busy, renewal := http.StatusServiceUnavailable, "message_not_sent", "1", "1"
			if grantLost {
				status, code, busy, renewal = http.StatusConflict, "message_delivery_unknown", "", ""
			}
			wantContacts := int32(2)
			if grantLost {
				wantContacts = 1
			}
			if reply.Code != status || !strings.Contains(reply.Body.String(), code) ||
				reply.Header().Get(snajpagentSendRenewalHeader) != renewal ||
				strings.Contains(reply.Body.String(), `"retryable":true`) != (renewal != "") ||
				reply.Header().Get("X-Workspace-Controller-Busy") != busy || f.connects.Load() != wantContacts {
				t.Fatalf("reservation refusal = %d, %s, %v, connects=%d",
					reply.Code, reply.Body, reply.Header(), f.connects.Load())
			}
			key := f.directFixture(directHTTPText).key()
			key.ExternalID = directHTTPBrowserID
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("busy refusal left a claim: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
			})
			if grantLost {
				return
			}
			current := f.newestFrontier(t, scope)
			if current != frontier {
				t.Fatal("controller-only contention changed the current offer")
			}
			wire := f.directFixture(directHTTPText)
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			reply = f.post(t, scope, current, directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if reply.Code != http.StatusAccepted || !strings.Contains(reply.Body.String(), directHTTPBrowserID) || f.connects.Load() != wantContacts+1 {
				t.Fatalf("Send after controller release = %d %s", reply.Code, reply.Body)
			}
		})
	}
}

func TestSnajpagentRetainedDirectHTTPRechecksReserveRefusal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		pins, peers int32
	}{
		{"released", http.StatusAccepted, 2, 2},
		{"still_reserved", http.StatusServiceUnavailable, 2, 2},
		{"commit_refusal", http.StatusServiceUnavailable, 1, 1},
		{"reserve_reply_lost", http.StatusConflict, 1, 1},
		{"selection_changed", http.StatusServiceUnavailable, 2, 1},
		{"authority_lost", http.StatusConflict, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.server.config.SnajpagentNew = &SnajpagentNewServices{
				RetainedPairedWriter: &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
			}
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			wire := f.directFixture(directHTTPText)
			refused := initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}
			var issuedID string
			f.peer = func(w *initialInputWirePeer) error {
				if tc.name == "released" && f.connects.Load() == 2 {
					proved, err := wire.acceptWebSubmit(w)
					if err != nil {
						return err
					}
					issuedID = proved.claim.RequestID
					if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
						return err
					}
					return w.closed()
				}
				if err := w.expect(initialInputFrame{"type": "reserve"}); err != nil {
					return err
				}
				switch tc.name {
				case "commit_refusal":
					if err := w.reply(initialInputFrame{"type": "reserved", "generation": 3}); err != nil {
						return err
					}
					if err := w.expect(initialInputFrame{"type": "commit", "generation": 3}); err != nil {
						return err
					}
				case "reserve_reply_lost":
					return nil
				case "selection_changed":
					f.checkpoint.Store(true)
				case "authority_lost":
					f.send.Store(false)
				}
				if err := w.reply(refused); err != nil {
					return err
				}
				return w.closed()
			}
			reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
			if f.done != nil {
				awaitInitialInputPeer(t, f.done)
			}
			if reply.Code != tc.status || f.pins.Load() != tc.pins || f.connects.Load() != tc.peers ||
				reply.Header().Get(snajpagentSendRenewalHeader) != "" || strings.Contains(reply.Body.String(), `"retryable":true`) {
				t.Fatalf("retained Send = %d, %s; pins=%d contacts=%d", reply.Code, reply.Body, f.pins.Load(), f.connects.Load())
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				rows := 0
				err := store.ReadDirect(t.Context(), wire.claim.Recipient.Session, func(row inputdelivery.ManagedAttempt) bool {
					rows++
					return row.Key == wire.key() && row.Claim != nil && row.Claim.RequestID == issuedID &&
						row.InputIssued && row.InputProof.State == inputdelivery.ManagedProofAccepted
				})
				wantRows := 0
				if tc.status == http.StatusAccepted {
					wantRows = 1
				}
				if err != nil || rows != wantRows {
					return fmt.Errorf("retained Send rows = %d, want %d: %v", rows, wantRows, err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, wire.key())
			})
		})
	}
}

func TestSnajpagentProtectedDirectHTTPRechecksPassivePin(t *testing.T) {
	for _, mode := range []string{"recovers", "persistent_timeout", "owner_mismatch", "permission_lost"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.server.config.SnajpagentNew = &SnajpagentNewServices{
				ManagedSessionV1: true,
				CheckOperator:    func(ctx context.Context) error { return ctx.Err() },
				PairedWriter:     &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
			}
			runtime := f.server.snajpagentHistory
			runtime.services.protected.turns = true
			var diagnostics bytes.Buffer
			f.server.config.Logger = log.New(&diagnostics, "", 0)
			landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
			f.grant, _ = runtime.observedHistoryGrant(f.audience.receipt)
			if landing.Code != http.StatusOK || f.grant == nil {
				t.Fatalf("recheck landing = %d", landing.Code)
			}
			scope := f.grant.scope
			frontier := f.newestFrontier(t, scope)
			pin := f.native.pin
			var checks int
			f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
				checks++
				if mode == "owner_mismatch" {
					return snajpagentDirectPin{}, sessionview.ErrIdentity
				}
				if checks == 1 || mode == "persistent_timeout" {
					if mode == "permission_lost" {
						f.send.Store(false)
					}
					return snajpagentDirectPin{}, context.DeadlineExceeded
				}
				return pin(ctx, dotdir, executable, owner, group)
			}
			wire := f.directFixture(directHTTPText)
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
			if mode == "recovers" {
				awaitInitialInputPeer(t, f.done)
				if reply.Code != http.StatusAccepted || !strings.Contains(reply.Body.String(), directHTTPBrowserID) ||
					checks != 2 || f.connects.Load() != 1 {
					t.Fatalf("original Send did not settle in one POST: %d, pin checks %d, connections %d", reply.Code, checks, f.connects.Load())
				}
			} else {
				wantStatus, wantChecks, reason := http.StatusServiceUnavailable, 1, "journal_pin"
				if mode == "persistent_timeout" {
					wantChecks = 2
				} else if mode == "permission_lost" {
					wantStatus, wantChecks, reason = http.StatusConflict, 1, "admission_held"
					if checks != 1 {
						t.Fatalf("recheck crossed withdrawn Send grant: pin checks %d", checks)
					}
				}
				if reply.Code != wantStatus || checks != wantChecks || f.connects.Load() != 0 ||
					reply.Header().Get(snajpagentSendRenewalHeader) != "" ||
					!strings.Contains(diagnostics.String(), "reason="+reason) ||
					strings.Contains(diagnostics.String(), directHTTPText) ||
					strings.Contains(diagnostics.String(), directHTTPBrowserID) ||
					strings.Contains(diagnostics.String(), f.audience.receipt.Slug) {
					t.Fatalf("pre-reservation failure was not held: HTTP %d, pin checks %d, connections %d", reply.Code, checks, f.connects.Load())
				}
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				key := wire.key()
				row, err := store.Load(t.Context(), key)
				if mode == "recovers" {
					if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
						return fmt.Errorf("original claim did not retain acceptance: %v", err)
					}
				} else if !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("held proof wrote a Direct row: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
			})
		})
	}
}

func TestSnajpagentProtectedDirectHTTPFreshNoEffect(t *testing.T) {
	for _, mode := range []string{"active before pin", "command", "NUL", "action lost at pin", "read lost at pin", "request canceled at pin"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			message, pins := directHTTPText, int32(1)
			want, code := http.StatusServiceUnavailable, "message_not_sent"
			switch mode {
			case "command":
				message, pins = "\u0085 \t/retry", 0
			case "NUL":
				message, pins = "message\x00tail", 0
			default:
				f.activeAtPin.Store(true)
			}
			if mode == "action lost at pin" || mode == "read lost at pin" || mode == "request canceled at pin" {
				want, code = http.StatusConflict, "message_delivery_unknown"
				pin := f.native.pin
				f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
					switch mode {
					case "action lost at pin":
						f.send.Store(false)
					case "read lost at pin":
						f.pair.Store(false)
					default:
						cancel()
					}
					return pin(ctx, dotdir, executable, owner, group)
				}
			}
			w := f.post(t, scope, frontier, directHTTPMessage(directHTTPBrowserID, message, false), func(r *http.Request) {
				*r = *r.WithContext(ctx)
			}, nil)
			if mode == "request canceled at pin" {
				if w.Body.Len() != 0 || w.deadline.IsZero() || w.deadline.After(time.Now()) ||
					f.pins.Load() != pins || f.connects.Load() != 0 {
					t.Fatalf("canceled direct result was not bounded: status=%d body=%q deadline=%v pins=%d connections=%d",
						w.Code, w.Body.String(), w.deadline, f.pins.Load(), f.connects.Load())
				}
				return
			}
			if w.Code != want || !strings.Contains(w.Body.String(), code) ||
				f.pins.Load() != pins || f.connects.Load() != 0 || (want == http.StatusServiceUnavailable && w.flushes != 1) {
				t.Fatalf("direct result = %d (%s), pins %d, connections %d, flushes %d",
					w.Code, w.Body, f.pins.Load(), f.connects.Load(), w.flushes)
			}
			wire := f.directFixture(message)
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				key := wire.key()
				key.ExternalID = directHTTPBrowserID
				_, err := store.Load(t.Context(), key)
				if !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("fresh refusal left a row: %v", err)
				}
				return nil
			})
			if mode == "read lost at pin" {
				w = f.post(t, scope, frontier, directHTTPMessage(directHTTPBrowserID, message, true), nil, nil)
				if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation is unavailable") {
					t.Fatalf("withdrawn read scope survived the refusal: %d %s", w.Code, w.Body)
				}
				return
			}
			w = f.post(t, scope, frontier, directHTTPMessage(directHTTPBrowserID, message, true), nil, nil)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "message_delivery_unknown") ||
				f.pins.Load() != pins || f.connects.Load() != 0 {
				t.Fatalf("retry miss claimed more than absence: %d %s", w.Code, w.Body)
			}
			if mode != "active before pin" && mode != "command" {
				return
			}
			f.activeAtPin.Store(false)
			const escaped = "//retry"
			wire = f.directFixture(escaped)
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			w = f.post(t, scope, f.newestFrontier(t, scope),
				directHTTPMessage("22222222-2222-4222-8222-222222222222", "\t "+escaped+"\u0085", false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if w.Code != http.StatusAccepted || f.pins.Load() != pins+1 || f.connects.Load() != 1 {
				t.Fatalf("deliberate Send did not keep the double slash: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestSnajpagentProtectedDirectHTTPReceipts(t *testing.T) {
	for _, mode := range []string{"committed", "refused", "lost reply", "pending", "send withdrawn", "read withdrawn", "browser canceled"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.server.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot}}
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			wire := f.directFixture(directHTTPText)
			terminal, sequence, event := sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received"
			want := http.StatusAccepted
			controlCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "refused" {
				want, terminal, sequence, event = http.StatusServiceUnavailable, sessionview.Rejected, 0, "owner is busy"
			} else if mode != "committed" {
				want = http.StatusConflict
				if mode == "pending" {
					terminal, sequence, event = sessionview.Pending, 0, ""
				}
			}
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				wire.claim.RequestID = proved.claim.RequestID
				switch mode {
				case "lost reply":
					return nil
				case "send withdrawn":
					f.send.Store(false)
				case "read withdrawn":
					f.pair.Store(false)
				case "browser canceled":
					cancel()
					return nil
				}
				if err := w.reply(proved.reply(terminal, sequence, event)); err != nil {
					return err
				}
				if mode == "pending" {
					return nil
				}
				return w.closed()
			}
			before := false
			w := f.post(t, scope, frontier, directHTTPBody(false), func(r *http.Request) {
				*r = *r.WithContext(controlCtx)
			}, func() {
				before = true
				if want == http.StatusConflict {
					return
				}
				if _, unlock, err := f.server.acquireTransition(unix.LOCK_EX | unix.LOCK_NB); err == nil {
					unlock()
					t.Error("transition released before the direct result")
				}
				if lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug); err == nil {
					_ = lock.Close()
					t.Error("destination runtime released before the direct result")
				}
				if f.server.snajpagentHistory.publication.TryLock() {
					f.server.snajpagentHistory.publication.Unlock()
					t.Error("grant publication released before the direct result")
				}
			})
			if f.done != nil {
				awaitInitialInputPeer(t, f.done)
			}
			if mode == "browser canceled" {
				if before || w.Body.Len() != 0 || w.deadline.IsZero() || w.deadline.After(time.Now()) ||
					f.pins.Load() != 1 || f.connects.Load() != 1 {
					t.Fatalf("canceled direct result was not bounded: status=%d body=%q deadline=%v pins=%d connections=%d",
						w.Code, w.Body.String(), w.deadline, f.pins.Load(), f.connects.Load())
				}
				return
			}
			if !before || w.Code != want || f.pins.Load() != 1 || f.connects.Load() != 1 {
				t.Fatalf("direct result = %d (%s), pins %d, connections %d", w.Code, w.Body, f.pins.Load(), f.connects.Load())
			}
			if want == http.StatusConflict && (!strings.Contains(w.Body.String(), "message_delivery_unknown") ||
				strings.Contains(w.Body.String(), directHTTPText) || strings.Contains(w.Body.String(), "turnId")) {
				t.Fatalf("withheld result leaked a receipt: %s", w.Body)
			}
			if mode == "refused" && !strings.Contains(w.Body.String(), `"retryable":false`) {
				t.Fatalf("durable native refusal became renewable: %s", w.Body)
			}
			wantInputEvent := ""
			if want == http.StatusAccepted {
				wantInputEvent = fmt.Sprintf("event/%d/input_received", sequence)
			}
			if got := w.Header().Get("X-Workspace-Input-Event"); got != wantInputEvent {
				t.Fatalf("Send event anchor = %q, want %q", got, wantInputEvent)
			}
			if want == http.StatusAccepted && !strings.Contains(w.Body.String(), `"clientUserMessageId":"`+directHTTPBrowserID+`"`) {
				t.Fatalf("accepted result omitted the browser receipt: %s", w.Body)
			}

			freshConnections := int32(1)
			if mode == "committed" {
				f.peer = func(w *initialInputWirePeer) error {
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}, wire.reply(terminal, sequence, event)); err != nil {
						return err
					}
					return w.closed()
				}
				w = f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
				awaitInitialInputPeer(t, f.done)
				if w.Code != http.StatusAccepted || f.pins.Load() != 1 || f.connects.Load() != 2 {
					t.Fatalf("same-key Sender did not recover passively: %d %s", w.Code, w.Body)
				}
				freshConnections++
			}
			f.send.Store(false)
			f.pair.Store(true)
			f.reopenDirect(t)
			newScope := f.directLanding(t)
			if newScope == scope {
				t.Fatal("cold landing reused the browser grant")
			}
			freshBody := strings.Replace(directHTTPBody(false), directHTTPBrowserID, "22222222-2222-4222-8222-222222222222", 1)
			w = f.post(t, newScope, frontier, freshBody, nil, nil)
			if w.Code != http.StatusForbidden || f.pins.Load() != 1 || f.connects.Load() != freshConnections {
				t.Fatalf("action-off fresh Send entered native work: %d %s", w.Code, w.Body)
			}
			oldGrant := f.post(t, scope, frontier, directHTTPBody(true), nil, nil)
			if oldGrant.Code != http.StatusNotFound || !strings.Contains(oldGrant.Body.String(), "conversation_scope_retired") ||
				f.connects.Load() != freshConnections {
				t.Fatalf("cold lookup accepted replaced grant: %d %s", oldGrant.Code, oldGrant.Body)
			}
			f.peer = func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}, wire.reply(terminal, sequence, event)); err != nil {
					return err
				}
				return w.closed()
			}
			bad := f.post(t, newScope, frontier, strings.Replace(directHTTPBody(true), directHTTPText, "changed", 1), nil, nil)
			if bad.Code != http.StatusConflict || f.connects.Load() != freshConnections {
				t.Fatalf("changed body reached native lookup: %d %s", bad.Code, bad.Body)
			}
			bad = f.post(t, newScope, strings.Repeat("a", 64), directHTTPBody(true), nil, nil)
			if bad.Code != http.StatusConflict || f.connects.Load() != freshConnections {
				t.Fatalf("changed selection reached native lookup: %d %s", bad.Code, bad.Body)
			}
			w = f.post(t, newScope, frontier, directHTTPBody(true), nil, nil)
			awaitInitialInputPeer(t, f.done)
			want = http.StatusAccepted
			if terminal == sessionview.Rejected {
				want = http.StatusServiceUnavailable
			} else if terminal == sessionview.Pending {
				want = http.StatusConflict
				if !strings.Contains(w.Body.String(), "message_pending") || !strings.Contains(w.Body.String(), `"delivery":""`) {
					t.Fatalf("passive Pending result lost its typed contract: %s", w.Body)
				}
			}
			wantInputEvent = ""
			if want == http.StatusAccepted {
				wantInputEvent = fmt.Sprintf("event/%d/input_received", sequence)
			}
			if got := w.Header().Get("X-Workspace-Input-Event"); got != wantInputEvent {
				t.Fatalf("Check delivery event anchor = %q, want %q", got, wantInputEvent)
			}
			if w.Code != want || w.flushes != 1 || f.pins.Load() != 1 || f.connects.Load() != freshConnections+1 {
				t.Fatalf("cold lookup = %d (%s), pins %d, connections %d", w.Code, w.Body, f.pins.Load(), f.connects.Load())
			}
		})
	}
}

func TestSnajpagentProtectedDirectHTTPRecoversOriginalSend(t *testing.T) {
	for _, mode := range []string{"lost-dispatch", "lost-pending", "canceled-http", "missing", "wrong-frontier", "still-pending"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			f.server.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
			wire := f.directFixture(directHTTPText)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			issued, settled := make(chan struct{}), make(chan struct{})
			f.peer = func(w *initialInputWirePeer) error {
				select {
				case <-issued:
					defer close(settled)
					reply := wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")
					switch mode {
					case "missing":
						reply = initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}
					case "still-pending":
						reply = wire.reply(sessionview.Pending, 0, "")
					case "wrong-frontier":
						changed := wire
						changed.intent.Frontier.Sequence++
						reply = changed.reply(sessionview.Committed, changed.intent.Frontier.Sequence+1, "input_received")
					}
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}, reply); err != nil {
						return err
					}
					return w.closed()
				default:
				}
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				wire = proved
				close(issued)
				switch mode {
				case "canceled-http":
					cancel()
				case "lost-pending", "still-pending":
					return w.reply(wire.reply(sessionview.Pending, 0, ""))
				}
				return nil
			}
			w := f.post(t, scope, frontier, directHTTPBody(false), func(req *http.Request) {
				*req = *req.WithContext(ctx)
			}, nil)
			awaitInitialInputPeer(t, f.done)
			if f.connects.Load() != 2 || f.pins.Load() != 1 {
				t.Fatalf("expected one dispatch and one passive contact, got %d contacts, %d pins", f.connects.Load(), f.pins.Load())
			}
			<-settled
			if mode == "missing" {
				enableSnajpagentSendLookupRenewal(f, true)
				f.peer = func(w *initialInputWirePeer) error {
					if err := wire.lookupMiss(w); err != nil {
						return err
					}
					return w.closed()
				}
				lookup := f.post(t, scope, frontier, directHTTPBody(true), func(req *http.Request) {
					req.Header.Set(snajpagentSendRenewalHeader, "1")
				}, nil)
				awaitInitialInputPeer(t, f.done)
				if lookup.Code != http.StatusConflict || lookup.Header().Get(snajpagentSendRenewalHeader) != "" ||
					!strings.Contains(lookup.Body.String(), "message_delivery_unknown") || f.pins.Load() != 1 || f.connects.Load() != 3 {
					t.Fatalf("issued attempt with a native miss renewed Send: %d %s", lookup.Code, lookup.Body)
				}
			}
			wantProof := inputdelivery.ManagedProofAccepted
			switch mode {
			case "canceled-http":
				if w.Body.Len() != 0 {
					t.Fatalf("canceled request received a response: %s", w.Body)
				}
			case "missing", "wrong-frontier", "still-pending":
				wantProof = ""
				if mode == "still-pending" {
					wantProof = inputdelivery.ManagedProofPending
				}
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "message_delivery_unknown") {
					t.Fatalf("unproved Direct was reported as settled: %d %s", w.Code, w.Body)
				}
			default:
				var receipt backend.SendReceipt
				if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.ClientUserMessageID != directHTTPBrowserID {
					t.Fatalf("original Direct was not confirmed: %d %s", w.Code, w.Body)
				}
			}
			ref := f.audience.handle.Conversation
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect,
					Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: directHTTPBrowserID})
				if err != nil || row.Claim == nil || *row.Claim != (inputdelivery.ManagedClaim{SessionID: wire.claim.Owner.SessionID,
					InstanceID: wire.claim.Owner.InstanceID, RequestID: wire.claim.RequestID}) || !row.InputIssued || row.InputProof.State != wantProof ||
					wantProof == inputdelivery.ManagedProofAccepted && (row.InputProof.Sequence != wire.intent.Frontier.Sequence+1 || row.InputProof.Event != "input_received") {
					t.Fatalf("unexpected saved Direct proof: %+v, %v", row.InputProof, err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentProtectedDirectHTTPAdmittedLifetime(t *testing.T) {
	for _, mode := range []string{
		"before admission", "between commits", "after issued commit", "after frame with Stop",
		"deadline", "shutdown", "grant withdrawn", "Send withdrawn", "retained writer",
	} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			enableSnajpagentSendLookupRenewal(f, mode == "between commits")
			if mode == "retained writer" {
				installed := f.server.config.SnajpagentNew
				installed.RetainedPairedWriter = installed.PairedWriter
			}
			if mode == "after frame with Stop" {
				// This case observes the original exchange alone. The receipt
				// fallback is covered separately by RecoversOriginalSend.
				f.server.config.SnajpagentNew.CheckOperator = nil
			}
			wire := f.directFixture(directHTTPText)
			key := wire.key()
			key.ExternalID = directHTTPBrowserID

			services := f.server.snajpagentHistory.services.protected
			var deadline time.Time
			parent := t.Context()
			if mode == "deadline" {
				var expire context.CancelFunc
				deadline = time.Now().Add(2 * time.Second)
				parent, expire = context.WithDeadline(parent, deadline)
				defer expire()
			}
			browser, disconnect := context.WithCancel(parent)
			defer disconnect()
			if mode == "before admission" {
				checkPair := services.checkPair
				services.checkPair = func(ctx context.Context) error {
					disconnect()
					return checkPair(ctx)
				}
			}

			wantFrame := mode == "between commits" || mode == "after issued commit" || mode == "after frame with Stop"
			var observeAt int
			switch mode {
			case "between commits", "retained writer":
				observeAt = 2
			case "after issued commit", "deadline", "shutdown", "grant withdrawn", "Send withdrawn":
				observeAt = 3
			}
			var observed bool
			if observeAt != 0 {
				pin := f.native.pin
				f.native.pin = func(ctx context.Context, dir, exe string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
					pinned, err := pin(ctx, dir, exe, owner, group)
					if err != nil {
						return pinned, err
					}
					observe, calls := pinned.observe, 0
					pinned.observe = func(ctx context.Context) (sessionview.State, error) {
						calls++
						if calls == observeAt {
							f.withStore(t, func(store *inputdelivery.ManagedStore) error {
								row, err := store.Load(t.Context(), key)
								if err != nil || row.Claim == nil || row.InputIssued != (observeAt == 3) || row.InputProof.State != "" {
									return fmt.Errorf("wrong durable boundary for disconnect: issued=%t, proof=%q, store error=%v", row.InputIssued, row.InputProof.State, err)
								}
								return nil
							})
							observed = true
							disconnect()
							switch mode {
							case "deadline":
								if got, _ := ctx.Deadline(); !got.Equal(deadline) {
									t.Fatalf("admitted deadline = %v, want the caller's %v", got, deadline)
								}
								<-parent.Done()
								<-ctx.Done()
								if ctx.Err() != context.DeadlineExceeded {
									t.Fatalf("admitted Send ended before the deadline: %v", ctx.Err())
								}
							case "shutdown":
								go f.server.Close()
								<-f.server.operationContext.Done()
							case "grant withdrawn":
								f.server.snajpagentHistory.retireHistoryGrant(f.grant)
							case "Send withdrawn":
								f.send.Store(false)
							}
						}
						return observe(ctx)
					}
					return pinned, nil
				}
			}
			var stopChecks atomic.Int32
			if mode == "after frame with Stop" {
				services.admitStop = func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error {
					stopChecks.Add(1)
					return sessionlaunch.ErrHeld
				}
			}
			var submitted bool
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				wire = proved
				if !wantFrame && errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return fmt.Errorf("original Direct did not reach submit: %w", err)
				}
				submitted = true
				if !wantFrame {
					return errors.New("interrupted Send issued a frame")
				}
				if mode == "after frame with Stop" {
					disconnect()
					// The disconnected POST is still holding destination exclusion
					// while waiting for this original native reply.
					reply := f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/interrupt", scope, func(req *http.Request) {
						req.Method = http.MethodPost
						req.Body, req.ContentLength = io.NopCloser(strings.NewReader("{}")), 2
						req.Header.Set("Origin", f.config.BaseURL)
						req.Header.Set(snajpagentStopFrontierHeader, strings.Repeat("a", 32))
					})
					if reply.Code != http.StatusNotFound || stopChecks.Load() != 0 {
						return fmt.Errorf("Stop crossed the admitted Send: HTTP %d, Stop checks %d", reply.Code, stopChecks.Load())
					}
				}
				if err := w.reply(proved.reply(sessionview.Committed, proved.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			w := f.post(t, scope, frontier, directHTTPBody(false), func(r *http.Request) {
				*r = *r.WithContext(browser)
			}, nil)
			if f.done != nil {
				awaitInitialInputPeer(t, f.done)
			}
			if browser.Err() == nil || w.Body.Len() != 0 || w.flushes != 0 || w.Header().Get(snajpagentInputEventHeader) != "" {
				t.Fatal("canceled transport published an HTTP result")
			}
			if mode == "before admission" {
				if f.pins.Load() != 0 || f.connects.Load() != 0 {
					t.Fatal("disconnect before admission reached the native worker")
				}
			} else if f.pins.Load() != 1 || f.connects.Load() != 1 || (observeAt != 0 && !observed) || submitted != wantFrame {
				t.Fatalf("admitted Send: pins %d, connections %d, reached durable boundary %t, submitted %t",
					f.pins.Load(), f.connects.Load(), observed, submitted)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), key)
				if mode == "before admission" && errors.Is(err, inputdelivery.ErrNotFound) {
					return nil
				}
				wantProof := inputdelivery.ManagedProofState("")
				if wantFrame {
					wantProof = inputdelivery.ManagedProofAccepted
				}
				if mode == "before admission" || err != nil || row.Claim == nil || row.Claim.RequestID != wire.claim.RequestID ||
					row.InputIssued != (mode != "retained writer") || row.InputProof.State != wantProof ||
					wantFrame && (row.InputProof.Sequence != wire.intent.Frontier.Sequence+1 || row.InputProof.Event != "input_received") {
					return fmt.Errorf("unexpected durable Send result: issued=%t, proof=%q, store error=%v", row.InputIssued, row.InputProof.State, err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentProtectedDirectHTTPDestinationWait(t *testing.T) {
	for _, mode := range []string{"slow custody", "contended destination", "released transition", "released runtime", "released Team", "caller deadline", "canceled custody"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			budget := snajpagentSnapshotTimeout + time.Second
			if mode == "caller deadline" {
				budget = 350 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			wire := f.directFixture(directHTTPText)
			ref := wire.claim.Recipient
			var releaseLock func()
			switch mode {
			case "released transition":
				_, unlock, err := f.server.acquireTransitionContext(ctx, unix.LOCK_EX)
				if err != nil {
					t.Fatal(err)
				}
				releaseLock = sync.OnceFunc(unlock)
			case "released runtime":
				lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, ref.Session.Slug)
				if err != nil {
					t.Fatal(err)
				}
				releaseLock = sync.OnceFunc(func() { _ = lock.Close() })
			case "released Team":
				targets, err := teamruntime.NewStore(f.config.UserStateRoot, ref.Session.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := targets.LockOperation(ctx, ref.Session.Slug)
				if err != nil {
					t.Fatal(err)
				}
				releaseLock = sync.OnceFunc(unlock)
			}
			if mode == "contended destination" || mode == "caller deadline" {
				targets, err := teamruntime.NewStore(f.config.UserStateRoot, ref.Session.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := targets.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			}

			services := f.server.snajpagentHistory.services.protected
			checkPair := services.checkPair
			checked := false
			services.checkPair = func(checkCtx context.Context) error {
				if err := checkPair(checkCtx); err != nil || checked {
					return err
				}
				checked = true
				lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, ref.Session.Slug)
				if err == nil {
					_ = lock.Close()
					t.Error("custody check ran outside runtime SH")
				} else if !errors.Is(err, unix.EWOULDBLOCK) {
					t.Errorf("could not check runtime lock custody: %v", err)
				}
				switch mode {
				case "slow custody":
					// Outlast the transition/runtime lock wait while the request is live.
					timer := time.NewTimer(250 * time.Millisecond)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-checkCtx.Done():
					}
				case "canceled custody":
					cancel()
				}
				return checkCtx.Err()
			}
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			// Release the held lock after the old 200 ms budget.
			if releaseLock != nil {
				defer releaseLock()
				timer := time.AfterFunc(350*time.Millisecond, releaseLock)
				defer timer.Stop()
			}
			reply := f.post(t, scope, frontier, directHTTPBody(false), func(r *http.Request) {
				*r = *r.WithContext(ctx)
			}, nil)
			if f.done != nil {
				awaitInitialInputPeer(t, f.done)
			}
			if !checked {
				t.Fatal("Send never reached the custody check")
			}
			if mode == "slow custody" || releaseLock != nil {
				if reply.Code != http.StatusAccepted || reply.flushes != 1 ||
					!strings.Contains(reply.Body.String(), directHTTPBrowserID) || f.pins.Load() != 1 || f.connects.Load() != 1 {
					t.Fatalf("Send after slow custody = %d, flushes %d, pins %d, connections %d",
						reply.Code, reply.flushes, f.pins.Load(), f.connects.Load())
				}
				return
			}
			if mode == "contended destination" && (reply.Code != http.StatusNotFound || ctx.Err() != nil) ||
				mode == "caller deadline" && (!errors.Is(ctx.Err(), context.DeadlineExceeded) || reply.flushes != 0 || reply.Body.Len() != 0) ||
				mode == "canceled custody" && (reply.flushes != 0 || reply.Body.Len() != 0) ||
				f.pins.Load() != 0 || f.connects.Load() != 0 || reply.Header().Get(snajpagentSendRenewalHeader) != "" {
				t.Fatalf("refused Send = %d, flushes %d, pins %d, connections %d, context %v",
					reply.Code, reply.flushes, f.pins.Load(), f.connects.Load(), ctx.Err())
			}
			key := wire.key()
			key.ExternalID = directHTTPBrowserID
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("refused Send left a claim: %v", err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentProtectedDirectHTTPRefusesBeforeEffect(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, false)
	scope := f.directLanding(t)
	frontier := f.newestFrontier(t, scope)
	w := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	_, provisionErr := os.Stat(inputdelivery.ManagedProvisionPath(f.config.UserStateRoot, f.config.Workspace))
	if w.Code != http.StatusConflict || !errors.Is(provisionErr, os.ErrNotExist) || f.pins.Load() != 0 || f.connects.Load() != 0 {
		t.Fatalf("unprovisioned Send affected the store or worker: %d %s, %v", w.Code, w.Body, provisionErr)
	}
	if err := provisionSnajpagentDirectFixture(t.Context(), f.server); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		edit       func(*http.Request)
	}{
		{"wrong host", directHTTPBody(false), func(r *http.Request) { r.Host = "workspace-alias.example.test" }},
		{"origin alias", directHTTPBody(false), func(r *http.Request) { r.Header.Set("Origin", "https://workspace-alias.example.test") }},
		{"duplicate origin", directHTTPBody(false), func(r *http.Request) { r.Header.Add("Origin", f.config.BaseURL) }},
		{"scope absent", directHTTPBody(false), func(r *http.Request) { r.Header.Del(snajpagentConversationScopeHeader) }},
		{"extra query", directHTTPBody(false), func(r *http.Request) { r.URL.RawQuery = "member=lead" }},
		{"duplicate frontier", directHTTPBody(false), func(r *http.Request) { r.Header.Add(snajpagentSendFrontierHeader, frontier) }},
		{"oversized body", strings.Repeat("x", session.MaxJSONRequestBodyBytes+1), nil},
		{"attachment", strings.TrimSuffix(directHTTPBody(false), "}") + `,"attachmentIds":["a"]}`, nil},
		{"retry delivery", strings.TrimSuffix(directHTTPBody(true), "}") + `,"delivery":"steer"}`, nil},
		{"retry miss", directHTTPBody(true), nil},
		{"invalid JSON", directHTTPBody(false) + "null", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.post(t, scope, frontier, tc.body, tc.edit, nil)
			if w.Code < 400 || f.pins.Load() != 0 || f.connects.Load() != 0 {
				t.Fatalf("unadmitted submit: %d %s", w.Code, w.Body)
			}
		})
	}

	f.checkpoint.Store(true)
	w = f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "message_not_sent") ||
		f.pins.Load() != 1 || f.connects.Load() != 0 {
		t.Fatalf("stale displayed frontier: %d %s", w.Code, w.Body)
	}

	frontier = f.newestFrontier(t, scope)
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "reserve"},
			initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
			return err
		}
		return w.closed()
	}
	w = f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "message_not_sent") {
		t.Fatalf("controller contention: %d %s", w.Code, w.Body)
	}
	wire := f.directFixture(directHTTPText)
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		_, err := store.Load(t.Context(), wire.key())
		if !errors.Is(err, inputdelivery.ErrNotFound) {
			return fmt.Errorf("refused work left a row: %v", err)
		}
		return nil
	})
}

func enableSnajpagentSendLookupRenewal(f *protectedDirectHTTPFixture, previous bool) {
	installed := f.server.config.SnajpagentNew
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	pair := &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot, Check: installed.CheckOperator}
	if previous {
		installed.PreviousPrimaryWriter = pair
	} else {
		installed.PairedWriter = pair
	}
	f.server.snajpagentHistory.services.protected.turns = true
}

func TestSnajpagentProtectedSendHTTPLookupRenewal(t *testing.T) {
	for _, delivery := range []string{"", "steer"} {
		name := "Direct"
		if delivery != "" {
			name = "Steer"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				mark      []string
				row       inputdelivery.ManagedKind
				missing   bool
				withdraw  bool
				publish   bool
				otherMode bool
				ordinary  bool
				previous  bool
				renew     bool
			}{
				{name: "H", mark: []string{"1"}, renew: true},
				{name: "D previous primary", mark: []string{"1"}, previous: true, renew: true},
				{name: "old client"},
				{name: "duplicated marker", mark: []string{"1", "1"}},
				{name: "wrong marker", mark: []string{"0"}},
				{name: "unissued Direct row", mark: []string{"1"}, row: inputdelivery.ManagedDirect},
				{name: "unissued Composer row", mark: []string{"1"}, row: inputdelivery.ManagedComposer},
				{name: "missing store", mark: []string{"1"}, missing: true},
				{name: "no write authority", mark: []string{"1"}, withdraw: true},
				{name: "authority lost before publication", mark: []string{"1"}, publish: true},
				{name: "explicit Queue", mark: []string{"1"}, otherMode: true},
				{name: "ordinary", mark: []string{"1"}, ordinary: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := newProtectedDirectHTTPFixture(t, true)
					f.reopenPaired(t, GatewayTurnsWrite)
					enableSnajpagentSendLookupRenewal(f, tc.previous)
					landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
					f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
					if landing.Code != http.StatusOK || f.grant == nil {
						t.Fatalf("protected landing unavailable: %d", landing.Code)
					}
					f.send.Store(!tc.withdraw)
					checks := 0
					if tc.publish {
						services := f.server.snajpagentHistory.services.protected
						admit := services.admitSend
						services.admitSend = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
							checks++
							if checks == 2 {
								f.send.Store(false)
							}
							return admit(ctx, scope, lead, selection)
						}
					}
					if tc.missing {
						config := f.server.config
						if err := os.Remove(inputdelivery.ManagedProvisionPath(config.UserStateRoot, config.Workspace)); err != nil {
							t.Fatal(err)
						}
					}
					if tc.row != "" {
						claim := f.directFixture(directHTTPText).claim
						claim.RequestID = strings.Repeat("a", 32)
						row := managedLeadReservation(claim)
						row.Key.Kind, row.Intent.Mode = tc.row, tc.row
						if tc.row == inputdelivery.ManagedComposer {
							row.Intent.ComposerAction = inputdelivery.ComposerSteer
							row.Intent.TurnID = strings.Repeat("b", 32)
						}
						f.withStore(t, func(store *inputdelivery.ManagedStore) error {
							if won, err := store.CAS(t.Context(), nil, row, managedLeadAdmission(claim, row)); err != nil || !won {
								return fmt.Errorf("seed delivery row: won=%t, %w", won, err)
							}
							return nil
						})
					}
					mode := delivery
					if tc.otherMode {
						mode = "followUp"
					}
					if tc.ordinary {
						mode = ""
					}
					body, err := json.Marshal(map[string]any{
						"clientUserMessageId": directHTTPBrowserID, "message": directHTTPText, "retry": true, "delivery": mode,
					})
					if err != nil {
						t.Fatal(err)
					}
					if tc.ordinary {
						body = []byte(directHTTPBody(true))
					}
					w := f.post(t, f.grant.scope, strings.Repeat("f", 64), string(body), func(req *http.Request) {
						for _, value := range tc.mark {
							req.Header.Add(snajpagentSendRenewalHeader, value)
						}
						if tc.ordinary {
							req.Header.Set(snajpagentOrdinarySendHeader, "1")
						}
					}, nil)
					mark := w.Result().Header.Values(snajpagentSendRenewalHeader)
					if f.connects.Load() != 0 || f.pins.Load() != 0 {
						t.Fatal("a ledger-only lookup contacted the writer")
					}
					if tc.publish {
						if checks != 2 || w.Body.Len() != 0 || w.flushes != 0 || w.Code != http.StatusOK {
							t.Fatalf("withdrawn renewal was published: %d, %d checks, %s", w.Code, checks, w.Body)
						}
						return
					}
					if tc.renew {
						if w.Code != http.StatusServiceUnavailable || !reflect.DeepEqual(mark, []string{"1"}) ||
							!strings.Contains(w.Body.String(), `"code":"message_not_sent"`) ||
							!strings.Contains(w.Body.String(), `"notSent":true`) || !strings.Contains(w.Body.String(), `"retryable":true`) ||
							strings.Contains(w.Body.String(), `"pending":true`) || w.flushes != 1 {
							t.Fatalf("lookup renewal = %d, %v, %s", w.Code, mark, w.Body)
						}
					} else if w.Code != http.StatusConflict || len(mark) != 0 ||
						!strings.Contains(w.Body.String(), `"code":"message_delivery_unknown"`) {
						t.Fatalf("unproved lookup renewed Send: %d, %v, %s", w.Code, mark, w.Body)
					}
				})
			}
		})
	}
}

func TestSnajpagentProtectedDirectHTTPResumesUnissued(t *testing.T) {
	testSnajpagentProtectedDirectHTTPResumes(t, false, false)
}

func TestSnajpagentProtectedDirectHTTPReadmitsIssuedEmptyH(t *testing.T) {
	testSnajpagentProtectedDirectHTTPResumes(t, true, false)
}

func TestSnajpagentProtectedDirectHTTPNewSendWithUnadmittedHClaim(t *testing.T) {
	testSnajpagentProtectedDirectHTTPResumes(t, true, true)
}

func testSnajpagentProtectedDirectHTTPResumes(t *testing.T, issued, independent bool) {
	t.Helper()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	enableSnajpagentSendLookupRenewal(f, true)
	writer := f.server.config.SnajpagentNew.PreviousPrimaryWriter
	writer.AllowsDirectReadmission = issued
	var statusReads atomic.Int32
	var attached bool
	var statusErr error
	f.native.readAttached = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (bool, error) {
		if owner != f.host.owner || executable != filepath.Join(f.config.PackageRoot, "bin", "snajpagent") ||
			filepath.Base(dotdir) != "dotdir" || !strings.HasPrefix(group, "/system.slice/workspace-snajpagent-session@") {
			return false, errors.New("wrong owner in recovery status")
		}
		statusReads.Add(1)
		return attached, statusErr
	}
	land := func() string {
		t.Helper()
		w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
		if w.Code != http.StatusOK || f.grant == nil {
			t.Fatalf("protected landing unavailable: %d", w.Code)
		}
		return f.grant.scope
	}
	scope := land()
	savedOffer := f.newestFrontier(t, scope)
	wire := f.directFixture(directHTTPText)
	pin := f.native.pin
	f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
		proof, err := pin(ctx, dotdir, executable, owner, group)
		if err != nil {
			return proof, err
		}
		observe := proof.observe
		checks := 0
		proof.observe = func(ctx context.Context) (sessionview.State, error) {
			checks++
			if checks == 2 && !issued || checks == 3 && issued {
				return sessionview.State{}, sessionlaunch.ErrHeld
			}
			return observe(ctx)
		}
		return proof, nil
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := wire.bindWire(w); err != nil {
			return err
		}
		frame, err := w.read()
		if err != nil {
			return err
		}
		id, _ := frame["id"].(string)
		if len(frame) != 2 || frame["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
			return fmt.Errorf("unexpected pre-issue frame: %v", frame["type"])
		}
		if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
			return err
		}
		if issued {
			wire.claim.RequestID = id
			if err := wire.lookupMiss(w); err != nil {
				return err
			}
		}
		return w.closed()
	}
	first := f.post(t, scope, savedOffer, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if first.Code != http.StatusConflict || !strings.Contains(first.Body.String(), "message_delivery_unknown") {
		t.Fatalf("interrupted original did not hold: %d", first.Code)
	}
	var saved inputdelivery.ManagedAttempt
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Load(t.Context(), wire.key())
		if err != nil || row.Claim == nil || row.InputIssued != issued || row.Retired || row.Intent.Selection != savedOffer ||
			row.InputProof.State != "" {
			return fmt.Errorf("original did not retain the interrupted claim: %v", err)
		}
		saved = row
		return nil
	})
	f.native.pin = pin
	f.server.snajpagentHistory.retireHistoryGrant(f.grant)
	newScope := land()
	newOffer := f.newestFrontier(t, newScope)
	if newScope == scope || newOffer == savedOffer {
		t.Fatal("regain did not produce an independent scope and offer")
	}

	wire.claim.RequestID = saved.Claim.RequestID
	if issued {
		f.checkPublicDirectOffer(t, wire, wire.intent.Frontier, &statusReads, true)
		statusReads.Store(0)
	}
	if independent {
		const freshID = "7e3ed09b-9e48-4936-b063-9bb4ed3af9fd"
		eventSequence := wire.intent.Frontier.Sequence + 1
		f.peer = func(w *initialInputWirePeer) error {
			// A separate click uses the same wire text but a different logical
			// request. Its native ID must differ from the unresolved one.
			proved, err := wire.acceptWebSubmit(w)
			if err != nil {
				return err
			}
			if proved.claim.RequestID == wire.claim.RequestID {
				return errors.New("independent Send reused the old native ID")
			}
			if err := w.reply(proved.reply(sessionview.Committed, eventSequence, "input_received")); err != nil {
				return err
			}
			return w.closed()
		}
		got := f.post(t, newScope, newOffer, directHTTPMessage(freshID, directHTTPText, false), nil, nil)
		awaitInitialInputPeer(t, f.done)
		if got.Code != http.StatusAccepted || !strings.Contains(got.Body.String(), freshID) ||
			got.Header().Get(snajpagentInputEventHeader) != fmt.Sprintf("event/%d/input_received", eventSequence) {
			t.Fatalf("independent Direct did not issue: %d", got.Code)
		}
		f.checkpoint.Store(true)
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			current, err := store.Claimed(t.Context(), *saved.Claim)
			if err != nil || !reflect.DeepEqual(current, saved) {
				return fmt.Errorf("History or later Send changed the original row: %v", err)
			}
			return nil
		})
		f.checkPublicDirectOffer(t, wire, f.directFixture(directHTTPText).intent.Frontier, &statusReads, false)
		return
	}

	mark := func(req *http.Request) { req.Header.Set(snajpagentSendRenewalHeader, "1") }
	connections, pins := f.connects.Load(), f.pins.Load()
	passive := func(w *initialInputWirePeer) error {
		if err := wire.lookupMiss(w); err != nil {
			return err
		}
		return w.closed()
	}
	for _, tc := range []struct {
		name, offer, body string
		marker            bool
	}{
		{name: "unmarked", offer: savedOffer, body: directHTTPBody(true)},
		{name: "changed selector", offer: newOffer, body: directHTTPBody(true), marker: true},
		{name: "changed text", offer: savedOffer, body: directHTTPMessage(directHTTPBrowserID, "Other fixture text.", true), marker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var setMarker func(*http.Request)
			if tc.marker {
				setMarker = mark
			}
			if issued && tc.body == directHTTPBody(true) && tc.offer == savedOffer {
				f.peer = passive
			}
			got := f.post(t, newScope, tc.offer, tc.body, setMarker, nil)
			if f.connects.Load() != connections {
				awaitInitialInputPeer(t, f.done)
				connections = f.connects.Load()
			}
			if got.Code != http.StatusConflict || got.Header().Get(snajpagentSendRenewalHeader) != "" {
				t.Fatalf("unproved retry escaped hold: %d", got.Code)
			}
		})
	}
	if statusReads.Load() != 0 {
		t.Fatal("ineligible lookup sampled STATUS")
	}
	if issued {
		for _, name := range []string{"different writer", "attached", "status timeout", "detached"} {
			t.Run(name, func(t *testing.T) {
				writer.AllowsDirectReadmission = name != "different writer"
				attached = name == "attached"
				statusErr = nil
				if name == "status timeout" {
					statusErr = context.DeadlineExceeded
				}
				prior := statusReads.Load()
				f.peer = func(w *initialInputWirePeer) error {
					if err := w.expect(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}); err != nil {
						return err
					}
					want := prior + 1
					if name == "different writer" {
						want = prior
					}
					if statusReads.Load() != want {
						return errors.New("receipt requested before required STATUS sample")
					}
					if err := w.reply(initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}); err != nil {
						return err
					}
					return w.closed()
				}
				got := f.post(t, newScope, savedOffer, directHTTPBody(true), mark, nil)
				awaitInitialInputPeer(t, f.done)
				if name == "detached" {
					if got.Code != http.StatusServiceUnavailable || got.Header().Get(snajpagentSendRenewalHeader) != "direct" ||
						!strings.Contains(got.Body.String(), "message_not_sent") || !strings.Contains(got.Body.String(), `"retryable":true`) {
						t.Fatalf("H detached lookup did not prove renewal: %d", got.Code)
					}
				} else if got.Code != http.StatusConflict || got.Header().Get(snajpagentSendRenewalHeader) != "" {
					t.Fatalf("H lookup without ordered proof escaped hold: %d", got.Code)
				}
			})
		}
		connections = f.connects.Load()
	}
	if !issued {
		// The lookup keeps this key pinned to Direct even while the lead
		// is active. It cannot acquire a controller or a journal pin.
		f.activeAtPin.Store(true)
		lookup := f.post(t, newScope, savedOffer, directHTTPBody(true), mark, nil)
		if lookup.Code != http.StatusServiceUnavailable || lookup.Header().Get(snajpagentSendRenewalHeader) != "direct" ||
			!strings.Contains(lookup.Body.String(), "message_not_sent") || !strings.Contains(lookup.Body.String(), `"retryable":true`) ||
			f.connects.Load() != connections {
			t.Fatalf("lookup did not return a passive renewal: %d", lookup.Code)
		}
		f.activeAtPin.Store(false)
	}
	if f.pins.Load() != pins {
		t.Fatal("passive recovery acquired a journal pin for dispatch")
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Load(t.Context(), wire.key())
		if err != nil || !reflect.DeepEqual(row, saved) {
			return fmt.Errorf("lookup changed the durable claim: %v", err)
		}
		return nil
	})

	const nextGeneration = directFixtureGeneration + 1
	bind := func(w *initialInputWirePeer, generation uint64) error {
		if err := w.exchange(initialInputFrame{"type": "reserve"},
			initialInputFrame{"type": "reserved", "generation": generation}); err != nil {
			return err
		}
		return w.exchange(initialInputFrame{"type": "commit", "generation": generation},
			initialInputFrame{"type": "bound", "generation": generation, "unrouted_drafts": true})
	}
	if issued {
		t.Run("same controller generation", func(t *testing.T) {
			f.peer = func(w *initialInputWirePeer) error {
				if err := bind(w, directFixtureGeneration); err != nil {
					return err
				}
				return w.closed()
			}
			got := f.post(t, newScope, newOffer, directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if got.Code != http.StatusConflict {
				t.Fatalf("fresh POST used old generation: %d", got.Code)
			}
		})
		t.Run("old input admitted", func(t *testing.T) {
			f.peer = func(w *initialInputWirePeer) error {
				if err := bind(w, nextGeneration); err != nil {
					return err
				}
				pending := wire.reply(sessionview.Pending, 0, "")
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}, pending); err != nil {
					return err
				}
				return w.closed()
			}
			got := f.post(t, newScope, newOffer, directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if got.Code != http.StatusConflict {
				t.Fatalf("fresh POST readmitted a scoped old receipt: %d", got.Code)
			}
		})
	}
	var inputs atomic.Int32
	f.peer = func(w *initialInputWirePeer) error {
		if err := bind(w, nextGeneration); err != nil {
			return err
		}
		if issued {
			if err := wire.lookupMiss(w); err != nil {
				return err
			}
		}
		for range 2 {
			if err := wire.lookupMiss(w); err != nil {
				return err
			}
		}
		frame := wire.submit()
		frame["generation"] = nextGeneration
		if err := w.expect(frame); err != nil {
			return err
		}
		inputs.Add(1)
		reply := wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")
		reply["expected"].(initialInputFrame)["generation"] = nextGeneration
		if err := w.reply(reply); err != nil {
			return err
		}
		return w.closed()
	}
	resumed := f.post(t, newScope, newOffer, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if resumed.Code != http.StatusAccepted || !strings.Contains(resumed.Body.String(), directHTTPBrowserID) ||
		resumed.Header().Get(snajpagentInputEventHeader) != fmt.Sprintf("event/%d/input_received", wire.intent.Frontier.Sequence+1) || inputs.Load() != 1 {
		t.Fatalf("original Direct did not issue once: %d, inputs=%d", resumed.Code, inputs.Load())
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Claimed(t.Context(), *saved.Claim)
		if err != nil || !row.InputIssued || row.Key != saved.Key || row.Intent.Selection != newOffer ||
			row.Intent.ControllerGeneration != nextGeneration || row.Intent.Wire != saved.Intent.Wire ||
			row.InputProof.State != inputdelivery.ManagedProofAccepted {
			return fmt.Errorf("resumed claim did not retain exact accepted input: %v", err)
		}
		return nil
	})

	f.peer = func(w *initialInputWirePeer) error {
		reply := wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")
		reply["expected"].(initialInputFrame)["generation"] = nextGeneration
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}, reply); err != nil {
			return err
		}
		return w.closed()
	}
	duplicate := f.post(t, newScope, newOffer, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if duplicate.Code != http.StatusAccepted || inputs.Load() != 1 {
		t.Fatalf("issued duplicate did not stay receipt-only: %d, inputs=%d", duplicate.Code, inputs.Load())
	}
}

// Exercise the public inventory and the production offer checks against the
// same HTTP fixture's durable row and attested synthetic native owner.
func (f *protectedDirectHTTPFixture) checkPublicDirectOffer(t *testing.T, wire snajpagentDirectFixture,
	bound sessionview.DirectWatermark, statusReads *atomic.Int32, controls bool,
) {
	t.Helper()
	ctx := t.Context()
	lead, err := f.server.openProtectedHistoryLead(ctx, f.grant.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	store, err := f.server.openSnajpagentDisplayStore(ctx, f.grant)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	recovery := snajpagentPublicInputRecovery{connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		client, peer, _, err := f.server.connectSnajpagentProtectedOwner(ctx, lead.custody)
		return client, peer, err
	}}
	f.peer = func(w *initialInputWirePeer) error {
		if err := wire.lookupMiss(w); err != nil {
			return err
		}
		return w.closed()
	}
	pinned := snajpagentPinnedHistory{bound: history.Watermark(bound)}
	inputs, _, err := readSnajpagentPublicInputs(ctx, lead, pinned.bound, store, &recovery)
	awaitInitialInputPeer(t, f.done)
	if err != nil || len(recovery.proofs) != 1 || (len(inputs) == 0) != (bound == wire.intent.Frontier) {
		t.Fatalf("unexpected public inventory: inputs=%d, recovered=%d, %v", len(inputs), len(recovery.proofs), err)
	}
	display := snajpagentOpenedPublicHistory{}
	f.server.bindSnajpagentPublicInputChecks(&display, f.grant, lead, pinned, store, recovery.proofs)
	if display.checkInputs == nil || display.checkInputs(ctx) != nil || display.checkSend(ctx) == nil {
		t.Fatal("bare display observation did not retain the History check and Send veto")
	}
	if controls {
		// If another operation holds the destination, the optional proof
		// must be skipped while History remains publishable.
		held, err := lead.lockDeliveryDestination(ctx, f.server, lead.audience.handle.Conversation)
		if err != nil {
			t.Fatal(err)
		}
		f.peer = (*initialInputWirePeer).closed
		prior, statuses := f.connects.Load(), statusReads.Load()
		unlock, got := f.server.checkSnajpagentHistorySendOffer(ctx, lead, display.checkSend, display.openDirectOffer, nil)
		if unlock != nil {
			unlock()
		}
		held()
		awaitInitialInputPeer(t, f.done)
		if got || f.connects.Load() != prior+1 || statusReads.Load() != statuses || display.checkInputs(ctx) != nil {
			t.Fatal("contended offer blocked History or reached native admission")
		}
	}
	for _, mode := range []string{"detached", "attached", "status timeout", "scoped unknown", "changed cut"} {
		if !controls && mode != "detached" {
			continue
		}
		t.Run(mode, func(t *testing.T) {
			prior := statusReads.Load()
			originalStatus := f.native.readAttached
			defer func() { f.native.readAttached = originalStatus }()
			f.native.readAttached = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (bool, error) {
				attached, err := originalStatus(ctx, dotdir, executable, owner, group)
				if mode == "status timeout" {
					return false, context.DeadlineExceeded
				}
				return attached || mode == "attached", err
			}
			f.peer = func(w *initialInputWirePeer) error {
				if mode == "changed cut" {
					return w.closed()
				}
				if err := w.expect(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID}); err != nil {
					return err
				}
				if statusReads.Load() != prior+1 {
					return errors.New("offer requested receipt before STATUS")
				}
				reply := initialInputFrame{"type": "result", "id": wire.claim.RequestID, "status": "unknown"}
				if mode == "scoped unknown" {
					reply = wire.reply(sessionview.Unknown, 0, "")
				}
				if err := w.reply(reply); err != nil {
					return err
				}
				return w.closed()
			}
			prove := display.openDirectOffer
			if mode == "changed cut" {
				changed := pinned
				changed.bound.SHA256 = strings.Repeat("f", 64)
				var holds snajpagentOpenedPublicHistory
				f.server.bindSnajpagentPublicInputChecks(&holds, f.grant, lead, changed, store, recovery.proofs)
				prove = holds.openDirectOffer
			}
			connections := f.connects.Load()
			unlock, got := f.server.checkSnajpagentHistorySendOffer(ctx, lead, display.checkSend, prove, nil)
			if unlock != nil {
				defer unlock()
			}
			if f.connects.Load() != connections {
				awaitInitialInputPeer(t, f.done)
			}
			want := mode == "detached"
			expectedConnections := connections + 1
			if got != want || unlock != nil || display.checkInputs(ctx) != nil || f.connects.Load() != expectedConnections {
				t.Fatalf("idle offer=%t, want=%t, native connections=%d, want=%d", got, want, f.connects.Load(), expectedConnections)
			}
		})
	}
	if !controls {
		t.Run("claim changed before the offer lock", func(t *testing.T) {
			for claim, proof := range recovery.proofs {
				original := proof.original
				next := original
				next.Retired = true
				won, err := store.CAS(ctx, &original, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
					return ctx.Err()
				})
				if err != nil || !won || *next.Claim != claim {
					t.Fatalf("fixture did not retire the original claim: %v", err)
				}
			}
			f.peer = (*initialInputWirePeer).closed
			prior, statuses := f.connects.Load(), statusReads.Load()
			unlock, got := f.server.checkSnajpagentHistorySendOffer(ctx, lead, display.checkSend, display.openDirectOffer, nil)
			if unlock != nil {
				unlock()
			}
			awaitInitialInputPeer(t, f.done)
			if got || f.connects.Load() != prior+1 || statusReads.Load() != statuses || display.checkInputs(ctx) == nil {
				t.Fatal("changed claim supplied an offer or passed History revalidation")
			}
		})
	}
}

func TestSnajpagentProtectedDirectHTTPLookupRenewalRacesOriginal(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	enableSnajpagentSendLookupRenewal(f, true)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil {
		t.Fatalf("protected landing unavailable: %d", landing.Code)
	}
	scope := f.grant.scope
	frontier := f.newestFrontier(t, scope)
	type renewalRaceRequest struct{}
	renewalEntered := make(chan struct{})
	entered := sync.OnceFunc(func() { close(renewalEntered) })
	installed := f.server.config.SnajpagentNew
	checkOperator := installed.CheckOperator
	installed.CheckOperator = func(ctx context.Context) error {
		if ctx.Value(renewalRaceRequest{}) == true {
			entered()
		}
		return checkOperator(ctx)
	}
	lookup := f.post(t, scope, frontier, directHTTPBody(true), func(req *http.Request) {
		req.Header.Set(snajpagentSendRenewalHeader, "1")
	}, nil)
	if lookup.Code != http.StatusServiceUnavailable || lookup.Header().Get(snajpagentSendRenewalHeader) != "1" {
		t.Fatalf("pre-race lookup did not prove absence: %d %s", lookup.Code, lookup.Body)
	}

	wire := f.directFixture(directHTTPText)
	submitting, allowReply := make(chan struct{}), make(chan struct{})
	var frames atomic.Int32
	var nativeID string
	f.peer = func(w *initialInputWirePeer) error {
		if frames.Add(1) == 1 {
			proved, err := wire.acceptWebSubmit(w)
			if err != nil {
				return err
			}
			nativeID = proved.claim.RequestID
			close(submitting)
			select {
			case <-allowReply:
			case <-t.Context().Done():
				return t.Context().Err()
			}
			if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
				return err
			}
			return w.closed()
		}
		proved := wire
		proved.claim.RequestID = nativeID
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": nativeID},
			proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	first, second := make(chan *protectedHistoryResponse, 1), make(chan *protectedHistoryResponse, 1)
	go func() { first <- f.post(t, scope, frontier, directHTTPBody(false), nil, nil) }()
	select {
	case <-submitting:
	case response := <-first:
		t.Fatalf("original failed before native frame: %d %s", response.Code, response.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("original did not issue")
	}
	firstPeer := f.done
	go func() {
		second <- f.post(t, scope, frontier, directHTTPBody(false), func(req *http.Request) {
			*req = *req.WithContext(context.WithValue(req.Context(), renewalRaceRequest{}, true))
		}, nil)
	}()
	select {
	case <-renewalEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("renewed request did not reach admission")
	}
	close(allowReply)
	for i, response := range []chan *protectedHistoryResponse{first, second} {
		select {
		case w := <-response:
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), directHTTPBrowserID) ||
				w.Header().Get(snajpagentSendRenewalHeader) != "" {
				t.Fatalf("same-ID result = %d %s", w.Code, w.Body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("same-ID admission did not settle")
		}
		if i == 0 {
			awaitInitialInputPeer(t, firstPeer)
		}
	}
	awaitInitialInputPeer(t, f.done)
	if f.connects.Load() != 2 || f.pins.Load() != 1 || frames.Load() != 2 {
		t.Fatalf("race used more than one dispatch path: contacts=%d pins=%d", f.connects.Load(), f.pins.Load())
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		rows := 0
		err := store.ReadDirect(t.Context(), wire.key().Session, func(row inputdelivery.ManagedAttempt) bool {
			rows++
			return row.Key == wire.key() && row.Claim != nil && row.Claim.RequestID == nativeID &&
				row.InputIssued && row.InputProof.State == inputdelivery.ManagedProofAccepted
		})
		if rows != 1 || err != nil {
			return fmt.Errorf("race did not retain one committed Direct row: rows=%d, %w", rows, err)
		}
		return nil
	})
}

func TestSnajpagentProtectedDirectHTTPRenewableOffer(t *testing.T) {
	for _, recoveredPin := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovered-pin=%t", recoveredPin), func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.server.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot}}
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			f.checkpoint.Store(true)
			pinCount := int32(1)
			if recoveredPin {
				pinCount++
				pin := f.native.pin
				f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
					if f.pins.Load() == 0 {
						f.pins.Add(1)
						return snajpagentDirectPin{}, errSnajpagentDirectActivePin
					}
					return pin(ctx, dotdir, executable, owner, group)
				}
			}
			f.peer = func(w *initialInputWirePeer) error { return w.closed() }
			reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), `"code":"message_not_sent"`) ||
				!strings.Contains(reply.Body.String(), `"notSent":true`) || !strings.Contains(reply.Body.String(), `"retryable":true`) ||
				f.pins.Load() != pinCount || f.connects.Load() != 1 {
				t.Fatalf("expired offer = %d, %s; pins=%d connects=%d",
					reply.Code, reply.Body, f.pins.Load(), f.connects.Load())
			}
			key := f.directFixture(directHTTPText).key()
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("expired offer left Direct claim: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
			})
			current := f.newestFrontier(t, scope)
			if current == frontier {
				t.Fatal("renewal returned the expired frontier")
			}
			wire := f.directFixture(directHTTPText)
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			reply = f.post(t, scope, current, directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, f.done)
			if reply.Code != http.StatusAccepted || f.pins.Load() != pinCount+1 || f.connects.Load() != 2 {
				t.Fatalf("fresh same-ID offer = %d, %s; pins=%d connects=%d",
					reply.Code, reply.Body, f.pins.Load(), f.connects.Load())
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), key)
				if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
					return fmt.Errorf("renewed offer did not retain acceptance: %v", err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentPairedDirectColdRead(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	scope := f.directLanding(t)
	frontier := f.newestFrontier(t, scope)
	f.send.Store(false)
	page := f.mountedRequest(t, f.path, scope, nil)
	denied := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	if page.Code != http.StatusOK || page.Header().Get(snajpagentSendFrontierHeader) != "" ||
		denied.Code != http.StatusForbidden || f.pins.Load() != 0 || f.connects.Load() != 0 {
		t.Fatal("paired write kept action after withdrawal or lost ordinary read")
	}
	f.send.Store(true)
	var directID string
	wire := f.directFixture(directHTTPText)
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		directID = proved.claim.RequestID
		// The frame was issued but the reply was lost.
		return err
	}
	response := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "message_delivery_unknown") ||
		f.pins.Load() != 1 || f.connects.Load() != 1 || directID == "" {
		t.Fatalf("write did not retain the issued attempt after losing its reply: %d %s", response.Code, response.Body)
	}

	f.reopenPaired(t, GatewayTurnsRead)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil || f.grant.scope == scope ||
		strings.Contains(landing.Body.String(), `id="message-form"`) ||
		!strings.Contains(landing.Body.String(), `id="message-check-delivery"`) {
		t.Fatalf("cold read landing did not offer just Check delivery: %d", landing.Code)
	}
	current := f.grant.scope
	observations, sendChecks := f.observations.Load(), f.sendChecks.Load()
	page = f.mountedRequest(t, f.path, current, nil)
	if page.Code != http.StatusOK || page.Header().Get(snajpagentSendFrontierHeader) != "" ||
		f.observations.Load() != observations || f.sendChecks.Load() != sendChecks {
		t.Fatalf("read-only paging supplied a frontier or checked for Send: %d", page.Code)
	}
	for _, request := range []struct {
		scope, frontier, body string
		want                  int
	}{
		{current, frontier, directHTTPBody(false), http.StatusForbidden},
		{scope, frontier, directHTTPBody(true), http.StatusNotFound},
		{current, strings.Repeat("a", 64), directHTTPBody(true), http.StatusConflict},
		{current, frontier, directHTTPMessage("22222222-2222-4222-8222-222222222222", directHTTPText, true), http.StatusConflict},
	} {
		got := f.post(t, request.scope, request.frontier, request.body, nil, nil)
		if got.Code != request.want || f.pins.Load() != 1 || f.connects.Load() != 1 {
			t.Fatalf("guarded read-only request = %d, want %d, body %s", got.Code, request.want, got.Body)
		}
	}

	wire.claim.RequestID = directID
	reply := wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")
	controlCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.expect(initialInputFrame{"type": "receipt", "id": directID}); err != nil {
			return err
		}
		cancel()
		return w.closed()
	}
	canceled := f.post(t, current, frontier, directHTTPBody(true), func(r *http.Request) {
		*r = *r.WithContext(controlCtx)
	}, nil)
	awaitInitialInputPeer(t, f.done)
	if canceled.Code == http.StatusAccepted {
		t.Fatal("canceled lookup published receipt")
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.expect(initialInputFrame{"type": "receipt", "id": directID}); err != nil {
			return err
		}
		f.pair.Store(false)
		if err := w.reply(reply); err != nil {
			return err
		}
		return w.closed()
	}
	withdrawn := f.post(t, current, frontier, directHTTPBody(true), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if withdrawn.Code != http.StatusConflict || strings.Contains(withdrawn.Body.String(), "turnId") {
		t.Fatalf("withdrawn read disclosed receipt: %d %s", withdrawn.Code, withdrawn.Body)
	}

	f.pair.Store(true)
	f.reopenPaired(t, GatewayTurnsRead)
	landing = f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil {
		t.Fatalf("cold lookup landing = %d", landing.Code)
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": directID}, reply); err != nil {
			return err
		}
		return w.closed()
	}
	response = f.post(t, f.grant.scope, frontier, directHTTPBody(true), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if response.Code != http.StatusAccepted || response.flushes != 1 ||
		!strings.Contains(response.Body.String(), directHTTPBrowserID) || f.pins.Load() != 1 ||
		f.connects.Load() != 4 || f.sendChecks.Load() != sendChecks {
		t.Fatalf("read-only passive settlement = %d %s, pins %d, connections %d", response.Code, response.Body, f.pins.Load(), f.connects.Load())
	}
}

func TestSnajpagentPairedDirectBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted paired delivery")
	}
	web := httptest.NewUnstartedServer(nil)
	f := newProtectedDirectHTTPFixture(t, true)
	f.config.BaseURL = "https://" + web.Listener.Addr().String()
	f.reopenPaired(t, GatewayTurnsWrite)
	scope := f.directLanding(t)
	frontier := f.newestFrontier(t, scope)
	var directID string
	wire := f.directFixture(directHTTPText)
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		directID = proved.claim.RequestID
		return err
	}
	response := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "message_delivery_unknown") || directID == "" {
		t.Fatalf("mounted recovery seed = %d %s", response.Code, response.Body)
	}
	f.reopenPaired(t, GatewayTurnsRead)
	observations := f.observations.Load()
	wire.claim.RequestID = directID
	// Read-only tabs can observe the current worker. Only the explicit
	// Check delivery may ask that worker for the retained receipt.
	var observe, receipts atomic.Int32
	var peersMu sync.Mutex
	var peers []<-chan error
	f.server.snajpagentHistory.services.protected.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (
		*sessionview.Client, func(context.Context) error, error,
	) {
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", "control", "receipts", sessionview.DirectSubmitCapability},
			}); err != nil {
				return err
			}
			bound := wire.intent.Frontier
			if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256, "schema": 4,
				"active": false, "managed_new_off_v1": 1, "provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
			}}); err != nil {
				return err
			}
			request, err := w.read()
			if errors.Is(err, io.EOF) {
				observe.Add(1)
				return nil
			}
			if err != nil || len(request) != 2 || request["type"] != "receipt" || request["id"] != directID {
				return fmt.Errorf("unexpected read-only native request %v: %v", request, err)
			}
			receipts.Add(1)
			if err := w.reply(wire.reply(sessionview.Committed, bound.Sequence+1, "input_received")); err != nil {
				return err
			}
			return w.closed()
		})
		peersMu.Lock()
		peers = append(peers, done)
		peersMu.Unlock()
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug,
		"direct-read", directHTTPBrowserID, directHTTPText, frontier)
	output, err := cmd.CombinedOutput()
	web.Close()
	if err != nil {
		t.Fatalf("mounted read-only delivery: %v\n%s", err, output)
	}
	t.Log(string(output))
	for _, done := range peers {
		awaitInitialInputPeer(t, done)
	}
	if observe.Load() == 0 || receipts.Load() != 1 || f.pins.Load() != 1 || f.observations.Load() != observations {
		t.Fatalf("mounted read-only check: %d activity reads, %d receipts, %d pins, %d history observations",
			observe.Load(), receipts.Load(), f.pins.Load(), f.observations.Load()-observations)
	}
}

func TestSnajpagentProtectedDirectBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run protected direct composer")
	}
	web := httptest.NewUnstartedServer(nil)
	f := newProtectedDirectHTTPFixture(t, true)
	f.activeAtPin.Store(true)
	f.config.BaseURL = "https://" + web.Listener.Addr().String()
	f.reopenDirect(t)
	var warmed atomic.Int32
	handler := f.server.Handler()
	web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/fixture/warm-shared-composer":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!doctype html><script type="module" src="/codex/assets/conversation.js?v=40"></script>`)
		case r.URL.Path == "/codex/assets/conversation.js" && r.URL.RawQuery == "v=40":
			warmed.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "public, max-age=300")
			_, _ = io.WriteString(w, `window.fixtureWarmShared = true; export const retiredFixture = true;`)
		case r.URL.Path == "/fixture/direct-checkpoint" && r.Method == http.MethodPost:
			f.checkpoint.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			handler.ServeHTTP(w, r)
		}
	})
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, "direct")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mounted direct composer: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	if warmed.Load() != 1 || f.connects.Load() != 0 || f.pins.Load() != 1 {
		t.Fatal("composer used the previous asset or did not stop at one passive pin")
	}
}

func writeProtectedDirectHTTP(t *testing.T, client net.Conn, f *protectedDirectHTTPFixture, scope, frontier, headers, body string) {
	t.Helper()
	host := strings.TrimPrefix(f.config.BaseURL, "https://")
	if _, err := fmt.Fprintf(client, "POST /codex/conversations/%s/message HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\n"+
		"X-Workspace-Conversation-Scope: %s\r\nX-Workspace-Send-Frontier: %s\r\n%s\r\n%s",
		f.audience.receipt.Slug, host, f.config.BaseURL, scope, frontier, headers, body); err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentProtectedDirectHTTPIngressTransport(t *testing.T) {
	for _, test := range []struct {
		name, headers string
		want          int
		unread        bool
	}{
		{"duplicate scope", "Content-Length: 10000\r\n", http.StatusNotFound, false},
		{"no grant", "Content-Length: 10000\r\nConnection: close\r\n", http.StatusNotFound, false},
		{"oversize", "Content-Length: 121025\r\n", http.StatusRequestEntityTooLarge, true},
		{"chunked", "Transfer-Encoding: chunked\r\nConnection: close\r\n", http.StatusNotFound, true},
		{"expect", "Content-Length: 10000\r\nExpect: 100-continue\r\n", http.StatusNotFound, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			scope := f.directLanding(t)
			frontier := f.newestFrontier(t, scope)
			checks := f.sendChecks.Load()
			var provisional atomic.Bool
			handler := f.server.Handler()
			client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx, cancel := context.WithTimeout(req.Context(), 150*time.Millisecond)
				defer cancel()
				handler.ServeHTTP(w, req.WithContext(ctx))
			}), func(data []byte) {
				if strings.HasPrefix(string(data), "HTTP/1.1 100") {
					provisional.Store(true)
				}
			})
			headers := test.headers
			if test.name == "duplicate scope" {
				headers += snajpagentConversationScopeHeader + ": " + scope + "\r\n"
			}
			if test.name == "no grant" {
				scope = strings.Repeat("a", 64)
			}
			if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			writeProtectedDirectHTTP(t, client, f, scope, frontier, headers, "")
			if !test.unread {
				reply, err := http.ReadResponse(bufio.NewReader(client), nil)
				if err != nil {
					t.Fatalf("refusal waited for unread ingress: %v", err)
				}
				_, err = io.Copy(io.Discard, reply.Body)
				_ = reply.Body.Close()
				if err != nil || reply.StatusCode != test.want || !reply.Close {
					t.Fatalf("refusal status %d, close %v, error %v", reply.StatusCode, reply.Close, err)
				}
			}
			select {
			case <-pipe.closed:
			case <-time.After(time.Second):
				t.Fatal("server did not close the incomplete request without client rescue")
			}
			if provisional.Load() || f.sendChecks.Load() != checks || f.pins.Load() != 0 || f.connects.Load() != 0 {
				t.Fatal("refusal wrote provisional output or entered the resolver and native work")
			}
		})
	}
}

type protectedDirectStagingWriter struct {
	http.ResponseWriter
	snajpagentHistoryTerminal
	reader interface{ SetReadDeadline(time.Time) error }
	armed  chan struct{}
}

func (w protectedDirectStagingWriter) SetReadDeadline(at time.Time) error {
	if err := w.reader.SetReadDeadline(at); err != nil {
		return err
	}
	if at.After(time.Now()) {
		close(w.armed)
	}
	return nil
}

func TestSnajpagentProtectedDirectHTTPPartialIngressCancellation(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	scope := f.directLanding(t)
	frontier := f.newestFrontier(t, scope)
	checks := f.sendChecks.Load()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	armed := make(chan struct{})
	handler := f.server.Handler()
	client, pipe := startProtectedHistoryPipe(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writer := protectedDirectStagingWriter{
			ResponseWriter: w, snajpagentHistoryTerminal: w.(snajpagentHistoryTerminal),
			reader: w.(interface{ SetReadDeadline(time.Time) error }), armed: armed,
		}
		handler.ServeHTTP(writer, r.WithContext(ctx))
	}), nil)
	writeProtectedDirectHTTP(t, client, f, scope, frontier, "Content-Length: 10000\r\n", "{")
	awaitProtectedHistorySignal(t, armed)
	cancel()
	select {
	case <-pipe.closed:
	case <-time.After(time.Second):
		t.Fatal("server waited on partial body after cancellation")
	}
	if f.sendChecks.Load() != checks || f.pins.Load() != 0 || f.connects.Load() != 0 {
		t.Fatal("canceled staging reached resolver or native work")
	}
}

func TestSnajpagentDurableDirectIssueBoundary(t *testing.T) {
	for _, outcome := range []string{"uncertain commit", "withdrawn after commit", "pending"} {
		t.Run(outcome, func(t *testing.T) {
			f := newSnajpagentDirectFixture(t)
			ctx := t.Context()
			if err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				access, issue, live := f.live(t, transition, func(w *initialInputWirePeer) error {
					if err := f.bindWire(w); err != nil {
						return err
					}
					if err := f.lookupMiss(w); err != nil {
						return err
					}
					if outcome != "pending" {
						return w.closed()
					}
					if err := f.lookupMiss(w); err != nil {
						return err
					}
					if err := w.exchange(f.submit(), f.reply(sessionview.Pending, 0, "")); err != nil {
						return err
					}
					return w.closed()
				})
				access.store = store
				commits := 0
				issue.commitIssue = func(ctx context.Context, prior *inputdelivery.ManagedAttempt, issued inputdelivery.ManagedAttempt) error {
					commits++
					if prior != nil || !issued.InputIssued || issued.Key != f.key() || issued.Claim == nil ||
						issued.Claim.RequestID != f.claim.RequestID {
						return errors.New("inexact durable worker commit")
					}
					if _, err := store.Load(ctx, f.key()); !errors.Is(err, inputdelivery.ErrNotFound) {
						return errors.New("unissued native row preceded the durable worker commit")
					}
					// The production intake links these in one transaction. Here
					// use the legacy fixture store to test only the frame boundary.
					row := issued
					row.InputIssued = false
					admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
					if won, err := store.CAS(ctx, nil, row, admit); err != nil || !won {
						return fmt.Errorf("fixture reservation: %t, %v", won, err)
					}
					if won, err := store.CAS(ctx, &row, issued, admit); err != nil || !won {
						return fmt.Errorf("fixture issue: %t, %v", won, err)
					}
					if outcome == "uncertain commit" {
						return errors.New("fixture lost commit reply")
					}
					return nil
				}
				if outcome == "withdrawn after commit" {
					live.observe = func(ctx context.Context, calls int, state sessionview.State) (sessionview.State, error) {
						if commits != 0 {
							return sessionview.State{}, sessionlaunch.ErrHeld
						}
						return state, ctx.Err()
					}
				}
				result, err := f.server.deliverSnajpagentDirect(ctx, f.intent, access, issue)
				awaitInitialInputPeer(t, live.done)
				if commits != 1 {
					t.Fatalf("durable issue committed %d times", commits)
				}
				row, loadErr := store.Load(ctx, f.key())
				if loadErr != nil || !row.InputIssued {
					t.Fatalf("missing issued evidence: %v", loadErr)
				}
				if outcome == "pending" {
					if err != nil || result.Outcome != backend.Pending || row.InputProof.State != inputdelivery.ManagedProofPending {
						t.Fatalf("durable worker did not hand off Pending: %+v %v", result, err)
					}
				} else if err == nil || result.Outcome != backend.Unknown || row.InputProof.State != "" {
					t.Fatalf("uncertain or denied issue admitted a frame: %+v %v", result, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDirectTimerQueryUsesFullBudget(t *testing.T) {
	bound := history.Watermark{Sequence: 10, End: 100}
	due := time.UnixMilli(1900000000000)
	for _, test := range []struct {
		name  string
		due   time.Time
		query error
		want  error
	}{
		{"pending", due, nil, errSnajpagentDirectTimerWaiting},
		{"absent", time.Time{}, nil, nil},
		{"timeout", time.Time{}, context.DeadlineExceeded, errSnajpagentDirectTimerUnavailable},
		{"unsupported", time.Time{}, history.ErrProtectedUnsupported, nil},
		{"coverage", time.Time{}, history.ErrProtectedCoverage, nil},
		{"contradiction", time.Time{}, history.ErrSourceLost, errSnajpagentDirectBeforeEffect},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := &snajpagentWebDirect{grant: &snajpagentHistoryGrant{}}
			calls := 0
			parent, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			originalDeadline, _ := parent.Deadline()
			err := op.waitDirectForTimer(bound, func() (time.Time, error) {
				return verifySnajpagentFutureTimerForSend(parent, func(ctx context.Context) (time.Time, error) {
					calls++
					deadline, ok := ctx.Deadline()
					if !ok || deadline != originalDeadline.Add(-snajpagentHistoryWriteTimeout) {
						t.Fatalf("timer scan did not preserve the publication reserve")
					}
					return test.due, test.query
				})
			})
			if !errors.Is(err, test.want) || calls != 1 ||
				(op.timerWait != nil) != (test.want == errSnajpagentDirectTimerWaiting) {
				t.Fatalf("timer proof: %v, %d calls, marker %v", err, calls, op.timerWait)
			}
			if test.want == errSnajpagentDirectTimerUnavailable &&
				op.grant.holdDirectForTimer(bound, func() (time.Time, error) { return due, nil }) {
				t.Fatal("an unavailable proof suppressed the next offer at the same idle cut")
			}
		})
	}
}

func TestSnajpagentDirectTimerQueryCompletesSlowScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		calls := 0
		_, err := verifySnajpagentFutureTimerForSend(ctx, func(ctx context.Context) (time.Time, error) {
			calls++
			select {
			case <-time.After(2440 * time.Millisecond):
				return time.Time{}, nil
			case <-ctx.Done():
				return time.Time{}, ctx.Err()
			}
		})
		if err != nil || calls != 1 {
			t.Fatalf("slow timer scan = %v, %d exchanges", err, calls)
		}
	})
}

func TestSnajpagentProtectedDirectHTTPWaitsForProvedTimer(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		ManagedSessionV1:          true,
		CheckOperator:             func(ctx context.Context) error { return ctx.Err() },
		PairedWriter:              &SnajpagentPairedWriter{PackageRoot: "/fresh"},
		PreviousPrimaryWriter:     &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
		SupportsHistoryTimerWakes: func(string) bool { return true },
	}
	runtime := f.server.snajpagentHistory
	runtime.services.protected.turns = true
	landing := func() string {
		t.Helper()
		w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		f.grant, _ = runtime.observedHistoryGrant(f.audience.receipt)
		if w.Code != http.StatusOK || f.grant == nil {
			t.Fatalf("timer landing = %d", w.Code)
		}
		return f.grant.scope
	}
	scope := landing()
	frontier := f.newestFrontier(t, scope)
	original := history.Watermark(f.directFixture(directHTTPText).intent.Frontier)
	key := f.directFixture(directHTTPText).key()
	checkNoDelivery := func() {
		t.Helper()
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
				return fmt.Errorf("waiting left a Direct claim: %v", err)
			}
			return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
		})
	}
	checkNoDelivery()
	observations := 0
	future := time.UnixMilli(1900000000000)
	markProvedTimer := func() {
		t.Helper()
		first := &snajpagentWebDirect{grant: f.grant}
		before := observations
		err := first.waitDirectForTimer(original, func() (time.Time, error) {
			observations++
			return future, nil
		})
		if !errors.Is(err, errSnajpagentDirectTimerWaiting) || first.timerWait == nil || *first.timerWait != original || observations != before+1 {
			t.Fatalf("fresh grant did not use one timer proof: %v, observations=%d", err, observations)
		}
		f.grant.directTimerWait.Store(first.timerWait)
	}
	f.peer = func(w *initialInputWirePeer) error { return w.closed() }
	waiting := func() {
		t.Helper()
		reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
		awaitInitialInputPeer(t, f.done)
		if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), `"code":"message_not_sent"`) ||
			!strings.Contains(reply.Body.String(), `"notSent":true`) || !strings.Contains(reply.Body.String(), `"retryable":true`) ||
			reply.Header().Get(snajpagentSendRenewalHeader) != "1" {
			t.Fatalf("proved timer did not return the waiting result: %d %v %s", reply.Code, reply.Header(), reply.Body)
		}
		checkNoDelivery()
	}
	markProvedTimer()
	waiting()
	noOffer := func() {
		t.Helper()
		w := f.mountedRequest(t, f.path, scope, nil)
		if w.Code != http.StatusOK || w.Header().Get(snajpagentSendFrontierHeader) != "" {
			t.Fatalf("waiting timer advertised a Direct offer: %d", w.Code)
		}
	}
	noOffer()
	old := f.grant
	runtime.retireHistoryGrant(old)
	scope = landing()
	if scope == old.scope || f.grant.directTimerWait.Load() != nil {
		t.Fatal("new grant inherited an old scope or timer cut")
	}
	frontier = f.newestFrontier(t, scope)
	markProvedTimer()
	waiting()
	// Elapsed wall time cannot release the old journal cut after rearm.
	future = future.Add(-20 * time.Minute)
	noOffer()
	f.checkpoint.Store(true)
	noOffer()

	wire := f.directFixture(directHTTPText)
	advanced := history.Watermark(wire.intent.Frontier)
	scheduled := func() (time.Time, error) { return future.Add(30 * time.Minute), nil }
	var stillWaiting snajpagentHistoryGrant
	stillWaiting.directTimerWait.Store(&original)
	if !stillWaiting.holdDirectForTimer(advanced, scheduled) {
		t.Fatal("a moved cut with a pending timer released the waiting head")
	}
	observeCleared := func() (time.Time, error) { return time.Time{}, nil }
	if !stillWaiting.holdDirectForTimer(advanced, observeCleared) {
		t.Fatal("a pending timer's unchanged cut released the waiting head")
	}
	if f.grant.holdDirectForTimer(advanced, observeCleared) {
		t.Fatal("a changed and proved settled cut kept the waiting head")
	}
	after := f.newestFrontier(t, scope)
	if after == frontier {
		t.Fatal("the settled path returned the pre-timer offer")
	}
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		if err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, advanced.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	reply := f.post(t, scope, after, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if reply.Code != http.StatusAccepted {
		t.Fatalf("waiting same-ID Direct did not issue on the settled offer: %d %s", reply.Code, reply.Body)
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Load(t.Context(), wire.key())
		if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
			return fmt.Errorf("resumed Direct receipt was not retained: %v", err)
		}
		return nil
	})
}

func TestSnajpagentFreshPrimaryDirectHTTPUsesNativeTimerAdmission(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		PairedWriter:              &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
		PreviousPrimaryWriter:     &SnajpagentPairedWriter{PackageRoot: "/previous"},
		SupportsHistoryTimerWakes: func(string) bool { return true },
	}
	scope := f.directLanding(t)
	wire := f.directFixture(directHTTPText)
	bound := history.Watermark(wire.intent.Frontier)
	// A timer observation at this cut must never apply the older Web fence
	// to the fresh writer's offer or Send.
	f.grant.directTimerWait.Store(&bound)
	frontier := f.newestFrontier(t, scope)
	f.peer = func(w *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(w)
		if err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, bound.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if reply.Code != http.StatusAccepted {
		t.Fatalf("fresh primary Direct did not reach native admission: %d %s", reply.Code, reply.Body)
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Load(t.Context(), wire.key())
		if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
			return fmt.Errorf("fresh primary Direct receipt was not retained: %v", err)
		}
		return nil
	})
}

func TestSnajpagentProtectedDirectHTTPRechecksTimerProof(t *testing.T) {
	for _, mode := range []string{"recovers", "exhausted", "contradiction"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.server.config.SnajpagentNew = &SnajpagentNewServices{
				ManagedSessionV1:          true,
				CheckOperator:             func(ctx context.Context) error { return ctx.Err() },
				PairedWriter:              &SnajpagentPairedWriter{PackageRoot: "/fresh"},
				PreviousPrimaryWriter:     &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot},
				SupportsHistoryTimerWakes: func(string) bool { return true },
			}
			runtime := f.server.snajpagentHistory
			runtime.services.protected.turns = true
			landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
			f.grant, _ = runtime.observedHistoryGrant(f.audience.receipt)
			if landing.Code != http.StatusOK || f.grant == nil {
				t.Fatalf("timer recheck landing = %d", landing.Code)
			}
			scope := f.grant.scope
			frontier := f.newestFrontier(t, scope)
			wire := f.directFixture(directHTTPText)
			proofs, queries := 0, 0
			f.native.futureTimer = func(ctx context.Context, pin snajpagentDirectPin, _ *inputdelivery.ManagedStore) (time.Time, error) {
				proofs++
				if pin.snapshot.Owner != f.host.owner || pin.snapshot.Sequence != wire.intent.Frontier.Sequence {
					return time.Time{}, sessionlaunch.ErrHeld
				}
				return verifySnajpagentFutureTimerForSend(ctx, func(context.Context) (time.Time, error) {
					queries++
					if mode == "contradiction" {
						return time.Time{}, history.ErrSourceLost
					}
					if proofs == 1 || mode == "exhausted" {
						return time.Time{}, context.DeadlineExceeded
					}
					return time.Time{}, nil
				})
			}
			connections := make(chan error, 2)
			f.peer = func(w *initialInputWirePeer) (err error) {
				defer func() { connections <- err }()
				if f.connects.Load() == 1 || mode != "recovers" {
					return w.closed()
				}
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
			wantStatus, wantProofs, wantQueries := http.StatusAccepted, 2, 2
			if mode == "exhausted" {
				wantStatus = http.StatusServiceUnavailable
			} else if mode == "contradiction" {
				wantStatus, wantProofs, wantQueries = http.StatusServiceUnavailable, 1, 1
			}
			if reply.Code != wantStatus || proofs != wantProofs || queries != wantQueries ||
				f.connects.Load() != int32(wantProofs) || reply.Header().Get(snajpagentSendRenewalHeader) != "" {
				t.Fatalf("timer recheck = %d, proofs=%d queries=%d connects=%d", reply.Code, proofs, queries, f.connects.Load())
			}
			for range wantProofs {
				awaitInitialInputPeer(t, connections)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), wire.key())
				if mode == "recovers" {
					if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
						return fmt.Errorf("timer recheck did not retain the single acceptance: %v", err)
					}
				} else if !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("unproved timer produced a Direct row: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, wire.key())
			})
		})
	}
}

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDirectRetriesOnlyTimerQueryTimeout(t *testing.T) {
	bound := history.Watermark{Sequence: 10, End: 100}
	due := time.UnixMilli(1900000000000)
	for _, test := range []struct {
		name  string
		first error
		due   time.Time
		last  error
		want  error
		calls int
	}{
		{"pending on retry", context.DeadlineExceeded, due, nil, errSnajpagentDirectTimerWaiting, 2},
		{"absent on retry", context.DeadlineExceeded, time.Time{}, nil, nil, 2},
		{"timeout on retry", context.DeadlineExceeded, time.Time{}, context.DeadlineExceeded, errSnajpagentDirectTimerUnavailable, 2},
		{"unsupported", history.ErrProtectedUnsupported, time.Time{}, nil, nil, 1},
		{"contradiction", history.ErrProtectedCoverage, time.Time{}, nil, nil, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := &snajpagentWebDirect{grant: &snajpagentHistoryGrant{}}
			calls := 0
			err := op.waitDirectForTimer(bound, func() (time.Time, error) {
				return verifySnajpagentFutureTimerForSend(t.Context(), func(context.Context) (time.Time, error) {
					calls++
					if calls == 1 {
						return time.Time{}, test.first
					}
					return test.due, test.last
				})
			})
			if !errors.Is(err, test.want) || calls != test.calls ||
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

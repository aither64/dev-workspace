package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentOriginalDirectTimerSnapshot(t *testing.T) {
	for _, mode := range []string{"blocked_goal", "empty", "busy", "unavailable", "wrong_revision", "unsupported", "held", "resumed", "fresh_writer"} {
		t.Run(mode, func(t *testing.T) {
			owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			bound := history.Watermark{Sequence: 24, End: 1500, SHA256: planDigest("exact idle timer fixture")}
			revision := uint64(17)
			if mode == "empty" {
				revision = 0
			}
			const previous = "/previous"
			installed := &SnajpagentNewServices{
				PairedWriter:              &SnajpagentPairedWriter{PackageRoot: "/current"},
				PreviousPrimaryWriter:     &SnajpagentPairedWriter{PackageRoot: previous},
				SupportsHistoryTimerWakes: func(string) bool { return true },
			}
			lead := &snajpagentHistoryLead{
				binding: session.BackendBinding{State: "ready"},
				receipt: snajpagentCreationReceipt{Request: snajpagentNewRequest{
					Kind: "new", Team: &snajpagentNewTeam{}, Profile: providerconfig.Gateway,
				}},
				custody: sessionlaunch.LeadCustody{Phase: sessionlaunch.InputProved, Spec: sessionlaunch.Spec{
					Descriptor: supervisor.Descriptor{AppStorePath: previous},
					Worker: supervisor.WorkerRequest{
						Action: supervisor.WorkerStart, FixedPrimarySelection: true, NativeTeamFallback: true,
					},
				}},
			}
			if mode == "resumed" {
				lead.custody.Spec.Worker.Action = supervisor.WorkerResume
			}
			if mode == "fresh_writer" {
				lead.custody.Spec.Descriptor.AppStorePath = "/current"
			}
			grant := &snajpagentHistoryGrant{}
			if mode == "held" {
				grant.directTimerWait.Store(&bound)
			}
			scans := 0
			op := &snajpagentWebDirect{
				server: &Server{config: Config{SnajpagentNew: installed}},
				lead:   lead,
				grant:  grant,
				runtime: &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{protected: &snajpagentProtectedHistoryServices{
					direct: &snajpagentDirectNative{futureTimer: func(context.Context, snajpagentDirectPin, *inputdelivery.ManagedStore) (time.Time, error) {
						scans++
						return time.UnixMilli(1900000000000), nil
					}},
				}}},
			}
			pin := snajpagentDirectPin{
				snapshot: ownerlaunch.JournalSnapshot{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256},
				initial:  sessionview.State{ActiveGoals: sessionview.ActiveGoals{Owner: owner, GoalSetRevision: revision}},
			}
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				features := []string{"observe", sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability}
				if mode != "unsupported" {
					features = append(features, sessionview.SnapshotReadyCapability)
				}
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
					"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
				}); err != nil {
					return err
				}
				if mode == "unsupported" || mode == "held" || mode == "resumed" || mode == "fresh_writer" {
					return w.closed()
				}
				watermark := initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}
				request := initialInputFrame{"type": "snapshot_ready", "session": owner.SessionID, "instance": owner.InstanceID, "watermark": watermark}
				reply := initialInputFrame{"type": "snapshot_ready", "status": "ok", "session": owner.SessionID, "instance": owner.InstanceID, "watermark": watermark}
				if revision != 0 {
					request["goal_set_revision"], reply["goal_set_revision"] = revision, revision
				}
				switch mode {
				case "busy", "unavailable":
					reply = initialInputFrame{"type": "snapshot_ready", "status": mode}
				case "wrong_revision":
					reply["goal_set_revision"] = revision + 1
				}
				if err := w.exchange(request, reply); err != nil {
					return err
				}
				return w.closed()
			})
			client, err := sessionview.Dial(t.Context(), socket, owner)
			if err != nil {
				t.Fatal(err)
			}
			err = op.waitForProvedTimer(t.Context(), client, pin, nil)
			_ = client.Close()
			awaitInitialInputPeer(t, done)
			want, wantScans := error(nil), 0
			switch mode {
			case "held":
				want = errSnajpagentDirectTimerWaiting
			case "busy", "unavailable", "unsupported", "resumed", "fresh_writer":
				want, wantScans = errSnajpagentDirectTimerWaiting, 1
			case "wrong_revision":
				want = sessionview.ErrProtocol
			}
			if !errors.Is(err, want) || scans != wantScans {
				t.Fatalf("timer path = %v, historical scans = %d", err, scans)
			}
		})
	}
}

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

func TestSnajpagentHeldDirectTimerOfferUsesSnapshot(t *testing.T) {
	f := retainedFullComposerFixture(t)
	installed := f.server.config.SnajpagentNew
	installed.PreviousPrimaryWriter = installed.PairedWriter
	var operatorLost atomic.Bool
	installed.CheckOperator = func(ctx context.Context) error {
		if operatorLost.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir(), Check: func(ctx context.Context) error { return ctx.Err() }}
	installed.SupportsHistoryTimerWakes = func(string) bool { return true }
	runtime := f.server.snajpagentHistory
	services := runtime.services.protected
	services.turns = true
	var moved atomic.Bool
	f.observeState = func(state *sessionview.State) {
		state.ActiveGoals.GoalSetRevision = 17 // One Blocked goal, zero active.
		state.SettingsRevision = planDigest("fixed gateway settings")
		if moved.Load() {
			state.Sequence++
		}
	}
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = runtime.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil {
		t.Fatalf("timer landing: HTTP %d", landing.Code)
	}
	scope := f.grant.scope
	f.grant.publicReader.Store(snajpagentStrictHistorySelection)
	firstOffer := f.newestFrontier(t, scope)
	original := history.Watermark(f.directFixture(directHTTPText).intent.Frontier)
	f.grant.directTimerWait.Store(&original)
	unchanged := f.mountedRequest(t, f.path, scope, nil)
	if unchanged.Code != http.StatusOK || unchanged.Header().Get(snajpagentSendFrontierHeader) != "" ||
		f.grant.directTimerWait.Load() != &original {
		t.Fatal("an unchanged cut released the timer hold")
	}
	f.checkpoint.Store(true) // The timer fired and its turn settled at a newer cut.
	cut := f.directFixture(directHTTPText).intent.Frontier
	rearmed := history.Watermark{Sequence: cut.Sequence + 1, End: cut.End + 64, SHA256: planDigest("rearmed cut")}
	open := services.open
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pin, err := open(ctx, pool, req)
		pin.idlePin = &ownerlaunch.JournalPin{}
		pin.snapshot.Dotdir, pin.snapshot.Executable = req.dotdir, req.executable
		return pin, err
	}
	scans := 0
	mode := ""
	services.openReader = func(ctx context.Context, _ string) (string, error) {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 2*time.Second {
			// Model long-history proof work exceeding the held-offer budget.
			scans++
			if mode == "rearmed" {
				<-ctx.Done()
				return "", ctx.Err()
			}
			return "", history.ErrProtectedUnsupported
		}
		return "/synthetic-reader", nil
	}
	var done <-chan error
	var cancel context.CancelFunc
	f.native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		if owner != f.host.owner || !strings.HasSuffix(executable, "/bin/snajpagent") ||
			!strings.HasSuffix(dotdir, "/members/lead/dotdir") || group == "" {
			return nil, nil, sessionview.ErrIdentity
		}
		id := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
		var socket string
		socket, done = startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			features := []string{"observe", sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability}
			if mode != "unsupported" {
				features = append(features, sessionview.SnapshotReadyCapability)
			}
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": id.SessionID, "instance": id.InstanceID,
				"features": features,
			}); err != nil {
				return err
			}
			if mode == "unsupported" {
				return w.closed()
			}
			bound := initialInputFrame{"seq": cut.Sequence, "end": cut.End, "sha256": cut.SHA256}
			query := initialInputFrame{"type": "snapshot_ready", "session": id.SessionID, "instance": id.InstanceID,
				"watermark": bound, "goal_set_revision": 17}
			reply := initialInputFrame{"type": "snapshot_ready", "status": "ok", "session": id.SessionID,
				"instance": id.InstanceID, "watermark": bound, "goal_set_revision": 17}
			switch mode {
			case "rearmed":
				reply = initialInputFrame{"type": "snapshot_ready", "status": "busy"}
			case "stale_cut":
				reply["watermark"] = original
			case "wrong_owner":
				reply["instance"] = strings.Repeat("a", 32)
			case "changed_cut":
				moved.Store(true)
			}
			if err := w.exchange(query, reply); err != nil {
				return err
			}
			return w.closed()
		})
		client, err := sessionview.Dial(ctx, socket, id)
		return client, func(ctx context.Context) error {
			switch mode {
			case "canceled":
				cancel()
			case "operator_withdrawn":
				operatorLost.Store(true)
			case "hold_replaced":
				f.grant.directTimerWait.Store(&rearmed)
			}
			return ctx.Err()
		}, err
	}
	for _, tc := range []struct {
		mode  string
		scans int
	}{
		{"settled", 0}, {"rearmed", 1}, {"unsupported", 1}, {"stale_cut", 0}, {"wrong_owner", 0},
		{"changed_cut", 0}, {"canceled", 0}, {"operator_withdrawn", 0}, {"hold_replaced", 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			mode, scans, done = tc.mode, 0, nil
			moved.Store(false)
			operatorLost.Store(false)
			f.grant.directTimerWait.Store(&original)
			var ctx context.Context
			ctx, cancel = context.WithCancel(t.Context())
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, f.config.BaseURL+f.path, nil)
			req.Header.Set(snajpagentConversationScopeHeader, scope)
			response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			aborted := recordProtectedHistoryAbort(f.server.Handler(), response, req)
			cancel()
			if done != nil {
				awaitInitialInputPeer(t, done)
			}
			wantHold := &original
			if mode == "settled" {
				wantHold = nil
			} else if mode == "hold_replaced" {
				wantHold = &rearmed
			}
			offer := response.Header().Get(snajpagentSendFrontierHeader)
			if aborted != (mode == "canceled") || (aborted && response.Body.Len() != 0) || (!aborted && response.Code != http.StatusOK) ||
				(offer != "") != (wantHold == nil) || offer == firstOffer ||
				f.grant.directTimerWait.Load() != wantHold || done == nil || scans != tc.scans {
				t.Fatalf("timer offer: HTTP %d, offered=%t, held=%t, native proof attempted=%t, slow fallback=%d",
					response.Code, offer != "", f.grant.directTimerWait.Load() != nil, done != nil, scans)
			}
		})
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		key := f.directFixture(directHTTPText).key()
		if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
			return fmt.Errorf("passive timer proof left a Direct claim: %v", err)
		}
		return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
	})
}

func TestSnajpagentProtectedDirectHTTPRechecksTimerProof(t *testing.T) {
	for _, mode := range []string{"recovers", "exhausted", "helper unavailable", "contradiction",
		"recheck contradiction", "unconfirmed reserve"} {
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
			renewable := mode == "exhausted" || mode == "helper unavailable"
			freshOffer := false
			f.native.futureTimer = func(ctx context.Context, pin snajpagentDirectPin, _ *inputdelivery.ManagedStore) (time.Time, error) {
				proofs++
				if pin.snapshot.Owner != f.host.owner || pin.snapshot.Sequence != wire.intent.Frontier.Sequence {
					return time.Time{}, sessionlaunch.ErrHeld
				}
				return verifySnajpagentFutureTimerForSend(ctx, func(context.Context) (time.Time, error) {
					queries++
					switch {
					case freshOffer || mode == "unconfirmed reserve":
						return time.Time{}, nil
					case mode == "contradiction" || mode == "recheck contradiction" && proofs > 1:
						return time.Time{}, history.ErrSourceLost
					case mode == "helper unavailable":
						return time.Time{}, history.ErrHelperUnavailable
					case proofs == 1 || mode == "exhausted":
						return time.Time{}, context.DeadlineExceeded
					default:
						return time.Time{}, nil
					}
				})
			}
			connections := make(chan error, 2)
			submits := 0
			f.peer = func(w *initialInputWirePeer) (err error) {
				defer func() { connections <- err }()
				if mode == "unconfirmed reserve" {
					return w.expect(initialInputFrame{"type": "reserve"})
				}
				if !freshOffer && (f.connects.Load() == 1 || mode != "recovers") {
					return w.closed()
				}
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				wire.claim.RequestID = proved.claim.RequestID
				submits++
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			reply := f.post(t, scope, frontier, directHTTPBody(false), nil, nil)
			wantStatus, wantProofs, wantQueries := http.StatusAccepted, 2, 2
			wantRenewal := ""
			switch {
			case renewable:
				wantStatus = http.StatusServiceUnavailable
				wantRenewal = "1"
			case mode == "recheck contradiction":
				wantStatus = http.StatusServiceUnavailable
			case mode == "contradiction":
				wantStatus, wantProofs, wantQueries = http.StatusServiceUnavailable, 1, 1
			case mode == "unconfirmed reserve":
				wantStatus, wantProofs, wantQueries = http.StatusConflict, 1, 1
			}
			if reply.Code != wantStatus || proofs != wantProofs || queries != wantQueries ||
				f.connects.Load() != int32(wantProofs) || reply.Header().Get(snajpagentSendRenewalHeader) != wantRenewal ||
				strings.Contains(reply.Body.String(), `"retryable":true`) != renewable {
				t.Fatalf("timer recheck = %d, proofs=%d queries=%d connects=%d, renewal=%q, body=%s",
					reply.Code, proofs, queries, f.connects.Load(), reply.Header().Get(snajpagentSendRenewalHeader), reply.Body)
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
			if !renewable {
				return
			}
			if submits != 0 || f.grant.directTimerWait.Load() != nil {
				t.Fatal("unavailable proof issued input or recorded a proved timer")
			}
			freshOffer = true
			reply = f.post(t, scope, f.newestFrontier(t, scope), directHTTPBody(false), nil, nil)
			awaitInitialInputPeer(t, connections)
			if reply.Code != http.StatusAccepted || reply.Header().Get(snajpagentSendRenewalHeader) != "" ||
				proofs != wantProofs+1 || queries != wantQueries+1 || submits != 1 {
				t.Fatalf("fresh offer = %d, proofs=%d queries=%d submits=%d", reply.Code, proofs, queries, submits)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), wire.key())
				if err != nil || row.Claim == nil || row.Claim.RequestID != wire.claim.RequestID ||
					!row.InputIssued || row.InputProof.State != inputdelivery.ManagedProofAccepted {
					return fmt.Errorf("fresh offer did not retain the single same-ID acceptance: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, wire.key())
			})
		})
	}
}

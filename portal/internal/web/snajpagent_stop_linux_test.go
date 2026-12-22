package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

const stopFixtureGeneration = 7

var stopFixtureTurn = strings.Repeat("b", 32)

func TestSnajpagentStopLocalRecheckUsesEarlierDeadline(t *testing.T) {
	scope, _, _ := retainedReceiptFixture(t)
	audience := snajpagentHistoryAudience{receipt: scope}
	grant := &snajpagentHistoryGrant{audience: audience}
	request, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	stopCtx, cancel := context.WithTimeout(request, snajpagentStopTimeout)
	defer cancel()
	verify, cancel := context.WithTimeout(request, 5*time.Second)
	defer cancel()
	stopDeadline, _ := stopCtx.Deadline()
	verifyDeadline, _ := verify.Deadline()
	var observed time.Time
	op := snajpagentWebStop{
		ctx: stopCtx, grant: grant, store: &inputdelivery.ManagedStore{},
		runtime: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}},
		lead: &snajpagentHistoryLead{audience: audience, admit: func(ctx context.Context, _ SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			observed, _ = ctx.Deadline()
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}},
	}
	for _, check := range []struct {
		name string
		call func() error
		want time.Time
	}{
		{"verify under Stop", func() error { return op.Verify(request, op.identity) }, stopDeadline},
		{"verify under shared limit", func() error { return op.Verify(verify, op.identity) }, verifyDeadline},
		{"lock under Stop", func() error { return op.Lock(request) }, stopDeadline},
	} {
		observed = time.Time{}
		if err := check.call(); !errors.Is(err, sessionlaunch.ErrHeld) || !observed.Equal(check.want) || op.held {
			t.Errorf("%s reached retained admission with deadline %v, want %v; held %t, error %v",
				check.name, observed, check.want, op.held, err)
		}
	}
}

func TestSnajpagentStopTransfersOnlyLiveCompletedPublication(t *testing.T) {
	for _, mode := range []string{
		"remaining request", "earlier caller", "wrong selector", "natural end", "no idle", "unproved Pause",
		"wrong child", "expired child", "expired parent", "canceled caller", "retired grant", "canceled grant", "canceled action", "shutdown",
	} {
		t.Run(mode, func(t *testing.T) {
			end := time.Now().Add(time.Minute)
			if mode == "earlier caller" {
				end = end.Add(-45 * time.Second)
			}
			parent, cancelParent := context.WithDeadline(t.Context(), end)
			defer cancelParent()
			first, cancelFirst := context.WithTimeout(parent, stop.SelectedOperationTimeout)
			defer cancelFirst()
			grantCtx, revokeGrant := context.WithCancel(t.Context())
			defer revokeGrant()
			action, revokeAction := context.WithCancel(grantCtx)
			defer revokeAction()
			operation, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			grant := &snajpagentHistoryGrant{ctx: grantCtx}
			scope := grant.audience.receipt
			op := snajpagentWebStop{
				server: &Server{operationContext: operation}, grant: grant, lead: &snajpagentHistoryLead{audience: grant.audience},
				runtime: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}},
				ctx:     first, cancelPhase: cancelFirst, selectedParent: parent, actionCtx: action, selector: strings.Repeat("a", 32),
			}
			child, err := op.beginCancel(first)
			if err != nil {
				t.Fatal(err)
			}
			defer op.cancelPhase()
			outcome := stop.Outcome{OperationID: op.selector, Result: backend.StopResult{GoalPaused: true, Interrupted: true, Idle: true}}
			var wantErr, wantTransfer bool
			switch mode {
			case "remaining request", "earlier caller":
				wantTransfer = true
			case "wrong selector":
				outcome.OperationID = strings.Repeat("b", 32)
			case "natural end":
				outcome.Result.Interrupted = false
			case "no idle":
				outcome.Result.Idle = false
			case "unproved Pause":
				outcome.Result.GoalPaused = false
			case "wrong child":
				wantErr, child = true, parent
			case "expired child", "expired parent":
				wantErr = true
				expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancelExpired()
				if mode == "expired child" {
					op.ctx, child = expired, expired
				} else {
					op.publishParent = expired
				}
			case "canceled caller":
				wantErr = true
				cancelParent()
			case "retired grant":
				wantErr = true
				delete(op.runtime.grants, scope)
			case "canceled grant":
				wantErr = true
				revokeGrant()
			case "canceled action":
				wantErr = true
				revokeAction()
			case "shutdown":
				wantErr = true
				shutdown()
			}
			before := op.ctx
			publication, err := op.beginPublication(child, outcome)
			if wantErr {
				if !errors.Is(err, sessionlaunch.ErrHeld) || publication != nil || op.ctx != before {
					t.Fatalf("refused transfer changed context: publication %v, error %v", publication != nil, err)
				}
				return
			}
			if !wantTransfer {
				if err != nil || publication != child || op.ctx != before {
					t.Fatalf("unqualified outcome left Cancel phase: %v", err)
				}
				return
			}
			if err != nil || publication != parent || op.ctx != parent || op.publishParent != nil {
				t.Fatalf("completed transfer did not consume the original parent: %v", err)
			}
			if publishedEnd, ok := publication.Deadline(); !ok || !publishedEnd.Equal(end) {
				t.Fatalf("publication end %v, want the original end %v", publishedEnd, end)
			}
			op.cancelPhase()
			if second, err := op.beginPublication(child, outcome); err != nil || second != child || op.ctx != parent || publication.Err() != nil {
				t.Fatalf("second transfer or cleanup changed original parent: %v", err)
			}
			cancelParent()
			if publication.Err() != context.Canceled {
				t.Fatalf("publication survived caller cancellation: %v", publication.Err())
			}
		})
	}
}

func TestProtectedStopBorrowedCustodyRechecksAdmission(t *testing.T) {
	for _, mode := range []string{"current", "earlier deadline", "changed origin", "authority withdrawn", "canceled", "recovery denied"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			s := f.server
			services := s.snajpagentHistory.services.protected
			services.turns = true
			services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
				return ctx.Err()
			}
			f.directLanding(t)
			scope := f.audience.receipt
			ctx := context.WithValue(t.Context(), snajpagentHistoryGrantKey{}, f.grant)
			transport := newSnajpagentHistoryTransport(&protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()})
			ctx = context.WithValue(ctx, snajpagentHistoryWriteKey{}, transport)
			ctx = context.WithValue(ctx, snajpagentStopSelectorKey{}, strings.Repeat("a", 32))
			if mode == "earlier deadline" {
				earlier, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				ctx = earlier
			}
			start := time.Now()
			resolved, err := s.resolveSnajpagentWebStop(ctx, scope.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer resolved.Release()
			if err := resolved.Operations.Verify.Verify(ctx, resolved.Identity); err != nil {
				t.Fatal(err)
			}
			if err := resolved.MutationLock.Lock(ctx); err != nil {
				t.Fatal(err)
			}
			defer resolved.MutationLock.Unlock()
			op := resolved.Operations.Stop.(*snajpagentWebStop)
			deadline, _ := op.ctx.Deadline()
			if earlier, ok := ctx.Deadline(); mode == "earlier deadline" && ok {
				if !deadline.Equal(earlier) {
					t.Fatalf("resolver deadline = %v, want ingress deadline %v", deadline, earlier)
				}
			} else if deadline.Before(start.Add(30*time.Second)) || deadline.After(time.Now().Add(30*time.Second)) {
				t.Fatalf("resolver deadline = %v from start, want 30s", deadline.Sub(start))
			}
			readCtx, cancel := context.WithCancel(op.ctx)
			defer cancel()
			leaves, recoveryChecks := 0, 0
			checkPair := services.checkPair
			services.checkPair = func(ctx context.Context) error {
				leaves++
				if mode == "authority withdrawn" {
					return sessionlaunch.ErrHeld
				}
				if mode == "canceled" {
					cancel()
				}
				return checkPair(ctx)
			}
			if mode == "changed origin" {
				if err := os.WriteFile(s.snajpagentInitialInputPath(op.lead.receipt), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			call := &snajpagentStopCall{server: s, scope: scope, target: op.target,
				runtimeLock: op.lead.runtimeLock, runtimeLockPath: filepath.Join(s.config.AuthorityDir, scope.Slug+".lock"),
				access: snajpagentStopAccess{transition: op.transition, read: op.readAdmission, web: op}}
			if mode == "recovery denied" {
				call.recovery = true
				call.access.recover = func(context.Context, stop.Target) error {
					recoveryChecks++
					return stop.ErrHeld
				}
			}
			current, err := call.openLead(readCtx)
			if mode == "current" || mode == "earlier deadline" {
				if err != nil || current.Owner != op.target.Owner || leaves != 3 {
					t.Fatalf("borrowed open = %v, leaf admissions %d, want 3", err, leaves)
				}
				leaves = 0
				if _, err := call.read(readCtx, scope); err != nil || leaves != 4 {
					t.Fatalf("independent read = %v, leaf admissions %d, want 4", err, leaves)
				}
			} else if !errors.Is(err, stop.ErrHeld) || op.retire != (mode == "changed origin") ||
				(op.withdraw != 0) != (mode == "authority withdrawn") || (recoveryChecks == 1) != (mode == "recovery denied") {
				t.Fatalf("failed custody = %v, retire %t, withdraw %d, recovery checks %d", err, op.retire, op.withdraw, recoveryChecks)
			}
		})
	}
}

// Keep dispatch observable without adding another native Stop fixture.
type stopDispatchFunc func(context.Context, backend.Identity) (backend.StopResult, error)

func (f stopDispatchFunc) Stop(ctx context.Context, id backend.Identity) (backend.StopResult, error) {
	return f(ctx, id)
}

func TestProtectedStopHTTPDestinationWait(t *testing.T) {
	for _, mode := range []string{"slow custody", "busy destination", "canceled custody"} {
		t.Run(mode, func(t *testing.T) {
			f := newProtectedDirectHTTPFixture(t, true)
			f.reopenPaired(t, GatewayTurnsWrite)
			s := f.server
			services := s.snajpagentHistory.services.protected
			services.turns = true
			services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
				return ctx.Err()
			}
			scope := f.directLanding(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "busy destination" {
				release, err := s.lockSnajpagentDeliveryConversation(ctx, f.audience.handle.Conversation, true)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			checkPair, checked := services.checkPair, false
			services.checkPair = func(ctx context.Context) error {
				if !checked {
					checked = true
					switch mode {
					case "slow custody":
						select {
						case <-time.After(300 * time.Millisecond):
						case <-ctx.Done():
							return ctx.Err()
						}
					case "canceled custody":
						cancel()
					}
				}
				return checkPair(ctx)
			}
			resolveCalls, stopCalls := 0, 0
			handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
				AllowedOrigins: []string{f.config.BaseURL}, BasePath: "/codex",
				Resolver: conversation.BackendResolverFunc(func(ctx context.Context, req conversation.ResolveRequest) (conversation.BackendTarget, error) {
					resolveCalls++
					target, err := s.resolveSnajpagentHistory(ctx, req)
					if err != nil {
						return target, err
					}
					op := target.Operations.Stop.(*snajpagentWebStop)
					target.Operations.Stop = stopDispatchFunc(func(ctx context.Context, id backend.Identity) (backend.StopResult, error) {
						stopCalls++
						if !op.held || id != op.identity || ctx.Err() != nil || op.ctx.Err() != nil {
							t.Fatal("Stop dispatched without the verified, locked target")
						}
						return backend.StopResult{GoalPaused: true, Interrupted: true, Idle: true}, nil
					})
					return target, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			slug := f.audience.receipt.Slug
			requestURL := f.config.BaseURL + "/codex/conversations/" + slug + "/interrupt"
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, requestURL, strings.NewReader("{}"))
			req.Header.Set("Origin", f.config.BaseURL)
			req.Header.Set(snajpagentConversationScopeHeader, scope)
			req.Header.Set(snajpagentStopFrontierHeader, strings.Repeat("a", 32))
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			var aborted bool
			func() {
				defer func() {
					if err := recover(); err == http.ErrAbortHandler {
						aborted = true
					} else if err != nil {
						panic(err)
					}
				}()
				if !s.dispatchSnajpagentHistory(w, req, s.snajpagentHistory.protectedHandler(handler), slug, "", "interrupt") {
					t.Fatal("protected Stop did not reach its mounted route")
				}
			}()
			if mode == "canceled custody" {
				if !checked || resolveCalls != 1 || !aborted || stopCalls != 0 || w.Body.Len() != 0 {
					t.Fatal("canceled Stop did not abort publication with zero dispatches")
				}
				return
			}
			wantStatus, wantCalls := http.StatusNotFound, 0
			if mode == "slow custody" {
				wantStatus, wantCalls = http.StatusAccepted, 1
			}
			if !checked || aborted || resolveCalls != 1 || w.Code != wantStatus || stopCalls != wantCalls {
				t.Fatalf("Stop HTTP = %d, resolver calls %d, dispatched %d, custody checked %t; want HTTP %d and %d dispatches",
					w.Code, resolveCalls, stopCalls, checked, wantStatus, wantCalls)
			}
		})
	}
}

type stopJoinFixture struct {
	deliveryClaimFixture
	t      *testing.T
	target stop.Target
	store  stop.Store
	access snajpagentStopAccess
	host   *protectedHistoryHostFixture

	dotdir, executable, directory, journal, helperLog string
	roles                                             []string
	peers                                             []<-chan error
	files                                             []*os.File
	opens, rechecks, pins, pinChecks, pinCloses       int
	qualification                                     int
	claimReads                                        int
	modeChecks                                        int
	storeCreated                                      bool
	pauseIssue, cancelIssue                           chan stop.Intent
	pauseIssued, cancelIssued                         bool
	bound                                             atomic.Uint64
	actionLost, readLost                              atomic.Bool
	pauseFrameSeen                                    atomic.Bool
	natural, withdrawPending, loseCancel              bool
	withdrawCancel, moveEvidencePin                   bool
	withdrawOnTerminal, driftAtReturn                 bool
	loseIdlePin                                       bool
}

func newStopJoinFixture(t *testing.T) *stopJoinFixture {
	t.Helper()
	f := newDeliveryClaimFixture(t, true)
	lead, err := f.reciprocalLead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dotdir := filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	dir := filepath.Join(dotdir, "sessions", lead.Owner.SessionID)
	h := &stopJoinFixture{
		deliveryClaimFixture: f, t: t, target: f.reciprocalStopTarget(),
		store:  stop.Store{Root: f.server.config.UserStateRoot},
		host:   f.server.snajpagentHistory.services.protected.host.(*protectedHistoryHostFixture),
		dotdir: dotdir, executable: filepath.Join(f.server.config.PackageRoot, "bin", "snajpagent"),
		directory: dir, journal: filepath.Join(dir, "journal.bin"), helperLog: filepath.Join(t.TempDir(), "helper.log"),
		pauseIssue: make(chan stop.Intent, 1), cancelIssue: make(chan stop.Intent, 1),
	}
	h.bound.Store(17)
	for _, path := range []string{h.directory, filepath.Dir(h.executable)} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(h.journal, make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	h.helper("")
	h.access = snajpagentStopAccess{
		host: h.host, connect: h.connect, journal: h.openJournal, idlePin: h.openIdlePin,
		readLifetime: t.Context(), actionLifetime: t.Context(), recoveryLifetime: t.Context(),
		read: func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if h.readLost.Load() {
				return SnajpagentReceiptAdmission{}, stop.ErrHeld
			}
			return f.admit(ctx, scope)
		},
		action: func(ctx context.Context, target stop.Target) error {
			if target != h.target || h.actionLost.Load() {
				return stop.ErrHeld
			}
			saved, err := h.store.Load(h.target.Execution.Conversation)
			if err == nil && !h.pauseIssued && saved.Pause.Stage == stop.Issued {
				h.pauseIssued = true
				h.pauseIssue <- saved
			}
			if err == nil && !h.cancelIssued && saved.Cancel.Stage == stop.Issued {
				h.cancelIssued = true
				h.cancelIssue <- saved
			}
			return ctx.Err()
		},
		recover: func(ctx context.Context, target stop.Target) error {
			if target != h.target {
				return stop.ErrConflict
			}
			return ctx.Err()
		},
		mode: func(ctx context.Context, current sessionlaunch.LeadCustody, group string) error {
			h.modeChecks++
			if current.Host != lead.Host || current.Running != lead.Running || current.Worker != lead.Worker ||
				current.Owner != lead.Owner || current.Phase != sessionlaunch.InputProved ||
				!h.sourceMatches(h.dotdir, h.executable, current.Owner, group) {
				return stop.ErrConflict
			}
			return ctx.Err()
		},
		qualify: func(ctx context.Context, path string) error {
			h.qualification++
			if path != h.executable {
				return stop.ErrConflict
			}
			return ctx.Err()
		},
	}
	return h
}

func (f *stopJoinFixture) helper(beforeReply string) {
	f.t.Helper()
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		f.t.Fatal(err)
	}
	ruby, err = filepath.Abs(ruby)
	if err != nil {
		f.t.Fatal(err)
	}
	script := fmt.Sprintf(`#!%s
require "json"
abort unless ARGV == ["--internal-stop-evidence-v1", %q, %q]
req = JSON.parse(STDIN.read)
kind = req["turn_id"] ? "terminal" : "chain"
File.open(%q, "a") { |f| f.puts("#{kind} #{req["from"]["seq"]}:#{req["through"]["seq"]}") }
%s
reply = req.merge("type" => "verified", "session_id" => ARGV[2])
if turn = reply.delete("turn_id")
  natural = req["through"]["seq"] == 24
  reply["terminal"] = {"turn_id" => turn, "kind" => natural ? "turn_completed" : "turn_interrupted",
    "sequence" => 22, "origin" => natural ? "" : "user", "reason" => natural ? "" : "cancelled"}
end
puts JSON.generate(reply)
`, ruby, f.dotdir, f.target.Owner.SessionID, f.helperLog, beforeReply)
	if err := os.WriteFile(f.executable, []byte(script), 0700); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stopJoinFixture) state() sessionview.State {
	seq := f.bound.Load()
	state := sessionview.State{
		Sequence: seq, End: seq * 100, SHA256: planDigest(fmt.Sprint(seq)), Schema: 4, Active: seq < 23, ManagedNewOffV1: true,
		ActiveGoals: sessionview.ActiveGoals{Owner: snajpagentStopIdentity(f.target), GoalSetRevision: 19},
	}
	if seq == 17 {
		state.ActiveGoals.GoalSetRevision, state.ActiveGoals.ActiveGoalCount = 15, 2
	}
	if seq == 21 {
		state.ActiveGoals.GoalSetRevision, state.ActiveGoals.ActiveGoalCount = 21, 1
	}
	if state.Active {
		state.ActiveTurnID, state.ActiveGoals.TurnID = stopFixtureTurn, stopFixtureTurn
	}
	return state
}

func (f *stopJoinFixture) sourceMatches(dotdir, executable string, owner ownerlaunch.Owner, group string) bool {
	return dotdir == f.dotdir && executable == f.executable && owner == f.target.Owner &&
		strings.HasPrefix(group, "/system.slice/workspace-snajpagent-session@")
}

func (f *stopJoinFixture) openJournal(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*os.File, *os.File, sessionview.State, func(context.Context) error, error) {
	if !f.sourceMatches(dotdir, executable, owner, group) {
		return nil, nil, sessionview.State{}, nil, stop.ErrConflict
	}
	directory, err := os.Open(f.directory)
	if err != nil {
		return nil, nil, sessionview.State{}, nil, err
	}
	journal, err := os.Open(f.journal)
	if err != nil {
		directory.Close()
		return nil, nil, sessionview.State{}, nil, err
	}
	f.files = append(f.files, directory, journal)
	f.opens++
	state := f.state()
	return directory, journal, state, func(ctx context.Context) error {
		f.rechecks++
		if f.withdrawOnTerminal && !state.Active {
			f.readLost.Store(true)
		}
		if f.moveEvidencePin {
			f.bound.Add(1)
		}
		if f.state() != state {
			return stop.ErrHeld
		}
		return ctx.Err()
	}, ctx.Err()
}

func (f *stopJoinFixture) openIdlePin(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
	if !f.sourceMatches(dotdir, executable, owner, group) {
		return snajpagentDirectPin{}, stop.ErrConflict
	}
	f.pins++
	state := f.state()
	return snajpagentDirectPin{initial: state, close: func() { f.pinCloses++ },
		observe: func(ctx context.Context) (sessionview.State, error) {
			f.pinChecks++
			if f.loseIdlePin {
				return sessionview.State{}, stop.ErrHeld
			}
			if f.driftAtReturn {
				f.bound.Add(1)
			}
			return f.state(), ctx.Err()
		}}, ctx.Err()
}

func (f *stopJoinFixture) connect(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
	if !f.sourceMatches(dotdir, executable, owner, group) || len(f.roles) == 0 {
		f.t.Error("unexpected native connection or source")
		return nil, nil, stop.ErrConflict
	}
	role := f.roles[0]
	f.roles = f.roles[1:]
	socket, done := startSnajpagentInitialInputPeer(f.t, func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
			"features": []string{"observe", "control", "receipts", sessionview.GoalPauseCapability, "cancel_turn", sessionview.DirectSubmitCapability},
		}); err != nil {
			return err
		}
		switch role {
		case "state":
			state := f.state()
			if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"schema": 4, "seq": state.Sequence, "end": state.End, "sha256": state.SHA256,
				"active": state.Active, "active_turn_id": stopFixtureTurnValue(state),
				"active_goal_count": state.ActiveGoals.ActiveGoalCount, "goal_set_revision": state.ActiveGoals.GoalSetRevision,
				"managed_new_off_v1": 1,
				"provider":           "gateway", "model": "fixture", "effort": "low", "service_tier": "",
			}}); err != nil {
				return err
			}
		case "busy":
			if err := w.exchange(initialInputFrame{"type": "reserve"},
				initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
				return err
			}
		case "pause", "pause-no-frame", "cancel", "cancel-no-frame":
			if err := (snajpagentDirectFixture{}).bindWire(w); err != nil {
				return err
			}
			switch role {
			case "pause":
				return f.pauseFrame(w)
			case "cancel":
				return f.cancelFrame(w)
			case "cancel-no-frame":
				f.bound.Store(21)
			}
		case "lookup-cancel", "lookup-pause":
			return f.lookup(w, role)
		default:
			return fmt.Errorf("unknown fixture connection role %q", role)
		}
		return w.closed()
	})
	f.peers = append(f.peers, done)
	client, err := sessionview.Dial(ctx, socket, snajpagentStopIdentity(f.target))
	return client, func(ctx context.Context) error { return ctx.Err() }, err
}

func stopFixtureTurnValue(state sessionview.State) any {
	if state.Active {
		return state.ActiveTurnID
	}
	return nil
}

func (f *stopJoinFixture) pauseFrame(w *initialInputWirePeer) error {
	var saved stop.Intent
	select {
	case saved = <-f.pauseIssue:
	case <-time.After(5 * time.Second):
		return errors.New("pause did not observe its synced issue")
	}
	expected := initialInputFrame{"session": f.target.Owner.SessionID, "instance": f.target.Owner.InstanceID,
		"turn_id": stopFixtureTurn, "goal_set_revision": float64(15)}
	want := initialInputFrame{"type": sessionview.GoalPauseCapability, "id": saved.PauseID, "generation": float64(stopFixtureGeneration),
		"session": f.target.Owner.SessionID, "instance": f.target.Owner.InstanceID,
		"turn_id": stopFixtureTurn, "goal_set_revision": float64(15)}
	if err := w.expect(want); err != nil {
		return err
	}
	f.pauseFrameSeen.Store(true)
	reply := initialInputFrame{"type": "result", "id": saved.PauseID, "operation": sessionview.GoalPauseCapability, "expected": expected}
	if f.withdrawPending {
		f.actionLost.Store(true)
		reply["status"] = "pending"
	} else {
		f.bound.Store(20)
		if f.natural {
			f.bound.Store(24)
		}
		reply["status"], reply["draft_cleared"], reply["paused_count"] = "committed", 0, 2
		reply["active_goal_count"], reply["goal_set_revision"] = 0, 19
		reply["watermark"] = initialInputFrame{"seq": 20, "end": 2000, "sha256": planDigest("20")}
	}
	if err := w.reply(reply); err != nil {
		return err
	}
	return w.closed()
}

func (f *stopJoinFixture) cancelFrame(w *initialInputWirePeer) error {
	var saved stop.Intent
	select {
	case saved = <-f.cancelIssue:
	case <-time.After(5 * time.Second):
		return errors.New("cancel did not observe its synced issue")
	}
	if saved.Cancel.From.Sequence != 20 {
		return fmt.Errorf("cancel lost its bound: %+v", saved.Cancel.From)
	}
	want := initialInputFrame{"type": "cancel_turn", "id": saved.CancelID, "generation": float64(stopFixtureGeneration), "turn_id": stopFixtureTurn}
	if err := w.expect(want); err != nil {
		return err
	}
	f.bound.Store(23)
	if f.loseCancel {
		return nil
	}
	if f.withdrawCancel {
		f.actionLost.Store(true)
	}
	if err := w.reply(stopFixtureCancelResult(saved.CancelID)); err != nil {
		return err
	}
	return w.closed()
}

func stopFixtureCancelResult(id string) initialInputFrame {
	return initialInputFrame{"type": "result", "id": id, "status": "committed", "turn_id": stopFixtureTurn,
		"seq": 21, "event": "turn_cancel_requested", "draft_cleared": 0}
}

func (f *stopJoinFixture) lookup(w *initialInputWirePeer, role string) error {
	saved, err := f.store.Load(f.target.Execution.Conversation)
	if err != nil {
		return err
	}
	id := saved.CancelID
	reply := stopFixtureCancelResult(id)
	if role == "lookup-pause" {
		id = saved.PauseID
		reply = initialInputFrame{"type": "result", "id": id, "status": "unknown"}
	}
	if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, reply); err != nil {
		return err
	}
	return w.closed()
}

func (f *stopJoinFixture) run(ctx context.Context, operation string, roles ...string) (stop.Outcome, error) {
	f.t.Helper()
	f.roles = roles
	var outcome stop.Outcome
	err := func() (err error) {
		transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
		if err != nil {
			return err
		}
		defer release()
		open := inputdelivery.OpenManaged
		if operation == "" && !f.storeCreated {
			open = inputdelivery.CreateManaged
		}
		gateCalls := 0
		gate := func(ctx context.Context, run func() error) error {
			gateCalls++
			if err := f.server.requireRegisteredWorkspace(ctx, transition); err != nil {
				return err
			}
			return run()
		}
		var store *inputdelivery.ManagedStore
		if f.access.provision.StoreVersion == 2 {
			store, err = inputdelivery.OpenProvisionedManaged(ctx, f.server.config.UserStateRoot, f.access.provision, gate)
		} else {
			store, err = open(ctx, f.server.config.UserStateRoot, f.server.config.Workspace, gate)
		}
		if err != nil {
			return err
		}
		f.storeCreated = true
		defer func() { err = errors.Join(err, store.Close(context.WithoutCancel(ctx))) }()
		before := gateCalls
		access := f.access
		access.transition, access.store = transition, store
		if operation == "" {
			outcome, err = f.server.stopSnajpagentLead(ctx, f.target, access)
		} else {
			outcome, err = f.server.reconcileSnajpagentStop(ctx, f.target, operation, access)
		}
		f.claimReads = gateCalls - before
		if _, statErr := transition.Stat(); statErr != nil {
			f.t.Errorf("Stop closed the borrowed transition: %v", statErr)
		}
		return err
	}()
	for _, done := range f.peers {
		awaitInitialInputPeer(f.t, done)
	}
	f.peers = nil
	if len(f.roles) != 0 {
		f.t.Errorf("unreached native connections: %v", f.roles)
	}
	for _, fd := range f.files {
		if _, err := fd.Stat(); !errors.Is(err, os.ErrClosed) {
			f.t.Errorf("Stop evidence retained an input descriptor: %v", err)
		}
	}
	f.files = nil
	return outcome, err
}

func TestSnajpagentV2StopClaimsDirectoryPublication(t *testing.T) {
	for _, mode := range []string{"first Stop", "rollover", "selection first"} {
		t.Run(mode, func(t *testing.T) {
			f := newStopJoinFixture(t)
			ctx := t.Context()
			err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
				f.access.provision = store.scope
				if mode != "selection first" {
					return nil
				}
				_, release, err := f.server.lockSnajpagentWriterClaims(ctx, store, unix.LOCK_EX)
				if err != nil {
					return err
				}
				defer release()
				ref := f.target.Execution.Conversation
				ref.Session.Slug = "2026-12-11-other"
				seedSnajpagentSelection(t, ctx, store.managed, ref, f.target.Owner, managedTestRequestID, strings.Repeat("e", 32), false)
				return store.managed.Close(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "selection first" {
				if _, err := f.run(ctx, "", "state"); !errors.Is(err, errSnajpagentDeliveryClaimCollision) {
					t.Fatalf("pending selection did not hold fresh Stop: %v", err)
				}
				if _, err := f.store.ReadCurrent(f.target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("held Stop published an intent: %v", err)
				}
			} else {
				if mode == "rollover" {
					if err := os.MkdirAll(f.stopDir, 0700); err != nil {
						t.Fatal(err)
					}
					writeDeliveryClaimStop(t, f.deliveryClaimFixture, true)
					prior, err := f.store.ReadCurrent(f.target)
					if err != nil {
						t.Fatal(err)
					}
					f.access.predecessor = &prior
					f.access.selection = &stop.Selected{OperationID: strings.Repeat("d", 32),
						Authorize: func(ctx context.Context, got *stop.Intent, _ sessionview.State) error {
							if got == nil || *got != prior {
								return stop.ErrConflict
							}
							return ctx.Err()
						}}
				}
				action := f.access.action
				var heldBeforeSave, heldAfterSave, releasedBeforeControl bool
				f.access.action = func(ctx context.Context, target stop.Target) error {
					intent, err := f.store.ReadCurrent(target)
					probe := probeSnajpagentClaimsExclusive(f.server)
					busy := errors.Is(probe, unix.EWOULDBLOCK)
					predecessor := f.access.predecessor
					if errors.Is(err, os.ErrNotExist) || (err == nil && predecessor != nil && intent == *predecessor) {
						heldBeforeSave = heldBeforeSave || busy
					} else if err == nil && busy {
						heldAfterSave = true
					} else if err == nil && probe == nil && !f.pauseIssued {
						releasedBeforeControl = true
					}
					return action(ctx, target)
				}
				outcome, err := f.run(ctx, "", "state", "pause", "state", "cancel", "state", "state")
				if err != nil || !outcome.Result.Complete() || !heldBeforeSave || !heldAfterSave || !releasedBeforeControl {
					t.Fatalf("Stop lock across intent publication: before=%t after=%t released=%t, %v",
						heldBeforeSave, heldAfterSave, releasedBeforeControl, err)
				}
			}
			if err := probeSnajpagentClaimsExclusive(f.server); err != nil {
				t.Fatalf("Stop leaked its directory lease: %v", err)
			}
		})
	}
}

func TestSnajpagentStopJoinsOriginalActiveOutcome(t *testing.T) {
	for _, outcome := range []string{"interrupted", "natural", "stale-final-idle", "advanced during final admission", "lost final pin"} {
		t.Run(outcome, func(t *testing.T) {
			f := newStopJoinFixture(t)
			f.natural, f.driftAtReturn = outcome == "natural", outcome == "stale-final-idle"
			f.loseIdlePin = outcome == "lost final pin"
			if outcome == "interrupted" {
				f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
					return fresh, delayProtectedHostInspect(ctx)
				}
			}
			roles := []string{"state", "pause", "state", "cancel", "state", "state"}
			wantLog := "chain 17:20\nchain 20:20\nchain 20:20\nterminal 17:23\nchain 20:23\nchain 23:23\n"
			if f.natural {
				roles = []string{"state", "pause", "state", "state"}
				wantLog = "chain 17:20\nchain 20:24\nterminal 17:24\nchain 20:24\nchain 24:24\n"
			}
			admit := f.access.action
			checked, advanced := false, false
			f.access.action = func(ctx context.Context, target stop.Target) error {
				if !checked {
					checked = true
					if outcome == "interrupted" {
						probe, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
						f.requireFreshSendHeld(probe)
						cancel()
					}
					probe, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
					defer cancel()
					ref := target.Execution.Conversation
					ref.NativeID = ""
					if release, err := f.reciprocalStopLock(probe, ref); err == nil {
						release()
						t.Error("Stop did not hold the conversation exclusion")
					}
				}
				if err := admit(ctx, target); err != nil {
					return err
				}
				if outcome == "advanced during final admission" && f.pins == 1 && !advanced {
					f.bound.Add(1)
					advanced = true
				}
				return nil
			}
			result, err := f.run(t.Context(), "", roles...)
			saved, readErr := f.store.Load(f.target.Execution.Conversation)
			if readErr != nil || saved.Target != f.target || saved.Pause.Receipt.PausedCount != 2 ||
				saved.FinalIdle.Sequence == 0 || !checked {
				t.Fatalf("durable original record = %+v, %v", saved, readErr)
			}
			if outcome == "advanced during final admission" && !advanced {
				t.Fatal("the last action admission did not advance the original owner")
			}
			if f.driftAtReturn || advanced || f.loseIdlePin {
				if !errors.Is(err, stop.ErrHeld) || result != (stop.Outcome{}) {
					t.Fatalf("stale completion was returned: %+v, %v", result, err)
				}
			} else if err != nil || result.OperationID != saved.OperationID || !result.Result.Complete() ||
				result.Result.Interrupted == f.natural {
				t.Fatalf("original outcome = %+v, %v", result, err)
			}
			if f.natural {
				if saved.Cancel.Stage != stop.Unissued || saved.Terminal.Kind != stop.TurnCompleted {
					t.Fatalf("natural ending was not kept separate: %+v", saved)
				}
			} else if saved.Cancel.Receipt.Sequence != 21 || saved.Terminal.Kind != stop.TurnInterrupted || saved.Terminal.Sequence != 22 {
				t.Fatalf("interrupted outcome lacks exact evidence: %+v", saved)
			}
			log, logErr := os.ReadFile(f.helperLog)
			wantHelpers := strings.Count(wantLog, "\n")
			wantWorkers, wantInspects := int32(32), int32(4)
			if f.natural {
				wantWorkers, wantInspects = 25, 3
			}
			if logErr != nil || string(log) != wantLog || f.opens != wantHelpers ||
				f.rechecks != wantHelpers || f.pins != 1 || f.pinChecks != 1 || f.pinCloses != 1 || f.claimReads != 2 ||
				f.host.inspections.Load() != wantWorkers || f.host.hostInspects.Load() != wantInspects {
				t.Fatalf("unexpected work: helper log %q (%v), opened/rechecked %d/%d, idle pins open/check/close %d/%d/%d, worker exchanges %d, host inspections %d, claim reads %d",
					log, logErr, f.opens, f.rechecks, f.pins, f.pinChecks, f.pinCloses, f.host.inspections.Load(), f.host.hostInspects.Load(), f.claimReads)
			}
			f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
			if outcome == "interrupted" {
				f.requireFreshSendHeld(t.Context())
			}
			t.Logf("host inspections %d, worker exchanges %d, native sockets %d, helper children %d, exact claim reads %d, mode checks %d",
				f.host.hostInspects.Load(), f.host.inspections.Load(), len(roles), f.opens, f.claimReads, f.modeChecks)
		})
	}
}

func TestSnajpagentStopHoldsOnGrantLossDuringFinalIdleObservation(t *testing.T) {
	for _, grant := range []string{"read", "action", "recovery"} {
		t.Run(grant, func(t *testing.T) {
			f := newStopJoinFixture(t)
			lifetime, revoke := context.WithCancel(t.Context())
			defer revoke()
			switch grant {
			case "read":
				f.access.readLifetime = lifetime
			case "action":
				f.access.actionLifetime = lifetime
			case "recovery":
				f.access.recoveryLifetime = lifetime
			}
			roles := []string{"state", "pause", "state", "cancel", "state", "state"}
			operation := ""
			if grant == "recovery" {
				completed, err := f.run(t.Context(), "", roles...)
				if err != nil || !completed.Result.Complete() {
					t.Fatalf("seed Stop did not complete: %+v, %v", completed, err)
				}
				operation, roles = completed.OperationID, []string{"state"}
				f.access.action = nil
			}
			recoveryLost := false
			recover := f.access.recover
			f.access.recover = func(ctx context.Context, target stop.Target) error {
				if recoveryLost {
					return stop.ErrHeld
				}
				return recover(ctx, target)
			}
			var before stop.Intent
			atCut, advanced := false, false
			open := f.access.idlePin
			f.access.idlePin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
				pin, err := open(ctx, dotdir, executable, owner, group)
				if err != nil {
					return pin, err
				}
				observe := pin.observe
				pin.observe = func(ctx context.Context) (sessionview.State, error) {
					atCut = true
					var err error
					before, err = f.store.Load(f.target.Execution.Conversation)
					if err != nil {
						return sessionview.State{}, err
					}
					switch grant {
					case "read":
						f.readLost.Store(true)
					case "action":
						f.actionLost.Store(true)
					case "recovery":
						recoveryLost = true
					}
					revoke()
					state, err := observe(ctx)
					advanced = state != pin.initial
					return state, err
				}
				return pin, nil
			}
			observations := f.pinChecks
			result, err := f.run(t.Context(), operation, roles...)
			saved, readErr := f.store.Load(f.target.Execution.Conversation)
			if !atCut || advanced || f.pinChecks != observations+1 || readErr != nil ||
				saved != before || saved.FinalIdle.Sequence != 23 || saved.Cancel.Receipt.Sequence != 21 {
				t.Fatalf("pin cut or historical evidence changed: observed %t, advanced %t, reads %d, saved %+v, %v",
					atCut, advanced, f.pinChecks-observations, saved, readErr)
			}
			if !errors.Is(err, stop.ErrHeld) || result != (stop.Outcome{}) {
				t.Errorf("withdrawn %s grant returned a successful result: %+v, %v", grant, result, err)
			}

			// A later reader has its own recovery admission. A different
			// operation cannot inherit the saved bound or reach the peer.
			f.access.idlePin = open
			f.readLost.Store(false)
			recoveryLost = false
			f.access.action = nil
			f.access.readLifetime, f.access.recoveryLifetime = t.Context(), t.Context()
			if result, err := f.run(t.Context(), strings.Repeat("a", 32)); !errors.Is(err, stop.ErrConflict) || result != (stop.Outcome{}) {
				t.Fatalf("foreign operation inherited completion: %+v, %v", result, err)
			}
			result, err = f.run(t.Context(), saved.OperationID, "state")
			settled, readErr := f.store.Load(f.target.Execution.Conversation)
			if err != nil || !result.Result.Complete() || result.OperationID != saved.OperationID ||
				readErr != nil || settled != saved || f.claimReads != 0 {
				t.Fatalf("passive original recovery changed evidence: %+v, %v, saved %+v, %v", result, err, settled, readErr)
			}
		})
	}
}

// Exercise the actual direct entry with an unclaimed logical key. Reaching
// selection or a native port would falsify the retained Stop fence.
func (f *stopJoinFixture) requireFreshSendHeld(ctx context.Context) {
	f.t.Helper()
	transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		f.t.Fatal(err)
	}
	defer release()
	row := managedLeadReservation(f.claim)
	intent := snajpagentDirectIntent{Recipient: f.claim.Recipient, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
		Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier)}
	issue := &snajpagentDirectIssue{RequestID: f.claim.RequestID, host: f.host,
		action: func(context.Context, snajpagentDirectIntent) error {
			f.t.Error("fresh Send reached action admission while suppressed")
			return sessionlaunch.ErrHeld
		},
		selection: func(context.Context, snajpagentDirectIntent, ownerlaunch.JournalSnapshot, sessionview.State) error {
			f.t.Error("fresh Send reached selection while suppressed")
			return sessionlaunch.ErrHeld
		}}
	result, err := f.server.deliverSnajpagentDirect(ctx, intent,
		snajpagentDirectAccess{Transition: transition, Owner: f.claim.Owner, Read: f.admit}, issue)
	if result.Outcome != backend.Unknown || !errors.Is(err, sessionlaunch.ErrHeld) && !errors.Is(err, context.DeadlineExceeded) {
		f.t.Fatalf("fresh Send crossed Stop suppression: %+v, %v", result, err)
	}
}

func TestSnajpagentStopRequiresPairedModeAndSoleIntent(t *testing.T) {
	for _, mode := range []string{"mode absent", "missing on cold lookup", "extra before publication", "missing after issue", "replaced after issue", "extra after issue", "mode withdrawn after issue"} {
		t.Run(mode, func(t *testing.T) {
			f := newStopJoinFixture(t)
			switch mode {
			case "mode absent":
				f.access.mode = nil
			case "extra before publication":
				if err := os.MkdirAll(f.stopDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.stopDir, "other"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var roles []string
			tampered := false
			if strings.HasSuffix(mode, "after issue") {
				roles = []string{"state", "pause-no-frame"}
				action := f.access.action
				f.access.action = func(ctx context.Context, target stop.Target) error {
					if err := action(ctx, target); err != nil {
						return err
					}
					if !f.pauseIssued || tampered {
						return nil
					}
					tampered = true
					names, err := os.ReadDir(f.stopDir)
					if err != nil || len(names) != 1 {
						t.Fatalf("issued Stop slot = %v, %v", names, err)
					}
					path := filepath.Join(f.stopDir, names[0].Name())
					switch mode {
					case "missing after issue":
						err = os.Remove(path)
					case "replaced after issue":
						var saved stop.Intent
						saved, err = f.store.Load(target.Execution.Conversation)
						if err == nil {
							saved.OperationID = strings.Repeat("a", 32)
							var raw []byte
							raw, err = json.Marshal(saved)
							if err == nil {
								err = os.WriteFile(path, raw, 0600)
							}
						}
					case "extra after issue":
						err = os.WriteFile(filepath.Join(f.stopDir, "other"), nil, 0600)
					}
					if err != nil {
						t.Fatal(err)
					}
					return nil
				}
			}
			if mode == "mode withdrawn after issue" {
				check := f.access.mode
				f.access.mode = func(ctx context.Context, lead sessionlaunch.LeadCustody, group string) error {
					if tampered {
						return stop.ErrHeld
					}
					return check(ctx, lead, group)
				}
			}
			var operation string
			if mode == "missing on cold lookup" {
				if err := f.withManagedStoreTransition(t.Context(), unix.LOCK_SH, true,
					func(*os.File, *inputdelivery.ManagedStore) error { return nil }); err != nil {
					t.Fatal(err)
				}
				operation = strings.Repeat("a", 32)
			}
			result, err := f.run(t.Context(), operation, roles...)
			if !errors.Is(err, stop.ErrHeld) || result != (stop.Outcome{}) ||
				tampered != (len(roles) != 0) || f.opens != 0 || f.pins != 0 {
				t.Fatalf("invalid suppression reached Stop: %+v, %v, after issue %t", result, err, tampered)
			}
			if tampered && mode != "missing after issue" {
				saved, err := f.store.Load(f.target.Execution.Conversation)
				if err != nil || saved.Pause.Stage != stop.Issued || saved.Pause.Receipt != (sessionview.GoalPauseReceipt{}) ||
					saved.Cancel.Stage != stop.Unissued {
					t.Fatalf("invalid suppression changed the issued prefix: %+v, %v", saved, err)
				}
			}
		})
	}
}

func TestSnajpagentStopHoldsAfterRuntimeLockReplacement(t *testing.T) {
	f := newStopJoinFixture(t)
	path := filepath.Join(f.server.config.AuthorityDir, f.target.Execution.Conversation.Session.Slug+".lock")
	priorPath := filepath.Join(t.TempDir(), "original.lock")
	action := f.access.action
	replaced := false
	f.access.action = func(ctx context.Context, target stop.Target) error {
		if err := action(ctx, target); err != nil {
			return err
		}
		if f.pauseIssued && !replaced {
			if err := os.Rename(path, priorPath); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			replaced = true
		}
		return nil
	}
	result, err := f.run(t.Context(), "", "state", "pause-no-frame")
	saved, readErr := f.store.Load(f.target.Execution.Conversation)
	if !replaced || !errors.Is(err, stop.ErrHeld) || result != (stop.Outcome{}) || readErr != nil ||
		saved.Pause.Stage != stop.Issued || saved.Pause.Receipt != (sessionview.GoalPauseReceipt{}) ||
		saved.Cancel.Stage != stop.Unissued || f.opens != 0 || f.pins != 0 {
		t.Fatalf("runtime lock replacement did not hold the original issue: result %+v, %v, saved %+v, %v", result, err, saved, readErr)
	}
	prior, err := os.Open(priorPath)
	if err != nil {
		t.Fatal(err)
	}
	defer prior.Close()
	if err := unix.Flock(int(prior.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("Stop retained the original runtime lock: %v", err)
	}
}

func TestSnajpagentStopHoldsBeforeOrAfterDispatch(t *testing.T) {
	for _, mode := range []string{"post-sync withdrawal", "post-sync unit drift", "pending withdrawal", "CLI", "owner changed", "provider held", "qualification held"} {
		t.Run(mode, func(t *testing.T) {
			f := newStopJoinFixture(t)
			roles := []string{"state"}
			switch mode {
			case "post-sync unit drift":
				roles = append(roles, "pause-no-frame")
				f.host.inspect = func(ctx context.Context, n int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
					if n == 2 {
						intent, err := f.store.Load(f.target.Execution.Conversation)
						if err != nil || intent.Pause.Stage != stop.Issued {
							t.Errorf("host refresh preceded the durable Pause issue: %v, %v", intent.Pause.Stage, err)
						}
						fresh.MainPID++
					}
					return fresh, ctx.Err()
				}
			case "post-sync withdrawal":
				roles = append(roles, "pause-no-frame")
				action := f.access.action
				f.access.action = func(ctx context.Context, target stop.Target) error {
					if intent, err := f.store.Load(target.Execution.Conversation); err == nil && intent.Pause.Stage == stop.Issued {
						f.actionLost.Store(true)
					}
					return action(ctx, target)
				}
			case "pending withdrawal":
				f.withdrawPending = true
				roles = append(roles, "pause")
			case "CLI":
				roles = append(roles, "busy")
			case "owner changed":
				connect := f.access.connect
				f.access.connect = func(ctx context.Context, dir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
					client, recheck, err := connect(ctx, dir, executable, owner, group)
					f.host.replaced.Store(true)
					return client, recheck, err
				}
			case "provider held":
				if err := os.MkdirAll(f.provider, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.provider, "retained"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "qualification held":
				f.access.qualify = func(context.Context, string) error { return stop.ErrHeld }
			}
			result, err := f.run(t.Context(), "", roles...)
			if err == nil || result.Result.Complete() || f.opens != 0 || f.pins != 0 {
				t.Fatalf("failed boundary proceeded: %+v, %v, helpers %d, pins %d", result, err, f.opens, f.pins)
			}
			saved, readErr := f.store.Load(f.target.Execution.Conversation)
			switch mode {
			case "provider held", "qualification held", "owner changed":
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("refused preflight saved a record: %v", readErr)
				}
			default:
				if readErr != nil || saved.Cancel.Stage != stop.Unissued || saved.FinalIdle != (stop.Bound{}) {
					t.Fatalf("unexpected durable hold: %+v, %v", saved, readErr)
				}
			}
			switch mode {
			case "pending withdrawal":
				if result != (stop.Outcome{}) || saved.Pause.Stage != stop.Issued || saved.Pause.Receipt.Status != sessionview.Pending {
					t.Fatalf("withdrawn Stop reply lost exact pending evidence: %+v, %+v", result, saved.Pause)
				}
				if result, err := f.run(t.Context(), saved.OperationID, "lookup-pause"); !errors.Is(err, stop.ErrHeld) || result.Result.Complete() {
					t.Fatalf("passive miss reported success: %+v, %v", result, err)
				}
				current, err := f.store.Load(f.target.Execution.Conversation)
				if err != nil || current.Pause.Receipt != saved.Pause.Receipt || current.Cancel.Stage != stop.Unissued {
					t.Fatalf("passive miss weakened the original evidence: %+v, %v", current, err)
				}
			case "post-sync withdrawal", "post-sync unit drift":
				if result != (stop.Outcome{}) || saved.Pause.Stage != stop.Issued || saved.Pause.Receipt.Status != "" {
					t.Fatalf("issue was lost or frame was sent after withdrawal: %+v, %+v", result, saved.Pause)
				}
				if mode == "post-sync unit drift" && f.host.hostInspects.Load() != 2 {
					t.Fatalf("post-sync hold made %d host inspections", f.host.hostInspects.Load())
				}
			case "CLI":
				if saved.Pause.Stage != stop.Unissued || saved.Pause.Problem != stop.ControllerHeld {
					t.Fatalf("controller contention changed the issue stage: %+v", saved.Pause)
				}
			}
		})
	}
}

func TestSnajpagentStopCancelledDuringInitialHostInspect(t *testing.T) {
	f := newStopJoinFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.host.inspect = func(proof context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		cancel()
		return fresh, proof.Err()
	}
	outcome, err := f.run(ctx, "")
	_, savedErr := f.store.Load(f.target.Execution.Conversation)
	if err == nil || outcome != (stop.Outcome{}) || !errors.Is(savedErr, os.ErrNotExist) ||
		f.host.hostInspects.Load() != 1 || f.host.inspections.Load() != 0 || f.opens != 0 {
		t.Fatalf("cancelled host proof crossed Stop admission: %+v, %v, saved %v, host inspections %d, worker exchanges %d, children %d",
			outcome, err, savedErr, f.host.hostInspects.Load(), f.host.inspections.Load(), f.opens)
	}
}

func TestSnajpagentStopRecoversLostCancelOnlyByOriginalLookup(t *testing.T) {
	f := newStopJoinFixture(t)
	f.loseCancel, f.withdrawOnTerminal = true, true
	outcome, err := f.run(t.Context(), "", "state", "pause", "state", "cancel", "state")
	saved, readErr := f.store.Load(f.target.Execution.Conversation)
	if err == nil || outcome != (stop.Outcome{}) || readErr != nil || saved.Cancel.Stage != stop.Issued ||
		saved.Terminal.Kind != "" || saved.Pause.Stage != stop.Resolved || f.opens != 4 {
		t.Fatalf("lost reply or withdrawal was weakened: %+v, %v, saved %+v, %v; helpers %d", outcome, err, saved, readErr, f.opens)
	}
	f.readLost.Store(false)
	f.withdrawOnTerminal = false
	f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
	if outcome, err := f.run(t.Context(), strings.Repeat("a", 32)); !errors.Is(err, stop.ErrConflict) || outcome != (stop.Outcome{}) {
		t.Fatalf("foreign operation returned saved outcome: %+v, %v", outcome, err)
	}
	connect := f.access.connect
	recoverWithdrawn := false
	f.access.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		client, check, err := connect(ctx, dotdir, executable, owner, group)
		checks := 0
		return client, func(ctx context.Context) error {
			checks++
			if checks == 2 {
				recoverWithdrawn = true // The client has received the exact lookup reply.
			}
			return check(ctx)
		}, err
	}
	recover := f.access.recover
	f.access.recover = func(ctx context.Context, target stop.Target) error {
		if recoverWithdrawn {
			return stop.ErrHeld
		}
		return recover(ctx, target)
	}
	for _, operation := range []string{"", saved.OperationID} {
		recoverWithdrawn = false
		// In the action path still allow the exact receipt read. Withhold
		// the later child result, keeping the prior terminal proof empty.
		f.withdrawOnTerminal = operation == ""
		if operation != "" {
			f.access.action = nil
		}
		outcome, err = f.run(t.Context(), operation, "lookup-cancel")
		held, readErr := f.store.Load(f.target.Execution.Conversation)
		if !recoverWithdrawn || !errors.Is(err, stop.ErrHeld) || outcome != (stop.Outcome{}) ||
			readErr != nil || held.Cancel.Stage != stop.Issued || held.Cancel.Receipt != saved.Cancel.Receipt || held.Terminal != saved.Terminal {
			t.Fatalf("withdrawn lookup was retained or published: explicit %t, outcome %+v, %v, saved %+v, %v",
				operation != "", outcome, err, held, readErr)
		}
		f.readLost.Store(false)
	}

	f.access.connect = connect
	recoverCalls := 0
	f.access.recover = func(ctx context.Context, target stop.Target) error {
		recoverCalls++
		return recover(ctx, target)
	}
	inspects := f.host.hostInspects.Load()
	outcome, err = f.run(t.Context(), saved.OperationID, "lookup-cancel", "state")
	if err != nil || outcome.OperationID != saved.OperationID || !outcome.Result.Complete() || !outcome.Result.Interrupted || f.claimReads != 0 ||
		f.host.hostInspects.Load() != inspects+2 {
		t.Fatalf("original passive recovery failed: %+v, %v", outcome, err)
	}
	recovered, readErr := f.store.Load(f.target.Execution.Conversation)
	if readErr != nil || recovered.CancelID != saved.CancelID || recovered.Cancel.Receipt.Sequence != 21 ||
		recovered.Terminal.Sequence != 22 || recovered.FinalIdle.Sequence != 23 {
		t.Fatalf("recovered proof differed: %+v, %v", recovered, readErr)
	}
	if recoverCalls != 82 {
		t.Fatalf("passive recovery permission checks = %d, want 82", recoverCalls)
	}
	t.Logf("passive recovery permission checks %d", recoverCalls)
}

func TestSnajpagentStopModeWaitCannotCrossFrameOrReceiptAdmission(t *testing.T) {
	for _, cut := range []struct {
		name        string
		cancelReply bool
		withdrawAt  int
	}{
		{"early pause action loss", false, 1},
		{"trailing pause action loss", false, 3},
		{"early cancel read loss", true, 1},
		{"trailing cancel read loss", true, 2},
	} {
		t.Run(cut.name, func(t *testing.T) {
			f := newStopJoinFixture(t)
			early := cut.withdrawAt == 1
			roles := []string{"state", "pause-no-frame"}
			if cut.cancelReply {
				roles = []string{"state", "pause", "state", "cancel", "state"}
				if !early {
					roles = append(roles, "state")
				}
			} else if !early {
				roles = []string{"state", "pause"}
				f.withdrawPending = true
			}
			mode := f.access.mode
			atCut, revoked := 0, false
			f.access.mode = func(ctx context.Context, lead sessionlaunch.LeadCustody, group string) error {
				saved, err := f.store.Load(f.target.Execution.Conversation)
				if err == nil && (cut.cancelReply && saved.Cancel.Stage == stop.Issued && f.bound.Load() == 23 ||
					!cut.cancelReply && saved.Pause.Stage == stop.Issued && !f.pauseFrameSeen.Load()) {
					atCut++
					if atCut == cut.withdrawAt {
						// Time passes in qualification while the independently
						// supplied grant is withdrawn. Mode itself stays valid.
						revoked = true
						if cut.cancelReply {
							f.readLost.Store(true)
						} else {
							f.actionLost.Store(true)
						}
					}
				}
				return mode(ctx, lead, group)
			}
			outcome, err := f.run(t.Context(), "", roles...)
			saved, loadErr := f.store.Load(f.target.Execution.Conversation)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if revoked != early {
				t.Errorf("trailing mode wait after decisive grant: checks %d, withdrew grant %t, receipt statuses %q/%q",
					atCut, revoked, saved.Pause.Receipt.Status, saved.Cancel.Receipt.Status)
			}
			if early {
				if !errors.Is(err, stop.ErrHeld) || outcome != (stop.Outcome{}) ||
					cut.cancelReply && (saved.Cancel.Stage != stop.Issued || saved.Cancel.Receipt.Status != "") ||
					!cut.cancelReply && (saved.Pause.Stage != stop.Issued || saved.Pause.Receipt.Status != "") {
					t.Fatalf("withdrawn authority crossed the frame/receipt cut: %+v, %v, saved %+v", outcome, err, saved)
				}
			} else if cut.cancelReply {
				if err != nil || !outcome.Result.Complete() || saved.Cancel.Receipt.Status != sessionview.Committed {
					t.Fatalf("valid Cancel failed to settle: %+v, %v, saved %+v", outcome, err, saved)
				}
			} else if !errors.Is(err, stop.ErrHeld) || outcome != (stop.Outcome{}) || saved.Pause.Receipt.Status != sessionview.Pending {
				t.Fatalf("action-only loss did not retain the exact Pending reply: %+v, %v, saved %+v", outcome, err, saved)
			}
			t.Logf("mode checks at issue/reply cut %d, total %d", atCut, f.modeChecks)
		})
	}
}

func TestSnajpagentStopRetainsOnlyCurrentScopedEvidence(t *testing.T) {
	for _, mode := range []string{"goals changed under lease", "moving helper ceiling", "cancel reply withdrawal"} {
		t.Run(mode, func(t *testing.T) {
			f := newStopJoinFixture(t)
			roles := []string{"state", "pause"}
			switch mode {
			case "goals changed under lease":
				roles = append(roles, "state", "cancel-no-frame", "state", "state")
			case "moving helper ceiling":
				f.moveEvidencePin = true
			case "cancel reply withdrawal":
				roles = append(roles, "state", "cancel", "state")
				f.withdrawCancel = true
			}
			outcome, err := f.run(t.Context(), "", roles...)
			saved, readErr := f.store.Load(f.target.Execution.Conversation)
			if err == nil || readErr != nil || outcome.Result.Complete() || saved.FinalIdle != (stop.Bound{}) || f.pins != 0 {
				t.Fatalf("changed evidence became complete: %+v, %v, saved %+v, %v", outcome, err, saved, readErr)
			}
			switch mode {
			case "goals changed under lease":
				if saved.Cancel.Stage != stop.Unissued || saved.Conflict != stop.GoalStateChanged {
					t.Fatalf("changed goal revision was used for cancel: %+v", saved)
				}
			case "moving helper ceiling":
				if saved.Pause.Stage != stop.Issued || saved.Pause.Receipt != (sessionview.GoalPauseReceipt{}) || f.opens != 1 {
					t.Fatalf("unproved pause evidence was retained: %+v, helpers %d", saved, f.opens)
				}
			case "cancel reply withdrawal":
				if outcome != (stop.Outcome{}) || saved.Cancel.Receipt.Status != sessionview.Committed ||
					saved.Cancel.Receipt.Sequence != 21 {
					t.Fatalf("withdrawn reply was lost or published: %+v, saved %+v", outcome, saved)
				}
			}
		})
	}
}

func TestSnajpagentStopAbortsEvidenceChildAndReleasesLocks(t *testing.T) {
	f := newStopJoinFixture(t)
	pidFile := filepath.Join(t.TempDir(), "evidence.pid")
	f.helper(fmt.Sprintf("File.write(%q, Process.pid.to_s)\nsleep", pidFile))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	child := make(chan int, 1)
	go func() {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				if data, err := os.ReadFile(pidFile); err == nil {
					if pid, err := strconv.Atoi(string(data)); err == nil {
						child <- pid
						cancel()
						return
					}
				}
			case <-ctx.Done():
				child <- 0
				return
			}
		}
	}()
	outcome, err := f.run(ctx, "", "state", "pause")
	pid := <-child
	if err == nil || outcome != (stop.Outcome{}) || pid == 0 || !errors.Is(unix.Kill(pid, 0), unix.ESRCH) || f.opens != 1 || f.rechecks != 0 {
		t.Fatalf("cancel did not join the evidence child: %+v, %v, pid %d, opens %d, rechecks %d", outcome, err, pid, f.opens, f.rechecks)
	}
	probe, release, err := f.server.acquireTransitionContext(t.Context(), unix.LOCK_EX|unix.LOCK_NB)
	if err != nil || probe == nil {
		t.Fatalf("transition still held after abort: %v", err)
	}
	defer release()
	runtime, err := session.LockRuntimeExclusiveContext(t.Context(), f.server.config.AuthorityDir, f.target.Execution.Conversation.Session.Slug)
	if err != nil {
		t.Fatal(err)
	}
	runtime.Close()
	ref := f.target.Execution.Conversation
	ref.NativeID = ""
	destination, err := f.reciprocalStopLock(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	destination()
}

func TestProtectedSendFrontierChangesAtEqualStopWatermark(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	scope := f.directLanding(t)
	before := f.newestFrontier(t, scope)
	ref, owner := f.audience.handle.Conversation, f.host.owner
	store := stop.Store{Root: f.server.config.UserStateRoot}
	dir, err := store.RetainedDirectory(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: f.server, stopDir: dir,
		claim: snajpagentDeliveryClaim{Recipient: ref, Owner: owner}}, true)
	saved, err := store.Load(ref)
	if err != nil {
		t.Fatal(err)
	}
	// A no-op Stop can settle at exactly the W the browser had selected.
	bound := stop.Bound(f.directFixture(directHTTPText).intent.Frontier)
	saved.Initial, saved.FinalIdle, saved.Pause.Receipt.Watermark = bound, bound, bound
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	after := f.newestFrontier(t, scope)
	if before == after {
		t.Fatal("Stop at the same journal boundary retained the old Send frontier")
	}
	refused := f.post(t, scope, before, fmt.Sprintf(`{"message":%q,"clientUserMessageId":%q}`, directHTTPText,
		"00000000-0000-4000-8000-000000000057"), nil, nil)
	if refused.Code != http.StatusServiceUnavailable || f.pins.Load() != 1 || f.connects.Load() != 0 ||
		!strings.Contains(refused.Body.String(), `"code":"message_not_sent"`) {
		t.Fatalf("pre-Stop Send selection reached control or had unknown effect: %d %s", refused.Code, refused.Body)
	}
	if current, err := store.Load(ref); err != nil || current != saved {
		t.Fatalf("Send frontier modified the original settled Stop: %+v, %v", current, err)
	}
}

func TestSnajpagentStopAdmitsOnlyExactExplicitFollowup(t *testing.T) {
	f := newStopJoinFixture(t)
	ctx := t.Context()
	outcome, err := f.run(ctx, "", "state", "pause", "state", "cancel", "state", "state")
	if err != nil || !outcome.Result.Complete() {
		t.Fatalf("seed Stop did not settle: %+v, %v", outcome, err)
	}
	ref := f.target.Execution.Conversation
	saved, err := f.store.Load(ref)
	if err != nil {
		t.Fatal(err)
	}
	lead, err := f.reciprocalLead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = f.withManagedStore(ctx, false, func(transition *os.File, managed *inputdelivery.ManagedStore) error {
		runtime, err := session.LockExistingRuntimeSharedContext(ctx, f.server.config.AuthorityDir, ref.Session.Slug)
		if err != nil {
			return err
		}
		defer runtime.Close()
		release, err := f.server.lockSnajpagentDeliveryDestination(ctx, ref)
		if err != nil {
			return err
		}
		defer release()
		store := snajpagentDeliveryStore{managed: managed}
		settled, err := f.server.preflightSnajpagentDirectAfterStop(ctx, transition, store, lead, f.target.Execution, f.claim.RequestID)
		if err != nil {
			return err
		}
		want := stop.Settled{OperationID: saved.OperationID, PauseID: saved.PauseID, CancelID: saved.CancelID, FinalIdle: saved.FinalIdle,
			GoalSetRevision: saved.Pause.Receipt.GoalSetRevision}
		if settled != want {
			t.Fatalf("follow-up was not bound to retained Stop: %+v", settled)
		}
		state := sessionview.State{Sequence: saved.FinalIdle.Sequence, End: saved.FinalIdle.End, SHA256: saved.FinalIdle.SHA256,
			ActiveGoals: sessionview.ActiveGoals{GoalSetRevision: want.GoalSetRevision}}
		if !matchesSnajpagentDirectStop(state, settled) {
			t.Fatal("proved idle boundary did not admit deliberate follow-up")
		}
		stale := state
		stale.ActiveGoals.GoalSetRevision++
		if matchesSnajpagentDirectStop(stale, settled) {
			t.Fatal("a changed goal revision crossed Stop")
		}
		stale = state
		stale.Sequence++
		if matchesSnajpagentDirectStop(stale, settled) {
			t.Fatal("a changed journal boundary crossed Stop")
		}
		for _, id := range []string{saved.PauseID, saved.CancelID} {
			if _, err := f.server.preflightSnajpagentDirectAfterStop(ctx, transition, store, lead, f.target.Execution, id); !errors.Is(err, errSnajpagentDeliveryClaimCollision) {
				t.Fatalf("Stop request ID reused by a follow-up: %v", err)
			}
		}
		if err := f.server.checkSnajpagentWriterClaims(ctx, transition, store, lead, f.target.Execution, 3,
			f.target.Owner, f.claim.RequestID); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("other writer bypassed Stop: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if current, err := f.store.Load(ref); err != nil || current != saved {
		t.Fatalf("follow-up admission changed the original Stop: %+v, %v", current, err)
	}
}

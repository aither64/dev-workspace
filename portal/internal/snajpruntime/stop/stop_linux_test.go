package stop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const turn = "1234567890abcdef1234567890abcdef"

func TestStopOperationDeadlines(t *testing.T) {
	operation := strings.Repeat("a", 32)
	selection := Selected{OperationID: operation, Authorize: func(context.Context, *Intent, sessionview.State) error {
		t.Fatal("Stop continued after the lock refused")
		return ErrHeld
	}}
	for _, test := range []struct {
		name string
		want time.Duration
		run  func(Coordinator, context.Context, Target) (Outcome, error)
	}{
		{"stop", 15 * time.Second, Coordinator.Stop},
		{"reconcile", 15 * time.Second, func(c Coordinator, ctx context.Context, target Target) (Outcome, error) {
			return c.Reconcile(ctx, target, operation)
		}},
		{"selected", 30 * time.Second, func(c Coordinator, ctx context.Context, target Target) (Outcome, error) {
			return c.StartSelected(ctx, target, selection)
		}},
		{"selected recovery", 30 * time.Second, func(c Coordinator, ctx context.Context, target Target) (Outcome, error) {
			return c.ReconcileSelected(ctx, target, operation, true)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, turn, 0)
			var observed, checkedAt time.Time
			f.coordinator.Lock = func(ctx context.Context, _ agentbackend.ConversationRef) (func(), error) {
				checkedAt = time.Now()
				observed, _ = ctx.Deadline()
				return nil, ErrHeld
			}
			start := time.Now()
			if _, err := test.run(f.coordinator, t.Context(), f.target); !errors.Is(err, ErrHeld) ||
				observed.Before(start.Add(test.want)) || observed.After(checkedAt.Add(test.want)) {
				t.Fatalf("lock deadline = %v from start, want %v, error %v", observed.Sub(start), test.want, err)
			}
			earlier, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			deadline, _ := earlier.Deadline()
			if _, err := test.run(f.coordinator, earlier, f.target); !errors.Is(err, ErrHeld) || !observed.Equal(deadline) {
				t.Fatalf("lock deadline = %v, want caller deadline %v, error %v", observed, deadline, err)
			}
		})
	}
}

func fixtureTarget(t *testing.T) Target {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 125, StartTicks: 451, BootID: "12345678-9abc-4def-abcd-0123456789ab"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-12-stop", Incarnation: strings.Repeat("c", 64)},
		Backend: "snajpagent", Member: "lead", Incarnation: strings.Repeat("d", 64), NativeID: owner.SessionID,
	}
	return Target{Execution: agentbackend.ExecutionHandle{Conversation: ref, Generation: owner.InstanceID},
		Owner: owner, BindingRevision: 3, OriginalRoot: owner.SessionID}
}

func boundary(seq uint64) Bound {
	return Bound{Sequence: seq, End: seq * 100, SHA256: fmt.Sprintf("%064x", seq)}
}

type fixture struct {
	t              *testing.T
	coordinator    Coordinator
	target         Target
	lock           chan struct{}
	state          sessionview.State
	terminal       Terminal
	admitError     error
	acquireError   error
	badChain       bool
	pauseEffect    func(sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error)
	cancelEffect   func(sessionview.TurnRequest) (sessionview.TurnReceipt, error)
	pauseLookup    sessionview.GoalPauseReceipt
	cancelLookup   sessionview.TurnReceipt
	mutations      []string
	lookups        []string
	lease          bool
	released       bool
	closeErr       error
	beforeTerminal func()
}

func newFixture(t *testing.T, activeTurn string, goals uint64) *fixture {
	t.Helper()
	f := &fixture{t: t, target: fixtureTarget(t), lock: make(chan struct{}, 1)}
	f.lock <- struct{}{}
	f.setState(20, 17, goals, activeTurn)
	f.coordinator = Coordinator{
		Store: Store{Root: t.TempDir()},
		Lock: func(ctx context.Context, ref agentbackend.ConversationRef) (func(), error) {
			if !sameScope(ref, f.target.Execution.Conversation) {
				return nil, ErrConflict
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-f.lock:
				return func() { f.lock <- struct{}{} }, nil
			}
		},
		Admit: func(_ context.Context, t Target) error {
			if t != f.target {
				return ErrConflict
			}
			// A pending policy is allowed under this injected Stop grant.
			return f.admitError
		},
		Observe: func(_ context.Context, target Target) (sessionview.State, error) {
			if target != f.target {
				t.Error("observed another owner")
			}
			return f.state, nil
		},
		Acquire: func(_ context.Context, target Target) (Lease, error) {
			if target != f.target || f.lease {
				t.Error("invalid lease acquisition")
			}
			if f.acquireError != nil {
				return nil, f.acquireError
			}
			f.lease = true
			return f, nil
		},
		LookupPause: func(_ context.Context, target Target, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
			if target != f.target || f.lease || request != f.load().pauseRequest() {
				t.Error("pause lookup changed owner, request or control")
			}
			f.lookups = append(f.lookups, request.RequestID)
			if f.pauseLookup == (sessionview.GoalPauseReceipt{}) {
				return sessionview.GoalPauseReceipt{Request: request, Status: sessionview.Unknown}, nil
			}
			return f.pauseLookup, nil
		},
		LookupCancel: func(_ context.Context, target Target, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
			if target != f.target || f.lease || request != f.load().cancelRequest() {
				t.Error("cancel lookup changed owner, request or control")
			}
			f.lookups = append(f.lookups, request.RequestID)
			return f.cancelLookup, nil
		},
		VerifyChain: func(_ context.Context, target Target, a, b Bound) error {
			if target != f.target || f.badChain || a != boundary(a.Sequence) || b != boundary(b.Sequence) || !follows(a, b) {
				return ErrConflict
			}
			return nil
		},
		ReadTerminal: func(_ context.Context, target Target, id string, after Bound) (Terminal, error) {
			if target != f.target || id != f.load().Goals.TurnID || after != f.load().Initial || f.lease {
				t.Error("terminal read changed owner, bounds or control")
			}
			if f.beforeTerminal != nil {
				f.beforeTerminal()
			}
			if f.terminal == (Terminal{}) {
				return Terminal{}, ErrHeld
			}
			return f.terminal, nil
		},
	}
	f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
		count := f.state.ActiveGoals.ActiveGoalCount
		if count == 0 {
			return sessionview.GoalPauseReceipt{Request: req, Status: sessionview.Noop,
				Watermark: boundary(f.state.Sequence), GoalSetRevision: req.GoalSetRevision}, nil
		}
		next := f.state.Sequence + count
		f.setState(next, next, 0, req.TurnID)
		return sessionview.GoalPauseReceipt{Request: req, Status: sessionview.Committed,
			Watermark: boundary(next), GoalSetRevision: next, PausedCount: count}, nil
	}
	f.cancelEffect = func(req sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
		seq, revision := f.state.Sequence+1, f.state.ActiveGoals.GoalSetRevision
		f.setTerminal(TurnInterrupted, seq+2, "user", "cancelled")
		f.setState(seq+3, revision, 0, "")
		return cancelReceipt(req, sessionview.Committed, seq), nil
	}
	return f
}

func (f *fixture) setState(seq, revision, count uint64, id string) {
	b := boundary(seq)
	f.state = sessionview.State{Sequence: b.Sequence, End: b.End, SHA256: b.SHA256,
		Schema: 4, Active: id != "", ActiveTurnID: id,
		ActiveGoals: sessionview.ActiveGoals{Owner: f.target.native(), TurnID: id,
			GoalSetRevision: revision, ActiveGoalCount: count}}
}

func (f *fixture) setTerminal(kind TerminalKind, seq uint64, origin, reason string) {
	f.terminal = Terminal{TurnID: turn, Kind: kind, Sequence: seq, Through: boundary(seq), Origin: origin, Reason: reason}
}

func (f *fixture) load() Intent {
	f.t.Helper()
	record, err := f.coordinator.Store.Load(f.target.Execution.Conversation)
	if err != nil {
		f.t.Fatalf("load intent: %v", err)
	}
	return record
}

func (f *fixture) PauseActiveGoals(_ context.Context, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
	saved := f.load()
	if !f.lease || saved.Pause.Stage != Issued || request != saved.pauseRequest() {
		f.t.Error("pause reached native before original issue checkpoint")
	}
	f.mutations = append(f.mutations, request.RequestID)
	return f.pauseEffect(request)
}

func (f *fixture) AwaitGoalPauseReceipt(_ context.Context, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
	if !f.lease || request != f.load().pauseRequest() || request != f.pauseLookup.Request {
		f.t.Error("await used a different lease or pause ID")
	}
	return f.pauseLookup, nil
}

func (f *fixture) CancelTurn(_ context.Context, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
	saved := f.load()
	if !f.lease || saved.Cancel.Stage != Issued || !saved.pauseComplete() || request != saved.cancelRequest() {
		f.t.Error("cancel reached native before complete pause and distinct issue checkpoint")
	}
	f.mutations = append(f.mutations, request.RequestID)
	return f.cancelEffect(request)
}

func (f *fixture) AwaitCancelReceipt(_ context.Context, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
	if !f.lease || request != f.load().cancelRequest() || request != f.cancelLookup.Request {
		f.t.Error("await used a different lease or cancel ID")
	}
	return f.cancelLookup, nil
}

func (f *fixture) Close() error {
	if !f.lease {
		f.t.Error("closed nonexistent lease")
	}
	f.lease, f.released = false, true
	return f.closeErr
}

func cancelReceipt(req sessionview.TurnRequest, status sessionview.ReceiptStatus, seq uint64) sessionview.TurnReceipt {
	result := sessionview.TurnReceipt{Request: req, Operation: sessionview.TurnCancel,
		Receipt: sessionview.Receipt{RequestID: req.RequestID, Status: status, Sequence: seq}}
	if status == sessionview.Committed {
		result.Event = "turn_cancel_requested"
	}
	return result
}

func TestStopExactPauseThenCancelAndFreshIdle(t *testing.T) {
	for _, test := range []struct {
		name  string
		turn  string
		goals uint64
	}{
		{"idle noop", "", 0},
		{"idle with goals", "", 2},
		// Native supplies two active IDs and omits the blocked wait from its count.
		{"active with two goals and blocked wait", turn, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, test.turn, test.goals)
			out, err := f.coordinator.Stop(t.Context(), f.target)
			record := f.load()
			if err != nil || !out.Result.Complete() || !out.Result.Idle || out.Result.Goal != nil ||
				out.Result.Interrupted != (test.turn != "") || !f.released || f.lease {
				t.Fatalf("stop: %+v, %v", out, err)
			}
			if len(f.mutations) == 0 || f.mutations[0] != record.PauseID ||
				record.Pause.Receipt.PausedCount != test.goals || record.PauseID == record.CancelID {
				t.Fatalf("pause: %+v, %v", record, f.mutations)
			}
			if test.turn == "" {
				if len(f.mutations) != 1 || record.Cancel.Stage != Unissued {
					t.Fatalf("idle cancel: %+v, %v", record.Cancel, f.mutations)
				}
			} else if len(f.mutations) != 2 || f.mutations[1] != record.CancelID ||
				record.Terminal.Sequence <= record.Cancel.Receipt.Sequence {
				t.Fatalf("cancel: %+v, %v", record.Cancel, f.mutations)
			}
			again, err := f.coordinator.Reconcile(t.Context(), f.target, out.OperationID)
			if err != nil || again != out || len(f.lookups) != 0 {
				t.Fatalf("reopened complete Stop: %+v, %v", again, err)
			}
		})
	}
}

func TestStopFreshPreflightBeforePublication(t *testing.T) {
	for _, name := range []string{"claim denied", "authority withdrawn", "canceled"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "", 0)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			denied := errors.New("fixture preflight denied")
			want := denied
			if name == "canceled" {
				want = context.Canceled
			}
			calls := 0
			f.coordinator.Preflight = func(ctx context.Context, target Target, pauseID, cancelID string) error {
				calls++
				if len(f.lock) != 0 || target != f.target || !lowerHex(pauseID, 32) ||
					!lowerHex(cancelID, 32) || pauseID == cancelID {
					t.Fatal("preflight lost the lock or the two original native IDs")
				}
				if _, err := f.coordinator.Store.Load(target.Execution.Conversation); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("preflight after publication: %v", err)
				}
				switch name {
				case "claim denied":
					return denied
				case "authority withdrawn":
					f.admitError = denied
				case "canceled":
					cancel()
				}
				return nil
			}
			f.coordinator.Acquire = func(context.Context, Target) (Lease, error) {
				t.Fatal("preflight refusal reached the controller")
				return nil, ErrHeld
			}
			out, err := f.coordinator.Stop(ctx, f.target)
			if !errors.Is(err, want) || calls != 1 || out.OperationID != "" || out.Result.Complete() {
				t.Fatalf("preflight refusal: %+v, %v, checks %d", out, err, calls)
			}
			if _, err := f.coordinator.Store.Load(f.target.Execution.Conversation); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied preflight saved an intent: %v", err)
			}
		})
	}
}

func TestPauseIncompleteNeverCancels(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  sessionview.ReceiptStatus
		prefix  uint64
		count   uint64
		want    Problem
		badHash bool
	}{
		{"partial", sessionview.Partial, 1, 0, PausePartial, false},
		{"uncertain prefix", sessionview.Unknown, 1, 0, ReceiptUnknown, false},
		{"bare miss", sessionview.Unknown, 0, 0, ReceiptUnknown, false},
		{"refusal", sessionview.Rejected, 0, 0, Refused, false},
		{"mismatched bound", sessionview.Partial, 1, 0, ReceiptInvalid, true},
		{"wrong count", sessionview.Committed, 1, 22, ReceiptInvalid, false},
		{"noop with nonempty set", sessionview.Noop, 0, 17, ReceiptInvalid, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, turn, 2)
			f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
				r := sessionview.GoalPauseReceipt{Request: req, Status: test.status, PausedCount: test.prefix, GoalSetRevision: test.count}
				if test.prefix != 0 || test.status == sessionview.Noop {
					r.Watermark = boundary(22)
					if test.badHash {
						r.Watermark.SHA256 = strings.Repeat("f", 64)
					}
				}
				return r, nil
			}
			out, err := f.coordinator.Stop(t.Context(), f.target)
			i := f.load()
			if err != ErrHeld || out.Result.Complete() || out.Result.GoalPaused ||
				i.Pause.Problem != test.want || i.Cancel.Stage != Unissued || len(f.mutations) != 1 {
				t.Fatalf("pause result: %+v, %v, %+v", out, err, i.Pause)
			}
			if test.status == sessionview.Unknown && test.prefix != 0 {
				if _, err := f.coordinator.Reconcile(t.Context(), f.target, out.OperationID); err != ErrHeld {
					t.Fatal(err)
				}
				if f.load().Pause.Receipt != i.Pause.Receipt || len(f.mutations) != 1 || len(f.lookups) != 1 {
					t.Fatalf("lookup miss lost earlier verified prefix")
				}
			}
		})
	}
}

func TestStopTerminalClassificationAndCompetition(t *testing.T) {
	for _, test := range []struct {
		name        string
		terminal    TerminalKind
		origin      string
		reason      string
		beforeIssue bool
		refusal     bool
		finalTurn   string
		goalRev     uint64
		want        bool
		interrupted bool
	}{
		{name: "natural before cancel", terminal: TurnCompleted, beforeIssue: true, want: true},
		{name: "natural after intent", terminal: TurnCompletedSilent, want: true},
		{name: "natural after refusal stays held", terminal: TurnCompleted, refusal: true},
		{name: "failed", terminal: TurnFailed},
		{name: "recovery interrupted", terminal: TurnInterrupted, origin: "recovery", reason: "process_lost"},
		{name: "intent without terminal"},
		{name: "terminal with successor", terminal: TurnInterrupted, origin: "user", reason: "cancelled",
			finalTurn: strings.Repeat("9", 32), interrupted: true},
		{name: "terminal with goal reactivation", terminal: TurnInterrupted, origin: "user", reason: "cancelled",
			goalRev: 28, interrupted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, turn, 2)
			terminal := func() {
				if test.terminal != "" {
					f.setTerminal(test.terminal, 26, test.origin, test.reason)
				}
				rev, count := uint64(22), uint64(0)
				if test.goalRev != 0 {
					rev, count = test.goalRev, 1
				}
				f.setState(29, rev, count, test.finalTurn)
			}
			pause := f.pauseEffect
			f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
				r, err := pause(req)
				if test.beforeIssue {
					terminal()
				}
				return r, err
			}
			f.cancelEffect = func(req sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
				terminal()
				if test.refusal {
					return cancelReceipt(req, sessionview.Rejected, 0), nil
				}
				return cancelReceipt(req, sessionview.Committed, 23), nil
			}
			out, err := f.coordinator.Stop(t.Context(), f.target)
			record := f.load()
			if (err == nil) != test.want || out.Result.Complete() != test.want ||
				out.Result.Interrupted != test.interrupted || !out.Result.GoalPaused ||
				(record.Cancel.Stage == Unissued) != test.beforeIssue || record.Terminal.Kind != test.terminal {
				t.Fatalf("result %+v, %v, intent %+v", out, err, record)
			}
			if test.refusal && record.Cancel.Problem != Refused {
				t.Fatalf("natural ending hid refusal: %+v", record.Cancel)
			}
		})
	}
}

func TestStopRestartAtEachIssueAndResultCheckpoint(t *testing.T) {
	syncFailure := errors.New("fixture directory sync failed")
	for _, test := range []struct {
		name      string
		match     func(Intent) bool
		wantSends int
		held      bool
	}{
		{"intent before first issue", func(i Intent) bool { return i.Pause.Stage == Unissued }, 0, false},
		{"pause issue before send", func(i Intent) bool { return i.Pause.Stage == Issued }, 0, true},
		{"pause result before cancel issue", func(i Intent) bool { return i.Pause.Stage == Resolved && i.Cancel.Stage == Unissued }, 1, false},
		{"cancel issue before send", func(i Intent) bool { return i.Cancel.Stage == Issued }, 1, true},
		{"cancel result before terminal", func(i Intent) bool { return i.Cancel.Stage == Resolved }, 2, false},
		{"final result publication", func(i Intent) bool { return i.FinalIdle != (Bound{}) }, 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, turn, 2)
			var preflightIDs [2]string
			f.coordinator.Preflight = func(_ context.Context, target Target, pauseID, cancelID string) error {
				if preflightIDs != ([2]string{}) || target != f.target {
					t.Fatal("retained recovery repeated the fresh claim check")
				}
				preflightIDs = [2]string{pauseID, cancelID}
				return nil
			}
			failed := false
			f.coordinator.Store.syncDir = func(dir string) error {
				i, err := f.coordinator.Store.Load(f.target.Execution.Conversation)
				if err == nil && !failed && test.match(i) {
					failed = true
					return syncFailure
				}
				return syncDirectory(dir)
			}
			out, err := f.coordinator.Stop(t.Context(), f.target)
			original := f.load()
			if !failed || !errors.Is(err, syncFailure) || out.Result.Complete() || len(f.mutations) != test.wantSends ||
				preflightIDs != ([2]string{original.PauseID, original.CancelID}) {
				t.Fatalf("checkpoint fault: %+v, %v, sends %v", out, err, f.mutations)
			}
			f.coordinator.Store.syncDir = nil
			cold := f.coordinator
			_, _ = cold.Reconcile(t.Context(), f.target, out.OperationID)
			if len(f.mutations) != test.wantSends {
				t.Fatalf("passive recovery dispatched: %v", f.mutations)
			}
			out, err = cold.Stop(t.Context(), f.target)
			saved := f.load()
			if saved.OperationID != original.OperationID || saved.PauseID != original.PauseID ||
				saved.CancelID != original.CancelID || saved.Target != original.Target {
				t.Fatalf("reopened intent changed identities: %+v", saved)
			}
			if test.held {
				if err != ErrHeld || out.Result.Complete() || len(f.mutations) != test.wantSends || len(f.lookups) != 2 {
					t.Fatalf("issued miss replayed or completed: %+v, %v, %v, %v", out, err, f.mutations, f.lookups)
				}
			} else if err != nil || !out.Result.Complete() || len(f.mutations) != 2 ||
				f.mutations[0] != saved.PauseID || f.mutations[1] != saved.CancelID {
				t.Fatalf("recovered result: %+v, %v, %v", out, err, f.mutations)
			}
		})
	}
}

func TestStopRecoversLostRepliesOnlyByOriginalLookup(t *testing.T) {
	for _, loss := range []string{"pause", "cancel"} {
		t.Run(loss, func(t *testing.T) {
			f := newFixture(t, turn, 2)
			lost := errors.New("lost native acknowledgement")
			pause, cancel := f.pauseEffect, f.cancelEffect
			f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
				r, err := pause(req)
				if loss == "pause" {
					f.pauseLookup = r
					return sessionview.GoalPauseReceipt{}, lost
				}
				return r, err
			}
			f.cancelEffect = func(req sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
				r, err := cancel(req)
				if loss == "cancel" {
					f.cancelLookup = r
					return sessionview.TurnReceipt{}, lost
				}
				return r, err
			}
			out, err := f.coordinator.Stop(t.Context(), f.target)
			saved := f.load()
			if err != ErrHeld || out.Result.Complete() {
				t.Fatalf("unacknowledged effect confirmed: %+v, %v", out, err)
			}
			before := len(f.mutations)
			out, err = f.coordinator.Reconcile(t.Context(), f.target, out.OperationID)
			if len(f.mutations) != before || len(f.lookups) != 1 {
				t.Fatalf("passive recovery effects: %v, %v", f.mutations, f.lookups)
			}
			if loss == "pause" {
				if err != ErrHeld || f.lookups[0] != saved.PauseID || f.load().Cancel.Stage != Unissued {
					t.Fatalf("pause lookup: %+v, %v", out, err)
				}
				out, err = f.coordinator.Stop(t.Context(), f.target)
				// The separate cancel is authorized only by this explicit Stop.
			}
			if err != nil || !out.Result.Complete() || !out.Result.Interrupted || len(f.mutations) != 2 ||
				f.mutations[0] != saved.PauseID || f.mutations[1] != saved.CancelID {
				t.Fatalf("not recovered: %+v, %v, %v", out, err, f.mutations)
			}
		})
	}
}

func TestStopBusyAndSuccessorLeaveOriginalHold(t *testing.T) {
	f := newFixture(t, turn, 2)
	f.acquireError = sessionview.ErrControllerBusy
	out, err := f.coordinator.Stop(t.Context(), f.target)
	i := f.load()
	if err != ErrHeld || i.Pause.Stage != Unissued || i.Pause.Problem != ControllerHeld || len(f.mutations) != 0 {
		t.Fatalf("busy CLI: %+v, %v", i, err)
	}
	successor := f.target
	successor.Owner.InstanceID = strings.Repeat("e", 32)
	successor.Owner.PID++
	successor.Execution.Generation = successor.Owner.InstanceID
	if got, err := f.coordinator.Reconcile(t.Context(), successor, out.OperationID); err != ErrConflict ||
		got.Result.ReconcileError != string(AuthorityChanged) {
		t.Fatalf("successor reconciliation: %+v, %v", got, err)
	}
	if _, err := f.coordinator.Stop(t.Context(), successor); err != ErrConflict {
		t.Fatal(err)
	}
	if f.load() != i || len(f.lookups) != 0 || len(f.mutations) != 0 {
		t.Fatalf("successor changed original hold")
	}
	f.acquireError = nil
	if _, err := f.coordinator.Reconcile(t.Context(), f.target, out.OperationID); err != ErrHeld || len(f.mutations) != 0 {
		t.Fatalf("passive call acquired released lease: %v", err)
	}
	if got, err := f.coordinator.Stop(t.Context(), f.target); err != nil || !got.Result.Complete() {
		t.Fatalf("explicit Stop did not join: %+v, %v", got, err)
	}
}

func TestStopConcurrentCallsJoinAndFenceCompetition(t *testing.T) {
	f := newFixture(t, turn, 2)
	entered, release := make(chan struct{}), make(chan struct{})
	pause := f.pauseEffect
	f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
		close(entered)
		<-release
		return pause(req)
	}
	type call struct {
		outcome Outcome
		err     error
	}
	stops := make(chan call, 2)
	stop := func() {
		outcome, err := f.coordinator.Stop(t.Context(), f.target)
		stops <- call{outcome, err}
	}
	go stop()
	<-entered
	go stop()
	admission := make(chan error, 2)
	for range 2 {
		go func() {
			unlock, err := f.coordinator.Lock(t.Context(), f.target.Execution.Conversation)
			if err == nil {
				defer unlock()
				var i Intent
				i, err = f.coordinator.Store.Load(f.target.Execution.Conversation)
				if err == nil {
					if !i.result().Complete() {
						admission <- errors.New("competing execution crossed the Stop lock")
						return
					}
					err = ErrHeld // A scheduler must enforce this hold in its own scope.
				}
			}
			admission <- err
		}()
	}
	close(release)
	first, second := <-stops, <-stops
	if first.err != nil || second.err != nil || !first.outcome.Result.Complete() || first.outcome != second.outcome ||
		len(f.mutations) != 2 {
		t.Fatalf("concurrent stops: %+v, %+v, %v", first, second, f.mutations)
	}
	for range 2 {
		if err := <-admission; err != ErrHeld {
			t.Fatalf("competing admission: %v", err)
		}
	}
}

func TestStopFailedIntentWriteCausesNoNativeEffects(t *testing.T) {
	f := newFixture(t, turn, 2)
	f.coordinator.Store.Root = f.t.TempDir() + "/absent"
	if out, err := f.coordinator.Stop(t.Context(), f.target); !errors.Is(err, os.ErrNotExist) ||
		out.Result.Complete() || len(f.mutations) != 0 || f.lease {
		t.Fatalf("intent failure: %+v, %v", out, err)
	}
}

func TestStopAwaitOnOriginalLease(t *testing.T) {
	f := newFixture(t, turn, 2)
	pause, cancel := f.pauseEffect, f.cancelEffect
	f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
		var err error
		f.pauseLookup, err = pause(req)
		return sessionview.GoalPauseReceipt{Request: req, Status: sessionview.Pending}, err
	}
	f.cancelEffect = func(req sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
		var err error
		f.cancelLookup, err = cancel(req)
		return cancelReceipt(req, sessionview.Pending, 0), err
	}
	if out, err := f.coordinator.Stop(t.Context(), f.target); err != nil || !out.Result.Complete() ||
		len(f.mutations) != 2 || len(f.lookups) != 0 {
		t.Fatalf("await original lease: %+v, %v", out, err)
	}
}

func TestStopRechecksAfterAcquiringCancelLease(t *testing.T) {
	for _, changed := range []Problem{TurnChanged, GoalStateChanged} {
		t.Run(string(changed), func(t *testing.T) {
			f := newFixture(t, turn, 2)
			acquire := f.coordinator.Acquire
			f.coordinator.Acquire = func(ctx context.Context, target Target) (Lease, error) {
				if f.load().pauseComplete() {
					if changed == TurnChanged {
						f.setTerminal(TurnCompleted, 25, "", "")
						f.setState(29, 22, 0, strings.Repeat("9", 32))
					} else {
						f.setState(25, 25, 1, turn)
					}
				}
				return acquire(ctx, target)
			}
			out, err := f.coordinator.Stop(t.Context(), f.target)
			record := f.load()
			if err != ErrHeld || out.Result.Complete() || record.Cancel.Stage != Unissued ||
				record.Conflict != changed || len(f.mutations) != 1 {
				t.Fatalf("changed on acquiring lease: %+v, %v, %+v", out, err, record)
			}
			// A later idle sample cannot hide the observed competition.
			revision := f.state.ActiveGoals.GoalSetRevision
			f.setState(30, revision, 0, "")
			out, err = f.coordinator.Reconcile(t.Context(), f.target, out.OperationID)
			if err != ErrHeld || out.Result.ReconcileError != string(changed) || len(f.mutations) != 1 {
				t.Fatalf("competition lost during recovery: %+v, %v", out, err)
			}
		})
	}
}

func TestStopRetainsTerminalWhenPublicationAuthorityIsLost(t *testing.T) {
	f := newFixture(t, turn, 2)
	f.beforeTerminal = func() { f.admitError = errors.New("stop grant revoked") }
	out, err := f.coordinator.Stop(t.Context(), f.target)
	record := f.load()
	if err != ErrHeld || out.Result.Complete() || out.Result.Idle || !out.Result.Interrupted ||
		record.Reconcile != AuthorityChanged || !record.interruptionProved() {
		t.Fatalf("publication without grant: %+v, %v, %+v", out, err, record)
	}
	out, err = f.coordinator.Reconcile(t.Context(), f.target, out.OperationID)
	if err == nil || out.Result.Complete() || len(f.lookups) != 0 || len(f.mutations) != 2 {
		t.Fatalf("revoked recovery accessed owner: %+v, %v", out, err)
	}
}

func TestStopRejectsMalformedRetainedRecord(t *testing.T) {
	f := newFixture(t, "", 0)
	out, err := f.coordinator.Stop(t.Context(), f.target)
	if err != nil {
		t.Fatal(err)
	}
	path, err := f.coordinator.Store.path(f.target.Execution.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte(`{"Schema":1,`), raw[1:]...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.coordinator.Reconcile(t.Context(), f.target, out.OperationID); err != ErrConflict ||
		len(f.mutations) != 1 || len(f.lookups) != 0 {
		t.Fatalf("noncanonical retained intent grants authority: %v", err)
	}
}

func TestStopRetainsPriorIdleEvidenceOnAuthorityLoss(t *testing.T) {
	f := newFixture(t, turn, 2)
	out, err := f.coordinator.Stop(t.Context(), f.target)
	confirmed := f.load().FinalIdle
	if err != nil || confirmed == (Bound{}) || !out.Result.Complete() {
		t.Fatalf("initial Stop: %+v, %v", out, err)
	}
	f.admitError = errors.New("owner proof no longer available")
	out, err = f.coordinator.Reconcile(t.Context(), f.target, out.OperationID)
	saved := f.load()
	if err == nil || out.Result.Complete() || out.Result.Idle || !out.Result.Interrupted ||
		saved.FinalIdle != confirmed || saved.Reconcile != AuthorityChanged || len(f.lookups) != 0 {
		t.Fatalf("fresh authority confused with retained evidence: %+v, %v, %+v", out, err, saved)
	}
}

func TestStopContextLossAfterIssueMarkerPreventsDispatch(t *testing.T) {
	f := newFixture(t, turn, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.coordinator.Store.syncDir = func(dir string) error {
		if err := syncDirectory(dir); err != nil {
			return err
		}
		i, err := f.coordinator.Store.Load(f.target.Execution.Conversation)
		if err == nil && i.Pause.Stage == Issued {
			cancel()
		}
		return nil
	}
	out, err := f.coordinator.Stop(ctx, f.target)
	if !errors.Is(err, context.Canceled) || out.Result.Complete() || len(f.mutations) != 0 ||
		f.load().Pause.Stage != Issued || f.lease {
		t.Fatalf("canceled issue: %+v, %v", out, err)
	}
	f.coordinator.Store.syncDir = nil
	if _, err := f.coordinator.Stop(t.Context(), f.target); err != ErrHeld ||
		len(f.lookups) != 1 || len(f.mutations) != 0 {
		t.Fatalf("canceled issue replayed: %v", err)
	}
}

func TestSelectedStopMovesOnlyAfterFreshCompletePause(t *testing.T) {
	for _, mode := range []string{
		"zero goals", "active goals", "goals only", "pending", "close failure", "first deadline",
		"caller deadline", "cancel before handoff", "cancel after handoff", "authority withdrawn",
	} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				turnID, goals := turn, uint64(0)
				if mode == "active goals" || mode == "goals only" {
					goals = 2
				}
				if mode == "goals only" {
					turnID = ""
				}
				f := newFixture(t, turnID, goals)
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				if mode == "caller deadline" {
					var end context.CancelFunc
					parent, end = context.WithTimeout(parent, 25*time.Second)
					defer end()
				}
				if mode == "close failure" {
					f.closeErr = ErrHeld
				}
				admit := f.coordinator.Admit
				f.coordinator.Admit = func(ctx context.Context, target Target) error {
					return errors.Join(ctx.Err(), admit(ctx, target))
				}
				pause := f.pauseEffect
				f.pauseEffect = func(req sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
					if mode == "pending" {
						f.pauseLookup = sessionview.GoalPauseReceipt{Request: req, Status: sessionview.Pending}
						return f.pauseLookup, nil
					}
					if mode == "first deadline" {
						time.Sleep(SelectedOperationTimeout)
						// The timeout callback and this wake are due at the same instant.
						synctest.Wait()
					} else {
						time.Sleep(18 * time.Second)
					}
					if mode == "cancel before handoff" {
						cancel()
					}
					return pause(req)
				}
				observe := f.coordinator.Observe
				f.coordinator.Observe = func(ctx context.Context, target Target) (sessionview.State, error) {
					if len(f.mutations) == 1 {
						select {
						case <-time.After(7 * time.Second):
						case <-ctx.Done():
							return sessionview.State{}, ctx.Err()
						}
					}
					return observe(ctx, target)
				}
				transfers := 0
				phaseEnd := func() {}
				defer func() { phaseEnd() }()
				selection := Selected{OperationID: strings.Repeat("a", 32), Authorize: func(ctx context.Context, _ *Intent, _ sessionview.State) error {
					return ctx.Err()
				}, BeginCancel: func(first context.Context) (context.Context, error) {
					transfers++
					if f.lease || !f.released || !f.load().pauseComplete() || first.Err() != nil {
						t.Fatal("phase transfer without a synced Pause, released lease, and live first child")
					}
					next, end := context.WithTimeout(parent, SelectedOperationTimeout)
					phaseEnd = end
					if mode == "cancel after handoff" {
						cancel()
					}
					if mode == "authority withdrawn" {
						f.admitError = ErrHeld
					}
					return next, nil
				}}
				start := time.Now()
				outcome, err := f.coordinator.StartSelected(parent, f.target, selection)
				saved := f.load()
				switch mode {
				case "zero goals", "active goals":
					if err != nil || !outcome.Result.Complete() || transfers != 1 ||
						time.Since(start) != 32*time.Second || !saved.interruptionProved() || len(f.mutations) != 2 {
						t.Fatalf("complete two-phase Stop: %+v, %v, transfers %d", outcome, err, transfers)
					}
				case "goals only":
					if err != nil || !outcome.Result.Complete() || transfers != 0 || len(f.mutations) != 1 {
						t.Fatalf("idle goal Stop: %+v, %v, transfers %d", outcome, err, transfers)
					}
				default:
					wantTransfer := mode == "cancel after handoff" || mode == "authority withdrawn" || mode == "caller deadline"
					if err == nil || outcome.Result.Complete() || transfers > 1 || (transfers == 1) != wantTransfer ||
						saved.Cancel.Stage != Unissued || len(f.mutations) != 1 {
						t.Fatalf("unsafe second phase: %+v, %v, transfers %d, Cancel %s", outcome, err, transfers, saved.Cancel.Stage)
					}
				}
			})
		})
	}
}

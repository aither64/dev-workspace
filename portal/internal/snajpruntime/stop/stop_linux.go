// Package stop coordinates Stop for one admitted native lead. Callers supply
// the execution fence, current authority, exact native transport and journal
// proofs. This package never starts an owner or schedules an operation.
package stop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

var (
	ErrConflict = errors.New("native Stop identity or evidence conflicts")
	ErrHeld     = errors.New("native Stop remains held")
)

const operationTimeout = 15 * time.Second

// SelectedOperationTimeout bounds an explicitly selected Stop, including
// recovery of that same operation. The caller may already have an earlier
// ingress deadline that remains in force.
const SelectedOperationTimeout = 30 * time.Second

// Lease is bound to the exact admitted owner on one mutation connection.
type Lease interface {
	PauseActiveGoals(context.Context, sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error)
	AwaitGoalPauseReceipt(context.Context, sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error)
	CancelTurn(context.Context, sessionview.TurnRequest) (sessionview.TurnReceipt, error)
	AwaitCancelReceipt(context.Context, sessionview.TurnRequest) (sessionview.TurnReceipt, error)
	Close() error
}

// Coordinator's dependencies apply only to the scoped target. Lock must
// serialize every participating caller (including other processes) with
// competing execution admissions. Admit rechecks the exact original custody
// and the Stop grant, including the caller's autonomous-execution hold. It
// accepts a pending goal policy under the ordinary Stop grant. Observe and
// Acquire use capabilities and custody established on their actual sockets.
// Preflight is optional for unpaired callers. A paired caller checks both
// fresh native IDs under Lock before the intent can be saved.
type Coordinator struct {
	Store        Store
	Lock         func(context.Context, agentbackend.ConversationRef) (unlock func(), err error)
	Admit        func(context.Context, Target) error
	Preflight    func(ctx context.Context, target Target, pauseID, cancelID string) error
	Observe      func(context.Context, Target) (sessionview.State, error)
	Acquire      func(context.Context, Target) (Lease, error)
	LookupPause  func(context.Context, Target, sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error)
	LookupCancel func(context.Context, Target, sessionview.TurnRequest) (sessionview.TurnReceipt, error)
	VerifyChain  func(context.Context, Target, Bound, Bound) error
	ReadTerminal func(context.Context, Target, string, Bound) (Terminal, error)
}

// Outcome exposes the original operation ID for passive recovery and the
// shared result. Typed internal evidence remains available through Store.Load.
type Outcome struct {
	OperationID string
	Result      backend.StopResult
}

// Stop admits or joins a Stop under the execution fence. It may claim an
// unissued step. An issued step can only be resolved by its original receipt.
func (c Coordinator) Stop(ctx context.Context, target Target) (Outcome, error) {
	return c.run(ctx, target, "", nil, false, false)
}

// Reconcile joins the exact retained intent. It observes and looks up issued
// steps, leaving all unissued steps for a separately authorized Stop call.
func (c Coordinator) Reconcile(ctx context.Context, target Target, operationID string) (Outcome, error) {
	if !lowerHex(operationID, 32) {
		return Outcome{}, ErrConflict
	}
	return c.run(ctx, target, operationID, nil, false, false)
}

// Selected starts an explicitly authorized Stop. The selector is checked
// against the coordinator's own observation and the exact prior slot.
type Selected struct {
	OperationID string
	Authorize   func(context.Context, *Intent, sessionview.State) error
	// BeginCancel may move only a freshly proved active Stop to its second
	// child of the same ingress request. Publication uses that same child.
	BeginCancel func(context.Context) (context.Context, error)
	// VerifyPredecessor proves a settled Stop from a different owner through
	// the coordinator's current observation. It never authorizes replay.
	VerifyPredecessor func(context.Context, Intent, sessionview.State) error
}

func (c Coordinator) StartSelected(ctx context.Context, target Target, selection Selected) (Outcome, error) {
	if !lowerHex(selection.OperationID, 32) || selection.Authorize == nil {
		return Outcome{}, ErrConflict
	}
	return c.run(ctx, target, "", &selection, false, false)
}

// ReconcileSelected recovers only the named browser Stop. A settled
// operation is immutable and must still match its original idle cut.
func (c Coordinator) ReconcileSelected(ctx context.Context, target Target, operationID string, continueUnissued bool) (Outcome, error) {
	if !lowerHex(operationID, 32) {
		return Outcome{}, ErrConflict
	}
	return c.run(ctx, target, operationID, nil, true, continueUnissued)
}

type attempt struct {
	coordinator      Coordinator
	intent           Intent
	pauseLeaseClosed bool
}

func (c Coordinator) run(ctx context.Context, target Target, operationID string, selection *Selected, exactReplay, continueUnissued bool) (Outcome, error) {
	if !target.valid() || c.Lock == nil || c.Admit == nil || c.Observe == nil || c.Acquire == nil ||
		c.LookupPause == nil || c.LookupCancel == nil || c.VerifyChain == nil || c.ReadTerminal == nil {
		return Outcome{}, ErrConflict
	}
	timeout := operationTimeout
	if selection != nil || exactReplay {
		timeout = SelectedOperationTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ref := target.Execution.Conversation
	lockScope := ref
	lockScope.NativeID = ""
	unlock, err := c.Lock(ctx, lockScope)
	if err != nil {
		return Outcome{}, err
	}
	if unlock == nil {
		return Outcome{}, ErrConflict
	}
	defer unlock()
	saved, err := c.Store.Load(ref)
	if selection != nil && selection.VerifyPredecessor != nil {
		saved, err = c.Store.readCurrent(target, false)
	} else if selection != nil || exactReplay {
		saved, err = c.Store.ReadCurrent(target)
	}
	switch {
	case err == nil && selection != nil:
		if !saved.settled() || selection.OperationID == saved.OperationID || c.Store.confirm(ref) != nil {
			return Outcome{}, ErrHeld
		}
		prior := saved
		var problem Problem
		saved, problem, err = c.start(ctx, target, selection, &prior)
		if err != nil {
			return Outcome{saved.OperationID, backend.StopResult{PauseError: string(PauseUnproved),
				ReconcileError: string(problem)}}, err
		}
	case err == nil:
		if (operationID != "" && operationID != saved.OperationID) || saved.Target != target {
			result := saved.result()
			result.Idle, result.ReconcileError = false, string(AuthorityChanged)
			return Outcome{saved.OperationID, result}, ErrConflict
		}
		if err := c.Store.confirm(ref); err != nil {
			return withStorageError(saved, err)
		}
	case errors.Is(err, os.ErrNotExist) && operationID == "":
		var problem Problem
		saved, problem, err = c.start(ctx, target, selection, nil)
		if err != nil {
			return Outcome{saved.OperationID, backend.StopResult{PauseError: string(PauseUnproved),
				ReconcileError: string(problem)}}, err
		}
	default:
		return Outcome{}, err
	}
	if exactReplay && saved.settled() {
		// Replay checks the original completed cut without updating its
		// evidence or inspecting the outcome of a newer turn.
		if err := c.Admit(ctx, target); err != nil {
			return Outcome{}, err
		}
		state, err := c.Observe(ctx, target)
		bound, valid := target.observation(state)
		if err != nil || !valid || state.Active || state.ActiveGoals.ActiveGoalCount != 0 ||
			bound != saved.FinalIdle || state.ActiveGoals.GoalSetRevision != saved.Pause.Receipt.GoalSetRevision {
			return Outcome{}, errors.Join(ErrHeld, err)
		}
		return Outcome{OperationID: saved.OperationID, Result: saved.result()}, ctx.Err()
	}
	a := attempt{coordinator: c, intent: saved}
	if err := c.Admit(ctx, target); err != nil {
		if saveErr := a.reconcileError(AuthorityChanged); saveErr != nil {
			return withStorageError(a.intent, errors.Join(err, saveErr))
		}
		return Outcome{a.intent.OperationID, a.intent.result()}, err
	}
	issue := operationID == "" || continueUnissued
	if err := a.pause(ctx, issue); err != nil {
		return withStorageError(a.intent, err)
	}
	if a.intent.pauseComplete() {
		if selection != nil && selection.BeginCancel != nil && saved.Goals.TurnID != "" && a.pauseLeaseClosed {
			// Recheck the original authority while the first child is alive.
			// Neither a saved old Pause nor a passive lookup can reach here.
			if err := c.Admit(ctx, target); err != nil {
				return Outcome{a.intent.OperationID, a.intent.result()}, err
			}
			next, err := selection.BeginCancel(ctx)
			if err != nil {
				return Outcome{a.intent.OperationID, a.intent.result()}, err
			}
			ctx = next
		}
		if err := a.advanceCancel(ctx, issue); err != nil {
			return withStorageError(a.intent, err)
		}
	}
	outcome := Outcome{a.intent.OperationID, a.intent.result()}
	if err := ctx.Err(); err != nil {
		outcome.Result.Idle, outcome.Result.ReconcileError = false, string(IdleUnproved)
		return outcome, err
	}
	if !outcome.Result.Complete() {
		return outcome, ErrHeld
	}
	return outcome, nil
}

func withStorageError(saved Intent, err error) (Outcome, error) {
	result := saved.result()
	result.Idle, result.ReconcileError = false, string(StorageUnproved)
	return Outcome{saved.OperationID, result}, err
}

func (c Coordinator) start(ctx context.Context, target Target, selection *Selected, prior *Intent) (Intent, Problem, error) {
	var zero Intent
	if err := c.Admit(ctx, target); err != nil {
		return zero, AuthorityChanged, err
	}
	state, err := c.Observe(ctx, target)
	if err != nil {
		return zero, IdleUnproved, err
	}
	bound, valid := target.observation(state)
	if !valid {
		return zero, IdleUnproved, ErrConflict
	}
	if selection != nil {
		if state.ActiveTurnID == "" && state.ActiveGoals.ActiveGoalCount == 0 {
			return zero, IdleUnproved, ErrHeld
		}
		if err := selection.Authorize(ctx, prior, state); err != nil {
			return zero, AuthorityChanged, err
		}
		if prior != nil {
			laterTurn := state.ActiveTurnID != "" && state.ActiveTurnID != prior.Goals.TurnID
			laterGoals := state.ActiveGoals.ActiveGoalCount != 0 && state.ActiveGoals.GoalSetRevision > prior.FinalIdle.Sequence
			if bound.Sequence <= prior.FinalIdle.Sequence || bound.End <= prior.FinalIdle.End || !laterTurn && !laterGoals {
				return zero, IdleUnproved, ErrHeld
			}
			if prior.Target != target {
				if selection.VerifyPredecessor == nil {
					return zero, IdleUnproved, ErrHeld
				}
				err = selection.VerifyPredecessor(ctx, *prior, state)
			} else {
				err = c.VerifyChain(ctx, target, prior.FinalIdle, bound)
			}
			if err != nil {
				return zero, IdleUnproved, err
			}
		}
	}
	var ids [48]byte
	if _, err := rand.Read(ids[:]); err != nil {
		return zero, StorageUnproved, err
	}
	intent := Intent{Schema: 1, Target: target, Initial: bound, Goals: state.ActiveGoals,
		OperationID: hex.EncodeToString(ids[:16]), PauseID: hex.EncodeToString(ids[16:32]),
		CancelID: hex.EncodeToString(ids[32:]), Pause: PauseStage{Stage: Unissued},
		Cancel: CancelStage{Stage: Unissued}}
	if selection != nil {
		intent.OperationID = selection.OperationID
		if exists, err := c.Store.RetiredOperation(target, intent.OperationID); exists || err != nil {
			return zero, StorageUnproved, ErrConflict
		}
	}
	if c.Preflight != nil {
		if intent.PauseID == intent.CancelID {
			return zero, StorageUnproved, ErrConflict
		}
		if err := c.Preflight(ctx, target, intent.PauseID, intent.CancelID); err != nil {
			return zero, AuthorityChanged, err
		}
		if err := c.Admit(ctx, target); err != nil {
			return zero, AuthorityChanged, err
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, AuthorityChanged, err
	}
	if prior == nil {
		err = c.Store.save(nil, intent)
	} else {
		err = c.Store.rollover(*prior, intent)
	}
	if err != nil {
		return intent, StorageUnproved, err
	}
	return intent, "", nil
}

func (a *attempt) checkpoint(next Intent) error {
	if next == a.intent {
		return nil
	}
	if err := a.coordinator.Store.save(&a.intent, next); err != nil {
		return err
	}
	a.intent = next
	return nil
}

func (a *attempt) reconcileError(problem Problem) error {
	next := a.intent
	next.Reconcile = problem
	next.rememberConflict(problem)
	return a.checkpoint(next)
}

func (a *attempt) advanceCancel(ctx context.Context, issue bool) error {
	if err := a.cancel(ctx, issue); err != nil {
		return err
	}
	return a.reconcile(ctx)
}

func (a *attempt) pause(ctx context.Context, issue bool) error {
	i, c := a.intent, a.coordinator
	target := i.pauseRequest()
	switch i.Pause.Stage {
	case Resolved:
		return nil
	case Issued:
		r, err := c.LookupPause(ctx, i.Target, target)
		return a.savePause(ctx, r, err)
	}
	if !issue {
		return nil
	}
	lease, err := c.Acquire(ctx, i.Target)
	if err != nil || lease == nil {
		i.Pause.Problem = ControllerHeld
		return a.checkpoint(i)
	}
	defer func() { a.pauseLeaseClosed = lease.Close() == nil }()
	if err := c.Admit(ctx, i.Target); err != nil || ctx.Err() != nil {
		return a.reconcileError(AuthorityChanged)
	}
	i.Pause.Stage, i.Pause.Problem = Issued, ReceiptUnknown
	if err := a.checkpoint(i); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	r, err := lease.PauseActiveGoals(ctx, target)
	if _, problem := i.classifyPause(r); err == nil && problem == ReceiptPending {
		r, err = lease.AwaitGoalPauseReceipt(ctx, target)
	}
	return a.savePause(ctx, r, err)
}

func (a *attempt) savePause(ctx context.Context, receipt sessionview.GoalPauseReceipt, cause error) error {
	i := a.intent
	stage, problem := i.classifyPause(receipt)
	if cause != nil {
		stage, problem = Issued, ReceiptUnknown
	}
	before, after := i.Pause.Receipt.Watermark, receipt.Watermark
	if cause == nil && problem != ReceiptInvalid && after != (Bound{}) {
		if !follows(before, after) || receipt.PausedCount < i.Pause.Receipt.PausedCount ||
			a.coordinator.VerifyChain(ctx, i.Target, i.Initial, after) != nil ||
			(before != (Bound{}) && before != after && a.coordinator.VerifyChain(ctx, i.Target, before, after) != nil) {
			stage, problem = Issued, ReceiptInvalid
		}
	}
	// A passive miss or protocol failure supplies no replacement for a
	// previously saved verified prefix.
	if cause == nil && problem != ReceiptInvalid && (before == (Bound{}) || after != (Bound{})) {
		i.Pause.Receipt = receipt
	}
	if stage == Resolved && before != (Bound{}) && after == (Bound{}) {
		stage, problem = Issued, ReceiptInvalid
	}
	i.Pause.Stage, i.Pause.Problem = stage, problem
	return a.checkpoint(i)
}

func (a *attempt) cancel(ctx context.Context, issue bool) error {
	i, c := a.intent, a.coordinator
	if i.Goals.TurnID == "" || i.Cancel.Stage == Resolved {
		return nil
	}
	target := i.cancelRequest()
	if i.Cancel.Stage == Issued {
		receipt, err := c.LookupCancel(ctx, i.Target, target)
		return a.saveCancel(receipt, err)
	}
	if !issue || i.Terminal.Kind != "" || i.Conflict != "" {
		return nil
	}
	// Check before trying a lease so an already ended turn can be proved
	// passively even while a CLI controller is attached.
	active, _, problem := a.cancelTarget(ctx)
	if problem != "" || !active {
		return a.reconcileError(problem)
	}
	lease, err := c.Acquire(ctx, i.Target)
	if err != nil || lease == nil {
		i.Cancel.Problem = ControllerHeld
		return a.checkpoint(i)
	}
	defer lease.Close()
	if err := c.Admit(ctx, i.Target); err != nil || ctx.Err() != nil {
		return a.reconcileError(AuthorityChanged)
	}
	active, before, problem := a.cancelTarget(ctx)
	if problem != "" || !active {
		return a.reconcileError(problem)
	}
	i.Cancel = CancelStage{Stage: Issued, From: before, Problem: ReceiptUnknown}
	if err := a.checkpoint(i); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	r, err := lease.CancelTurn(ctx, target)
	if _, problem := i.classifyCancel(r); err == nil && problem == ReceiptPending {
		r, err = lease.AwaitCancelReceipt(ctx, target)
	}
	return a.saveCancel(r, err)
}

func (a *attempt) cancelTarget(ctx context.Context) (bool, Bound, Problem) {
	i, c := a.intent, a.coordinator
	state, err := c.Observe(ctx, i.Target)
	bound, valid := i.Target.observation(state)
	if err != nil || !valid || !follows(i.Pause.Receipt.Watermark, bound) ||
		c.VerifyChain(ctx, i.Target, i.Pause.Receipt.Watermark, bound) != nil {
		return false, Bound{}, IdleUnproved
	}
	if state.ActiveGoals.ActiveGoalCount != 0 || state.ActiveGoals.GoalSetRevision != i.Pause.Receipt.GoalSetRevision {
		return false, bound, GoalStateChanged
	}
	if state.ActiveTurnID != "" && state.ActiveTurnID != i.Goals.TurnID {
		return false, bound, TurnChanged
	}
	return state.Active, bound, ""
}

func (a *attempt) saveCancel(receipt sessionview.TurnReceipt, cause error) error {
	i := a.intent
	stage, problem := i.classifyCancel(receipt)
	if cause != nil {
		stage, problem = Issued, ReceiptUnknown
	} else if problem != ReceiptInvalid {
		i.Cancel.Receipt = receipt
	}
	i.Cancel.Stage, i.Cancel.Problem = stage, problem
	return a.checkpoint(i)
}

func (a *attempt) reconcile(ctx context.Context) error {
	i, c := a.intent, a.coordinator
	if i.Terminal.Kind == "" && i.Goals.TurnID != "" {
		end, err := c.ReadTerminal(ctx, i.Target, i.Goals.TurnID, i.Initial)
		if err == nil && end.valid(i.Goals.TurnID, i.Initial) &&
			c.chain(ctx, i.Target, i.latestBound(), end.Through) {
			i.Terminal = end
			if err := a.checkpoint(i); err != nil {
				return err
			}
		} else if i.Cancel.Problem == "" {
			i.Cancel.Problem = TerminalUnproved
		}
	}
	if i.Terminal.Kind != "" && i.Cancel.Stage != Issued && i.Cancel.Receipt.Status != sessionview.Rejected {
		switch {
		case i.Terminal.natural() && (i.Cancel.Stage == Unissued || i.Terminal.Sequence > i.Cancel.Receipt.Sequence):
			// A verified natural end can win before cancel is issued or
			// after its intent is admitted.
			i.Cancel.Problem = ""
		case i.interruptionProved():
			i.Cancel.Problem = ""
		default:
			i.Cancel.Problem = TurnEndedOther
		}
	}
	i.Reconcile = c.finalObservation(ctx, &i)
	i.rememberConflict(i.Reconcile)
	return a.checkpoint(i)
}

func (i *Intent) rememberConflict(problem Problem) {
	if i.Conflict == "" && (problem == TurnChanged || problem == GoalStateChanged) {
		i.Conflict = problem
	}
}

func (c Coordinator) finalObservation(ctx context.Context, i *Intent) Problem {
	if err := c.Admit(ctx, i.Target); err != nil {
		return AuthorityChanged
	}
	state, err := c.Observe(ctx, i.Target)
	bound, valid := i.Target.observation(state)
	before := i.latestBound()
	if i.FinalIdle.Sequence > before.Sequence {
		before = i.FinalIdle
	}
	if err != nil || !valid || !follows(before, bound) || bound.Sequence < i.Cancel.Receipt.Sequence ||
		c.VerifyChain(ctx, i.Target, before, bound) != nil {
		return IdleUnproved
	}
	if state.ActiveGoals.ActiveGoalCount != 0 || state.ActiveGoals.GoalSetRevision != i.Pause.Receipt.GoalSetRevision {
		return GoalStateChanged
	}
	if state.Active {
		if state.ActiveTurnID != i.Goals.TurnID {
			return TurnChanged
		}
		return IdleUnproved
	}
	if i.Goals.TurnID != "" && i.Terminal.Kind == "" {
		return TerminalUnproved
	}
	if err := c.Admit(ctx, i.Target); err != nil || ctx.Err() != nil {
		return AuthorityChanged
	}
	if i.Conflict != "" {
		return i.Conflict
	}
	i.FinalIdle = bound
	return ""
}

func (c Coordinator) chain(ctx context.Context, target Target, a, b Bound) bool {
	if a.Sequence > b.Sequence {
		a, b = b, a
	}
	return follows(a, b) && c.VerifyChain(ctx, target, a, b) == nil
}

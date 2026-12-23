package web

import (
	"context"
	"crypto/hmac"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const snajpagentStopTimeout = 15 * time.Second

type snajpagentWebStop struct {
	server           *Server
	runtime          *snajpagentHistoryRuntime
	grant            *snajpagentHistoryGrant
	lead             *snajpagentHistoryLead
	transport        *snajpagentHistoryTransport
	transition       *os.File
	store            *inputdelivery.ManagedStore
	provision        inputdelivery.ManagedProvisionScope
	identity         backend.Identity
	target           stop.Target
	operationID      string
	selector         string
	continueUnissued bool
	predecessor      *stop.Intent
	ctx              context.Context
	cancelPhase      context.CancelFunc
	selectedParent   context.Context
	publishParent    context.Context
	actionCtx        context.Context
	actionCancel     context.CancelFunc
	recoveryCtx      context.Context
	recoveryCancel   context.CancelFunc
	release          func()
	fresh            hostcontroller.HostObservation
	held             bool
	publishing       bool
	retire           bool
	withdraw         uint64
}

func (s *Server) resolveSnajpagentWebStop(ctx context.Context, slug string) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	scope := s.snajpagentHistoryScope(slug)
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if grant == nil || grant.audience.receipt != scope || transport == nil {
		return target, sessionlaunch.ErrHeld
	}
	selector, _ := ctx.Value(snajpagentStopSelectorKey{}).(string)
	timeout := snajpagentStopTimeout
	if selector != "" {
		timeout = stop.SelectedOperationTimeout
	}
	ingress, _ := ctx.Value(snajpagentStopIngressKey{}).(time.Time)
	parent, cancelParent := context.WithCancel(ctx)
	var selectedParent context.Context
	firstEnd := time.Now().Add(timeout)
	if selector != "" && !ingress.IsZero() {
		selectedParent = parent
		firstEnd = ingress.Add(stop.SelectedOperationTimeout)
	}
	ctx, cancelPhase := context.WithDeadline(parent, firstEnd)
	actionCtx, actionCancel := context.WithCancel(grant.ctx)
	recoveryCtx, recoveryCancel := context.WithCancel(grant.ctx)
	stopServer := context.AfterFunc(s.operationContext, cancelParent)
	stopGrant := context.AfterFunc(grant.ctx, cancelParent)
	op := &snajpagentWebStop{server: s, runtime: runtime, grant: grant, transport: transport, selector: selector,
		ctx: ctx, cancelPhase: cancelPhase, selectedParent: selectedParent,
		actionCtx: actionCtx, actionCancel: actionCancel, recoveryCtx: recoveryCtx, recoveryCancel: recoveryCancel}
	var unlockTransition, unlockDestination func()
	op.release = func() {
		op.fresh = hostcontroller.HostObservation{}
		if op.publishing {
			runtime.publication.RUnlock()
		}
		if op.store != nil {
			_ = op.store.Close(context.WithoutCancel(ctx))
			op.store = nil
		}
		if unlockDestination != nil {
			unlockDestination()
		}
		if op.lead != nil {
			op.lead.release()
		}
		if unlockTransition != nil {
			unlockTransition()
		}
		actionCancel()
		recoveryCancel()
		stopServer()
		stopGrant()
		op.cancelPhase()
		cancelParent()
		if op.withdraw != 0 {
			runtime.clearHistoryGrants(op.withdraw, false)
		} else if op.retire {
			runtime.retireHistoryGrant(grant)
		}
	}
	defer func() {
		if err != nil {
			op.release()
		}
	}()

	wait, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopWaiting()
	op.transition, unlockTransition, err = s.acquireTransitionContext(wait, unix.LOCK_SH)
	if err != nil || op.transition == nil {
		return target, sessionlaunch.ErrHeld
	}
	_, observed := runtime.observedHistoryGrant(scope)
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(op.transition, s.config.TransitionLock) {
			return errSnajpagentHistoryAuthority
		}
		return s.checkSnajpagentHistoryAuthority(ctx, op.transition, false)
	}
	slugLock, err := session.LockExistingRuntimeSharedContext(wait, s.config.AuthorityDir, slug)
	stopWaiting()
	if err != nil {
		return target, err
	}
	op.lead, err = s.openProtectedHistoryLeadLocked(ctx, scope, slugLock, check)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			op.withdraw = observed
		}
		return target, err
	}
	ref := grant.audience.handle.Conversation
	op.target = stop.Target{Execution: grant.audience.handle, OriginalRoot: op.lead.custody.Owner.SessionID,
		BindingRevision: op.lead.originalBinding.Revision, Owner: op.lead.custody.Owner}
	// Custody can outlast the initial lock wait. Bound just destination acquisition here.
	destinationWait, stopDestination := context.WithTimeout(ctx, 200*time.Millisecond)
	var onContention func()
	if installed := s.config.SnajpagentNew; installed != nil && installed.DurableSend {
		var triedPriority bool
		var releasePriority func()
		defer func() {
			if releasePriority != nil {
				releasePriority()
			}
		}()
		onContention = func() {
			if !triedPriority && destinationWait.Err() == nil && s.snajpagentPlainSendPriority.hasYieldableWorker(op.target.Execution) {
				triedPriority = true
				releasePriority = op.prioritizePlainSend(destinationWait)
			}
		}
	}
	unlockDestination, err = op.lead.lockDeliveryDestinationOnContention(destinationWait, s, ref, onContention)
	stopDestination()
	if err != nil {
		return target, err
	}
	op.fresh, _, _, err = observeSnajpagentHistoryOwner(ctx, runtime.services.protected.host, op.lead.custody)
	if err != nil {
		return target, err
	}
	op.identity = backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: op.lead.custody.Spec.Worker.WorkingDirectory, Generation: grant.audience.handle.Generation}
	store := stop.Store{Root: scope.UserStateRoot}
	intent, loadErr := store.ReadCurrent(op.target)
	switch {
	case loadErr == nil && (op.selector == "" || op.selector == intent.OperationID):
		op.operationID = intent.OperationID
		if op.checkAdmission(ctx, true) != nil {
			return target, sessionlaunch.ErrHeld
		}
		if op.selector != "" && intent.FinalIdle == (stop.Bound{}) &&
			(intent.Pause.Stage == stop.Unissued || intent.Cancel.Stage == stop.Unissued) {
			op.continueUnissued = op.checkAdmission(ctx, false) == nil
		}
	case errors.Is(loadErr, os.ErrNotExist) && op.selector == "" && !s.snajpagentSelectedStop():
		if op.checkAdmission(ctx, false) != nil {
			return target, sessionlaunch.ErrHeld
		}
	default:
		if op.selector == "" || op.checkAdmission(ctx, false) != nil {
			return target, sessionlaunch.ErrHeld
		}
		if retired, err := store.RetiredOperation(op.target, op.selector); retired || err != nil {
			return target, sessionlaunch.ErrHeld
		}
		if !errors.Is(loadErr, os.ErrNotExist) {
			settled, err := store.ReadSettledVerified(ctx, op.target, func(ctx context.Context, prior stop.Intent) error {
				if prior.OperationID == op.selector {
					return stop.ErrConflict
				}
				if prior.Target != op.target {
					if err := s.verifySnajpagentPreviousStop(ctx, op.lead, op.target, prior, op.fresh.ControlGroup, nil, op.recheck); err != nil {
						return err
					}
				}
				op.predecessor = &prior
				return op.recheck(ctx)
			})
			if err != nil || settled.OperationID == "" {
				return target, sessionlaunch.ErrHeld
			}
		}
	}
	op.provision = inputdelivery.ManagedProvisionScope{WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace, StoreVersion: op.runtime.services.protected.storeVersion}
	gate := func(_ context.Context, run func() error) error { return run() }
	op.store, err = inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, op.provision, gate)
	if err != nil {
		return target, err
	}
	if err := op.recheck(ctx); err != nil {
		return target, err
	}
	return conversation.BackendTarget{
		Identity: op.identity, Operations: backend.Operations{Verify: op, Stop: op},
		Capabilities: conversation.Capabilities{Interrupt: true}, MutationLock: op, Release: op.release,
	}, nil
}

func (op *snajpagentWebStop) Verify(ctx context.Context, identity backend.Identity) error {
	if identity != op.identity || ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	// The shared handler also bounds Verify on a child of the request.
	var verify context.Context
	var cancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		verify, cancel = context.WithDeadline(op.ctx, deadline)
	} else {
		verify, cancel = context.WithCancel(op.ctx)
	}
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	return op.recheck(verify)
}

func (op *snajpagentWebStop) Lock(ctx context.Context) error {
	if op.held || op.store == nil || ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	// Lock receives the request parent already inherited by op.ctx.
	if err := op.recheck(op.ctx); err != nil {
		return err
	}
	op.held = true
	return nil
}

func (op *snajpagentWebStop) Unlock() {
	if op.publishing {
		op.transport.finish()
	}
	op.held = false
}

func (op *snajpagentWebStop) recheck(ctx context.Context) error {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	return op.recheckLocked(ctx)
}

func (op *snajpagentWebStop) recheckLocked(ctx context.Context) error {
	if !op.currentGrantLocked(ctx) {
		return sessionlaunch.ErrHeld
	}
	current, err := op.lead.reopen(ctx, op.grant.audience.receipt)
	return op.compareCustodyLocked(ctx, current, err)
}

func (op *snajpagentWebStop) currentGrantLocked(ctx context.Context) bool {
	return op.runtime.grants[op.grant.audience.receipt] == op.grant && ctx.Err() == nil && op.ctx.Err() == nil &&
		op.lead.audience == op.grant.audience && op.target.Execution == op.grant.audience.handle
}

func (op *snajpagentWebStop) compareCustodyLocked(ctx context.Context, current sessionlaunch.LeadCustody, err error) error {
	if err != nil || !reflect.DeepEqual(current, op.lead.custody) {
		op.noteCustodyLossLocked(ctx)
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (op *snajpagentWebStop) noteCustodyLossLocked(ctx context.Context) {
	if ctx.Err() != nil || op.ctx.Err() != nil {
		return
	}
	if op.lead.authorityLost {
		op.withdraw = op.runtime.nextGrant
	} else {
		op.retire = true
	}
}

// A priority hint needs independent current Stop write authority. It does
// not admit the operation or change the recovery path.
func (op *snajpagentWebStop) prioritizePlainSend(ctx context.Context) func() {
	admit := op.runtime.services.protected.admitStop
	if admit == nil || op.lead.automaticGoal && !op.lead.custody.Spec.Worker.GoalPolicyV1 ||
		admit(ctx, op.grant.audience.receipt, op.lead.custody, op.lead.selection) != nil {
		return nil
	}
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	if !op.currentGrantLocked(ctx) {
		return nil
	}
	current, err := op.lead.reopen(ctx, op.grant.audience.receipt)
	if err != nil || !reflect.DeepEqual(current, op.lead.custody) || ctx.Err() != nil {
		return nil
	}
	return op.server.snajpagentPlainSendPriority.awaitStop(op.target.Execution)
}

func (op *snajpagentWebStop) checkAdmission(ctx context.Context, recovery bool) error {
	admit := op.runtime.services.protected.admitStop
	cancel := op.actionCancel
	lifetime := op.actionCtx
	if recovery {
		admit = op.runtime.services.protected.admitStopRecovery
		cancel = op.recoveryCancel
		lifetime = op.recoveryCtx
	}
	if lifetime.Err() != nil || op.grant.ctx.Err() != nil || admit == nil || op.lead.automaticGoal && !op.lead.custody.Spec.Worker.GoalPolicyV1 ||
		admit(ctx, op.grant.audience.receipt, op.lead.custody, op.lead.selection) != nil ||
		op.recheck(ctx) != nil {
		cancel()
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (op *snajpagentWebStop) readAdmission(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
	if scope != op.grant.audience.receipt || op.recheck(ctx) != nil {
		return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
	}
	return op.lead.admit(ctx, scope)
}

// Used only inside the full custody reader. Each receipt check still joins the
// current grant and real leaf admission without recursively reopening custody.
func (op *snajpagentWebStop) admitReopeningReceipt(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	if scope != op.grant.audience.receipt || !op.currentGrantLocked(ctx) {
		return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
	}
	proof, err := op.lead.admit(ctx, scope)
	if err != nil {
		op.noteCustodyLossLocked(ctx)
	}
	return proof, err
}

func (op *snajpagentWebStop) closeStore(ctx context.Context) error {
	if op.store == nil {
		return sessionlaunch.ErrHeld
	}
	store := op.store
	op.store = nil
	return store.Close(context.WithoutCancel(ctx))
}

func (op *snajpagentWebStop) checkWriter(ctx context.Context, current sessionlaunch.LeadCustody) error {
	app := current.Spec.Descriptor.AppStorePath
	if err := op.server.requireSnajpagentWriter(ctx, app); err == nil {
		return nil
	}
	if op.lead.checkRecovery == nil {
		return stop.ErrHeld
	}
	packages, err := ReadSnajpagentRecoveryPackages(ctx, op.grant.audience.receipt, current, nil,
		op.admitReopeningReceipt, op.lead.checkRecovery)
	if err != nil || len(packages.Recovery) == 0 || packages.CurrentApp != app {
		return stop.ErrHeld
	}
	return op.server.requireSnajpagentRecoveryCommandWriter(ctx, app)
}

func (op *snajpagentWebStop) Stop(ctx context.Context, identity backend.Identity) (backend.StopResult, error) {
	if !op.held || identity != op.identity || op.store == nil || ctx.Err() != nil || op.fresh == (hostcontroller.HostObservation{}) {
		return backend.StopResult{}, sessionlaunch.ErrHeld
	}
	// The shared handler passes the same request context. Use the resolver's
	// child to keep the deadline through the action and response.
	ctx = op.ctx
	fresh := op.fresh
	op.fresh = hostcontroller.HostObservation{}
	access := snajpagentStopAccess{
		transition: op.transition, store: op.store, provision: op.provision, runtimeLock: op.lead.runtimeLock, web: op,
		read: op.readAdmission, readLifetime: op.grant.ctx, actionLifetime: op.actionCtx, recoveryLifetime: op.recoveryCtx,
		action: func(ctx context.Context, target stop.Target) error {
			if target != op.target {
				return stop.ErrConflict
			}
			return op.checkAdmission(ctx, false)
		},
		recover: func(ctx context.Context, target stop.Target) error {
			if target != op.target {
				return stop.ErrConflict
			}
			return op.checkAdmission(ctx, true)
		},
		mode: func(ctx context.Context, lead sessionlaunch.LeadCustody, group string) error {
			if !reflect.DeepEqual(lead, op.lead.custody) || group != fresh.ControlGroup || op.lead.automaticGoal && !op.lead.custody.Spec.Worker.GoalPolicyV1 {
				return stop.ErrHeld
			}
			return op.runtime.services.protected.checkPair(ctx)
		},
		qualify: func(ctx context.Context, executable string) error {
			app := op.lead.custody.Spec.Descriptor.AppStorePath
			if executable != filepath.Join(app, "bin", "snajpagent") || op.checkWriter(ctx, op.lead.custody) != nil {
				return stop.ErrHeld
			}
			return op.runtime.services.protected.checkPair(ctx)
		},
		host: op.runtime.services.protected.host, fresh: fresh,
	}
	if direct := op.runtime.services.protected.direct; direct != nil {
		access.connect = direct.connect
	}
	if op.selector != "" {
		access.selected = true
		access.continueUnissued = op.continueUnissued
		if op.operationID == "" {
			access.selection = &stop.Selected{OperationID: op.selector, Authorize: func(ctx context.Context, prior *stop.Intent, state sessionview.State) error {
				if !reflect.DeepEqual(prior, op.predecessor) {
					return stop.ErrConflict
				}
				var predecessor string
				if prior != nil {
					predecessor = prior.OperationID
				}
				want := snajpagentStopFrontier(op.runtime.key, op.grant, op.target, predecessor, state, op.lead.binding.Revision)
				if !hmac.Equal([]byte(want), []byte(op.selector)) {
					return stop.ErrConflict
				}
				return op.checkAdmission(ctx, false)
			}}
			if op.selectedParent != nil {
				access.selection.BeginCancel = op.beginCancel
			}
			if op.predecessor != nil && op.predecessor.Target != op.target {
				access.selection.VerifyPredecessor = func(ctx context.Context, prior stop.Intent, state sessionview.State) error {
					if prior != *op.predecessor {
						return stop.ErrConflict
					}
					return op.server.verifySnajpagentPreviousStop(ctx, op.lead, op.target, prior, fresh.ControlGroup, &state, op.recheck)
				}
			}
			access.predecessor = op.predecessor
		}
	}
	var outcome stop.Outcome
	var err error
	if op.operationID == "" {
		outcome, err = op.server.stopSnajpagentLead(ctx, op.target, access)
	} else {
		outcome, err = op.server.reconcileSnajpagentStop(ctx, op.target, op.operationID, access)
	}
	// The selected Stop may have moved to Cancel or to passive publication.
	ctx = op.ctx
	if closeErr := op.closeStore(ctx); closeErr != nil {
		return backend.StopResult{}, errors.Join(err, closeErr)
	}
	if check := op.checkAdmission(ctx, op.operationID != ""); check != nil {
		return backend.StopResult{}, check
	}
	op.runtime.publication.RLock()
	if check := op.recheckLocked(ctx); check != nil {
		op.runtime.publication.RUnlock()
		return backend.StopResult{}, check
	}
	if check := op.transport.boundJSON(op.ctx); check != nil || ctx.Err() != nil || op.ctx.Err() != nil {
		op.runtime.publication.RUnlock()
		return backend.StopResult{}, sessionlaunch.ErrHeld
	}
	if ctx.Err() != nil || op.ctx.Err() != nil {
		op.transport.abortUnfinished()
		op.runtime.publication.RUnlock()
		panic(http.ErrAbortHandler)
	}
	op.publishing = true
	return outcome.Result, err
}

// beginCancel is called once, after the coordinator has synced the complete
// Pause, closed its lease and re-admitted the exact operation on the first child.
func (op *snajpagentWebStop) beginCancel(first context.Context) (context.Context, error) {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	if op.selectedParent == nil || !op.currentGrantLocked(first) || op.actionCtx.Err() != nil ||
		op.grant.ctx.Err() != nil || op.selectedParent.Err() != nil || op.server.operationContext.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	firstEnd, bounded := first.Deadline()
	if !bounded || !time.Now().Before(firstEnd) {
		return nil, context.DeadlineExceeded
	}
	next, cancel := context.WithTimeout(op.selectedParent, stop.SelectedOperationTimeout)
	if first.Err() != nil || op.ctx.Err() != nil || next.Err() != nil || !time.Now().Before(firstEnd) {
		cancel()
		return nil, sessionlaunch.ErrHeld
	}
	op.cancelPhase()
	op.ctx, op.cancelPhase = next, cancel
	op.publishParent = op.selectedParent
	op.selectedParent = nil
	return next, nil
}

// After synced interruption and idle, only passive publication may use the
// original ingress parent. Both effect phases must finish on their own clocks.
func (op *snajpagentWebStop) beginPublication(child context.Context, outcome stop.Outcome) (context.Context, error) {
	parent := op.publishParent
	if parent == nil || outcome.OperationID != op.selector || !outcome.Result.Complete() ||
		!outcome.Result.Interrupted || !outcome.Result.Idle {
		return child, nil
	}
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	childEnd, childBounded := child.Deadline()
	parentEnd, parentBounded := parent.Deadline()
	if child != op.ctx || !op.currentGrantLocked(child) || op.grant.ctx.Err() != nil || op.actionCtx.Err() != nil ||
		parent.Err() != nil || op.server.operationContext.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	if now := time.Now(); !childBounded || !parentBounded || !now.Before(childEnd) || !now.Before(parentEnd) {
		return nil, sessionlaunch.ErrHeld
	}
	op.ctx, op.publishParent = parent, nil
	return parent, nil
}

// The caller keeps its original transition SH and exact admitted workspace
// store through return. The grants and the paired execution mode are
// independently admitted by that caller.
type snajpagentStopAccess struct {
	transition *os.File
	store      *inputdelivery.ManagedStore
	provision  inputdelivery.ManagedProvisionScope
	// runtimeLock is borrowed together with the caller's Team SH and exact
	// destination EX. A nil web operation retains the standalone lock path.
	runtimeLock *os.File
	web         *snajpagentWebStop
	read        SnajpagentReceiptAdmit
	action      func(context.Context, stop.Target) error
	recover     func(context.Context, stop.Target) error
	// Each lifetime belongs to the original grant for this exact caller and
	// target. The caller cancels it synchronously on withdrawal. Publication
	// checks the original read and action or recovery without waiting.
	readLifetime, actionLifetime, recoveryLifetime context.Context
	// mode reattests this exact Ready invocation and cgroup for the original
	// gateway New/direct pair. It requires no fallback, automatic portal
	// dispatch or boot reissue, and Restart=no on the qualified unit. It may
	// wait. The caller must retain that mode under the held exclusions through
	// the decisive read, action and recovery checks and their use. Those
	// checks must use the held authority without a wait that releases it.
	mode    func(context.Context, sessionlaunch.LeadCustody, string) error
	qualify func(context.Context, string) error
	host    snajpagentHistoryHost
	fresh   hostcontroller.HostObservation

	selected         bool
	continueUnissued bool
	selection        *stop.Selected
	predecessor      *stop.Intent

	connect func(context.Context, string, string, ownerlaunch.Owner, string) (*sessionview.Client, func(context.Context) error, error)
	journal func(context.Context, string, string, ownerlaunch.Owner, string) (*os.File, *os.File, sessionview.State, func(context.Context) error, error)
	idlePin func(context.Context, string, string, ownerlaunch.Owner, string) (snajpagentDirectPin, error)
}

type snajpagentStopCall struct {
	server             *Server
	access             snajpagentStopAccess
	scope              SnajpagentReceiptScope
	target             stop.Target
	lead               sessionlaunch.LeadCustody
	admission          SnajpagentReceiptAdmission
	runtimeLock        *os.File
	runtimeLockPath    string
	executable, dotdir string
	fresh              hostcontroller.HostObservation
	group              string
	recovery           bool
	actionLost         error
	store              stop.Store
	intent             snajpagentStopIntent
	intentRequired     bool
	predecessor        *stop.Intent
	checkClaims        func() error
	releaseClaims      func()
}

// These fields survive every Stop checkpoint. The full target is held by the call.
type snajpagentStopIntent struct {
	operationID, pauseID, cancelID string
	initial                        stop.Bound
	goals                          sessionview.ActiveGoals
}

func (s *Server) stopSnajpagentLead(ctx context.Context, target stop.Target, access snajpagentStopAccess) (stop.Outcome, error) {
	return s.runSnajpagentStop(ctx, target, "", access)
}

func (s *Server) reconcileSnajpagentStop(ctx context.Context, target stop.Target, operationID string, access snajpagentStopAccess) (stop.Outcome, error) {
	if !snajpagentNativeID.MatchString(operationID) {
		return stop.Outcome{}, stop.ErrConflict
	}
	return s.runSnajpagentStop(ctx, target, operationID, access)
}

func (s *Server) runSnajpagentStop(ctx context.Context, target stop.Target, operationID string, access snajpagentStopAccess) (stop.Outcome, error) {
	if access.web == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, snajpagentStopTimeout)
		defer cancel()
	}
	ref := target.Execution.Conversation
	scope := SnajpagentReceiptScope{WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: ref.Session.Slug}
	if !scope.valid() || ref.Session.Workspace != scope.Workspace || ref.Backend != snajpagentNewBackend ||
		ref.Member != "lead" || !messageDigestPattern.MatchString(ref.Session.Incarnation) ||
		!messageDigestPattern.MatchString(ref.Incarnation) || !snajpagentNativeID.MatchString(ref.NativeID) ||
		access.store == nil || access.read == nil || access.mode == nil || access.qualify == nil || access.host == nil ||
		(operationID == "" && access.action == nil) || (operationID != "" && access.recover == nil) {
		return stop.Outcome{}, stop.ErrHeld
	}
	if err := access.checkPublicationLifetime(ctx, operationID != ""); err != nil {
		return stop.Outcome{}, err
	}
	if err := s.requireRegisteredWorkspace(ctx, access.transition); err != nil {
		return stop.Outcome{}, err
	}
	runtimeLock := access.runtimeLock
	release := func() {}
	if runtimeLock == nil {
		var err error
		runtimeLock, release, err = s.lockSnajpagentStop(ctx, ref)
		if err != nil {
			return stop.Outcome{}, err
		}
	}
	defer release()

	if access.connect == nil {
		access.connect = ownerlaunch.ConnectView
	}
	if access.journal == nil {
		access.journal = ownerlaunch.OpenStopJournal
	}
	if access.idlePin == nil {
		access.idlePin = openSnajpagentDirectPin
	}
	call := &snajpagentStopCall{server: s, access: access, scope: scope, target: target, recovery: operationID != "",
		runtimeLock: runtimeLock, runtimeLockPath: filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")}
	defer call.closeClaims()
	lead, err := call.openLead(ctx)
	if err != nil {
		return stop.Outcome{}, err
	}
	call.lead = lead
	call.executable = filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	call.dotdir = filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	if access.web == nil {
		call.fresh, _, _, err = observeSnajpagentHistoryOwner(ctx, access.host, lead)
	} else {
		call.fresh = access.fresh
		_, err = verifySnajpagentRunningOwner(ctx, access.host, lead, call.fresh)
	}
	if err != nil {
		return stop.Outcome{}, err
	}
	call.group = call.fresh.ControlGroup
	if err := call.openHold(ctx, operationID); err != nil {
		return stop.Outcome{}, err
	}
	ref.NativeID = ""
	reader := stop.EvidenceReader{Admit: call.evidence, VerifyHelper: func(ctx context.Context, executable string) error {
		if executable != call.executable {
			return stop.ErrHeld
		}
		return call.checkRuntime(ctx)
	}}
	coordinator := stop.Coordinator{
		Store: call.store,
		Lock: func(ctx context.Context, scope agentbackend.ConversationRef) (func(), error) {
			if scope != ref {
				return nil, stop.ErrConflict
			}
			return func() {}, call.checkRuntime(ctx) // The caller already owns these exact destination locks.
		},
		Admit: call.admit,
		Preflight: func(ctx context.Context, target stop.Target, pauseID, cancelID string) error {
			if err := access.qualify(ctx, call.executable); err != nil {
				return err
			}
			store := snajpagentDeliveryStore{managed: access.store, scope: access.provision}
			check, release, err := s.lockSnajpagentWriterClaims(ctx, store, unix.LOCK_SH)
			if err != nil {
				return err
			}
			call.checkClaims, call.releaseClaims = check, release
			writer := call.lead
			if access.web != nil {
				writer = access.web.lead.writerCustody()
			}
			if call.predecessor == nil {
				if err := s.preflightSnajpagentStop(ctx, access.transition, store, writer, target, pauseID, cancelID); err != nil {
					return err
				}
			} else if err := s.preflightSnajpagentStopRollover(ctx, access.transition, store, writer, target, *call.predecessor, pauseID, cancelID); err != nil {
				return err
			}
			if _, err := fenceSnajpagentLeadContacts(ctx, access.host, writer); err != nil {
				return err
			}
			call.intent.pauseID, call.intent.cancelID = pauseID, cancelID
			return nil
		},
		Observe: call.observe, Acquire: call.acquire, LookupPause: call.lookupPause, LookupCancel: call.lookupCancel,
		VerifyChain: reader.VerifyChain, ReadTerminal: reader.ReadTerminal,
	}
	var outcome stop.Outcome
	switch {
	case call.recovery && access.selected:
		outcome, err = coordinator.ReconcileSelected(ctx, target, operationID, access.continueUnissued)
	case call.recovery:
		outcome, err = coordinator.Reconcile(ctx, target, operationID)
	case access.selection != nil:
		outcome, err = coordinator.StartSelected(ctx, target, *access.selection)
	default:
		outcome, err = coordinator.Stop(ctx, target)
	}
	if access.web != nil {
		ctx = access.web.ctx
	}
	if errors.Is(err, stop.ErrConflict) {
		return stop.Outcome{}, err
	}
	if call.intentRequired && call.intent.operationID == "" {
		// First publication never returned to the coordinator's admit cut.
		return stop.Outcome{}, errors.Join(err, stop.ErrHeld)
	}
	if access.web != nil && !call.recovery && access.selection != nil && err == nil && call.intent.operationID == outcome.OperationID {
		var transferErr error
		ctx, transferErr = access.web.beginPublication(ctx, outcome)
		if transferErr != nil {
			return stop.Outcome{}, transferErr
		}
	}
	if check := call.publication(ctx, outcome); check != nil {
		return stop.Outcome{}, errors.Join(err, check)
	}
	if check := call.access.checkPublicationLifetime(ctx, call.recovery); check != nil {
		return stop.Outcome{}, errors.Join(err, check)
	}
	return outcome, err
}

func (a *snajpagentStopAccess) checkPublicationLifetime(ctx context.Context, recovery bool) error {
	selected := a.actionLifetime
	if recovery {
		selected = a.recoveryLifetime
	}
	if a.readLifetime == nil || selected == nil || a.readLifetime.Done() == nil || selected.Done() == nil ||
		a.readLifetime.Err() != nil || selected.Err() != nil {
		return stop.ErrHeld
	}
	return ctx.Err()
}

func (c *snajpagentStopCall) openHold(ctx context.Context, operationID string) error {
	c.store = stop.Store{Root: c.scope.UserStateRoot}
	if err := c.checkMode(ctx); err != nil {
		return err
	}
	if _, err := c.read(ctx, c.scope); err != nil {
		return err
	}
	if prior := c.access.predecessor; prior != nil {
		intent, err := c.store.ReadCurrent(prior.Target)
		if err != nil || intent != *prior || c.access.selection == nil {
			return stop.ErrConflict
		}
		c.predecessor = &intent
		return c.checkRuntime(ctx)
	}
	intent, err := c.loadIntent()
	switch {
	case err == nil:
		if operationID != "" && intent.OperationID != operationID {
			return stop.ErrConflict
		}
		c.intentRequired = true
		c.intent = snajpagentStopIntent{intent.OperationID, intent.PauseID, intent.CancelID, intent.Initial, intent.Goals}
	case !errors.Is(err, os.ErrNotExist) || c.recovery:
		return errors.Join(stop.ErrHeld, err)
	}
	return c.checkRuntime(ctx)
}

func (c *snajpagentStopCall) loadIntent() (stop.Intent, error) {
	return loadSnajpagentStopIntent(c.scope.UserStateRoot, c.target)
}

func loadSnajpagentStopIntent(root string, target stop.Target) (stop.Intent, error) {
	return (stop.Store{Root: root}).ReadCurrent(target)
}

func (c *snajpagentStopCall) checkIntent(ctx context.Context) error {
	// A name without its exact record is uncertainty, even before publication.
	if c.predecessor != nil {
		prior, err := c.store.ReadCurrent(c.predecessor.Target)
		if err == nil && prior == *c.predecessor {
			return c.checkRuntime(ctx)
		}
	}
	saved, err := c.loadIntent()
	if !c.intentRequired {
		if !errors.Is(err, os.ErrNotExist) {
			return stop.ErrHeld
		}
		return c.checkRuntime(ctx)
	}
	if err != nil || saved.PauseID != c.intent.pauseID || saved.CancelID != c.intent.cancelID ||
		saved.Initial != c.intent.initial || saved.Goals != c.intent.goals ||
		c.intent.operationID != "" && saved.OperationID != c.intent.operationID {
		return stop.ErrHeld
	}
	if c.access.selection != nil && saved.OperationID != c.access.selection.OperationID {
		return stop.ErrHeld
	}
	c.predecessor = nil
	c.intent.operationID = saved.OperationID
	return c.checkRuntime(ctx)
}

func (c *snajpagentStopCall) checkMode(ctx context.Context) error {
	if err := c.checkRuntime(ctx); err != nil {
		return err
	}
	if err := c.access.mode(ctx, c.lead, c.group); err != nil {
		return errors.Join(stop.ErrHeld, err)
	}
	return c.checkRuntime(ctx)
}

func (s *Server) lockSnajpagentStop(ctx context.Context, ref agentbackend.ConversationRef) (*os.File, func(), error) {
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, ref.Session.Slug)
	if err != nil {
		return nil, nil, err
	}
	teams, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		runtime.Close()
		return nil, nil, err
	}
	team, err := teams.LockOperationShared(ctx, ref.Session.Slug)
	if err != nil {
		runtime.Close()
		return nil, nil, err
	}
	conversation, err := teams.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
	if err != nil {
		team()
		runtime.Close()
		return nil, nil, err
	}
	release := func() {
		conversation()
		team()
		runtime.Close()
	}
	file, err := runtime.DuplicateForChild()
	if err != nil {
		release()
		return nil, nil, err
	}
	return file, func() {
		file.Close()
		release()
	}, nil
}

func (c *snajpagentStopCall) checkRuntime(ctx context.Context) error {
	if !sameSnajpagentHistoryLock(c.runtimeLock, c.runtimeLockPath) {
		return stop.ErrHeld
	}
	return ctx.Err()
}

func (c *snajpagentStopCall) read(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
	return c.readWithAdmission(ctx, scope, c.access.read)
}

func (c *snajpagentStopCall) readWithAdmission(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (SnajpagentReceiptAdmission, error) {
	var zero SnajpagentReceiptAdmission
	s := c.server
	if scope != c.scope || c.checkRuntime(ctx) != nil || s.requireRegisteredWorkspace(ctx, c.access.transition) != nil ||
		s.requireCurrentHostProfileIdentity() != nil || s.requireMaintenanceAdmission() != nil {
		return zero, stop.ErrHeld
	}
	if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != s.config.PackageRoot {
		return zero, stop.ErrHeld
	}
	if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
		requireNoSnajpagentUpdate(scope) != nil || session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
		return zero, stop.ErrHeld
	}
	if c.recovery {
		if err := c.access.recover(ctx, c.target); err != nil {
			return zero, err
		}
	}
	proof, err := admit(ctx, scope)
	if err != nil {
		return zero, err
	}
	if err := c.checkRuntime(ctx); err != nil {
		return zero, err
	}
	if c.admission == zero {
		c.admission = proof
	}
	if c.admission != proof {
		return zero, stop.ErrHeld
	}
	return proof, nil
}

func (c *snajpagentStopCall) openLead(ctx context.Context) (sessionlaunch.LeadCustody, error) {
	var zero sessionlaunch.LeadCustody
	scope := c.scope
	if op := c.access.web; op != nil {
		current, err := c.reopenWebLead(ctx, op)
		if err != nil ||
			current.Spec.Worker.ManagedNewV1 == "" ||
			op.checkWriter(ctx, current) != nil {
			return zero, stop.ErrHeld
		}
		if _, _, err := current.Origin(); err != nil {
			return zero, stop.ErrHeld
		}
		if c.target != (stop.Target{Execution: op.lead.audience.handle, OriginalRoot: current.Owner.SessionID,
			BindingRevision: op.lead.originalBinding.Revision, Owner: current.Owner}) {
			return zero, stop.ErrConflict
		}
		return current, nil
	}
	if _, err := c.read(ctx, scope); err != nil {
		return zero, err
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.Revision != 3 ||
		binding.State != "ready" || len(binding.Conversations) != 1 {
		return zero, stop.ErrHeld
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, c.read)
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" ||
		c.server.requireSnajpagentWriter(ctx, lead.Spec.Descriptor.AppStorePath) != nil {
		return zero, stop.ErrHeld
	}
	if _, _, err := lead.Origin(); err != nil {
		return zero, stop.ErrHeld
	}
	row := binding.Conversations[0]
	target := stop.Target{
		Execution: agentbackend.ExecutionHandle{Conversation: agentbackend.ConversationRef{
			Session: agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: binding.SessionIncarnation},
			Backend: binding.Backend, Member: row.Address, Incarnation: row.Incarnation, NativeID: row.NativeID,
		}, Generation: lead.Owner.InstanceID},
		OriginalRoot: lead.Owner.SessionID, BindingRevision: binding.Revision, Owner: lead.Owner,
	}
	if target != c.target || row.NativeID != lead.Owner.SessionID || row.State != "ready" {
		return zero, stop.ErrConflict
	}
	if c.lead.Phase != "" && !reflect.DeepEqual(c.lead, lead) {
		return zero, stop.ErrHeld
	}
	return lead, nil
}

func (c *snajpagentStopCall) reopenWebLead(ctx context.Context, op *snajpagentWebStop) (sessionlaunch.LeadCustody, error) {
	var denied bool
	current, err := op.lead.reopenAdmitted(ctx, c.scope, func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		proof, err := c.readWithAdmission(ctx, scope, op.admitReopeningReceipt)
		denied = err != nil
		return proof, err
	})
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	// An independent admission denial is already handled by its own check.
	// Retire or withdraw only for a failed custody proof under the current grant.
	if denied || !op.currentGrantLocked(ctx) || op.compareCustodyLocked(ctx, current, err) != nil {
		return sessionlaunch.LeadCustody{}, stop.ErrHeld
	}
	return current, nil
}

func (c *snajpagentStopCall) live(ctx context.Context, target stop.Target) error {
	return c.joinLive(ctx, target, false)
}

// The retained running observation belongs to this continuously admitted
// request. Only effect and publication cuts sample systemd again.
func (c *snajpagentStopCall) joinLive(ctx context.Context, target stop.Target, refresh bool) (err error) {
	defer func() {
		if err != nil {
			c.fresh = hostcontroller.HostObservation{}
		}
	}()
	if target != c.target {
		return stop.ErrConflict
	}
	if c.fresh == (hostcontroller.HostObservation{}) || ctx.Err() != nil {
		return stop.ErrHeld
	}
	lead, err := c.openLead(ctx)
	if err != nil {
		return err
	}
	if refresh {
		fresh, err := c.access.host.Inspect(ctx, lead.Host)
		if err != nil || fresh != c.fresh {
			return errors.Join(stop.ErrHeld, err)
		}
		c.fresh = fresh
	}
	if _, err := verifySnajpagentRunningOwner(ctx, c.access.host, lead, c.fresh); err != nil {
		return stop.ErrHeld
	}
	return c.checkMode(ctx)
}

func (c *snajpagentStopCall) observeAction(ctx context.Context) {
	if c.actionLost == nil {
		c.actionLost = c.access.action(ctx, c.target)
	}
}

// current is the decisive cut after wait-capable qualification. Recheck the
// same peer where present and leave only bounded local intent/lock work after
// the current read grant. The caller holds the attested mode over this cut.
func (c *snajpagentStopCall) current(ctx context.Context, peer func(context.Context) error) error {
	if peer != nil {
		if err := peer(ctx); err != nil {
			return err
		}
	}
	if _, err := c.read(ctx, c.scope); err != nil {
		return err
	}
	return c.checkIntent(ctx)
}

func (c *snajpagentStopCall) checkAction(ctx context.Context, peer func(context.Context) error) error {
	c.observeAction(ctx)
	if err := c.current(ctx, peer); err != nil {
		return err
	}
	return c.actionLost
}

func (c *snajpagentStopCall) admit(ctx context.Context, target stop.Target) error {
	if !c.recovery {
		c.observeAction(ctx)
	}
	if err := c.live(ctx, target); err != nil {
		return err
	}
	if c.recovery {
		return c.current(ctx, nil)
	}
	if err := c.checkAction(ctx, nil); err != nil {
		return err
	}
	if c.checkClaims != nil {
		if err := c.checkClaims(); err != nil {
			return err
		}
		if c.intentRequired {
			// A rollover can still read its predecessor before publication.
			// Release only once checkIntent has proved the new intent.
			if c.intent.operationID == "" {
				return stop.ErrHeld
			}
			c.closeClaims()
		}
	}
	if !c.intentRequired && c.intent.pauseID != "" {
		// The coordinator calls Admit once after reciprocal preflight, then
		// syncs publication. The next check requires that exact intent.
		c.intentRequired = true
	}
	return nil
}

func (c *snajpagentStopCall) closeClaims() {
	if c.releaseClaims != nil {
		c.releaseClaims()
		c.checkClaims, c.releaseClaims = nil, nil
	}
}

func (c *snajpagentStopCall) admitNative(ctx context.Context, target stop.Target) error {
	if err := c.live(ctx, target); err != nil {
		return err
	}
	return c.current(ctx, nil)
}

func (c *snajpagentStopCall) native(ctx context.Context, target stop.Target) (*sessionview.Client, func(context.Context) error, error) {
	if err := c.admitNative(ctx, target); err != nil {
		return nil, nil, err
	}
	return c.connectNative(ctx, target)
}

func (c *snajpagentStopCall) connectNative(ctx context.Context, target stop.Target) (*sessionview.Client, func(context.Context) error, error) {
	client, peer, err := c.access.connect(ctx, c.dotdir, c.executable, target.Owner, c.group)
	if err != nil {
		return nil, nil, err
	}
	if client == nil || peer == nil || client.Identity() != snajpagentStopIdentity(target) ||
		!client.Supports("observe") || !client.Supports("control") || !client.Supports("receipts") ||
		!client.Supports(sessionview.GoalPauseCapability) || !client.Supports(string(sessionview.TurnCancel)) ||
		!client.Supports(sessionview.DirectSubmitCapability) {
		if client != nil {
			_ = client.Close()
		}
		return nil, nil, sessionview.ErrUnsupported
	}
	return client, peer, nil
}

func snajpagentStopIdentity(target stop.Target) sessionview.Identity {
	return sessionview.Identity{SessionID: target.Owner.SessionID, InstanceID: target.Owner.InstanceID}
}

func snajpagentStopExecution(lead sessionlaunch.LeadCustody, state sessionview.State) bool {
	worker := lead.Spec.Worker
	policy := state.GoalPolicy
	if policy.Present() != worker.GoalPolicyV1 {
		return false
	}
	if policy.Present() {
		return !state.ManagedNewOffV1 && !state.ManagedNewSelectV1 && policy.Selectable == worker.AllowPrimarySelection
	}
	if worker.AllowPrimarySelection {
		return state.ManagedNewSelectV1 && !state.ManagedNewOffV1
	}
	return state.ManagedNewOffV1 && !state.ManagedNewSelectV1
}

func (c *snajpagentStopCall) observe(ctx context.Context, target stop.Target) (sessionview.State, error) {
	if err := c.admitNative(ctx, target); err != nil {
		return sessionview.State{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	client, peer, err := c.connectNative(ctx, target)
	if err != nil {
		return sessionview.State{}, err
	}
	defer client.Close()
	if err := c.checkMode(ctx); err != nil {
		return sessionview.State{}, err
	}
	if err := c.current(ctx, peer); err != nil {
		return sessionview.State{}, err
	}
	state, err := client.NextState(ctx)
	if err != nil {
		return sessionview.State{}, err
	}
	if !snajpagentStopExecution(c.lead, state) || state.ActiveGoals.Owner != snajpagentStopIdentity(target) || state.Active != (state.ActiveTurnID != "") ||
		state.ActiveGoals.TurnID != state.ActiveTurnID {
		return sessionview.State{}, stop.ErrConflict
	}
	if err := c.checkMode(ctx); err != nil {
		return sessionview.State{}, err
	}
	if err := c.current(ctx, peer); err != nil {
		return sessionview.State{}, err
	}
	if !c.intentRequired {
		c.intent.initial = stop.Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		c.intent.goals = state.ActiveGoals
	}
	return state, nil
}

func (c *snajpagentStopCall) acquire(ctx context.Context, target stop.Target) (stop.Lease, error) {
	c.observeAction(ctx)
	if c.actionLost != nil {
		return nil, c.actionLost
	}
	if err := c.access.qualify(ctx, c.executable); err != nil {
		return nil, err
	}
	client, peer, err := c.native(ctx, target)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = client.Close()
		}
	}()
	admit := func() error {
		c.observeAction(ctx)
		if err := c.checkMode(ctx); err != nil {
			return err
		}
		return c.checkAction(ctx, peer)
	}
	if err := admit(); err != nil {
		return nil, err
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return nil, err
	}
	if err := admit(); err != nil {
		return nil, err
	}
	keep = true
	return &snajpagentStopLease{call: c, client: client, controller: controller, peer: peer}, nil
}

type snajpagentStopLease struct {
	call       *snajpagentStopCall
	client     *sessionview.Client
	controller sessionview.Controller
	peer       func(context.Context) error
	pause      sessionview.GoalPauseReceipt
	cancel     sessionview.TurnReceipt
}

// runSnajpagentStopFrame rechecks authority after the durable issue sync.
// A verified reply can outlive action permission. The coordinator accepts
// evidence only without an exchange error, so the latched denial separately
// fences later frames and publication. A queued reply does not justify an
// Await once permission is gone.
func runSnajpagentStopFrame[T comparable](ctx context.Context, l *snajpagentStopLease, pending T, run func() (T, error)) (T, error) {
	var zero T
	check := func(refresh bool) error {
		// Check action on both sides of mode qualification. The first
		// check can itself cross a mode withdrawal before this cut.
		l.call.observeAction(ctx)
		if err := l.call.joinLive(ctx, l.call.target, refresh); err != nil {
			return err
		}
		l.call.observeAction(ctx)
		return l.call.current(ctx, l.peer)
	}
	if err := check(pending == zero && l.call.actionLost == nil); err != nil {
		return zero, err
	}
	if l.call.actionLost != nil {
		if pending != zero {
			return pending, nil
		}
		return zero, l.call.actionLost
	}
	reply, err := run()
	if checkErr := check(false); checkErr != nil {
		return zero, checkErr
	}
	if err != nil && pending != zero {
		return pending, nil
	}
	return reply, err
}

func (l *snajpagentStopLease) PauseActiveGoals(ctx context.Context, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
	receipt, err := runSnajpagentStopFrame(ctx, l, sessionview.GoalPauseReceipt{}, func() (sessionview.GoalPauseReceipt, error) {
		return l.client.PauseActiveGoals(ctx, l.controller, request)
	})
	if err == nil && receipt.Status == sessionview.Pending {
		l.pause = receipt
	}
	return receipt, err
}

func (l *snajpagentStopLease) AwaitGoalPauseReceipt(ctx context.Context, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
	if l.pause.Request != request || l.pause.Status != sessionview.Pending {
		return sessionview.GoalPauseReceipt{}, stop.ErrConflict
	}
	return runSnajpagentStopFrame(ctx, l, l.pause, func() (sessionview.GoalPauseReceipt, error) {
		return l.client.AwaitGoalPauseReceipt(ctx, request)
	})
}

func (l *snajpagentStopLease) CancelTurn(ctx context.Context, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
	receipt, err := runSnajpagentStopFrame(ctx, l, sessionview.TurnReceipt{}, func() (sessionview.TurnReceipt, error) {
		return l.client.CancelTurn(ctx, l.controller, request)
	})
	if err == nil && receipt.Status == sessionview.Pending {
		l.cancel = receipt
	}
	return receipt, err
}

func (l *snajpagentStopLease) AwaitCancelReceipt(ctx context.Context, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
	if l.cancel.Request != request || l.cancel.Status != sessionview.Pending {
		return sessionview.TurnReceipt{}, stop.ErrConflict
	}
	return runSnajpagentStopFrame(ctx, l, l.cancel, func() (sessionview.TurnReceipt, error) {
		return l.client.AwaitTurnReceipt(ctx, request, sessionview.TurnCancel)
	})
}

func (l *snajpagentStopLease) Close() error { return l.client.Close() }

func lookupSnajpagentStop[T any](ctx context.Context, c *snajpagentStopCall, target stop.Target,
	lookup func(*sessionview.Client) (T, error)) (T, error) {
	var zero T
	if c.access.recover == nil {
		return zero, stop.ErrHeld
	}
	if err := c.access.recover(ctx, target); err != nil {
		return zero, err
	}
	client, peer, err := c.native(ctx, target)
	if err != nil {
		return zero, err
	}
	defer client.Close()
	// Explicit recovery checks this grant inside its read admission.
	// The action path needs the same check after the current peer.
	check := peer
	if !c.recovery {
		check = func(ctx context.Context) error {
			if err := peer(ctx); err != nil {
				return err
			}
			return c.access.recover(ctx, target)
		}
	}
	if err := c.checkMode(ctx); err != nil {
		return zero, err
	}
	if err := c.current(ctx, check); err != nil {
		return zero, err
	}
	reply, err := lookup(client)
	if err != nil {
		return zero, err
	}
	if err := c.live(ctx, target); err != nil {
		return zero, err
	}
	if err := c.current(ctx, check); err != nil {
		return zero, err
	}
	return reply, nil
}

func (c *snajpagentStopCall) lookupPause(ctx context.Context, target stop.Target, request sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
	reply, err := lookupSnajpagentStop(ctx, c, target, func(client *sessionview.Client) (sessionview.GoalPauseReceipt, error) {
		return client.LookupGoalPauseReceipt(ctx, request)
	})
	// No new evidence can replace an earlier Pending or verified prefix.
	if err == nil && reply.Status == sessionview.Unknown && reply.Watermark == (stop.Bound{}) {
		return sessionview.GoalPauseReceipt{}, stop.ErrHeld
	}
	return reply, err
}

func (c *snajpagentStopCall) lookupCancel(ctx context.Context, target stop.Target, request sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
	reply, err := lookupSnajpagentStop(ctx, c, target, func(client *sessionview.Client) (sessionview.TurnReceipt, error) {
		return client.LookupTurnReceipt(ctx, request, sessionview.TurnCancel)
	})
	if err == nil && reply.Status == sessionview.Unknown {
		return sessionview.TurnReceipt{}, stop.ErrHeld
	}
	return reply, err
}

func (c *snajpagentStopCall) evidence(ctx context.Context, target stop.Target) (stop.EvidenceSource, error) {
	if err := c.access.qualify(ctx, c.executable); err != nil {
		return stop.EvidenceSource{}, err
	}
	if err := c.live(ctx, target); err != nil {
		return stop.EvidenceSource{}, err
	}
	if err := c.current(ctx, nil); err != nil {
		return stop.EvidenceSource{}, err
	}
	directory, journal, state, recheck, err := c.access.journal(ctx, c.dotdir, c.executable, target.Owner, c.group)
	source := stop.EvidenceSource{Target: target, Dotdir: c.dotdir, Executable: c.executable,
		Directory: directory, Journal: journal, Live: &state}
	if err != nil || recheck == nil || !snajpagentStopExecution(c.lead, state) {
		return source, errors.Join(stop.ErrHeld, err)
	}
	source.Recheck = func(ctx context.Context) error {
		if err := c.live(ctx, target); err != nil {
			return err
		}
		if err := recheck(ctx); err != nil {
			return err
		}
		return c.current(ctx, nil)
	}
	if err := c.checkMode(ctx); err != nil {
		return source, err
	}
	return source, c.current(ctx, nil)
}

func (c *snajpagentStopCall) publication(ctx context.Context, outcome stop.Outcome) error {
	admit := func(refresh bool) error {
		if !c.recovery {
			c.observeAction(ctx)
		}
		if err := c.joinLive(ctx, c.target, refresh); err != nil {
			return err
		}
		if c.recovery {
			return c.current(ctx, nil)
		}
		return c.checkAction(ctx, nil)
	}
	if err := admit(!outcome.Result.Idle); err != nil {
		return err
	}
	if !outcome.Result.Idle {
		return nil
	}
	saved, err := c.loadIntent()
	if err != nil || saved.OperationID != outcome.OperationID || saved.Target != c.target {
		return stop.ErrHeld
	}
	pin, err := c.access.idlePin(ctx, c.dotdir, c.executable, c.target.Owner, c.group)
	if err != nil {
		return err
	}
	defer pin.close()
	matches := func(state sessionview.State) bool {
		return snajpagentStopExecution(c.lead, state) && !state.Active && state.ActiveTurnID == "" && state.ActiveGoals.TurnID == "" &&
			state.ActiveGoals.Owner == snajpagentStopIdentity(c.target) && state.ActiveGoals.ActiveGoalCount == 0 &&
			state.ActiveGoals.GoalSetRevision == saved.Pause.Receipt.GoalSetRevision &&
			(stop.Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) == saved.FinalIdle
	}
	if !matches(pin.initial) {
		return stop.ErrHeld
	}
	if err := admit(true); err != nil {
		return err
	}
	if err := c.access.checkPublicationLifetime(ctx, c.recovery); err != nil {
		return err
	}
	// The admission callbacks can wait while the original owner advances.
	state, err := pin.observe(ctx)
	if err != nil || !matches(state) {
		return stop.ErrHeld
	}
	return c.checkIntent(ctx)
}

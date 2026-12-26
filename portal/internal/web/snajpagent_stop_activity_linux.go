package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

const snajpagentStopFrontierHeader = "X-Workspace-Stop-Frontier"
const snajpagentControllerAttachedHeader = "X-Workspace-Controller-Attached"
const snajpagentTurnCountsHeader = "X-Workspace-Turn-Counts"
const snajpagentSnapshotTimeout = 5 * time.Second

type snajpagentStopSelectorKey struct{}

func snajpagentStopFrontier(key [32]byte, grant *snajpagentHistoryGrant, target stop.Target, predecessor string, state sessionview.State, bindingRevision uint64) string {
	exact, err := json.Marshal(struct {
		Grant, Epoch, Predecessor, Turn string
		Target                          stop.Target
		BindingRevision                 uint64
		GoalsRevision, GoalsCount       uint64
	}{
		Grant: grant.scope, Epoch: grant.audience.deletionEpoch, Target: target, Predecessor: predecessor,
		Turn: state.ActiveTurnID, BindingRevision: bindingRevision, GoalsRevision: state.ActiveGoals.GoalSetRevision, GoalsCount: uint64(state.ActiveGoals.ActiveGoalCount),
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("dev-workspace/snajpagent/stop-frontier-v1\x00"))
	mac.Write(exact)
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (s *Server) snajpagentSelectedStop() bool {
	runtime := s.snajpagentHistoryIssuer()
	return runtime != nil && runtime.services.protected.turns &&
		(runtime.services.protected.admitStop != nil || runtime.services.protected.admitStopRecovery != nil)
}

func (s *Server) snajpagentLiveActivity() bool {
	runtime := s.snajpagentHistoryIssuer()
	return runtime != nil && runtime.services.protected.turns
}

// Leave a separate final peer and admission window even when SA/5 times out.
func sampleSnajpagentController(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) string {
	deadline, ok := ctx.Deadline()
	if !ok {
		return ""
	}
	deadline = deadline.Add(-150 * time.Millisecond)
	if limit := time.Now().Add(150 * time.Millisecond); deadline.After(limit) {
		deadline = limit
	}
	if !deadline.After(time.Now()) {
		return ""
	}
	sample, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	attached, err := ownerlaunch.ReadControllerAttached(sample, dotdir, executable, owner, group)
	if err != nil {
		return ""
	}
	if attached {
		return "1"
	}
	return "0"
}

func snajpagentActivitySnapshot(state sessionview.State, identity sessionview.Identity, thread string) (backend.ActivitySnapshot, bool) {
	if state.Active != (state.ActiveTurnID != "") || state.ActiveGoals != (sessionview.ActiveGoals{}) &&
		(state.ActiveGoals.Owner != identity || state.ActiveGoals.TurnID != state.ActiveTurnID) {
		return backend.ActivitySnapshot{}, false
	}
	status := "idle"
	if state.Active {
		status = "working"
	} else if state.ActiveGoals.ActiveGoalCount != 0 {
		status = "goals_active"
	}
	return backend.ActivitySnapshot{ThreadID: thread, CurrentTurnID: state.ActiveTurnID,
		CurrentState: status, ObservedAtMS: time.Now().UnixMilli(), Scope: "thread"}, true
}

type snajpagentStopActivity struct {
	ctx  context.Context
	id   backend.Identity
	read func(context.Context) (backend.ActivitySnapshot, error)
}

func (a *snajpagentStopActivity) Verify(ctx context.Context, id backend.Identity) error {
	if a.id != id || a.ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (a *snajpagentStopActivity) ReadActivity(ctx context.Context, id backend.Identity) (backend.ActivitySnapshot, error) {
	if err := a.Verify(ctx, id); err != nil {
		return backend.ActivitySnapshot{}, err
	}
	return a.read(a.ctx)
}

// A protected observation keeps the same lead and destination through the
// bounded shared HTTP response. Activity and queue use the same read custody.
type snajpagentObservation struct {
	server            *Server
	runtime           *snajpagentHistoryRuntime
	grant             *snajpagentHistoryGrant
	lead              *snajpagentHistoryLead
	transport         *snajpagentHistoryTransport
	target            stop.Target
	identity          backend.Identity
	ctx               context.Context
	release           func()
	publishing        bool
	destinationHeld   bool
	unlockDestination func()
}

func (s *Server) openSnajpagentObservation(ctx context.Context, slug string, needDestination bool) (*snajpagentObservation, error) {
	return s.openSnajpagentObservationScope(ctx, slug, needDestination, false)
}

func (s *Server) openSnajpagentSnapshot(ctx context.Context, slug string, operator func(context.Context) error) (*snajpagentObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, snajpagentSnapshotTimeout)
	if operator != nil && operator(ctx) != nil {
		cancel()
		return nil, sessionlaunch.ErrHeld
	}
	op, err := s.openSnajpagentObservationScope(ctx, slug, false, true)
	if err != nil {
		cancel()
		return nil, err
	}
	release := op.release
	op.release = func() {
		defer cancel()
		release()
	}
	return op, nil
}

func (s *Server) openSnajpagentObservationScope(ctx context.Context, slug string, needDestination, deferDestination bool) (result *snajpagentObservation, resultErr error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	scope := s.snajpagentHistoryScope(slug)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if grant == nil || grant.audience.receipt != scope || grant.audience.archived || transport == nil {
		return result, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var lead *snajpagentHistoryLead
	op := &snajpagentObservation{server: s, runtime: runtime, grant: grant, transport: transport, ctx: ctx}
	release := func() {
		defer func() {
			if op.publishing {
				runtime.publication.RUnlock()
			}
			if op.unlockDestination != nil {
				op.unlockDestination()
			}
			if lead != nil {
				lead.release()
			}
			stopServer()
			stopGrant()
			cancel()
		}()
		if op.publishing {
			transport.finish()
		}
	}
	defer func() {
		if resultErr != nil {
			release()
		}
	}()
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil || lead.audience != grant.audience {
		return result, sessionlaunch.ErrHeld
	}
	op.lead = lead
	if !deferDestination {
		if err := op.lockDestination(needDestination, 200*time.Millisecond); err != nil {
			return result, err
		}
	}
	ref, custody := lead.audience.handle.Conversation, lead.custody
	target := stop.Target{Execution: lead.audience.handle, OriginalRoot: custody.Owner.SessionID, BindingRevision: lead.originalBinding.Revision, Owner: custody.Owner}
	identity := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: target.Execution.Generation}
	op.target, op.identity, op.release = target, identity, release
	return op, nil
}

func (op *snajpagentObservation) lockDestination(required bool, budget time.Duration) error {
	s, ctx := op.server, op.ctx
	if !required && !s.snajpagentSelectedStop() &&
		(!s.snajpagentProtectedComposer() || s.config.SnajpagentNew.CheckOperator(ctx) != nil) {
		return nil
	}
	lockCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	unlock, err := op.lead.lockDeliveryDestination(lockCtx, s, op.lead.audience.handle.Conversation)
	if err != nil && required {
		return err
	}
	if err == nil {
		op.unlockDestination, op.destinationHeld = unlock, true
	}
	return nil
}

func (op *snajpagentObservation) proveSnapshot(operator func(context.Context) error) (string, error) {
	ctx := op.ctx
	check := func() error {
		if operator != nil && operator(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return op.checkRead(ctx)
	}
	if err := check(); err != nil {
		return "", err
	}
	// The host helper can wait. Hold read custody, without taking the
	// destination lock or publication mutex across that wait.
	host, custody := op.runtime.services.protected.host, op.lead.custody
	fresh, err := host.Inspect(ctx, custody.Host)
	if err != nil {
		return "", err
	}
	if err := check(); err != nil {
		return "", err
	}
	destinationBudget := 200 * time.Millisecond
	if operator != nil {
		// Queue needs the destination. Its existing snapshot context still
		// bounds the wait together with host and native observation.
		destinationBudget = snajpagentSnapshotTimeout
	}
	if err := op.lockDestination(operator != nil, destinationBudget); err != nil {
		return "", err
	}
	if err := check(); err != nil {
		return "", err
	}
	group, err := verifySnajpagentRunningOwner(ctx, host, custody, fresh)
	if err != nil {
		return "", err
	}
	return group, check()
}

func (op *snajpagentObservation) checkRead(ctx context.Context) error {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	scope := op.grant.audience.receipt
	current, err := op.lead.reopen(ctx, scope)
	if op.runtime.grants[scope] != op.grant || err != nil || !reflect.DeepEqual(current, op.lead.custody) || op.ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (s *Server) connectSnajpagentProtectedOwner(ctx context.Context, custody sessionlaunch.LeadCustody) (*sessionview.Client, func(context.Context) error, string, error) {
	services := s.snajpagentHistory.services.protected
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return nil, nil, "", err
	}
	client, peer, err := s.connectSnajpagentProvedOwner(ctx, custody, group)
	if err != nil {
		return nil, nil, "", err
	}
	return client, peer, group, nil
}

func (s *Server) connectSnajpagentProvedOwner(ctx context.Context, custody sessionlaunch.LeadCustody, group string) (*sessionview.Client, func(context.Context) error, error) {
	services := s.snajpagentHistory.services.protected
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	connect := ownerlaunch.ConnectView
	if services.direct != nil && services.direct.connect != nil {
		connect = services.direct.connect
	}
	client, peer, err := connect(ctx, dotdir, executable, custody.Owner, group)
	owner := sessionview.Identity{SessionID: custody.Owner.SessionID, InstanceID: custody.Owner.InstanceID}
	if err != nil || client == nil || peer == nil || client.Identity() != owner {
		if client != nil {
			_ = client.Close()
		}
		return nil, nil, sessionlaunch.ErrHeld
	}
	return client, peer, nil
}

func (op *snajpagentObservation) publish(ctx context.Context, peer func(context.Context) error) error {
	op.runtime.publication.RLock()
	defer func() {
		if !op.publishing {
			op.runtime.publication.RUnlock()
		}
	}()
	scope := op.grant.audience.receipt
	current, err := op.lead.reopen(ctx, scope)
	if op.runtime.grants[scope] != op.grant || err != nil || !reflect.DeepEqual(current, op.lead.custody) ||
		peer(ctx) != nil || ctx.Err() != nil || op.transport.boundJSON(op.ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	op.publishing = true
	return nil
}

func (s *Server) resolveSnajpagentStopActivity(ctx context.Context, slug string) (conversation.BackendTarget, error) {
	op, err := s.openSnajpagentSnapshot(ctx, slug, nil)
	if err != nil {
		return conversation.BackendTarget{}, err
	}
	custody := op.lead.custody
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	activity := &snajpagentStopActivity{ctx: op.ctx, id: op.identity, read: func(ctx context.Context) (backend.ActivitySnapshot, error) {
		var withheld backend.ActivitySnapshot
		group, err := op.proveSnapshot(nil)
		if err != nil {
			return withheld, err
		}
		readCtx, cancelRead := context.WithTimeout(ctx, time.Second)
		defer cancelRead()
		client, peer, err := s.connectSnajpagentProvedOwner(readCtx, custody, group)
		if err != nil {
			return withheld, err
		}
		defer client.Close()
		state, err := client.NextState(readCtx)
		snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), op.identity.ConversationID)
		if err != nil || !proved || !snajpagentStopExecution(custody, state) {
			return withheld, sessionlaunch.ErrHeld
		}
		snapshot.TurnPhase = ownerlaunch.ActivityPhase(dotdir, custody.Owner, state)
		attached := sampleSnajpagentController(readCtx, dotdir, executable, custody.Owner, custody.Supervisor.ControlGroup)
		var selector, queue, steer string
		canStop := s.snajpagentSelectedStop() && client.Supports(sessionview.GoalPauseCapability) &&
			client.Supports(string(sessionview.TurnCancel)) && state.ActiveGoals.Owner == client.Identity()
		canCompose := s.snajpagentProtectedComposer() && state.Active && s.config.SnajpagentNew.CheckOperator(readCtx) == nil
		hasWork := state.Active || state.ActiveGoals.ActiveGoalCount > 0
		if op.destinationHeld && (canStop || canCompose) {
			if hasWork {
				read := func(ctx context.Context) error { return errors.Join(peer(ctx), op.checkRead(ctx)) }
				settled, saved, err := s.readSnajpagentLiveSettledStop(readCtx, op.lead, op.target, group, state, read)
				if canStop && err == nil {
					selector = op.stopSelector(readCtx, state, settled, saved)
				}
				if canStop && err != nil && saved.OperationID == "" {
					selector = op.stopRecoverySelector(readCtx)
				}
				if canCompose && err == nil {
					queue, steer = op.composerOffers(readCtx, client, state, settled)
				}
			} else {
				selector = op.stopRecoverySelector(readCtx)
			}
		}
		if err := op.publish(readCtx, peer); err != nil {
			return withheld, err
		}
		timing := op.grant.timing.Load()
		if counts := timing.apply(&snapshot, custody.Owner, state, true); counts != "" {
			op.transport.Header().Set(snajpagentTurnCountsHeader, counts)
		}
		if requested, _ := op.ctx.Value(snajpagentSessionTimingKey{}).(bool); requested &&
			timing != nil && timing.session.selection == op.grant.publicReader.Load() {
			timing.applySessionTiming(&snapshot, custody.Owner, state, s.snajpagentHistory.services.protected)
		}
		snapshot.WaitUntilMS = op.grant.leadWake(snapshot, custody.Owner, state)
		if selector != "" {
			op.transport.Header().Set(snajpagentStopFrontierHeader, selector)
		}
		if attached != "" {
			op.transport.Header().Set(snajpagentControllerAttachedHeader, attached)
		}
		if queue != "" {
			op.transport.Header().Set(snajpagentQueueFrontierHeader, queue)
		}
		if steer != "" {
			op.transport.Header().Set(snajpagentSteerFrontierHeader, steer)
		}
		if queue != "" || steer != "" {
			op.transport.checkPublication = s.config.SnajpagentNew.CheckOperator
		}
		return snapshot, nil
	}}
	return conversation.BackendTarget{Identity: op.identity, Operations: backend.Operations{Verify: activity, Activity: activity},
		Capabilities: conversation.Capabilities{Read: true}, Release: op.release}, nil
}

func (op *snajpagentObservation) stopSelector(ctx context.Context, state sessionview.State,
	settled stop.Settled, saved stop.Intent,
) string {
	scope, target := op.lead.audience.receipt, op.target
	if settled.OperationID != "" {
		laterTurn := state.ActiveTurnID != "" && state.ActiveTurnID != saved.Goals.TurnID
		laterGoals := state.ActiveGoals.ActiveGoalCount > 0 && state.ActiveGoals.GoalSetRevision > saved.FinalIdle.Sequence
		if state.Sequence <= saved.FinalIdle.Sequence || state.End <= saved.FinalIdle.End || !laterTurn && !laterGoals {
			return ""
		}
	}
	permit := op.runtime.services.protected.admitStop
	if permit == nil || permit(ctx, scope, op.lead.custody, op.lead.selection) != nil {
		return ""
	}
	return snajpagentStopFrontier(op.runtime.key, op.grant, target, settled.OperationID, state, op.lead.binding.Revision)
}

func (op *snajpagentObservation) stopRecoverySelector(ctx context.Context) string {
	permit := op.runtime.services.protected.admitStopRecovery
	scope := op.lead.audience.receipt
	if permit == nil {
		return ""
	}
	// Incomplete current operations retain their original retry offer.
	pending, err := (stop.Store{Root: scope.UserStateRoot}).ReadCurrent(op.target)
	if err != nil || pending.FinalIdle != (stop.Bound{}) || permit(ctx, scope, op.lead.custody, op.lead.selection) != nil {
		return ""
	}
	return pending.OperationID
}

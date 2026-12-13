package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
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

type snajpagentStopSelectorKey struct{}

func snajpagentStopFrontier(key [32]byte, grant *snajpagentHistoryGrant, target stop.Target, predecessor string, state sessionview.State) string {
	exact, err := json.Marshal(struct {
		Grant, Epoch, Predecessor, Turn string
		Target                          stop.Target
		GoalsRevision, GoalsCount       uint64
	}{
		Grant: grant.scope, Epoch: grant.audience.deletionEpoch, Target: target, Predecessor: predecessor,
		Turn: state.ActiveTurnID, GoalsRevision: state.ActiveGoals.GoalSetRevision, GoalsCount: uint64(state.ActiveGoals.ActiveGoalCount),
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

func (s *Server) resolveSnajpagentStopActivity(ctx context.Context, slug string) (result conversation.BackendTarget, resultErr error) {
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
	var unlock func()
	var publishing bool
	release := func() {
		defer func() {
			if publishing {
				runtime.publication.RUnlock()
			}
			if unlock != nil {
				unlock()
			}
			if lead != nil {
				lead.release()
			}
			stopServer()
			stopGrant()
			cancel()
		}()
		if publishing {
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
	ref, custody := lead.audience.handle.Conversation, lead.custody
	stopEligible := s.snajpagentSelectedStop()
	if stopEligible {
		lockCtx, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
		unlock, err = s.lockSnajpagentDeliveryDestination(lockCtx, ref)
		stopWaiting()
		stopEligible = err == nil
	}
	target := stop.Target{Execution: lead.audience.handle, OriginalRoot: custody.Owner.SessionID, BindingRevision: custody.Binding.Revision, Owner: custody.Owner}
	identity := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: target.Execution.Generation}
	services := runtime.services.protected
	activity := &snajpagentStopActivity{ctx: ctx, id: identity, read: func(ctx context.Context) (backend.ActivitySnapshot, error) {
		var withheld backend.ActivitySnapshot
		readCtx, cancelRead := context.WithTimeout(ctx, time.Second)
		defer cancelRead()
		group, err := verifySnajpagentHistoryOwner(readCtx, services.host, custody)
		if err != nil {
			return withheld, err
		}
		dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
		executable := filepath.Join(s.config.PackageRoot, "bin", "snajpagent")
		connect := ownerlaunch.ConnectView
		if services.direct != nil && services.direct.connect != nil {
			connect = services.direct.connect
		}
		client, peer, err := connect(readCtx, dotdir, executable, custody.Owner, group)
		if err != nil || client == nil {
			return withheld, sessionlaunch.ErrHeld
		}
		defer client.Close()
		if peer == nil || client.Identity() != snajpagentStopIdentity(target) {
			return withheld, sessionlaunch.ErrHeld
		}
		state, err := client.NextState(readCtx)
		snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), ref.NativeID)
		if err != nil || !proved || !snajpagentStopExecution(custody, state) {
			return withheld, sessionlaunch.ErrHeld
		}
		attached := sampleSnajpagentController(readCtx, dotdir, executable, custody.Owner, group)
		selector := ""
		if stopEligible && client.Supports(sessionview.GoalPauseCapability) &&
			client.Supports(string(sessionview.TurnCancel)) && state.ActiveGoals.Owner == client.Identity() {
			selector = s.snajpagentActivityStopSelector(readCtx, grant, lead, target, state)
		}
		runtime.publication.RLock()
		defer func() {
			if !publishing {
				runtime.publication.RUnlock()
			}
		}()
		current, err := lead.reopen(readCtx, scope)
		if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, custody) ||
			peer(readCtx) != nil || transport.boundJSON(ctx) != nil {
			return withheld, sessionlaunch.ErrHeld
		}
		if selector != "" {
			transport.Header().Set(snajpagentStopFrontierHeader, selector)
		}
		if attached != "" {
			transport.Header().Set(snajpagentControllerAttachedHeader, attached)
		}
		publishing = true
		return snapshot, nil
	}}
	return conversation.BackendTarget{Identity: identity, Operations: backend.Operations{Verify: activity, Activity: activity},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

func (s *Server) snajpagentActivityStopSelector(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, target stop.Target, state sessionview.State,
) string {
	scope := lead.audience.receipt
	runtime := s.snajpagentHistory
	services := runtime.services.protected
	store := stop.Store{Root: scope.UserStateRoot}
	saved, err := store.ReadCurrent(target)
	var selector string
	var permit func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error
	switch {
	case err == nil:
		if _, err := store.ReadSettled(target); err == nil {
			laterTurn := state.ActiveTurnID != "" && state.ActiveTurnID != saved.Goals.TurnID
			laterGoals := state.ActiveGoals.ActiveGoalCount > 0 && state.ActiveGoals.GoalSetRevision > saved.FinalIdle.Sequence
			if state.Sequence > saved.FinalIdle.Sequence && state.End > saved.FinalIdle.End && (laterTurn || laterGoals) {
				selector = snajpagentStopFrontier(runtime.key, grant, target, saved.OperationID, state)
				permit = services.admitStop
			}
		} else {
			selector = saved.OperationID
			permit = services.admitStopRecovery
		}
	case errors.Is(err, os.ErrNotExist) && (state.Active || state.ActiveGoals.ActiveGoalCount > 0):
		selector = snajpagentStopFrontier(runtime.key, grant, target, "", state)
		permit = services.admitStop
	}
	if permit == nil || permit(ctx, scope, lead.custody, lead.selection) != nil {
		return ""
	}
	return selector
}

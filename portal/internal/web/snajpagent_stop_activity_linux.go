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
	lockCtx, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopWaiting()
	unlock, err = s.lockSnajpagentDeliveryDestination(lockCtx, ref)
	if err != nil {
		return result, err
	}
	stopWaiting()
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
		if peer == nil || client.Identity() != snajpagentStopIdentity(target) ||
			!client.Supports(sessionview.GoalPauseCapability) || !client.Supports(string(sessionview.TurnCancel)) {
			return withheld, sessionlaunch.ErrHeld
		}
		state, err := client.NextState(readCtx)
		if err != nil || state.ActiveGoals.Owner != client.Identity() ||
			state.Active != (state.ActiveTurnID != "") || state.ActiveGoals.TurnID != state.ActiveTurnID ||
			!snajpagentStopExecution(custody, state) {
			return withheld, sessionlaunch.ErrHeld
		}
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
		if permit == nil || permit(readCtx, scope, custody, lead.selection) != nil {
			selector = ""
		}
		runtime.publication.RLock()
		defer func() {
			if !publishing {
				runtime.publication.RUnlock()
			}
		}()
		current, err := OpenSnajpagentReadyLead(readCtx, scope, lead.binding, lead.admit)
		if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, custody) ||
			peer(readCtx) != nil || transport.boundJSON(ctx) != nil {
			return withheld, sessionlaunch.ErrHeld
		}
		if selector != "" {
			transport.Header().Set(snajpagentStopFrontierHeader, selector)
		}
		publishing = true
		status := "idle"
		if state.Active || state.ActiveGoals.ActiveGoalCount > 0 {
			status = "active"
		}
		return backend.ActivitySnapshot{ThreadID: ref.NativeID, CurrentTurnID: state.ActiveTurnID,
			CurrentState: status, ObservedAtMS: time.Now().UnixMilli(), Scope: "thread"}, nil
	}}
	return conversation.BackendTarget{Identity: identity, Operations: backend.Operations{Verify: activity, Activity: activity},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

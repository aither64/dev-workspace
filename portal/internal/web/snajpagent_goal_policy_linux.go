package web

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type snajpagentGoalConnection func(context.Context) (*sessionview.Client, func(context.Context) error, error)

func snajpagentGoalRequestID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func (s *Server) snajpagentGoalStore() userstate.GoalPolicyStore {
	return userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
}

func snajpagentGoalPreference(receipt snajpagentCreationReceipt, nativeID string) userstate.GoalPolicyScope {
	return userstate.GoalPolicyScope{Workspace: receipt.Workspace, Slug: receipt.Request.Slug,
		Root: receipt.Snajpagent.SessionIncarnation, Thread: nativeID}
}

func snajpagentGoalEffective(saved userstate.GoalPolicy, initial bool, live sessionview.ManagedGoalPolicy) bool {
	if saved.Schema == 0 {
		return !initial && live.Phase == sessionview.GoalPolicyActive && !live.Enabled
	}
	return !saved.Pending && live.Phase == sessionview.GoalPolicyActive && live.Enabled == saved.Enabled
}

func snajpagentGoalMarkerMatches(state sessionview.State, qualified, selectable bool) bool {
	if qualified {
		return state.GoalPolicy.Present() && state.GoalPolicy.Selectable == selectable
	}
	return !state.GoalPolicy.Present() && state.ManagedNewSelectV1 == selectable && state.ManagedNewOffV1 != selectable
}

func (s *Server) checkSnajpagentEffectiveGoalPolicy(ctx context.Context, lead *snajpagentHistoryLead, state sessionview.State) error {
	return s.checkSnajpagentLeadGoalPolicy(ctx, lead.receipt, lead.custody, lead.automaticGoal, state)
}

func (s *Server) checkSnajpagentLeadGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody,
	initial bool, state sessionview.State,
) error {
	worker := lead.Spec.Worker
	if worker.GoalPolicyV1 != state.GoalPolicy.Present() {
		return sessionlaunch.ErrHeld
	}
	if !worker.GoalPolicyV1 {
		return nil
	}
	installed := s.config.SnajpagentNew
	if !s.snajpagentGoalLaunchQualified() || state.GoalPolicy.Selectable != worker.AllowPrimarySelection ||
		receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	preference := snajpagentGoalPreference(receipt, lead.Owner.SessionID)
	saved, err := s.snajpagentGoalStore().Load(preference)
	if err != nil || !snajpagentGoalEffective(saved, initial, state.GoalPolicy) {
		return sessionlaunch.ErrHeld
	}
	if saved.Enabled && (installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

// The runtime EX owner supplies a gate that reopens authority and the exact
// lead. Keep one controller throughout hold, pause, install and activate.
func reconcileSnajpagentGoalPolicy(ctx context.Context, store userstate.GoalPolicyStore, original userstate.GoalPolicy,
	enabled bool, connect, passive snajpagentGoalConnection, detach, requireInert bool, gate func(context.Context) error,
) error {
	if gate(ctx) != nil || original.Pending && original.Enabled != enabled {
		return userstate.ErrGoalPolicyUnavailable
	}
	client, peer, err := connect(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || peer(ctx) != nil || gate(ctx) != nil {
			return userstate.ErrGoalPolicyUnavailable
		}
		return nil
	}
	state, err := client.NextState(ctx)
	if err != nil || !snajpagentGoalIdle(state, client.Identity()) ||
		requireInert && state.ActiveGoals.ActiveGoalCount != 0 || check(ctx) != nil {
		return userstate.ErrGoalPolicyUnavailable
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return err
	}
	fresh := func(expected sessionview.ManagedGoalPolicy, revision uint64) (sessionview.State, error) {
		observed, err := observeSnajpagentGoal(ctx, passive, check)
		if err != nil || !snajpagentGoalIdle(observed, client.Identity()) ||
			observed.GoalPolicy != expected || observed.ActiveGoals.GoalSetRevision != revision ||
			requireInert && observed.ActiveGoals.ActiveGoalCount != 0 {
			return sessionview.State{}, userstate.ErrGoalPolicyPending
		}
		return observed, nil
	}
	step := func(state sessionview.State, action sessionview.GoalAction) (sessionview.State, error) {
		id, err := snajpagentGoalRequestID()
		if err != nil || check(ctx) != nil {
			return sessionview.State{}, userstate.ErrGoalPolicyPending
		}
		request := sessionview.GoalRequest{Owner: client.Identity(), RequestID: id,
			GoalSetRevision: state.ActiveGoals.GoalSetRevision, PolicyGeneration: state.GoalPolicy.Generation,
			Action: action, Enabled: enabled}
		receipt, err := issueSnajpagentGoal(ctx, client, controller, request, passive, gate)
		if err != nil || receipt.Status != sessionview.Committed {
			return sessionview.State{}, userstate.ErrGoalPolicyPending
		}
		return fresh(receipt.Policy, receipt.GoalSetRevision)
	}
	save := func(before, after userstate.GoalPolicy) error {
		current, err := store.Load(before.Scope)
		if err != nil || current != before || check(ctx) != nil {
			return userstate.ErrGoalPolicyPending
		}
		return store.Save(after)
	}
	state, err = step(state, sessionview.GoalHoldPolicy)
	if err != nil {
		return err
	}
	pending := userstate.GoalPolicy{Schema: 1, Scope: original.Scope, Enabled: enabled, Pending: true}
	if err := save(original, pending); err != nil {
		return err
	}
	if state.ActiveGoals.ActiveGoalCount != 0 {
		id, err := snajpagentGoalRequestID()
		if err != nil || check(ctx) != nil {
			return userstate.ErrGoalPolicyPending
		}
		request := sessionview.GoalPauseRequest{Owner: client.Identity(), RequestID: id,
			GoalSetRevision: state.ActiveGoals.GoalSetRevision}
		receipt, err := client.PauseActiveGoals(ctx, controller, request)
		if err == nil && receipt.Status == sessionview.Pending {
			receipt, err = client.AwaitGoalPauseReceipt(ctx, request)
		}
		if err != nil || receipt.Status != sessionview.Committed ||
			receipt.PausedCount != state.ActiveGoals.ActiveGoalCount || receipt.ActiveGoalCount != 0 {
			return userstate.ErrGoalPolicyPending
		}
		state, err = fresh(state.GoalPolicy, receipt.GoalSetRevision)
		if err != nil || state.ActiveGoals.ActiveGoalCount != 0 {
			return userstate.ErrGoalPolicyPending
		}
	}
	state, err = step(state, sessionview.GoalInstall)
	if err != nil || state.ActiveGoals.ActiveGoalCount != 0 {
		return userstate.ErrGoalPolicyPending
	}
	installed := pending
	installed.Pending = false
	if err := save(pending, installed); err != nil {
		return err
	}
	_, err = step(state, sessionview.GoalActivate)
	if err == nil && detach && client.Supports("detach") {
		return client.Detach(ctx, controller)
	}
	return err
}

func snajpagentGoalIdle(state sessionview.State, owner sessionview.Identity) bool {
	return !state.Active && state.ActiveTurnID == "" && state.ActiveGoals.Owner == owner && state.GoalPolicy.Present()
}

func observeSnajpagentGoal(ctx context.Context, connect snajpagentGoalConnection,
	check func(context.Context) error,
) (sessionview.State, error) {
	client, peer, err := connect(ctx)
	if err != nil {
		return sessionview.State{}, err
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil || peer(ctx) != nil || check(ctx) != nil {
		return sessionview.State{}, userstate.ErrGoalPolicyUnavailable
	}
	return state, nil
}

// A lost write is resolved only by passive lookup of the original request.
func issueSnajpagentGoal(ctx context.Context, client *sessionview.Client, control sessionview.Controller,
	request sessionview.GoalRequest, connect snajpagentGoalConnection, check func(context.Context) error,
) (sessionview.GoalReceipt, error) {
	result, err := client.ApplyGoal(ctx, control, request)
	if err == nil && result.Status == sessionview.Pending {
		result, err = client.AwaitGoalReceipt(ctx, request)
	}
	if err == nil && result.Status != sessionview.Unknown {
		return result, nil
	}
	if errors.Is(err, sessionview.ErrInvalidInput) || errors.Is(err, sessionview.ErrUnsupported) ||
		errors.Is(err, sessionview.ErrStaleController) || errors.Is(err, sessionview.ErrPendingReceipt) {
		return result, err
	}
	if ctx.Err() != nil || check(ctx) != nil {
		return result, sessionlaunch.ErrHeld
	}
	passive, peer, err := connect(ctx)
	if err != nil {
		return result, err
	}
	defer passive.Close()
	result, err = passive.LookupGoalReceipt(ctx, request)
	if err != nil || peer(ctx) != nil || check(ctx) != nil || !result.Scoped ||
		result.Status == sessionview.Pending || result.Status == sessionview.Unknown {
		return result, sessionlaunch.ErrHeld
	}
	return result, nil
}

// New retains the authenticated operator's accepted choice in its immutable
// receipt. The worker reopens the current operation grant and launch evidence
// under the destination runtime EX lock before first input.
func (s *Server) activateInitialSnajpagentGoalPolicy(ctx context.Context, receipt snajpagentCreationReceipt,
	progress sessionlaunch.Progress, endpoint, boundEndpoint snajpagentInitialInputEndpoint, admit func() error,
) error {
	if !receipt.Snajpagent.GoalPolicyV1 || !receipt.Request.AutomaticGoal {
		return nil
	}
	installed := s.config.SnajpagentNew
	gate := func(ctx context.Context) error {
		if !s.snajpagentGoalLaunchQualified() || installed != s.config.SnajpagentNew ||
			receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil ||
			installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return admit()
	}
	if err := gate(ctx); err != nil {
		return err
	}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return endpoint(ctx, ref, progress.Observed.ControlGroup)
	}
	store := s.snajpagentGoalStore()
	saved, err := store.Load(snajpagentGoalPreference(receipt, progress.Lead.SessionID))
	if err != nil || saved.Schema != 0 && !saved.Enabled {
		return userstate.ErrGoalPolicyPending
	}
	state, err := observeSnajpagentGoal(ctx, connect, gate)
	if err != nil {
		return err
	}
	if snajpagentGoalEffective(saved, true, state.GoalPolicy) {
		return nil
	}
	// A passive read or receipt lookup still proves the same live owner
	// while this operation owns the controller.
	passive := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return boundEndpoint(ctx, ref, progress.Observed.ControlGroup)
	}
	return reconcileSnajpagentGoalPolicy(ctx, store, saved, true, connect, passive, true, false, gate)
}

func (s *Server) serveSnajpagentGoalPolicy(w http.ResponseWriter, req *http.Request, slug string) {
	runtime, installed := s.snajpagentHistoryIssuer(), s.config.SnajpagentNew
	write := req.Method == http.MethodPost
	scope := s.snajpagentHistoryScope(slug)
	if runtime == nil || installed == nil || installed.CheckGoalPolicy == nil {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return
	}
	grant := runtime.currentHistoryGrant(req.Context())
	if grant == nil || grant.audience.archived || grant.audience.receipt != scope {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return
	}
	var change goalPolicyRequest
	if write {
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 4096))
		if err != nil || rejectDuplicateCreationJSONKeys(body) != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid automatic goal setting"})
			return
		}
		change, err = decodeGoalPolicyChange(body)
		if err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid automatic goal setting"})
			return
		}
	}
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return
	}
	defer transport.abortUnfinished()
	unavailable := func() {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "goal_policy_unavailable", "error": "Automatic goal settings are unavailable."})
	}
	ctx, cancel := context.WithTimeout(req.Context(), 15*time.Second)
	defer cancel()
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	defer stopGrant()
	stopServer := context.AfterFunc(s.operationContext, cancel)
	defer stopServer()
	wait, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopWaiting()
	transition, unlock, err := s.acquireTransitionContext(wait, unix.LOCK_SH)
	if err != nil {
		unavailable()
		return
	}
	defer unlock()
	checkAuthority := func(ctx context.Context) error {
		if ctx.Err() != nil || s.config.SnajpagentNew != installed || runtime.currentHistoryGrant(ctx) != grant ||
			s.checkSnajpagentHistoryAuthority(ctx, transition, false) != nil || installed.CheckGoalPolicy(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if write && s.verifySnajpagentGoalOperator(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	lockRuntime := session.LockExistingRuntimeSharedContext
	if write {
		lockRuntime = session.LockRuntimeExclusiveContext
	}
	lock, err := lockRuntime(wait, s.config.AuthorityDir, slug)
	if err != nil {
		unavailable()
		return
	}
	stopWaiting()
	lead, err := s.openProtectedHistoryLeadLocked(ctx, scope, lock, checkAuthority)
	if err != nil {
		unavailable()
		return
	}
	defer lead.release()
	if lead.audience != grant.audience || !lead.custody.Spec.Worker.GoalPolicyV1 ||
		lead.receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil || checkAuthority(ctx) != nil {
		unavailable()
		return
	}
	group, err := verifySnajpagentHistoryOwner(ctx, runtime.services.protected.host, lead.custody)
	if err != nil {
		unavailable()
		return
	}
	custody := lead.custody
	connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		return ownerlaunch.ConnectView(ctx, filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir"),
			filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), custody.Owner, group)
	}
	gate := func(ctx context.Context) error {
		current, err := lead.reopen(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, custody) {
			return sessionlaunch.ErrHeld
		}
		if lead.receipt.Request.Team != nil && installed.checkNativeTeamGoals(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return checkAuthority(ctx)
	}
	store := s.snajpagentGoalStore()
	preference := snajpagentGoalPreference(lead.receipt, custody.Owner.SessionID)
	read := func() (userstate.GoalPolicy, bool, bool, bool, error) {
		saved, err := store.Load(preference)
		if err != nil {
			return saved, false, false, false, err
		}
		state, err := observeSnajpagentGoal(ctx, connect, gate)
		if err != nil || !snajpagentGoalMarkerMatches(state, true, custody.Spec.Worker.AllowPrimarySelection) {
			return saved, false, false, false, userstate.ErrGoalPolicyUnavailable
		}
		desired := saved.Enabled || saved.Schema == 0 && lead.automaticGoal
		return saved, desired, !snajpagentGoalEffective(saved, lead.automaticGoal, state.GoalPolicy),
			snajpagentGoalIdle(state, sessionview.Identity{SessionID: custody.Owner.SessionID, InstanceID: custody.Owner.InstanceID}), nil
	}
	saved, enabled, pending, idle, err := read()
	if err != nil {
		unavailable()
		return
	}
	code := ""
	if write {
		switch {
		case enabled != *change.ExpectedEnabled || pending != *change.ExpectedPending ||
			(pending || change.Refresh) && enabled != *change.Enabled:
			code = "goal_policy_conflict"
		case !change.Refresh && !pending && enabled == *change.Enabled:
		default:
			if reconcileSnajpagentGoalPolicy(ctx, store, saved, *change.Enabled, connect, connect, false, false, gate) != nil {
				code = "goal_policy_pending"
			}
			_, enabled, pending, idle, err = read()
			if err != nil {
				unavailable()
				return
			}
		}
	}
	if gate(ctx) != nil {
		unavailable()
		return
	}
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	if runtime.grants[scope] != grant || transport.boundJSON(ctx) != nil {
		unavailable()
		return
	}
	if code != "" {
		s.writeJSON(transport, http.StatusConflict, map[string]any{"code": code,
			"error":   "The automatic goal setting is pending. Wait for the current turn to finish or use Stop, then select Retry change.",
			"enabled": enabled, "pending": pending, "idle": idle})
	} else {
		s.writeJSON(transport, http.StatusOK, map[string]bool{"enabled": enabled, "pending": pending, "idle": idle})
	}
	transport.finish()
}

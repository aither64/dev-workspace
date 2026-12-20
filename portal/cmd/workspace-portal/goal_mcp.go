package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

func goalMCPTool() map[string]any {
	return map[string]any{"name": "maintain_goal", "description": "Reconcile changes in scope requested by this session's user. Team reports, peer messages, monitor events, queue notices and routine progress alone need no goal read or write. Read get_goal first and pass its exact objective, createdAt and active or complete status. For extend, pass only the addition as objective. The server keeps the full current objective. " +
		workspacecodex.GoalObjectiveOverflowGuidance +
		" Otherwise, use revise only for an explicit correction, removal or replacement. For revise, pass the complete revised objective and preserve unaffected requirements. Informational or status messages need no call. An active goal may be updated without changing status, budget or accounting. A complete goal returns successor_proposal without any mutation: use its full reconciledObjective with native create_goal only for newly requested or reopened work, continuing from completed results without redoing completed work. Never complete unfinished work to recreate it. No create, clear or resume action is accepted. Conflicts require a fresh read and decision; uncertain writes must not be replayed. Native create_goal remains interpretive and is not protected by this tool's snapshot check.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"action":            map[string]any{"type": "string", "enum": []string{"extend", "revise"}},
			"expectedObjective": map[string]any{"type": "string", "minLength": 1, "maxLength": 4000},
			"expectedCreatedAt": map[string]any{"type": "integer", "minimum": 0},
			"expectedStatus":    map[string]any{"type": "string", "enum": []string{"active", "complete"}},
			"objective":         map[string]any{"type": "string", "minLength": 1, "maxLength": 4000},
		}, "required": []string{"action", "expectedObjective", "expectedCreatedAt", "expectedStatus", "objective"}, "additionalProperties": false}}
}

func decodeGoalReconciliation(raw json.RawMessage) (workspacecodex.GoalReconciliation, error) {
	var args struct {
		Action            *string           `json:"action"`
		ExpectedObjective *string           `json:"expectedObjective"`
		ExpectedCreatedAt *int64            `json:"expectedCreatedAt"`
		ExpectedStatus    *codex.GoalStatus `json:"expectedStatus"`
		Objective         *string           `json:"objective"`
	}
	if err := session.DecodePiCreationJSON(raw, &args, 128<<10); err != nil {
		return workspacecodex.GoalReconciliation{}, err
	}
	if args.Action == nil || args.ExpectedObjective == nil || args.ExpectedCreatedAt == nil || args.ExpectedStatus == nil || args.Objective == nil {
		return workspacecodex.GoalReconciliation{}, errors.New("all reconciliation fields are required")
	}
	request := workspacecodex.GoalReconciliation{Action: *args.Action, ExpectedObjective: *args.ExpectedObjective,
		ExpectedCreatedAt: *args.ExpectedCreatedAt, ExpectedStatus: *args.ExpectedStatus, Objective: *args.Objective}
	return request, request.Validate()
}

func (b teamMCPBinding) maintainGoal(ctx context.Context, raw, meta json.RawMessage) any {
	if b.slug != "" {
		return teamMCPToolResult("Goal maintenance requires current native lead metadata.", true)
	}
	thread, err := teamMCPNativeThread(meta)
	if err != nil {
		return teamMCPToolResult("Current native lead identity is required.", true)
	}
	request, err := decodeGoalReconciliation(raw)
	if err != nil {
		return teamMCPToolResult("Provide action, expectedObjective, expectedCreatedAt, expectedStatus and objective. Read the current goal first.", true)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := b.maintainGoalForCaller(ctx, thread, request)
	return goalMCPResult(thread, result, err)
}

func goalMCPResult(thread string, result workspacecodex.GoalReconciliationResult, err error) map[string]any {
	if err != nil {
		body := map[string]any{"error": "The goal change could not be confirmed. Read the current goal before making another change."}
		switch {
		case errors.Is(err, workspacecodex.ErrGoalReconciliationConflict):
			body["code"], body["error"] = "goal_conflict", "The goal changed. Read the current goal and reconcile the request again; no change was applied."
		case errors.Is(err, workspacecodex.ErrGoalObjectiveTooLong):
			body["code"], body["error"] = "goal_objective_too_long", "The updated goal exceeds 4,000 characters. Nothing was saved. Read the goal again and shorten the wording without dropping any requirements."
		}
		if result.Goal.ThreadID == thread {
			body["goal"] = result.Goal
		}
		data, _ := json.Marshal(body)
		return teamMCPToolResult(string(data), true)
	}
	data, _ := json.Marshal(result)
	return teamMCPToolResult(string(data), false)
}

// The existing global transition and session runtime locks provide cross-process
// serialization with browser Clear/Stop and other callbacks. No model-turn lock,
// SH-to-EX upgrade, submission ledger or secondary goal store is involved.
func (b teamMCPBinding) maintainGoalForCaller(ctx context.Context, thread string, request workspacecodex.GoalReconciliation) (workspacecodex.GoalReconciliationResult, error) {
	transition, err := os.OpenFile(filepath.Join(b.stateRoot, "transition.lock"), os.O_RDWR, 0)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	defer transition.Close()
	for {
		err = unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EWOULDBLOCK) {
			return workspacecodex.GoalReconciliationResult{}, err
		}
		select {
		case <-ctx.Done():
			return workspacecodex.GoalReconciliationResult{}, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer unix.Flock(int(transition.Fd()), unix.LOCK_UN)
	profile, err := filepath.EvalSymlinks(b.hostProfile)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil || executable != filepath.Join(profile, "bin", "workspace-portal") {
		return workspacecodex.GoalReconciliationResult{}, errors.New("goal tool package is no longer selected")
	}
	if err := maintenance.RequireAdmission(b.stateRoot, b.hostProfile, b.workspace); err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	caller, err := communication.ResolveLead(b.workspace, thread, b.stateRoot)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	summary, err := session.Find(b.workspace, caller.Slug)
	if err != nil || summary.Codex.ThreadID != caller.Thread {
		return workspacecodex.GoalReconciliationResult{}, userstate.ErrGoalPolicyUnavailable
	}
	// The manifest is a locator. NativeAuthority and the goal-specific current
	// key below independently prove ready runtime and provider admission.
	authority := monitoroperation.NativeAuthority{Workspace: b.workspace, StateRoot: b.stateRoot, Socket: summary.Codex.SocketPath, AuthorityDir: filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority")}
	owner, err := authority.ResolveCaller(thread)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	authority.Socket, authority.AuthorityDir = owner.Socket, filepath.Join(filepath.Dir(owner.Socket), "authority")
	native := codex.NewWithOptions(owner.Socket, withSubmissionStorage(owner.Socket, b.stateRoot, codex.ClientOptions{
		AllowImplicitResume: func(string) bool { return false },
	}))
	defer native.Close()
	authority.Client = native
	before, err := authority.ResolveLead(ctx, thread)
	if err != nil || before.OriginTurnID == "" {
		return workspacecodex.GoalReconciliationResult{}, errors.New("goal callback has no current active lead turn")
	}
	bound, err := workspacecodex.ResolveGoalPolicyLead(b.stateRoot, b.workspace, owner.Slug, owner.RootThreadID, owner.Socket)
	if err != nil || bound.ThreadID != thread {
		return workspacecodex.GoalReconciliationResult{}, userstate.ErrGoalPolicyUnavailable
	}
	lock, err := session.LockRuntimeExclusiveContext(ctx, authority.AuthorityDir, owner.Slug)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	defer lock.Close()
	current, err := authority.ResolveLead(ctx, thread)
	if err != nil || !monitoroperation.SameLeadOwner(current, before) || current.SocketEpoch != before.SocketEpoch || current.OriginTurnID != before.OriginTurnID {
		return workspacecodex.GoalReconciliationResult{}, errors.New("goal callback lead or turn changed while waiting")
	}
	scope, err := workspacecodex.GoalPolicyScope(b.workspace, owner.Slug, owner.RootThreadID, thread, b.stateRoot)
	if err != nil {
		return workspacecodex.GoalReconciliationResult{}, err
	}
	store := userstate.GoalPolicyStore{Root: b.stateRoot, Workspace: b.workspace}
	check := func() error {
		if err := maintenance.RequireAdmission(b.stateRoot, b.hostProfile, b.workspace); err != nil {
			return err
		}
		if err := authority.Admit(ctx, current); err != nil {
			return err
		}
		again, err := workspacecodex.ResolveGoalPolicyLead(b.stateRoot, b.workspace, owner.Slug, owner.RootThreadID, owner.Socket)
		if err != nil || again != bound {
			return userstate.ErrGoalPolicyUnavailable
		}
		p, err := store.Load(scope)
		if err != nil {
			return err
		}
		if !p.Enabled || p.Pending {
			return errors.New("automatic goal maintenance is disabled or pending")
		}
		metadata, err := native.ReadThreadMetadata(ctx, thread, false)
		if err != nil || metadata.ID != thread || metadata.Cwd != filepath.Join(b.workspace, "work", owner.Slug) {
			return errors.New("goal callback native directory changed")
		}
		turn, err := native.ActiveTurnID(ctx, thread)
		if err != nil || turn != current.OriginTurnID {
			return errors.New("goal callback turn is no longer current")
		}
		return nil
	}
	return workspacecodex.MaintainGoalObjective(ctx, native, thread, request, check)
}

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
	return map[string]any{"name": "maintain_goal", "description": "Amend the active goal for the current session lead as the user adds requirements. Automatic goals must be enabled. Only the objective can change; status, token budget and usage stay native-owned. The tool accepts no create, resume or clear action. If the result is uncertain, read the current goal before deciding what to do next; do not replay the write.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"objective": map[string]any{"type": "string", "minLength": 1, "maxLength": 4000}}, "required": []string{"objective"}, "additionalProperties": false}}
}

func (b teamMCPBinding) maintainGoal(ctx context.Context, raw, meta json.RawMessage) any {
	if b.slug != "" {
		return teamMCPToolResult("Goal maintenance requires current native lead metadata.", true)
	}
	thread, err := teamMCPNativeThread(meta)
	if err != nil {
		return teamMCPToolResult("Current native lead identity is required.", true)
	}
	var args struct {
		Objective *string `json:"objective"`
	}
	if teamMCPDecode(raw, &args) != nil || args.Objective == nil || codex.ValidateGoalObjective(*args.Objective) != nil {
		return teamMCPToolResult("Provide only the amended objective, up to 4,000 Unicode characters.", true)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	goal, err := b.maintainGoalForCaller(ctx, thread, *args.Objective)
	if err != nil {
		body := map[string]any{"error": "The goal change could not be confirmed. Read the current goal before making another change."}
		if goal.ThreadID == thread {
			body["goal"] = goal
		}
		data, _ := json.Marshal(body)
		return teamMCPToolResult(string(data), true)
	}
	data, _ := json.Marshal(goal)
	return teamMCPToolResult(string(data), false)
}

// The existing global transition and session runtime locks provide cross-process
// serialization with browser Clear/Stop and other callbacks. No model-turn lock,
// SH-to-EX upgrade, submission ledger or secondary goal store is involved.
func (b teamMCPBinding) maintainGoalForCaller(ctx context.Context, thread, objective string) (codex.Goal, error) {
	transition, err := os.OpenFile(filepath.Join(b.stateRoot, "transition.lock"), os.O_RDWR, 0)
	if err != nil {
		return codex.Goal{}, err
	}
	defer transition.Close()
	for {
		err = unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EWOULDBLOCK) {
			return codex.Goal{}, err
		}
		select {
		case <-ctx.Done():
			return codex.Goal{}, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer unix.Flock(int(transition.Fd()), unix.LOCK_UN)
	profile, err := filepath.EvalSymlinks(b.hostProfile)
	if err != nil {
		return codex.Goal{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return codex.Goal{}, err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil || executable != filepath.Join(profile, "bin", "workspace-portal") {
		return codex.Goal{}, errors.New("goal tool package is no longer selected")
	}
	if err := maintenance.RequireAdmission(b.stateRoot, b.hostProfile, b.workspace); err != nil {
		return codex.Goal{}, err
	}
	caller, err := communication.ResolveLead(b.workspace, thread, b.stateRoot)
	if err != nil {
		return codex.Goal{}, err
	}
	summary, err := session.Find(b.workspace, caller.Slug)
	if err != nil || summary.Codex.ThreadID != caller.Thread {
		return codex.Goal{}, userstate.ErrGoalPolicyUnavailable
	}
	// The manifest is a locator. NativeAuthority and the goal-specific current
	// key below independently prove ready runtime and provider admission.
	authority := monitoroperation.NativeAuthority{Workspace: b.workspace, StateRoot: b.stateRoot, Socket: summary.Codex.SocketPath, AuthorityDir: filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority")}
	owner, err := authority.ResolveCaller(thread)
	if err != nil {
		return codex.Goal{}, err
	}
	authority.Socket, authority.AuthorityDir = owner.Socket, filepath.Join(filepath.Dir(owner.Socket), "authority")
	native := codex.NewWithOptions(owner.Socket, withSubmissionStorage(owner.Socket, b.stateRoot, codex.ClientOptions{
		AllowImplicitResume: func(string) bool { return false },
	}))
	defer native.Close()
	authority.Client = native
	before, err := authority.ResolveLead(ctx, thread)
	if err != nil || before.OriginTurnID == "" {
		return codex.Goal{}, errors.New("goal callback has no current active lead turn")
	}
	bound, err := workspacecodex.ResolveGoalPolicyLead(b.stateRoot, b.workspace, owner.Slug, owner.RootThreadID, owner.Socket)
	if err != nil || bound.ThreadID != thread {
		return codex.Goal{}, userstate.ErrGoalPolicyUnavailable
	}
	lock, err := session.LockRuntimeExclusiveContext(ctx, authority.AuthorityDir, owner.Slug)
	if err != nil {
		return codex.Goal{}, err
	}
	defer lock.Close()
	current, err := authority.ResolveLead(ctx, thread)
	if err != nil || !monitoroperation.SameLeadOwner(current, before) || current.SocketEpoch != before.SocketEpoch || current.OriginTurnID != before.OriginTurnID {
		return codex.Goal{}, errors.New("goal callback lead or turn changed while waiting")
	}
	scope, err := workspacecodex.GoalPolicyScope(b.workspace, owner.Slug, owner.RootThreadID, thread, b.stateRoot)
	if err != nil {
		return codex.Goal{}, err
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
	return workspacecodex.MaintainGoalObjective(ctx, native, thread, objective, check)
}

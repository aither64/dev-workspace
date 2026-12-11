package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// Called only after proving the inherited creation owner's runtime EX. The
// manifest is the existing durable native-ID receipt, never stdout alone.
func prepareCreationGoalPolicy(ctx context.Context, client *workspacecodex.Client, runtime threadRuntime, stateRoot, thread string, enabled bool, unstartedSettings ...codex.ThreadSettings) error {
	if runtime.WorkDir != filepath.Join(runtime.Workspace, "work", runtime.Slug) {
		return errors.New("goal preparation destination changed")
	}
	scope, err := workspacecodex.GoalPolicyScope(runtime.Workspace, runtime.Slug, thread, thread, stateRoot)
	if err != nil {
		return err
	}
	validate := func() error {
		if err := maintenance.RequireAdmission(stateRoot, filepath.Join(stateRoot, "profile"), runtime.Workspace); err != nil {
			return err
		}
		summary, err := session.Find(runtime.Workspace, runtime.Slug)
		if err != nil || summary.Archived || summary.Codex.ThreadID != scope.Root || summary.Codex.SocketPath != runtime.CodexSocket || !summary.HasCreation() {
			return errors.New("accepted goal preparation identity changed")
		}
		// Fork predecessors use creation:ready before terminal acceptance. Their
		// retained fork journal still owns this preparation; ordinary retained ready
		// sessions cannot enter the bootstrap seam.
		if summary.Creation.State != "creating" {
			info, err := os.Lstat(filepath.Join(runtime.Workspace, "worktrees", ".locks", runtime.Slug+".fork.json"))
			if summary.ForkedFrom == "" || err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
				return errors.New("goal preparation owner is no longer creating")
			}
		}
		if summary.Codex.BindingSchema >= 3 {
			store, err := teamruntime.NewStore(stateRoot, runtime.Workspace)
			if err != nil {
				return err
			}
			current, err := store.ResolveHistoryConversation(runtime.Slug, scope.Root, "lead", scope.Root)
			if err != nil || current.ThreadID != thread {
				return errors.New("accepted goal preparation native route changed")
			}
		}
		again, err := workspacecodex.GoalPolicyScope(runtime.Workspace, runtime.Slug, scope.Root, thread, stateRoot)
		if err != nil || again != scope {
			return userstate.ErrGoalPolicyUnavailable
		}
		return nil
	}
	if err := validate(); err != nil {
		return err
	}
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: runtime.Workspace}
	current, err := store.Load(scope)
	if err != nil {
		return err
	}
	// Preparation is prospective. Never reapply the original creation choice over
	// an already prepared lead or a later user setting, including pending retry.
	if current.Schema != 0 {
		if !current.Pending {
			return nil
		}
		enabled = current.Enabled
	}
	if enabled {
		if err := agentteams.RequireAutomaticGoalRegistration(filepath.Join(filepath.Dir(runtime.CodexSocket), "registration.json"), stateRoot, os.Getenv("DEV_WORKSPACE_NAME"), runtime.Workspace, filepath.Join(stateRoot, "profile")); err != nil {
			return err
		}
	}
	// Bootstrap has its own original receipt/EX proof and no ready authority
	// yet. Do not enter the ordinary managed ready/resume resolver recursively.
	// This raw scoped connection is confined to this exact preparation call.
	native := codex.NewWithOptions(runtime.CodexSocket, withSubmissionStorage(runtime.CodexSocket, stateRoot, codex.ClientOptions{
		AllowImplicitResume:                func(string) bool { return false },
		PreserveThreadInstructionsOnResume: true,
	}))
	defer native.Close()
	verifyUnstartedNewRoot := func() error {
		if err := validate(); err != nil {
			return err
		}
		summary, err := session.Find(runtime.Workspace, runtime.Slug)
		if err != nil || summary.Schema != 2 || summary.Codex.BindingSchema != 0 || scope.Root != scope.Thread ||
			summary.Creation.State != "creating" || summary.Creation.InitialGoalAttempted == nil || *summary.Creation.InitialGoalAttempted || summary.Creation.InitialGoalSent ||
			summary.ForkedFrom != "" || summary.Creation.TrackingOrigin != "" || summary.Creation.TrackingPlanSHA256 != "" || summary.Creation.TrackingStateSHA256 != "" {
			return userstate.ErrGoalPolicyUnavailable
		}
		names := []string{"fork"}
		for _, journal := range session.LifecycleJournals() {
			names = append(names, journal.Name)
		}
		for _, name := range names {
			_, err := os.Lstat(filepath.Join(runtime.Workspace, "worktrees", ".locks", runtime.Slug+"."+name+".json"))
			if !errors.Is(err, os.ErrNotExist) {
				return userstate.ErrGoalPolicyUnavailable
			}
		}
		metadata, err := native.ReadThreadMetadata(ctx, thread, true)
		if err != nil {
			return err
		}
		if metadata.ID != scope.Root || metadata.Cwd != runtime.WorkDir || metadata.ForkedFromID != "" {
			return userstate.ErrGoalPolicyUnavailable
		}
		return validate()
	}
	return workspacecodex.PrepareCreationGoalPolicy(ctx, native, store, scope, enabled, runtime.environment(), validate, verifyUnstartedNewRoot, func() (codex.ThreadSettings, error) {
		if len(unstartedSettings) != 1 {
			return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
		}
		return unstartedSettings[0], nil
	})
}

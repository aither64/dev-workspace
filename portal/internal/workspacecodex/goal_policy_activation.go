package workspacecodex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

type goalPolicyNative interface {
	goalObjectiveClient
	RequireThreadIdle(context.Context, string, string) error
	ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error)
	Request(context.Context, string, any, any) error
}

// AppendGoalPolicy uses the native retained developer-item mechanism. The owner
// holds transition/runtime EX and exact creation or retained-lead admission;
// a missing ACK or any postcondition failure must leave its setting pending.
// It neither resumes a thread nor starts/interupts work. The native session must
// already be loaded through its ordinary preparation owner.
func AppendGoalPolicy(ctx context.Context, native goalPolicyNative, scope userstate.GoalPolicyScope, enabled bool) error {
	return appendGoalPolicy(ctx, native, scope, enabled, nil)
}

func appendGoalPolicy(ctx context.Context, native goalPolicyNative, scope userstate.GoalPolicyScope, enabled bool, verifyUnstartedNewRoot func() error) error {
	cwd := filepath.Join(scope.Workspace, "work", scope.Slug)
	if scope.Thread == "" || scope.Workspace == "" || scope.Slug == "" {
		return userstate.ErrGoalPolicyUnavailable
	}
	if err := native.RequireThreadIdle(ctx, scope.Thread, cwd); err != nil {
		return err
	}
	before, err := native.ReadThreadSettings(ctx, scope.Thread)
	if err != nil {
		return err
	}
	goal, err := readPreparationGoal(ctx, native, scope.Thread, enabled, verifyUnstartedNewRoot)
	if err != nil {
		return err
	}
	if goal != nil && goal.Status == codex.GoalActive {
		paused := codex.GoalPaused
		if _, err := native.SetGoal(ctx, scope.Thread, codex.GoalSetParams{Status: &paused, Origin: codex.GoalOriginUser}); err != nil {
			// The caller can reconcile on explicit retry. Never blindly replay a
			// possibly accepted mutation or report this as effective policy.
			return err
		}
	}
	if err := native.RequireThreadIdle(ctx, scope.Thread, cwd); err != nil {
		return err
	}
	text := GoalPolicyInstructions(scope, enabled)
	item := map[string]any{"type": "message", "role": "developer", "content": []map[string]any{{"type": "input_text", "text": text}}}
	wrapped := map[string]any{"item": item, "retention": "alwaysInThread"}
	if err := native.Request(ctx, "thread/inject_items", map[string]any{"threadId": scope.Thread, "items": []any{wrapped}}, nil); err != nil {
		return err
	}
	if err := native.RequireThreadIdle(ctx, scope.Thread, cwd); err != nil {
		return err
	}
	goal, err = readPreparationGoal(ctx, native, scope.Thread, enabled, verifyUnstartedNewRoot)
	if err != nil {
		return err
	}
	if goal != nil && goal.Status == codex.GoalActive {
		return errors.New("goal became active during policy activation")
	}
	after, err := native.ReadThreadSettings(ctx, scope.Thread)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, after) {
		return errors.New("retained thread settings changed during goal policy activation")
	}
	return nil
}

// Disabled is not absence for copied or retained state. Only the original
// creation owner can prove that this off root has never accepted initial input.
func readPreparationGoal(ctx context.Context, native goalObjectiveClient, thread string, enabled bool, verifyUnstartedNewRoot func() error) (*codex.Goal, error) {
	goal, err := native.GetGoal(ctx, thread)
	if !enabled && verifyUnstartedNewRoot != nil && errors.Is(err, codex.ErrGoalsDisabled) {
		if err := verifyUnstartedNewRoot(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	return goal, err
}

// StopGoal preserves the existing workspace interrupt path, including retry,
// fallback and maintenance suppression. The reusable native helper owns pause
// ordering and partial outcomes, without bypassing those application owners.
func (c *Client) StopGoal(ctx context.Context, thread string) (codex.GoalStopResult, error) {
	return c.Client.StopGoalWithInterrupt(ctx, thread, c.Interrupt)
}

// ReconcileCurrentLeadGoalPolicy is the only pending-policy refresh purpose.
// The web owner retains its existing transition/runtime/team exclusions.
// It cannot start a Send or release an active goal merely to update policy.
func (c *Client) ReconcileCurrentLeadGoalPolicy(ctx context.Context, current codexproviders.ResolvedBinding, selectedPackage string, base codex.ThreadPolicy) error {
	scope, err := GoalPolicyScope(c.workspace, current.Key.Slug, current.Key.RootThreadID, current.ThreadID, c.RecoveryRoot)
	if err != nil {
		return err
	}
	store := userstate.GoalPolicyStore{Root: c.RecoveryRoot, Workspace: c.workspace}
	desired, err := store.Load(scope)
	if err != nil || desired.Schema != 1 || !desired.Pending {
		return userstate.ErrGoalPolicyUnavailable
	}
	ctx = context.WithValue(ctx, goalPolicyRefreshKey{}, scope)
	policy := goalThreadPolicy(base, desired.Enabled)
	// Pause before any resume: a cold active goal could otherwise start work
	// while its new permission is still pending.
	cwd := filepath.Join(c.workspace, "work", scope.Slug)
	if err := c.RequireThreadIdle(ctx, current.ThreadID, cwd); err != nil {
		return err
	}
	goal, err := c.Client.GetGoal(ctx, current.ThreadID)
	if err != nil {
		return err
	}
	if goal != nil && goal.Status == codex.GoalActive {
		paused := codex.GoalPaused
		if _, err := c.Client.SetGoal(ctx, current.ThreadID, codex.GoalSetParams{Status: &paused, Origin: codex.GoalOriginUser}); err != nil {
			return err
		}
	}
	if err := c.ReconcileCurrentLeadInstructions(ctx, current, selectedPackage, policy); err != nil {
		return err
	}
	if err := AppendGoalPolicy(ctx, c.Client, scope, desired.Enabled); err != nil {
		return err
	}
	again, err := store.Load(scope)
	if err != nil || again != desired {
		return userstate.ErrGoalPolicyUnavailable
	}
	proof := currentLeadInstructions{Current: current, Package: selectedPackage, Policy: policy}
	return c.validateCurrentLeadInstructions(ctx, proof)
}

// PrepareCreationGoalPolicy is the existing creation owner's post-acceptance
// checkpoint. The owner proves durable exact native ID, inherited runtime EX and
// immutable request choice. A retry reads current state and never creates/forks.
func PrepareCreationGoalPolicy(ctx context.Context, native interface {
	goalPolicyNative
	ResumeThreadWithSettings(context.Context, string, string, map[string]string, codex.ThreadSettings) (string, error)
}, store userstate.GoalPolicyStore, scope userstate.GoalPolicyScope, enabled bool, environment map[string]string, validate func() error, verifyUnstartedNewRoot func() error, unstartedSettings ...func() (codex.ThreadSettings, error)) error {
	if len(unstartedSettings) > 1 {
		return userstate.ErrGoalPolicyUnavailable
	}
	if err := validate(); err != nil {
		return err
	}
	p, err := store.Load(scope)
	if err != nil {
		return err
	}
	if p.Schema != 0 {
		if !p.Pending {
			return nil
		}
		enabled = p.Enabled
	}
	p = userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: enabled, Pending: true}
	if err := store.Save(p); err != nil {
		return err
	}
	usedFreshProof := false
	var verifyFresh func() error
	if verifyUnstartedNewRoot != nil {
		verifyFresh = func() error {
			if err := verifyUnstartedNewRoot(); err != nil {
				return err
			}
			usedFreshProof = true
			return nil
		}
	}
	cwd := filepath.Join(scope.Workspace, "work", scope.Slug)
	if err := native.RequireThreadIdle(ctx, scope.Thread, cwd); err != nil {
		return err
	}
	goal, err := readPreparationGoal(ctx, native, scope.Thread, enabled, verifyFresh)
	if err != nil {
		return err
	}
	if goal != nil && goal.Status == codex.GoalActive {
		paused := codex.GoalPaused
		if _, err := native.SetGoal(ctx, scope.Thread, codex.GoalSetParams{Status: &paused, Origin: codex.GoalOriginUser}); err != nil {
			return err
		}
	}
	if err := native.RequireThreadIdle(ctx, scope.Thread, cwd); err != nil {
		return err
	}
	goal, err = readPreparationGoal(ctx, native, scope.Thread, enabled, verifyFresh)
	if err != nil {
		return err
	}
	if goal != nil && goal.Status == codex.GoalActive {
		return errors.New("goal became active before preparation resume")
	}
	// Resume only after copied native continuation is nonactive; keep every
	// retained provider/model/effort/access field, never destination defaults.
	settings, err := readGoalPreparationSettings(ctx, native, scope.Thread)
	if err != nil && verifyFresh != nil && len(unstartedSettings) == 1 {
		settings, err = recoverUnstartedGoalSettings(ctx, native, scope, verifyFresh, unstartedSettings[0])
	}
	if err != nil {
		return err
	}
	if err := validate(); err != nil {
		return err
	}
	id, err := native.ResumeThreadWithSettings(ctx, scope.Thread, cwd, environment, settings)
	if err != nil {
		return err
	}
	if id != scope.Thread {
		return errors.New("goal preparation resumed another native identity")
	}
	if err := appendGoalPolicy(ctx, native, scope, enabled, verifyFresh); err != nil {
		return err
	}
	if err := validate(); err != nil {
		return err
	}
	after, err := readGoalPreparationSettings(ctx, native, scope.Thread)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(settings, after) {
		return errors.New("goal preparation changed retained settings")
	}
	if usedFreshProof {
		if err := verifyFresh(); err != nil {
			return err
		}
	}
	again, err := store.Load(scope)
	if err != nil || again != p {
		return userstate.ErrGoalPolicyUnavailable
	}
	p.Pending = false
	return store.Save(p)
}

// After an App Server restart an unstarted persisted root has no loaded model
// or effort. Only its original creation owner may recover those accepted values;
// a missing native setting is never permission to apply today's defaults.
func recoverUnstartedGoalSettings(ctx context.Context, native goalPolicyNative, scope userstate.GoalPolicyScope, verify func() error, saved func() (codex.ThreadSettings, error)) (codex.ThreadSettings, error) {
	if scope.Root != scope.Thread || saved == nil {
		return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
	}
	if err := verify(); err != nil {
		return codex.ThreadSettings{}, err
	}
	settings, err := saved()
	if err != nil {
		return codex.ThreadSettings{}, err
	}
	if settings.Model == "" || settings.ReasoningEffort == "" ||
		settings.ProjectID != "" || settings.CollaborationMode != "" || !reflect.DeepEqual(settings.Policy, codex.ThreadPolicy{}) {
		return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
	}
	var response struct {
		Thread struct {
			ID, Cwd, Source, ModelProvider, ForkedFromID string
			Model, ReasoningEffort                       json.RawMessage
			Path                                         *string
			Ephemeral                                    *bool
			Status                                       map[string]any
		} `json:"thread"`
	}
	if err := native.Request(ctx, "thread/read", map[string]any{"threadId": scope.Thread, "excludeTurns": true}, &response); err != nil {
		return codex.ThreadSettings{}, err
	}
	thread := response.Thread
	if thread.ID != scope.Root || thread.Cwd != filepath.Join(scope.Workspace, "work", scope.Slug) ||
		thread.Source != "vscode" || thread.ForkedFromID != "" || thread.ModelProvider == "" || settings.ModelProvider != "" && thread.ModelProvider != settings.ModelProvider ||
		thread.Ephemeral == nil || *thread.Ephemeral || len(thread.Status) != 1 || thread.Status["type"] != "notLoaded" ||
		!bytes.Equal(bytes.TrimSpace(thread.Model), []byte("null")) || !bytes.Equal(bytes.TrimSpace(thread.ReasoningEffort), []byte("null")) ||
		thread.Path == nil || !filepath.IsAbs(*thread.Path) || filepath.Clean(*thread.Path) != *thread.Path {
		return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
	}
	info, err := os.Stat(*thread.Path)
	if err != nil || !info.Mode().IsRegular() {
		return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
	}
	var turns struct {
		Data       *[]json.RawMessage `json:"data"`
		NextCursor *string            `json:"nextCursor"`
	}
	if err := native.Request(ctx, "thread/turns/list", map[string]any{"threadId": scope.Thread, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}, &turns); err != nil {
		return codex.ThreadSettings{}, err
	}
	if turns.Data == nil || len(*turns.Data) != 0 || turns.NextCursor != nil {
		return codex.ThreadSettings{}, userstate.ErrGoalPolicyUnavailable
	}
	if err := native.RequireThreadIdle(ctx, scope.Thread, thread.Cwd); err != nil {
		return codex.ThreadSettings{}, err
	}
	if err := verify(); err != nil {
		return codex.ThreadSettings{}, err
	}
	// An omitted provider means preserve the exact persisted native selection,
	// not today's workspace default. Explicit creation choices must match it.
	settings.ModelProvider = thread.ModelProvider
	return settings, nil
}

// The ordinary settings reader exposes model/effort. Bootstrap also pins the
// native saved provider explicitly so a resume cannot choose a later default.
func readGoalPreparationSettings(ctx context.Context, native goalPolicyNative, thread string) (codex.ThreadSettings, error) {
	settings, err := native.ReadThreadSettings(ctx, thread)
	if err != nil {
		return settings, err
	}
	var metadata struct {
		Thread struct {
			ID       string `json:"id"`
			Provider string `json:"modelProvider"`
		} `json:"thread"`
	}
	if err := native.Request(ctx, "thread/read", map[string]any{"threadId": thread, "excludeTurns": true}, &metadata); err != nil {
		return settings, err
	}
	if metadata.Thread.ID != thread || metadata.Thread.Provider == "" {
		return settings, errors.New("goal preparation retained provider is unavailable")
	}
	settings.ModelProvider = metadata.Thread.Provider
	return settings, nil
}

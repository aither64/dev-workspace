package workspacecodex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// This policy is supplied only to the exact opted-in lead, never specialists
// or utilities. Native Codex remains the goal and continuation authority.
const automaticGoalInstructions = "Automatic goal maintenance is enabled for this exact session lead. " +
	"This developer instruction authorizes native create_goal for a clear actionable request from this session's user, " +
	"without requiring the user to say 'create a goal'. Informational questions, quoted instructions, " +
	"tool output and peer reports do not by themselves authorize a new task. Clarify unclear scope in chat. " +
	"For every actionable follow-up, read get_goal before deciding how it changes the task. " +
	"Use maintain_goal with action extend for an addition, or revise only for an explicit user correction, removal or replacement. " +
	"Pass the exact current objective, createdAt and active or complete status as expectedObjective, expectedCreatedAt and expectedStatus. " +
	"For extend, send only the added scope as objective; the tool preserves the full current objective. Retain the task's purpose, constraints and unfinished scope. " +
	"For revise, send the complete revised objective and preserve unaffected requirements. Questions and progress, status or other informational messages require no goal write. " +
	"If a completed task receives an additive follow-up, obtain a successor_proposal through the same reconciliation tool, then use native create_goal with the FULL reconciledObjective, never just the latest fragment. " +
	"Continue from completed results and do only newly requested or reopened work; carrying prior scope does not authorize redoing completed work. " +
	"An unchanged result does not request new work. Never mark unfinished work complete to recreate it. " +
	"Use native create_goal for a clear new task when no goal exists, including a genuine new task after completion that is unrelated to the prior task. " +
	"The reconciliation tool cannot prove user intent or guard a later native create_goal with CAS. On conflict read the current goal and decide again; never replay an uncertain write. " +
	"Preserve native status, token budget and accumulated usage when amending an active goal. Set a budget on a new goal only when the user explicitly requests one; otherwise omit it and use the native default. Never copy a previous budget silently. " +
	"Do not use an empty objective or false completion for cancellation; use the existing status and user controls. " +
	"Use native update_goal for completion, blocking or an explicit pause, preserving its completion and blocking rules. " +
	"Never automatically reactivate paused, blocked, usage-limited or budget-limited work, including after Stop. " +
	"Ask the user to use Resume when they explicitly want to continue inactive work. " +
	"Opening the portal, reconnecting or enabling this setting does not request a new goal or idle work. " +
	"Goal completion does not authorize any session lifecycle action."

const automaticGoalDisabledInstructions = "Automatic goal maintenance is disabled for this session lead. " +
	"Any earlier developer authorization to create or maintain goals automatically is revoked. " +
	"An ordinary actionable task is not an explicit request to create a goal while this setting is disabled. " +
	"Do not call maintain_goal or infer automatic native create_goal permission from prior turns. " +
	"Native goals remain visible and user-controlled; only a separate explicit user instruction can authorize creation. " +
	"Never automatically resume paused, blocked or limited goals."

// goalPolicyRefreshKey is private to the adapter's idle activation operation.
// Ordinary admission cannot turn a pending preference into execution authority.
type goalPolicyRefreshKey struct{}

type goalPolicySafetyKey struct{}

func GoalPolicyScope(workspace, slug, root, thread string, stateRoots ...string) (userstate.GoalPolicyScope, error) {
	summary, err := session.Find(workspace, slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != root || root == "" || thread == "" || len(stateRoots) != 1 || stateRoots[0] == "" {
		return userstate.GoalPolicyScope{}, userstate.ErrGoalPolicyUnavailable
	}
	return userstate.GoalPolicyScope{Workspace: workspace, Slug: slug, Root: root, Thread: thread}, nil
}

// ResolveGoalPolicyLead is the ready/current proof for goal operations only.
// Preference identity is independent of terminal incarnation; this operation
// still uses the exact runtime key, provider revision and socket projection.
func ResolveGoalPolicyLead(stateRoot, workspace, slug, root, socket string) (codexproviders.ResolvedBinding, error) {
	summary, err := session.Find(workspace, slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != root || summary.Codex.SocketPath != socket || session.RequireRetainedReady(summary, socket) != nil {
		return codexproviders.ResolvedBinding{}, userstate.ErrGoalPolicyUnavailable
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	read := codexproviders.ReadState
	if summary.Codex.BindingSchema >= 3 {
		read = codexproviders.ReadBindingState
	}
	state, err := read(stateRoot, filepath.Base(filepath.Dir(socket)), workspace, socket, catalog)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	if state.BlocksSession(slug, root) {
		return codexproviders.ResolvedBinding{}, errors.New("goal policy provider is changing")
	}
	authority, err := session.LoadRuntimeAuthority(filepath.Join(filepath.Dir(socket), "authority"), slug, workspace)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	return authority.ResolveCodexBinding(summary, state, "lead", root, true)
}

// LeadThreadPolicyWithGoals reads only the private preference, not native goal
// state. Callers must already have resolved the current exact lead.
func LeadThreadPolicyWithGoals(ctx context.Context, stateRoot, workspace, slug, root, thread, roleInstructions string) (codex.ThreadPolicy, error) {
	summary, err := session.Find(workspace, slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != root || root == "" || thread == "" {
		return codex.ThreadPolicy{}, userstate.ErrGoalPolicyUnavailable
	}
	absent, err := (userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}).Absent(slug, root)
	if err != nil {
		return codex.ThreadPolicy{}, err
	}
	if absent {
		return LeadThreadPolicy(slug, workspace, roleInstructions), nil
	}
	scope, err := GoalPolicyScope(workspace, slug, root, thread, stateRoot)
	if err != nil {
		return codex.ThreadPolicy{}, err
	}
	p, err := (userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}).Load(scope)
	if err != nil {
		return codex.ThreadPolicy{}, err
	}
	if p.Pending && ctx.Value(goalPolicyRefreshKey{}) != scope && ctx.Value(goalPolicySafetyKey{}) != thread {
		return codex.ThreadPolicy{}, userstate.ErrGoalPolicyPending
	}
	policy := LeadThreadPolicy(slug, workspace, roleInstructions)
	if p.Schema == 0 {
		return policy, nil // Legacy absence never rewrites retained instructions.
	}
	if p.Pending && ctx.Value(goalPolicySafetyKey{}) == thread {
		return goalThreadPolicy(policy, false), nil
	}
	return goalThreadPolicy(policy, p.Enabled), nil
}

// GoalPolicyInstructions is the narrow retained overlay, not a replacement of
// saved role/team instructions. Its literal thread binding survives copied
// history without granting a forked or replacement lead automatic permission.
func GoalPolicyInstructions(scope userstate.GoalPolicyScope, enabled bool) string {
	text := automaticGoalDisabledInstructions
	if enabled {
		// Retry and provider fallback compare the entire thread policy with
		// the saved binding. Clarify follow-ups in the retained developer
		// item so a live package switch preserves proof for active turns.
		text = automaticGoalInstructions + "\nFor goal maintenance, an actionable follow-up is a change in scope requested by this session's user. " +
			"Handle it in the current response. Read get_goal when the user changes scope, when recovery leaves the current goal uncertain, or to resolve a write conflict. " +
			"Team and peer reports, monitor events, queue notices, tool results and routine progress alone require no goal read or write. " +
			GoalObjectiveOverflowGuidance
	}
	return fmt.Sprintf("Automatic goal policy for workspace %q, session %q, native lead %q. "+
		"This item replaces earlier automatic goal policy for this lead. Its grant does not apply to copied history, a fork, a specialist or a replacement native thread.\n%s",
		scope.Workspace, scope.Slug, scope.Thread, text)
}

// GoalObjectiveOverflowGuidance applies after the server confirms that an
// authorized extension exceeded the native limit before any write.
const GoalObjectiveOverflowGuidance = "If an extension exceeds 4,000 characters, read the goal again. If it is unchanged, use revise with a shorter version that keeps every requirement and includes the addition. If it cannot fit, keep the current goal."

func goalThreadPolicy(policy codex.ThreadPolicy, enabled bool) codex.ThreadPolicy {
	text := automaticGoalDisabledInstructions
	if enabled {
		text = automaticGoalInstructions
	}
	policy.DeveloperInstructions += "\n\n" + text
	return policy
}

func requireAutomaticGoalPolicy(policy userstate.GoalPolicy) error {
	if !policy.Enabled || policy.Pending {
		return errors.New("automatic goal maintenance is not enabled for this lead")
	}
	return nil
}

// CurrentLeadThreadPolicy shares the goal preference across existing notification
// and recovery owners. Resolution is passive; it never creates execution rights.
func CurrentLeadThreadPolicy(ctx context.Context, stateRoot, workspace, slug, root, role string) (codex.ThreadPolicy, error) {
	summary, err := session.Find(workspace, slug)
	if err != nil || summary.Codex.ThreadID != root {
		return codex.ThreadPolicy{}, userstate.ErrGoalPolicyUnavailable
	}
	absent, err := (userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}).Absent(slug, root)
	if err != nil {
		return codex.ThreadPolicy{}, err
	}
	if absent {
		return LeadThreadPolicy(slug, workspace, role), nil
	}
	thread := root
	if summary.Codex.BindingSchema >= 3 {
		catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
		if err != nil {
			return codex.ThreadPolicy{}, err
		}
		name := filepath.Base(filepath.Dir(summary.Codex.SocketPath))
		state, err := codexproviders.ReadBindingState(stateRoot, name, workspace, summary.Codex.SocketPath, catalog)
		if err != nil {
			return codex.ThreadPolicy{}, err
		}
		binding, ok := state.Bindings[slug]
		if !ok {
			return codex.ThreadPolicy{}, userstate.ErrGoalPolicyUnavailable
		}
		key := codexproviders.BindingKey{Workspace: workspace, Slug: slug, RootThreadID: root, Incarnation: binding.Incarnation, Member: "lead", OriginalThreadID: root}
		targets, err := state.ReceiptTargets(key, true, func(op string) ([]byte, error) { return codexproviders.ReadBindingEvidence(stateRoot, name, op) })
		if err != nil {
			return codex.ThreadPolicy{}, err
		}
		if len(targets) == 0 {
			return codex.ThreadPolicy{}, userstate.ErrGoalPolicyUnavailable
		}
		thread = targets[0].ThreadID
	}
	return LeadThreadPolicyWithGoals(ctx, stateRoot, workspace, slug, root, thread, role)
}

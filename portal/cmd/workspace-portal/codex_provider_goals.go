package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

func requireProviderGoalRegistration(source providerForkSnapshot, stateRoot, profile string) error {
	return agentteams.RequireAutomaticGoalRegistration(filepath.Join(filepath.Dir(source.Socket), "registration.json"), stateRoot, source.Workspace, source.Root, profile)
}

// The provider owner already proved this durable BindingKey under its original
// admission/commit contract. Recheck the retained origin; never derive a policy
// generation from a mutable tracking directory or copied native history.
func providerForkGoalScope(source providerForkSnapshot, p providerForkSource, thread string) (userstate.GoalPolicyScope, error) {
	k := p.Current.Key
	summary, err := session.Find(source.Root, k.Slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != k.RootThreadID || summary.Codex.SocketPath != source.Socket || k.Workspace != source.Root || k.Member != "lead" || k.OriginalThreadID != k.RootThreadID || k.Incarnation == "" {
		return userstate.GoalPolicyScope{}, userstate.ErrGoalPolicyUnavailable
	}
	return userstate.GoalPolicyScope{Workspace: k.Workspace, Slug: k.Slug, Root: k.RootThreadID, Thread: thread}, nil
}

// Only actual replacement leads enter this fence. Selection-only and member
// changes retain the lead's current policy and native identity.
func requireProviderForkGoalPolicies(source providerForkSnapshot, stateRoot, profile string) error {
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: source.Root}
	for _, p := range source.Participants {
		k := p.Current.Key
		if k.Member != "lead" {
			continue
		}
		scope, err := providerForkGoalScope(source, p, p.Thread.ID)
		if err != nil {
			return err
		}
		policy, err := store.Load(scope)
		if err != nil {
			return err
		}
		if policy.Pending {
			return userstate.ErrGoalPolicyPending
		}
		if policy.Enabled {
			if err := requireProviderGoalRegistration(source, stateRoot, profile); err != nil {
				return err
			}
		}
	}
	return nil
}

// The original provider journal has already committed every exact child and
// binding. Its runtime EX/team locks remain held. Policy preparation precedes
// recovery grants and terminal publication, so failure returns to this same
// child through restoring-terminals, never through a new source/fork admission.
func prepareProviderForkGoalPolicies(ctx context.Context, client *workspacecodex.Client, source providerForkSnapshot, stateRoot, authority, profile, slug string, read func() (codexproviders.State, codexproviders.ForkJournal, error)) error {
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: source.Root}
	for n, p := range source.Participants {
		k := p.Current.Key
		if k.Slug != slug || k.Member != "lead" {
			continue
		}
		_, journal, err := read()
		if err != nil {
			return err
		}
		child := journal.Participants[n].ChildThreadID
		scope, err := providerForkGoalScope(source, p, child)
		if err != nil {
			return err
		}
		validate := func(enabled bool) error {
			state, journal, err := read()
			if err != nil {
				return err
			}
			binding := state.Bindings[slug]
			row := binding.Conversations[k.OriginalThreadID]
			accepted := journal.Participants[n]
			if accepted.Current.Key != k || accepted.State != "verified" || accepted.ChildThreadID != child || child == p.Thread.ID || row.ThreadID != child || row.Member != "lead" || row.OperationID != source.OperationID || binding.RootThreadID != k.RootThreadID || binding.Incarnation != k.Incarnation {
				return userstate.ErrGoalPolicyUnavailable
			}
			a, err := session.LoadRuntimeAuthority(authority, slug, source.Root)
			if err != nil || a.State != "ready" || a.TmuxIdentity != k.Incarnation || a.CodexThreadID != k.RootThreadID || a.CodexSocketPath != source.Socket {
				return userstate.ErrGoalPolicyUnavailable
			}
			again, err := providerForkGoalScope(source, p, child)
			if err != nil || again != scope {
				return userstate.ErrGoalPolicyUnavailable
			}
			if enabled {
				return requireProviderGoalRegistration(source, stateRoot, profile)
			}
			return nil
		}
		if err := validate(false); err != nil {
			return err
		}
		desired, err := store.Load(scope)
		if errors.Is(err, userstate.ErrGoalPolicyUnavailable) {
			// Scope mismatch is never absence. This operation alone can replace
			// its exact effective predecessor under the original held fences.
			predecessor := scope
			predecessor.Thread = p.Thread.ID
			desired, err = store.Load(predecessor)
			if err == nil && desired.Pending {
				return userstate.ErrGoalPolicyPending
			}
			if err == nil {
				desired.Scope = scope
				desired.Pending = true
			}
		}
		if err != nil {
			return err
		}
		if desired.Schema == 0 {
			// Every owned automatic grant writes a pending record before append.
			// Genuine absence has no grant to transfer. Preserve the base policy
			// and exact retry proof instead of materializing a new off overlay.
			target := providerForkDestination(p, source.State.Operation)
			target.ID = child
			if err := requireProviderForkIdle(ctx, client, target, p.Automatic != nil); err != nil {
				return err
			}
			if err := validate(false); err != nil {
				return err
			}
			again, err := store.Load(scope)
			if err != nil || again != desired {
				return userstate.ErrGoalPolicyUnavailable
			}
			continue
		}
		if err := validate(desired.Enabled); err != nil {
			return err
		}
		if !desired.Pending {
			continue // An already prepared exact destination retains its setting.
		}
		if err := store.Save(desired); err != nil {
			return err
		}
		// Transition clients are observers. This short mutable connection has no
		// implicit load/watch and is confined to the accepted policy checkpoint.
		native := codex.NewWithOptions(source.Socket, withSubmissionStorage(source.Socket, stateRoot, codex.ClientOptions{
			AllowImplicitResume:                func(string) bool { return false },
			PreserveThreadInstructionsOnResume: true,
		}))
		err = workspacecodex.AppendGoalPolicy(ctx, native, scope, desired.Enabled)
		native.Close()
		if err != nil {
			return err
		}
		if err := validate(desired.Enabled); err != nil {
			return err
		}
		again, err := store.Load(scope)
		if err != nil || again != desired {
			return userstate.ErrGoalPolicyUnavailable
		}
		desired.Pending = false
		if err := store.Save(desired); err != nil {
			return err
		}
	}
	return nil
}

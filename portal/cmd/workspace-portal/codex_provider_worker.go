package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"os"
)

func providerForkFormat(strategy string) int {
	if strategy == "fork-v2" {
		return 2
	}
	return 1
}

func providerForkSelection(o *codexproviders.Operation) codexproviders.SelectionChange {
	s := codexproviders.SelectionChange{Scope: "workspace", Provider: o.Target}
	if o.Session != "" {
		s.Scope = "session"
		s.Session = o.Session
		s.Inherit = o.Inherit
	}
	if o.Worker != nil {
		s.Scope = "worker"
		s.Worker = o.Worker
	}
	return s
}

// Only the provider runtime/team lock owner installs this read-only exception.
// Ordinary policy resolution still rejects a reserved provider transaction.
func configureProviderForkGuard(client *workspacecodex.Client, state codexproviders.State, stateRoot, authorityDir, profile string) error {
	o := state.Operation
	if o == nil || o.Automatic == nil {
		return nil
	}
	if o.Worker == nil || o.Automatic.TransitionID != o.ID {
		return errors.New("automatic provider scope is incomplete")
	}
	key := *o.Worker
	current := key.OriginalThreadID
	if b, ok := state.Bindings[key.Slug]; ok {
		row, exists := b.Conversations[key.OriginalThreadID]
		if !exists || row.Member != key.Member || b.Incarnation != key.Incarnation || b.RootThreadID != key.RootThreadID {
			return errors.New("automatic provider origin changed")
		}
		current = row.ThreadID
	}
	original := client.RetryPolicyResolver
	client.RetryPolicyResolver = func(ctx context.Context, thread string) (codex.ThreadPolicy, error) {
		if thread != current {
			if original == nil {
				return codex.ThreadPolicy{}, errors.New("ordinary managed policy unavailable")
			}
			return original(ctx, thread)
		}
		summary, err := session.Find(state.Root, key.Slug)
		if err != nil || summary.Archived || summary.Codex.ThreadID != key.RootThreadID || summary.Codex.SocketPath != state.Socket {
			return codex.ThreadPolicy{}, errors.New("automatic provider session changed")
		}
		a, err := session.LoadRuntimeAuthority(authorityDir, key.Slug, state.Root)
		if err != nil || a.State != "ready" || a.TmuxIdentity != key.Incarnation || a.CodexThreadID != key.RootThreadID || a.CodexSocketPath != state.Socket {
			return codex.ThreadPolicy{}, errors.New("automatic provider incarnation changed")
		}
		store, err := teamruntime.NewStore(stateRoot, state.Root)
		if err != nil {
			return codex.ThreadPolicy{}, err
		}
		roster, err := store.Load(key.Slug, key.RootThreadID)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return codex.ThreadPolicy{}, err
		}
		if key.Member == "lead" {
			instructions := ""
			if roster != nil {
				instructions = roster.LeadInstructions
			}
			return workspacecodex.LeadThreadPolicyWithGoals(ctx, stateRoot, state.Root, key.Slug, key.RootThreadID, current, instructions)
		}
		if roster != nil {
			for _, m := range roster.Members {
				if m.Address == key.Member && m.Thread == key.OriginalThreadID && m.State == "ready" && m.RemovedAt == nil && m.RetireIntent == "" {
					service := teamruntime.Service{Store: store, Client: client, Workspace: state.Root, HostProfile: profile, Catalog: client.RetryCatalog}
					return service.MemberTurnPolicy(key.Slug, key.RootThreadID, m)
				}
			}
		}
		return codex.ThreadPolicy{}, errors.New("automatic provider worker changed")
	}
	return nil
}

// The existing recovery projection owns settings too. A lost acknowledgement
// reconciles only this exact roster revision and deterministic target values.
func projectProviderForkSettings(ctx context.Context, source providerForkSnapshot, stateRoot, slug string) error {
	if source.Strategy != "fork-v2" {
		return nil
	}
	var changes []providerForkSource
	for _, p := range providerForkTargets(source) {
		if p.Current.Key.Slug == slug && (p.TargetModel != "" || p.TargetReasoningEffort != "") {
			changes = append(changes, p)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	store, err := teamruntime.NewStore(stateRoot, source.Root)
	if err != nil {
		return err
	}
	frozen := source.Rosters[slug]
	roster, err := store.Load(slug, frozen.Root)
	if errors.Is(err, os.ErrNotExist) && frozen.Revision == 0 {
		for _, p := range changes {
			if p.Current.Key.Member != "lead" {
				return errors.New("worker settings roster disappeared")
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	apply := func(r *teamruntime.Roster, mutate bool) bool {
		for _, p := range changes {
			d := providerForkDestination(p, nil)
			k := p.Current.Key
			if k.Member == "lead" {
				if mutate {
					r.LeadModel, r.LeadEffort = d.Settings.Model, d.Settings.ReasoningEffort
				} else if r.LeadModel != d.Settings.Model || r.LeadEffort != d.Settings.ReasoningEffort {
					return false
				}
				continue
			}
			found := false
			for i := range r.Members {
				m := &r.Members[i]
				if m.Address == k.Member && m.Thread == k.OriginalThreadID && m.State == "ready" && m.RemovedAt == nil && m.RetireIntent == "" {
					found = true
					if mutate {
						m.Model, m.Effort = d.Settings.Model, d.Settings.ReasoningEffort
					} else if m.Model != d.Settings.Model || m.Effort != d.Settings.ReasoningEffort {
						return false
					}
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	if roster.Revision == frozen.Revision+1 && apply(roster, false) {
		return nil
	}
	if roster.Revision != frozen.Revision {
		return errors.New("provider settings projection roster changed")
	}
	_, err = store.Update(ctx, slug, frozen.Root, false, func(r *teamruntime.Roster) error {
		if r.Revision != frozen.Revision || !apply(r, true) {
			return errors.New("provider settings projection worker changed")
		}
		return nil
	})
	return err
}

func providerForkInheritedProvider(state codexproviders.State, s codexproviders.SelectionChange) string {
	if s.Scope == "worker" && s.Worker != nil {
		return state.Provider(s.Worker.Slug, s.Worker.RootThreadID)
	}
	return state.Active
}

func providerForkTargets(s providerForkSnapshot) []providerForkSource {
	return append(append([]providerForkSource{}, s.Participants...), s.Unchanged...)
}

func providerForkDestination(p providerForkSource, o *codexproviders.Operation) providerThread {
	t := p.Thread
	model, effort := p.TargetModel, p.TargetReasoningEffort
	if o != nil {
		model, effort = o.Model, o.ReasoningEffort
	}
	if model != "" {
		t.Settings.Model = model
	}
	if effort != "" {
		t.Settings.ReasoningEffort = effort
	}
	return t
}

func providerForkRetainedSetting(p providerForkSource, key string) any {
	value := p.Thread.Original[key]
	if key != "collaborationMode" || p.TargetModel == "" && p.TargetReasoningEffort == "" {
		return value
	}
	// Keep the collaboration mode and its instructions while its embedded
	// execution tuple follows the explicitly journaled destination settings.
	data, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var mode map[string]any
	if json.Unmarshal(data, &mode) != nil || mode == nil {
		return value
	}
	if settings, ok := mode["settings"].(map[string]any); ok {
		d := providerForkDestination(p, nil)
		settings["model"], settings["reasoning_effort"] = d.Settings.Model, d.Settings.ReasoningEffort
	}
	return mode
}

func (a *providerForkAdmission) selected(id string) bool {
	o := a.State.Operation
	c, ok := a.Currents[id]
	if !ok {
		return false
	}
	if o.Worker != nil {
		return c.Key == *o.Worker
	}
	if o.Strategy == "fork-v2" && o.Session == "" {
		_, explicit := a.State.WorkerOverride(c.Key)
		return !explicit
	}
	return true
}

func (a *providerForkAdmission) includesLead(slug string) bool {
	for id, c := range a.Currents {
		if c.Key.Slug == slug && c.Key.Member == "lead" && a.selected(id) {
			return true
		}
	}
	return false
}

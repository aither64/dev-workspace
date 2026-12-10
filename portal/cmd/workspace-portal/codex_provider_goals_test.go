package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

func providerGoalStore(f *forkProviderFixture) userstate.GoalPolicyStore {
	return userstate.GoalPolicyStore{Root: f.root, Workspace: f.root}
}

func providerGoalScope(t *testing.T, f *forkProviderFixture, thread string) userstate.GoalPolicyScope {
	t.Helper()
	key := f.source.Origins[0].Current.Key
	return userstate.GoalPolicyScope{Workspace: key.Workspace, Slug: key.Slug, Root: key.RootThreadID, Thread: thread}
}

// Only the two generic resolver assertions need its on-disk read path. Provider
// admission itself uses the same validated keys/current-state callbacks as the
// production transaction, without a second global-state reader.
func providerGoalResolverState(t *testing.T, f *forkProviderFixture) {
	t.Helper()
	catalogPath := filepath.Join(f.root, "catalog.json")
	if err := providerAtomicJSON(catalogPath, f.catalog); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	state := f.state
	op := *state.Operation
	op.CatalogDigest = catalog.Digest
	state.Operation = &op
	state.Workspace = filepath.Base(filepath.Dir(f.source.Socket))
	path, err := codexproviders.StatePath(f.root, state.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := providerAtomicJSON(path, state); err != nil {
		t.Fatal(err)
	}
}

func providerGoalRegistration(t *testing.T, f *forkProviderFixture) {
	t.Helper()
	packageRoot := filepath.Join(f.root, "package")
	contract := filepath.Join(packageRoot, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(contract), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contract, []byte(`{"workspaceReportingPolicy":4,"codexAutomaticGoals":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	f.profile = filepath.Join(f.root, "profile")
	if err := os.Symlink(packageRoot, f.profile); err != nil {
		t.Fatal(err)
	}
	plan, err := (agentteams.RegistrationPlan{}).WithWorkspaceReporting(packageRoot, f.root, f.root, f.profile)
	if err != nil {
		t.Fatal(err)
	}
	marker := map[string]any{"schema": session.AgentTeamRegistration().MarkerSchema, "workspace": map[string]any{"name": f.source.Workspace, "root": f.root}, "launch": map[string]any{"codex_path": "/native/codex", "package_root": packageRoot, "policy": agentteams.RegistrationPolicyVersion, "digest": plan.Digest, "argv": plan.Argv, "storage": map[string]any{}, "required_native_child_threads": 0}}
	if err := providerAtomicJSON(filepath.Join(filepath.Dir(f.source.Socket), "registration.json"), marker); err != nil {
		t.Fatal(err)
	}
	f.source.SourcePackage = packageRoot
	if err := providerAtomicJSON(f.path, f.source); err != nil {
		t.Fatal(err)
	}
	if err := agentteams.RequireAutomaticGoalRegistration(filepath.Join(filepath.Dir(f.source.Socket), "registration.json"), f.root, f.source.Workspace, f.root, f.profile); err != nil {
		t.Fatal(err)
	}
}

func TestProviderForkGoalPolicyAdmission(t *testing.T) {
	for _, mode := range []string{"enabled", "pending-on", "pending-off", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", true)
			p := userstate.GoalPolicy{Schema: 1, Scope: providerGoalScope(t, f, "one"), Enabled: mode == "enabled" || mode == "pending-on", Pending: strings.HasPrefix(mode, "pending-")}
			if mode == "foreign" {
				p.Scope.Thread = "foreign"
			}
			if err := providerGoalStore(f).Save(p); err != nil {
				t.Fatal(err)
			}
			if err := f.run(); err == nil {
				t.Fatal("unproved/off-pending/enabled source authorized replacement")
			}
			if f.forkRequests != 0 || f.reserved || len(f.goalPolicyItems) != 0 {
				t.Fatal("source refusal followed a native effect or reservation")
			}
		})
	}
}

func TestProviderForkGoalPolicySameNativeAndMembers(t *testing.T) {
	for _, mode := range []string{"same-native", "member"} {
		t.Run(mode, func(t *testing.T) {
			provider := "pool"
			if mode == "same-native" {
				provider = "openai"
			}
			f := workerForkFixture(t, provider, "", mode == "same-native")
			p := userstate.GoalPolicy{Schema: 1, Scope: providerGoalScope(t, f, "one"), Enabled: true}
			if err := providerGoalStore(f).Save(p); err != nil {
				t.Fatal(err)
			}
			if err := f.run(); err != nil {
				t.Fatal(err)
			}
			after, err := providerGoalStore(f).Load(p.Scope)
			if err != nil || after != p || len(f.goalPolicyItems) != 0 {
				t.Fatal("unaffected lead policy changed")
			}
			if mode == "same-native" && f.forkRequests != 0 || mode == "member" && f.forks["one-member"] != 1 {
				t.Fatal("unchanged/member routing behavior changed")
			}
		})
	}
}

func TestProviderForkGoalPolicyPreservesSetting(t *testing.T) {
	for _, mode := range []string{"off", "pause-ack", "append-ack", "enabled", "enabled-append-ack"} {
		t.Run(mode, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", true)
			enabled := strings.HasPrefix(mode, "enabled")
			if enabled {
				providerGoalRegistration(t, f)
			}
			store := providerGoalStore(f)
			sourceScope := providerGoalScope(t, f, "one")
			if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: sourceScope, Enabled: enabled}); err != nil {
				t.Fatal(err)
			}
			recovery := session.RecoveryStore{Root: f.root, Workspace: f.root}
			if err := recovery.Set(context.Background(), "one", "one", f.source.Socket, true, false); err != nil {
				t.Fatal(err)
			}
			commit := f.callbacks.Commit
			copied := false
			f.callbacks.Commit = func(ctx context.Context, path, digest string) error {
				if err := commit(ctx, path, digest); err != nil {
					return err
				}
				if !copied {
					copied = true
					f.goals["one-child"] = &codex.Goal{ThreadID: "one-child", Objective: "retained objective", Status: codex.GoalActive, TokensUsed: 300, TimeUsedSeconds: 7, CreatedAt: 10, UpdatedAt: 20}
				}
				return nil
			}
			f.goalPolicyCheckpoint = func(thread string) error {
				if thread != "one-child" || f.forks["one"] != 1 || f.state.Operation.Stage != "restoring-terminals" || f.journal().Projections["one"].Recovery || f.journal().Projections["one"].Terminal {
					return errors.New("overlay escaped accepted-child pre-publication checkpoint")
				}
				p, err := store.Load(providerGoalScope(t, f, thread))
				if err != nil || p.Enabled != enabled || !p.Pending || f.goals[thread].Status != codex.GoalPaused {
					return errors.New("overlay preceded pending/off binding or copied-goal pause")
				}
				return nil
			}
			f.goalPolicyFault = strings.TrimPrefix(mode, "enabled-")
			err := f.run()
			if strings.HasSuffix(mode, "-ack") {
				if err == nil || f.state.Operation.Phase == "applied" || f.journal().Projections["one"].Recovery || f.journal().Projections["one"].Terminal {
					t.Fatal("uncertain policy published recovery/terminal permission")
				}
				pending, readErr := store.Load(providerGoalScope(t, f, "one-child"))
				if readErr != nil || pending.Enabled != enabled || !pending.Pending {
					t.Fatal("lost acknowledgement became effective off")
				}
				proof, readErr := os.ReadFile(f.path + ".proof-0")
				if readErr != nil {
					t.Fatal(readErr)
				}
				f.goalPolicyFault = ""
				err = f.run()
				after, readErr := os.ReadFile(f.path + ".proof-0")
				if readErr != nil || !bytes.Equal(proof, after) {
					t.Fatal("policy retry replaced sealed child proof")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			destination := providerGoalScope(t, f, "one-child")
			p, err := store.Load(destination)
			if err != nil || p.Schema != 1 || p.Enabled != enabled || p.Pending || f.state.Operation.Phase != "applied" || f.forks["one"] != 1 || f.goalPauses != 1 {
				t.Fatalf("off destination not usable/same-child: policy=%+v err=%v forks=%v pauses=%d", p, err, f.forks, f.goalPauses)
			}
			if _, err := store.Load(sourceScope); !errors.Is(err, userstate.ErrGoalPolicyUnavailable) {
				t.Fatal("old native identity retained policy access")
			}
			goal := f.goals["one-child"]
			if goal.Status != codex.GoalPaused || goal.TokensUsed != 300 || goal.TimeUsedSeconds != 7 || goal.CreatedAt != 10 {
				t.Fatal("policy preparation changed copied objective/accounting")
			}
			for thread, requests := range f.goalPolicyItems {
				for _, request := range requests {
					items := request["items"].([]any)
					wrapped := items[0].(map[string]any)
					item := wrapped["item"].(map[string]any)
					text := item["content"].([]any)[0].(map[string]any)["text"]
					if thread != destination.Thread || wrapped["retention"] != "alwaysInThread" || item["role"] != "developer" || text != workspacecodex.GoalPolicyInstructions(destination, enabled) {
						t.Fatal("destination copied authorization or touched another thread")
					}
				}
			}
			if len(f.goalPolicyItems["one-child"]) == 0 {
				t.Fatal("off binding lacks explicit retained revocation")
			}
			providerGoalResolverState(t, f)
			if _, err := workspacecodex.LeadThreadPolicyWithGoals(context.Background(), f.root, f.root, "one", "one", "one-child", "retained role"); err != nil {
				t.Fatalf("effective-off destination still fenced: %v", err)
			}
		})
	}
}

func TestProviderForkGoalPolicyAbsentKeepsBasePolicy(t *testing.T) {
	for _, mode := range []string{"ready", "commit-lost", "active-child", "queued-child"} {
		t.Run(mode, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", true)
			store := providerGoalStore(f)
			before, err := workspacecodex.LeadThreadPolicyWithGoals(context.Background(), f.root, f.root, "one", "one", "one", "retained role")
			if err != nil {
				t.Fatal(err)
			}
			commit := f.callbacks.Commit
			f.callbacks.Commit = func(ctx context.Context, path, digest string) error {
				if err := commit(ctx, path, digest); err != nil {
					return err
				}
				if mode == "active-child" {
					f.goals["one-child"] = &codex.Goal{ThreadID: "one-child", Objective: "current work", Status: codex.GoalActive}
				} else if mode == "queued-child" {
					f.queueThread, f.queueMode = "one-child", "queued"
				}
				return nil
			}
			if mode == "commit-lost" {
				f.fault = "commit-lost"
				if err := f.run(); err == nil {
					t.Fatal("expected original commit acknowledgement loss")
				}
				f.fault = ""
			}
			err = f.run()
			if mode == "active-child" || mode == "queued-child" {
				if err == nil || f.journal().Projections["one"].Recovery || f.journal().Projections["one"].Terminal {
					t.Fatal("absent policy bypassed child execution fence")
				}
			} else if err != nil || f.state.Operation.Phase != "applied" {
				t.Fatal("absent policy prevented same-child handoff", err)
			}
			p, err := store.Load(providerGoalScope(t, f, "one-child"))
			if err != nil || p.Schema != 0 || f.goalPauses != 0 || len(f.goalPolicyItems) != 0 || f.forks["one"] != 1 {
				t.Fatal("genuine absence created policy/native effects or another child")
			}
			after, err := workspacecodex.LeadThreadPolicyWithGoals(context.Background(), f.root, f.root, "one", "one", "one-child", "retained role")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("absent handoff changed the fallback policy proof", err)
			}
		})
	}
}

func TestProviderForkGoalPolicyEnabledStillRequiresIdleSource(t *testing.T) {
	for _, mode := range []string{"active-goal", "active-turn", "queued"} {
		t.Run(mode, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", true)
			providerGoalRegistration(t, f)
			if err := providerGoalStore(f).Save(userstate.GoalPolicy{Schema: 1, Scope: providerGoalScope(t, f, "one"), Enabled: true}); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "active-goal":
				f.goals["one"] = &codex.Goal{ThreadID: "one", Objective: "current work", Status: codex.GoalActive}
			case "active-turn":
				f.busy = "one"
			case "queued":
				f.queueMode = "queued"
				f.queueThread = "one"
			}
			if err := f.run(); err == nil || f.forkRequests != 0 || f.reserved {
				t.Fatal("enabled handoff bypassed ordinary source execution fences")
			}
		})
	}
}

func TestProviderForkGoalPolicyAutomaticResolver(t *testing.T) {
	f := workerForkFixture(t, "pool", "", true)
	providerGoalResolverState(t, f)
	f.state.Operation.Automatic = &codexproviders.AutomaticGuard{TransitionID: f.state.Operation.ID}
	if err := configureProviderForkGuard(f.client, f.state, f.root, f.authority, f.profile); err != nil {
		t.Fatal(err)
	}
	scope := providerGoalScope(t, f, "one")
	for _, enabled := range []bool{false, true} {
		if err := providerGoalStore(f).Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
		policy, err := f.client.RetryPolicyResolver(context.Background(), "one")
		if err != nil || strings.Contains(policy.DeveloperInstructions, "Automatic goal maintenance is enabled") != enabled || !strings.Contains(policy.DeveloperInstructions, "Automatic goal maintenance is") {
			t.Fatal("automatic provider source lost its current goal policy", err)
		}
	}
	if err := providerGoalStore(f).Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Pending: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.RetryPolicyResolver(context.Background(), "one"); !errors.Is(err, userstate.ErrGoalPolicyPending) {
		t.Fatal("automatic provider source admitted pending goal policy")
	}
}

func TestProviderForkGoalPolicyDoesNotOverwriteDestination(t *testing.T) {
	for _, mode := range []string{"enabled", "foreign", "changed-desired"} {
		t.Run(mode, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", true)
			store := providerGoalStore(f)
			if mode == "changed-desired" {
				// An append race requires explicit policy; absence has no append.
				if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: providerGoalScope(t, f, "one")}); err != nil {
					t.Fatal(err)
				}
			}
			commit := f.callbacks.Commit
			var protected userstate.GoalPolicy
			f.callbacks.Commit = func(ctx context.Context, path, digest string) error {
				if err := commit(ctx, path, digest); err != nil {
					return err
				}
				protected = userstate.GoalPolicy{Schema: 1, Scope: providerGoalScope(t, f, "one-child"), Enabled: true}
				if mode == "foreign" {
					protected.Scope.Thread = "unrelated"
				}
				if mode == "changed-desired" {
					f.goalPolicyCheckpoint = func(string) error { return store.Save(protected) }
					return nil
				}
				return store.Save(protected)
			}
			if err := f.run(); err == nil {
				t.Fatal("overwrote unowned/enabled destination policy")
			}
			after, err := store.Load(protected.Scope)
			if err != nil || !reflect.DeepEqual(protected, after) || f.journal().Projections["one"].Recovery || f.journal().Projections["one"].Terminal || f.forks["one"] != 1 {
				t.Fatal("failure changed policy or accepted-child projection")
			}
		})
	}
}

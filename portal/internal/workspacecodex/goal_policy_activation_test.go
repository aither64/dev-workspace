package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

type policyNativeFixture struct {
	goal                             *codex.Goal
	settings                         codex.ThreadSettings
	items                            []any
	idleCalls, settingsCalls, paused int
	failIdle                         int
	injectError                      error
	goalError                        error
	changeSettings                   bool
}

func (f *policyNativeFixture) GetGoal(context.Context, string) (*codex.Goal, error) {
	return f.goal, f.goalError
}
func (f *policyNativeFixture) SetGoal(_ context.Context, _ string, p codex.GoalSetParams) (codex.Goal, error) {
	if p.Status == nil || *p.Status != codex.GoalPaused || p.Objective != nil || p.TokenBudget.Present || p.Origin != codex.GoalOriginUser {
		return codex.Goal{}, errors.New("policy broadened goal mutation")
	}
	f.paused++
	f.goal.Status = *p.Status
	return *f.goal, nil
}
func (f *policyNativeFixture) RequireThreadIdle(context.Context, string, string) error {
	f.idleCalls++
	if f.failIdle == f.idleCalls {
		return errors.New("turn or pending input raced activation")
	}
	return nil
}
func (f *policyNativeFixture) ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error) {
	f.settingsCalls++
	s := f.settings
	if f.changeSettings && f.settingsCalls > 1 {
		s.Model = "replaced"
	}
	return s, nil
}
func (f *policyNativeFixture) Request(_ context.Context, method string, params any, _ any) error {
	if method != "thread/inject_items" {
		return errors.New("activation requested non-injection native effect")
	}
	f.items = params.(map[string]any)["items"].([]any)
	return f.injectError
}
func TestGoalPolicyActivationAppendsOnlyRetainedOverlayAndKeepsSettings(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "session", Root: "original", Thread: "native"}
	for _, enabled := range []bool{false, true} {
		f := &policyNativeFixture{goal: objectiveGoal(), settings: codex.ThreadSettings{Model: "retained-model", ModelProvider: "retained-provider", ReasoningEffort: "xhigh"}}
		if err := AppendGoalPolicy(context.Background(), f, scope, enabled); err != nil {
			t.Fatal(err)
		}
		if len(f.items) != 1 || f.paused != 1 || f.goal.Status != codex.GoalPaused || f.goal.TokensUsed != 300 || f.goal.CreatedAt != 10 {
			t.Fatal("activation changed goal accounting or missed pause")
		}
		wrapped := f.items[0].(map[string]any)
		item := wrapped["item"].(map[string]any)
		text := item["content"].([]map[string]any)[0]["text"].(string)
		if wrapped["retention"] != "alwaysInThread" || item["role"] != "developer" || !strings.Contains(text, `native lead "native"`) || text != GoalPolicyInstructions(scope, enabled) {
			t.Fatal("wrong native retention/identity", wrapped)
		}
		if f.idleCalls != 3 || f.settingsCalls != 2 {
			t.Fatal("activation did not verify native idle/settings")
		}
	}
}
func TestGoalPolicyActivationNeverInfersSuccessFromLostACKOrRacedTurn(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "session", Root: "root", Thread: "native"}
	for _, f := range []*policyNativeFixture{{failIdle: 1}, {failIdle: 2}, {failIdle: 3}, {injectError: errors.New("checkpoint ACK lost")}, {changeSettings: true}} {
		if err := AppendGoalPolicy(context.Background(), f, scope, false); err == nil {
			t.Fatalf("uncertain activation called effective: %+v", f)
		}
	}
}

type creationPolicyNative struct {
	policyNativeFixture
	resumes int
}

func (f *creationPolicyNative) Request(ctx context.Context, method string, params any, result any) error {
	if method == "thread/read" {
		data, _ := json.Marshal(map[string]any{"thread": map[string]any{"id": params.(map[string]any)["threadId"], "modelProvider": f.settings.ModelProvider}})
		return json.Unmarshal(data, result)
	}
	return f.policyNativeFixture.Request(ctx, method, params, result)
}
func (f *creationPolicyNative) ResumeThreadWithSettings(_ context.Context, id, _ string, _ map[string]string, settings codex.ThreadSettings) (string, error) {
	if f.goal != nil && f.goal.Status == codex.GoalActive {
		return "", errors.New("copied active goal resumed before pause")
	}
	if settings != f.settings {
		return "", errors.New("preparation replaced retained settings")
	}
	f.resumes++
	return id, nil
}
func TestGoalPolicyCreationCheckpointLostACKRetryAndRetainedChoice(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "destination", Root: "accepted-id", Thread: "accepted-id"}
			store := userstate.GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
			f := &creationPolicyNative{policyNativeFixture: policyNativeFixture{goal: objectiveGoal(), settings: codex.ThreadSettings{Model: "retained-model", ModelProvider: "retained-provider", ReasoningEffort: "xhigh"}, injectError: errors.New("durable checkpoint ACK lost")}}
			verify := func() error { return nil }
			if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, enabled, nil, verify, nil); err == nil {
				t.Fatal("lost ACK marked effective")
			}
			p, err := store.Load(scope)
			if err != nil || !p.Pending || p.Enabled != enabled {
				t.Fatal("pending choice lost", p, err)
			}
			if f.goal.Status != codex.GoalPaused || f.goal.TokensUsed != 300 || f.paused != 1 {
				t.Fatal("copied native state reset or not paused")
			}
			f.injectError = nil
			// Retry has no create/fork/Send interface and uses persisted desired state.
			if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, !enabled, nil, verify, nil); err != nil {
				t.Fatal(err)
			}
			p, err = store.Load(scope)
			if err != nil || p.Pending || p.Enabled != enabled {
				t.Fatal("explicit retry replaced accepted choice", p, err)
			}
			if f.paused != 1 || f.resumes != 2 {
				t.Fatal("retry replayed uncertain goal setter or changed identity")
			}
			p.Enabled = !enabled
			if err := store.Save(p); err != nil {
				t.Fatal(err)
			}
			previous := f.resumes
			if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, enabled, nil, verify, nil); err != nil {
				t.Fatal(err)
			}
			p, _ = store.Load(scope)
			if p.Enabled == enabled || f.resumes != previous {
				t.Fatal("retained restart reapplied creation default")
			}
		})
	}
}
func TestGoalPolicyCreationRefusesChangedIdentityOrSettings(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "destination", Root: "id", Thread: "id"}
	store := userstate.GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
	f := &creationPolicyNative{policyNativeFixture: policyNativeFixture{settings: codex.ThreadSettings{Model: "retained", ModelProvider: "retained-provider"}}}
	calls := 0
	verify := func() error {
		calls++
		if calls == 3 {
			return errors.New("accepted identity replaced")
		}
		return nil
	}
	if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, false, nil, verify, nil); err == nil {
		t.Fatal("changed native route marked ready")
	}
	p, _ := store.Load(scope)
	if !p.Pending {
		t.Fatal("lost preparation pending fence")
	}
}

func TestGoalPolicyCreationDisabledFreshRootKeepsPendingAndSavedChoice(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "destination", Root: "accepted-id", Thread: "accepted-id"}
	store := userstate.GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
	f := &creationPolicyNative{policyNativeFixture: policyNativeFixture{goalError: codex.ErrGoalsDisabled, settings: codex.ThreadSettings{Model: "saved", ModelProvider: "saved-provider", ReasoningEffort: "high"}, injectError: errors.New("ACK lost")}}
	proofCalls := 0
	proof := func() error { proofCalls++; return nil }
	verify := func() error { return nil }
	if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, false, nil, verify, proof); err == nil {
		t.Fatal("lost ACK marked fresh disabled root effective")
	}
	p, err := store.Load(scope)
	if err != nil || !p.Pending || p.Enabled {
		t.Fatal("off choice lost on uncertain append", p, err)
	}
	f.injectError = nil
	if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, true, nil, verify, proof); err != nil {
		t.Fatal("same-root retry did not retain saved off choice", err)
	}
	p, err = store.Load(scope)
	if err != nil || p.Pending || p.Enabled || f.resumes != 2 || f.paused != 0 || proofCalls < 2 {
		t.Fatal("disabled preparation lost proof, settings or pending boundary", p, err, f)
	}
	wrapped := f.items[0].(map[string]any)
	text := wrapped["item"].(map[string]any)["content"].([]map[string]any)[0]["text"]
	if wrapped["retention"] != "alwaysInThread" || text != GoalPolicyInstructions(scope, false) {
		t.Fatal("disabled preparation did not retain exact off overlay", wrapped)
	}
}

func TestGoalPolicyCreationDisabledExceptionIsFreshOffOnly(t *testing.T) {
	for _, kind := range []string{"no-proof", "failed-proof", "changed-proof", "enabled", "pending-enabled", "unknown-rpc", "malformed", "unavailable", "disabled-text-only"} {
		t.Run(kind, func(t *testing.T) {
			scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "destination", Root: "id", Thread: "id"}
			store := userstate.GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
			f := &creationPolicyNative{policyNativeFixture: policyNativeFixture{goalError: codex.ErrGoalsDisabled, settings: codex.ThreadSettings{Model: "saved", ModelProvider: "saved-provider"}}}
			proofCalls := 0
			var proof func() error = func() error {
				proofCalls++
				if kind == "failed-proof" || kind == "changed-proof" && len(f.items) != 0 {
					return errors.New("original unstarted root proof changed")
				}
				return nil
			}
			if kind == "no-proof" {
				proof = nil
			}
			switch kind {
			case "unknown-rpc", "malformed", "unavailable":
				f.goalError = errors.New(kind)
			case "disabled-text-only":
				f.goalError = errors.New("goals feature is disabled")
			}
			if kind == "pending-enabled" {
				if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true, Pending: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := PrepareCreationGoalPolicy(context.Background(), f, store, scope, kind == "enabled", nil, func() error { return nil }, proof); err == nil {
				t.Fatal("unproved/unsupported goal state became effective")
			}
			p, err := store.Load(scope)
			if err != nil || !p.Pending || p.Enabled != (kind == "enabled" || kind == "pending-enabled") || f.paused != 0 {
				t.Fatal("refusal lost desired state or mutated native goal", p, err)
			}
			if kind != "changed-proof" && (f.resumes != 0 || len(f.items) != 0) {
				t.Fatal("refusal released native preparation", f)
			}
			if kind != "failed-proof" && kind != "changed-proof" && proofCalls != 0 {
				t.Fatal("proof used for enabled or non-disabled error", proofCalls)
			}
		})
	}
}

func TestGoalPolicyActivationDisabledRemainsStrict(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "session", Root: "original", Thread: "child"}
	for _, enabled := range []bool{false, true} {
		f := &policyNativeFixture{goalError: codex.ErrGoalsDisabled}
		if err := AppendGoalPolicy(context.Background(), f, scope, enabled); !errors.Is(err, codex.ErrGoalsDisabled) || len(f.items) != 0 || f.paused != 0 {
			t.Fatal("shared append treated disabled copied state as absent", enabled, err, f)
		}
	}
}

package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

func TestFallbackUsesExistingStopActionWithoutDispatch(t *testing.T) {
	for _, member := range []bool{false, true} {
		t.Run(map[bool]string{false: "lead", true: "member"}[member], func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			scope, identity, policy, _, id := prepareHTTPRetry(t, f, member)
			// A package upgrade refreshes runtime authority, but the manifest
			// still records the client that originally created the session.
			path := filepath.Join(f.wire.cwd, "portal.yml")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			manifest := strings.Replace(string(data), "client_version: "+f.s.config.CodexVersion, "client_version: 0.151.0", 1)
			if manifest == string(data) {
				t.Fatal("fixture is missing the current client version")
			}
			if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			tx, err := f.client.RetryStore().Lock(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			tx.State.Pending, tx.State.Handled, tx.State.Phase = nil, "", "idle"
			address := "lead"
			if member {
				address = "implementer0"
			}
			key := codexproviders.BindingKey{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: scope.Root, Member: address, OriginalThreadID: scope.Thread}
			selection := providerfallback.Selection{PolicyDigest: strings.Repeat("b", 64), RuleID: "cyber-blue", Target: providerfallback.Target{Provider: "openai", Model: "gpt-daybreak-blue-latest"}, ReasoningEffort: "xhigh", Continue: true}
			if err := tx.State.PrepareFallback(turnretry.FallbackPlan{Key: key, Selection: selection}, turnretry.Observation{Turn: "failed", Status: "failed", Code: "cyberPolicy"}, time.Now(), turnretry.Decision{Revision: policy.Revision, Capacity: true, Cybersecurity: true}); err != nil {
				t.Fatal(err)
			}
			tx.State.Fallback.Phase = "switching"
			guard := tx.State.FallbackGuard()
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			if err := (turnretry.SessionPolicy{Store: policyStore(f.client), Scope: identity}).Checkpoint(context.Background(), &tx.State, nil, time.Now(), true); err != nil {
				t.Fatal(err)
			}
			tx.Close()
			status := readHTTPActivity(t, f, id)
			if status.Activity == nil || status.Activity.Phase != "scheduled" || status.Activity.StopToken == "" || status.Activity.RetryNowToken != "" || !strings.Contains(status.Activity.Reason, "fallback") {
				t.Fatal("fallback activity/control unavailable", status)
			}
			f.wire.mu.Lock()
			starts, updates := f.wire.starts, f.wire.updates
			f.wire.mu.Unlock()
			stop := func() *httptest.ResponseRecorder {
				return retryRequest(f.s, context.Background(), "POST", retryActivityPath(id)+"/retry/stop", `{"token":"`+status.Activity.StopToken+`"}`)
			}
			current := f.s.config.CodexVersion
			f.s.config.CodexVersion = "0.153.0"
			if response := stop(); response.Code == 200 {
				t.Fatal("accepted runtime authority from a different selected client")
			}
			f.s.config.CodexVersion = current
			response := stop()
			if response.Code != 200 {
				t.Fatal(response.Code, response.Body.String())
			}
			// A failed host response can arrive after Stop has committed.
			if err := f.s.holdProviderFallback(context.Background(), f.client, scope, guard.TransitionID, "fallback_switch_recovery"); err != nil {
				t.Fatal(err)
			}
			if err := f.s.cancelProviderFallback(context.Background(), f.client, scope, guard.TransitionID, "disabled"); err != nil {
				t.Fatal(err)
			}
			state, err := f.client.RetryStore().Load(scope)
			if err != nil || !state.Cancelled || state.Phase != "cancelled" || state.Reason != "cancelled" ||
				state.FallbackGuard() != guard || state.Transitions != 1 || state.Pending != nil || state.ValidateFallbackSource(guard) == nil {
				t.Fatal("Stop lost transition or permitted source effects", err)
			}
			var stopped struct {
				Activity *struct {
					Outcome string `json:"outcome"`
				} `json:"activity"`
			}
			if json.Unmarshal(response.Body.Bytes(), &stopped) != nil || stopped.Activity == nil || stopped.Activity.Outcome != "stopped" {
				t.Fatal("Stop not visible", response.Body.String())
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != starts || f.wire.updates != updates {
				t.Fatal("Stop started or changed native work")
			}
		})
	}
}

func TestFallbackSourceNeverSettlesPastPendingSwitch(t *testing.T) {
	now := time.Now()
	state := turnretry.New(turnretry.Scope{})
	state.Enroll(turnretry.Observation{})
	state.Fallback = &turnretry.Fallback{Direction: "source"}
	state.Phase = "fallback"
	if retryCanSettle(state, now) {
		t.Fatal("scheduler settled pending source transition")
	}
	for _, reason := range []string{"fallback_target_unavailable", "fallback_policy_changed", "fallback_switch_waiting", "fallback_switch_recovery", "fallback_handoff", "fallback_continuation_held"} {
		state.Reason = reason
		if view := retryView(state, now); view.Reason == "" {
			t.Fatal("fallback hold hidden", reason)
		}
	}
}

func TestFallbackStopWhileProviderOwnsRuntime(t *testing.T) {
	for _, member := range []bool{false, true} {
		t.Run(map[bool]string{false: "lead", true: "member"}[member], func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			scope, identity, policy, _, id := prepareHTTPRetry(t, f, member)
			tx, err := f.client.RetryStore().Lock(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			tx.State.Pending, tx.State.Handled, tx.State.Phase = nil, "", "idle"
			address := "lead"
			if member {
				address = "implementer0"
			}
			key := codexproviders.BindingKey{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: scope.Root, Member: address, OriginalThreadID: scope.Thread}
			selection := providerfallback.Selection{PolicyDigest: strings.Repeat("b", 64), RuleID: "cyber-blue", Target: providerfallback.Target{Provider: "openai", Model: "gpt-daybreak-blue-latest"}, ReasoningEffort: "xhigh", Continue: true}
			if err := tx.State.PrepareFallback(turnretry.FallbackPlan{Key: key, Selection: selection}, turnretry.Observation{Turn: "failed", Status: "failed", Code: "cyberPolicy"}, time.Now(), turnretry.Decision{Revision: policy.Revision, Capacity: true, Cybersecurity: true}); err != nil {
				t.Fatal(err)
			}
			guard := tx.State.FallbackGuard()
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			if err := (turnretry.SessionPolicy{Store: policyStore(f.client), Scope: identity}).Checkpoint(context.Background(), &tx.State, nil, time.Now(), true); err != nil {
				t.Fatal(err)
			}
			tx.Close()
			catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "openai", Providers: []codexproviders.Provider{{ID: "openai", Label: "Subscription", Kind: "subscription"}}}
			data, _ := json.Marshal(catalog)
			catalogPath := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(catalogPath, data, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
			catalog, err = codexproviders.ReadCatalog(catalogPath)
			if err != nil {
				t.Fatal(err)
			}
			f.s.config.WorkspaceName = "test-workspace"
			rows := map[string]codexproviders.ConversationBinding{scope.Root: {Member: "lead", ThreadID: scope.Root, Provider: "openai"}}
			if member {
				rows[scope.Thread] = codexproviders.ConversationBinding{Member: address, ThreadID: scope.Thread, Provider: "openai"}
			}
			state := codexproviders.State{Schema: 4, Workspace: f.s.config.WorkspaceName, Root: scope.Workspace, Socket: scope.Socket, Active: "openai", BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{scope.Slug: {RootThreadID: scope.Root, Incarnation: key.Incarnation, Revision: 1, Conversations: rows}}, Workers: map[string]codexproviders.WorkerSelection{}}
			state.Operation = &codexproviders.Operation{ID: guard.TransitionID, Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "forking", Strategy: "fork-v2", Session: scope.Slug, Sessions: []string{scope.Slug}, Roots: map[string]string{scope.Slug: scope.Root}, Blockers: []string{}, Worker: &key, Automatic: &guard, Model: selection.Target.Model, ReasoningEffort: selection.ReasoningEffort, SourceModel: "gpt-6.1-sol", SourceReasoningEffort: "xhigh"}
			path, err := codexproviders.StatePath(f.s.config.UserStateRoot, f.s.config.WorkspaceName)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			data, err = json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			lock, err := session.LockRuntimeExclusiveContext(context.Background(), f.s.config.AuthorityDir, scope.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, handled, err := f.s.resolveProviderFallbackControl(ctx, conversation.ResolveRequest{ID: id, Operation: "retry/activity", Method: "GET"}, scope.Slug, map[bool]string{false: "", true: address}[member]); err != nil || !handled {
				t.Fatal("reserved source control admission", handled, err)
			}
			response := retryRequest(f.s, ctx, "GET", retryActivityPath(id)+"/retry/activity", "")
			if response.Code != 200 {
				t.Fatal("reserved source activity blocked", response.Code, response.Body.String())
			}
			if status := retryRequest(f.s, ctx, "GET", retryActivityPath(id)+"/retry", ""); status.Code != 200 {
				t.Fatal("reserved source retry status blocked", status.Code, status.Body.String())
			}
			var status struct {
				Activity *struct {
					StopToken string `json:"stopToken"`
				} `json:"activity"`
			}
			if json.Unmarshal(response.Body.Bytes(), &status) != nil || status.Activity == nil || status.Activity.StopToken == "" {
				t.Fatal(response.Body.String())
			}
			// No execution operation is granted by this control-only resolver.
			limited, handled, err := f.s.resolveProviderFallbackControl(ctx, conversation.ResolveRequest{ID: id, Operation: "retry/stop", Method: "POST", Mutation: true}, scope.Slug, map[bool]string{false: "", true: address}[member])
			if err != nil || !handled || limited.Capabilities.Send || limited.Capabilities.Queue || limited.Capabilities.Settings || limited.Client != f.s.config.Codex || limited.ThreadID != scope.Thread {
				t.Fatal("control scope widened", limited.Capabilities, err)
			}
			f.wire.mu.Lock()
			starts, updates := f.wire.starts, f.wire.updates
			f.wire.mu.Unlock()
			response = retryRequest(f.s, ctx, "POST", retryActivityPath(id)+"/retry/stop", `{"token":"`+status.Activity.StopToken+`"}`)
			if response.Code != 200 {
				t.Fatal("reserved source Stop blocked", response.Code, response.Body.String())
			}
			saved, err := f.client.RetryStore().Load(scope)
			if err != nil || !saved.Cancelled || saved.FallbackGuard() != guard || saved.Transitions != 1 {
				t.Fatal("reserved Stop changed identity", err)
			}
			if _, handled, _ := f.s.resolveProviderFallbackControl(ctx, conversation.ResolveRequest{ID: id, Operation: "message", Method: "POST", Mutation: true}, scope.Slug, address); handled {
				t.Fatal("control resolver handled execution")
			}
			if _, handled, _ := f.s.resolveProviderFallbackControl(ctx, conversation.ResolveRequest{ID: id, Operation: "retry/stop", Method: "POST", Mutation: true}, scope.Slug, "other-worker"); handled {
				t.Fatal("control resolver granted another worker")
			}
			changedGuard := guard
			changedGuard.ProofDigest = strings.Repeat("c", 64)
			state.Operation.Automatic = &changedGuard
			data, _ = json.Marshal(state)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if target, handled, err := f.s.resolveProviderFallbackControl(ctx, conversation.ResolveRequest{ID: id, Operation: "retry/stop", Method: "POST", Mutation: true}, scope.Slug, map[bool]string{false: "", true: address}[member]); !handled || err == nil || target.RetryActivity != nil {
				t.Fatal("changed guard granted cancellation", handled, err)
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != starts || f.wire.updates != updates {
				t.Fatal("reserved Stop performed execution")
			}
		})
	}
}

func TestPassivePortalRequestsPreserveFallback(t *testing.T) {
	for _, member := range []bool{false, true} {
		f := newPlanDeliveryFixture(t)
		scope, _, policy, _, id := prepareHTTPRetry(t, f, member)
		tx, err := f.client.RetryStore().Lock(context.Background(), scope)
		if err != nil {
			t.Fatal(err)
		}
		tx.State.Pending, tx.State.Handled, tx.State.Phase = nil, "", "idle"
		address := "lead"
		if member {
			address = "implementer0"
		}
		key := codexproviders.BindingKey{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: scope.Root, Member: address, OriginalThreadID: scope.Thread}
		selection := providerfallback.Selection{PolicyDigest: strings.Repeat("b", 64), RuleID: "fixture", Target: providerfallback.Target{Provider: "openai", Model: "gpt-daybreak-blue-latest"}, ReasoningEffort: "xhigh", Continue: true}
		if err := tx.State.PrepareFallback(turnretry.FallbackPlan{Key: key, Selection: selection}, turnretry.Observation{Turn: "failed", Status: "failed", Code: "cyberPolicy"}, time.Now(), turnretry.Decision{Revision: policy.Revision, Capacity: true, Cybersecurity: true}); err != nil {
			t.Fatal(err)
		}
		guard := tx.State.FallbackGuard()
		if err := tx.Save(); err != nil {
			t.Fatal(err)
		}
		tx.Close()
		for _, operation := range []string{"queue/reconcile", "message-ack"} {
			response := retryRequest(f.s, context.Background(), "POST", retryActivityPath(id)+"/"+operation, `{}`)
			if response.Code >= 500 {
				t.Fatal(operation, response.Code, response.Body.String())
			}
			saved, err := f.client.RetryStore().Load(scope)
			if err != nil || saved.Cancelled || saved.FallbackGuard() != guard {
				t.Fatal("passive request cancelled fallback", operation, err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		target, err := f.s.resolveConversation(ctx, conversation.ResolveRequest{ID: id, Operation: "message", Method: "POST", Mutation: true})
		cancel()
		if target.Release != nil {
			target.Release()
		}
		if err != context.DeadlineExceeded {
			t.Fatal("input did not wait for switch", err)
		}
		saved, err := f.client.RetryStore().Load(scope)
		if err != nil || saved.Cancelled || saved.FallbackGuard() != guard {
			t.Fatal("waiting input cancelled fallback", err)
		}
		// Waiting released every lock: the original Stop action can still finish.
		tx, err = f.client.RetryStore().Lock(context.Background(), scope)
		if err != nil {
			t.Fatal(err)
		}
		tx.State.Cancel("interrupted")
		if err := tx.Save(); err != nil {
			t.Fatal(err)
		}
		tx.Close()
		target, err = f.s.resolveConversation(context.Background(), conversation.ResolveRequest{ID: id, Operation: "message", Method: "POST", Mutation: true})
		if err != nil {
			t.Fatal("input stayed blocked after explicit stop", err)
		}
		target.Release()
	}
}

func TestPairedDaybreakEmptyPolicyStopsNewFallback(t *testing.T) {
	viewer := t.TempDir()
	writeDaybreakFixture(t, filepath.Join(viewer, "share/dev-workspace/provider-fallback.json"), `{"schema":1,"maxTransitionsPerChain":1,"rules":[]}`, 0444)
	planner := retryFallbackPlanner{server: &Server{config: Config{CodexDaybreakPolicyRoot: viewer}}}
	if plan, err := planner.PlanFallback(t.Context(), turnretry.Scope{}, &turnretry.State{}, turnretry.Observation{}); err != nil || plan != nil {
		t.Fatalf("viewer withdrawal left a new plan: %v %v", plan, err)
	}
}

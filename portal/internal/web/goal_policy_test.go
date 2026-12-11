package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type policyCheckpointClient struct {
	*planDeliveryClient
	calls      int
	checkpoint func() error
}

type goalPolicyPanelClient struct{ *goalControllerFixture }

func (*goalPolicyPanelClient) ReconcileCurrentLeadGoalPolicy(context.Context, codexproviders.ResolvedBinding, string, codex.ThreadPolicy) error {
	return nil
}

func TestGoalPolicyUnmarkedPanelUsesDeclaredCapability(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	f.s.config.Codex = &goalPolicyPanelClient{&goalControllerFixture{planDeliveryClient: f.client}}
	f.s.config.PackageRoot = t.TempDir()
	contract := filepath.Join(f.s.config.PackageRoot, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(contract), 0700); err != nil {
		t.Fatal(err)
	}
	for _, supported := range []bool{false, true} {
		data := `{"workspaceReportingPolicy":4}`
		if supported {
			data = `{"workspaceReportingPolicy":4,"codexAutomaticGoals":1}`
		}
		if err := os.WriteFile(contract, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		w := retryRequest(f.s, context.Background(), "GET", "/example/", "")
		if w.Code != 200 || strings.Contains(w.Body.String(), `id="goal-policy"`) != supported {
			t.Fatal("unmarked setting capability was not presented", supported, w.Code)
		}
	}
}

func (f *policyCheckpointClient) ReconcileCurrentLeadGoalPolicy(context.Context, codexproviders.ResolvedBinding, string, codex.ThreadPolicy) error {
	f.calls++
	return f.checkpoint()
}
func TestGoalPolicyPendingCheckpointRequiresExplicitSameChoiceAndPositiveACK(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	installGoalBinding(t, f)
	scope, err := workspacecodex.GoalPolicyScope(f.s.config.Workspace, "example", "thread-1", "thread-1", f.s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: f.s.config.UserStateRoot, Workspace: f.s.config.Workspace}
	if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	client := &policyCheckpointClient{planDeliveryClient: f.client}
	f.s.config.Codex = client
	client.checkpoint = func() error {
		p, err := store.Load(scope)
		if err != nil || !p.Pending || p.Enabled {
			t.Fatal("desired off not checkpointed before native injection", p, err)
		}
		return errors.New("native append ACK lost")
	}
	current := codexproviders.ResolvedBinding{ThreadID: scope.Thread, Key: codexproviders.BindingKey{Slug: scope.Slug, RootThreadID: scope.Root}}
	yes, no := true, false
	change := &goalPolicyRequest{Enabled: &no, ExpectedEnabled: &yes, ExpectedPending: &no}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); err == nil {
		t.Fatal("unknown append called effective")
	}
	p, _ := store.Load(scope)
	if !p.Pending || p.Enabled {
		t.Fatal("pending lost", p)
	}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); !errors.Is(err, errGoalPolicyChanged) {
		t.Fatal("stale expectation accepted", err)
	}
	different := &goalPolicyRequest{Enabled: &yes, ExpectedEnabled: &no, ExpectedPending: &yes}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, different); !errors.Is(err, errGoalPolicyChanged) {
		t.Fatal("pending changed choice instead of explicit retry", err)
	}
	if client.calls != 1 {
		t.Fatal("conflict replayed native injection")
	}
	client.checkpoint = func() error { return nil }
	retry := &goalPolicyRequest{Enabled: &no, ExpectedEnabled: &no, ExpectedPending: &yes}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, retry); err != nil {
		t.Fatal(err)
	}
	p, _ = store.Load(scope)
	if p.Pending || p.Enabled || client.calls != 2 {
		t.Fatal("positive explicit retry did not settle", p, client.calls)
	}
}
func TestGoalPolicyChangedDesiredStateNeverClearsPending(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	installGoalBinding(t, f)
	scope, err := workspacecodex.GoalPolicyScope(f.s.config.Workspace, "example", "thread-1", "thread-1", f.s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: f.s.config.UserStateRoot, Workspace: f.s.config.Workspace}
	if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	client := &policyCheckpointClient{planDeliveryClient: f.client, checkpoint: func() error {
		return store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true, Pending: true})
	}}
	f.s.config.Codex = client
	yes, no := true, false
	current := codexproviders.ResolvedBinding{ThreadID: scope.Thread, Key: codexproviders.BindingKey{Slug: scope.Slug, RootThreadID: scope.Root}}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, &goalPolicyRequest{Enabled: &no, ExpectedEnabled: &yes, ExpectedPending: &no}); err == nil {
		t.Fatal("changed desired state called effective")
	}
	p, _ := store.Load(scope)
	if !p.Pending || !p.Enabled {
		t.Fatal("changed private state overwritten", p)
	}
}

func TestGoalPolicyExplicitRefreshKeepsChoiceAndRequiresACK(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			installGoalBinding(t, f)
			scope, err := workspacecodex.GoalPolicyScope(f.s.config.Workspace, "example", "thread-1", "thread-1", f.s.config.UserStateRoot)
			if err != nil {
				t.Fatal(err)
			}
			store := userstate.GoalPolicyStore{Root: f.s.config.UserStateRoot, Workspace: f.s.config.Workspace}
			if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: enabled}); err != nil {
				t.Fatal(err)
			}
			// Use the normal immutable launch contract for an opted-in refresh.
			pkg := t.TempDir()
			f.s.config.HostProfile = filepath.Join(f.s.config.UserStateRoot, "refresh-profile")
			if err := os.Symlink(pkg, f.s.config.HostProfile); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(pkg, "share/workspace-portal/runtime-contract.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4,"codexAutomaticGoals":1}`), 0600); err != nil {
				t.Fatal(err)
			}
			plan, err := (agentteams.RegistrationPlan{}).WithWorkspaceReporting(pkg, f.s.config.UserStateRoot, f.s.config.Workspace, f.s.config.HostProfile)
			if err != nil {
				t.Fatal(err)
			}
			marker := map[string]any{"schema": 1, "workspace": map[string]any{"name": f.s.config.WorkspaceName, "root": f.s.config.Workspace},
				"launch": map[string]any{"package_root": pkg, "codex_path": "/native", "policy": 1, "digest": strings.Repeat("a", 64), "argv": plan.Argv, "storage": map[string]any{"home": "/home", "sqlite": "/sqlite", "logs": "/logs"}, "required_native_child_threads": 0}}
			data, _ := json.Marshal(marker)
			f.s.config.RegistrationMarker = filepath.Join(pkg, "registration.json")
			if err := os.WriteFile(f.s.config.RegistrationMarker, data, 0600); err != nil {
				t.Fatal(err)
			}
			client := &policyCheckpointClient{planDeliveryClient: f.client}
			f.s.config.Codex = client
			no := false
			change := &goalPolicyRequest{Enabled: &enabled, ExpectedEnabled: &enabled, ExpectedPending: &no}
			current := codexproviders.ResolvedBinding{ThreadID: scope.Thread, Key: codexproviders.BindingKey{Slug: scope.Slug, RootThreadID: scope.Root}}
			if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); err != nil || client.calls != 0 {
				t.Fatal("ordinary same-choice save lost its no-op", err, client.calls)
			}
			change.Refresh = true
			client.checkpoint = func() error {
				p, err := store.Load(scope)
				if err != nil || !p.Pending || p.Enabled != enabled {
					t.Fatal("refresh changed preference or skipped checkpoint", p, err)
				}
				return errors.New("overlay acknowledgement lost")
			}
			if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); err == nil || client.calls != 1 {
				t.Fatal("unknown refresh marked effective", err)
			}
			p, _ := store.Load(scope)
			if !p.Pending || p.Enabled != enabled {
				t.Fatal("refresh lost saved choice", p)
			}
			if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); !errors.Is(err, errGoalPolicyChanged) {
				t.Fatal("stale refresh replayed", err)
			}
			yes := true
			change.ExpectedPending = &yes
			client.checkpoint = func() error { return nil }
			if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); err != nil {
				t.Fatal(err)
			}
			p, _ = store.Load(scope)
			if p.Pending || p.Enabled != enabled || client.calls != 2 {
				t.Fatal("acknowledged refresh did not settle", p, client.calls)
			}
			different := !enabled
			change.Enabled, change.ExpectedPending = &different, &no
			if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); !errors.Is(err, errGoalPolicyChanged) || client.calls != 2 {
				t.Fatal("refresh toggled authorization", err)
			}
		})
	}
}

func TestGoalPolicyRefreshAbsentPreferenceRemainsDefaultOff(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	installGoalBinding(t, f)
	scope, err := workspacecodex.GoalPolicyScope(f.s.config.Workspace, "example", "thread-1", "thread-1", f.s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	client := &policyCheckpointClient{planDeliveryClient: f.client, checkpoint: func() error { return nil }}
	f.s.config.Codex = client
	no := false
	change := &goalPolicyRequest{Enabled: &no, ExpectedEnabled: &no, ExpectedPending: &no}
	current := codexproviders.ResolvedBinding{ThreadID: scope.Thread, Key: codexproviders.BindingKey{Slug: scope.Slug, RootThreadID: scope.Root}}
	if err := f.s.applyGoalPolicyChange(context.Background(), current, codex.ThreadPolicy{}, change); err != nil || client.calls != 0 {
		t.Fatal(err, client.calls)
	}
	p, err := (userstate.GoalPolicyStore{Root: f.s.config.UserStateRoot, Workspace: f.s.config.Workspace}).Load(scope)
	if err != nil || p.Schema != 0 || p.Enabled || p.Pending {
		t.Fatal("default-off read wrote a preference", p, err)
	}
}

type heldPolicyRefreshClient struct {
	*currentInstructionRecordingCodex
	goalCalls      int
	expectedThread string
}

func (f *heldPolicyRefreshClient) ReconcileCurrentLeadGoalPolicy(_ context.Context, current codexproviders.ResolvedBinding, _ string, _ codex.ThreadPolicy) error {
	expected := f.expectedThread
	if expected == "" {
		expected = "root-child"
	}
	if current.ThreadID != expected || current.Key.Member != "lead" {
		return errors.New("wrong retained goal policy lead")
	}
	f.goalCalls++
	return nil
}
func TestGoalPolicyPendingRetryPreservesExistingStopExecutionHold(t *testing.T) {
	for _, unmarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("unmarked-%t", unmarked), func(t *testing.T) { testGoalPolicyHeldRetry(t, unmarked) })
	}
}
func testGoalPolicyHeldRetry(t *testing.T, unmarked bool) {
	s, _, _, statePath := lifecycleBoundCaptureFixture(t)
	if err := os.WriteFile(filepath.Join(s.config.PackageRoot, "share/workspace-portal/runtime-contract.json"), []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	base := s.config.Codex.(*boundRecoveryTestCodex)
	scopes := map[string]turnretry.Scope{}
	for _, id := range []string{"thread-1", "root-child", "member-origin", "member-child"} {
		scopes[id] = turnretry.Scope{Workspace: s.config.Workspace, Slug: "example", Root: "thread-1", Thread: id, Socket: s.config.CodexSocket}
	}
	client := &heldPolicyRefreshClient{currentInstructionRecordingCodex: &currentInstructionRecordingCodex{cpuFixtureNative: &cpuFixtureNative{Client: base.boundMemberCodex.Client, scopes: scopes}}}
	target := "root-child"
	if unmarked {
		target = "thread-1"
		client.expectedThread = target
		s.config.VerifyThread = func(_ context.Context, thread, cwd string) error {
			if thread != target || cwd != filepath.Join(s.config.Workspace, "work", "example") {
				return errors.New("not the unmarked current target")
			}
			return nil
		}
		manifest := fmt.Sprintf("schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: thread-1\n  socket_path: %s\n  client_version: 0.174.0\ncreation:\n  state: ready\n", s.config.CodexSocket)
		if err := os.WriteFile(filepath.Join(s.config.Workspace, "work/example/portal.yml"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		authority.Schema = 1
		authority.CodexActiveThreadID = ""
		authority.CodexBindingRevision = 0
		data, _ := json.Marshal(authority)
		if err := os.WriteFile(filepath.Join(s.config.AuthorityDir, "example.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		line := strings.Join([]string{authority.TmuxSessionID, "example", "1", "example", s.config.Workspace, "example", authority.TmuxSocket, "thread-1", s.config.CodexSocket, authority.CodexClientVersion, "%1", authority.TmuxIdentity}, "\t")
		tmux := filepath.Join(t.TempDir(), "tmux")
		if err := os.WriteFile(tmux, []byte("#!/bin/sh\nprintf '%s\\n' '"+line+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		s.config.Tmux = tmux
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
	}
	s.config.Codex = client
	s.config.RecoverSessions = true
	recovery := s.recoveryStore()
	if err := recovery.Update(context.Background(), "example", func(r *session.Recovery) error { r.ActiveThreads = []string{}; return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := recovery.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	if !s.recoveryHeld("example", target) {
		t.Fatal("fixture did not retain Stop execution hold")
	}
	scope, err := workspacecodex.GoalPolicyScope(s.config.Workspace, "example", "thread-1", target, s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: false, Pending: true}); err != nil {
		t.Fatal(err)
	}
	// Ordinary instruction/activation paths remain held. Only explicit policy
	// retry uses the exact idle refresh purpose and cannot grant Send rights.
	if err := s.reconcileCurrentLeadInstructions(context.Background(), "example", "thread-1", func() {}); err == nil {
		t.Fatal("ordinary recovery-held instruction refresh admitted")
	}
	no, yes := false, true
	completed := false
	if err := s.reconcileCurrentLeadInstructions(context.Background(), "example", "thread-1", func() { completed = true }, &goalPolicyRequest{Enabled: &no, ExpectedEnabled: &no, ExpectedPending: &yes, Refresh: true}); err != nil {
		t.Fatal(err)
	}
	after, err := recovery.Load("example")
	if err != nil || !reflect.DeepEqual(before, after) || !s.recoveryHeld("example", target) {
		t.Fatal("policy retry published execution permission", before, after, err)
	}
	p, err := store.Load(scope)
	if err != nil || p.Pending || p.Enabled || !completed || client.goalCalls != 1 || client.calls != 0 {
		t.Fatal("explicit policy checkpoint did not settle independently", p, err, client.goalCalls, client.calls)
	}
}

func TestGoalPolicyRefreshRejectsInvalidHTTPShape(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	for _, key := range []string{"refresh", "Refresh"} {
		for _, value := range []string{`null`, `"true"`, `1`, `{}`, `[]`} {
			body := `{"enabled":true,"expectedEnabled":true,"expectedPending":false,"` + key + `":` + value + `}`
			response := retryRequest(f.s, context.Background(), "POST", "/api/sessions/example/goal-policy", body)
			if response.Code != 400 {
				t.Fatalf("invalid %s %s: %d %s", key, value, response.Code, response.Body.String())
			}
		}
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

// The child executes the real selected-executable and authority/lock checks.
// Only the external native endpoint is modeled; all state is disposable.
func TestGoalMCPProductionAdmissionChild(t *testing.T) {
	if os.Getenv("P2_GOAL_MCP_CHILD") != "1" {
		return
	}
	b := teamMCPBinding{workspace: os.Getenv("P2_GOAL_WORKSPACE"), stateRoot: os.Getenv("P2_GOAL_STATE"), hostProfile: os.Getenv("P2_GOAL_PROFILE")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status := codex.GoalActive
	proposal := os.Getenv("P2_GOAL_PROPOSAL") == "1"
	if proposal {
		status = codex.GoalComplete
	}
	result, err := b.maintainGoalForCaller(ctx, os.Getenv("P2_GOAL_CALLER"), workspacecodex.GoalReconciliation{Action: "revise", ExpectedObjective: "Original", ExpectedCreatedAt: 10, ExpectedStatus: status, Objective: "Amended authorized objective"})
	goal := result.Goal
	expected := os.Getenv("P2_GOAL_SUCCESS") == "1"
	if (err == nil) != expected {
		t.Fatalf("success=%t goal=%+v error=%v", expected, goal, err)
	}
	if expected {
		wantObjective, wantOutcome := "Amended authorized objective", "applied"
		if proposal {
			wantObjective, wantOutcome = "Original", "successor_proposal"
		}
		if result.Outcome != wantOutcome || result.ReconciledObjective != "Amended authorized objective" || goal.Objective != wantObjective || goal.Status != status || goal.TokensUsed != 300 || goal.TimeUsedSeconds != 20 || goal.CreatedAt != 10 || goal.UpdatedAt != 11 || goal.TokenBudget == nil || *goal.TokenBudget != 800 {
			t.Fatal("production callback lost native accounting or proposal distinction", result)
		}
	}
}
func TestGoalMCPProductionExactLeadPolicyAndRuntimeLock(t *testing.T) {
	for _, unmarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("unmarked-%t", unmarked), func(t *testing.T) { testGoalMCPProductionAdmission(t, unmarked) })
	}
}
func testGoalMCPProductionAdmission(t *testing.T, unmarked bool) {
	b, _, _ := teamMCPFixture(t)
	var mu sync.Mutex
	budget := int64(800)
	goal := codex.Goal{ThreadID: "current-lead", Objective: "Original", Status: codex.GoalActive, TokenBudget: &budget, TokensUsed: 300, TimeUsedSeconds: 20, CreatedAt: 10, UpdatedAt: 11}
	sets := 0
	authorityDir := ""
	socket := threadCommandAppServer(t, func(conn *websocket.Conn) error {
		if err := threadCommandHandshake(conn); err != nil {
			return err
		}
		for {
			req, err := threadCommandReadObject(conn)
			if err != nil {
				return nil
			}
			if req["id"] == nil {
				continue
			}
			params, _ := req["params"].(map[string]any)
			result := map[string]any{}
			switch req["method"] {
			case "thread/read":
				if params["threadId"] != "current-lead" {
					return fmt.Errorf("foreign native target read: %v", params)
				}
				result["thread"] = map[string]any{"id": "current-lead", "cwd": b.workDir, "source": "vscode", "status": map[string]any{"type": "active"}}
			case "thread/turns/list":
				result["data"] = []any{map[string]any{"id": "active-turn", "status": "inProgress"}}
			case "thread/goal/get", "thread/goal/set":
				lock, err := session.LockRuntimeShared(authorityDir, b.slug)
				if err == nil {
					lock.Close()
					return fmt.Errorf("callback native goal operation escaped runtime EX")
				}
				mu.Lock()
				if req["method"] == "thread/goal/set" {
					if len(params) != 3 || params["threadId"] != "current-lead" || params["origin"] != "automatic" || params["objective"] != "Amended authorized objective" {
						mu.Unlock()
						return fmt.Errorf("callback broadened native mutation: %v", params)
					}
					sets++
					goal.Objective = params["objective"].(string)
				}
				result["goal"] = goal
				mu.Unlock()
			default:
				return fmt.Errorf("callback performed unexpected native operation: %v", req["method"])
			}
			if err := threadCommandWriteObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
				return nil
			}
		}
	})
	authorityDir = filepath.Join(filepath.Dir(socket), "authority")
	registered := filepath.Base(filepath.Dir(socket))
	rootThread := "lead-thread"
	if unmarked {
		rootThread = "current-lead"
	}
	manifest := fmt.Sprintf("schema: 6\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: lead-thread\n  socket_path: %s\n  client_version: 0.174.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", b.slug, socket)
	if unmarked {
		manifest = fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.174.0\n", b.slug, rootThread, socket)
	}
	if err := os.WriteFile(filepath.Join(b.workDir, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	inc := strings.Repeat("a", 64)
	state := codexproviders.State{Schema: 3, Workspace: registered, Root: b.workspace, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{b.slug: {RootThreadID: "lead-thread", Incarnation: inc, Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{"lead-thread": {Member: "lead", ThreadID: "current-lead", Provider: "openai", OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}}}}}
	authority := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: b.slug, Workspace: b.workspace, TmuxSocket: "/run/fixture.sock", TmuxSessionID: "$1", TmuxIdentity: inc, CodexThreadID: "lead-thread", CodexActiveThreadID: "current-lead", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.174.0"}
	if unmarked {
		authority.Schema = 1
		authority.CodexThreadID = rootThread
		authority.CodexActiveThreadID = ""
		authority.CodexBindingRevision = 0
	}
	statePath, err := codexproviders.StatePath(b.stateRoot, registered)
	if err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]any{statePath: state, filepath.Join(authorityDir, b.slug+".json"): authority} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(value)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if unmarked {
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
	}
	recovery := session.RecoveryStore{Root: b.stateRoot, Workspace: b.workspace}
	if err := recovery.Set(context.Background(), b.slug, rootThread, socket, true, false); err != nil {
		t.Fatal(err)
	}
	active := func(enabled bool) {
		t.Helper()
		if err := recovery.Update(context.Background(), b.slug, func(r *session.Recovery) error {
			r.ActiveThreads = []string{}
			if enabled {
				r.ActiveThreads = []string{"current-lead"}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	active(true)
	scope, err := workspacecodex.GoalPolicyScope(b.workspace, b.slug, rootThread, "current-lead", b.stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	policyStore := userstate.GoalPolicyStore{Root: b.stateRoot, Workspace: b.workspace}
	child := selectedMCPExecutable(t, b)
	for _, tc := range []struct {
		name, caller                                                string
		enabled, pending, held, paused, success, creating, complete bool
	}{
		{name: "enabled", caller: "current-lead", enabled: true, success: true},
		{name: "complete-proposal", caller: "current-lead", enabled: true, complete: true, success: true},
		{name: "disabled", caller: "current-lead"},
		{name: "pending", caller: "current-lead", enabled: true, pending: true},
		{name: "member", caller: "member-thread", enabled: true},
		{name: "replaced", caller: "lead-thread", enabled: true},
		{name: "held", caller: "current-lead", enabled: true, held: true},
		{name: "paused", caller: "current-lead", enabled: true, paused: true},
		{name: "creating", caller: "current-lead", enabled: true, creating: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority.State = "ready"
			if tc.creating {
				authority.State = "creating"
			}
			data, _ := json.Marshal(authority)
			if err := os.WriteFile(filepath.Join(authorityDir, b.slug+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := policyStore.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: tc.enabled, Pending: tc.pending}); err != nil {
				t.Fatal(err)
			}
			active(!tc.held)
			mu.Lock()
			before := sets
			goal.Objective = "Original"
			goal.Status = codex.GoalActive
			if tc.complete {
				goal.Status = codex.GoalComplete
			}
			if tc.paused {
				goal.Status = codex.GoalPaused
			}
			mu.Unlock()
			command := exec.Command(child, "-test.run=^TestGoalMCPProductionAdmissionChild$", "-test.count=1")
			command.Env = append(os.Environ(), "P2_GOAL_MCP_CHILD=1", "P2_GOAL_WORKSPACE="+b.workspace, "P2_GOAL_STATE="+b.stateRoot, "P2_GOAL_PROFILE="+b.hostProfile, "P2_GOAL_CALLER="+tc.caller)
			if tc.success {
				command.Env = append(command.Env, "P2_GOAL_SUCCESS=1")
			}
			if tc.complete {
				command.Env = append(command.Env, "P2_GOAL_PROPOSAL=1")
			}
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("production callback child: %v\n%s", err, output)
			}
			mu.Lock()
			defer mu.Unlock()
			want := before
			if tc.success && !tc.complete {
				want++
			}
			if sets != want {
				t.Fatal("unauthorized native setter or missing amendment", sets, want)
			}
		})
	}
}

func selectedMCPExecutable(t *testing.T, b teamMCPBinding) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selected, err := filepath.EvalSymlinks(b.hostProfile)
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(selected, "bin", "workspace-portal")
	if err := os.Link(executable, child); err != nil {
		data, readErr := os.ReadFile(executable)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err := os.WriteFile(child, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(b.stateRoot, "transition.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	return child
}

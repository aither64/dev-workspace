package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

func TestGoalCreationActualBootstrapUsesAcceptedIDAndPreservesSavedProvider(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit-%t", explicit), func(t *testing.T) { testGoalCreationOrdinaryBootstrap(t, explicit, "") })
	}
}

func TestGoalCreationActualDisabledFreshRoot(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit-%t", explicit), func(t *testing.T) { testGoalCreationOrdinaryBootstrap(t, explicit, "disabled") })
	}
}

func TestGoalCreationUnstartedPersistedRootAfterRestart(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit-provider-%t", explicit), func(t *testing.T) {
			testGoalCreationOrdinaryBootstrap(t, explicit, "cold-restart")
		})
	}
}

func TestGoalCreationColdSettingsRefusesUnprovedOrChangedRoot(t *testing.T) {
	for _, fault := range []string{"cold-attempted", "cold-forked", "cold-provider", "cold-turn", "cold-partial-settings", "cold-missing-model", "cold-missing-settings"} {
		t.Run(fault, func(t *testing.T) { testGoalCreationOrdinaryBootstrap(t, true, fault) })
	}
}

func TestGoalCreationActualDisabledRefusesUnprovedRoot(t *testing.T) {
	for _, fault := range []string{"missing-marker", "attempted", "forked-manifest", "preserved", "forked-native", "wrong-native-id", "wrong-native-cwd", "changed-id", "changed-socket", "changed-proof", "journal-fork", "journal-archive", "journal-removal", "journal-revive", "unknown-rpc", "malformed"} {
		t.Run(fault, func(t *testing.T) { testGoalCreationOrdinaryBootstrap(t, false, fault) })
	}
}

func testGoalCreationOrdinaryBootstrap(t *testing.T, explicit bool, fault string) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	stateRoot := filepath.Join(root, "state")
	cwd := filepath.Join(workspace, "work", "destination")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	cold := strings.HasPrefix(fault, "cold-")
	rollout := filepath.Join(root, "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	budget := int64(800)
	goal := codex.Goal{ThreadID: "accepted-id", Objective: "Copied objective", Status: codex.GoalActive, TokenBudget: &budget, TokensUsed: 300, CreatedAt: 10, UpdatedAt: 11}
	disabled := fault != ""
	if disabled {
		goal = codex.Goal{} // A proved new root has no copied/stored native goal.
	}
	var manifest, socket string
	pauses, resumes, injections := 0, 0, 0
	loseACK := fault != "changed-proof"
	socket = threadCommandAppServer(t, func(conn *websocket.Conn) error {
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
			if params["threadId"] != "accepted-id" {
				return fmt.Errorf("bootstrap selected another native identity: %v", req)
			}
			mu.Lock()
			result := map[string]any{}
			reply := map[string]any{"id": req["id"], "result": result}
			switch req["method"] {
			case "thread/read":
				metadata := map[string]any{"id": "accepted-id", "cwd": cwd, "source": "vscode", "path": rollout, "model": "retained-model", "modelProvider": "retained-provider", "reasoningEffort": "xhigh", "ephemeral": false, "status": map[string]any{"type": "idle"}}
				// A persisted, never-started thread loses loaded settings on daemon
				// restart. A successful resume must restore the frozen choices.
				if cold && resumes == 0 {
					metadata["model"], metadata["reasoningEffort"] = nil, nil
					metadata["status"] = map[string]any{"type": "notLoaded"}
					switch fault {
					case "cold-forked":
						metadata["forkedFromId"] = "copied-source"
					case "cold-provider":
						metadata["modelProvider"] = "foreign-provider"
					case "cold-partial-settings":
						metadata["reasoningEffort"] = "xhigh"
					case "cold-missing-model":
						delete(metadata, "model")
					}
				}
				switch fault {
				case "forked-native":
					metadata["forkedFromId"] = "copied-source"
				case "wrong-native-id":
					metadata["id"] = "foreign"
				case "wrong-native-cwd":
					metadata["cwd"] = root
				}
				result["thread"] = metadata
			case "thread/turns/list", "thread/items/list", "thread/queue/list":
				result["data"] = []any{}
				if fault == "cold-turn" && req["method"] == "thread/turns/list" {
					result["data"] = []any{map[string]any{"id": "previous-turn", "status": "completed"}}
				}
			case "thread/goal/get":
				result["goal"] = goal
				if disabled {
					reply = map[string]any{"id": req["id"], "error": map[string]any{"code": -32600, "message": "goals feature is disabled"}}
				}
				if fault == "unknown-rpc" {
					reply = map[string]any{"id": req["id"], "error": map[string]any{"code": -32601, "message": "method unavailable"}}
				} else if fault == "malformed" {
					result["goal"] = map[string]any{}
					reply = map[string]any{"id": req["id"], "result": result}
				}
				if fault == "changed-id" || fault == "changed-socket" {
					changed := strings.Replace(manifest, "thread_id: accepted-id", "thread_id: foreign", 1)
					if fault == "changed-socket" {
						changed = strings.Replace(manifest, "socket_path: "+socket, "socket_path: "+socket+".changed", 1)
					}
					if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(changed), 0600); err != nil {
						mu.Unlock()
						return err
					}
				}
			case "thread/goal/set":
				if disabled || len(params) != 3 || params["status"] != "paused" || params["origin"] != "user" {
					mu.Unlock()
					return fmt.Errorf("bootstrap changed copied objective/accounting: %v", params)
				}
				pauses++
				goal.Status = codex.GoalPaused
				result["goal"] = goal
			case "thread/resume":
				if goal.Status == codex.GoalActive || params["model"] != "retained-model" || params["modelProvider"] != "retained-provider" {
					mu.Unlock()
					return fmt.Errorf("bootstrap resumed active goal or changed saved settings: %v", params)
				}
				if cold && params["config"].(map[string]any)["model_reasoning_effort"] != "xhigh" {
					mu.Unlock()
					return fmt.Errorf("cold retry replaced accepted effort: %v", params)
				}
				for _, field := range []string{"developerInstructions", "approvalPolicy", "sandbox"} {
					if _, present := params[field]; present {
						mu.Unlock()
						return fmt.Errorf("bootstrap replaced unrelated policy %s", field)
					}
				}
				resumes++
				result["modelProvider"] = "retained-provider"
				result["thread"] = map[string]any{"id": "accepted-id", "cwd": cwd}
			case "thread/inject_items":
				injections++
				if disabled {
					items, _ := params["items"].([]any)
					scope := userstate.GoalPolicyScope{Workspace: workspace, Slug: "destination", Root: "accepted-id", Thread: "accepted-id"}
					want := map[string]any{"item": map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": workspacecodex.GoalPolicyInstructions(scope, false)}}}, "retention": "alwaysInThread"}
					encoded, _ := json.Marshal(items)
					expected, _ := json.Marshal([]any{want})
					if string(encoded) != string(expected) {
						mu.Unlock()
						return fmt.Errorf("disabled root did not retain exact off overlay: %s", encoded)
					}
				}
				if fault == "changed-proof" {
					if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(strings.Replace(manifest, "initial_goal_attempted: false", "initial_goal_attempted: true", 1)), 0600); err != nil {
						mu.Unlock()
						return err
					}
				}
				if loseACK {
					reply = map[string]any{"id": req["id"], "error": map[string]any{"code": -32000, "message": "fixture checkpoint ACK lost"}}
				}
			default:
				mu.Unlock()
				return fmt.Errorf("bootstrap started unexpected work: %v", req["method"])
			}
			mu.Unlock()
			if err := threadCommandWriteObject(conn, reply); err != nil {
				return nil
			}
		}
	})
	manifest = fmt.Sprintf("schema: 2\nslug: destination\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: accepted-id\n  socket_path: %s\n  client_version: 0.174.0\ncreation:\n  state: creating\n  goal_sha256: %s\n  initial_goal_sent: false\n  initial_goal_attempted: false\n", socket, strings.Repeat("a", 64))
	switch fault {
	case "missing-marker":
		manifest = strings.Replace(strings.Replace(manifest, "schema: 2", "schema: 1", 1), "  initial_goal_attempted: false\n", "", 1)
	case "attempted", "cold-attempted":
		manifest = strings.Replace(manifest, "initial_goal_attempted: false", "initial_goal_attempted: true", 1)
	case "forked-manifest":
		manifest += "forked_from: source\n"
	case "preserved":
		manifest += "  tracking_origin: retained\n  tracking_plan_sha256: " + strings.Repeat("b", 64) + "\n  tracking_state_sha256: " + strings.Repeat("c", 64) + "\n"
	}
	if strings.HasPrefix(fault, "journal-") {
		journalRoot := filepath.Join(workspace, "worktrees", ".locks")
		if err := os.MkdirAll(journalRoot, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(journalRoot, "destination."+strings.TrimPrefix(fault, "journal-")+".json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "state.md"), []byte("---\nlifecycle: active\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "plan.md"), []byte("Disposable accepted-ID policy preparation fixture.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Find(workspace, "destination"); err != nil {
		t.Fatal("fixture tracking", err)
	}
	catalog := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	name := filepath.Base(filepath.Dir(socket))
	binding := codexproviders.State{Schema: 2, Workspace: name, Root: workspace, Socket: socket, Active: "openai", Sessions: map[string]codexproviders.Selection{"destination": {RootThreadID: "accepted-id", CreationID: strings.Repeat("a", 64), Provider: "openai"}}}
	bindingPath, err := codexproviders.StatePath(stateRoot, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bindingPath), 0700); err != nil {
		t.Fatal(err)
	}
	bindingData, _ := json.Marshal(binding)
	if err := os.WriteFile(bindingPath, bindingData, 0600); explicit && err != nil {
		t.Fatal(err)
	}
	if !explicit {
		if err := os.Remove(bindingPath); err != nil {
			t.Fatal(err)
		}
	}
	authorityDir := filepath.Join(filepath.Dir(socket), "authority")
	if err := os.MkdirAll(authorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(authorityDir, "destination.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_SESSION_LIFECYCLE_OPERATION", "creation-goal-policy")
	t.Setenv("DEV_SESSION_LIFECYCLE_LOCK_FD", fmt.Sprint(file.Fd()))
	t.Setenv("DEV_SESSION_LIFECYCLE_LOCK_PATH", path)
	parent, err := inheritedForkParentLock(workspace, authorityDir, "destination", "creation-goal-policy")
	if err != nil {
		t.Fatal(err)
	}
	parent.Close()
	if _, err := inheritedForkParentLock(workspace, authorityDir, "destination"); err == nil {
		t.Fatal("preparation descriptor adopted as fork owner")
	}
	runtime := threadRuntime{Workspace: workspace, Slug: "destination", WorkDir: cwd, CodexSocket: socket, AuthorityDir: authorityDir}
	client := newTransitionClient(socket, workspace, stateRoot)
	defer client.Close()
	// An installed workspace has already migrated the socket's JSON ledger.
	if err := client.RequireSubmissionAttemptsResolved(context.Background(), "accepted-id"); err != nil {
		t.Fatal(err)
	}
	scope, err := workspacecodex.GoalPolicyScope(workspace, "destination", "accepted-id", "accepted-id", stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	acceptedSettings := codex.ThreadSettings{Model: "retained-model", ReasoningEffort: "xhigh"}
	if explicit {
		acceptedSettings.ModelProvider = "retained-provider"
	}
	if fault == "cold-missing-settings" {
		acceptedSettings.Model = ""
	}
	if err := prepareCreationGoalPolicy(context.Background(), client, runtime, stateRoot, "accepted-id", false, acceptedSettings); err == nil {
		t.Fatal("lost ACK or unproved root marked creation prepared")
	}
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}
	p, err := store.Load(scope)
	if err != nil || !p.Pending || p.Enabled {
		t.Fatal("lost bootstrap checkpoint", p, err)
	}
	if disabled && fault != "disabled" && fault != "cold-restart" {
		mu.Lock()
		defer mu.Unlock()
		wantEffects := 0
		if fault == "changed-proof" {
			wantEffects = 1
		}
		if pauses != 0 || resumes != wantEffects || injections != wantEffects {
			t.Fatal("unproved disabled root released native work", pauses, resumes, injections)
		}
		return
	}
	mu.Lock()
	loseACK = false
	mu.Unlock()
	if err := prepareCreationGoalPolicy(context.Background(), client, runtime, stateRoot, "accepted-id", false, acceptedSettings); err != nil {
		t.Fatal(err)
	}
	p, err = store.Load(scope)
	if err != nil || p.Pending || p.Enabled {
		t.Fatal("retry did not settle", p, err)
	}
	// The accepted identity survives creating -> ready and a new terminal token.
	readyManifest := strings.Replace(manifest, "schema: 2", "schema: 1", 1)
	readyManifest = strings.Replace(readyManifest, "state: creating", "state: ready", 1)
	readyManifest = strings.Replace(readyManifest, "  initial_goal_attempted: false\n", "", 1)
	readyManifest = strings.Replace(readyManifest, "  initial_goal_sent: false", "  initial_goal_sent: true", 1)
	if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(readyManifest), 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := workspacecodex.GoalPolicyScope(workspace, "destination", "accepted-id", "accepted-id", stateRoot)
	if err != nil || restored != scope {
		t.Fatal("ready scope changed", restored, err)
	}
	if saved, err := store.Load(restored); err != nil || saved != p {
		t.Fatal("ready setting lost", saved, err)
	}
	mu.Lock()
	defer mu.Unlock()
	wantPauses, wantTokens, wantCreated := 1, int64(300), int64(10)
	if disabled {
		wantPauses, wantTokens, wantCreated = 0, 0, 0
	}
	if pauses != wantPauses || resumes != 2 || injections != 2 || goal.TokensUsed != wantTokens || goal.CreatedAt != wantCreated {
		t.Fatal("retry replayed native goal write or changed state", pauses, resumes, injections, goal)
	}
}

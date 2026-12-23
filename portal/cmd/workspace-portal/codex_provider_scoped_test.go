package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/web"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

func TestScopedProviderSwitchKeepsOtherSessionsAndRecoversLostCloseReply(t *testing.T) {
	for _, closeFault := range []string{"none", "lost-reply", "after-shutdown"} {
		for _, goalEnd := range []string{"active", "during-close", "before-close"} {
			t.Run(closeFault+"-goal-"+goalEnd, func(t *testing.T) {
				goalFinishes := goalEnd != "active"
				workspace := t.TempDir()
				slug := "2026-10-18-scope"
				cwd := filepath.Join(workspace, "work", slug)
				authority := filepath.Join(workspace, "authority")
				if err := os.MkdirAll(authority, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(workspace, "switch.json")
				operation := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				snapshot := scopedProviderSnapshot{providerInventory: providerInventory{Schema: 1, Workspace: workspace, Threads: []providerThread{}, Loaded: []string{"busy", "idle"}, Blockers: []string{}}, Operation: operation, Target: "openai", Sessions: []string{slug}, Intents: map[string]*scopedThreadIntent{}}
				collaboration, collaborationUpdates := publicCollaborationMode("plan", nil), 0
				original := func(id, provider string) map[string]any {
					return map[string]any{"thread": map[string]any{"id": id, "canAcceptDirectInput": true}, "cwd": cwd, "model": "fixture-model", "modelProvider": provider, "reasoningEffort": "low", "approvalPolicy": "never", "approvalsReviewer": "user", "sandbox": map[string]any{"type": "dangerFullAccess"}, "runtimeWorkspaceRoots": []any{workspace}, "activePermissionProfile": nil, "serviceTier": nil, "collaborationMode": publicCollaborationMode("default", nil)}
				}
				for _, id := range []string{"busy", "idle"} {
					snapshot.Threads = append(snapshot.Threads, providerThread{ID: id, Slug: slug, Cwd: cwd, Settings: codex.ThreadSettings{Model: "fixture-model", ReasoningEffort: "low"}, Original: original(id, "pool")})
					snapshot.Intents[id] = &scopedThreadIntent{Active: id == "busy", GoalActive: id == "busy", GoalOwned: id == "busy", PauseTurnID: id + "-turn", Continuation: operation}
				}
				if err := providerAtomicJSON(path, snapshot); err != nil {
					t.Fatal(err)
				}
				var mu sync.Mutex
				archived := map[string]bool{}
				stopped := map[string]bool{}
				continuations := 0
				providers := map[string]string{"busy": "pool", "idle": "pool", "unrelated": "pool", "child": "pool"}
				closes := map[string]int{}
				goalActive := true
				lost := false
				socket := threadCommandAppServer(t, func(connection *websocket.Conn) error {
					if err := threadCommandHandshake(connection); err != nil {
						return err
					}
					for {
						request, err := threadCommandReadObject(connection)
						if err != nil {
							return nil
						}
						params, _ := request["params"].(map[string]any)
						id, _ := params["threadId"].(string)
						if id == "unrelated" || id == "child" {
							return fmt.Errorf("unrelated session was touched")
						}
						mu.Lock()
						result := any(map[string]any{})
						injected := false
						switch request["method"] {
						case "thread/read":
							if params["excludeTurns"] != true {
								mu.Unlock()
								return fmt.Errorf("full transcript requested for a scoped check")
							}
							rollout := filepath.Join(workspace, "sessions", id+".jsonl")
							if archived[id] {
								rollout = filepath.Join(workspace, "archived_sessions", id+".jsonl")
							}
							result = map[string]any{"thread": map[string]any{"id": id, "path": rollout, "cwd": cwd, "source": "vscode", "model": "fixture-model", "reasoningEffort": "low", "modelProvider": providers[id], "status": map[string]any{"type": "idle"}, "canAcceptDirectInput": true}}
						case "thread/archive":
							closes[id]++
							if goalFinishes && id == "busy" {
								goalActive = false
							}
							stopped[id] = true
							if closeFault != "after-shutdown" || lost {
								archived[id] = true
							}
							if closeFault != "none" && !lost {
								lost = true
								injected = true
							}
						case "thread/unarchive":
							archived[id] = false
						case "thread/resume":
							if archived[id] {
								mu.Unlock()
								return fmt.Errorf("archived thread resumed")
							}
							if provider, _ := params["modelProvider"].(string); provider != "" {
								providers[id] = provider
							}
							result = original(id, providers[id])
							if id == "busy" && closeFault == "none" && goalEnd == "active" {
								result.(map[string]any)["collaborationMode"] = collaboration
							}
						case "thread/settings/update":
							collaborationUpdates++
							collaboration = params["collaborationMode"].(map[string]any)
							settings := collaboration["settings"].(map[string]any)
							if settings["developer_instructions"] == nil {
								settings["developer_instructions"] = "public-native-preset"
							}
						case "thread/turns/list":
							status := "completed"
							if id == "busy" {
								status = "inProgress"
								if stopped[id] {
									status = "interrupted"
								}
							}
							turnID := id + "-turn"
							if id == "busy" && goalEnd == "before-close" {
								goalActive, turnID = false, "new-ordinary-turn"
							}
							result = map[string]any{"data": []any{map[string]any{"id": turnID, "status": status}}}
						case "turn/start":
							continuations++
							result = map[string]any{"turn": map[string]any{"id": "continued-turn"}}
						case "thread/goal/get":
							if archived[id] {
								mu.Unlock()
								return fmt.Errorf("goal lookup cannot read unloaded archived history %s", id)
							}
							status := "complete"
							if goalActive {
								status = "active"
							}
							result = map[string]any{"goal": nil}
							if id == "busy" {
								result = map[string]any{"goal": map[string]any{"threadId": id, "status": status}}
							}
						default:
							mu.Unlock()
							return fmt.Errorf("unexpected scoped request %v", request["method"])
						}
						mu.Unlock()
						reply := map[string]any{"id": request["id"], "result": result}
						if injected {
							delete(reply, "result")
							reply["error"] = map[string]any{"code": -32000, "message": "synthetic lost close reply"}
						}
						if err := threadCommandWriteObject(connection, reply); err != nil {
							return err
						}
					}
				})
				client := &workspacecodex.Client{Client: codex.NewWithOptions(socket, codex.ClientOptions{PreserveThreadInstructionsOnResume: true})}
				defer client.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := os.MkdirAll(cwd, 0700); err != nil {
					t.Fatal(err)
				}
				for name, content := range map[string]string{"state.md": "---\nlifecycle: active\n---\n", "plan.md": "Scoped switch fixture\n"} {
					if err := os.WriteFile(filepath.Join(cwd, name), []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
				manifest := fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: busy\n  socket_path: %s\n  client_version: 0.163.0\n", slug, socket)
				if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
					t.Fatal(err)
				}
				roots, _ := json.Marshal(map[string]string{slug: "busy"})
				if _, err := session.Find(workspace, slug); err != nil {
					t.Fatal(err)
				}
				run := func(action string) error {
					return scopedProviderCommand(ctx, client, action, workspace, workspace, socket, workspace, authority, path, "openai", operation, slug, string(roots))
				}
				err := run("scoped-switch")
				if closeFault != "none" {
					if err == nil {
						t.Fatal("injected lost reply succeeded")
					}
					err = run("scoped-switch")
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := run("scoped-continue"); err != nil {
					t.Fatal(err)
				}
				if err := run("scoped-continue"); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				defer mu.Unlock()
				wantedCloses := 1
				if closeFault == "after-shutdown" {
					wantedCloses = 2
				}
				wantedContinuations := 0
				if goalEnd == "before-close" {
					wantedContinuations = 1
				}
				if continuations != wantedContinuations {
					t.Fatalf("continuations=%d, want %d", continuations, wantedContinuations)
				}
				if closeFault == "none" && goalEnd == "active" && (collaborationUpdates != 1 || collaboration["settings"].(map[string]any)["developer_instructions"] != "") {
					t.Fatal("scoped restoration materialized preset instructions")
				}
				if providers["busy"] != "openai" || providers["idle"] != "openai" || providers["unrelated"] != "pool" || providers["child"] != "pool" || closes["child"] != 0 || goalActive == goalFinishes || closes["busy"] != wantedCloses || closes["idle"] != 1 || archived["busy"] || archived["idle"] {
					t.Fatalf("providers=%v closes=%v archived=%v goal=%v", providers, closes, archived, goalActive)
				}
				var saved scopedProviderSnapshot
				data, _ := os.ReadFile(path)
				if json.Unmarshal(data, &saved) != nil || !saved.Intents["busy"].Continued || !saved.Intents["idle"].Continued {
					t.Fatal("continuation receipt missing")
				}
			})
		}
	}
}

// These doubles use the actual Client/Unix WebSocket request path, real runtime
// and team locks, real strict journal codec and real R1 collective constructor.
// The host callbacks themselves are tested separately by the Ruby writer suite.
type forkProviderFixture struct {
	historyReads                                map[string]int
	historyChangedAfterFork                     string
	queueMode                                   string
	queueThread                                 string
	queueReads                                  int
	t                                           *testing.T
	root, authority, path, profile              string
	source                                      providerForkSnapshot
	state                                       codexproviders.State
	catalog                                     codexproviders.Catalog
	client                                      *workspacecodex.Client
	callbacks                                   providerForkCallbacks
	mu                                          sync.Mutex
	forks                                       map[string]int
	forkRequests                                int
	fault, busy, childReadFailure               string
	targetProvider, targetModel, targetEffort   string
	failedSource, unprovedFailure, newerHistory bool
	rawErrorInfo                                any
	observedSettings                            map[string]any
	childSettings                               map[string]any
	settingsUpdates                             []map[string]any
	settingsFault                               string
	childReadback                               map[string]any
	retainedMember, nativeSettings              bool
	settingsAfterLastChild                      bool
	reserved, firstAcknowledged                 bool
	names                                       map[string]string
	crossProcess                                bool
	goals                                       map[string]*codex.Goal
	goalPolicyItems                             map[string][]map[string]any
	goalPolicyFault                             string
	goalPauses                                  int
	goalPolicyCheckpoint                        func(string) error
}

var manualProviderErrors = map[string]any{
	"cyber":     "cyberPolicy",
	"usage":     "usageLimitExceeded",
	"transient": map[string]any{"httpConnectionFailed": map[string]any{}},
	"capacity":  "serverOverloaded",
	"unknown":   "futureProviderError",
}

const (
	forkFixtureChildReadFailure = "synthetic known-child read failure"
	forkFixtureVerifiedCrash    = "crash after verified journal"
)

func newForkProviderFixture(t *testing.T) *forkProviderFixture {
	t.Helper()
	return newForkProviderFixtureSettings(t, nil)
}

func newForkProviderFixtureSettings(t *testing.T, settings map[string]any, member ...bool) *forkProviderFixture {
	t.Helper()
	f := &forkProviderFixture{t: t, root: t.TempDir(), forks: map[string]int{}, historyReads: map[string]int{}, names: map[string]string{}, observedSettings: settings, goals: map[string]*codex.Goal{}, goalPolicyItems: map[string][]map[string]any{}}
	f.retainedMember = len(member) > 0 && member[0]
	f.authority = filepath.Join(f.root, "authority")
	if err := os.MkdirAll(f.authority, 0700); err != nil {
		t.Fatal(err)
	}
	operation := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	f.path = filepath.Join(f.root, operation+".snapshot.json")
	f.catalog = codexproviders.Catalog{Schema: 1, InitialProvider: "openai", Digest: strings.Repeat("a", 64), Providers: []codexproviders.Provider{{ID: "openai", Label: "A", Kind: "subscription"}, {ID: "pool", Label: "B", Kind: "codex-lb", BaseURL: "http://fixture.invalid/v1", TokenFile: "/private/token"}}}
	socket := threadCommandAppServer(t, func(connection *websocket.Conn) error {
		if err := threadCommandHandshake(connection); err != nil {
			return err
		}
		for {
			request, err := threadCommandReadObject(connection)
			if err != nil {
				return nil
			}
			params, _ := request["params"].(map[string]any)
			id, _ := params["threadId"].(string)
			method, _ := request["method"].(string)
			f.mu.Lock()
			if f.settingsAfterLastChild && method == "thread/read" && id == "two-child" {
				f.fault = "changed-policy"
			}
			result := any(map[string]any{})
			var rpcError string
			base := strings.TrimSuffix(id, "-child")
			settingsSource, settingsChild := "one", "one-child"
			if f.retainedMember {
				settingsSource, settingsChild = "one-member", "one-member-child"
			}
			if id == "leaf" {
				base = "one"
			}
			cwd := filepath.Join(f.root, "work", base)
			if base == "one-member" {
				cwd = filepath.Join(f.root, "work", "one")
			}
			targetProvider, targetModel, targetEffort := "pool", "fixture-model", "low"
			if f.targetProvider != "" {
				targetProvider = f.targetProvider
			}
			if f.targetModel != "" {
				targetModel = f.targetModel
			}
			if f.targetEffort != "" {
				targetEffort = f.targetEffort
			}
			provider := "openai"
			if id != base {
				provider = targetProvider
			}
			if f.fault == "wrong-known-provider" && id == "one-child" {
				provider = "openai"
			}

			effective := func(thread string) map[string]any {
				approval := "never"
				if f.fault == "changed-policy" {
					approval = "on-request"
				}
				result := map[string]any{"thread": map[string]any{"id": thread, "forkedFromId": base}, "cwd": cwd, "model": "fixture-model", "modelProvider": provider, "reasoningEffort": "low", "approvalPolicy": approval, "approvalsReviewer": "user", "sandbox": map[string]any{"type": "dangerFullAccess"}, "runtimeWorkspaceRoots": []any{f.root}, "activePermissionProfile": nil, "serviceTier": nil}
				if strings.HasSuffix(thread, "-child") {
					result["model"], result["reasoningEffort"] = targetModel, targetEffort
				}
				if thread == settingsSource {
					for key, value := range f.observedSettings {
						result[key] = value
					}
				}
				if thread == settingsChild {
					for key, value := range f.childSettings {
						result[key] = value
					}
				}
				return result
			}
			switch method {
			case "thread/read":
				if id == f.childReadFailure {
					rpcError = forkFixtureChildReadFailure
					break
				}
				status := "idle"
				if f.failedSource && id == settingsSource {
					status = "systemError"
				}
				if id == f.busy {
					status = "active"
				}
				if id == "leaf" && f.fault == "descendant-busy" {
					status = "active"
				}
				source := any("vscode")
				if id == "leaf" {
					source = map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "one"}}}
					if f.fault == "descendant-unknown" {
						source = map[string]any{"subAgent": "unknown"}
					}
				}

				result = map[string]any{"thread": map[string]any{"id": id, "cwd": cwd, "source": source, "path": filepath.Join(f.root, id+".jsonl"), "status": map[string]any{"type": status}, "model": "fixture-model", "reasoningEffort": "low", "ephemeral": false, "modelProvider": provider, "historyMode": "paginated", "name": "retained title", "forkedFromId": base}}
				if status == "active" && f.fault != "malformed-source-status" {
					result.(map[string]any)["thread"].(map[string]any)["status"].(map[string]any)["activeFlags"] = []any{}
				}
				if f.fault == "source-cwd" && id == "one" {
					result.(map[string]any)["thread"].(map[string]any)["cwd"] = f.root
				}
				if strings.HasPrefix(f.fault, "title") && strings.HasSuffix(id, "-child") {
					name := f.names[id]
					if name == "" {
						name = "different inherited title"
					}
					result.(map[string]any)["thread"].(map[string]any)["name"] = name
					if f.fault == "title-identity" && f.names[id] != "" {
						result.(map[string]any)["thread"].(map[string]any)["id"] = "foreign-child"
					}
					if f.names[id] != "" && f.fault == "title-name-only" {
						result = map[string]any{"thread": map[string]any{"name": name}}
					}
					if f.names[id] != "" && strings.HasPrefix(f.fault, "title-omit-") {
						delete(result.(map[string]any)["thread"].(map[string]any), strings.TrimPrefix(f.fault, "title-omit-"))
					}

				}

			case "thread/name/set":
				if params["name"] != "retained title" {
					f.mu.Unlock()
					return errors.New("wrong retained title")
				}
				f.names[id] = "retained title"
			case "thread/resume":
				if len(params) != 2 || params["excludeTurns"] != true {
					f.mu.Unlock()
					return fmt.Errorf("source observation repaired settings: %v", params)
				}
				result = effective(id)
				if id == settingsChild {
					f.childReadback = result.(map[string]any)
					if f.settingsFault == "readback-error" && len(f.settingsUpdates) > 0 {
						rpcError = "synthetic settings readback failure"
					}
					if f.settingsFault == "readback-policy" && len(f.settingsUpdates) > 0 {
						f.childReadback["approvalPolicy"] = "on-request"
					}
					if f.settingsFault == "readback-missing" && len(f.settingsUpdates) > 0 {
						delete(f.childReadback, "model")
					}
					if f.settingsFault == "readback-absent" && len(f.settingsUpdates) > 0 {
						delete(f.childReadback, "collaborationMode")
					}
				}
				if id == "one" && strings.HasPrefix(f.fault, "omit-policy-") {
					delete(result.(map[string]any), strings.TrimPrefix(f.fault, "omit-policy-"))
				}
			case "thread/settings/update":
				f.settingsUpdates = append(f.settingsUpdates, params)
				if id != settingsChild {
					f.mu.Unlock()
					return errors.New("settings update touched another thread")
				}
				if f.settingsFault == "update-error" {
					rpcError = "synthetic settings update failure"
					break
				}
				if f.settingsFault != "readback-mismatch" {
					for key, value := range params {
						if key != "threadId" {
							if key == "collaborationMode" && f.nativeSettings {
								mode := value.(map[string]any)
								settings := mode["settings"].(map[string]any)
								if settings["developer_instructions"] == nil {
									settings["developer_instructions"] = "public-native-preset"
								}
							}
							f.childSettings[key] = value
						}
					}
				}

			case "thread/fork":
				if f.crossProcess {
					data, err := os.ReadFile(f.path + ".journal")
					if err != nil {
						f.mu.Unlock()
						return err
					}
					var j codexproviders.ForkJournal
					if err := json.Unmarshal(data, &j); err != nil {
						f.mu.Unlock()
						return err
					}
					for _, p := range j.Participants {
						if p.SourceThreadID == id {
							f.reserved = j.ReservationRevision > 0
							f.firstAcknowledged = p.State == "intent"
						}
					}
				}
				f.forkRequests++
				if !f.reserved || !f.firstAcknowledged {
					f.mu.Unlock()
					return errors.New("native request preceded durable live acknowledgement")
				}
				approval := "never"
				if f.fault == "changed-policy" {
					approval = "on-request"
				}
				if params["modelProvider"] != targetProvider || params["model"] != targetModel || params["sandbox"] != "danger-full-access" || params["approvalPolicy"] != approval || params["excludeTurns"] != true {
					f.mu.Unlock()
					return errors.New("fork lost explicit retained fields")
				}
				config, _ := params["config"].(map[string]any)
				env := config["shell_environment_policy"].(map[string]any)["set"].(map[string]any)
				slug := id
				if id == "one-member" {
					slug = "one"
				}
				if env["DEV_SESSION_SLUG"] != slug || config["model_reasoning_effort"] != targetEffort {
					f.mu.Unlock()
					return errors.New("fork lost frozen environment/effort")
				}
				f.forks[id]++
				if f.forks[id] != 1 {
					f.mu.Unlock()
					return errors.New("duplicate native fork")
				}
				provider = targetProvider
				if f.fault == "guard-"+id {
					provider = "openai"
				}
				result = effective(id + "-child")
				if f.fault == "duplicate-child" && id == "two" {
					result.(map[string]any)["thread"].(map[string]any)["id"] = "one-child"
				}
				if f.fault == "alias-child" {
					result.(map[string]any)["thread"].(map[string]any)["id"] = "two"
				}
			case "thread/turns/list":
				turn, status := "retained-turn", "completed"
				if f.failedSource && (id == settingsSource || id == settingsChild) {
					status = "failed"
				}
				if f.unprovedFailure && id == settingsSource {
					status = "completed"
				}
				if f.newerHistory && id == settingsSource {
					turn = "newer-turn"
				}
				row := map[string]any{"id": turn, "status": status}
				if status == "failed" && f.rawErrorInfo != nil {
					row["error"] = map[string]any{"message": "synthetic provider error", "codexErrorInfo": f.rawErrorInfo}
				}
				result = map[string]any{"data": []any{row}}
			case "thread/items/list":
				f.historyReads[id]++
				item := "retained-item"
				if id == f.historyChangedAfterFork && f.forkRequests > 0 {
					item = "changed-item"
				}
				result = map[string]any{"data": []any{map[string]any{"id": item, "type": "userMessage"}}}
			case "thread/queue/list":
				result = map[string]any{"data": []any{}}
				if id == settingsSource || f.queueThread != "" && id == f.queueThread {
					f.queueReads++
					switch f.queueMode {
					case "rpc":
						rpcError = "synthetic queue read refusal"
					case "malformed":
						result = map[string]any{"data": []any{map[string]any{"id": "queue-one"}}}
					case "queued", "late":
						if f.queueMode == "queued" || f.queueReads > 1 {
							result = map[string]any{"data": []any{map[string]any{"id": "queue-one", "clientUserMessageId": "queued-client-one", "input": []any{map[string]any{"type": "text", "text": "synthetic queued work"}}}}}
						}
					}
				}
			case "thread/goal/get":
				result = map[string]any{"goal": f.goals[id]}
			case "thread/goal/set":
				if f.goals[id] == nil || params["status"] != "paused" || params["origin"] != "user" || len(params) != 3 {
					f.mu.Unlock()
					return errors.New("provider goal policy changed more than copied goal status")
				}
				f.goalPauses++
				f.goals[id].Status = codex.GoalPaused
				result = map[string]any{"goal": f.goals[id]}
				if f.goalPolicyFault == "pause-ack" {
					rpcError = "synthetic pause acknowledgement lost"
				}
			case "thread/inject_items":
				if f.goalPolicyCheckpoint != nil {
					if err := f.goalPolicyCheckpoint(id); err != nil {
						f.mu.Unlock()
						return err
					}
				}
				f.goalPolicyItems[id] = append(f.goalPolicyItems[id], params)
				if f.goalPolicyFault == "append-ack" {
					rpcError = "synthetic retained overlay acknowledgement lost"
				}
			case "thread/loaded/list":
				ids := []any{"one", "two"}
				if f.fault == "descendant-idle" {
					ids = []any{"two"} // Only the leaf remains loaded from the previous generation.
				}
				if f.retainedMember {
					ids = append(ids, "one-member")
				}
				if strings.HasPrefix(f.fault, "descendant-") {
					ids = append(ids, "leaf")
				}
				result = map[string]any{"data": ids}
			default:
				f.mu.Unlock()
				return fmt.Errorf("unexpected fork transaction request %s", method)
			}
			f.mu.Unlock()
			reply := map[string]any{"id": request["id"], "result": result}
			if rpcError != "" {
				delete(reply, "result")
				reply["error"] = map[string]any{"code": -32000, "message": rpcError}
			}
			if err := threadCommandWriteObject(connection, reply); err != nil {
				return err
			}
		}
	})
	f.client = providerCodexClient(socket, f.root)
	t.Cleanup(f.client.Close)
	identity, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	o := &codexproviders.Operation{ID: operation, Target: "pool", CatalogDigest: f.catalog.Digest, Phase: "applying", Stage: "preparing", Strategy: "fork-v1", Sessions: []string{"one", "two"}, Roots: map[string]string{"one": "one", "two": "two"}, Snapshot: f.path, Blockers: []string{}, CreatedAt: "2026-11-25T00:00:00Z", UpdatedAt: "2026-11-25T00:00:00Z"}
	f.state = codexproviders.State{Schema: 3, Workspace: "work", Root: f.root, Socket: socket, Active: "openai", Sessions: map[string]codexproviders.Selection{}, BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{}, Operation: o}
	f.source = providerForkSnapshot{Schema: 1, Strategy: "fork-v1", OperationID: operation, Workspace: "work", Root: f.root, Socket: socket, CatalogDigest: f.catalog.Digest, SourcePackage: "/nix/store/frozen-package", PreviousStateDigest: strings.Repeat("d", 64), Selection: codexproviders.SelectionChange{Scope: "workspace", Provider: "pool"}, Sessions: o.Sessions, SocketIdentity: identity, Rosters: map[string]providerForkRoster{}, Participants: []providerForkSource{}}
	for _, slug := range o.Sessions {
		cwd := filepath.Join(f.root, "work", slug)
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.172.0\n", slug, slug, socket)
		for name, content := range map[string]string{"portal.yml": manifest, "state.md": "---\nlifecycle: active\n---\n", "plan.md": "Synthetic transaction fixture\n"} {
			if err := os.WriteFile(filepath.Join(cwd, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		a := session.RuntimeAuthority{Schema: 1, State: "ready", Slug: slug, Workspace: f.root, TmuxSocket: "/private/tmux", TmuxSessionID: "$1", TmuxIdentity: strings.Repeat("c", 64), CodexThreadID: slug, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
		if err := providerAtomicJSON(filepath.Join(f.authority, slug+".json"), a); err != nil {
			t.Fatal(err)
		}
		key := codexproviders.BindingKey{Workspace: f.root, Slug: slug, Incarnation: a.TmuxIdentity, RootThreadID: slug, Member: "lead", OriginalThreadID: slug}
		f.state.Bindings[slug] = codexproviders.SessionBinding{RootThreadID: slug, Incarnation: a.TmuxIdentity, Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{slug: {Member: "lead", ThreadID: slug, Provider: "openai"}}}
		current := codexproviders.CurrentBinding{Key: key, BindingRequired: true, ExpectedRevision: 1, Provider: "openai", Socket: socket, Eligible: true}
		env := map[string]string{"DEV_SESSION_SLUG": slug, "DEV_SESSION_WORKSPACE": f.root, "DEV_SESSION_WORK_DIR": cwd, "DEV_SESSION_WORKTREES_DIR": filepath.Join(f.root, "worktrees", slug), "DEV_SESSION_CODEX_SOCKET": socket, "DEV_SESSION_REQUIRE_RUNTIME": "1"}
		for _, key := range []string{"DEV_SESSION_PORTAL_BASE_URL", "DEV_SESSION_URL", "DEV_SESSION_AUTHORITY_DIR", "DEV_SESSION_TMUX_SOCKET", "DEV_SESSION_CODEX", "DEV_SESSION_CODEX_VERSION", "DEV_SESSION_PORTAL_COMMAND", "DEV_WORKSPACE_CODEX_HOME"} {
			env[key] = "retained-" + key
		}
		participant := providerForkSource{Current: current, Thread: providerThread{ID: slug, Slug: slug, Cwd: cwd, Settings: codex.ThreadSettings{Model: "fixture-model", ReasoningEffort: "low"}, Environment: env}}
		if err := captureProviderForkThread(context.Background(), f.client, &participant, "openai"); err != nil {
			t.Fatal(err)
		}
		participant.BrowserRecords = &web.ProviderForkBrowserRecords{}
		f.source.Participants = append(f.source.Participants, participant)
		f.source.Rosters[slug] = providerForkRoster{slug, a.TmuxIdentity, 0, 1}
	}
	if f.retainedMember {
		p := f.source.Participants[0]
		p.Current.Key.Member, p.Current.Key.OriginalThreadID = "implementer0", "one-member"
		p.Thread.ID, p.Thread.MemberAddress = "one-member", "implementer0"
		p.Thread.Environment = map[string]string{}
		for key, value := range f.source.Participants[0].Thread.Environment {
			p.Thread.Environment[key] = value
		}
		p.Thread.Environment["DEV_SESSION_MEMBER_ADDRESS"] = "implementer0"
		if err := captureProviderForkThread(context.Background(), f.client, &p, "openai"); err != nil {
			t.Fatal(err)
		}
		binding := f.state.Bindings["one"]
		binding.Conversations["one-member"] = codexproviders.ConversationBinding{Member: "implementer0", ThreadID: "one-member", Provider: "openai"}
		f.state.Bindings["one"] = binding
		store, err := teamruntime.NewStore(f.root, f.root)
		if err != nil {
			t.Fatal(err)
		}
		roster, err := store.Update(context.Background(), "one", "one", true, func(roster *teamruntime.Roster) error {
			roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "one-member", Model: "fixture-model", Effort: "low", Behavior: "implementer", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		f.source.Rosters["one"] = providerForkRoster{"one", p.Current.Key.Incarnation, roster.Revision, 1}
		f.source.Participants = []providerForkSource{f.source.Participants[0], p, f.source.Participants[1]}
	}
	// JSON round trip avoids test-only pointer aliasing across source/current state.
	f.source.State = f.state
	data, _ := json.Marshal(f.source)
	if err := json.Unmarshal(data, &f.source); err != nil {
		t.Fatal(err)
	}
	if err := providerAtomicJSON(f.path, f.source); err != nil {
		t.Fatal(err)
	}
	f.callbacks = providerForkCallbacks{
		VerifyAuthority: func(context.Context, session.RuntimeAuthority) error { return nil },
		ReadState:       func() (codexproviders.State, error) { return f.state, nil },
		Reserve: func(_ context.Context, path, digest string) error {
			f.assertLocks()
			if f.reserved {
				data, err := os.ReadFile(path + ".journal")
				if err != nil {
					return err
				}
				_, err = codexproviders.DecodeForkJournal(data, f.source.State, f.catalog)
				return err
			}
			journal := codexproviders.ForkJournal{Schema: f.source.Schema, Strategy: f.source.Strategy, OperationID: operation, Workspace: "work", Root: f.root, Socket: socket, CatalogDigest: f.catalog.Digest, SourcePackage: f.source.SourcePackage, Selection: f.source.Selection, Sessions: f.source.Sessions, SourceSnapshotDigest: digest, ReservationRevision: 1, Stage: "preparing", Projections: map[string]codexproviders.ForkProjection{}}
			journal.Participants = []codexproviders.ForkParticipant{}
			for _, slug := range f.source.Sessions {
				journal.Projections[slug] = codexproviders.ForkProjection{Manifest: true, Authority: true}
			}
			for _, p := range f.source.Participants {
				journal.Participants = append(journal.Participants, codexproviders.ForkParticipant{Current: p.Current, SourceThreadID: p.Thread.ID, State: "not-attempted"})
				journal.Projections[p.Current.Key.Slug] = codexproviders.ForkProjection{Manifest: true, Authority: true}
			}
			if err := writeProviderForkJournal(path+".journal", journal, f.source, f.catalog); err != nil {
				return err
			}
			f.reserved = true
			if f.fault == "reserve-lost" {
				return errors.New("lost reserve ack")
			}
			if f.fault == "drain-race" {
				f.busy = "one"
			}
			return nil
		},
		FirstIntent: func(_ context.Context, path, digest string) error {
			f.assertLocks()
			j := f.journal()
			for _, p := range j.Participants {
				if p.State != "not-attempted" {
					return errors.New("existing first intent cannot authorize dispatch")
				}
			}
			j.Participants[0].State = "intent"
			j.Stage = "forking"
			if err := writeProviderForkJournal(path+".journal", j, f.source, f.catalog); err != nil {
				return err
			}
			f.state.Operation.Stage = "forking"
			if f.fault == "intent-lost" {
				return errors.New("lost first intent ack")
			}
			f.firstAcknowledged = true
			return nil
		},
		Commit: func(_ context.Context, path, digest string) error {
			f.assertLocks()
			if f.state.Operation.Stage == "restoring-terminals" {
				j := f.journal()
				j.Stage = "restoring-terminals"
				if err := verifyProviderForkCommit(f.state, j, f.source, f.path, f.catalog); err != nil {
					return err
				}
				ready := true
				for _, p := range j.Projections {
					ready = ready && p.Recovery
				}
				if ready {
					for slug, p := range j.Projections {
						p.Terminal = true
						j.Projections[slug] = p
					}
					f.state.Operation.Phase = "applied"
				}
				return writeProviderForkJournal(f.path+".journal", j, f.source, f.catalog)
			}
			if f.fault == "verified-crash" {
				return errors.New(forkFixtureVerifiedCrash)
			}
			j := f.journal()
			f.state.Operation.Stage = "committing"
			j.Stage = "committing"
			if err := writeProviderForkJournal(f.path+".journal", j, f.source, f.catalog); err != nil {
				return err
			}
			evidence := codexproviders.BindingEvidence{Schema: f.source.Schema, OperationID: operation, Workspace: "work", Root: f.root, Socket: socket, PreviousBindingRevision: f.state.BindingRevision, CommittedBindingRevision: f.state.BindingRevision + 1, SnapshotDigest: digest}
			var currents []codexproviders.CurrentBinding
			var updates []codexproviders.BindingUpdate
			for _, p := range j.Participants {
				currents = append(currents, p.Current)
				updates = append(updates, codexproviders.BindingUpdate{Key: p.Current.Key, ThreadID: p.ChildThreadID, Provider: f.source.Selection.Provider})
				evidence.Participants = append(evidence.Participants, codexproviders.BindingParticipant{Key: p.Current.Key, OldThreadID: p.SourceThreadID, NewThreadID: p.ChildThreadID, OldProvider: p.Current.Provider, NewProvider: f.source.Selection.Provider})
			}
			if evidence.Participants == nil {
				evidence.Participants = []codexproviders.BindingParticipant{}
			}
			for _, p := range f.source.Unchanged {
				currents = append(currents, p.Current)
				updates = append(updates, codexproviders.BindingUpdate{Key: p.Current.Key, ThreadID: p.Thread.ID, Provider: p.Current.Provider})
			}
			seal, _ := json.Marshal(evidence)
			if err := providerAtomicJSON(f.path+".evidence", evidence); err != nil {
				return err
			}
			next, err := f.state.PrepareBindingCommit(codexproviders.BindingCommit{ExpectedRevision: f.state.BindingRevision, Participants: currents, Updates: updates, Selection: j.Selection, Evidence: seal}, f.catalog)
			if err != nil {
				return err
			}
			next.Operation.Stage = "restoring-terminals"
			f.state = next
			if f.fault == "commit-state-crash" {
				return errors.New("state committed before journal acknowledgement")
			}
			j.Stage = "restoring-terminals"
			if err := writeProviderForkJournal(f.path+".journal", j, f.source, f.catalog); err != nil {
				return err
			}
			if f.fault == "commit-lost" {
				return errors.New("lost collective commit ack")
			}
			return nil
		},
	}
	return f
}

func (f *forkProviderFixture) assertLocks() {
	f.t.Helper()
	lock, err := session.LockRuntimeShared(f.authority, "one")
	if err == nil {
		lock.Close()
		f.t.Fatal("runtime lock escaped callback ownership")
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		f.t.Fatalf("runtime lock probe failed without contention (%T)", err)
	}
	store, err := teamruntime.NewStore(f.root, f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	// Probe actual contention without using the operation's time budget.
	release, err := store.TryLockOperation("one")
	if err == nil {
		release()
		f.t.Fatal("team operation escaped callback ownership")
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		f.t.Fatalf("team lock probe failed without contention (%T)", err)
	}
}
func (f *forkProviderFixture) journal() codexproviders.ForkJournal {
	f.t.Helper()
	data, err := os.ReadFile(f.path + ".journal")
	if err != nil {
		f.t.Fatal(err)
	}
	j, err := codexproviders.DecodeForkJournal(data, f.source.State, f.catalog)
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}
func (f *forkProviderFixture) run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return runProviderFork(ctx, f.client, f.path, f.root, f.authority, f.profile, f.catalog, f.callbacks)
}

func TestProviderForkTransaction(t *testing.T) {
	for _, fault := range []string{"none", "title", "title-identity", "title-name-only", "title-omit-id", "title-omit-cwd", "title-omit-modelProvider", "title-omit-forkedFromId", "title-omit-historyMode", "reserve-lost", "intent-lost", "drain-race", "guard-one", "guard-two", "read-one", "read-two", "verified-crash", "commit-lost", "commit-state-crash"} {
		t.Run(fault, func(t *testing.T) {
			f := newForkProviderFixture(t)
			f.fault = fault
			if strings.HasPrefix(fault, "read-") {
				f.childReadFailure = strings.TrimPrefix(fault, "read-") + "-child"
			}
			err := f.run()
			if fault == "none" || fault == "title" {
				if err != nil {
					t.Fatal(err)
				}
				if f.state.Active != "pool" || f.forks["one"] != 1 || f.forks["two"] != 1 {
					t.Fatalf("incomplete publication: %v", f.forks)
				}
				return
			}
			if err == nil {
				t.Fatal("fault succeeded")
			}
			before := map[string]int{}
			for k, v := range f.forks {
				before[k] = v
			}
			j := f.journal()
			switch {
			case strings.HasPrefix(fault, "title-"):
				if err.Error() != "fork title or metadata was not preserved" {
					t.Fatalf("wrong post-name refusal: %v", err)
				}
				if j.Participants[0].State != "known-child" || j.Participants[1].State != "not-attempted" || f.forks["one"] != 1 || f.forks["two"] != 0 || f.state.Operation.Stage == "restoring-terminals" {
					t.Fatal("incomplete post-name proof advanced verification/publication")
				}
			case fault == "reserve-lost" || fault == "drain-race":
				if len(before) != 0 {
					t.Fatal("native work before final admission")
				}
			case fault == "intent-lost" || strings.HasPrefix(fault, "guard-"):
				n := 0
				if fault == "guard-two" {
					n = 1
				}
				if j.Participants[n].State != "intent" {
					t.Fatal("unknown child outcome was not fenced")
				}
				f.fault = "none"
				if err := f.run(); err == nil {
					t.Fatal("unknown intent replayed")
				}
				if !reflect.DeepEqual(before, f.forks) {
					t.Fatal("unknown intent issued a second fork")
				}
			case strings.HasPrefix(fault, "read-") || fault == "verified-crash" || fault == "commit-lost" || fault == "commit-state-crash":
				if fault == "read-one" && j.Participants[0].State != "known-child" || fault == "read-two" && j.Participants[1].State != "known-child" {
					t.Fatal("returned child was not durable before reads")
				}
				f.fault = "none"
				f.childReadFailure = ""
				if err := f.run(); err != nil {
					t.Fatal(err)
				}
				for id, n := range f.forks {
					if n != 1 {
						t.Fatalf("fork replay %s=%d", id, n)
					}
				}
			}
			if fault != "commit-lost" && fault != "commit-state-crash" && fault != "read-one" && fault != "read-two" && fault != "verified-crash" && f.state.Active != "openai" {
				t.Fatal("failed transaction published selection")
			}
		})
	}
}

func TestProviderForkUnverifiedChildSettings(t *testing.T) {
	for _, mode := range []string{"known", "fresh", "unchanged", "explicit-null", "absent-null", "null-absent", "absent", "update-error", "readback-error", "readback-mismatch", "readback-null", "readback-absent", "readback-policy", "readback-missing", "verified", "policy", "wrong-parent", "wrong-provider"} {
		t.Run(mode, func(t *testing.T) {
			wanted := map[string]any{
				"collaborationMode": map[string]any{"mode": "default", "settings": map[string]any{"model": "fixture-model", "reasoning_effort": "low", "developer_instructions": nil}},
				"disabledPluginIds": []any{"public-plugin"}, "multiAgentMode": true,
			}
			if mode == "explicit-null" || mode == "null-absent" || mode == "readback-null" {
				wanted["collaborationMode"] = nil
			} else if mode == "absent" || mode == "absent-null" {
				delete(wanted, "collaborationMode")
			}
			f := newForkProviderFixtureSettings(t, wanted)
			f.childSettings = map[string]any{}
			for key, value := range wanted {
				f.childSettings[key] = value
			}
			if mode != "fresh" {
				wantInterruption := "Codex RPC -32000: " + forkFixtureChildReadFailure
				if mode == "verified" {
					f.fault = "verified-crash"
					wantInterruption = forkFixtureVerifiedCrash
				} else {
					f.childReadFailure = "one-child"
				}
				if err := f.run(); err == nil || err.Error() != wantInterruption {
					f.mu.Lock()
					forkRequests := f.forkRequests
					f.mu.Unlock()
					t.Fatalf("initial fork expected %q, got %T (deadline=%t, canceled=%t, reserved=%t, intent=%t, forks=%d)",
						wantInterruption, err, errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
						f.reserved, f.firstAcknowledged, forkRequests)
				}
				state := "known-child"
				if mode == "verified" {
					state = "verified"
				}
				secondForks := 0
				if mode == "verified" {
					secondForks = 1
				}
				if f.journal().Participants[0].State != state || f.forks["one"] != 1 || f.forks["two"] != secondForks || len(f.settingsUpdates) != 0 {
					t.Fatal("original cut changed child ownership or settings")
				}
				f.fault, f.childReadFailure = "", ""
				if err := os.Chmod(f.source.Socket, 0600); err != nil {
					t.Fatal(err)
				}
				if epoch, err := session.SocketIdentity(f.source.Socket); err != nil || epoch == f.source.SocketIdentity {
					t.Fatal("recovery did not establish a new endpoint epoch")
				}
			}
			frozen, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatal(err)
			}
			var originalProof []byte
			if mode == "verified" {
				originalProof, err = os.ReadFile(f.path + ".proof-0")
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "absent-null" {
				f.childSettings["collaborationMode"] = nil
			} else if mode == "null-absent" {
				delete(f.childSettings, "collaborationMode")
			} else if mode != "unchanged" {
				f.childSettings["collaborationMode"] = map[string]any{"mode": "plan", "settings": map[string]any{"model": "fixture-model", "reasoning_effort": "low", "developer_instructions": nil}}
				if mode != "known" && mode != "absent" && mode != "verified" && mode != "readback-mismatch" && mode != "readback-null" && mode != "readback-absent" {
					f.childSettings["disabledPluginIds"], f.childSettings["multiAgentMode"] = []any{}, false
				}
			}
			switch mode {
			case "update-error", "readback-error", "readback-mismatch", "readback-absent", "readback-policy", "readback-missing":
				f.settingsFault = mode
			case "readback-null":
				f.settingsFault = "readback-mismatch"
			case "policy":
				f.childSettings["approvalPolicy"] = "on-request"
			case "wrong-parent":
				f.childSettings["thread"] = map[string]any{"id": "one-child", "forkedFromId": "foreign"}
			case "wrong-provider":
				f.fault = "wrong-known-provider"
			}
			expectedUpdate := map[string]any{"threadId": "one-child"}
			for key, value := range wanted {
				if !reflect.DeepEqual(value, f.childSettings[key]) {
					expectedUpdate[key] = value
				}
			}
			if value, ok := expectedUpdate["collaborationMode"].(map[string]any); ok {
				data, _ := json.Marshal(value)
				var copy map[string]any
				_ = json.Unmarshal(data, &copy)
				settings := copy["settings"].(map[string]any)
				if settings["developer_instructions"] == nil {
					settings["developer_instructions"] = ""
				}
				expectedUpdate["collaborationMode"] = copy
			}
			err = f.run()
			if mode == "wrong-parent" && (err == nil || err.Error() != "fork returned wrong parent or reused source") {
				t.Fatalf("recovery did not refuse the wrong parent (%T, deadline=%t, canceled=%t)",
					err, errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled))
			}
			checkpoint := map[string]string{"absent": "participant-child-absent", "readback-mismatch": "participant-child-readback", "readback-null": "participant-child-readback", "readback-absent": "participant-child-readback", "verified": "participant-child-readonly"}[mode]
			if checkpoint != "" {
				var mismatch *providerForkSettingsMismatch
				if !errors.As(err, &mismatch) || mismatch.Checkpoint != checkpoint || mismatch.Participant != 0 || mismatch.Role != "lead" || len(mismatch.Differences) != 1 || mismatch.Differences[0].Key != "collaborationMode" {
					t.Fatal("child refusal lost its actual checkpoint or participant")
				}
				var source providerForkSnapshot
				if _, err := readProviderForkJSON(f.path, &source); err != nil {
					t.Fatal(err)
				}
				var diagnostic providerForkSettingsDiagnostic
				epoch, epochErr := session.SocketIdentity(f.source.Socket)
				if _, err := readProviderForkJSON(f.path+providerForkSettingsEvidenceSuffix, &diagnostic); err != nil || epochErr != nil || !diagnostic.matches(source, providerForkDigest(frozen), epoch) {
					t.Fatal("child diagnostic lost its frozen source or recovery epoch")
				}
				diff := diagnostic.Mismatch.Differences[0]
				frozenValue, present := source.Participants[0].Thread.Original[diff.Key]
				current, currentPresent := f.childReadback[diff.Key]
				if diff.FrozenPresent != present || diff.CurrentPresent != currentPresent || !reflect.DeepEqual(diff.Frozen, frozenValue) || !reflect.DeepEqual(diff.Current, current) {
					t.Fatal("child private typed values changed in serialization")
				}
				if !strings.Contains(err.Error(), "fork child effective settings changed") || strings.Contains(err.Error(), "fixture-model") || strings.Contains(err.Error(), f.root) {
					t.Fatal("child Error lost safe categories or exposed values")
				}
			}
			success := mode == "known" || mode == "fresh" || mode == "unchanged" || mode == "explicit-null" || mode == "absent-null" || mode == "null-absent"
			if success {
				if err != nil {
					t.Fatal(err)
				}
				if f.state.Operation.Phase != "applied" || f.state.Active != "pool" || f.forks["one"] != 1 || f.forks["two"] != 1 {
					t.Fatal("settings preservation lost completion, routing or exact children")
				}
				var proof string
				if _, err := readProviderForkJSON(f.path+".proof-0", &proof); err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				settings, _ := json.Marshal(f.childReadback)
				if json.Unmarshal([]byte(proof), &fields) != nil || fields["settingsDigest"] != providerForkDigest(settings) {
					t.Fatal("verification did not seal the refreshed child response")
				}
			} else {
				secondForks := 0
				if mode == "verified" {
					secondForks = 1
				}
				if err == nil || f.state.Active != "openai" || f.forks["one"] != 1 || f.forks["two"] != secondForks || f.state.Operation.Stage == "restoring-terminals" {
					t.Fatal("failed preservation committed or replayed native work")
				}
				if mode != "verified" && f.journal().Participants[0].State != "known-child" {
					t.Fatal("refusal lost the durable child")
				}
				if mode == "verified" {
					after, err := os.ReadFile(f.path + ".proof-0")
					if err != nil || !bytes.Equal(originalProof, after) {
						t.Fatal("verified child proof was replaced")
					}
				} else if _, err := os.Stat(f.path + ".proof-0"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed preservation produced a proof")
				}
			}
			writes := mode == "known" || mode == "fresh" || mode == "explicit-null" || mode == "update-error" || mode == "readback-error" || mode == "readback-mismatch" || mode == "readback-null" || mode == "readback-absent" || mode == "readback-policy" || mode == "readback-missing"
			if writes {
				if len(f.settingsUpdates) != 1 || !reflect.DeepEqual(f.settingsUpdates[0], expectedUpdate) {
					t.Fatal("settings preservation was not one exact child-only update")
				}
			} else if len(f.settingsUpdates) != 0 {
				t.Fatal("settings write preceded admission or changed a sealed/unchanged child")
			}
			var source providerForkSnapshot
			after, err := readProviderForkJSON(f.path, &source)
			if err != nil || !bytes.Equal(frozen, after) || source.OperationID != f.state.Operation.ID || source.SourcePackage != f.source.SourcePackage || f.journal().SourceSnapshotDigest != providerForkDigest(frozen) {
				t.Fatal("settings preservation changed frozen source or operation provenance")
			}
		})
	}
}

func TestProviderForkCommittedChildSettingsDiagnostic(t *testing.T) {
	f := newForkProviderFixture(t)
	f.fault = "commit-lost"
	if err := f.run(); err == nil || f.state.Operation.Stage != "restoring-terminals" {
		t.Fatal("expected the real committed recovery cut")
	}
	f.fault = ""
	f.childSettings = map[string]any{"collaborationMode": map[string]any{"mode": "public-child-canary"}}
	frozen, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := os.ReadFile(f.path + ".proof-0")
	if err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(f.path + ".journal")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.source.Socket, 0600); err != nil {
		t.Fatal(err)
	}
	epoch, err := session.SocketIdentity(f.source.Socket)
	if err != nil || epoch == f.source.SocketIdentity {
		t.Fatal("replacement epoch unavailable")
	}
	err = f.run()
	var mismatch *providerForkSettingsMismatch
	if !errors.As(err, &mismatch) || mismatch.Checkpoint != "committed-child-readonly" || mismatch.Participant != 0 || mismatch.Role != "lead" || mismatch.Differences[0].FrozenPresent || !mismatch.Differences[0].CurrentPresent {
		t.Fatal("committed refusal lost readonly precedence or exact location")
	}
	var diagnostic providerForkSettingsDiagnostic
	if _, err := readProviderForkJSON(f.path+providerForkSettingsEvidenceSuffix, &diagnostic); err != nil || !diagnostic.matches(f.source, providerForkDigest(frozen), epoch) || diagnostic.matches(f.source, providerForkDigest(frozen), f.source.SocketIdentity) {
		t.Fatal("committed child evidence used the frozen rather than admitted epoch")
	}
	if !reflect.DeepEqual(diagnostic.Mismatch.Differences[0].Current, f.childSettings["collaborationMode"]) || strings.Contains(mismatch.Error(), "public-child-canary") || len(f.settingsUpdates) != 0 || f.forks["one"] != 1 || f.forks["two"] != 1 || f.state.Active != "pool" {
		t.Fatal("readonly diagnostic changed settings, routing or native dispatch")
	}
	for path, before := range map[string][]byte{f.path: frozen, f.path + ".proof-0": proof, f.path + ".journal": journal} {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("committed diagnostic replaced immutable evidence")
		}
	}
}

func TestProviderForkChildSettingsDiagnosticAttribution(t *testing.T) {
	f := newForkProviderFixture(t)
	// Exercise the shared child verifier and caller annotation with a nonzero
	// member row. This is an attribution control, not a team recovery scenario.
	source := f.source
	p := &source.Participants[1]
	p.Current.Key.Member = "implementer0"
	if err := providerAtomicJSON(f.path, source); err != nil {
		t.Fatal(err)
	}
	frozen, err := readProviderForkJSON(f.path, &source)
	if err != nil {
		t.Fatal(err)
	}
	var effective map[string]any
	if err := f.client.Request(context.Background(), "thread/resume", map[string]any{"threadId": "two-child", "excludeTurns": true}, &effective); err != nil {
		t.Fatal(err)
	}
	effective["collaborationMode"] = map[string]any{"mode": "public-member-canary", "settings": []any{nil, true, float64(3)}}
	_, err = verifyProviderForkChild(context.Background(), f.client, *p, "two-child", "pool", effective, source.Socket, source.SocketIdentity, "saved-proof")
	err = providerForkAnnotateChildMismatch(err, 1, *p, false)
	var mismatch *providerForkSettingsMismatch
	if !errors.As(err, &mismatch) || mismatch.Checkpoint != "participant-child-readonly" || mismatch.Participant != 1 || mismatch.Role != "member" || mismatch.Differences[0].FrozenPresent {
		t.Fatal("member readonly/absent precedence or ordinal was lost")
	}
	retainProviderForkSettingsDiagnostic(f.path, source, providerForkDigest(frozen), source.SocketIdentity, err)
	var diagnostic providerForkSettingsDiagnostic
	if _, err := readProviderForkJSON(f.path+providerForkSettingsEvidenceSuffix, &diagnostic); err != nil || !diagnostic.matches(source, providerForkDigest(frozen), source.SocketIdentity) || !reflect.DeepEqual(diagnostic.Mismatch.Differences[0].Current, effective["collaborationMode"]) {
		t.Fatal("member diagnostic did not survive private typed serialization")
	}
	if strings.Contains(mismatch.Error(), "public-member-canary") || !strings.Contains(mismatch.Error(), "participant=1 role=member") || len(f.settingsUpdates) != 0 || f.forkRequests != 0 {
		t.Fatal("member diagnostic disclosed values or changed native work")
	}
	diagnostic.Mismatch.Differences[0].Key = "approvalPolicy"
	diagnostic.Mismatch.Differences[0].Frozen = source.Participants[1].Thread.Original["approvalPolicy"]
	diagnostic.Mismatch.Differences[0].FrozenPresent = true
	if diagnostic.matches(source, providerForkDigest(frozen), source.SocketIdentity) {
		t.Fatal("child validator accepted a source-only policy key")
	}
}

func TestProviderForkSavedRecoveryCollaboration(t *testing.T) {
	for _, mode := range []string{"restore", "unchanged-null", "already-empty"} {
		t.Run(mode, func(t *testing.T) {
			f := newForkProviderFixtureSettings(t, map[string]any{"collaborationMode": publicCollaborationMode("default", nil)}, true)
			f.nativeSettings, f.childReadFailure = true, "one-child"
			if err := f.run(); err == nil || f.journal().Participants[0].State != "known-child" || f.forks["one-member"] != 0 {
				t.Fatal("original real known-child cut unavailable")
			}
			f.childReadFailure = ""
			f.childSettings = map[string]any{"collaborationMode": publicCollaborationMode("plan", nil)}
			if mode == "unchanged-null" {
				f.childSettings["collaborationMode"] = publicCollaborationMode("default", nil)
			}
			if mode == "already-empty" {
				f.childSettings["collaborationMode"] = publicCollaborationMode("default", "")
			}
			frozen, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f.source.Socket, 0600); err != nil {
				t.Fatal(err)
			}
			if epoch, err := session.SocketIdentity(f.source.Socket); err != nil || epoch == f.source.SocketIdentity {
				t.Fatal("new endpoint epoch unavailable")
			}
			f.fault = "commit-lost"
			err = f.run()
			if err == nil || f.state.Operation.Stage != "restoring-terminals" {
				t.Fatalf("member settings did not reach original commit: %v", err)
			}
			if f.journal().Participants[1].Current.Key.Member != "implementer0" || f.journal().Participants[1].State != "verified" {
				t.Fatal("actual retained member was not verified")
			}
			wantUpdates := 0
			if mode == "restore" {
				wantUpdates = 1
				if len(f.settingsUpdates) != 1 || f.settingsUpdates[0]["threadId"] != "one-member-child" || f.settingsUpdates[0]["collaborationMode"].(map[string]any)["settings"].(map[string]any)["developer_instructions"] != "" {
					t.Fatal("member request did not encode explicit no-instructions")
				}
			}
			proof, err := os.ReadFile(f.path + ".proof-1")
			if err != nil {
				t.Fatal(err)
			}
			f.fault = ""
			if err := f.run(); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(f.path)
			afterProof, _ := os.ReadFile(f.path + ".proof-1")
			if !bytes.Equal(frozen, after) || !bytes.Equal(proof, afterProof) || len(f.settingsUpdates) != wantUpdates || f.forks["one"] != 1 || f.forks["one-member"] != 1 || f.forks["two"] != 1 || f.state.Active != "pool" || f.state.Operation.Phase != "applied" {
				t.Fatal("verified recovery rewrote source/proof/settings, reforked or lost routing")
			}
		})
	}
}

func TestProviderForkSavedRecoveryEpoch(t *testing.T) {
	for _, mode := range []string{"known", "verified", "known-commit-lost", "verified-commit-lost", "verified-title", "all-unattempted", "intent", "launch-refused", "epoch-race", "known-tier-null-default", "known-tier-default-null", "known-tier-drift"} {
		t.Run(mode, func(t *testing.T) {
			initialTier := any(nil)
			if mode == "known-tier-default-null" {
				initialTier = "default"
			}
			f := newForkProviderFixtureSettings(t, map[string]any{"serviceTier": initialTier})
			switch mode {
			case "verified", "verified-title", "verified-commit-lost":
				f.fault = "verified-crash"
			case "all-unattempted":
				f.fault = "reserve-lost"
			case "intent":
				f.fault = "intent-lost"
			default:
				f.childReadFailure = "one-child"
			}
			if err := f.run(); err == nil {
				t.Fatal("expected the original interruption")
			}
			snapshot, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatal(err)
			}
			proofs := map[string][]byte{}
			paths, err := filepath.Glob(f.path + ".proof-*")
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				proofs[path], err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := map[string]int{}
			for id, count := range f.forks {
				before[id] = count
			}
			f.fault, f.childReadFailure = "", ""
			if strings.HasPrefix(mode, "known-tier-") {
				if j := f.journal(); j.Participants[0].State != "known-child" || f.forks["one"] != 1 || f.forks["two"] != 0 {
					t.Fatal("tier recovery did not retain the actual known-child cut")
				}
				currentTier := any(nil)
				if mode == "known-tier-null-default" {
					currentTier = "default"
				} else if mode == "known-tier-drift" {
					currentTier = "flex"
				}
				f.observedSettings = map[string]any{"serviceTier": currentTier}
			}
			if mode == "verified-title" {
				f.fault = "title"
			}
			// Changing the real socket's ctime models the epoch predicate without
			// rewriting the captured source. The managed VM recreates the endpoint.
			if err := os.Chmod(f.source.Socket, 0600); err != nil {
				t.Fatal(err)
			}
			if epoch, err := session.SocketIdentity(f.source.Socket); err != nil || epoch == f.source.SocketIdentity {
				t.Fatal("socket epoch did not change")
			}
			reserve := f.callbacks.Reserve
			f.callbacks.Reserve = func(ctx context.Context, path, digest string) error {
				if mode == "launch-refused" {
					return errors.New("exact managed launch refused")
				}
				if err := reserve(ctx, path, digest); err != nil {
					return err
				}
				if mode == "epoch-race" {
					return os.Chmod(f.source.Socket, 0700)
				}
				return nil
			}
			if strings.HasSuffix(mode, "-commit-lost") {
				f.fault = "commit-lost"
				if err := f.run(); err == nil || f.state.Operation.Stage != "restoring-terminals" {
					t.Fatal("expected a lost commit acknowledgement on the replacement epoch", err)
				}
				paths, err := filepath.Glob(f.path + ".proof-*")
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range append(paths, f.path+".evidence", f.path+".verified") {
					proofs[path], err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				f.fault = ""
			}
			err = f.run()
			if mode == "known" || mode == "verified" || strings.HasSuffix(mode, "-commit-lost") || mode == "known-tier-null-default" || mode == "known-tier-default-null" {
				if err != nil {
					t.Fatal(err)
				}
				if f.state.Operation.Phase != "applied" || f.forks["one"] != 1 || f.forks["two"] != 1 {
					t.Fatal("saved recovery did not finish exact children")
				}
				if strings.HasSuffix(mode, "-commit-lost") {
					f.fault = "title" // Completed no-op must not inspect/repair later live history.
					if err := f.run(); err != nil {
						t.Fatal("completed original operation did not remain a no-op", err)
					}
					if f.forks["one"] != 1 || f.forks["two"] != 1 || len(f.names) != 0 {
						t.Fatal("completed no-op performed native effects")
					}
				}
			} else {
				if mode == "known-tier-drift" {
					var mismatch *providerForkSettingsMismatch
					if !errors.As(err, &mismatch) || mismatch.Checkpoint != "before-participants" || len(mismatch.Differences) != 1 || mismatch.Differences[0].Key != "serviceTier" || f.state.Active != "openai" {
						t.Fatal("nondefault drift escaped the source guard or changed routing")
					}
				}
				if err == nil {
					t.Fatal("invalid recovery was admitted")
				}
				if !reflect.DeepEqual(before, f.forks) || len(f.names) != 0 {
					t.Fatal("refusal replayed or repaired a child")
				}
			}
			if strings.HasPrefix(mode, "known-tier-") {
				if mode != "known-tier-drift" && f.state.Active != "pool" {
					t.Fatal("tier recovery did not preserve target routing")
				}
				var frozen providerForkSnapshot
				if _, err := readProviderForkJSON(f.path, &frozen); err != nil || frozen.OperationID != f.state.Operation.ID || frozen.SourcePackage != f.source.SourcePackage || f.journal().SourceSnapshotDigest != providerForkDigest(snapshot) {
					t.Fatal("tier recovery changed operation, package or immutable source proof")
				}
			}
			after, err := os.ReadFile(f.path)
			if err != nil || !bytes.Equal(snapshot, after) {
				t.Fatal("capture provenance changed")
			}
			for path, before := range proofs {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("saved verification was replaced")
				}
			}
		})
	}
}

func TestProviderForkStrictPreconditions(t *testing.T) {
	for _, invalid := range []string{"missing-environment", "wrong-environment", "missing-runtime-proof", "incomplete-roster", "wrong-source", "wrong-catalog", "changed-history"} {
		t.Run(invalid, func(t *testing.T) {
			f := newForkProviderFixture(t)
			switch invalid {
			case "missing-environment":
				f.source.Participants[0].Thread.Environment = nil
			case "wrong-environment":
				f.source.Participants[0].Thread.Environment["DEV_SESSION_SLUG"] = "foreign"
			case "missing-runtime-proof":
				f.callbacks.VerifyAuthority = nil
			case "incomplete-roster":
				f.source.Participants = f.source.Participants[:1]
			case "wrong-source":
				f.source.Root = "/foreign"
			case "wrong-catalog":
				f.source.CatalogDigest = strings.Repeat("f", 64)
			case "changed-history":
				f.source.Participants[0].History.Items = []json.RawMessage{json.RawMessage(`{"id":"changed"}`)}
			}
			if err := providerAtomicJSON(f.path, f.source); err != nil {
				t.Fatal(err)
			}
			if err := f.run(); err == nil {
				t.Fatal("invalid precondition admitted")
			}
			if len(f.forks) != 0 {
				t.Fatal("native fork occurred after invalid precondition")
			}
		})
	}
}

func TestProviderForkRejectsKnownWrongChildAndDescendantWork(t *testing.T) {
	for _, fault := range []string{"alias-child", "wrong-known-provider", "descendant-busy", "descendant-unknown"} {
		t.Run(fault, func(t *testing.T) {
			f := newForkProviderFixture(t)
			if fault == "wrong-known-provider" {
				f.childReadFailure = "one-child"
				if err := f.run(); err == nil {
					t.Fatal("lost known-child read succeeded")
				}
				f.childReadFailure = ""
			}
			f.fault = fault
			if err := f.run(); err == nil {
				t.Fatal("invalid child/descendant admitted")
			}
			if f.state.Active != "openai" {
				t.Fatal("invalid child/descendant changed routing")
			}
			if strings.HasPrefix(fault, "descendant-") {
				if len(f.forks) != 0 {
					t.Fatal("fork issued before descendant drain")
				}
			} else {
				if f.journal().Participants[0].State != "known-child" {
					t.Fatal("exact rejected child was discarded")
				}
				if f.forks["one"] != 1 || f.forks["two"] != 0 {
					t.Fatal("invalid child was retried or later participants forked")
				}
			}
		})
	}
}

func TestProviderForkUsesOriginalParentAfterWorkerReplacement(t *testing.T) {
	f := newForkProviderFixture(t)
	first, second := f.source.Participants[0], f.source.Participants[1]
	first.Thread.ID = "one-replacement"
	second.Thread.Cwd = first.Thread.Cwd
	f.source.Origins = []providerForkSource{first, second}
	f.fault = "descendant-busy" // The loaded leaf still names "one" as its parent.

	f.source.Participants = []providerForkSource{first}
	var readiness *providerForkCaptureReadiness
	err := recheckProviderForkTemporaryWork(context.Background(), f.client, f.source, f.root)
	if !errors.As(err, &readiness) || readiness.Reason != "source_active" {
		t.Fatalf("busy descendant of original parent did not hold its worker: %v", err)
	}

	f.source.Participants = []providerForkSource{second}
	if err := recheckProviderForkTemporaryWork(context.Background(), f.client, f.source, f.root); err != nil {
		t.Fatalf("descendant of another worker blocked the switch: %v", err)
	}
}

func TestProviderForkProvesIntermediateParentFromSealedHistory(t *testing.T) {
	f := newForkProviderFixture(t)
	first, second := f.source.Participants[0], f.source.Participants[1]
	first.Thread.ID = "replacement"
	first.Current.Key.RootThreadID, first.Current.Key.OriginalThreadID = "original", "original"
	second.Thread.Cwd = first.Thread.Cwd
	key := first.Current.Key
	dir := filepath.Join(f.root, "providers", f.source.Workspace)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	row := codexproviders.ConversationBinding{Member: "lead", ThreadID: "original", Provider: "openai"}
	var path string
	for i, child := range []string{"one", "replacement"} {
		op := fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012d", i)
		path = filepath.Join(dir, op+".snapshot.json.evidence")
		proof := codexproviders.BindingEvidence{Schema: 2, Workspace: f.source.Workspace, Root: f.root,
			Socket: f.source.Socket, OperationID: op, SnapshotDigest: strings.Repeat("a", 64),
			PreviousBindingRevision: uint64(i + 1), CommittedBindingRevision: uint64(i + 2),
			Participants: []codexproviders.BindingParticipant{{Key: key, OldThreadID: row.ThreadID,
				NewThreadID: child, OldProvider: row.Provider, NewProvider: row.Provider,
				PreviousOperationID: row.OperationID, PreviousEvidenceDigest: row.EvidenceDigest}}}
		data, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		row.ThreadID, row.OperationID, row.EvidenceDigest = child, op, fmt.Sprintf("%x", sha256.Sum256(data))
	}
	f.source.State.BindingRevision = 3
	f.source.State.Bindings[key.Slug] = codexproviders.SessionBinding{RootThreadID: key.RootThreadID, Incarnation: key.Incarnation, Revision: 3, Conversations: map[string]codexproviders.ConversationBinding{"original": row}}
	f.source.Origins = []providerForkSource{first, second}
	check := func(target providerForkSource) error {
		f.source.Participants = []providerForkSource{target}
		return recheckProviderForkTemporaryWork(context.Background(), f.client, f.source, f.root)
	}
	f.fault = "descendant-busy"
	var readiness *providerForkCaptureReadiness
	if err := check(first); !errors.As(err, &readiness) || readiness.Reason != "source_active" {
		t.Fatalf("busy descendant: %v", err)
	}
	if err := check(second); err != nil {
		t.Fatalf("unrelated descendant: %v", err)
	}
	f.fault = "descendant-idle"
	if err := check(first); err != nil {
		t.Fatalf("idle descendant: %v", err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := check(second); err == nil || !strings.Contains(err.Error(), "lineage is unproved") {
		t.Fatalf("accepted corrupted parent evidence: %v", err)
	}
}

func TestProviderForkRetainsDuplicateKnownReplyBeforeRefusal(t *testing.T) {
	f := newForkProviderFixture(t)
	f.fault = "duplicate-child"
	if err := f.run(); err == nil {
		t.Fatal("duplicate child committed")
	}
	j := f.journal()
	if j.Participants[0].State != "verified" || j.Participants[1].State != "known-child" || j.Participants[1].ChildThreadID != "one-child" {
		t.Fatal("exact duplicate reply was not durably retained")
	}
	if f.state.Active != "openai" || f.forks["one"] != 1 || f.forks["two"] != 1 {
		t.Fatal("duplicate reply changed routing or fork counts")
	}
}

func TestProviderForkRejectsPolicyObservationDrift(t *testing.T) {
	for _, fault := range []string{"changed-policy", "omit-policy-approvalPolicy", "omit-policy-approvalsReviewer", "omit-policy-sandbox", "omit-policy-runtimeWorkspaceRoots"} {
		t.Run(fault, func(t *testing.T) {
			f := newForkProviderFixture(t)
			f.fault = fault
			frozen, err := json.Marshal(f.source.Participants)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			err = withProviderForkLocks(ctx, f.authority, f.root, f.root, f.source.Sessions, func() error {
				return recheckProviderForkScope(ctx, f.client, f.source, f.root, f.authority, f.profile, f.callbacks.VerifyAuthority, f.source.SocketIdentity, "before-participants")
			})
			expected := "fork effective policy is incomplete"
			if fault == "changed-policy" {
				expected = "fork source effective settings changed"
			}
			if err == nil || !strings.HasPrefix(err.Error(), expected) {
				t.Errorf("policy observation error=%v; want %q", err, expected)
			}
			after, err := json.Marshal(f.source.Participants)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(frozen) {
				t.Error("recapture mutated frozen participant settings")
			}
			if err := f.run(); err == nil || !strings.HasPrefix(err.Error(), expected) {
				t.Errorf("transaction admitted changed/incomplete policy: %v", err)
			}
			if f.forkRequests != 0 || len(f.forks) != 0 {
				t.Errorf("policy drift issued %d fork requests", f.forkRequests)
			}
			if f.state.Active != "openai" {
				t.Error("policy drift published routing")
			}
		})
	}
}

func TestProviderForkSourceTierComparison(t *testing.T) {
	// Public providerTierMatches examples, exercised through protocol capture,
	// the persisted snapshot reader and the actual source recheck.
	for _, tc := range []struct {
		name                                string
		frozen, current                     any
		omitFrozen, omitCurrent, otherDrift bool
		wantDifference                      string
	}{
		{name: "tier_null_default", current: "default"},
		{name: "tier_default_null", frozen: "default"},
		{name: "tier_equal_nondefault", frozen: "flex", current: "flex"},
		{name: "tier_nondefault_changed", frozen: "flex", current: "priority", wantDifference: "serviceTier"},
		{name: "tier_default_nondefault", frozen: "default", current: "flex", wantDifference: "serviceTier"},
		{name: "tier_nondefault_default", frozen: "flex", current: "default", wantDifference: "serviceTier"},
		{name: "tier_wrong_type", current: false, wantDifference: "serviceTier"},
		{name: "tier_absent_null", omitFrozen: true},
		{name: "tier_null_absent", omitCurrent: true},
		{name: "tier_absent_default", omitFrozen: true, current: "default", wantDifference: "serviceTier"},
		{name: "tier_default_absent", frozen: "default", omitCurrent: true, wantDifference: "serviceTier"},
		{name: "tier_equivalent_other_drift", current: "default", otherDrift: true, wantDifference: "approvalPolicy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForkProviderFixtureSettings(t, map[string]any{"serviceTier": tc.frozen})
			if tc.omitFrozen {
				delete(f.source.Participants[0].Thread.Original, "serviceTier")
				if providerAtomicJSON(f.path, f.source) != nil {
					t.Fatal("absent snapshot fixture unavailable")
				}
			}
			var source providerForkSnapshot
			before, err := readProviderForkJSON(f.path, &source)
			if err != nil {
				t.Fatal("serialized source fixture unavailable")
			}
			f.observedSettings = map[string]any{"serviceTier": tc.current}
			if tc.omitCurrent {
				f.fault = "omit-policy-serviceTier"
			}
			if tc.otherDrift {
				f.observedSettings["approvalPolicy"] = "on-request"
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err = withProviderForkLocks(ctx, f.authority, f.root, f.root, source.Sessions, func() error {
				return recheckProviderForkScope(ctx, f.client, source, f.root, f.authority, f.profile, f.callbacks.VerifyAuthority, source.SocketIdentity, "before-participants")
			})
			if tc.wantDifference == "" {
				if err != nil {
					t.Fatal("equivalent source tier refused", err)
				}
			} else {
				var mismatch *providerForkSettingsMismatch
				if !errors.As(err, &mismatch) || len(mismatch.Differences) != 1 || mismatch.Differences[0].Key != tc.wantDifference {
					t.Fatal("actual guard reported the wrong settings differences")
				}
				if tc.wantDifference == "serviceTier" {
					d := mismatch.Differences[0]
					if d.FrozenPresent == tc.omitFrozen || d.CurrentPresent == tc.omitCurrent || !reflect.DeepEqual(d.Frozen, tc.frozen) || !reflect.DeepEqual(d.Current, tc.current) {
						t.Fatal("tier refusal changed original typed evidence")
					}
				}
			}
			after, err := os.ReadFile(f.path)
			if err != nil || !bytes.Equal(before, after) || f.forkRequests != 0 || f.state.Active != "openai" {
				t.Fatal("tier observation mutated snapshot, dispatch or routing")
			}
		})
	}
}

func TestProviderForkSettingsDiagnostic(t *testing.T) {
	for _, checkpoint := range []string{"before-participants", "between-participants", "final-recheck"} {
		t.Run(checkpoint, func(t *testing.T) {
			f := newForkProviderFixture(t)
			frozen, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatal("snapshot unavailable")
			}
			switch checkpoint {
			case "before-participants":
				f.fault = "changed-policy"
			case "between-participants":
				reserve := f.callbacks.Reserve
				f.callbacks.Reserve = func(ctx context.Context, path, digest string) error {
					if err := reserve(ctx, path, digest); err != nil {
						return err
					}
					if f.journal().Participants[0].State == "verified" {
						f.fault = "changed-policy"
					}
					return nil
				}
			case "final-recheck":
				f.settingsAfterLastChild = true
			}
			err = f.run()
			var mismatch *providerForkSettingsMismatch
			if !errors.As(err, &mismatch) || mismatch.Checkpoint != checkpoint || mismatch.Participant != 0 || mismatch.Role != "lead" || len(mismatch.Differences) != 1 {
				t.Fatal("actual guard lost checkpoint or participant")
			}
			diff := mismatch.Differences[0]
			if diff.Key != "approvalPolicy" || diff.Frozen != "never" || diff.Current != "on-request" || !diff.FrozenPresent || !diff.CurrentPresent || !strings.Contains(err.Error(), "changed=approvalPolicy:string/string evidence=available") {
				t.Fatal("actual settings mismatch lost exact private values or safe shapes")
			}
			if strings.Contains(err.Error(), "on-request") || strings.Contains(err.Error(), f.root) {
				t.Fatal("ordinary refusal exposed private values")
			}
			var diagnostic providerForkSettingsDiagnostic
			data, err := readProviderForkJSON(f.path+providerForkSettingsEvidenceSuffix, &diagnostic)
			if err != nil || len(data) > providerForkSettingsEvidenceLimit || !diagnostic.matches(f.source, providerForkDigest(frozen), f.source.SocketIdentity) {
				t.Fatal("private diagnostic lost validated source binding")
			}
			after, err := os.ReadFile(f.path)
			wantForks := map[string]int{"before-participants": 0, "between-participants": 1, "final-recheck": 2}[checkpoint]
			if err != nil || !bytes.Equal(frozen, after) || f.forkRequests != wantForks || f.state.Active != "openai" {
				t.Fatal("diagnostic changed frozen source, dispatch or routing")
			}
			// A second attempt cannot overwrite or adopt the first diagnostic.
			retainProviderForkSettingsDiagnostic(f.path, f.source, providerForkDigest(frozen), f.source.SocketIdentity, mismatch)
			retained, err := os.ReadFile(f.path + providerForkSettingsEvidenceSuffix)
			if err != nil || !bytes.Equal(data, retained) || mismatch.evidence != "unavailable" {
				t.Fatal("later attempt replaced or adopted first diagnostic")
			}
		})
	}
	t.Run("persisted_nested_policy", func(t *testing.T) {
		// Capture comes from the actual protocol client, then the real snapshot
		// writer/reader, before the same guard observes it through resume again.
		// Do not independently construct both sides of the equality check.
		f := newForkProviderFixtureSettings(t, map[string]any{
			"collaborationMode": map[string]any{"mode": "private-mode-canary", "settings": map[string]any{"nested": []any{true, float64(7), nil}}},
			"disabledPluginIds": []any{"private-plugin-canary"},
			"multiAgentMode":    false,
		})
		frozen, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal("snapshot unavailable")
		}
		var saved providerForkSnapshot
		if _, err := readProviderForkJSON(f.path, &saved); err != nil {
			t.Fatal("snapshot reader unavailable")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := recheckProviderForkScope(ctx, f.client, saved, f.root, f.authority, f.profile, f.callbacks.VerifyAuthority, saved.SocketIdentity, "before-participants"); err != nil {
			t.Fatal("persisted and recaptured nested policy differ")
		}
		f.observedSettings = map[string]any{"collaborationMode": map[string]any{"mode": "private-new-mode-canary", "settings": map[string]any{"nested": []any{false, float64(9), nil}}}, "disabledPluginIds": []any{}, "multiAgentMode": true}
		err = f.run()
		var mismatch *providerForkSettingsMismatch
		if !errors.As(err, &mismatch) || len(mismatch.Differences) != 3 || mismatch.evidence != "available" {
			t.Fatal("actual nested guard did not retain differences")
		}
		var diagnostic providerForkSettingsDiagnostic
		if _, err := readProviderForkJSON(f.path+providerForkSettingsEvidenceSuffix, &diagnostic); err != nil || !diagnostic.matches(saved, providerForkDigest(frozen), saved.SocketIdentity) {
			t.Fatal("nested evidence lost source binding")
		}
		for _, diff := range diagnostic.Mismatch.Differences {
			if !reflect.DeepEqual(diff.Frozen, saved.Participants[0].Thread.Original[diff.Key]) || !reflect.DeepEqual(diff.Current, f.observedSettings[diff.Key]) {
				t.Fatal("private typed values changed through serialization")
			}
		}
		after, err := os.ReadFile(f.path)
		if err != nil || !bytes.Equal(frozen, after) || f.forkRequests != 0 || f.state.Active != "openai" || strings.Contains(mismatch.Error(), "canary") {
			t.Fatal("typed diagnostic changed state or disclosed values")
		}
	})
	t.Run("capture_and_absent_null", func(t *testing.T) {
		f := newForkProviderFixture(t)
		f.observedSettings = map[string]any{"disabledPluginIds": nil}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := recheckProviderForkScope(ctx, f.client, f.source, f.root, f.authority, f.profile, f.callbacks.VerifyAuthority, f.source.SocketIdentity, "capture"); err != nil {
			t.Fatal("absent and null no longer have the original equality semantics")
		}
		f.observedSettings = map[string]any{"collaborationMode": map[string]any{"private-canary": []any{true, float64(7), nil}}}
		if os.Remove(f.path) != nil {
			t.Fatal("pre-snapshot control unavailable")
		}
		err := recheckProviderForkScope(ctx, f.client, f.source, f.root, f.authority, f.profile, f.callbacks.VerifyAuthority, f.source.SocketIdentity, "capture")
		var mismatch *providerForkSettingsMismatch
		if !errors.As(err, &mismatch) || mismatch.Checkpoint != "capture" || !strings.Contains(err.Error(), "collaborationMode:absent/object") || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("capture guard lost private nested type evidence")
		}
		retainProviderForkSettingsDiagnostic(f.path, providerForkSnapshot{}, "", "", err)
		if _, err := os.Lstat(f.path + providerForkSettingsEvidenceSuffix); !os.IsNotExist(err) {
			t.Fatal("pre-snapshot refusal invented a durable source proof")
		}
	})
	t.Run("bounds_serialization_and_write_failure", func(t *testing.T) {
		f := newForkProviderFixture(t)
		frozen, _ := os.ReadFile(f.path)
		for _, value := range []any{make(chan int), strings.Repeat("private-canary", providerForkSettingsEvidenceLimit)} {
			m := &providerForkSettingsMismatch{Checkpoint: "before-participants", Participant: 0, Role: "lead", Differences: []providerForkSettingsDifference{{Key: "collaborationMode", CurrentPresent: true, Current: value}}}
			retainProviderForkSettingsDiagnostic(f.path, f.source, providerForkDigest(frozen), f.source.SocketIdentity, m)
			if m.evidence != "unavailable" || strings.Contains(m.Error(), "private-canary") {
				t.Fatal("failed diagnostic changed refusal or leaked data")
			}
			if _, err := os.Lstat(f.path + providerForkSettingsEvidenceSuffix); !os.IsNotExist(err) {
				t.Fatal("incomplete or oversized diagnostic was published")
			}
		}
		if err := providerForkWriteFirstPrivate(filepath.Join(f.root, "missing", "diagnostic"), []byte("{}")); err == nil {
			t.Fatal("private write failure became success")
		}
		path := f.path + providerForkSettingsEvidenceSuffix
		if os.WriteFile(path, []byte("private-stale-canary"), 0600) != nil {
			t.Fatal("stale control unavailable")
		}
		if providerForkWriteFirstPrivate(path, []byte("{}")) == nil {
			t.Fatal("stale artifact was overwritten")
		}
	})
}

func TestProviderForkCaptureReadiness(t *testing.T) {
	for _, mode := range []string{"active", "unproved", "idle", "failed", "malformed", "identity", "rpc", "queue-idle", "queue-failed", "queue-malformed", "queue-rpc", "queue-late", "queue-saved"} {
		t.Run(mode, func(t *testing.T) {
			f := newForkProviderFixture(t)
			switch mode {
			case "active", "malformed", "identity":
				f.busy = "one"
			case "unproved", "failed":
				f.failedSource = true
				f.unprovedFailure = mode == "unproved"
			case "rpc":
				f.childReadFailure = "one"
			}
			if mode == "malformed" {
				f.fault = "malformed-source-status"
			}
			if mode == "identity" {
				f.fault = "source-cwd"
			}
			if strings.HasPrefix(mode, "queue-") {
				f.queueReads = 0
				f.queueMode = strings.TrimPrefix(mode, "queue-")
				if mode == "queue-idle" || mode == "queue-failed" || mode == "queue-saved" {
					f.queueMode = "queued"
				}
				f.failedSource = mode == "queue-failed"
			}
			err := requireProviderForkIdle(context.Background(), f.client, f.source.Participants[0].Thread)
			if mode == "queue-saved" {
				before, readErr := os.ReadFile(f.path)
				if readErr != nil {
					t.Fatal(readErr)
				}
				err = f.run()
				after, readErr := os.ReadFile(f.path)
				if err == nil || readErr != nil || !bytes.Equal(before, after) || f.forkRequests != 0 {
					t.Fatal("saved queue refusal changed source or dispatched native work")
				}
				return
			}
			var readiness *providerForkCaptureReadiness
			waiting := errors.As(err, &readiness)
			if mode == "active" || mode == "unproved" || mode == "queue-idle" || mode == "queue-failed" {
				want := map[string]string{"active": "source_active", "unproved": "source_unproved", "queue-idle": "source_queued", "queue-failed": "source_queued"}[mode]
				if !waiting || readiness.Reason != want {
					t.Fatalf("wrong capture disposition: %v", err)
				}
			} else if mode == "idle" || mode == "failed" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || waiting {
				t.Fatal("generic refusal became capture waiting")
			}
			if mode == "queue-late" && f.queueReads < 2 {
				t.Fatal("combined idle lost its second queue observation")
			}
			if f.forkRequests != 0 {
				t.Fatal("readiness observation forked")
			}
		})
	}
}

func TestProviderForkCommandProcess(t *testing.T) {
	if os.Getenv("DEV_WORKSPACE_TEST_FORK_COMMAND") != "1" {
		return
	}
	if phase := os.Getenv("FORK_TEST_WORKER_COMPLETION"); phase != "" {
		checks := 0
		path := filepath.Join(os.Getenv("DEV_WORKSPACES_STATE"), "providers", os.Getenv("FORK_TEST_WORKSPACE_NAME"), "fork-worker.lock")
		ready, err := providerForkWorkerCompleted(path, func() (bool, error) { checks++; return true, nil })
		if err != nil || phase != "held" && phase != "released" || ready != (phase == "released") || checks != map[string]int{"held": 0, "released": 1}[phase] {
			fmt.Fprintln(os.Stderr, "owning worker completion boundary failed", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("FORK_TEST_FAULT") == "commit-stderr-closed" {
		_ = os.Stderr.Close()
	}
	for n, arg := range os.Args {
		if arg == "--" {
			if err := run(os.Args[n+1:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(2)
}

type providerForkOperationError string

func (err providerForkOperationError) Error() string { return string(err) }

// The provider parent owns this existing inode through helper join and strict
// acknowledgement. Observe only its release, without waiting or creating a lock.
func providerForkWorkerCompleted(path string, check func() (bool, error)) (bool, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, providerForkOperationError("worker_lock_unavailable")
	}
	defer file.Close()
	owned := func(info os.FileInfo) bool {
		stat, ok := info.Sys().(*syscall.Stat_t)
		return ok && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && stat.Uid == uint32(os.Geteuid())
	}
	before, err := file.Stat()
	current, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !owned(before) || !owned(current) || !os.SameFile(before, current) {
		return false, providerForkOperationError("worker_lock_identity")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return false, nil
		}
		return false, providerForkOperationError("worker_lock_refused")
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	ready, checkErr := check()
	after, statErr := file.Stat()
	current, pathErr = os.Lstat(path)
	if checkErr != nil {
		return false, checkErr
	}
	if statErr != nil || pathErr != nil || !owned(after) || !owned(current) || !os.SameFile(before, after) || !os.SameFile(before, current) {
		return false, providerForkOperationError("worker_lock_identity")
	}
	return ready, nil
}

// A real Ruby parent owns worker/package admission while this already-compiled
// Go command invokes the exact copied package's real Ruby write dispatcher.
func TestProviderForkHostComposition(t *testing.T) {
	for _, fault := range []string{"public", "public-active-idle", "public-active-failed", "public-unproved-failed", "public-queued-idle", "public-queued-failed", "public-active-failed-cyber", "public-active-failed-usage", "public-active-failed-transient", "public-active-failed-capacity", "public-active-failed-unknown", "none", "applied-admission", "go-projectors", "go-continuation", "go-conflicting-child", "reserve-lost", "reserve-changed", "reserve-canceled", "reserve-unrelated", "intent-lost", "intent-journal-crash", "commit-lost", "commit-stderr-closed", "cancel-first", "intent-first", "capability-off", "capability-wrong"} {
		t.Run(fault, func(t *testing.T) {
			f := newForkProviderFixture(t)
			f.rawErrorInfo = manualProviderErrors[strings.TrimPrefix(fault, "public-active-failed-")]
			f.crossProcess = true
			for _, dir := range []string{"repos", "worktrees"} {
				if err := os.MkdirAll(filepath.Join(f.root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}

			ruby, err := exec.LookPath("ruby")
			if err != nil {
				t.Fatal(err)
			}
			bash, err := exec.LookPath("bash")
			if err != nil {
				t.Fatal(err)
			}
			repository, err := filepath.Abs("../../..")
			if err != nil {
				t.Fatal(err)
			}
			pkg := filepath.Join(f.root, "package")
			for _, dir := range []string{"bin", "libexec", "share/workspace-portal"} {
				if err := os.MkdirAll(filepath.Join(pkg, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			files, err := filepath.Glob(filepath.Join(repository, "libexec", "*.rb"))
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, filepath.Join(repository, "libexec/workspace-host"), filepath.Join(repository, "libexec/dev-session"))
			for _, path := range files {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pkg, "libexec", filepath.Base(path)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			contractBytes, err := os.ReadFile(filepath.Join(repository, "portal/internal/session/runtime-contract.json"))
			if err != nil {
				t.Fatal(err)
			}
			var contract map[string]any
			if err := json.Unmarshal(contractBytes, &contract); err != nil {
				t.Fatal(err)
			}
			if fault != "capability-off" {
				contract["codexProviderBindingStateSchema"] = 4
				contract["codexProviderForkTransitionPolicy"] = 2
			} else {
				delete(contract, "codexProviderBindingStateSchema")
				delete(contract, "codexProviderForkTransitionPolicy")
				delete(contract, "codexRuntimeAuthoritySchema")
			}
			if fault == "capability-wrong" {
				contract["codexProviderForkTransitionPolicy"] = 3
			}
			if err := providerAtomicJSON(filepath.Join(pkg, "share/workspace-portal/runtime-contract.json"), contract); err != nil {
				t.Fatal(err)
			}
			if fault == "applied-admission" {
				// Ruby sources are copied in their source layout above. The real
				// Runner resolves its contract from that layout, unlike workspace-host.
				contractDir := filepath.Join(pkg, "portal/internal/session")
				if err := os.MkdirAll(contractDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := providerAtomicJSON(filepath.Join(contractDir, "runtime-contract.json"), contract); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Join(pkg, "share/dev-workspace"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkg, "share/dev-workspace/package.json"), []byte(`{"schema":1,"activationEnvironmentAliases":[],"routerSocket":"/run/test-router.sock","userNamespace":"dev-workspaces","agent_teams":{"managed":false}}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkg, "bin/codex"), []byte("#!"+bash+"\necho 'codex-cli 0.172.0'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			portal := filepath.Join(pkg, "bin/workspace-portal")
			binaryData, err := os.ReadFile(binary)
			if err != nil {
				t.Fatal(err)
			}
			packagedBinary := filepath.Join(pkg, "libexec/portal-test")
			if err := os.WriteFile(packagedBinary, binaryData, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(portal, []byte("#!"+bash+"\nexec "+strconv.Quote(packagedBinary)+" -test.run=^TestProviderForkCommandProcess$ -- \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			hostScript := `$PROGRAM_NAME='fork-host-fixture'
load File.expand_path('../libexec/workspace-host',__dir__)
class ForkCompositionHost < DevWorkspaceHost::Host
 private
 # This fixture already doubles native startup. Actual managed marker/inventory
 # validation belongs to the Ruby owner and the opt-in selected-package case.
 def active_codex = File.join(package_root,'bin/codex')
 def registration_plan_for(entry,package:)
  raise 'fixture registration package changed' unless package==package_root
  {'package'=>package,'workspace'=>entry.fetch('root')}
 end
 def load_registration_marker(entry)
  {'package'=>package_root,'workspace'=>entry.fetch('root')}
 end
 def marker_matches_plan?(entry,marker,native,plan)
  expected={'package'=>package_root,'workspace'=>entry.fetch('root')}
  raise 'fixture managed launch changed' unless marker==expected && plan==expected && native==File.realpath(active_codex)
  true
 end
 # Terminal responses remain an explicit fixture double.
 def provider_fork_pause_sources(entry,op,path,digest)
  source,=provider_fork_proof(entry,op,path,digest)
  source.fetch('sessions').each { |slug| File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts 'paused:'+slug } }
 end
 def provider_private_server(*)
  yield '/fixture-models.sock'
 end
 def provider_helper(_entry,action,**)
  raise 'unexpected private helper' unless action=='models'
  [{'model'=>'fixture-model','displayName'=>'Fixture','supportedReasoningEfforts'=>[{'reasoningEffort'=>'low','description'=>'Low'}]}]
 end
 def provider_fork_write_command(entry,action,args)
  File.open(File.join(send(:provider_directory,entry),'request.lock'),File::RDWR|File::CREAT,0600) { |f| raise 'parent held request.lock' unless f.flock(File::LOCK_EX|File::LOCK_NB) }
  JSON.parse(ENV.fetch('FORK_TEST_LOCK_PATHS')).each { |path| File.open(path,File::RDWR) { |f| raise 'runtime/team lock escaped writer callback' if f.flock(File::LOCK_EX|File::LOCK_NB) } }
  File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts args.last }
  super
 end
 def provider_fork_prepare_origins(entry,op,path,digest)
  %w[manifest authority].each { |kind| provider_fork_project(entry,op,path,digest,'one',kind) {}; provider_fork_project(entry,op,path,digest,'two',kind) {} }
  provider_fork_cancel(entry,op,path,digest) if ENV['FORK_TEST_FAULT']=='cancel-first'
 end
 def provider_fork_finish_projections(entry,op,verified_path,verified_digest)
  verified,=provider_fork_proof(entry,op,verified_path,verified_digest,verified:true)
  path=verified_path.delete_suffix('.verified');digest=verified.fetch('sourceSnapshotDigest')
  source,=provider_fork_proof(entry,op,path,digest)
  source.fetch('sessions').each { |slug| provider_fork_project(entry,op,path,digest,slug,'authority') { File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts 'authority:'+slug } } }
  journal,=provider_fork_journal(entry,op,source,digest)
  if ENV['FORK_TEST_FAULT']=='go-continuation' && !File.exist?(ENV.fetch('FORK_TEST_ONCE'))
   path=ENV.fetch('FORK_TEST_RECOVERY_PATH');record=JSON.parse(File.read(path));record['continuation']={'request_id'=>'original-input','prompt'=>false};atomic_private_file(path,JSON.generate(record));File.write(ENV.fetch('FORK_TEST_ONCE'),'late-continuation')
  end
  return unless journal.fetch('projections').values.all? { |p| p['recovery'] }
  source.fetch('sessions').each { |slug| provider_fork_project(entry,op,path,digest,slug,'terminal') { File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts 'terminal:'+slug } } }
  if ENV['FORK_TEST_FAULT']=='applied-admission'
   raise 'applied-boundary assignment proof failed' unless system(File.join(package_root,'bin/assignment-proof'),'held')
  end
 end
 def provider_fork_reserve(*)
  result=super
  if ENV['FORK_TEST_FAULT'].start_with?('reserve-') && !File.exist?(ENV.fetch('FORK_TEST_ONCE'))
   File.write(ENV.fetch('FORK_TEST_ONCE'),'lost');raise DevWorkspaceHost::Error,'lost reserve acknowledgement'
  end
  result
 end
 def provider_fork_first_intent(entry,op,path,digest)
  begin
   result=super
  rescue DevWorkspaceHost::Error
   if ENV['FORK_TEST_FAULT']=='intent-journal-crash'
    begin; provider_fork_cancel(entry,op,path,digest);raise 'preparing state admitted cancellation after intent';rescue DevWorkspaceHost::Error => e;raise unless e.message.include?('intent cutoff');end
    File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts 'cancel-refused-preparing' }
   end
   raise
  end
  exit! 23 if ENV['FORK_TEST_FAULT']=='intent-lost'
  if ENV['FORK_TEST_FAULT']=='intent-first'
   begin; provider_fork_cancel(entry,op,path,digest);raise 'intent admitted cancellation';rescue DevWorkspaceHost::Error => e;raise unless e.message.include?('intent cutoff');end
  end
  result
 end
 def atomic_private_file(path,data)
  super
  parsed=JSON.parse(data)
  if ENV['FORK_TEST_FAULT']=='intent-journal-crash' && path.end_with?('.journal') && parsed['stage']=='forking'
   raise DevWorkspaceHost::Error,'intent persisted before state stage'
  end
  if %w[commit-lost commit-stderr-closed].include?(ENV['FORK_TEST_FAULT']) && path.end_with?('/state.json') && parsed.dig('operation','stage')=='restoring-terminals' && !File.exist?(ENV.fetch('FORK_TEST_ONCE'))
   warn 'public-writer-stderr-sentinel'
   File.write(ENV.fetch('FORK_TEST_ONCE'),'lost');raise DevWorkspaceHost::Error,'collective state committed before acknowledgement'
  end
 end
end
begin
 exit ForkCompositionHost.new(err:File.open(ENV.fetch('FORK_TEST_TRACE')+'.error','a')).run('workspace-host',ARGV)
rescue StandardError => e
 File.open(ENV.fetch('FORK_TEST_TRACE')+'.error','a') { |f| f.puts e.full_message };raise
end
`
			if err := os.WriteFile(filepath.Join(pkg, "bin/workspace-host"), []byte("#!"+ruby+"\n"+hostScript), 0700); err != nil {
				t.Fatal(err)
			}
			profile := filepath.Join(f.root, "profile")
			if err := os.Symlink(pkg, profile); err != nil {
				t.Fatal(err)
			}
			socket := f.source.Socket
			name := filepath.Base(filepath.Dir(socket))
			runtimeRoot := filepath.Dir(filepath.Dir(socket))
			f.authority = filepath.Join(filepath.Dir(socket), "authority")
			if err := os.MkdirAll(f.authority, 0700); err != nil {
				t.Fatal(err)
			}
			// Move the immutable source into the host's exact per-operation namespace.
			directory := filepath.Join(f.root, "providers", name)
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			f.path = filepath.Join(directory, f.source.OperationID+".snapshot.json")
			f.source.Workspace = name
			f.source.State.Workspace = name
			f.source.State.Operation.Snapshot = f.path
			f.source.SourcePackage = pkg
			catalogPath := filepath.Join(f.root, "catalog.json")
			if err := providerAtomicJSON(catalogPath, f.catalog); err != nil {
				t.Fatal(err)
			}
			catalog, err := codexproviders.ReadCatalog(catalogPath)
			if err != nil {
				t.Fatal(err)
			}
			f.catalog = catalog
			f.source.CatalogDigest = catalog.Digest
			f.source.State.Operation.CatalogDigest = catalog.Digest
			for n, p := range f.source.Participants {
				a := session.RuntimeAuthority{Schema: 1, State: "ready", Slug: p.Current.Key.Slug, Workspace: f.root, TmuxSocket: filepath.Join(filepath.Dir(socket), "tmux.sock"), TmuxSessionID: fmt.Sprintf("$%d", n+1), TmuxIdentity: p.Current.Key.Incarnation, CodexThreadID: p.Thread.ID, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
				if err := providerAtomicJSON(filepath.Join(f.authority, a.Slug+".json"), a); err != nil {
					t.Fatal(err)
				}
				f.source.Participants[n].Current.BindingRequired = false
				f.source.Participants[n].Current.ExpectedRevision = 0
			}
			tmux := `require 'json'
a=Dir[File.join(ENV.fetch('FORK_TEST_AUTHORITY'),'*.json')].map { |p| JSON.parse(File.read(p)) }.find { |a| a['tmux_session_id']+':'==ARGV[ARGV.index('-t')+1] }
raise 'unknown tmux fixture target' unless a
puts [a['tmux_session_id'],a['slug'],'1',a['slug'],a['workspace'],a['slug'],a['tmux_socket'],a['codex_thread_id'],a['codex_socket_path'],a['codex_client_version'],'%1',a['tmux_identity']].join("\t")
`
			if err := os.WriteFile(filepath.Join(pkg, "bin/tmux"), []byte("#!"+ruby+"\n"+tmux), 0700); err != nil {
				t.Fatal(err)
			}
			if fault == "applied-admission" {
				// Use ordinary creation-ready tracking, as the assignment fixture does.
				// Native terminal startup remains doubled by this composition fixture.
				for _, slug := range f.source.Sessions {
					path := filepath.Join(f.root, "work", slug, "portal.yml")
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, append(data, []byte("creation:\n  state: ready\n")...), 0600); err != nil {
						t.Fatal(err)
					}
				}
				assignment := `load File.expand_path('../libexec/dev-session',__dir__)
require 'stringio'
root=ENV.fetch('DEV_WORKSPACES_STATE');slug='one';trace=ENV.fetch('FORK_TEST_TRACE')+'.assignment'
capture=Object.new
capture.define_singleton_method(:capture) do |argv,input:nil|
 raise 'assignment forwarded more than once' if File.exist?(trace)
 File.write(trace,JSON.generate({'argv'=>argv,'input'=>input}),mode:'w',perm:0600)
 ['', '', nil]
end
environment=ENV.to_h.slice('DEV_WORKSPACES_STATE','DEV_WORKSPACES_PROFILE','DEV_WORKSPACES_CODEX_PROVIDERS','PATH').merge('DEV_WORKSPACE_NAME'=>ENV.fetch('FORK_TEST_WORKSPACE_NAME'),DevSession::ENV_EXPECTED_ROOT_THREAD_ID=>slug)
raise 'owning worker completion observation failed' unless system({'FORK_TEST_WORKER_COMPLETION'=>ARGV.fetch(0)},File.join(File.dirname(__dir__),'libexec/portal-test'),'-test.run=^TestProviderForkCommandProcess$')
runner=DevSession::Runner.new(workspace:root,authority_dir:ENV.fetch('FORK_TEST_AUTHORITY'),codex_socket:ENV.fetch('FORK_TEST_SOCKET'),tmux:Object.new,portal_command:[File.join(File.dirname(__dir__),'bin/workspace-portal')],command_runner:capture,env:environment,out:StringIO.new,err:StringIO.new)
lock=runner.send(:session_lock_file,slug)
raise 'assignment used another lock path' unless JSON.parse(ENV.fetch('FORK_TEST_LOCK_PATHS')).first==lock
stat=File.stat(lock);identity=[stat.dev,stat.ino]
state=WorkspaceProviderAdmission.binding_state(environment,root,ENV.fetch('FORK_TEST_SOCKET'))
journal=JSON.parse(File.read(state.fetch('operation').fetch('snapshot')+'.journal'))
raise 'completion observer not ready' unless state.dig('operation','phase')=='applied' && journal.fetch('projections').values.all? { |p| p.values.all? }
options={action:'assign',from:'lead',to:'implementer0',message:'Synthetic post-switch assignment',message_id:'d'*32}
if ARGV.fetch(0)=='held'
 JSON.parse(ENV.fetch('FORK_TEST_LOCK_PATHS')).each do |path|
  File.open(path,File::RDWR) { |f| raise 'callback released runtime/team exclusion early' if f.flock(File::LOCK_EX|File::LOCK_NB) }
 end
 # The callback owns EX until this subprocess returns. Observe the actual
 # waiting boundary, then cancel this predispatch attempt so the callback can
 # finish. The Ruby assignment tests exercise blocking through owner release.
 waiting=Class.new(StandardError)
 runner.define_singleton_method(:lifecycle_access_waiting) { |_| raise waiting }
 begin
  runner.team(slug,**options)
  raise 'applied observation admitted assignment while callback owned EX'
 rescue waiting
  raise 'waiting assignment forwarded its message' if File.exist?(trace)
 end
 File.write(trace+'.held',JSON.generate(identity),mode:'w',perm:0600)
elsif ARGV.fetch(0)=='released'
 raise 'held-boundary proof missing or inode changed' unless JSON.parse(File.read(trace+'.held'))==identity && !File.exist?(trace)
 raise 'assignment result changed' unless runner.team(slug,**options)==''
 forwarded=JSON.parse(File.read(trace));argv=forwarded.fetch('argv')
 raise 'assignment identity or message changed' unless forwarded.fetch('input')==options.fetch(:message) && argv.fetch(argv.index('--message-id')+1)==options.fetch(:message_id) && argv.fetch(argv.index('--root-thread-id')+1)==slug
else
 raise 'unknown assignment proof phase'
end
`
				if err := os.WriteFile(filepath.Join(pkg, "bin/assignment-proof"), []byte("#!"+ruby+"\n"+assignment), 0700); err != nil {
					t.Fatal(err)
				}
			}
			state := f.source.State
			op := *state.Operation
			op.Phase = "waiting"
			op.Stage = "accepted"
			op.Snapshot = ""
			state.Operation = &op
			state.Schema = 2
			state.BindingRevision = 0
			state.Bindings = nil
			stateBytes, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			f.source.PreviousStateDigest = providerForkDigest(stateBytes)
			if err := providerAtomicJSON(filepath.Join(directory, "state.json"), state); err != nil {
				t.Fatal(err)
			}
			portalRecords := userstate.WorkspaceDirectory(f.root, "portal", f.root)
			if err := os.MkdirAll(portalRecords, 0700); err != nil {
				t.Fatal(err)
			}
			for n, p := range f.source.Participants {
				key := p.Current.Key
				settings := userstate.DeferredSettings{Slug: key.Slug, Root: key.RootThreadID, Thread: p.Thread.ID, Model: "fixture-model", Effort: "low", Mode: "plan"}
				activity := codex.ActivitySnapshot{ThreadID: p.Thread.ID, Scope: "thread", CurrentState: "idle", SentMessages: 3, ReceivedMessages: 4, TotalToolCalls: 5, WorkingMS: 11, WaitingMS: 13, BetweenTurnsMS: 17, CountsComplete: true, CoverageComplete: true}
				for kind, value := range map[string]any{"next-settings": settings, "activity-final": activity} {
					sum := sha256.Sum256([]byte(p.Thread.ID))
					if err := providerAtomicJSON(filepath.Join(portalRecords, kind+"-"+hex.EncodeToString(sum[:])+".json"), value); err != nil {
						t.Fatal(err)
					}
				}
				records, err := web.FreezeProviderForkBrowserRecords(f.root, f.root, key.Slug, key.RootThreadID, p.Thread.ID)
				if err != nil {
					t.Fatal(err)
				}
				f.source.Participants[n].BrowserRecords = &records
				if err := (session.RecoveryStore{Root: f.root, Workspace: f.root}).Update(context.Background(), key.Slug, func(record *session.Recovery) error {
					*record = session.Recovery{Schema: 1, Workspace: f.root, Slug: key.Slug, ThreadID: key.RootThreadID, SocketPath: socket, SocketIdentity: f.source.SocketIdentity, Automatic: true, ActiveThreads: []string{p.Thread.ID}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "go-conflicting-child" {
				sum := sha256.Sum256([]byte("one-child"))
				if err := providerAtomicJSON(filepath.Join(portalRecords, "next-settings-"+hex.EncodeToString(sum[:])+".json"), userstate.DeferredSettings{Slug: "one", Root: "one", Thread: "one-child", Model: "conflicting", Effort: "high"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := providerAtomicJSON(f.path, f.source); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(fault, "public") {
				if err := os.Remove(f.path); err != nil {
					t.Fatal(err)
				}
				state.Operation = nil
				if err := providerAtomicJSON(filepath.Join(directory, "state.json"), state); err != nil {
					t.Fatal(err)
				}
			}
			trace := filepath.Join(f.root, "callback-trace")
			config := filepath.Join(f.root, "registry.json")
			locks := []string{}
			for _, slug := range f.source.Sessions {
				locks = append(locks, filepath.Join(f.authority, slug+".lock"), filepath.Join(userstate.WorkspaceDirectory(f.root, "codex-teams", f.root), slug+".operation.lock"))
			}
			lockJSON, _ := json.Marshal(locks)
			recoveryHash := sha256.Sum256([]byte(f.root))
			env := append(os.Environ(), "DEV_WORKSPACE_TEST_FORK_COMMAND=1", "DEV_WORKSPACES_CONFIG="+config, "DEV_WORKSPACES_STATE="+f.root, "DEV_WORKSPACES_PROFILE="+profile, "DEV_WORKSPACES_RUNTIME_DIR="+runtimeRoot, "DEV_WORKSPACES_CODEX_PROVIDERS="+catalogPath, "FORK_TEST_AUTHORITY="+f.authority, "FORK_TEST_LOCK_PATHS="+string(lockJSON), "FORK_TEST_TRACE="+trace, "FORK_TEST_ONCE="+filepath.Join(f.root, "fault-once"), "FORK_TEST_FAULT="+fault, "FORK_TEST_RECOVERY_PATH="+filepath.Join(f.root, "session-recovery", hex.EncodeToString(recoveryHash[:]), "one.json"), "FORK_TEST_SOCKET="+socket, "PATH="+filepath.Join(pkg, "bin")+":"+os.Getenv("PATH"))
			parent := `load File.join(ARGV.shift,'libexec/workspace-host')
root,name,source=ARGV
class PublicForkEntry < DevWorkspaceHost::Host
 private
 def active_codex = File.join(send(:package_root),'bin/codex')
 def system!(*args)
  expected=['systemctl','--user','enable','--no-reload','--now',"workspace-codex-provider@#{ENV.fetch('FORK_TEST_WORKSPACE_NAME')}.service"]
  raise 'unexpected supervisor call' unless args==expected
  File.open(ENV.fetch('FORK_TEST_TRACE'),'a') { |f| f.puts 'supervisor-double' }
 end
 def provider_worker_pause = throw(:worker_stopped)
end
h=ENV['FORK_TEST_FAULT'].start_with?('public') ? PublicForkEntry.new : DevWorkspaceHost::Host.new
registry=h.send(:registry)
registry.register(name:name,root:root,hostname:'fixture.example.test',aliases:[],replace:false) unless registry.find(name)
entry=registry.find(name)
if ENV['FORK_TEST_FAULT'].start_with?('public')
 h.send(:provider_command,['request',name,'pool',File.basename(source,'.snapshot.json')])
 catch(:worker_stopped) { h.send(:run_provider_worker,[name]) }
else
 operation=JSON.parse(File.read(source)).fetch('state').fetch('operation')
 h.send(:provider_fork_run_helper,entry,operation)
end
`
			invoke := func() ([]byte, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, ruby, "-e", parent, pkg, f.root, name, f.path)
				cmd.Env = append(env, "FORK_TEST_WORKSPACE_NAME="+name)
				return cmd.CombinedOutput()
			}
			if strings.HasPrefix(fault, "public-active") {
				f.busy = "one"
			}
			if fault == "public-unproved-failed" {
				f.failedSource, f.unprovedFailure = true, true
			}
			if strings.HasPrefix(fault, "public-queued-") {
				f.queueReads = 0
				f.queueMode = "queued"
				f.failedSource = fault == "public-queued-failed"
				if f.failedSource {
					f.rawErrorInfo = "cyberPolicy"
				}
			}
			var monitorPath string
			var monitorBytes []byte
			recoveries := session.RecoveryStore{Root: f.root, Workspace: f.root}
			if fault == "public" {
				monitorPath, monitorBytes = retainUnsubmittedProviderMonitor(t, f)
				if err := recoveries.Update(context.Background(), "one", func(record *session.Recovery) error {
					record.ActiveThreads = append(record.ActiveThreads, "utility")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			output, runErr := invoke()
			if monitorPath != "" {
				current, err := os.ReadFile(monitorPath)
				if err != nil || !bytes.Equal(current, monitorBytes) {
					t.Fatal("provider fork changed the original monitor record", err)
				}
			}
			if strings.HasPrefix(fault, "public-") {
				if runErr != nil {
					t.Fatalf("capture waiting escaped worker: %v\n%s", runErr, output)
				}
				statePath := filepath.Join(directory, "state.json")
				waitingBytes, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				var waiting codexproviders.State
				if json.Unmarshal(waitingBytes, &waiting) != nil || waiting.Operation.ID != f.source.OperationID || waiting.Operation.Phase != "waiting" || waiting.Operation.Stage != "draining" || len(waiting.Operation.Blockers) != 1 || f.forkRequests != 0 {
					t.Fatal("capture refusal lost same-operation waiting feedback or dispatched native work")
				}
				if fault == "public-unproved-failed" && !strings.Contains(waiting.Operation.Blockers[0], "held") {
					t.Fatal("unproved readiness presented as active work")
				}
				if strings.HasPrefix(fault, "public-queued-") && (!strings.Contains(waiting.Operation.Blockers[0], "queue") || f.queueReads == 0) {
					t.Fatal("queued source lost its specific same-operation blocker")
				}
				if paths, _ := filepath.Glob(f.path + "*"); len(paths) != 0 {
					t.Fatal("capture refusal created fork evidence")
				}
				f.mu.Lock()
				f.busy, f.unprovedFailure = "", false
				f.failedSource = fault != "public-active-idle" && fault != "public-queued-idle"
				f.queueMode = "" // The fixture clears independently; the switch never drains it.
				f.mu.Unlock()
				output, runErr = invoke()
			}
			if fault == "commit-lost" && (!strings.Contains(string(output), "public-writer-stderr-sentinel") || !strings.Contains(string(output), "fork writer commit acknowledgement failed: exit status 1")) {
				t.Fatal("failed writer lost stderr or changed its original categorical exit error")
			}
			if strings.HasPrefix(fault, "public") || fault == "none" || fault == "applied-admission" || fault == "intent-first" || fault == "go-projectors" {
				if runErr != nil {
					data, _ := os.ReadFile(trace + ".error")
					t.Fatalf("composition: %v\n%s\ncallback: %s", runErr, output, data)
				}
			} else {
				if runErr == nil {
					t.Fatal("fault composition succeeded")
				}
			}
			if fault == "applied-admission" {
				// invoke has joined the helper, including its final state read and
				// deferred runtime/team unlocks. Only now forward the same request.
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, filepath.Join(pkg, "bin/assignment-proof"), "released")
				cmd.Env = append(env, "FORK_TEST_WORKSPACE_NAME="+name)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("post-release assignment: %v\n%s", err, output)
				}
				t.Log("applied and complete projections observed inside final Commit: assignment reached wait boundary without forwarding; helper joined: same-inode same-ID assignment forwarded once")
			}
			if fault == "capability-off" || fault == "capability-wrong" {
				if f.forkRequests != 0 {
					t.Fatal("disabled capability forked")
				}
				data, _ := os.ReadFile(filepath.Join(directory, "state.json"))
				if !reflect.DeepEqual(data, stateBytes) {
					t.Fatal("disabled capability wrote state")
				}
				return
			}
			data, err := os.ReadFile(filepath.Join(directory, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			current, err := codexproviders.DecodeBindingState(data, name, f.root, socket, catalog)
			if err != nil {
				t.Fatal(err)
			}
			if f.rawErrorInfo != nil {
				var captured providerForkSnapshot
				if _, err := readProviderForkJSON(f.path, &captured); err != nil {
					t.Fatal(err)
				}
				if captured.State.Operation.Automatic != nil || current.Operation.ID != f.source.OperationID || current.Operation.Phase != "applied" || f.forkRequests != 2 || f.forks["one"] != 1 || f.forks["two"] != 1 {
					t.Fatal("manual provider error required automatic enrollment, changed operation or replayed a fork")
				}
				found := false
				for _, p := range captured.Participants {
					if p.Thread.ID != "one" {
						continue
					}
					var turn struct {
						Error map[string]any `json:"error"`
					}
					if len(p.History.Turns) != 1 || json.Unmarshal(p.History.Turns[0], &turn) != nil || !reflect.DeepEqual(turn.Error, map[string]any{"message": "synthetic provider error", "codexErrorInfo": f.rawErrorInfo}) {
						t.Fatal("manual whole-session capture lost the raw provider error")
					}
					found = true
				}
				if !found {
					t.Fatal("manual failed source missing from whole-session capture")
				}
			}
			if fault == "go-continuation" || fault == "go-conflicting-child" {
				if current.Operation.Phase != "recovery-required" || current.Bindings["one"].Conversations["one"].ThreadID != "one-child" {
					callbackError, _ := os.ReadFile(trace + ".error")
					t.Fatalf("Go projection failure lost committed route: %v\n%s\ncallback: %s", runErr, output, callbackError)
				}
				traceBytes, _ := os.ReadFile(trace)
				if strings.Contains(string(traceBytes), "terminal:") {
					t.Fatal("terminal ran before Go projection completion")
				}
				if fault == "go-conflicting-child" {
					return
				}
				if err := (session.RecoveryStore{Root: f.root, Workspace: f.root}).Update(context.Background(), "one", func(record *session.Recovery) error { record.Continuation = nil; return nil }); err != nil {
					t.Fatal(err)
				}
				output, runErr = invoke()
				if runErr != nil {
					t.Fatalf("effect-before-flag recovery: %v %s", runErr, output)
				}
				data, _ = os.ReadFile(filepath.Join(directory, "state.json"))
				current, err = codexproviders.DecodeBindingState(data, name, f.root, socket, catalog)
				if err != nil {
					t.Fatal(err)
				}
			}
			if fault == "reserve-changed" || fault == "reserve-canceled" || fault == "reserve-unrelated" {
				mutate := `load File.join(ARGV.shift,'libexec/workspace-host')
name,source,fault=ARGV
h=DevWorkspaceHost::Host.new;entry=h.send(:registry).find(name);proof=JSON.parse(File.read(source));op=proof.fetch('operationId');digest=Digest::SHA256.file(source).hexdigest
if fault=='reserve-canceled'
 h.send(:provider_fork_cancel,entry,op,source,digest)
else
 h.send(:provider_locked,entry) do
  state,_=h.send(:provider_fork_state,entry)
  h.send(:provider_fork_binding_write_allowed!,state)
  if fault=='reserve-changed';state['bindings']['one']['incarnation']='d'*64
  else
   state['bindingRevision']+=1
   state['bindings']['other']={'rootThreadId'=>'other','incarnation'=>'e'*64,'revision'=>state['bindingRevision'],'conversations'=>{'other'=>{'member'=>'lead','threadId'=>'other','provider'=>'openai'}}}
  end
  h.send(:provider_write_state,entry,state)
 end
end
`
				command := exec.Command(ruby, "-e", mutate, pkg, name, f.path, fault)
				command.Env = env
				if out, err := command.CombinedOutput(); err != nil {
					t.Fatalf("mutate reservation: %v %s", err, out)
				}
				if fault != "reserve-unrelated" {
					if out, err := invoke(); err == nil || f.forkRequests != 0 {
						t.Fatalf("changed/canceled reservation advanced: %v %s", err, out)
					}
					return
				}
			}
			if fault == "reserve-lost" || fault == "reserve-unrelated" || fault == "commit-lost" || fault == "commit-stderr-closed" {
				seal, _ := os.ReadFile(f.path + ".evidence")
				output, runErr = invoke()
				if runErr != nil {
					t.Fatalf("original-operation recovery: %v\n%s", runErr, output)
				}
				if fault == "commit-lost" || fault == "commit-stderr-closed" {
					again, _ := os.ReadFile(f.path + ".evidence")
					if !reflect.DeepEqual(seal, again) {
						t.Fatal("seal changed on recovery")
					}
				}
				data, _ = os.ReadFile(filepath.Join(directory, "state.json"))
				current, err = codexproviders.DecodeBindingState(data, name, f.root, socket, catalog)
				if err != nil {
					t.Fatal(err)
				}
			}
			if fault == "intent-journal-crash" {
				traceBytes, _ := os.ReadFile(trace)
				if !strings.Contains(string(traceBytes), "cancel-refused-preparing") {
					t.Fatal("journal-first crash did not prove cancellation refusal")
				}
			}
			if fault == "intent-lost" || fault == "intent-journal-crash" {
				if f.forkRequests != 0 {
					t.Fatal("lost first-intent acknowledgement dispatched native fork")
				}
				_, err = invoke()
				if err == nil || f.forkRequests != 0 {
					t.Fatal("unknown intent replayed")
				}
				return
			}
			if fault == "cancel-first" {
				if f.forkRequests != 0 || current.Operation.Phase != "canceled" {
					t.Fatal("canceled reservation dispatched fork")
				}
				return
			}
			if fault == "reserve-unrelated" && current.Bindings["other"].Conversations["other"].ThreadID != "other" {
				t.Fatal("unrelated reservation registration was overwritten")
			}
			if current.Active != "pool" || current.Operation.Phase != "applied" || current.Operation.Stage != "restoring-terminals" || current.Bindings["one"].Conversations["one"].ThreadID != "one-child" || current.Bindings["two"].Conversations["two"].ThreadID != "two-child" || f.forks["one"] != 1 || f.forks["two"] != 1 {
				t.Fatalf("collective composition incomplete: %s /%v", data, f.forks)
			}
			for _, slug := range []string{"one", "two"} {
				wantGrants := []string{}
				if fault == "public" && slug == "one" {
					wantGrants = []string{"utility"}
				}
				record, err := recoveries.Load(slug)
				if err != nil || !record.Automatic || record.ThreadID != slug || !reflect.DeepEqual(record.ActiveThreads, wantGrants) {
					t.Fatal("recovery preference/origin/grants changed", record, err)
				}
				records, err := web.FreezeProviderForkBrowserRecords(f.root, f.root, slug, slug, slug+"-child")
				if err != nil || records.NextSettings == nil || records.NextSettings.Mode != "plan" || records.ActivityFinal == nil || records.ActivityFinal.WorkingMS != 11 {
					t.Fatal("actual child records were not projected", records, err)
				}
				original, err := web.FreezeProviderForkBrowserRecords(f.root, f.root, slug, slug, slug)
				if err != nil || original.NextSettings == nil || original.NextSettings.Thread != slug || original.ActivityFinal.ThreadID != slug {
					t.Fatal("original records were changed", original, err)
				}
			}
		})
	}
}

// Exercise pagination and both persistence directions beyond the former 16 MiB
// ceiling. No history may be truncated to make a provider switch fit.
func TestProviderForkLargeHistorySnapshot(t *testing.T) {
	const pages = 17
	payload := strings.Repeat("x", 1<<20)
	socket := threadCommandAppServer(t, func(connection *websocket.Conn) error {
		if err := threadCommandHandshake(connection); err != nil {
			return err
		}
		for {
			request, err := threadCommandReadObject(connection)
			if err != nil {
				return nil
			}
			method, _ := request["method"].(string)
			params, _ := request["params"].(map[string]any)
			var result any
			switch method {
			case "thread/turns/list":
				result = map[string]any{"data": []any{}}
			case "thread/items/list":
				n := 0
				if cursor, ok := params["cursor"].(string); ok {
					if _, err := fmt.Sscanf(cursor, "page-%d", &n); err != nil {
						return err
					}
				}
				page := map[string]any{"data": []any{map[string]any{"id": fmt.Sprintf("item-%d", n), "type": "agentMessage", "text": payload}}}
				if n+1 < pages {
					page["nextCursor"] = fmt.Sprintf("page-%d", n+1)
				}
				result = page
			default:
				return fmt.Errorf("unexpected large-history request %s", method)
			}
			if err := threadCommandWriteObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	client := &workspacecodex.Client{Client: codex.NewWithOptions(socket, codex.ClientOptions{})}
	defer client.Close()
	history, err := readProviderForkHistory(context.Background(), client, "large-thread")
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Items) != pages {
		t.Fatalf("history truncated: %d items", len(history.Items))
	}
	source := providerForkSnapshot{Participants: []providerForkSource{{History: history}}}
	path := filepath.Join(t.TempDir(), "source.json")
	if err := providerAtomicJSONLimit(path, source, 0); err != nil {
		t.Fatal(err)
	}
	var saved providerForkSnapshot
	data, err := readProviderForkJSONLimit(path, &saved, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) <= 16<<20 || !reflect.DeepEqual(saved, source) {
		t.Fatal("large snapshot changed during persistence")
	}
	if _, err := readProviderForkJSON(path, &saved); err == nil {
		t.Fatal("control record limit was removed")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readProviderForkJSONLimit(path, &saved, 0); err == nil {
		t.Fatal("public source snapshot accepted")
	}
}

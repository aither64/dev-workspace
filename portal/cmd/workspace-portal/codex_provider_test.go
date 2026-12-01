package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/coder/websocket"
)

func TestProviderManagedLoadPreservesFrozenParticipantAndParams(t *testing.T) {
	workspace, stateRoot := t.TempDir(), t.TempDir()
	cwd, socket := filepath.Join(workspace, "work", "example"), "/private/fixture.sock"
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"portal.yml": "schema: 1\nslug: example\ncodex:\n  thread_id: root\n  socket_path: " + socket + "\n  client_version: 0.172.0\n", "plan.md": "fixture", "state.md": "---\nlifecycle: active\n---\n"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := session.Find(workspace, "example"); err != nil {
		t.Fatal(err)
	}
	store, err := teamruntime.NewStore(stateRoot, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "root", true, func(r *teamruntime.Roster) error {
		r.Members = []teamruntime.Member{
			{Address: "implementer0", Role: "implementer", Thread: "saved-implementer", State: "ready", Model: "fixture-model", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write", AddedAt: time.Now().UTC()},
			{Address: "reviewer0", Role: "reviewer", Thread: "saved-reviewer", State: "ready", Model: "fixture-model", Effort: "xhigh", Behavior: "reviewer", Access: "read_only", AddedAt: time.Now().UTC()},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, member, monitor string
		managed             bool
	}{
		{"root", "", "", true}, {"saved-implementer", "implementer0", "", true}, {"saved-reviewer", "reviewer0", "", true},
		{"utility", "", "independent-monitor", false}, {"native-child-implementer0", "implementer0", "", false}, {"same-cwd-child", "", "", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			thread := providerThread{ID: tc.id, Slug: "example", Cwd: cwd, MemberAddress: tc.member, MonitorOperationID: tc.monitor, Settings: codex.ThreadSettings{Model: "retained", ReasoningEffort: "xhigh"}, Original: map[string]any{"developerInstructions": "captured role", "collaborationMode": publicCollaborationMode("plan", nil)}}
			params := map[string]any{"threadId": tc.id, "modelProvider": "original-direction", "developerInstructions": "captured role", "config": map[string]any{"model_reasoning_effort": "xhigh", "shell_environment_policy": map[string]any{"set": map[string]string{"owned": "value"}}, "sandbox_workspace_write": map[string]any{"network_access": false}}}
			before, _ := json.Marshal(thread)
			original, _ := json.Marshal(params)
			managed := providerManagedParticipant(workspace, stateRoot, socket, thread)
			if managed != tc.managed {
				t.Fatal("incorrect participant proof", tc, managed)
			}
			{
				out := providerManagedLoadParams(params, managed)
				config := out["config"].(map[string]any)
				if managed {
					if config["agents.enabled"] != false || config["features.multi_agent_v2"] != false {
						t.Fatal(out)
					}
					delete(config, "agents.enabled")
					delete(config, "features.multi_agent_v2")
				}
				wire, _ := json.Marshal(out)
				if string(wire) != string(original) {
					t.Fatal("changed captured settings", out)
				}
			}
			after, _ := json.Marshal(thread)
			now, _ := json.Marshal(params)
			if string(before) != string(after) || string(original) != string(now) {
				t.Fatal("mutated frozen participant/request")
			}
		})
	}
}

func TestProviderManagedContinuationLoadsOnlyAdmittedIDs(t *testing.T) {
	admitted := map[string]bool{"root": true, "saved-implementer": true, "saved-reviewer": true}
	socket := threadCommandAppServer(t, func(connection *websocket.Conn) error {
		defer connection.CloseNow()
		if err := threadCommandHandshake(connection); err != nil {
			return err
		}
		for {
			request, err := threadCommandReadObject(connection)
			if err != nil {
				return nil
			}
			params := request["params"].(map[string]any)
			id := params["threadId"].(string)
			config := params["config"].(map[string]any)
			if id == "root" || id == "saved-implementer" || id == "saved-reviewer" {
				if len(config) != 3 || config["agents.enabled"] != false || config["features.multi_agent_v2"] != false {
					t.Error("admitted cold continuation lacks guard", params)
				}
			} else if len(config) != 1 {
				t.Error("continuation guarded an unadmitted utility or child", params)
			}
			if params["modelProvider"] != "original-direction" || params["developerInstructions"] != "captured role" || config["model_reasoning_effort"] != "xhigh" {
				t.Error("continuation changed captured policy", params)
			}
			if err := threadCommandWriteObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"thread": map[string]any{"id": id}, "modelProvider": params["modelProvider"]}}); err != nil {
				return err
			}
		}
	})
	client := providerCodexClientWithManagedLoads(socket, t.TempDir(), admitted)
	defer client.Close()
	// Admission is frozen for this invocation, not widened by a later mapping.
	admitted["native-child-implementer0"] = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, id := range []string{"root", "saved-implementer", "saved-reviewer", "utility", "native-child-implementer0"} {
		params := map[string]any{"threadId": id, "modelProvider": "original-direction", "developerInstructions": "captured role", "config": map[string]any{"model_reasoning_effort": "xhigh"}}
		before, _ := json.Marshal(params)
		var result any
		if err := client.Request(ctx, "thread/resume", params, &result); err != nil {
			t.Fatal(err)
		}
		after, _ := json.Marshal(params)
		if string(before) != string(after) {
			t.Fatal("continuation changed caller-owned params")
		}
	}
}

func publicCollaborationMode(mode string, instructions any) map[string]any {
	return map[string]any{"mode": mode, "settings": map[string]any{"model": "fixture-model", "reasoning_effort": "low", "developer_instructions": instructions}}
}

func TestProviderCollaborationRetention(t *testing.T) {
	for _, mode := range []string{"exact", "empty", "reverse", "preset", "custom", "missing-instructions", "missing-settings", "missing-mode", "missing-model", "missing-effort", "wrong-type", "other-field", "extra-key", "whole-null", "other-key"} {
		t.Run(mode, func(t *testing.T) {
			var wanted any = publicCollaborationMode("default", nil)
			var actual any = publicCollaborationMode("default", "")
			key, match := "collaborationMode", mode == "exact" || mode == "empty"
			switch mode {
			case "exact":
				actual = publicCollaborationMode("default", nil)
			case "reverse":
				wanted, actual = actual, wanted
			case "preset", "custom":
				actual = publicCollaborationMode("default", "public-"+mode)
			case "missing-instructions":
				delete(wanted.(map[string]any)["settings"].(map[string]any), "developer_instructions")
			case "missing-settings", "missing-mode":
				delete(wanted.(map[string]any), strings.TrimPrefix(mode, "missing-"))
			case "missing-model":
				delete(wanted.(map[string]any)["settings"].(map[string]any), "model")
			case "missing-effort":
				delete(wanted.(map[string]any)["settings"].(map[string]any), "reasoning_effort")
			case "wrong-type":
				wanted.(map[string]any)["settings"] = []any{nil}
			case "other-field":
				actual.(map[string]any)["settings"].(map[string]any)["model"] = "different-model"
			case "extra-key":
				actual.(map[string]any)["extra"] = true
			case "whole-null":
				wanted = nil
			case "other-key":
				key = "disabledPluginIds"
			}
			before, _ := json.Marshal(wanted)
			if providerRetainedSettingMatches(key, wanted, actual) != match {
				t.Fatal("collaboration retention accepted a different shape or instruction")
			}
			wire := providerSettingWireValue(key, wanted)
			if mode == "empty" {
				if !reflect.DeepEqual(wire, actual) {
					t.Fatal("null request would materialize the native preset")
				}
				wire.(map[string]any)["settings"].(map[string]any)["developer_instructions"] = "changed-wire-only"
				wire.(map[string]any)["mode"] = "plan"
			}
			after, _ := json.Marshal(wanted)
			if string(before) != string(after) {
				t.Fatal("wire encoding mutated the frozen setting")
			}
		})
	}
}

func TestProviderResumeRetainsCollaborationInstructions(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work", "example")
	wanted, current := publicCollaborationMode("default", nil), publicCollaborationMode("plan", nil)
	updates := 0
	response := func() map[string]any {
		return map[string]any{"thread": map[string]any{"id": "one"}, "cwd": cwd, "model": "fixture-model", "reasoningEffort": "low", "modelProvider": "openai", "sandbox": map[string]any{"type": "dangerFullAccess"}, "approvalPolicy": "never", "approvalsReviewer": "user", "runtimeWorkspaceRoots": []any{root}, "collaborationMode": current}
	}
	socket := threadCommandAppServer(t, func(connection *websocket.Conn) error {
		defer connection.CloseNow()
		if err := threadCommandHandshake(connection); err != nil {
			return err
		}
		for {
			r, err := threadCommandReadObject(connection)
			if err != nil {
				return nil
			}
			params, _ := r["params"].(map[string]any)
			result := any(map[string]any{})
			switch r["method"] {
			case "thread/read":
				result = map[string]any{"thread": map[string]any{"id": "one", "cwd": cwd, "source": "vscode", "modelProvider": "openai", "status": map[string]any{"type": "idle"}}}
			case "thread/resume":
				config, _ := params["config"].(map[string]any)
				if config["agents.enabled"] != false || config["features.multi_agent_v2"] != false {
					return errors.New("ordinary managed capture/recovery lacks guard")
				}
				result = response()
			case "thread/settings/update":
				updates++
				current = params["collaborationMode"].(map[string]any)
				settings := current["settings"].(map[string]any)
				if settings["developer_instructions"] == nil {
					settings["developer_instructions"] = "public-native-preset"
				}
			default:
				return errors.New("unexpected ordinary provider request")
			}
			if err := threadCommandWriteObject(connection, map[string]any{"id": r["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	original := response()
	original["collaborationMode"] = wanted
	path := filepath.Join(root, "snapshot.json")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"portal.yml": "schema: 1\nslug: example\ncodex:\n  thread_id: one\n  socket_path: " + socket + "\n  client_version: 0.172.0\n", "state.md": "---\nlifecycle: active\n---\n", "plan.md": "fixture"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// This accepted legacy snapshot has no new policy fields. The executor's
	// transient load decoration must leave its exact serialized bytes unchanged.
	if err := providerAtomicJSON(path, providerInventory{Schema: 1, Workspace: root, Loaded: []string{"one"}, Threads: []providerThread{{ID: "one", Slug: "example", Cwd: cwd, Settings: codex.ThreadSettings{Model: "fixture-model", ReasoningEffort: "low"}, Original: original}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	for _, command := range []string{"resume", "resume", "verify"} {
		if err := codexProviderCommand([]string{command, "--workspace", root, "--state-root", root, "--socket", socket, "--snapshot", path}); err != nil {
			t.Fatal(err)
		}
	}
	if err := codexProviderCommand([]string{"capture", "--workspace", root, "--state-root", root, "--socket", socket, "--snapshot", path, "--target", "openai"}); err != nil {
		t.Fatal(err)
	}
	client := providerCodexClient(socket, root)
	defer client.Close()
	participant := providerThread{ID: "one", Slug: "example", Cwd: cwd, Settings: codex.ThreadSettings{Model: "fixture-model", ReasoningEffort: "low"}}
	if err := captureScopedProviderThread(context.Background(), client, &participant, "openai", providerManagedParticipant(root, root, socket, participant)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if updates != 1 || current["settings"].(map[string]any)["developer_instructions"] != "" || string(before) != string(after) {
		t.Fatal("ordinary resume changed instructions, snapshot or no-op writes")
	}
}

func TestProviderResumePreservesPoliciesAndEnvironment(t *testing.T) {
	original := map[string]any{"runtimeWorkspaceRoots": []any{"/workspace"}, "approvalPolicy": "never", "approvalsReviewer": "user", "serviceTier": "fast", "sandbox": map[string]any{"type": "workspaceWrite", "writableRoots": []any{"/workspace"}, "networkAccess": true, "excludeSlashTmp": true}}
	thread := providerThread{ID: "thread-1", Cwd: "/workspace/work/example", Settings: codex.ThreadSettings{Model: "retained", ReasoningEffort: "low"}, Original: original, Environment: map[string]string{"DEV_SESSION_SLUG": "example"}}
	params, err := providerResumeParams(thread, "pool")
	if err != nil {
		t.Fatal(err)
	}
	if params["modelProvider"] != "pool" || params["model"] != "retained" || params["sandbox"] != "workspace-write" || params["approvalPolicy"] != "never" || !reflect.DeepEqual(params["runtimeWorkspaceRoots"], original["runtimeWorkspaceRoots"]) {
		t.Fatalf("retained settings changed: %#v", params)
	}
	config := params["config"].(map[string]any)
	if config["model_reasoning_effort"] != "low" || !reflect.DeepEqual(config["shell_environment_policy"].(map[string]any)["set"], thread.Environment) {
		t.Fatal("effort or environment changed")
	}
	if !reflect.DeepEqual(original["sandbox"], map[string]any{"type": "workspaceWrite", "writableRoots": []any{"/workspace"}, "networkAccess": true, "excludeSlashTmp": true}) {
		t.Fatal("snapshot was mutated")
	}
}

func TestProviderCaptureColdPolicyRefusesUnsupportedProfiles(t *testing.T) {
	for _, named := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "history.jsonl")
		payload := map[string]any{"approval_policy": "never", "approvals_reviewer": "user", "sandbox_policy": map[string]any{"type": "danger-full-access"}}
		if named {
			payload["active_permission_profile"] = map[string]any{"id": "custom"}
		}
		data, _ := json.Marshal(map[string]any{"type": "turn_context", "payload": payload})
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		params := map[string]any{"config": map[string]any{"model_reasoning_effort": "low"}}
		err := preserveColdNativePolicy(path, params)
		if named {
			if err == nil {
				t.Fatal("unsupported profile accepted")
			}
			continue
		}
		if err != nil || params["sandbox"] != "danger-full-access" || params["approvalPolicy"] != "never" {
			t.Fatalf("cold policy changed: %v %#v", err, params)
		}
	}
}

func TestProviderResponseRequiresEffectiveRoutingAndRetainedEffort(t *testing.T) {
	thread := providerThread{ID: "thread-1", Cwd: "/workspace", Settings: codex.ThreadSettings{Model: "retained", ReasoningEffort: "low"}}
	result := map[string]any{"thread": map[string]any{"id": "thread-1", "modelProvider": "pool"}, "cwd": "/workspace", "model": "retained", "reasoningEffort": "low", "modelProvider": "openai"}
	if validateProviderResponse(thread, result, "pool") == nil {
		t.Fatal("historical provider accepted as effective routing")
	}
	result["modelProvider"] = "pool"
	if err := validateProviderResponse(thread, result, "pool"); err != nil {
		t.Fatal(err)
	}
	result["reasoningEffort"] = "xhigh"
	if validateProviderResponse(thread, result, "pool") == nil {
		t.Fatal("changed effort accepted")
	}
}

func TestProviderCaptureValidatesForwardAndCompensationPayloads(t *testing.T) {
	for _, failure := range []string{"missing effort", "missing original provider", "unsupported sandbox", "read-only networking", "changed retained sandbox"} {
		t.Run(failure, func(t *testing.T) {
			thread := providerThread{Settings: codex.ThreadSettings{Model: "retained", ReasoningEffort: "low"}, Original: map[string]any{"modelProvider": "openai", "sandbox": map[string]any{"type": "readOnly", "networkAccess": false}}}
			switch failure {
			case "missing effort":
				thread.Settings.ReasoningEffort = ""
			case "missing original provider":
				delete(thread.Original, "modelProvider")
			case "unsupported sandbox":
				thread.Original["sandbox"] = map[string]any{"type": "externalSandbox"}
			case "read-only networking":
				thread.Original["sandbox"] = map[string]any{"type": "readOnly", "networkAccess": true}
			case "changed retained sandbox":
				thread.Settings.Policy.Sandbox = "danger-full-access"
			}
			if validateProviderResumePayloads(thread, "pool") == nil {
				t.Fatal("unsupported pre-stop snapshot accepted")
			}
		})
	}
}

func TestProviderMonitorSnapshotPreservesIdentityAndNativePolicy(t *testing.T) {
	thread := providerThread{ID: "utility", Slug: "owner", Cwd: t.TempDir(), MonitorOperationID: strings.Repeat("a", 32),
		Settings: codex.ThreadSettings{Model: "gpt-6-luna", ReasoningEffort: "low", Policy: codex.ThreadPolicy{
			Sandbox: "danger-full-access", ApprovalPolicy: "never", DeveloperInstructions: "Observe exact run."}},
		Original: map[string]any{"modelProvider": "openai", "approvalPolicy": "never", "sandbox": map[string]any{"type": "readOnly"}}}
	if err := validateProviderResumePayloads(thread, "pool"); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"pool", "openai"} {
		params, err := providerResumeParams(thread, provider)
		if err != nil || params["sandbox"] != "read-only" || params["approvalPolicy"] != "never" || params["modelProvider"] != provider ||
			thread.MemberAddress != "" || thread.MonitorOperationID == "" {
			t.Fatal("provider snapshot changed utility policy or adopted a member", params, err)
		}
	}
}

func TestProviderTransitionPreservesRetainedMemberPolicyAfterPackageUpgrade(t *testing.T) {
	workspace := t.TempDir()
	store, err := teamruntime.NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := teamruntime.Service{Store: store, Workspace: workspace, Catalog: &agentteams.Catalog{SchemaVersion: 5}}
	for _, access := range []string{"read_only", "workspace_write"} {
		t.Run(access, func(t *testing.T) {
			role := "reviewer"
			if access == "workspace_write" {
				role = "implementer"
			}
			member := teamruntime.Member{Address: role + "0", Thread: "member-thread", Role: role, Behavior: role, Access: access}
			service.Catalog = &agentteams.Catalog{SchemaVersion: 5}
			legacy, err := service.MemberTurnPolicy("example", "root-thread", member)
			if err != nil {
				t.Fatal(err)
			}
			service.Catalog = &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}
			policy, err := service.MemberTurnPolicy("example", "root-thread", member)
			if err != nil || policy.Sandbox != "danger-full-access" || policy.ApprovalPolicy != "never" || policy.DeveloperInstructions != legacy.DeveloperInstructions {
				t.Fatalf("upgraded member policy: %#v, %v", policy, err)
			}
			for _, native := range []string{legacy.Sandbox, "danger-full-access"} {
				kind := map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}[native]
				original := map[string]any{"modelProvider": "openai", "approvalPolicy": "on-request", "sandbox": map[string]any{"type": kind, "networkAccess": false}}
				thread := providerThread{ID: member.Thread, Cwd: workspace, MemberAddress: member.Address, Settings: codex.ThreadSettings{Model: "retained", ReasoningEffort: "low", Policy: policy}, Original: original}
				if err := validateProviderResumePayloads(thread, "pool"); err != nil {
					t.Fatal(err)
				}
				for _, provider := range []string{"pool", "openai"} {
					params, err := providerResumeParams(thread, provider)
					if err != nil || params["sandbox"] != native || params["approvalPolicy"] != original["approvalPolicy"] || params["modelProvider"] != provider {
						t.Fatalf("provider operation changed native execution policy: %#v, %v", params, err)
					}
				}
			}
		})
	}
}

func TestProviderBuiltInProfilePreservesEffectiveSandbox(t *testing.T) {
	for _, profile := range []any{nil, map[string]any{"id": ":workspace", "extends": nil}} {
		if !supportedProviderPermissionProfile(profile) {
			t.Fatalf("built-in refused: %#v", profile)
		}
	}
	for _, profile := range []any{"custom", map[string]any{"id": "custom"}, map[string]any{"id": ":unknown"}, map[string]any{"id": ":workspace", "extends": "custom"}} {
		if supportedProviderPermissionProfile(profile) {
			t.Fatalf("named profile accepted: %#v", profile)
		}
	}
	path := filepath.Join(t.TempDir(), "history.jsonl")
	record := `{"type":"turn_context","payload":{"active_permission_profile":{"id":":workspace"},"permission_profile":{"type":"managed"},"approval_policy":"never","sandbox_policy":{"type":"workspace-write","writable_roots":["/retained"],"network_access":true}}}`
	if err := os.WriteFile(path, []byte(record+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"config": map[string]any{}}
	if err := preserveColdNativePolicy(path, params); err != nil {
		t.Fatal(err)
	}
	if params["permissions"] != ":workspace" || params["sandbox"] != nil || !reflect.DeepEqual(params["config"].(map[string]any)["sandbox_workspace_write"].(map[string]any)["writable_roots"], []any{"/retained"}) {
		t.Fatalf("built-in sandbox changed: %#v", params)
	}
}

func TestProviderColdSettingsUseNativeChronology(t *testing.T) {
	turn := map[string]any{"approval_policy": "never", "approvals_reviewer": "user", "sandbox_policy": map[string]any{"type": "danger-full-access"}, "permission_profile": map[string]any{"type": "disabled"}}
	readOnly := map[string]any{"type": "managed", "network": "restricted", "file_system": map[string]any{"type": "restricted", "entries": []any{map[string]any{"path": map[string]any{"type": "special", "value": map[string]any{"kind": "root"}}, "access": "read"}}}}
	updated := map[string]any{"approval_policy": "on-request", "approvals_reviewer": "auto_review", "permission_profile": readOnly, "active_permission_profile": map[string]any{"id": ":read-only"}, "service_tier": "flex"}
	turnRecord := map[string]any{"type": "turn_context", "payload": turn}
	settingsRecord := map[string]any{"type": "event_msg", "payload": map[string]any{"type": "thread_settings_applied", "thread_settings": updated}}
	for _, tc := range []struct {
		name                                           string
		records                                        []any
		approval, sandbox, permissions, tier, reviewer any
	}{
		{"idle update after turn", []any{turnRecord, settingsRecord}, "on-request", nil, ":read-only", "flex", "auto_review"},
		{"snapshot without turn", []any{settingsRecord}, "on-request", nil, ":read-only", "flex", "auto_review"},
		{"later turn wins policy", []any{settingsRecord, turnRecord}, "never", "danger-full-access", nil, "flex", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			var data []byte
			for _, record := range tc.records {
				line, _ := json.Marshal(record)
				data = append(append(data, line...), '\n')
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			params := map[string]any{"config": map[string]any{}}
			if err := preserveColdNativePolicy(path, params); err != nil {
				t.Fatal(err)
			}
			if params["approvalPolicy"] != tc.approval || params["sandbox"] != tc.sandbox || params["permissions"] != tc.permissions || params["serviceTier"] != tc.tier || params["approvalsReviewer"] != tc.reviewer {
				t.Fatalf("lost latest native settings: %#v", params)
			}
		})
	}
	updated["permission_profile"] = map[string]any{"type": "external", "network": "enabled"}
	path := filepath.Join(t.TempDir(), "unsupported.jsonl")
	data, _ := json.Marshal(settingsRecord)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"config": map[string]any{}}
	if preserveColdNativePolicy(path, params) == nil || len(params) != 1 {
		t.Fatalf("unsupported snapshot modified a resume request: %#v", params)
	}
	updated["permission_profile"] = map[string]any{"type": "disabled"}
	updated["active_permission_profile"] = map[string]any{"id": ":danger-full-access"}
	updated["service_tier"] = "priority"
	data, _ = json.Marshal(settingsRecord)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := preserveColdNativePolicy(path, params); err != nil || params["serviceTier"] != "priority" {
		t.Fatalf("canonical Fast tier lost: %v %#v", err, params)
	}
}

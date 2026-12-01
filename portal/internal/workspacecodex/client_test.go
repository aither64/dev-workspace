package workspacecodex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/coder/websocket"
)

func TestManagedTeamResumeGuardsOnlySavedUUIDs(t *testing.T) {
	t.Setenv("DEV_WORKSPACE_NAME", "")
	workspace := t.TempDir()
	cwd := filepath.Join(workspace, "work", "example")
	managed := map[string]bool{"root-uuid": true, "reviewer-uuid": true, "implementer-uuid": true}
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		for {
			request, err := readObject(conn)
			if err != nil {
				return nil
			}
			params := request["params"].(map[string]any)
			id := params["threadId"].(string)
			result := map[string]any{"thread": map[string]any{"id": id, "cwd": cwd, "source": "vscode", "name": "implementer0", "ephemeral": false, "status": map[string]any{"type": "idle"}}}
			switch request["method"] {
			case "thread/read":
			case "thread/resume":
				config := params["config"].(map[string]any)
				if managed[id] {
					if config["agents.enabled"] != false || config["features.multi_agent_v2"] != false || !strings.Contains(fmt.Sprint(params["developerInstructions"]), ManagedTeamRoutingInstructions) {
						return fmt.Errorf("managed load missing policy: %#v", params)
					}
				} else if config["agents.enabled"] != nil || config["features.multi_agent_v2"] != nil || params["developerInstructions"] != nil {
					return fmt.Errorf("changed independent thread: %#v", params)
				}
				if params["model"] != "saved-model" || config["model_reasoning_effort"] != "xhigh" {
					return fmt.Errorf("changed retained settings: %#v", params)
				}
			default:
				return fmt.Errorf("unexpected lifecycle action: %v", request["method"])
			}
			if err := writeObject(conn, map[string]any{"id": request["id"], "result": result}); err != nil {
				return nil
			}
		}
	})
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"portal.yml": fmt.Sprintf("schema: 1\nslug: example\ncodex:\n  thread_id: root-uuid\n  socket_path: %s\n  client_version: 0.172.0\n", socket), "plan.md": "fixture", "state.md": "---\nlifecycle: active\n---\n"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := session.Find(workspace, "example"); err != nil {
		t.Fatal("invalid managed fixture provenance", err)
	}
	client := NewWithOptions(socket, workspace, codex.ClientOptions{})
	defer client.Close()
	client.RetryPolicyResolver = func(_ context.Context, id string) (codex.ThreadPolicy, error) {
		if !managed[id] {
			return codex.ThreadPolicy{}, errors.New("outside saved roster")
		}
		return codex.ThreadPolicy{DeveloperInstructions: "exact retained role " + id}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, id := range []string{"root-uuid", "reviewer-uuid", "implementer-uuid", "colliding-native-child", "independent-utility"} {
		if got, err := client.ResumeThreadWithSettings(ctx, id, cwd, nil, codex.ThreadSettings{Model: "saved-model", ReasoningEffort: "xhigh"}); err != nil || got != id {
			t.Fatal(id, got, err)
		}
	}
}

func TestAcceptedBoundForkHasOneExactProviderPurpose(t *testing.T) {
	for _, fault := range []string{"none", "wrong-method", "source", "destination", "revision", "source-provider", "destination-provider", "package", "fence", "guard-discard"} {
		t.Run(fault, func(t *testing.T) {
			workspace, stateRoot, pkg := t.TempDir(), t.TempDir(), t.TempDir()
			sourceCwd, destCwd := filepath.Join(workspace, "work", "source"), filepath.Join(workspace, "work", "destination")
			native := 0
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					req, err := readObject(conn)
					if err != nil {
						return nil
					}
					p, _ := req["params"].(map[string]any)
					result := map[string]any{}
					switch req["method"] {
					case "thread/read":
						result["thread"] = map[string]any{"id": "source-current", "cwd": sourceCwd, "source": "vscode", "ephemeral": false, "historyMode": "paginated", "modelProvider": "openai", "status": map[string]any{"type": "idle"}}
					case "thread/turns/list":
						result["data"] = []any{}
					case "thread/fork":
						native++
						if p["threadId"] != "source-current" || p["cwd"] != destCwd || p["modelProvider"] != "pool" || p["model"] != "frozen-model" {
							return fmt.Errorf("bound fork wire changed: %#v", p)
						}
						provider := "pool"
						if fault == "guard-discard" {
							provider = "openai"
						}
						result["modelProvider"] = provider
						result["thread"] = map[string]any{"id": "known-child", "cwd": destCwd, "forkedFromId": "source-current"}
					default:
						return fmt.Errorf("unexpected bound fork method %v", req["method"])
					}
					if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
						return nil
					}
				}
			})
			for path, body := range map[string]string{filepath.Join(sourceCwd, "portal.yml"): fmt.Sprintf("schema: 6\nslug: source\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: origin-root\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", socket), filepath.Join(sourceCwd, "plan.md"): "Source\n", filepath.Join(sourceCwd, "state.md"): "---\nlifecycle: active\n---\n", filepath.Join(destCwd, "portal.yml"): "schema: 1\nslug: destination\nrepositories: []\nartifacts: []\ncreation:\n  state: ready\n  initial_goal_sent: true\n", filepath.Join(destCwd, "plan.md"): "Destination\n", filepath.Join(destCwd, "state.md"): "---\nlifecycle: active\n---\n"} {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			catalog := filepath.Join(stateRoot, "catalog.json")
			if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"pool","label":"Pool","kind":"codex-lb","baseURL":"https://pool.test/v1","tokenFile":"/token"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
			name := filepath.Base(filepath.Dir(socket))
			t.Setenv("DEV_WORKSPACE_NAME", name)
			key := codexproviders.BindingKey{Workspace: workspace, Slug: "source", RootThreadID: "origin-root", Incarnation: strings.Repeat("a", 64), Member: "lead", OriginalThreadID: "origin-root"}
			op := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			e := codexproviders.BindingEvidence{Schema: 1, OperationID: op, Workspace: name, Root: workspace, Socket: socket, PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("e", 64), Participants: []codexproviders.BindingParticipant{{Key: key, OldThreadID: "origin-root", NewThreadID: "source-current", OldProvider: "openai", NewProvider: "openai"}}}
			evidence, _ := json.Marshal(e)
			sum := sha256.Sum256(evidence)
			destInc := strings.Repeat("d", 64)
			state := codexproviders.State{Schema: 3, Workspace: name, Root: workspace, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{"source": {RootThreadID: "origin-root", Incarnation: key.Incarnation, Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{"origin-root": {Member: "lead", ThreadID: "source-current", Provider: "openai", OperationID: op, EvidenceDigest: hex.EncodeToString(sum[:])}}}}, Sessions: map[string]codexproviders.Selection{"destination": {Provider: "pool", CreationID: destInc}}}
			if fault == "fence" {
				state.Operation = &codexproviders.Operation{ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Target: "pool", CatalogDigest: strings.Repeat("f", 64), Phase: "applying"}
			}
			statePath, err := codexproviders.StatePath(stateRoot, name)
			if err != nil {
				t.Fatal(err)
			}
			a := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "source", Workspace: workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: key.Incarnation, CodexThreadID: "origin-root", CodexActiveThreadID: "source-current", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
			capture := json.RawMessage(`{"incarnation":"` + key.Incarnation + `","revision":2,"threadId":"source-current","rosterDigest":null,"members":[]}`)
			journal := map[string]any{"schema": 2, "slug": "destination", "source_slug": "source", "source_thread_id": "origin-root", "state": "creating", "tmux_identity": destInc, "source_fork": capture, "root_fork": map[string]any{"state": "intent"}, "provider": "pool"}
			for path, value := range map[string]any{statePath: state, filepath.Join(filepath.Dir(socket), "authority", "source.json"): a, filepath.Join(workspace, "worktrees", ".locks", "destination.fork.json"): journal} {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				data, _ := json.Marshal(value)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), op+".snapshot.json.evidence"), evidence, 0600); err != nil {
				t.Fatal(err)
			}
			contractPath := filepath.Join(pkg, "share", "workspace-portal", "runtime-contract.json")
			if err := os.MkdirAll(filepath.Dir(contractPath), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contractPath, []byte(`{"codexProviderBindingStateSchema":3,"codexProviderForkTransitionPolicy":1,"codexRuntimeAuthoritySchema":3}`), 0600); err != nil {
				t.Fatal(err)
			}
			profile := filepath.Join(stateRoot, "profile")
			if err := os.Symlink(pkg, profile); err != nil {
				t.Fatal(err)
			}
			client := NewWithOptions(socket, workspace, codex.ClientOptions{})
			defer client.Close()
			client.RecoveryRoot, client.HostProfile = stateRoot, profile
			sum = sha256.Sum256(capture)
			proof := AcceptedBoundFork{SourceKey: key, SourceThreadID: "source-current", SourceRevision: 2, SourceProvider: "openai", DestinationSlug: "destination", DestinationIncarnation: destInc, DestinationProvider: "pool", SourceForkDigest: hex.EncodeToString(sum[:]), SourcePackage: pkg}
			switch fault {
			case "source":
				proof.SourceThreadID = "ancestor"
			case "destination":
				proof.DestinationSlug = "other"
			case "revision":
				proof.SourceRevision = 1
			case "source-provider":
				proof.SourceProvider = "pool"
			case "destination-provider":
				proof.DestinationProvider = "openai"
			case "package":
				proof.SourcePackage += "-other"
			}
			var callErr error
			if fault == "wrong-method" {
				ctx := context.WithValue(context.Background(), acceptedBoundForkKey{}, proof)
				callErr = client.Request(ctx, "thread/resume", map[string]any{"threadId": "source-current", "cwd": destCwd}, nil)
			} else {
				_, callErr = client.ForkAcceptedBoundSource(context.Background(), proof, map[string]string{"RETAINED": "environment"}, codex.ThreadSettings{Model: "frozen-model", ReasoningEffort: "high"})
			}
			want := 0
			if fault == "none" || fault == "guard-discard" {
				want = 1
			}
			if native != want || (fault == "none") != (callErr == nil) {
				t.Fatal("fork purpose result", fault, callErr, native)
			}
			if fault == "none" {
				if _, err := client.Client.ForkThread(context.Background(), "source-current", destCwd, nil, codex.ThreadSettings{}); err == nil || native != 1 {
					t.Fatal("fork purpose leaked after return", err, native)
				}
			}
		})
	}
}

func TestRegisteredCreatingResumeHasOneExactLifecyclePurpose(t *testing.T) {
	for _, fault := range []string{"none", "stale-binding", "authority-revision", "provider", "incarnation", "ordinary", "wrong-id", "wrong-cwd", "start", "fork"} {
		t.Run(fault, func(t *testing.T) {
			workspace, stateRoot := t.TempDir(), t.TempDir()
			cwd := filepath.Join(workspace, "work", "one")
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			lifecycle := 0
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					req, err := readObject(conn)
					if err != nil {
						return nil
					}
					p, _ := req["params"].(map[string]any)
					result := map[string]any{}
					switch req["method"] {
					case "thread/read":
						result["thread"] = map[string]any{"id": "known-member", "model": "retained-model", "reasoningEffort": "high", "path": "/fixture/rollout.jsonl", "cwd": cwd}
					case "thread/resume":
						lifecycle++
						if p["threadId"] != "known-member" || p["cwd"] != cwd || p["modelProvider"] != "openai" || p["model"] != "retained-model" {
							return fmt.Errorf("incorrect creating resume: %#v", p)
						}
						result = map[string]any{"modelProvider": "openai", "thread": map[string]any{"id": "known-member", "cwd": cwd}}
					default:
						return fmt.Errorf("unexpected creating RPC %v", req["method"])
					}
					if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
						return nil
					}
				}
			})
			manifest := fmt.Sprintf("schema: 6\nslug: one\nrepositories: []\ncodex:\n  thread_id: origin-root\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", socket)
			if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cwd, "state.md"), []byte("---\nlifecycle: active\n---\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cwd, "plan.md"), []byte("Creation control\n"), 0600); err != nil {
				t.Fatal(err)
			}
			catalog := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
			t.Setenv("DEV_WORKSPACE_NAME", "registered")
			incarnation := strings.Repeat("a", 64)
			state := codexproviders.State{Schema: 3, Workspace: "registered", Root: workspace, Socket: socket, Active: "openai", BindingRevision: 3, Bindings: map[string]codexproviders.SessionBinding{"one": {RootThreadID: "origin-root", Incarnation: incarnation, Revision: 3, Conversations: map[string]codexproviders.ConversationBinding{"origin-root": {Member: "lead", ThreadID: "origin-root", Provider: "openai"}, "known-member": {Member: "implementer1", ThreadID: "known-member", Provider: "openai"}}}}}
			authority := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "one", Workspace: workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: incarnation, CodexThreadID: "origin-root", CodexActiveThreadID: "origin-root", CodexBindingRevision: 3, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
			if fault == "authority-revision" {
				authority.CodexBindingRevision = 2
			}
			statePath, err := codexproviders.StatePath(stateRoot, "registered")
			if err != nil {
				t.Fatal(err)
			}
			for path, value := range map[string]any{statePath: state, filepath.Join(filepath.Dir(socket), "authority", "one.json"): authority} {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(value)
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			client := NewWithOptions(socket, workspace, codex.ClientOptions{})
			defer client.Close()
			client.RecoveryRoot = stateRoot
			proof := CreatingMemberResume{Key: codexproviders.BindingKey{Workspace: workspace, Slug: "one", RootThreadID: "origin-root", Incarnation: incarnation, Member: "implementer1", OriginalThreadID: "known-member"}, ExpectedRevision: 3, Provider: "openai", RosterRevision: 5, ProjectID: "22222222-2222-2222-2222-222222222222"}
			switch fault {
			case "stale-binding":
				proof.ExpectedRevision = 2
			case "provider":
				proof.Provider = "other"
			case "incarnation":
				proof.Key.Incarnation = strings.Repeat("b", 64)
			}
			ctx := context.Background()
			var callErr error
			switch fault {
			case "wrong-id", "wrong-cwd", "start", "fork":
				purpose := context.WithValue(ctx, creatingMemberResumeKey{}, proof)
				method := "thread/resume"
				params := map[string]any{"threadId": "known-member", "cwd": cwd}
				switch fault {
				case "wrong-id":
					params["threadId"] = "other"
				case "wrong-cwd":
					params["cwd"] = cwd + "-other"
				case "start":
					method = "thread/start"
				case "fork":
					method = "thread/fork"
				}
				callErr = client.Request(purpose, method, params, nil)
			case "ordinary":
				_, callErr = client.Client.ResumeThreadWithSettings(ctx, "known-member", cwd, nil, codex.ThreadSettings{})
			default:
				_, callErr = client.ResumeRegisteredCreatingThread(ctx, proof, map[string]string{"DEV_SESSION_MEMBER_ADDRESS": "implementer1"}, codex.ThreadSettings{Model: "retained-model", ReasoningEffort: "high"})
			}
			if fault != "none" {
				if callErr == nil || lifecycle != 0 {
					t.Fatal("invalid purpose reached lifecycle", fault, callErr, lifecycle)
				}
				return
			}
			if callErr != nil || lifecycle != 1 {
				t.Fatal("exact known resume failed", callErr, lifecycle)
			}
			if _, err := client.Client.ResumeThreadWithSettings(ctx, "known-member", cwd, nil, codex.ThreadSettings{}); err == nil || lifecycle != 1 {
				t.Fatal("creating permission survived wrapper", err, lifecycle)
			}
			if client.allowImplicitResume("known-member") {
				t.Fatal("creating purpose granted watch restoration")
			}
		})
	}
}

func TestResolveNewThreadSettingsPreservesOmittedSettings(t *testing.T) {
	models := []codex.Model{
		{
			Model: "configured-default", DisplayName: "Configured Default", IsDefault: true,
			DefaultReasoningEffort: "medium",
			SupportedReasoningEfforts: []codex.ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "xhigh"},
			},
		},
		{
			Model: "bounded", DisplayName: "Bounded", DefaultReasoningEffort: "high",
			SupportedReasoningEfforts: []codex.ReasoningEffortOption{
				{ReasoningEffort: "medium"}, {ReasoningEffort: "high"},
			},
		},
	}

	settings, err := ResolveNewThreadSettings(models, codex.ThreadSettings{})
	if err != nil || settings != (codex.ThreadSettings{}) {
		t.Fatalf("omitted settings = %#v, %v", settings, err)
	}
	settings, err = ResolveNewThreadSettings(models, codex.ThreadSettings{Model: "bounded"})
	if err != nil || settings != (codex.ThreadSettings{Model: "bounded"}) {
		t.Fatalf("model-only settings = %#v, %v", settings, err)
	}
	settings, err = ResolveNewThreadSettings(models, codex.ThreadSettings{
		Model: "bounded", ReasoningEffort: "high",
	})
	if err != nil || settings != (codex.ThreadSettings{Model: "bounded", ReasoningEffort: "high"}) {
		t.Fatalf("explicit settings = %#v, %v", settings, err)
	}
	settings, err = ResolveNewThreadSettings(models, codex.ThreadSettings{ReasoningEffort: "xhigh"})
	if err != nil || settings != (codex.ThreadSettings{ReasoningEffort: "xhigh"}) {
		t.Fatalf("effort-only settings = %#v, %v", settings, err)
	}
	for _, requested := range []codex.ThreadSettings{
		{Model: "missing"},
		{Model: "bounded", ReasoningEffort: "xhigh"},
	} {
		if _, err := ResolveNewThreadSettings(models, requested); err == nil {
			t.Fatalf("invalid explicit settings were accepted: %#v", requested)
		}
	}
}

func TestStartThreadWithSettingsPassesOnlyExplicitSelections(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		settings codex.ThreadSettings
	}{
		{name: "omitted"},
		{name: "explicit", settings: codex.ThreadSettings{Model: "bounded", ReasoningEffort: "high"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil || request["method"] != "thread/start" {
					return fmt.Errorf("thread/start request = %#v, %v", request, err)
				}
				params := request["params"].(map[string]any)
				config := params["config"].(map[string]any)
				if testCase.settings.Model == "" {
					if _, ok := params["model"]; ok {
						return fmt.Errorf("omitted model reached thread/start: %#v", params)
					}
				} else if params["model"] != testCase.settings.Model {
					return fmt.Errorf("explicit model = %#v", params)
				}
				if testCase.settings.ReasoningEffort == "" {
					if _, ok := config["model_reasoning_effort"]; ok {
						return fmt.Errorf("omitted effort reached thread/start: %#v", config)
					}
				} else if config["model_reasoning_effort"] != testCase.settings.ReasoningEffort {
					return fmt.Errorf("explicit effort = %#v", config)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-new", "cwd": "/workspace/work/example",
					}},
				})
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := client.StartThreadWithSettings(ctx, "/workspace/work/example", nil, testCase.settings); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNewWithOptionsRetainsWorkspaceNonblockingInputPolicy(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		return writeObject(connection, map[string]any{
			"id": "input-1", "method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
				"isBlocking": false, "autoResolutionMs": 5,
				"questions": []any{map[string]any{
					"id": "choice", "header": "Choice", "question": "Choose",
				}},
			},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(client.Prompts("thread-1")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	prompts := client.Prompts("thread-1")
	if len(prompts) != 1 {
		t.Fatalf("nonblocking prompts = %#v", prompts)
	}
	prompt := prompts[0]
	if prompt.IsBlocking ||
		prompt.AutoResolutionVisibleAtMS < time.Now().Add(40*time.Second).UnixMilli() ||
		prompt.AutoResolutionAtMS < time.Now().Add(100*time.Second).UnixMilli() ||
		prompt.AutoResolutionVisibleAtMS >= prompt.AutoResolutionAtMS {
		t.Fatalf("workspace nonblocking prompt deadline = %#v", prompt)
	}
}

func TestListThreadActivityAcceptsOnlyWorkspaceThreads(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "thread/read" {
			return fmt.Errorf("expected thread/read: %#v, %v", request, err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-1", "cwd": "/workspace/work/one",
				"source": "vscode", "updatedAt": int64(100),
			}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	activities, err := client.ListThreadActivity(ctx, []ThreadActivity{{
		ID: "thread-1", Cwd: "/workspace/work/one",
	}})
	if err != nil || len(activities) != 1 || activities[0].UpdatedAt.Unix() != 100 {
		t.Fatalf("activities = %#v, %v", activities, err)
	}
}

func TestObserveThreadSemanticActivityAndUnknownProof(t *testing.T) {
	for _, testCase := range []struct {
		name, status, cwd                           string
		queue, pending, badQueue, unresolved, drift bool
		wantBlock                                   string
		wantError                                   bool
	}{
		{name: "idle", status: "completed"},
		{name: "active", status: "inProgress", wantBlock: "Codex has an active turn."},
		{name: "pending request", status: "completed", pending: true, wantBlock: "Codex has pending requests."},
		{name: "queued", status: "completed", queue: true, wantBlock: "Codex has queued messages."},
		{name: "unknown status", status: "unknown", wantError: true},
		{name: "wrong directory", status: "completed", cwd: "/foreign", wantError: true},
		{name: "malformed queue", status: "completed", badQueue: true, wantError: true},
		{name: "unresolved attempt", status: "completed", unresolved: true, wantError: true},
		{name: "turn drift", status: "completed", drift: true, wantError: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cwd := "/workspace/work/one"
			reads, turnReads := 0, 0
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for {
					request, err := readObject(connection)
					if err != nil {
						return nil
					}
					var result any
					switch request["method"] {
					case "thread/read":
						reads++
						if testCase.pending && reads == 1 {
							if err := writeObject(connection, map[string]any{"id": "input-1", "method": "item/tool/requestUserInput",
								"params": map[string]any{"threadId": "thread-1", "turnId": "turn-1", "itemId": "item-1",
									"questions": []any{map[string]any{"id": "choice", "header": "Choice", "question": "Continue?"}}}}); err != nil {
								return err
							}
						}
						returned := cwd
						if testCase.cwd != "" {
							returned = testCase.cwd
						}
						result = map[string]any{"thread": map[string]any{"id": "thread-1", "cwd": returned, "source": "vscode", "updatedAt": time.Now().Unix() + int64(reads)}}
					case "thread/turns/list":
						turnReads++
						params := request["params"].(map[string]any)
						if params["limit"] != float64(1) || params["sortDirection"] != "desc" || params["itemsView"] != "notLoaded" {
							return fmt.Errorf("latest-turn selector = %#v", params)
						}
						status := testCase.status
						if testCase.drift && turnReads > 1 {
							status = "inProgress"
						}
						result = map[string]any{"data": []any{map[string]any{"id": "turn-1", "status": status}}}
					case "thread/queue/list":
						var queue any = []any{}
						if testCase.queue {
							queue = []any{map[string]any{"id": "queued-1", "clientUserMessageId": "message-1"}}
						}
						if testCase.badQueue {
							queue = nil
						}
						result = map[string]any{"data": queue}
					default:
						return fmt.Errorf("unexpected observation request %#v", request)
					}
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
						return err
					}
				}
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{SubmissionLedgerPath: filepath.Join(t.TempDir(), "attempts.json")})
			defer client.Close()
			client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) { return ArchiveActive, nil }
			if testCase.unresolved {
				if err := client.PrepareSendWithOptions("thread-1", "message", "client-1", "", false, codex.TurnOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			observation, err := client.ObserveThread(ctx, "thread-1", cwd)
			if testCase.wantError {
				if err == nil {
					t.Fatalf("unknown observation succeeded: %#v", observation)
				}
				if testCase.unresolved {
					var failure *ObservationError
					if !errors.As(err, &failure) || failure.Code != "submission_unverified" {
						t.Fatalf("submission error=%v", err)
					}
				}
			} else {
				if err != nil || !observation.ActivityKnown || observation.ActivityToken == "" || observation.Idle != (testCase.wantBlock == "") {
					t.Fatalf("observation=%#v, %v", observation, err)
				}
				if observation.LastActivityAt != nil {
					t.Fatal("missing history boundaries invented a date")
				}
				if testCase.wantBlock != "" && (len(observation.Blockers) != 1 || observation.Blockers[0] != testCase.wantBlock) {
					t.Fatalf("blockers=%#v", observation.Blockers)
				}
				if reads != 2 || turnReads != 2 {
					t.Fatalf("rechecks=%d metadata/%d turns", reads, turnReads)
				}
				if testCase.name == "idle" {
					again, err := client.ObserveThread(ctx, "thread-1", cwd)
					if err != nil || again.ActivityToken != observation.ActivityToken {
						t.Fatalf("administrative updatedAt changed activity: %#v, %v", again, err)
					}
				}
			}
		})
	}
}

func TestRetireThreadReportsFailingStage(t *testing.T) {
	for failAt, stage := range []string{
		"find session conversation", "verify session conversation", "verify session conversation",
		"verify conversation is idle", "archive session conversation",
	} {
		t.Run(fmt.Sprintf("%d", failAt), func(t *testing.T) {
			rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(rollout, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				for i, method := range []string{"thread/list", "thread/read", "thread/read", "thread/turns/list", "thread/archive"} {
					request, err := readObject(connection)
					if err != nil {
						return err
					}
					if request["method"] != method {
						return fmt.Errorf("method = %v, want %s", request["method"], method)
					}
					if i == failAt {
						return writeObject(connection, map[string]any{"id": request["id"], "error": map[string]any{"code": -32000, "message": "fixture failure"}})
					}
					thread := map[string]any{"id": "thread-1", "cwd": "/workspace/work/example", "source": "vscode", "path": rollout}
					var result any
					switch i {
					case 0:
						result = map[string]any{"data": []any{thread}}
					case 1, 2:
						result = map[string]any{"thread": thread}
					case 3:
						result = map[string]any{"data": []any{map[string]any{"id": "turn-1", "status": "completed"}}}
					}
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
						return err
					}
				}
				return nil
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
			client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) {
				return ArchiveActive, nil
			}
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := client.RetireThread(ctx, "thread-1", "/workspace/work/example", false)
			if err == nil || !strings.Contains(err.Error(), stage+":") || !strings.Contains(err.Error(), "fixture failure") {
				t.Fatalf("retirement error = %v, want stage %s and cause", err, stage)
			}
		})
	}
}

func TestRetireThreadInterruptsAnActiveTurnBeforeArchiving(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{
			"thread/list", "thread/read", "thread/read", "thread/turns/list",
			"thread/turns/list", "turn/interrupt", "thread/turns/list", "thread/archive",
		} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %v, want %s", index, request["method"], expected)
			}
			params, _ := request["params"].(map[string]any)
			if index > 0 && params["threadId"] != "thread-1" {
				return fmt.Errorf("wrong retirement thread: %#v", request)
			}
			var result any = map[string]any{}
			switch index {
			case 0:
				result = map[string]any{"data": []any{map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example", "source": "vscode",
				}}}
			case 1:
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example", "source": "vscode",
				}}
			case 2:
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "cwd": "/workspace/work/example", "source": "vscode",
					"path": rollout,
				}}
			case 3, 4:
				result = map[string]any{"data": []any{map[string]any{
					"id": "turn-1", "status": "inProgress",
				}}}
			case 5:
				if params["turnId"] != "turn-1" {
					return fmt.Errorf("wrong interrupted turn: %#v", request)
				}
			case 6:
				result = map[string]any{"data": []any{map[string]any{
					"id": "turn-1", "status": "interrupted",
				}}}
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": result,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) {
		return ArchiveActive, nil
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.RetireThread(ctx, "thread-1", "/workspace/work/example", true); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverForkThreadResumesMatchingPersistedFork(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		loaded, err := readObject(connection)
		if err != nil || loaded["method"] != "thread/loaded/list" {
			return fmt.Errorf("fork loaded lookup: %#v, %v", loaded, err)
		}
		if err := writeObject(connection, map[string]any{"id": loaded["id"], "result": map[string]any{"data": []any{}}}); err != nil {
			return err
		}
		for index := 0; index < 3; index++ {
			request, err := readAfterEmptyRecoveryIndex(connection)
			if err != nil {
				return err
			}
			params, _ := request["params"].(map[string]any)
			switch index {
			case 0:
				if request["method"] != "thread/list" || params["cwd"] != "/workspace/work/fork" {
					return fmt.Errorf("invalid recovery lookup: %#v", request)
				}
				err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{
					"data": []any{map[string]any{
						"id": "thread-fork", "cwd": "/workspace/work/fork", "forkedFromId": "thread-source", "source": "vscode",
					}},
				}})
			case 1:
				if request["method"] != "thread/turns/list" || params["threadId"] != "thread-fork" {
					return fmt.Errorf("invalid fork idle check: %#v", request)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}},
				})
			case 2:
				if request["method"] != "thread/resume" || params["threadId"] != "thread-fork" ||
					params["cwd"] != "/workspace/work/fork" {
					return fmt.Errorf("invalid recovered fork resume: %#v", request)
				}
				err = writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{
					"thread": map[string]any{"id": "thread-fork", "cwd": "/workspace/work/fork"},
				}})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := client.RecoverForkThread(
		ctx, "thread-source", "/workspace/work/fork",
		map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"}, codex.ThreadSettings{},
	)
	if err != nil || id != "thread-fork" {
		t.Fatalf("recovered fork = %q, %v", id, err)
	}
}

func TestRecoverArchivedThreadUnarchivesAndResumesExactIdentity(t *testing.T) {
	threadID := "thread-archived"
	cwd := "/workspace/work/revived"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{"thread/list", "thread/list", "thread/unarchive", "thread/resume"} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
			}
			params := request["params"].(map[string]any)
			switch index {
			case 0, 1:
				if params["cwd"] != cwd || params["archived"] != (index == 1) {
					return fmt.Errorf("thread lookup %d = %#v", index, params)
				}
				if params["useStateDbOnly"] == true {
					return fmt.Errorf("revival absence lookup must remain unindexed: %#v", params)
				}
				data := []any{}
				if index == 1 {
					data = append(data,
						map[string]any{"id": "older-thread", "cwd": cwd, "source": "vscode"},
						map[string]any{"id": threadID, "cwd": cwd, "source": "vscode"},
					)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": data},
				})
			case 2:
				if params["threadId"] != threadID {
					return fmt.Errorf("unarchive params = %#v", params)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": threadID, "cwd": cwd, "source": "vscode",
					}},
				})
			case 3:
				if params["threadId"] != threadID || params["cwd"] != cwd {
					return fmt.Errorf("resume params = %#v", params)
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": threadID, "cwd": cwd,
					}},
				})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := client.RecoverArchivedThread(
		ctx, threadID, cwd, map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"},
	)
	if err != nil || id != threadID {
		t.Fatalf("recovered thread = %q, %v", id, err)
	}
}

func TestRecoverArchivedThreadRetryResumesAlreadyActiveIdentity(t *testing.T) {
	threadID := "thread-active"
	cwd := "/workspace/work/revived"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{"thread/list", "thread/list", "thread/resume"} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
			}
			params := request["params"].(map[string]any)
			if index < 2 {
				data := []any{}
				if index == 0 {
					data = append(data, map[string]any{"id": threadID, "cwd": cwd, "source": "vscode"})
				} else {
					data = append(data,
						map[string]any{"id": "older-thread-1", "cwd": cwd, "source": "vscode"},
						map[string]any{"id": "older-thread-2", "cwd": cwd, "source": "vscode"},
					)
				}
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": data},
				}); err != nil {
					return err
				}
				continue
			}
			if params["threadId"] != threadID || params["cwd"] != cwd {
				return fmt.Errorf("resume params = %#v", params)
			}
			return writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{"thread": map[string]any{
					"id": threadID, "cwd": cwd,
				}},
			})
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := client.RecoverArchivedThread(ctx, threadID, cwd, nil)
	if err != nil || id != threadID {
		t.Fatalf("retried recovery = %q, %v", id, err)
	}
}

func TestRecoverArchivedThreadRejectsAnotherDirectoryIdentity(t *testing.T) {
	cwd := "/workspace/work/revived"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 2; index++ {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			data := []any{}
			if index == 0 {
				data = append(data, map[string]any{"id": "thread-other", "cwd": cwd, "source": "vscode"})
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{"data": data},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.RecoverArchivedThread(ctx, "thread-expected", cwd, nil)
	if err == nil || !strings.Contains(err.Error(), "another active Codex thread") {
		t.Fatalf("identity error = %v", err)
	}
}

func TestRecoverCreatingThreadIgnoresLoadedStructuredSources(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index := 0; index < 4; index++ {
			request, err := readAfterEmptyRecoveryIndex(connection)
			if err != nil {
				return err
			}
			switch index {
			case 0:
				if request["method"] != "thread/loaded/list" {
					return fmt.Errorf("expected thread/loaded/list, got %v", request["method"])
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{
						"data": []any{"thread-subagent"}, "nextCursor": nil,
					},
				})
			case 1:
				if request["method"] != "thread/read" {
					return fmt.Errorf("expected thread/read, got %v", request["method"])
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-subagent", "cwd": "/workspace/work/other",
						"source": map[string]any{"subAgent": map[string]any{"threadSpawn": "agent"}},
					}},
				})
			case 2:
				if request["method"] != "thread/list" {
					return fmt.Errorf("expected thread/list, got %v", request["method"])
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{}},
				})
			case 3:
				if request["method"] != "thread/start" {
					return fmt.Errorf("expected thread/start, got %v", request["method"])
				}
				err = writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": "thread-new", "cwd": "/workspace/work/example",
					}},
				})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := client.RecoverCreatingThread(
		ctx, "", "/workspace/work/example",
		map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"},
	)
	if err != nil || id != "thread-new" {
		t.Fatalf("structured unrelated source recovery = %q, %v", id, err)
	}
}

func TestRetireThreadRefusesAmbiguousCwdLookup(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{
					map[string]any{"id": "thread-1", "cwd": "/workspace/work/example"},
					map[string]any{"id": "thread-2", "cwd": "/workspace/work/example"},
				},
			},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, "", "/workspace/work/example", false); err == nil ||
		!strings.Contains(err.Error(), "ambiguous retirement") {
		t.Fatalf("ambiguous retirement error = %v", err)
	}
}

func TestRetirementDiscoveryFindsRootsOutsideTheDefaultProvider(t *testing.T) {
	for _, byID := range []bool{false, true} {
		t.Run(fmt.Sprintf("byID=%t", byID), func(t *testing.T) {
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil {
					return err
				}
				params := request["params"].(map[string]any)
				if request["method"] != "thread/list" || params["cwd"] != "/workspace/work/example" ||
					params["archived"] != byID || !reflect.DeepEqual(params["sourceKinds"], []any{"vscode"}) {
					return fmt.Errorf("retirement discovery scope changed: %#v", request)
				}
				if !byID && params["useStateDbOnly"] != true {
					return fmt.Errorf("retirement lost indexed discovery: %#v", request)
				}
				// Match native filtering: omitting modelProviders hides this
				// alternate-provider root. A present empty list includes it.
				threads := []any{}
				if providers, ok := params["modelProviders"].([]any); ok && len(providers) == 0 {
					threads = append(threads, map[string]any{"id": "alternate-root", "cwd": "/workspace/work/example",
						"source": "vscode", "modelProvider": "alternate"})
				}
				return writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"data": threads}})
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var thread codex.ThreadMetadata
			var found bool
			var err error
			if byID {
				thread, found, err = client.retirementThreadByID(ctx, "alternate-root", "/workspace/work/example", true)
			} else {
				thread, found, err = client.retirementCandidate(ctx, "/workspace/work/example", false, true)
			}
			if err != nil || !found || thread.ID != "alternate-root" {
				t.Fatalf("alternate-provider root discovery: thread=%#v found=%t error=%v", thread, found, err)
			}
		})
	}
}

func TestRetireThreadRefusesAnotherActiveThreadBesideTheExpectedOne(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"data": []any{
					map[string]any{
						"id": "thread-orphan", "cwd": "/workspace/work/example", "source": "vscode",
					},
					map[string]any{
						"id": "thread-expected", "cwd": "/workspace/work/example", "source": "vscode",
					},
				},
			},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) {
		return ArchiveActive, nil
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(
		ctx, "thread-expected", "/workspace/work/example", true,
	); err == nil || !strings.Contains(err.Error(), "ambiguous retirement") {
		t.Fatalf("active sibling retirement error = %v", err)
	}
}

func TestRetireThreadTreatsMissingCwdCandidateAsAlreadyRetired(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil {
			return err
		}
		params := request["params"].(map[string]any)
		if request["method"] != "thread/list" || params["archived"] != false || params["useStateDbOnly"] == true {
			return fmt.Errorf("request = %#v", request)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, "", "/workspace/work/example", false); err != nil {
		t.Fatal(err)
	}
}

func TestRetireThreadRecoversPersistedArchivedIdentityAfterActiveCheck(t *testing.T) {
	cwd := "/workspace/work/example"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readObject(connection)
		if err != nil || request["method"] != "thread/list" {
			return fmt.Errorf("active retirement check = %#v, %v", request, err)
		}
		params := request["params"].(map[string]any)
		if params["useStateDbOnly"] != true || params["cwd"] != cwd || params["archived"] != false {
			return fmt.Errorf("proved-root retirement must use indexed active discovery: %#v", params)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	client.archiveProof = func(_ context.Context, id, readCwd, project string) (ArchiveState, error) {
		if id != "thread-1" || readCwd != cwd || project != "" {
			return ArchiveUnknown, errors.New("wrong retained root identity")
		}
		return ArchiveArchived, nil
	}
	defer client.Close()
	if err := client.RecordThreadOperationAttempt(cwd, "thread-1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, "", cwd, false); err != nil {
		t.Fatal(err)
	}
	threadID, err := client.ThreadOperationAttempt(cwd)
	if err != nil || threadID != "" {
		t.Fatalf("retirement marker after cleanup = %q, %v", threadID, err)
	}
}

func TestRetireThreadKeepsAttemptsWhenArchivedRootHasActiveCandidate(t *testing.T) {
	for _, activeID := range []string{"thread-sibling", "thread-1"} {
		t.Run(activeID, func(t *testing.T) {
			cwd := "/workspace/work/example"
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				if err := handshake(connection); err != nil {
					return err
				}
				request, err := readObject(connection)
				if err != nil || request["method"] != "thread/list" {
					return fmt.Errorf("active retirement check = %#v, %v", request, err)
				}
				return writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
						"id": activeID, "cwd": cwd, "source": "vscode",
					}}},
				})
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
			client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) {
				return ArchiveArchived, nil
			}
			defer client.Close()
			if err := client.RecordThreadOperationAttempt(cwd, "thread-1"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.RetireThread(ctx, "thread-1", cwd, false); err == nil ||
				!strings.Contains(err.Error(), "also appears in active discovery") {
				t.Fatalf("archived root with active candidate passed: %v", err)
			}
			threadID, err := client.ThreadOperationAttempt(cwd)
			if err != nil || threadID != "thread-1" {
				t.Fatalf("retirement marker after refusal = %q, %v", threadID, err)
			}
		})
	}
}

// This peer supplies real metadata and archive files to the ordinary proof.
// Its only mutation is the exact thread/archive requested by RetireThread.
type loadedRetirementFixture struct {
	mu                                            sync.Mutex
	cwd, home, root, sibling, path, archive, mode string
	loaded                                        []string
	reads, archives                               int
	archived                                      bool
	cancel                                        context.CancelFunc
	methods                                       []string
}

func newLoadedRetirementFixture(t *testing.T, mode string, cancel context.CancelFunc) (*Client, *loadedRetirementFixture) {
	t.Helper()
	f := &loadedRetirementFixture{cwd: "/workspace/work/example", home: t.TempDir(), root: "11111111-1111-7111-8111-111111111111", sibling: "22222222-2222-7222-8222-222222222222", mode: mode, cancel: cancel}
	name := "rollout-2026-10-24T00-00-00-" + f.root + ".jsonl"
	f.path, f.archive = filepath.Join(f.home, "sessions", name), filepath.Join(f.home, "archived_sessions", name)
	for _, path := range []string{f.path, f.archive} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "active" || strings.HasPrefix(mode, "persisted") {
		if err := os.WriteFile(f.path, []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "persisted-missing" {
		if err := os.Remove(f.path); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "persisted-nonregular" {
		if err := os.Remove(f.path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.loaded = []string{f.root}
	if strings.HasPrefix(mode, "persisted") {
		f.loaded = []string{}
	}
	switch mode {
	case "absent":
		f.loaded = []string{}
	case "sibling", "unreadable", "invalid-other", "structured-same-cwd", "structured-other-cwd":
		f.loaded = []string{f.root, f.sibling}
	case "sibling-only", "persisted-sibling":
		f.loaded = []string{f.sibling}
	}
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		defer connection.CloseNow()
		if err := handshake(connection); err != nil {
			return err
		}
		for {
			request, err := readObject(connection)
			if err != nil {
				return nil
			}
			method, _ := request["method"].(string)
			params, _ := request["params"].(map[string]any)
			f.mu.Lock()
			f.methods = append(f.methods, method)
			var result any = map[string]any{}
			var failure string
			switch method {
			case "thread/list":
				if params["cwd"] != f.cwd || params["archived"] != false || params["useStateDbOnly"] != true || !reflect.DeepEqual(params["sourceKinds"], []any{"vscode"}) || !reflect.DeepEqual(params["modelProviders"], []any{}) {
					failure = "indexed all-provider retirement scope changed"
				}
				result = map[string]any{"data": []any{}}
			case "thread/loaded/list":
				result = map[string]any{"data": f.loaded}
				if mode == "cancel" || mode == "persisted-cancel" {
					f.cancel()
				}
			case "thread/read":
				id, _ := params["threadId"].(string)
				if id != f.root && id != f.sibling {
					failure = "read adopted an unknown retirement identity"
					break
				}
				if id == f.root {
					f.reads++
					if mode == "metadata-cancel" && f.reads == 2 {
						f.cancel()
						failure = "fixture metadata observation failure"
					}
				}
				path := f.path
				if f.archived {
					path = f.archive
				}
				metadata := map[string]any{"id": id, "cwd": f.cwd, "source": "vscode", "path": path, "historyMode": "paginated", "preview": "", "ephemeral": false, "status": map[string]any{"type": "idle"}}
				if params["excludeTurns"] != true {
					metadata["turns"] = []any{}
				}
				if strings.HasPrefix(mode, "persisted") {
					metadata["status"] = map[string]any{"type": "notLoaded"}
				}
				if strings.HasPrefix(mode, "persisted") && id == f.root && !f.archived && f.reads >= 2 {
					switch mode {
					case "persisted-nil-path":
						metadata["path"] = nil
					case "persisted-preview":
						metadata["preview"] = "existing content"
					case "persisted-ephemeral":
						metadata["ephemeral"] = true
					case "persisted-missing-ephemeral":
						delete(metadata, "ephemeral")
					case "persisted-idle":
						metadata["status"] = map[string]any{"type": "idle"}
					case "persisted-extra-status":
						metadata["status"] = map[string]any{"type": "notLoaded", "extra": true}
					case "persisted-wrong-id":
						metadata["id"] = f.sibling
					case "persisted-wrong-cwd":
						metadata["cwd"] = "/workspace/work/other"
					case "persisted-wrong-source":
						metadata["source"] = "cli"
					case "persisted-unreadable":
						failure = "fixture metadata unavailable"
					case "persisted-invalid":
						metadata["cwd"] = 7
					case "persisted-archived-path":
						metadata["path"] = f.archive
					case "persisted-drift":
						if f.reads >= 4 {
							metadata["projectId"] = "changed-project"
						}
					case "persisted-status-drift":
						if f.reads >= 5 {
							metadata["status"] = map[string]any{"type": "idle"}
						}
					case "persisted-history-drift":
						if f.reads >= 6 {
							metadata["preview"] = "changed history"
						}
					case "persisted-file-drift":
						if f.reads == 6 {
							if err := os.Rename(f.path, f.path+".before"); err != nil {
								f.mu.Unlock()
								return err
							}
							if err := os.WriteFile(f.path, []byte("{}\n"), 0600); err != nil {
								f.mu.Unlock()
								return err
							}
						}
					}
				}
				if id == f.sibling {
					metadata["path"] = filepath.Join(f.home, "sessions", "rollout-2026-10-24T00-00-00-"+f.sibling+".jsonl")
					if mode == "structured-same-cwd" || mode == "structured-other-cwd" {
						metadata["source"] = map[string]any{"subAgent": map[string]any{"threadSpawn": "agent"}}
						if mode == "structured-other-cwd" {
							metadata["cwd"] = "/workspace/work/other"
						}
					}
					if mode == "unreadable" {
						failure = "fixture metadata unavailable"
					}
					if mode == "invalid-other" {
						delete(metadata, "source")
					}
				}
				if id == f.root && f.reads >= 2 {
					switch mode {
					case "wrong-id":
						metadata["id"] = f.sibling
					case "wrong-cwd":
						metadata["cwd"] = "/workspace/work/other"
					case "wrong-source":
						metadata["source"] = "cli"
					case "invalid":
						metadata["cwd"] = 7
					case "nonfresh":
						metadata["preview"] = "existing content"
					case "drift":
						if f.reads >= 3 {
							metadata["projectId"] = "changed-project"
						}
					case "path-drift":
						if f.reads >= 3 {
							metadata["path"] = f.archive
						}
					}
				}
				result = map[string]any{"thread": metadata}
			case "thread/turns/list":
				if (mode != "active" && !strings.HasPrefix(mode, "persisted")) || params["threadId"] != f.root {
					failure = "unexpected retirement history read"
				}
				result = map[string]any{"data": []any{}}
				if mode == "active" || mode == "persisted-active-turn" {
					result = map[string]any{"data": []any{map[string]any{"id": "active-turn", "status": "inProgress"}}}
				}
			case "thread/archive":
				if params["threadId"] != f.root {
					failure = "archive changed the retained root"
					break
				}
				f.archives++
				if mode == "archive-failure" || mode == "persisted-archive-failure" {
					failure = "fixture archive refused"
					break
				}
				header, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": f.root, "cwd": f.cwd}})
				if err := os.WriteFile(f.archive, append(header, '\n'), 0600); err != nil {
					f.mu.Unlock()
					return err
				}
				f.archived = true
			default:
				f.mu.Unlock()
				return fmt.Errorf("unexpected retirement RPC: %s", method)
			}
			f.mu.Unlock()
			reply := map[string]any{"id": request["id"], "result": result}
			if failure != "" {
				delete(reply, "result")
				reply["error"] = map[string]any{"code": -32000, "message": failure}
			}
			if err := writeObject(connection, reply); err != nil {
				return nil
			}
		}
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{SubmissionLedgerPath: filepath.Join(t.TempDir(), "submissions.json")})
	client.CodexHome = f.home
	t.Cleanup(client.Close)
	if err := client.RecordThreadOperationAttempt(f.cwd, f.root); err != nil {
		t.Fatal(err)
	}
	return client, f
}

func TestRetireThreadLoadedRootAbsentFromIndex(t *testing.T) {
	client, f := newLoadedRetirementFixture(t, "", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, f.root, f.cwd, false); err != nil {
		t.Fatal(err)
	}
	if state, err := client.ProveArchivedRootThread(ctx, f.root, f.cwd); err != nil || state != ArchiveArchived {
		t.Fatalf("actual archive proof=%v, %v", state, err)
	}
	if id, err := client.ThreadOperationAttempt(f.cwd); err != nil || id != "" {
		t.Fatal("successful archive retained retirement attempt", id, err)
	}
	if err := client.RecordThreadOperationAttempt(f.cwd, f.root); err != nil {
		t.Fatal(err)
	}
	if err := client.RetireThread(ctx, f.root, f.cwd, false); err != nil {
		t.Fatal("archived replay", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.archives != 1 {
		t.Fatal("archive/replay forwarded the wrong number of archives", f.archives)
	}
	if f.reads < 4 {
		t.Fatal("retirement skipped exact-root, loaded, metadata or history proof", f.methods)
	}
}

func TestRetireThreadPersistedEmptyRootAbsentFromDiscovery(t *testing.T) {
	client, f := newLoadedRetirementFixture(t, "persisted", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, f.root, f.cwd, false); err != nil {
		t.Fatal(err)
	}
	if state, err := client.ProveArchivedRootThread(ctx, f.root, f.cwd); err != nil || state != ArchiveArchived {
		t.Fatalf("actual archive proof=%v, %v", state, err)
	}
	if id, err := client.ThreadOperationAttempt(f.cwd); err != nil || id != "" {
		t.Fatal("successful archive retained retirement attempt", id, err)
	}
	if err := client.RecordThreadOperationAttempt(f.cwd, f.root); err != nil {
		t.Fatal(err)
	}
	if err := client.RetireThread(ctx, f.root, f.cwd, false); err != nil {
		t.Fatal("archived replay", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.archives != 1 {
		t.Fatal("archive/replay forwarded the wrong number of archives", f.archives)
	}
	if f.reads < 4 {
		t.Fatal("retirement skipped exact-root, loaded, metadata or history proof", f.methods)
	}
}

func TestRetireThreadPersistedEmptyRootRefusesUnsafeEvidence(t *testing.T) {
	for _, mode := range []string{"missing", "nonregular", "nil-path", "preview", "ephemeral", "missing-ephemeral", "idle", "extra-status", "wrong-id", "wrong-cwd", "wrong-source", "unreadable", "invalid", "archived-path", "drift", "status-drift", "history-drift", "file-drift", "sibling", "unresolved", "active-turn", "cancel", "archive-failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, f := newLoadedRetirementFixture(t, "persisted-"+mode, cancel)
			if mode == "unresolved" {
				if err := client.PrepareSendWithOptions(f.root, "message", "client-1", "", false, codex.TurnOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			err := client.RetireThread(ctx, f.root, f.cwd, false)
			if err == nil {
				t.Fatal("unsafe persisted retirement accepted")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation changed", err)
			}
			if id, readErr := client.ThreadOperationAttempt(f.cwd); readErr != nil || id != f.root {
				t.Fatal("refusal cleared attempt evidence", id, readErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			want := 0
			if mode == "archive-failure" {
				want = 1
			}
			if f.archives != want || f.archived {
				t.Fatal("unsafe archive effects", f.archives, f.methods, err)
			}
		})
	}
}

func TestRetireThreadPersistedEmptyRootForceRetainsIdentityProof(t *testing.T) {
	client, f := newLoadedRetirementFixture(t, "persisted-preview", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, f.root, f.cwd, true); err == nil {
		t.Fatal("force bypassed persisted identity proof")
	}
	if id, err := client.ThreadOperationAttempt(f.cwd); err != nil || id != f.root {
		t.Fatal("force refusal cleared attempt", id, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.archives != 0 {
		t.Fatal("force archived unproved root")
	}
}

func TestRetireThreadLoadedDiscoveryExcludesStructuredSources(t *testing.T) {
	for _, mode := range []string{"structured-same-cwd", "structured-other-cwd"} {
		t.Run(mode, func(t *testing.T) {
			client, f := newLoadedRetirementFixture(t, mode, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.RetireThread(ctx, f.root, f.cwd, false); err != nil {
				t.Fatal(err)
			}
			if state, err := client.ProveArchivedRootThread(ctx, f.root, f.cwd); err != nil || state != ArchiveArchived {
				t.Fatal("original root archive proof", state, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.archives != 1 {
				t.Fatal("excluded structured source changed root retirement", f.archives, f.methods)
			}
		})
	}
}

func TestRetireThreadLoadedDiscoveryRefusesUnsafeEvidence(t *testing.T) {
	for _, mode := range []string{"absent", "sibling", "sibling-only", "unreadable", "invalid-other", "wrong-id", "wrong-cwd", "wrong-source", "invalid", "drift", "path-drift", "cancel", "nonfresh", "active", "archive-failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, f := newLoadedRetirementFixture(t, mode, cancel)
			err := client.RetireThread(ctx, f.root, f.cwd, false)
			if err == nil {
				t.Fatal("unsafe retirement accepted")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation changed", err)
			}
			if id, readErr := client.ThreadOperationAttempt(f.cwd); readErr != nil || id != f.root {
				t.Fatal("refusal cleared attempt evidence", id, readErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			wantArchives := 0
			if mode == "archive-failure" {
				wantArchives = 1
			}
			if f.archives != wantArchives || f.archived {
				t.Fatal("refusal archived or skipped the intended archive failure", f.archives, f.methods, err)
			}
			if f.reads < 1 {
				t.Fatal("refusal skipped actual retained-root proof", f.methods)
			}
		})
	}
}

func TestRetireThreadArchivesAFreshThreadWithoutARollout(t *testing.T) {
	threadID := "thread-fresh"
	cwd := "/workspace/work/fresh"
	rollout := filepath.Join(t.TempDir(), "missing-rollout.jsonl")
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for index, expected := range []string{
			"thread/list", "thread/read", "thread/read", "thread/archive",
		} {
			request, err := readObject(connection)
			if err != nil {
				return err
			}
			if request["method"] != expected {
				return fmt.Errorf("request %d = %#v, want %s", index, request, expected)
			}
			if index == 0 {
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
						"id": threadID, "cwd": cwd, "source": "vscode",
					}}},
				}); err != nil {
					return err
				}
				continue
			}
			if index == 1 || index == 2 {
				if err := writeObject(connection, map[string]any{
					"id": request["id"], "result": map[string]any{"thread": map[string]any{
						"id": threadID, "cwd": cwd, "source": "vscode", "status": map[string]any{"type": "idle"},
						"historyMode": "paginated", "preview": "", "forkedFromId": "",
						"ephemeral": false, "path": rollout, "turns": []any{},
					}},
				}); err != nil {
					return err
				}
				continue
			}
			if err := writeObject(connection, map[string]any{
				"id": request["id"], "result": map[string]any{},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	client.archiveProof = func(context.Context, string, string, string) (ArchiveState, error) {
		return ArchiveFresh, nil
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.RetireThread(ctx, threadID, cwd, false); err != nil {
		t.Fatal(err)
	}
}

// This is the selected 0.160 boundary: read can describe a loaded root before
// its rollout exists, while resume fails even though start installed its policy.
func TestRecoverCreatingThreadAdoptsLoadedUnmaterializedRootWithoutResume(t *testing.T) {
	for _, recordedID := range []string{"", "thread-existing"} {
		name := "lost helper response"
		if recordedID != "" {
			name = "recorded root"
		}
		t.Run(name, func(t *testing.T) {
			cwd := "/workspace/work/example"
			rollout := filepath.Join(t.TempDir(), "not-yet-materialized.jsonl")
			environment := map[string]string{"DEV_SESSION_WORKSPACE": "/workspace", "DEV_SESSION_SLUG": "example"}
			policy := recoveryFixturePolicy()
			done := make(chan struct{})
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				defer close(done)
				defer connection.CloseNow()
				if err := handshake(connection); err != nil {
					return err
				}
				methods := []string{"thread/start", "thread/loaded/list", "thread/read", "thread/list", "thread/list", "thread/list", "thread/read"}
				for step := 0; ; step++ {
					request, err := readObject(connection)
					if err != nil {
						if step == len(methods) {
							return nil
						}
						return err
					}
					if request["method"] == "thread/resume" {
						// Return the real selected-server failure promptly, then fail the fixture.
						_ = writeObject(connection, map[string]any{"id": request["id"], "error": map[string]any{
							"code": -32600, "message": "no rollout found for thread id thread-existing",
						}})
						return errors.New("unmaterialized adoption attempted thread/resume")
					}
					if step >= len(methods) || request["method"] != methods[step] {
						return fmt.Errorf("unexpected recovery request at step %d: %#v", step, request)
					}
					params := request["params"].(map[string]any)
					var result map[string]any
					switch step {
					case 0:
						if err := checkRecoveryFixturePolicy(params, environment, policy, false); err != nil {
							return err
						}
						if params["cwd"] != cwd || params["model"] != "frozen-full-lead" || params["config"].(map[string]any)["model_reasoning_effort"] != "xhigh" {
							return fmt.Errorf("original root settings changed: %#v", params)
						}
						result = map[string]any{"thread": freshThreadMetadata("thread-existing", cwd, rollout)}
					case 1:
						result = map[string]any{"data": []any{"thread-existing"}}
					case 2, 6:
						if params["threadId"] != "thread-existing" {
							return fmt.Errorf("wrong recovery read: %#v", params)
						}
						result = map[string]any{"thread": freshThreadMetadata("thread-existing", cwd, rollout)}
					case 3, 4, 5:
						if params["cwd"] != cwd || params["archived"] != false || params["sortDirection"] != "asc" || fmt.Sprint(params["sourceKinds"]) != "[vscode]" {
							return fmt.Errorf("recovery discovery filters changed: %#v", params)
						}
						if step == 3 && params["useStateDbOnly"] != true {
							return fmt.Errorf("missing index pass: %#v", params)
						}
						if step > 3 {
							if _, exists := params["useStateDbOnly"]; exists {
								return fmt.Errorf("missing filesystem pass: %#v", params)
							}
						}
						if step == 5 && params["cursor"] != "last" {
							return fmt.Errorf("filesystem discovery did not finish pagination: %#v", params)
						}
						result = map[string]any{"data": []any{}}
						if step == 4 {
							result["nextCursor"] = "last"
						}
					}
					if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
						return err
					}
				}
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{DeveloperInstructions: recoveryFixtureLifecycleInstructions})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := client.StartThreadWithSettings(ctx, cwd, environment, codex.ThreadSettings{
				Model: "frozen-full-lead", ReasoningEffort: "xhigh", Policy: policy,
			}); err != nil {
				t.Fatal(err)
			}
			resolved := false
			id, err := client.RecoverCreatingThreadWithPolicyAndSettingsResolver(ctx, recordedID, cwd, environment, policy,
				func() (codex.ThreadSettings, error) {
					resolved = true
					return codex.ThreadSettings{}, errors.New("current model catalog changed")
				},
			)
			if err != nil || id != "thread-existing" || resolved {
				t.Fatalf("loaded-root adoption = %q, resolved=%t, error=%v", id, resolved, err)
			}
			client.Close()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("recovery fixture did not finish")
			}
		})
	}
}

func TestRecoverCreatingThreadRefusesUnprovableUnmaterializedRoot(t *testing.T) {
	const cwd = "/workspace/work/example"
	for _, test := range []struct {
		name, field, failure, want string
		value                      any
		missing                    bool
	}{
		{name: "wrong history ID", field: "id", value: "other", want: "wrong thread"},
		{name: "wrong history cwd", field: "cwd", value: "/wrong", want: "wrong working directory"},
		{name: "wrong history source", field: "source", value: "cli", want: "not a fresh idle"},
		{name: "fork root", field: "forkedFromId", value: "source", want: "refusing a fork"},
		{name: "missing path", field: "path", missing: true, want: "no rollout path"},
		{name: "invalid path", field: "path", value: "relative.jsonl", want: "invalid rollout path"},
		{name: "ephemeral root", field: "ephemeral", value: true, want: "not a fresh idle"},
		{name: "missing ephemeral", field: "ephemeral", missing: true, want: "not a fresh idle"},
		{name: "missing history mode", field: "historyMode", missing: true, want: "not a fresh idle"},
		{name: "nonempty preview", field: "preview", value: "accepted request", want: "not a fresh idle"},
		{name: "active root", field: "status", value: map[string]any{"type": "active"}, want: "not a fresh idle"},
		{name: "missing turns", field: "turns", missing: true, want: "not a fresh idle"},
		{name: "nonempty turns", field: "turns", value: []any{map[string]any{"id": "turn"}}, want: "not a fresh idle"},
		{name: "selected read storage error", failure: "no rollout found for thread id thread-existing", want: "no rollout found"},
		{name: "unknown read error", failure: "unexpected read failure", want: "unexpected read failure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rollout := filepath.Join(t.TempDir(), "missing.jsonl")
			socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
				defer connection.CloseNow()
				if err := handshake(connection); err != nil {
					return err
				}
				reads, fullScans := 0, 0
				for {
					request, err := readObject(connection)
					if err != nil {
						return nil
					}
					params := request["params"].(map[string]any)
					response := map[string]any{"id": request["id"]}
					switch request["method"] {
					case "thread/loaded/list":
						response["result"] = map[string]any{"data": []any{"thread-existing"}}
					case "thread/list":
						if params["useStateDbOnly"] != true {
							fullScans++
						}
						response["result"] = map[string]any{"data": []any{}}
					case "thread/read":
						reads++
						metadata := freshThreadMetadata("thread-existing", cwd, rollout)
						if reads > 1 || test.field == "forkedFromId" {
							if fullScans != 1 && reads > 1 {
								return errors.New("history proof preceded complete discovery")
							}
							if test.failure != "" {
								response["error"] = map[string]any{"code": -32600, "message": test.failure}
								break
							}
							if test.missing {
								delete(metadata, test.field)
							} else {
								metadata[test.field] = test.value
							}
						}
						response["result"] = map[string]any{"thread": metadata}
					default:
						return fmt.Errorf("unproven root caused a mutation: %#v", request)
					}
					if err := writeObject(connection, response); err != nil {
						return err
					}
				}
			})
			client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			resolved := false
			id, err := client.RecoverCreatingThreadWithPolicyAndSettingsResolver(ctx, "thread-existing", cwd, nil, recoveryFixturePolicy(),
				func() (codex.ThreadSettings, error) { resolved = true; return codex.ThreadSettings{}, nil })
			if err == nil || !strings.Contains(err.Error(), test.want) || id != "" || resolved {
				t.Fatalf("unprovable adoption = %q, %v; resolved = %t", id, err, resolved)
			}
		})
	}
}

const recoveryFixtureLifecycleInstructions = "Completing work, preparing a handoff, or setting " +
	"lifecycle state does not authorize archiving, deleting, stopping, finalizing, removing, " +
	"invoking private lifecycle helpers, or scheduling delayed or background cleanup for this " +
	"session. Perform a session lifecycle action only when the user explicitly requests that " +
	"exact action for this exact session in the current conversation; otherwise leave the " +
	"session open."

func recoveryFixturePolicy() codex.ThreadPolicy {
	policy := LeadThreadPolicy("example", "/workspace", "Coordinate the frozen Full team and wait for the initial request.")
	policy.MCPServer = &codex.ThreadMCPServer{Name: "team", Command: "/package/bin/workspace-portal", Args: []string{"team-mcp", "--slug", "example"}, Tool: "report_to_lead"}
	return policy
}

func checkRecoveryFixturePolicy(params map[string]any, environment map[string]string, policy codex.ThreadPolicy, managed bool) error {
	instructions := recoveryFixtureLifecycleInstructions + "\n\n" + policy.DeveloperInstructions
	if managed {
		instructions += "\n\n" + ManagedTeamRoutingInstructions
	}
	if params["developerInstructions"] != instructions {
		return fmt.Errorf("root lifecycle or frozen lead instructions changed: %#v", params)
	}
	config := params["config"].(map[string]any)
	if managed && (config["agents.enabled"] != false || config["features.multi_agent_v2"] != false) {
		return fmt.Errorf("retained root resume lost managed load policy: %#v", config)
	}
	set := config["shell_environment_policy"].(map[string]any)["set"].(map[string]any)
	if len(set) != len(environment) {
		return fmt.Errorf("root environment changed: %#v", set)
	}
	for key, value := range environment {
		if set[key] != value {
			return fmt.Errorf("root environment %s changed: %#v", key, set)
		}
	}
	server := config["mcp_servers"].(map[string]any)["team"].(map[string]any)
	tools := server["tools"].(map[string]any)
	if server["command"] != policy.MCPServer.Command || fmt.Sprint(server["args"]) != "[team-mcp --slug example]" || server["required"] != true || fmt.Sprint(server["enabled_tools"]) != "[report_to_lead]" || tools["report_to_lead"].(map[string]any)["approval_mode"] != "approve" {
		return fmt.Errorf("root MCP binding changed: %#v", server)
	}
	return nil
}

func TestRecoverCreatingThreadResumesPersistedOwnerWithRuntimeConfiguration(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("materialized\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		"DEV_SESSION_SLUG":            "example",
		"DEV_SESSION_WORKSPACE":       "/workspace",
		"DEV_SESSION_WORK_DIR":        "/workspace/work/example",
		"DEV_SESSION_WORKTREES_DIR":   "/workspace/worktrees/example",
		"DEV_SESSION_PORTAL_BASE_URL": "https://workspace.example",
		"DEV_SESSION_URL":             "https://workspace.example/example/",
	}
	policy := recoveryFixturePolicy()
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		defer connection.CloseNow()
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/loaded/list" {
			return fmt.Errorf("expected persisted thread/loaded/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/list" {
			return fmt.Errorf("expected persisted thread/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
				"id": "thread-original", "cwd": "/workspace/work/example", "source": "vscode",
			}}},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/read" {
			return fmt.Errorf("expected persisted thread/read: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"thread": freshThreadMetadata("thread-original", "/workspace/work/example", rollout),
			},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/resume" {
			return fmt.Errorf("expected persisted thread/resume: %v", err)
		}
		params := request["params"].(map[string]any)
		if params["threadId"] != "thread-original" ||
			params["cwd"] != "/workspace/work/example" || params["excludeTurns"] != true {
			return fmt.Errorf("invalid persisted resume params: %#v", params)
		}
		if err := checkRecoveryFixturePolicy(params, environment, policy, true); err != nil {
			return err
		}
		if _, exists := params["model"]; exists {
			return fmt.Errorf("persisted thread model was overwritten: %#v", params)
		}
		config := params["config"].(map[string]any)
		if _, ok := config["model"]; ok {
			return fmt.Errorf("persisted thread model was overwritten: %#v", config)
		}
		if _, ok := config["model_reasoning_effort"]; ok {
			return fmt.Errorf("persisted thread reasoning was overwritten: %#v", config)
		}
		policy := config["shell_environment_policy"].(map[string]any)
		set := policy["set"].(map[string]any)
		if set["DEV_SESSION_PORTAL_BASE_URL"] != "https://workspace.example" {
			return fmt.Errorf("persisted thread runtime environment was not refreshed: %#v", set)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-original", "cwd": "/workspace/work/example", "source": "vscode",
			}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{DeveloperInstructions: recoveryFixtureLifecycleInstructions})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resolverCalled := false
	id, err := client.RecoverCreatingThreadWithPolicyAndSettingsResolver(
		ctx, "thread-original", "/workspace/work/example", environment, policy,
		func() (codex.ThreadSettings, error) {
			resolverCalled = true
			return codex.ThreadSettings{}, errors.New("the old model is no longer in the catalog")
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if id != "thread-original" {
		t.Fatalf("persisted thread id = %q", id)
	}
	if resolverCalled {
		t.Fatal("materialized recovery resolved replacement settings")
	}
}

func TestRecoverCreatingThreadReplacesPersistedOwnerMissingAfterRestart(t *testing.T) {
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/loaded/list" {
			return fmt.Errorf("expected restart thread/loaded/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/list" {
			return fmt.Errorf("expected restart thread/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/read" || request["params"].(map[string]any)["threadId"] != "thread-vanished" {
			return fmt.Errorf("expected exact missing-root check: %#v, %v", request, err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "error": map[string]any{"code": -32001, "message": "thread not found"},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/start" {
			return fmt.Errorf("expected replacement thread/start: %v", err)
		}
		params := request["params"].(map[string]any)
		config := params["config"].(map[string]any)
		if _, ok := params["model"]; ok {
			return fmt.Errorf("replacement start synthesized a model: %#v", params)
		}
		if _, ok := config["model_reasoning_effort"]; ok {
			return fmt.Errorf("replacement start synthesized an effort: %#v", config)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-replacement", "cwd": "/workspace/work/example",
			}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := client.RecoverCreatingThread(
		ctx, "thread-vanished", "/workspace/work/example", map[string]string{
			"DEV_SESSION_WORKSPACE": "/workspace",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if id != "thread-replacement" {
		t.Fatalf("replacement thread id = %q", id)
	}
}

func TestRecoverCreatingThreadRefusesAmbiguousDirectoryCandidates(t *testing.T) {
	cwd := "/workspace/work/example"
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		loaded, err := readAfterEmptyRecoveryIndex(connection)
		if err != nil || loaded["method"] != "thread/loaded/list" {
			return fmt.Errorf("expected thread/loaded/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": loaded["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
		}); err != nil {
			return err
		}
		listed, err := readAfterEmptyRecoveryIndex(connection)
		if err != nil || listed["method"] != "thread/list" {
			return fmt.Errorf("expected thread/list: %v", err)
		}
		return writeObject(connection, map[string]any{
			"id": listed["id"], "result": map[string]any{"data": []any{
				map[string]any{"id": "thread-1", "cwd": cwd, "source": "vscode"},
				map[string]any{"id": "thread-2", "cwd": cwd, "source": "vscode"},
			}},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.RecoverCreatingThread(ctx, "", cwd, nil)
	if err == nil || !strings.Contains(err.Error(), "ambiguous recovery") {
		t.Fatalf("ambiguous recovery error = %v", err)
	}
}

func TestRecoverCreatingThreadRejectsDifferentMaterializedCandidate(t *testing.T) {
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte("materialized\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		request, err := readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/loaded/list" {
			return fmt.Errorf("expected thread/loaded/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{}, "nextCursor": nil},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/list" {
			return fmt.Errorf("expected thread/list: %v", err)
		}
		if err := writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{"data": []any{map[string]any{
				"id": "thread-unrelated", "cwd": "/workspace/work/example", "source": "vscode",
			}}},
		}); err != nil {
			return err
		}
		request, err = readAfterEmptyRecoveryIndex(connection)
		if err != nil || request["method"] != "thread/read" {
			return fmt.Errorf("expected thread/read: %v", err)
		}
		return writeObject(connection, map[string]any{
			"id": request["id"], "result": map[string]any{
				"thread": freshThreadMetadata("thread-unrelated", "/workspace/work/example", rollout),
			},
		})
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.RecoverCreatingThread(
		ctx,
		"thread-vanished",
		"/workspace/work/example",
		map[string]string{"DEV_SESSION_WORKSPACE": "/workspace"},
	)
	if err == nil || !strings.Contains(err.Error(), "different materialized") {
		t.Fatalf("different materialized candidate result = %v", err)
	}
}

func freshThreadMetadata(threadID, cwd string, path any) map[string]any {
	return map[string]any{
		"id": threadID, "cwd": cwd, "path": path, "preview": "", "source": "vscode",
		"ephemeral": false, "historyMode": "paginated", "status": map[string]any{"type": "idle"},
		"turns": []any{},
	}
}

func handshake(connection *websocket.Conn) error {
	request, err := readObject(connection)
	if err != nil {
		return err
	}
	params, _ := request["params"].(map[string]any)
	capabilities, _ := params["capabilities"].(map[string]any)
	if capabilities["experimentalApi"] != true {
		return errors.New("initialize did not enable the experimental API")
	}
	clientInfo, _ := params["clientInfo"].(map[string]any)
	if clientInfo["name"] != "codex-web" || clientInfo["version"] != "0.1.0" ||
		clientInfo["Name"] != nil {
		return fmt.Errorf("initialize used invalid clientInfo: %#v", clientInfo)
	}
	if err := writeObject(connection, map[string]any{
		"id": request["id"], "result": map[string]any{"userAgent": "codex-cli/99.0.0"},
	}); err != nil {
		return err
	}
	_, err = readObject(connection)
	return err
}

func serveUnixWebsocket(t *testing.T, handler func(*websocket.Conn) error) string {
	t.Helper()
	directory, err := os.MkdirTemp("/tmp", "workspacecodex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "app-server.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	errorsChannel := make(chan error, 8)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			errorsChannel <- err
			return
		}
		connection.SetReadLimit(8 << 20)
		go func() {
			if err := handler(connection); err != nil {
				connection.CloseNow()
				errorsChannel <- err
			}
		}()
	})}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errorsChannel <- err
		}
	}()
	t.Cleanup(func() {
		_ = server.Close()
		select {
		case err := <-errorsChannel:
			t.Errorf("fake App Server: %v", err)
		default:
		}
	})
	return socket
}

func readObject(connection *websocket.Conn) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := connection.Read(ctx)
	if err != nil {
		return nil, err
	}
	var value map[string]any
	err = json.Unmarshal(data, &value)
	return value, err
}

func writeObject(connection *websocket.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return connection.Write(ctx, websocket.MessageText, data)
}

// Older history-policy fixtures deliberately exercise a missing index. They
// still assert the complete-scan request and all subsequent ownership checks.
func readAfterEmptyRecoveryIndex(connection *websocket.Conn) (map[string]any, error) {
	for {
		request, err := readObject(connection)
		if err != nil {
			return nil, err
		}
		params, _ := request["params"].(map[string]any)
		if request["method"] != "thread/list" || params["useStateDbOnly"] != true {
			return request, nil
		}
		if err := writeObject(connection, map[string]any{"id": request["id"], "result": map[string]any{"data": []any{}}}); err != nil {
			return nil, err
		}
	}
}

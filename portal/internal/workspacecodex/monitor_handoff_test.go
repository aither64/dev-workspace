package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/coder/websocket"
)

func TestConfiguredMonitorHandoffUsesExactNativeUtility(t *testing.T) {
	t.Run("schema3", func(t *testing.T) { testConfiguredMonitorHandoff(t, 3, "openai") })
	t.Run("schema4_effective_lead_override", func(t *testing.T) { testConfiguredMonitorHandoff(t, 4, "pool") })
}

func testConfiguredMonitorHandoff(t *testing.T, schema int, provider string) {
	t.Helper()
	const slug, root, lead, utility = "monitor-fixture", "origin-root", "current-root", "native-utility"
	const project = "22222222-2222-2222-2222-222222222222"
	const operation = "11111111111111111111111111111111"
	const input, id, marker = "fixture monitor assignment", "launch-message", "exact fixture bootstrap"
	workspace, stateRoot := t.TempDir(), t.TempDir()
	cwd := filepath.Join(workspace, "work", slug)
	rollout := filepath.Join(stateRoot, "sessions", "rollout.jsonl")
	archived := filepath.Join(stateRoot, "archived_sessions", "rollout.jsonl")
	for _, path := range []string{rollout, archived} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"`+utility+`"}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"`+marker+`"}]}}
`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var starts, settingsUpdates, resumes, turns atomic.Int32
	var retired, predecessorProvider atomic.Bool
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		metadata := map[string]any{"id": utility, "cwd": cwd, "modelProvider": provider, "projectId": project,
			"source": "vscode", "ephemeral": false, "path": rollout, "status": map[string]any{"type": "idle"}, "historyMode": "paginated"}
		for {
			request, err := readObject(conn)
			if err != nil {
				return nil
			}
			params, _ := request["params"].(map[string]any)
			t.Logf("native RPC %s", request["method"])
			metadata["path"] = rollout
			metadata["modelProvider"] = provider
			if predecessorProvider.Load() {
				metadata["modelProvider"] = "previous-default"
			}
			if retired.Load() {
				metadata["path"] = archived
			}
			result := map[string]any{}
			switch request["method"] {
			case "project/read":
				result["project"] = map[string]any{"id": project, "name": "monitor " + operation}
			case "thread/start":
				if params["cwd"] != cwd || params["projectId"] != project || params["modelProvider"] != provider || params["model"] != "watcher" {
					return errors.New("wrong native utility creation settings")
				}
				starts.Add(1)
				result["thread"], result["modelProvider"] = metadata, provider
			case "thread/read", "thread/resume":
				if params["threadId"] != utility {
					return fmt.Errorf("unexpected native target %v", params["threadId"])
				}
				if request["method"] == "thread/resume" {
					if params["modelProvider"] != provider {
						return errors.New("utility resume changed provider")
					}
					resumes.Add(1)
					result["modelProvider"] = provider
				}
				result["thread"] = metadata
			case "thread/settings/update":
				if params["threadId"] != utility || params["approvalPolicy"] != "never" {
					return fmt.Errorf("wrong warm settings target or policy")
				}
				settingsUpdates.Add(1)
			case "thread/turns/list", "thread/queue/list":
				result["data"] = []any{}
			case "turn/start":
				if params["threadId"] != utility || params["clientUserMessageId"] != id {
					return fmt.Errorf("wrong assignment target or key")
				}
				turns.Add(1)
				result["turn"] = map[string]any{"id": "utility-turn"}
			default:
				return fmt.Errorf("unexpected configured monitor RPC %v", request["method"])
			}
			if err := writeObject(conn, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	catalog := filepath.Join(stateRoot, "catalog.json")
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	t.Setenv("DEV_WORKSPACE_NAME", "registered")
	incarnation := strings.Repeat("a", 64)
	state := codexproviders.State{Schema: schema, Workspace: "registered", Root: workspace, Socket: socket, Active: "openai", BindingRevision: 2,
		Bindings: map[string]codexproviders.SessionBinding{slug: {RootThreadID: root, Incarnation: incarnation, Revision: 2,
			Conversations: map[string]codexproviders.ConversationBinding{root: {Member: "lead", ThreadID: lead, Provider: provider,
				OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}}}}}
	manifestSchema := 6
	if schema == 4 {
		key := codexproviders.BindingKey{Workspace: workspace, Slug: slug, Incarnation: incarnation, RootThreadID: root, Member: "lead", OriginalThreadID: root}
		state.Workers = map[string]codexproviders.WorkerSelection{codexproviders.WorkerSelectionID(key): {Key: key, Provider: provider}}
		manifestSchema = 7
	}
	authority := session.RuntimeAuthority{Schema: schema, State: "ready", Slug: slug, Workspace: workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1",
		TmuxIdentity: incarnation, CodexThreadID: root, CodexActiveThreadID: lead, CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
	statePath, err := codexproviders.StatePath(stateRoot, "registered")
	if err != nil {
		t.Fatal(err)
	}
	stateBytes, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	authorityBytes, err := json.Marshal(authority)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{
		catalog:                          []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"pool","label":"Pool","kind":"codex-lb","baseURL":"https://pool.test/v1","tokenFile":"/unused-token"}]}`),
		filepath.Join(cwd, "portal.yml"): []byte(fmt.Sprintf("schema: %d\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: %d\n  binding_origin_schema: 1\n", manifestSchema, slug, root, socket, schema)),
		filepath.Join(cwd, "plan.md"):    []byte("Monitor handoff fixture\n"),
		filepath.Join(cwd, "state.md"):   []byte("---\nlifecycle: active\n---\n"),
		statePath:                        stateBytes,
		filepath.Join(filepath.Dir(socket), "authority", slug+".json"): authorityBytes,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	client := NewWithOptions(socket, workspace, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(stateRoot, "submissions.sqlite")})
	defer client.Close()
	client.RecoveryRoot, client.CodexHome = stateRoot, stateRoot
	if state, err := client.providerState(); err != nil || state == nil || state.Schema != schema {
		t.Fatalf("fixture provider state is not configured: %v", err)
	}
	if lineage, err := client.bindingReceiptTargets(utility); lineage != nil || err != nil {
		t.Fatalf("fixture utility cannot appear in the binding projection: %v", err)
	}
	if err := client.maintenanceAdmission(); err != nil {
		t.Fatal(err)
	}
	client.RetryPolicyResolver = func(context.Context, string) (codex.ThreadPolicy, error) {
		return codex.ThreadPolicy{}, errors.New("fixture utility has no retained team conversation")
	}
	ctx := context.Background()
	options := codex.TurnOptions{Model: "watcher", ReasoningEffort: "low", ThreadPolicy: codex.ThreadPolicy{ApprovalPolicy: "never", Sandbox: "danger-full-access"}}
	epoch, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	store := session.RecoveryStore{Root: stateRoot, Workspace: workspace}
	if err := store.Set(ctx, slug, root, socket, true, false); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, slug, func(r *session.Recovery) error {
		r.ActiveThreads = []string{lead, utility}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	observed, err := session.ObservationIdentity(workspace, slug, cwd, root)
	if err != nil {
		t.Fatal(err)
	}
	proof := MonitorUtility{Workspace: workspace, Slug: slug, Root: root, Lead: lead, Incarnation: observed,
		Socket: socket, SocketEpoch: epoch, Provider: provider, RuntimeSchema: schema, OperationID: operation, ProjectID: project}
	environment := map[string]string{"DEV_SESSION_SLUG": slug, "DEV_SESSION_WORKSPACE": workspace, "DEV_SESSION_WORK_DIR": cwd}
	settings := codex.ThreadSettings{Model: options.Model, ReasoningEffort: options.ReasoningEffort, ModelProvider: provider, ProjectID: project, Policy: options.ThreadPolicy}
	thread, err := client.StartMonitorUtility(ctx, proof, environment, settings)
	if err != nil || thread != utility || starts.Load() != 1 {
		t.Fatalf("operation creation did not inherit the effective lead provider: %v", err)
	}
	proof.ThreadID, proof.BootstrapMarker, proof.ActivatedEpoch = utility, marker, epoch
	var unwritten *codex.MessageNotSentError
	for _, mutate := range []func(*MonitorUtility){
		func(u *MonitorUtility) { u.ActivatedEpoch = "stale" },
		func(u *MonitorUtility) { u.Lead = root },
		func(u *MonitorUtility) { u.BootstrapMarker = "other marker" },
	} {
		stale := proof
		mutate(&stale)
		_, err := client.SendMonitorUtility(ctx, stale, input, id, options)
		if !errors.As(err, &unwritten) || settingsUpdates.Load() != 0 || resumes.Load() != 0 || turns.Load() != 0 {
			t.Fatalf("stale proof crossed a native write: %v", err)
		}
	}
	retired.Store(true)
	_, err = client.SendMonitorUtility(ctx, proof, input, id, options)
	if !errors.As(err, &unwritten) || !strings.Contains(err.Error(), "no active rollout") || settingsUpdates.Load() != 0 {
		t.Fatalf("retired utility crossed native admission: %v", err)
	}
	retired.Store(false)
	predecessorProvider.Store(true)
	_, err = client.SendMonitorUtility(ctx, proof, input, id, options)
	if !errors.As(err, &unwritten) || settingsUpdates.Load() != 0 || resumes.Load() != 0 || turns.Load() != 0 {
		t.Fatalf("predecessor provider gained execution authority: %v", err)
	}
	predecessorProvider.Store(false)
	stale := &monitorUtilityPurpose{utility: proof, method: "thread/resume", revision: 1}
	request := codex.LifecycleRequest{Method: "thread/resume", ThreadID: utility}
	if _, err := client.monitorUtilitySettings(ctx, request, stale); err == nil || !strings.Contains(err.Error(), "binding revision changed") {
		t.Fatalf("stale callback revision was accepted: %v", err)
	}
	wrong := &monitorUtilityPurpose{utility: proof, method: "thread/resume", revision: 2}
	request.Method = "thread/fork"
	if _, err := client.monitorUtilitySettings(ctx, request, wrong); err == nil {
		t.Fatal("monitor permission leaked to a fork")
	}
	receipt, err := client.SendMonitorUtility(ctx, proof, input, id, options)
	if err != nil || receipt.TurnID != "utility-turn" || receipt.ClientUserMessageID != id || settingsUpdates.Load() != 1 || resumes.Load() != 1 || turns.Load() != 1 {
		t.Fatalf("configured utility assignment not accepted: %v, receipt %+v, settings/resume/turn %d/%d/%d", err, receipt, settingsUpdates.Load(), resumes.Load(), turns.Load())
	}
	_, err = client.Client.SendWithOptions(ctx, utility, input, "ordinary-send", "ordinary", options)
	if !errors.As(err, &unwritten) || !strings.Contains(err.Error(), "no retained team conversation") || resumes.Load() != 1 || turns.Load() != 1 {
		t.Fatalf("operation purpose leaked to ordinary send: %v", err)
	}
}

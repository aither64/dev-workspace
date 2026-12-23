package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/coder/websocket"
)

// This fixture drives the production wrappers and exact rollout/history reader.
// It models native warm-object retention, not a native compatibility test.
type retrySettingsWire struct {
	noticeFlags  []string
	noticeGoal   *codex.Goal
	noticeSteers int
	loseNotice   bool
	cancelNotice context.CancelFunc
	noticePages  int

	mu                                                                     sync.Mutex
	t                                                                      *testing.T
	client                                                                 *Client
	scope                                                                  turnretry.Scope
	cwd, rollout                                                           string
	thread, turn, status, loaded, provider                                 string
	model, effort, mode                                                    string
	policy                                                                 codex.ThreadPolicy
	bound                                                                  bool
	queue                                                                  []codex.QueueEntry
	items                                                                  []any
	resumes, settings, policyUpdates                                       int
	starts                                                                 int
	failureCode                                                            string
	failureMessage                                                         string
	explicitInput                                                          string
	pendingQuestion                                                        bool
	boundary                                                               bool
	change                                                                 string
	recordDirectory                                                        string
	retryPageLimit, retryPageCalls                                         int
	retryNextCursor                                                        string
	historicalThread, historicalRollout, historicalModel, historicalEffort string
	goalActive                                                             bool
	loadedSession                                                          string
}

func newRetrySettingsWire(t *testing.T, member bool, initialMode string) *retrySettingsWire {
	return newRetrySettingsWireWithServer(t, member, initialMode, nil)
}

func newRetrySettingsWireWithServer(t *testing.T, member bool, initialMode string, serve func(*retrySettingsWire, *websocket.Conn) error, observers ...func(codex.DeliveryEvent)) *retrySettingsWire {
	t.Helper()
	return newManagedSettingsWire(t, member, initialMode, serve, false, observers...)
}

func newManagedSettingsWire(t *testing.T, member bool, initialMode string, serve func(*retrySettingsWire, *websocket.Conn) error, daybreak bool, observers ...func(codex.DeliveryEvent)) *retrySettingsWire {
	t.Helper()
	workspace := t.TempDir()
	w := &retrySettingsWire{t: t, thread: "root", turn: "manual", status: "inProgress", loaded: "active", provider: "fixture", model: "old-model", effort: "low", mode: initialMode, failureCode: "serverOverloaded", failureMessage: "synthetic terminal error", loadedSession: "fixture-load"}
	if member {
		w.thread = "member"
	}
	w.cwd = filepath.Join(workspace, "work", "example")
	if err := os.MkdirAll(w.cwd, 0700); err != nil {
		t.Fatal(err)
	}
	w.rollout = filepath.Join(t.TempDir(), "rollout.jsonl")
	w.writeRollout(w.turn)
	handler := w.serve
	if serve != nil {
		handler = func(conn *websocket.Conn) error { return serve(w, conn) }
	}
	socket := serveUnixWebsocket(t, handler)
	for name, body := range map[string]string{
		"state.md": "---\nlifecycle: active\n---\n", "plan.md": "# synthetic managed settings\n",
		"portal.yml": "schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: root\n  socket_path: " + socket + "\n  client_version: 0.163.0\n",
	} {
		if err := os.WriteFile(filepath.Join(w.cwd, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	options := codex.ClientOptions{ManageDaybreak: daybreak, DeveloperInstructions: "common lifecycle", PreserveThreadInstructionsOnResume: true, SubmissionLedgerPath: filepath.Join(t.TempDir(), "native.json")}
	if len(observers) > 0 {
		options.DeliveryObserver = observers[0]
	}
	w.client = NewWithOptions(socket, workspace, options)
	t.Cleanup(func() { w.client.Close() })
	w.client.RecoveryRoot = t.TempDir()
	w.policy = codex.ThreadPolicy{DeveloperInstructions: "retained root", Sandbox: "danger-full-access", ApprovalPolicy: "never", MCPServer: &codex.ThreadMCPServer{Name: "team", Command: "/package/bin/workspace-portal", Args: []string{"team-mcp", "--slug", "example"}, Tool: "report_to_lead"}}
	if member {
		w.policy.DeveloperInstructions = "retained implementer"
	}
	w.client.RetryPolicyResolver = func(context.Context, string) (codex.ThreadPolicy, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		policy := w.policy
		if w.boundary {
			switch w.change {
			case "policy":
				policy.DeveloperInstructions = "changed role"
			case "mcp":
				server := *policy.MCPServer
				server.Command = "/other/package/bin/workspace-portal"
				policy.MCPServer = &server
			case "access":
				policy.Sandbox = "workspace-write"
			case "common":
				w.client.retryCommonInstructions = "changed lifecycle"
			case "authority-error":
				return policy, errors.New("synthetic authority failure")
			}
		}
		return policy, nil
	}
	w.scope = turnretry.Scope{Workspace: workspace, Slug: "example", Root: "root", Thread: w.thread, Socket: socket}
	recovery := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: workspace}
	if err := recovery.Set(context.Background(), "example", "root", socket, true, true); err != nil {
		t.Fatal(err)
	}
	if member {
		if err := recovery.Update(context.Background(), "example", func(r *session.Recovery) error { r.ActiveThreads = append(r.ActiveThreads, "member"); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	// Establish prior proof through the real explicit managed owner, including
	// the native MCP/instruction/access request, rather than seeding a digest.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.client.ActivateThread(ctx, w.thread, w.policy); err != nil {
		t.Fatal(err)
	}
	tx, err := w.client.RetryStore().Lock(ctx, w.scope)
	if err != nil {
		t.Fatal(err)
	}
	tx.State.Enroll(turnretry.Observation{})
	id, _ := turnretry.NewID()
	tx.State.Cyber = append(tx.State.Cyber, turnretry.Charge{ID: id, AtMS: time.Now().UnixMilli(), Accepted: true})
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	paths, err := filepath.Glob(filepath.Join(w.client.RecoveryRoot, "turn-retries", "*", "example", "*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	w.recordDirectory = filepath.Dir(paths[0])
	t.Cleanup(func() { _ = os.Chmod(w.recordDirectory, 0700) })
	return w
}

func (w *retrySettingsWire) writeRollout(turn string) {
	w.t.Helper()
	records := []any{
		map[string]any{"type": "session_meta", "payload": map[string]any{"id": w.thread, "cwd": w.cwd}},
		map[string]any{"type": "turn_context", "payload": map[string]any{"turn_id": turn, "cwd": w.cwd, "model": w.model, "effort": w.effort, "collaboration_mode": map[string]any{"mode": w.mode}, "approval_policy": "never", "sandbox_policy": map[string]any{"type": "danger-full-access"}, "approvals_reviewer": "user", "permission_profile": map[string]any{"type": "disabled"}}},
	}
	var data []byte
	for _, record := range records {
		line, _ := json.Marshal(record)
		data = append(data, append(line, '\n')...)
	}
	if err := os.WriteFile(w.rollout, data, 0600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *retrySettingsWire) serve(conn *websocket.Conn) error {
	defer conn.CloseNow()
	if err := handshake(conn); err != nil {
		return err
	}
	for {
		req, err := readObject(conn)
		if err != nil {
			return nil
		}
		w.mu.Lock()
		result, failure, notify := w.reply(req)
		var question any
		if w.pendingQuestion && req["method"] == "thread/read" {
			w.pendingQuestion = false
			question = map[string]any{"id": "fixture-question", "method": "item/tool/requestUserInput", "params": map[string]any{"threadId": w.thread, "turnId": w.turn, "itemId": "question-item", "questions": []any{map[string]any{"id": "q", "header": "Fixture", "question": "Synthetic pending question", "options": nil}}}}
		}
		lost := req["method"] == "turn/steer" && w.loseNotice
		w.mu.Unlock()
		if lost {
			return nil
		}
		if question != nil {
			if err := writeObject(conn, question); err != nil {
				return nil
			}
		}
		reply := map[string]any{"id": req["id"], "result": result}
		if failure != "" {
			delete(reply, "result")
			reply["error"] = map[string]any{"code": -32000, "message": failure}
		}
		if err := writeObject(conn, reply); err != nil {
			return nil
		}
		if notify != nil {
			if err := writeObject(conn, notify); err != nil {
				return nil
			}
		}
	}
}

func (w *retrySettingsWire) reply(req map[string]any) (any, string, any) {
	p, _ := req["params"].(map[string]any)
	switch req["method"] {
	case "thread/read":
		if w.historicalThread != "" && p["threadId"] == w.historicalThread {
			return map[string]any{"thread": map[string]any{"id": w.historicalThread, "cwd": w.cwd, "source": "vscode", "path": w.historicalRollout, "modelProvider": "fixture", "model": w.historicalModel, "reasoningEffort": w.historicalEffort, "status": map[string]any{"type": "notLoaded"}}}, "", nil
		}
		if w.boundary && w.change == "postcheck-error" {
			return nil, "synthetic postcheck failure", nil
		}
		return map[string]any{"thread": map[string]any{"id": w.thread, "sessionId": w.loadedSession, "cwd": w.cwd, "source": "vscode", "path": w.rollout, "modelProvider": w.provider, "model": w.model, "reasoningEffort": w.effort, "status": map[string]any{"type": w.loaded, "activeFlags": w.noticeFlags}}}, "", nil
	case "thread/start":
		return map[string]any{"thread": map[string]any{"id": w.thread, "sessionId": "fixture-load", "cwd": w.cwd},
			"approvalPolicy": "never", "sandbox": map[string]any{"type": "dangerFullAccess"}}, "", nil
	case "thread/turns/list":
		return map[string]any{"data": []any{map[string]any{"id": w.turn, "status": w.status, "error": map[string]any{"codexErrorInfo": w.failureCode, "message": w.failureMessage, "additionalDetails": nil, "misalignment": nil}}}}, "", nil
	case "thread/resume":
		w.resumes++
		if !w.bound {
			config, _ := p["config"].(map[string]any)
			servers, _ := config["mcp_servers"].(map[string]any)
			server, _ := servers["team"].(map[string]any)
			tools, _ := server["tools"].(map[string]any)
			tool, _ := tools["report_to_lead"].(map[string]any)
			if p["developerInstructions"] != "common lifecycle\n\n"+w.policy.DeveloperInstructions || p["approvalPolicy"] != "never" || p["sandbox"] != "danger-full-access" || server["command"] != w.policy.MCPServer.Command || fmt.Sprint(server["args"]) != "[team-mcp --slug example]" || fmt.Sprint(server["enabled_tools"]) != "[report_to_lead]" || server["required"] != true || tool["approval_mode"] != "approve" {
				w.t.Errorf("explicit owner lost inherited policy/MCP: %#v", p)
			}
			w.bound = true
		} else {
			for _, key := range []string{"config", "developerInstructions", "sandbox", "approvalPolicy", "model", "effort", "collaborationMode"} {
				if _, present := p[key]; present {
					w.t.Errorf("implicit warm settings resume changed %s: %#v", key, p)
				}
			}
		}
		return map[string]any{"thread": map[string]any{"id": w.thread}}, "", nil
	case "model/list":
		return map[string]any{"data": []any{
			map[string]any{"model": w.model},
			map[string]any{"model": "next-model", "availableAccessPrograms": map[string]any{"cyber": []string{"daybreakBlue"}}},
		}}, "", nil
	case "thread/metadata/update":
		w.settings++
		return nil, "metadata write outcome unknown", nil
	case "thread/settings/update":
		// The explicit owner and queue permission preparation also use this RPC.
		if p["model"] == nil && p["effort"] == nil && p["collaborationMode"] == nil {
			w.policyUpdates++
			return map[string]any{}, "", nil
		}
		w.settings++
		saved, err := w.client.RetryStore().Load(w.scope)
		if err != nil || saved.Epoch != 2 || saved.Binding != nil || saved.Handled != "manual" {
			w.t.Errorf("settings preceded durable invalidation: %+v %v", saved, err)
		}
		w.boundary = true
		if w.change == "rpc-failed" {
			return nil, "synthetic settings failure", nil
		}
		if model, ok := p["model"].(string); ok {
			w.model = model
		}
		if effort, ok := p["effort"].(string); ok {
			w.effort = effort
		}
		if mode, ok := p["collaborationMode"].(map[string]any); ok {
			w.mode = mode["mode"].(string)
		}
		switch w.change {
		case "completed":
			w.status, w.loaded = "completed", "idle"
		case "turnover":
			w.turn = "pre-settings-queue"
		case "idle":
			w.loaded = "idle"
		case "cold":
			w.loaded = "notLoaded"
		case "provider":
			w.provider = "changed-provider"
		case "socket":
			if err := os.Chmod(w.scope.Socket, 0600); err != nil {
				w.t.Error(err)
			}
		case "save-failed":
			if err := os.Chmod(w.recordDirectory, 0500); err != nil {
				w.t.Error(err)
			}
		}
		if w.change == "rpc-unknown" {
			return map[string]any{}, "", nil
		}
		notify := map[string]any{"method": "thread/settings/updated", "params": map[string]any{"threadId": w.thread, "threadSettings": map[string]any{"model": w.model, "effort": w.effort, "collaborationMode": map[string]any{"mode": w.mode}}}}
		return map[string]any{}, "", notify
	case "thread/queue/add":
		entry := codex.QueueEntry{ID: fmt.Sprint("queue-", len(w.queue)), ClientUserMessageID: p["clientUserMessageId"].(string), Text: p["input"].([]any)[0].(map[string]any)["text"].(string)}
		w.queue = append(w.queue, entry)
		return map[string]any{"queuedSubmission": map[string]any{"id": entry.ID, "clientUserMessageId": entry.ClientUserMessageID, "input": p["input"]}}, "", nil
	case "thread/items/list":
		if w.cancelNotice != nil && w.noticeSteers > 0 {
			w.noticePages++
			if w.noticePages == 11 {
				w.cancelNotice()
			}
			page := make([]any, 100)
			for i := range page {
				page[i] = map[string]any{"turnId": "old", "item": map[string]any{"id": fmt.Sprintf("old-%d-%d", w.noticePages, i), "type": "agentMessage"}}
			}
			return map[string]any{"data": page, "nextCursor": fmt.Sprint(w.noticePages)}, "", nil
		}
		if p["sortDirection"] == "asc" {
			w.retryPageCalls++
			items := []any{}
			for _, raw := range w.items {
				entry := raw.(map[string]any)
				if entry["turnId"] == p["turnId"] {
					items = append(items, raw)
				}
			}
			start := 0
			if cursor, _ := p["cursor"].(string); cursor != "" {
				var err error
				start, err = strconv.Atoi(strings.TrimPrefix(cursor, "retry-page:"))
				if err != nil || start < 0 || start > len(items) {
					return nil, "invalid fixture cursor", nil
				}
			}
			limit := int(p["limit"].(float64))
			if w.retryPageLimit > 0 {
				limit = min(limit, w.retryPageLimit)
			}
			end := min(start+limit, len(items))
			var next any
			if end < len(items) {
				next = fmt.Sprintf("retry-page:%d", end)
			}
			if w.retryNextCursor != "" {
				next = w.retryNextCursor
			}
			return map[string]any{"data": items[start:end], "nextCursor": next}, "", nil
		}
		return map[string]any{"data": w.items, "nextCursor": nil}, "", nil
	case "thread/queue/list":
		entries := []any{}
		for _, entry := range w.queue {
			if p["limit"] == float64(1) && len(entries) == 1 {
				break
			}
			entries = append(entries, map[string]any{"id": entry.ID, "clientUserMessageId": entry.ClientUserMessageID, "input": []any{map[string]any{"type": "text", "text": entry.Text}}})
		}
		return map[string]any{"data": entries, "nextCursor": nil}, "", nil
	case "turn/steer":
		w.noticeSteers++
		if p["expectedTurnId"] != w.turn || p["threadId"] != w.thread ||
			fmt.Sprint(p["input"]) != fmt.Sprint([]map[string]any{{"type": "text", "text": queueNoticeText}}) {
			w.t.Errorf("incorrect notice target or content: %v", p)
		}
		w.items = append(w.items, retrySettingsInput(w.turn, p["clientUserMessageId"].(string), queueNoticeText)...)
		return map[string]any{"turnId": w.turn}, "", nil
	case "thread/goal/get":
		if w.noticeGoal != nil {
			return map[string]any{"goal": w.noticeGoal}, "", nil
		}
		if w.goalActive {
			return map[string]any{"goal": map[string]any{"threadId": w.thread, "status": "active"}}, "", nil
		}
		return map[string]any{"goal": nil}, "", nil
	case "turn/start":
		w.starts++
		text := p["input"].([]any)[0].(map[string]any)["text"].(string)
		if text != w.explicitInput && (p["model"] != w.model || p["effort"] != w.effort || text != turnretry.Continuation) {
			w.t.Error("automatic input changed proven settings or continuation", p)
		}
		w.turn, w.status, w.loaded = "automatic", "inProgress", "active"
		if text == w.explicitInput {
			w.turn = "recovered"
		}
		input := retrySettingsInput(w.turn, p["clientUserMessageId"].(string), text)
		input[0].(map[string]any)["item"].(map[string]any)["id"] = "native-" + p["clientUserMessageId"].(string)
		w.items = append(input, w.items...)
		return map[string]any{"turn": map[string]any{"id": w.turn}}, "", nil
	default:
		w.t.Errorf("unexpected native call: %v", req["method"])
		return nil, "unexpected synthetic call", nil
	}
}

func TestRetryWarmSettingsActiveQueueProductionProof(t *testing.T) {
	model, effort, plan, normal := "new-model", "xhigh", "plan", "default"
	for name, update := range map[string]codex.ThreadSettingsUpdate{"model": {Model: &model}, "effort": {ReasoningEffort: &effort}, "default-to-plan": {CollaborationMode: &plan}, "plan-to-default": {CollaborationMode: &normal}} {
		for _, member := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/member=%t", name, member), func(t *testing.T) {
				initial := "default"
				if name == "plan-to-default" {
					initial = "plan"
				}
				w := newRetrySettingsWire(t, member, initial)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				old, err := w.client.QueueWithPolicy(ctx, w.thread, "old task", "old-client", w.policy)
				if err != nil {
					t.Fatal(err)
				}
				before, err := w.client.RetryStore().Load(w.scope)
				if err != nil {
					t.Fatal(err)
				}
				result, err := w.client.UpdateThreadSettings(ctx, w.thread, update)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := w.client.RetryStore().Load(w.scope)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Binding == nil || saved.Epoch != 2 || saved.Binding.Epoch != 2 || saved.Binding.Digest == before.Binding.Digest || !reflect.DeepEqual(saved.Binding.Policy, before.Binding.Policy) || saved.Binding.CommonInstructions != before.Binding.CommonInstructions || !reflect.DeepEqual(saved.Snapshots, before.Snapshots) || !reflect.DeepEqual(saved.Cyber, before.Cyber) || !saved.Enabled || !saved.Enrolled || saved.Handled != "manual" {
					t.Fatalf("promotion changed old authority: %+v", saved)
				}
				fresh, err := w.client.QueueWithPolicy(ctx, w.thread, "new independent task", "new-client", w.policy)
				if err != nil {
					t.Fatal(err)
				}
				w.mu.Lock()
				if len(w.queue) != 2 || !reflect.DeepEqual(w.queue[0], old) || !reflect.DeepEqual(w.queue[1], fresh) || w.resumes != 2 || w.settings != 1 || !w.bound {
					t.Errorf("queue/FIFO or warm binding changed: %+v resumes=%d settings=%d", w.queue, w.resumes, w.settings)
				}
				policyUpdates := w.policyUpdates
				// A pre-settings queue failure stays manual even with a new binding.
				w.turn, w.status, w.loaded = "executed-old-queue", "failed", "idle"
				w.items = retrySettingsInput(w.turn, "old-client", old.Text)
				w.writeRollout(w.turn)
				w.mu.Unlock()
				controller := turnretry.Controller{Policy: turnretry.Decision{Revision: "test-policy", Capacity: true, Cybersecurity: true}, Store: w.client.RetryStore(), Backend: w.client.RetryBackend(), Clock: func() time.Time { return time.Unix(2000000000, 0) }}
				if err := controller.Step(ctx, w.scope); !errors.Is(err, turnretry.ErrMissingProof) {
					t.Fatal("old queue acquired new-epoch authority", err)
				}
				w.mu.Lock()
				// Receipt and exact native context must prove execution with the
				// requested settings, rather than relying on enqueue defaults.
				w.model, w.effort, w.mode = result.Model, result.ReasoningEffort, result.CollaborationMode
				w.turn, w.status, w.loaded = "executed-new-queue", "failed", "idle"
				w.items = retrySettingsInput(w.turn, "new-client", fresh.Text)
				w.writeRollout(w.turn)
				w.mu.Unlock()
				if err := controller.Step(ctx, w.scope); err != nil {
					t.Fatal(err)
				}
				saved, err = w.client.RetryStore().Load(w.scope)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Phase != "scheduled" || saved.Pending == nil || saved.Pending.Snapshot.Epoch != 2 || saved.Pending.Snapshot.Options.Model != result.Model || saved.Pending.Snapshot.Options.ReasoningEffort != result.ReasoningEffort || saved.Pending.Snapshot.Mode != result.CollaborationMode || !reflect.DeepEqual(saved.Pending.Snapshot.Options.ThreadPolicy, w.policy) {
					t.Fatalf("new active queue did not schedule with exact proof: %+v", saved)
				}
				if err := w.client.RetryBackend().Check(ctx, w.scope, saved.Pending.Snapshot); err != nil {
					t.Fatal(err)
				}
				w.mu.Lock()
				if w.resumes != 2 || w.settings != 1 || w.policyUpdates != policyUpdates || len(w.queue) != 2 {
					t.Error("retry proof/scheduling mutated native binding or queue")
				}
				w.mu.Unlock()
			})
		}
	}
}

func TestRetryWarmSettingsPromotionRequiresPositiveContinuity(t *testing.T) {
	for _, change := range []string{"completed", "turnover", "idle", "cold", "pre-cold", "pre-idle", "pre-provider", "pre-policy", "pre-common", "pre-socket", "provider", "socket", "policy", "mcp", "access", "common", "authority-error", "missing-prior", "rpc-failed", "rpc-unknown", "postcheck-error", "save-failed"} {
		t.Run(change, func(t *testing.T) {
			w := newRetrySettingsWire(t, true, "default")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if change == "missing-prior" {
				tx, err := w.client.RetryStore().Lock(ctx, w.scope)
				if err != nil {
					t.Fatal(err)
				}
				tx.State.Binding = nil
				if err := tx.Save(); err != nil {
					t.Fatal(err)
				}
				tx.Close()
			}
			w.mu.Lock()
			w.change = change
			if change == "pre-cold" {
				w.loaded = "notLoaded"
			}
			if change == "pre-idle" {
				w.loaded = "idle"
			}
			switch change {
			case "pre-provider":
				w.provider = "changed-provider"
			case "pre-policy":
				w.policy.DeveloperInstructions = "changed role"
			case "pre-common":
				w.client.retryCommonInstructions = "changed lifecycle"
			case "pre-socket":
				if err := os.Chmod(w.scope.Socket, 0600); err != nil {
					t.Fatal(err)
				}
			}
			w.mu.Unlock()
			callCtx := ctx
			if change == "rpc-unknown" {
				var stop context.CancelFunc
				callCtx, stop = context.WithTimeout(ctx, 150*time.Millisecond)
				defer stop()
			}
			model := "new-model"
			_, err := w.client.UpdateThreadSettings(callCtx, w.thread, codex.ThreadSettingsUpdate{Model: &model})
			if (change == "rpc-failed" || change == "rpc-unknown" || change == "save-failed") && err == nil {
				t.Fatal("failed/unknown effect or persistence reported success")
			}
			if err := os.Chmod(w.recordDirectory, 0700); err != nil {
				t.Fatal(err)
			}
			saved, err := w.client.RetryStore().Load(w.scope)
			if err != nil || saved.Epoch != 2 || saved.Binding != nil || saved.Handled != "manual" || !saved.Enabled || !saved.Enrolled || len(saved.Cyber) != 1 {
				t.Fatalf("unproved continuity restored authority: %+v %v", saved, err)
			}
		})
	}
}

func retrySettingsInput(turn, clientID, text string) []any {
	return []any{map[string]any{"turnId": turn, "item": map[string]any{"id": "native-input", "type": "userMessage", "clientId": clientID, "content": []any{map[string]any{"type": "text", "text": text}}}}}
}

func TestRetryWarmSettingsRefusesEffectBeforeDurableBoundary(t *testing.T) {
	w := newRetrySettingsWire(t, false, "default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := os.Chmod(w.recordDirectory, 0500); err != nil {
		t.Fatal(err)
	}
	model := "new-model"
	if _, err := w.client.UpdateThreadSettings(ctx, w.thread, codex.ThreadSettingsUpdate{Model: &model}); err == nil {
		t.Fatal("settings effect permitted without durable epoch")
	}
	if err := os.Chmod(w.recordDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	if w.resumes != 1 || w.settings != 0 {
		t.Error("failed epoch save allowed native mutation")
	}
	w.mu.Unlock()
	saved, err := w.client.RetryStore().Load(w.scope)
	if err != nil || saved.Epoch != 1 || saved.Binding == nil {
		t.Fatal("failed pre-effect save changed persisted authority", saved, err)
	}
}

func TestRetryWarmSettingsPreservesUncertainOldTuple(t *testing.T) {
	w := newRetrySettingsWire(t, true, "default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := w.client.RetryStore().Lock(ctx, w.scope)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, snapshot := retryProofFixture()
	snapshot.Turn, snapshot.Proven, snapshot.Mode = "old-failure", true, "default"
	snapshot.Options.ThreadPolicy = tx.State.Binding.Policy
	snapshot.BindingDigest = tx.State.Binding.Digest
	snapshot.Digest, _ = snapshot.Hash()
	tx.State.AddSnapshot(snapshot)
	if err := tx.State.Observe(turnretry.Observation{Turn: snapshot.Turn, Status: "failed", Code: "serverOverloaded"}, time.Now(), 0, turnretry.Decision{Revision: "test-policy", Capacity: true, Cybersecurity: true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.State.Begin(time.Now().Add(15*time.Second), turnretry.Decision{Revision: "test-policy", Capacity: true, Cybersecurity: true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	before := *tx.State.Pending
	tx.Close()
	model := "new-model"
	if _, err := w.client.UpdateThreadSettings(ctx, w.thread, codex.ThreadSettingsUpdate{Model: &model}); err == nil {
		t.Fatal("uncertain automatic send allowed settings effect")
	}
	saved, err := w.client.RetryStore().Load(w.scope)
	if err != nil || saved.Epoch != 2 || saved.Binding != nil || !saved.Cancelled || !saved.Uncertain() || !reflect.DeepEqual(saved.Pending, &before) {
		t.Fatal("settings changed uncertain reconciliation identity", saved, err)
	}
	w.mu.Lock()
	if w.resumes != 1 || w.settings != 0 {
		t.Error("uncertainty allowed native settings effect")
	}
	w.mu.Unlock()
}

// Cold recovery confirms mode while implicit execution is held. The explicit
// send must replace the invalidated binding without releasing that hold.
func TestRetryRecoveredSendAfterModeConfirmation(t *testing.T) {
	w := newRetrySettingsWire(t, false, "default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	recovery := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
	if err := recovery.Set(ctx, "example", "root", w.scope.Socket, false, false); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.status, w.loaded, w.explicitInput = "completed", "idle", "continue my task"
	w.items = []any{}
	w.mu.Unlock()
	mode := "default"
	if _, err := w.client.UpdateThreadSettings(ctx, w.thread, codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
		t.Fatal(err)
	}
	before, err := w.client.RetryStore().Load(w.scope)
	if err != nil || before.Binding != nil || w.client.allowImplicitResume(w.thread) {
		t.Fatal("recovery did not hold invalidated settings", before, err)
	}
	w.mu.Lock()
	w.bound = false // This explicit send reconciles the retained policy again.
	w.mu.Unlock()
	receipt, err := w.client.SendRecoveredWithOptions(ctx, w.thread, w.explicitInput, "recovered-input", "", codex.TurnOptions{})
	if err != nil || receipt.TurnID != "recovered" {
		t.Fatal(receipt, err)
	}
	if w.client.allowImplicitResume(w.thread) {
		t.Fatal("send released the recovery hold before receipt publication")
	}
	if err := advanceManagedTest(t, w); err != nil {
		t.Fatal(err)
	}
	saved, err := w.client.RetryStore().Load(w.scope)
	if err != nil || saved.Binding == nil || saved.ManagedTurn == nil || saved.ManagedTurn.Turn != receipt.TurnID || saved.ManagedTurn.Count != 1 || saved.ManagedTurn.BindingDigest != saved.Binding.Digest {
		t.Fatal("recovered input lacks retry binding", saved, err)
	}
	// The portal publishes permission only after it accepts the receipt.
	if err := recovery.Set(ctx, "example", "root", w.scope.Socket, true, true); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.status, w.loaded = "failed", "idle"
	w.failureCode, w.failureMessage = "other", wrappedCapacityMessage
	w.writeRollout(w.turn)
	resumes, settings, policies := w.resumes, w.settings, w.policyUpdates
	w.mu.Unlock()
	now := time.Now()
	controller := turnretry.Controller{Policy: turnretry.Decision{Revision: "test-policy", Capacity: true, Cybersecurity: true}, Store: w.client.RetryStore(), Backend: w.client.RetryBackend(), Clock: func() time.Time { return now }}
	if err := controller.Step(ctx, w.scope); err != nil {
		t.Fatal(err)
	}
	saved, err = controller.Store.Load(w.scope)
	if err != nil || saved.Phase != "scheduled" || saved.Pending == nil || saved.DeadlineMS != now.Add(15*time.Second).UnixMilli() {
		t.Fatal("capacity retry not scheduled", saved, err)
	}
	now = time.UnixMilli(saved.DeadlineMS)
	if err := controller.Step(ctx, w.scope); err != nil {
		t.Fatal(err)
	}
	saved, err = controller.Store.Load(w.scope)
	if err != nil || saved.Phase != "running" || saved.Pending.ResultTurn != "automatic" {
		t.Fatal("capacity continuation not accepted", saved, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.starts != 2 || w.resumes != resumes || w.settings != settings || w.policyUpdates != policies {
		t.Fatal("automatic continuation changed settings or repeated input")
	}
}

func TestManagedDaybreakInvalidatesRetryOnlyAtWrite(t *testing.T) {
	for _, scenario := range []string{"busy", "unavailable", "write-failed", "pending-model"} {
		t.Run(scenario, func(t *testing.T) {
			w := newManagedSettingsWire(t, false, "default", nil, true)
			if scenario != "busy" {
				w.mu.Lock()
				w.status, w.loaded = "completed", "idle"
				w.mu.Unlock()
			}
			before, err := w.client.RetryStore().Load(w.scope)
			if err != nil {
				t.Fatal(err)
			}
			enable := scenario != "write-failed"
			update := codex.ThreadSettingsUpdate{DaybreakEnabled: &enable}
			if scenario == "pending-model" || scenario == "busy" {
				update.DaybreakModel = "next-model"
			}
			_, err = w.client.UpdateThreadSettings(context.Background(), w.thread, update)
			var busy *codex.ThreadBusyError
			if err == nil || scenario == "busy" && !errors.As(err, &busy) ||
				scenario == "unavailable" && !errors.Is(err, codex.ErrAccessProgramUnavailable) {
				t.Fatalf("unexpected %s result: %v", scenario, err)
			}
			after, err := w.client.RetryStore().Load(w.scope)
			if err != nil {
				t.Fatal(err)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if scenario == "write-failed" || scenario == "pending-model" {
				if after.Epoch != before.Epoch+1 || after.Binding != nil || w.settings != 1 {
					t.Fatalf("unconfirmed write retained old settings authority: epoch %d, writes %d", after.Epoch, w.settings)
				}
			} else if !reflect.DeepEqual(before, after) || w.settings != 0 {
				t.Fatal("pre-write refusal changed retry state")
			}
		})
	}
}

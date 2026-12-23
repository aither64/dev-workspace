package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

const planDeliveryID = "00000000-0000-4000-8000-000000000071"
const deliveryPlan = "Implement the saved synthetic plan."

type planDeliveryWire struct {
	mu                                        sync.Mutex
	t                                         *testing.T
	cwd, rollout, mode, latest, status        string
	loadedStatus, loadedApproval              string
	loads, starts, updates, resumes           int
	queues                                    int
	requireMode                               string
	expectedInput                             string
	messageID, message, sendMethod            string
	calls                                     []string
	checkHeld, holdUntilReceipt               bool
	items, queued                             []any
	lost, hide, failSettings, failReceiptSave bool
	failAdmissionSave, stopAfterAdmission     bool
	client                                    *workspacecodex.Client
	discoveryPage                             func(string) (items []any, next any)
	discoveryConn                             *websocket.Conn
}

func (p *planDeliveryWire) writeMode() {
	line, _ := json.Marshal(map[string]any{"type": "turn_context", "payload": map[string]any{"turn_id": p.latest, "cwd": p.cwd, "model": "retained-model", "effort": "xhigh", "collaboration_mode": map[string]any{"mode": p.mode}}})
	if err := os.WriteFile(p.rollout, append(line, '\n'), 0600); err != nil {
		p.t.Error(err)
	}
}

func (p *planDeliveryWire) serve(socket string) {
	listener, err := net.Listen("unix", socket)
	if err != nil {
		p.t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var req map[string]any
			if json.Unmarshal(data, &req) != nil {
				return
			}
			if req["id"] == nil {
				continue
			}
			params, _ := req["params"].(map[string]any)
			thread, _ := params["threadId"].(string)
			p.mu.Lock()
			var result any = map[string]any{}
			failure := ""
			failureCode := -32000
			var notify any
			switch req["method"] {
			case "initialize":
				p.discoveryConn = conn
				result = map[string]any{"userAgent": "codex/fixture"}
			case "thread/goal/get":
				result = map[string]any{"goal": nil}
			case "account/rateLimits/read":
				result = map[string]any{"rateLimits": map[string]any{}}
			case "thread/start":
				p.loads++
				p.loadedApproval, _ = params["approvalPolicy"].(string)
				if p.loadedApproval == "" {
					p.loadedApproval = "never"
				}
				result = map[string]any{"thread": map[string]any{"id": "thread-1", "sessionId": "fixture-load", "cwd": p.cwd},
					"approvalPolicy": p.loadedApproval, "sandbox": map[string]any{"type": "dangerFullAccess"}}
			case "thread/unsubscribe":
				if thread != "thread-1" {
					failure = "unsubscribe must address the fixture's retained thread"
					p.t.Error(failure)
				}
			case "collaborationMode/list":
				result = map[string]any{"data": []any{map[string]any{"name": "Default", "mode": "default"}, map[string]any{"name": "Plan", "mode": "plan"}}}
			case "model/list":
				result = map[string]any{"data": []codex.Model{{ID: "retained-model", Model: "retained-model", DisplayName: "Retained model", IsDefault: true, DefaultReasoningEffort: "xhigh", SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "xhigh"}}}}}
			case "thread/read":
				status := "idle"
				if p.loadedStatus != "" {
					status = p.loadedStatus
				}
				info := map[string]any{"id": thread, "sessionId": "fixture-load", "cwd": p.cwd, "path": p.rollout, "source": "vscode", "modelProvider": "fixture", "model": "retained-model", "reasoningEffort": "xhigh", "status": map[string]any{"type": status}}
				if p.discoveryPage != nil {
					info["createdAt"], info["historyMode"] = 1, "persisted"
				}
				result = map[string]any{"thread": info}
			case "thread/turns/list":
				items := []any{}
				if p.latest == "plan-turn" {
					items = append(items, map[string]any{"id": "plan-item", "type": "plan", "text": deliveryPlan})
				}
				result = map[string]any{"data": []any{map[string]any{"id": p.latest, "status": p.status, "items": items}}}
			case "thread/items/list":
				items := p.items
				var next any
				if items == nil || p.hide {
					items = []any{}
				}
				if page := p.discoveryPage; page != nil {
					cursor, _ := params["cursor"].(string)
					p.mu.Unlock()
					items, next = page(cursor)
					p.mu.Lock()
				}
				result = map[string]any{"data": items, "nextCursor": next}
			case "thread/queue/list":
				queued := p.queued
				if queued == nil {
					queued = []any{}
				}
				result = map[string]any{"data": queued}
			case "thread/queue/add":
				p.queues++
				entry := map[string]any{"id": "queued", "clientUserMessageId": params["clientUserMessageId"], "input": params["input"]}
				p.queued = append(p.queued, entry)
				result = map[string]any{"queuedSubmission": entry}
			case "thread/resume":
				p.resumes++
				p.calls = append(p.calls, "resume")
				if p.stopAfterAdmission {
					scope := turnretry.Scope{Workspace: filepath.Dir(filepath.Dir(p.cwd)), Slug: "example", Root: "thread-1", Thread: thread, Socket: socket}
					state, err := p.client.RetryStore().Load(scope)
					if err != nil {
						p.t.Error(err)
					}
					for _, snapshot := range state.Snapshots {
						if snapshot.ID == planDeliveryID {
							failure = "synthetic interruption after durable admission"
						}
					}
				}
				result = map[string]any{"thread": map[string]any{"id": thread}}
			case "thread/settings/update":
				if mode, ok := params["collaborationMode"].(map[string]any); ok {
					p.updates++
					p.calls = append(p.calls, "mode")
					if p.checkHeld && (session.RecoveryStore{Root: p.client.RecoveryRoot, Workspace: filepath.Dir(filepath.Dir(p.cwd))}).AllowsImplicitResume(socket, thread) {
						p.holdUntilReceipt = false
					}
					if p.failSettings {
						failure = "synthetic settings refusal"
						break
					}
					p.mode = mode["mode"].(string)
					p.writeMode()
					if p.failAdmissionSave {
						paths, _ := filepath.Glob(filepath.Join(p.client.RecoveryRoot, "turn-retries", "*", "example"))
						for _, path := range paths {
							if err := os.Chmod(path, 0500); err != nil {
								p.t.Error(err)
							}
						}
					}
					notify = map[string]any{"method": "thread/settings/updated", "params": map[string]any{"threadId": thread, "threadSettings": map[string]any{"model": "retained-model", "effort": "xhigh", "collaborationMode": map[string]any{"mode": p.mode}}}}
				}
			case "turn/start", "turn/steer":
				if p.requireMode != "" && p.mode != p.requireMode {
					p.t.Error("turn dispatched before selected mode", p.mode)
				}
				p.starts++
				p.calls = append(p.calls, "send")
				if p.checkHeld && (session.RecoveryStore{Root: p.client.RecoveryRoot, Workspace: filepath.Dir(filepath.Dir(p.cwd))}).AllowsImplicitResume(socket, thread) {
					p.holdUntilReceipt = false
				}
				text := params["input"].([]any)[0].(map[string]any)["text"].(string)
				id := params["clientUserMessageId"].(string)
				p.messageID, p.message, p.sendMethod = id, text, req["method"].(string)
				if p.expectedInput != "" && !strings.HasPrefix(text, p.expectedInput) || p.expectedInput == "" && text != "Implement the plan." && text != "manual message" {
					p.t.Error("delivery changed input", text)
				}
				if req["method"] == "turn/start" {
					p.latest = "implementation"
				}
				p.status = "inProgress"
				p.items = []any{map[string]any{"turnId": p.latest, "item": map[string]any{"id": "input-" + id, "type": "userMessage", "clientId": id, "content": []any{map[string]any{"type": "text", "text": text}}}}}
				result = map[string]any{"turn": map[string]any{"id": p.latest}}
				if req["method"] == "turn/steer" {
					result = map[string]any{"turnId": p.latest}
				}
				if p.lost {
					p.hide = true
					result = map[string]any{"turn": map[string]any{}}
				}
				if p.failReceiptSave {
					paths, _ := filepath.Glob(filepath.Join(p.client.RecoveryRoot, "turn-retries", "*", "example"))
					for _, path := range paths {
						if err := os.Chmod(path, 0500); err != nil {
							p.t.Error(err)
						}
					}
				}
			default:
				failure = fmt.Sprint("unexpected plan fixture RPC: ", req["method"])
				p.t.Error(failure)
			}
			p.mu.Unlock()
			reply := map[string]any{"id": req["id"], "result": result}
			if failure != "" {
				delete(reply, "result")
				reply["error"] = map[string]any{"code": failureCode, "message": failure}
			}
			out, _ := json.Marshal(reply)
			if conn.Write(context.Background(), websocket.MessageText, out) != nil {
				return
			}
			if notify != nil {
				out, _ = json.Marshal(notify)
				if conn.Write(context.Background(), websocket.MessageText, out) != nil {
					return
				}
			}
		}
	})}
	go func() { _ = server.Serve(listener) }()
	p.t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
}

type planDeliveryFixture struct {
	s              *Server
	wire           *planDeliveryWire
	client         *planDeliveryClient
	ledger, socket string
	observer       func(codex.DeliveryEvent)
}

type planDeliveryClient struct {
	*resolverRetryClient
	stateRoot, workspace string
}

func (c *planDeliveryClient) ListThreads(context.Context, codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error) {
	threads := []codex.ThreadMetadata{{ID: "thread-1", Cwd: c.cwd, Source: "vscode"}}
	store, err := teamruntime.NewStore(c.stateRoot, c.workspace)
	if err != nil {
		return nil, nil, err
	}
	roster, err := store.Load("example", "thread-1")
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	if roster != nil {
		for _, member := range roster.Members {
			threads = append(threads, codex.ThreadMetadata{ID: member.Thread, Cwd: c.cwd, Source: "vscode"})
		}
	}
	return threads, nil, nil
}

func (c *planDeliveryClient) LoadedThreadIDs(ctx context.Context) ([]string, error) {
	threads, _, err := c.ListThreads(ctx, codex.ThreadListOptions{})
	ids := []string{}
	for _, thread := range threads {
		ids = append(ids, thread.ID)
	}
	return ids, err
}

func newPlanDeliveryFixture(t *testing.T, servers ...*Server) *planDeliveryFixture {
	t.Helper()
	var s *Server
	if len(servers) == 1 {
		s = servers[0]
	} else {
		s = newTestServer(t)
	}
	dir, err := os.MkdirTemp("/tmp", "plan-delivery-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "native.sock")
	s.config.CodexSocket = socket
	cwd := filepath.Join(s.config.Workspace, "work", "example")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	w := &planDeliveryWire{t: t, cwd: cwd, rollout: filepath.Join(dir, "rollout.jsonl"), mode: "plan", latest: "plan-turn", status: "completed"}
	w.writeMode()
	w.serve(socket)
	manifest := "schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: thread-1\n  socket_path: " + socket + "\n  client_version: 0.152.1\n"
	if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, cwd, "active")
	writeWebRuntimeAuthority(t, s, "example")
	if err := (session.RecoveryStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Set(context.Background(), "example", "thread-1", socket, true, true); err != nil {
		t.Fatal(err)
	}
	f := &planDeliveryFixture{s: s, wire: w, ledger: filepath.Join(s.config.UserStateRoot, "native.json"), socket: socket}
	f.restart(t)
	t.Cleanup(func() {
		paths, _ := filepath.Glob(filepath.Join(s.config.UserStateRoot, "turn-retries", "*", "example"))
		for _, path := range paths {
			_ = os.Chmod(path, 0700)
		}
	})
	return f
}

func (f *planDeliveryFixture) restart(t *testing.T) {
	t.Helper()
	if f.client != nil {
		f.client.Close()
	}
	c := workspacecodex.NewWithOptions(f.socket, f.s.config.Workspace, codex.ClientOptions{SubmissionLedgerPath: f.ledger, PreserveThreadInstructionsOnResume: true, DeliveryObserver: func(event codex.DeliveryEvent) {
		if f.observer != nil {
			f.observer(event)
		}
	}})
	c.RecoveryRoot = f.s.config.UserStateRoot
	c.RetryPolicyResolver = func(context.Context, string) (codex.ThreadPolicy, error) { return codex.ThreadPolicy{}, nil }
	f.client = &planDeliveryClient{&resolverRetryClient{c, f.wire.cwd}, f.s.config.UserStateRoot, f.s.config.Workspace}
	f.s.config.Codex = f.client
	f.wire.mu.Lock()
	f.wire.client = c
	f.wire.mu.Unlock()
	t.Cleanup(c.Close)
}

func (f *planDeliveryFixture) request(ctx context.Context, id, turn, action string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"action":%q,"planContextVersion":2,"planTurnId":%q,"planSha256":%q,"clientUserMessageId":%q}`, action, turn, planDigest(deliveryPlan), id)
	r := httptest.NewRequest(http.MethodPost, "/api/sessions/example/implement-plan", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Origin", f.s.config.BaseURL)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	return w
}

func TestGuardedMessageHoldsAfterSuccessfulStartWithoutPolicyCoverage(t *testing.T) {
	f := newRetryBackendBrowserFixture(t, false, true)
	ctx := context.Background()
	const thread, message, id = "thread-1", "manual message", "00000000-0000-4000-8000-000000000075"
	f.manual.mu.Lock()
	f.manual.mode, f.manual.latest = "default", "completed-fixture"
	f.manual.writeMode()
	f.manual.mu.Unlock()
	f.s.config.VerifyThread = f.client.VerifyThread
	if got, err := f.client.StartThreadWithSettings(ctx, f.manual.cwd, nil, codex.ThreadSettings{}); err != nil || got != thread {
		t.Fatalf("successful native thread start: %q, %v", got, err)
	}
	if err := f.client.ConfirmRetryBinding(ctx, thread, codex.ThreadPolicy{}); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(f.s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	observation, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	post := func(text string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"message":%q,"clientUserMessageId":%q,"retry":true}`, text, id)
		request := httptest.NewRequest(http.MethodPost, "/codex/conversations/example/message", strings.NewReader(body))
		request.Header.Set("Origin", f.s.config.BaseURL)
		request.Header.Set("X-Workspace-Worker-Condition", observation+"/"+thread)
		recorder := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	// The native start succeeds without any attestation that its listener
	// was attached. No observation here can authorize a fresh guarded input.
	held := post(message)
	if held.Code != http.StatusConflict || !strings.Contains(held.Body.String(), "message_delivery_unknown") {
		t.Fatalf("successful thread/start authorized input: %d %s", held.Code, held.Body)
	}
	if err := f.client.PrepareSend(thread, message, id, "", false); err != nil {
		t.Fatal(err)
	}
	if changed := post("changed input"); changed.Code != http.StatusNotFound {
		t.Fatalf("guard admitted a changed prepared input: %d %s", changed.Code, changed.Body)
	}
	const otherID = "00000000-0000-4000-8000-000000000076"
	if err := f.client.PrepareSend(thread, message, otherID, "", false); err != nil {
		t.Fatal(err)
	}
	if blocked := post(message); blocked.Code != http.StatusNotFound {
		t.Fatalf("guard ignored another unresolved input: %d %s", blocked.Code, blocked.Body)
	}
	if removed, err := f.client.DiscardPreparedSend(thread, message, otherID, ""); err != nil || !removed {
		t.Fatalf("discard unrelated synthetic preparation: %v, %v", removed, err)
	}
	held = post(message)
	if held.Code != http.StatusConflict || !strings.Contains(held.Body.String(), "message_delivery_unknown") {
		t.Fatalf("loaded status alone rearmed Send: %d %s", held.Code, held.Body)
	}
	f.manual.mu.Lock()
	defer f.manual.mu.Unlock()
	if f.manual.starts != 0 || f.manual.resumes != 0 {
		t.Fatal("guarded Send wrote input or resumed without policy coverage")
	}
}

func TestGuardedMessageFileRecoveryUsesExistingBinding(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	ctx := context.Background()
	const thread, caption, id = "thread-1", "manual message", "00000000-0000-4000-8000-000000000075"
	f.wire.mu.Lock()
	f.wire.mode, f.wire.latest, f.wire.expectedInput = "default", "completed-fixture", caption
	f.wire.writeMode()
	f.wire.mu.Unlock()
	f.s.config.VerifyThread = f.client.VerifyThread
	if err := f.client.VerifyThread(ctx, thread, f.wire.cwd); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(f.s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	post := func(text string, attachments []string, retry bool) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(guardedMessageRequest{
			Message: text, ClientMessageID: id, AttachmentIDs: attachments, Retry: retry,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/codex/conversations/example/message", strings.NewReader(string(body)))
		req.Header.Set("Origin", f.s.config.BaseURL)
		if retry {
			req.Header.Set("X-Workspace-Worker-Condition", owner+"/"+thread)
		}
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, req)
		return out
	}
	// The receipt route cannot open a new scope even when it names files.
	noScope := post(caption, []string{preparationTestID(99)}, true)
	if noScope.Code != http.StatusConflict || !strings.Contains(noScope.Body.String(), "message_delivery_unknown") {
		t.Fatalf("missing scope: %d %s", noScope.Code, noScope.Body)
	}
	epoch, err := session.CompletedRemovalHistory(f.s.config.Workspace, "example", f.s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.uploadStore.ExistingSessionScope(ctx, "example", thread, epoch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receipt lookup created an upload scope: %v", err)
	}

	f.s.uploadStore.MinFreeBytes = 0
	files, err := f.s.sessionUploads(ctx, "example", thread, false)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, name := range []string{"first.txt", "second.txt"} {
		file, err := files.Create(ctx, conversation.UploadRequest{ClientID: preparationTestID(i + 100), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := files.Complete(ctx, file.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, file.ID)
	}
	checkUnchanged := unchangedCreationWriterFile(t, filepath.Join(f.s.uploadStore.Directory, "catalog.json"))
	missing := post(caption, ids, true)
	checkUnchanged()
	if _, found, err := files.ReadBoundSend(ctx, id, caption, ids); err != nil || found {
		t.Fatalf("receipt lookup bound unissued files: found %t, %v", found, err)
	}
	if missing.Code != http.StatusConflict || !strings.Contains(missing.Body.String(), "message_delivery_unknown") {
		t.Fatalf("missing original: %d %s", missing.Code, missing.Body)
	}
	f.wire.mu.Lock()
	if f.wire.starts != 0 || f.wire.resumes != 0 || f.wire.updates != 0 {
		t.Error("receipt lookup issued input or changed the worker")
	}
	f.wire.mu.Unlock()

	initial := post(caption, ids, false)
	var original codex.SendReceipt
	if initial.Code != http.StatusAccepted || json.Unmarshal(initial.Body.Bytes(), &original) != nil ||
		original.ClientUserMessageID != id || original.TurnID == "" {
		t.Fatalf("ordinary Send: %d %s", initial.Code, initial.Body)
	}
	wire, found, err := files.ReadBoundSend(ctx, id, caption, ids)
	if err != nil || !found {
		t.Fatalf("ordinary Send did not bind files: found %t, %v", found, err)
	}
	checkUnchanged = unchangedCreationWriterFile(t, filepath.Join(f.s.uploadStore.Directory, "catalog.json"))
	// Each HTTP response can disappear independently. Repeated receipt-only
	// requests still reconcile the one accepted file binding and native input.
	for i := 0; i < 3; i++ {
		recovered := post(caption, ids, true)
		var replay codex.SendReceipt
		if recovered.Code != http.StatusAccepted || json.Unmarshal(recovered.Body.Bytes(), &replay) != nil || replay != original {
			t.Fatalf("bound Send receipt: %d %s", recovered.Code, recovered.Body)
		}
	}
	for _, request := range []struct {
		message string
		ids     []string
	}{
		{caption, []string{ids[1], ids[0]}},
		{wire, nil},
	} {
		crossed := post(request.message, request.ids, true)
		if crossed.Code == http.StatusAccepted {
			t.Fatal("receipt lookup accepted changed attachment identity")
		}
	}
	checkUnchanged()
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	if f.wire.starts != 1 || f.wire.message != wire {
		t.Fatalf("expected one native input with the bound wire prompt, got %d", f.wire.starts)
	}
}

func TestGuardedMessageReconcilesCLIInputAfterViewerReplacement(t *testing.T) {
	for _, mode := range []string{"idle", "active"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			ctx := context.Background()
			const thread, message, id = "thread-1", "manual message", "00000000-0000-4000-8000-000000000075"
			active := mode == "active"
			f.wire.mu.Lock()
			f.wire.mode, f.wire.latest, f.wire.loadedStatus = "default", "original-turn", mode
			if active {
				f.wire.status = "inProgress"
			}
			f.wire.writeMode()
			f.wire.mu.Unlock()
			cli := codex.NewWithOptions(f.socket, codex.ClientOptions{SubmissionLedgerPath: f.ledger, PreserveThreadInstructionsOnResume: true})
			defer cli.Close()
			policy := codex.ThreadPolicy{ApprovalPolicy: "never", DeveloperInstructions: "CLI policy"}
			if got, err := cli.StartThreadWithSettings(ctx, f.wire.cwd, nil, codex.ThreadSettings{Policy: policy}); err != nil || got != thread {
				t.Fatalf("CLI load: %q, %v", got, err)
			}
			connectViewer := func() {
				f.s.config.VerifyThread = f.client.VerifyThread
				if err := f.client.VerifyThread(ctx, thread, f.wire.cwd); err != nil {
					t.Fatal(err)
				}
			}
			connectViewer()
			// A saved policy binding and all public native identities can
			// survive a load that the viewer never witnessed.
			if err := f.client.ConfirmRetryBinding(ctx, thread, codex.ThreadPolicy{}); err != nil {
				t.Fatal(err)
			}
			readIdentity := func() (map[string]any, error) {
				var reply struct {
					Thread map[string]any `json:"thread"`
				}
				err := f.client.Request(ctx, "thread/read", map[string]any{"threadId": thread, "excludeTurns": true}, &reply)
				return reply.Thread, err
			}
			before, err := readIdentity()
			if err != nil || before["sessionId"] == nil || before["sessionId"] == "" {
				t.Fatalf("read unchanged native identity: %+v, %v", before, err)
			}
			f.wire.mu.Lock()
			f.wire.loadedApproval = "on-request"
			f.wire.mu.Unlock()
			after, err := readIdentity()
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("fixture policy change was visible in passive metadata: %+v, %v", after, err)
			}
			summary, err := session.Find(f.s.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			owner, err := monitorViewIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			post := func(text, requestID string) *httptest.ResponseRecorder {
				body := fmt.Sprintf(`{"message":%q,"clientUserMessageId":%q,"retry":true}`, text, requestID)
				request := httptest.NewRequest(http.MethodPost, "/codex/conversations/example/message", strings.NewReader(body))
				request.Header.Set("Origin", f.s.config.BaseURL)
				request.Header.Set("X-Workspace-Worker-Condition", owner+"/"+thread)
				out := httptest.NewRecorder()
				f.s.Handler().ServeHTTP(out, request)
				return out
			}
			expectUnknown := func(state, requestID string) {
				t.Helper()
				reply := post(message, requestID)
				if reply.Code != http.StatusConflict || !strings.Contains(reply.Body.String(), "message_delivery_unknown") {
					t.Fatalf("%s: %d %s", state, reply.Code, reply.Body)
				}
			}
			expectUnknown("absent on the separate viewer", id)
			preparedID := id
			if err := cli.PrepareSend(thread, message, preparedID, "", active); err != nil {
				t.Fatal(err)
			}
			f.restart(t)
			connectViewer()
			expectUnknown("exact preparation on the fresh viewer", preparedID)
			f.wire.mu.Lock()
			if f.wire.loads != 1 || f.wire.starts != 0 || f.wire.resumes != 0 || f.wire.updates != 0 {
				t.Error("unwitnessed retry attempted native input or changed the load")
			}
			f.wire.lost = true
			f.wire.mu.Unlock()
			// The separate CLI issues the input. Keep the receipt lost and
			// the matching native row hidden from the viewer.
			var unknown *codex.UnknownSendOutcomeError
			if _, err := cli.Send(ctx, thread, message, id, ""); !errors.As(err, &unknown) {
				t.Fatalf("CLI did not leave an uncertain submission: %v", err)
			}
			f.restart(t)
			connectViewer()
			blocked := post(message, id)
			if blocked.Code != http.StatusNotFound && blocked.Code != http.StatusConflict {
				t.Fatalf("hidden acceptance crossed the retained gate: %d %s", blocked.Code, blocked.Body)
			}
			f.wire.mu.Lock()
			f.wire.hide = false
			resumes := f.wire.resumes
			f.wire.mu.Unlock()
			if changed := post("different message", id); changed.Code != http.StatusNotFound {
				t.Fatalf("changed original: %d %s", changed.Code, changed.Body)
			}
			var receipt codex.SendReceipt
			for i := 0; i < 2; i++ {
				reply := post(message, id)
				var current codex.SendReceipt
				if reply.Code != http.StatusAccepted || json.Unmarshal(reply.Body.Bytes(), &current) != nil ||
					current.ClientUserMessageID != id || current.TurnID == "" || current.Steered != active || i > 0 && current != receipt {
					t.Fatalf("late original acceptance: %d %s", reply.Code, reply.Body)
				}
				receipt = current
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			method := "turn/start"
			if active {
				method = "turn/steer"
			}
			if f.wire.loads != 1 || f.wire.starts != 1 || f.wire.messageID != id || f.wire.sendMethod != method || f.wire.loadedApproval != "on-request" ||
				f.wire.resumes != resumes || f.wire.updates != 0 {
				t.Fatalf("receipt recovery changed native work: inputs %d, resumes %d, settings %d",
					f.wire.starts, f.wire.resumes-resumes, f.wire.updates)
			}
		})
	}
}

func TestPlanDeliveryManagedHTTPFreshAndPreparedRestart(t *testing.T) {
	for _, stage := range []string{"fresh", "prepared-plan", "prepared-default", "settings-refusal"} {
		t.Run(stage, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			ctx := context.Background()
			if stage != "fresh" {
				if err := f.client.PrepareSend("thread-1", "Implement the plan.", planDeliveryID, "plan:plan-turn:"+planDigest(deliveryPlan), false); err != nil {
					t.Fatal(err)
				}
				if stage == "prepared-default" {
					mode := "default"
					if _, err := f.client.UpdateThreadSettings(ctx, "thread-1", codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
						t.Fatal(err)
					}
				}
				if stage == "settings-refusal" {
					f.wire.mu.Lock()
					f.wire.failSettings = true
					f.wire.mu.Unlock()
					first := f.request(ctx, planDeliveryID, "plan-turn", "same")
					if first.Code < 400 {
						t.Fatal("settings refusal hidden", first.Code)
					}
					f.wire.mu.Lock()
					f.wire.failSettings = false
					f.wire.mu.Unlock()
				}
				f.restart(t)
			}
			response := f.request(ctx, planDeliveryID, "plan-turn", "same")
			if response.Code != http.StatusAccepted {
				t.Fatal(response.Code, response.Body.String())
			}
			f.wire.mu.Lock()
			starts, updates := f.wire.starts, f.wire.updates
			messageID, message := f.wire.messageID, f.wire.message
			f.wire.mu.Unlock()
			if starts != 1 || messageID != planDeliveryID || message != "Implement the plan." {
				t.Fatal("plan delivery did not preserve original single send", starts, messageID, message)
			}
			scope, err := f.client.RetryScope(ctx, "thread-1")
			if err != nil {
				t.Fatal(err)
			}
			state, err := f.client.RetryStore().Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if state.ManagedTurn != nil || len(state.Snapshots) != 1 || state.Snapshots[0].ID != planDeliveryID || state.Snapshots[0].Turn != "implementation" {
				t.Fatal("send did not retain exact admission for independent proof", state)
			}
			// Transcript proof belongs to the independent retry worker, after Send.
			tx, err := f.client.RetryStore().Lock(ctx, scope)
			if err != nil {
				t.Fatal(err)
			}
			err = f.client.RetryBackend().AdvanceProof(ctx, scope, tx, "implementation")
			tx.Close()
			if err != nil {
				t.Fatal(err)
			}
			state, err = f.client.RetryStore().Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			wantEpoch := uint64(2)
			if stage == "settings-refusal" {
				// The refused settings attempt already invalidated its epoch.
				wantEpoch++
			}
			wantScope := turnretry.Scope{Workspace: f.s.config.Workspace, Slug: "example", Root: "thread-1", Thread: "thread-1", Socket: f.socket}
			socketIdentity, err := session.SocketIdentity(f.socket)
			if err != nil {
				t.Fatal(err)
			}
			wantBinding := turnretry.Binding{Epoch: wantEpoch, SocketIdentity: socketIdentity, Provider: "fixture"}
			bindingJSON, err := json.Marshal(wantBinding)
			if err != nil {
				t.Fatal(err)
			}
			wantBinding.Digest = planDigest(string(bindingJSON))
			seedJSON, err := json.Marshal([]any{"managed-turn/v1", wantScope, wantEpoch, wantBinding.Digest, "implementation"})
			if err != nil {
				t.Fatal(err)
			}
			inputJSON, err := json.Marshal([]any{"managed-turn/input/v1", planDigest(string(seedJSON)), "input-" + planDeliveryID, planDeliveryID, planDigest("Implement the plan.")})
			if err != nil {
				t.Fatal(err)
			}
			wantManaged := turnretry.ManagedTurn{Version: 1, Turn: "implementation", Epoch: wantEpoch, BindingDigest: wantBinding.Digest,
				Count: 1, Digest: planDigest(string(inputJSON)), LastUserItemID: "input-" + planDeliveryID,
				AdditionalContext: map[string]codex.AdditionalContextEntry{}}
			if scope != wantScope || state.Epoch != wantEpoch || len(state.Snapshots) != 0 ||
				!reflect.DeepEqual(state.Binding, &wantBinding) || !reflect.DeepEqual(state.ManagedTurn, &wantManaged) {
				t.Fatalf("admission used stale epoch or changed compact identity: epoch=%d scope=%+v binding=%+v managed=%+v snapshots=%+v; want binding=%+v managed=%+v",
					state.Epoch, scope, state.Binding, state.ManagedTurn, state.Snapshots, wantBinding, wantManaged)
			}
			t.Logf("compacted admission: epoch=%d turn=%s count=%d nativeItem=%s clientId=%s digest=%s",
				state.ManagedTurn.Epoch, state.ManagedTurn.Turn, state.ManagedTurn.Count, state.ManagedTurn.LastUserItemID, messageID, state.ManagedTurn.Digest)
			before := state
			f.restart(t)
			for _, action := range []string{"same", "recover"} {
				response = f.request(ctx, planDeliveryID, "plan-turn", action)
				if response.Code != http.StatusAccepted {
					t.Fatal("original receipt recovery blocked", response.Code, response.Body.String())
				}
			}
			if ack, err := f.client.AcknowledgeSends(ctx, "thread-1", []codex.SendAcknowledgement{{ClientUserMessageID: planDeliveryID, Digest: planDigest("Implement the plan.")}}); err != nil || len(ack) != 1 {
				t.Fatal(ack, err)
			}
			f.restart(t)
			response = f.request(ctx, planDeliveryID, "plan-turn", "same")
			if response.Code != http.StatusAccepted {
				t.Fatal("acknowledged receipt not recovered before stale-plan gate", response.Code, response.Body.String())
			}
			after, err := f.client.RetryStore().Load(scope)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("receipt replay recaptured settings", err)
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != starts || f.wire.updates != updates {
				t.Fatal("replay dispatched or changed mode", f.wire.starts, f.wire.updates)
			}
		})
	}
}

func TestPlanDeliveryPreparedExceptionKeepsOtherUnknownsAndIdentity(t *testing.T) {
	for _, change := range []string{"text", "action", "options", "another-root-send", "member-send", "stale-plan", "active-steering"} {
		t.Run(change, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			text, action, options := "Implement the plan.", "plan:plan-turn:"+planDigest(deliveryPlan), (codex.TurnOptions{})
			if change == "text" {
				text = "changed"
			}
			if change == "action" {
				action = "changed"
			}
			if change == "options" {
				options.Model = "changed"
			}
			if err := f.client.PrepareSendWithOptions("thread-1", text, planDeliveryID, action, change == "active-steering", options); err != nil {
				t.Fatal(err)
			}
			if change == "another-root-send" {
				if err := f.client.PrepareSend("thread-1", "other", "other", "other", false); err != nil {
					t.Fatal(err)
				}
			}
			if change == "member-send" {
				service, err := f.s.teamService("example")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = service.Store.Update(context.Background(), "example", "thread-1", true, func(r *teamruntime.Roster) error {
					r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-thread", Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := f.client.PrepareSend("member-thread", "other", "other", "other", false); err != nil {
					t.Fatal(err)
				}
			}
			turn := "plan-turn"
			if change == "stale-plan" {
				turn = "older"
			}
			response := f.request(context.Background(), planDeliveryID, turn, "same")
			if response.Code < 400 {
				t.Fatal("invalid exception admitted", change, response.Code)
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != 0 {
				t.Fatal("invalid exception sent", change)
			}
		})
	}
}

func TestPlanDeliverySubmittingAndAcceptedSaveRecovery(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint("lost=", lost), func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			f.wire.mu.Lock()
			f.wire.lost = lost
			f.wire.failReceiptSave = !lost
			f.wire.mu.Unlock()
			first := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
			if lost && (first.Code != http.StatusConflict || !strings.Contains(first.Body.String(), `"code":"message_delivery_unknown"`)) {
				t.Fatal("uncertainty hidden", first.Code, first.Body.String())
			}
			if !lost && first.Code != http.StatusAccepted {
				t.Fatal("optional retry receipt failure hid accepted delivery", first.Code, first.Body.String())
			}
			paths, _ := filepath.Glob(filepath.Join(f.client.RecoveryRoot, "turn-retries", "*", "example"))
			for _, path := range paths {
				if err := os.Chmod(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			f.restart(t)
			if lost {
				unknown := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
				if unknown.Code != http.StatusConflict {
					t.Fatal("unknown was replayed", unknown.Code)
				}
			}
			f.wire.mu.Lock()
			f.wire.hide = false
			f.wire.mu.Unlock()
			recovered := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
			if recovered.Code != http.StatusAccepted {
				t.Fatal(recovered.Code, recovered.Body.String())
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != 1 || f.wire.updates != 1 {
				t.Fatal("same-ID recovery repeated native or settings", f.wire.starts, f.wire.updates)
			}
		})
	}
}

func TestPlanDeliveryAdmissionPersistenceBoundaries(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint("after=", after), func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			f.wire.mu.Lock()
			f.wire.failAdmissionSave, f.wire.stopAfterAdmission = !after, after
			f.wire.mu.Unlock()
			first := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
			if first.Code < 400 {
				t.Fatal("interrupted admission succeeded", first.Code)
			}
			paths, _ := filepath.Glob(filepath.Join(f.client.RecoveryRoot, "turn-retries", "*", "example"))
			for _, path := range paths {
				if err := os.Chmod(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			scope, err := f.client.RetryScope(context.Background(), "thread-1")
			if err != nil {
				t.Fatal(err)
			}
			state, err := f.client.RetryStore().Load(scope)
			if err != nil || (len(state.Snapshots) == 1) != after || len(state.Snapshots) > 1 {
				t.Fatal("interruption crossed admission boundary", state, err)
			}
			prepared, err := f.client.IsPreparedSendWithOptions("thread-1", "Implement the plan.", planDeliveryID, "plan:plan-turn:"+planDigest(deliveryPlan), codex.TurnOptions{})
			if err != nil || !prepared {
				t.Fatal("original prepared identity was lost", prepared, err)
			}
			f.wire.mu.Lock()
			if f.wire.starts != 0 || f.wire.updates != 1 {
				t.Fatal("interruption sent or repeated settings", f.wire.starts, f.wire.updates)
			}
			f.wire.failAdmissionSave, f.wire.stopAfterAdmission = false, false
			f.wire.mu.Unlock()
			f.restart(t)
			recovered := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
			if recovered.Code != http.StatusAccepted {
				t.Fatal(recovered.Code, recovered.Body.String())
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != 1 || f.wire.updates != 1 {
				t.Fatal("recovery repeated delivery or settings", f.wire.starts, f.wire.updates)
			}
		})
	}
}

func TestPlanDeliveryColdManualActivationUsesConfirmedModeAndExactReceipt(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	f.s.config.RecoverSessions = true
	ctx := context.Background()
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, false, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, true, false); err != nil {
		t.Fatal(err)
	}
	f.wire.mu.Lock()
	f.wire.requireMode = "default"
	f.wire.mu.Unlock()
	out := f.request(ctx, planDeliveryID, "plan-turn", "same")
	if out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
	f.wire.mu.Lock()
	starts, queues, updates := f.wire.starts, f.wire.queues, f.wire.updates
	f.wire.mu.Unlock()
	if starts != 1 || queues != 0 || updates != 1 || f.s.recoveryHeld("example", "thread-1") {
		t.Fatal(starts, queues, updates)
	}
	out = f.request(ctx, planDeliveryID, "plan-turn", "same")
	if out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	if f.wire.starts != 1 || f.wire.updates != 1 {
		t.Fatal("receipt retry repeated mode or input", f.wire.starts, f.wire.updates)
	}
}

func TestPlanDeliveryFailedColdModeBlocksOtherManagedActivation(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	f.s.config.RecoverSessions = true
	ctx := context.Background()
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, false, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, true, false); err != nil {
		t.Fatal(err)
	}
	// Continue accepted its decision, then released admission before scheduling
	// its background job. A manual attempt wins the next admission and binds.
	continuationID, err := f.s.acceptContinuation(ctx, "example", "thread-1", "continue-id")
	if err != nil {
		t.Fatal(err)
	}
	f.wire.mu.Lock()
	f.wire.failSettings = true
	f.wire.mu.Unlock()
	out := f.request(ctx, planDeliveryID, "plan-turn", "same")
	if out.Code != http.StatusServiceUnavailable {
		t.Fatal(out.Code, out.Body.String())
	}
	path := f.s.threadRecordPath("next-settings", "thread-1")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	permissionBefore, err := f.s.recoveryStore().Load("example")
	if err != nil {
		t.Fatal(err)
	}
	f.wire.mu.Lock()
	resumes, queues, starts := f.wire.resumes, f.wire.queues, f.wire.starts
	f.wire.mu.Unlock()
	// This is the production CLI/team send boundary, not the browser wrapper.
	_, err = f.client.SendWithOptions(ctx, "thread-1", "manual message", "other-id", "assignment", codex.TurnOptions{})
	var unsent *codex.MessageNotSentError
	if !errors.As(err, &unsent) {
		t.Fatal("other assignment escaped binding", err)
	}
	if _, err := f.s.acceptContinuation(ctx, "example", "thread-1", "continue-id"); err == nil {
		t.Fatal("Continue escaped binding")
	}
	if err := f.s.activateRecovery(ctx, "example", "thread-1", "thread-1", ""); err == nil {
		t.Fatal("queue Start escaped binding")
	}
	// Match the background continuation's reacquired Runtime/message admission.
	target, err := f.s.resolveConversation(ctx, conversation.ResolveRequest{ID: "example", Operation: "message", Method: "POST", Mutation: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.MutationLock.Lock(ctx); err != nil {
		target.Release()
		t.Fatal(err)
	}
	err = f.s.continueRecovery(ctx, "example", "thread-1", continuationID)
	target.MutationLock.Unlock()
	target.Release()
	if err == nil {
		t.Fatal("previously admitted Continue escaped the new binding")
	}
	f.wire.mu.Lock()
	if resumes != f.wire.resumes || queues != f.wire.queues || starts != f.wire.starts {
		t.Error("refusal changed native work", f.wire.resumes, f.wire.queues, f.wire.starts)
	}
	f.wire.failSettings = false
	f.wire.mu.Unlock()
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) || !f.s.recoveryHeld("example", "thread-1") {
		t.Fatal("binding or hold changed", err)
	}
	permissionAfter, err := f.s.recoveryStore().Load("example")
	if err != nil || !reflect.DeepEqual(permissionBefore, permissionAfter) {
		t.Fatal("refused continuation changed permission or decision", permissionBefore, permissionAfter, err)
	}
	out = f.request(ctx, planDeliveryID, "plan-turn", "same")
	if out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
}

func TestPlanDeliveryPreparedColdOriginalRebindsAfterSocketReplacement(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	f.s.config.RecoverSessions = true
	ctx := context.Background()
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, false, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, true, false); err != nil {
		t.Fatal(err)
	}
	f.wire.mu.Lock()
	f.wire.failSettings = true
	f.wire.mu.Unlock()
	if out := f.request(ctx, planDeliveryID, "plan-turn", "same"); out.Code != http.StatusServiceUnavailable {
		t.Fatal(out.Code, out.Body.String())
	}
	saved, err := f.s.coldSettings("example", "thread-1", "thread-1")
	if err != nil || saved == nil || saved.RequestID != planDeliveryID || saved.Mode != "default" {
		t.Fatal(saved, err)
	}
	options, found, err := f.client.OriginalSendOptions("thread-1", "Implement the plan.", planDeliveryID, "plan:plan-turn:"+planDigest(deliveryPlan))
	if err != nil || !found {
		t.Fatal("missing existing preparation", err)
	}
	if err := os.Remove(f.socket); err != nil {
		t.Fatal(err)
	}
	f.wire.serve(f.socket)
	f.restart(t) // Reopen the exact durable original on the new native epoch.
	newEpoch, err := session.SocketIdentity(f.socket)
	if err != nil || newEpoch == saved.Epoch {
		t.Fatal("socket replacement did not change epoch", err)
	}
	if prepared, err := f.client.IsPreparedSendWithOptions("thread-1", "Implement the plan.", planDeliveryID, "plan:plan-turn:"+planDigest(deliveryPlan), options); err != nil || !prepared {
		t.Fatal("new connection lost existing prepared proof", err)
	}
	f.wire.mu.Lock()
	f.wire.failSettings, f.wire.requireMode = false, "default"
	f.wire.mu.Unlock()
	out := f.request(ctx, planDeliveryID, "plan-turn", "same")
	if out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
	if out := f.request(ctx, planDeliveryID, "plan-turn", "same"); out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
	f.wire.mu.Lock()
	starts, queues, mode := f.wire.starts, f.wire.queues, f.wire.mode
	f.wire.mu.Unlock()
	if starts != 1 || queues != 0 || mode != saved.Mode || f.s.recoveryHeld("example", "thread-1") {
		t.Fatal("original rebind changed delivery, mode or permission", starts, queues, mode)
	}
	permission, err := f.s.recoveryStore().Load("example")
	if err != nil || !permission.Active("thread-1", newEpoch) {
		t.Fatal(permission, err)
	}
}

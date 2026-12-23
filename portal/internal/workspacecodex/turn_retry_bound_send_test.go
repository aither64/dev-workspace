package workspacecodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/coder/websocket"
)

const (
	boundSendID   = "11111111-1111-4111-8111-111111111111"
	boundSendText = "ordinary fixture input"
	boundCurrent  = "current"
	boundAncestor = "root"
)

type boundSendWire struct {
	pages, metadata, inputs int
	inputAt                 time.Time
	history                 map[string][]any
}

// The settings fixture provides native metadata, lifecycle and the existing
// queue store. Add descending per-target pages and record the actual input RPC.
func (r *boundSendWire) serve(w *retrySettingsWire, conn *websocket.Conn) error {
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
		result, failure, notify := r.reply(w, req)
		w.mu.Unlock()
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

func (r *boundSendWire) reply(w *retrySettingsWire, req map[string]any) (any, string, any) {
	params, _ := req["params"].(map[string]any)
	thread, _ := params["threadId"].(string)
	switch req["method"] {
	case "thread/read":
		if params["includeTurns"] == false {
			r.metadata++
		}
		result, failure, notify := w.reply(req)
		metadata := result.(map[string]any)["thread"].(map[string]any)
		metadata["source"], metadata["ephemeral"] = "vscode", false
		return result, failure, notify
	case "thread/items/list":
		r.pages++
		items := r.history[thread]
		cursor, _ := params["cursor"].(string)
		for i, item := range items {
			if cursor != "" && cursor != fmt.Sprint(item.(map[string]any)["item"].(map[string]any)["id"]) {
				continue
			}
			if cursor != "" {
				if i+1 == len(items) {
					break
				}
				i++
			}
			var next any
			if i+1 < len(items) {
				next = items[i].(map[string]any)["item"].(map[string]any)["id"]
			}
			return map[string]any{"data": items[i : i+1], "nextCursor": next}, "", nil
		}
		return map[string]any{"data": []any{}}, "", nil
	case "thread/resume":
		if thread == boundCurrent {
			return map[string]any{"modelProvider": "openai", "thread": map[string]any{"id": thread}}, "", nil
		}
	case "turn/steer":
		r.inputs++
		r.inputAt = time.Now()
		text, id := params["input"].([]any)[0].(map[string]any)["text"], params["clientUserMessageId"]
		if thread != w.thread || params["expectedTurnId"] != w.turn || text != boundSendText || id != boundSendID {
			w.t.Errorf("native input left its fixture identity: thread=%v id=%v", thread, id)
		}
		return map[string]any{"turnId": w.turn}, "", nil
	case "turn/start":
		r.inputs++
		w.t.Error("ordinary fixture unexpectedly started an idle turn")
	}
	return w.reply(req)
}

func TestOrdinaryBoundSendReconcilesCurrentLineage(t *testing.T) {
	for _, scenario := range []struct {
		name, errorText string
		status, inputs  int
	}{
		{"fresh", "", 202, 1},
		{"warm fresh", "", 202, 1},
		{"current-prepared", "", 202, 1},
		{"current-queue", "", 202, 0},
		{"queue-without-proof", "no managed admission proof", 503, 0},
		{"compacted-ancestor", "", 202, 0},
		{"prepared-ancestor", "ancestor reservation", 409, 0},
		{"ancestor-append", "no original options owner", 409, 0},
		{"warm ancestor-append", "no original options owner", 409, 0},
		{"late-ledger", "changed before dispatch", 409, 0},
		{"warm late-ledger", "changed before dispatch", 409, 0},
		{"changed-lineage", "lineage changed before admission", 503, 0},
		{"warm changed-lineage", "lineage changed before admission", 503, 0},
		{"lost-lineage", "lineage changed before admission", 503, 0},
		{"crossed-lineage", "lineage target or key changed", 503, 0},
		{"changed-options", "reused for another action", 503, 0},
		{"conflicting-owners", "multiple original owners", 503, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			name, warm := strings.CutPrefix(scenario.name, "warm ")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r := &boundSendWire{history: make(map[string][]any)}
			for _, thread := range []string{boundCurrent, boundAncestor} {
				for i := 0; i < 8; i++ {
					r.history[thread] = append(r.history[thread], map[string]any{
						"turnId": "manual", "item": map[string]any{"id": fmt.Sprintf("%s-%d", thread, i), "type": "agentMessage", "text": "fixture history"},
					})
				}
			}
			var onStage func(string)
			w := newRetrySettingsWireWithServer(t, false, "default", r.serve, func(event codex.DeliveryEvent) {
				if event.ClientUserMessageID == boundSendID && strings.HasPrefix(event.Stage, "managed:") && onStage != nil {
					onStage(event.Stage)
				}
			})
			var ancestorReceipt codex.SendReceipt
			ancestorOptions := codex.TurnOptions{Model: "retained-model"}
			if name == "compacted-ancestor" {
				// SDK option compaction requires a nonempty action prefix.
				var err error
				ancestorReceipt, err = w.client.Client.SendWithOptions(ctx, boundAncestor, boundSendText, boundSendID, "fixture:compact", ancestorOptions)
				if err != nil {
					t.Fatal(err)
				}
				if err := w.client.Client.CompactAcceptedSendOptions("fixture:"); err != nil {
					t.Fatal(err)
				}
			}
			statePath, state, evidence := bindSendFixture(t, w)
			prepare := func(thread string, options codex.TurnOptions) {
				t.Helper()
				if err := w.client.Client.PrepareSendWithOptions(thread, boundSendText, boundSendID, "", true, options); err != nil {
					t.Fatal(err)
				}
			}
			options := codex.TurnOptions{}
			var queued codex.QueueEntry
			switch name {
			case "current-prepared":
				prepare(boundCurrent, options)
			case "prepared-ancestor":
				prepare(boundAncestor, options)
			case "current-queue":
				var err error
				queued, err = w.client.QueueWithPolicy(ctx, boundCurrent, boundSendText, boundSendID, w.policy)
				if err != nil {
					t.Fatal(err)
				}
			case "queue-without-proof":
				if _, err := w.client.Client.Queue(ctx, boundCurrent, boundSendText, boundSendID); err != nil {
					t.Fatal(err)
				}
			}
			w.mu.Lock()
			r.pages, r.metadata, r.inputs, r.inputAt = 0, 0, 0, time.Time{}
			queueBefore := len(w.queue)
			w.mu.Unlock()
			if warm {
				if !w.client.SupportsMessageDiscovery() {
					t.Skip("requires the paired SDK")
				}
				if err := w.client.VerifyThread(ctx, boundCurrent, w.cwd); err != nil {
					t.Fatal(err)
				}
				read := w.client.ReadyReadContext()(ctx)
				if done, err := w.client.AdvanceConversationMessageIndex(read, boundCurrent); err != nil || !done {
					t.Fatalf("bound read: complete=%v err=%v", done, err)
				}
				w.mu.Lock()
				pages, inputs := r.pages, r.inputs
				r.pages, r.metadata = 0, 0
				w.mu.Unlock()
				if pages != 18 || inputs != 0 {
					t.Fatalf("one backfill and one stable head per target: pages=%d inputs=%d", pages, inputs)
				}
			}
			onStage = func(stage string) {
				if stage == "managed:policy-refresh" && name == "late-ledger" {
					prepare(boundAncestor, options)
				}
				if stage != "managed:admission" {
					return
				}
				switch name {
				case "ancestor-append":
					w.mu.Lock()
					defer w.mu.Unlock()
					file, err := os.OpenFile(w.historicalRollout, os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = file.WriteString("{}\n")
					closeErr := file.Close()
					if err != nil || closeErr != nil {
						t.Fatal(err, closeErr)
					}
					r.history[boundAncestor] = append(retrySettingsInput("manual", boundSendID, boundSendText), r.history[boundAncestor]...)
				case "changed-lineage":
					binding := state.Bindings["example"]
					binding.Revision++
					state.BindingRevision++
					state.Bindings["example"] = binding
					writeBoundSendJSON(t, statePath, state)
				case "lost-lineage":
					if err := os.Remove(statePath); err != nil {
						t.Fatal(err)
					}
				case "crossed-lineage":
					evidence.Participants[0].Key.Incarnation = strings.Repeat("b", 64)
					writeBoundSendEvidence(t, statePath, state, evidence)
				case "changed-options":
					prepare(boundCurrent, codex.TurnOptions{Model: "another-model"})
				case "conflicting-owners":
					prepare(boundCurrent, options)
					prepare(boundAncestor, options)
				}
			}
			if name == "compacted-ancestor" {
				got, err := w.client.SendWithOptions(ctx, boundCurrent, boundSendText, boundSendID, "fixture:compact", ancestorOptions)
				if err != nil || got != ancestorReceipt {
					t.Fatalf("compacted ancestor receipt changed: %+v %v", got, err)
				}
				w.mu.Lock()
				defer w.mu.Unlock()
				if r.inputs != 0 || r.pages != 0 {
					t.Fatalf("outer receipt performed native discovery or send: inputs=%d pages=%d", r.inputs, r.pages)
				}
				return
			}
			var logs bytes.Buffer
			lock := conversation.NewMutationLock()
			handler, err := conversation.NewHandler(conversation.Options{
				AllowedOrigins: []string{"https://fixture.test"}, Logger: log.New(&logs, "", 0),
				Resolver: conversation.ResolverFunc(func(context.Context, conversation.ResolveRequest) (conversation.Target, error) {
					return conversation.Target{Client: w.client, ThreadID: boundCurrent, Directory: w.cwd, MutationLock: lock,
						Capabilities: conversation.Capabilities{Send: true}}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/codex/conversations/example/message", strings.NewReader(
				`{"message":"`+boundSendText+`","clientUserMessageId":"`+boundSendID+`"}`)).WithContext(ctx)
			req.Header.Set("Origin", "https://fixture.test")
			out := httptest.NewRecorder()
			started := time.Now()
			handler.ServeHTTP(out, req)
			elapsed := time.Since(started)
			w.mu.Lock()
			defer w.mu.Unlock()
			if out.Code != scenario.status || r.inputs != scenario.inputs || len(w.queue) != queueBefore || !strings.Contains(logs.String(), scenario.errorText) {
				t.Fatalf("HTTP=%d inputs=%d queues=%d log=%q", out.Code, r.inputs, len(w.queue), logs.String())
			}
			if out.Code == http.StatusAccepted {
				var receipt codex.SendReceipt
				if err := json.Unmarshal(out.Body.Bytes(), &receipt); err != nil || receipt.ClientUserMessageID != boundSendID ||
					receipt.QueuedSubmissionID != queued.ID || (queued.ID == "" && (receipt.TurnID != "manual" || !receipt.Steered)) {
					t.Fatalf("unexpected exact receipt: %+v %v", receipt, err)
				}
			}
			if name == "fresh" {
				t.Logf("pages=%d metadata=%d native=%d first input=%v HTTP 202=%v", r.pages, r.metadata, r.inputs, r.inputAt.Sub(started).Round(time.Microsecond), elapsed.Round(time.Microsecond))
				pages := 20
				if warm {
					pages = 4
				}
				if r.pages != pages || r.metadata != 8 {
					t.Errorf("native identity reads: got %d item pages, %d metadata; want %d, 8", r.pages, r.metadata, pages)
				}
			}
		})
	}
}

func bindSendFixture(t *testing.T, w *retrySettingsWire) (string, codexproviders.State, codexproviders.BindingEvidence) {
	t.Helper()
	catalog := filepath.Join(w.client.RecoveryRoot, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"fixture","label":"Fixture","kind":"codex-lb","baseURL":"https://fixture.test/v1","tokenFile":"/unused"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	const name = "bound-send-fixture"
	t.Setenv("DEV_WORKSPACE_NAME", name)
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	manifest := fmt.Sprintf("schema: 6\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: root\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", w.scope.Socket)
	if err := os.WriteFile(filepath.Join(w.cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	w.client.PackageRoot = t.TempDir()
	w.client.HostProfile = w.client.PackageRoot
	contract := filepath.Join(w.client.PackageRoot, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(contract), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contract, []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.historicalThread, w.historicalRollout, w.historicalModel, w.historicalEffort = w.thread, w.rollout, w.model, w.effort
	w.thread, w.scope.Thread, w.rollout = boundCurrent, boundCurrent, filepath.Join(t.TempDir(), "current.jsonl")
	w.turn, w.status, w.loaded, w.provider = "manual", "inProgress", "active", "openai"
	w.writeRollout(w.turn)
	w.mu.Unlock()
	store := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
	if err := store.Update(t.Context(), "example", func(record *session.Recovery) error {
		record.ActiveThreads = []string{boundCurrent}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	key := codexproviders.BindingKey{Workspace: w.scope.Workspace, Slug: "example", Incarnation: strings.Repeat("a", 64), RootThreadID: boundAncestor, Member: "lead", OriginalThreadID: boundAncestor}
	state := codexproviders.State{Schema: 3, Workspace: name, Root: key.Workspace, Socket: w.scope.Socket, Active: "openai", BindingRevision: 2,
		Bindings: map[string]codexproviders.SessionBinding{"example": {RootThreadID: boundAncestor, Incarnation: key.Incarnation, Revision: 2,
			Conversations: map[string]codexproviders.ConversationBinding{boundAncestor: {Member: "lead", ThreadID: boundCurrent, Provider: "openai"}}}}}
	evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: "22222222-2222-4222-8222-222222222222", Workspace: name, Root: key.Workspace, Socket: w.scope.Socket,
		PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("d", 64),
		Participants: []codexproviders.BindingParticipant{{Key: key, OldThreadID: boundAncestor, NewThreadID: boundCurrent, OldProvider: "fixture", NewProvider: "openai"}}}
	path, err := codexproviders.StatePath(w.client.RecoveryRoot, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeBoundSendEvidence(t, path, state, evidence)
	return path, state, evidence
}

func writeBoundSendEvidence(t *testing.T, path string, state codexproviders.State, evidence codexproviders.BindingEvidence) {
	t.Helper()
	data := writeBoundSendJSON(t, filepath.Join(filepath.Dir(path), evidence.OperationID+".snapshot.json.evidence"), evidence)
	entry := state.Bindings["example"].Conversations[boundAncestor]
	entry.OperationID, entry.EvidenceDigest = evidence.OperationID, textHash(string(data))
	state.Bindings["example"].Conversations[boundAncestor] = entry
	writeBoundSendJSON(t, path, state)
}

func writeBoundSendJSON(t *testing.T, path string, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

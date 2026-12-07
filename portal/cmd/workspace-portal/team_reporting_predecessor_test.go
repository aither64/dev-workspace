//go:build live_switch_integration

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/coder/websocket"
)

type nativeReportingPredecessor struct {
	id, project, text, bootstrap, bootstrapTurn string
	receipt                                     codex.SendReceipt
	settings                                    codex.ThreadSettings
}

func nativeReportingNewPredecessor(
	ctx context.Context,
	client *codex.Client,
	cwd string,
	settings codex.ThreadSettings,
	label, text string,
	waitIdle func(string) error,
) (nativeReportingPredecessor, error) {
	fail := func(stage string, err error) (nativeReportingPredecessor, error) {
		return nativeReportingPredecessor{}, fmt.Errorf("predecessor %s %s: %w", label, stage, err)
	}
	project, err := client.CreateProject(ctx, "Native reporting upgrade "+label, "native-reporting-upgrade-"+label)
	if err != nil {
		return fail("project", err)
	}
	selected := settings
	selected.ProjectID = project.ID
	id, err := client.StartThreadWithSettings(ctx, cwd, map[string]string{}, selected)
	if err != nil {
		return fail("thread", err)
	}
	bootstrap := "native reporting bootstrap " + label
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	// A fresh thread has no durable rollout. Establish one direct first turn
	// before the ordinary receipt-bearing Send, whose contract resumes history.
	if err := client.Request(ctx, "turn/start", map[string]any{
		"threadId": id,
		"input":    []any{map[string]any{"type": "text", "text": bootstrap}},
		"model":    "gpt-5.5",
		"effort":   "low",
	}, &started); err != nil {
		return fail("bootstrap_request", err)
	}
	if started.Turn.ID == "" {
		return fail("bootstrap_receipt", errors.New("turn/start returned no turn"))
	}
	if err := waitIdle(id); err != nil {
		return fail("bootstrap_idle", err)
	}
	materialized, err := client.HistoryMaterialized(ctx, id, cwd)
	if err != nil {
		return fail("bootstrap_materialization", err)
	}
	if !materialized {
		return fail("bootstrap_materialization", errors.New("thread rollout is not materialized"))
	}
	if err := nativeReportingRequireHistory(ctx, client, id, bootstrap); err != nil {
		return fail("bootstrap_history", err)
	}
	if err := ctx.Err(); err != nil {
		return fail("before_receipt", err)
	}
	clientID := "native-reporting-upgrade-" + label + "-message"
	receipt, err := client.Send(ctx, id, text, clientID, "")
	if err != nil {
		return fail("receipt_send", err)
	}
	if err := waitIdle(id); err != nil {
		return fail("receipt_idle", err)
	}
	if receipt.TurnID == "" || receipt.TurnID == started.Turn.ID || receipt.ClientUserMessageID != clientID || receipt.QueuedSubmissionID != "" || receipt.Steered {
		return fail("receipt_identity", fmt.Errorf("unexpected receipt %+v", receipt))
	}
	if err := nativeReportingRequireHistory(ctx, client, id, bootstrap, text); err != nil {
		return fail("receipt_history", err)
	}
	return nativeReportingPredecessor{
		id: id, project: project.ID, text: text, bootstrap: bootstrap, bootstrapTurn: started.Turn.ID,
		receipt: receipt, settings: selected,
	}, nil
}

func nativeReportingRequireHistory(ctx context.Context, client *codex.Client, id string, expected ...string) error {
	transcript, err := client.ReadThread(ctx, id)
	if err != nil {
		return err
	}
	for _, text := range expected {
		count := 0
		for _, entry := range transcript.Entries {
			if entry.Text == text {
				count++
			}
		}
		if count != 1 {
			return fmt.Errorf("predecessor history %q occurs %d times in thread %s", text, count, id)
		}
	}
	return nil
}

type predecessorWireTurn struct {
	id, text, clientID string
}

type predecessorWireThread struct {
	id, cwd, project, rollout string
	model, provider, effort   string
	materialized, loaded      bool
	turns                     []predecessorWireTurn
	queue                     []codex.QueueEntry
}

type predecessorWire struct {
	mu              sync.Mutex
	dir             string
	projects        map[string]codex.ProjectMetadata
	threads         map[string]*predecessorWireThread
	methods         map[string][]string
	next            int
	failBootstrap   bool
	forgetBootstrap bool
	cancelBootstrap context.CancelFunc
}

func newPredecessorWire(t *testing.T) *predecessorWire {
	return &predecessorWire{
		dir: t.TempDir(), projects: make(map[string]codex.ProjectMetadata),
		threads: make(map[string]*predecessorWireThread), methods: make(map[string][]string),
	}
}

func (w *predecessorWire) appServer(t *testing.T) string {
	return threadCommandAppServer(t, func(connection *websocket.Conn) error {
		if err := threadCommandHandshake(connection); err != nil {
			return err
		}
		for {
			request, err := threadCommandReadObject(connection)
			if err != nil {
				if predecessorWireConnectionEnded(err) {
					return nil
				}
				return err
			}
			result, rpcCode, rpcMessage, err := w.request(request)
			if err != nil {
				return err
			}
			response := map[string]any{"id": request["id"], "result": result}
			if rpcCode != 0 {
				delete(response, "result")
				response["error"] = map[string]any{"code": rpcCode, "message": rpcMessage}
			}
			if err := threadCommandWriteObject(connection, response); err != nil {
				if predecessorWireConnectionEnded(err) {
					return nil
				}
				return err
			}
		}
	})
}

func (w *predecessorWire) request(request map[string]any) (any, int, string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	method, _ := request["method"].(string)
	params, _ := request["params"].(map[string]any)
	threadID, _ := params["threadId"].(string)
	if threadID != "" {
		w.methods[threadID] = append(w.methods[threadID], method)
	}
	thread := w.threads[threadID]
	switch method {
	case "project/create":
		w.next++
		id := fmt.Sprintf("project-%d", w.next)
		project := codex.ProjectMetadata{ID: id, Name: fmt.Sprint(params["name"])}
		w.projects[id] = project
		return map[string]any{"project": project}, 0, "", nil
	case "project/read":
		project := w.projects[fmt.Sprint(params["projectId"])]
		return map[string]any{"project": project}, 0, "", nil
	case "thread/start":
		w.next++
		id := fmt.Sprintf("thread-%d", w.next)
		project, _ := params["projectId"].(string)
		model, _ := params["model"].(string)
		provider, _ := params["modelProvider"].(string)
		config, _ := params["config"].(map[string]any)
		effort, _ := config["model_reasoning_effort"].(string)
		thread = &predecessorWireThread{
			id: id, cwd: fmt.Sprint(params["cwd"]), project: project,
			rollout: filepath.Join(w.dir, id+".jsonl"), model: model, provider: provider, effort: effort, loaded: true,
		}
		w.threads[id] = thread
		return map[string]any{"modelProvider": provider, "thread": map[string]any{"id": id, "cwd": thread.cwd, "projectId": project}}, 0, "", nil
	case "turn/start":
		if thread == nil {
			return nil, 0, "", errors.New("turn/start used unknown thread")
		}
		text := predecessorWireInputText(params["input"])
		clientID, _ := params["clientUserMessageId"].(string)
		if !thread.materialized {
			if w.failBootstrap {
				return nil, -32600, "synthetic bootstrap refusal", nil
			}
			if clientID != "" {
				return nil, -32600, "missing source rollout", nil
			}
			if w.cancelBootstrap != nil {
				w.cancelBootstrap()
			}
			if !w.forgetBootstrap {
				if err := os.WriteFile(thread.rollout, []byte("{}\n"), 0o600); err != nil {
					return nil, 0, "", err
				}
				thread.materialized = true
				thread.turns = append(thread.turns, predecessorWireTurn{id: thread.id + "-bootstrap", text: text})
			}
			return map[string]any{"modelProvider": thread.provider, "turn": map[string]any{"id": thread.id + "-bootstrap"}}, 0, "", nil
		}
		turnID := fmt.Sprintf("%s-turn-%d", thread.id, len(thread.turns)+1)
		thread.turns = append(thread.turns, predecessorWireTurn{id: turnID, text: text, clientID: clientID})
		return map[string]any{"modelProvider": thread.provider, "turn": map[string]any{"id": turnID}}, 0, "", nil
	case "thread/resume":
		if thread == nil || !thread.materialized {
			return nil, -32600, "missing source rollout", nil
		}
		thread.loaded = true
		return map[string]any{"modelProvider": thread.provider, "thread": map[string]any{"id": thread.id}}, 0, "", nil
	case "thread/settings/update":
		return map[string]any{"modelProvider": thread.provider}, 0, "", nil
	case "thread/read":
		if thread == nil {
			return nil, -32600, "thread not found", nil
		}
		return map[string]any{"modelProvider": thread.provider, "thread": w.threadMetadata(thread)}, 0, "", nil
	case "thread/turns/list":
		if thread == nil || !thread.materialized {
			return nil, -32600, "thread " + threadID + " is not materialized yet; thread/turns/list is unavailable before first user message", nil
		}
		turns := make([]any, 0, len(thread.turns))
		for index := len(thread.turns) - 1; index >= 0; index-- {
			turns = append(turns, predecessorWireTurnObject(thread.turns[index]))
		}
		return map[string]any{"modelProvider": thread.provider, "data": turns}, 0, "", nil
	case "thread/items/list":
		items := make([]any, 0, len(thread.turns))
		for index := len(thread.turns) - 1; index >= 0; index-- {
			turn := thread.turns[index]
			items = append(items, map[string]any{"turnId": turn.id, "item": predecessorWireItem(turn)})
		}
		return map[string]any{"modelProvider": thread.provider, "data": items}, 0, "", nil
	case "thread/unsubscribe":
		thread.loaded = false
		return map[string]any{"modelProvider": thread.provider}, 0, "", nil
	case "thread/loaded/list":
		loaded := make([]string, 0)
		for _, candidate := range w.threads {
			if candidate.loaded {
				loaded = append(loaded, candidate.id)
			}
		}
		slices.Sort(loaded)
		return map[string]any{"data": loaded}, 0, "", nil
	case "thread/queue/add":
		entry := codex.QueueEntry{ID: thread.id + "-queue-" + fmt.Sprint(len(thread.queue)+1), Text: predecessorWireInputText(params["input"]), ClientUserMessageID: fmt.Sprint(params["clientUserMessageId"])}
		thread.queue = append(thread.queue, entry)
		return map[string]any{"modelProvider": thread.provider, "queuedSubmission": map[string]any{"id": entry.ID, "input": []any{map[string]any{"type": "text", "text": entry.Text}}, "clientUserMessageId": entry.ClientUserMessageID}}, 0, "", nil
	case "thread/queue/list":
		data := make([]any, 0, len(thread.queue))
		for _, entry := range thread.queue {
			data = append(data, map[string]any{"id": entry.ID, "input": []any{map[string]any{"type": "text", "text": entry.Text}}, "clientUserMessageId": entry.ClientUserMessageID})
		}
		return map[string]any{"modelProvider": thread.provider, "data": data}, 0, "", nil
	default:
		return nil, 0, "", fmt.Errorf("unexpected predecessor App Server request %q", method)
	}
}

func predecessorWireConnectionEnded(err error) bool {
	return websocket.CloseStatus(err) != -1 || strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "broken pipe")
}

func (w *predecessorWire) threadMetadata(thread *predecessorWireThread) map[string]any {
	return map[string]any{
		"id": thread.id, "cwd": thread.cwd, "projectId": thread.project, "path": thread.rollout,
		"preview": "", "source": "vscode", "ephemeral": false, "historyMode": "paginated",
		"status": map[string]any{"type": "idle"}, "turns": []any{}, "model": thread.model,
		"reasoningEffort": thread.effort,
	}
}

func predecessorWireInputText(value any) string {
	items, _ := value.([]any)
	if len(items) == 0 {
		if maps, ok := value.([]map[string]any); ok && len(maps) > 0 {
			return fmt.Sprint(maps[0]["text"])
		}
		return ""
	}
	item, _ := items[0].(map[string]any)
	return fmt.Sprint(item["text"])
}

func predecessorWireItem(turn predecessorWireTurn) map[string]any {
	return map[string]any{
		"id": turn.id + "-item", "type": "userMessage", "clientId": turn.clientID,
		"content": []any{map[string]any{"type": "text", "text": turn.text}},
	}
}

func predecessorWireTurnObject(turn predecessorWireTurn) map[string]any {
	return map[string]any{"id": turn.id, "status": "completed", "items": []any{predecessorWireItem(turn)}}
}

func TestNativeReportingPredecessorSetup(t *testing.T) {
	t.Run("unmaterialized ordinary send is refused", func(t *testing.T) {
		wire := newPredecessorWire(t)
		client := codex.NewWithOptions(wire.appServer(t), codex.ClientOptions{
			SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite"),
		})
		defer client.Close()
		ctx := context.Background()
		project, err := client.CreateProject(ctx, "Unmaterialized predecessor", "unmaterialized-predecessor")
		if err != nil {
			t.Fatal(err)
		}
		id, err := client.StartThreadWithSettings(ctx, wire.dir, map[string]string{}, codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low", ProjectID: project.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Send(ctx, id, "receipt text", "unmaterialized-receipt", ""); err == nil {
			t.Fatal("ordinary Send accepted an unmaterialized predecessor")
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		methods := wire.methods[id]
		if !slices.Contains(methods, "thread/resume") || slices.Contains(methods, "turn/start") {
			t.Fatalf("unmaterialized send methods = %v", methods)
		}
	})

	t.Run("materialized receipts survive reconnect and held queue", func(t *testing.T) {
		wire := newPredecessorWire(t)
		socket := wire.appServer(t)
		receipts := t.TempDir()
		newClient := func() *codex.Client {
			return codex.NewWithOptions(socket, codex.ClientOptions{
				SubmissionDatabasePath: filepath.Join(receipts, "submissions.sqlite"),
				SubmissionLedgerPath:   filepath.Join(receipts, "predecessor.json"),
			})
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		client := newClient()
		defer func() {
			if client != nil {
				client.Close()
			}
		}()
		settings := codex.ThreadSettings{Model: "gpt-5.5", ModelProvider: "fixture", ReasoningEffort: "low", CollaborationMode: "default", Policy: codex.ThreadPolicy{Sandbox: "read-only"}}
		waitIdle := func(id string) error { return client.RequireThreadTurnsIdle(ctx, id) }
		predecessors := make([]nativeReportingPredecessor, 0, 3)
		for _, label := range []string{"member-zero", "member-one", "held"} {
			predecessor, err := nativeReportingNewPredecessor(ctx, client, wire.dir, settings, label, "distinct predecessor history "+label, waitIdle)
			if err != nil {
				t.Fatal(err)
			}
			predecessors = append(predecessors, predecessor)
		}
		held := predecessors[2]
		var ignored any
		if err := client.Request(ctx, "thread/unsubscribe", map[string]any{"threadId": held.id}, &ignored); err != nil {
			t.Fatal(err)
		}
		wantQueue := make([]codex.QueueEntry, 0, 2)
		for index, text := range []string{"held upgrade request first", "held upgrade request second"} {
			entry, err := client.Queue(ctx, held.id, text, fmt.Sprintf("native-reporting-held-%d", index))
			if err != nil {
				t.Fatal(err)
			}
			wantQueue = append(wantQueue, entry)
		}
		client.Close()
		client = newClient()
		for _, predecessor := range predecessors {
			if err := nativeReportingRequireHistory(ctx, client, predecessor.id, predecessor.bootstrap, predecessor.text); err != nil {
				t.Fatal(err)
			}
			receipt, found, err := client.ReconcileSend(ctx, predecessor.id, predecessor.text, predecessor.receipt.ClientUserMessageID, "")
			if err != nil || !found || receipt != predecessor.receipt {
				t.Fatalf("reconciled receipt = %+v, %v, %v; want %+v", receipt, found, err, predecessor.receipt)
			}
		}
		queue, err := client.ListQueue(ctx, held.id)
		if err != nil || !reflect.DeepEqual(queue, wantQueue) {
			t.Fatalf("held queue = %+v, %v; want %+v", queue, err, wantQueue)
		}
		loaded, err := client.LoadedThreadIDs(ctx)
		if err != nil || slices.Contains(loaded, held.id) {
			t.Fatalf("held thread loaded after observation: %v, %v", loaded, err)
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		for _, predecessor := range predecessors {
			methods := wire.methods[predecessor.id]
			firstResume := slices.Index(methods, "thread/resume")
			firstStart := slices.Index(methods, "turn/start")
			if firstStart < 0 || firstResume < 0 || firstStart > firstResume || strings.Count(strings.Join(methods, ","), "turn/start") != 2 {
				t.Fatalf("predecessor request order %s = %v", predecessor.id, methods)
			}
		}
		unsubscribe := slices.Index(wire.methods[held.id], "thread/unsubscribe")
		if unsubscribe < 0 || slices.Contains(wire.methods[held.id][unsubscribe+1:], "thread/resume") {
			t.Fatalf("held predecessor resumed after unsubscribe: %v", wire.methods[held.id])
		}
	})

	for _, testCase := range []struct {
		name, stage  string
		cancellation bool
		configure    func(*predecessorWire, context.CancelFunc)
	}{
		{name: "bootstrap RPC failure", stage: "bootstrap_request", configure: func(w *predecessorWire, _ context.CancelFunc) { w.failBootstrap = true }},
		{name: "missing persisted bootstrap", stage: "bootstrap_materialization", configure: func(w *predecessorWire, _ context.CancelFunc) { w.forgetBootstrap = true }},
		{name: "cancellation", cancellation: true, configure: func(w *predecessorWire, cancel context.CancelFunc) { w.cancelBootstrap = cancel }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			wire := newPredecessorWire(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			testCase.configure(wire, cancel)
			client := codex.NewWithOptions(wire.appServer(t), codex.ClientOptions{
				SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite"),
			})
			defer client.Close()
			_, err := nativeReportingNewPredecessor(ctx, client, wire.dir, codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "failure", "receipt text", func(id string) error {
				if wire.forgetBootstrap {
					return nil
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return client.RequireThreadTurnsIdle(ctx, id)
			})
			if testCase.cancellation && !errors.Is(err, context.Canceled) {
				t.Fatalf("setup error = %v, want context cancellation", err)
			}
			if !testCase.cancellation && (err == nil || !strings.Contains(err.Error(), testCase.stage)) {
				t.Fatalf("setup error = %v, want stage %s", err, testCase.stage)
			}
			wire.mu.Lock()
			defer wire.mu.Unlock()
			for _, methods := range wire.methods {
				if strings.Count(strings.Join(methods, ","), "turn/start") != 1 || slices.Contains(methods, "thread/resume") || slices.Contains(methods, "thread/queue/add") {
					t.Fatalf("failed setup performed later work: %v", methods)
				}
			}
		})
	}
}

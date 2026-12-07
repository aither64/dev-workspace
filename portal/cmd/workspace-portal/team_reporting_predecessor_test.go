//go:build live_switch_integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/coder/websocket"
)

type nativeReportingPredecessor struct {
	id, project, text, bootstrap, bootstrapTurn string
	receipt                                     codex.SendReceipt
	settings                                    codex.ThreadSettings
}

func nativeReportingForkThread(
	ctx context.Context,
	client *codex.Client,
	parent nativeReportingPredecessor,
	cwd string,
	environment map[string]string,
	policy codex.ThreadPolicy,
) (string, error) {
	// Resume intentionally supplies policy only. An ordinary fork is a new
	// configuration, so its already-validated parent selection must be explicit.
	return client.ForkThread(ctx, parent.id, cwd, environment, codex.ThreadSettings{
		Model: parent.settings.Model, ModelProvider: parent.settings.ModelProvider,
		ReasoningEffort: parent.settings.ReasoningEffort, Policy: policy,
	})
}

func nativeReportingNewPredecessor(
	ctx context.Context,
	client *codex.Client,
	barrier *nativeReportingCommitBarrier,
	cwd string,
	settings codex.ThreadSettings,
	label, text string,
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
	bootstrapArm, err := barrier.arm(id)
	if err != nil {
		return fail("bootstrap_arm", err)
	}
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
	if err := barrier.awaitCommittedTurn(ctx, client, bootstrapArm, started.Turn.ID, bootstrap, "", nil, 1); err != nil {
		return fail("bootstrap_commit", err)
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
	receiptArm, err := barrier.arm(id)
	if err != nil {
		return fail("receipt_arm", err)
	}
	receipt, err := client.Send(ctx, id, text, clientID, "")
	if err != nil {
		return fail("receipt_send", err)
	}
	if receipt.TurnID == "" || receipt.TurnID == started.Turn.ID || receipt.ClientUserMessageID != clientID || receipt.QueuedSubmissionID != "" || receipt.Steered {
		return fail("receipt_identity", fmt.Errorf("unexpected receipt %+v", receipt))
	}
	if err := barrier.awaitCommittedTurn(ctx, client, receiptArm, receipt.TurnID, text, clientID, &receipt, 1); err != nil {
		return fail("receipt_commit", err)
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

func nativeReportingRequireSavedPredecessor(
	ctx context.Context, client *codex.Client, threadID string, predecessor nativeReportingPredecessor,
) error {
	transcript, err := client.ReadThread(ctx, threadID)
	if err != nil {
		return err
	}
	if transcript.ThreadID != threadID {
		return fmt.Errorf("saved predecessor history returned thread %s, want %s", transcript.ThreadID, threadID)
	}
	bootstrapText, bootstrapTuple := 0, 0
	receiptText, receiptClient, receiptTuple := 0, 0, 0
	for _, entry := range transcript.Entries {
		if entry.Kind != "userMessage" {
			continue
		}
		if entry.Text == predecessor.bootstrap {
			bootstrapText++
		}
		if entry.TurnID == predecessor.bootstrapTurn && entry.TurnStatus == "completed" &&
			entry.Text == predecessor.bootstrap && entry.ClientUserMessageID == "" {
			bootstrapTuple++
		}
		if entry.Text == predecessor.text {
			receiptText++
		}
		if entry.ClientUserMessageID == predecessor.receipt.ClientUserMessageID {
			receiptClient++
		}
		if entry.TurnID == predecessor.receipt.TurnID && entry.TurnStatus == "completed" &&
			entry.Text == predecessor.text && entry.ClientUserMessageID == predecessor.receipt.ClientUserMessageID {
			receiptTuple++
		}
	}
	if bootstrapText != 1 || bootstrapTuple != 1 || receiptText != 1 || receiptClient != 1 || receiptTuple != 1 {
		return fmt.Errorf("saved predecessor tuple counts bootstrapText=%d bootstrap=%d receiptText=%d receiptClient=%d receipt=%d",
			bootstrapText, bootstrapTuple, receiptText, receiptClient, receiptTuple)
	}
	return nil
}

type predecessorWireTurn struct {
	id, text, clientID, status string
	missingUser                bool
}

type predecessorWireThread struct {
	id, cwd, project, rollout, forkedFrom  string
	model, provider, effort, collaboration string
	materialized, loaded                   bool
	revision                               int
	turns                                  []predecessorWireTurn
	queue                                  []codex.QueueEntry
}

type predecessorWireConnection struct {
	connection *websocket.Conn
	observer   bool
	mu         sync.Mutex
}

func (c *predecessorWireConnection) write(value any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return threadCommandWriteObject(c.connection, value)
}

type predecessorWire struct {
	mu                       sync.Mutex
	dir                      string
	projects                 map[string]codex.ProjectMetadata
	threads                  map[string]*predecessorWireThread
	methods                  map[string][]string
	connections              map[*websocket.Conn]*predecessorWireConnection
	next                     int
	failBootstrap            bool
	forgetBootstrap          bool
	cancelBootstrap          context.CancelFunc
	gateNextTurn             bool
	acceptedTurn             chan struct{}
	releaseTurn              chan struct{}
	committedTurn            chan struct{}
	eventsBeforeRPC          bool
	silentCommit             bool
	wrongTarget              bool
	wrongClient              bool
	duplicateTurn            bool
	missingUser              bool
	turnStatus               string
	forkDefaults             codex.ThreadSettings
	forkCalls                int
	forkParams               []map[string]any
	failFork                 bool
	revisionAcknowledgements chan nativeReportingRevisionAcknowledgement
}

func newPredecessorWire(t *testing.T) *predecessorWire {
	return &predecessorWire{
		dir: t.TempDir(), projects: make(map[string]codex.ProjectMetadata),
		threads: make(map[string]*predecessorWireThread), methods: make(map[string][]string),
		connections: make(map[*websocket.Conn]*predecessorWireConnection),
		forkDefaults: codex.ThreadSettings{
			Model: "server-default-model", ModelProvider: "server-default-provider",
			ReasoningEffort: "medium", CollaborationMode: "default",
		},
	}
}

func newPredecessorCommitBarrier(
	ctx context.Context, wire *predecessorWire, socket string,
) (*nativeReportingCommitBarrier, error) {
	barrier, err := newNativeReportingCommitBarrier(ctx, socket)
	if err != nil {
		return nil, err
	}
	acknowledgements := make(chan nativeReportingRevisionAcknowledgement, nativeReportingCommitEventLimit)
	if err := barrier.acknowledgeRevisions(acknowledgements); err != nil {
		barrier.close()
		return nil, err
	}
	wire.mu.Lock()
	wire.revisionAcknowledgements = acknowledgements
	wire.mu.Unlock()
	return barrier, nil
}

func (w *predecessorWire) awaitRevisionAcknowledgement(thread, revision string) error {
	w.mu.Lock()
	acknowledgements := w.revisionAcknowledgements
	w.mu.Unlock()
	if acknowledgements == nil {
		return nil
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case acknowledgement := <-acknowledgements:
			if acknowledgement.thread == thread && acknowledgement.revision == revision {
				return nil
			}
		case <-timer.C:
			return fmt.Errorf("commit observer did not acknowledge initial revision %s for %s", revision, thread)
		}
	}
}

func (w *predecessorWire) appServer(t *testing.T) string {
	return threadCommandAppServer(t, func(connection *websocket.Conn) error {
		request, err := threadCommandReadObject(connection)
		if err != nil {
			return err
		}
		params, _ := request["params"].(map[string]any)
		capabilities, _ := params["capabilities"].(map[string]any)
		clientInfo, _ := params["clientInfo"].(map[string]any)
		if request["method"] != "initialize" || capabilities["experimentalApi"] != true {
			return fmt.Errorf("invalid predecessor App Server initialization: %#v", request)
		}
		client := &predecessorWireConnection{connection: connection, observer: fmt.Sprint(clientInfo["name"]) == "dev-workspace-native-reporting-commit-observer"}
		if err := client.write(map[string]any{"id": request["id"], "result": map[string]any{"userAgent": "codex-cli/99.0.0"}}); err != nil {
			return err
		}
		initialized, err := threadCommandReadObject(connection)
		if err != nil {
			return err
		}
		if initialized["method"] != "initialized" {
			return fmt.Errorf("invalid predecessor initialized notification: %#v", initialized)
		}
		w.mu.Lock()
		w.connections[connection] = client
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			delete(w.connections, connection)
			w.mu.Unlock()
		}()
		for {
			request, err := threadCommandReadObject(connection)
			if err != nil {
				if predecessorWireConnectionEnded(err) {
					return nil
				}
				return err
			}
			if request["method"] == "turn/start" {
				if err := w.handleTurnStart(client, request); err != nil {
					if predecessorWireConnectionEnded(err) {
						return nil
					}
					return err
				}
				continue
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
			if request["method"] == "thread/start" && rpcCode == 0 {
				resultMap, _ := result.(map[string]any)
				threadMap, _ := resultMap["thread"].(map[string]any)
				if threadID := fmt.Sprint(threadMap["id"]); threadID != "" {
					const revision = "revision-0"
					if err := w.broadcast(predecessorWireReadStateNotification(threadID, revision)); err != nil {
						return err
					}
					if err := w.awaitRevisionAcknowledgement(threadID, revision); err != nil {
						return err
					}
				}
			}
			if err := client.write(response); err != nil {
				if predecessorWireConnectionEnded(err) {
					return nil
				}
				return err
			}
		}
	})
}

func (w *predecessorWire) handleTurnStart(client *predecessorWireConnection, request map[string]any) error {
	params, _ := request["params"].(map[string]any)
	threadID, _ := params["threadId"].(string)
	w.mu.Lock()
	w.methods[threadID] = append(w.methods[threadID], "turn/start")
	thread := w.threads[threadID]
	if thread == nil {
		w.mu.Unlock()
		return errors.New("turn/start used unknown thread")
	}
	text := predecessorWireInputText(params["input"])
	clientID, _ := params["clientUserMessageId"].(string)
	bootstrap := !thread.materialized
	if bootstrap && w.failBootstrap {
		w.mu.Unlock()
		return client.write(map[string]any{"id": request["id"], "error": map[string]any{"code": -32600, "message": "synthetic bootstrap refusal"}})
	}
	if bootstrap && clientID != "" {
		w.mu.Unlock()
		return client.write(map[string]any{"id": request["id"], "error": map[string]any{"code": -32600, "message": "missing source rollout"}})
	}
	turnID := threadID + "-bootstrap"
	if !bootstrap {
		turnID = fmt.Sprintf("%s-turn-%d", threadID, len(thread.turns)+1)
	}
	gate, accepted, release, committed := w.gateNextTurn, w.acceptedTurn, w.releaseTurn, w.committedTurn
	early := w.eventsBeforeRPC
	w.gateNextTurn, w.eventsBeforeRPC = false, false
	w.acceptedTurn, w.releaseTurn, w.committedTurn = nil, nil, nil
	if !gate {
		accepted, release, committed = nil, nil, nil
	}
	forget, cancel := w.forgetBootstrap && bootstrap, w.cancelBootstrap
	wrongTarget, wrongClient, duplicate := w.wrongTarget, w.wrongClient, w.duplicateTurn
	missingUser, turnStatus := w.missingUser, w.turnStatus
	silentCommit := w.silentCommit
	w.wrongTarget, w.wrongClient, w.duplicateTurn = false, false, false
	w.missingUser, w.turnStatus = false, ""
	w.silentCommit = false
	w.mu.Unlock()

	// An idle notification without a newly published read-state revision is not
	// evidence for this turn. Every real commit below publishes both boundaries.
	if err := w.broadcast(predecessorWireStatusNotification(threadID, "idle")); err != nil {
		return err
	}
	commit := func() error {
		w.mu.Lock()
		thread := w.threads[threadID]
		if thread == nil {
			w.mu.Unlock()
			return errors.New("turn thread disappeared before commit")
		}
		if bootstrap && !forget {
			if err := os.WriteFile(thread.rollout, predecessorWireSettingsRecord(thread), 0o600); err != nil {
				w.mu.Unlock()
				return err
			}
			thread.materialized = true
		}
		if !forget {
			committedID, committedClient := turnID, clientID
			if wrongTarget {
				committedID += "-wrong"
			}
			if wrongClient {
				committedClient += "-wrong"
			}
			turn := predecessorWireTurn{id: committedID, text: text, clientID: committedClient, status: turnStatus, missingUser: missingUser}
			thread.turns = append(thread.turns, turn)
			if duplicate {
				thread.turns = append(thread.turns, turn)
			}
		}
		thread.revision++
		revision := fmt.Sprintf("revision-%d", thread.revision)
		w.mu.Unlock()
		if committed != nil {
			close(committed)
		}
		if silentCommit {
			return nil
		}
		if err := w.broadcast(predecessorWireReadStateNotification(threadID, revision)); err != nil {
			return err
		}
		return w.broadcast(predecessorWireStatusNotification(threadID, "idle"))
	}
	response := map[string]any{"id": request["id"], "result": map[string]any{"modelProvider": thread.provider, "turn": map[string]any{"id": turnID}}}
	if early {
		if err := commit(); err != nil {
			return err
		}
	}
	if err := client.write(response); err != nil {
		return err
	}
	if cancel != nil {
		cancel()
	}
	if accepted != nil {
		close(accepted)
	}
	if gate && release != nil {
		<-release
	}
	if !early {
		return commit()
	}
	return nil
}

func predecessorWireSettingsRecord(thread *predecessorWireThread) []byte {
	record, err := json.Marshal(map[string]any{
		"type": "event_msg",
		"payload": map[string]any{
			"type":      "thread_settings_applied",
			"thread_id": thread.id,
			"thread_settings": map[string]any{
				"model": thread.model, "model_provider_id": thread.provider,
				"reasoning_effort": thread.effort,
				"collaboration_mode": map[string]any{
					"mode":     thread.collaboration,
					"settings": map[string]any{"model": thread.model, "reasoning_effort": thread.effort},
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return append(record, '\n')
}

func predecessorWireReadStateNotification(thread, revision string) map[string]any {
	return map[string]any{"method": "thread/readState/changed", "params": map[string]any{
		"threadId": thread, "readState": map[string]any{"revision": revision, "firstUnread": nil},
	}}
}

func predecessorWireStatusNotification(thread, status string) map[string]any {
	return map[string]any{"method": "thread/status/changed", "params": map[string]any{
		"threadId": thread, "status": map[string]any{"type": status},
	}}
}

func (w *predecessorWire) broadcast(value any) error {
	w.mu.Lock()
	connections := make([]*predecessorWireConnection, 0, len(w.connections))
	for _, connection := range w.connections {
		connections = append(connections, connection)
	}
	w.mu.Unlock()
	for _, connection := range connections {
		if err := connection.write(value); err != nil && !predecessorWireConnectionEnded(err) {
			return err
		}
	}
	return nil
}

func (w *predecessorWire) closeObserver() bool {
	w.mu.Lock()
	var observer *predecessorWireConnection
	for _, connection := range w.connections {
		if connection.observer {
			observer = connection
			break
		}
	}
	w.mu.Unlock()
	if observer == nil {
		return false
	}
	observer.connection.CloseNow()
	return true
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
			rollout: filepath.Join(w.dir, id+".jsonl"), model: model, provider: provider, effort: effort,
			collaboration: "default", loaded: true,
		}
		w.threads[id] = thread
		return map[string]any{"modelProvider": provider, "thread": map[string]any{"id": id, "cwd": thread.cwd, "projectId": project}}, 0, "", nil
	case "thread/fork":
		w.forkCalls++
		w.forkParams = append(w.forkParams, params)
		if w.failFork {
			return nil, -32600, "synthetic fork refusal", nil
		}
		if thread == nil || !thread.materialized {
			return nil, -32600, "missing source rollout", nil
		}
		w.next++
		id := fmt.Sprintf("thread-%d", w.next)
		config, _ := params["config"].(map[string]any)
		model, _ := params["model"].(string)
		provider, _ := params["modelProvider"].(string)
		effort, _ := config["model_reasoning_effort"].(string)
		if model == "" {
			model = w.forkDefaults.Model
		}
		if provider == "" {
			provider = w.forkDefaults.ModelProvider
		}
		if effort == "" {
			effort = w.forkDefaults.ReasoningEffort
		}
		collaboration := w.forkDefaults.CollaborationMode
		if collaboration == "" {
			collaboration = "default"
		}
		child := &predecessorWireThread{
			id: id, cwd: fmt.Sprint(params["cwd"]), project: thread.project,
			rollout: filepath.Join(w.dir, id+".jsonl"), forkedFrom: thread.id,
			model: model, provider: provider, effort: effort, collaboration: collaboration,
			materialized: true, loaded: true, revision: thread.revision,
			turns: append([]predecessorWireTurn(nil), thread.turns...),
		}
		prefix, err := os.ReadFile(thread.rollout)
		if err != nil {
			return nil, 0, "", err
		}
		if err := os.WriteFile(child.rollout, append(prefix, predecessorWireSettingsRecord(child)...), 0o600); err != nil {
			return nil, 0, "", err
		}
		w.threads[id] = child
		return map[string]any{"modelProvider": provider, "thread": map[string]any{
			"id": id, "cwd": child.cwd, "forkedFromId": thread.id,
		}}, 0, "", nil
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
		limit := len(thread.turns)
		if requested, ok := params["limit"].(float64); ok && requested >= 0 && int(requested) < limit {
			limit = int(requested)
		}
		turns := make([]any, 0, limit)
		for index := len(thread.turns) - 1; index >= 0 && len(turns) < limit; index-- {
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
	return websocket.CloseStatus(err) != -1 || strings.Contains(err.Error(), "EOF") ||
		strings.Contains(err.Error(), "broken pipe") || strings.Contains(err.Error(), "connection reset by peer") ||
		strings.Contains(err.Error(), "use of closed network connection")
}

func (w *predecessorWire) threadMetadata(thread *predecessorWireThread) map[string]any {
	return map[string]any{
		"id": thread.id, "cwd": thread.cwd, "projectId": thread.project, "path": thread.rollout,
		"forkedFromId": thread.forkedFrom,
		"preview":      "", "source": "vscode", "ephemeral": false, "historyMode": "paginated",
		"status": map[string]any{"type": "idle"}, "turns": []any{}, "model": thread.model,
		"modelProvider": thread.provider, "reasoningEffort": thread.effort,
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
	status := turn.status
	if status == "" {
		status = "completed"
	}
	items := []any{predecessorWireItem(turn)}
	if turn.missingUser {
		items = []any{}
	}
	return map[string]any{"id": turn.id, "status": status, "items": items}
}

func TestNativeReportingForkSettings(t *testing.T) {
	settings := codex.ThreadSettings{
		Model: "gpt-5.5", ModelProvider: "fixture", ReasoningEffort: "low",
		CollaborationMode: "default", Policy: codex.ThreadPolicy{Sandbox: "read-only"},
	}
	newFixture := func(t *testing.T) (*predecessorWire, string, *nativeReportingCommitBarrier, *codex.Client, nativeReportingPredecessor) {
		t.Helper()
		wire := newPredecessorWire(t)
		socket := wire.appServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(barrier.close)
		receipts := filepath.Join(t.TempDir(), "submissions.sqlite")
		client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: receipts})
		t.Cleanup(client.Close)
		parent, err := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, settings, "fork-parent", "fork parent receipt")
		if err != nil {
			t.Fatal(err)
		}
		return wire, receipts, barrier, client, parent
	}
	requireChild := func(t *testing.T, ctx context.Context, client *codex.Client, child string, parent nativeReportingPredecessor) {
		t.Helper()
		var response struct {
			Thread struct {
				ID, Cwd, ForkedFromID, Model, ModelProvider, ReasoningEffort string
				Path                                                         *string `json:"path"`
			} `json:"thread"`
		}
		if err := client.Request(ctx, "thread/read", map[string]any{"threadId": child, "excludeTurns": true}, &response); err != nil {
			t.Fatal(err)
		}
		thread := response.Thread
		if thread.ID != child || thread.Cwd == "" || thread.ForkedFromID != parent.id ||
			thread.Model != parent.settings.Model || thread.ModelProvider != parent.settings.ModelProvider ||
			thread.ReasoningEffort != parent.settings.ReasoningEffort || thread.Path == nil {
			t.Fatalf("fork identity/settings = %+v, parent=%+v", thread, parent)
		}
		if err := nativeReportingRequireSavedForkSettings(*thread.Path, child, parent.settings); err != nil {
			t.Fatal(err)
		}
		if err := nativeReportingRequireSavedPredecessor(ctx, client, child, parent); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("explicit saved selection survives fork and reconnect", func(t *testing.T) {
		wire, receipts, _, client, parent := newFixture(t)
		ctx := context.Background()
		child, err := nativeReportingForkThread(ctx, client, parent, wire.dir, map[string]string{}, settings.Policy)
		if err != nil {
			t.Fatal(err)
		}
		requireChild(t, ctx, client, child, parent)
		client.Close()
		client = codex.NewWithOptions(wire.appServer(t), codex.ClientOptions{SubmissionDatabasePath: receipts})
		defer client.Close()
		requireChild(t, ctx, client, child, parent)

		wire.mu.Lock()
		defer wire.mu.Unlock()
		if wire.forkCalls != 1 || len(wire.forkParams) != 1 {
			t.Fatalf("fork calls = %d params=%d", wire.forkCalls, len(wire.forkParams))
		}
		params := wire.forkParams[0]
		config, _ := params["config"].(map[string]any)
		if params["threadId"] != parent.id || params["cwd"] != wire.dir || params["model"] != settings.Model ||
			params["modelProvider"] != settings.ModelProvider || params["sandbox"] != "read-only" ||
			params["excludeTurns"] != true || params["deferGoalContinuation"] != true ||
			config["model_reasoning_effort"] != settings.ReasoningEffort {
			t.Fatalf("fork request = %#v", params)
		}
		if _, ok := params["projectId"]; ok {
			t.Fatalf("fork request copied parent project: %#v", params)
		}
		if slices.Contains(wire.methods[child], "thread/settings/update") || slices.Contains(wire.methods[child], "turn/start") {
			t.Fatalf("fork was repaired after creation: %v", wire.methods[child])
		}
		parentThread := wire.threads[parent.id]
		if parentThread.model != settings.Model || parentThread.provider != settings.ModelProvider ||
			parentThread.effort != settings.ReasoningEffort || len(parentThread.turns) != 2 {
			t.Fatalf("fork changed source thread: %+v", parentThread)
		}
	})

	t.Run("policy only fork uses independent defaults", func(t *testing.T) {
		wire, _, _, client, parent := newFixture(t)
		ctx := context.Background()
		child, err := client.ForkThread(ctx, parent.id, wire.dir, map[string]string{}, codex.ThreadSettings{Policy: settings.Policy})
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Thread struct {
				Model, ModelProvider, ReasoningEffort string
				Path                                  *string `json:"path"`
			} `json:"thread"`
		}
		if err := client.Request(ctx, "thread/read", map[string]any{"threadId": child, "excludeTurns": true}, &response); err != nil {
			t.Fatal(err)
		}
		if response.Thread.Model != wire.forkDefaults.Model || response.Thread.ModelProvider != wire.forkDefaults.ModelProvider ||
			response.Thread.ReasoningEffort != wire.forkDefaults.ReasoningEffort {
			t.Fatalf("policy-only fork settings = %+v", response.Thread)
		}
		if response.Thread.Path == nil || nativeReportingRequireSavedForkSettings(*response.Thread.Path, child, parent.settings) == nil {
			t.Fatal("policy-only fork passed the parent saved-selection proof")
		}
	})

	t.Run("child owned snapshot is strict", func(t *testing.T) {
		record := func(owner string, mutate func(map[string]any)) []byte {
			snapshot := map[string]any{
				"model": settings.Model, "model_provider_id": settings.ModelProvider,
				"reasoning_effort": settings.ReasoningEffort,
				"collaboration_mode": map[string]any{
					"mode":     settings.CollaborationMode,
					"settings": map[string]any{"model": settings.Model, "reasoning_effort": settings.ReasoningEffort},
				},
			}
			if mutate != nil {
				mutate(snapshot)
			}
			encoded, err := json.Marshal(map[string]any{"type": "event_msg", "payload": map[string]any{
				"type": "thread_settings_applied", "thread_id": owner, "thread_settings": snapshot,
			}})
			if err != nil {
				t.Fatal(err)
			}
			return append(encoded, '\n')
		}
		changedEffort := func(snapshot map[string]any) { snapshot["reasoning_effort"] = "medium" }
		for _, testCase := range []struct {
			name    string
			records []byte
			ok      bool
		}{
			{name: "matching", records: record("child", nil), ok: true},
			{name: "copied parent only", records: record("parent", nil)},
			{name: "wrong owner", records: record("other-child", nil)},
			{name: "missing effort", records: record("child", func(snapshot map[string]any) { delete(snapshot, "reasoning_effort") })},
			{name: "null effort", records: record("child", func(snapshot map[string]any) { snapshot["reasoning_effort"] = nil })},
			{name: "changed effort", records: record("child", changedEffort)},
			{name: "model mismatch", records: record("child", func(snapshot map[string]any) { snapshot["model"] = "other" })},
			{name: "provider mismatch", records: record("child", func(snapshot map[string]any) { snapshot["model_provider_id"] = "other" })},
			{name: "latest child record wins", records: append(record("child", nil), record("child", changedEffort)...)},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "rollout.jsonl")
				if err := os.WriteFile(path, testCase.records, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := nativeReportingRequireSavedForkSettings(path, "child", settings); (err == nil) != testCase.ok {
					t.Fatalf("saved settings proof error = %v, want success=%v", err, testCase.ok)
				}
			})
		}
	})

	t.Run("cancellation and RPC refusal do not retry", func(t *testing.T) {
		wire, _, _, client, parent := newFixture(t)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := nativeReportingForkThread(canceled, client, parent, wire.dir, map[string]string{}, settings.Policy); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled fork error = %v", err)
		}
		wire.mu.Lock()
		if wire.forkCalls != 0 {
			wire.mu.Unlock()
			t.Fatalf("canceled fork calls = %d", wire.forkCalls)
		}
		wire.failFork = true
		beforeThreads := len(wire.threads)
		wire.mu.Unlock()
		if _, err := nativeReportingForkThread(context.Background(), client, parent, wire.dir, map[string]string{}, settings.Policy); err == nil {
			t.Fatal("synthetic fork refusal was accepted")
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		if wire.forkCalls != 1 || len(wire.threads) != beforeThreads {
			t.Fatalf("refused fork calls=%d threads=%d want=%d", wire.forkCalls, len(wire.threads), beforeThreads)
		}
	})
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
		barrier, err := newPredecessorCommitBarrier(context.Background(), wire, socket)
		if err != nil {
			t.Fatal(err)
		}
		defer barrier.close()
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
		predecessors := make([]nativeReportingPredecessor, 0, 3)
		for _, label := range []string{"member-zero", "member-one", "held"} {
			var predecessor nativeReportingPredecessor
			var err error
			if label == "member-zero" {
				wire.eventsBeforeRPC = true
				predecessor, err = nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, settings, label, "distinct predecessor history "+label)
			} else if label == "member-one" {
				for {
					select {
					case <-barrier.waiting:
						continue
					default:
					}
					break
				}
				accepted, release := make(chan struct{}), make(chan struct{})
				wire.mu.Lock()
				wire.gateNextTurn, wire.acceptedTurn, wire.releaseTurn = true, accepted, release
				wire.mu.Unlock()
				type predecessorResult struct {
					predecessor nativeReportingPredecessor
					err         error
				}
				result := make(chan predecessorResult, 1)
				go func() {
					value, setupErr := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, settings, label, "distinct predecessor history "+label)
					result <- predecessorResult{value, setupErr}
				}()
				<-accepted
				arm := <-barrier.waiting
				if arm.revision == "" {
					t.Fatal("initial read-state revision was not acknowledged before commit-barrier arm")
				}
				wire.mu.Lock()
				methods := append([]string(nil), wire.methods[arm.thread]...)
				connections, observers := len(wire.connections), 0
				for _, connection := range wire.connections {
					if connection.observer {
						observers++
					}
				}
				wire.mu.Unlock()
				if slices.Contains(methods, "thread/read") || slices.Contains(methods, "thread/turns/list") {
					t.Fatalf("generic idle advanced commit barrier: %v", methods)
				}
				if connections != 2 || observers != 1 {
					t.Fatalf("commit fixture connections = %d observers=%d, want two initialized clients and one observer", connections, observers)
				}
				for _, notification := range []map[string]any{
					predecessorWireReadStateNotification("wrong-thread", "revision-99"),
					predecessorWireStatusNotification("wrong-thread", "idle"),
					predecessorWireReadStateNotification(arm.thread, arm.revision),
					predecessorWireReadStateNotification(arm.thread, arm.revision),
					predecessorWireStatusNotification(arm.thread, "idle"),
				} {
					if err := wire.broadcast(notification); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case completed := <-result:
					t.Fatalf("old, duplicate, or wrong-thread event completed predecessor: %+v", completed)
				default:
				}
				close(release)
				completed := <-result
				predecessor, err = completed.predecessor, completed.err
			} else {
				predecessor, err = nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, settings, label, "distinct predecessor history "+label)
			}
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
			if err := nativeReportingRequireSavedPredecessor(ctx, client, predecessor.id, predecessor); err != nil {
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

	t.Run("repeated direct report text binds each returned turn", func(t *testing.T) {
		wire := newPredecessorWire(t)
		socket := wire.appServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
		if err != nil {
			t.Fatal(err)
		}
		defer barrier.close()
		client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite")})
		defer client.Close()
		predecessor, err := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir,
			codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "repeat", "unique receipt text")
		if err != nil {
			t.Fatal(err)
		}
		text := "send-report " + strings.Repeat("1", 32)
		seed := func() string {
			t.Helper()
			arm, err := barrier.arm(predecessor.id)
			if err != nil {
				t.Fatal(err)
			}
			var started struct {
				Turn struct {
					ID string `json:"id"`
				} `json:"turn"`
			}
			if err := client.Request(ctx, "turn/start", map[string]any{
				"threadId": predecessor.id, "input": []any{map[string]any{"type": "text", "text": text}},
				"model": "gpt-5.5", "effort": "low",
			}, &started); err != nil {
				t.Fatal(err)
			}
			if err := barrier.awaitCommittedTurn(ctx, client, arm, started.Turn.ID, text, "", nil, 0); err != nil {
				t.Fatal(err)
			}
			return started.Turn.ID
		}
		first, second := seed(), seed()
		if first == "" || second == "" || first == second {
			t.Fatalf("repeated report turn identities = %q, %q", first, second)
		}
		transcript, err := client.ReadThread(ctx, predecessor.id)
		if err != nil {
			t.Fatal(err)
		}
		turns := make(map[string]bool)
		for _, entry := range transcript.Entries {
			if entry.Kind == "userMessage" && entry.Text == text && entry.TurnStatus == "completed" {
				turns[entry.TurnID] = true
			}
		}
		if len(turns) != 2 || !turns[first] || !turns[second] {
			t.Fatalf("repeated report history turns = %v, want %s and %s", turns, first, second)
		}
	})

	t.Run("saved predecessor rejects rewritten native identities", func(t *testing.T) {
		wire := newPredecessorWire(t)
		socket := wire.appServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
		if err != nil {
			t.Fatal(err)
		}
		defer barrier.close()
		client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite")})
		defer client.Close()
		predecessor, err := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir,
			codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "rewritten", "preserved receipt text")
		if err != nil {
			t.Fatal(err)
		}
		wire.mu.Lock()
		thread := wire.threads[predecessor.id]
		for index := range thread.turns {
			turn := &thread.turns[index]
			switch turn.id {
			case predecessor.bootstrapTurn:
				turn.id += "-rewritten"
			case predecessor.receipt.TurnID:
				turn.id += "-rewritten"
				turn.clientID += "-rewritten"
			}
		}
		beforeRead := strings.Count(strings.Join(wire.methods[predecessor.id], ","), "thread/read")
		beforeTurns := strings.Count(strings.Join(wire.methods[predecessor.id], ","), "thread/turns/list")
		wire.mu.Unlock()
		if err := nativeReportingRequireSavedPredecessor(ctx, client, predecessor.id, predecessor); err == nil {
			t.Fatal("rewritten native turn and client identities were accepted")
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		methods := strings.Join(wire.methods[predecessor.id], ",")
		if strings.Count(methods, "thread/read") != beforeRead+1 || strings.Count(methods, "thread/turns/list") != beforeTurns+1 {
			t.Fatalf("saved tuple validator native reads = %v", wire.methods[predecessor.id])
		}
	})

	for _, testCase := range []struct {
		name      string
		configure func(*predecessorWire)
	}{
		{name: "committed wrong target", configure: func(w *predecessorWire) { w.wrongTarget = true }},
		{name: "committed wrong client", configure: func(w *predecessorWire) { w.wrongClient = true }},
		{name: "committed duplicate user", configure: func(w *predecessorWire) { w.duplicateTurn = true }},
		{name: "committed missing user", configure: func(w *predecessorWire) { w.missingUser = true }},
		{name: "committed failed turn", configure: func(w *predecessorWire) { w.turnStatus = "failed" }},
		{name: "committed interrupted turn", configure: func(w *predecessorWire) { w.turnStatus = "interrupted" }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			wire := newPredecessorWire(t)
			testCase.configure(wire)
			socket := wire.appServer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
			if err != nil {
				t.Fatal(err)
			}
			defer barrier.close()
			client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite")})
			defer client.Close()
			_, err = nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "invalid", "receipt text")
			if err == nil || !strings.Contains(err.Error(), "bootstrap_commit") {
				t.Fatalf("committed invalid turn error = %v", err)
			}
			wire.mu.Lock()
			defer wire.mu.Unlock()
			for _, methods := range wire.methods {
				if strings.Count(strings.Join(methods, ","), "turn/start") != 1 || slices.Contains(methods, "thread/resume") || slices.Contains(methods, "thread/queue/add") {
					t.Fatalf("invalid committed turn performed later work: %v", methods)
				}
			}
		})
	}

	t.Run("observer coverage failures stop before reads", func(t *testing.T) {
		for _, mode := range []string{"cancellation", "disconnect", "generation"} {
			t.Run(mode, func(t *testing.T) {
				wire := newPredecessorWire(t)
				socket := wire.appServer(t)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
				if err != nil {
					t.Fatal(err)
				}
				defer barrier.close()
				client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite")})
				defer client.Close()
				arm, err := barrier.arm("unread-thread")
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "cancellation":
					cancel()
				case "disconnect":
					if !wire.closeObserver() {
						t.Fatal("observer connection unavailable")
					}
				case "generation":
					barrier.observe(codex.ObserverEvent{Kind: codex.ObserverConnected, Generation: arm.generation + 1, Sequence: arm.sequence + 1})
				}
				err = barrier.awaitCommittedTurn(ctx, client, arm, "unread-turn", "unread text", "", nil, 0)
				if err == nil {
					t.Fatal("observer coverage loss accepted")
				}
				wire.mu.Lock()
				defer wire.mu.Unlock()
				if len(wire.methods[arm.thread]) != 0 {
					t.Fatalf("coverage failure performed native reads: %v", wire.methods[arm.thread])
				}
			})
		}
	})

	t.Run("missing publication stops without another read or submit", func(t *testing.T) {
		wire := newPredecessorWire(t)
		socket := wire.appServer(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		barrier, err := newPredecessorCommitBarrier(ctx, wire, socket)
		if err != nil {
			t.Fatal(err)
		}
		defer barrier.close()
		client := codex.NewWithOptions(socket, codex.ClientOptions{SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite")})
		defer client.Close()
		accepted, release, committed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		wire.mu.Lock()
		wire.gateNextTurn, wire.acceptedTurn, wire.releaseTurn, wire.committedTurn = true, accepted, release, committed
		wire.silentCommit = true
		wire.mu.Unlock()
		result := make(chan error, 1)
		go func() {
			_, setupErr := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "missing-publication", "receipt text")
			result <- setupErr
		}()
		<-accepted
		arm := <-barrier.waiting
		close(release)
		<-committed
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("missing publication error = %v, want cancellation", err)
		}
		wire.mu.Lock()
		defer wire.mu.Unlock()
		methods := wire.methods[arm.thread]
		if strings.Count(strings.Join(methods, ","), "turn/start") != 1 || slices.Contains(methods, "thread/read") || slices.Contains(methods, "thread/turns/list") {
			t.Fatalf("missing publication performed another read or submit: %v", methods)
		}
	})

	for _, testCase := range []struct {
		name, stage  string
		cancellation bool
		configure    func(*predecessorWire, context.CancelFunc)
	}{
		{name: "bootstrap RPC failure", stage: "bootstrap_request", configure: func(w *predecessorWire, _ context.CancelFunc) { w.failBootstrap = true }},
		{name: "missing persisted bootstrap", stage: "bootstrap_commit", configure: func(w *predecessorWire, _ context.CancelFunc) { w.forgetBootstrap = true }},
		{name: "cancellation", cancellation: true, configure: func(w *predecessorWire, cancel context.CancelFunc) { w.cancelBootstrap = cancel }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			wire := newPredecessorWire(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			testCase.configure(wire, cancel)
			socket := wire.appServer(t)
			barrier, barrierErr := newPredecessorCommitBarrier(ctx, wire, socket)
			if barrierErr != nil {
				t.Fatal(barrierErr)
			}
			defer barrier.close()
			client := codex.NewWithOptions(socket, codex.ClientOptions{
				SubmissionDatabasePath: filepath.Join(t.TempDir(), "submissions.sqlite"),
			})
			defer client.Close()
			_, err := nativeReportingNewPredecessor(ctx, client, barrier, wire.dir, codex.ThreadSettings{Model: "gpt-5.5", ReasoningEffort: "low"}, "failure", "receipt text")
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

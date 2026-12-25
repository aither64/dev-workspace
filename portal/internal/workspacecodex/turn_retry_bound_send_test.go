package workspacecodex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	firstUseID              string
	firstUseIdle            bool
	history                 map[string][]any
	discoveryRollouts       map[string]string
	discoveryMetadata       map[string]int
	discoveryMetadataDelay  time.Duration
	discoveryConn           *websocket.Conn
	onDiscoveryPage         func(string)
}

// The settings fixture provides native metadata, lifecycle and the existing
// queue store. Add descending per-target pages and record the actual input RPC.
func (r *boundSendWire) serve(w *retrySettingsWire, conn *websocket.Conn) error {
	defer conn.CloseNow()
	if err := handshake(conn); err != nil {
		return err
	}
	w.mu.Lock()
	r.discoveryConn = conn
	w.mu.Unlock()
	for {
		req, err := readObject(conn)
		if err != nil {
			return nil
		}
		w.mu.Lock()
		result, failure, notify := r.reply(w, req)
		w.mu.Unlock()
		if req["method"] == "thread/items/list" && r.onDiscoveryPage != nil {
			params, _ := req["params"].(map[string]any)
			cursor, _ := params["cursor"].(string)
			r.onDiscoveryPage(cursor)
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

func (r *boundSendWire) reply(w *retrySettingsWire, req map[string]any) (any, string, any) {
	params, _ := req["params"].(map[string]any)
	thread, _ := params["threadId"].(string)
	switch req["method"] {
	case "thread/read":
		if params["includeTurns"] == false {
			r.metadata++
			if path := r.discoveryRollouts[thread]; path != "" {
				r.discoveryMetadata[thread]++
				time.Sleep(r.discoveryMetadataDelay)
				return map[string]any{"thread": map[string]any{
					"id": thread, "cwd": w.cwd, "path": path, "source": "vscode",
					"createdAt": 1, "historyMode": "persisted",
				}}, "", nil
			}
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
		expectedID := boundSendID
		if r.firstUseID != "" {
			expectedID = r.firstUseID
		}
		if thread != w.thread || params["expectedTurnId"] != w.turn || text != boundSendText || id != expectedID {
			w.t.Errorf("native input left its fixture identity: thread=%v id=%v", thread, id)
		}
		return map[string]any{"turnId": w.turn}, "", nil
	case "turn/start":
		r.inputs++
		r.inputAt = time.Now()
		if r.firstUseIdle {
			if params["clientUserMessageId"] != r.firstUseID {
				w.t.Error("idle first use left its fixture identity")
			}
			return w.reply(req)
		}
		w.t.Error("ordinary fixture unexpectedly started an idle turn")
	}
	return w.reply(req)
}

func TestBoundDiscoverySDKEntryWhileQueueHeld(t *testing.T) {
	for _, mode := range []string{"release after cutoff", "hold through finish"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			firstPage := make(chan struct{})
			releasePage := make(chan struct{})
			release := sync.OnceFunc(func() { close(releasePage) })

			type pageRequest struct {
				cursor string
				at     time.Time
			}
			var requests []pageRequest
			var requestsMu sync.Mutex
			wire := &boundSendWire{onDiscoveryPage: func(cursor string) {
				requestsMu.Lock()
				requests = append(requests, pageRequest{cursor, time.Now()})
				first := len(requests) == 1
				requestsMu.Unlock()
				if first {
					close(firstPage)
					select {
					case <-releasePage:
					case <-ctx.Done():
					}
				}
			}}
			w := newRetrySettingsWireWithServer(t, false, "default", wire.serve, nil)
			if !w.client.SupportsMessageDiscovery() {
				t.Skip("requires the paired SDK")
			}
			bindSendFixture(t, w)
			w.mu.Lock()
			wire.history = make(map[string][]any)
			for _, id := range []string{"old-1", "old-2"} {
				wire.history[boundCurrent] = append(wire.history[boundCurrent], map[string]any{
					"turnId": "old-turn", "item": map[string]any{"id": id, "type": "assistantMessage"},
				})
			}
			wire.discoveryRollouts = map[string]string{boundCurrent: w.rollout}
			wire.discoveryMetadata = make(map[string]int)
			resumes := w.resumes
			w.mu.Unlock()
			if err := w.client.VerifyThread(ctx, boundCurrent, w.cwd); err != nil {
				t.Fatal(err)
			}

			read := w.client.ReadyReadContext()(ctx)
			advancer := any(w.client.Client).(messageIdentityAdvancer)
			holder := make(chan error, 1)
			go func() {
				defer close(holder)
				done, err := advancer.AdvanceMessageIdentityIndex(read, boundCurrent)
				if err == nil && done {
					err = errors.New("holder unexpectedly finished the index on its first page")
				}
				holder <- err
			}()
			defer func() {
				release()
				<-holder
			}()
			select {
			case <-firstPage:
			case err := <-holder:
				t.Fatalf("holder failed to reach the first native page: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			start := time.Now()
			startBy, finishBy := start.Add(200*time.Millisecond), start.Add(900*time.Millisecond)
			// The first native page holds the queue while the adapter enters
			// its own SDK call. Only the positive case releases it on time.
			if mode == "release after cutoff" {
				timer := time.AfterFunc(time.Until(startBy)+50*time.Millisecond, release)
				defer timer.Stop()
			}
			scope := MessageDiscoveryScope{Slug: "example", Thread: boundCurrent}
			next, err := w.client.AdvanceConversationMessageIndex(read, startBy, finishBy, scope, "", [32]byte{1})
			returned := time.Now()
			release()
			select {
			case holderErr := <-holder:
				if holderErr != nil {
					t.Fatal(holderErr)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			requestsMu.Lock()
			got := slices.Clone(requests)
			requestsMu.Unlock()
			if mode == "release after cutoff" {
				if err != nil || next == "" || returned.After(finishBy) {
					t.Fatalf("queued discovery did not return partial progress by finishBy: cursor=%t, elapsed=%v, err=%v",
						next != "", returned.Sub(start), err)
				}
				offset, decodeErr := base64.RawURLEncoding.DecodeString(next)
				// The last backfill page still needs a fresh head check, so
				// the continuation remains on this target.
				if decodeErr != nil || len(offset) != 4+32 || binary.BigEndian.Uint32(offset[:4]) != 0 {
					t.Fatal("continuation did not retain the current target")
				}
				if len(got) != 2 || got[0].cursor != "" || got[1].cursor != "old-1" ||
					!got[1].at.After(startBy) || !got[1].at.Before(finishBy) {
					t.Fatalf("want holder page and exactly one late continuation page: %+v", got)
				}
				t.Logf("first continuation page at %v, validated progress returned at %v", got[1].at.Sub(start), returned.Sub(start))
			} else {
				if !errors.Is(err, context.DeadlineExceeded) || next != "" || returned.Before(finishBy) ||
					returned.After(finishBy.Add(500*time.Millisecond)) || ctx.Err() != nil {
					t.Fatalf("queue wait did not end at finishBy: cursor=%t, elapsed=%v, err=%v, parent=%v",
						next != "", returned.Sub(start), err, ctx.Err())
				}
				if len(got) != 1 || got[0].cursor != "" {
					t.Fatalf("expired queue wait reached native paging: %+v", got)
				}
				t.Logf("queue wait expired at %v with no continuation page", returned.Sub(start))
			}

			w.mu.Lock()
			inputs, extraResumes := wire.inputs+w.starts, w.resumes-resumes
			queued, sourceReads := len(w.queue), wire.discoveryMetadata[boundCurrent]
			w.mu.Unlock()
			if sourceReads != len(got) {
				t.Fatalf("native source reads=%d for %d pages", sourceReads, len(got))
			}
			files, storageErr := os.ReadDir(filepath.Dir(w.client.submissionLedgerPath))
			if inputs != 0 || extraResumes != 0 || queued != 0 || storageErr != nil || len(files) != 0 {
				t.Fatalf("discovery caused submission effects: inputs=%d resumes=%d queued=%d files=%d err=%v",
					inputs, extraResumes, queued, len(files), storageErr)
			}
		})
	}
}

func TestBoundDiscoveryContinuesAcrossSlowTargets(t *testing.T) {
	const startBudget = 450 * time.Millisecond
	const metadataDelay = 80 * time.Millisecond
	targets := []string{boundCurrent, "switch-6", "switch-5", "switch-4", "switch-3", "switch-2", "switch-1", boundAncestor}
	for _, mode := range []string{"cold", "warm", "changed lineage", "forged offset", "reconnect"} {
		t.Run(mode, func(t *testing.T) {
			r := &boundSendWire{history: make(map[string][]any)}
			w := newRetrySettingsWireWithServer(t, false, "default", r.serve, nil)
			if !w.client.SupportsMessageDiscovery() {
				t.Skip("requires the paired SDK")
			}
			path, state, first := bindSendFixture(t, w)
			owner := first.Participants[0].Key
			binding := state.Bindings["example"]
			binding.Revision, state.BindingRevision = uint64(len(targets)), uint64(len(targets))
			state.Bindings["example"] = binding
			previous := codexproviders.ReceiptTarget{ThreadID: boundAncestor, Provider: "fixture"}
			for i := len(targets) - 2; i >= 0; i-- {
				evidence := first
				evidence.OperationID = fmt.Sprintf("22222222-2222-4222-8222-%012d", i+1)
				evidence.PreviousBindingRevision = uint64(len(targets) - i - 1)
				evidence.CommittedBindingRevision = evidence.PreviousBindingRevision + 1
				evidence.Participants = []codexproviders.BindingParticipant{{
					Key: owner, OldThreadID: previous.ThreadID, OldProvider: previous.Provider,
					NewThreadID: targets[i], NewProvider: "openai",
					PreviousOperationID: previous.OperationID, PreviousEvidenceDigest: previous.EvidenceDigest,
				}}
				writeBoundSendEvidence(t, path, state, evidence)
				entry := binding.Conversations[boundAncestor]
				previous = codexproviders.ReceiptTarget{
					ThreadID: targets[i], Provider: "openai", OperationID: entry.OperationID, EvidenceDigest: entry.EvidenceDigest,
				}
			}
			dir := t.TempDir()
			w.mu.Lock()
			r.discoveryRollouts = make(map[string]string)
			r.discoveryMetadata = make(map[string]int)
			for _, target := range targets {
				rollout := filepath.Join(dir, target+".jsonl")
				if err := os.WriteFile(rollout, []byte("fixture prefix\n"), 0600); err != nil {
					t.Fatal(err)
				}
				r.discoveryRollouts[target] = rollout
				r.history[target] = []any{map[string]any{
					"turnId": "old-turn", "item": map[string]any{"id": "old-item", "type": "assistantMessage"},
				}}
			}
			w.mu.Unlock()
			if err := w.client.VerifyThread(t.Context(), boundCurrent, w.cwd); err != nil {
				t.Fatal(err)
			}
			advancer := any(w.client.Client).(messageIdentityAdvancer)
			if mode != "cold" {
				for _, target := range targets[:len(targets)-1] {
					for i := 0; i < 2; i++ {
						complete, err := advancer.AdvanceMessageIdentityIndex(t.Context(), target)
						if err != nil || complete != (i == 1) {
							t.Fatalf("warm %s page %d: complete=%v err=%v", target, i, complete, err)
						}
					}
				}
			}
			w.mu.Lock()
			r.discoveryMetadataDelay, r.pages, r.metadata = metadataDelay, 0, 0
			clear(r.discoveryMetadata)
			w.mu.Unlock()
			scope := MessageDiscoveryScope{Slug: "example", Thread: boundCurrent}
			key := [32]byte{1}
			cursor := ""
			for pass := range len(targets) * 2 {
				read := w.client.ReadyReadContext()(t.Context())
				// As in the portal, a page admitted before the cutoff has
				// a separate deadline to finish. Keep the sweep split across reads.
				startBy := time.Now().Add(startBudget)
				next, err := w.client.AdvanceConversationMessageIndex(read, startBy, startBy.Add(time.Second), scope, cursor, key)
				if err != nil {
					t.Fatalf("pass %d did not yield within the same read budget: %v", pass+1, err)
				}
				if next != "" {
					cursor = next
					if pass == 0 && mode == "reconnect" {
						data, err := base64.RawURLEncoding.DecodeString(cursor)
						if err != nil || len(data) < 4 || binary.BigEndian.Uint32(data[:4]) == 0 {
							t.Fatal("fixture did not finish any targets before reconnect")
						}
						w.mu.Lock()
						conn := r.discoveryConn
						w.mu.Unlock()
						if conn == nil {
							t.Fatal("native fixture has no serving socket")
						}
						generation, _ := w.client.ObserverGeneration()
						if err := conn.CloseNow(); err != nil {
							t.Fatal(err)
						}
						reconnect, stop := context.WithTimeout(t.Context(), 5*time.Second)
						defer stop()
						for {
							if err := w.client.VerifyThread(reconnect, boundCurrent, w.cwd); err == nil {
								if current, _ := w.client.ObserverGeneration(); current != generation {
									break
								}
							}
							select {
							case <-reconnect.Done():
								t.Fatal("fixture did not reconnect")
							case <-time.After(10 * time.Millisecond):
							}
						}
						w.mu.Lock()
						r.pages, r.metadata = 0, 0
						clear(r.discoveryMetadata)
						w.mu.Unlock()
					}
					if pass == 0 && mode == "changed lineage" {
						binding.Revision++
						state.BindingRevision++
						state.Bindings["example"] = binding
						writeBoundSendJSON(t, path, state)
					}
					if pass == 0 && mode == "forged offset" {
						data, err := base64.RawURLEncoding.DecodeString(cursor)
						if err != nil {
							t.Fatal(err)
						}
						offset := binary.BigEndian.Uint32(data[:4])
						if offset == 0 || offset+1 >= uint32(len(targets)) {
							t.Fatalf("fixture did not yield an interior offset: %d", offset)
						}
						binary.BigEndian.PutUint32(data[:4], offset+1)
						cursor = base64.RawURLEncoding.EncodeToString(data)
					}
					continue
				}
				w.mu.Lock()
				pages, metadata, inputs := r.pages, r.metadata, r.inputs
				headChecks := r.discoveryMetadata[boundCurrent]
				w.mu.Unlock()
				expectedPages, expectedMetadata := 2*len(targets), 3*len(targets)
				if mode != "cold" && mode != "reconnect" {
					expectedPages, expectedMetadata = 2, len(targets)+2
				}
				if mode == "changed lineage" || mode == "forged offset" {
					if headChecks != 2 || metadata <= expectedMetadata {
						t.Fatalf("obsolete or forged offset did not restart from the first target: head checks=%d total=%d", headChecks, metadata)
					}
					expectedMetadata = metadata
				}
				if pass == 0 || pages != expectedPages || metadata != expectedMetadata || inputs != 0 {
					t.Fatalf("pass=%d pages=%d want %d, metadata=%d want %d, inputs=%d",
						pass+1, pages, expectedPages, metadata, expectedMetadata, inputs)
				}
				t.Logf("%d bounded reads, %d metadata RPCs, %d item pages, %d native inputs", pass+1, metadata, pages, inputs)
				return
			}
			t.Fatal("the last target was starved")
		})
	}
}

func TestBoundSendDeadlineBeforeAdmission(t *testing.T) {
	// The warmed index may no longer be present when the actual POST runs.
	r := &boundSendWire{history: make(map[string][]any)}
	for i := 0; i < 10; i++ {
		r.history[boundCurrent] = append(r.history[boundCurrent], map[string]any{
			"turnId": "manual", "item": map[string]any{"id": fmt.Sprint("page-", i), "type": "agentMessage", "text": "old"},
		})
	}
	blocked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.onDiscoveryPage = func(cursor string) {
		if cursor == "page-3" {
			once.Do(func() { close(blocked); <-release })
		}
	}
	w := newRetrySettingsWireWithServer(t, false, "default", r.serve)
	bindSendFixture(t, w)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	receipt, err := w.client.Send(WithMessageDiscovery(ctx), boundCurrent, boundSendText, boundSendID, "")
	close(release)
	select {
	case <-blocked:
	default:
		t.Fatal("deadline did not interrupt the paged walk", err)
	}
	state, loadErr := w.client.RetryStore().Load(w.scope)
	w.mu.Lock()
	inputs, pages := r.inputs, r.pages
	w.mu.Unlock()
	if !errors.Is(loadErr, os.ErrNotExist) || len(state.Snapshots) != 0 || inputs != 0 || pages != 5 || receipt.TurnID != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected first admission: err=%v read=%v snapshots=%d inputs=%d pages=%d", err, loadErr, len(state.Snapshots), inputs, pages)
	}
	var unknown *codex.UnknownSendOutcomeError
	if !errors.As(err, &unknown) || !errors.Is(err, ErrMessageDiscoveryIncomplete) {
		t.Fatalf("bare deadline would strand the browser after %d pages with zero native submissions: %T %v", pages, err, err)
	}
	receipt, err = w.client.Send(WithMessageDiscovery(t.Context()), boundCurrent, boundSendText, boundSendID, "")
	if err != nil || receipt.ClientUserMessageID != boundSendID || receipt.TurnID == "" {
		t.Fatal("did not resume the same identity", receipt, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.inputs != 1 || r.pages != 16 {
		t.Fatalf("expected one native input and reuse of completed pages, got inputs=%d pages=%d", r.inputs, r.pages)
	}
}

func TestScopedSendCannotAdoptPreparation(t *testing.T) {
	r := &boundSendWire{}
	w := newRetrySettingsWireWithServer(t, false, "default", r.serve)
	bindSendFixture(t, w)
	if err := w.client.PrepareSend(boundCurrent, boundSendText, boundSendID, "", true); err != nil {
		t.Fatal(err)
	}
	ctx := WithMessageDiscovery(t.Context())
	receipt, err := w.client.Send(ctx, boundCurrent, boundSendText, boundSendID, "")
	var unknown *codex.UnknownSendOutcomeError
	w.mu.Lock()
	defer w.mu.Unlock()
	if !errors.As(err, &unknown) || errors.Is(err, ErrMessageDiscoveryIncomplete) || receipt.TurnID != "" || r.inputs != 0 {
		t.Fatalf("preparation became a fresh send: receipt=%v err=%v inputs=%d", receipt, err, r.inputs)
	}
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
				scope := MessageDiscoveryScope{Slug: "example", Thread: boundCurrent}
				deadline, _ := ctx.Deadline()
				if next, err := w.client.AdvanceConversationMessageIndex(read, deadline, deadline, scope, "", [32]byte{1}); err != nil || next != "" {
					t.Fatalf("bound read: continued=%v err=%v", next != "", err)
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

func TestOrdinaryFirstUseSkipsHistory(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, idle := range []bool{false, true} {
			for _, pages := range []int{2, 24} {
				t.Run(fmt.Sprintf("bound=%t/idle=%t/pages=%d", bound, idle, pages), func(t *testing.T) {
					r := &boundSendWire{history: make(map[string][]any), firstUseIdle: idle}
					for _, thread := range []string{boundCurrent, boundAncestor} {
						for i := range pages {
							r.history[thread] = append(r.history[thread], map[string]any{
								"turnId": "fixture-past", "item": map[string]any{"id": fmt.Sprint("page-", i), "type": "agentMessage", "text": "old"},
							})
						}
					}
					w := newRetrySettingsWireWithServer(t, false, "default", r.serve)
					thread := boundAncestor
					if bound {
						bindSendFixture(t, w)
						thread = boundCurrent
					}
					w.mu.Lock()
					if idle {
						w.status, w.loaded, w.bound = "completed", "idle", false
						w.explicitInput = boundSendText
					}
					w.mu.Unlock()
					ctx := t.Context()
					scope := MessageDiscoveryScope{Slug: "example", Owner: "fixture-worker", Thread: thread}
					ids, err := w.client.OfferMessageFirstUse(ctx, scope)
					if err != nil || len(ids) != messageFirstUseBatchSize {
						t.Fatalf("first use allocation: %d %v", len(ids), err)
					}
					for index, id := range ids[:2] {
						w.mu.Lock()
						r.firstUseID = id
						if idle {
							w.status, w.loaded, w.bound = "completed", "idle", false
						}
						w.mu.Unlock()
						bind, release := w.client.TakeMessageFirstUse(scope, id)
						if bind == nil {
							t.Fatal("allocated ID was not available")
						}
						defer release()
						if other, _ := w.client.TakeMessageFirstUse(scope, id); other != nil {
							t.Fatal("another dispatch took first-use custody")
						}
						started := time.Now()
						receipt, err := w.client.Send(bind(WithMessageDiscovery(ctx)), thread, boundSendText, id, "")
						elapsed := time.Since(started)
						if err != nil || receipt.ClientUserMessageID != id || receipt.TurnID == "" || receipt.Steered == idle {
							t.Fatalf("unexpected first-use receipt: %v", err)
						}
						w.mu.Lock()
						readPages, inputs, inputAt := r.pages, r.inputs, r.inputAt.Sub(started)
						w.mu.Unlock()
						if readPages != 0 || inputs != index+1 {
							t.Fatalf("first-use effect: pages=%d inputs=%d", readPages, inputs)
						}
						t.Logf("first use %d, pages=%d, native handoff=%s, receipt=%s",
							index+1, readPages, inputAt.Round(time.Microsecond), elapsed.Round(time.Microsecond))
						release()
					}
				})
			}
		}
	}
}

func TestOrdinaryFirstUseDoesNotAdoptOtherRoutes(t *testing.T) {
	r := &boundSendWire{}
	w := newRetrySettingsWireWithServer(t, false, "default", r.serve)
	ctx := t.Context()
	scope := MessageDiscoveryScope{Slug: "example", Owner: "fixture-worker", Thread: boundAncestor}
	ids, err := w.client.OfferMessageFirstUse(ctx, scope)
	if err != nil || len(ids) != messageFirstUseBatchSize {
		t.Fatalf("first use allocation: %d %v", len(ids), err)
	}
	if err := w.client.PrepareSend(boundAncestor, boundSendText, ids[0], "plan:other", true); err != nil {
		t.Fatal(err)
	}
	if bind, _ := w.client.TakeMessageFirstUse(scope, ids[0]); bind != nil {
		t.Fatal("Plan preparation left first use available")
	}
	if _, err := w.client.Queue(ctx, boundAncestor, boundSendText, ids[1]); err != nil {
		t.Fatal(err)
	}
	if bind, _ := w.client.TakeMessageFirstUse(scope, ids[1]); bind != nil {
		t.Fatal("Queue left first use available")
	}
	changed := scope
	changed.Owner = "replacement"
	if bind, _ := w.client.TakeMessageFirstUse(changed, ids[2]); bind != nil {
		t.Fatal("replacement worker took the old offer")
	}
	if bind, _ := w.client.TakeMessageFirstUse(scope, ids[2]); bind != nil {
		t.Fatal("crossed offer remained available after rejection")
	}

	// A retained external preparation is still detected even if this client
	// has not seen that other writer. Never adopt it as first use.
	id := ids[3]
	if err := w.client.Client.PrepareSend(boundAncestor, boundSendText, id, "", true); err != nil {
		t.Fatal(err)
	}
	bind, release := w.client.TakeMessageFirstUse(scope, id)
	if bind == nil {
		t.Fatal("could not exercise the late preparation")
	}
	defer release()
	if err := w.client.PrepareSend(boundAncestor, boundSendText, id, "", true); err == nil {
		t.Fatal("competing preparation entered held first use")
	}
	if _, err := w.client.Queue(ctx, boundAncestor, boundSendText, id); err == nil {
		t.Fatal("competing queue entered held first use")
	}
	_, err = w.client.Send(bind(WithMessageDiscovery(ctx)), boundAncestor, boundSendText, id, "")
	var unknown *codex.UnknownSendOutcomeError
	w.mu.Lock()
	defer w.mu.Unlock()
	if !errors.As(err, &unknown) || r.inputs != 0 || len(w.queue) != 1 {
		t.Fatalf("late preparation changed input custody: %v, starts=%d queued=%d", err, r.inputs, len(w.queue))
	}
}

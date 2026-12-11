package teamruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/coder/websocket"
)

type heldAssignmentPreflight struct {
	*testClient
	entered, release chan struct{}
	queueError       error
}

func (c *heldAssignmentPreflight) ListQueue(ctx context.Context, _ string) ([]codex.QueueEntry, error) {
	close(c.entered)
	select {
	case <-c.release:
		return nil, c.queueError
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestAssignmentRevalidatesAuthorityAfterRecipientPreflight(t *testing.T) {
	for _, change := range []string{"sender", "settings", "binding"} {
		t.Run(change, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, _ := boundLineageFixture(t, store, 1)
			client := &heldAssignmentPreflight{testClient: &testClient{}, entered: make(chan struct{}), release: make(chan struct{})}
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			// Member-to-lead also revalidates the reporter's original ownership.
			service.ExpectedReporterThread = "current-member"
			go func() {
				_, err := service.Assign(ctx, "bound", "origin-root", "implementer0", "lead", "fixture report", "", "", "00000000-0000-4000-8000-000000000093")
				done <- err
			}()
			select {
			case <-client.entered:
			case err := <-done:
				t.Fatal("preflight did not enter", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			err = store.withOperationLock(ctx, "bound", func() error {
				if change == "binding" {
					data, err := os.ReadFile(statePath)
					if err != nil {
						return err
					}
					return os.WriteFile(statePath, []byte(strings.ReplaceAll(string(data), "current-root", "replacement-root")), 0600)
				}
				_, err := store.Update(ctx, "bound", "origin-root", false, func(r *Roster) error {
					switch change {
					case "sender":
						r.Members[0].State = "archived"
					case "settings":
						r.Members[0].Model = "changed-model"
					}
					return nil
				})
				return err
			})
			close(client.release)
			if err != nil {
				t.Fatal("preflight held team exclusion", err)
			}
			if err := <-done; err == nil || len(client.sends) != 0 {
				t.Fatal("stale authority dispatched a message", err, client.sends)
			}
		})
	}
}

func TestAssignmentPreflightFailureDoesNotReserveOrSend(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: store.workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(store.workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.path("one"))
	if err != nil {
		t.Fatal(err)
	}
	held := &heldAssignmentPreflight{testClient: client, entered: make(chan struct{}), release: make(chan struct{}), queueError: context.DeadlineExceeded}
	close(held.release)
	service.Client = held
	_, err = service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "original message", "", "", "00000000-0000-4000-8000-000000000094")
	after, readErr := os.ReadFile(store.path("one"))
	if !errors.Is(err, context.DeadlineExceeded) || readErr != nil || string(before) != string(after) || len(client.sends) != 0 || len(client.compactPrefixes) != 0 {
		t.Fatal("failed preflight mutated authority or entered submission", err, readErr, client.sends, client.compactPrefixes)
	}
}

type deadlineAssignmentClient struct {
	*testClient
	t *testing.T
}

func (c *deadlineAssignmentClient) ListQueue(ctx context.Context, _ string) ([]codex.QueueEntry, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > assignmentTimeout {
		c.t.Error("recipient inspection is not bounded")
	}
	return nil, nil
}
func (c *deadlineAssignmentClient) SendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > assignmentTimeout {
		c.t.Error("under-lock dispatch is not bounded")
	}
	return codex.SendReceipt{ClientUserMessageID: id}, &codex.UnknownSendOutcomeError{Err: context.DeadlineExceeded}
}

func TestAssignmentPreservesUnknownOutcomeAndOriginalMessageID(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := &deadlineAssignmentClient{testClient: &testClient{}, t: t}
	service := Service{Store: store, Client: client, Workspace: store.workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(store.workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	id := "00000000-0000-4000-8000-000000000095"
	receipt, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "original message", "", "", id)
	var unknown *codex.UnknownSendOutcomeError
	if !errors.As(err, &unknown) || receipt.ClientUserMessageID != id || len(client.sends) != 0 {
		t.Fatal("dispatch timeout lost original outcome or retried", receipt, err, client.sends)
	}
	unlock, err := store.TryLockOperation("one")
	if err != nil {
		t.Fatal("failed dispatch retained team exclusion", err)
	}
	unlock()
}

type heldAssignmentDispatch struct {
	*testClient
	thread           string
	entered, release chan struct{}
}

func (c *heldAssignmentDispatch) SendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	if thread == c.thread {
		close(c.entered) // A second native dispatch to this recipient is a failure.
		select {
		case <-c.release:
		case <-ctx.Done():
			return codex.SendReceipt{}, ctx.Err()
		}
	}
	return c.testClient.SendWithOptions(ctx, thread, text, id, action, options)
}

func TestAssignmentSerializesSameRecipientWithoutExcludingOtherMembers(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := &heldAssignmentDispatch{testClient: &testClient{}, entered: make(chan struct{}), release: make(chan struct{})}
	service := Service{Store: store, Client: client, Workspace: store.workspace}
	for range 2 {
		if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(store.workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
			t.Fatal(err)
		}
	}
	client.thread = client.threads[0].ID
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	done := make(chan error, 1)
	id := "00000000-0000-4000-8000-000000000096"
	go func() {
		_, err := service.Assign(ctx, "one", "root-one", "lead", "implementer0", "original message", "", "", id)
		done <- err
	}()
	defer func() { close(client.release); cancel(); <-done }()
	select {
	case <-client.entered:
	case <-ctx.Done():
		t.Fatal("first assignment did not reach native dispatch")
	}
	// The same-ID retry cannot enter native dispatch while its original owns
	// the recipient. The existing receipt ledger still owns outcome recovery.
	bounded, stop := context.WithTimeout(ctx, 25*time.Millisecond)
	_, err = service.Assign(bounded, "one", "root-one", "lead", "implementer0", "original message", "", "", id)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("same-recipient retry bypassed admission ownership", err)
	}
	if _, err := service.Assign(ctx, "one", "root-one", "lead", "implementer1", "independent message", "", "", "00000000-0000-4000-8000-000000000097"); err != nil {
		t.Fatal("unrelated member was excluded by stalled dispatch", err)
	}
	// The cross-process lock namespace also retains session scope.
	unlock, err := service.Store.LockOperationShared(ctx, "two")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	release, err := service.Store.LockConversation(ctx, "two", client.thread)
	if err != nil {
		t.Fatal("recipient lock escaped its session", err)
	}
	release()
}

// Keep the normal roster/project/bootstrap fixture, but use the pinned native
// client's actual missing-thread RPC result for the deleted predecessor.
type deletedAssignmentThreadClient struct {
	*testClient
	native *codex.Client
	old    string
}

func (c *deletedAssignmentThreadClient) ListQueue(ctx context.Context, thread string) ([]codex.QueueEntry, error) {
	return c.native.ListQueue(ctx, thread)
}
func (c *deletedAssignmentThreadClient) ReadThreadMetadata(ctx context.Context, thread string, turns bool) (codex.ThreadMetadata, error) {
	if thread == c.old {
		return c.native.ReadThreadMetadata(ctx, thread, turns)
	}
	return c.testClient.ReadThreadMetadata(ctx, thread, turns)
}

func TestAssignmentReservedReplacementSkipsDeletedThreadQueuePreflight(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: store.workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(store.workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "one", "root-one", false, func(r *Roster) error {
		r.Members[0].RetireIntent = "replace"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client.threads = nil // thread/delete committed; the roster write was lost.
	dir, err := os.MkdirTemp("/tmp", "team-deleted-thread-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "native.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var queueReads, threadReads atomic.Int32
	httpServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var request struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
				Params struct {
					Thread string `json:"threadId"`
				} `json:"params"`
			}
			if err := json.Unmarshal(data, &request); err != nil || request.ID == nil {
				continue
			}
			response := map[string]any{"id": request.ID}
			if request.Method == "initialize" {
				response["result"] = map[string]any{"userAgent": "codex/fixture"}
			} else {
				if request.Params.Thread != member.Thread {
					t.Errorf("unexpected native target %q", request.Params.Thread)
				}
				switch request.Method {
				case "thread/queue/list":
					queueReads.Add(1)
				case "thread/read":
					threadReads.Add(1)
				default:
					t.Errorf("unexpected native operation %q", request.Method)
				}
				response["error"] = map[string]any{"code": -32001, "message": "thread not found"}
			}
			encoded, _ := json.Marshal(response)
			if err := conn.Write(r.Context(), websocket.MessageText, encoded); err != nil {
				return
			}
		}
	})}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Close() })
	native := codex.NewWithOptions(socket, codex.ClientOptions{})
	defer native.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := native.ListQueue(ctx, member.Thread); !codex.IsThreadNotFound(err, member.Thread) {
		t.Fatal("fixture did not return native thread-not-found", err)
	}
	service.Client = &deletedAssignmentThreadClient{testClient: client, native: native, old: member.Thread}
	id := "00000000-0000-4000-8000-000000000098"
	if _, err := service.Assign(ctx, "one", "root-one", "lead", member.Address, "original task", "", "", id); err != nil {
		t.Fatal("reserved replacement retry was blocked by the deleted predecessor", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	replacement := roster.Members[0]
	if replacement.Thread == member.Thread || replacement.ProjectID != member.ProjectID || replacement.Address != member.Address || replacement.RetireIntent != "" || replacement.State != "ready" ||
		len(client.messageIDs) != 1 || client.messageIDs[0] != id || len(client.sends) != 1 || !strings.HasPrefix(client.sends[0], replacement.Thread+"\n") ||
		queueReads.Load() != 1 || threadReads.Load() != 1 {
		t.Fatal("replacement lost original admission or exact deletion reconciliation", replacement, client.messageIDs, client.sends, queueReads.Load(), threadReads.Load())
	}
}

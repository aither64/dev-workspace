package communication

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

func TestFullCodexReportDeadlineReachesNativeWriteAdmission(t *testing.T) {
	t.Run("grace expires first", func(t *testing.T) { testFullCodexReportDeadline(t, false) })
	t.Run("worker expires first", func(t *testing.T) { testFullCodexReportDeadline(t, true) })
}

func testFullCodexReportDeadline(t *testing.T, workerFirst bool) {
	t.Helper()
	s, ids, transport, _, _ := reportFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	view, err := s.RunEndpoint(ctx, ids["full"], reportChatApproval(s, ids["full"], ids["a"], "chat/before-update: synthetic approval"))
	if err != nil {
		t.Fatal(err)
	}
	grant := view.Grants[1]
	send := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: "finishing report"}
	if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeNativeManifest(t, root, "a", "schema: 1\nslug: a\nrepositories: []\ncodex:\n  thread_id: "+ids["a"].Codex.Thread+"\n")

	var turns atomic.Int32
	socket := reportDeadlineSocket(t, ids["a"].Codex.Thread, &turns)
	var cutoff time.Time
	var claimed bool
	receiver := &reportDeadlineTransport{testTransport: transport}
	client := workspacecodex.NewWithOptions(socket, root, codex.ClientOptions{
		SubmissionLedgerPath: filepath.Join(root, "submissions.json"),
		DeliveryObserver: func(event codex.DeliveryEvent) {
			if event.Stage != "admission" || event.ClientUserMessageID != send.MessageID || cutoff.IsZero() {
				return
			}
			claimed = time.Now().Before(cutoff)
			// Pause after the SDK's durable claim and before its final
			// cancellation check. The App Server counts actual input frames.
			deadline, ok := receiver.issueCtx.Deadline()
			if ok && deadline.Equal(cutoff) {
				<-receiver.issueCtx.Done()
				return
			}
			// A regressed propagation should reach the actual writer, so
			// release it at the intended cutoff even if its context is live.
			timer := time.NewTimer(time.Until(cutoff))
			defer timer.Stop()
			<-timer.C
		},
	})
	defer client.Close()
	receiver.native = Native{Workspace: root, StateRoot: root, Client: client}
	s.Transport = receiver
	cutoff = time.Now().Add(time.Second)
	graceDeadline := cutoff
	worker := ctx
	if workerFirst {
		var stopWorker context.CancelFunc
		worker, stopWorker = context.WithDeadline(ctx, cutoff)
		defer stopWorker()
		graceDeadline = cutoff.Add(5 * time.Second)
	}
	checks := 0
	s.HoldReportEndpoint = func(_ context.Context, endpoint EndpointRecord) (ReportCheck, func(), error) {
		return func(_ context.Context, grantAt time.Time) (time.Time, error) {
			if endpoint.Snajpagent == nil {
				return time.Time{}, nil
			}
			if !grantAt.Equal(grant.CreatedAt) || !time.Now().Before(graceDeadline) {
				return time.Time{}, piruntime.ErrScope
			}
			checks++
			return graceDeadline, nil
		}, func() {}, nil
	}
	if err := s.Dispatch(worker, send.MessageID); err != nil {
		t.Fatal(err)
	}
	if checks != 2 || !claimed || time.Now().Before(cutoff) || ctx.Err() != nil {
		t.Fatalf("missed crossing between the final Report check and write: checks=%d claim=%t", checks, claimed)
	}
	if got := turns.Load(); got != 0 {
		t.Fatalf("fresh native work crossed the grace deadline: %d turn frames", got)
	}
	if got, ok := receiver.issueCtx.Deadline(); !ok || !got.Equal(cutoff) {
		t.Fatalf("transport deadline %v, want %v", got, cutoff)
	}
	view, err = s.ReadEndpoint(ctx, ids["full"])
	if err != nil || len(view.Messages) != 2 || view.Messages[1].Status != "submitting" {
		t.Fatalf("original outcome was not retained for passive lookup: %v", err)
	}
}

type reportDeadlineTransport struct {
	*testTransport
	native   Native
	issueCtx context.Context
}

func (f *reportDeadlineTransport) Send(ctx context.Context, message Message) (codex.SendReceipt, error) {
	f.issueCtx = ctx
	return f.native.Send(ctx, message)
}

func reportDeadlineSocket(t *testing.T, thread string, turns *atomic.Int32) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "report-cutoff-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "app.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		for {
			var request struct {
				ID     json.RawMessage
				Method string
			}
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := json.Unmarshal(data, &request); err != nil {
				t.Error(err)
				return
			}
			result := map[string]any{}
			switch request.Method {
			case "initialize", "initialized", "thread/unsubscribe":
			case "thread/turns/list", "thread/items/list":
				result["data"] = []any{}
			case "thread/resume", "thread/read":
				result["thread"] = map[string]any{"id": thread, "turns": []any{}}
			case "turn/start", "turn/steer":
				turns.Add(1)
				result["turn"] = map[string]string{"id": "unexpected-turn"}
				result["turnId"] = "unexpected-turn"
			default:
				t.Errorf("unexpected native method %q", request.Method)
				return
			}
			if request.ID != nil {
				response, err := json.Marshal(map[string]any{"id": request.ID, "result": result})
				if err != nil {
					t.Error(err)
					return
				}
				if err := conn.Write(r.Context(), websocket.MessageText, response); err != nil {
					return
				}
			}
		}
	})}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { _ = server.Close() })
	return socket
}

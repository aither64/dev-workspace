package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

func workerMonitorLedgerOptions(socket, state string) codex.ClientOptions {
	base := filepath.Join(state, "fixture-receipts")
	return codex.ClientOptions{ObserverOnly: true, SubmissionDatabasePath: base + ".sqlite",
		SubmissionLedgerPath: base + ".json", LegacySubmissionLedgerPath: socket + ".submission-attempts-v3.json"}
}

func TestMonitorWorkerProofChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" || os.Args[len(os.Args)-1] != "monitor-proof-fixture" {
		return
	}
	err := monitoroperation.ServeLaunchReceiptProof(os.Stdin, os.Stdout, func(state string, req monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
		if err := os.WriteFile(filepath.Join(state, "proof-pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			return monitoroperation.LaunchReceiptResult{}, err
		}
		client := codex.NewWithOptions(req.Owner.Socket, workerMonitorLedgerOptions(req.Owner.Socket, state))
		defer client.Close()
		return monitoroperation.LookupLaunchReceipt(context.Background(), client, req)
	})
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func serveWorkerMonitorLedger(t *testing.T, socket string, op monitoroperation.Operation) *atomic.Int32 {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var anyWrite atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		metadata := map[string]any{"id": op.Launch.ThreadID, "cwd": filepath.Join(op.Workspace, "work", op.Owner.Slug),
			"source": "vscode", "projectId": op.Launch.ProjectID, "modelProvider": "fixture",
			"status": map[string]any{"type": "idle"}, "ephemeral": false, "historyMode": "paginated"}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage
				Method string
			}
			if err := json.Unmarshal(data, &req); err != nil {
				return
			}
			if len(req.ID) == 0 {
				continue
			}
			var result any
			switch req.Method {
			case "initialize":
				result = map[string]any{"userAgent": "codex/fixture"}
			case "project/read":
				result = map[string]any{"project": map[string]any{"id": op.Launch.ProjectID, "name": "monitor " + op.ID}}
			case "thread/read":
				result = map[string]any{"thread": metadata}
			case "thread/turns/list":
				result = map[string]any{"data": []any{}}
			case "thread/resume":
				anyWrite.Add(1)
				result = map[string]any{"thread": metadata, "modelProvider": "fixture"}
			case "thread/settings/update":
				anyWrite.Add(1)
				result = map[string]any{}
			case "turn/start":
				anyWrite.Add(1)
				result = map[string]any{"turn": map[string]any{"id": "original-worker-turn"}}
			default:
				t.Errorf("unexpected native worker request %q", req.Method)
				return
			}
			wire, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			if err := conn.Write(r.Context(), websocket.MessageText, wire); err != nil {
				return
			}
		}
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	return &anyWrite
}

func TestMonitorWorkerRealLedgerContentionKeepsNextVisit(t *testing.T) {
	for _, mode := range []string{"item", "batch", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f := newSchedulingFixture(t, 0, 0, 0)
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			state, workspace := f.server.config.UserStateRoot, f.server.config.Workspace
			short, err := os.MkdirTemp("/tmp", "monitor-proof-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(short) })
			socket := filepath.Join(short, "native.sock")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			client := &monitorWorkerLaunchClient{projects: map[string]string{}, threads: map[string]codex.ThreadMetadata{}}
			owners := map[string]monitoroperation.Owner{}
			token := make(chan struct{}, 1)
			lockOwner := func(ctx context.Context, _ string) (func(), error) {
				select {
				case token <- struct{}{}:
					return func() { <-token }, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			launch := &monitoroperation.Service{Store: f.delivery.Store, Client: client,
				ResolveLead: func(_ context.Context, caller string) (monitoroperation.Owner, error) { return owners[caller], nil },
				Resolve:     func(slug string) (monitoroperation.Owner, error) { return owners[slug], nil },
				LockSession: lockOwner, Admit: func(context.Context, monitoroperation.Owner) error { return nil },
				Activate: func(context.Context, monitoroperation.Owner, string) error { return nil },
				Policy: func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
					return monitoroperation.UtilityPolicy{PackageRoot: workspace, CatalogDigest: strings.Repeat("a", 64),
						NativeName: "watcher", Model: "watcher", Effort: "low", Instructions: "Fixture", Sandbox: "read-only", ApprovalPolicy: "never", MaxConcurrent: 1}, nil
				}}
			var a, b monitoroperation.Operation
			for _, letter := range []string{"a", "b"} {
				owner := monitoroperation.Owner{Slug: "monitor-" + letter, RootThreadID: "lead-" + letter, Incarnation: "fixture",
					OriginTurnID: "lead-turn", Socket: socket, SocketEpoch: "epoch", RuntimeSchema: 1}
				owners[owner.Slug], owners[owner.RootThreadID] = owner, owner
				id := strings.Repeat(letter, 32)
				req := monitoroperation.StartRequest{ID: id, Brief: "Synthetic proof contention", Source: monitoroperation.Source{
					Kind: "local", Argv: []string{"fixture"}, Cwd: workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: id}}
				client.loseReply = letter == "a"
				op, err := launch.Start(context.Background(), owner.RootThreadID, req)
				if letter == "a" {
					if err == nil || op.Launch.State != "submitting" {
						t.Fatalf("fixture A has no uncertain original submission: %v", err)
					}
					a = op
				} else {
					if err != nil {
						t.Fatal(err)
					}
					b = op
				}
			}
			exit := 0
			if _, err := launch.Report(context.Background(), b.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &exit}); err != nil {
				t.Fatal(err)
			}
			nativeWrites := serveWorkerMonitorLedger(t, socket, a)
			options := workerMonitorLedgerOptions(socket, state)
			options.ObserverOnly = false
			seed := codex.NewWithOptions(socket, options)
			defer seed.Close()
			seedCtx, cancelSeed := context.WithTimeout(context.Background(), 5*time.Second)
			receipt, err := seed.SendWithOptions(seedCtx, a.Launch.ThreadID, a.Launch.Envelope, a.Launch.MessageID, "monitor-launch:"+a.ID, a.Launch.Options)
			cancelSeed()
			if err != nil || receipt.TurnID != "original-worker-turn" {
				t.Fatalf("failed to seed the exact accepted ledger: %v", err)
			}
			writes := nativeWrites.Load()
			lockPath := options.SubmissionDatabasePath + ".lock"
			lock, err := os.OpenFile(lockPath, os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(func() { _ = lock.Close() })
			defer release()
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(watch)
			if _, err := unix.InotifyAddWatch(watch, lockPath, unix.IN_OPEN); err != nil {
				t.Fatal(err)
			}
			before, err := f.delivery.Store.Get(context.Background(), a.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.delivery.Resolve, f.delivery.LockSession = launch.Resolve, lockOwner
			f.delivery.LaunchSocket = socket
			transport, observer := &monitorWorkerTransport{}, &monitorWorkerObserver{}
			f.delivery.Transport, f.delivery.Observer = transport, observer
			lookups := 0
			f.delivery.LaunchProof = func(ctx context.Context, req monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
				lookups++
				got, err := monitoroperation.RunLaunchReceiptProofProcess(ctx, binary,
					[]string{"-test.run=^TestMonitorWorkerProofChild$", "--", "monitor-proof-fixture"}, state, req)
				if mode == "batch" && lookups == 1 {
					// Spend the rest of the batch in the fixture after the real
					// child joins. This exercises the next-pass cursor boundary.
					<-ctx.Done()
				}
				return got, err
			}
			opCursor, eventCursor := 0, 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			batch, item := 4*time.Second, 1300*time.Millisecond
			if mode == "batch" {
				batch, item = 1300*time.Millisecond, 3*time.Second
			}
			done := make(chan error, 1)
			go func() {
				done <- f.server.runMonitorOperations(ctx, f.delivery, &opCursor, &eventCursor, batch, item)
			}()
			poll := []unix.PollFd{{Fd: int32(watch), Events: unix.POLLIN}}
			deadline := time.Now().Add(5 * time.Second)
			var ready int
			for remaining := time.Until(deadline); remaining > 0; remaining = time.Until(deadline) {
				ready, err = unix.Poll(poll, int(remaining.Round(time.Millisecond).Milliseconds()))
				if !errors.Is(err, unix.EINTR) {
					break
				}
			}
			if err != nil || ready != 1 {
				cancel()
				release()
				<-done
				t.Fatalf("worker proof never opened the held persistent lock: %v", err)
			}
			if mode == "shutdown" {
				cancel()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("contended work did not stay uncertain")
				}
			case <-time.After(5 * time.Second):
				cancel()
				release()
				<-done
				t.Fatal("worker could not leave the held SDK lock")
			}
			if transport.sends != 1 || eventCursor != 1 || lookups != 1 || (len(observer.observed) == 1) != (mode == "item") {
				t.Fatalf("pass omitted planned delivery or cursor work: deliveries=%d proof=%d observed=%v", transport.sends, lookups, observer.observed)
			}
			pidData, err := os.ReadFile(filepath.Join(state, "proof-pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(pidData))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := unix.Wait4(pid, nil, unix.WNOHANG, nil); !errors.Is(err, unix.ECHILD) {
				t.Fatalf("worker child not joined: %v", err)
			}
			if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
				t.Fatalf("worker child still running: %v", err)
			}
			shortCtx, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			unlock, err := lockOwner(shortCtx, a.Owner.Slug)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := f.delivery.Store.Lock(shortCtx, a.ID)
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			same := schedulingDigest(tx.Operation) == schedulingDigest(before)
			tx.Close()
			unlock()
			if !same || nativeWrites.Load() != writes {
				t.Fatal("expired proof modified durable or native state")
			}
			release()
			observer.observed = nil
			if err := f.server.runMonitorOperations(context.Background(), f.delivery, &opCursor, &eventCursor, 7*time.Second, 4*time.Second); err != nil {
				t.Fatal(err)
			}
			wantFirst := a.Owner.Slug
			if mode != "item" {
				wantFirst = b.Owner.Slug
			}
			got, err := f.delivery.Store.Get(context.Background(), a.ID)
			if err != nil || got.Launch.Receipt == nil || *got.Launch.Receipt != receipt || lookups != 2 || len(observer.observed) != 2 ||
				observer.observed[0] != wantFirst || nativeWrites.Load() != writes || transport.sends != 1 {
				t.Fatalf("fresh pass lost cursor, exact receipt or delivery count: observed=%v err=%v", observer.observed, err)
			}
		})
	}
}

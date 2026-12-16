package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

func holdMonitorLedgerInitialization(t *testing.T, socket, state string) (awaitOpen func(), release func()) {
	t.Helper()
	path := withSubmissionStorage(socket, state, codex.ClientOptions{}).SubmissionDatabasePath + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = lock.Close() })
	t.Cleanup(release)
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(watch) })
	if _, err := unix.InotifyAddWatch(watch, path, unix.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if n, err := unix.Poll([]unix.PollFd{{Fd: int32(watch), Events: unix.POLLIN}}, 5000); err != nil || n != 1 {
			t.Fatalf("SDK did not reach the contended initialization lock: %d %v", n, err)
		}
		var event [128]byte
		if _, err := unix.Read(watch, event[:]); err != nil {
			t.Fatal(err)
		}
	}, release
}

type monitorReceiptProcessFixture struct {
	request                monitoroperation.LaunchReceiptRequest
	state, binary, pidFile string
	writes                 atomic.Int32
}

func newMonitorReceiptProcessFixture(t *testing.T) *monitorReceiptProcessFixture {
	t.Helper()
	root, state := t.TempDir(), t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &monitorReceiptProcessFixture{state: state, binary: binary, pidFile: filepath.Join(state, "fixture-child.pid")}
	t.Setenv("MONITOR_PROOF_FIXTURE_PID_FILE", f.pidFile)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	const id, project, thread = "11111111111111111111111111111111", "22222222-2222-2222-2222-222222222222", "predecessor-utility"
	key, _ := json.Marshal([]string{"monitor", id, "launch"})
	messageID := fmt.Sprintf("%x", sha256.Sum256(key))[:32]
	marker := "Internal monitor operation initialization " + id + " for exact utility " + thread + ". Bootstrap bookkeeping only. The following verification assignment defines the work to execute."
	rollout := filepath.Join(state, "utility.jsonl")
	data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":%q}]}}
`, thread, marker)
	if err := os.WriteFile(rollout, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(root, "work", "monitor-fixture")
	metadata := map[string]any{"id": thread, "cwd": cwd, "modelProvider": "openai", "projectId": project,
		"source": "vscode", "ephemeral": false, "path": rollout, "status": map[string]any{"type": "idle"}, "historyMode": "paginated"}
	socket := threadCommandAppServer(t, func(conn *websocket.Conn) error {
		defer conn.CloseNow()
		if err := threadCommandHandshake(conn); err != nil {
			return err
		}
		for {
			req, err := threadCommandReadObject(conn)
			if err != nil {
				return nil
			}
			var result any
			switch req["method"] {
			case "project/read":
				result = map[string]any{"project": map[string]any{"id": project, "name": "monitor " + id}}
			case "thread/read":
				result = map[string]any{"thread": metadata}
			case "thread/resume":
				f.writes.Add(1)
				result = map[string]any{"thread": metadata, "modelProvider": "openai"}
			case "thread/settings/update":
				f.writes.Add(1)
				result = map[string]any{}
			case "thread/turns/list":
				result = map[string]any{"data": []any{}}
			case "turn/start":
				f.writes.Add(1)
				result = map[string]any{"turn": map[string]any{"id": "original-turn"}}
			default:
				return fmt.Errorf("unexpected native method %v", req["method"])
			}
			if err := threadCommandWriteObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	f.request = monitoroperation.LaunchReceiptRequest{Workspace: root, Owner: monitoroperation.Owner{Slug: "monitor-fixture",
		RootThreadID: "original-lead", LeadThreadID: "active-lead", Incarnation: "fixture", Socket: socket, SocketEpoch: "old-epoch", Provider: "pool", RuntimeSchema: 4},
		OperationID: id, ProjectID: project, ThreadID: thread, BootstrapMarker: marker, MessageID: messageID, Envelope: "exact fixture assignment"}
	return f
}

func (f *monitorReceiptProcessFixture) lookup(ctx context.Context, mode string, request monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
	return monitoroperation.RunLaunchReceiptProofProcess(ctx, f.binary, []string{"-test.run=^TestMonitorLaunchProofChild$", "--", mode}, f.state, request)
}

func (f *monitorReceiptProcessFixture) assertJoined(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(f.pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	// The production parent called Wait before returning. There is no child
	// left to reap, and there is no still-running process for this PID.
	if _, err := unix.Wait4(pid, nil, unix.WNOHANG, nil); !errors.Is(err, unix.ECHILD) {
		t.Fatalf("helper was not joined: %v", err)
	}
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("helper process still exists: %v", err)
	}
}

func TestMonitorLaunchProofChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	if path := os.Getenv("MONITOR_PROOF_FIXTURE_PID_FILE"); path != "" {
		if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			os.Exit(1)
		}
	}
	mode := os.Args[len(os.Args)-1]
	if mode == "sdk" {
		if err := monitorLaunchProofCommand(nil, os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	var output bytes.Buffer
	if err := monitoroperation.ServeLaunchReceiptProof(os.Stdin, &output, func(string, monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
		return monitoroperation.LaunchReceiptResult{State: "unwritten"}, nil
	}); err != nil {
		os.Exit(1)
	}
	switch mode {
	case "zero":
		fmt.Fprintln(os.Stdout, "{}")
	case "trailing":
		fmt.Fprint(os.Stdout, output.String(), "{}")
	case "wrong-digest":
		fmt.Fprintf(os.Stdout, `{"requestDigest":%q,"result":{"state":"unwritten"}}`, strings.Repeat("0", 64))
	case "oversized":
		fmt.Fprint(os.Stdout, strings.Repeat("x", 8192))
	case "unclean":
		fmt.Fprint(os.Stdout, output.String())
		os.Exit(1)
	default:
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMonitorColdSDKLookupHonorsDeadline(t *testing.T) {
	for _, parentCanceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-cancel=%t", parentCanceled), func(t *testing.T) {
			f := newMonitorReceiptProcessFixture(t)
			awaitOpen, release := holdMonitorLedgerInitialization(t, f.request.Owner.Socket, f.state)
			timeout := 1300 * time.Millisecond
			if parentCanceled {
				timeout = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			type outcome struct {
				result monitoroperation.LaunchReceiptResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := f.lookup(ctx, "sdk", f.request)
				done <- outcome{result, err}
			}()
			awaitOpen()
			expected := context.DeadlineExceeded
			if parentCanceled {
				cancel()
				expected = context.Canceled
			}
			select {
			case got := <-done:
				if !errors.Is(got.err, expected) || got.result.State != "" || got.result.Receipt != nil {
					t.Fatalf("contended SDK lookup produced a result with expired authority: %v, %v", got.result.State, got.err)
				}
			case <-time.After(5 * time.Second):
				release()
				<-done
				t.Fatal("proof did not join while external ledger lock remained held")
			}
			f.assertJoined(t)
			if f.writes.Load() != 0 {
				t.Fatal("passive recovery wrote to the native thread")
			}
			release()
			fresh, closeFresh := context.WithTimeout(context.Background(), 4*time.Second)
			defer closeFresh()
			got, err := f.lookup(fresh, "sdk", f.request)
			if err != nil || got.State != "unwritten" || got.Receipt != nil {
				t.Fatalf("fresh exact proof did not distinguish authoritative unwritten: %v, %v", got.State, err)
			}
		})
	}
}

func TestMonitorLaunchProofRecoversOnlyOriginalSDKLedgerKey(t *testing.T) {
	f := newMonitorReceiptProcessFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	request := f.request
	// Seed the predecessor's ordinary SDK ledger through an actual keyed
	// submission to the mock native transport. Recovery must do zero writes.
	client := codex.NewWithOptions(request.Owner.Socket, withSubmissionStorage(request.Owner.Socket, f.state, codex.ClientOptions{}))
	defer client.Close()
	seed, err := client.SendWithOptions(ctx, request.ThreadID, request.Envelope, request.MessageID, "monitor-launch:"+request.OperationID, request.Options)
	if err != nil || seed.TurnID != "original-turn" {
		t.Fatalf("could not seed original acceptance: %v", err)
	}
	writes := f.writes.Load()
	got, err := f.lookup(ctx, "sdk", request)
	if err != nil || got.State != "accepted" || got.Receipt == nil || *got.Receipt != seed {
		t.Fatalf("original SDK acceptance did not recover: %v, %v", got.State, err)
	}
	for name, modify := range map[string]func(*monitoroperation.LaunchReceiptRequest){
		"envelope": func(r *monitoroperation.LaunchReceiptRequest) { r.Envelope = "other assignment" },
		"key":      func(r *monitoroperation.LaunchReceiptRequest) { r.MessageID = "other-message" },
		"options":  func(r *monitoroperation.LaunchReceiptRequest) { r.Options.Model = "other-model" },
		"marker":   func(r *monitoroperation.LaunchReceiptRequest) { r.BootstrapMarker = "other marker" },
		"project":  func(r *monitoroperation.LaunchReceiptRequest) { r.ProjectID = "33333333-3333-3333-3333-333333333333" },
		"thread":   func(r *monitoroperation.LaunchReceiptRequest) { r.ThreadID = "other-thread" },
	} {
		other := request
		modify(&other)
		result, err := f.lookup(ctx, "sdk", other)
		if err == nil || result.State != "" || f.writes.Load() != writes {
			t.Fatalf("%s conflict was consumed as evidence: %v, %v", name, result.State, err)
		}
	}
}

func TestMonitorLaunchProofRejectsMalformedAndUncleanResults(t *testing.T) {
	f := newMonitorReceiptProcessFixture(t)
	for _, mode := range []string{"zero", "trailing", "wrong-digest", "oversized", "unclean"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			got, err := f.lookup(ctx, mode, f.request)
			if err == nil || got.State != "" || got.Receipt != nil {
				t.Fatal("invalid proof became an unwritten result", err)
			}
			f.assertJoined(t)
		})
	}
}

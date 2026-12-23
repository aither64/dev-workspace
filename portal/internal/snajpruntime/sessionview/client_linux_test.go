package sessionview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	testSession  = "0123456789abcdef0123456789abcdef"
	testInstance = "89abcdef0123456789abcdef01234567"
	testRequest  = "1234567890abcdef1234567890abcdef"
	testQueue    = "234567890abcdef1234567890abcdef1"
)

var testIdentity = Identity{SessionID: testSession, InstanceID: testInstance}

type wireObject map[string]any

type ownerFixture struct {
	*testing.T
	conn *net.UnixConn
}

func (o ownerFixture) abort(format string, args ...any) {
	o.Helper()
	o.Errorf(format, args...)
	runtime.Goexit()
}

func fixtureSocket(t *testing.T, directory string) (*net.UnixListener, string) {
	t.Helper()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	socket := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	return listener, filepath.Join(directory, "view.sock")
}

func startOwner(t *testing.T, run func(ownerFixture)) string {
	t.Helper()
	listener, socket := fixtureSocket(t, t.TempDir())
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		conn, err := listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		run(ownerFixture{T: t, conn: conn})
	}()
	return socket
}

func (o ownerFixture) want(want wireObject) {
	o.Helper()
	fields, err := readMessage(o.conn)
	if err != nil {
		o.abort("read request: %v", err)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		o.abort("encode received request: %v", err)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		o.abort("encode expected request: %v", err)
	}
	if string(data) != string(expected) {
		var kind string
		fields.read("type", &kind)
		o.abort("unexpected %q owner request, wanted %q", kind, want["type"])
	}
}

func (o ownerFixture) reply(value wireObject) {
	o.Helper()
	data, err := json.Marshal(value)
	if err == nil {
		err = writeMessage(o.conn, data)
	}
	if err != nil {
		o.abort("write reply: %v", err)
	}
}

func (o ownerFixture) hello(features ...string) {
	o.Helper()
	o.want(wireObject{"type": "hello", "version": 1})
	o.reply(wireObject{"type": "capabilities", "version": 1, "session": testSession,
		"instance": testInstance, "features": append([]string{"observe"}, features...)})
}

func (o ownerFixture) bind() {
	o.Helper()
	o.want(wireObject{"type": "reserve"})
	o.reply(wireObject{"type": "reserved", "generation": 7})
	o.want(wireObject{"type": "commit", "generation": 7})
	o.reply(wireObject{"type": "bound", "generation": 7, "unrouted_drafts": true})
}

func (o ownerFixture) wantClose() {
	o.Helper()
	if _, err := readMessage(o.conn); err != io.EOF {
		o.Errorf("want connection close without another request, got %v", err)
	}
}

func dialTestOwner(t *testing.T, socket string) *Client {
	t.Helper()
	client, err := Dial(t.Context(), socket, testIdentity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func nativeState(seq, end int, hash string, active bool) wireObject {
	return wireObject{"type": "state", "state": wireObject{"seq": seq, "end": end, "sha256": hash,
		"schema": 4, "active": active, "provider": "fixture", "model": "model", "effort": "high",
		"service_tier": "", "queries": []any{}, "name": "fixture session"}}
}

func result(id string, status ReceiptStatus) wireObject {
	return wireObject{"type": "result", "id": id, "status": status}
}

func terminalResult(id string, status ReceiptStatus, seq int, event string) wireObject {
	value := result(id, status)
	value["seq"], value["event"], value["draft_cleared"] = seq, event, 0
	return value
}

func TestProbeIsPassiveAndVerifiesPeer(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) { o.hello("control"); o.wantClose() })
	identity, peer, err := Probe(t.Context(), socket, testSession)
	if err != nil || identity != testIdentity || peer.PID != int32(os.Getpid()) || peer.UID != uint32(os.Geteuid()) {
		t.Fatalf("identity %v, peer %v, error %v", identity, peer, err)
	}
}

func TestHelloRefusesInvalidIdentityAndSupport(t *testing.T) {
	for _, test := range []struct {
		name  string
		field string
		value any
		want  error
	}{
		{"wrong session", "session", testInstance, ErrIdentity},
		{"replacement owner", "instance", testSession, ErrIdentity},
		{"invalid instance", "instance", strings.ToUpper(testInstance), ErrIdentity},
		{"no observation", "features", []string{"control"}, ErrUnsupported},
		{"duplicate feature", "features", []string{"observe", "observe"}, ErrProtocol},
		{"wrong version", "version", 2, ErrProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.want(wireObject{"type": "hello", "version": 1})
				reply := wireObject{"type": "capabilities", "version": 1, "session": testSession,
					"instance": testInstance, "features": []string{"observe"}}
				reply[test.field] = test.value
				o.reply(reply)
				o.wantClose()
			})
			if client, err := Dial(t.Context(), socket, testIdentity); client != nil || err != test.want {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}
}

func TestSocketPathAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	_, socket := fixtureSocket(t, dir)
	if _, _, err := Probe(t.Context(), "view.sock", testSession); err != ErrIdentity {
		t.Fatalf("relative socket: %v", err)
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Probe(t.Context(), socket, testSession); err != ErrIdentity {
		t.Fatalf("shared socket: %v", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Probe(t.Context(), socket, testSession); err != ErrIdentity {
		t.Fatalf("shared directory: %v", err)
	}
	alternate := filepath.Join(t.TempDir(), "view.sock")
	if err := os.Symlink(socket, alternate); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Probe(t.Context(), alternate, testSession); err != ErrIdentity {
		t.Fatalf("socket symlink: %v", err)
	}
}

func TestProbeNeedsHello(t *testing.T) {
	seen := make(chan struct{})
	socket := startOwner(t, func(o ownerFixture) {
		o.want(wireObject{"type": "hello", "version": 1})
		close(seen)
		o.wantClose()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := Probe(ctx, socket, testSession)
		done <- err
	}()
	select {
	case <-seen:
	case err := <-done:
		t.Fatalf("probe returned before hello reply: %v", err)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("probe completed with no hello reply: %v", err)
	}
}

func TestObserveProgressAndRegression(t *testing.T) {
	hash := strings.Repeat("d", 64)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello()
		o.reply(nativeState(2, 100, hash, false))
		o.reply(nativeState(2, 100, hash, true))
		o.reply(nativeState(3, 125, strings.Repeat("e", 64), false))
		o.reply(nativeState(2, 100, hash, false))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if _, err := client.AcquireController(t.Context()); err != ErrUnsupported {
		t.Fatalf("unadvertised control: %v", err)
	}
	for index := range 3 {
		state, err := client.NextState(t.Context())
		if err != nil || state.Active != (index == 1) || state.Sequence != uint64(2+index/2) || state.Model != "model" {
			t.Fatalf("observation %d: %+v, %v", index, state, err)
		}
	}
	if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatalf("regression: %v", err)
	}
}

func TestControllerSubmissionAndCancelIntent(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", "submit", "queue", "receipts", "cancel", "detach")
		o.bind()
		o.want(wireObject{"type": "submit", "generation": 7, "id": testRequest, "text": "work"})
		o.reply(result(testRequest, Pending))
		o.reply(terminalResult(testRequest, Committed, 12, "steering_added"))
		o.want(wireObject{"type": "cancel", "generation": 7})
		o.reply(wireObject{"type": "control", "intent": "cancel"})
		o.want(wireObject{"type": "queue", "generation": 7, "id": testQueue, "text": "later"})
		o.reply(terminalResult(testQueue, Committed, 13, "future_turn_queued"))
		o.want(wireObject{"type": "detach", "generation": 7})
		o.reply(wireObject{"type": "detached"})
	})
	client := dialTestOwner(t, socket)
	controller, err := client.AcquireController(t.Context())
	if err != nil || controller.Generation != 7 || !controller.UnroutedDrafts {
		t.Fatalf("controller: %v, %v", controller, err)
	}
	stale := controller
	stale.Generation--
	if err := client.RequestCancel(t.Context(), stale); err != ErrStaleController {
		t.Fatalf("stale cancel: %v", err)
	}
	if _, err := client.Submit(t.Context(), controller, "bad", "work"); err != ErrInvalidInput {
		t.Fatalf("invalid input: %v", err)
	}
	pending, err := client.Submit(t.Context(), controller, testRequest, "work")
	if err != nil || pending != (Receipt{RequestID: testRequest, Status: Pending}) {
		t.Fatalf("pending: %v, %v", pending, err)
	}
	if _, err := client.LookupReceipt(t.Context(), testRequest); err != ErrPendingReceipt {
		t.Fatalf("lookup on the submitting connection: %v", err)
	}
	if err := client.RequestCancel(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
	committed, err := client.AwaitReceipt(t.Context(), testRequest)
	if err != nil || committed != (Receipt{RequestID: testRequest, Status: Committed, Sequence: 12, Event: "steering_added"}) {
		t.Fatalf("committed: %v, %v", committed, err)
	}
	queued, err := client.Queue(t.Context(), controller, testQueue, "later")
	if err != nil || queued.Status != Committed || queued.Event != "future_turn_queued" {
		t.Fatalf("queue: %v, %v", queued, err)
	}
	if err := client.Detach(t.Context(), controller); err != nil {
		t.Fatal(err)
	}
}

func TestControllerRefusals(t *testing.T) {
	t.Run("busy from another client", func(t *testing.T) {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello("control")
			o.want(wireObject{"type": "reserve"})
			o.reply(wireObject{"type": "error", "message": "session already has a controller or reservation"})
		})
		if _, err := dialTestOwner(t, socket).AcquireController(t.Context()); err != ErrControllerBusy {
			t.Fatalf("busy: %v", err)
		}
	})
	t.Run("reserve refusal is distinct from commit failure", func(t *testing.T) {
		for _, stage := range []string{"reserve", "commit"} {
			t.Run(stage, func(t *testing.T) {
				socket := startOwner(t, func(o ownerFixture) {
					o.hello("control")
					o.want(wireObject{"type": "reserve"})
					if stage == "commit" {
						o.reply(wireObject{"type": "reserved", "generation": 7})
						o.want(wireObject{"type": "commit", "generation": 7})
					}
					o.reply(wireObject{"type": "error", "message": "session already has a controller or reservation"})
				})
				_, err := dialTestOwner(t, socket).AcquireControllerWithReserveRefusal(t.Context())
				if !errors.Is(err, ErrControllerBusy) || errors.Is(err, ErrControllerReservationBusy) != (stage == "reserve") {
					t.Fatalf("%s failure classification = %v", stage, err)
				}
			})
		}
	})
	t.Run("mismatched bound response", func(t *testing.T) {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello("control")
			o.want(wireObject{"type": "reserve"})
			o.reply(wireObject{"type": "reserved", "generation": 7})
			o.want(wireObject{"type": "commit", "generation": 7})
			o.reply(wireObject{"type": "bound", "generation": 8, "unrouted_drafts": false})
			o.wantClose()
		})
		if _, err := dialTestOwner(t, socket).AcquireController(t.Context()); err != ErrProtocol {
			t.Fatalf("stale bound: %v", err)
		}
	})
	t.Run("stale cancel from owner", func(t *testing.T) {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello("control", "cancel")
			o.bind()
			o.want(wireObject{"type": "cancel", "generation": 7})
			o.reply(wireObject{"type": "error", "message": "stale controller generation"})
			o.wantClose()
		})
		client := dialTestOwner(t, socket)
		controller, err := client.AcquireController(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := client.RequestCancel(t.Context(), controller); err != ErrStaleController {
				t.Fatalf("stale cancel: %v", err)
			}
		}
	})
}

func TestPassiveReceiptLookup(t *testing.T) {
	for _, status := range []ReceiptStatus{Unknown, Pending, Committed, Discarded, Rejected} {
		t.Run(string(status), func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("receipts")
				o.want(wireObject{"type": "receipt", "id": testRequest})
				if status == Unknown || status == Pending {
					o.reply(result(testRequest, status))
				} else {
					o.reply(terminalResult(testRequest, status, 2, "input_received"))
				}
				o.wantClose()
			})
			receipt, err := dialTestOwner(t, socket).LookupReceipt(t.Context(), testRequest)
			if err != nil || receipt.Status != status || receipt.RequestID != testRequest ||
				(receipt.Sequence != 0) != (status == Committed) {
				t.Fatalf("lookup: %v, %v", receipt, err)
			}
		})
	}
}

func TestUncertainSubmissionKeepsExactID(t *testing.T) {
	for _, wrongID := range []bool{false, true} {
		t.Run(fmt.Sprint("mismatched ID ", wrongID), func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", "submit")
				o.bind()
				o.want(wireObject{"type": "submit", "generation": 7, "id": testRequest, "text": "work"})
				if wrongID {
					o.reply(terminalResult(testQueue, Committed, 5, "input_received"))
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			controller, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := client.Submit(t.Context(), controller, testRequest, "work")
			wantErr := io.EOF
			if wrongID {
				wantErr = ErrProtocol
			}
			if !errors.Is(err, wantErr) || receipt != (Receipt{RequestID: testRequest, Status: Unknown}) {
				t.Fatalf("uncertain input: %v, %v", receipt, err)
			}
		})
	}
}

func TestLargeSubmissionDrainsStateDuringWrite(t *testing.T) {
	text := strings.Repeat("x", 256<<10)
	socket := startOwner(t, func(o ownerFixture) {
		if err := o.conn.SetWriteBuffer(4096); err != nil {
			o.abort("limit peer write buffer: %v", err)
		}
		o.hello("control", "submit")
		o.bind()
		state := nativeState(4, 250, strings.Repeat("d", 64), false)
		state["state"].(wireObject)["skills_catalog"] = []string{text}
		o.reply(state)
		o.want(wireObject{"type": "submit", "generation": 7, "id": testRequest, "text": text})
		o.reply(terminalResult(testRequest, Committed, 5, "input_received"))
	})
	client := dialTestOwner(t, socket)
	if err := client.conn.SetWriteBuffer(4096); err != nil {
		t.Fatal(err)
	}
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := client.Submit(t.Context(), controller, testRequest, text)
	if err != nil || receipt.Status != Committed {
		t.Fatalf("large input: %v, %v", receipt, err)
	}
	state, err := client.NextState(t.Context())
	if err != nil || state.Sequence != 4 {
		t.Fatalf("interleaved state: %v, %v", state, err)
	}
}

func TestObservationCancellationClosesConnection(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) { o.hello(); o.wantClose() })
	client := dialTestOwner(t, socket)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	// This context exposes when the client has entered I/O setup.
	ctx = signalDeadline{Context: ctx, started: started}
	done := make(chan error, 1)
	go func() {
		_, err := client.NextState(ctx)
		done <- err
	}()
	<-started
	if _, err := client.AcquireController(t.Context()); err != ErrInProgress {
		t.Fatalf("concurrent operation did not refuse: %v", err)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("canceled observation: %v", err)
	}
}

type signalDeadline struct {
	context.Context
	started chan struct{}
}

func (ctx signalDeadline) Deadline() (time.Time, bool) {
	close(ctx.started)
	return ctx.Context.Deadline()
}

func TestUpdateDrainReservesWithoutBindingAndRechecksSameOwner(t *testing.T) {
	request := wireObject{"type": "drain_update", "generation": 7, "session": testSession,
		"instance": testInstance, "operation_id": testRequest}
	ack := wireObject{"type": "update_draining", "generation": 7, "session": testSession,
		"instance": testInstance, "operation_id": testRequest}
	for _, tc := range []struct {
		name       string
		unexpected wireObject
		want       error
	}{
		{name: "exact acknowledgement"},
		{name: "crossed generation", unexpected: wireObject{"generation": 8}, want: ErrProtocol},
		{name: "crossed session", unexpected: wireObject{"session": testInstance}, want: ErrProtocol},
		{name: "crossed instance", unexpected: wireObject{"instance": testSession}, want: ErrProtocol},
		{name: "crossed operation", unexpected: wireObject{"operation_id": testQueue}, want: ErrProtocol},
		{name: "extra field", unexpected: wireObject{"bound": true}, want: ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(owner ownerFixture) {
				owner.hello("control", UpdateDrainCapability)
				owner.want(wireObject{"type": "reserve"})
				owner.reply(wireObject{"type": "reserved", "generation": 7})
				owner.want(request)
				owner.reply(ack)
				owner.want(request)
				reply := wireObject{}
				for k, v := range ack {
					reply[k] = v
				}
				for k, v := range tc.unexpected {
					reply[k] = v
				}
				owner.reply(reply)
				owner.wantClose()
			})
			client := dialTestOwner(t, socket)
			drain, err := client.ReserveUpdateDrain(t.Context(), testRequest)
			if err != nil || client.generation != 0 {
				t.Fatalf("reserve = %v, binding generation = %d", err, client.generation)
			}
			if err := drain.Check(t.Context()); !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
			_ = drain.Close()
		})
	}
}

func TestUpdateDrainRefusesCompetingReservationAndLostReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
		want error
	}{
		{name: "competing controller", busy: true, want: ErrControllerReservationBusy},
		{name: "lost initial acknowledgement", want: io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(owner ownerFixture) {
				owner.hello("control", UpdateDrainCapability)
				owner.want(wireObject{"type": "reserve"})
				if tc.busy {
					owner.reply(wireObject{"type": "error", "message": "session already has a controller or reservation"})
					owner.wantClose()
					return
				}
				owner.reply(wireObject{"type": "reserved", "generation": 7})
				owner.want(wireObject{"type": "drain_update", "generation": 7, "session": testSession,
					"instance": testInstance, "operation_id": testRequest})
			})
			client := dialTestOwner(t, socket)
			if drain, err := client.ReserveUpdateDrain(t.Context(), testRequest); drain != nil || !errors.Is(err, tc.want) {
				t.Fatalf("unproved reservation = %v, %v", drain, err)
			}
		})
	}
}

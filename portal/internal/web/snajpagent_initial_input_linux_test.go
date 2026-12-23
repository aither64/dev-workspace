package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestInstalledSnajpagentInitialInputUsesAttestedStateAndPassiveRecovery(t *testing.T) {
	ctx := t.Context()
	s, prepared, receipt, spec := snajpagentTextCompositionFixture(t)
	peer := newSnajpagentCompositionPeer()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	withController := func(operation func(context.Context, *sessionlaunch.Controller, sessionlaunch.Progress) (sessionlaunch.Progress, error)) (sessionlaunch.Progress, error) {
		return s.withSnajpagentCreationController(ctx, receipt, spec, peer, peer, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
			progress, err := controller.Inspect(spec)
			if err != nil {
				return progress, err
			}
			controller.RequireInstalledStartAdmission = true
			return operation(ctx, controller, progress)
		})
	}
	state := func() initialInputFrame {
		return initialInputFrame{
			"seq": 1, "end": 64, "sha256": strings.Repeat("a", 64), "schema": 4,
			"active": false, "active_turn_id": nil, "provider": string(receipt.Request.Profile),
			"model": receipt.Request.Model, "effort": receipt.Request.Effort, "service_tier": "",
			"managed_new_off_v1": 1, "active_goal_count": 0, "goal_set_revision": 0,
		}
	}
	observe := func(w *initialInputWirePeer, observation initialInputFrame, goals bool) error {
		features := []string{"observe", "control", "submit", "receipts"}
		if goals {
			features = append(features, sessionview.GoalPauseCapability)
		}
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": peer.owner.SessionID, "instance": peer.owner.InstanceID, "features": features,
		}); err != nil {
			return err
		}
		return w.reply(initialInputFrame{"type": "state", "state": observation})
	}
	dispatch := func(endpoint snajpagentInitialInputEndpoint) error {
		_, err := withController(func(ctx context.Context, controller *sessionlaunch.Controller, progress sessionlaunch.Progress) (sessionlaunch.Progress, error) {
			return progress, s.dispatchSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, prepared.Wire, endpoint, nil, nil)
		})
		return err
	}
	for _, test := range []struct {
		name, field string
		value       any
	}{
		{name: "no goal observation"},
		{name: "unmarked", field: "managed_new_off_v1"},
		{name: "active", field: "active", value: true},
		{name: "active goals", field: "active_goal_count", value: 1},
		{name: "different provider", field: "provider", value: "different"},
		{name: "different model", field: "model", value: "different"},
		{name: "different effort", field: "effort", value: "different"},
	} {
		t.Run(test.name, func(t *testing.T) {
			observation := state()
			switch test.name {
			case "active":
				observation["active_turn_id"] = strings.Repeat("b", 32)
			case "active goals":
				observation["goal_set_revision"] = 1
			}
			if test.value == nil {
				delete(observation, test.field)
			} else {
				observation[test.field] = test.value
			}
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := observe(w, observation, test.name != "no goal observation"); err != nil {
					return err
				}
				return w.closed()
			})
			if err := dispatch(initialInputFixtureEndpoint(t, receipt, peer, socket)); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("unqualified owner state was not held: %v", err)
			}
			awaitInitialInputPeer(t, done)
			if _, err := os.Stat(s.snajpagentInitialInputPath(receipt)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied observation wrote an issuance: %v", err)
			}
		})
	}
	id := receipt.Request.InitialInput.OperationID
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := observe(w, state(), true); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
			return err
		}
		input := initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": prepared.Wire}
		if err := w.expect(input); err != nil {
			return err
		}
		issue, err := s.readSnajpagentInitialInput(receipt)
		if err != nil || issue.Observation.OperationID != id || issue.Wire != prepared.Wire {
			return fmt.Errorf("Submit reached the wire without the original issuance: %v", err)
		}
		return w.reply(initialInputFrame{"type": "result", "id": id, "status": "pending"})
	})
	if err := dispatch(initialInputFixtureEndpoint(t, receipt, peer, socket)); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("lost response did not hold: %v", err)
	}
	awaitInitialInputPeer(t, done)
	socket, done = startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		observation := state()
		observation["active"], observation["active_turn_id"] = true, strings.Repeat("b", 32)
		if err := observe(w, observation, true); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": id},
			initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}); err != nil {
			return err
		}
		return w.closed()
	})
	progress, err := withController(func(ctx context.Context, controller *sessionlaunch.Controller, progress sessionlaunch.Progress) (sessionlaunch.Progress, error) {
		issue, err := s.readSnajpagentInitialInput(receipt)
		if err != nil {
			return progress, err
		}
		return reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, issue, initialInputFixtureEndpoint(t, receipt, peer, socket))
	})
	if err != nil || progress.Phase != sessionlaunch.Ready || !snajpagentCommittedInput(progress.Input, id) {
		t.Fatalf("original active owner's passive proof did not complete: %s %v", progress.Phase, err)
	}
	awaitInitialInputPeer(t, done)
}

func TestSnajpagentInitialInputDispatchOnceAndReconcilesOriginalOwner(t *testing.T) {
	ctx := t.Context()
	s, prepared, receipt, spec := snajpagentTextCompositionFixture(t)
	peer := newSnajpagentCompositionPeer()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	neverResolve := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
		t.Fatal("unadmitted operation resolved an owner")
		return nil, nil, sessionlaunch.ErrHeld
	}
	if _, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, neverResolve); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("lookup without an admitted issuance: %v", err)
	}
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire+"\n", neverResolve); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("dispatch accepted changed input bytes: %v", err)
	}
	if _, err := os.Stat(s.snajpagentInitialInputPath(receipt)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused dispatch retained an issuance: %v", err)
	}

	id := receipt.Request.InitialInput.OperationID
	socket, finished := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		frames := []struct{ request, reply initialInputFrame }{
			{initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}},
			{initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}},
		}
		for _, frame := range frames {
			if err := w.exchange(frame.request, frame.reply); err != nil {
				return err
			}
		}
		if err := w.expect(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": prepared.Wire}); err != nil {
			return err
		}
		// The receipt and the matching one-shot issuance must exist before
		// the peer can observe a submit frame.
		issued, err := s.readSnajpagentInitialInput(receipt)
		if err != nil || issued.Wire != prepared.Wire || issued.Observation.BrowserID != receipt.Request.InitialInput.BrowserID {
			return fmt.Errorf("submit arrived without exact retained issuance: %v", err)
		}
		// Lose the connection after a pending observation. The portal may
		// only look up this same operation on a fresh connection.
		return w.reply(initialInputFrame{"type": "result", "id": id, "status": "pending"})
	})
	originalEndpoint := initialInputFixtureEndpoint(t, receipt, peer, socket)
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, originalEndpoint); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("uncertain submit did not hold: %v", err)
	}
	awaitInitialInputPeer(t, finished)
	before, err := os.ReadFile(s.snajpagentInitialInputPath(receipt))
	if err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if len(s.creations) != 0 {
		t.Fatal("startup added initial input evidence to the legacy queue")
	}
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, neverResolve); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("cold dispatch retried after original issuance: %v", err)
	}
	changed, err := s.readSnajpagentInitialInput(receipt)
	if err != nil {
		t.Fatal(err)
	}
	changed.Wire = "different rendered payload"
	data, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	path := s.snajpagentInitialInputPath(receipt)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, neverResolve); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("lookup attributed a receipt to different rendered text: %v", err)
	}
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}

	for _, status := range []string{"unknown", "pending", "replacement", "committed"} {
		t.Run(status, func(t *testing.T) {
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				owner := peer.owner.InstanceID
				if status == "replacement" {
					owner = strings.Repeat("5", 32)
				}
				if err := w.hello(peer.owner.SessionID, owner); err != nil {
					return err
				}
				if status != "replacement" {
					reply := initialInputFrame{"type": "result", "id": id, "status": status}
					if status == "committed" {
						reply["seq"], reply["event"], reply["draft_cleared"] = 15, "input_received", 0
					}
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, reply); err != nil {
						return err
					}
				}
				return w.closed()
			})
			result, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, initialInputFixtureEndpoint(t, receipt, peer, socket))
			awaitInitialInputPeer(t, done)
			if status == "committed" {
				if err != nil || result.Binding.State != "ready" || result.Binding.Revision != 3 {
					t.Fatalf("original exact receipt did not publish ready: %+v, %v", result.Binding, err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || result.Binding.State != "creating" || result.Binding.Revision != 2 {
				t.Fatalf("unproved receipt escaped creation hold: %+v, %v", result.Binding, err)
			}
			after, err := os.ReadFile(s.snajpagentInitialInputPath(receipt))
			if err != nil || !bytes.Equal(before, after) || peer.started != 1 || peer.workersStarted != 1 {
				t.Fatalf("passive reconciliation reissued an effect or rewrote evidence: %v", err)
			}
		})
	}
}

func TestSnajpagentInitialInputWithdrawalAfterControlAcquisition(t *testing.T) {
	ctx := t.Context()
	s, prepared, receipt, spec := snajpagentTextCompositionFixture(t)
	peer := newSnajpagentCompositionPeer()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	var withdrawn atomic.Bool
	s.config.CheckWorkspaceRegistration = func(context.Context, string, string) error {
		if withdrawn.Load() {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	id := receipt.Request.InitialInput.OperationID
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
			return err
		}
		if err := w.expect(initialInputFrame{"type": "commit", "generation": 7}); err != nil {
			return err
		}
		withdrawn.Store(true)
		if err := w.reply(initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
			return err
		}
		return w.closed()
	})
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, initialInputFixtureEndpoint(t, receipt, peer, socket)); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("withdrawn authority allowed input: %v", err)
	}
	awaitInitialInputPeer(t, done)

	path := s.snajpagentInitialInputPath(receipt)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	withdrawn.Store(false)
	socket, done = startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": id},
			initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
			return err
		}
		return w.closed()
	})
	endpoint := initialInputFixtureEndpoint(t, receipt, peer, socket)
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, endpoint); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("an uncertain dispatch was attempted again: %v", err)
	}
	if progress, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, endpoint); !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("unknown passive receipt escaped hold: %s, %v", progress.Phase, err)
	}
	awaitInitialInputPeer(t, done)
	assertManagedNewFile(t, path, original)
}

func initialInputFixtureEndpoint(t *testing.T, receipt snajpagentCreationReceipt, peer *snajpagentCompositionPeer, socket string) snajpagentInitialInputEndpoint {
	t.Helper()
	return func(ctx context.Context, ref sessionlaunch.InitialInputRef, _ string) (*sessionview.Client, func(context.Context) error, error) {
		if ref.Owner != peer.owner || ref.Conversation.NativeID != peer.owner.SessionID ||
			ref.Conversation.Incarnation != receipt.Snajpagent.LeadIncarnation ||
			ref.OperationID != receipt.Request.InitialInput.OperationID {
			t.Fatal("SV/1 endpoint was resolved for a different owner or request")
		}
		return dialSnajpagentInputFixture(ctx, socket, ref)
	}
}

// The fixture only handles short, complete SV/1 frames. The real inputadapter
// owns command construction, control admission, receipt parsing and lookup.
type initialInputFrame map[string]any

type initialInputWirePeer struct{ conn *net.UnixConn }

func startSnajpagentInitialInputPeer(t *testing.T, run func(*initialInputWirePeer) error) (string, <-chan error) {
	t.Helper()
	parent := filepath.Join(t.TempDir(), "owner")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", directory.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		directory.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		_ = directory.Close()
	})
	if err := os.Chmod(address, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err == nil {
			defer conn.Close()
			err = conn.SetDeadline(time.Now().Add(5 * time.Second))
		}
		if err == nil {
			err = run(&initialInputWirePeer{conn})
		}
		done <- err
	}()
	return filepath.Join(parent, "view.sock"), done
}

func awaitInitialInputPeer(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SV/1 fixture did not receive the expected exchange")
	}
}

func (w *initialInputWirePeer) hello(sessionID, ownerID string) error {
	return w.exchange(initialInputFrame{"type": "hello", "version": 1},
		initialInputFrame{"type": "capabilities", "version": 1, "session": sessionID, "instance": ownerID,
			"features": []string{"observe", "control", "submit", "receipts"}})
}

func (w *initialInputWirePeer) exchange(request, reply initialInputFrame) error {
	if err := w.expect(request); err != nil {
		return err
	}
	return w.reply(reply)
}

func (w *initialInputWirePeer) read() (initialInputFrame, error) {
	var header [24]byte
	if _, err := io.ReadFull(w.conn, header[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint32(header[4:8])
	if string(header[:4]) != "SV\x01\x01" || size <= 16 || size > 16384 ||
		binary.LittleEndian.Uint64(header[8:16]) != 0 || binary.LittleEndian.Uint64(header[16:]) != uint64(size-16) {
		return nil, errors.New("invalid request frame")
	}
	data := make([]byte, size-16)
	if _, err := io.ReadFull(w.conn, data); err != nil {
		return nil, err
	}
	var got initialInputFrame
	if err := json.Unmarshal(data, &got); err != nil {
		return nil, err
	}
	return got, nil
}

func (w *initialInputWirePeer) expect(want initialInputFrame) error {
	got, err := w.read()
	if err != nil {
		return err
	}
	actual, _ := json.Marshal(got)
	expected, _ := json.Marshal(want)
	if !bytes.Equal(actual, expected) {
		return fmt.Errorf("request = %s, want %s", actual, expected)
	}
	return nil
}

func (w *initialInputWirePeer) reply(value initialInputFrame) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	const fragmentBytes = 16*1024 - 16
	for offset := 0; offset < len(data); offset += fragmentBytes {
		piece := data[offset:min(len(data), offset+fragmentBytes)]
		frame := make([]byte, 24+len(piece))
		copy(frame, "SV\x01\x01")
		binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(piece)))
		binary.LittleEndian.PutUint64(frame[8:16], uint64(offset))
		binary.LittleEndian.PutUint64(frame[16:24], uint64(len(data)))
		copy(frame[24:], piece)
		n, err := w.conn.Write(frame)
		if err != nil {
			return err
		}
		if n != len(frame) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (w *initialInputWirePeer) closed() error {
	var next [1]byte
	if _, err := w.conn.Read(next[:]); err != io.EOF {
		return fmt.Errorf("passive lookup did not close without another request: %v", err)
	}
	return nil
}

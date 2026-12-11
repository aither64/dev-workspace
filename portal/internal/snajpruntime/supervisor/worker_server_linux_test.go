//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func serveWorkerFixture(t *testing.T, scope WorkerScope, launch func(context.Context, WorkerScope, WorkerRequest) (WorkerReceipt, error)) string {
	t.Helper()
	dir, err := os.Open(scope.InstanceDirectory)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir, scope.Host, &workerServer{scope: scope, launch: launch}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("worker fixture did not shut down")
		}
		_ = dir.Close()
	})
	waitFor(t, func() bool {
		info, err := os.Lstat(filepath.Join(scope.InstanceDirectory, "control.sock"))
		return err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0o600
	})
	return fmt.Sprintf("/proc/self/fd/%d/control.sock", dir.Fd())
}

func exchangeWorkerFixture(t *testing.T, address string, input []byte, drop bool) []byte {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(input); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if drop {
		return nil
	}
	body, err := io.ReadAll(conn)
	if err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatal(err)
	}
	return body
}

func TestWorkerWireStagesExactLeadAndInspectsLostReply(t *testing.T) {
	scope, request, member := workerFixture(t)
	if err := os.Mkdir(filepath.Join(member, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	var starts atomic.Int32
	release := make(chan struct{})
	address := serveWorkerFixture(t, scope, func(ctx context.Context, runtime WorkerScope, r WorkerRequest) (WorkerReceipt, error) {
		return launchWorker(ctx, runtime, r, func(ctx context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
			if native.Executable != scope.Executable || native.AuthDirectory != scope.AuthDirectory {
				t.Error("worker fields overrode trusted runtime scope")
			}
			starts.Add(1)
			select {
			case <-ctx.Done():
				return ownerlaunch.Owner{}, ownerlaunch.ErrUncertain
			case <-release:
			}
			owner := workerIdentity(scope)
			if r.Action == WorkerResume {
				owner.InstanceID = strings.Repeat("d", 32)
			}
			return owner, nil
		}, prohibitVerify(t))
	})
	ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	if repeated, err := StageWorker(scope.InstanceDirectory, scope.Host, request); err != nil || repeated != ref {
		t.Fatalf("same stage was not idempotent: %+v, %v", repeated, err)
	}
	changed := request
	changed.Name += " different"
	if _, err := StageWorker(scope.InstanceDirectory, scope.Host, changed); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("same UUID could be overwritten: %v", err)
	}

	wire := WorkerWireRequest{Version: WorkerWireVersion, Host: scope.Host.WorkerHost(), Worker: ref}
	exchange := func(request WorkerWireRequest, drop bool) WorkerWireReply {
		t.Helper()
		data, err := request.Encode()
		if err != nil {
			t.Fatal(err)
		}
		body := exchangeWorkerFixture(t, address, data, drop)
		if drop {
			return WorkerWireReply{}
		}
		reply, err := DecodeWorkerReply(body, request)
		if err != nil {
			t.Fatalf("invalid worker reply %q: %v", body, err)
		}
		return reply
	}
	wire.Operation = WorkerWireInspect
	if reply := exchange(wire, false); reply.Outcome != WorkerMissing || reply.Receipt != nil {
		t.Fatalf("staging caused a launch: %+v", reply)
	}
	wire.Operation = WorkerWireResume
	if reply := exchange(wire, false); reply.Outcome != WorkerRejected {
		t.Fatalf("resume accepted start descriptor: %+v", reply)
	}
	wire.Operation = WorkerWireStart
	wrongHost := wire
	wrongHost.Host.InvocationID = strings.Repeat("e", 32)
	wrongDigest := wire
	wrongDigest.Worker.Digest = strings.Repeat("e", 64)
	for _, refused := range []WorkerWireRequest{wrongHost, wrongDigest} {
		if reply := exchange(refused, false); reply.Outcome != WorkerRejected {
			t.Fatalf("mismatched staged request returned %+v", reply)
		}
	}
	data, err := wire.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range [][]byte{
		append(bytes.Clone(data), []byte("{}\n")...),
		bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		bytes.Replace(data, []byte(`"member":"lead"`), []byte(`"member":"lead","executable":"/bad"`), 1),
		bytes.Repeat([]byte{'x'}, WorkerWireLimit+1),
	} {
		if body := exchangeWorkerFixture(t, address, input, false); len(body) != 0 {
			t.Fatal("malformed frame returned a reply")
		}
	}
	if starts.Load() != 0 {
		t.Fatal("unadmitted worker operation reached the launcher")
	}

	exchange(wire, true)
	waitFor(t, func() bool { return starts.Load() == 1 })
	inspect := wire
	inspect.Operation = WorkerWireInspect
	if reply := exchange(inspect, false); reply.Outcome != WorkerHeld || reply.Receipt != nil {
		t.Fatalf("passive inspect during launch returned %+v", reply)
	}
	if reply := exchange(wire, false); reply.Outcome != WorkerHeld || starts.Load() != 1 {
		t.Fatalf("duplicate in-flight start returned %+v", reply)
	}
	close(release)
	waitFor(t, func() bool {
		reply := exchange(inspect, false)
		return reply.Outcome == WorkerFound && reply.Receipt.State == WorkerReady
	})
	if reply := exchange(wire, false); reply.Outcome != WorkerFound || starts.Load() != 1 {
		t.Fatalf("exact retry duplicated effects: %+v", reply)
	}

	resume := resumeWorker(request, resumeID, workerIdentity(scope))
	ref, err = StageWorker(scope.InstanceDirectory, scope.Host, resume)
	if err != nil {
		t.Fatal(err)
	}
	wire.Operation, wire.Worker = WorkerWireResume, ref
	if reply := exchange(wire, false); reply.Outcome != WorkerFound || reply.Receipt.State != WorkerReady ||
		reply.Receipt.Owner.SessionID != resume.SessionID || starts.Load() != 2 {
		t.Fatalf("exact staged resume returned %+v", reply)
	}
	if reply := exchange(inspect, false); reply.Outcome != WorkerConflict || reply.Receipt != nil {
		t.Fatalf("prior inspect returned a successor receipt: %+v", reply)
	}
}

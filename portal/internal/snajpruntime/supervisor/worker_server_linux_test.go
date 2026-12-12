//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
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

func serveWorkerFixture(t *testing.T, worker *workerServer) string {
	t.Helper()
	scope := worker.scope
	dir, err := os.Open(scope.InstanceDirectory)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir, scope.Host, worker) }()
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
	address := serveWorkerFixture(t, &workerServer{scope: scope, launch: func(ctx context.Context, runtime WorkerScope, r WorkerRequest) (WorkerReceipt, error) {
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
	}})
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
	// The prior v1 stage and wire bytes are still exactly the literal lead
	// form. A common new encoder and decoder alone would not prove this.
	hostJSON, err := json.Marshal(wire.Host)
	if err != nil {
		t.Fatal(err)
	}
	legacyRequest := fmt.Sprintf(`{"id":%q,"member":"lead","action":"start","working_directory":%q,"config_digest":%q,"name":%q}`,
		request.ID, request.WorkingDirectory, request.ConfigDigest, request.Name)
	stage := fmt.Sprintf("{\"schema\":1,\"host\":%s,\"request\":%s}\n", hostJSON, legacyRequest)
	stageBytes, err := os.ReadFile(filepath.Join(member, "requests", request.ID+".json"))
	if err != nil || string(stageBytes) != stage || ref.Digest != sumHex([]byte(stage)) {
		t.Fatalf("v1 stage differs from the original form: %v", err)
	}
	wire.Operation = WorkerWireStart
	legacyWire := fmt.Sprintf(`{"version":1,"operation":"worker-start","host":%s,"worker":{"member":"lead","request_id":%q,"digest":%q}}`,
		hostJSON, request.ID, ref.Digest)
	if raw, err := wire.Encode(); err != nil || string(raw) != legacyWire+"\n" {
		t.Fatalf("v1 wire differs from the original form: %v", err)
	}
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
	ownerJSON, err := json.Marshal(workerIdentity(scope))
	if err != nil {
		t.Fatal(err)
	}
	previousJSON, err := json.Marshal(ownerlaunch.Owner{})
	if err != nil {
		t.Fatal(err)
	}
	legacyReply := fmt.Sprintf(`{"request":%s,"outcome":"found","receipt":{"request_id":%q,"state":"ready","owner":%s,"previous_owner":%s}}`,
		legacyWire, request.ID, ownerJSON, previousJSON)
	if reply := exchangeWorkerFixture(t, address, data, false); string(reply) != legacyReply+"\n" {
		t.Fatalf("v1 receipt differs from the original form: %q", reply)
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

func TestWorkerWireMemberReservedStartAndPassiveRecovery(t *testing.T) {
	scope, lead, leadDir := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	leadOwner := workerIdentity(scope)
	leadReceipt, err := launchWorker(t.Context(), scope, lead,
		func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) { return leadOwner, nil }, prohibitVerify(t))
	if err != nil || leadReceipt.State != WorkerReady {
		t.Fatalf("ready predecessor: %+v, %v", leadReceipt, err)
	}
	leadRecordPath := filepath.Join(leadDir, workerRecordName)
	leadRecord, err := os.ReadFile(leadRecordPath)
	if err != nil {
		t.Fatal(err)
	}

	member := WorkerRequest{ID: resumeID, Member: "implementer0", Action: WorkerStart,
		WorkingDirectory: scope.Host.Descriptor.Workspace, Name: "reserved fixture member",
		AddID: laterID, MemberIncarnation: strings.Repeat("c", 64)}
	memberDir := filepath.Join(scope.InstanceDirectory, "members", member.Member)
	for _, name := range []string{"requests", "dotdir"} {
		if err := os.MkdirAll(filepath.Join(memberDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	memberConfig := []byte("# private synthetic member settings\n[agent]\nmodel = none\n")
	member.ConfigDigest = sumHex(memberConfig)
	configPath := filepath.Join(memberDir, "config.ini")
	if err := os.WriteFile(configPath, memberConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StageWorker(scope.InstanceDirectory, scope.Host, member); !errors.Is(err, ErrIdentity) {
		t.Fatalf("v1 could stage a member: %v", err)
	}
	ref, err := StageMember(scope.InstanceDirectory, scope.Host, member)
	if err != nil || ref != member.stageRef(ref.Digest) {
		t.Fatalf("stage lost member custody: %+v, %v", ref, err)
	}
	if again, err := StageMember(scope.InstanceDirectory, scope.Host, member); err != nil || again != ref {
		t.Fatalf("exact stage retry changed the reference: %+v, %v", again, err)
	}
	changed := member
	changed.MemberIncarnation = strings.Repeat("f", 64)
	if _, err := StageMember(scope.InstanceDirectory, scope.Host, changed); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("staging changed the frozen incarnation: %v", err)
	}

	wire := WorkerWireRequest{Version: MemberWorkerWireVersion, Operation: WorkerWireStart, Host: scope.Host.WorkerHost(), Worker: ref}
	memberOwner := leadOwner
	memberOwner.SessionID, memberOwner.InstanceID = strings.Repeat("3", 32), strings.Repeat("4", 32)
	var starts, admitted atomic.Int32
	var granted atomic.Bool
	release := make(chan struct{})
	server := &workerServer{scope: scope,
		admitMember: func(_ context.Context, observed Observation, proof WorkerWireRequest, frozen WorkerRequest) error {
			admitted.Add(1)
			retained, err := InspectWorker(scope, "lead")
			if err != nil || !granted.Load() || retained != leadReceipt || observed != scope.Host ||
				proof.Worker != ref || proof.Host != wire.Host || frozen != member {
				return ErrIdentity
			}
			return nil
		},
		launch: func(ctx context.Context, current WorkerScope, request WorkerRequest) (WorkerReceipt, error) {
			return launchWorker(ctx, current, request, func(ctx context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
				retained, err := inspectWorkerAttempt(scope, member.Member)
				if err != nil || retained.State != WorkerPending || retained.Request != member {
					t.Errorf("native start preceded the exact durable attempt: %+v, %v", retained.receipt(), err)
				}
				if native.Dotdir != filepath.Join(memberDir, "dotdir") || native.Dotdir == filepath.Join(leadDir, "dotdir") ||
					native.ConfigPath != configSnapshot(memberDir, member.ID) || native.WorkingDirectory != member.WorkingDirectory ||
					native.Executable != scope.Executable || native.AuthDirectory != scope.AuthDirectory || current.Host != scope.Host {
					t.Error("member native request changed the frozen scope")
				}
				config, err := os.ReadFile(native.ConfigPath)
				if err != nil || !bytes.Equal(config, memberConfig) {
					t.Errorf("member config snapshot differs: %v", err)
				}
				starts.Add(1)
				select {
				case <-release:
					return memberOwner, nil
				case <-ctx.Done():
					return ownerlaunch.Owner{}, ownerlaunch.ErrUncertain
				}
			}, prohibitVerify(t))
		},
	}
	// An installed nil reader and a different selected executable each
	// refuse the exact stage before it reaches the launcher.
	for _, refused := range []*workerServer{
		{scope: scope, launch: server.launch},
		{scope: WorkerScope{
			Host: scope.Host, InstanceDirectory: scope.InstanceDirectory, AuthDirectory: scope.AuthDirectory,
			Executable: "/nix/store/" + strings.Repeat("e", 32) + "-different/bin/snajpagent",
		}, admitMember: server.admitMember, launch: server.launch},
	} {
		if reply := refused.handle(t.Context(), wire); reply.Outcome != WorkerRejected || reply.Receipt != nil {
			t.Fatalf("missing reader or changed closure returned %+v", reply)
		}
	}
	address := serveWorkerFixture(t, server)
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
			t.Fatalf("invalid member reply: %q, %v", body, err)
		}
		return reply
	}

	if reply := exchange(wire, false); reply.Outcome != WorkerRejected || starts.Load() != 0 {
		t.Fatalf("same-UID member launch without a grant: %+v", reply)
	}
	granted.Store(true)
	for name, change := range map[string]func(*WorkerWireRequest){
		"host":        func(w *WorkerWireRequest) { w.Host.InvocationID = strings.Repeat("e", 32) },
		"address":     func(w *WorkerWireRequest) { w.Worker.Member = "implementer1" },
		"reference":   func(w *WorkerWireRequest) { w.Worker.RequestID = laterID },
		"digest":      func(w *WorkerWireRequest) { w.Worker.Digest = strings.Repeat("e", 64) },
		"add":         func(w *WorkerWireRequest) { w.Worker.AddID = startID },
		"incarnation": func(w *WorkerWireRequest) { w.Worker.MemberIncarnation = strings.Repeat("e", 64) },
	} {
		wrong := wire
		change(&wrong)
		if reply := exchange(wrong, false); reply.Outcome != WorkerRejected || reply.Receipt != nil {
			t.Fatalf("changed %s returned %+v", name, reply)
		}
	}
	for name, change := range map[string]func(*WorkerWireRequest){
		"v1 member":     func(w *WorkerWireRequest) { w.Version = WorkerWireVersion },
		"v2 lead":       func(w *WorkerWireRequest) { w.Worker.Member = "lead" },
		"member resume": func(w *WorkerWireRequest) { w.Operation = WorkerWireResume },
		"new version":   func(w *WorkerWireRequest) { w.Version++ },
	} {
		wrong := wire
		change(&wrong)
		if _, err := wrong.Encode(); !errors.Is(err, ErrIdentity) {
			t.Fatalf("%s encoded: %v", name, err)
		}
		raw, err := workerJSON(wrong, WorkerWireLimit)
		if err != nil {
			t.Fatal(err)
		}
		if body := exchangeWorkerFixture(t, address, raw, false); len(body) != 0 {
			t.Fatalf("%s returned a reply: %q", name, body)
		}
	}
	inspect := wire
	inspect.Operation = WorkerWireInspect
	if reply := exchange(inspect, false); reply.Outcome != WorkerMissing || reply.Receipt != nil ||
		starts.Load() != 0 || admitted.Load() != 2 {
		t.Fatalf("staged member had effects or invalid requests reached admission: %+v", reply)
	}

	exchange(wire, true)
	waitFor(t, func() bool { return starts.Load() == 1 })
	if reply := exchange(inspect, false); reply.Outcome != WorkerHeld || reply.Receipt != nil {
		t.Fatalf("in-flight member inspect returned %+v", reply)
	}
	close(release)
	waitFor(t, func() bool {
		reply := exchange(inspect, false)
		return reply.Outcome == WorkerFound && reply.Receipt.State == WorkerReady && reply.Receipt.Owner == memberOwner
	})
	if reply := exchange(wire, false); reply.Outcome != WorkerHeld || reply.Receipt != nil {
		t.Fatalf("post-issue duplicate member start did not require inspect: %+v", reply)
	}
	granted.Store(false)
	if reply := exchange(inspect, false); reply.Outcome != WorkerRejected || reply.Receipt != nil {
		t.Fatalf("revoked member inspection exposed a receipt: %+v", reply)
	}
	unchangedLead, err := os.ReadFile(leadRecordPath)
	if err != nil || !bytes.Equal(unchangedLead, leadRecord) || starts.Load() != 1 {
		t.Fatalf("member exchange changed lead bytes or repeated the native start: %v", err)
	}
}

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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"golang.org/x/sys/unix"
)

func TestHostWriterChannel(t *testing.T) {
	for _, tool := range []HostTool{{Name: "build_status"}, {Name: "session_tasks", LegacyTasks: true}} {
		t.Run(tool.Name, func(t *testing.T) { testHostWriterChannel(t, tool) })
	}
}

func testHostWriterChannel(t *testing.T, tool HostTool) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	parent, child, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	witness := workerOutcomeWitness{receipt: WorkerReceipt{State: WorkerReady, Owner: ownerlaunch.Owner{
		SessionID: "test", InstanceID: "instance", PID: int32(os.Getpid())}}}
	call := strings.Repeat("a", 32)
	turn := strings.Repeat("b", 32)
	packet := []byte(fmt.Sprintf(`{"v":%d,"type":"call","session":"test","instance":"instance","name":%q,"turn":%q,"call_id":%q,"arguments":{"action":"list"}}`, tool.version(), tool.Name, turn, call))
	done := make(chan struct{})
	var calls int
	go func() {
		defer close(done)
		serveHostCalls(ctx, hostChannel{tool, parent}, witness, func(_ context.Context, id string, args json.RawMessage) HostResult {
			calls++
			if id != turn || string(args) != `{"action":"list"}` {
				return HostResult{Status: "rejected", Text: "wrong call"}
			}
			return HostResult{Status: "committed", Text: "test item"}
		})
	}()
	if _, err := child.Write(packet); err != nil {
		t.Fatal(err)
	}
	var buf [1024]byte
	n, err := child.Read(buf[:])
	key := "output"
	if tool.LegacyTasks {
		key = "text"
	}
	if err != nil || !bytes.Contains(buf[:n], []byte(fmt.Sprintf(`%q:"test item"`, key))) {
		t.Fatal(n, err, string(buf[:n]))
	}
	if _, err := child.Write(packet); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if calls != 1 {
			t.Fatal("replayed call")
		}
	case <-ctx.Done():
		t.Fatal("repeated call did not retire the channel")
	}
}

func TestFullWorkerUsesOnlyItsWriterSessionTool(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "writer")
	hostHome := filepath.Join(root, "owner")
	sessionHome := filepath.Join(root, "session")
	hostBin := filepath.Join(root, "host-bin")
	sessionTools := filepath.Join(app, "share", "dev-workspace", "session-tools")
	for _, directory := range []string{hostBin, sessionTools, filepath.Join(app, "bin")} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", hostHome)
	t.Setenv("PATH", hostBin)
	t.Setenv("SSL_CERT_FILE", "/fixture/host-ca")
	t.Setenv("CREDENTIALS_DIRECTORY", "/fixture/systemd")
	t.Setenv("OPENAI_API_KEY", "synthetic-secret")
	public := filepath.Join(app, "bin", "dev-session")
	if err := os.WriteFile(public, []byte("#!/bin/sh\nprintf '%s\\n' \"$DEV_WORKSPACE_HOST_HOME\" \"$HOME\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../bin/dev-session", filepath.Join(sessionTools, "dev-session")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(hostBin, "dev-session"), filepath.Join(hostBin, "git"), filepath.Join(app, "bin", "git")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	scope, request, directory := workerFixture(t)
	scope.Environment = workerEnvironment("")
	server := workerServer{scope: scope, fullEnvironment: workerEnvironment(app)}
	t.Setenv("HOME", "/different-supervisor-home")
	t.Setenv("PATH", "/different-supervisor-path")

	solo := request
	solo.IRCControl = true
	if !slices.Equal(server.scopeForRequest(solo).Environment, scope.Environment) {
		t.Fatal("Solo IRC request changed its environment")
	}
	request.IRCControl, request.ManagedNewV1 = true, strings.Repeat("a", 64)
	var err error
	request.HostContext, request.HostContextSHA256, err = TeamHostContext("Fixture lead.", []string{"lead", "implementer0"})
	if err != nil {
		t.Fatal(err)
	}
	full := server.scopeForRequest(request)
	cmd := exec.Command("/bin/sh", "-ec", "command -v dev-session; command -v git; dev-session")
	cmd.Env = append(slices.Clone(full.Environment), "HOME="+sessionHome)
	output, err := cmd.CombinedOutput()
	want := strings.Join([]string{filepath.Join(sessionTools, "dev-session"), filepath.Join(hostBin, "git"), hostHome, sessionHome, ""}, "\n")
	if err != nil || string(output) != want {
		t.Fatalf("bare CLI lookup with a native tool HOME: %q, %v", output, err)
	}
	for _, entry := range full.Environment {
		if strings.HasPrefix(entry, "CREDENTIALS_DIRECTORY=") || strings.HasPrefix(entry, "OPENAI_API_KEY=") {
			t.Fatal("worker environment included a private host variable")
		}
	}
	if !slices.Contains(full.Environment, "SSL_CERT_FILE=/fixture/host-ca") {
		t.Fatal("host CA path was lost")
	}
	binding, err := full.binding()
	if err != nil {
		t.Fatal(err)
	}
	record := workerAttempt{Schema: 1, Binding: binding, Request: request, State: WorkerPending}
	if err := writeWorkerAttempt(directory, record, syncWorkerDirectory); err != nil {
		t.Fatal(err)
	}
	if receipt, got := server.lookup(request); got != WorkerFound || receipt == nil || *receipt != record.receipt() {
		t.Fatalf("Inspect lost the exact environment binding: %s", got)
	}
	if _, err := inspectWorkerAttempt(scope, request.Member); !errors.Is(err, ErrWorkerHeld) {
		t.Fatalf("ordinary environment accepted a Full binding: %v", err)
	}
}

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

func TestWorkerWireLateInitialLeadStart(t *testing.T) {
	for _, name := range []string{
		"start", "lost reply", "denied", "inspect", "stale host", "stale stage",
		"early partial", "late partial", "late rights", "extra frame",
		"replacement", "later binding", "already ready", "unmanaged",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scope, request, member := workerFixture(t)
			if scope.Host.ControlGroup == "/" || !validPath(scope.Host.ControlGroup) {
				t.Skip("requires a non-root cgroup v2")
			}
			scope.Host.Descriptor.BindingRevision = 1
			switch name {
			case "replacement":
				scope.Host.Descriptor.ReplacesRequestID = laterID
			case "later binding":
				scope.Host.Descriptor.BindingRevision = 2
			}
			scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
			scope.managedNew = name != "unmanaged"
			request.ManagedNewV1 = strings.Repeat("a", 64)
			if err := os.Mkdir(filepath.Join(member, "requests"), 0700); err != nil {
				t.Fatal(err)
			}
			ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
			if err != nil {
				t.Fatal(err)
			}
			var starts atomic.Int32
			owner := workerIdentity(scope)
			server := &workerServer{scope: scope, launch: func(ctx context.Context, runtime WorkerScope, staged WorkerRequest) (WorkerReceipt, error) {
				return launchWorker(ctx, runtime, staged, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
					starts.Add(1)
					if staged != request || native.ManagedNewV1 != request.ManagedNewV1 {
						return ownerlaunch.Owner{}, ErrIdentity
					}
					return owner, nil
				}, prohibitVerify(t))
			}}
			if name == "already ready" {
				server.managedReady.Store(&workerOutcomeWitness{})
			}
			address := serveWorkerFixture(t, server)
			wire := WorkerWireRequest{Version: WorkerWireVersion, Operation: WorkerWireStart, Host: scope.Host.WorkerHost(), Worker: ref}
			switch name {
			case "inspect":
				wire.Operation = WorkerWireInspect
			case "stale host":
				wire.Host.InvocationID = strings.Repeat("e", 32)
			case "stale stage":
				wire.Worker.Digest = strings.Repeat("e", 64)
			}
			frame, err := wire.Encode()
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: address, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
				t.Fatal(err)
			}
			wait := observeTimeout + 250*time.Millisecond
			if name != "early partial" {
				time.Sleep(wait)
			}
			switch name {
			case "denied":
				// The admission returned without sending any worker bytes.
			case "early partial", "late partial", "late rights":
				if _, err = conn.Write(frame[:1]); err == nil {
					if name == "late rights" {
						file, openErr := os.Open(filepath.Join(member, "config.ini"))
						if openErr != nil {
							t.Fatal(openErr)
						}
						defer file.Close()
						_, _, err = conn.WriteMsgUnix(frame[1:], unix.UnixRights(int(file.Fd())), nil)
					} else {
						time.Sleep(wait)
						_, err = conn.Write(frame[1:])
					}
				}
			default:
				if name == "extra frame" {
					frame = append(frame, frame...)
				}
				_, err = conn.Write(frame)
			}
			wantStart := name == "start" || name == "lost reply"
			if err != nil && (wantStart || !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET)) {
				t.Fatalf("write initial lead frame: %v", err)
			}
			_ = conn.CloseWrite()
			if name == "lost reply" {
				_ = conn.Close()
			} else {
				body, err := io.ReadAll(conn)
				if err != nil && !errors.Is(err, syscall.ECONNRESET) {
					t.Fatal(err)
				}
				if !wantStart {
					if len(body) != 0 || starts.Load() != 0 || server.mutation.Load() != 0 {
						t.Fatalf("unadmitted frame dispatched: reply bytes=%d starts=%d", len(body), starts.Load())
					}
					return
				}
				reply, err := DecodeWorkerReply(body, wire)
				if err != nil || reply.Outcome != WorkerFound || reply.Receipt == nil || reply.Receipt.Owner != owner {
					t.Fatalf("late Start reply = %+v, %v", reply, err)
				}
			}
			inspect := wire
			inspect.Operation = WorkerWireInspect
			inspectBody, err := inspect.Encode()
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool {
				body := exchangeWorkerFixture(t, address, inspectBody, false)
				reply, err := DecodeWorkerReply(body, inspect)
				return err == nil && reply.Outcome == WorkerFound && reply.Receipt != nil && reply.Receipt.Owner == owner
			})
			if starts.Load() != 1 {
				t.Fatalf("late Start has %d native effects", starts.Load())
			}
		})
	}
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
	scope.managedSessionV1 = true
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
		"v1 member":   func(w *WorkerWireRequest) { w.Version = WorkerWireVersion },
		"v2 lead":     func(w *WorkerWireRequest) { w.Worker.Member = "lead" },
		"new version": func(w *WorkerWireRequest) { w.Version++ },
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
	resume := wire
	resume.Operation = WorkerWireResume
	if _, err := resume.Encode(); !errors.Is(err, ErrIdentity) {
		t.Fatal("member Resume encoded without local predecessor proof", err)
	}
	raw, err := workerJSON(resume, WorkerWireLimit)
	if err != nil {
		t.Fatal(err)
	}
	var rejected WorkerWireReply
	if body := exchangeWorkerFixture(t, address, raw, false); decodeWorkerJSON(body, WorkerWireLimit, &rejected) != nil ||
		rejected.Request != resume || rejected.Outcome != WorkerRejected || rejected.Receipt != nil {
		t.Fatal("the supervisor accepted Resume against a staged Start")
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

func TestManagedNewWorkerAttemptIsInspectOnly(t *testing.T) {
	for _, outcome := range []WorkerState{WorkerReady, WorkerUnknown} {
		t.Run(string(outcome), func(t *testing.T) {
			scope, request, member := workerFixture(t)
			if scope.Host.ControlGroup == "/" || !validPath(scope.Host.ControlGroup) {
				t.Skip("requires a non-root cgroup v2")
			}
			if err := os.Mkdir(filepath.Join(member, "requests"), 0o700); err != nil {
				t.Fatal(err)
			}
			scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
			prepared, err := providerconfig.Prepare(providerconfig.Config{
				GatewayBaseURL: "http://127.0.0.1:41234/v1", GatewayKeyFile: filepath.Join(scope.AuthDirectory, "fixture-key"),
				GatewayExactTokenCountOff: true,
				Primary:                   providerconfig.Selection{Profile: providerconfig.Gateway, Model: providerconfig.Model{ID: "fixture-model", Effort: "low"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(member, "config.ini")
			if err := os.WriteFile(configPath, prepared.INI, 0o600); err != nil {
				t.Fatal(err)
			}
			request.ConfigDigest = sumHex(prepared.INI)
			snapshot := configSnapshot(member, request.ID)
			legacy := request
			legacy.ID = laterID
			legacyRef, err := StageWorker(scope.InstanceDirectory, scope.Host, legacy)
			if err != nil {
				t.Fatal(err)
			}
			request.ManagedNewV1 = strings.Repeat("a", 64)
			ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
			if err != nil {
				t.Fatal(err)
			}
			if expected, err := LeadStageRef(scope.Host, request); err != nil || expected != ref {
				t.Fatalf("exact stage not bound: %+v, %v", expected, err)
			}
			replaced := request
			replaced.ManagedNewV1 = strings.Repeat("b", 64)
			if replacement, err := LeadStageRef(scope.Host, replaced); err != nil || replacement == ref {
				t.Fatalf("foreign commitment stage = %+v, %v", replacement, err)
			}
			owner := workerIdentity(scope)
			starts, launchCalls := 0, 0
			var launchErr error
			server := &workerServer{scope: scope, launch: func(ctx context.Context, runtime WorkerScope, r WorkerRequest) (WorkerReceipt, error) {
				launchCalls++
				if r != request {
					t.Fatalf("Start did not reopen the original staged request: %+v", r)
				}
				receipt, err := launchWorker(ctx, runtime, r, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
					starts++
					if native.ManagedNewV1 != request.ManagedNewV1 || native.ConfigDigest != request.ConfigDigest ||
						native.ConfigPath != snapshot || native.Cgroup != scope.Host.ControlGroup ||
						native.Executable != scope.Executable || native.AuthDirectory != scope.AuthDirectory {
						t.Fatalf("managed launch escaped the authorized scope: %+v", native)
					}
					data, err := readPrivateWorkerFile(native.ConfigPath, workerConfigLimit)
					if err != nil || !bytes.Equal(data, prepared.INI) {
						t.Fatalf("native launch did not receive the exact private snapshot: %v", err)
					}
					if outcome == WorkerUnknown {
						return owner, ownerlaunch.ErrUncertain
					}
					return owner, nil
				}, prohibitVerify(t))
				launchErr = err
				return receipt, err
			}}
			wire := WorkerWireRequest{Version: WorkerWireVersion, Operation: WorkerWireStart, Host: scope.Host.WorkerHost(), Worker: ref}
			if got := server.handle(t.Context(), wire); got.Outcome != WorkerRejected || starts != 0 {
				t.Fatalf("unmarked generation issued managed startup: %+v", got)
			}
			if _, err := os.Stat(filepath.Join(member, workerRecordName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied startup wrote a record: %v", err)
			}
			server.scope.managedNew = true
			bad := wire
			bad.Worker = legacyRef
			if got := server.handle(t.Context(), bad); got.Outcome != WorkerRejected || starts != 0 {
				t.Fatalf("marked generation downgraded: %+v", got)
			}
			bad = wire
			bad.Host.InvocationID = strings.Repeat("9", 32)
			if got := server.handle(t.Context(), bad); got.Outcome != WorkerRejected || starts != 0 {
				t.Fatalf("wrong invocation entered launch: %+v", got)
			}
			if outcome == WorkerReady {
				selector := "provider = " + string(providerconfig.Gateway) + "\n"
				section := "[provider " + string(providerconfig.Gateway) + "]"
				if bytes.Count(prepared.INI, []byte(selector)) != 1 || bytes.Count(prepared.INI, []byte(section)) != 1 {
					t.Fatal("renderer did not emit the exact gateway selector and section")
				}
				changed := strings.NewReplacer(selector, "provider = renamed-gateway\n", section, "[provider renamed-gateway]").Replace(string(prepared.INI))
				if err := os.WriteFile(configPath, []byte(changed), 0o600); err != nil {
					t.Fatal(err)
				}
				blocked := server.handle(t.Context(), wire)
				if blocked.Outcome != WorkerConflict || blocked.Receipt != nil || launchCalls != 1 || starts != 0 ||
					!errors.Is(launchErr, ErrWorkerConflict) || !strings.Contains(launchErr.Error(), "worker config digest differs") {
					t.Fatalf("changed config did not fail at the launch digest check: %+v, %v, launches=%d, starts=%d", blocked, launchErr, launchCalls, starts)
				}
				for _, path := range []string{filepath.Join(member, workerRecordName), snapshot} {
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("changed config wrote %s: %v", filepath.Base(path), err)
					}
				}
				if err := os.WriteFile(configPath, prepared.INI, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := server.handle(t.Context(), wire)
			if got.Receipt == nil || got.Receipt.State != outcome || got.Receipt.Owner != owner || starts != 1 {
				t.Fatalf("first managed startup = %+v, %d starts", got, starts)
			}
			if snapshots, err := filepath.Glob(filepath.Join(member, "config-*.ini")); err != nil || len(snapshots) != 1 || snapshots[0] != snapshot {
				t.Fatalf("managed startup snapshots = %v, %v", snapshots, err)
			}
			if got := server.handle(t.Context(), wire); got.Outcome != WorkerHeld || starts != 1 {
				t.Fatalf("startup replay = %+v, %d starts", got, starts)
			}
			wire.Operation = WorkerWireInspect
			got = server.handle(t.Context(), wire)
			if got.Outcome != WorkerFound || got.Receipt == nil || got.Receipt.State != outcome || got.Receipt.Owner != owner || starts != 1 {
				t.Fatalf("inspect advanced startup = %+v, %d starts", got, starts)
			}
			if receipt, err := launchWorker(t.Context(), server.scope, request,
				func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
					t.Fatal("direct managed replay reached launch")
					return ownerlaunch.Owner{}, nil
				}, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || receipt.State != outcome {
				t.Fatalf("direct replay promoted %s to %s, %v", outcome, receipt.State, err)
			}
			resume := resumeWorker(request, resumeID, owner)
			if _, err := launchWorker(t.Context(), server.scope, resume, nil, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) {
				t.Fatalf("managed original allowed ordinary Resume: %v", err)
			}
			for _, rejected := range []WorkerRequest{
				{ID: startID, Member: "lead", Action: WorkerStart, WorkingDirectory: request.WorkingDirectory,
					ConfigDigest: request.ConfigDigest, Name: "fixture", ManagedNewV1: strings.Repeat("A", 64)},
				{ID: resumeID, Member: "lead", Action: WorkerResume, WorkingDirectory: request.WorkingDirectory,
					ConfigDigest: request.ConfigDigest, SessionID: owner.SessionID, PreviousRequestID: startID, ManagedNewV1: request.ManagedNewV1},
				{ID: startID, Member: "other", Action: WorkerStart, WorkingDirectory: request.WorkingDirectory,
					ConfigDigest: request.ConfigDigest, Name: "other", AddID: laterID, MemberIncarnation: request.ManagedNewV1,
					ManagedNewV1: request.ManagedNewV1, AllowPrimarySelection: true},
			} {
				if err := rejected.validate(scope.Host.Descriptor.Workspace); !errors.Is(err, ErrIdentity) {
					t.Fatalf("invalid mixed request accepted: %+v, %v", rejected, err)
				}
			}
		})
	}
}

func TestManagedNewInspectRequiresSyncedReady(t *testing.T) {
	for _, mode := range []string{"failed sync", "lost reply"} {
		t.Run(mode, func(t *testing.T) {
			fail := mode == "failed sync"
			scope, request, directory := workerFixture(t)
			if scope.Host.ControlGroup == "/" || !validPath(scope.Host.ControlGroup) {
				t.Skip("requires a non-root cgroup v2")
			}
			scope.managedNew = true
			scope.managedSessionV1 = true
			scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
			request.ManagedNewV1 = strings.Repeat("a", 64)
			if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
				t.Fatal(err)
			}
			ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
			if err != nil {
				t.Fatal(err)
			}
			binding, err := scope.binding()
			if err != nil {
				t.Fatal(err)
			}
			owner := workerIdentity(scope)
			visible := make(chan struct{})
			release := make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			var starts, syncs atomic.Int32
			server := &workerServer{scope: scope, launch: func(_ context.Context, _ WorkerScope, r WorkerRequest) (WorkerReceipt, error) {
				starts.Add(1)
				record := workerAttempt{Schema: 1, Binding: binding, Request: r, Owner: owner}
				return finishWorkerWithSync(directory, &record, WorkerReady, nil, func(path string) error {
					syncs.Add(1)
					close(visible)
					<-release
					if fail {
						return errors.New("fixture directory sync failure")
					}
					return syncWorkerDirectory(path)
				})
			}}
			start := WorkerWireRequest{Version: WorkerWireVersion, Host: scope.Host.WorkerHost(), Worker: ref, Operation: WorkerWireStart}
			inspect := start
			inspect.Operation = WorkerWireInspect
			var done chan WorkerWireReply
			var address string
			if fail {
				done = make(chan WorkerWireReply, 1)
				go func() { done <- server.handle(t.Context(), start) }()
			} else {
				address = serveWorkerFixture(t, server)
				data, err := start.Encode()
				if err != nil {
					t.Fatal(err)
				}
				exchangeWorkerFixture(t, address, data, true)
			}
			select {
			case <-visible:
			case <-t.Context().Done():
				t.Fatal("canceled before Ready publication")
			case <-time.After(2 * time.Second):
				t.Fatal("Ready publication did not reach directory sync")
			}
			record, err := readWorkerAttempt(directory, binding, request.Member)
			if err != nil || record.State != WorkerReady || record.Owner != owner {
				t.Fatalf("Ready rename was not visible before sync: %+v, %v", record, err)
			}
			if got := server.handle(t.Context(), inspect); got.Outcome != WorkerHeld || got.Receipt != nil {
				t.Fatalf("read overlapped publication: %+v", got)
			}
			close(release)
			if fail {
				reply := <-done
				if reply.Outcome != WorkerHeld || reply.Receipt == nil || reply.Receipt.State != WorkerUnknown {
					t.Fatalf("sync failure returned %+v", reply)
				}
				if got := server.handle(t.Context(), inspect); got.Outcome != WorkerHeld || got.Receipt != nil {
					t.Fatalf("failed sync became grant-bearing Ready: %+v", got)
				}
			} else {
				waitFor(t, func() bool { return server.mutation.Load()%2 == 0 })
				data, err := inspect.Encode()
				if err != nil {
					t.Fatal(err)
				}
				reply, err := DecodeWorkerReply(exchangeWorkerFixture(t, address, data, false), inspect)
				if err != nil || reply.Outcome != WorkerFound || reply.Receipt == nil || *reply.Receipt != record.receipt() {
					t.Fatalf("lost successful reply did not recover: %+v, %v", reply, err)
				}
				replacement := &workerServer{scope: scope}
				if got := replacement.handle(t.Context(), inspect); got.Outcome != WorkerHeld || got.Receipt != nil {
					t.Fatalf("replacement without a local witness granted Ready: %+v", got)
				}
				changed := record
				changed.Owner.StartTicks++
				if err := writeWorkerAttempt(directory, changed, syncWorkerDirectory); err != nil {
					t.Fatal(err)
				}
				if got := server.handle(t.Context(), inspect); got.Outcome != WorkerHeld || got.Receipt != nil {
					t.Fatalf("receipt diverging from the witness granted Ready: %+v", got)
				}
				retained, err := readWorkerAttempt(directory, binding, request.Member)
				if err != nil || retained != changed {
					t.Fatalf("held Inspect changed the receipt: %v", err)
				}
			}
			if got := server.handle(t.Context(), start); got.Outcome != WorkerHeld || starts.Load() != 1 || syncs.Load() != 1 {
				t.Fatalf("managed replay became a mutation: %+v, starts=%d syncs=%d", got, starts.Load(), syncs.Load())
			}
		})
	}
}

func stageMemberOutcomeFixture(t *testing.T, scope WorkerScope, request WorkerRequest, member, id, addID string) (WorkerRequest, WorkerWireRequest, string) {
	t.Helper()
	request.Member, request.ID, request.AddID = member, id, addID
	request.MemberIncarnation = sumHex([]byte(member))
	directory := filepath.Join(scope.InstanceDirectory, "members", member)
	if err := os.MkdirAll(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "config.ini"), []byte("[agent]\nmodel = none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref, err := StageMember(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	return request, WorkerWireRequest{Version: MemberWorkerWireVersion,
		Host: scope.Host.WorkerHost(), Worker: ref, Operation: WorkerWireStart}, directory
}

func TestFreshManagedMemberUsesItsOwnWitness(t *testing.T) {
	scope, lead, leadDirectory := workerFixture(t)
	scope.Host.ControlGroup = "/fixture.slice/team.scope"
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	lead.ManagedNewV1 = strings.Repeat("a", 64)
	if err := os.Mkdir(filepath.Join(leadDirectory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	leadRef, err := StageWorker(scope.InstanceDirectory, scope.Host, lead)
	if err != nil {
		t.Fatal(err)
	}
	startLead := WorkerWireRequest{Version: WorkerWireVersion, Host: scope.Host.WorkerHost(), Worker: leadRef, Operation: WorkerWireStart}
	fresh := lead
	fresh.ManagedNewV1 = strings.Repeat("b", 64)
	member, startMember, memberDirectory := stageMemberOutcomeFixture(t, scope, fresh, "implementer0", resumeID, laterID)
	if ref, err := MemberStageRef(scope.Host, member); err != nil || ref != startMember.Worker {
		t.Fatalf("fresh member stage differs from its frozen reference: %v", err)
	}
	ordinary := fresh
	ordinary.ManagedNewV1 = ""
	ordinary, startOrdinary, _ := stageMemberOutcomeFixture(t, scope, ordinary, "implementer1",
		"823f8068-b684-419a-8faa-60f934e7e473", laterID)
	binding, err := scope.binding()
	if err != nil {
		t.Fatal(err)
	}
	launches := 0
	server := &workerServer{scope: scope,
		admitMember: func(_ context.Context, observed Observation, wire WorkerWireRequest, frozen WorkerRequest) error {
			if observed == scope.Host && (wire.Worker == startMember.Worker && frozen == member ||
				wire.Worker == startOrdinary.Worker && frozen == ordinary) {
				return nil
			}
			return ErrIdentity
		},
		launch: func(_ context.Context, _ WorkerScope, request WorkerRequest) (WorkerReceipt, error) {
			launches++
			directory, owner := leadDirectory, workerIdentity(scope)
			if request == member {
				directory = memberDirectory
				owner.SessionID, owner.InstanceID = strings.Repeat("c", 32), strings.Repeat("d", 32)
			}
			record := workerAttempt{Schema: 1, Binding: binding, Request: request, Owner: owner}
			return finishWorker(directory, &record, WorkerReady, nil)
		}}
	if reply := server.handle(t.Context(), startOrdinary); reply.Outcome != WorkerRejected || launches != 0 {
		t.Fatalf("ordinary member entered a qualified scope: %+v", reply)
	}
	for _, wire := range []WorkerWireRequest{startLead, startMember} {
		if reply := server.handle(t.Context(), wire); reply.Outcome != WorkerFound || reply.Receipt == nil || reply.Receipt.State != WorkerReady {
			t.Fatalf("fresh worker was not witnessed: %+v", reply)
		}
	}
	for _, wire := range []WorkerWireRequest{startLead, startMember} {
		wire.Operation = WorkerWireInspect
		if reply := server.handle(t.Context(), wire); reply.Outcome != WorkerFound || reply.Receipt == nil || reply.Receipt.State != WorkerReady {
			t.Fatalf("other worker replaced the original witness: %+v", reply)
		}
	}
	startMember.Operation = WorkerWireInspect
	replacement := &workerServer{scope: scope, admitMember: server.admitMember}
	if reply := replacement.handle(t.Context(), startMember); reply.Outcome != WorkerHeld || reply.Receipt != nil || launches != 2 {
		t.Fatalf("replacement recovered a terminal witness: %+v", reply)
	}
}

func TestMemberInspectRequiresOriginalSyncedOutcome(t *testing.T) {
	for _, outcome := range []WorkerState{WorkerReady, WorkerRefused} {
		for _, mode := range []string{"failed sync", "lost reply"} {
			t.Run(string(outcome)+"/"+mode, func(t *testing.T) {
				scope, lead, leadDir := workerFixture(t)
				scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
				scope.managedSessionV1 = true
				request, start, directory := stageMemberOutcomeFixture(t, scope, lead, "implementer0", startID, laterID)
				second, secondStart, secondDir := stageMemberOutcomeFixture(t, scope, lead, "implementer1", resumeID, "823f8068-b684-419a-8faa-60f934e7e473")
				binding, err := scope.binding()
				if err != nil {
					t.Fatal(err)
				}
				owner := workerIdentity(scope)
				secondOwner := owner
				secondOwner.SessionID = strings.Repeat("d", 32)
				secondOwner.InstanceID = strings.Repeat("e", 32)
				var cause error
				if outcome == WorkerRefused {
					owner = ownerlaunch.Owner{}
					cause = ownerlaunch.ErrOccupied
				}
				var starts, secondStarts, checks atomic.Int32
				var granted atomic.Bool
				granted.Store(true)
				visible, release := make(chan struct{}), make(chan struct{})
				var releaseSync sync.Once
				resumeSync := func() { releaseSync.Do(func() { close(release) }) }
				defer resumeSync()
				var pauseInspect atomic.Bool
				admitted, continueInspect := make(chan struct{}), make(chan struct{})
				var releaseInspect sync.Once
				resumeInspect := func() { releaseInspect.Do(func() { close(continueInspect) }) }
				defer resumeInspect()
				type launchResult struct {
					receipt WorkerReceipt
					err     error
				}
				returned := make(chan launchResult, 1)
				server := &workerServer{scope: scope,
					admitMember: func(_ context.Context, host Observation, wire WorkerWireRequest, frozen WorkerRequest) error {
						checks.Add(1)
						if granted.Load() && host == scope.Host && wire.Host == start.Host &&
							((wire.Worker == start.Worker && frozen == request) || (wire.Worker == secondStart.Worker && frozen == second)) {
							if frozen == request && wire.Operation == WorkerWireInspect && pauseInspect.CompareAndSwap(true, false) {
								close(admitted)
								<-continueInspect
							}
							return nil
						}
						return ErrIdentity
					},
					launch: func(_ context.Context, _ WorkerScope, request WorkerRequest) (WorkerReceipt, error) {
						record := workerAttempt{Schema: 1, Binding: binding, Request: request, Owner: owner}
						if request.Member == second.Member {
							secondStarts.Add(1)
							record.Owner = secondOwner
							return finishWorker(secondDir, &record, WorkerReady, nil)
						}
						if starts.Add(1) != 1 {
							return WorkerReceipt{}, ErrWorkerConflict
						}
						receipt, err := finishWorkerWithSync(directory, &record, outcome, cause, func(path string) error {
							close(visible)
							<-release
							if mode == "failed sync" {
								return errors.New("fixture directory sync failure")
							}
							return syncWorkerDirectory(path)
						})
						returned <- launchResult{receipt, err}
						return receipt, err
					},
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
						t.Fatalf("invalid v2 reply: %v", err)
					}
					return reply
				}
				expect := func(reply WorkerWireReply, want WorkerOutcome, receipt *WorkerReceipt) {
					t.Helper()
					if reply.Outcome != want || (reply.Receipt == nil) != (receipt == nil) ||
						(receipt != nil && *reply.Receipt != *receipt) {
						t.Errorf("v2 reply = %+v, want %s receipt %v", reply, want, receipt)
					}
				}
				exchange(start, true) // A subsequent Inspect uses a separate connection.
				select {
				case <-visible:
				case <-time.After(2 * time.Second):
					t.Fatal("terminal rename did not reach directory sync")
				}
				record, err := readWorkerAttempt(directory, binding, request.Member)
				if err != nil || record.State != outcome || record.Owner != owner {
					t.Fatalf("terminal bytes were not visible before sync: %+v, %v", record, err)
				}
				receipt := record.receipt()
				inspect := start
				inspect.Operation = WorkerWireInspect
				expect(exchange(inspect, false), WorkerHeld, nil)
				resumeSync()
				result := <-returned
				waitFor(t, func() bool { return server.mutation.Load()%2 == 0 })
				failed := mode == "failed sync"
				if failed {
					if !errors.Is(result.err, ErrWorkerHeld) || result.receipt.State != WorkerUnknown || result.receipt.RequestID != request.ID {
						t.Fatalf("failed sync did not preserve the unknown launch: %+v", result)
					}
					expect(exchange(inspect, false), WorkerHeld, nil)
				} else {
					if result.receipt != receipt || (outcome == WorkerReady && result.err != nil) ||
						(outcome == WorkerRefused && !errors.Is(result.err, ErrWorkerHeld)) {
						t.Fatalf("synced launch returned wrong outcome: %+v", result)
					}
					expect(exchange(inspect, false), WorkerFound, &receipt)
				}
				replacement := &workerServer{scope: scope, admitMember: server.admitMember}
				expect(replacement.handle(t.Context(), inspect), WorkerHeld, nil)
				expect(exchange(start, false), WorkerHeld, nil)
				if starts.Load() != 1 {
					t.Fatal("Inspect or duplicate Start repeated the attempt")
				}
				if got, err := readWorkerAttempt(directory, binding, request.Member); err != nil || got != record {
					t.Fatalf("held or successful Inspect rewrote the attempt: %v", err)
				}
				if failed {
					return
				}

				// Start a read in an even generation, then complete a separate
				// member mutation before the read checks its terminal witness.
				pauseInspect.Store(true)
				overlapped := make(chan WorkerWireReply, 1)
				go func() { overlapped <- server.handle(t.Context(), inspect) }()
				select {
				case <-admitted:
				case <-time.After(2 * time.Second):
					t.Fatal("terminal Inspect did not reach Add admission")
				}
				secondReady := exchange(secondStart, false)
				resumeInspect()
				expect(<-overlapped, WorkerHeld, nil)
				if secondReady.Outcome != WorkerFound || secondReady.Receipt == nil || secondReady.Receipt.Owner != secondOwner {
					t.Fatalf("independent second member = %+v", secondReady)
				}
				secondInspect := secondStart
				secondInspect.Operation = WorkerWireInspect
				expect(exchange(secondInspect, false), WorkerFound, secondReady.Receipt)
				expect(exchange(inspect, false), WorkerFound, &receipt)

				before := checks.Load()
				granted.Store(false)
				expect(exchange(inspect, false), WorkerRejected, nil)
				if checks.Load() != before+1 {
					t.Fatal("positive witness bypassed current Add admission")
				}
				granted.Store(true)
				changed := record
				changed.Owner = secondOwner
				if err := writeWorkerAttempt(directory, changed, syncWorkerDirectory); err != nil {
					t.Fatal(err)
				}
				expect(exchange(inspect, false), WorkerHeld, nil)
				expect(exchange(secondInspect, false), WorkerFound, secondReady.Receipt)
				for _, state := range []WorkerState{WorkerPending, WorkerUnknown} {
					observed := record
					observed.State, observed.Owner = state, ownerlaunch.Owner{}
					if err := writeWorkerAttempt(directory, observed, syncWorkerDirectory); err != nil {
						t.Fatal(err)
					}
					passive := observed.receipt()
					expect(exchange(inspect, false), WorkerFound, &passive)
				}
				if err := os.Remove(filepath.Join(directory, workerRecordName)); err != nil {
					t.Fatal(err)
				}
				expect(exchange(inspect, false), WorkerMissing, nil)
				expect(exchange(start, false), WorkerHeld, nil)
				if starts.Load() != 1 || secondStarts.Load() != 1 {
					t.Fatal("v2 inspection or duplicate Start ran another launch")
				}
				if _, err := os.Stat(filepath.Join(leadDir, workerRecordName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("v2 witness changed the lead path: %v", err)
				}
			})
		}
	}
}

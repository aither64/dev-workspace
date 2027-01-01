//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

const (
	startID  = "b7f85f08-230d-4c7f-9f4d-5205c6e8ed72"
	resumeID = "0c665334-5e1e-4e15-ab71-81222be8e2a2"
	laterID  = "08d09502-fff9-453a-ae95-e4557a2eb9f9"
)

func workerFixture(t *testing.T) (WorkerScope, WorkerRequest, string) {
	t.Helper()
	launch, descriptor := launchFixture(t)
	host := Observation{Version: protocolVersion, Descriptor: descriptor, Digest: launch.Digest,
		InvocationID: launch.InvocationID, PID: os.Getpid()}
	if err := host.identifyProcess(); err != nil {
		t.Fatal(err)
	}
	scope := WorkerScope{Host: host, InstanceDirectory: launch.InstanceDirectory,
		Executable:    "/nix/store/" + strings.Repeat("d", 32) + "-snajpagent/bin/snajpagent",
		AuthDirectory: filepath.Join(descriptor.Workspace, "auth"), Environment: []string{"LANG=C.UTF-8"}}
	directory := filepath.Join(scope.InstanceDirectory, "members", "lead")
	for _, dir := range []string{filepath.Join(directory, "dotdir"), scope.AuthDirectory} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := []byte("[agent]\nmodel = none\n")
	if err := os.WriteFile(filepath.Join(directory, "config.ini"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	return scope, WorkerRequest{ID: startID, Member: "lead", Action: WorkerStart, Name: "test owner",
		WorkingDirectory: descriptor.Workspace, ConfigDigest: sumHex(config)}, directory
}

func workerIdentity(scope WorkerScope) ownerlaunch.Owner {
	return ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 1, StartTicks: 1, BootID: scope.Host.BootID}
}

func resumeWorker(prior WorkerRequest, id string, owner ownerlaunch.Owner) WorkerRequest {
	return WorkerRequest{ID: id, Action: WorkerResume, Member: prior.Member, SessionID: owner.SessionID,
		ConfigDigest: prior.ConfigDigest, WorkingDirectory: prior.WorkingDirectory, PreviousRequestID: prior.ID}
}

func prohibitVerify(t *testing.T) func(context.Context, string, string, ownerlaunch.Owner) error {
	t.Helper()
	return func(context.Context, string, string, ownerlaunch.Owner) error {
		t.Error("unexpected passive native probe")
		return ErrIdentity
	}
}

func TestForkRoleLaunchPinsOnePrivateStageAndInspectsLostReply(t *testing.T) {
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew, scope.managedSessionV1, scope.nativeWholeFork = true, true, true
	seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 300, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32)}
	canary := "private inherited text"
	for i := 0; i < 10; i++ {
		seed.Rows = append(seed.Rows, ownerlaunch.ForkRoleRow{Role: "user", Text: canary + strings.Repeat("x", 14000)})
	}
	payload, commitment, err := seed.Encode()
	if err != nil || len(payload) <= workerStageLimit {
		t.Fatalf("test seed must exceed stage record bound: %v", err)
	}
	request.ForkRole, request.ManagedNewV1 = commitment, commitment.SHA256
	requests := filepath.Join(directory, "requests")
	if err := os.Mkdir(requests, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := StageWorker(scope.InstanceDirectory, scope.Host, request); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing role payload staged a worker: %v", err)
	}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, seed); err != nil {
		t.Fatal(err)
	}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, seed); err != nil {
		t.Fatalf("same accepted bytes before issue: %v", err)
	}
	foreign := seed
	foreign.Address, foreign.Rows = "implementer0", []ownerlaunch.ForkRoleRow{}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, foreign); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("foreign payload staged: %v", err)
	}
	ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	stage, err := os.ReadFile(filepath.Join(requests, request.ID+".json"))
	if err != nil || bytes.Contains(stage, []byte(canary)) || !bytes.Contains(stage, []byte(commitment.SHA256)) {
		t.Fatal("worker stage did not carry only the seed commitment")
	}
	owner := workerIdentity(scope)
	owner.SessionID = seed.Child
	starts := 0
	server := workerServer{scope: scope, launch: func(ctx context.Context, scope WorkerScope, request WorkerRequest) (WorkerReceipt, error) {
		return launchWorker(ctx, scope, request, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
			starts++
			pending, err := InspectWorker(scope, "lead")
			if err != nil || pending.State != WorkerPending || native.ForkRole != commitment || !bytes.Equal(native.ForkRolePayload, payload) {
				t.Fatalf("wrong issued role or payload: %v", err)
			}
			return owner, nil
		}, prohibitVerify(t))
	}}
	wire := WorkerWireRequest{Version: WorkerWireVersion, Host: scope.Host.WorkerHost(), Worker: ref, Operation: WorkerWireStart}
	server.scope.nativeWholeFork = false
	if got := server.handle(t.Context(), wire); got.Outcome != WorkerRejected || starts != 0 {
		t.Fatalf("unqualified role dispatched: %s", got.Outcome)
	}
	server.scope.nativeWholeFork = true
	payloadPath := forkRoleSeedPath(requests, request)
	bad := bytes.Replace(payload, []byte(canary), []byte(strings.Repeat("z", len(canary))), 1)
	if err := os.WriteFile(payloadPath, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := server.handle(t.Context(), wire); got.Outcome != WorkerConflict || starts != 0 {
		t.Fatalf("mutated stage dispatched: %s", got.Outcome)
	}
	if _, err := InspectWorker(scope, "lead"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid seed reached the issue checkpoint: %v", err)
	}
	if err := os.WriteFile(payloadPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = server.handle(t.Context(), wire) // Lose the successful reply.
	if got := server.handle(t.Context(), wire); got.Outcome != WorkerHeld || starts != 1 {
		t.Fatalf("repeated Start produced another launch: %s, %d", got.Outcome, starts)
	}
	wire.Operation = WorkerWireInspect
	if found := server.handle(t.Context(), wire); found.Outcome != WorkerFound || found.Receipt == nil ||
		found.Receipt.State != WorkerReady || found.Receipt.Owner != owner || starts != 1 {
		t.Fatalf("passive reconciliation failed: %+v, %d", found, starts)
	}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, seed); !errors.Is(err, ErrWorkerHeld) {
		t.Fatalf("issued role could be restaged: %v", err)
	}
	saved, err := os.ReadFile(filepath.Join(directory, workerRecordName))
	if err != nil || bytes.Contains(saved, []byte(canary)) {
		t.Fatal("worker attempt retained plaintext seed rows")
	}
}

func TestSoloDirectV3ForkWorkerAdmission(t *testing.T) {
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew, scope.managedSessionV1, scope.nativeDirect, scope.nativeWholeFork = true, true, true, true
	seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 300, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "inherited"}}}
	ref, err := seed.Ref()
	if err != nil {
		t.Fatal(err)
	}
	request.ForkRole, request.ManagedNewV1 = ref, ref.SHA256
	request.NativeDirect, request.IRCControl = true, true
	if !request.ValidForkRole() {
		t.Fatal("exact Solo Direct IRC v1 role rejected")
	}
	if _, err := LeadStageRef(scope.Host, request); err != nil {
		t.Fatalf("exact Solo Direct IRC v1 request rejected: %v", err)
	}
	for _, invalidate := range []func(*WorkerRequest){
		func(r *WorkerRequest) { r.NativeDirect = false },
		func(r *WorkerRequest) { r.IRCStartupPeer = true },
		func(r *WorkerRequest) { r.HostToolSHA256 = strings.Repeat("b", 64) },
		func(r *WorkerRequest) { r.HostContext = "unexpected context without a digest" },
		func(r *WorkerRequest) { r.Action, r.PreviousRequestID = WorkerResume, resumeID },
	} {
		wrong := request
		invalidate(&wrong)
		if wrong.ValidForkRole() {
			t.Fatal("foreign worker mode accepted with Solo IRC v1")
		}
	}
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, seed); err != nil {
		t.Fatal(err)
	}
	worker, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := scope.binding()
	if err != nil {
		t.Fatal(err)
	}
	owner := workerIdentity(scope)
	owner.SessionID = ref.Child
	ready := workerAttempt{Schema: 1, Binding: binding, Request: request, Owner: owner, State: WorkerReady}
	if err := writeWorkerAttempt(directory, ready, syncWorkerDirectory); err != nil {
		t.Fatal(err)
	}
	server := &workerServer{scope: scope}
	wire := WorkerWireRequest{Version: WorkerWireVersion, Host: scope.Host.WorkerHost(), Worker: worker, Operation: WorkerWireInspect}
	server.managedReady.Store(&workerOutcomeWitness{ref: worker, receipt: ready.receipt()})
	if receipt, outcome := server.inspect(t.Context(), wire, request); receipt != nil || outcome != WorkerHeld {
		t.Fatal("the synced startup report was sufficient without IRC custody")
	}
	control, peer, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	defer peer.Close()
	server.managedReady.Store(&workerOutcomeWitness{ref: worker, receipt: ready.receipt(), channels: writerProof{irc: control}})
	if receipt, outcome := server.inspect(t.Context(), wire, request); receipt == nil || *receipt != ready.receipt() || outcome != WorkerFound {
		t.Fatal("the exact open IRC custody was not usable for passive reconciliation")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if receipt, outcome := server.inspect(t.Context(), wire, request); receipt != nil || outcome != WorkerHeld {
		t.Fatal("Ready survived loss of IRC custody")
	}
}

func TestReadForkMemberRoleChecksOriginalStageOnly(t *testing.T) {
	scope, request, leadDirectory := workerFixture(t)
	request.Member, request.AddID, request.MemberIncarnation = "implementer0", laterID, strings.Repeat("a", 64)
	request.IRCControl, request.IRCStartupPeer, request.NativeTeamFallback = true, true, true
	var err error
	request.HostContext, request.HostContextSHA256, err = TeamHostContext("Member role", []string{"lead", request.Member})
	if err != nil {
		t.Fatal(err)
	}
	seed := ownerlaunch.ForkRoleSeed{Address: request.Member, Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 1, End: 300, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), Rows: []ownerlaunch.ForkRoleRow{}}
	request.ForkRole, err = seed.Ref()
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(filepath.Dir(leadDirectory), request.Member)
	requests := filepath.Join(directory, "requests")
	if err := os.MkdirAll(requests, 0o700); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(leadDirectory, "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "config.ini"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StageForkRoleSeed(scope.InstanceDirectory, request, seed); err != nil {
		t.Fatal(err)
	}
	ref, err := StageMember(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(forkRoleSeedPath(requests, request)); err != nil {
		t.Fatal(err)
	}
	host := scope.Host.WorkerHost()
	read := func(host WorkerHostRef, ref WorkerRequestRef) (ownerlaunch.ForkRoleRef, error) {
		return ReadForkMemberRole(scope.InstanceDirectory, scope.Host.Descriptor.Workspace, host, ref)
	}
	if got, err := read(host, ref); err != nil || got != request.ForkRole {
		t.Fatalf("lost original role without current record or seed: %v", err)
	}
	replacement := host
	replacement.PID++
	if _, err := read(replacement, ref); !errors.Is(err, ErrIdentity) {
		t.Fatalf("mismatched host accepted: %v", err)
	}
	ref.Digest = strings.Repeat("e", 64)
	if _, err := read(host, ref); !errors.Is(err, ErrIdentity) {
		t.Fatalf("mismatched stage digest accepted: %v", err)
	}
}

func TestWorkerLaunchPersistsBeforeNativeEffectsAndFencesResume(t *testing.T) {
	scope, request, directory := workerFixture(t)
	if _, err := InspectWorker(scope, "lead"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("passive inspect created a record: %v", err)
	}
	expected := workerIdentity(scope)
	calls := 0
	start := func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		calls++
		saved, err := InspectWorker(scope, request.Member)
		if err != nil || saved.State != WorkerPending {
			t.Fatalf("native start preceded committed intent: %+v, %v", saved, err)
		}
		if native.ConfigPath != configSnapshot(directory, saved.RequestID) || native.AuthDirectory != scope.AuthDirectory ||
			native.Dotdir != filepath.Join(directory, "dotdir") || native.WorkingDirectory != request.WorkingDirectory {
			t.Fatalf("wrong native launch binding: %+v", native)
		}
		config, err := os.ReadFile(native.ConfigPath)
		if err != nil || sumHex(config) != request.ConfigDigest {
			t.Fatalf("wrong captured config: %v", err)
		}
		if saved.RequestID == request.ID && (native.Name != request.Name || native.SessionID != "") {
			t.Fatal("named start used resume arguments")
		}
		if saved.RequestID == resumeID && (native.Name != "" || native.SessionID != expected.SessionID) {
			t.Fatal("resume lost the exact native ID")
		}
		return expected, nil
	}
	verify := prohibitVerify(t)
	ready, err := launchWorker(t.Context(), scope, request, start, verify)
	if err != nil || ready.State != WorkerReady || ready.Owner != expected || calls != 1 {
		t.Fatalf("start returned %+v (%d native calls), %v", ready, calls, err)
	}
	if again, err := launchWorker(t.Context(), scope, request, start, verify); err != nil || again != ready || calls != 1 {
		t.Fatalf("identical retry returned %+v (%d native calls), %v", again, calls, err)
	}
	changed := request
	changed.Name += " changed"
	if _, err := launchWorker(t.Context(), scope, changed, start, verify); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("changed same-ID request returned %v", err)
	}
	resume := resumeWorker(request, resumeID, expected)
	wrong := resume
	wrong.SessionID = strings.Repeat("c", 32)
	if _, err := launchWorker(t.Context(), scope, wrong, start, verify); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("resume of another native session returned %v", err)
	}
	previous := expected
	expected.InstanceID = strings.Repeat("d", 32)
	if result, err := launchWorker(t.Context(), scope, resume, start, verify); err != nil ||
		result.Owner != expected || result.PreviousOwner != previous || calls != 2 {
		t.Fatalf("exact resume returned %+v (%d native calls), %v", result, calls, err)
	}
	if _, err := launchWorker(t.Context(), scope, request, start, verify); !errors.Is(err, ErrWorkerConflict) {
		t.Fatalf("old start retry returned %v", err)
	}
	attempt, err := InspectWorker(scope, "lead")
	if err != nil || attempt.RequestID != resume.ID || attempt.Owner != expected || calls != 2 {
		t.Fatalf("wrong passive current receipt: %+v, %v", attempt, err)
	}
}

func TestReadWorkerLaunchReconstructsExactSelectableRequest(t *testing.T) {
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	request.ManagedNewV1 = strings.Repeat("c", 64)
	request.AllowPrimarySelection = true
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	owner := workerIdentity(scope)
	receipt, err := launchWorker(t.Context(), scope, request, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		if !native.AllowPrimarySelection || native.Environment == nil {
			t.Fatalf("selectable launch lost its private environment or opt-in: %+v", native)
		}
		return owner, nil
	}, prohibitVerify(t))
	if err != nil || receipt.State != WorkerReady {
		t.Fatalf("selectable worker launch = %+v, %v", receipt, err)
	}
	projection, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory)
	if err != nil || projection.Request != request || projection.Owner != owner ||
		projection.Native.SessionID != "" || projection.Native.Environment != nil ||
		!projection.Native.AllowPrimarySelection || projection.EnvironmentDigest == "" ||
		string(projection.Config) != "[agent]\nmodel = none\n" {
		t.Fatalf("selectable launch projection = %+v, %v", projection, err)
	}
	wrong := ref
	wrong.Digest = strings.Repeat("f", 64)
	if _, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, wrong, owner, scope.Executable, scope.AuthDirectory); err == nil {
		t.Fatal("accepted a worker reference with a different staged digest")
	}
}

func TestReadWorkerLaunchUsesMemberStageAndNamedOwner(t *testing.T) {
	scope, request, _ := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	request.ManagedNewV1 = strings.Repeat("a", 64)
	member, wire, directory := stageMemberOutcomeFixture(t, scope, request, "implementer0", resumeID, laterID)
	if err := os.Mkdir(filepath.Join(directory, "dotdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	owner := workerIdentity(scope)
	receipt, err := launchWorker(t.Context(), scope, member,
		func(_ context.Context, _ ownerlaunch.Request) (ownerlaunch.Owner, error) { return owner, nil }, prohibitVerify(t))
	if err != nil || receipt.State != WorkerReady {
		t.Fatal("member launch fixture did not persist Ready", err)
	}
	launch, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, wire.Worker, owner, scope.Executable, scope.AuthDirectory)
	if err != nil || launch.Request != member || launch.Native.SessionID != "" || launch.Owner != owner ||
		launch.Predecessor.Worker != wire.Worker {
		t.Fatal("member projection lost its exact named launch or Ready owner", err)
	}
	other := owner
	other.InstanceID = strings.Repeat("d", 32)
	if _, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, wire.Worker, other, scope.Executable, scope.AuthDirectory); err == nil {
		t.Fatal("a replacement instance passed as the original member")
	}
}

func TestManagedForkPersistsExactSeedBeforeSingleLaunch(t *testing.T) {
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	request.Fork = ownerlaunch.ForkSeed{
		Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), User: "inherited user", Assistant: "inherited assistant",
	}
	var err error
	request.ManagedNewV1, err = request.Fork.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	owner := workerIdentity(scope)
	starts := 0
	receipt, err := launchWorker(t.Context(), scope, request, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		pending, inspectErr := InspectWorker(scope, "lead")
		if inspectErr != nil || pending.State != WorkerPending || pending.RequestID != request.ID {
			t.Fatalf("Fork effect preceded its durable issue: %+v, %v", pending, inspectErr)
		}
		if native.Fork != request.Fork || native.ManagedNewV1 != request.ManagedNewV1 ||
			native.AllowPrimarySelection || native.SessionID != "" || native.Name != request.Name {
			t.Fatalf("Fork launch projection = %+v", native)
		}
		return owner, nil
	}, prohibitVerify(t))
	if err != nil || receipt.State != WorkerReady || receipt.Owner != owner || starts != 1 {
		t.Fatalf("Fork launch = %+v (%d effects), %v", receipt, starts, err)
	}
	if repeated, err := launchWorker(t.Context(), scope, request, func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		return owner, nil
	}, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || repeated != receipt || starts != 1 {
		t.Fatalf("Fork replay = %+v (%d effects), %v", repeated, starts, err)
	}
	projection, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory)
	if err != nil || projection.Request != request || projection.Native.Fork != request.Fork ||
		projection.Native.ManagedNewV1 != request.ManagedNewV1 {
		t.Fatalf("Fork launch projection = %+v, %v", projection, err)
	}
	changed := request
	changed.Fork.Assistant = "different"
	if _, err := launchWorker(t.Context(), scope, changed, nil, prohibitVerify(t)); !errors.Is(err, ErrIdentity) {
		t.Fatalf("changed payload with stale digest = %v", err)
	}
	changed = request
	changed.AllowPrimarySelection = true
	if _, err := StageWorker(scope.InstanceDirectory, scope.Host, changed); !errors.Is(err, ErrIdentity) {
		t.Fatalf("selectable Fork = %v", err)
	}
}

func TestManagedResumeReplacesExactStoppedPredecessorOnce(t *testing.T) {
	t.Run("same app", func(t *testing.T) { testManagedResumePredecessor(t, false) })
	t.Run("admitted update", func(t *testing.T) { testManagedResumePredecessor(t, true) })
}

func testManagedResumePredecessor(t *testing.T, update bool) {
	t.Helper()
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	request.ManagedNewV1 = strings.Repeat("c", 64)
	request.AllowPrimarySelection, request.IRCControl = true, true
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldRef, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	oldOwner := workerIdentity(scope)
	if receipt, err := launchWorker(t.Context(), scope, request,
		func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) { return oldOwner, nil }, prohibitVerify(t)); err != nil || receipt.State != WorkerReady {
		t.Fatalf("predecessor launch = %+v, %v", receipt, err)
	}
	old, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, oldRef, oldOwner, scope.Executable, scope.AuthDirectory)
	if err != nil {
		t.Fatal(err)
	}

	next := scope
	next.Host.Descriptor.RequestID = resumeID
	if update {
		next.Host.Descriptor.AppStorePath = filepath.Join(filepath.Dir(scope.Host.Descriptor.AppStorePath), strings.Repeat("9", 32)+"-workspace-successor")
		next.Executable = filepath.Join(next.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	}
	next.Host.Descriptor.ReplacesRequestID = scope.Host.Descriptor.RequestID
	next.Host.Digest = strings.Repeat("e", 64)
	next.Host.InvocationID = strings.Repeat("f", 32)
	cut := "1:2:1:3:1:4:42:8192:" + strings.Repeat("a", 64) + ":1:" + strings.Repeat("d", 32) + ":" + strings.Repeat("e", 32) + ".7.8.9.10"
	resume := WorkerRequest{
		ID: resumeID, Member: "lead", Action: WorkerResume, WorkingDirectory: request.WorkingDirectory,
		ConfigDigest: request.ConfigDigest, SessionID: oldOwner.SessionID, PreviousRequestID: request.ID,
		ManagedNewV1: request.ManagedNewV1, AllowPrimarySelection: true, IRCControl: true,
		ManagedResume: ManagedResumeProjection{
			Predecessor: old.Predecessor, Owner: oldOwner, ReadySHA256: strings.Repeat("b", 64), Cut: cut,
		},
	}
	// The package pair and held stage must agree. Neither a same-app
	// staged marker nor an unheld cross-app stage can reach native startup.
	invalid := resume
	if update {
		resume.ManagedResume.UpdateOperationID = strings.Repeat("a", 64)
	} else {
		invalid.ManagedResume.UpdateOperationID = strings.Repeat("a", 64)
	}
	if _, err := launchWorker(t.Context(), next, invalid, func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		t.Fatal("foreign held-stage mode reached native startup")
		return ownerlaunch.Owner{}, nil
	}, prohibitVerify(t)); !errors.Is(err, ErrIdentity) {
		t.Fatalf("mismatched held update and package pair: %v", err)
	}
	newRef, err := StageWorker(next.InstanceDirectory, next.Host, resume)
	if err != nil {
		t.Fatal(err)
	}
	newOwner := oldOwner
	newOwner.InstanceID = strings.Repeat("8", 32)
	starts := 0
	withoutIRC := resume
	withoutIRC.IRCControl = false
	if _, err := launchWorker(t.Context(), next, withoutIRC, func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		t.Fatal("an ineligible replacement shed the original IRC channel")
		return ownerlaunch.Owner{}, nil
	}, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) {
		t.Fatal("IRC eligibility disappeared from the resumed lead request", err)
	}
	receipt, err := launchWorker(t.Context(), next, resume, func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		if native.SessionID != oldOwner.SessionID || native.ResumeCut != cut || native.ManagedNewV1 != request.ManagedNewV1 ||
			native.UpdateOperationID != resume.ManagedResume.NativeUpdateOperationID() ||
			native.Executable != next.Executable || native.ConfigPath != configSnapshot(directory, resume.ID) || !native.AllowPrimarySelection {
			t.Fatalf("managed successor launch = %+v", native)
		}
		if retained, err := os.ReadFile(native.ConfigPath); err != nil || sumHex(retained) != request.ConfigDigest {
			t.Fatalf("managed successor config = %q, %v", retained, err)
		}
		return newOwner, nil
	}, prohibitVerify(t))
	if err != nil || receipt.State != WorkerReady || receipt.Owner != newOwner || receipt.PreviousOwner != oldOwner || starts != 1 {
		t.Fatalf("managed successor = %+v, starts=%d, %v", receipt, starts, err)
	}
	if repeated, err := launchWorker(t.Context(), next, resume,
		func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
			t.Fatal("managed resume was reissued")
			return ownerlaunch.Owner{}, nil
		}, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || repeated != receipt || starts != 1 {
		t.Fatalf("managed successor retry = %+v, starts=%d, %v", repeated, starts, err)
	}
	projection, err := ReadWorkerLaunch(next.InstanceDirectory, next.Host, newRef, newOwner, next.Executable, next.AuthDirectory)
	if err != nil || projection.Native.ResumeCut != cut || projection.Native.UpdateOperationID != resume.ManagedResume.NativeUpdateOperationID() ||
		projection.Predecessor.Worker != newRef || projection.Request != resume {
		t.Fatalf("successor projection = %+v, %v", projection, err)
	}
}

func TestNativeTeamLeadRequiresQualificationAndExactPredecessor(t *testing.T) {
	t.Run("legacy mixed fallback", func(t *testing.T) { testNativeTeamLead(t, true, false) })
	t.Run("goals with fixed gateway", func(t *testing.T) { testNativeTeamLead(t, false, true) })
	t.Run("goals with mixed fallback", func(t *testing.T) { testNativeTeamLead(t, true, true) })
}

func testNativeTeamLead(t *testing.T, fallback, goals bool) {
	t.Helper()
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew, scope.managedSessionV1 = true, true
	request.ManagedNewV1 = strings.Repeat("c", 64)
	request.IRCControl, request.NativeTeamFallback, request.GoalPolicyV1 = true, fallback, goals
	var err error
	request.HostContext, request.HostContextSHA256, err = TeamHostContext("Lead the team.", []string{"lead", "implementer0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldRef, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	oldOwner := workerIdentity(scope)
	newOwner := oldOwner
	newOwner.InstanceID = strings.Repeat("8", 32)
	starts := 0
	start := func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		if native.NativeTeamFallback != fallback || native.ConfigDigest != request.ConfigDigest ||
			native.AllowPrimarySelection || native.GoalPolicyV1 != goals {
			t.Fatalf("native launch changed the frozen lead mode: %+v", native)
		}
		if native.SessionID == "" {
			return oldOwner, nil
		}
		return newOwner, nil
	}
	if _, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); !errors.Is(err, ErrIdentity) || starts != 0 {
		t.Fatalf("unqualified lead launch = %v, starts=%d", err, starts)
	}
	if goals && fallback {
		partiallyQualified := scope
		partiallyQualified.nativeTeamFallback = true
		if _, err := launchWorker(t.Context(), partiallyQualified, request, start, prohibitVerify(t)); !errors.Is(err, ErrIdentity) || starts != 0 {
			t.Fatalf("fallback marker admitted unqualified goals: %v, starts=%d", err, starts)
		}
		partiallyQualified.nativeTeamFallback, partiallyQualified.nativeTeamGoals = false, true
		if _, err := launchWorker(t.Context(), partiallyQualified, request, start, prohibitVerify(t)); !errors.Is(err, ErrIdentity) || starts != 0 {
			t.Fatalf("goals marker admitted unqualified fallback: %v, starts=%d", err, starts)
		}
	}
	scope.nativeTeamFallback, scope.nativeTeamGoals = fallback, goals
	if receipt, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); err != nil || receipt.State != WorkerReady {
		t.Fatalf("lead predecessor = %+v, %v", receipt, err)
	}
	if _, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || starts != 1 {
		t.Fatalf("second native launch = %v, starts=%d", err, starts)
	}
	old, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, oldRef, oldOwner, scope.Executable, scope.AuthDirectory)
	if err != nil || old.Request != request || old.Native.NativeTeamFallback != fallback || old.Native.GoalPolicyV1 != goals {
		t.Fatalf("lead predecessor projection = %+v, %v", old, err)
	}
	next := scope
	next.Host.Descriptor.RequestID, next.Host.Descriptor.ReplacesRequestID = resumeID, scope.Host.Descriptor.RequestID
	next.Host.Digest, next.Host.InvocationID = strings.Repeat("e", 64), strings.Repeat("f", 32)
	resume := request
	resume.ID, resume.Action, resume.Name, resume.SessionID, resume.PreviousRequestID = resumeID, WorkerResume, "", oldOwner.SessionID, request.ID
	resume.ManagedResume = ManagedResumeProjection{Predecessor: old.Predecessor, Owner: oldOwner, ReadySHA256: strings.Repeat("b", 64),
		Cut: "1:2:1:3:1:4:42:8192:" + strings.Repeat("a", 64) + ":1:" + strings.Repeat("d", 32)}
	if fallback {
		if _, err := StageWorker(next.InstanceDirectory, next.Host, resume); !errors.Is(err, ErrIdentity) {
			t.Fatalf("mixed mode accepted a key-only cut: %v", err)
		}
		keyOnly := resume
		keyOnly.NativeTeamFallback = false
		if _, err := launchWorker(t.Context(), next, keyOnly, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || starts != 1 {
			t.Fatalf("launch shed original mixed mode: %v, starts=%d", err, starts)
		}
		resume.ManagedResume.Cut += ":" + strings.Repeat("e", 32) + ".7.8.9.10"
	}
	changedPolicy := resume
	changedPolicy.GoalPolicyV1 = !goals
	qualified := next
	qualified.nativeTeamGoals = true
	if _, err := launchWorker(t.Context(), qualified, changedPolicy, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || starts != 1 {
		t.Fatalf("successor changed goal capability: %v, starts=%d", err, starts)
	}
	if goals {
		unqualified := next
		unqualified.nativeTeamGoals = false
		if _, err := launchWorker(t.Context(), unqualified, resume, start, prohibitVerify(t)); !errors.Is(err, ErrIdentity) || starts != 1 {
			t.Fatalf("unqualified goal successor: %v, starts=%d", err, starts)
		}
	}
	if _, err := StageWorker(next.InstanceDirectory, next.Host, resume); err != nil {
		t.Fatal(err)
	}
	if receipt, err := launchWorker(t.Context(), next, resume, start, prohibitVerify(t)); err != nil ||
		receipt.State != WorkerReady || receipt.PreviousOwner != oldOwner || receipt.Owner != newOwner || starts != 2 {
		t.Fatalf("lead successor = %+v, %v, starts=%d", receipt, err, starts)
	}
	if _, err := launchWorker(t.Context(), next, resume, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || starts != 2 {
		t.Fatalf("second Resume = %v, starts=%d", err, starts)
	}
}

func TestNativeDirectRequiresQualificationAndExactPredecessor(t *testing.T) {
	t.Run("Solo without Daybreak", func(t *testing.T) { testNativeDirect(t, false, false) })
	t.Run("Full with goals and Daybreak", func(t *testing.T) { testNativeDirect(t, true, false) })
	t.Run("Full with fixed primary selection", func(t *testing.T) { testNativeDirect(t, true, true) })
}

func testNativeDirect(t *testing.T, full, fixedPrimary bool) {
	t.Helper()
	scope, request, directory := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew, scope.managedSessionV1 = true, true
	request.ManagedNewV1 = strings.Repeat("c", 64)
	request.NativeDirect, request.PrimaryDaybreak = true, full
	request.FixedPrimarySelection = fixedPrimary
	if full {
		request.IRCControl = true
		request.GoalPolicyV1 = true
		hostContext, digest, err := TeamHostContext("Lead the team.", []string{"lead", "implementer0"})
		if err != nil {
			t.Fatal(err)
		}
		request.HostContext, request.HostContextSHA256 = hostContext, digest
	}
	if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	ref, err := StageWorker(scope.InstanceDirectory, scope.Host, request)
	if err != nil {
		t.Fatal(err)
	}
	owner := workerIdentity(scope)
	successor := owner
	successor.InstanceID = strings.Repeat("8", 32)
	starts := 0
	start := func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		if !native.NativeDirect || native.PrimaryDaybreak != full || native.GoalPolicyV1 != full || native.NativeTeamFallback ||
			native.AllowPrimarySelection || native.FixedPrimarySelection != fixedPrimary || native.ConfigDigest != request.ConfigDigest {
			t.Fatal("direct launch changed the frozen mode")
		}
		if native.SessionID == "" {
			return owner, nil
		}
		return successor, nil
	}
	requireRefused := func(scope WorkerScope, request WorkerRequest, want error, calls int) {
		t.Helper()
		if _, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); !errors.Is(err, want) || starts != calls {
			t.Fatalf("direct launch = %v, starts=%d, want %v and %d", err, starts, want, calls)
		}
	}
	requireRefused(scope, request, ErrIdentity, 0)
	scope.nativeDirect = true
	if full {
		scope.nativeTeamGoals = true
		requireRefused(scope, request, ErrIdentity, 0)
		scope.nativeTeam = true
		withoutGoals := scope
		withoutGoals.nativeTeamGoals = false
		requireRefused(withoutGoals, request, ErrIdentity, 0)
	}
	if fixedPrimary {
		requireRefused(scope, request, ErrIdentity, 0)
		scope.fixedPrimarySelection = true
	}
	if receipt, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); err != nil || receipt.State != WorkerReady {
		t.Fatalf("direct launch = %+v, %v", receipt, err)
	}
	requireRefused(scope, request, ErrWorkerHeld, 1)
	old, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory)
	if err != nil || old.Request != request || !old.Native.NativeDirect || old.Native.PrimaryDaybreak != full ||
		old.Native.FixedPrimarySelection != fixedPrimary {
		t.Fatalf("direct projection changed launch mode: %v", err)
	}
	next := scope
	next.Host.Descriptor.RequestID, next.Host.Descriptor.ReplacesRequestID = resumeID, scope.Host.Descriptor.RequestID
	next.Host.Digest, next.Host.InvocationID = strings.Repeat("e", 64), strings.Repeat("f", 32)
	resume := request
	resume.ID, resume.Action, resume.Name, resume.SessionID, resume.PreviousRequestID = resumeID, WorkerResume, "", owner.SessionID, request.ID
	resume.ManagedResume = ManagedResumeProjection{Predecessor: old.Predecessor, Owner: owner, ReadySHA256: strings.Repeat("b", 64),
		Cut: "1:2:1:3:1:4:42:8192:" + strings.Repeat("a", 64) + ":1:" + strings.Repeat("d", 32)}
	requireRefused(next, resume, ErrIdentity, 1)
	keyOnly := resume
	keyOnly.NativeDirect, keyOnly.PrimaryDaybreak, keyOnly.FixedPrimarySelection = false, false, false
	requireRefused(next, keyOnly, ErrWorkerHeld, 1)
	resume.ManagedResume.Cut += ":" + strings.Repeat("e", 32) + ".7.8.9.10"
	if fixedPrimary {
		withoutProof := next
		withoutProof.fixedPrimarySelection = false
		requireRefused(withoutProof, resume, ErrIdentity, 1)
		changed := resume
		changed.FixedPrimarySelection = false
		requireRefused(next, changed, ErrWorkerHeld, 1)
	}
	changed := resume
	changed.PrimaryDaybreak = !request.PrimaryDaybreak
	requireRefused(next, changed, ErrWorkerHeld, 1)
	if receipt, err := launchWorker(t.Context(), next, resume, start, prohibitVerify(t)); err != nil ||
		receipt.PreviousOwner != owner || receipt.Owner != successor || starts != 2 {
		t.Fatalf("direct Resume = %+v, %v, starts=%d", receipt, err, starts)
	}
	requireRefused(next, resume, ErrWorkerHeld, 2)
}

func TestManagedMemberResumePreservesTheExactNamedPredecessor(t *testing.T) {
	scope, request, _ := workerFixture(t)
	scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	scope.managedNew = true
	scope.managedSessionV1 = true
	request.ManagedNewV1, request.HostToolSHA256 = strings.Repeat("a", 64), strings.Repeat("c", 64)
	request.IRCControl = true
	member, wire, directory := stageMemberOutcomeFixture(t, scope, request, "implementer0", startID, laterID)
	if err := os.Mkdir(filepath.Join(directory, "dotdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldOwner := workerIdentity(scope)
	if receipt, err := launchWorker(t.Context(), scope, member,
		func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) { return oldOwner, nil }, prohibitVerify(t)); err != nil || receipt.State != WorkerReady {
		t.Fatal("member predecessor did not reach Ready", err)
	}
	old, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, wire.Worker, oldOwner, scope.Executable, scope.AuthDirectory)
	if err != nil || !old.Predecessor.Valid() || old.Native.SessionID != "" {
		t.Fatal("missing named predecessor evidence", err)
	}
	next := scope
	next.Host.Descriptor.RequestID, next.Host.Descriptor.ReplacesRequestID = resumeID, scope.Host.Descriptor.RequestID
	next.Host.Digest, next.Host.InvocationID = strings.Repeat("e", 64), strings.Repeat("f", 32)
	resume := member
	resume.ID, resume.Action, resume.Name, resume.SessionID, resume.PreviousRequestID = resumeID, WorkerResume, "", oldOwner.SessionID, member.ID
	resume.ManagedResume = ManagedResumeProjection{Predecessor: old.Predecessor, Owner: oldOwner, ReadySHA256: strings.Repeat("b", 64),
		Cut: "1:2:1:3:1:4:42:8192:" + strings.Repeat("a", 64) + ":1:" + strings.Repeat("d", 32)}
	ref, err := StageMember(next.InstanceDirectory, next.Host, resume)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*WorkerRequest){
		func(r *WorkerRequest) { r.ManagedResume.Predecessor.Worker.Digest = strings.Repeat("d", 64) },
		func(r *WorkerRequest) { r.HostToolSHA256 = strings.Repeat("d", 64) },
		func(r *WorkerRequest) { r.IRCControl = false },
	} {
		wrong := resume
		change(&wrong)
		if _, err := launchWorker(t.Context(), next, wrong, func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
			t.Fatal("a changed predecessor reached launch")
			return ownerlaunch.Owner{}, nil
		}, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) {
			t.Fatal("changed predecessor was not held", err)
		}
	}
	newOwner := oldOwner
	newOwner.InstanceID = strings.Repeat("8", 32)
	launches := 0
	launch := func(_ context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		launches++
		if native.SessionID != oldOwner.SessionID || native.Name != "" || native.ResumeCut != resume.ManagedResume.Cut ||
			native.ConfigPath != configSnapshot(directory, resume.ID) || native.AllowPrimarySelection {
			t.Fatal("replacement launch changed the frozen cut or worker mode")
		}
		return newOwner, nil
	}
	receipt, err := launchWorker(t.Context(), next, resume, launch, prohibitVerify(t))
	if err != nil || receipt.State != WorkerReady || receipt.PreviousOwner != oldOwner || receipt.Owner != newOwner {
		t.Fatal("missing exact resumed member receipt", err)
	}
	if _, err := launchWorker(t.Context(), next, resume, launch, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || launches != 1 {
		t.Fatal("a repeated Resume did not require passive recovery", err)
	}
	for _, operation := range []WorkerOperation{WorkerWireResume, WorkerWireInspect} {
		wire := WorkerWireRequest{Version: MemberWorkerWireVersion, Host: next.Host.WorkerHost(), Worker: ref, Operation: operation}
		payload, err := workerJSON(WorkerWireReply{Request: wire, Outcome: WorkerFound, Receipt: &receipt}, WorkerWireLimit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeWorkerReply(payload, wire, oldOwner); err != nil {
			t.Fatal("the exact private predecessor was rejected", err)
		}
		if _, err := DecodeWorkerReply(payload, wire); !errors.Is(err, ErrIdentity) {
			t.Fatal("a reply was accepted without the exact previous owner", err)
		}
		if _, err := DecodeWorkerReply(payload, wire, newOwner); !errors.Is(err, ErrIdentity) {
			t.Fatal("a reply accepted a different previous owner", err)
		}
	}
	reader := workerServer{scope: next, admitMember: func(context.Context, Observation, WorkerWireRequest, WorkerRequest) error {
		return nil
	}}
	inspect := WorkerWireRequest{Version: MemberWorkerWireVersion, Host: next.Host.WorkerHost(), Worker: ref, Operation: WorkerWireInspect}
	if got, outcome := reader.inspect(t.Context(), inspect, resume); got != nil || outcome != WorkerHeld {
		t.Fatal("an unwitnessed disk Ready recovered a lost reply")
	}
	report, reportPeer, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	defer reportPeer.Close()
	irc, ircPeer, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer irc.Close()
	defer ircPeer.Close()
	reader.memberOutcomes.Store(resume.Member, workerOutcomeWitness{ref: ref, receipt: receipt,
		channels: writerProof{report: report, irc: irc}})
	if got, outcome := reader.inspect(t.Context(), inspect, resume); got == nil || *got != receipt || outcome != WorkerFound {
		t.Fatal("passive recovery lost the original invocation's retained channel witness")
	}
	if err := ircPeer.Close(); err != nil {
		t.Fatal(err)
	}
	if got, outcome := reader.inspect(t.Context(), inspect, resume); got != nil || outcome != WorkerHeld {
		t.Fatal("a closed IRC peer left behind an affirmative Resume witness")
	}
}

func TestWorkerUnknownReconcilesOnlyExactOriginalOwner(t *testing.T) {
	scope, request, directory := workerFixture(t)
	expected := workerIdentity(scope)
	starts := 0
	start := func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		starts++
		return expected, ownerlaunch.ErrUncertain
	}
	verified := 0
	permit := false
	verify := func(_ context.Context, dotdir, executable string, original ownerlaunch.Owner) error {
		verified++
		if original != expected || executable != scope.Executable || dotdir != filepath.Join(directory, "dotdir") {
			t.Fatalf("reconciliation inspected a different owner: %+v", original)
		}
		if !permit {
			return ErrIdentity
		}
		return nil
	}
	result, err := launchWorker(t.Context(), scope, request, start, verify)
	if result.State != WorkerUnknown || !errors.Is(err, ErrWorkerHeld) || starts != 1 || verified != 0 {
		t.Fatalf("uncertain result %+v, %v", result, err)
	}
	if receipt, err := InspectWorker(scope, "lead"); err != nil || receipt != result || verified != 0 {
		t.Fatalf("passive inspect tried to settle the launch: %+v, %v", receipt, err)
	}
	other := request
	other.ID = laterID
	if _, err := launchWorker(t.Context(), scope, other, start, verify); !errors.Is(err, ErrWorkerHeld) || starts != 1 || verified != 0 {
		t.Fatalf("replacement of unknown request returned %v", err)
	}
	if receipt, err := launchWorker(t.Context(), scope, request, start, verify); receipt != result || !errors.Is(err, ErrWorkerHeld) || verified != 1 {
		t.Fatalf("different observed owner settled original request: %+v, %v", receipt, err)
	}
	permit = true
	if receipt, err := launchWorker(t.Context(), scope, request, start, verify); receipt.State != WorkerReady ||
		err != nil || starts != 1 || verified != 2 || receipt.Owner != expected {
		t.Fatalf("original receipt failed to reconcile: %+v, %v", receipt, err)
	}
}

func TestWorkerRefusalPartialIdentityAndFlockStayHeld(t *testing.T) {
	for _, outcome := range []struct {
		name  string
		state WorkerState
		err   error
	}{
		{"partial", WorkerUnknown, ownerlaunch.ErrUncertain},
		{"refused", WorkerRefused, ownerlaunch.ErrOccupied},
	} {
		t.Run(outcome.name, func(t *testing.T) {
			scope, request, directory := workerFixture(t)
			lock, err := os.Open(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			var starts atomic.Int32
			start := func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
				starts.Add(1)
				return ownerlaunch.Owner{SessionID: strings.Repeat("a", 32)}, outcome.err
			}
			if _, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || starts.Load() != 0 {
				t.Fatalf("second writer returned %v", err)
			}
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if receipt, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); receipt.State != outcome.state ||
					!errors.Is(err, ErrWorkerHeld) || starts.Load() != 1 {
					t.Fatalf("held receipt %+v, %v", receipt, err)
				}
			}
		})
	}
}

func TestWorkerPathsAndPreparedConfigFailClosed(t *testing.T) {
	scope, request, directory := workerFixture(t)
	start := func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		t.Fatal("unadmitted worker launched")
		return ownerlaunch.Owner{}, nil
	}
	for _, mutate := range []func(*WorkerRequest){
		func(r *WorkerRequest) { r.Member = "../lead" },
		func(r *WorkerRequest) { r.WorkingDirectory = filepath.Dir(r.WorkingDirectory) },
		func(r *WorkerRequest) { r.ConfigDigest = strings.Repeat("e", 64) },
	} {
		candidate := request
		mutate(&candidate)
		if _, err := launchWorker(t.Context(), scope, candidate, start, prohibitVerify(t)); err == nil {
			t.Fatal("mismatched paths or config were accepted")
		}
	}
	if err := os.Remove(filepath.Join(directory, "config.ini")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(scope.AuthDirectory, "private"), filepath.Join(directory, "config.ini")); err != nil {
		t.Fatal(err)
	}
	if _, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); err == nil {
		t.Fatal("symlinked config was accepted")
	}
	if _, err := InspectWorker(scope, "lead"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid admission created launch state, %v", err)
	}
}

func TestInterruptedWorkerIntentRemainsHeld(t *testing.T) {
	scope, request, directory := workerFixture(t)
	binding, err := scope.binding()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeWorkerAttempt(directory, workerAttempt{
		Schema: 1, Binding: binding, Request: request, State: WorkerPending,
	}, syncWorkerDirectory); err != nil {
		t.Fatal(err)
	}
	receipt, err := InspectWorker(scope, request.Member)
	if err != nil || receipt.State != WorkerPending || receipt.RequestID != request.ID {
		t.Fatalf("interrupted launch receipt %+v, %v", receipt, err)
	}
	restarted := scope
	restarted.Host.InvocationID = strings.Repeat("9", 32)
	if _, err := InspectWorker(restarted, request.Member); !errors.Is(err, ErrWorkerHeld) {
		t.Fatalf("successor invocation accepted an untransferred receipt: %v", err)
	}
	start := func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
		t.Fatal("interrupted request started again")
		return ownerlaunch.Owner{}, nil
	}
	if result, err := launchWorker(t.Context(), scope, request, start, prohibitVerify(t)); result != receipt || !errors.Is(err, ErrWorkerHeld) {
		t.Fatalf("retry of interrupted request returned %+v, %v", result, err)
	}
}

func TestRepeatedStageReferenceMatchesExactRequest(t *testing.T) {
	scope, request, _ := workerFixture(t)
	request.ManagedNewV1, request.IRCControl = strings.Repeat("a", 64), true
	request.HostContext, request.HostContextSHA256, _ = TeamHostContext("Lead", []string{"lead", "peer"})
	_, expected, err := encodeWorkerStage(scope.Host, request, WorkerWireVersion)
	if err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(10, func() {
		if ref, err := LeadStageRef(scope.Host, request); err != nil || ref != expected {
			t.Fatal(ref, err)
		}
	}); n > 2 {
		t.Errorf("re-encoded unchanged stage: %.0f allocations", n)
	}
	if _, err := MemberStageRef(scope.Host, request); err == nil {
		t.Fatal("accepted wrong stage version")
	}
	host := scope.Host
	host.Descriptor.Workspace = "/other"
	if _, err := LeadStageRef(host, request); err == nil {
		t.Fatal("accepted wrong workspace")
	}
	host = scope.Host
	host.PID++
	if ref, err := LeadStageRef(host, request); err != nil || ref == expected {
		t.Fatal("missed changed host", err)
	}
	request.HostContext += " "
	if _, err := LeadStageRef(scope.Host, request); err == nil {
		t.Fatal("accepted changed context")
	}
}

func TestInterleavedTeamStageReferences(t *testing.T) {
	scope, request, _ := workerFixture(t)
	request.ManagedNewV1, request.IRCControl = strings.Repeat("a", 64), true
	request.HostContext, request.HostContextSHA256, _ = TeamHostContext("Lead", []string{"lead", "peer"})
	// Three resume generations, nine seats, two host references and two teams.
	const refs = 3 * 9 * 2 * 2
	pass := func() {
		for i := 0; i < refs; i++ {
			host := scope.Host
			host.PID += i
			if _, err := LeadStageRef(host, request); err != nil {
				t.Fatal(err)
			}
		}
	}
	if a := testing.AllocsPerRun(3, pass); a > 2 {
		t.Fatalf("re-encoded interleaved stages (%.0f allocations)", a)
	}
}

func TestRoomAdditionReissuesOnlyOwnerlessRefusal(t *testing.T) {
	for _, first := range []error{ErrIdentity, ownerlaunch.ErrUncertain} {
		scope, req, dir := workerFixture(t)
		scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
		scope.managedNew, scope.managedSessionV1, scope.nativeTeam, scope.nativeTeamFallback = true, true, true, true
		req.Member, req.AddID, req.MemberIncarnation = "implementer2", req.ID, strings.Repeat("a", 64)
		req.IRCControl, req.IRCStartupPeer, req.NativeTeamFallback = true, true, true
		req.HostContext, req.HostContextSHA256, _ = TeamHostContext("Member role", []string{"lead", req.Member})
		if err := os.Rename(dir, filepath.Join(filepath.Dir(dir), req.Member)); err != nil {
			t.Fatal(err)
		}
		calls := 0
		start := func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) {
			calls++
			if calls == 1 {
				return ownerlaunch.Owner{}, first
			}
			return workerIdentity(scope), nil
		}
		r, err := launchWorker(t.Context(), scope, req, start, prohibitVerify(t))
		if !errors.Is(err, ErrWorkerHeld) || calls != 1 {
			t.Fatalf("first start: %v, %v", r.State, err)
		}
		scope.retryRefused = true
		r, err = launchWorker(t.Context(), scope, req, start, prohibitVerify(t))
		if first == ownerlaunch.ErrUncertain {
			if !errors.Is(err, ErrWorkerHeld) || calls != 1 {
				t.Fatal("retried unknown worker")
			}
		} else if err != nil || r.State != WorkerReady || calls != 2 {
			t.Fatalf("refusal did not become ready: %v, %v", r.State, err)
		}
		if _, err := launchWorker(t.Context(), scope, req, start, prohibitVerify(t)); !errors.Is(err, ErrWorkerHeld) || calls > 2 {
			t.Fatal("repeated terminal start")
		}
	}
}

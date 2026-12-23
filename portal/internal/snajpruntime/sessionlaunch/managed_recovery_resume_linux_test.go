package sessionlaunch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func managedRecoveryRequestFixture(t *testing.T) (*Controller, Spec, *peers, ManagedResumeSpec) {
	t.Helper()
	c, original, peer := fixture(t)
	original.Worker.ManagedNewV1 = strings.Repeat("a", 64)
	original.Worker.FixedPrimarySelection = true
	native, target := strings.Repeat("c", 32), strings.Repeat("d", 64)
	link := ManagedRecoveryResumeLink{OperationID: RecoveryOperationID(native, target),
		SourceSHA256: strings.Repeat("e", 64), StoppedSHA256: strings.Repeat("f", 64)}
	request := ManagedResumeSpec{OperationID: link.OperationID, Spec: original, Recovery: &link,
		Cohort: &ManagedResumeCohort{Members: make([]ManagedResumeMemberSpec, 8)}}
	d, w := &request.Spec.Descriptor, &request.Spec.Worker
	d.RequestID, d.ReplacesRequestID = "22222222-2222-4222-8222-bbbbbbbbbbbb", original.Descriptor.RequestID
	d.AppStorePath = "/nix/store/" + strings.Repeat("d", 32) + "-target"
	request.Spec.PackageRoot = filepath.Join(request.Spec.InstanceDirectory, "requests", d.RequestID, "package-root")
	w.ID, w.PreviousRequestID = "22222222-2222-4222-8222-eeeeeeeeeeee", peer.worker.RequestID
	w.Name, w.Action, w.SessionID = "", supervisor.WorkerResume, peer.owner.SessionID
	w.ManagedResume = supervisor.ManagedResumeProjection{
		Predecessor: supervisor.ManagedResumePredecessor{Host: peer.supervisor, Worker: peer.worker, EnvironmentDigest: strings.Repeat("a", 64)},
		Owner:       peer.owner, ReadySHA256: strings.Repeat("b", 64), RecoveryOperation: native,
		Cut: "1:2:1:3:1:4:3:8192:" + strings.Repeat("a", 64) + ":2:" + original.InitialOperationID,
	}
	return c, original, peer, request
}

func TestManagedRecoveryResumeShapeRequiresExactSeparateFullArm(t *testing.T) {
	c, original, _, request := managedRecoveryRequestFixture(t)
	link := *request.Recovery
	native := request.Spec.Worker.ManagedResume.RecoveryOperation
	for i := range request.Cohort.Members {
		request.Cohort.Members[i].Startup = &sessionview.StartupAnchor{}
		request.Cohort.Members[i].Request.ManagedResume.RecoveryOperation = native
	}
	if err := request.validateShape(original); err != nil || request.continuationSchema() != 7 {
		t.Fatalf("valid exclusive recovery arm: %v", err)
	}
	record := continuation{Phase: InputProved, Schema: 7, Spec: original, Resume: &ManagedResumeRecord{
		Request: request, Phase: Accepted}}
	if record.sizeLimit() != ContinuationReadLimit {
		t.Fatal("fixed Full recovery did not reserve the linked capacity")
	}
	for _, mode := range []string{"mixed Cold", "mixed Update", "ordinary arm", "same package", "unsupported size", "crossed ninth operation"} {
		t.Run(mode, func(t *testing.T) {
			bad, cohort := request, *request.Cohort
			cohort.Members = slices.Clone(cohort.Members)
			bad.Cohort = &cohort
			switch mode {
			case "mixed Cold":
				bad.Cold = &ManagedColdResumeLink{OperationID: link.OperationID, SourceSHA256: link.SourceSHA256}
			case "mixed Update":
				bad.Update = &ManagedUpdateResumeLink{OperationID: link.OperationID, SourceSHA256: link.SourceSHA256}
				bad.Spec.Worker.ManagedResume.UpdateOperationID = link.OperationID
			case "ordinary arm":
				bad.Recovery = nil
			case "same package":
				bad.Spec.Descriptor.AppStorePath = original.Descriptor.AppStorePath
			case "unsupported size":
				bad.Cohort.Members = bad.Cohort.Members[:6]
			case "crossed ninth operation":
				bad.Cohort.Members[7].Request.ManagedResume.RecoveryOperation = strings.Repeat("d", 32)
			}
			if err := bad.validateShape(original); !errors.Is(err, ErrConflict) {
				t.Fatalf("crossed arm accepted: %v", err)
			}
		})
	}
	if _, err := c.ResumeManaged(t.Context(), LeadCustody{}, request, func() error { return nil }); !errors.Is(err, ErrConflict) {
		t.Fatalf("ordinary Resume consumed the recovery arm: %v", err)
	}
	if _, err := c.loadResumeSource(t.Context(), nil, nil, nil, &link); !errors.Is(err, ErrHeld) {
		t.Fatalf("recovery link supplied authority without a reader: %v", err)
	}
}

func TestManagedRecoveryRequestBindsNineStoppedSourceExecutables(t *testing.T) {
	for _, count := range []int{8, 9} {
		t.Run(fmt.Sprint(count), func(t *testing.T) { checkManagedRecoveryRequestStoppedExecutables(t, count) })
	}
}

func checkManagedRecoveryRequestStoppedExecutables(t *testing.T, count int) {
	t.Helper()
	c, original, peer, request := managedRecoveryRequestFixture(t)
	request.Cohort.Members = request.Cohort.Members[:count-1]
	binding := session.BackendBinding{Revision: uint64(3 + 2*(count-1)), State: "ready", Conversations: []session.BackendConversation{{
		Address: "lead", Incarnation: original.LeadIncarnation, State: "ready", NativeID: peer.owner.SessionID,
	}}}
	addresses := []string{"lead", "architect0", "implementer0", "implementer1", "implementer2", "implementer3",
		"analyst0", "designer0", "reviewer0"}
	hostContext, contextSHA, err := supervisor.TeamHostContext("Implement the task.", addresses)
	if err != nil {
		t.Fatal(err)
	}
	oldExecutable := filepath.Join(original.Descriptor.AppStorePath, "bin", "snajpagent")
	stopped := func(owner ownerlaunch.Owner, member string, inode, sequence, end uint64, sha string) ownerlaunch.StoppedJournalSnapshot {
		return ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: owner, Dotdir: filepath.Join(original.InstanceDirectory, "members", member, "dotdir"),
			Executable: oldExecutable, Directory: ownerlaunch.JournalFileID{Device: 1, Inode: inode},
			Journal: ownerlaunch.JournalFileID{Device: 1, Inode: inode + 2}, Sequence: sequence, End: end, SHA256: sha,
		}, Lock: ownerlaunch.JournalFileID{Device: 1, Inode: inode + 1}}
	}
	anchor := sessionview.StartupAnchor{Sequence: 1, End: 100, SHA256: strings.Repeat("5", 64), ContextSHA256: contextSHA}
	seal := ManagedResumeCutProof{BindingRevision: binding.Revision, OriginSequence: 2, OriginOperation: original.InitialOperationID}
	for i, address := range addresses[1:count] {
		old := supervisor.WorkerRequest{
			ID: fmt.Sprintf("22222222-2222-4222-8222-%012d", i+20), Action: supervisor.WorkerStart,
			Member: address, Name: "fixture/" + address, WorkingDirectory: original.Worker.WorkingDirectory,
			ConfigDigest: original.Worker.ConfigDigest, MemberIncarnation: fmt.Sprintf("%064x", i+20),
			AddID: fmt.Sprintf("22222222-2222-4222-8222-%012d", i+40), IRCControl: true, IRCStartupPeer: true,
			HostContext: hostContext, HostContextSHA256: contextSHA,
		}
		ref, err := supervisor.MemberStageRef(peer.supervisor, old)
		if err != nil {
			t.Fatal(err)
		}
		owner := peer.owner
		owner.SessionID, owner.InstanceID = fmt.Sprintf("%032x", i+50), fmt.Sprintf("%032x", i+70)
		owner.PID += int32(i + 1)
		binding.Conversations = append(binding.Conversations, session.BackendConversation{
			Address: address, Incarnation: old.MemberIncarnation, State: "ready", NativeID: owner.SessionID,
		})
		inode, end, sha := uint64(100+3*i), uint64(9000+i), fmt.Sprintf("%064x", i+100)
		w := old
		w.ID, w.PreviousRequestID = fmt.Sprintf("22222222-2222-4222-8222-%012d", i+60), old.ID
		w.Name, w.Action, w.SessionID = "", supervisor.WorkerResume, owner.SessionID
		w.ManagedResume = supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: peer.supervisor, Worker: ref, EnvironmentDigest: strings.Repeat("a", 64)},
			Owner:       owner, ReadySHA256: fmt.Sprintf("%064x", i+200), RecoveryOperation: request.Spec.Worker.ManagedResume.RecoveryOperation,
			Cut: fmt.Sprintf("1:%d:1:%d:1:%d:4:%d:%s:peer:100:%s:%s", inode, inode+1, inode+2, end, sha, anchor.SHA256, contextSHA),
		}
		request.Cohort.Members[i] = ManagedResumeMemberSpec{Request: w, Startup: &anchor}
		seal.Members = append(seal.Members, SealedResumeWriter{Worker: w.ManagedResume.Predecessor,
			ReadySHA256: w.ManagedResume.ReadySHA256, Journal: stopped(owner, address, inode, 4, end, sha)})
	}
	predecessor := LeadCustody{Spec: original, Phase: InputProved, Binding: binding, Running: peer.host,
		Supervisor: peer.supervisor, Worker: peer.worker, Owner: peer.owner,
		Input: sessionview.Receipt{RequestID: original.InitialOperationID, Sequence: 2, Status: sessionview.Committed, Event: "input_received"}}
	request.Cohort.BindingSHA256, request.Cohort.RosterSHA256 = digestValue(binding), strings.Repeat("7", 64)
	lead := &request.Spec.Worker.ManagedResume
	lead.ReadySHA256 = digestValue(predecessor)
	seal.BindingSHA256 = request.Cohort.BindingSHA256
	seal.Lead = SealedResumeWriter{Worker: lead.Predecessor, ReadySHA256: lead.ReadySHA256,
		Journal: stopped(peer.owner, "lead", 2, 3, 8192, strings.Repeat("a", 64))}
	if err := (ManagedResumeRecord{Phase: Accepted, Request: request}).validateMembers(); err != nil {
		t.Fatalf("fixture does not contain eight valid Startup requests: %v", err)
	}
	if err := request.validate(original, predecessor); err != nil {
		t.Fatalf("fixture does not bind the exact predecessor and its nine seats: %v", err)
	}
	source := managedResumeSource{cut: &seal, recovery: &ManagedRecoveryResumeSource{
		Operation: lead.RecoveryOperation, SourceApp: original.Descriptor.AppStorePath, TargetApp: request.Spec.Descriptor.AppStorePath, Cut: seal,
	}}
	if err := checkResumeRequest(request, original, predecessor, source); err != nil {
		t.Fatalf("rejected the exact predecessor executable in the stopped nine-seat proof: %v", err)
	}
	t.Run("ordinary Update predecessor held", func(t *testing.T) {
		mixed := predecessor
		mixed.adoptedUpdate = UpdateLaunchPackages{Link: ManagedUpdateResumeLink{
			OperationID: strings.Repeat("3", 64), SourceSHA256: strings.Repeat("4", 64)},
			SourceApp: "/nix/store/" + strings.Repeat("5", 32) + "-source", TargetApp: predecessor.Spec.Descriptor.AppStorePath}
		if err := request.validate(original, mixed); !errors.Is(err, ErrConflict) {
			t.Fatalf("assisted capacity accepted an ordinary Update predecessor: %v", err)
		}
	})
	for i := 0; i <= len(seal.Members); i++ {
		writer := &seal.Lead
		if i > 0 {
			writer = &seal.Members[i-1]
		}
		writer.Journal.Executable = filepath.Join(request.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
		if err := checkResumeRequest(request, original, predecessor, source); !errors.Is(err, ErrConflict) {
			t.Errorf("accepted target executable for stopped %s: %v", writer.Worker.Worker.Member, err)
		}
		writer.Journal.Executable = oldExecutable
	}
	for _, mode := range []string{"dropped last", "reordered"} {
		bad := *request.Cohort
		bad.Members = slices.Clone(bad.Members)
		if mode == "dropped last" {
			bad.Members = bad.Members[:len(bad.Members)-1]
		} else {
			bad.Members[0], bad.Members[1] = bad.Members[1], bad.Members[0]
		}
		crossed := request
		crossed.Cohort = &bad
		if err := checkResumeRequest(crossed, original, predecessor, source); !errors.Is(err, ErrConflict) {
			t.Errorf("accepted %s against the frozen roster: %v", mode, err)
		}
	}
	t.Run("inspect issued after lost reply", func(t *testing.T) {
		checkRecoveryIssuedHost(t, c, peer, predecessor, request, source)
	})
}

type losingRecoveryHost struct {
	*peers
	old hostcontroller.InvocationRef
}

func (h losingRecoveryHost) CheckRecoveryHelper(context.Context) error { return nil }

func (h losingRecoveryHost) StartRecovery(_ context.Context, d supervisor.Descriptor, ref hostcontroller.RequestRef,
	old hostcontroller.InvocationRef,
) (hostcontroller.HostObservation, error) {
	h.t.Helper()
	if old != h.old || h.ValidateRequest(d, ref) != nil {
		h.t.Fatal("recovery fixture received a different host")
	}
	h.calls = append(h.calls, "host-start-update")
	return hostcontroller.HostObservation{}, errLost
}

func checkRecoveryIssuedHost(t *testing.T, c *Controller, peer *peers, prior LeadCustody, request ManagedResumeSpec,
	source managedResumeSource,
) {
	t.Helper()
	ctx := t.Context()
	hostContext, contextSHA, err := supervisor.TeamHostContext("Implement the task.", []string{"lead", "implementer0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []*Spec{&prior.Spec, &request.Spec} {
		spec.Worker.HostContext, spec.Worker.HostContextSHA256 = hostContext, contextSHA
		spec.Worker.IRCControl, spec.Worker.NativeDirect = true, true
	}
	worker, err := supervisor.LeadStageRef(prior.Supervisor, prior.Spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	record := &continuation{Spec: prior.Spec, Schema: 7, Phase: InputProved, Host: &prior.Running.RequestRef,
		Running: &prior.Running, Supervisor: &prior.Supervisor, Worker: &worker, Owner: &prior.Owner, Input: &prior.Input,
		Resume: &ManagedResumeRecord{Phase: Accepted, Request: request}}
	if err := record.validate(prior.Spec); err != nil {
		t.Fatalf("invalid recovery fixture: %v", err)
	}
	path, err := c.continuationPath(prior.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureCreationDirectory(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	peer.spec = request.Spec
	peer.host.RequestID = request.Spec.Descriptor.RequestID
	peer.host.InvocationID = strings.Repeat("a", 32)
	peer.supervisor.Descriptor = request.Spec.Descriptor
	peer.supervisor.InvocationID = peer.host.InvocationID
	ref := peer.host.RequestRef
	source.recovery.Predecessor = prior.Running.InvocationRef
	c.Host = losingRecoveryHost{peers: peer, old: prior.Running.InvocationRef}
	for _, phase := range []Phase{Accepted, HostRunning, HostReady, Ready} {
		crossed := *record
		crossed.Resume = &ManagedResumeRecord{Phase: phase, Request: request, Host: &ref}
		if err := checkIssuedManagedRecovery(&crossed, request, ref); !errors.Is(err, ErrHeld) {
			t.Fatalf("inspection admitted %s: %v", phase, err)
		}
	}
	if _, _, err := c.continueManagedResumeHost(ctx, record, prior, source); !errors.Is(err, errLost) {
		t.Fatalf("lost issue did not hold: %v", err)
	}
	checkCalls(t, peer, "host-prepare", "host-start-update")
	record, err = readContinuation(path)
	if err != nil || checkIssuedManagedRecovery(record, request, ref) != nil {
		t.Fatalf("inspection did not read the exact durable HostIssued: %v", err)
	}
	assisted := *c
	assisted.Admit = func(context.Context, agentbackend.SessionRef, string) error {
		t.Fatal("default assisted dispatch admitted an already issued arm")
		return nil
	}
	if _, err := assisted.resumeManaged(ctx, prior, request, func() error {
		t.Fatal("default assisted dispatch released the stopped journal")
		return nil
	}, nil); !errors.Is(err, ErrHeld) {
		t.Fatalf("default assisted dispatch did not hold the saved HostIssued arm: %v", err)
	}
	checkCalls(t, peer)
	other := ref
	other.Digest = strings.Repeat("b", 64)
	changed := request
	changed.Spec.Worker.ID = changed.Spec.Descriptor.RequestID
	if checkIssuedManagedRecovery(record, request, other) == nil || checkIssuedManagedRecovery(record, changed, ref) == nil {
		t.Fatal("accepted a crossed host reference or successor request")
	}
	inspect := issuedRecoveryHost{Host: peer, initialSupervisorObserver: peer}
	c.Host = inspect
	if _, ok := c.Host.(recoveryResumeHost); ok {
		t.Fatal("inspection retained a recovery helper")
	}
	if _, err := inspect.Prepare(request.Spec.Descriptor, request.Spec.PackageRoot); !errors.Is(err, ErrHeld) {
		t.Fatal("inspection could prepare a host")
	}
	if _, err := inspect.Start(ctx, request.Spec.Descriptor, ref, &prior.Running.InvocationRef); !errors.Is(err, ErrHeld) {
		t.Fatal("inspection could start a host")
	}
	checkCalls(t, peer)
	wrongBoot := peer.host
	wrongBoot.BootID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	peer.hostInspect = &wrongBoot
	if _, _, err := c.continueManagedResumeHost(ctx, record, prior, source); !errors.Is(err, ErrHeld) || record.Resume.Phase != HostIssued {
		t.Fatalf("wrong boot advanced the inspection: %v", err)
	}
	checkCalls(t, peer, "host-inspect")
	peer.hostInspect = nil
	if _, _, err := c.continueManagedResumeHost(ctx, record, prior, source); err != nil || record.Resume.Phase != HostReady {
		t.Fatalf("exact issued host never reached HostReady: phase=%s err=%v", record.Resume.Phase, err)
	}
	checkCalls(t, peer, "host-inspect", "observe-initial")
	if checkIssuedManagedRecovery(record, request, ref) == nil {
		t.Fatal("inspection reused an already observed HostIssued arm")
	}
}

func TestManagedRecoveryWorkerDeathAtBoundaryHoldsOriginalIssue(t *testing.T) {
	c, original, peer := fixture(t)
	link := &ManagedRecoveryResumeLink{OperationID: strings.Repeat("a", 64),
		SourceSHA256: strings.Repeat("b", 64), StoppedSHA256: strings.Repeat("c", 64)}
	record := &continuation{Spec: original, Schema: 7, Resume: &ManagedResumeRecord{
		Request: ManagedResumeSpec{Spec: original, Recovery: link}, Phase: WorkerIssued,
		Host: &peer.host.RequestRef, Running: &peer.host, Supervisor: &peer.supervisor, Worker: &peer.worker,
	}}
	// The native worker can die after a durable B and before its Ready. Its
	// inspect response cannot attest an executing owner on the original issue.
	peer.workerOutcome = supervisor.WorkerMissing
	for i := 0; i < 2; i++ {
		if _, err := c.continueManagedResumeWorker(t.Context(), record, LeadCustody{}, peer.host, peer.supervisor, func() error {
			t.Fatal("released a stopped pin for an already issued seat")
			return nil
		}); !errors.Is(err, ErrConflict) || record.Resume.Phase != WorkerIssued || record.Resume.Owner != nil {
			t.Fatalf("dead worker became ready: %v", err)
		}
	}
	checkCalls(t, peer, string(supervisor.WorkerWireInspect), string(supervisor.WorkerWireInspect))
}

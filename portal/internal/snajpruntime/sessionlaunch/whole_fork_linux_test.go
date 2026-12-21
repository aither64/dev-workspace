//go:build linux

package sessionlaunch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestWholeTeamForkInstalledHostRechecksOnlyAtIssueBoundaries(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("installed test requires the Go package root")
	}
	goBin, err = filepath.EvalSymlinks(goBin)
	const store = "/nix/store/"
	storePath, found := strings.CutPrefix(goBin, store)
	packageName, _, nested := strings.Cut(storePath, "/")
	if err != nil || !found || !nested {
		t.Skip("installed test requires a canonical Nix package root")
	}
	app := filepath.Join(store, packageName)
	if _, err := os.Lstat(filepath.Join(app, "bin", "workspace-snajpagent-host")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("test Go package unexpectedly has a workspace host helper")
	}
	for _, mode := range []struct {
		name   string
		parent time.Duration
		phase  Phase
	}{
		{name: "source timeout", parent: 2 * time.Minute, phase: Accepted},
		{name: "tighter parent", parent: 10 * time.Second, phase: Accepted},
		{name: "local admission before installed Start", parent: 2 * time.Minute, phase: HostIssued},
	} {
		t.Run(mode.name, func(t *testing.T) {
			c, spec, peers := fixture(t)
			spec.Descriptor.AppStorePath = app
			seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: peers.owner.SessionID, Source: strings.Repeat("d", 32),
				Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 800, SHA256: strings.Repeat("6", 64)},
				Operation: spec.InitialOperationID, Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "inherited"}}}
			role, err := seed.Ref()
			if err != nil {
				t.Fatal(err)
			}
			spec.Worker.ManagedNewV1, spec.Worker.ForkRole = role.SHA256, role
			spec.Worker.HostContext, spec.Worker.HostContextSHA256, err = supervisor.TeamHostContext("Lead role", []string{"lead", "implementer0"})
			if err != nil {
				t.Fatal(err)
			}
			spec.Worker.IRCControl, spec.Worker.NativeTeamFallback, spec.Worker.FixedPrimarySelection = true, true, true
			for _, dir := range []string{
				filepath.Dir(spec.PackageRoot), filepath.Join(spec.InstanceDirectory, "tmp"), filepath.Join(spec.InstanceDirectory, "var-tmp"),
			} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(app, spec.PackageRoot); err != nil {
				t.Fatal(err)
			}
			host, err := hostcontroller.New(filepath.Dir(filepath.Dir(spec.InstanceDirectory)), filepath.Join(app, "bin", "workspace-snajpagent-host"))
			if err != nil {
				t.Fatal(err)
			}
			c.Host, c.Worker, c.RequireInstalledStartAdmission = host, host, true
			denied := errors.New("local source admission withdrew")
			ctx, cancel := context.WithTimeout(t.Context(), mode.parent)
			defer cancel()
			deadline, _ := ctx.Deadline()
			checks, runnerChecks := 0, 0
			admit := c.Admit
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
				if got, ok := ctx.Deadline(); ok && got.Before(deadline) {
					progress, err := c.Inspect(spec)
					if mode.phase != HostIssued || err != nil || progress.Phase != HostIssued ||
						time.Until(got) > hostcontroller.HelperTimeout || checks != 1 {
						t.Fatalf("unexpected runner admission at %s: %v", progress.Phase, err)
					}
					runnerChecks++
					return denied
				}
				return admit(ctx, ref, id)
			}
			c.WholeTeamForkHost = &WholeTeamForkHostAdmission{
				CheckSource: func(ctx context.Context) error {
					checks++
					progress, err := c.Inspect(spec)
					got, ok := ctx.Deadline()
					if !ok || err != nil || progress.Phase != Accepted {
						t.Fatalf("source proof ran outside Accepted: %s %v", progress.Phase, err)
					}
					if mode.parent < wholeTeamForkSourceIssueTimeout {
						if got != deadline {
							t.Fatalf("tighter parent changed to %v", got)
						}
					} else if left := time.Until(got); left <= hostcontroller.HelperTimeout || left > wholeTeamForkSourceIssueTimeout {
						t.Fatalf("source proof inherited the helper budget: %v", left)
					}
					if mode.phase == Accepted {
						return context.DeadlineExceeded
					}
					return nil
				},
				StartAdmitted: func() { t.Fatal("failed admission cleared the source proof") },
			}
			bound, err := c.bindInstalledStartAdmission(spec)
			if err != nil || bound.Host.(*hostcontroller.Controller) == bound.Worker.(*hostcontroller.Controller) || checks != 0 {
				t.Fatal("Whole source proof was attached to worker startup", err)
			}
			progress, err := c.Continue(ctx, spec)
			if mode.phase == Accepted {
				if !errors.Is(err, context.DeadlineExceeded) || progress.Phase != Accepted || checks != 1 || runnerChecks != 0 {
					t.Fatalf("pre-dispatch refusal: phase=%s checks=%d/%d err=%v", progress.Phase, checks, runnerChecks, err)
				}
				return
			}
			if !errors.Is(err, denied) || progress.Phase != HostIssued || checks != 1 || runnerChecks != 1 {
				t.Fatalf("runner refusal: phase=%s checks=%d/%d err=%v", progress.Phase, checks, runnerChecks, err)
			}
			record, err := c.load(spec)
			if err != nil || record.Host == nil {
				t.Fatal("possible host issue lost its exact request", err)
			}
			peers.spec = spec
			peers.host.RequestRef = *record.Host
			peers.host.Outcome = hostcontroller.Unknown
			reopened := cold(c)
			reopened.Host, reopened.Worker = peers, peers
			reopened.RequireInstalledStartAdmission, reopened.WholeTeamForkHost = false, nil
			if err := reopened.InspectWholeTeamForkHost(ctx, spec); !errors.Is(err, ErrHeld) || checks != 1 {
				t.Fatalf("possible host issue escaped inspection: checks=%d err=%v", checks, err)
			}
			checkCalls(t, peers, "host-inspect")
		})
	}
}

func TestWholeForkReconcilesOriginalChildAndReopensExactCohort(t *testing.T) {
	for _, kind := range []string{"solo", "full", "full-cold"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			c, spec, p := fixture(t)
			seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: p.owner.SessionID, Source: strings.Repeat("d", 32),
				Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 800, SHA256: strings.Repeat("6", 64)},
				Operation: spec.InitialOperationID, Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "lead inherited text"}}}
			ref, err := seed.Ref()
			if err != nil {
				t.Fatal(err)
			}
			spec.Worker.ManagedNewV1, spec.Worker.ForkRole = ref.SHA256, ref
			if kind != "solo" {
				spec.Worker.HostContext, spec.Worker.HostContextSHA256, err = supervisor.TeamHostContext("Lead role", []string{"lead", "implementer0"})
				if err != nil {
					t.Fatal(err)
				}
				spec.Worker.IRCControl, spec.Worker.NativeTeamFallback, spec.Worker.FixedPrimarySelection = true, true, true
			}
			p.spec = spec
			p.worker, err = supervisor.LeadStageRef(p.supervisor, spec.Worker)
			if err != nil {
				t.Fatal(err)
			}
			p.workerStartErr = errLost
			if progress, err := c.Continue(ctx, spec); !errors.Is(err, errLost) || progress.Phase != WorkerIssued {
				t.Fatalf("lost Start did not retain the issued role: %v, %v", progress.Phase, err)
			}
			checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
			owner := p.owner
			p.owner.SessionID = seed.Source
			if _, err := cold(c).Continue(ctx, spec); !errors.Is(err, ErrConflict) {
				t.Fatalf("another child passed inspection: %v", err)
			}
			checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			p.owner = owner
			if progress, err := cold(c).Continue(ctx, spec); err != nil || progress.Phase != LeadProved || progress.Lead != p.owner {
				t.Fatalf("exact role did not reconcile passively: %v, %v", progress.Phase, err)
			}
			checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			if _, err := c.PublishReady(ctx, spec, func(context.Context, InitialInputRef) (sessionview.Receipt, error) {
				t.Fatal("Fork attempted initial Submit proof")
				return sessionview.Receipt{}, nil
			}); !errors.Is(err, ErrHeld) {
				t.Fatalf("Fork accepted initial-input publication: %v", err)
			}
			checks := 0
			verify := func(_ context.Context, got ForkRef) error {
				if got.ForkRole != ref || !got.Seed.IsZero() || got.Owner != owner || got.Conversation.NativeID != ref.Child {
					t.Fatal("wrong imported role proof target")
				}
				checks++
				if checks == 1 {
					return errLost
				}
				return nil
			}
			if progress, err := c.PublishForkReady(ctx, spec, verify); !errors.Is(err, errLost) || progress.Phase != LeadProved {
				t.Fatalf("unproved seed became ready: %v, %v", progress.Phase, err)
			}
			checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			ready, err := cold(c).PublishForkReady(ctx, spec, verify)
			if err != nil || ready.Phase != Ready || ready.Input != (sessionview.Receipt{}) {
				t.Fatalf("seed did not publish without input: %v, %v", ready.Phase, err)
			}
			checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			if kind == "solo" {
				lead, err := cold(c).OpenLead(ctx, spec.creationRef(), ready.Binding, permitCustodyRead)
				if err != nil {
					t.Fatal(err)
				}
				if role, err := lead.ForkRole(); err != nil || role != ref {
					t.Fatalf("Solo lost the exact Fork origin: %v", err)
				}
				lead.Spec.Worker.ForkRole.Source = strings.Repeat("b", 32)
				if _, err := lead.ForkRole(); !errors.Is(err, ErrConflict) {
					t.Fatalf("changed launch role passed as admitted custody: %v", err)
				}
				return
			}
			testWholeForkTeamReopen(t, c, spec, p, ready.Binding, seed, kind == "full-cold")
		})
	}
}

func testWholeForkTeamReopen(t *testing.T, c *Controller, spec Spec, p *peers,
	prefix session.BackendBinding, leadSeed ownerlaunch.ForkRoleSeed, coldBoot bool,
) {
	t.Helper()
	ctx := t.Context()
	owner := p.owner
	owner.SessionID, owner.InstanceID, owner.PID = strings.Repeat("c", 32), strings.Repeat("5", 32), owner.PID+1
	slot := session.BackendConversation{Address: "implementer0", Incarnation: strings.Repeat("9", 64), State: "creating"}
	snapshot, err := c.Bindings.LoadSnajpagentBindingSnapshot(spec.Descriptor.Slug)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = c.Bindings.AppendSnajpagentMember(ctx, snapshot, slot, c.Admit)
	if err != nil {
		t.Fatal(err)
	}
	binding := snapshot.Binding()
	binding.Revision++
	slot.State, slot.NativeID = "ready", owner.SessionID
	binding.Conversations[1] = slot
	if _, err := c.Bindings.CompareAndSwapSnajpagent(ctx, snapshot, binding, c.Admit); err != nil {
		t.Fatal(err)
	}
	verifyTeam := func(_ context.Context, lead, team session.BackendBinding) error {
		if !reflect.DeepEqual(lead, prefix) || !reflect.DeepEqual(team, binding) {
			return ErrConflict
		}
		return nil
	}
	lead, err := cold(c).OpenTeamLead(ctx, spec.creationRef(), binding, permitCustodyRead, verifyTeam)
	if err != nil || lead.Phase != ForkProved || lead.forkOrigin.Role != spec.Worker.ForkRole {
		t.Fatalf("Full lost its admitted lead role: %v", err)
	}
	retained, err := InspectRetained(ctx, c.Bindings, spec.Descriptor.Slug, verifyTeam)
	forkRole, roleErr := retained.ForkRole()
	if err != nil || roleErr != nil || forkRole != spec.Worker.ForkRole || !reflect.DeepEqual(retained.Binding, binding) {
		t.Fatalf("inventory did not preserve the exact Full cohort and lead role: %v, %v", err, roleErr)
	}
	if _, err := InspectRetained(ctx, c.Bindings, spec.Descriptor.Slug, func(context.Context, session.BackendBinding, session.BackendBinding) error {
		return ErrConflict
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("inventory ignored the rejected cohort: %v", err)
	}
	if _, err := cold(c).OpenLead(ctx, spec.creationRef(), binding, permitCustodyRead); !errors.Is(err, ErrConflict) {
		t.Fatalf("Solo reader admitted Full suffix: %v", err)
	}
	sequence, operation, err := lead.Origin()
	if err != nil || sequence != 2 || operation != leadSeed.Operation {
		t.Fatalf("wrong inherited lead cut: %d %q %v", sequence, operation, err)
	}
	seed := leadSeed
	seed.Address, seed.Child, seed.Source = slot.Address, owner.SessionID, strings.Repeat("b", 32)
	seed.Rows = []ownerlaunch.ForkRoleRow{}
	role, err := seed.Ref()
	if err != nil {
		t.Fatal(err)
	}
	contextPacket, contextDigest, err := supervisor.TeamHostContext("Member role", []string{"lead", slot.Address})
	if err != nil {
		t.Fatal(err)
	}
	peer := supervisor.WorkerRequest{ID: "22222222-2222-4222-8222-cccccccccccc", Member: slot.Address,
		Action: supervisor.WorkerStart, WorkingDirectory: spec.Worker.WorkingDirectory, ConfigDigest: spec.Worker.ConfigDigest,
		Name: slot.Address, AddID: "22222222-2222-4222-8222-dddddddddddd", MemberIncarnation: slot.Incarnation,
		ForkRole: role, IRCControl: true, IRCStartupPeer: true, NativeTeamFallback: true,
		HostContext: contextPacket, HostContextSHA256: contextDigest}
	peerRef, err := supervisor.MemberStageRef(lead.Supervisor, peer)
	if err != nil {
		t.Fatal(err)
	}
	worker := supervisor.WorkerReceipt{RequestID: peer.ID, State: supervisor.WorkerReady, Owner: owner}
	startup := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("4", 64), ContextSHA256: contextDigest}
	verify := func(ref supervisor.WorkerRequestRef, receipt supervisor.WorkerReceipt) string {
		return digestValue(receipt)
	}
	proof := func(roles ...ownerlaunch.ForkRoleRef) (WriterContinuity, error) {
		return c.ReadMemberWriterContinuity(ctx, lead, nil, peerRef, worker, worker, peerRef,
			sessionview.Receipt{}, binding.Revision, verify, &startup, roles...)
	}
	if _, err := proof(); !errors.Is(err, ErrHeld) {
		t.Fatalf("missing peer seed ref admitted: %v", err)
	}
	if _, err := proof(spec.Worker.ForkRole); !errors.Is(err, ErrConflict) {
		t.Fatalf("lead seed admitted as peer: %v", err)
	}
	crossed := peerRef
	crossed.MemberIncarnation = spec.LeadIncarnation
	if _, err := c.ReadMemberWriterContinuity(ctx, lead, nil, crossed, worker, worker, crossed,
		sessionview.Receipt{}, binding.Revision, verify, &startup, role); !errors.Is(err, ErrConflict) {
		t.Fatalf("different member incarnation admitted: %v", err)
	}
	memberContinuity, err := proof(role)
	if err != nil || memberContinuity.ForkOrigin.Role != role || !reflect.DeepEqual(memberContinuity.Startup, &startup) ||
		memberContinuity.Through(ownerlaunch.JournalSnapshot{Owner: owner, Sequence: 1, End: startup.End, SHA256: startup.SHA256}) {
		t.Fatalf("peer Startup was not distinct from its seed import: %v", err)
	}
	if !memberContinuity.Through(ownerlaunch.JournalSnapshot{Owner: owner, Sequence: 2, End: 400, SHA256: role.SHA256}) {
		t.Fatal("peer lost exact imported writer at seq 2")
	}
	testWholeForkTeamResume(t, c, spec, p, lead, peer, peerRef, worker, startup, verifyTeam, coldBoot)
}

func testWholeForkTeamResume(t *testing.T, c *Controller, spec Spec, p *peers, lead LeadCustody, peer supervisor.WorkerRequest,
	peerRef supervisor.WorkerRequestRef, worker supervisor.WorkerReceipt, startup sessionview.StartupAnchor, verifyTeam TeamBindingRead, coldBoot bool,
) {
	t.Helper()
	ctx := t.Context()
	storeScope := inputdelivery.ManagedProvisionScope{WorkspaceName: "fixture", Workspace: spec.Descriptor.Workspace, StoreVersion: 2}
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(c.Bindings.Root, storeScope.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	gate := func(_ context.Context, call func() error) error { return call() }
	store, err := inputdelivery.ProvisionManaged(ctx, c.Bindings.Root, storeScope, gate,
		func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	ref := agentbackend.ConversationRef{Session: spec.creationRef().Session, Backend: "snajpagent", Member: peerRef.Member,
		Incarnation: peerRef.MemberIncarnation, NativeID: worker.Owner.SessionID}
	destination := inputdelivery.ManagedIntakeDestination{
		Handle:        agentbackend.ExecutionHandle{Conversation: ref, Generation: worker.Owner.InstanceID},
		OwnerInstance: worker.Owner.InstanceID, BindingRevision: lead.Binding.Revision,
		ReceiptID: spec.ReceiptID, ReceiptSHA256: strings.Repeat("d", 64), DeletionEpoch: strings.Repeat("e", 64),
		SettingsSHA256: strings.Repeat("a", 64), PolicySHA256: strings.Repeat("b", 64),
	}
	requestText := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeSend, Message: "fixture pending delivery",
		SelectionSHA256: strings.Repeat("c", 64)}
	keys := []inputdelivery.ManagedIntakeKey{
		{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: "a0000000-0000-4000-8000-000000000001"},
		{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: "a0000000-0000-4000-8000-000000000002"},
	}
	for _, key := range keys {
		if _, err := store.AdmitIntake(ctx, key, destination, requestText, context.Context.Err); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	auth := ":" + strings.Repeat("9", 32) + ".1.2.3.4"
	projection := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, proof, cut string) supervisor.ManagedResumeProjection {
		return supervisor.ManagedResumeProjection{Predecessor: supervisor.ManagedResumePredecessor{
			Host: lead.Supervisor, Worker: ref, EnvironmentDigest: strings.Repeat("6", 64)}, Owner: owner,
			ReadySHA256: proof, Cut: cut + auth}
	}
	next := spec
	next.Descriptor.RequestID, next.Descriptor.ReplacesRequestID = "22222222-2222-4222-8222-aaaaaaaaaaaa", spec.Descriptor.RequestID
	next.PackageRoot = filepath.Join(next.InstanceDirectory, "requests", next.Descriptor.RequestID, "package-root")
	next.Worker.ID, next.Worker.PreviousRequestID = "22222222-2222-4222-8222-bbbbbbbbbbbb", lead.Worker.RequestID
	next.Worker.Action, next.Worker.Name, next.Worker.SessionID = supervisor.WorkerResume, "", lead.Owner.SessionID
	next.Worker.ForkRole = ownerlaunch.ForkRoleRef{}
	next.Worker.ManagedResume = projection(lead.Worker, lead.Owner, digestValue(lead),
		"1:2:1:3:1:4:3:8192:"+strings.Repeat("a", 64)+":2:"+spec.InitialOperationID)
	member := peer
	member.ID, member.PreviousRequestID = "22222222-2222-4222-8222-eeeeeeeeeeee", peerRef.RequestID
	member.Action, member.Name, member.SessionID = supervisor.WorkerResume, "", worker.Owner.SessionID
	member.ForkRole = ownerlaunch.ForkRoleRef{}
	member.ManagedResume = projection(peerRef, worker.Owner, digestValue(worker),
		"1:5:1:6:1:7:2:8192:"+strings.Repeat("b", 64)+":peer:200:"+startup.SHA256+":"+startup.ContextSHA256)
	memberSpec := ManagedResumeMemberSpec{Request: member, Startup: &startup}
	link := ManagedResumeLink{ArchiveOperation: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64)}
	request := ManagedResumeSpec{OperationID: strings.Repeat("e", 64), Spec: next, Archive: &link, Cohort: &ManagedResumeCohort{
		BindingSHA256: digestValue(lead.Binding), RosterSHA256: strings.Repeat("c", 64), Members: []ManagedResumeMemberSpec{memberSpec}}}
	leadCut, err := managedCut(next.Worker.ManagedResume, spec, 2, spec.InitialOperationID, nil, "")
	if err != nil {
		t.Fatalf("sealed lead cut lost the Fork origin: %v", err)
	}
	peerCut, err := managedCut(member.ManagedResume, spec, 0, "", &startup, next.Worker.ManagedResume.Cut)
	if err != nil {
		t.Fatalf("sealed peer cut lost the Startup origin: %v", err)
	}
	seal := func(projection supervisor.ManagedResumeProjection, cut ownerlaunch.StoppedJournalSnapshot) SealedResumeWriter {
		return SealedResumeWriter{Worker: projection.Predecessor, Journal: cut, ReadySHA256: projection.ReadySHA256}
	}
	cut := ManagedResumeCutProof{BindingRevision: lead.Binding.Revision, BindingSHA256: digestValue(lead.Binding),
		OriginSequence: 2, OriginOperation: spec.InitialOperationID, Lead: seal(next.Worker.ManagedResume, leadCut),
		Members: []SealedResumeWriter{seal(member.ManagedResume, peerCut)}}
	c.ResumeArchive = func(_ context.Context, got ManagedResumeLink) (ManagedResumeArchive, error) {
		if got != link {
			return ManagedResumeArchive{}, ErrConflict
		}
		return ManagedResumeArchive(cut), nil
	}
	restored := worker.Owner
	restored.PID, restored.InstanceID = worker.Owner.PID+10, strings.Repeat("8", 32)
	resume := (*Controller).ResumeManaged
	hostStart, observe := "host-start", "observe"
	if coldBoot {
		boot := "11111111-2222-4333-8444-555555555555"
		if boot == lead.Owner.BootID {
			t.Fatal("fixture requires changed boot")
		}
		restored.BootID, p.host.BootID, p.supervisor.BootID, p.owner.BootID = boot, boot, boot, boot
		link := ManagedColdResumeLink{OperationID: request.OperationID, SourceSHA256: strings.Repeat("d", 64)}
		request.Archive, request.Cold = nil, &link
		resume = (*Controller).ResumeManagedCold
		observed := hostcontroller.ColdObservation{Predecessor: lead.Running.InvocationRef, CurrentBootID: boot}
		c.ResumeCold = func(_ context.Context, got ManagedColdResumeLink) (ManagedColdResumeSource, error) {
			if got != link {
				return ManagedColdResumeSource{}, ErrConflict
			}
			return ManagedColdResumeSource{Host: observed, Cut: cut}, nil
		}
		c.Host = coldResumePeer{peers: p, expected: observed, checkIssued: func() {
			got, phase, found, err := c.CurrentColdLink(ctx, lead)
			if err != nil || !found || phase != HostIssued || got != link {
				t.Fatalf("missing cold host checkpoint: %s %t %v", phase, found, err)
			}
		}}
		hostStart, observe = "host-start-cold", "observe-initial"
	}
	team := &resumeTeamPeer{peers: p, member: memberSpec, ready: supervisor.WorkerReceipt{RequestID: member.ID, State: supervisor.WorkerReady,
		Owner: restored, PreviousOwner: worker.Owner}}
	c.Worker = team
	c.ResumeTeam = &ManagedResumeTeamAdmission{Binding: verifyTeam,
		Check: func(_ context.Context, got ManagedResumeSpec) error {
			if !reflect.DeepEqual(got, request) {
				return ErrConflict
			}
			return nil
		}, ReleaseStopped: func(context.Context, ManagedResumeMemberSpec) error { return nil },
		VerifyReady: func(_ context.Context, got ManagedResumeMemberCustody) error {
			if got.Ready != team.ready || !reflect.DeepEqual(got.Spec, memberSpec) {
				return ErrConflict
			}
			return nil
		}}
	bad := request
	bad.Spec.Worker.ForkRole = spec.Worker.ForkRole
	if err := bad.validateShape(spec); !errors.Is(err, ErrConflict) {
		t.Fatalf("archive replacement accepted fresh seed: %v", err)
	}
	bad = request
	bad.Cohort = &ManagedResumeCohort{BindingSHA256: request.Cohort.BindingSHA256, RosterSHA256: request.Cohort.RosterSHA256,
		Members: []ManagedResumeMemberSpec{{Request: member}}}
	if err := bad.validateShape(spec); !errors.Is(err, ErrConflict) {
		t.Fatalf("archive replacement accepted peer without independent Startup: %v", err)
	}
	p.spec, p.expectedPredecessor, p.previousOwner = next, &lead.Running.InvocationRef, lead.Owner
	p.host.RequestID, p.host.InvocationID, p.host.Digest = next.Descriptor.RequestID, strings.Repeat("2", 32), strings.Repeat("4", 64)
	p.supervisor.Descriptor, p.supervisor.InvocationID, p.supervisor.Digest = next.Descriptor, p.host.InvocationID, p.host.Digest
	p.owner.InstanceID = strings.Repeat("1", 32)
	p.worker, err = supervisor.LeadStageRef(p.supervisor, next.Worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resume(c, ctx, lead, request, func() error { return nil }); !errors.Is(err, errLost) {
		t.Fatalf("did not record the lost peer Resume: %v", err)
	}
	checkCalls(t, p, "host-prepare", hostStart, observe, "worker-stage", "worker-resume")
	if _, err := cold(c).OpenTeamLead(ctx, spec.creationRef(), lead.Binding, permitCustodyRead, verifyTeam); !errors.Is(err, ErrHeld) {
		t.Fatalf("lead reopened before all Fork peers were proved: %v", err)
	}
	if coldBoot {
		// The cold link already proved the source cut. Saved-link delivery
		// evidence can reopen the predecessor even while its replacement is partial.
		sealed := ManagedResumeArchive(cut)
		predecessor, err := cold(c).ReadMemberWriterContinuity(ctx, lead, &sealed, peerRef, worker, worker, peerRef,
			sessionview.Receipt{}, lead.Binding.Revision, func(_ supervisor.WorkerRequestRef, record supervisor.WorkerReceipt) string {
				return digestValue(record)
			}, &startup, peer.ForkRole)
		if err != nil || len(predecessor.Intervals) != 1 || !predecessor.Through(peerCut.JournalSnapshot) {
			t.Fatalf("interrupted cold link lost the sealed peer writer: %v", err)
		}
	}
	settled, err := resume(cold(c), ctx, lead, request, func() error {
		t.Fatal("recovered Resume asked to reissue stopped lead release")
		return nil
	})
	if err != nil || settled.Phase != ForkProved || settled.forkOrigin != lead.forkOrigin || len(settled.Members) != 1 ||
		settled.Input != (sessionview.Receipt{}) || settled.Members[0].Ready != team.ready ||
		!reflect.DeepEqual(team.exchange, []supervisor.WorkerOperation{supervisor.WorkerWireResume, supervisor.WorkerWireInspect}) {
		t.Fatalf("wrong exact archive cohort: %v", err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	if got, err := cold(c).OpenTeamLead(ctx, spec.creationRef(), lead.Binding, permitCustodyRead, verifyTeam); err != nil ||
		!reflect.DeepEqual(got, settled) {
		t.Fatalf("archived whole Fork did not reopen exact binding: %v", err)
	}
	if role, err := settled.ForkRole(); err != nil || role != spec.Worker.ForkRole || !settled.Spec.Worker.ForkRole.IsZero() {
		t.Fatalf("resumed custody lost the original Fork role or passed a new seed: %v", err)
	}
	leadPin := leadCut.JournalSnapshot
	leadPin.Owner = settled.Owner
	leadWriter, err := cold(c).ReadWriterContinuity(ctx, settled, nil)
	if err != nil || leadWriter.ForkOrigin.Role != spec.Worker.ForkRole || len(leadWriter.Intervals) != 2 ||
		!leadWriter.Through(leadPin) || leadWriter.Through(leadCut.JournalSnapshot) {
		t.Fatalf("linked archive lost the lead seed across owners: %v", err)
	}
	successor := settled.Members[0]
	peerPin := peerCut.JournalSnapshot
	peerPin.Owner = successor.Ready.Owner
	peerWriter, err := cold(c).ReadMemberWriterContinuity(ctx, settled, nil, peerRef, worker, successor.Ready, successor.Worker,
		sessionview.Receipt{}, lead.Binding.Revision, func(_ supervisor.WorkerRequestRef, record supervisor.WorkerReceipt) string {
			return digestValue(record)
		}, &startup, peer.ForkRole)
	if err != nil || peerWriter.ForkOrigin.Role != peer.ForkRole || len(peerWriter.Intervals) != 2 ||
		!peerWriter.Through(peerPin) || peerWriter.Through(peerCut.JournalSnapshot) || !reflect.DeepEqual(peerWriter.Startup, &startup) {
		t.Fatalf("linked archive lost the peer seed or independent Startup across owners: %v", err)
	}
	// Delete seals the replacement, but an older queued row still names the
	// original writer. Only the moved continuation can prove that interval.
	completed, err := cold(c).CompletedResume(ctx, settled)
	if err != nil || completed == nil {
		t.Fatalf("missing completed replacement: %v", err)
	}
	final := ManagedResumeArchive(cut)
	final.Completed = completed
	final.Lead.Worker.Host, final.Lead.Worker.Worker = settled.Supervisor, settled.Worker
	final.Lead.ReadySHA256 = digestValue(settled)
	final.Lead.Journal.JournalSnapshot = leadPin
	finalMember := final.Members[0]
	finalMember.Worker.Host, finalMember.Worker.Worker = settled.Supervisor, successor.Worker
	finalMember.ReadySHA256 = digestValue(successor.Ready)
	finalMember.Journal.JournalSnapshot = peerPin
	final.Members = []SealedResumeWriter{finalMember}
	path, err := c.continuationPathForSlug(spec.Descriptor.Slug)
	if err != nil {
		t.Fatal(err)
	}
	removed := filepath.Join(userstate.WorkspaceDirectory(c.Bindings.Root, "removed", c.Bindings.Workspace), "fixture-delete", "snajpagent-selectors")
	if err := os.MkdirAll(removed, 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(removed, "continuation.json")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, original, err := c.FromRemoval(ctx, moved, spec.creationRef(), settled.Binding, verifyTeam)
	if err != nil {
		t.Fatalf("exact moved continuation was held after slug reuse: %v", err)
	}
	archived, err := reader.ArchivedLead(ctx, original, final)
	if err != nil || !reflect.DeepEqual(archived, settled) {
		t.Fatalf("the terminal successor was not proved from its moved source: %v", err)
	}
	readMember := func(cut ManagedResumeArchive, ref supervisor.WorkerRequestRef) (WriterContinuity, error) {
		return reader.ReadMemberWriterContinuity(ctx, archived, &cut, ref, worker, successor.Ready, successor.Worker,
			sessionview.Receipt{}, lead.Binding.Revision, func(_ supervisor.WorkerRequestRef, record supervisor.WorkerReceipt) string {
				return digestValue(record)
			}, &startup, peer.ForkRole)
	}
	writers, err := readMember(final, peerRef)
	prior, ok := writers.ClaimedBy(worker.Owner.SessionID, worker.Owner.InstanceID)
	if err != nil || !ok || prior.Outgoing == nil || *prior.Outgoing != peerCut || prior.Binding.Revision != lead.Binding.Revision || writers.Owner != successor.Ready.Owner {
		t.Fatalf("terminal removal lost the original outgoing member interval: %v", err)
	}
	broken := final
	broken.Members = append([]SealedResumeWriter(nil), final.Members...)
	broken.Members[0].ReadySHA256 = strings.Repeat("f", 64)
	if _, err := readMember(broken, peerRef); err == nil {
		t.Fatal("terminal removal used a broken Ready seal")
	}
	crossedPeer := peerRef
	crossedPeer.MemberIncarnation = spec.LeadIncarnation
	if _, err := readMember(final, crossedPeer); err == nil {
		t.Fatal("terminal removal used a crossed seat")
	}
	// Retained proof and the real intake are independently reopened after the
	// moved-selector step. Neither original row has ever reached issue.
	store, err = inputdelivery.OpenProvisionedManaged(ctx, c.Bindings.Root, storeScope, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	for _, key := range keys {
		row, err := store.LoadIntake(ctx, key)
		if err != nil || row.Destination != destination || !row.Head || row.Attempt != 0 || row.Native != nil ||
			prior.Owner.InstanceID != row.Destination.OwnerInstance {
			t.Fatalf("old queued head did not survive the replacement and removal fixture: %v", err)
		}
		if won, err := store.RefuseIntake(ctx, row, context.Context.Err); err != nil || !won {
			t.Fatalf("proven unissued row did not settle: %t, %v", won, err)
		}
		finished, err := store.LoadIntake(ctx, key)
		if err != nil || finished.State != inputdelivery.ManagedIntakeNotSent || finished.Native != nil || finished.Attempt != 0 {
			t.Fatalf("retired queued row gained a native claim: %v", err)
		}
	}
	if active, err := store.HasIntakeWork(ctx, ref.Session); err != nil || active {
		t.Fatalf("the original seat did not drain: %t, %v", active, err)
	}
	checkCalls(t, p)
}

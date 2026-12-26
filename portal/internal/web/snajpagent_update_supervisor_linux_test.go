//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestSnajpagentDetachedUpdateSupervisorAdmitsExactIssue(t *testing.T) {
	for _, full := range []bool{false, true} {
		name := "Solo Direct"
		if full {
			name = "Full fallback"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			var f *protectedDirectHTTPFixture
			sourceApp := "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
			targetApp := "/nix/store/" + strings.Repeat("b", 32) + "-update"
			if full {
				f, _, _, _, _ = fullNewLeadRetirementFixtureWithTeam(t, 5)
			} else {
				peer := newSnajpagentCompositionPeer()
				peer.launchAppStorePath = sourceApp
				peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
					receipt.Request.Profile, receipt.Request.HostProvider = providerconfig.Subscription, "openai"
					receipt.Snajpagent.NativeDirect, receipt.Snajpagent.IRCControlVersion = true, 1
					spec.Worker = newSnajpagentLaunchSpec(*receipt, snajpagentNewRuntime{installedWeb: true}).Worker
				}
				f = newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
			}
			scope := f.audience.receipt
			a, err := openSnajpagentColdAdmission(ctx, scope, context.Context.Err)
			if err != nil {
				t.Fatal(err)
			}
			lead := a.original
			if lead.Spec.Descriptor.AppStorePath != sourceApp {
				t.Fatal("fixture did not retain the exact source app")
			}
			op := restartUpdateFixtureOperation(scope.Slug)
			var stopped SnajpagentArchiveRecord
			if full {
				var members []teamruntime.SnajpagentReadyMember
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					for _, member := range a.roster.Members {
						ready, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, a.roster.Scope(), member, lead)
						if err != nil {
							return err
						}
						members = append(members, ready)
					}
					return nil
				})
				stopped = fullNewLeadRemovalFixtureCut(t, lead, members, *a.roster, a.proof.ExpectedReceiptSHA256, op.Options.JournalID, nil)
			} else {
				stopped = SnajpagentArchiveRecord{Sample: SnajpagentArchiveSample{
					Target: sessionlifecycle.StopTarget{BindingRevision: lead.Binding.Revision, BindingDigest: inputdelivery.Digest(lead.Binding)},
					Owner:  lead.Owner, Worker: supervisor.ManagedResumePredecessor{
						Host: lead.Supervisor, Worker: lead.Worker, EnvironmentDigest: planDigest("fixture environment"),
					},
					Journal: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
						Dotdir:     filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
						Executable: filepath.Join(sourceApp, "bin", "snajpagent"), Owner: lead.Owner,
						Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
						Journal:   ownerlaunch.JournalFileID{Device: 1, Inode: 3},
						Sequence:  lead.Input.Sequence + 1, End: 8192, SHA256: planDigest("lead journal"),
					}, Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4}},
					InitialRequestID: lead.Input.RequestID, InitialSequence: lead.Input.Sequence, ReadySHA256: inputdelivery.Digest(lead),
				}}
			}
			source := snajpagentColdSource{
				Schema: 2, Session: retainedSnajpagentCreationRef(a.receipt).Session,
				ReceiptID: a.receipt.ReceiptID, ReceiptSHA256: a.proof.ExpectedReceiptSHA256,
				DeliveriesSHA256: planDigest("settled attempts"), UpdateOperationID: op.Options.JournalID, UpdateTargetID: op.Options.TargetID,
				Update: &sessionlaunch.ManagedUpdateResumeSource{SourceApp: sourceApp, TargetApp: targetApp,
					Predecessor: lead.Running.InvocationRef, Cut: sessionlaunch.ManagedResumeCutProof(stopped.resumeArchive())},
			}
			var link sessionlaunch.ManagedColdResumeLink
			if full {
				source.Room, source.RosterSHA256, source.TeamAttemptsSHA256 = a.roster.RoomIRC, inputdelivery.Digest(a.roster), stopped.Cohort.AttemptsSHA256
				link = publishFullUpdateRoomCutFixture(t, f, &source, &op)
			}
			leadCut, err := encodeSnajpagentResumeCut(source.Update.Cut.Lead.Journal, lead.Input.Sequence, lead.Input.RequestID,
				sessionview.StartupAnchor{}, strings.Repeat("a", 32)+".1.2.3.4")
			if err != nil {
				t.Fatal("lead cut:", err)
			}
			plan := snajpagentColdPlan{source: source, lead: snajpagentColdWriter{seal: source.Update.Cut.Lead, cut: leadCut}}
			if full {
				plan.cohort = &sessionlaunch.ManagedResumeCohort{BindingSHA256: source.Update.Cut.BindingSHA256, RosterSHA256: source.RosterSHA256}
				addresses := []string{"lead"}
				for _, member := range a.roster.Members {
					addresses = append(addresses, member.Selection.Address)
				}
				for i, member := range a.roster.Members {
					seal, startup := source.Update.Cut.Members[i], *member.Ready.Startup
					cut, err := encodeSnajpagentResumeCut(seal.Journal, 0, "", startup, strings.Repeat("a", 32)+".1.2.3.4")
					if err != nil {
						t.Fatal("member cut:", err)
					}
					packet, hash, err := supervisor.TeamHostContext(member.Selection.Instructions, addresses)
					if err != nil || hash != member.HostContextSHA256 {
						t.Fatal("member host context:", err)
					}
					previous := supervisor.WorkerRequest{
						ID: seal.Worker.Worker.RequestID, Member: member.Selection.Address, ConfigDigest: member.ConfigDigest,
						WorkingDirectory: lead.Spec.Worker.WorkingDirectory, IRCControl: true, IRCStartupPeer: true,
						NativeTeamFallback: true, AddID: member.AddID, MemberIncarnation: member.Incarnation,
						HostContext: packet, HostContextSHA256: hash,
					}
					req := coldWorkerRequest(previous, snajpagentColdWriter{seal: seal, cut: cut}, coldRequestID(op.Options.JournalID, member.Selection.Address))
					plan.cohort.Members = append(plan.cohort.Members, sessionlaunch.ManagedResumeMemberSpec{Request: req, Startup: &startup})
				}
			}
			if !full {
				link, err = publishSnajpagentColdSource(ctx, scope, source)
				if err != nil {
					t.Fatal("published source:", err)
				}
			}
			request := plan.request(lead, link)
			d := request.Spec.Descriptor
			host := lead.Running
			host.RequestID, host.Digest, host.InvocationID = d.RequestID, planDigest("successor request"), strings.Repeat("7", 32)
			host.MainPID++
			supervisorReady := lead.Supervisor
			supervisorReady.Descriptor, supervisorReady.Digest, supervisorReady.InvocationID, supervisorReady.PID =
				d, host.Digest, host.InvocationID, host.MainPID
			path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "creation", scope.Slug+".json")
			original := readLeadRemovalFixture(t, path)
			if !bytes.HasPrefix(original, []byte(`{"schema":1,`)) || !bytes.HasSuffix(original, []byte("}\n")) {
				t.Fatal("original checkpoint is not in the expected shape")
			}
			prefix := bytes.Replace(original[:len(original)-2], []byte(`{"schema":1,`), []byte(`{"schema":6,`), 1)
			arm := sessionlaunch.ManagedResumeRecord{Request: request, Phase: sessionlaunch.HostIssued, Host: &host.RequestRef}
			saveArm := func() {
				t.Helper()
				raw, err := json.Marshal(arm)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, bytes.Join([][]byte{prefix, []byte(`,"resume":`), raw, []byte("}\n")}, nil), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store, err := newLifecycleOperationStore(scope.Workspace, scope.UserStateRoot)
			if err != nil {
				t.Fatal(err)
			}
			op.State, op.Phase, op.Options.JournalExpected = "running", "stopping", true
			op.Options.JournalEvidence = snajpagentUpdateSourceAdmissionSHA256(source)
			if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
				t.Fatal(err)
			}
			saveArm()
			check := func(ctx context.Context) error { return ctx.Err() }
			if actual, err := CheckSnajpagentUpdateSupervisor(ctx, scope, d, host.Digest, []string{"/other", sourceApp}, check); err != nil || actual != sourceApp {
				admitted, admitErr := openSnajpagentTransferAdmission(ctx, scope, op.Options.JournalID, check)
				if admitErr != nil {
					t.Fatalf("bootstrapping before Running: %v (admission: %v)", err, admitErr)
				}
				_, _, linkErr := admitted.controller.UpdateSupervisorLink(ctx, admitted.original, d, host.Digest)
				_, _, sourceErr := admitted.openUpdateSource(ctx, *request.Update)
				t.Fatalf("bootstrapping before Running: %v (link: %v, source: %v)", err, linkErr, sourceErr)
			}
			arm.Phase, arm.Running = sessionlaunch.HostRunning, &host
			saveArm()
			if actual, err := CheckSnajpagentUpdateSupervisor(ctx, scope, d, host.Digest, []string{"/other", sourceApp}, check); err != nil || actual != sourceApp {
				t.Fatal("bootstrapping before Ready:", err)
			}
			crossed := d
			crossed.AppStorePath = sourceApp
			checkSource := func(current supervisor.Descriptor, digest, source string) error {
				_, err := CheckSnajpagentUpdateSupervisor(ctx, scope, current, digest, []string{source}, check)
				return err
			}
			if checkSource(crossed, host.Digest, sourceApp) == nil ||
				checkSource(d, host.Digest, targetApp) == nil ||
				checkSource(d, planDigest("crossed digest"), sourceApp) == nil {
				t.Fatal("crossed credential or package acquired Team")
			}
			transitionPath := filepath.Join(scope.UserStateRoot, "transition.lock")
			transition, err := os.OpenFile(transitionPath, os.O_RDONLY|os.O_CREATE, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer transition.Close()
			if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH); err != nil {
				t.Fatal(err)
			}
			config := SnajpagentTeamConfig{Scope: scope, PackageRoot: targetApp, AuthorityDir: f.server.config.AuthorityDir,
				Catalog:              &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"},
				OrdinaryUpdateSource: sourceApp, CheckDirectProviderMenu: check,
				HostStateRoot: filepath.Dir(filepath.Dir(lead.Spec.InstanceDirectory)),
				Check: func(ctx context.Context, lock *os.File, _ bool) error {
					if !sameSnajpagentHistoryLock(lock, transitionPath) {
						t.Fatal("update callbacks crossed transition lock")
					}
					return ctx.Err()
				},
			}
			if full {
				config.Catalog.CatalogDigest = a.receipt.Request.Team.Preset.CatalogDigest
			}
			var locks []*os.File
			for _, suffix := range []string{".lock", ".creation.lock"} {
				lock, err := os.OpenFile(filepath.Join(config.AuthorityDir, scope.Slug+suffix), os.O_RDONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				locks = append(locks, lock)
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			team := SnajpagentSupervisorTeam(config, "")
			if team.IRC(ctx, supervisorReady, request.Spec.Worker) == nil {
				t.Fatal("HostRunning alone admitted a worker")
			}
			ref, err := supervisor.LeadStageRef(supervisorReady, request.Spec.Worker)
			if err != nil {
				t.Fatal(err)
			}
			arm.Phase, arm.Supervisor, arm.Worker = sessionlaunch.WorkerIssued, &supervisorReady, &ref
			saveArm()
			if err := team.IRC(ctx, supervisorReady, request.Spec.Worker); err != nil {
				t.Fatal("exact lead issue:", err)
			}
			crossWorker := request.Spec.Worker
			crossWorker.ConfigDigest = planDigest("different worker")
			if team.IRC(ctx, supervisorReady, crossWorker) == nil {
				t.Fatal("crossed staged worker was admitted")
			}
			op.State, op.FinishedAt = "paused", op.UpdatedAt
			if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
				t.Fatal(err)
			}
			if team.IRC(ctx, supervisorReady, request.Spec.Worker) == nil {
				t.Fatal("paused receipt authorized a worker Resume")
			}
			op.State, op.FinishedAt = "running", ""
			if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
				t.Fatal(err)
			}
			if !full {
				return
			}
			owner := lead.Owner
			owner.InstanceID, owner.PID = strings.Repeat("8", 32), owner.PID+100
			arm.Phase, arm.Owner = sessionlaunch.LeadProved, &owner
			for i, member := range request.Cohort.Members {
				ref, err := supervisor.MemberStageRef(supervisorReady, member.Request)
				if err != nil {
					t.Fatal(err)
				}
				arm.Members = append(arm.Members, sessionlaunch.ManagedResumeMemberProgress{Worker: ref})
				saveArm()
				wire := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
					Operation: supervisor.WorkerWireResume, Worker: ref, Host: supervisorReady.WorkerHost()}
				proof, err := team.Member(ctx, supervisorReady, wire, member.Request)
				if err != nil {
					t.Fatalf("member %d exact issue: %v", i, err)
				}
				if err := proof.Check(ctx); err != nil {
					t.Fatalf("member %d running issue at launch: %v", i, err)
				}
				if i == 0 {
					// Pause after admission, while the staged issue and its locks are held.
					op.State, op.FinishedAt = "paused", op.UpdatedAt
					if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
						t.Fatal(err)
					}
					if err := proof.Check(ctx); !errors.Is(err, sessionlaunch.ErrHeld) {
						t.Fatalf("peer Resume at launch after pause: got %v, want held", err)
					}
				}
				proof.Release()
				if i == 0 {
					wire.Operation = supervisor.WorkerWireInspect
					inspect, err := team.Member(ctx, supervisorReady, wire, member.Request)
					if err != nil {
						t.Fatal("paused peer Inspect admission:", err)
					}
					err = inspect.Check(ctx)
					inspect.Release()
					if err != nil {
						t.Fatal("paused peer Inspect of exact issue:", err)
					}
					op.State, op.FinishedAt = "running", ""
					if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
						t.Fatal(err)
					}
				}
				previous := member.Request.ManagedResume.Owner
				current := previous
				current.InstanceID, current.PID = fmt.Sprintf("%032x", i+180), previous.PID+100
				arm.Members[i].Ready = &supervisor.WorkerReceipt{RequestID: ref.RequestID, State: supervisor.WorkerReady,
					Owner: current, PreviousOwner: previous}
			}
			arm.Phase = sessionlaunch.Ready
			saveArm()
			first := arm.Members[0]
			wire := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
				Operation: supervisor.WorkerWireInspect, Worker: first.Worker, Host: supervisorReady.WorkerHost()}
			proof, err := team.Member(ctx, supervisorReady, wire, request.Cohort.Members[0].Request)
			if err != nil || proof.Check(ctx) != nil {
				t.Fatal("post-Ready first peer Inspect:", err)
			}
			proof.Release()

			pending, err := openSnajpagentTransferAdmission(ctx, scope, op.Options.JournalID, check)
			if err != nil {
				t.Fatal(err)
			}
			successor, err := pending.openLead(ctx, pending.original.Binding, false)
			if err != nil {
				t.Fatal(err)
			}
			room, grant, err := proveSnajpagentTransferRoom(ctx, pending, source, link.SourceSHA256, successor, nil, check)
			if err != nil {
				t.Fatal("successor Room:", err)
			}
			if err := publishSnajpagentColdRoom(ctx, pending.teams, pending.roster, *source.Room, room, check); err != nil {
				t.Fatal("publish successor Room:", err)
			}
			proof, err = team.Member(ctx, supervisorReady, wire, request.Cohort.Members[0].Request)
			if err != nil || proof.Check(ctx) != nil {
				t.Fatal("first peer Inspect across Room publication:", err)
			}
			proof.Release()
			roomWire := supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomStatus,
				Host: supervisorReady.WorkerHost(), Generation: room.Generation}
			if err := team.RoomIRC.Admit(ctx, supervisorReady, roomWire, func(got supervisor.IRCRoomGrant) error {
				if got.Endpoint != grant.Endpoint || len(got.Owners) != len(grant.Owners) || got.Owners[1] != grant.Owners[1] {
					t.Fatal("Room status received a crossed grant")
				}
				return nil
			}); err != nil {
				t.Fatal("first Room status:", err)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				member := pending.roster.Members[0]
				read := func(lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember) error {
					original, current, writers, err := readSnajpagentCommandMember(ctx, &pending.controller, store,
						*pending.roster, lead, member, nil, nil, nil)
					if err != nil {
						return err
					}
					seal := source.Update.Cut.Members[0].Journal
					issuer, found := writers.Issuer(seal.Owner)
					if original.Worker.Owner != seal.Owner || current.WorkerRef != first.Worker ||
						current.Worker != *first.Ready || !found || issuer.Outgoing == nil || *issuer.Outgoing != seal {
						return sessionlaunch.ErrHeld
					}
					return nil
				}
				if err := read(successor, member); err != nil {
					t.Fatal("adopted first peer continuity:", err)
				}
				crossedRoot := member
				crossedRoot.PackageRoot = targetApp
				crossedTarget := successor
				crossedTarget.Spec.Descriptor.AppStorePath = sourceApp
				crossedSupervisor := successor
				crossedSupervisor.Supervisor = lead.Supervisor
				crossedStage := member
				crossedStage.AddID = pending.roster.Members[1].AddID
				if read(successor, crossedRoot) == nil || read(crossedTarget, member) == nil ||
					read(crossedSupervisor, member) == nil || read(successor, crossedStage) == nil {
					t.Fatal("crossed adopted peer acquired continuity")
				}
				return nil
			})
			updateLink := arm.Request.Update
			crossedLink := *updateLink
			crossedLink.SourceSHA256 = planDigest("different update source")
			arm.Request.Update = &crossedLink
			saveArm()
			if _, err := pending.openLead(ctx, pending.original.Binding, false); err == nil {
				t.Fatal("crossed Update link acquired adopted custody")
			}
			arm.Request.Update = updateLink
			saveArm()
			op.State, op.Phase, op.FinishedAt = "complete", "complete", op.UpdatedAt
			if err := store.restartUpdateStore().saveOperation(scope.Slug, &op); err != nil {
				t.Fatal(err)
			}
			for _, lock := range locks {
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
					t.Fatal(err)
				}
			}
			proof, err = team.Member(ctx, supervisorReady, wire, request.Cohort.Members[0].Request)
			if err != nil || proof.Check(ctx) != nil {
				t.Fatal("handoff to ordinary member Inspect:", err)
			}
			proof.Release()
		})
	}
}

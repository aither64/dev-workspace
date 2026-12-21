//go:build linux

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// Model the persisted stopped records around replacement and Delete. Both
// accepted rows survive a closed database before the next real worker pass.
func testSnajpagentDurableMemberRemoval(t *testing.T, f *protectedDirectHTTPFixture, receipt snajpagentCreationReceipt,
	original sessionlaunch.LeadCustody, roster teamruntime.SnajpagentRoster, first, follower inputdelivery.ManagedIntake,
) {
	t.Helper()
	ctx, s := t.Context(), f.server
	scope := s.snajpagentHistoryScope(roster.Slug)
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	original.Binding = binding
	var originalMembers []teamruntime.SnajpagentReadyMember
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		for _, member := range roster.Members {
			ready, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
			if err != nil {
				return err
			}
			originalMembers = append(originalMembers, ready)
		}
		return nil
	})

	prior := memberRetirementFixtureCut(t, original, originalMembers, roster, first.Destination.ReceiptSHA256, planDigest("first archive"), nil)
	priorArchive, err := snajpagentArchiveDigest(prior)
	if err != nil {
		t.Fatal(err)
	}
	previous := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "archived-worktrees", scope.Workspace), scope.Slug, prior.OperationID)
	if err := os.MkdirAll(previous, 0700); err != nil {
		t.Fatal(err)
	}
	writeMemberRetirementFixture(t, filepath.Join(previous, "lifecycle.json"), map[string]any{
		"schema": 6, "workspace": scope.Workspace, "slug": scope.Slug, "operation_id": prior.OperationID,
		"phase": "archived", "mode": "archived", "proven_heads": map[string]string{}, "finalized_at": "2026-12-20T12:00:00Z",
		"retained_thread_id": nil, "target_tracking_sha256": planDigest("archive tracking"), "snajpagent": prior,
	})
	cut, err := snajpagentManagedResumeCut(prior, original.Spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	request, err := newSnajpagentManagedResume(planDigest("replacement"), original, prior.Sample, cut)
	if err != nil {
		t.Fatal(err)
	}
	request.Archive = &sessionlaunch.ManagedResumeLink{ArchiveOperation: prior.OperationID, ArchiveSHA256: priorArchive}
	request.Cohort = &sessionlaunch.ManagedResumeCohort{BindingSHA256: inputdelivery.Digest(binding), RosterSHA256: prior.Cohort.RosterSHA256}
	successor := original
	successor.Spec = request.Spec
	successor.Owner.InstanceID, successor.Owner.PID = strings.Repeat("d", 32), original.Owner.PID+100
	successor.Host = compositionHostRequest(request.Spec.Descriptor)
	successor.Running.RequestRef = successor.Host
	successor.Running.InvocationID = strings.Repeat("e", 32)
	successor.Supervisor.Descriptor = request.Spec.Descriptor
	successor.Supervisor.InvocationID = successor.Running.InvocationID
	successor.Worker, err = supervisor.LeadStageRef(successor.Supervisor, request.Spec.Worker)
	if err != nil {
		t.Fatalf("replacement lead stage: %v", err)
	}
	completed := sessionlaunch.ManagedResumeRecord{Request: request, Phase: sessionlaunch.Ready, Host: &successor.Host,
		Running: &successor.Running, Supervisor: &successor.Supervisor, Worker: &successor.Worker, Owner: &successor.Owner}
	addresses := []string{"lead"}
	for _, member := range roster.Members {
		addresses = append(addresses, member.Selection.Address)
	}
	newMembers := append([]teamruntime.SnajpagentReadyMember(nil), originalMembers...)
	for i, old := range originalMembers {
		member := roster.Members[i]
		packet, digest, err := supervisor.TeamHostContext(member.Selection.Instructions, addresses)
		if err != nil {
			t.Fatal(err)
		}
		seal := prior.Cohort.Members[i]
		cut, err := snajpagentResumeJournalCut(seal.Sampled, seal.Receipt.Proof)
		if err != nil {
			t.Fatal(err)
		}
		worker := supervisor.WorkerRequest{ID: fmt.Sprintf("aaaa0000-0000-4000-8000-%012x", i+1), Member: old.WorkerRef.Member,
			Action: supervisor.WorkerResume, WorkingDirectory: original.Spec.Worker.WorkingDirectory, ConfigDigest: member.ConfigDigest,
			SessionID: old.Worker.Owner.SessionID, PreviousRequestID: old.WorkerRef.RequestID, AddID: member.AddID, MemberIncarnation: member.Incarnation,
			HostContext: packet, HostContextSHA256: digest, IRCStartupPeer: true, NativeTeamFallback: true, IRCControl: true,
			ManagedResume: supervisor.ManagedResumeProjection{Predecessor: seal.Worker, Owner: old.Worker.Owner, ReadySHA256: seal.ReadySHA256, Cut: cut}}
		request := sessionlaunch.ManagedResumeMemberSpec{Request: worker, Startup: old.Startup}
		completed.Request.Cohort.Members = append(completed.Request.Cohort.Members, request)
		ref, err := supervisor.MemberStageRef(successor.Supervisor, worker)
		if err != nil {
			t.Fatalf("replacement member stage: %v", err)
		}
		next := &newMembers[i]
		next.WorkerRef, next.Worker.RequestID, next.Worker.PreviousOwner = ref, worker.ID, old.Worker.Owner
		next.Worker.Owner.InstanceID, next.Worker.Owner.PID = fmt.Sprintf("%032x", 256+i), old.Worker.Owner.PID+100
		next.Caller.Owner.InstanceID, next.Caller.Identity.Generation = next.Worker.Owner.InstanceID, next.Worker.Owner.InstanceID
		completed.Members = append(completed.Members, sessionlaunch.ManagedResumeMemberProgress{Worker: ref, Ready: &next.Worker})
		successor.Members = append(successor.Members, sessionlaunch.ManagedResumeMemberCustody{Spec: request, Worker: ref, Ready: next.Worker})
	}
	final := memberRetirementFixtureCut(t, successor, newMembers, roster, first.Destination.ReceiptSHA256, planDigest("remove replacement"), &completed)
	root := userstate.WorkspaceDirectory(scope.UserStateRoot, "removed", scope.Workspace)
	removed := filepath.Join(root, "record-"+scope.Slug+"-fixture")
	selectors := filepath.Join(removed, "snajpagent-selectors")
	if err := os.MkdirAll(selectors, 0700); err != nil {
		t.Fatal(err)
	}
	continuation := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "creation", scope.Slug+".json")
	state := readMemberRetirementFixture(t, continuation)
	if !bytes.HasPrefix(state, []byte(`{"schema":1,`)) || !bytes.HasSuffix(state, []byte("}\n")) {
		t.Fatal("original continuation is outside the canonical schema")
	}
	resume, err := json.Marshal(completed)
	if err != nil {
		t.Fatal(err)
	}
	// The continuation reader checks the canonical field order. Extend the
	// bytes emitted by the original controller with its final resume field.
	state = bytes.Replace(state[:len(state)-2], []byte(`{"schema":1,`), []byte(`{"schema":4,`), 1)
	state = append(state, []byte(`,"resume":`)...)
	state = append(state, resume...)
	state = append(state, '}', '\n')
	if err := os.WriteFile(continuation, state, 0600); err != nil {
		t.Fatal(err)
	}
	roster.RoomIRC = final.Cohort.RoomIRC
	writeMemberRetirementFixture(t, filepath.Join(selectors, "binding.json"), binding)
	writeMemberRetirementFixture(t, filepath.Join(selectors, "roster.json"), roster)
	for name, source := range map[string]string{"continuation": continuation, "creation": s.creationPath(scope.Slug), "input": s.snajpagentInitialInputPath(receipt)} {
		if err := os.Rename(source, filepath.Join(selectors, name+".json")); err != nil {
			t.Fatal(err)
		}
	}
	// The current slug must never supply predecessor identity or continuity.
	writeMemberRetirementFixture(t, continuation, map[string]string{"different": "continuation"})
	replacementReceipt := receipt
	replacementReceipt.ReceiptID = planDigest("unrelated creation at the reused slug")
	if err := s.publishSnajpagentCreationReceipt(replacementReceipt); err != nil {
		t.Fatal(err)
	}
	tracking := filepath.Join(removed, "work")
	if err := os.Rename(filepath.Join(scope.Workspace, "work", scope.Slug), tracking); err != nil {
		t.Fatal(err)
	}
	var index unix.Stat_t
	if err := unix.Stat(tracking, &index); err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{"roster": inputdelivery.Digest(roster)}
	for _, name := range []string{"binding", "creation", "continuation", "input"} {
		digests[name] = planDigest(string(readMemberRetirementFixture(t, filepath.Join(selectors, name+".json"))))
	}
	marker := map[string]any{
		"schema": 3, "workspace": scope.Workspace, "slug": scope.Slug, "tracking": "work", "recovery": removed,
		"operation_id": final.OperationID, "state": "removed", "phase": "prepared", "removed_at": "2026-12-20T12:01:00Z",
		"snajpagent": final, "snajpagent_selectors": digests, "snajpagent_tracking": map[string]any{
			"device": index.Dev, "inode": index.Ino, "manifest_sha256": planDigest(string(readMemberRetirementFixture(t, filepath.Join(tracking, session.ManifestName)))),
		},
	}
	markerPath := filepath.Join(removed, "recovery.json")
	assertHeld := func(reason string) {
		t.Helper()
		writeMemberRetirementFixture(t, markerPath, marker)
		if err := s.dispatchSnajpagentDurableHead(ctx, first); err == nil {
			t.Fatalf("%s settled the first row", reason)
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			for _, row := range []inputdelivery.ManagedIntake{first, follower} {
				got, err := store.LoadIntake(ctx, row.Key)
				if err != nil || !reflect.DeepEqual(got, row) {
					t.Fatalf("%s changed a frozen row: %v", reason, err)
				}
			}
			return nil
		})
	}
	assertHeld("pending removal")
	marker["phase"] = "removed"
	crossedResume := completed
	crossedResume.Request.OperationID = planDigest("crossed replacement")
	crossed := final
	crossed.CompletedResume = &crossedResume
	marker["snajpagent"] = crossed
	assertHeld("crossed completed continuation")
	broken := *final.Cohort
	broken.Members = slices.Clone(broken.Members)
	broken.Members[0].ReadySHA256 = planDigest("broken Ready seal")
	crossed = final
	crossed.Cohort = &broken
	marker["snajpagent"] = crossed
	assertHeld("broken final Ready seal")
	marker["snajpagent"] = final
	writeMemberRetirementFixture(t, markerPath, marker)
	if err := session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot); err != nil {
		t.Fatalf("terminal removal fixture: %v", err)
	}
	ref := first.Destination.Handle.Conversation
	dest := first.Destination
	proof, err := session.FindCompletedSnajpagentMemberRemoval(scope.UserStateRoot, ref, dest.OwnerInstance,
		dest.ReceiptID, dest.ReceiptSHA256, dest.DeletionEpoch, dest.BindingRevision)
	if err != nil || proof == nil || proof.FinalOwner != newMembers[0].Worker.Owner.InstanceID || proof.FinalOwner == dest.OwnerInstance {
		t.Fatalf("removal failed to match replacement seat: %v", err)
	}
	crossedSeat := ref
	crossedSeat.Incarnation = planDigest("a different seat")
	if candidate, err := session.FindCompletedSnajpagentMemberRemoval(scope.UserStateRoot, crossedSeat, dest.OwnerInstance,
		dest.ReceiptID, dest.ReceiptSHA256, dest.DeletionEpoch, dest.BindingRevision); err != nil || candidate != nil {
		t.Fatalf("removal matched a crossed seat: %v", err)
	}
	if candidate, err := session.FindCompletedSnajpagentMemberRemoval(scope.UserStateRoot, ref, dest.OwnerInstance,
		dest.ReceiptID, dest.ReceiptSHA256, dest.DeletionEpoch, dest.BindingRevision+1); err != nil || candidate != nil {
		t.Fatalf("removal matched a binding outside the sealed interval: %v", err)
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		for _, original := range []inputdelivery.ManagedIntake{first, follower} {
			due, err := store.DueIntake(ctx, time.Now().UnixMilli(), inputdelivery.ManagedIntakeCursor{}, 8)
			if err != nil || len(due) != 1 || due[0].Key != original.Key || due[0].State != inputdelivery.ManagedIntakeQueued {
				t.Fatalf("wrong reopened FIFO head: %v", err)
			}
			s.processSnajpagentDurableSend(ctx, store, due[0])
			got, err := store.LoadIntake(ctx, original.Key)
			if err != nil || got.State != inputdelivery.ManagedIntakeNotSent || got.Sequence != original.Sequence || got.Attempt != 0 ||
				got.Native != nil || got.Destination != original.Destination || !reflect.DeepEqual(got.Request, original.Request) {
				t.Fatalf("production worker left state %s or changed the original request or attempt: %v", got.State, err)
			}
			if _, err := store.LoadIntakeAttempt(ctx, got); !errors.Is(err, inputdelivery.ErrNotFound) {
				t.Fatalf("retirement left an unexpected attempt: %v", err)
			}
		}
		if remaining, err := store.HasAnyIntakeWork(ctx); err != nil || remaining {
			t.Fatalf("retired seat did not drain: %t, %v", remaining, err)
		}
		return nil
	})
}

func memberRetirementFixtureCut(t *testing.T, lead sessionlaunch.LeadCustody, members []teamruntime.SnajpagentReadyMember,
	roster teamruntime.SnajpagentRoster, receiptSHA, operation string, completed *sessionlaunch.ManagedResumeRecord,
) SnajpagentArchiveRecord {
	t.Helper()
	originSeq, originID, err := lead.Origin()
	if err != nil {
		t.Fatal(err)
	}
	worker := func(ref supervisor.WorkerRequestRef) supervisor.ManagedResumePredecessor {
		return supervisor.ManagedResumePredecessor{Host: lead.Supervisor, Worker: ref, EnvironmentDigest: planDigest("fixture environment")}
	}
	stopped := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, index uint64, seq, end uint64, sha string) ownerlaunch.StoppedJournalSnapshot {
		return ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Dotdir:     filepath.Join(lead.Spec.InstanceDirectory, "members", ref.Member, "dotdir"),
			Executable: filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), Owner: owner,
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: index}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: index + 1},
			Sequence: seq, End: end, SHA256: sha,
		}, Lock: ownerlaunch.JournalFileID{Device: 1, Inode: index + 2}}
	}
	prepared := func(journal ownerlaunch.StoppedJournalSnapshot, index int, sequence uint64, origin string, anchor sessionview.StartupAnchor) sessionview.PrepareShutdownReceipt {
		request := sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: journal.Owner.SessionID, InstanceID: journal.Owner.InstanceID},
			RequestID: fmt.Sprintf("%032x", 1000+index), Generation: 7, Watermark: archiveShutdownWatermark(journal)}
		return sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared, Scoped: true,
			Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, DirectCovered: true, InitialSequence: sequence,
				InitialRequestID: origin, Startup: anchor, AuthRevision: strings.Repeat("a", 32) + ".1.2.3.4"}}
	}
	cut := stopped(lead.Worker, lead.Owner, 1, originSeq+1, 8192, planDigest("lead journal"))
	reply := prepared(cut, 0, originSeq, originID, sessionview.StartupAnchor{})
	target := sessionlifecycle.StopTarget{Session: roster.Scope(), BindingRevision: lead.Binding.Revision,
		BindingDigest: inputdelivery.Digest(lead.Binding), Invocation: lead.Running.InvocationRef}
	room := *roster.RoomIRC
	room.State = "revoked"
	room.SupervisorSHA256 = inputdelivery.Digest(lead.Supervisor.WorkerHost())
	room.Owners = nil
	addOwner := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) {
		room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref),
			Session: owner.SessionID, Instance: owner.InstanceID})
	}
	addOwner(lead.Worker, lead.Owner)
	cohort := &SnajpagentArchiveCohort{NativeTeamFallback: true, AttemptsSHA256: planDigest("attempts"), RoomIRC: &room}
	for i, member := range members {
		addOwner(member.WorkerRef, member.Worker.Owner)
		anchor := *member.Startup
		cut := stopped(member.WorkerRef, member.Worker.Owner, uint64(i+1)*3+1, anchor.Sequence, anchor.End, anchor.SHA256)
		reply := prepared(cut, i+1, 0, "", anchor)
		cohort.Members = append(cohort.Members, SnajpagentArchiveMemberSeal{ReadySHA256: inputdelivery.Digest(member), Startup: anchor,
			Worker: worker(member.WorkerRef), Sampled: cut, Request: reply.Request, Receipt: &reply})
	}
	roster.RoomIRC = &room
	cohort.RosterSHA256 = inputdelivery.Digest(roster)
	record := SnajpagentArchiveRecord{Schema: 4, Phase: "drained", OperationID: operation, Request: reply.Request, Receipt: &reply,
		Drained: &target, Cohort: cohort, CompletedResume: completed,
		Sample: SnajpagentArchiveSample{Target: target, Owner: lead.Owner, LeadIncarnation: lead.Spec.LeadIncarnation,
			ReadySHA256: inputdelivery.Digest(lead), InitialSequence: originSeq, InitialRequestID: originID, ReceiptID: lead.Spec.ReceiptID,
			ReceiptSHA256: receiptSHA, ControlGroup: lead.Running.ControlGroup, Socket: filepath.Join(lead.Spec.InstanceDirectory, "control.sock"),
			Journal: cut, Worker: worker(lead.Worker)}}
	if completed != nil {
		record.Schema = 5
	}
	if !record.Valid(operation, roster.Workspace, roster.Slug) {
		t.Fatalf("invalid stopped cohort fixture: replacement=%t cohort=%t lead_scope=%t worker=%t", completed != nil, cohort.valid(record), reply.ScopedFor(record.Request), record.Sample.Worker.Valid())
	}
	return record
}

func readMemberRetirementFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeMemberRetirementFixture(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

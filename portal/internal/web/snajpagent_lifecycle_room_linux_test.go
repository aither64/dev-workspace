//go:build linux

package web

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestArchiveRoomBindsEveryOrderedWriter(t *testing.T) {
	for _, size := range []int{5, 9} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			f := newArchiveFixture(t)
			room := &teamruntime.SnajpagentIRCRoom{State: "enabled", RosterRevision: uint64(2 * size),
				Generation: strings.Repeat("a", 32), Endpoint: "team/" + strings.Repeat("b", 32),
				SupervisorSHA256: inputdelivery.Digest(f.worker.Host.WorkerHost())}
			cohort := &SnajpagentArchiveCohort{RoomIRC: room}
			record := SnajpagentArchiveRecord{Cohort: cohort, Sample: SnajpagentArchiveSample{Worker: f.worker, Owner: f.lead.Owner}}
			record.Sample.Target.BindingRevision = 3 + room.RosterRevision
			add := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) {
				room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member,
					WorkerSHA256: inputdelivery.Digest(ref), Session: owner.SessionID, Instance: owner.InstanceID})
			}
			add(f.worker.Worker, f.lead.Owner)
			for i := 1; i <= size; i++ {
				member := SnajpagentArchiveMemberSeal{Worker: f.worker, Sampled: f.stopped}
				member.Worker.Worker.Member = fmt.Sprintf("implementer%d", i)
				member.Sampled.Owner.SessionID = fmt.Sprintf("%032x", i)
				member.Sampled.Owner.InstanceID = fmt.Sprintf("%032x", i+size)
				cohort.Members = append(cohort.Members, member)
				add(member.Worker.Worker, member.Sampled.Owner)
			}
			if !cohort.matchesRoom(record) || cohort.ReleaseGeneration() != room.Generation {
				t.Fatal("exact room held")
			}
			room.Owners[1], room.Owners[size] = room.Owners[size], room.Owners[1]
			if cohort.matchesRoom(record) {
				t.Fatal("crossed owners admitted")
			}
			room.Owners[1], room.Owners[size] = room.Owners[size], room.Owners[1]
			room.Owners = room.Owners[:size]
			if cohort.matchesRoom(record) {
				t.Fatal("partial room admitted")
			}
		})
	}
}

func TestArchivePeerStartupAtJournalOrigin(t *testing.T) {
	a := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	seal := SnajpagentArchiveMemberSeal{Startup: a, Sampled: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Sequence: a.Sequence, End: a.End, SHA256: a.SHA256,
	}}}
	proof := sessionview.PrepareShutdownProof{Watermark: archiveShutdownWatermark(seal.Sampled), DirectCovered: true, Startup: a}
	if !seal.validOrigin(true) || seal.validOrigin(false) || !seal.matchesProof(proof, false) {
		t.Fatal("wrong origin decision for an idle peer")
	}
	journal := ownerlaunch.StoppedJournalSnapshot{
		JournalSnapshot: ownerlaunch.JournalSnapshot{Sequence: a.Sequence, End: a.End, SHA256: a.SHA256,
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3}},
		Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4},
	}
	cut, err := snajpagentResumeJournalCut(journal, proof)
	if err != nil || !ownerlaunch.IsPeerResumeCut(cut) {
		t.Fatalf("idle peer cut = %q, %v", cut, err)
	}
	proof.AuthRevision = strings.Repeat("d", 32) + ".7.8.9.10"
	mixed, err := snajpagentResumeJournalCut(journal, proof)
	if err != nil || mixed != cut+":"+proof.AuthRevision {
		t.Fatalf("idle mixed peer cut = %q, %v", mixed, err)
	}
	proof.AuthRevision = ""
	proof.Startup.ContextSHA256 = strings.Repeat("c", 64)
	if seal.matchesProof(proof, false) {
		t.Fatal("substituted context accepted")
	}
}

func TestArchiveMixedRoomRetiresColdButRevivesOnlyWithOneCoveredRevision(t *testing.T) {
	f := newArchiveFixture(t)
	record, _, _ := writeTerminalSnajpagentArchiveFixture(t, f, true)
	record.Schema, record.Sample.Target.BindingRevision = 4, 5
	record.Drained = &record.Sample.Target

	peer := record.Sample.Journal
	peer.Owner.SessionID, peer.Owner.InstanceID = strings.Repeat("a", 32), strings.Repeat("b", 32)
	peer.Directory, peer.Journal, peer.Lock = ownerlaunch.JournalFileID{Inode: 31}, ownerlaunch.JournalFileID{Inode: 32}, ownerlaunch.JournalFileID{Inode: 33}
	ref := supervisor.WorkerRequestRef{Member: "implementer0", RequestID: "66666666-6666-4666-8666-666666666666",
		Digest: strings.Repeat("a", 64), AddID: "77777777-7777-4777-8777-777777777777", MemberIncarnation: strings.Repeat("1", 64)}
	peer.Dotdir = filepath.Join(filepath.Dir(record.Sample.Socket), "members", ref.Member, "dotdir")
	anchor := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("e", 64), ContextSHA256: strings.Repeat("f", 64)}
	peer.Sequence, peer.End, peer.SHA256 = anchor.Sequence, anchor.End, anchor.SHA256
	memberRequest := sessionview.PrepareShutdownRequest{
		Owner:     sessionview.Identity{SessionID: peer.Owner.SessionID, InstanceID: peer.Owner.InstanceID},
		RequestID: strings.Repeat("9", 32), Generation: 7, Watermark: archiveShutdownWatermark(peer),
	}
	memberReceipt := sessionview.PrepareShutdownReceipt{Request: memberRequest, Scoped: true, Status: sessionview.Prepared,
		Proof: sessionview.PrepareShutdownProof{Watermark: memberRequest.Watermark, Startup: anchor}}
	roomOwner := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) teamruntime.SnajpagentIRCRoomOwner {
		return teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref),
			Session: owner.SessionID, Instance: owner.InstanceID}
	}
	memberWorker := record.Sample.Worker
	memberWorker.Worker = ref
	record.Cohort = &SnajpagentArchiveCohort{NativeTeamFallback: true,
		RosterSHA256: strings.Repeat("3", 64), AttemptsSHA256: strings.Repeat("4", 64),
		RoomIRC: &teamruntime.SnajpagentIRCRoom{State: "revoked", RosterRevision: 2,
			Generation: strings.Repeat("a", 32), Endpoint: "team/" + strings.Repeat("b", 32),
			SupervisorSHA256: inputdelivery.Digest(record.Sample.Worker.Host.WorkerHost()),
			Owners:           []teamruntime.SnajpagentIRCRoomOwner{roomOwner(record.Sample.Worker.Worker, record.Sample.Owner), roomOwner(ref, peer.Owner)}},
		Members: []SnajpagentArchiveMemberSeal{{Worker: memberWorker, Sampled: peer, ReadySHA256: strings.Repeat("2", 64),
			Startup: anchor, Request: memberRequest, Receipt: &memberReceipt}}}
	lead, idle := &record.Receipt.Proof, &memberReceipt.Proof
	revision, other := strings.Repeat("c", 32)+".7.8.9.10", strings.Repeat("d", 32)+".7.8.9.11"
	for _, tc := range []struct {
		name, lead, peer         string
		mixed, archived, revived bool
	}{
		{name: "both covered", lead: revision, peer: revision, mixed: true, archived: true, revived: true},
		{name: "unused peer cold after renewal", lead: revision, mixed: true, archived: true},
		{name: "lead cold after renewal", peer: revision, mixed: true, archived: true},
		{name: "both cold", mixed: true, archived: true},
		{name: "independent revisions", lead: revision, peer: other, mixed: true, archived: true},
		{name: "cold peer from old launch", lead: revision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record.Cohort.NativeTeamFallback = tc.mixed
			lead.AuthRevision, lead.DirectCovered = tc.lead, tc.lead != ""
			idle.AuthRevision, idle.DirectCovered = tc.peer, tc.peer != ""
			scope := record.Sample.Target.Session
			if got := record.Valid(record.OperationID, scope.Workspace, scope.Slug); got != tc.archived {
				t.Fatalf("terminal archive validity = %v, want %v", got, tc.archived)
			}
			cut, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{NativeTeamFallback: tc.mixed})
			if (err == nil) != tc.revived || tc.revived && !strings.HasSuffix(cut, ":"+revision) {
				t.Fatalf("whole-room Resume cut = %q, %v, want admissible=%v", cut, err, tc.revived)
			}
		})
	}
	record.Cohort.NativeTeamFallback = true
	lead.AuthRevision, lead.DirectCovered = revision, true
	record.Phase, record.Drained = "bound", nil
	previous := record
	before := *record.Cohort
	before.Members = append([]SnajpagentArchiveMemberSeal(nil), before.Members...)
	before.Members[0].Receipt = nil
	previous.Cohort = &before
	if !record.AdvancesCohort(previous) {
		t.Fatal("the bound idle peer could not record its cold receipt on recovery")
	}
	lead.AuthRevision, lead.DirectCovered = "", false
	before.NativeTeamFallback = false
	if record.AdvancesCohort(previous) {
		t.Fatal("a paired record changed the original launch mode")
	}
	before.NativeTeamFallback = true
	idle.DirectCovered = true
	if record.AdvancesCohort(previous) {
		t.Fatal("a mixed covered peer advanced without a credential revision")
	}

}

func TestArchiveRoomHoldsUnmatchedWriterDirectory(t *testing.T) {
	instance := t.TempDir()
	members := []string{"lead", "designer0"}
	mkdir := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(instance, "members", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, member := range members {
		mkdir(member)
	}
	if err := verifySnajpagentCohortDirectories(instance, members); err != nil {
		t.Fatalf("complete directory set held: %v", err)
	}
	mkdir("implementer0")
	if err := verifySnajpagentCohortDirectories(instance, members); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("orphan directory accepted: %v", err)
	}
}

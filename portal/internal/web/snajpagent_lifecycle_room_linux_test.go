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
	if !seal.validOrigin(true) || seal.validOrigin(false) || !seal.matchesProof(proof) {
		t.Fatal("wrong origin decision for an idle peer")
	}
	cut, err := snajpagentResumeJournalCut(ownerlaunch.StoppedJournalSnapshot{
		JournalSnapshot: ownerlaunch.JournalSnapshot{Sequence: a.Sequence, End: a.End, SHA256: a.SHA256,
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3}},
		Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4},
	}, proof)
	if err != nil || !ownerlaunch.IsPeerResumeCut(cut) {
		t.Fatalf("idle peer cut = %q, %v", cut, err)
	}
	proof.Startup.ContextSHA256 = strings.Repeat("c", 64)
	if seal.matchesProof(proof) {
		t.Fatal("substituted context accepted")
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

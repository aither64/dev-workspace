package sessionlaunch

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestRecoveryWriterIssuerUsesVerifiedBoundaryAndKeepsOriginalSeal(t *testing.T) {
	c, original, peer, request := managedRecoveryRequestFixture(t)
	for _, count := range []int{8, 9} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			old := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
				Owner: peer.owner, Dotdir: "/private/dotdir", Executable: filepath.Join(original.Descriptor.AppStorePath, "bin", "snajpagent"),
				Directory: ownerlaunch.JournalFileID{Inode: 20}, Journal: ownerlaunch.JournalFileID{Inode: 21},
				Sequence: 11, End: 100, SHA256: strings.Repeat("a", 64),
			}, Lock: ownerlaunch.JournalFileID{Inode: 22}}
			worker := peer.worker
			worker.RequestID = request.Spec.Worker.ID
			owner := peer.owner
			owner.InstanceID = strings.Repeat("d", 32)
			source := ManagedRecoveryResumeSource{SourceApp: original.Descriptor.AppStorePath, TargetApp: request.Spec.Descriptor.AppStorePath,
				Cut: ManagedResumeCutProof{Lead: SealedResumeWriter{Journal: old}}}
			cohort := *request.Cohort
			cohort.Members = cohort.Members[:count-1]
			request.Cohort = &cohort
			arm := ManagedResumeRecord{Phase: Ready, Worker: &worker, Owner: &owner, Request: request}
			b := sessionview.DirectWatermark{Sequence: 12, End: 121, SHA256: strings.Repeat("b", 64)}
			rows := make([]RecoveryWriterBoundary, 0, count)
			for i := 1; i < count; i++ {
				ref, ready := worker, owner
				ref.Member = fmt.Sprintf("member%d", i)
				ready.InstanceID = fmt.Sprintf("%032x", i)
				receipt := supervisor.WorkerReceipt{Owner: ready}
				arm.Members = append(arm.Members, ManagedResumeMemberProgress{Worker: ref, Ready: &receipt})
				source.Cut.Members = append(source.Cut.Members, SealedResumeWriter{Journal: old})
				rows = append(rows, RecoveryWriterBoundary{Worker: ref, Owner: ready, Boundary: b})
			}
			rows = append(rows, RecoveryWriterBoundary{Worker: worker, Owner: owner, Boundary: b})
			controller, boundaries, err := c.recoveryIssuerController(func(context.Context, ManagedRecoveryResumeSource, ManagedResumeRecord) ([]RecoveryWriterBoundary, error) {
				return rows, nil
			})
			if err != nil || controller.VerifyRecovery(t.Context(), source, arm) != nil {
				t.Fatal("terminal boundary was refused")
			}
			step := resumeTransfer{Resume: &arm, Source: managedResumeSource{recovery: &source}}
			incoming, err := step.incoming(old)
			if err != nil || incoming.Lock != old.Lock || incoming.Journal != old.Journal || incoming.Directory != old.Directory ||
				incoming.Executable != filepath.Join(source.TargetApp, "bin", "snajpagent") || old.Executable == incoming.Executable {
				t.Fatalf("cross-package seal did not preserve the exact physical files: %+v %v", incoming, err)
			}
			proof := WriterContinuity{Owner: owner, Incoming: &incoming, Intervals: []WriterInterval{
				{Owner: old.Owner, Worker: peer.worker, Outgoing: &old},
				{Owner: owner, Worker: worker, Incoming: &incoming},
			}}
			if err := boundaries.bind(&proof); err != nil {
				t.Fatal(err)
			}
			prior, active := proof.Intervals[0], proof.Intervals[1]
			if !prior.Contains(11, 99) || prior.Contains(12, 99) || active.Contains(12, 99) || !active.Contains(13, 99) ||
				!active.ContainsFrontier(b) || active.ContainsFrontier(sessionview.DirectWatermark{Sequence: 12, End: 121, SHA256: old.SHA256}) {
				t.Fatal("P or B was credited to the wrong writer")
			}
			next := owner
			next.InstanceID = strings.Repeat("e", 32)
			nextWorker := worker
			nextWorker.RequestID = "22222222-2222-4222-8222-ffffffffffff"
			recut := incoming
			recut.Owner, recut.Sequence, recut.End = owner, b.Sequence+2, b.End+2
			proof.Owner, proof.Incoming = next, &recut
			proof.Intervals[1].Outgoing = &recut
			proof.Intervals = append(proof.Intervals, WriterInterval{Owner: next, Worker: nextWorker, Incoming: &recut})
			if err := boundaries.bind(&proof); err != nil {
				t.Fatal(err)
			}
			released, err := proof.ReleasedIntervals()
			if err != nil || len(released) != 2 || released[0].Owner != owner || released[1].Owner != next {
				t.Fatalf("released interval includes the pre-B issuer or lost the current one: %v", err)
			}
			atB, current := released[0], released[1]
			if atB.RecoveryBoundary == nil || *atB.RecoveryBoundary != b || current.RecoveryBoundary != nil ||
				!atB.Contains(recut.Sequence, 99) || current.Contains(recut.Sequence, 99) || !current.Contains(recut.Sequence+1, 99) {
				t.Fatal("recut reassigned the historical B or widened an issuer interval")
			}
			crossed := recut
			crossed.Lock.Inode++
			proof.Intervals[1].Outgoing = &crossed
			if _, err := proof.ReleasedIntervals(); err == nil {
				t.Fatal("broken cut identity admitted")
			}
			proof.Intervals[1].Outgoing = &recut
			if _, _, err := c.recoveryIssuerController(nil); err == nil {
				t.Fatal("missing terminal boundary verifier admitted")
			}
			rows[0], rows[1] = rows[1], rows[0]
			controller, _, _ = c.recoveryIssuerController(func(context.Context, ManagedRecoveryResumeSource, ManagedResumeRecord) ([]RecoveryWriterBoundary, error) {
				return rows, nil
			})
			if controller.VerifyRecovery(t.Context(), source, arm) == nil {
				t.Fatal("crossed Startup boundary granted issuer authority")
			}
		})
	}
}

func TestRecoveryWriterSamePackageLinkedSuccessorShape(t *testing.T) {
	_, original, _, held := managedRecoveryRequestFixture(t)
	next := held
	next.Recovery, next.Cohort = nil, nil
	next.Cold = &ManagedColdResumeLink{OperationID: next.OperationID, SourceSHA256: strings.Repeat("a", 64)}
	next.Spec.Worker.ManagedResume.RecoveryOperation = ""
	next.Spec.Worker.ManagedResume.Predecessor.Host.Descriptor.AppStorePath = held.Spec.Descriptor.AppStorePath
	if err := next.validateShape(original); err != nil {
		t.Fatalf("linked same-package successor shape was refused: %v", err)
	}
	next.Spec.Descriptor.AppStorePath = original.Descriptor.AppStorePath
	if next.validateShape(original) == nil {
		t.Fatal("ordinary Cold shape jumped package roots")
	}
}

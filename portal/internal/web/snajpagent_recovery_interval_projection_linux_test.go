package web

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentReleasedIntervalKeepsOriginalBoundary(t *testing.T) {
	for _, address := range []string{"lead", "implementer0"} {
		t.Run(address, func(t *testing.T) {
			app := "/nix/store/" + strings.Repeat("a", 32) + "-app"
			original := ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32)}
			first, current := original, original
			first.InstanceID, current.InstanceID = strings.Repeat("3", 32), strings.Repeat("4", 32)
			p := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
				Owner: original, Executable: filepath.Join(app, "bin", "snajpagent"), Dotdir: "/fixture/dotdir",
				Directory: ownerlaunch.JournalFileID{Inode: 1}, Journal: ownerlaunch.JournalFileID{Inode: 2},
				Sequence: 4, End: 10, SHA256: strings.Repeat("a", 64),
			}, Lock: ownerlaunch.JournalFileID{Inode: 3}}
			b := sessionview.DirectWatermark{Sequence: 5, End: 20, SHA256: strings.Repeat("b", 64)}
			w := p
			w.Owner, w.Sequence, w.End, w.SHA256 = first, 9, 40, strings.Repeat("c", 64)
			selected := sessionlaunch.ReleasedRecovery{
				Source: sessionlaunch.ManagedRecoveryResumeSource{TargetApp: app, Operation: strings.Repeat("5", 32)},
				Arm: sessionlaunch.ManagedResumeRecord{Request: sessionlaunch.ManagedResumeSpec{
					Recovery: &sessionlaunch.ManagedRecoveryResumeLink{},
				}},
				Writers: sessionlaunch.WriterContinuity{Owner: first, Incoming: &p, Intervals: []sessionlaunch.WriterInterval{
					{Owner: original},
					{Owner: first, Incoming: &p, RecoveryBoundary: &b, Worker: supervisor.WorkerRequestRef{Member: address}},
				}},
			}
			if address == "lead" {
				selected.Writers.FirstInput = sessionview.Receipt{Sequence: 2, RequestID: strings.Repeat("6", 32)}
			} else {
				selected.Writers.Startup = &sessionview.StartupAnchor{
					Sequence: 1, End: 8, SHA256: strings.Repeat("7", 64), ContextSHA256: strings.Repeat("8", 64),
				}
			}
			ref := agentbackend.ConversationRef{Member: address, NativeID: original.SessionID}
			config := strings.Repeat("d", 64)
			admission, err := projectSnajpagentReleasedInterval(ref, selected, config)
			if err != nil || len(admission.Chain.Seals) != 0 || admission.Chain.BoundaryOwner != first ||
				admission.Boundary != history.Watermark(b) || admission.Predecessor != original.InstanceID ||
				admission.Cut.Sequence != p.Sequence || admission.Chain.Lock != p.Lock {
				t.Fatalf("first writer did not keep its original boundary: %v", err)
			}
			selected.Writers.Intervals[1].Outgoing = &w
			selected.Writers.Owner, selected.Writers.Incoming = current, &w
			selected.Writers.Intervals = append(selected.Writers.Intervals, sessionlaunch.WriterInterval{
				Owner: current, Incoming: &w, Worker: supervisor.WorkerRequestRef{Member: address},
			})
			after, err := projectSnajpagentReleasedInterval(ref, selected, config)
			if err != nil || after.Owner != current || after.Chain.BoundaryOwner != first ||
				len(after.Chain.Seals) != 1 || after.Chain.Seals[0] != w || after.Boundary != admission.Boundary ||
				after.Cut != admission.Cut || after.InitialSeq != admission.InitialSeq || after.InitialID != admission.InitialID ||
				after.Startup != admission.Startup {
				t.Fatalf("recut did not preserve the B issuer, role and original anchor: %v", err)
			}
			bad := w
			bad.Journal.Inode++
			selected.Writers.Incoming, selected.Writers.Intervals[2].Incoming = &bad, &bad
			if _, err := projectSnajpagentReleasedInterval(ref, selected, config); err == nil {
				t.Fatal("recut crossed physical journal identity")
			}
		})
	}
}

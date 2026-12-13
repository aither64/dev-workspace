//go:build linux

package web

import (
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentManagedResumeCutBindsPreparedCoverage(t *testing.T) {
	initial := strings.Repeat("1", 32)
	watermark := sessionview.DirectWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)}
	request := sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{
		SessionID: strings.Repeat("2", 32), InstanceID: strings.Repeat("3", 32),
	}, RequestID: strings.Repeat("4", 32), Generation: 7, Watermark: watermark}
	record := SnajpagentArchiveRecord{Sample: SnajpagentArchiveSample{
		InitialRequestID: initial, InitialSequence: 1,
		Journal: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
			Journal:   ownerlaunch.JournalFileID{Device: 5, Inode: 6},
		}, Lock: ownerlaunch.JournalFileID{Device: 3, Inode: 4}},
	}, Request: request}
	proof := sessionview.PrepareShutdownProof{Watermark: watermark, DirectCovered: true,
		InitialSequence: 1, InitialRequestID: initial}
	record.Receipt = &sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared,
		Scoped: true, Proof: proof}
	want := "1:2:3:4:5:6:42:8192:" + strings.Repeat("a", 64) + ":1:" + initial
	cut, err := snajpagentManagedResumeCut(record, false)
	if err != nil || cut != want || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("gateway resume cut = %q, %v", cut, err)
	}

	record.Receipt.Proof.AuthRevision = strings.Repeat("b", 32) + ".7.8.9.10"
	cut, err = snajpagentManagedResumeCut(record, true)
	if err != nil || cut != want+":"+record.Receipt.Proof.AuthRevision || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("mixed resume cut = %q, %v", cut, err)
	}

	for _, change := range []func(*sessionview.PrepareShutdownProof){
		func(p *sessionview.PrepareShutdownProof) { p.DirectCovered = false },
		func(p *sessionview.PrepareShutdownProof) { p.InitialSequence++ },
		func(p *sessionview.PrepareShutdownProof) { p.InitialRequestID = strings.Repeat("9", 32) },
		func(p *sessionview.PrepareShutdownProof) { p.AuthRevision = "" },
	} {
		changed := record
		receipt := *record.Receipt
		changed.Receipt = &receipt
		change(&changed.Receipt.Proof)
		if _, err := snajpagentManagedResumeCut(changed, true); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("invalid prepared proof accepted: %+v, %v", changed.Receipt.Proof, err)
		}
	}
}

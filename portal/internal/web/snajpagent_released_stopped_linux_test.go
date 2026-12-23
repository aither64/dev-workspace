package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestReleasedColdPartialRetryRepinsOnlyUnissuedSeat(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := t.Context()
	alias := filepath.Join(filepath.Dir(f.journal), "lock.recovery")
	if err := os.Link(filepath.Join(filepath.Dir(f.journal), "lock"), alias); err != nil {
		t.Fatal(err)
	}
	stopped := sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped}
	stopped.Worker.Worker.Member = "implementer1"
	issued := stopped
	issued.Worker.Worker.Member = "implementer0"
	issued.Journal.Dotdir += ".issued"
	lead := stopped
	lead.Worker.Worker.Member = "lead"
	lead.Journal.Dotdir += ".issued"
	source := snajpagentColdSource{Released: &sessionlaunch.ManagedRecoveryResumeLink{
		OperationID: planDigest("recovery"), SourceSHA256: planDigest("source"), StoppedSHA256: planDigest("stopped"),
	}, Source: sessionlaunch.ManagedColdResumeSource{Cut: sessionlaunch.ManagedResumeCutProof{
		Lead: lead, Members: []sessionlaunch.SealedResumeWriter{issued, stopped},
	}}}
	pins := map[string]*ownerlaunch.StoppedJournalPin{}
	check := func(ctx context.Context) error { return ctx.Err() }
	reads := 0
	reprove := func(ctx context.Context, seal sessionlaunch.SealedResumeWriter, pin *ownerlaunch.StoppedJournalPin) error {
		reads++
		if seal != stopped {
			t.Fatal("retried a recorded issue")
		}
		snapshot, err := pin.RecoverySnapshot(ctx)
		if err != nil || snapshot != stopped.Journal {
			t.Fatalf("reopened another stopped cut: %v", err)
		}
		return nil
	}
	if err := reopenSnajpagentColdPins(ctx, source, sessionlaunch.LeadProved, 1, pins, check, nil); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("released retry did not require a separate stopped proof: %v", err)
	}
	if err := reopenSnajpagentColdPins(ctx, source, sessionlaunch.LeadProved, 1, pins, check, reprove); err != nil ||
		reads != 1 || len(pins) != 1 || pins["implementer1"] == nil {
		t.Fatalf("partial retry changed issue set: reads=%d pins=%d err=%v", reads, len(pins), err)
	}
	pin := pins["implementer1"]
	defer pin.Close()
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := releaseSnajpagentColdPin(ctx, pin); err == nil {
		t.Fatal("late recovery alias loss still released the seat for issue")
	}
}

func TestReleasedColdHoldsOutstandingDurableIntake(t *testing.T) {
	f := newArchiveFixtureWithPeer(t, newSnajpagentCompositionPeer(), 2)
	ctx, scope := t.Context(), f.audience.receipt
	check := func(ctx context.Context) error { return ctx.Err() }
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	ref := f.audience.handle.Conversation
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: "lead", Conversation: ref.Incarnation,
		ID: "00000000-0000-4000-8000-000000000001"}
	dest := inputdelivery.ManagedIntakeDestination{
		Handle: f.audience.handle, ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
		BindingRevision: f.lead.Binding.Revision, DeletionEpoch: f.admitted.DeletionHistorySHA256, OwnerInstance: f.lead.Owner.InstanceID,
		SettingsSHA256: planDigest("fixture settings"), PolicySHA256: planDigest("fixture policy"),
	}
	request := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeSend, Message: "fixture Send",
		SelectionSHA256: planDigest("fixture selection")}
	if _, err := store.AdmitIntake(ctx, key, dest, request, check); err != nil {
		t.Fatal(err)
	}
	checks := 0
	never := func(context.Context) error {
		checks++
		return sessionlaunch.ErrConflict
	}
	b := archiveShutdownWatermark(f.stopped)
	writers := sessionlaunch.WriterContinuity{Owner: f.lead.Owner, Intervals: []sessionlaunch.WriterInterval{
		{Owner: f.lead.Owner, RecoveryBoundary: &b, Outgoing: &f.stopped},
	}}
	a := &snajpagentColdAdmission{scope: scope, proof: f.admitted, original: f.lead}
	files := &snajpagentArchiveFiles{epoch: f.admitted.DeletionHistorySHA256, storeVersion: 2}
	if _, err := f.server.proveSnajpagentColdDeliveries(ctx, a, store, f.lead, ref, f.stopped, writers, files, never); !errors.Is(err, sessionlaunch.ErrHeld) || checks != 0 {
		t.Fatalf("outstanding intake passed the fresh Cold delivery gate: checks=%d err=%v", checks, err)
	}
	if err := f.server.reopenSnajpagentColdFiles(ctx, a, f.lead, sessionlaunch.ManagedResumeCutProof{
		Lead: sessionlaunch.SealedResumeWriter{Journal: f.stopped},
	}, writers, ownerlaunch.Owner{}, files, check); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("partial Cold admitted an outstanding intake: %v", err)
	}
	if still, err := store.HasIntakeWork(ctx, ref.Session); err != nil || !still {
		t.Fatalf("Cold changed the outstanding delivery: %v", err)
	}
}

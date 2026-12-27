package web

import (
	"context"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// Only the lifecycle reader can establish adoption. A resume marker alone
// never enables public display on an archive, fork or recovery.
func (lead *snajpagentHistoryLead) bindUpdateDisplay(writers sessionlaunch.WriterContinuity) {
	if _, ok := lead.custody.AdoptedUpdate(); ok && writers.Incoming != nil && writers.Owner == lead.custody.Owner &&
		lead.fork == nil && !lead.recovered && lead.receipt.Request.Team != nil &&
		snajpagentFixedGatewayFallback(lead.custody.Spec.Worker, lead.receipt) {
		lead.publicWriters = &writers
	}
}

func (p snajpagentPinnedHistory) resumeWitness(worker supervisor.WorkerRequest, writers *sessionlaunch.WriterContinuity) (ownerlaunch.ManagedStartupWitness, error) {
	resume := worker.ManagedResume
	if writers == nil || writers.Incoming == nil || worker.Action != supervisor.WorkerResume ||
		resume.RecoveryOperation != "" || resume.Owner != writers.Incoming.Owner || !writers.Through(p.snapshot) ||
		ownerlaunch.ResumeCutWatermark(resume.Cut) != archiveShutdownWatermark(*writers.Incoming) {
		return ownerlaunch.ManagedStartupWitness{}, sessionlaunch.ErrHeld
	}
	if resume.UpdateOperationID != "" {
		target := snajpagentUpdateSeat{owner: writers.Owner, worker: worker, seal: sessionlaunch.SealedResumeWriter{Journal: *writers.Incoming}}.target()
		if !p.state.UpdateResume.Matches(target) || p.state.UpdateResume.Status != sessionview.UpdateResumeReleased {
			return ownerlaunch.ManagedStartupWitness{}, sessionlaunch.ErrHeld
		}
	} else if p.state.UpdateResume != (sessionview.UpdateResumeState{}) {
		return ownerlaunch.ManagedStartupWitness{}, sessionlaunch.ErrHeld
	}
	if p.active {
		return p.activePin.ReadManagedResumeWitness(resume.Cut)
	}
	return p.idlePin.ReadManagedResumeWitness(resume.Cut)
}

// Prove the handoff on the current named files. The display reader still
// verifies the complete native page and masks using the original origin.
func (s *Server) verifyUpdateDisplay(ctx context.Context, custody sessionlaunch.LeadCustody,
	pinned snajpagentPinnedHistory, writers *sessionlaunch.WriterContinuity, startup ownerlaunch.ManagedStartupWitness,
) error {
	update, ok := custody.AdoptedUpdate()
	if !ok || writers == nil || writers.Incoming == nil || !writers.Through(pinned.snapshot) ||
		startup.Startup != archiveShutdownWatermark(*writers.Incoming) {
		return sessionlaunch.ErrHeld
	}
	current := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: pinned.snapshot, Lock: startup.SourceFiles()[1]}
	check := func(ctx context.Context, executable string) error {
		if executable != filepath.Join(update.TargetApp, "bin", "snajpagent") {
			return sessionlaunch.ErrHeld
		}
		return s.requireSnajpagentWriter(ctx, update.TargetApp)
	}
	return stop.VerifyUpdateJournalPrefix(ctx, *writers.Incoming, current, custody.Supervisor.ControlGroup, check,
		func(ctx context.Context) (string, error) {
			return s.openSnajpagentUpdateRoomVerifier(ctx, update.SourceApp, update.TargetApp)
		})
}

// Keep display receipts with the actual issuer. Never look up an unfinished
// predecessor request on the successor's control socket.
func (lead *snajpagentHistoryLead) publicInputOwner(row inputdelivery.ManagedAttempt) (ownerlaunch.Owner, bool) {
	writers := lead.publicWriters
	if writers == nil {
		return lead.custody.Owner, true
	}
	if row.Claim == nil || row.Retired || writers.Owner != lead.custody.Owner {
		return ownerlaunch.Owner{}, false
	}
	interval, ok := writers.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
	bound := sessionview.DirectWatermark(row.Intent.Frontier)
	if !ok || !interval.ContainsFrontier(bound) {
		return ownerlaunch.Owner{}, false
	}
	if interval.Owner != writers.Owner {
		if interval.Outgoing == nil || row.InputProof.State != inputdelivery.ManagedProofAccepted &&
			row.InputProof.State != inputdelivery.ManagedProofRefused ||
			row.InputProof.State == inputdelivery.ManagedProofAccepted &&
				(row.InputProof.Sequence <= bound.Sequence || !interval.Contains(row.InputProof.Sequence, 0)) {
			return ownerlaunch.Owner{}, false
		}
	}
	return interval.Owner, true
}

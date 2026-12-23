package sessionlaunch

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// RecoveryWriterBoundary names one exact released writer and its native B.
// The producer contributes this only from the verified terminal handback.
type RecoveryWriterBoundary struct {
	Worker   supervisor.WorkerRequestRef
	Owner    ownerlaunch.Owner
	Boundary sessionview.DirectWatermark
}

type ReadRecoveryWriterBoundaries func(context.Context, ManagedRecoveryResumeSource, ManagedResumeRecord) ([]RecoveryWriterBoundary, error)

// ReleasedRecovery identifies the verified first handback and the lead's
// current writer intervals. Its starting owners remain historical after recut.
type ReleasedRecovery struct {
	Source     ManagedRecoveryResumeSource
	Arm        ManagedResumeRecord
	Writers    WriterContinuity
	Boundaries []RecoveryWriterBoundary
}

// ReadReleasedRecovery selects the single completed recovery arm on the
// exact current chain. Later Cold or Revive records can be the chain tip.
// The caller retains ordinary scope and custody through use.
func (c *Controller) ReadReleasedRecovery(ctx context.Context, current LeadCustody, archive *ManagedResumeArchive,
	read ReadRecoveryWriterBoundaries,
) (ReleasedRecovery, error) {
	var zero, selected ReleasedRecovery
	if read == nil {
		return zero, ErrHeld
	}
	writers, err := c.ReadRecoveryWriterIssuers(ctx, current, archive,
		func(ctx context.Context, source ManagedRecoveryResumeSource, arm ManagedResumeRecord) ([]RecoveryWriterBoundary, error) {
			if selected.Arm.Request.Recovery != nil || arm.Request.Recovery == nil {
				return nil, ErrHeld
			}
			boundaries, err := read(ctx, source, arm)
			if err != nil {
				return nil, err
			}
			selected = ReleasedRecovery{Source: source, Arm: arm, Boundaries: slices.Clone(boundaries)}
			return boundaries, nil
		})
	if err != nil {
		return zero, err
	}
	if selected.Arm.Request.Recovery == nil || selected.Source.TargetApp != current.Spec.Descriptor.AppStorePath ||
		writers.Owner != current.Owner || !slices.ContainsFunc(writers.Intervals, func(interval WriterInterval) bool {
		return interval.RecoveryBoundary != nil
	}) {
		return zero, ErrHeld
	}
	selected.Writers = writers
	return selected, ctx.Err()
}

// ReadRecoveryWriterIssuers resolves the lifecycle command's lead issuer.
// It requires the caller's ordinary current authority and the terminal B
// verifier. Its intervals establish custody, with no history coverage.
func (c *Controller) ReadRecoveryWriterIssuers(ctx context.Context, current LeadCustody, archive *ManagedResumeArchive,
	read ReadRecoveryWriterBoundaries,
) (WriterContinuity, error) {
	controller, boundaries, err := c.recoveryIssuerController(read)
	if err != nil {
		return WriterContinuity{}, err
	}
	return controller.readWriterContinuity(ctx, current, archive, boundaries)
}

// ReadRecoveryMemberWriterIssuers adds the exact originally accepted Startup
// and latest admitted Ready to the lifecycle command's writer proof.
func (c *Controller) ReadRecoveryMemberWriterIssuers(ctx context.Context, lead LeadCustody, archive *ManagedResumeArchive,
	read ReadRecoveryWriterBoundaries, firstRef supervisor.WorkerRequestRef, first, current supervisor.WorkerReceipt,
	currentRef supervisor.WorkerRequestRef, input sessionview.Receipt, readyRevision uint64,
	digest func(supervisor.WorkerRequestRef, supervisor.WorkerReceipt) string, startup *sessionview.StartupAnchor,
	forkRoles ...ownerlaunch.ForkRoleRef,
) (WriterContinuity, error) {
	controller, boundaries, err := c.recoveryIssuerController(read)
	if err != nil {
		return WriterContinuity{}, err
	}
	return controller.readMemberWriterContinuity(ctx, lead, archive, boundaries, firstRef, first, current, currentRef,
		input, readyRevision, digest, startup, forkRoles...)
}

type recoveryWriterBoundaries map[supervisor.WorkerRequestRef]RecoveryWriterBoundary

func (c *Controller) recoveryIssuerController(read ReadRecoveryWriterBoundaries) (Controller, *recoveryWriterBoundaries, error) {
	if read == nil {
		return Controller{}, nil, ErrHeld
	}
	got := make(recoveryWriterBoundaries)
	bound := *c
	bound.VerifyRecovery = func(ctx context.Context, source ManagedRecoveryResumeSource, arm ManagedResumeRecord) error {
		rows, err := read(ctx, source, arm)
		if err != nil || !arm.Complete() || len(rows) != len(source.Cut.Members)+1 ||
			arm.Owner == nil || arm.Worker == nil || len(arm.Members) != len(source.Cut.Members) {
			return ErrHeld
		}
		for i, row := range rows {
			// The terminal writer's native release order is Startup then lead.
			writer, worker, owner := source.Cut.Lead, *arm.Worker, *arm.Owner
			if i < len(arm.Members) {
				member := arm.Members[i]
				if member.Ready == nil {
					return ErrHeld
				}
				writer, worker, owner = source.Cut.Members[i], member.Worker, member.Ready.Owner
			}
			b := row.Boundary
			if _, duplicate := got[row.Worker]; duplicate || row.Worker != worker || row.Owner != owner ||
				b.Sequence != writer.Journal.Sequence+1 || b.End <= writer.Journal.End || !hex64.MatchString(b.SHA256) {
				return ErrHeld
			}
			got[row.Worker] = row
		}
		return ctx.Err()
	}
	return bound, &got, nil
}

func (b recoveryWriterBoundaries) bind(proof *WriterContinuity) error {
	for i := range proof.Intervals {
		interval := &proof.Intervals[i]
		row, ok := b[interval.Worker]
		if !ok {
			continue
		}
		if interval.Owner != row.Owner || interval.Incoming == nil ||
			interval.Outgoing != nil && !advancesJournal(recoveryJournalCoordinate(row.Boundary), interval.Outgoing.JournalSnapshot) {
			return ErrHeld
		}
		boundary := row.Boundary
		interval.RecoveryBoundary = &boundary
	}
	return nil
}

func recoveryJournalCoordinate(value sessionview.DirectWatermark) ownerlaunch.JournalSnapshot {
	return ownerlaunch.JournalSnapshot{Sequence: value.Sequence, End: value.End, SHA256: value.SHA256}
}

// Keep the original outgoing seal with the original executable. The
// successor compares the same physical files and P against its own native.
func (step resumeTransfer) incoming(cut ownerlaunch.StoppedJournalSnapshot) (ownerlaunch.StoppedJournalSnapshot, error) {
	if recovery := step.Source.recovery; recovery != nil {
		if cut.Executable != filepath.Join(recovery.SourceApp, "bin", "snajpagent") ||
			step.Resume.Request.Spec.Descriptor.AppStorePath != recovery.TargetApp {
			return ownerlaunch.StoppedJournalSnapshot{}, ErrConflict
		}
		cut.Executable = filepath.Join(recovery.TargetApp, "bin", "snajpagent")
	}
	return cut, nil
}

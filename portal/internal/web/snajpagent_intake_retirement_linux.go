package web

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

// settleRetiredSnajpagentIntake handles only a proved nonissue. A live
// custody failure cannot establish retirement or authorize another writer.
func (s *Server) settleRetiredSnajpagentIntake(ctx context.Context, row inputdelivery.ManagedIntake) (settled bool, result error) {
	ref := row.Destination.Handle.Conversation
	scope := s.snajpagentHistoryScope(row.Key.Session.Slug)
	if !scope.valid() || s.config.TransitionLock == "" || !row.Head || row.State != inputdelivery.ManagedIntakeQueued ||
		row.Request == nil || row.Request.Mode != inputdelivery.ManagedIntakeSend || len(row.Request.AttachmentIDs) != 0 ||
		row.Key.Member != "lead" || ref.Session != row.Key.Session || ref.Backend != snajpagentNewBackend ||
		ref.Member != "lead" || ref.Incarnation != row.Key.Conversation || ref.Session.Workspace != scope.Workspace ||
		row.Destination.Handle.Generation != row.Destination.OwnerInstance {
		return false, nil
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return false, err
	}
	defer unlock()
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return false, err
	}
	release := func() { _ = runtime.Close() }
	defer func() { release() }()
	lock, err := runtime.DuplicateForChild()
	if err != nil {
		return false, err
	}
	defer lock.Close()
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(lock, filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")) ||
			s.checkSnajpagentHistoryAuthority(ctx, transition, false) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if check(ctx) != nil {
		return false, sessionlaunch.ErrHeld
	}
	if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
		session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
		return false, sessionlaunch.ErrHeld
	}
	dest := row.Destination
	deleted, err := session.CompletedSnajpagentRemoval(scope.UserStateRoot, session.SnajpagentRemovalTarget{
		Session: ref.Session, LeadIncarnation: ref.Incarnation, ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256,
		DeletionEpoch: dest.DeletionEpoch, NativeSession: ref.NativeID, OwnerInstance: dest.OwnerInstance,
	})
	if err != nil {
		return false, err
	}
	if !deleted {
		tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
		if err != nil {
			return false, err
		}
		if tracking.Archived {
			release = func() {}
			archived, err := s.openSnajpagentArchivedHistoryLocked(ctx, scope, transition, runtime, check)
			if err != nil {
				return false, err
			}
			release = archived.release
			if archived.audience.handle != dest.Handle || archived.audience.deletionEpoch != dest.DeletionEpoch ||
				archived.record.Sample.ReceiptID != dest.ReceiptID || archived.audience.receiptSHA256 != dest.ReceiptSHA256 ||
				archived.recheck(ctx) != nil {
				return false, sessionlaunch.ErrHeld
			}
		} else {
			release = func() {}
			lead, err := s.openProtectedHistoryLeadLocked(ctx, scope, runtime, check)
			if err != nil {
				return false, err
			}
			release = lead.release
			if err := proveSnajpagentIntakeRevive(ctx, scope, lead, dest); err != nil {
				return false, err
			}
		}
	}

	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return false, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	if row.Attempt != 0 {
		prior, err := store.LoadIntakeAttempt(ctx, row)
		if err != nil || prior.InputProof.State != inputdelivery.ManagedProofRefused {
			return false, errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	return store.RefuseIntake(ctx, row, func(ctx context.Context) error { return ctx.Err() })
}

func proveSnajpagentIntakeRevive(ctx context.Context, scope SnajpagentReceiptScope, current *snajpagentHistoryLead,
	dest inputdelivery.ManagedIntakeDestination,
) error {
	ref := dest.Handle.Conversation
	if current.audience.handle.Conversation != ref || current.audience.handle.Generation == dest.OwnerInstance ||
		current.audience.deletionEpoch != dest.DeletionEpoch || current.receipt.ReceiptID != dest.ReceiptID ||
		current.audience.receiptSHA256 != dest.ReceiptSHA256 {
		return sessionlaunch.ErrHeld
	}
	controller := snajpagentContinuityController(scope)
	resume, err := controller.CompletedResume(ctx, current.custody)
	if err != nil || resume == nil || resume.Request.Archive == nil {
		return sessionlaunch.ErrHeld
	}
	record, _, err := readSnajpagentArchivedRecord(scope, resume.Request.Archive.ArchiveOperation)
	if err != nil {
		return err
	}
	digest, err := snajpagentArchiveDigest(record)
	if err != nil || digest != resume.Request.Archive.ArchiveSHA256 {
		return sessionlaunch.ErrHeld
	}
	cut := record.LeadCut()
	expected := agentbackend.ExecutionHandle{Conversation: archiveCommunicationRef(cut), Generation: cut.Owner.InstanceID}
	continuity, err := loadSnajpagentLeadWriterContinuity(ctx, scope, current.custody, nil)
	if err != nil {
		return err
	}
	prior, found := continuity.ClaimedBy(ref.NativeID, dest.OwnerInstance)
	if !found || prior.Outgoing == nil || *prior.Outgoing != cut.Journal || expected != dest.Handle ||
		cut.ReceiptID != dest.ReceiptID || cut.ReceiptSHA256 != dest.ReceiptSHA256 {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

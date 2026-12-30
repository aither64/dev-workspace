package web

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// settleRetiredSnajpagentIntake handles only a proved nonissue. A live
// custody failure cannot establish retirement or authorize another writer.
func (s *Server) settleRetiredSnajpagentIntake(ctx context.Context, row inputdelivery.ManagedIntake) (settled bool, result error) {
	ref := row.Destination.Handle.Conversation
	scope := s.snajpagentHistoryScope(row.Key.Session.Slug)
	if !scope.valid() || s.config.TransitionLock == "" || !row.Head || row.State != inputdelivery.ManagedIntakeQueued ||
		row.Request == nil || len(row.Request.AttachmentIDs) != 0 && row.Request.Mode != inputdelivery.ManagedIntakeSteer ||
		row.Request.Mode != inputdelivery.ManagedIntakeSend && !snajpagentDurableComposerHead(row) ||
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
	deleted, err := session.FindCompletedSnajpagentLeadRemoval(scope.UserStateRoot, session.SnajpagentRemovalTarget{
		Session: ref.Session, LeadIncarnation: ref.Incarnation, ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256,
		DeletionEpoch: dest.DeletionEpoch, NativeSession: ref.NativeID, OwnerInstance: dest.OwnerInstance,
	})
	if err != nil {
		return false, err
	}
	if deleted == nil {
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
	} else if deleted.FinalOwner != dest.OwnerInstance {
		installed := s.config.SnajpagentNew
		if err := proveSnajpagentRemovedLeadOutgoing(ctx, scope, dest, *deleted, installed != nil && installed.ManagedSessionV1); err != nil {
			return false, err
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
		if snajpagentDurableComposerHead(row) {
			if !snajpagentIssuedNonissue(prior) {
				return false, sessionlaunch.ErrHeld
			}
			if _, err := snajpagentSavedComposerIntake(ctx, store, row, prior); err != nil {
				return false, err
			}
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

// Resolve only the moved sources of the verified removal. A live session now
// using the same slug cannot supply any part of the old writer proof.
func proveSnajpagentRemovedLeadOutgoing(ctx context.Context, scope SnajpagentReceiptScope,
	dest inputdelivery.ManagedIntakeDestination, removed session.SnajpagentLeadRemoval, managedSession bool,
) error {
	ref := dest.Handle.Conversation
	operation := removed.OperationID
	if removed.ArchivedFrom != "" {
		operation = removed.ArchivedFrom
	}
	var record SnajpagentArchiveRecord
	if ctx.Err() != nil || json.Unmarshal(removed.Record, &record) != nil || record.Phase != "drained" ||
		!record.Valid(operation, scope.Workspace, scope.Slug) || record.CompletedResume == nil ||
		record.Sample.Target.Session != ref.Session || record.Sample.ReceiptID != dest.ReceiptID ||
		record.Sample.ReceiptSHA256 != dest.ReceiptSHA256 {
		return sessionlaunch.ErrHeld
	}
	cut := record.LeadCut()
	if cut.LeadIncarnation != ref.Incarnation || cut.Owner.SessionID != ref.NativeID || cut.Owner.InstanceID != removed.FinalOwner {
		return sessionlaunch.ErrHeld
	}
	root := userstate.WorkspaceDirectory(scope.UserStateRoot, "removed", scope.Workspace)
	if filepath.Dir(removed.Directory) != root {
		return sessionlaunch.ErrHeld
	}
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "removed", filepath.Base(root), filepath.Base(removed.Directory), "snajpagent-selectors")
	if err != nil {
		return err
	}
	defer directory.Close()
	read := func(name string, limit int64) ([]byte, error) {
		file, err := openRetainedSnajpagentFile(directory, name+".json")
		if err != nil {
			return nil, err
		}
		raw, err := readSnajpagentPrivateRecord(file, limit)
		return raw, errors.Join(err, file.Close(), ctx.Err())
	}
	var roster *teamruntime.SnajpagentRoster
	if record.Cohort != nil {
		raw, err := read("roster", 256<<10)
		decoded, decodeErr := teamruntime.DecodeRosterRecord(raw)
		digest := record.Cohort.RosterSHA256
		if record.Cohort.Final != nil {
			digest = record.Cohort.Final.RosterSHA256
		}
		if err != nil || decodeErr != nil || decoded.Snajpagent == nil ||
			planDigest(strings.TrimSuffix(string(raw), "\n")) != digest || decoded.Snajpagent.Scope() != ref.Session ||
			!record.Cohort.matchesTerminalRoster(*decoded.Snajpagent) {
			return sessionlaunch.ErrHeld
		}
		roster = decoded.Snajpagent
	}
	controller, original, receipt, err := readRetiredArchiveIssuerSource(ctx, snajpagentContinuityReadController(scope), scope,
		record, roster, directory.Name(), removed.Selectors, managedSession, read)
	if err != nil {
		return err
	}
	if receipt.Request.Team != nil && (roster == nil || !matchesSnajpagentFullLifecycleRoster(receipt, *roster)) {
		return sessionlaunch.ErrHeld
	}
	lead, err := resolveRetiredArchiveLead(ctx, &controller, original, record, receipt)
	if err != nil {
		return err
	}
	archive := record.resumeArchive()
	writers, err := controller.ReadWriterContinuity(ctx, lead, &archive)
	if err != nil || writers.Owner != cut.Owner {
		return sessionlaunch.ErrHeld
	}
	prior, found := writers.ClaimedBy(ref.NativeID, dest.OwnerInstance)
	if !found || prior.Outgoing == nil || prior.Outgoing.Owner != prior.Owner ||
		dest.BindingRevision != 3 || !snajpagentLeadBindingPrefix(prior.Binding, original.Binding, ref) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

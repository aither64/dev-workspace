package web

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func (s *Server) settleRetiredSnajpagentMemberIntake(ctx context.Context, row inputdelivery.ManagedIntake) (bool, error) {
	if row.State != inputdelivery.ManagedIntakeQueued || !snajpagentDurablePlainMemberHead(row) {
		return false, nil
	}
	dest := row.Destination
	ref := dest.Handle.Conversation
	scope := s.snajpagentHistoryScope(ref.Session.Slug)
	config := s.snajpagentDurableMemberTeamConfig(scope.Slug)
	if !scope.valid() || s.config.TransitionLock == "" || config.Check == nil {
		return false, sessionlaunch.ErrHeld
	}
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	transition, release, err := s.acquireTransitionContext(wait, unix.LOCK_SH)
	if err != nil {
		return false, err
	}
	defer release()
	runtime, err := session.LockExistingRuntimeSharedContext(wait, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return false, err
	}
	closeRuntime := true
	defer func() {
		if closeRuntime {
			_ = runtime.Close()
		}
	}()
	lock, err := runtime.DuplicateForChild()
	if err != nil {
		return false, err
	}
	defer lock.Close()
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(lock, filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")) ||
			config.Check(ctx, transition, false) != nil {
			return sessionlaunch.ErrHeld
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if err := check(ctx); err != nil {
		return false, err
	}
	// Team exclusion precedes the exact original seat lock. In the archived
	// case the continuity reader first takes and releases its own shared seat.
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return false, err
	}
	unlockTeam, err := teams.LockOperationShared(wait, scope.Slug)
	if err != nil {
		return false, err
	}
	defer unlockTeam()
	removed, err := session.FindCompletedSnajpagentMemberRemoval(scope.UserStateRoot, ref, dest.OwnerInstance,
		dest.ReceiptID, dest.ReceiptSHA256, dest.DeletionEpoch, dest.BindingRevision)
	if err != nil {
		return false, err
	}
	if removed == nil {
		tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
		if err != nil {
			return false, err
		}
		if tracking.Archived {
			closeRuntime = false // The archived opener takes ownership.
			archived, err := s.openSnajpagentArchivedHistoryLocked(ctx, scope, transition, runtime, check)
			if err != nil {
				return false, err
			}
			defer archived.release()
			if archived.memberContinuity == nil || archived.audience.handle.Conversation.Session != ref.Session ||
				archived.record.Sample.ReceiptID != dest.ReceiptID || archived.audience.receiptSHA256 != dest.ReceiptSHA256 ||
				archived.audience.deletionEpoch != dest.DeletionEpoch {
				return false, sessionlaunch.ErrHeld
			}
			writers, err := archived.memberContinuity(ctx, ref.Member)
			if err != nil || !snajpagentIntakeMemberOutgoing(dest, writers) {
				return false, errors.Join(err, sessionlaunch.ErrHeld)
			}
			check = archived.recheck
		} else {
			team, err := OpenSnajpagentTeamScopeBorrowed(ctx, config, transition, runtime)
			if err != nil {
				return false, err
			}
			defer team.Close(ctx)
			if err := proveSnajpagentIntakeMemberRetired(ctx, team, dest); err != nil {
				return false, err
			}
			check = team.Check
		}
	}
	waitSeat, cancelSeat := context.WithTimeout(ctx, 50*time.Millisecond)
	unlockSeat, err := s.lockSnajpagentDeliveryConversation(waitSeat, ref, true)
	cancelSeat()
	if err != nil {
		return false, err
	}
	defer unlockSeat()
	if err := check(ctx); err != nil {
		return false, err
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return false, err
	}
	defer store.Close(context.WithoutCancel(ctx))
	if removed != nil && removed.FinalOwner != dest.OwnerInstance {
		if err := proveSnajpagentRemovedMemberOutgoing(ctx, scope, store, dest, *removed, s.config.SnajpagentNew.ManagedSessionV1); err != nil {
			return false, err
		}
	}
	if row.Attempt == 0 {
		if row.Native != nil {
			return false, sessionlaunch.ErrHeld
		}
	} else {
		prior, err := store.LoadIntakeAttempt(ctx, row)
		if err != nil || prior.InputProof.State != inputdelivery.ManagedProofRefused {
			return false, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if _, err := snajpagentDurableSavedMember(ctx, store, row, prior); err != nil {
			return false, err
		}
	}
	return store.RefuseIntake(ctx, row, context.Context.Err)
}

func proveSnajpagentRemovedMemberOutgoing(ctx context.Context, scope SnajpagentReceiptScope, store *inputdelivery.ManagedStore,
	dest inputdelivery.ManagedIntakeDestination, removed session.SnajpagentMemberRemoval, managedSession bool,
) error {
	ref := dest.Handle.Conversation
	operation := removed.OperationID
	if removed.ArchivedFrom != "" {
		operation = removed.ArchivedFrom
	}
	var record SnajpagentArchiveRecord
	if ctx.Err() != nil || json.Unmarshal(removed.Record, &record) != nil || record.Phase != "drained" ||
		!record.Valid(operation, scope.Workspace, scope.Slug) || record.Cohort == nil || record.CompletedResume == nil ||
		record.Sample.Target.Session != ref.Session || record.Sample.ReceiptID != dest.ReceiptID || record.Sample.ReceiptSHA256 != dest.ReceiptSHA256 {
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
	raw, err := read("roster", 256<<10)
	decoded, decodeErr := teamruntime.DecodeRosterRecord(raw)
	if err != nil || decodeErr != nil || decoded.Snajpagent == nil || !record.Cohort.matchesTerminalRoster(*decoded.Snajpagent) {
		return sessionlaunch.ErrHeld
	}
	roster := *decoded.Snajpagent
	rosterDigest := record.Cohort.RosterSHA256
	if record.Cohort.Final != nil {
		rosterDigest = record.Cohort.Final.RosterSHA256
	}
	if planDigest(strings.TrimSuffix(string(raw), "\n")) != rosterDigest || roster.Scope() != ref.Session ||
		len(roster.Members) != len(record.Cohort.Members) {
		return sessionlaunch.ErrHeld
	}
	index := slices.IndexFunc(roster.Members, func(member teamruntime.SnajpagentRosterMember) bool {
		return member.Selection.Address == ref.Member && member.Incarnation == ref.Incarnation
	})
	if index < 0 || record.Cohort.memberCut(index).Owner.InstanceID != removed.FinalOwner {
		return sessionlaunch.ErrHeld
	}
	controller, original, receipt, err := readRetiredArchiveIssuerSource(ctx, snajpagentContinuityReadController(scope), scope,
		record, &roster, directory.Name(), removed.Selectors, managedSession, read)
	if err != nil {
		return err
	}
	lead, err := resolveRetiredArchiveLead(ctx, &controller, original, record, receipt)
	if err != nil {
		return err
	}
	archive := record.resumeArchive()
	role, err := readSealedArchiveMember(ctx, store, roster, record.Cohort, index, &archiveTeamContinuity{
		controller: &controller, lead: lead, fork: receipt.Request.WholeFork,
	}, &archive)
	if err != nil || role.Ready.Worker.Owner.InstanceID != removed.FinalOwner || !snajpagentIntakeMemberOutgoing(dest, role.Continuity) {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return ctx.Err()
}

func proveSnajpagentIntakeMemberRetired(ctx context.Context, team *SnajpagentTeamScope, dest inputdelivery.ManagedIntakeDestination) error {
	ref := dest.Handle.Conversation
	member, found := team.member(ref.Member)
	if !found || member.Incarnation != ref.Incarnation {
		return sessionlaunch.ErrHeld
	}
	proof, err := team.currentReadyMember(ctx, ref.Member)
	if err != nil {
		return err
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, team.config.Scope, team.admit)
	if err != nil {
		return err
	}
	defer retained.directory.Close()
	admission := retained.admission
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	if admission.ExpectedReceiptID != dest.ReceiptID || admission.ExpectedReceiptSHA256 != dest.ReceiptSHA256 ||
		admission.DeletionHistorySHA256 != dest.DeletionEpoch || snajpagentMemberDirectRef(proof) != ref {
		return sessionlaunch.ErrHeld
	}
	if proof.Worker.Owner.InstanceID == dest.OwnerInstance {
		room := snajpagentMemberBoundRoom(team, proof)
		if room == nil || room.State != "closing" && room.State != "revoked" {
			return sessionlaunch.ErrHeld
		}
		current, err := snajpagentDurableMemberDestination(team, member, proof, admission, room)
		if err != nil || current != dest {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		return team.Check(ctx)
	}
	writers, err := team.memberWriterContinuity(ctx, ref.Member, proof)
	if err != nil || !snajpagentIntakeMemberOutgoing(dest, writers) {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return team.Check(ctx)
}

func snajpagentIntakeMemberOutgoing(dest inputdelivery.ManagedIntakeDestination, writers sessionlaunch.WriterContinuity) bool {
	ref := dest.Handle.Conversation
	interval, ok := writers.ClaimedBy(ref.NativeID, dest.OwnerInstance)
	if !ok || interval.Outgoing == nil || interval.Outgoing.Owner != interval.Owner || writers.Startup == nil || !writers.Startup.Valid() ||
		!writers.Startup.Matches(sessionview.DirectWatermark{Sequence: interval.Outgoing.Sequence, End: interval.Outgoing.End, SHA256: interval.Outgoing.SHA256}) ||
		interval.Worker.Member != ref.Member || interval.Worker.MemberIncarnation != ref.Incarnation ||
		dest.BindingRevision < interval.FromRevision || dest.BindingRevision > interval.Binding.Revision ||
		interval.Binding.CreationReceiptID != dest.ReceiptID || interval.Binding.Workspace != ref.Session.Workspace ||
		interval.Binding.Slug != ref.Session.Slug || interval.Binding.SessionIncarnation != ref.Session.Incarnation ||
		interval.Binding.Backend != ref.Backend {
		return false
	}
	return slices.Contains(interval.Binding.Conversations, session.BackendConversation{
		Address: ref.Member, Incarnation: ref.Incarnation, NativeID: ref.NativeID, State: "ready",
	})
}

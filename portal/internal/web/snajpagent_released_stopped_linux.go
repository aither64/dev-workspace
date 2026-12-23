package web

import (
	"context"
	"errors"
	"math"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

// recheckSnajpagentReleasedStoppedEOF uses the same OFD pin and the exact
// native per-instance witness. The retained caller verifies the released
// chain and separately admits the physical stopped invocation.
func recheckSnajpagentReleasedStoppedEOF(ctx context.Context, pin *ownerlaunch.StoppedJournalPin,
	want ownerlaunch.StoppedJournalSnapshot,
) (string, error) {
	if pin == nil {
		return "", sessionlaunch.ErrHeld
	}
	got, err := pin.RecoverySnapshot(ctx)
	if err != nil || got != want {
		return "", sessionlaunch.ErrHeld
	}
	through, revision, err := stop.ReadSettledEOF(ctx, got)
	if err != nil || through != (sessionview.DirectWatermark{Sequence: got.Sequence, End: got.End, SHA256: got.SHA256}) ||
		pin.Recheck(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return revision, ctx.Err()
}

// proveSnajpagentReleasedStoppedPage proves settled covered work through W.
// The caller keeps its immutable launch and delivery/files checks, rather
// than treating a masked history page as another source of those rights.
func proveSnajpagentReleasedStoppedPage(ctx context.Context, selected sessionlaunch.ReleasedRecovery,
	receipt string, ref agentbackend.ConversationRef, configuration string, journal ownerlaunch.StoppedJournalSnapshot,
	pin *ownerlaunch.StoppedJournalPin, memberInputs *history.MemberDirectInputs,
	openReader func(context.Context, string, string) (string, error), check func(context.Context) error,
) error {
	if check == nil || openReader == nil || !messageDigestPattern.MatchString(receipt) ||
		journal.Sequence >= math.MaxInt64 || !selected.Writers.Through(journal.JournalSnapshot) || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	admission, err := projectSnajpagentReleasedInterval(ref, selected, configuration)
	if err != nil || pin == nil || pin.RequireRecoveryLockPair(ctx) != nil || admission.Chain.Lock != journal.Lock {
		return sessionlaunch.ErrHeld
	}
	reader, err := openReader(ctx, selected.Source.TargetApp, journal.Executable)
	if err != nil || reader == "" {
		return sessionlaunch.ErrHeld
	}
	admission.Reader, admission.MemberDirect = reader, memberInputs
	admission.Policy = planDigest("released-stopped-interval-v1\x00" + receipt)
	admission.Check = func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		current, err := openReader(ctx, selected.Source.TargetApp, journal.Executable)
		if err != nil || current != reader {
			return sessionlaunch.ErrHeld
		}
		return pin.Recheck(ctx)
	}
	pool := history.NewHelperPool()
	defer pool.Close()
	source, err := pool.StoppedProtectedIntervalSource(ctx, admission, pin)
	if err != nil {
		return err
	}
	w := history.Watermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256}
	if source.Watermark() != w {
		return sessionlaunch.ErrHeld
	}
	page, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: w, Before: w.Sequence + 1})
	if err != nil {
		return err
	}
	if page.Target != ref || page.Watermark != w {
		return sessionlaunch.ErrHeld
	}
	return admission.Check(ctx)
}

func (s *Server) openSnajpagentColdReleasedEvidence(ctx context.Context, a *snajpagentColdAdmission,
	prior sessionlaunch.LeadCustody, check func(context.Context) error,
) (*snajpagentColdReleasedEvidence, error) {
	installed := s.config.SnajpagentNew
	if a.roster == nil || a.roster.RoomIRC == nil || installed == nil || installed.OpenRecoveryIntervalReader == nil ||
		!snajpagentFixedGatewayFallback(prior.Spec.Worker, a.receipt) || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	selected, err := a.controller.ReadReleasedRecovery(ctx, prior, nil, a.boundaries)
	if err != nil || selected.Source.SourceApp != a.original.Spec.Descriptor.AppStorePath ||
		selected.Source.TargetApp != prior.Spec.Descriptor.AppStorePath ||
		s.requireSnajpagentRecoveryCommandWriter(ctx, selected.Source.TargetApp) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	aware, err := a.teams.LoadSnajpagentRoomRecovery(a.scope.Slug)
	if err != nil || aware.RoomIRC == nil || inputdelivery.Digest(aware) != inputdelivery.Digest(*a.roster) ||
		!releasedRoomDesired(aware.RootCreationID, *aware.RoomIRC) ||
		aware.RoomIRC.SupervisorSHA256 != inputdelivery.Digest(prior.Supervisor.WorkerHost()) {
		return nil, sessionlaunch.ErrHeld
	}
	evidence := &snajpagentColdReleasedEvidence{selected: selected, receipt: a.proof.ExpectedReceiptSHA256,
		room: *aware.RoomIRC, reader: installed.OpenRecoveryIntervalReader}
	return evidence, evidence.checkRoom(ctx, a, check)
}

func (e *snajpagentColdReleasedEvidence) checkRoom(ctx context.Context, a *snajpagentColdAdmission,
	check func(context.Context) error,
) error {
	if err := check(ctx); err != nil {
		return err
	}
	aware, err := a.teams.LoadSnajpagentRoomRecovery(a.scope.Slug)
	if err != nil || aware.RoomIRC == nil || !reflect.DeepEqual(*aware.RoomIRC, e.room) ||
		inputdelivery.Digest(aware) != inputdelivery.Digest(*a.roster) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (s *Server) reproveSnajpagentReleasedColdPin(ctx context.Context, a *snajpagentColdAdmission,
	source snajpagentColdSource, prior sessionlaunch.LeadCustody, request sessionlaunch.ManagedResumeSpec,
	seal sessionlaunch.SealedResumeWriter, pin *ownerlaunch.StoppedJournalPin, check func(context.Context) error,
) (result error) {
	installed := s.config.SnajpagentNew
	if installed == nil || request.Cold == nil || request.Cohort == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	address := seal.Worker.Worker.Member
	ref, err := prior.Binding.Resolve(address)
	if err != nil || ref.NativeID != seal.Journal.Owner.SessionID {
		return sessionlaunch.ErrHeld
	}
	selected, err := releasedColdSeat(ctx, a, source, prior, address, check)
	if err != nil {
		return err
	}
	revision, err := recheckSnajpagentReleasedStoppedEOF(ctx, pin, seal.Journal)
	if err != nil {
		return err
	}
	worker := request.Spec.Worker
	var inputs *history.MemberDirectInputs
	if address != "lead" {
		index := -1
		for i, member := range request.Cohort.Members {
			if member.Request.Member == address {
				index = i
				break
			}
		}
		if index < 0 {
			return sessionlaunch.ErrHeld
		}
		worker = request.Cohort.Members[index].Request
		store, err := openSnajpagentArchiveDelivery(ctx, a.scope, 2, check)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
		inputs, err = readSnajpagentMemberDirectInputs(ctx, store, ref, selected.Writers, seal.Journal.Sequence, a.proof)
		if err != nil {
			return err
		}
	}
	if revision == "" || revision != releasedColdAuthRevision(worker.ManagedResume.Cut) ||
		worker.ManagedResume.Owner != seal.Journal.Owner || worker.ManagedResume.Predecessor != seal.Worker {
		return sessionlaunch.ErrHeld
	}
	return proveSnajpagentReleasedStoppedPage(ctx, selected, a.proof.ExpectedReceiptSHA256, ref, worker.ConfigDigest,
		seal.Journal, pin, inputs, installed.OpenRecoveryIntervalReader, check)
}

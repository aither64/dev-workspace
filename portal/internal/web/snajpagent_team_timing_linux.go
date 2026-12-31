//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentTeamTimingRead struct {
	timing  snajpagentHistoryTiming
	observe func(context.Context) (snajpagentTeamSeatObservation, error)
	close   func()
	drift   bool
}

var errSnajpagentTeamTimingDrift = errors.New("authenticated Team timing state changed")

func snajpagentTeamStateCut(state sessionview.State) history.Watermark {
	return history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
}

// Both states come from the same authenticated owner. An append can preserve
// an open turn, but idle and terminal samples must keep their exact cut.
func (seat snajpagentTeamSeatObservation) atTimingState(state sessionview.State, observedAt time.Time) (snajpagentTeamSeatObservation, error) {
	prior, current := snajpagentTeamStateCut(seat.state), snajpagentTeamStateCut(state)
	if state.Active != seat.state.Active || state.ActiveTurnID != seat.state.ActiveTurnID || state.ActiveGoals != seat.state.ActiveGoals ||
		current != prior && (!state.Active || state.ActiveTurnID == "" || !timingBoundAdvances(current, prior)) {
		return snajpagentTeamSeatObservation{}, errSnajpagentTeamTimingDrift
	}
	seat.state = state
	seat.snapshot.ObservedAtMS = observedAt.UnixMilli()
	return seat, nil
}

// Team uses a disposable reader lane. Canceling this exchange cannot evict
// or retire a helper that owns a selected History cursor.
func (s *Server) readSnajpagentTeamTiming(ctx context.Context, op *SnajpagentTeamScope,
	grant *snajpagentHistoryGrant, seat snajpagentTeamSeatObservation,
) (result *snajpagentTeamTimingRead) {
	runtime := s.snajpagentHistory
	services := runtime.services.protected
	if ctx.Err() != nil || grant.ctx.Err() != nil || seat.ready == nil || services == nil || !services.turns || services.openReader == nil {
		return nil
	}
	ready := *seat.ready
	caller := ready.Caller
	member, exists := op.member(caller.Member)
	if !exists || ready.Startup == nil || ready.Worker.PreviousOwner != (ownerlaunch.Owner{}) || ready.Worker.Owner != seat.owner {
		return nil
	}
	scope := s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)
	selection := grant.memberTiming.load(op.Roster.Revision, scope)
	ref := agentbackend.ConversationRef{Session: caller.Session, Backend: snajpagentNewBackend,
		Member: caller.Member, Incarnation: caller.Incarnation, NativeID: seat.owner.SessionID}
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	reader, err := services.openReader(ctx, executable)
	if err != nil || !services.historyActivity(reader) {
		return nil
	}
	writers, err := op.memberWriterContinuity(ctx, caller.Member, ready)
	if err != nil {
		return nil
	}
	fork, err := readSnajpagentMemberHistoryFork(op.config.Scope, op.Roster.RootCreationID,
		grant.audience.receiptSHA256, caller.Member, seat.owner, writers)
	if _, roleErr := op.Custody.ForkRole(); !errors.Is(roleErr, sessionlaunch.ErrHeld) || err != nil || fork != nil {
		return nil
	}
	request := snajpagentProtectedSourceRequest{dotdir: caller.Identity.Directory,
		executable: executable, reader: reader, owner: seat.owner, cgroup: op.Custody.Supervisor.ControlGroup,
		ref: ref, policyRevision: planDigest(grant.policyRevision + "\x00" + scope),
		initialID: ready.FirstInput.RequestID, initialSequence: ready.FirstInput.Sequence,
		paging: true, turns: services.turns, startup: *ready.Startup}
	if selection.strict {
		store, err := op.Delivery(ctx)
		if err != nil {
			return nil
		}
		receipt := SnajpagentReceiptAdmission{ExpectedReceiptID: op.Roster.RootCreationID, ExpectedReceiptSHA256: grant.audience.receiptSHA256}
		request.memberDirect = func(ctx context.Context, through uint64) (*history.MemberDirectInputs, error) {
			return readSnajpagentMemberDirectEvidence(ctx, store, ref, writers, through, receipt, nil)
		}
	}
	pool := history.NewHelperPool()
	defer pool.Close()
	pinned, err := services.open(ctx, pool, request)
	if err != nil {
		return nil
	}
	closeRead := pinned.close
	defer func() {
		if (result == nil || result.drift) && closeRead != nil {
			closeRead()
		}
	}()
	if pinned.bound != snajpagentTeamStateCut(pinned.state) || pinned.observe == nil || closeRead == nil || ctx.Err() != nil {
		return nil
	}
	atPin, err := seat.atTimingState(pinned.state, pinned.observedAt)
	if errors.Is(err, errSnajpagentTeamTimingDrift) {
		return &snajpagentTeamTimingRead{drift: true}
	}
	checkSource := func(ctx context.Context) error {
		if op.Check(ctx) != nil || grant.ctx.Err() != nil {
			return history.ErrSourceLost
		}
		current, err := services.openReader(ctx, executable)
		if err != nil || current != reader {
			return history.ErrSourceLost
		}
		currentSelection := grant.memberTiming.load(op.Roster.Revision, scope)
		if currentSelection.strict != selection.strict ||
			(currentSelection.display == nil) != (selection.display == nil) ||
			selection.display != nil && *currentSelection.display != *selection.display {
			return history.ErrSourceLost
		}
		return nil
	}
	source, observe := pinned.source, pinned.observe
	var display snajpagentPublicHistoryReader
	if !selection.strict {
		opened, err := s.openSnajpagentMemberPublicHistory(ctx, op, grant, pool, ready, request, pinned, selection.display, checkSource, false)
		if err != nil {
			return nil
		}
		source, observe, display = opened.source, opened.observe, opened.display
		closeRead = func() { opened.close(); pinned.close() }
	}
	if source == nil {
		return nil
	}
	latest := atPin
	observeSeat := func(ctx context.Context) (snajpagentTeamSeatObservation, error) {
		if selection.strict {
			if err := checkSource(ctx); err != nil {
				return snajpagentTeamSeatObservation{}, err
			}
		}
		observedAt := time.Now()
		state, err := observe(ctx)
		if err != nil {
			return snajpagentTeamSeatObservation{}, err
		}
		if err := ctx.Err(); err != nil {
			return snajpagentTeamSeatObservation{}, err
		}
		current, err := latest.atTimingState(state, observedAt)
		if err != nil {
			return snajpagentTeamSeatObservation{}, err
		}
		latest = current
		return current, nil
	}
	timing, err := readSnajpagentTeamTimingPage(ctx, source, ref, atPin, func(ctx context.Context) error {
		_, err := observeSeat(ctx)
		return err
	})
	if errors.Is(err, errSnajpagentTeamTimingDrift) {
		return &snajpagentTeamTimingRead{drift: true}
	}
	if err != nil {
		return nil
	}
	if display.executable != "" {
		timing.wake.reader, timing.wake.observedAt = display, timing.observedAt
	}
	return &snajpagentTeamTimingRead{timing: timing, observe: observeSeat, close: closeRead}
}

func readSnajpagentTeamTimingPage(ctx context.Context, source history.Source, ref agentbackend.ConversationRef,
	seat snajpagentTeamSeatObservation, check func(context.Context) error,
) (snajpagentHistoryTiming, error) {
	cut := snajpagentTeamStateCut(seat.state)
	page, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: cut,
		Before: cut.Sequence + 1, Timing: true, Activity: true})
	if err != nil || page.Watermark != cut || page.Target != ref {
		return snajpagentHistoryTiming{}, history.ErrSourceLost
	}
	if err := check(ctx); err != nil {
		return snajpagentHistoryTiming{}, err
	}
	return snajpagentHistoryTiming{owner: seat.owner, bound: cut, turn: page.Timing,
		activity: page.Activity, activeTurn: seat.state.ActiveTurnID,
		observedAt: time.UnixMilli(seat.snapshot.ObservedAtMS),
		wake:       snajpagentHistoryWake{dueMS: page.TimerDueMS}}, nil
}

// Team measures totals at a frozen point. An idle worker may append IRC
// events while its numbers are being read. Only a monotonic advance between
// equivalent idle observations can retain that earlier measurement.
func (seat snajpagentTeamSeatObservation) atTotalsState(state sessionview.State, at time.Time) (snajpagentTeamSeatObservation, error) {
	if !seat.state.Active && !state.Active && seat.state.ActiveTurnID == "" && state.ActiveTurnID == "" &&
		state.ActiveGoals == seat.state.ActiveGoals && timingBoundAdvances(snajpagentTeamStateCut(state), snajpagentTeamStateCut(seat.state)) {
		seat.state = state
		seat.snapshot.ObservedAtMS = at.UnixMilli()
		return seat, nil
	}
	return seat.atTimingState(state, at)
}

// The Team tab can be the first and only view opened. Pin the same admitted
// owner for lead and peers, independently of any selected Chat cursor.
func (s *Server) readSnajpagentTeamTotals(ctx context.Context, op *SnajpagentTeamScope,
	seat snajpagentTeamSeatObservation, reader string, prior *snajpagentHistoryTiming,
) (result *snajpagentTeamTimingRead) {
	services := s.snajpagentHistory.services.protected
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	caller := op.leadCaller()
	if seat.ready != nil {
		if seat.ready.Worker.Owner != seat.owner {
			return nil
		}
		caller = seat.ready.Caller
	} else if seat.owner != op.Custody.Owner {
		return nil
	}
	pin, state, err := ownerlaunch.PinActivityJournal(ctx, caller.Identity.Directory, executable, seat.owner, op.Custody.Supervisor.ControlGroup)
	if err != nil {
		return nil
	}
	defer func() {
		if result == nil || result.drift {
			pin.Close()
		}
	}()
	observed := time.Now()
	pinned, err := seat.atTotalsState(state, observed)
	if err != nil {
		return &snajpagentTeamTimingRead{drift: true}
	}
	dir, journal, err := pin.EvidenceFiles()
	if err != nil {
		return nil
	}
	dir.Close()
	defer journal.Close()
	cut := snajpagentTeamStateCut(state)
	var counts *history.SessionCounts
	if prior != nil && prior.owner == seat.owner && prior.session.reader == reader && prior.session.totals != nil && timingBoundAdvances(cut, prior.bound) {
		counts = prior.session.totals.Counts
	}
	page, fork, err := history.ReadTeamTotals(ctx, reader, journal, cut, seat.ready == nil, counts)
	if err != nil || ctx.Err() != nil || (state.Active && page.Timing.TurnID != state.ActiveTurnID) {
		return nil
	}
	timing := snajpagentHistoryTiming{owner: seat.owner, bound: cut, turn: page.Timing, activeTurn: state.ActiveTurnID, observedAt: observed,
		session: snajpagentHistorySessionTiming{reader: reader, bound: cut, totals: page.Totals, activeTurn: state.ActiveTurnID, observedAt: observed, fork: fork},
		wake:    snajpagentHistoryWake{dueMS: page.TimerDueMS, observedAt: observed, reader: snajpagentPublicHistoryReader{executable: reader}}}
	return &snajpagentTeamTimingRead{timing: timing, close: pin.Close, observe: func(ctx context.Context) (snajpagentTeamSeatObservation, error) {
		current, err := services.openReader(ctx, executable)
		if err != nil || current != reader {
			return snajpagentTeamSeatObservation{}, history.ErrSourceLost
		}
		latest, err := pin.RecheckState(ctx)
		if err != nil {
			return snajpagentTeamSeatObservation{}, err
		}
		return pinned.atTotalsState(latest, time.Now())
	}}
}

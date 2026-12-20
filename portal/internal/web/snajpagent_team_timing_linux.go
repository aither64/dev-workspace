//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

// Only fixed labels enter this diagnostic. The sample and errors stay private.
type snajpagentTimingReadOutcome struct {
	stage, outcome, metadata string
}

func snajpagentTimingMetadata(turn history.TurnTiming, activity history.TurnActivity) string {
	switch {
	case turn.TurnID == "" && activity.TurnID == "":
		return "empty"
	case turn.TurnID == "" || activity.TurnID == "":
		return "partial"
	default:
		return "complete"
	}
}

func (o *snajpagentTimingReadOutcome) fail(ctx context.Context, stage string, err error) {
	o.stage, o.outcome = stage, "hold"
	if errors.Is(err, errSnajpagentTeamTimingDrift) {
		o.outcome = "drift"
		return
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		err = ctx.Err()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		o.outcome = "deadline"
	case errors.Is(err, context.Canceled):
		o.outcome = "canceled"
	}
}

func (s *Server) logSnajpagentTimingReads(lane string, limiter *atomic.Int64, outcomes []snajpagentTimingReadOutcome) {
	if s.config.Logger == nil || !takeDiagnosticLog(limiter) {
		return
	}
	labels := make([]string, len(outcomes))
	for i, o := range outcomes {
		labels[i] = o.stage + "/" + o.outcome + "/" + o.metadata
	}
	slices.Sort(labels)
	s.config.Logger.Printf("snajpagent_timing_read lane=%s outcomes=%s", lane, strings.Join(labels, ","))
}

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
	grant *snajpagentHistoryGrant, seat snajpagentTeamSeatObservation, outcome *snajpagentTimingReadOutcome,
) (result *snajpagentTeamTimingRead) {
	*outcome = snajpagentTimingReadOutcome{stage: "prepare", outcome: "hold", metadata: "unread"}
	held := func(err error) *snajpagentTeamTimingRead {
		outcome.fail(ctx, "prepare", err)
		return nil
	}
	runtime := s.snajpagentHistory
	services := runtime.services.protected
	if ctx.Err() != nil || grant.ctx.Err() != nil || seat.ready == nil || services == nil || !services.turns || services.openReader == nil {
		return held(grant.ctx.Err())
	}
	ready := *seat.ready
	caller := ready.Caller
	member, exists := op.member(caller.Member)
	if !exists || ready.Startup == nil || ready.Worker.PreviousOwner != (ownerlaunch.Owner{}) || ready.Worker.Owner != seat.owner {
		return held(nil)
	}
	scope := s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)
	selection := grant.memberTiming.load(op.Roster.Revision, scope)
	ref := agentbackend.ConversationRef{Session: caller.Session, Backend: snajpagentNewBackend,
		Member: caller.Member, Incarnation: caller.Incarnation, NativeID: seat.owner.SessionID}
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	reader, err := services.openReader(ctx, executable)
	if err != nil || !services.historyActivity(reader) {
		return held(err)
	}
	writers, err := op.memberWriterContinuity(ctx, caller.Member, ready)
	if err != nil {
		return held(err)
	}
	fork, err := readSnajpagentMemberHistoryFork(op.config.Scope, op.Roster.RootCreationID,
		grant.audience.receiptSHA256, caller.Member, seat.owner, writers)
	if _, roleErr := op.Custody.ForkRole(); !errors.Is(roleErr, sessionlaunch.ErrHeld) || err != nil || fork != nil {
		return held(err)
	}
	request := snajpagentProtectedSourceRequest{dotdir: caller.Identity.Directory,
		executable: executable, reader: reader, owner: seat.owner, cgroup: op.Custody.Supervisor.ControlGroup,
		ref: ref, policyRevision: planDigest(grant.policyRevision + "\x00" + scope),
		initialID: ready.FirstInput.RequestID, initialSequence: ready.FirstInput.Sequence,
		paging: true, turns: services.turns, startup: *ready.Startup}
	if selection.strict {
		store, err := op.Delivery(ctx)
		if err != nil {
			return held(err)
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
		return held(err)
	}
	closeRead := pinned.close
	defer func() {
		if (result == nil || result.drift) && closeRead != nil {
			closeRead()
		}
	}()
	if pinned.bound != snajpagentTeamStateCut(pinned.state) || pinned.observe == nil || closeRead == nil || ctx.Err() != nil {
		return held(nil)
	}
	atPin, err := seat.atTimingState(pinned.state, pinned.observedAt)
	if errors.Is(err, errSnajpagentTeamTimingDrift) {
		outcome.fail(ctx, "prepare", err)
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
	if !selection.strict {
		opened, err := s.openSnajpagentMemberPublicHistory(ctx, op, grant, pool, ready, request, pinned, selection.display, checkSource)
		if err != nil {
			return held(err)
		}
		source, observe = opened.source, opened.observe
		closeRead = func() { opened.close(); pinned.close() }
	}
	if source == nil {
		return held(nil)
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
	}, outcome)
	if errors.Is(err, errSnajpagentTeamTimingDrift) {
		return &snajpagentTeamTimingRead{drift: true}
	}
	if err != nil {
		return nil
	}
	return &snajpagentTeamTimingRead{timing: timing, observe: observeSeat, close: closeRead}
}

func readSnajpagentTeamTimingPage(ctx context.Context, source history.Source, ref agentbackend.ConversationRef,
	seat snajpagentTeamSeatObservation, check func(context.Context) error, outcome *snajpagentTimingReadOutcome,
) (snajpagentHistoryTiming, error) {
	cut := snajpagentTeamStateCut(seat.state)
	page, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: cut,
		Before: cut.Sequence + 1, Timing: true, Activity: true})
	if err != nil || page.Watermark != cut || page.Target != ref {
		outcome.fail(ctx, "page", err)
		return snajpagentHistoryTiming{}, history.ErrSourceLost
	}
	outcome.metadata = snajpagentTimingMetadata(page.Timing, page.Activity)
	if err := check(ctx); err != nil {
		outcome.fail(ctx, "recheck", err)
		return snajpagentHistoryTiming{}, err
	}
	outcome.stage, outcome.outcome = "publication", "incomplete"
	return snajpagentHistoryTiming{owner: seat.owner, bound: cut, turn: page.Timing,
		activity: page.Activity, activeTurn: seat.state.ActiveTurnID,
		observedAt: time.UnixMilli(seat.snapshot.ObservedAtMS)}, nil
}

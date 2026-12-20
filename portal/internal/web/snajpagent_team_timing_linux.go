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
	timing snajpagentHistoryTiming
	check  func(context.Context) error
	close  func()
}

func snajpagentTeamStateCut(state sessionview.State) history.Watermark {
	return history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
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
		if result == nil && closeRead != nil {
			closeRead()
		}
	}()
	cut := snajpagentTeamStateCut(seat.state)
	if pinned.bound != cut || pinned.observe == nil || closeRead == nil {
		return nil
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
			return nil
		}
		source, observe = opened.source, opened.observe
		closeRead = func() { opened.close(); pinned.close() }
	}
	if source == nil {
		return nil
	}
	check := func(ctx context.Context) error {
		if selection.strict {
			if err := checkSource(ctx); err != nil {
				return err
			}
		}
		state, err := observe(ctx)
		if err != nil || snajpagentTeamStateCut(state) != cut || state.Active != seat.state.Active ||
			state.ActiveTurnID != seat.state.ActiveTurnID || state.ActiveGoals != seat.state.ActiveGoals {
			return history.ErrSourceLost
		}
		return nil
	}
	timing, err := readSnajpagentTeamTimingPage(ctx, source, ref, seat, check)
	if err != nil {
		return nil
	}
	return &snajpagentTeamTimingRead{timing: timing, check: check, close: closeRead}
}

func readSnajpagentTeamTimingPage(ctx context.Context, source history.Source, ref agentbackend.ConversationRef,
	seat snajpagentTeamSeatObservation, check func(context.Context) error,
) (snajpagentHistoryTiming, error) {
	cut := snajpagentTeamStateCut(seat.state)
	page, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: cut,
		Before: cut.Sequence + 1, Timing: true, Activity: true})
	if err != nil || page.Watermark != cut || page.Target != ref || check(ctx) != nil {
		return snajpagentHistoryTiming{}, history.ErrSourceLost
	}
	return snajpagentHistoryTiming{owner: seat.owner, bound: cut, turn: page.Timing,
		activity: page.Activity, activeTurn: seat.state.ActiveTurnID,
		observedAt: time.UnixMilli(seat.snapshot.ObservedAtMS)}, nil
}

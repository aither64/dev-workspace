//go:build linux

package web

import (
	"context"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentHistoryTimingSource struct {
	history.Source
	owner      ownerlaunch.Owner
	sample     **snajpagentHistoryTiming
	activity   bool
	activeTurn string
	observedAt time.Time
}

func (s snajpagentHistoryTimingSource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	*s.sample = nil
	req.Timing = req.Before == req.Watermark.Sequence+1
	req.Activity = req.Timing && s.activity
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err == nil && req.Timing && page.Watermark == req.Watermark {
		sample := &snajpagentHistoryTiming{owner: s.owner, bound: page.Watermark, turn: page.Timing,
			activeTurn: s.activeTurn, observedAt: s.observedAt, displayFinalID: page.DisplayFinalID,
			wake: snajpagentHistoryWake{dueMS: page.TimerDueMS}}
		if req.Activity {
			sample.activity = page.Activity
		}
		*s.sample = sample
	}
	return page, err
}

func (s *snajpagentProtectedHistoryServices) historyActivity(reader string) bool {
	return reader != "" && s.activityReader != nil && s.activityReader(reader)
}

type snajpagentHistoryTiming struct {
	owner          ownerlaunch.Owner
	bound          history.Watermark
	turn           history.TurnTiming
	displayFinalID string
	activity       history.TurnActivity
	activeTurn     string
	observedAt     time.Time
	wake           snajpagentHistoryWake
}

// The timed page can replace a deadline with omission at the same cut.
// Keep that observation's age independent of the turn counters.
type snajpagentHistoryWake struct {
	reader     snajpagentPublicHistoryReader
	dueMS      int64
	observedAt time.Time
}

func (sample *snajpagentHistoryTiming) refreshWake(current *snajpagentHistoryTiming) *snajpagentHistoryTiming {
	if sample.owner != current.owner || sample.bound != current.bound ||
		!current.wake.observedAt.After(sample.wake.observedAt) {
		return sample
	}
	updated := *sample
	updated.wake = current.wake
	return &updated
}

func (sample *snajpagentHistoryTiming) wakeAt(owner ownerlaunch.Owner, state sessionview.State,
	selected *snajpagentPublicHistoryReader,
) snajpagentHistoryWake {
	if sample == nil || sample.owner != owner || sample.bound != snajpagentTeamStateCut(state) ||
		sample.wake.reader.executable == "" || selected != nil && sample.wake.reader != *selected {
		return snajpagentHistoryWake{}
	}
	return sample.wake
}

func (wake snajpagentHistoryWake) waitUntil(snapshot backend.ActivitySnapshot, state sessionview.State) int64 {
	if snapshot.CurrentState != "idle" || state.Active || state.ActiveTurnID != "" || state.ActiveGoals.ActiveGoalCount != 0 ||
		wake.dueMS <= snapshot.ObservedAtMS || wake.dueMS <= time.Now().UnixMilli() {
		return 0
	}
	return wake.dueMS
}

func (g *snajpagentHistoryGrant) leadWake(snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State) int64 {
	reader := g.publicReader.Load()
	if reader == nil || g.ctx.Err() != nil {
		return 0
	}
	return g.timing.Load().wakeAt(owner, state, reader).waitUntil(snapshot, state)
}

const (
	snajpagentTurnCountsExact   = "1"
	snajpagentTurnCountsSampled = "sampled"
	snajpagentTurnCountsMaxAge  = 15 * time.Second // Match the protected Working display budget.
)

func (g *snajpagentHistoryGrant) rememberHistoryTiming(sample *snajpagentHistoryTiming) {
	for {
		prior := g.timing.Load()
		next := sample
		if prior != nil && (sample.owner != prior.owner || !timingBoundAdvances(sample.bound, prior.bound)) {
			next = prior.refreshWake(sample).refreshActiveCounts(sample)
			if next == prior {
				return
			}
		}
		if g.timing.CompareAndSwap(prior, next) {
			return
		}
	}
}

// Only compatible observations of the same cut can renew its count sample.
func (sample *snajpagentHistoryTiming) refreshActiveCounts(current *snajpagentHistoryTiming) *snajpagentHistoryTiming {
	if sample.owner != current.owner || sample.bound != current.bound || current.activeTurn == "" ||
		current.activity.TurnID != current.activeTurn || !current.observedAt.After(sample.observedAt) ||
		sample.activity.TurnID != "" && sample.activity != current.activity {
		return sample
	}
	updated := *sample
	updated.activity, updated.activeTurn, updated.observedAt = current.activity, current.activeTurn, current.observedAt
	return &updated
}

func timingBoundAdvances(current, prior history.Watermark) bool {
	return current.Sequence > prior.Sequence && current.End > prior.End
}

func (sample *snajpagentHistoryTiming) canSampleOpenTurn(bound history.Watermark, turn string, observedAtMS int64) bool {
	age := time.UnixMilli(observedAtMS).Sub(sample.observedAt)
	return timingBoundAdvances(bound, sample.bound) && sample.activeTurn == turn &&
		!sample.observedAt.IsZero() && age >= 0 && age <= snajpagentTurnCountsMaxAge
}

// apply joins the last published Newest sample to the selected owner's STATE.
// Advancing cuts can show the same open turn's recent counts as of Newest.
// Only equality certifies counts at the current STATE boundary.
func (sample *snajpagentHistoryTiming) apply(snapshot *backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State, allowSampled bool) string {
	if sample == nil || sample.owner != owner {
		return ""
	}
	bound := history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if sample.turn.TurnID != "" && sample.turn.StartedAtMS <= snapshot.ObservedAtMS {
		switch snapshot.CurrentState {
		case "working":
			if state.ActiveTurnID == sample.turn.TurnID && sample.turn.CompletedAtMS == 0 &&
				(bound == sample.bound || timingBoundAdvances(bound, sample.bound)) {
				snapshot.StartedAtMS = sample.turn.StartedAtMS
			}
		case "idle":
			if bound == sample.bound && sample.turn.CompletedAtMS > 0 &&
				sample.turn.CompletedAtMS <= snapshot.ObservedAtMS {
				snapshot.StateSinceMS = sample.turn.CompletedAtMS
			}
		}
	}
	if snapshot.CurrentState != "working" || !state.Active || sample.activity.TurnID == "" ||
		sample.activity.TurnID != state.ActiveTurnID || sample.activity.TurnID != snapshot.CurrentTurnID {
		return ""
	}
	mode := snajpagentTurnCountsExact
	if bound != sample.bound {
		if !allowSampled || !sample.canSampleOpenTurn(bound, state.ActiveTurnID, snapshot.ObservedAtMS) {
			return ""
		}
		mode = snajpagentTurnCountsSampled
	}
	snapshot.Messages = sample.activity.Messages
	snapshot.ToolCalls = sample.activity.ToolCalls
	return mode
}

// The caller holds publication.RLock and has proved the current Team scope.
func (s *Server) snajpagentTeamSeatWake(op *SnajpagentTeamScope, grant *snajpagentHistoryGrant, address string,
	seat snajpagentTeamSeatObservation, fresh *snajpagentHistoryTiming,
) int64 {
	if address == "lead" {
		return grant.leadWake(seat.snapshot, seat.owner, seat.state)
	}
	member, exists := op.member(address)
	if !exists {
		return 0
	}
	scope := s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)
	return grant.memberWake(op.Roster.Revision, scope, address, seat.snapshot, seat.owner, seat.state, fresh)
}

func (g *snajpagentHistoryGrant) memberWake(revision uint64, scope, address string, snapshot backend.ActivitySnapshot,
	owner ownerlaunch.Owner, state sessionview.State, fresh *snajpagentHistoryTiming,
) int64 {
	if scope == "" || snapshot.CurrentState != "idle" || g.ctx.Err() != nil {
		return 0
	}
	selected := g.memberTiming.load(revision, scope)
	if selected.strict {
		return 0
	}
	var wake snajpagentHistoryWake
	if selected.proof.matchesSelection(selected.display) && selected.display != nil {
		wake = selected.timing.wakeAt(owner, state, selected.display)
	}
	// A fresh exact omission clears old evidence even when the page needed no
	// new timing or counts. Never fall back merely because a minimum is due.
	team := g.teamTiming.load(revision, address)
	for _, sample := range []*snajpagentHistoryTiming{team, fresh} {
		if current := sample.wakeAt(owner, state, selected.display); current.observedAt.After(wake.observedAt) {
			wake = current
		}
	}
	return wake.waitUntil(snapshot, state)
}

//go:build linux

package web

import (
	"context"
	"net/http"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentHistoryTimingSource struct {
	history.Source
	owner         ownerlaunch.Owner
	sample        **snajpagentHistoryTiming
	activity      bool
	sessionTiming bool
	sessionOnly   bool // role-row children had no legacy per-turn sample
	reader        string
	fork          bool
	activeTurn    string
	observedAt    time.Time
}

func (s snajpagentHistoryTimingSource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	*s.sample = nil
	newest := req.Before == req.Watermark.Sequence+1
	req.Timing = newest && !s.sessionOnly
	req.Activity = req.Timing && s.activity
	req.SessionTiming = newest && s.sessionTiming
	if !req.TimingObservedAt.IsZero() && !req.Timing && !req.SessionTiming {
		return history.NativePage{}, history.ErrReadStepDenied
	}
	observedAt, observedTurn := s.observedAt, s.activeTurn
	if !req.TimingObservedAt.IsZero() {
		observedAt, observedTurn = req.TimingObservedAt, req.TimingObservedTurn
	}
	if req.Timing || req.SessionTiming {
		req.TimingObservedAt, req.TimingObservedTurn = observedAt, observedTurn
	}
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err == nil && (req.Timing || req.SessionTiming) && page.Watermark == req.Watermark {
		sample := &snajpagentHistoryTiming{owner: s.owner, bound: page.Watermark,
			session: snajpagentHistorySessionTiming{totals: page.Totals, bound: page.Watermark, observedAt: observedAt,
				activeTurn: observedTurn, reader: s.reader, fork: s.fork}}
		if req.Timing {
			sample.turn, sample.activeTurn, sample.observedAt = page.Timing, observedTurn, observedAt
			sample.displayFinalID = page.DisplayFinalID
			sample.wake.dueMS = page.TimerDueMS
		}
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

func (s *snajpagentProtectedHistoryServices) historySessionTiming(reader string) bool {
	return reader != "" && s.sessionTimingReader != nil && s.sessionTimingReader(reader)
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
	session        snajpagentHistorySessionTiming
}

const snajpagentSessionTimingHeader = "X-Workspace-Session-Timing"

type snajpagentSessionTimingKey struct{}

func snajpagentWantsSessionTiming(r *http.Request) bool {
	values := r.Header.Values(snajpagentSessionTimingHeader)
	return len(values) == 1 && values[0] == "1"
}

type snajpagentHistorySessionTiming struct {
	bound              history.Watermark
	totals             *history.SessionTiming
	observedAt         time.Time
	activeTurn, reader string
	fork               bool
	selection          *snajpagentPublicHistoryReader // lead selection under the same grant
}

// Replace lifetime evidence independently of per-turn counters and timer wake.
func (sample *snajpagentHistoryTiming) refreshSessionTiming(current *snajpagentHistoryTiming) *snajpagentHistoryTiming {
	if sample.owner != current.owner || !timingSessionAdvances(current.session, sample.session) {
		return sample
	}
	updated := *sample
	updated.session = current.session
	return &updated
}

func timingSessionAdvances(current, prior snajpagentHistorySessionTiming) bool {
	return current.observedAt.After(prior.observedAt) &&
		(current.bound == prior.bound || timingBoundAdvances(current.bound, prior.bound))
}

// A verified clipped Newest can supersede an earlier lifetime measurement
// without supplying per-turn evidence for the current cut.
func (g *snajpagentHistoryGrant) clearSessionTiming(owner ownerlaunch.Owner, bound history.Watermark, observedAt time.Time) {
	for {
		prior := g.timing.Load()
		if prior == nil || prior.owner != owner {
			return
		}
		current := snajpagentHistoryTiming{owner: owner, session: snajpagentHistorySessionTiming{
			bound: bound, observedAt: observedAt,
		}}
		next := prior.refreshSessionTiming(&current)
		if next == prior || g.timing.CompareAndSwap(prior, next) {
			return
		}
	}
}

func (sample *snajpagentHistoryTiming) applySessionTiming(snapshot *backend.ActivitySnapshot,
	owner ownerlaunch.Owner, state sessionview.State, services *snajpagentProtectedHistoryServices) {
	if sample == nil || sample.owner != owner || sample.session.totals == nil ||
		!services.historySessionTiming(sample.session.reader) {
		return
	}
	evidence := sample.session
	if evidence.activeTurn != state.ActiveTurnID || evidence.observedAt.IsZero() {
		return
	}
	bound := snajpagentTeamStateCut(state)
	observed := snapshot.ObservedAtMS
	provedAt := evidence.observedAt.UnixMilli()
	sampled := bound != evidence.bound
	if sampled {
		age := time.UnixMilli(observed).Sub(evidence.observedAt)
		// Team can also report the frozen idle totals after an append.
		// Leave the tail at provedAt and mark the sample partial below.
		idleTeam := !state.Active && snapshot.CurrentState == "idle" && evidence.totals.Counts != nil && evidence.totals.Tail == "idle"
		if (state.ActiveTurnID == "" && !idleTeam) || !timingBoundAdvances(bound, evidence.bound) ||
			age < 0 || age > snajpagentTurnCountsMaxAge {
			return
		}
		observed = provedAt
	}
	value := *evidence.totals
	known := value.WorkingMS + value.IdleMS + value.UnclassifiedMS
	if provedAt <= 0 || provedAt > snapshot.ObservedAtMS ||
		value.CoverageStartMS > provedAt || known > provedAt-value.CoverageStartMS ||
		value.TailAtMS > provedAt {
		return
	}
	switch value.Tail {
	case "working":
		if state.ActiveTurnID == "" {
			return
		}
		value.WorkingMS += observed - value.TailAtMS
	case "unclassified":
		if state.ActiveTurnID == "" {
			return
		}
		value.UnclassifiedMS += observed - value.TailAtMS
	case "idle":
		if state.ActiveTurnID != "" {
			return
		}
		value.IdleMS += observed - value.TailAtMS
	case "none":
		// Closed measured spans can remain useful without a proved tail.
	default:
		return
	}
	if value.WorkingMS == 0 && value.IdleMS == 0 && value.UnclassifiedMS == 0 {
		return
	}
	snapshot.WorkingMS, snapshot.IdleMS, snapshot.UnclassifiedMS =
		value.WorkingMS, value.IdleMS, value.UnclassifiedMS
	snapshot.BetweenTurnsMS = evidence.totals.IdleMS
	snapshot.CoverageStartMS = value.CoverageStartMS
	snapshot.TimingApproximate = sampled || value.Tail == "unclassified" || value.Tail == "none"
	snapshot.CoverageComplete = value.Complete && value.UnclassifiedMS == 0 && !snapshot.TimingApproximate
	if !snapshot.CoverageComplete {
		snapshot.CoverageReason = "Some turn time was not observed."
	}
	if evidence.fork {
		snapshot.Scope = "sinceFork"
	}
	if !sampled && value.Tail == "working" {
		snapshot.StateSinceMS = value.TailAtMS
	}
	if !sampled && value.Tail == "idle" {
		snapshot.StateSinceMS = value.TailAtMS
		snapshot.OpenWaitingMS = observed - value.TailAtMS
	}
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
			next = prior.refreshWake(sample).refreshActiveCounts(sample).refreshSessionTiming(sample)
			if next == prior {
				return
			}
		} else if prior != nil && sample.session != prior.session &&
			!timingSessionAdvances(sample.session, prior.session) {
			updated := *sample
			updated.session = prior.session
			next = &updated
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
	var reader string
	if s.config.SnajpagentNew != nil {
		reader = s.config.SnajpagentNew.TeamTotalsReader
	}
	return grant.memberWake(op.Roster.Revision, scope, address, seat.snapshot, seat.owner, seat.state, fresh, reader)
}

func (g *snajpagentHistoryGrant) memberWake(revision uint64, scope, address string, snapshot backend.ActivitySnapshot,
	owner ownerlaunch.Owner, state sessionview.State, fresh *snajpagentHistoryTiming, teamReader string,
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
		display := selected.display
		if sample != nil && sample.session.totals != nil && sample.session.totals.Counts != nil {
			// The totals reader proves the journal directly, without a Chat
			// display witness. Only Team may use that proof at the exact cut.
			if teamReader == "" || sample.session.reader != teamReader || display != nil && display.executable != teamReader {
				continue
			}
			display = &snajpagentPublicHistoryReader{executable: teamReader}
		}
		if current := sample.wakeAt(owner, state, display); current.observedAt.After(wake.observedAt) {
			wake = current
		}
	}
	return wake.waitUntil(snapshot, state)
}

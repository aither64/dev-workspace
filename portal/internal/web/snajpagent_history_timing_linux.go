//go:build linux

package web

import (
	"context"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentHistoryTimingSource struct {
	history.Source
	owner    ownerlaunch.Owner
	sample   **snajpagentHistoryTiming
	activity bool
}

func (s snajpagentHistoryTimingSource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	*s.sample = nil
	req.Timing = req.Before == req.Watermark.Sequence+1
	req.Activity = req.Timing && s.activity
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err == nil && req.Timing && page.Watermark == req.Watermark {
		sample := &snajpagentHistoryTiming{owner: s.owner, bound: page.Watermark, turn: page.Timing}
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
	owner    ownerlaunch.Owner
	bound    history.Watermark
	turn     history.TurnTiming
	activity history.TurnActivity
}

func (g *snajpagentHistoryGrant) rememberHistoryTiming(sample *snajpagentHistoryTiming) {
	for {
		prior := g.timing.Load()
		if prior != nil && (sample.owner != prior.owner || !timingBoundAdvances(sample.bound, prior.bound)) {
			return
		}
		if g.timing.CompareAndSwap(prior, sample) {
			return
		}
	}
}

func timingBoundAdvances(current, prior history.Watermark) bool {
	return current.Sequence > prior.Sequence && current.End > prior.End
}

// apply joins the last published Newest sample to the selected owner's STATE.
// A start time survives an advancing open cut. Counts describe only the exact sampled cut.
func (sample *snajpagentHistoryTiming) apply(snapshot *backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State) bool {
	if sample == nil || sample.owner != owner {
		return false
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
	if snapshot.CurrentState != "working" || !state.Active || bound != sample.bound || sample.activity.TurnID == "" ||
		sample.activity.TurnID != state.ActiveTurnID || sample.activity.TurnID != snapshot.CurrentTurnID {
		return false
	}
	snapshot.Messages = sample.activity.Messages
	snapshot.ToolCalls = sample.activity.ToolCalls
	return true
}

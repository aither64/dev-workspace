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
	owner  ownerlaunch.Owner
	sample **snajpagentHistoryTiming
}

func (s snajpagentHistoryTimingSource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	*s.sample = nil
	req.Timing = req.Before == req.Watermark.Sequence+1
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err == nil && req.Timing && page.Watermark == req.Watermark {
		*s.sample = &snajpagentHistoryTiming{owner: s.owner, bound: page.Watermark, turn: page.Timing}
	}
	return page, err
}

type snajpagentHistoryTiming struct {
	owner ownerlaunch.Owner
	bound history.Watermark
	turn  history.TurnTiming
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

func (sample *snajpagentHistoryTiming) apply(snapshot *backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State) {
	if sample == nil || sample.owner != owner || sample.turn.TurnID == "" ||
		sample.turn.StartedAtMS > snapshot.ObservedAtMS {
		return
	}
	bound := history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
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

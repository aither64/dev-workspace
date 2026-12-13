//go:build linux

package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func (lead *snajpagentHistoryLead) historyWriterContinuity(ctx context.Context, group string) (sessionlaunch.WriterContinuity, *history.ProtectedContinuity, error) {
	custody := lead.custody
	if lead.fork != nil || custody.Spec.Worker.ManagedNewV1 == "" {
		if !custody.Spec.Worker.ManagedResume.IsZero() {
			return sessionlaunch.WriterContinuity{}, nil, sessionlaunch.ErrHeld
		}
		return sessionlaunch.WriterContinuity{}, nil, nil
	}
	if custody.Spec.Worker.ManagedResume.IsZero() {
		return sessionlaunch.WriterContinuity{
			Owner: custody.Owner, FirstOwner: custody.Owner, FirstInput: custody.Input,
			Intervals: []sessionlaunch.WriterInterval{{Owner: custody.Owner, Worker: custody.Worker, ControlGroup: group, Binding: custody.Binding}},
		}, nil, nil
	}
	continuity, err := loadSnajpagentLeadWriterContinuity(ctx, lead.audience.receipt, custody, nil)
	if err != nil || len(continuity.Intervals) < 2 || continuity.FirstInput != custody.Input ||
		continuity.Intervals[len(continuity.Intervals)-1].ControlGroup != group {
		return sessionlaunch.WriterContinuity{}, nil, sessionlaunch.ErrHeld
	}
	page, err := snajpagentProtectedContinuity(continuity, custody.Owner, custody.Input.Sequence, custody.Input.RequestID, nil)
	return continuity, page, err
}

// The lifecycle reader authenticates the intervals while the caller owns the
// live or cold admission. Convert them once, before asking for any page.
func snajpagentProtectedContinuity(continuity sessionlaunch.WriterContinuity, owner ownerlaunch.Owner,
	sequence uint64, request string, stopped *ownerlaunch.StoppedJournalSnapshot,
) (*history.ProtectedContinuity, error) {
	intervals := continuity.Intervals
	input := continuity.FirstInput
	if len(intervals) == 0 || continuity.Owner != owner || intervals[0].Owner != continuity.FirstOwner || intervals[0].Incoming != nil ||
		input.Sequence != sequence || input.RequestID != request || input.Status != sessionview.Committed || input.Event != "input_received" {
		return nil, sessionlaunch.ErrHeld
	}
	last := intervals[len(intervals)-1]
	if last.Owner != owner || !sameHistorySeal(last.Incoming, continuity.Incoming) || !sameHistorySeal(last.Outgoing, stopped) {
		return nil, sessionlaunch.ErrHeld
	}
	if len(intervals) == 1 {
		return nil, nil
	}
	seals := make([]ownerlaunch.StoppedJournalSnapshot, 0, len(intervals)-1)
	for i, interval := range intervals[:len(intervals)-1] {
		seal := interval.Outgoing
		if seal == nil || seal.Owner != interval.Owner || !sameHistorySeal(seal, intervals[i+1].Incoming) {
			return nil, sessionlaunch.ErrHeld
		}
		seals = append(seals, *seal)
	}
	return history.NewProtectedContinuity(seals)
}

func sameHistorySeal(a, b *ownerlaunch.StoppedJournalSnapshot) bool {
	return a == b || a != nil && b != nil && *a == *b
}

package web

import (
	"context"
	"encoding/json"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func captureSnajpagentForkGoals(ctx context.Context, client *sessionview.Client, watermark sessionview.DirectWatermark,
	gate func(context.Context) error,
) (ownerlaunch.ForkGoals, uint64, error) {
	state, err := client.NextState(ctx)
	if err != nil || !snajpagentGoalIdle(state, client.Identity()) ||
		watermark != (sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) {
		return "", 0, sessionlaunch.ErrHeld
	}
	scope := sessionview.GoalReadScope{Owner: client.Identity(), GoalSetRevision: state.ActiveGoals.GoalSetRevision,
		Policy: state.GoalPolicy}
	var rows []ownerlaunch.ForkGoal
	var after *string
	size := 2
	for {
		page, err := client.ReadGoalAccountingPage(ctx, scope, after)
		if err != nil {
			return "", 0, err
		}
		if len(page.Goals) == 0 {
			if after != nil {
				return "", 0, sessionlaunch.ErrHeld
			}
			return "", 0, nil
		}
		for _, row := range page.Goals {
			if row.Accounting == nil || gate(ctx) != nil {
				return "", 0, sessionlaunch.ErrHeld
			}
			objective, err := client.ReadGoalField(ctx, scope, row.ID, sessionview.GoalObjective)
			if err != nil || objective == nil || gate(ctx) != nil {
				return "", 0, sessionlaunch.ErrHeld
			}
			projected := ownerlaunch.ForkGoal{ID: row.ID, Status: string(row.Status), Revision: row.Revision,
				Locked: row.Locked, Parent: row.Parent, ReplacedBy: row.ReplacedBy, Objective: *objective,
				TokenBudget: row.Accounting.TokenBudget}
			body, err := json.Marshal(projected)
			if err != nil || size+len(body)+1 > ownerlaunch.ForkSeedLimit {
				return "", 0, sessionlaunch.ErrHeld
			}
			size += len(body) + 1
			rows = append(rows, projected)
		}
		after = page.Next
		if after == nil {
			break
		}
	}
	goals, err := ownerlaunch.NewForkGoals(rows)
	return goals, scope.GoalSetRevision, err
}

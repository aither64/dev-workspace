package workspacecodex

import (
	"context"
	"errors"
	"strings"

	"github.com/aither64/codex-web/codex"
)

type goalObjectiveClient interface {
	GetGoal(context.Context, string) (*codex.Goal, error)
	SetGoal(context.Context, string, codex.GoalSetParams) (codex.Goal, error)
}

// MaintainGoalObjective is a single native amendment, not an execution or goal
// state owner. The scoped caller holds ordinary admission and supplies a fresh
// exact-lead/settings check. It must not hold a model-turn lock across callback.
func MaintainGoalObjective(ctx context.Context, native goalObjectiveClient, thread, objective string, check func() error) (codex.Goal, error) {
	if check == nil || native == nil || thread == "" {
		return codex.Goal{}, errors.New("scoped goal maintenance is unavailable")
	}
	objective = strings.TrimSpace(objective)
	if err := codex.ValidateGoalObjective(objective); err != nil {
		return codex.Goal{}, err
	}
	if err := check(); err != nil {
		return codex.Goal{}, err
	}
	goal, err := native.GetGoal(ctx, thread)
	if err != nil {
		return codex.Goal{}, err
	}
	if goal == nil || goal.Validate(thread) != nil || goal.Status != codex.GoalActive {
		return codex.Goal{}, errors.New("only an existing active goal can be amended; use the user Resume control for inactive work")
	}
	if err := check(); err != nil {
		return codex.Goal{}, err
	}
	if goal.Objective == objective {
		return *goal, nil // Current state, not an acknowledgement of an earlier write.
	}
	// Omitting both status and budget is essential: a concurrent Stop must not
	// be undone, and native usage/createdAt must remain owned by the same goal.
	result, err := native.SetGoal(ctx, thread, codex.GoalSetParams{Objective: &objective, Origin: codex.GoalOriginAutomatic})
	if err != nil {
		// A transport failure has no idempotency receipt. Supply a current read
		// when available, retaining the unknown result without retrying the write.
		if current, readErr := native.GetGoal(ctx, thread); readErr == nil && current != nil {
			return *current, err
		}
		return codex.Goal{}, err
	}
	if err := result.Validate(thread); err != nil {
		return codex.Goal{}, errors.Join(codex.ErrGoalOutcomeUnknown, err)
	}
	return result, nil
}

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

const goalExtensionDelimiter = "\n"

var ErrGoalReconciliationConflict = errors.New("the goal changed; read the current goal before reconciling")
var ErrGoalObjectiveTooLong = errors.New("the combined goal objective exceeds 4000 Unicode scalar values")

type GoalReconciliation struct {
	Action            string
	ExpectedObjective string
	ExpectedCreatedAt int64
	ExpectedStatus    codex.GoalStatus
	Objective         string
}

func (r GoalReconciliation) Validate() error {
	if (r.Action != "extend" && r.Action != "revise") || r.ExpectedCreatedAt < 0 ||
		(r.ExpectedStatus != codex.GoalActive && r.ExpectedStatus != codex.GoalComplete) {
		return errors.New("invalid goal reconciliation")
	}
	if err := codex.ValidateGoalObjective(r.ExpectedObjective); err != nil {
		return err
	}
	return codex.ValidateGoalObjective(strings.TrimSpace(r.Objective))
}

type GoalReconciliationResult struct {
	Outcome             string     `json:"outcome,omitempty"`
	Goal                codex.Goal `json:"goal"`
	ReconciledObjective string     `json:"reconciledObjective,omitempty"`
}

// MaintainGoalObjective is a single native amendment, not an execution or goal
// state owner. The scoped caller holds ordinary admission and supplies a fresh
// exact-lead/settings check. It must not hold a model-turn lock across callback.
func MaintainGoalObjective(ctx context.Context, native goalObjectiveClient, thread string, request GoalReconciliation, check func() error) (GoalReconciliationResult, error) {
	result := GoalReconciliationResult{}
	if check == nil || native == nil || thread == "" {
		return result, errors.New("scoped goal maintenance is unavailable")
	}
	if err := request.Validate(); err != nil {
		return result, err
	}
	if err := check(); err != nil {
		return result, err
	}
	read := func() error {
		goal, err := native.GetGoal(ctx, thread)
		if err != nil {
			return err
		}
		if goal == nil || goal.Validate(thread) != nil {
			return errors.New("a current native goal is required")
		}
		result.Goal = *goal
		if goal.Objective != request.ExpectedObjective || goal.CreatedAt != request.ExpectedCreatedAt || goal.Status != request.ExpectedStatus {
			return ErrGoalReconciliationConflict
		}
		return nil
	}
	if err := read(); err != nil {
		return result, err
	}
	objective := strings.TrimSpace(request.Objective)
	if request.Action == "extend" {
		objective = result.Goal.Objective + goalExtensionDelimiter + objective
		// Both parts already passed validation. Concatenation can only exceed
		// the length limit.
		if err := codex.ValidateGoalObjective(objective); err != nil {
			return result, ErrGoalObjectiveTooLong
		}
	}
	if err := check(); err != nil {
		return result, err
	}
	// This fresh read catches changes during admission. Native has no public CAS;
	// a writer outside the workspace locks can still race the following Set.
	if err := read(); err != nil {
		return result, err
	}
	result.ReconciledObjective = objective
	if result.Goal.Objective == objective {
		result.Outcome = "unchanged"
		return result, nil
	}
	if result.Goal.Status == codex.GoalComplete {
		result.Outcome = "successor_proposal"
		return result, nil // Only native create_goal can start the proposed successor.
	}
	// Omitting both status and budget is essential: a concurrent Stop must not
	// be undone, and native usage/createdAt must remain owned by the same goal.
	goal, err := native.SetGoal(ctx, thread, codex.GoalSetParams{Objective: &objective, Origin: codex.GoalOriginAutomatic})
	if err != nil {
		// A transport failure has no idempotency receipt. Supply a current read
		// when available, retaining the unknown result without retrying the write.
		if current, readErr := native.GetGoal(ctx, thread); readErr == nil && current != nil {
			result.Goal = *current
		}
		return result, err
	}
	if err := goal.Validate(thread); err != nil {
		return result, errors.Join(codex.ErrGoalOutcomeUnknown, err)
	}
	result.Goal, result.Outcome = goal, "applied"
	return result, nil
}

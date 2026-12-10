package workspacecodex

import (
	"context"
	"errors"
	"testing"

	"github.com/aither64/codex-web/codex"
)

type objectiveFixture struct {
	goal        *codex.Goal
	reads       int
	writes      []codex.GoalSetParams
	writeError  error
	beforeWrite func()
}

func (f *objectiveFixture) GetGoal(context.Context, string) (*codex.Goal, error) {
	f.reads++
	if f.goal == nil {
		return nil, nil
	}
	copy := *f.goal
	return &copy, nil
}
func (f *objectiveFixture) SetGoal(_ context.Context, thread string, p codex.GoalSetParams) (codex.Goal, error) {
	f.writes = append(f.writes, p)
	if f.beforeWrite != nil {
		f.beforeWrite()
	}
	if p.Status != nil || p.TokenBudget.Present || p.Origin != codex.GoalOriginAutomatic || p.Objective == nil || thread != f.goal.ThreadID {
		return codex.Goal{}, errors.New("maintenance broadened a native amendment")
	}
	f.goal.Objective = *p.Objective
	return *f.goal, f.writeError
}

func objectiveGoal() *codex.Goal {
	budget := int64(900)
	return &codex.Goal{ThreadID: "native", Objective: "Original task", Status: codex.GoalActive, TokenBudget: &budget, TokensUsed: 300, TimeUsedSeconds: 10, CreatedAt: 10, UpdatedAt: 11}
}

func TestGoalMaintenanceDoesNotUndoConcurrentPauseOrResetAccounting(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal()}
	f.beforeWrite = func() { f.goal.Status = codex.GoalPaused }
	result, err := MaintainGoalObjective(context.Background(), f, "native", "Task with follow-up bug", func() error { return nil })
	if err != nil || len(f.writes) != 1 || result.Status != codex.GoalPaused || result.TokensUsed != 300 || result.TimeUsedSeconds != 10 || result.CreatedAt != 10 || result.TokenBudget == nil || *result.TokenBudget != 900 {
		t.Fatalf("amendment changed status/accounting: %+v %v", result, err)
	}
}

func TestGoalMaintenanceRejectsInactiveAndDisabledScopes(t *testing.T) {
	for _, status := range []codex.GoalStatus{codex.GoalPaused, codex.GoalBlocked, codex.GoalUsageLimited, codex.GoalBudgetLimited, codex.GoalComplete} {
		f := &objectiveFixture{goal: objectiveGoal()}
		f.goal.Status = status
		if _, err := MaintainGoalObjective(context.Background(), f, "native", "Follow-up", func() error { return nil }); err == nil || len(f.writes) != 0 {
			t.Fatalf("inactive goal was amended: %s %v", status, err)
		}
	}
	f := &objectiveFixture{goal: objectiveGoal()}
	checks := 0
	_, err := MaintainGoalObjective(context.Background(), f, "native", "Follow-up", func() error {
		checks++
		if checks == 2 {
			return errors.New("setting disabled after read")
		}
		return nil
	})
	if err == nil || len(f.writes) != 0 {
		t.Fatal("revoked preference admitted a native write")
	}
}

func TestGoalMaintenanceUnknownWriteOnlyReadsCurrentState(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal(), writeError: codex.ErrGoalOutcomeUnknown}
	result, err := MaintainGoalObjective(context.Background(), f, "native", "Follow-up", func() error { return nil })
	if !errors.Is(err, codex.ErrGoalOutcomeUnknown) || len(f.writes) != 1 || f.reads != 2 || result.Objective != "Follow-up" {
		t.Fatalf("unknown write was retried or called success: writes=%d reads=%d result=%+v err=%v", len(f.writes), f.reads, result, err)
	}
}

package workspacecodex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
)

type objectiveFixture struct {
	goal        *codex.Goal
	reads       int
	writes      []codex.GoalSetParams
	writeError  error
	beforeWrite func()
	beforeRead  func(int)
}

func (f *objectiveFixture) GetGoal(context.Context, string) (*codex.Goal, error) {
	f.reads++
	if f.beforeRead != nil {
		f.beforeRead(f.reads)
	}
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

func reconcileRequest(goal *codex.Goal, action, objective string) GoalReconciliation {
	return GoalReconciliation{Action: action, ExpectedObjective: goal.Objective, ExpectedCreatedAt: goal.CreatedAt, ExpectedStatus: goal.Status, Objective: objective}
}

func TestGoalMaintenanceDoesNotUndoConcurrentPauseOrResetAccounting(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal()}
	f.beforeWrite = func() { f.goal.Status = codex.GoalPaused }
	reconciled, err := MaintainGoalObjective(context.Background(), f, "native", reconcileRequest(f.goal, "extend", "Task with follow-up bug"), func() error { return nil })
	result := reconciled.Goal
	if err != nil || len(f.writes) != 1 || result.Status != codex.GoalPaused || result.TokensUsed != 300 || result.TimeUsedSeconds != 10 || result.CreatedAt != 10 || result.TokenBudget == nil || *result.TokenBudget != 900 {
		t.Fatalf("amendment changed status/accounting: %+v %v", result, err)
	}
}

func TestGoalMaintenanceRejectsInactiveAndDisabledScopes(t *testing.T) {
	for _, status := range []codex.GoalStatus{codex.GoalPaused, codex.GoalBlocked, codex.GoalUsageLimited, codex.GoalBudgetLimited, codex.GoalComplete} {
		f := &objectiveFixture{goal: objectiveGoal()}
		f.goal.Status = status
		request := reconcileRequest(f.goal, "extend", "Follow-up")
		if status == codex.GoalComplete {
			request.ExpectedStatus = codex.GoalActive // Completion cannot silently become a proposal.
		}
		if _, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error { return nil }); err == nil || len(f.writes) != 0 {
			t.Fatalf("inactive goal was amended: %s %v", status, err)
		}
	}
	f := &objectiveFixture{goal: objectiveGoal()}
	checks := 0
	_, err := MaintainGoalObjective(context.Background(), f, "native", reconcileRequest(f.goal, "extend", "Follow-up"), func() error {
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
	result, err := MaintainGoalObjective(context.Background(), f, "native", reconcileRequest(f.goal, "revise", "Follow-up"), func() error { return nil })
	if !errors.Is(err, codex.ErrGoalOutcomeUnknown) || len(f.writes) != 1 || f.reads != 3 || result.Goal.Objective != "Follow-up" || result.Outcome != "" {
		t.Fatalf("unknown write was retried or called success: writes=%d reads=%d result=%+v err=%v", len(f.writes), f.reads, result, err)
	}
}

func TestGoalMaintenanceReconcilesActiveAndCompletedFollowups(t *testing.T) {
	for _, status := range []codex.GoalStatus{codex.GoalActive, codex.GoalComplete} {
		for _, action := range []string{"extend", "revise"} {
			t.Run(string(status)+"/"+action, func(t *testing.T) {
				f := &objectiveFixture{goal: objectiveGoal()}
				f.goal.Status = status
				before := *f.goal
				request := reconcileRequest(f.goal, action, "  Add keyboard support.  ")
				result, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error { return nil })
				want := "Add keyboard support."
				if action == "extend" {
					want = before.Objective + goalExtensionDelimiter + want
				}
				if err != nil || result.ReconciledObjective != want || f.reads != 2 {
					t.Fatal(result, err, f.reads)
				}
				if status == codex.GoalComplete {
					if result.Outcome != "successor_proposal" || len(f.writes) != 0 || result.Goal != before || *f.goal != before {
						t.Fatal("proposal changed completed native state", result, f.writes)
					}
				} else if result.Outcome != "applied" || len(f.writes) != 1 || result.Goal.Objective != want {
					t.Fatal("active reconciliation not applied", result, f.writes)
				}
			})
		}
	}
}

func TestGoalMaintenanceSameRevisionDoesNotWriteOrProposeWork(t *testing.T) {
	for _, status := range []codex.GoalStatus{codex.GoalActive, codex.GoalComplete} {
		f := &objectiveFixture{goal: objectiveGoal()}
		f.goal.Status = status
		result, err := MaintainGoalObjective(context.Background(), f, "native", reconcileRequest(f.goal, "revise", f.goal.Objective), func() error { return nil })
		if err != nil || result.Outcome != "unchanged" || len(f.writes) != 0 || f.reads != 2 {
			t.Fatal(result, err, f.writes)
		}
	}
}

func TestGoalMaintenanceStaleObjectiveCreationOrStatusNeverWrites(t *testing.T) {
	for _, when := range []int{1, 2} {
		for _, field := range []string{"objective", "createdAt", "status"} {
			f := &objectiveFixture{goal: objectiveGoal()}
			request := reconcileRequest(f.goal, "extend", "Follow-up")
			checks := 0
			result, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error {
				checks++
				if checks == when {
					switch field {
					case "objective":
						f.goal.Objective = "Current user correction"
					case "createdAt":
						f.goal.CreatedAt++
					case "status":
						f.goal.Status = codex.GoalComplete
					}
				}
				return nil
			})
			if !errors.Is(err, ErrGoalReconciliationConflict) || len(f.writes) != 0 || result.Goal != *f.goal || result.Outcome != "" {
				t.Fatal("stale goal accepted or freshest goal omitted", when, field, result, err)
			}
		}
	}
	// An expected completed goal must not become an active amendment after a race.
	f := &objectiveFixture{goal: objectiveGoal()}
	f.goal.Status = codex.GoalComplete
	request := reconcileRequest(f.goal, "extend", "Next part")
	f.beforeRead = func(n int) {
		if n == 2 {
			f.goal.Status = codex.GoalActive
		}
	}
	if result, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error { return nil }); !errors.Is(err, ErrGoalReconciliationConflict) || len(f.writes) != 0 || result.Outcome != "" {
		t.Fatal("completed proposal became an active write", result, err)
	}
}

func TestGoalMaintenanceAllowsAccountingAndBudgetDrift(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal()}
	request := reconcileRequest(f.goal, "extend", "Follow-up")
	f.beforeRead = func(n int) {
		if n == 2 {
			f.goal.TokensUsed++
			f.goal.TimeUsedSeconds++
			f.goal.UpdatedAt++
			budget := int64(950)
			f.goal.TokenBudget = &budget
		}
	}
	result, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error { return nil })
	if err != nil || len(f.writes) != 1 || result.Goal.TokensUsed != 301 || *result.Goal.TokenBudget != 950 || f.writes[0].TokenBudget.Present || f.writes[0].Status != nil {
		t.Fatal("accounting drift became a conflict or was overwritten", result, err)
	}
}

func TestGoalMaintenanceExtensionCapacity(t *testing.T) {
	const prefix = "Original scope | Additional requirements: Existing requirement. "
	const addition = "Sleep before poll"
	for _, tc := range []struct {
		name       string
		length     int
		status     codex.GoalStatus
		wantLength int
		outcome    string
		writes     int
	}{
		{"reported", 3975, codex.GoalActive, 3993, "applied", 1},
		{"active at limit", 3982, codex.GoalActive, 4000, "applied", 1},
		{"complete at limit", 3982, codex.GoalComplete, 4000, "successor_proposal", 0},
		{"active overflow", 3983, codex.GoalActive, 4001, "", 0},
		{"complete overflow", 3983, codex.GoalComplete, 4001, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &objectiveFixture{goal: objectiveGoal()}
			f.goal.Status = tc.status
			f.goal.Objective = prefix + strings.Repeat("界", tc.length-len(prefix))
			before := *f.goal
			want := before.Objective + "\n" + addition
			if utf8.RuneCountInString(want) != tc.wantLength || len(want) <= 4000 {
				t.Fatal("fixture does not exercise the Unicode scalar boundary")
			}
			result, err := MaintainGoalObjective(t.Context(), f, "native",
				reconcileRequest(f.goal, "extend", "  "+addition+"  "), func() error { return nil })
			if tc.wantLength > 4000 {
				if !errors.Is(err, ErrGoalObjectiveTooLong) || len(f.writes) != 0 || f.reads != 1 ||
					*f.goal != before || result.Goal != before || result.Outcome != "" || result.ReconciledObjective != "" {
					t.Fatal("overflow did not leave the original goal intact")
				}
				return
			}
			if err != nil || f.reads != 2 || len(f.writes) != tc.writes || result.Outcome != tc.outcome || result.ReconciledObjective != want {
				t.Fatalf("extension failed at %d scalars: outcome=%q writes=%d error=%v", tc.wantLength, result.Outcome, len(f.writes), err)
			}
			if tc.writes == 1 {
				before.Objective = want
			}
			if *f.goal != before || result.Goal != before {
				t.Fatal("extension changed native status or accounting")
			}
		})
	}
}

func TestGoalMaintenanceOverflowThenFreshRevision(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal()}
	// Repeated wording approaches the native limit while stating one requirement.
	f.goal.Objective = strings.Repeat("Use the existing verification. ", 129)
	before := *f.goal
	extend := reconcileRequest(f.goal, "extend", "Wait for the operator decision before retrying.")
	allow := func() error { return nil }
	if _, err := MaintainGoalObjective(t.Context(), f, "native", extend, allow); !errors.Is(err, ErrGoalObjectiveTooLong) || len(f.writes) != 0 || *f.goal != before {
		t.Fatal("overflow changed the goal", err)
	}
	revised := "Use the existing verification. Wait for the operator decision before retrying."
	fresh := reconcileRequest(f.goal, "revise", revised)
	f.goal.CreatedAt++
	if _, err := MaintainGoalObjective(t.Context(), f, "native", fresh, allow); !errors.Is(err, ErrGoalReconciliationConflict) || len(f.writes) != 0 {
		t.Fatal("revision accepted a changed goal", err)
	}
	fresh = reconcileRequest(f.goal, "revise", revised)
	before = *f.goal
	before.Objective = revised
	result, err := MaintainGoalObjective(t.Context(), f, "native", fresh, allow)
	if err != nil || len(f.writes) != 1 || result.Outcome != "applied" || result.Goal != before || *f.goal != before {
		t.Fatalf("fresh lossless revision failed: outcome=%q writes=%d error=%v", result.Outcome, len(f.writes), err)
	}
}

func TestGoalMaintenanceRejectsMissingGoal(t *testing.T) {
	f := &objectiveFixture{goal: objectiveGoal()}
	request := reconcileRequest(f.goal, "revise", "Explicit replacement")
	f.goal = nil
	if _, err := MaintainGoalObjective(context.Background(), f, "native", request, func() error { return nil }); err == nil || len(f.writes) != 0 {
		t.Fatal("missing goal acquired a mutation", err)
	}
}

package web

import (
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestProtectedStopGoalExecutionMatrix(t *testing.T) {
	for _, choice := range []bool{false, true} {
		for _, optedIn := range []bool{false, true} {
			var lead sessionlaunch.LeadCustody
			lead.Spec.Worker.AllowPrimarySelection = choice
			lead.Spec.Worker.GoalPolicyV1 = optedIn
			for _, phase := range []sessionview.GoalPolicyPhase{sessionview.GoalPolicyHeld, sessionview.GoalPolicyInstalled, sessionview.GoalPolicyActive} {
				var state sessionview.State
				if optedIn {
					state.GoalPolicy = sessionview.ManagedGoalPolicy{Selectable: choice, Phase: phase, Enabled: true}
				} else {
					state.ManagedNewOffV1, state.ManagedNewSelectV1 = !choice, choice
				}
				if !snajpagentStopExecution(lead, state) {
					t.Fatalf("refused exact selectable=%t goal=%t phase=%s", choice, optedIn, phase)
				}
				crossed := state
				crossed.GoalPolicy.Selectable = !choice
				crossed.ManagedNewOffV1, crossed.ManagedNewSelectV1 = state.ManagedNewSelectV1, state.ManagedNewOffV1
				if snajpagentStopExecution(lead, crossed) {
					t.Fatalf("accepted crossed frozen selection: %+v", crossed)
				}
				lead.Spec.Worker.GoalPolicyV1 = !optedIn
				if snajpagentStopExecution(lead, state) {
					t.Fatalf("admitted missing or extra GoalPolicy marker: %+v", state)
				}
				lead.Spec.Worker.GoalPolicyV1 = optedIn
			}
		}
	}
}

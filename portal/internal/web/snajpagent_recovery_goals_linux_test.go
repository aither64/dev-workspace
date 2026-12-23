package web

import (
	"slices"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentRecoveryGoalPolicyRestoresOnlyTheSavedSetting(t *testing.T) {
	held := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld}
	for _, test := range []struct {
		name    string
		current sessionview.ManagedGoalPolicy
		enabled bool
		want    []sessionview.GoalAction
		held    bool
	}{
		{"enabled at boundary", held, true, []sessionview.GoalAction{sessionview.GoalHoldPolicy, sessionview.GoalInstall, sessionview.GoalActivate}, false},
		{"disabled at boundary", held, false, []sessionview.GoalAction{sessionview.GoalHoldPolicy, sessionview.GoalInstall, sessionview.GoalActivate}, false},
		{"hold committed", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld, Generation: 1, Enabled: true}, true,
			[]sessionview.GoalAction{sessionview.GoalInstall, sessionview.GoalActivate}, false},
		{"install committed", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyInstalled, Generation: 1}, false,
			[]sessionview.GoalAction{sessionview.GoalActivate}, false},
		{"already active", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Generation: 1}, false, nil, false},
		{"scope drift", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld, Generation: 1, Enabled: true}, false, nil, true},
		{"selectable owner", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld, Selectable: true}, false, nil, true},
		{"no initial proof", sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive}, false, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := recoveryGoalPolicyActions(test.current, test.enabled)
			if (err != nil) != test.held || !slices.Equal(got, test.want) {
				t.Fatalf("policy sequence: %v, %v", got, err)
			}
		})
	}
}

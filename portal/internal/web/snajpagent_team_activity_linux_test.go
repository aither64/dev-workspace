//go:build linux

package web

import (
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentTeamObservedMetricsRequireExactProof(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: "lead"}
	state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"}
	latest := &snajpagentHistoryTiming{
		owner: owner, bound: history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
		turn:     history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
		activity: history.TurnActivity{TurnID: "turn", Messages: 0, ToolCalls: 2},
	}
	working := backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200}
	observed := snajpagentTeamObservedMetrics(working, owner, state, latest)
	if observed.Sent == nil || *observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 || observed.Idle != nil {
		t.Fatalf("exact open-turn sample was not preserved: %+v", observed)
	}
	advanced := state
	advanced.Sequence++
	advanced.End++
	for _, sample := range []struct {
		owner ownerlaunch.Owner
		state sessionview.State
	}{
		{owner: owner, state: advanced},
		{owner: ownerlaunch.Owner{SessionID: "peer"}, state: state},
	} {
		observed = snajpagentTeamObservedMetrics(working, sample.owner, sample.state, latest)
		if observed.Sent != nil || observed.Tools != nil || observed.Idle != nil {
			t.Fatalf("wrong owner or boundary supplied metrics: %+v", observed)
		}
	}
	state.Active, state.ActiveTurnID = false, ""
	latest.turn.CompletedAtMS = 150
	idle := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 200}
	observed = snajpagentTeamObservedMetrics(idle, owner, state, latest)
	if observed.Idle == nil || *observed.Idle != 50 || observed.Sent != nil || observed.Tools != nil {
		t.Fatalf("idle interval was not separated from open-turn counts: %+v", observed)
	}
}

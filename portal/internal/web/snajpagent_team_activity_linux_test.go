//go:build linux

package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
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
	if observed.Sent == nil || *observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 || observed.Idle != nil || observed.Turn != "current" {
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
	if observed.Idle == nil || *observed.Idle != 50 || observed.Turn != "last" || observed.Sent == nil ||
		*observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 {
		t.Fatalf("idle interval or last-turn counts were lost: %+v", observed)
	}
	goals := idle
	goals.CurrentState = "goals_active"
	observed = snajpagentTeamObservedMetrics(goals, owner, state, latest)
	if observed.Idle != nil || observed.Turn != "last" || observed.Tools == nil {
		t.Fatalf("a closed turn with active goals lost its counts or was called idle: %+v", observed)
	}
	latest.activity.TurnID = "other"
	observed = snajpagentTeamObservedMetrics(idle, owner, state, latest)
	if observed.Idle == nil || observed.Turn != "" || observed.Sent != nil || observed.Tools != nil {
		t.Fatalf("unmatched closed-turn counts were shown: %+v", observed)
	}
}

func TestSnajpagentTeamTimingCacheRotatesAndReusesExactCut(t *testing.T) {
	const revision = 4
	var cache snajpagentTeamTimingCache
	ready := &teamruntime.SnajpagentReadyMember{Startup: &sessionview.StartupAnchor{}}
	state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut"}
	rows := []teamActivity{{Address: "lead"}, {Address: "implementer0", Observed: &teamObservedMetrics{}},
		{Address: "implementer1", Observed: &teamObservedMetrics{}}}
	seats := []snajpagentTeamSeatObservation{{}, {ready: ready, state: state}, {ready: ready, state: state}}
	if cache.begin(revision, rows, seats) != 1 || cache.begin(revision, rows, seats) != -1 {
		t.Fatal("first miss did not reserve the only optional read")
	}
	cache.end() // The first seat timed out. The next poll starts after it.
	if cache.begin(revision, rows, seats) != 2 {
		t.Fatal("second seat was skipped after the first timed out")
	}
	cache.remember(revision, rows[2].Address, snajpagentHistoryTiming{bound: snajpagentTeamStateCut(state)})
	cache.end()
	if cache.begin(revision, rows, seats) != 1 {
		t.Fatal("third poll did not wrap to the unsampled seat")
	}
	cache.remember(revision, rows[1].Address, snajpagentHistoryTiming{bound: snajpagentTeamStateCut(state)})
	cache.end()
	if cache.begin(revision, rows, seats) != -1 {
		t.Fatal("unchanged exact cuts caused another read")
	}
	seats[2].state.Sequence++
	seats[2].state.End++
	if cache.begin(revision, rows, seats) != 2 || cache.load(revision+1, rows[2].Address) != nil {
		t.Fatal("changed cut was skipped or a different roster inherited a sample")
	}
}

func TestSnajpagentTeamTimingReadsOnlyExactNewestMetadata(t *testing.T) {
	for _, result := range []string{"observed", "changed cut", "denied", "timeout"} {
		t.Run(result, func(t *testing.T) {
			ref := agentbackend.ConversationRef{Member: "implementer0", NativeID: "cold-seat"}
			seat := snajpagentTeamSeatObservation{
				owner:    ownerlaunch.Owner{SessionID: ref.NativeID},
				state:    sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"},
				snapshot: backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200},
			}
			cut := snajpagentTeamStateCut(seat.state)
			reads, checked := 0, 0
			source := protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
				reads++
				if req.Target != ref || req.Watermark != cut || req.Before != cut.Sequence+1 || !req.Timing || !req.Activity {
					t.Fatalf("unexpected optional read: %+v", req)
				}
				if result == "timeout" {
					return history.NativePage{}, context.DeadlineExceeded
				}
				page := history.NativePage{Target: ref, Watermark: cut,
					Rows:     []history.Row{{Role: "assistant", Text: "fixture row must stay private"}},
					Timing:   history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
					Activity: history.TurnActivity{TurnID: "turn", Messages: 2, ToolCalls: 7}}
				if result == "changed cut" {
					page.Watermark.Sequence++
				}
				return page, nil
			})
			timing, err := readSnajpagentTeamTimingPage(t.Context(), source, ref, seat, func(context.Context) error {
				checked++
				if result == "denied" {
					return history.ErrSourceLost
				}
				return nil
			})
			metrics := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, &timing)
			if reads != 1 || metrics.CurrentState != "working" {
				t.Fatalf("optional read displaced status or repeated: %+v, %d", metrics, reads)
			}
			if result == "observed" {
				if err != nil || checked != 1 || metrics.Sent == nil || *metrics.Sent != 2 || metrics.Tools == nil || *metrics.Tools != 7 {
					t.Fatalf("cold-seat metrics not proved: %+v, %v", metrics, err)
				}
				wire, err := json.Marshal(metrics)
				if err != nil || strings.Contains(string(wire), "fixture row") || strings.Contains(string(wire), ref.NativeID) {
					t.Fatal("private History fields reached Team metrics")
				}
			} else if err == nil || metrics.Sent != nil || metrics.Tools != nil || metrics.Turn != "" {
				t.Fatalf("unproved optional read produced metrics: %+v, %v", metrics, err)
			}
		})
	}
}

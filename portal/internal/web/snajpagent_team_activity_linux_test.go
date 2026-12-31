//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	observed := snajpagentTeamObservedMetrics(working, owner, state, latest, true)
	if observed.Sent == nil || *observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 || observed.Idle != nil ||
		observed.Turn != "current" || observed.Sampled || observed.StartedAtMS != 100 {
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
		observed = snajpagentTeamObservedMetrics(working, sample.owner, sample.state, latest, false)
		if observed.Sent != nil || observed.Tools != nil || observed.Idle != nil {
			t.Fatalf("wrong owner or boundary supplied metrics: %+v", observed)
		}
	}
	latest.observedAt, latest.activeTurn = time.UnixMilli(working.ObservedAtMS), state.ActiveTurnID
	observed = snajpagentTeamObservedMetrics(working, owner, advanced, latest, true)
	if !observed.Sampled || observed.Turn != "current" || observed.Sent == nil || *observed.Sent != 0 ||
		observed.Tools == nil || *observed.Tools != 2 || observed.StartedAtMS != 100 {
		t.Fatalf("same open turn did not retain qualified recent metrics: %+v", observed)
	}
	expired := working
	expired.ObservedAtMS += snajpagentTurnCountsMaxAge.Milliseconds() + 1
	changedTurn := advanced
	changedTurn.ActiveTurnID = "next"
	for _, sample := range []struct {
		snapshot backend.ActivitySnapshot
		state    sessionview.State
		owner    ownerlaunch.Owner
	}{
		{expired, advanced, owner},
		{working, changedTurn, owner},
		{working, advanced, ownerlaunch.Owner{SessionID: "replacement"}},
	} {
		observed = snajpagentTeamObservedMetrics(sample.snapshot, sample.owner, sample.state, latest, true)
		if observed.Sampled || observed.Sent != nil || observed.Tools != nil || observed.StartedAtMS != 0 {
			t.Fatalf("unproved sampled metrics: %+v", observed)
		}
	}
	startOnly := *latest
	startOnly.activity = history.TurnActivity{}
	observed = snajpagentTeamObservedMetrics(working, owner, state, &startOnly, true)
	if observed.StartedAtMS != 100 || observed.Sent != nil || observed.Sampled {
		t.Fatalf("proved start disappeared with unproved counts: %+v", observed)
	}
	observed = snajpagentTeamObservedMetrics(working, owner, advanced, &startOnly, true)
	if observed.StartedAtMS != 100 || observed.Sent != nil || observed.Sampled {
		t.Fatal("proved open-turn start disappeared on a same-turn append")
	}
	state.Active, state.ActiveTurnID = false, ""
	latest.turn.CompletedAtMS = 150
	idle := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 200}
	observed = snajpagentTeamObservedMetrics(idle, owner, state, latest, true)
	if observed.Idle == nil || *observed.Idle != 50 || observed.Turn != "last" || observed.Sent == nil ||
		*observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 || observed.Sampled || observed.StartedAtMS != 0 {
		t.Fatalf("idle interval or last-turn counts were lost: %+v", observed)
	}
	goals := idle
	goals.CurrentState = "goals_active"
	observed = snajpagentTeamObservedMetrics(goals, owner, state, latest, true)
	if observed.Idle != nil || observed.Turn != "last" || observed.Tools == nil {
		t.Fatalf("a closed turn with active goals lost its counts or was called idle: %+v", observed)
	}
	latest.activity.TurnID = "other"
	observed = snajpagentTeamObservedMetrics(idle, owner, state, latest, true)
	if observed.Idle == nil || observed.Turn != "" || observed.Sent != nil || observed.Tools != nil {
		t.Fatalf("unmatched closed-turn counts were shown: %+v", observed)
	}
}

func TestSnajpagentSelectedMemberTimingReachesTeam(t *testing.T) {
	for _, step := range []struct {
		name                               string
		open, counts, warmMember, warmTeam bool
		advancing, expired, failedFlush    bool
		agedEmpty                          bool
	}{
		{name: "cold open", open: true, counts: true},
		{name: "cold closed", counts: true},
		{name: "exact open pair", open: true, counts: true, warmTeam: true},
		{name: "exact closed pair", counts: true, warmTeam: true},
		{name: "exact start only", open: true, warmTeam: true},
		{name: "sampled open", open: true, counts: true, warmTeam: true, advancing: true},
		{name: "expired open", open: true, counts: true, warmTeam: true, advancing: true, expired: true},
		{name: "fill open start", open: true, counts: true, warmMember: true},
		{name: "fresh start after aged empty", open: true, warmMember: true, agedEmpty: true, advancing: true},
		{name: "expiry after fresh start", open: true, warmMember: true, agedEmpty: true, advancing: true, expired: true},
		{name: "fill closed counts", counts: true, warmMember: true},
		{name: "failed flush", open: true, counts: true, warmMember: true, failedFlush: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			const address = "implementer0"
			member := teamruntime.SnajpagentRosterMember{
				Selection: teamruntime.MemberSpec{Address: address},
				Ready:     &teamruntime.SnajpagentRosterReady{SessionID: "member0"},
			}
			roster := &teamruntime.SnajpagentRoster{Revision: 4, Members: []teamruntime.SnajpagentRosterMember{member}}
			op := &SnajpagentTeamScope{Roster: roster}
			op.Custody.Owner.InstanceID = "lead-instance"
			grant := &snajpagentHistoryGrant{ctx: ctx}
			server := &Server{snajpagentHistory: &snajpagentHistoryRuntime{
				grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{op.config.Scope: grant},
			}}
			scope := server.snajpagentTeamMemberScope(roster, member, op.Custody.Owner.InstanceID)
			owner := ownerlaunch.Owner{SessionID: member.Ready.SessionID}
			state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut"}
			snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 500}
			turn := history.TurnTiming{TurnID: "turn", StartedAtMS: 100, CompletedAtMS: 200}
			if step.open {
				state.Active, state.ActiveTurnID = true, turn.TurnID
				snapshot.CurrentState, snapshot.CurrentTurnID = "working", turn.TurnID
				turn.CompletedAtMS = 0
			}
			empty := snajpagentHistoryTiming{owner: owner, bound: snajpagentTeamStateCut(state),
				activeTurn: state.ActiveTurnID, observedAt: time.UnixMilli(300)}
			public := snajpagentPublicHistoryReader{executable: "/public-reader"}
			proof := snajpagentMemberHistoryProof{display: public, files: snajpagentPublicHistoryFiles{configPath: "fixture"}}
			if step.warmMember {
				grant.memberTiming.selectDisplay(roster.Revision, scope, public)
				grant.memberTiming.remember(roster.Revision, scope, snajpagentMemberHistorySample{timing: &empty, proof: proof})
			}
			sample := empty
			sample.turn, sample.observedAt = turn, time.UnixMilli(400)
			if step.agedEmpty {
				sample.observedAt = empty.observedAt.Add(snajpagentTurnCountsMaxAge + time.Second)
				snapshot.ObservedAtMS = sample.observedAt.UnixMilli() + 100
			}
			if step.counts {
				sample.activity = history.TurnActivity{TurnID: turn.TurnID, ToolCalls: 2}
			}
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: scope, Status: "unknown"}}
			projection := &snajpagentMemberProjection{revision: roster.Revision, reader: public}
			publish := func(w http.ResponseWriter) {
				server.publishSnajpagentMemberPage(ctx, w, grant, address, page, context.Context.Err, nil, func() {
					grant.memberTiming.remember(roster.Revision, scope, snajpagentMemberHistorySample{timing: &sample, proof: proof})
				}, projection)
			}
			if step.failedFlush {
				func() {
					defer func() {
						if recover() != http.ErrAbortHandler {
							t.Error("failed flush did not abort publication")
						}
					}()
					publish(&snajpagentTimingFailedFlush{w})
				}()
				if got := grant.memberTiming.load(roster.Revision, scope); got.timing != &empty {
					t.Fatal("failed flush added new timing")
				}
				return
			}
			publish(w)
			if w.Code != http.StatusOK || w.flushes != 1 || w.Header().Get(snajpagentPublicHistoryHeader) != snajpagentPublicHistoryVersion {
				t.Fatal("qualified selected Newest did not flush")
			}

			// The selected Activity path uses the published sample before Team's cache preference.
			selected := grant.memberTiming.load(roster.Revision, scope)
			selectedActivity := snapshot
			counts := selected.timing.apply(&selectedActivity, owner, state, selected.proof.matchesSelection(selected.display))
			if step.open && (selectedActivity.StartedAtMS != 100 || (counts == snajpagentTurnCountsExact) != step.counts) ||
				!step.open && selectedActivity.StateSinceMS != 200 {
				t.Error("published timing did not reach selected Activity")
			}
			if step.advancing {
				state.Sequence, state.End, state.SHA256 = 5, 12, "later cut"
			}
			if step.expired {
				snapshot.ObservedAtMS += snajpagentTurnCountsMaxAge.Milliseconds()
			}
			if step.warmTeam {
				emptyTeam := empty
				emptyTeam.bound = snajpagentTeamStateCut(state)
				grant.teamTiming.remember(roster.Revision, address, emptyTeam)
			}
			seat := snajpagentTeamSeatObservation{snapshot: snapshot, owner: owner, state: state}
			timing, allowSampled, check := server.snajpagentTeamSeatTiming(op, grant, address, seat)
			observed := snajpagentTeamObservedMetrics(snapshot, owner, state, timing, allowSampled)
			if check == nil {
				t.Error("selected sample lost its final source recheck")
			} else {
				rows := []teamActivity{{Address: address, State: "ready", Observed: observed}}
				cached := []snajpagentTeamCachedTiming{{index: 0, seat: seat, timing: timing, checkSource: check}}
				reply := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				server.publishSnajpagentTeamActivity(ctx, reply, "scope", roster.Revision, rows, context.Context.Err, nil, cached, nil)
				var result struct{ Members []teamActivity }
				if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil || len(result.Members) != 1 {
					t.Fatal("Team did not publish")
				}
				observed = result.Members[0].Observed
			}
			if observed.CurrentState != snapshot.CurrentState || (observed.StartedAtMS == 100) != (step.open && !step.expired) {
				t.Error("Team lost the current state or open start")
			}
			if step.counts && !step.expired {
				wantTurn := "last"
				if step.open {
					wantTurn = "current"
				}
				if observed.Sent == nil || *observed.Sent != 0 || observed.Tools == nil || *observed.Tools != 2 ||
					observed.Turn != wantTurn || observed.Sampled != step.advancing {
					t.Fatal("Team lost the proved count pair or its exact/sampled classification")
				}
			} else if observed.Sent != nil || observed.Tools != nil || observed.Turn != "" || observed.Sampled {
				t.Fatal("Team supplied counts without a current proof")
			}
		})
	}
}

type snajpagentTimingFailedFlush struct{ *protectedHistoryResponse }

func (*snajpagentTimingFailedFlush) FlushError() error { return errors.New("fixture flush failure") }

func TestSnajpagentTeamTimingKeepsLeadExactAcrossSourceSwitch(t *testing.T) {
	op := &SnajpagentTeamScope{}
	grant := &snajpagentHistoryGrant{ctx: t.Context()}
	server := &Server{snajpagentHistory: &snajpagentHistoryRuntime{
		grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{op.config.Scope: grant},
	}}
	seat := snajpagentTeamSeatObservation{
		owner:    ownerlaunch.Owner{SessionID: "lead"},
		state:    sessionview.State{Sequence: 3, End: 8, SHA256: "public cut", Active: true, ActiveTurnID: "turn"},
		snapshot: backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200},
	}
	grant.publicReader.Store(&snajpagentPublicHistoryReader{executable: "fixture public reader"})
	public := &snajpagentHistoryTiming{
		owner: seat.owner, bound: snajpagentTeamStateCut(seat.state),
		turn:       history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
		activity:   history.TurnActivity{TurnID: "turn", Messages: 2},
		activeTurn: "turn", observedAt: time.UnixMilli(150),
	}
	grant.rememberHistoryTiming(public)
	metrics := func() *teamObservedMetrics {
		timing, allowSampled, _ := server.snajpagentTeamSeatTiming(op, grant, "lead", seat)
		return snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, timing, allowSampled)
	}
	if got := metrics(); got.Sampled || got.StartedAtMS != 100 || got.Sent == nil || *got.Sent != 2 {
		t.Fatal("exact warm public lead timing was lost")
	}

	seat.state.Sequence, seat.state.End, seat.state.SHA256 = 4, 10, "strict cut"
	grant.publicReader.Store(snajpagentStrictHistorySelection)
	if got := metrics(); got.Sampled || got.StartedAtMS != 0 || got.Sent != nil || got.Tools != nil || got.CurrentState != "working" {
		t.Fatal("the old public lead prefix supplied metrics before strict timing publication")
	}
	strict := *public
	strict.bound = snajpagentTeamStateCut(seat.state)
	strict.activity.Messages = 3
	grant.rememberHistoryTiming(&strict)
	if got := metrics(); got.Sampled || got.StartedAtMS != 100 || got.Sent == nil || *got.Sent != 3 {
		t.Fatal("the exact replacement did not restore lead metrics")
	}
}

func TestSnajpagentTeamTimingCacheRotatesAndReusesExactCut(t *testing.T) {
	const revision = 4
	var cache snajpagentTeamTimingCache
	ready := &teamruntime.SnajpagentReadyMember{Startup: &sessionview.StartupAnchor{}}
	state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut"}
	rows, seats := make([]teamActivity, 8), make([]snajpagentTeamSeatObservation, 8)
	rows[0] = teamActivity{Address: "lead", Observed: &teamObservedMetrics{}}
	for index := 1; index < len(seats); index++ {
		rows[index] = teamActivity{Address: "worker" + strconv.Itoa(index)}
		seats[index] = snajpagentTeamSeatObservation{ready: ready, state: state,
			owner:    ownerlaunch.Owner{SessionID: rows[index].Address},
			snapshot: backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 200}}
	}
	seats[7].snapshot.CurrentState, seats[7].snapshot.CurrentTurnID = "working", "turn"
	seats[7].state.Active, seats[7].state.ActiveTurnID = true, "turn"
	for poll, want := range [][]int{{1, 2, 3, 7}, {4, 5, 6}, nil} {
		for index, seat := range seats[1:] {
			row := &rows[index+1]
			row.Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, cache.load(revision, row.Address), false)
		}
		selected := cache.begin(revision, rows, seats, false)
		if !slices.Equal(selected, want) || len(cache.begin(revision, rows, seats, false)) != 0 {
			t.Fatalf("selected optional seats %v, want %v with no concurrent batch", selected, want)
		}
		var pending []snajpagentTeamTimingPublication
		for _, index := range selected {
			seat := seats[index]
			timing := snajpagentHistoryTiming{owner: seat.owner, bound: snajpagentTeamStateCut(seat.state),
				turn:     history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
				activity: history.TurnActivity{TurnID: "turn", Messages: index}}
			if !seat.state.Active {
				timing.turn.CompletedAtMS = 150
			}
			pending = append(pending, snajpagentTeamTimingPublication{index: index,
				timing: timing, cache: &cache, observe: func() (snajpagentTeamSeatObservation, error) { return seat, nil }})
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		new(Server).publishSnajpagentTeamActivity(ctx, response, "scope", revision, rows, func(context.Context) error { return nil }, pending, nil, nil)
		cancel()
		cache.end()
		if response.Code != http.StatusOK || response.flushes != 1 {
			t.Fatalf("poll %d did not publish its Team reply", poll+1)
		}
		var observed int
		for _, row := range rows[1:] {
			if row.Observed.Sent != nil {
				observed++
			}
		}
		if want := []int{4, 7, 7}[poll]; observed != want {
			t.Fatalf("poll %d proved %d seats, want %d", poll+1, observed, want)
		}
	}
	// A proved empty cut also suppresses repeat work while unchanged.
	cache.remember(revision, rows[1].Address, snajpagentHistoryTiming{owner: seats[1].owner, bound: snajpagentTeamStateCut(state)})
	rows[1].Observed.Sent = nil
	seats[2].state.Sequence++
	seats[2].state.End++
	rows[2].Observed.Sampled = true
	seats[5].owner.SessionID = "replacement"
	rows[5].Observed.Sent = nil
	if got := cache.begin(revision, rows, seats, false); !slices.Equal(got, []int{2, 5}) || cache.load(revision+1, rows[2].Address) != nil {
		t.Fatalf("sampled count or old owner hid a changed cut, or another roster inherited it: %v", got)
	}
}

func TestSnajpagentTeamTimingReadsOnlyExactNewestMetadata(t *testing.T) {
	for _, result := range []string{"observed", "advanced to pin", "changed cut", "denied", "timeout", "authenticated drift"} {
		t.Run(result, func(t *testing.T) {
			ref := agentbackend.ConversationRef{Member: "implementer0", NativeID: "cold-seat"}
			seat := snajpagentTeamSeatObservation{
				owner:    ownerlaunch.Owner{SessionID: ref.NativeID},
				state:    sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"},
				snapshot: backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200},
			}
			if result == "advanced to pin" {
				atPin := seat.state
				atPin.Sequence, atPin.End, atPin.SHA256 = 5, 12, "later cut"
				var err error
				seat, err = seat.atTimingState(atPin, time.UnixMilli(225))
				if err != nil {
					t.Fatal("same open turn did not admit its advanced pin")
				}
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
				if result == "authenticated drift" {
					next := seat.state
					next.ActiveTurnID = "next"
					_, err := seat.atTimingState(next, time.UnixMilli(250))
					return err
				}
				return nil
			})
			metrics := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, &timing, false)
			if reads != 1 || metrics.CurrentState != "working" {
				t.Fatalf("optional read displaced status or repeated: %+v, %d", metrics, reads)
			}
			if result == "observed" || result == "advanced to pin" {
				if err != nil || checked != 1 || metrics.Sent == nil || *metrics.Sent != 2 || metrics.Tools == nil || *metrics.Tools != 7 {
					t.Fatalf("cold-seat metrics not proved: %+v, %v", metrics, err)
				}
				if timing.bound != cut || timing.observedAt.UnixMilli() != seat.snapshot.ObservedAtMS {
					t.Fatal("the read did not preserve the exact pin cut and observation time")
				}
				wire, err := json.Marshal(metrics)
				if err != nil || strings.Contains(string(wire), "fixture row") || strings.Contains(string(wire), ref.NativeID) {
					t.Fatal("private History fields reached Team metrics")
				}
			} else {
				if err == nil || metrics.Sent != nil || metrics.Tools != nil || metrics.Turn != "" {
					t.Fatalf("unproved optional read produced metrics: %+v, %v", metrics, err)
				}
				if errors.Is(err, errSnajpagentTeamTimingDrift) != (result == "authenticated drift") {
					t.Fatal("native STATE drift was confused with an unsuccessful read")
				}
			}
		})
	}
}

func TestSnajpagentTeamTimingRejectsIncompatibleStates(t *testing.T) {
	active := sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"}
	advanced := active
	advanced.Sequence, advanced.End, advanced.SHA256 = 5, 12, "later cut"
	idle := active
	idle.Active, idle.ActiveTurnID = false, ""
	for _, test := range []struct {
		name        string
		prior       sessionview.State
		change      func(*sessionview.State)
		shouldMatch bool
	}{
		{"same open turn", active, nil, true},
		{"next turn", active, func(next *sessionview.State) { next.ActiveTurnID = "next" }, false},
		{"changed goals", active, func(next *sessionview.State) { next.ActiveGoals.ActiveGoalCount++ }, false},
		{"partial advance", active, func(next *sessionview.State) { next.End = active.End }, false},
		{"changed digest at same cut", active, func(next *sessionview.State) { next.Sequence, next.End = active.Sequence, active.End }, false},
		{"closed turn", active, func(next *sessionview.State) { next.Active, next.ActiveTurnID = false, "" }, false},
		{"idle append", idle, func(next *sessionview.State) { next.Active, next.ActiveTurnID = false, "" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := advanced
			if test.change != nil {
				test.change(&next)
			}
			seat := snajpagentTeamSeatObservation{state: test.prior}
			_, err := seat.atTimingState(next, time.UnixMilli(250))
			if test.shouldMatch && err != nil || !test.shouldMatch && !errors.Is(err, errSnajpagentTeamTimingDrift) {
				t.Fatalf("unexpected same-owner timing compatibility: %v", err)
			}
		})
	}
}

func TestSnajpagentTeamTimingBatchReservesSiblingPublication(t *testing.T) {
	batch, stop := context.WithTimeout(t.Context(), 2*snajpagentTeamPublishReserve)
	defer stop()
	selected := []int{1, 2, 3, 4}
	ready := make(chan struct{})
	attempted := make(chan int, len(selected))
	samples := sampleSnajpagentTeamTimings(batch, selected, func(ctx context.Context, index int) *snajpagentTeamTimingRead {
		attempted <- index
		switch index {
		case 1:
			<-ctx.Done()
			return nil
		case 2:
			close(ready)
		default:
			<-ready
		}
		return &snajpagentTeamTimingRead{observe: func(ctx context.Context) (snajpagentTeamSeatObservation, error) {
			return snajpagentTeamSeatObservation{}, ctx.Err()
		}}
	})
	if len(attempted) != len(selected) || samples[0] != nil {
		t.Fatal("optional batch retried a slow seat or lost its own slot")
	}
	for _, sample := range samples[1:] {
		if sample == nil {
			t.Fatal("a timed-out seat depleted the final check window for a fast sibling")
		}
		if _, err := sample.observe(batch); err != nil {
			t.Fatal("a timed-out seat depleted the final check window for a fast sibling")
		}
	}
}

type teamTimingPublicationResponse struct {
	*protectedHistoryResponse
	onBind func()
}

func (w *teamTimingPublicationResponse) SetWriteDeadline(deadline time.Time) error {
	if w.onBind != nil {
		w.onBind()
		w.onBind = nil
	}
	return w.protectedHistoryResponse.SetWriteDeadline(deadline)
}

func TestSnajpagentTeamTimingPublicationSeparatesOptionalProof(t *testing.T) {
	const revision = 4
	for _, outcome := range []string{"unchanged", "same turn appends", "journal advanced", "seat replaced", "team owner lost"} {
		t.Run(outcome, func(t *testing.T) {
			owner := ownerlaunch.Owner{SessionID: "member"}
			state := sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"}
			snapshot := backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200}
			timing := snajpagentHistoryTiming{
				owner: owner, bound: snajpagentTeamStateCut(state),
				turn:       history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
				activity:   history.TurnActivity{TurnID: "turn", Messages: 2, ToolCalls: 0},
				activeTurn: "turn", observedAt: time.UnixMilli(200),
			}
			leadSent := 7
			rows := []teamActivity{
				{Address: "lead", State: "ready", Observed: &teamObservedMetrics{Sent: &leadSent}},
				{Address: "implementer0", State: "ready", Observed: snajpagentTeamObservedMetrics(snapshot, owner, state, nil, false)},
				{Address: "implementer1", State: "ready", Observed: snajpagentTeamObservedMetrics(snapshot, owner, state, nil, false)},
			}
			currentCut, currentOwner, teamOwner := timing.bound, owner, ownerlaunch.Owner{SessionID: "lead"}
			teamChecks, seatChecks := 0, 0
			checkTeam := func(ctx context.Context) error {
				teamChecks++
				if teamOwner.SessionID != "lead" {
					return history.ErrSourceLost
				}
				return ctx.Err()
			}
			var cache snajpagentTeamTimingCache
			seat := snajpagentTeamSeatObservation{snapshot: snapshot, owner: owner, state: state}
			pending := snajpagentTeamTimingPublication{
				timing: timing, cache: &cache, index: 1,
				observe: func() (snajpagentTeamSeatObservation, error) {
					seatChecks++
					if currentOwner != owner {
						return snajpagentTeamSeatObservation{}, history.ErrSourceLost
					}
					next := state
					next.Sequence, next.End, next.SHA256 = currentCut.Sequence, currentCut.End, currentCut.SHA256
					return seat.atTimingState(next, time.UnixMilli(250))
				},
			}
			sibling := pending
			sibling.index = 2
			sibling.observe = func() (snajpagentTeamSeatObservation, error) { return seat, nil }
			w := &teamTimingPublicationResponse{
				protectedHistoryResponse: &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()},
				onBind: func() {
					// Move after sampling, as the publication is prepared.
					switch outcome {
					case "same turn appends":
						currentCut.Sequence, currentCut.End, currentCut.SHA256 = 5, 12, "later cut"
					case "journal advanced":
						currentCut.Sequence++
					case "seat replaced":
						currentOwner.SessionID = "replacement"
					case "team owner lost":
						teamOwner.SessionID = "replacement"
					}
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			aborted := func() (failure any) {
				defer func() { failure = recover() }()
				new(Server).publishSnajpagentTeamActivity(ctx, w, "scope", revision, rows, checkTeam, []snajpagentTeamTimingPublication{pending, sibling}, nil, nil)
				return nil
			}()
			cached := cache.load(revision, rows[1].Address)
			if outcome == "team owner lost" {
				if aborted != http.ErrAbortHandler || teamChecks != 1 || w.Body.Len() != 0 || w.flushes != 0 ||
					cached != nil || cache.load(revision, rows[2].Address) != nil {
					t.Fatal("invalid Team owner published or cached activity")
				}
				return
			}
			var reply struct {
				Members []teamActivity
			}
			if aborted != nil || w.Code != http.StatusOK || w.flushes != 1 || teamChecks != 2 || seatChecks != 1 ||
				json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Members) != 3 {
				t.Fatalf("Team publication failed: abort=%v, status=%d, team checks=%d, seat checks=%d",
					aborted, w.Code, teamChecks, seatChecks)
			}
			lead, member := reply.Members[0].Observed, reply.Members[1].Observed
			if lead == nil || lead.Sent == nil || *lead.Sent != leadSent || member == nil || member.CurrentState != "working" {
				t.Fatal("optional proof displaced authorized Team activity")
			}
			if fast := reply.Members[2].Observed; fast == nil || fast.Sent == nil || *fast.Sent != 2 ||
				fast.StartedAtMS != 100 || cache.load(revision, rows[2].Address) == nil {
				t.Fatal("a different seat's optional proof prevented the sibling's publication")
			}
			if outcome == "unchanged" {
				if cached == nil || member.Sent == nil || *member.Sent != 2 || member.Tools == nil || *member.Tools != 0 || member.Turn != "current" {
					t.Fatal("valid timing was not published and cached")
				}
			} else if outcome == "same turn appends" {
				if cached != nil || !member.Sampled || member.StartedAtMS != 100 || member.ObservedAtMS != 250 ||
					member.Sent == nil || *member.Sent != 2 || member.Tools == nil || *member.Tools != 0 {
					t.Fatal("an advancing open turn lost its sampled prefix or cached it as exact")
				}
			} else if cached != nil || member.Sent != nil || member.Tools != nil || member.Turn != "" {
				t.Fatal("stale optional timing was published or cached")
			}
		})
	}
}

func TestSnajpagentTeamTimingPublicationKeepsPartialProof(t *testing.T) {
	for _, step := range []struct {
		name               string
		startOnly, expired bool
	}{
		{name: "optional start only", startOnly: true},
		{name: "optional counts only"},
		{name: "selected start expired", expired: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			owner := ownerlaunch.Owner{SessionID: "member"}
			seat := snajpagentTeamSeatObservation{
				owner: owner, state: sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"},
				snapshot: backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200},
				ready:    &teamruntime.SnajpagentReadyMember{Startup: &sessionview.StartupAnchor{}},
			}
			selected := snajpagentHistoryTiming{
				owner: owner, bound: history.Watermark{Sequence: 3, End: 8, SHA256: "selected cut"},
				activeTurn: "turn", observedAt: time.UnixMilli(190),
				turn:     history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
				activity: history.TurnActivity{TurnID: "turn", Messages: 2},
			}
			final := seat.state
			final.Sequence, final.End, final.SHA256 = 5, 12, "later cut"
			finalTime := time.UnixMilli(250)
			if step.expired {
				finalTime = selected.observedAt.Add(snajpagentTurnCountsMaxAge + time.Millisecond)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			pinned, err := seat.atTimingState(final, finalTime)
			if err != nil {
				t.Fatal(err)
			}
			ref := agentbackend.ConversationRef{Member: "implementer0"}
			page := history.NativePage{Target: ref, Watermark: snajpagentTeamStateCut(final)}
			wantMessages := 3
			if step.startOnly {
				page.Timing, wantMessages = selected.turn, 2
			} else {
				page.Activity = history.TurnActivity{TurnID: "turn", Messages: wantMessages}
			}
			source := protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
				if req.Target != ref || req.Watermark != page.Watermark || !req.Timing || !req.Activity {
					t.Fatal("optional page did not request both fields for the exact cut")
				}
				return page, ctx.Err()
			})
			optional, err := readSnajpagentTeamTimingPage(ctx, source, ref, pinned, context.Context.Err)
			if err != nil {
				t.Fatal(err)
			}
			rows := []teamActivity{{Address: "implementer0", State: "ready",
				Observed: snajpagentTeamObservedMetrics(seat.snapshot, owner, seat.state, &selected, true)}}
			var cache snajpagentTeamTimingCache
			if got := cache.begin(4, rows, []snajpagentTeamSeatObservation{seat}, false); !slices.Equal(got, []int{0}) {
				t.Fatal("the selected sample suppressed the optional exact read")
			}
			defer cache.end()
			pending := []snajpagentTeamTimingPublication{{
				index: 0, timing: optional, cache: &cache,
				observe: func() (snajpagentTeamSeatObservation, error) { return seat.atTimingState(final, finalTime) },
			}}
			cached := []snajpagentTeamCachedTiming{{index: 0, seat: seat, timing: &selected, checkSource: func() bool { return true }}}
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			new(Server).publishSnajpagentTeamActivity(ctx, w, "scope", 4, rows, context.Context.Err, pending, cached, nil)
			var reply struct{ Members []teamActivity }
			if w.Code != http.StatusOK || w.flushes != 1 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Members) != 1 {
				t.Fatal("Team did not publish the optional sample")
			}
			got := reply.Members[0].Observed
			wantStart := int64(100)
			if step.expired {
				wantStart = 0
			}
			if got == nil || got.CurrentState != "working" || got.ObservedAtMS != finalTime.UnixMilli() ||
				got.StartedAtMS != wantStart || got.Sent == nil || *got.Sent != wantMessages ||
				got.Tools == nil || *got.Tools != 0 || got.Turn != "current" || got.Sampled != step.startOnly {
				t.Fatal("Team did not preserve qualified partial evidence at the final state")
			}
			if got := cache.load(4, rows[0].Address); got == nil || *got != optional {
				t.Fatal("Team cached carried evidence as part of the exact optional read")
			}
		})
	}
}

func TestSnajpagentTeamTimingPublicationRechecksCachedProof(t *testing.T) {
	for _, outcome := range []string{"timeout", "turn drift", "goal drift", "switched to strict", "switched after optional proof"} {
		t.Run(outcome, func(t *testing.T) {
			roster := &teamruntime.SnajpagentRoster{Revision: 4, Members: []teamruntime.SnajpagentRosterMember{
				{Selection: teamruntime.MemberSpec{Address: "implementer0"}, Ready: &teamruntime.SnajpagentRosterReady{SessionID: "member0"}},
				{Selection: teamruntime.MemberSpec{Address: "implementer1"}, Ready: &teamruntime.SnajpagentRosterReady{SessionID: "member1"}},
			}}
			op := &SnajpagentTeamScope{Roster: roster}
			op.Custody.Owner.InstanceID = "lead-instance"
			grant := &snajpagentHistoryGrant{ctx: t.Context()}
			server := &Server{snajpagentHistory: &snajpagentHistoryRuntime{
				grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{op.config.Scope: grant},
			}}
			public := snajpagentPublicHistoryReader{executable: "fixture public reader"}
			var rows []teamActivity
			var cached []snajpagentTeamCachedTiming
			var scopes []string
			for index, member := range roster.Members {
				address := member.Selection.Address
				scope := server.snajpagentTeamMemberScope(roster, member, op.Custody.Owner.InstanceID)
				scopes = append(scopes, scope)
				if scope == "" || !grant.memberTiming.selectDisplay(roster.Revision, scope, public) {
					t.Fatal("could not select the public source")
				}
				seat := snajpagentTeamSeatObservation{
					snapshot: backend.ActivitySnapshot{CurrentState: "working", CurrentTurnID: "turn", ObservedAtMS: 200},
					owner:    ownerlaunch.Owner{SessionID: member.Ready.SessionID},
					state:    sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "turn"},
				}
				grant.memberTiming.remember(roster.Revision, scope, snajpagentMemberHistorySample{
					timing: &snajpagentHistoryTiming{
						owner: seat.owner, bound: history.Watermark{Sequence: 3, End: 8, SHA256: "older cut"},
						turn:       history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
						activity:   history.TurnActivity{TurnID: "turn", Messages: 2},
						activeTurn: "turn", observedAt: time.UnixMilli(150),
					},
					proof: snajpagentMemberHistoryProof{display: public, files: snajpagentPublicHistoryFiles{configPath: "fixture"}},
				})
				timing, allowSampled, checkSource := server.snajpagentTeamSeatTiming(op, grant, address, seat)
				observed := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, timing, allowSampled)
				if !observed.Sampled || observed.Sent == nil || observed.StartedAtMS != 100 {
					t.Fatal("fixture did not have a usable cached public sample")
				}
				rows = append(rows, teamActivity{Address: address, State: "ready", Observed: observed})
				cached = append(cached, snajpagentTeamCachedTiming{index: index, seat: seat, timing: timing, checkSource: checkSource})
			}
			pending := []snajpagentTeamTimingPublication{{index: 0, observe: func() (snajpagentTeamSeatObservation, error) {
				switch outcome {
				case "timeout":
					return snajpagentTeamSeatObservation{}, context.DeadlineExceeded
				case "turn drift", "goal drift":
					seat := cached[0].seat
					next := seat.state
					next.Sequence, next.End, next.SHA256 = 5, 12, "later cut"
					if outcome == "turn drift" {
						next.ActiveTurnID = "next"
					} else {
						next.ActiveGoals.ActiveGoalCount++
					}
					return seat.atTimingState(next, time.UnixMilli(250))
				case "switched to strict":
					grant.memberTiming.selectStrict(roster.Revision, scopes[0], &public)
				}
				return snajpagentTeamSeatObservation{}, history.ErrSourceLost
			}}}
			if outcome == "switched after optional proof" {
				proved := make(chan struct{})
				seat := cached[0].seat
				pending[0] = snajpagentTeamTimingPublication{
					index: 0, cache: &grant.teamTiming,
					timing: snajpagentHistoryTiming{
						owner: seat.owner, bound: snajpagentTeamStateCut(seat.state),
						turn:     history.TurnTiming{TurnID: "turn", StartedAtMS: 100},
						activity: history.TurnActivity{TurnID: "turn", Messages: 3},
					},
					observe: func() (snajpagentTeamSeatObservation, error) { close(proved); return seat, nil },
				}
				pending = append(pending, snajpagentTeamTimingPublication{index: 1, observe: func() (snajpagentTeamSeatObservation, error) {
					<-proved
					grant.memberTiming.selectStrict(roster.Revision, scopes[0], &public)
					return snajpagentTeamSeatObservation{}, history.ErrSourceLost
				}})
			}
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			server.publishSnajpagentTeamActivity(ctx, w, "scope", roster.Revision, rows, func(ctx context.Context) error {
				return ctx.Err()
			}, pending, cached, nil)
			var reply struct{ Members []teamActivity }
			if w.Code != http.StatusOK || w.flushes != 1 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Members) != 2 {
				t.Fatal("a member source change blocked the Team reply")
			}
			for index, row := range reply.Members {
				observed := row.Observed
				if observed == nil || observed.CurrentState != "working" || observed.ObservedAtMS != 200 {
					t.Fatal("source change displaced fresh seat status")
				}
				if index == 0 && outcome != "timeout" {
					if observed.Sampled || observed.Turn != "" || observed.Sent != nil || observed.Tools != nil || observed.StartedAtMS != 0 {
						t.Fatal("invalidated cached timing reached the wire")
					}
					if grant.teamTiming.load(roster.Revision, row.Address) != nil {
						t.Fatal("invalidated timing populated the rotation cache")
					}
				} else if !observed.Sampled || observed.Turn != "current" || observed.Sent == nil || *observed.Sent != 2 ||
					observed.Tools == nil || *observed.Tools != 0 || observed.StartedAtMS != 100 {
					t.Fatal("a failed refresh displaced a still-authorized cached sample")
				}
			}
		})
	}
}

func TestSnajpagentTeamSessionTotals(t *testing.T) {
	services := &snajpagentProtectedHistoryServices{sessionTimingReader: func(r string) bool { return r == "reader" }}
	seat := snajpagentTeamSeatObservation{
		owner:    ownerlaunch.Owner{SessionID: "worker"},
		state:    sessionview.State{Sequence: 4, End: 10, SHA256: "cut", Active: true, ActiveTurnID: "private-turn"},
		snapshot: backend.ActivitySnapshot{ThreadID: "private", CurrentTurnID: "private-turn", CurrentState: "working", ObservedAtMS: 500},
	}
	sample := &snajpagentHistoryTiming{owner: seat.owner, session: snajpagentHistorySessionTiming{
		bound: snajpagentTeamStateCut(seat.state), observedAt: time.UnixMilli(400), activeTurn: "private-turn", reader: "reader",
		totals: &history.SessionTiming{CoverageStartMS: 100, WorkingMS: 100, IdleMS: 100, Tail: "working", TailAtMS: 300, Complete: true,
			Counts: &history.SessionCounts{Sent: 7, Received: 4, Tools: 35}},
	}}
	got := seat.totals(sample, services)
	if got == nil || got.WorkingMS != 300 || got.IdleMS != 100 || !got.CountsComplete || got.SentMessages != 7 ||
		got.ReceivedMessages != 4 || got.TotalToolCalls != 35 || got.ThreadID != "" || got.CurrentTurnID != "" {
		t.Fatalf("wrong team totals: %+v", got)
	}
	seat.state.Sequence++
	seat.state.End++
	seat.state.SHA256 = "later"
	if got := seat.totals(sample, services); got == nil || got.CountsComplete || got.WorkingMS != 200 {
		t.Fatalf("expected partial totals bounded at sample: %+v", got)
	}
	seat.owner.SessionID = "different"
	if seat.totals(sample, services) != nil {
		t.Fatal("different owner inherited totals")
	}
	seat.owner = sample.owner
	sample.session.totals.Counts = nil
	if seat.totals(sample, services) != nil {
		t.Fatal("invented counts")
	}
}

func TestSnajpagentTeamTotalsColdLandingAndChangedLead(t *testing.T) {
	for _, n := range []int{1, 10} {
		var cache snajpagentTeamTimingCache
		rows := make([]teamActivity, n)
		seats := make([]snajpagentTeamSeatObservation, n)
		for i := range rows {
			address := "worker" + strconv.Itoa(i)
			if i == 0 {
				address = "lead"
			} else {
				seats[i].ready = &teamruntime.SnajpagentReadyMember{}
			}
			rows[i] = teamActivity{Address: address, Observed: &teamObservedMetrics{}}
			seats[i].owner.SessionID = address
			seats[i].state = sessionview.State{Sequence: 1, End: 20, SHA256: "initial"}
		}
		poll := func(revision uint64, want int) {
			t.Helper()
			selected := cache.begin(revision, rows, seats, true)
			if len(selected) != want || want > 0 && !slices.Contains(selected, 0) {
				t.Fatalf("selected %v, want %d including lead on change", selected, want)
			}
			if len(selected) > 0 && len(cache.begin(revision, rows, seats, true)) != 0 {
				t.Fatal("overlapping refresh")
			}
			for _, i := range selected {
				sample := snajpagentHistoryTiming{owner: seats[i].owner, bound: snajpagentTeamStateCut(seats[i].state)}
				sample.session.totals = &history.SessionTiming{Counts: &history.SessionCounts{}}
				cache.remember(revision, rows[i].Address, sample)
			}
			cache.end()
		}
		poll(1, n)
		poll(1, 0)
		seats[0].state = sessionview.State{Sequence: 2, End: 40, SHA256: "active", Active: true, ActiveTurnID: "new"}
		poll(1, 1)
		poll(1, 0)
		seats[0].owner.InstanceID = "replacement"
		poll(1, 1)
		poll(2, n)
	}
}

func TestSnajpagentTeamTotalsDuringIdleAppend(t *testing.T) {
	services := &snajpagentProtectedHistoryServices{sessionTimingReader: func(r string) bool { return r == "reader" }}
	seat := snajpagentTeamSeatObservation{owner: ownerlaunch.Owner{PID: 4},
		state:    sessionview.State{Sequence: 1, End: 150, SHA256: "old"},
		snapshot: backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 500}}
	timing := &snajpagentHistoryTiming{owner: seat.owner, bound: snajpagentTeamStateCut(seat.state)}
	timing.session = snajpagentHistorySessionTiming{reader: "reader", bound: timing.bound, observedAt: time.UnixMilli(500),
		totals: &history.SessionTiming{CoverageStartMS: 100, WorkingMS: 100, IdleMS: 100, Tail: "idle", TailAtMS: 300, Complete: true, Counts: &history.SessionCounts{Sent: 5, Received: 2, Tools: 22}}}
	latest := sessionview.State{Sequence: 2, End: 250, SHA256: "new"}
	if _, err := seat.atTimingState(latest, time.UnixMilli(900)); err == nil {
		t.Fatal("legacy timing accepted idle append")
	}
	advanced, err := seat.atTotalsState(latest, time.UnixMilli(900))
	if err != nil {
		t.Fatal(err)
	}
	got := advanced.totals(timing, services)
	if got == nil || got.IdleMS != 300 || got.WorkingMS != 100 || got.SentMessages != 5 || got.ReceivedMessages != 2 || got.TotalToolCalls != 22 || got.CoverageComplete || got.CountsComplete || !got.TimingApproximate || got.StateSinceMS != 0 {
		t.Fatalf("expected frozen partial sample, got %+v", got)
	}
	advanced.snapshot.ObservedAtMS += snajpagentTurnCountsMaxAge.Milliseconds()
	if advanced.totals(timing, services) != nil {
		t.Fatal("expired sample retained")
	}
	if _, err := advanced.atTotalsState(seat.state, time.Now()); err == nil {
		t.Fatal("accepted rollback")
	}
	latest.Active, latest.ActiveTurnID = true, "new turn"
	if _, err := seat.atTotalsState(latest, time.Now()); err == nil {
		t.Fatal("accepted changed turn")
	}
}

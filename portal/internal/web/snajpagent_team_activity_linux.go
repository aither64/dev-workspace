//go:build linux

package web

import (
	"context"
	"net/http"
	"strconv"
	"sync"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func (s *Server) snajpagentTeamActivity(ctx context.Context, w http.ResponseWriter, r *http.Request, op *SnajpagentTeamScope, revision string) {
	scope := SnajpagentTeamScopeKey(op.Custody.Binding)
	scopes := r.Header.Values(SnajpagentTeamScopeHeader)
	var rev uint64
	if op.Roster != nil {
		rev = op.Roster.Revision
	}
	if scope == "" || len(scopes) != 1 || scopes[0] != scope || revision != strconv.FormatUint(rev, 10) {
		http.NotFound(w, r)
		return
	}
	rows := []teamActivity{{Address: "lead", Role: "lead", State: "ready"}}
	if op.Roster != nil {
		for _, member := range op.Roster.Members {
			rows = append(rows, snajpagentTeamActivityRow(member))
		}
	}
	seats := make([]snajpagentTeamSeatObservation, len(rows))
	s.observeSnajpagentTeamActivity(ctx, op, len(rows), func(index int) string {
		if rows[index].State == "ready" {
			return rows[index].Address
		}
		return ""
	}, func(index int, snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State, ready *teamruntime.SnajpagentReadyMember) {
		seats[index] = snajpagentTeamSeatObservation{snapshot: snapshot, owner: owner, state: state, ready: ready}
	})

	runtime := s.snajpagentHistory
	var grant *snajpagentHistoryGrant
	if runtime != nil {
		grant = runtime.memberHistoryGrant(op.config.Scope, op.leadCaller().Session, op.Custody.Owner.InstanceID, false)
	}
	for index, seat := range seats {
		if seat.snapshot.ObservedAtMS == 0 {
			continue
		}
		var timing *snajpagentHistoryTiming
		if grant != nil {
			timing = s.snajpagentTeamSeatTiming(op, grant, rows[index].Address, seat)
		}
		rows[index].Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, timing)
	}

	var pending *snajpagentTeamTimingPublication
	if grant != nil {
		selected := grant.teamTiming.begin(rev, rows, seats)
		if selected >= 0 {
			defer grant.teamTiming.end()
			optional, cancel := snajpagentOptionalMemberRead(ctx)
			defer cancel()
			readCtx, stop := context.WithTimeout(optional, snajpagentMemberStateTimeout)
			defer stop()
			stopGrant := context.AfterFunc(grant.ctx, stop)
			defer stopGrant()
			if sample := s.readSnajpagentTeamTiming(readCtx, op, grant, seats[selected]); sample != nil {
				defer sample.close()
				runtime.publication.RLock()
				defer runtime.publication.RUnlock()
				if runtime.grants[op.config.Scope] == grant {
					pending = &snajpagentTeamTimingPublication{
						timing: sample.timing, check: func() error { return sample.check(readCtx) },
						seat: seats[selected], index: selected, cache: &grant.teamTiming,
					}
				}
			}
		}
	}
	s.publishSnajpagentTeamActivity(ctx, w, scope, rev, rows, op.Check, pending)
}

type snajpagentTeamTimingPublication struct {
	timing snajpagentHistoryTiming
	check  func() error
	seat   snajpagentTeamSeatObservation
	index  int
	cache  *snajpagentTeamTimingCache
}

func (s *Server) publishSnajpagentTeamActivity(ctx context.Context, w http.ResponseWriter, scope string, revision uint64,
	rows []teamActivity, check func(context.Context) error, pending *snajpagentTeamTimingPublication,
) {
	reply := map[string]any{"teamScope": scope, "roster": strconv.FormatUint(revision, 10), "members": rows}
	var prepare func()
	if pending != nil {
		prepare = func() {
			// A moving seat journal only invalidates its optional timing.
			// The transport still rechecks Team authority on write and flush.
			if pending.check() != nil {
				pending = nil
				return
			}
			seat := pending.seat
			rows[pending.index].Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, &pending.timing)
		}
	}
	if s.publishSnajpagentPreparedTeamJSON(ctx, w, http.StatusOK, reply, check, prepare) && pending != nil {
		pending.cache.remember(revision, rows[pending.index].Address, pending.timing)
	}
}

type snajpagentTeamSeatObservation struct {
	snapshot backend.ActivitySnapshot
	owner    ownerlaunch.Owner
	state    sessionview.State
	ready    *teamruntime.SnajpagentReadyMember
}

type snajpagentTeamTimingCache struct {
	mu       sync.Mutex
	revision uint64
	last     int
	reading  bool
	seats    map[string]snajpagentHistoryTiming
}

func (cache *snajpagentTeamTimingCache) begin(revision uint64, rows []teamActivity, seats []snajpagentTeamSeatObservation) int {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if !cache.reading {
		for offset := range seats {
			index := (cache.last + offset) % len(seats)
			seat, observed := seats[index], rows[index].Observed
			if sample, ok := cache.seats[rows[index].Address]; ok && cache.revision == revision &&
				sample.owner == seat.owner && sample.bound == snajpagentTeamStateCut(seat.state) {
				continue
			}
			if seat.ready == nil || seat.ready.Startup == nil || seat.ready.Worker.PreviousOwner != (ownerlaunch.Owner{}) ||
				observed == nil || observed.Sent != nil {
				continue
			}
			cache.last = (index + 1) % len(seats)
			cache.reading = true
			return index
		}
	}
	return -1
}

func (cache *snajpagentTeamTimingCache) end() {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.reading = false
}

func (cache *snajpagentTeamTimingCache) remember(revision uint64, address string, timing snajpagentHistoryTiming) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.seats == nil || revision != cache.revision {
		cache.revision = revision
		cache.seats = make(map[string]snajpagentHistoryTiming)
	}
	cache.seats[address] = timing
}

func (cache *snajpagentTeamTimingCache) load(revision uint64, address string) *snajpagentHistoryTiming {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if sample, ok := cache.seats[address]; ok && cache.revision == revision {
		return &sample
	}
	return nil
}

func (s *Server) snajpagentTeamSeatTiming(op *SnajpagentTeamScope, grant *snajpagentHistoryGrant, address string,
	seat snajpagentTeamSeatObservation,
) *snajpagentHistoryTiming {
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	if runtime.grants[op.config.Scope] != grant {
		return nil
	}
	if address == "lead" {
		return grant.timing.Load()
	}
	member, exists := op.member(address)
	if !exists {
		return nil
	}
	scope := s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)
	current := grant.memberTiming.load(op.Roster.Revision, scope).timing
	if team := grant.teamTiming.load(op.Roster.Revision, address); team != nil && team.owner == seat.owner && team.bound == snajpagentTeamStateCut(seat.state) {
		if current == nil || current.owner != seat.owner || current.bound != team.bound || current.activity.TurnID == "" {
			return team
		}
	}
	return current
}

func snajpagentTeamObservedMetrics(snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State,
	timing *snajpagentHistoryTiming,
) *teamObservedMetrics {
	observed := &teamObservedMetrics{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
	if timing.apply(&snapshot, owner, state, false) == snajpagentTurnCountsExact {
		observed.Sent = &snapshot.Messages
		observed.Tools = &snapshot.ToolCalls
		observed.Turn = "current"
	}
	if snapshot.CurrentState == "idle" && snapshot.StateSinceMS > 0 {
		idle := snapshot.ObservedAtMS - snapshot.StateSinceMS
		observed.Idle = &idle
	}
	if !state.Active && state.ActiveTurnID == "" && snapshot.CurrentTurnID == "" && timing != nil && timing.owner == owner &&
		timing.bound == snajpagentTeamStateCut(state) && timing.turn.StartedAtMS > 0 &&
		timing.turn.CompletedAtMS >= timing.turn.StartedAtMS && timing.turn.CompletedAtMS <= snapshot.ObservedAtMS &&
		timing.activity.TurnID != "" && timing.activity.TurnID == timing.turn.TurnID {
		observed.Sent, observed.Tools = &timing.activity.Messages, &timing.activity.ToolCalls
		observed.Turn = "last"
	}
	return observed
}

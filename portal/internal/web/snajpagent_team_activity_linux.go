//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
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
	var totalsReader string
	if grant != nil && s.config.SnajpagentNew != nil && s.config.SnajpagentNew.TeamTotalsReader != "" {
		services := runtime.services.protected
		if services != nil && services.openReader != nil {
			reader, err := services.openReader(ctx, filepath.Join(op.config.PackageRoot, "bin", "snajpagent"))
			if err == nil && reader == s.config.SnajpagentNew.TeamTotalsReader && services.historySessionTiming(reader) {
				totalsReader = reader
			}
		}
	}
	var cached []snajpagentTeamCachedTiming
	for index, seat := range seats {
		if seat.snapshot.ObservedAtMS == 0 {
			continue
		}
		if seat.ready != nil && seat.ready.Startup != nil && seat.state.Startup == *seat.ready.Startup &&
			seat.state.Provider == teamWorkerProvider(op.Custody.Spec.Worker) {
			settings := memberSettings(seat.state)
			if member, ok := op.member(rows[index].Address); ok && member.Ready != nil {
				s.observeMemberChange(op, member, &settings)
			}
			rows[index].Settings = &settings
		}
		var timing *snajpagentHistoryTiming
		var allowSampled bool
		var checkSource func() bool
		if grant != nil && totalsReader == "" {
			timing, allowSampled, checkSource = s.snajpagentTeamSeatTiming(op, grant, rows[index].Address, seat)
		}
		rows[index].Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, timing, allowSampled)
		if totalsReader != "" {
			if prior := grant.teamTiming.load(rev, rows[index].Address); prior != nil && prior.session.reader == totalsReader {
				rows[index].Snapshot = seat.totals(prior, runtime.services.protected)
			}
		}
		if checkSource != nil {
			cached = append(cached, snajpagentTeamCachedTiming{index: index, seat: seat, timing: timing, checkSource: checkSource})
		}
	}

	var pending []snajpagentTeamTimingPublication
	if grant != nil {
		selected := grant.teamTiming.begin(rev, rows, seats, totalsReader != "")
		if len(selected) != 0 {
			defer grant.teamTiming.end()
			optional, cancel := snajpagentOptionalMemberRead(ctx)
			defer cancel()
			// Cold accounting uses the existing Team request budget. Subsequent
			// reads resume from the last verified cut or skip the reader entirely.
			budget := snajpagentMemberStateTimeout
			if totalsReader != "" {
				budget = snajpagentTeamReadTimeout
			}
			batch, stop := context.WithTimeout(optional, budget)
			defer stop()
			stopGrant := context.AfterFunc(grant.ctx, stop)
			defer stopGrant()
			samples := sampleSnajpagentTeamTimings(batch, selected, func(ctx context.Context, index int) *snajpagentTeamTimingRead {
				if totalsReader != "" {
					prior := grant.teamTiming.load(rev, rows[index].Address)
					return s.readSnajpagentTeamTotals(ctx, op, seats[index], totalsReader, prior)
				}
				return s.readSnajpagentTeamTiming(ctx, op, grant, seats[index])
			})
			for slot, sample := range samples {
				if sample == nil {
					continue
				}
				index := selected[slot]
				if sample.drift {
					dropSnajpagentTeamTiming(&rows[index])
					seats[index] = snajpagentTeamSeatObservation{}
					continue
				}
				defer sample.close()
				pending = append(pending, snajpagentTeamTimingPublication{
					timing: sample.timing, observe: func() (snajpagentTeamSeatObservation, error) { return sample.observe(batch) },
					index: index, cache: &grant.teamTiming,
				})
			}
		}
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		if runtime.grants[op.config.Scope] != grant || grant.ctx.Err() != nil {
			cached, pending = nil, nil
			for index, seat := range seats {
				if rows[index].Observed != nil {
					rows[index].Snapshot = nil
					rows[index].Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, nil, false)
				}
			}
		}
	}
	var prepareWake func()
	if grant != nil && runtime.grants[op.config.Scope] == grant && grant.ctx.Err() == nil {
		prepareWake = func() {
			for index, seat := range seats {
				if observed := rows[index].Observed; observed != nil {
					observed.WaitUntilMS = s.snajpagentTeamSeatWake(op, grant, rows[index].Address, seat, nil)
				}
			}
			for _, sample := range pending {
				row := &rows[sample.index]
				if sample.drift {
					row.Snapshot = nil
					row.Observed.WaitUntilMS = 0
				} else if sample.valid {
					row.Snapshot = sample.seat.totals(&sample.timing, runtime.services.protected)
					row.Observed.WaitUntilMS = s.snajpagentTeamSeatWake(op, grant, row.Address, sample.seat, &sample.timing)
				}
			}
		}
	}
	s.publishSnajpagentTeamActivity(ctx, w, scope, rev, rows, op.Check, pending, cached, prepareWake)
}

// Only emit a full Team snapshot when the same History sample accounts
// for both messages and time. Older readers retain the per-turn display.
func (seat snajpagentTeamSeatObservation) totals(timing *snajpagentHistoryTiming, services *snajpagentProtectedHistoryServices) *backend.ActivitySnapshot {
	if timing.session.totals == nil || timing.session.totals.Counts == nil {
		return nil
	}
	snapshot := seat.snapshot
	timing.applySessionTiming(&snapshot, seat.owner, seat.state, services)
	if snapshot.CoverageStartMS == 0 {
		return nil
	}
	counts := timing.session.totals.Counts
	snapshot.SentMessages, snapshot.ReceivedMessages, snapshot.TotalToolCalls = counts.Sent, counts.Received, counts.Tools
	snapshot.CountsComplete = timing.session.bound == snajpagentTeamStateCut(seat.state)
	snapshot.ThreadID, snapshot.CurrentTurnID = "", ""
	return &snapshot
}

func sampleSnajpagentTeamTimings(batch context.Context, selected []int, read func(context.Context, int) *snajpagentTeamTimingRead) []*snajpagentTeamTimingRead {
	deadline, _ := batch.Deadline()
	// A stalled read must leave a window for the other seats' final checks.
	readCtx, cancel := context.WithDeadline(batch, deadline.Add(-snajpagentTeamPublishReserve))
	defer cancel()
	samples := make([]*snajpagentTeamTimingRead, len(selected))
	var workers sync.WaitGroup
	slots := make(chan struct{}, snajpagentPeerSampleWorkers)
	workers.Add(len(selected))
	for slot, index := range selected {
		go func() {
			defer workers.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				samples[slot] = read(readCtx, index)
			case <-readCtx.Done():
			}
		}()
	}
	workers.Wait()
	return samples
}

type snajpagentTeamTimingPublication struct {
	timing   snajpagentHistoryTiming
	selected *snajpagentHistoryTiming
	observe  func() (snajpagentTeamSeatObservation, error)
	seat     snajpagentTeamSeatObservation
	index    int
	cache    *snajpagentTeamTimingCache
	valid    bool
	drift    bool
}

type snajpagentTeamCachedTiming struct {
	index       int
	seat        snajpagentTeamSeatObservation
	timing      *snajpagentHistoryTiming
	checkSource func() bool
}

func (s *Server) publishSnajpagentTeamActivity(ctx context.Context, w http.ResponseWriter, scope string, revision uint64,
	rows []teamActivity, check func(context.Context) error, pending []snajpagentTeamTimingPublication, cached []snajpagentTeamCachedTiming, prepareWake func(),
) {
	reply := map[string]any{"teamScope": scope, "roster": strconv.FormatUint(revision, 10), "members": rows}
	var prepare func()
	if len(pending) != 0 || len(cached) != 0 || prepareWake != nil {
		prepare = func() {
			var workers sync.WaitGroup
			workers.Add(len(pending))
			for index := range pending {
				sample := &pending[index]
				go func() {
					defer workers.Done()
					// Each seat can lose its cut independently of Team authority.
					seat, err := sample.observe()
					sample.seat, sample.valid = seat, err == nil
					sample.drift = errors.Is(err, errSnajpagentTeamTimingDrift)
				}()
			}
			workers.Wait()
			// A member History request can select a new source during the optional batch.
			for _, prior := range cached {
				current := prior.checkSource()
				if !current {
					seat := prior.seat
					rows[prior.index].Snapshot = nil
					rows[prior.index].Observed = snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, nil, false)
				}
				for index := range pending {
					sample := &pending[index]
					if sample.index != prior.index {
						continue
					}
					if current {
						sample.selected = prior.timing
					} else {
						sample.valid = false
					}
					break
				}
			}
			for _, sample := range pending {
				if sample.drift {
					dropSnajpagentTeamTiming(&rows[sample.index])
				} else if sample.valid {
					seat := sample.seat
					observed := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, &sample.timing, true)
					if sample.selected != nil {
						selected := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, sample.selected, true)
						fillSnajpagentTeamObservedMetrics(observed, selected, &sample.timing, sample.selected)
					}
					rows[sample.index].Observed = observed
				}
			}
			if prepareWake != nil {
				prepareWake()
			}
		}
	}
	var rememberTiming func()
	if len(pending) != 0 {
		rememberTiming = func() {
			for _, sample := range pending {
				if sample.valid && (sample.timing.bound == snajpagentTeamStateCut(sample.seat.state) || sample.timing.session.totals != nil) {
					sample.cache.remember(revision, rows[sample.index].Address, sample.timing)
				}
			}
		}
	}
	s.publishSnajpagentPreparedTeamJSON(ctx, w, http.StatusOK, reply, check, prepare, rememberTiming)
}

// Both projections used the final authenticated STATE, so a current count
// pair and start refer to the same open turn. Idle evidence also needs the
// same completed turn before it can fill another projection's gaps.
func fillSnajpagentTeamObservedMetrics(observed, selected *teamObservedMetrics, currentTiming, selectedTiming *snajpagentHistoryTiming) {
	if observed.StartedAtMS != 0 && selected.StartedAtMS != 0 && observed.StartedAtMS != selected.StartedAtMS ||
		observed.Idle != nil && selected.Idle != nil &&
			(*observed.Idle != *selected.Idle || currentTiming.turn != selectedTiming.turn) {
		return
	}
	if observed.StartedAtMS == 0 {
		observed.StartedAtMS = selected.StartedAtMS
	}
	if observed.Idle == nil {
		observed.Idle = selected.Idle
	}
	if observed.Sent == nil {
		observed.Sent, observed.Tools = selected.Sent, selected.Tools
		observed.Turn, observed.Sampled = selected.Turn, selected.Sampled
	}
}

func dropSnajpagentTeamTiming(row *teamActivity) {
	row.Snapshot = nil
	if observed := row.Observed; observed != nil {
		row.Observed = &teamObservedMetrics{CurrentState: observed.CurrentState, ObservedAtMS: observed.ObservedAtMS}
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

func (cache *snajpagentTeamTimingCache) begin(revision uint64, rows []teamActivity, seats []snajpagentTeamSeatObservation, totals bool) []int {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.reading {
		return nil
	}
	var selected []int
	working := -1
	for offset := range seats {
		index := (cache.last + offset) % len(seats)
		seat, observed := seats[index], rows[index].Observed
		if sample, ok := cache.seats[rows[index].Address]; ok && cache.revision == revision &&
			sample.owner == seat.owner && sample.bound == snajpagentTeamStateCut(seat.state) && (!totals || sample.session.totals != nil) {
			continue
		}
		if totals {
			if observed != nil && (rows[index].Address == "lead" || seat.ready != nil) {
				selected = append(selected, index)
			}
			continue
		}
		if seat.ready == nil || seat.ready.Startup == nil ||
			observed == nil || observed.Sent != nil && !observed.Sampled {
			continue
		}
		if len(selected) < snajpagentPeerSampleWorkers {
			selected = append(selected, index)
		}
		if working == -1 && observed.CurrentState == "working" {
			working = index
		}
		if len(selected) == snajpagentPeerSampleWorkers && working >= 0 {
			break
		}
	}
	if len(selected) != 0 {
		last := selected[len(selected)-1]
		if working >= 0 && !slices.Contains(selected, working) {
			// Leave the displaced seat first in the regular rotation.
			selected[len(selected)-1] = working
			last = selected[len(selected)-2]
		}
		cache.last = (last + 1) % len(seats)
		cache.reading = true
	}
	return selected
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
) (*snajpagentHistoryTiming, bool, func() bool) {
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	if runtime.grants[op.config.Scope] != grant {
		return nil, false, nil
	}
	if address == "lead" {
		return grant.timing.Load(), false, nil
	}
	member, exists := op.member(address)
	if !exists {
		return nil, false, nil
	}
	scope := s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)
	revision := op.Roster.Revision
	current := grant.memberTiming.load(revision, scope)
	selected := current.timing != nil && current.proof.matchesSelection(current.display)
	if team := grant.teamTiming.load(revision, address); team != nil && team.owner == seat.owner && team.bound == snajpagentTeamStateCut(seat.state) {
		if !selected || current.timing.owner != seat.owner {
			return team, false, nil
		}
		if current.timing.bound != team.bound || current.timing.activity.TurnID == "" {
			// A successful exact scan can still carry no timing or counts.
			observed := snajpagentTeamObservedMetrics(seat.snapshot, seat.owner, seat.state, team, false)
			if observed.StartedAtMS != 0 || observed.Idle != nil || observed.Sent != nil {
				return team, false, nil
			}
		}
	}
	if !selected {
		return nil, false, nil
	}
	return current.timing, true, func() bool {
		fresh := grant.memberTiming.load(revision, scope)
		return fresh.timing != nil && fresh.strict == current.strict && fresh.display == current.display
	}
}

func snajpagentTeamObservedMetrics(snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State,
	timing *snajpagentHistoryTiming, allowSampled bool,
) *teamObservedMetrics {
	observed := &teamObservedMetrics{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
	counts := timing.apply(&snapshot, owner, state, allowSampled)
	if counts != "" {
		observed.Sent = &snapshot.Messages
		observed.Tools = &snapshot.ToolCalls
		observed.Turn = "current"
		observed.Sampled = counts == snajpagentTurnCountsSampled
	}
	if snapshot.CurrentState == "working" && state.Active && timing != nil && timing.owner == owner &&
		state.ActiveTurnID != "" && timing.turn.TurnID == state.ActiveTurnID && snapshot.CurrentTurnID == state.ActiveTurnID &&
		timing.turn.CompletedAtMS == 0 && timing.turn.StartedAtMS > 0 && snapshot.StartedAtMS == timing.turn.StartedAtMS {
		bound := snajpagentTeamStateCut(state)
		if bound == timing.bound || allowSampled && timing.canSampleOpenTurn(bound, state.ActiveTurnID, snapshot.ObservedAtMS) {
			observed.StartedAtMS = timing.turn.StartedAtMS
		}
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

//go:build linux

package web

import (
	"context"
	"net/http"
	"strconv"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
	s.observeSnajpagentTeamActivity(ctx, op, len(rows), func(index int) string {
		row := rows[index]
		if row.State == "ready" {
			return row.Address
		}
		return ""
	}, func(index int, snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State) {
		row := &rows[index]
		timing := s.snajpagentTeamSeatTiming(op, row.Address)
		row.Observed = snajpagentTeamObservedMetrics(snapshot, owner, state, timing)
	})
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"teamScope": scope, "roster": revision, "members": rows}, op.Check)
}

// Only reuse timing already published by the selected owner's History read.
// Team neither loads History nor creates a grant for another seat.
func (s *Server) snajpagentTeamSeatTiming(op *SnajpagentTeamScope, address string) *snajpagentHistoryTiming {
	runtime := s.snajpagentHistory
	if runtime == nil {
		return nil
	}
	grant := runtime.memberHistoryGrant(op.config.Scope, op.leadCaller().Session, op.Custody.Owner.InstanceID, false)
	if grant == nil {
		return nil
	}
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
	current := grant.memberTiming.load(op.Roster.Revision, scope)
	return current.timing
}

func snajpagentTeamObservedMetrics(snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State,
	timing *snajpagentHistoryTiming,
) *teamObservedMetrics {
	observed := &teamObservedMetrics{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
	if timing.apply(&snapshot, owner, state, false) == snajpagentTurnCountsExact {
		observed.Sent = &snapshot.Messages
		observed.Tools = &snapshot.ToolCalls
	}
	if snapshot.CurrentState == "idle" && snapshot.StateSinceMS > 0 {
		idle := snapshot.ObservedAtMS - snapshot.StateSinceMS
		observed.Idle = &idle
	}
	return observed
}

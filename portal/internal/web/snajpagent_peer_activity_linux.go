//go:build linux

package web

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const (
	snajpagentLeadSampleTimeout = 250 * time.Millisecond
	snajpagentPeerSampleWorkers = 4
)

type snajpagentPeerState struct {
	CurrentState string `json:"currentState"`
	ObservedAtMS int64  `json:"observedAtMs"`
	WaitUntilMS  int64  `json:"waitUntilMs,omitempty"`
}

type snajpagentPeerActivityRow struct {
	Address  string               `json:"address"`
	State    string               `json:"state"`
	Snapshot *snajpagentPeerState `json:"snapshot,omitempty"`
}

func (s *Server) snajpagentPeerActivity(ctx context.Context, w http.ResponseWriter, r *http.Request, op *SnajpagentTeamScope, focus, roster string) {
	scopes := r.Header.Values(SnajpagentTeamScopeHeader)
	scope := SnajpagentTeamScopeKey(op.Custody.Binding)
	if !s.snajpagentLiveActivity() || op.Roster == nil || roster != strconv.FormatUint(op.Roster.Revision, 10) ||
		scope == "" || len(scopes) != 1 || scopes[0] != scope {
		http.NotFound(w, r)
		return
	}
	if focus != "lead" {
		member, exists := op.member(focus)
		scopes := r.Header.Values(snajpagentConversationScopeHeader)
		if !exists || member.Ready == nil || len(scopes) != 1 ||
			scopes[0] != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
			http.NotFound(w, r)
			return
		}
	}

	rows := make([]snajpagentPeerActivityRow, 0, len(op.Roster.Members))
	if focus != "lead" {
		rows = append(rows, snajpagentPeerActivityRow{Address: "lead", State: "ready"})
	}
	for _, member := range op.Roster.Members {
		if member.Selection.Address != focus {
			row := snajpagentTeamActivityRow(member)
			rows = append(rows, snajpagentPeerActivityRow{Address: row.Address, State: row.State})
		}
	}
	seats := s.observeSnajpagentPeerActivity(ctx, op, rows)
	var prepare func()
	if runtime := s.snajpagentHistory; runtime != nil {
		grant := runtime.memberHistoryGrant(op.config.Scope, op.leadCaller().Session, op.Custody.Owner.InstanceID, false)
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		if grant != nil && runtime.grants[op.config.Scope] == grant && grant.ctx.Err() == nil {
			prepare = func() {
				for index, seat := range seats {
					if snapshot := rows[index].Snapshot; snapshot != nil {
						snapshot.WaitUntilMS = s.snajpagentTeamSeatWake(op, grant, rows[index].Address, seat, nil)
					}
				}
			}
		}
	}
	s.publishSnajpagentPreparedTeamJSON(ctx, w, http.StatusOK,
		map[string]any{"teamScope": scope, "roster": roster, "focused": focus, "members": rows}, op.Check, prepare, nil)
}

func (s *Server) observeSnajpagentPeerActivity(ctx context.Context, op *SnajpagentTeamScope, rows []snajpagentPeerActivityRow) []snajpagentTeamSeatObservation {
	seats := make([]snajpagentTeamSeatObservation, len(rows))
	s.observeSnajpagentTeamActivity(ctx, op, len(rows), func(index int) string {
		if rows[index].State == "ready" {
			return rows[index].Address
		}
		return ""
	}, func(index int, snapshot backend.ActivitySnapshot, owner ownerlaunch.Owner, state sessionview.State, _ *teamruntime.SnajpagentReadyMember) {
		seats[index] = snajpagentTeamSeatObservation{snapshot: snapshot, owner: owner, state: state}
		rows[index].Snapshot = &snajpagentPeerState{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
	})
	return seats
}

// Both Team surfaces borrow one host observation and take one passive STATE per
// Ready seat. No controller, send offer or Room request is needed.
func (s *Server) observeSnajpagentTeamActivity(ctx context.Context, op *SnajpagentTeamScope, count int,
	addressAt func(int) string, apply func(int, backend.ActivitySnapshot, ownerlaunch.Owner, sessionview.State, *teamruntime.SnajpagentReadyMember),
) {
	deadline, ok := ctx.Deadline()
	if !ok || count == 0 || !s.snajpagentLiveActivity() {
		return
	}
	sampling, cancel := context.WithDeadline(ctx, deadline.Add(-snajpagentTeamPublishReserve))
	defer cancel()
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return
	}
	custody := op.Custody
	fresh, observed, _, err := observeSnajpagentHistoryOwner(sampling, host, custody)
	if err != nil {
		return
	}
	// Open the lazy store once before parallel Ready checks.
	_, deliveryErr := op.Delivery(sampling)
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	sampleSnajpagentTeamSeats(sampling, count, addressAt, func(ctx context.Context, index int, address string) {
		dotdir, owner := op.leadCaller().Identity.Directory, custody.Owner
		var ready *teamruntime.SnajpagentReadyMember
		if address != "lead" {
			if deliveryErr != nil {
				return
			}
			member, err := op.verifyReadyMemberObserved(ctx, address, host, fresh, observed)
			if err != nil {
				return
			}
			dotdir, owner = member.Caller.Identity.Directory, member.Worker.Owner
			ready = &member
		}
		client, peer, err := ownerlaunch.ConnectView(ctx, dotdir, executable, owner, fresh.ControlGroup)
		if err != nil {
			return
		}
		defer client.Close()
		state, err := client.NextState(ctx)
		snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), "")
		if err != nil || !proved || client.Identity() != (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) ||
			peer(ctx) != nil || ctx.Err() != nil {
			return
		}
		apply(index, snapshot, owner, state, ready)
	})
}

func sampleSnajpagentTeamSeats(ctx context.Context, count int, addressAt func(int) string, sample func(context.Context, int, string)) {
	var pending sync.WaitGroup
	defer pending.Wait()
	slots := make(chan struct{}, snajpagentPeerSampleWorkers)
	for i := range count {
		address := addressAt(i)
		if address == "" {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		pending.Add(1)
		go func() {
			defer pending.Done()
			defer func() { <-slots }()
			// Members also authenticate their Ready receipt through the
			// supervisor before they can sample native STATE.
			timeout := snajpagentMemberStateTimeout
			if address == "lead" {
				timeout = snajpagentLeadSampleTimeout
			}
			read, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			sample(read, i, address)
		}()
	}
}

//go:build linux

package web

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	snajpagentPeerReadTimeout   = 1200 * time.Millisecond
	snajpagentPeerSampleTimeout = 250 * time.Millisecond
	snajpagentPeerSampleWorkers = 4
)

type snajpagentPeerState struct {
	CurrentState string `json:"currentState"`
	ObservedAtMS int64  `json:"observedAtMs"`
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
	s.observeSnajpagentPeerActivity(ctx, op, rows)
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"teamScope": scope, "roster": roster, "focused": focus, "members": rows}, op.Check)
}

func (s *Server) observeSnajpagentPeerActivity(ctx context.Context, op *SnajpagentTeamScope, rows []snajpagentPeerActivityRow) {
	deadline, ok := ctx.Deadline()
	if !ok || len(rows) == 0 {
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
	sampleSnajpagentPeerRows(sampling, rows, func(ctx context.Context, address string) *snajpagentPeerState {
		dotdir, owner := op.leadCaller().Identity.Directory, custody.Owner
		if address != "lead" {
			if deliveryErr != nil {
				return nil
			}
			member, err := op.verifyReadyMemberObserved(ctx, address, host, fresh, observed)
			if err != nil {
				return nil
			}
			dotdir, owner = member.Caller.Identity.Directory, member.Worker.Owner
		}
		client, peer, err := ownerlaunch.ConnectView(ctx, dotdir, executable, owner, fresh.ControlGroup)
		if err != nil {
			return nil
		}
		defer client.Close()
		state, err := client.NextState(ctx)
		snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), "")
		if err != nil || !proved || peer(ctx) != nil {
			return nil
		}
		return &snajpagentPeerState{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
	})
}

func sampleSnajpagentPeerRows(ctx context.Context, rows []snajpagentPeerActivityRow, sample func(context.Context, string) *snajpagentPeerState) {
	var pending sync.WaitGroup
	defer pending.Wait()
	slots := make(chan struct{}, snajpagentPeerSampleWorkers)
	for i := range rows {
		if rows[i].State != "ready" {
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
			read, cancel := context.WithTimeout(ctx, snajpagentPeerSampleTimeout)
			defer cancel()
			result := sample(read, rows[i].Address)
			if read.Err() == nil {
				rows[i].Snapshot = result
			}
		}()
	}
}

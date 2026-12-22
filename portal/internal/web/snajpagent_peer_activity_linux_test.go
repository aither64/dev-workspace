//go:build linux

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func TestSnajpagentPeerRowsKeepIndependentSamples(t *testing.T) {
	rows := []snajpagentPeerActivityRow{
		{Address: "lead", State: "ready"},
		{Address: "implementer0", State: "ready"},
		{Address: "implementer1", State: "ready"},
		{Address: "reviewer0", State: "creating"},
	}
	started := make(chan struct{})
	var calls atomic.Int32
	sampleSnajpagentTeamSeats(t.Context(), len(rows), func(index int) string {
		if rows[index].State == "ready" {
			return rows[index].Address
		}
		return ""
	}, func(ctx context.Context, index int, address string) {
		calls.Add(1)
		switch address {
		case "lead":
			close(started)
			<-ctx.Done()
			// A late positive is no longer a fresh sample.
		case "implementer0":
			<-started
		case "implementer1":
			rows[index].Snapshot = &snajpagentPeerState{CurrentState: "idle", ObservedAtMS: 1}
			return
		default:
			t.Errorf("opened a non-ready peer: %s", address)
		}
		if ctx.Err() == nil {
			rows[index].Snapshot = &snajpagentPeerState{CurrentState: "working", ObservedAtMS: 1}
		}
	})
	if calls.Load() != 3 || rows[0].Snapshot != nil || rows[1].Snapshot == nil ||
		rows[1].Snapshot.CurrentState != "working" || rows[2].Snapshot == nil ||
		rows[2].Snapshot.CurrentState != "idle" || rows[3].Snapshot != nil {
		t.Fatalf("unexpected peer results: %+v", rows)
	}
}

type teamPeerInspectFixture struct {
	*forkFullProofHost
	mu   sync.Mutex
	slow string
}

func (h *teamPeerInspectFixture) ExchangeMember(ctx context.Context, fresh hostcontroller.HostObservation,
	observation supervisor.Observation, uid uint32, operation supervisor.WorkerOperation,
	ref supervisor.WorkerRequestRef, previous ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	delay := 350 * time.Millisecond
	if ref.Member == h.slow {
		delay = 2 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return supervisor.WorkerWireReply{}, ctx.Err()
	case <-timer.C:
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.forkFullProofHost.ExchangeMember(ctx, fresh, observation, uid, operation, ref, previous...)
}

func TestSnajpagentPeerSamplingAllowsReadyInspectBeforeState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _, receipt, spec := snajpagentCompositionFixture(t)
		preset := managedFullTeamFixture(5) // lead and seven Startup members
		op, fixture := newForkFullProofFixture(t, server, receipt, spec, preset)
		fixture.changed = op.Roster.Members[6].Selection.Address
		host := &teamPeerInspectFixture{forkFullProofHost: fixture, slow: op.Roster.Members[5].Selection.Address}
		ctx, cancel := context.WithTimeout(t.Context(), snajpagentTeamReadTimeout-snajpagentTeamPublishReserve)
		defer cancel()
		if _, err := op.Delivery(ctx); err != nil {
			t.Fatal("could not open the Ready fixture store")
		}
		fresh, observation, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
		if err != nil {
			t.Fatal(err)
		}
		verify := func(ctx context.Context, address string) (teamruntime.SnajpagentReadyMember, error) {
			return op.verifyReadyMemberObserved(ctx, address, host, fresh, observation)
		}
		member := op.Roster.Members[0]
		if err := withSnajpagentMemberActivitySample(ctx, func(ctx context.Context) (teamruntime.SnajpagentReadyMember, error) {
			return verify(ctx, member.Selection.Address)
		}, func(ctx context.Context, proof teamruntime.SnajpagentReadyMember) error {
			if proof.Startup == nil || *proof.Startup != *member.Ready.Startup || proof.Worker.Owner.SessionID != member.Ready.SessionID {
				t.Fatal("selected activity did not admit the exact Startup owner")
			}
			return ctx.Err()
		}); err != nil {
			t.Fatalf("selected activity refused the exact Startup member: %v", err)
		}

		roster := make([]teamActivity, len(op.Roster.Members)+1)
		peers := make([]snajpagentPeerActivityRow, len(op.Roster.Members))
		deadlineAtInspect := make([]bool, len(roster))
		start := time.Now()
		sampleSnajpagentTeamSeats(ctx, len(roster), func(index int) string {
			if index == 0 {
				return "lead"
			}
			return op.Roster.Members[index-1].Selection.Address
		}, func(ctx context.Context, index int, address string) {
			if address == "lead" {
				roster[index].Observed = &teamObservedMetrics{CurrentState: "idle"}
				return
			}
			proof, err := verify(ctx, address)
			if err != nil {
				deadlineAtInspect[index] = ctx.Err() == context.DeadlineExceeded
				return
			}
			row := op.Roster.Members[index-1]
			owner := proof.Worker.Owner
			if proof.Startup == nil || *proof.Startup != *row.Ready.Startup || owner.SessionID != row.Ready.SessionID {
				t.Error("sampling admitted an unproved Startup owner")
				return
			}
			// Supply the fixture's passive STATE only after the actual Ready proof.
			state := sessionview.State{Active: true, ActiveTurnID: "fixture-turn"}
			identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
			snapshot, proved := snajpagentActivitySnapshot(state, identity, "")
			if proved && ctx.Err() == nil {
				roster[index].Observed = snajpagentTeamObservedMetrics(snapshot, owner, state, nil, false)
				peers[index-1].Snapshot = &snajpagentPeerState{CurrentState: snapshot.CurrentState, ObservedAtMS: snapshot.ObservedAtMS}
			}
		})
		if roster[0].Observed == nil {
			t.Error("the lead lost its readable status")
		}
		for i := range peers {
			observed, snapshot := roster[i+1].Observed, peers[i].Snapshot
			want := i < 5
			if (observed != nil) != want || (snapshot != nil) != want || deadlineAtInspect[i+1] != (i == 5) {
				t.Errorf("seat %d: roster=%t, peer=%t, deadline before STATE=%t",
					i+1, observed != nil, snapshot != nil, deadlineAtInspect[i+1])
			}
			if want && observed != nil && snapshot != nil &&
				(observed.CurrentState != "working" || snapshot.CurrentState != observed.CurrentState ||
					snapshot.ObservedAtMS != observed.ObservedAtMS || observed.Sent != nil || observed.Tools != nil) {
				t.Error("a proved STATE was misreported or acquired unproved timing counts")
			}
		}
		if host.inspects != 1 || time.Since(start) > 2*time.Second || ctx.Err() != nil {
			t.Fatalf("sampling escaped its shared host or two waves: host checks=%d, elapsed=%v", host.inspects, time.Since(start))
		}

		earlier, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		defer stop()
		sampleSnajpagentTeamSeats(earlier, 1, func(int) string { return member.Selection.Address },
			func(ctx context.Context, _ int, address string) {
				if _, err := verify(ctx, address); err == nil || ctx.Err() != context.DeadlineExceeded {
					t.Error("a peer passed the earlier caller deadline")
				}
			})
	})
}

func TestSnajpagentPeerActivityScopedReadWindow(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s := f.server
	installed := s.config.SnajpagentNew
	s.snajpagentHistory.services.protected.turns = true
	scope := f.audience.receipt
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	original, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	roster := teamruntime.NewSnajpagentRoster(original)
	roster.Revision = 1
	roster.Members = []teamruntime.SnajpagentRosterMember{{
		Selection: teamruntime.MemberSpec{Role: "implementer", Address: "implementer0", Model: "fixture-model",
			Effort: "low", Behavior: "implementer", Access: "workspace_write"},
		AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("d", 64),
		PriorBindingRevision: original.Revision, AddedAt: time.Now().UTC(),
		GrantDigest: strings.Repeat("e", 64), CatalogDigest: strings.Repeat("f", 64), PackageRoot: s.config.PackageRoot,
		ExecutionAccess: "full_access", ToolPolicyDigest: strings.Repeat("f", 64), ConfigDigest: strings.Repeat("a", 64),
	}}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != roster.Scope() || receipt != original.CreationReceiptID {
			t.Fatal("roster fixture crossed its original receipt")
		}
		return ctx.Err()
	}
	verify := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
	func() {
		_, transitionDone, err := s.acquireTransitionContext(t.Context(), unix.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		defer transitionDone()
		runtime, err := session.LockRuntimeExclusiveContext(t.Context(), s.config.AuthorityDir, scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		teamDone, err := teams.LockOperation(t.Context(), scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer teamDone()
		if err := teams.CompleteSnajpagentRoster(t.Context(), bindings, original, nil, roster, admit, verify); err != nil {
			t.Fatal(err)
		}
	}()
	current, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	teamScope := SnajpagentTeamScopeKey(current)
	checks := 0
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	installed.CheckTeam = func(ctx context.Context) error {
		checks++
		if checks == 1 {
			return delayProtectedHostInspect(ctx)
		}
		return ctx.Err()
	}
	request := func(teamScope string) *protectedHistoryResponse {
		return f.mountedRequest(t, "/api/sessions/"+scope.Slug+"/team-stats?peers=lead&roster=1", "", func(r *http.Request) {
			r.Header.Set(SnajpagentTeamScopeHeader, teamScope)
		})
	}
	response := request(teamScope)
	var body struct {
		TeamScope, Roster, Focused string
		Members                    []snajpagentPeerActivityRow
	}
	if response.Code != http.StatusOK || response.flushes != 1 || checks < 2 ||
		json.Unmarshal(response.Body.Bytes(), &body) != nil || body.TeamScope != teamScope || body.Roster != "1" ||
		body.Focused != "lead" || len(body.Members) != 1 || body.Members[0].State != "creating" || body.Members[0].Snapshot != nil {
		t.Fatalf("delayed scoped peer read = %d, checks = %d, response = %s", response.Code, checks, response.Body)
	}
	if crossed := request(strings.Repeat("0", 64)); crossed.Code != http.StatusNotFound || crossed.flushes != 0 {
		t.Fatal("wrong Team scope published a peer sample")
	}
}

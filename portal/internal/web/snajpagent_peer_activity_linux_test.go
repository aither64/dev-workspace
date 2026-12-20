//go:build linux

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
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

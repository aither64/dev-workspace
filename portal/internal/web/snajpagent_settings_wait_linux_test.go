//go:build linux

package web

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/google/uuid"
)

type waitingClientFixture struct {
	backend.WorkerProviderClient
	ready bool
	calls []backend.WorkerProviderChange
}

func (f *waitingClientFixture) RetryRevision(context.Context, backend.Identity, backend.WorkerProviderChange) (string, error) {
	if f.ready {
		return "fresh", nil
	}
	return "", nil
}
func (f *waitingClientFixture) ChangeWithBusy(_ context.Context, _ backend.Identity, change backend.WorkerProviderChange, busy string, remember func(string) error) (backend.WorkerProviderOperation, error) {
	if busy == "proved" {
		return backend.WorkerProviderOperation{State: "failed", Reason: "worker_busy"}, nil
	}
	f.calls = append(f.calls, change)
	result := backend.WorkerProviderOperation{OperationID: change.OperationID, Requested: change}
	switch len(f.calls) {
	case 1:
		if err := remember("proved"); err != nil {
			return result, err
		}
		result.State, result.Reason = "failed", "worker_busy"
	case 2:
		return result, errors.New("lost acknowledgement")
	default:
		result.State = "completed"
		result.Applied = &backend.WorkerProviderState{ProviderID: *change.ProviderID, Model: *change.Model, ReasoningEffort: "high"}
	}
	return result, nil
}
func TestSnajpagentWaitingSelectionRecovery(t *testing.T) {
	s := newTestServer(t)
	s.Close() // simulate shutdown before the background worker can start
	lead := agentbackend.ExecutionHandle{Conversation: agentbackend.ConversationRef{Session: agentbackend.SessionRef{Slug: "sample"}}, Generation: "owner"}
	runtime := new(snajpagentHistoryRuntime)
	grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{handle: lead}}
	fixture := new(waitingClientFixture)
	c := snajpagentProviderClient{access: &snajpagentProviderRequest{server: s, runtime: runtime, grant: grant}, client: fixture}
	provider, model := "gateway", "other"
	change := backend.WorkerProviderChange{OperationID: uuid.NewString(), ExpectedRevision: "first", ProviderID: &provider, Model: &model}
	for range 2 {
		op, err := c.changeOrWait(t.Context(), backend.Identity{}, change)
		if err != nil || op.State != "waiting" || !reflect.DeepEqual(op.Requested, change) {
			t.Fatalf("busy receipt: %+v %v", op, err)
		}
	}
	var w waitingSelection
	load := func() {
		if err := s.loadThreadRecord(waitingSettings, "sample", &w); err != nil {
			t.Fatal(err)
		}
	}
	load()
	finish := func(result backend.WorkerProviderOperation) bool {
		return result.State == "completed" && result.Applied.Model == model
	}
	advance := func() bool { return s.applyWaitingSettings(t.Context(), fixture, backend.Identity{}, w, finish) }
	if w.BusyRequest != "proved" || advance() {
		t.Fatal("busy receipt not recovered")
	}
	load()
	if advance() || len(fixture.calls) != 1 {
		t.Fatal("retried while active")
	}
	fixture.ready = true
	if advance() {
		t.Fatal("lost reply became terminal")
	}
	load()
	if w.Attempt == nil || w.Attempt.OperationID == change.OperationID || w.Attempt.ExpectedRevision != "fresh" {
		t.Fatal("missing durable child")
	}
	if !advance() || len(fixture.calls) != 3 || !reflect.DeepEqual(fixture.calls[1], fixture.calls[2]) {
		t.Fatal("lost reply changed operation")
	}
	grant.audience.handle.Generation = "other"
	if _, found, err := c.savedChange(t.Context(), change.OperationID); found || err != nil {
		t.Fatal("waiting selection crossed generations")
	}
}

func TestSnajpagentWaitingWithoutBrowserGrant(t *testing.T) {
	f, menu := newSelectableProtectedPagingFixture(t, newSnajpagentCompositionPeer())
	s := f.server
	allow := func(ctx context.Context) error { return ctx.Err() }
	s.config.SnajpagentNew = &SnajpagentNewServices{GatewayTurns: GatewayTurnsWrite, ManagedSessionV1: true, CheckOperator: RequireWorkspaceOperator, CheckAuthority: allow, CheckProviderMenu: allow, SelectionMenu: menu}
	runtime := s.snajpagentHistory
	runtime.services.protected.gatewayTurns = GatewayTurnsWrite
	ctx := t.Context()
	if s.checkSnajpagentProviderOperator(ctx, true) == nil || s.checkSnajpagentProviderOperator(WithWorkspaceOperator(ctx, allow), true) != nil {
		t.Fatal("new saves must still require the authenticated connection")
	}
	lead, err := s.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	grant := &snajpagentHistoryGrant{ctx: ctx, audience: lead.audience, scope: uuid.NewString()}
	access, err := s.bindProviderRequest(ctx, lead, grant, "POST", "worker-provider", true)
	lead.release()
	if err != nil {
		t.Fatal(err)
	}
	defer access.release()
	admission, err := access.admit(ctx, access.identity, primaryselection.Change)
	if err != nil {
		t.Fatal(err)
	}
	admission.Release()
	if len(runtime.grants) != 0 {
		t.Fatal("background admission used browser grants")
	}
	s.config.SnajpagentNew.GatewayTurns = GatewayTurnsRead
	if access.check(ctx) == nil {
		t.Fatal("ignored write policy withdrawal")
	}
	s.config.SnajpagentNew.GatewayTurns = GatewayTurnsWrite
	s.config.SnajpagentNew.CheckAuthority = func(context.Context) error { return errors.New("revoked") }
	if access.check(ctx) == nil {
		t.Fatal("ignored package authority withdrawal")
	}
}

type unresolvedFixture struct{ waitingClientFixture }

func (f *unresolvedFixture) ChangeWithBusy(_ context.Context, _ backend.Identity, change backend.WorkerProviderChange, _ string, _ func(string) error) (backend.WorkerProviderOperation, error) {
	f.calls = append(f.calls, change)
	return backend.WorkerProviderOperation{OperationID: change.OperationID, State: "recovery_required", Reason: "selection_unresolved"}, nil
}
func TestSnajpagentWaitingUnresolvedChild(t *testing.T) {
	s := newTestServer(t)
	w := waitingSelection{Attempt: &backend.WorkerProviderChange{OperationID: uuid.NewString()}}
	f := new(unresolvedFixture)
	if !s.applyWaitingSettings(t.Context(), f, backend.Identity{}, w, func(result backend.WorkerProviderOperation) bool {
		return result.State == "recovery_required" && result.OperationID == w.Attempt.OperationID
	}) || len(f.calls) != 1 || f.calls[0] != *w.Attempt {
		t.Fatal("uncertain child retried or left waiting")
	}
}

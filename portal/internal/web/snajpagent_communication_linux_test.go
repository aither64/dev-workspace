package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestCommunicationOmitsMixedBackendCandidates(t *testing.T) {
	f := newProtectedHistoryFixtureWithCommitment(t, false, false, true, "fixture-gateway")
	s := f.server
	scope := f.audience.receipt
	s.config.Codex = communicationTestClient{}
	s.config.TransitionLock = filepath.Join(scope.UserStateRoot, "transition.lock")
	if err := os.WriteFile(s.config.TransitionLock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"source-ordinary", "peer-ordinary"} {
		dir := filepath.Join(scope.Workspace, "work", slug)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"plan.md": "fixture\n", "state.md": "---\nlifecycle: active\n---\n",
			"portal.yml": "schema: 1\nslug: " + slug + "\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: " + slug + "\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	s.snajpagentHistory.services.protected.checkPair = func(ctx context.Context) error { return ctx.Err() }
	allow := true
	managedChecks := 0
	s.config.SnajpagentNew = &SnajpagentNewServices{
		ManagedSessionV1: true,
		HostStateRoot:    s.config.SnajpagentHistory.HostStateRoot,
		CheckTeam: func(ctx context.Context) error {
			managedChecks++
			if !allow {
				return errors.New("test pair withdrawn")
			}
			return ctx.Err()
		},
		CheckOperator: func(ctx context.Context) error { return ctx.Err() },
	}
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	caller, err := session.Find(scope.Workspace, "source-ordinary")
	if err != nil {
		t.Fatal(err)
	}
	request := func() []string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, s.config.BaseURL+"/api/sessions/source-ordinary/communication", nil)
		s.communicationAPI(w, r, caller)
		var view struct{ Candidates []string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatalf("Communication list %d %s", w.Code, w.Body)
		}
		return view.Candidates
	}
	managed, err := communication.EndpointFor(scope.Workspace, scope.UserStateRoot, scope.Slug, false)
	if err != nil || managed.Snajpagent == nil || managed.Conversation() != f.audience.handle.Conversation {
		t.Fatal("managed tracking did not resolve to the original typed lead", managed, err)
	}
	if _, err := session.Find(scope.Workspace, scope.Slug); err == nil {
		t.Fatal("ordinary discovery accepted managed tracking")
	}
	candidates := request()
	if slices.Contains(candidates, scope.Slug) || !slices.Contains(candidates, "peer-ordinary") || managedChecks != 0 {
		t.Fatal("ordinary lead advertised a native contact or lost its ordinary neighbor", candidates, managedChecks)
	}
}

func TestSnajpagentContactWithdrawalRequiresTwoQualifiedEnds(t *testing.T) {
	v2 := supervisor.WorkerRequest{IRCControl: true, HostContextSHA256: strings.Repeat("a", 64)}
	legacy := snajpagentContactSupport{worker: supervisor.WorkerRequest{IRCControl: true}}
	capable := snajpagentContactSupport{worker: v2, advertised: true}
	readError := errors.New("test lost native capability reply")
	for _, tc := range []struct {
		name             string
		ends             [2]snajpagentContactSupport
		revoke, exchange bool
		want             error
	}{
		{name: "two capable", ends: [2]snajpagentContactSupport{capable, capable}, revoke: true, exchange: true},
		{name: "two verified legacy", ends: [2]snajpagentContactSupport{legacy, legacy}, revoke: true},
		{name: "legacy cannot attach", ends: [2]snajpagentContactSupport{legacy, legacy}, want: communication.ErrSnajpagentNativeContact},
		{name: "capable host only", ends: [2]snajpagentContactSupport{capable, legacy}, revoke: true, want: communication.ErrSnajpagentNativeContact},
		{name: "capable client only", ends: [2]snajpagentContactSupport{legacy, capable}, revoke: true, want: communication.ErrSnajpagentNativeContact},
		{name: "unqualified v2", ends: [2]snajpagentContactSupport{legacy, {worker: v2}}, revoke: true, want: communication.ErrSnajpagentNativeContact},
		{name: "capability read failed", ends: [2]snajpagentContactSupport{legacy, {err: readError}}, revoke: true, want: readError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := updateQualifiedSnajpagentContact(tc.ends, tc.revoke, func() error {
				called = true
				return nil
			})
			if called != tc.exchange || !errors.Is(err, tc.want) {
				t.Fatalf("transport exchange %v, error %v; want %v, %v", called, err, tc.exchange, tc.want)
			}
		})
	}
}

type snajpagentContactFenceFixture struct {
	snajpagentHistoryHost
	exchange func(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.ContactRequest, ...int) (supervisor.ContactReply, error)
}

func (f snajpagentContactFenceFixture) ExchangeContact(ctx context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, request supervisor.ContactRequest, fds ...int,
) (supervisor.ContactReply, error) {
	return f.exchange(ctx, fresh, ready, uid, request, fds...)
}

func TestSnajpagentContactFenceUsesRetainedLead(t *testing.T) {
	f := newArchiveFixture(t)
	f.lock(t)
	ctx, scope := t.Context(), f.audience.receipt
	original := f.lead
	store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := teams.LockOperation(ctx, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	saved, err := store.LoadSnajpagentBindingSnapshot(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != f.request.Creation.Session || receipt != original.Spec.ReceiptID {
			t.Fatal("binding publication crossed the original receipt")
		}
		return ctx.Err()
	}
	paired := original
	for i, address := range []string{"architect0", "implementer0", "implementer1", "observer0", "reviewer0"} {
		saved, err = store.AppendSnajpagentMember(ctx, saved, session.BackendConversation{
			Address: address, State: "creating", Incarnation: planDigest(address),
		}, admit)
		if err != nil {
			t.Fatal(err)
		}
		ready := saved.Binding()
		ready.Revision++
		ready.Conversations[i+1].State = "ready"
		ready.Conversations[i+1].NativeID = fmt.Sprintf("%032x", i+1)
		saved, err = store.CompareAndSwapSnajpagent(ctx, saved, ready, admit)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			paired.Binding = saved.Binding()
		}
	}
	full := original
	full.Binding, err = store.LoadRetained(scope.Slug)
	if err != nil || full.Binding.Revision != 13 {
		t.Fatalf("read ready Full binding: %v, revision %d", err, full.Binding.Revision)
	}
	resumed := full
	resumed.Spec.Worker.Action = supervisor.WorkerResume
	resumed.Owner.PID++
	resumed.Owner.StartTicks++
	resumed.Owner.InstanceID = strings.Repeat("a", 32)
	resumed.Spec.Descriptor.ReplacesRequestID = original.Host.RequestID
	resumed.Supervisor.Descriptor = resumed.Spec.Descriptor
	writer := (&snajpagentHistoryLead{custody: resumed, originalBinding: original.Binding}).writerCustody()

	lost := errors.New("lost exact contact reply")
	for _, tc := range []struct {
		name    string
		lead    sessionlaunch.LeadCustody
		outcome string
		lost    error
		alter   func(*sessionlaunch.LeadCustody)
	}{
		{name: "Stop r3", lead: original, outcome: "released"},
		{name: "paired r5", lead: paired, outcome: "released"},
		{name: "Full r13", lead: full, outcome: "released"},
		{name: "Full replacement", lead: resumed, outcome: "released"},
		{name: "Stop replacement r3", lead: writer, outcome: "released"},
		{name: "held contact reply", lead: full, outcome: "held"},
		{name: "uncertain contact reply", lead: full, outcome: "held", lost: lost},
		{name: "wrong schema", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Schema++ }},
		{name: "wrong backend", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Backend = agentbackend.Pi }},
		{name: "wrong contract", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.BackendContract++ }},
		{name: "wrong session", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.SessionIncarnation = planDigest("foreign") }},
		{name: "wrong workspace", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Workspace += "-other" }},
		{name: "wrong slug", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Slug += "-other" }},
		{name: "wrong receipt", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.CreationReceiptID = planDigest("foreign") }},
		{name: "wrong binding state", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.State = "creating" }},
		{name: "unpublished revision", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Revision = 2 }},
		{name: "missing lead", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Conversations = nil }},
		{name: "wrong lead row", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Conversations[0] = l.Binding.Conversations[1] }},
		{name: "wrong lead state", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Conversations[0].State = "creating" }},
		{name: "wrong lead incarnation", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Binding.Conversations[0].Incarnation = planDigest("foreign") }},
		{name: "wrong native owner", lead: full, alter: func(l *sessionlaunch.LeadCustody) { l.Owner.SessionID = strings.Repeat("b", 32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lead := tc.lead
			lead.Binding.Conversations = slices.Clone(lead.Binding.Conversations)
			if tc.alter != nil {
				tc.alter(&lead)
			}
			want := supervisor.ContactRequest{Version: 1, Operation: supervisor.ContactFence,
				Lead: supervisor.ContactLead{Conversation: f.audience.handle.Conversation,
					Supervisor: lead.Supervisor.WorkerHost(), Owner: lead.Owner}}
			calls := 0
			host := snajpagentContactFenceFixture{exchange: func(ctx context.Context, fresh hostcontroller.HostObservation,
				ready supervisor.Observation, uid uint32, request supervisor.ContactRequest, fds ...int,
			) (supervisor.ContactReply, error) {
				calls++
				if tc.outcome == "" || fresh != lead.Running || ready != lead.Supervisor || uid != lead.Spec.WorkspaceUID ||
					request != want || len(fds) != 0 {
					t.Fatalf("unexpected contact fence request: %+v", request)
				}
				return supervisor.ContactReply{Request: request, Outcome: tc.outcome}, tc.lost
			}}
			closed, err := exchangeSnajpagentContactFence(ctx, host, lead.Running, lead.Supervisor, lead)
			wantClosed := tc.outcome == "released"
			if closed != wantClosed || wantClosed && err != nil || !wantClosed && !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) ||
				tc.lost != nil && !errors.Is(err, tc.lost) || (calls == 1) != (tc.outcome != "") {
				t.Fatalf("closed=%t, exchange calls=%d, error=%v", closed, calls, err)
			}
		})
	}
}

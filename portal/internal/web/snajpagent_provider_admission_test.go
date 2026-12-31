//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func managedProviderAdmissionFixture(t *testing.T) *protectedHistoryFixture {
	t.Helper()
	f := newProtectedHistoryFixtureWithCommitment(t, false, false, true, "fixture-gateway")
	providerTestCatalog(t, new(Server), "http://127.0.0.1:1")
	s := f.server
	s.config.TransitionLock = filepath.Join(s.config.UserStateRoot, "transition.lock")
	if err := os.WriteFile(s.config.TransitionLock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	current := func(ctx context.Context) error { return ctx.Err() }
	s.snajpagentHistory.services.protected.checkPair = current
	s.config.SnajpagentNew = &SnajpagentNewServices{
		ManagedSessionV1: true, HostStateRoot: s.config.SnajpagentHistory.HostStateRoot,
		GatewayTurns: GatewayTurnsWrite, CheckTeam: current, CheckOperator: current,
	}
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{
		SchemaVersion: 6, ExecutionAccess: "full_access", CatalogDigest: strings.Repeat("a", 64),
		DefaultTeam: "fixture", Teams: map[string]agentteams.Team{"fixture": {
			MaxOpenAgents: 3, Roles: map[string]agentteams.Role{"implementer": {
				Model: "model", Effort: "high", Behavior: "implementer", Purpose: "implementation",
				Instructions: "Implement the fixture.", Access: "workspace_write",
			}},
		}},
	}}
	return f
}

func TestSnajpagentProviderAdmissionUsesExactReadyTracking(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	path := filepath.Join(scope.Workspace, "work", scope.Slug, session.ManifestName)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err != nil {
		t.Fatal(err)
	}
	if err := s.requireProviderAdmission(scope.Slug); err == nil {
		t.Fatal("ordinary admission accepted schema 8")
	}
	if err := s.requireProviderAdmission("missing"); err != nil {
		t.Fatal("ordinary missing-tracking recovery changed", err)
	}
	if err := s.requireSnajpagentProviderAdmission("missing"); err == nil {
		t.Fatal("managed admission accepted missing tracking")
	}
	for name, manifest := range map[string]string{
		"creating":  strings.NewReplacer("state: ready", "state: creating", "initial_goal_sent: true", "initial_goal_sent: false").Replace(string(original)),
		"foreign":   strings.Replace(string(original), "slug: "+scope.Slug, "slug: foreign", 1),
		"ordinary":  "schema: 1\nslug: " + scope.Slug + "\nrepositories: []\n",
		"malformed": "[",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil {
				t.Fatal("changed tracking admitted")
			}
		})
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(scope.Workspace, "archive", scope.Slug)
	if err := os.MkdirAll(archive, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"plan.md": "# Fixture\n", "state.md": "---\nlifecycle: archived\n---\n",
		session.ManifestName: string(original) + "archive_operation_id: " + strings.Repeat("c", 64) +
			"\nfinalized_at: '2026-12-13T12:00:00Z'\n",
	} {
		if err := os.WriteFile(filepath.Join(archive, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil || !strings.Contains(err.Error(), "duplicate session") {
		t.Fatalf("duplicate tracking: %v", err)
	}
	if err := os.Rename(archive, filepath.Join(scope.Workspace, "archive", "former")); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(filepath.Dir(path), "state.md")
	if err := os.WriteFile(state, []byte("---\nlifecycle: complete\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil {
		t.Fatal("terminal tracking admitted")
	}
	if err := s.requireSnajpagentTeamAdmission(scope.Slug); err != nil {
		t.Fatalf("completed live team: %v", err)
	}
	writeWebTrackingFiles(t, filepath.Dir(path), "abandoned")
	if err := s.requireSnajpagentTeamAdmission(scope.Slug); err == nil {
		t.Fatal("abandoned team admitted")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); !errors.Is(err, session.ErrIncompleteSnajpagentTracking) {
		t.Fatalf("incomplete tracking: %v", err)
	}
}

func TestSnajpagentProviderAdmissionPreservesProviderReservations(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	path, err := codexproviders.StatePath(scope.UserStateRoot, scope.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	catalog, _, err := s.providerState()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, strategy, target string
		hold                   bool
	}{
		{name: "global", hold: true},
		{name: "same scoped", strategy: "scoped-v1", target: scope.Slug, hold: true},
		{name: "other scoped", strategy: "scoped-v1", target: "other"},
		{name: "same fork", strategy: "fork-v2", target: scope.Slug, hold: true},
		{name: "other fork", strategy: "fork-v2", target: "other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := codexproviders.State{Schema: 4, Workspace: scope.WorkspaceName, Root: scope.Workspace,
				Socket: s.config.CodexSocket, Active: "pool", BindingRevision: 1,
				Bindings: map[string]codexproviders.SessionBinding{}, Workers: map[string]codexproviders.WorkerSelection{}}
			state.Operation = &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
				Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "preparing",
				Strategy: test.strategy, Session: test.target, Blockers: []string{}}
			if test.target != "" {
				state.Operation.Sessions = []string{test.target}
				state.Operation.Roots = map[string]string{test.target: "fixture-codex-root"}
			}
			writeWorkerReaderJSON(t, path, state)
			if _, _, err := s.providerState(); err != nil {
				t.Fatalf("invalid reservation fixture: %v", err)
			}
			if err := s.requireSnajpagentProviderAdmission(scope.Slug); (err != nil) != test.hold ||
				test.hold && !strings.Contains(err.Error(), "provider transition is reserved") {
				t.Fatalf("target admission: %v", err)
			}
		})
	}

	binding := codexproviders.SessionBinding{RootThreadID: "original-root", Incarnation: strings.Repeat("b", 64),
		Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{
			"original-root": {Member: "lead", ThreadID: "child", Provider: "openai",
				OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)},
		}}
	writeWorkerReaderJSON(t, path, codexproviders.State{Schema: 3, Workspace: scope.WorkspaceName, Root: scope.Workspace,
		Socket: s.config.CodexSocket, Active: "openai", BindingRevision: 1,
		Bindings: map[string]codexproviders.SessionBinding{scope.Slug: binding}})
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil || !strings.Contains(err.Error(), "retained binding has no marked manifest") {
		t.Fatalf("same-slug Codex binding: %v", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil {
		t.Fatal("invalid provider state admitted")
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "absent"))
	if err := s.requireSnajpagentProviderAdmission(scope.Slug); err == nil {
		t.Fatal("removed catalog hid existing provider state")
	}
}

func TestSnajpagentTeamAddReachesIndependentGuard(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := store.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	const addID = "12345678-1234-4234-8234-123456789012"
	const body = `{"action":"add","messageId":"` + addID + `","role":"implementer"}`
	header := SnajpagentTeamScopeKey(binding)
	request := func() *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.config.BaseURL+"/api/sessions/"+scope.Slug+"/team", strings.NewReader(body))
		r.Header.Set("Origin", s.config.BaseURL)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(SnajpagentTeamScopeHeader, header)
		return r
	}
	checks := 0
	s.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error {
		checks++
		return ctx.Err()
	}
	read := func() bool {
		t.Helper()
		lead, err := s.openProtectedHistoryLead(t.Context(), scope)
		if err != nil {
			t.Fatal(err)
		}
		defer lead.release()
		var page pageData
		s.setSnajpagentTeamPage(t.Context(), request(), &page, lead)
		return page.TeamView != nil && page.TeamView.CanAdd
	}
	op, err := OpenSnajpagentTeamScope(t.Context(), s.snajpagentTeamRequestConfig(request(), scope.Slug), true, true, addID, nil)
	if err != nil {
		t.Fatalf("admit exact Ready Team write: %v", err)
	}
	if err := op.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	openChecks := checks
	post := func(r *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		checks = 0
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	// The Add action rechecks admission after validating the role, then
	// refuses here because this disposable fixture has no host helper.
	if w := post(request()); w.Code != http.StatusConflict || checks != openChecks+1 {
		t.Fatalf("Add did not reach the later action guard: status=%d checks=%d open=%d body=%s", w.Code, checks, openChecks, w.Body)
	}
	if !read() {
		t.Fatal("write-eligible Ready Team did not offer Add")
	}
	s.config.SnajpagentNew.GatewayTurns = GatewayTurnsRead
	if w := post(request()); w.Code != http.StatusConflict || checks >= openChecks || read() {
		t.Fatalf("read-only Team admitted Add: status=%d checks=%d", w.Code, checks)
	}
	s.config.SnajpagentNew.GatewayTurns = GatewayTurnsWrite
	wrong := request()
	wrong.Header.Set(SnajpagentTeamScopeHeader, strings.Repeat("0", 64))
	if w := post(wrong); w.Code != http.StatusNotFound || checks != 0 {
		t.Fatalf("wrong scope reached the operation: status=%d checks=%d", w.Code, checks)
	}
	s.config.SnajpagentNew.CheckOperator = func(context.Context) error { return errors.New("operator withdrawn") }
	if w := post(request()); w.Code != http.StatusConflict {
		t.Fatalf("withdrawn operator: status=%d", w.Code)
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := teams.LoadSnajpagent(scope.Slug); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused Add reserved a roster: %v", err)
	}
	if after, err := store.LoadRetained(scope.Slug); err != nil || !reflect.DeepEqual(after, binding) {
		t.Fatalf("refused Add changed the binding: %v", err)
	}
}

func TestSnajpagentCommunicationPostReachesSourceAndPairChecks(t *testing.T) {
	f := managedProviderAdmissionFixture(t)
	s, scope := f.server, f.audience.receipt
	s.config.Codex = communicationTestClient{}
	writeWorkerReaderJSON(t, filepath.Join(s.config.PackageRoot, "share", "workspace-portal", "runtime-contract.json"),
		map[string]any{"piTeamRecords": session.PiTeamRecords()})
	caller, err := communication.EndpointFor(scope.Workspace, scope.UserStateRoot, scope.Slug, false)
	if err != nil {
		t.Fatal(err)
	}
	header := PiConversationScope(caller.Conversation())
	post := func(value string) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"action":"allow","peer":%q,"approval":"Fixture consent."}`, scope.Slug)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.config.BaseURL+"/api/sessions/"+scope.Slug+"/communication", strings.NewReader(body))
		r.Header.Set("Origin", s.config.BaseURL)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Workspace-Conversation-Scope", value)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := post(header); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "choose another session") {
		t.Fatalf("exact managed POST did not reach pair validation: %d %s", w.Code, w.Body)
	}
	if w := post(strings.Repeat("0", 64)); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "scope") || strings.Contains(w.Body.String(), "choose another session") {
		t.Fatalf("wrong source scope passed validation: %d %s", w.Code, w.Body)
	}
	s.config.SnajpagentNew.CheckOperator = func(context.Context) error { return errors.New("operator withdrawn") }
	if w := post(header); w.Code != http.StatusNotFound {
		t.Fatalf("withdrawn operator: %d %s", w.Code, w.Body)
	}
	service, err := s.communicationService()
	if err != nil {
		t.Fatal(err)
	}
	view, err := service.ReadEndpoint(t.Context(), caller)
	if err != nil || len(view.Grants) != 0 || len(view.Messages) != 0 {
		t.Fatalf("refused Communication changed durable state: %v", err)
	}
}

func TestPortalMutationProviderAdmissionRechecksBeforeEffect(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		failAt int
		status int
	}{{1, http.StatusServiceUnavailable}, {2, http.StatusConflict}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		checks := 0
		s.withPortalMutationProviderAdmission(w, r, func() error {
			checks++
			if checks == test.failAt {
				return errors.New("provider admission withdrawn")
			}
			return nil
		}, func(*piPackageInvocation) { t.Fatal("withdrawal reached the effect") })
		if checks != test.failAt || w.Code != test.status || !strings.Contains(w.Body.String(), "provider admission withdrawn") {
			t.Fatalf("withdrawal at check %d: checks=%d response=%d %s", test.failAt, checks, w.Code, w.Body)
		}
	}
}

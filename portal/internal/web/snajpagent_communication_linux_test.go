package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestCommunicationListsOnlyAdmittedManagedPeer(t *testing.T) {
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
	if !slices.Contains(candidates, scope.Slug) || !slices.Contains(candidates, "peer-ordinary") || managedChecks == 0 {
		t.Fatal("fresh managed admission omitted a valid peer", candidates, managedChecks)
	}
	allow = false
	candidates = request()
	if slices.Contains(candidates, scope.Slug) || !slices.Contains(candidates, "peer-ordinary") {
		t.Fatal("withdrawn managed pair stayed visible or affected the ordinary neighbor", candidates)
	}
}

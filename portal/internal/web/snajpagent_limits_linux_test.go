package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"golang.org/x/sys/unix"
)

func TestSnajpagentSidebarLimitsUseAcceptedGateway(t *testing.T) {
	s := newTestServer(t)
	key := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(key, []byte("fixture-gateway-key"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var rotate atomic.Bool
	var admitted atomic.Bool
	admitted.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer fixture-gateway-key" {
			t.Error("limits used an unexpected method, route or credential")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if rotate.Load() {
			if err := os.WriteFile(key, []byte("rotated-gateway-key"), 0600); err != nil {
				t.Error(err)
			}
		}
		_, _ = fmt.Fprint(w, `{"account_pool_usage":{"primary":75,"secondary":0}}`)
	}))
	defer upstream.Close()
	provider := codexproviders.Provider{ID: "fixture-gateway", Kind: "codex-lb", Label: "Fixture Gateway", BaseURL: upstream.URL + "/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Digest: "fixture-1", InitialProvider: "openai", Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription", Label: "Unrelated account"}, provider,
	}}
	s.config.SnajpagentNew = &SnajpagentNewServices{
		GatewayProvider: provider.ID, GatewayTurns: GatewayTurnsRead, ManagedSessionV1: true,
		CheckOperator: func(ctx context.Context) error {
			if !admitted.Load() {
				return errors.New("operator withdrawn")
			}
			return ctx.Err()
		},
		readProviderCatalog: func() (codexproviders.Catalog, error) { return catalog, nil },
	}
	request := snajpagentNewRequest{HostProvider: provider.ID, Profile: providerconfig.Gateway, Model: "fixture-model", Effort: "high"}
	config, err := s.installedSnajpagentSelection(request)
	if err != nil {
		t.Fatal(err)
	}
	// First isolate the in-flight comparison. Both key versions qualify
	// by age against this synthetic receipt.
	lead := &snajpagentHistoryLead{receipt: snajpagentCreationReceipt{Request: request, AcceptedAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}}
	ini, err := prepareSnajpagentLeadConfig(config, lead.receipt.Snajpagent, nil)
	if err != nil {
		t.Fatal(err)
	}
	lead.receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
	lead.custody.Spec.Worker.ConfigDigest = lead.receipt.Snajpagent.ConfigDigest
	read := func(want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.snajpagentProviderLimits(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/provider-limits", nil), lead)
		if w.Code != want || strings.Contains(w.Body.String(), key) || strings.Contains(w.Body.String(), "gateway-key") || strings.Contains(w.Body.String(), "Unrelated account") {
			t.Fatalf("limits status %d, want %d", w.Code, want)
		}
		return w
	}
	var result codexLimitsSnapshot
	if err := json.Unmarshal(read(http.StatusOK).Body.Bytes(), &result); err != nil || result.Provider != provider.Public() ||
		len(result.Windows) != 2 || result.Windows[0].UsedPercent != 25 || result.Windows[1].UsedPercent != 100 || result.CanReset {
		t.Fatalf("limits snapshot = %+v, %v", result, err)
	}
	read(http.StatusOK)
	admitted.Store(false)
	read(http.StatusServiceUnavailable)
	admitted.Store(true)
	lead.receipt.Request.Profile = providerconfig.Subscription
	read(http.StatusServiceUnavailable)
	lead.receipt.Request.Profile = providerconfig.Gateway
	lead.custody.Spec.Worker.AllowPrimarySelection = true
	read(http.StatusServiceUnavailable)
	lead.custody.Spec.Worker.AllowPrimarySelection = false
	catalog.Providers[1].BaseURL += "/changed"
	read(http.StatusServiceUnavailable)
	catalog.Providers[1] = provider
	if calls.Load() != 1 {
		t.Fatalf("unexpected upstream calls on cache or refusal: %d", calls.Load())
	}
	catalog.Digest = "fixture-2"
	rotate.Store(true)
	read(http.StatusServiceUnavailable)

	// Model an inode timestamp trailing the receipt clock even though
	// rotation has already happened. Use the actual rotated key so the
	// admission check must reject it before sending another GET.
	var rotated unix.Stat_t
	if err := unix.Lstat(key, &rotated); err != nil {
		t.Fatal(err)
	}
	changed := time.Unix(rotated.Ctim.Sec, rotated.Ctim.Nsec)
	for _, accepted := range []time.Time{changed.Add(time.Millisecond), time.Unix(rotated.Ctim.Sec+1, 0)} {
		lead.receipt.AcceptedAt = accepted.UTC().Format(time.RFC3339Nano)
		read(http.StatusServiceUnavailable)
	}
	if calls.Load() != 2 {
		t.Fatalf("unexpected upstream calls after credential rotation: %d", calls.Load())
	}
}

func TestProtectedSidebarBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the protected sidebar fixture")
	}
	s := newTestServer(t)
	scope, teamScope := strings.Repeat("a", 64), strings.Repeat("b", 64)
	portal := s.Handler()
	repositories := []session.Repository{
		{Name: "fixture-app", Project: "fixture-app", Branch: "fixture"},
		{Name: "fixture-tools", Project: "fixture-tools", Branch: "fixture"},
		{Name: "fixture-web", Project: "fixture-web", Branch: "fixture"},
	}
	browser := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		currentScope := scope
		if r.Header.Get("X-Fixture-Repository-Grant") == "renewed" {
			currentScope = strings.Repeat("c", 64)
		}
		switch r.URL.Path {
		case "/sidebar-fixture/":
			foreground := r.URL.Query().Get("fixture") == "foreground"
			team := &teamManagementView{RosterRevision: 1, Rows: []teamMemberView{{Address: "lead"}}}
			directKey := ""
			if foreground {
				team.Rows = append(team.Rows, teamMemberView{Address: "worker", Scope: strings.Repeat("e", 64), ProtectedHistory: true})
				directKey = strings.Repeat("f", 64)
			}
			s.render(w, "session", pageData{
				Session: &session.Summary{Manifest: session.Manifest{Slug: "sidebar-fixture", Sensitive: true}},
				BaseURL: "https://workspace.example", SessionBackend: "snajpagent", ProtectedLead: true,
				ProtectedPaging: true, ProtectedTurns: true, ProtectedNavigation: true, ProtectedTeam: true, TeamOperatorScope: teamScope,
				ConversationScope: currentScope, ProtectedContinuity: strings.Repeat("d", 64),
				TeamCount:         countSnapshot{Known: true, Value: 2},
				RepositoryCount:   countSnapshot{Known: true, Value: len(repositories)},
				Repositories:      s.repository.Skeleton("sidebar-fixture", repositories, false),
				TeamView:          team,
				ProtectedActivity: foreground,
				ProtectedComposer: foreground, ProtectedDirectKey: directKey,
			})
		case "/sidebar-codex-fixture/":
			s.render(w, "session", pageData{
				Session: &session.Summary{Manifest: session.Manifest{Slug: "sidebar-codex-fixture", Codex: session.Codex{ThreadID: "sidebar-thread"}}},
				BaseURL: "https://workspace.example", SessionBackend: "codex", SelectedThreadID: "sidebar-thread",
				HasConversation: true, ConversationReady: true,
				Repositories: s.repository.Skeleton("sidebar-codex-fixture", repositories[:2], false),
			})
		case "/api/sessions/sidebar-codex-fixture/details":
			fixture := &session.Summary{Manifest: session.Manifest{Slug: "sidebar-codex-fixture"}}
			var list strings.Builder
			if err := s.templates.ExecuteTemplate(&list, "repositories", pageData{
				Session: fixture, Repositories: s.repository.Skeleton(fixture.Slug, repositories[:2], false),
			}); err != nil {
				http.Error(w, "fixture render failed", http.StatusInternalServerError)
				return
			}
			s.writeJSON(w, http.StatusOK, map[string]any{"repositoriesHTML": list.String(), "repositoryCount": 2})
		case "/api/sessions/sidebar-fixture/repository-states", "/api/sessions/sidebar-fixture/repository-histories",
			"/api/sessions/sidebar-codex-fixture/repository-states", "/api/sessions/sidebar-codex-fixture/repository-histories":
			s.writeJSON(w, http.StatusOK, map[string]any{"repositories": []any{}})
		case "/api/sessions/sidebar-fixture/provider-limits", "/api/sessions/sidebar-fixture/details":
			if r.Method != http.MethodGet || r.Header.Get(snajpagentConversationScopeHeader) != currentScope {
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/api/sessions/sidebar-fixture/provider-limits" {
				if r.Header.Get("X-Fixture-Limits") == "unavailable" {
					s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Limits unavailable."})
					return
				}
				s.writeJSON(w, http.StatusOK, map[string]any{"provider": map[string]any{"label": "Fixture Gateway"},
					"windows": []map[string]int{{"windowDurationMins": 10080, "usedPercent": 24}}})
				return
			}
			if r.URL.RawQuery == "section=repository-count" {
				count, responseScope := countSnapshot{Known: true, Value: 3}, currentScope
				switch r.Header.Get("X-Fixture-Repository-Count") {
				case "added":
					count.Value = 4
				case "removed":
					count.Value = 2
				case "partial":
					count.Value, count.Stale = 1, true
				case "unavailable":
					count = countSnapshot{}
				case "wrong-scope":
					count.Value, responseScope = 99, teamScope
				}
				s.writeJSON(w, http.StatusOK, map[string]any{"conversationScope": responseScope, "repositoryCountSnapshot": count})
				return
			}
			if r.URL.RawQuery != "section=repositories" {
				http.NotFound(w, r)
				return
			}
			current := repositories
			switch r.Header.Get("X-Fixture-Repository-List") {
			case "changed":
				current = []session.Repository{
					{Name: "fixture-successor", Project: "fixture-successor", Branch: "fixture"},
					repositories[1], repositories[2],
				}
			case "removed":
				current = repositories[1:]
			case "unavailable":
				s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Repositories unavailable."})
				return
			}
			summary := &session.Summary{Manifest: session.Manifest{Slug: "sidebar-fixture"}}
			statuses := s.repository.Skeleton(summary.Slug, current, false)
			statuses[0].PushStatus = repository.PushStatusExactlyPushed
			var list strings.Builder
			if err := s.templates.ExecuteTemplate(&list, "repositories", pageData{
				Session: summary, Repositories: statuses,
			}); err != nil {
				http.Error(w, "fixture render failed", http.StatusInternalServerError)
				return
			}
			s.writeJSON(w, http.StatusOK, map[string]any{"conversationScope": currentScope,
				"repositoriesHTML": list.String(), "repositoryCount": len(current)})
		case "/api/sessions/sidebar-fixture/team-stats":
			if r.Method != http.MethodGet || r.URL.RawQuery != "roster=1" || r.Header.Get(SnajpagentTeamScopeHeader) != teamScope {
				http.NotFound(w, r)
				return
			}
			s.writeJSON(w, http.StatusOK, map[string]any{"teamScope": teamScope, "roster": "1", "members": []teamActivity{
				{Address: "lead", State: "ready"}, {Address: "implementer0", State: "ready"}, {Address: "reviewer0", State: "ready"},
			}})
		default:
			portal.ServeHTTP(w, r)
		}
	}))
	defer browser.Close()
	cmd := exec.CommandContext(t.Context(), "node", "snajpagent_sidebar_browser_test.cjs", browser.URL)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("protected sidebar browser: %v\n%s", err, output)
	}
	if len(output) != 0 {
		t.Logf("%s", output)
	}
}

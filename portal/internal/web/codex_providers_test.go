package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestProviderRequestFailureRetainsPrivateHostFacts(t *testing.T) {
	s := newTestServer(t)
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	var privateLog bytes.Buffer
	s.config.Logger = log.New(&privateLog, "", 0)
	bin := filepath.Join(s.config.HostProfile, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	const canary = "private-host-error-canary"
	stderr := canary + "\nquote=\" backslash=\\ escape=\x1b\t" + strings.Repeat("x", 5000) + "public-tail-after-cap"
	script := "#!/bin/sh\nprintf x >> " + quote(calls) + "\nprintf '%s' " + quote(stderr) + " >&2\nexit 23\n"
	if err := os.WriteFile(filepath.Join(bin, "workspace-host"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/codex-providers/switch", strings.NewReader(`{"providerId":"openai","idempotencyKey":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}`))
	request.Header.Set("Origin", "https://workspace.example.test")
	s.Handler().ServeHTTP(response, request)
	const publicBody = "{\"error\":\"Provider request could not be accepted. Refresh its status and retry.\"}\n"
	if response.Code != http.StatusConflict || response.Body.String() != publicBody || strings.Contains(response.Body.String(), canary) {
		t.Fatal("private failure changed the public provider refusal")
	}
	invocations, err := os.ReadFile(calls)
	if err != nil || string(invocations) != "x" {
		t.Fatal("provider failure repeated or omitted the host command")
	}
	entry := privateLog.String()
	if strings.Count(entry, "provider request host failure") != 1 || strings.Count(entry, "\n") != 1 {
		t.Fatal("host failure was not retained in one escaped private log entry")
	}
	prefixAt := strings.LastIndex(entry, "stderr_prefix=")
	if prefixAt < 0 {
		t.Fatal("private host stderr field was missing")
	}
	retained, err := strconv.Unquote(strings.TrimSuffix(entry[prefixAt+len("stderr_prefix="):], "\n"))
	if err != nil || len(retained) != 4096 {
		t.Fatalf("private host stderr prefix was not bounded: bytes=%d", len(retained))
	}
	for _, fact := range []string{"action=request", "error_type=*exec.ExitError", `error="exit status 23"`, `command_context="<nil>"`, `request_context="<nil>"`, `process_state="exit status 23"`, "exit_code=23", "stderr_at_limit=true", "stderr_prefix=" + strconv.Quote(stderr[:4096])} {
		if !strings.Contains(entry, fact) {
			t.Fatal("private host failure facts were missing or changed")
		}
	}
	if strings.Contains(entry, "public-tail-after-cap") || strings.ContainsRune(entry, '\x1b') || strings.ContainsRune(entry, '\t') {
		t.Fatal("host failure log exceeded its prefix or emitted raw controls")
	}
}

func providerTestCatalog(t *testing.T, s *Server, endpoint string) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "private-token")
	if err := os.WriteFile(token, []byte("test-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "pool", Providers: []codexproviders.Provider{
		{ID: "openai", Label: "Subscription", Kind: "subscription"},
		{ID: "pool", Label: "Pool", Kind: "codex-lb", BaseURL: endpoint + "/v1", TokenFile: token},
	}}
	data, _ := json.Marshal(catalog)
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", path)
	s.config.WorkspaceName = "test-workspace"
	s.config.UserStateRoot = t.TempDir()
}

func TestProviderPreviewUsesIndependentLimitsAndHidesPrivateCatalog(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		if r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("invalid trusted upstream request")
		}
		_, _ = w.Write([]byte(`{"limits":[],"account_pool_usage":{"primary":75,"secondary":null}}`))
	}))
	defer upstream.Close()
	s := newTestServer(t)
	defer s.Close()
	providerTestCatalog(t, s, upstream.URL)
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/api/codex-providers", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"active":"pool"`) {
		t.Fatalf("catalog unavailable: %d %s", response.Code, response.Body.String())
	}
	for _, secret := range []string{upstream.URL, "private-token", "test-secret", "tokenFile", "baseURL"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatal("private provider catalog exposed")
		}
	}
	snapshot, err := s.loadProviderLimits(context.Background(), "pool")
	if err != nil || len(snapshot.Windows) != 1 || snapshot.Windows[0].UsedPercent != 25 || snapshot.CanReset {
		t.Fatalf("unexpected pool limits: %#v %v", snapshot, err)
	}
	if _, err := s.loadProviderLimits(context.Background(), "pool"); err != nil || upstreamCalls != 1 {
		t.Fatal("provider cache did not coalesce reads")
	}
	view, err := s.providerView()
	if err != nil || view.Active != "pool" {
		t.Fatal("preview changed active selection")
	}
	for _, action := range []string{"switch", "cancel"} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/codex-providers/"+action, strings.NewReader(`{}`))
		request.Header.Set("Origin", "https://foreign.example.test")
		s.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("foreign origin accepted: %d", response.Code)
		}
	}
}

func TestProviderMemberCountsOptionalScope(t *testing.T) {
	fixture := newCurrentRouteFixture(t, 1)
	summary, err := session.Find(fixture.s.config.Workspace, "bound")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		fixture.s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	response := read("/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity)
	var view providerView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Session != "bound" || view.MemberCounts.Identity != identity || view.MemberCounts.Counts["openai"] != 2 || view.MemberCounts.RosterRevision == "" || view.MemberCounts.BindingRevision != "2" || !messageDigestPattern.MatchString(view.MemberCounts.Generation) {
		t.Fatalf("member counts = %d %s", response.Code, response.Body.String())
	}
	generationInput := strings.Join([]string{fixture.s.config.PackageRoot, fixture.state.Bindings["bound"].Incarnation, identity}, "\x00")
	generation := sha256.Sum256([]byte(generationInput))
	if view.MemberCounts.Generation != hex.EncodeToString(generation[:]) {
		t.Fatalf("member count generation includes revision-varying input: %s", view.MemberCounts.Generation)
	}
	store, err := teamruntime.NewStore(fixture.s.config.UserStateRoot, fixture.s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	response = read("/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity)
	release()
	view = providerView{}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Counts["openai"] != 2 || view.Active != "openai" {
		t.Fatalf("validated warm member count waited for team admission = %d %s", response.Code, response.Body.String())
	}
	if _, err := store.Update(context.Background(), "bound", "origin", false, func(*teamruntime.Roster) error { return nil }); err != nil {
		t.Fatal(err)
	}
	release, err = store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	response = read("/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity)
	release()
	view = providerView{}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "unavailable" || view.MemberCounts.Reason != "route_changed" || view.Active != "openai" {
		t.Fatalf("changed warm member count bypassed cold admission = %d %s", response.Code, response.Body.String())
	}
	response = read("/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity)
	view = providerView{}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Counts["openai"] != 2 {
		t.Fatalf("released member count did not recover = %d %s", response.Code, response.Body.String())
	}
	if view.MemberCounts.ObservedAt == "" {
		t.Fatal("known member count omitted its observation time")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := fixture.s.providerMemberCounts(canceled, "bound", identity, []codexproviders.PublicProvider{{ID: "openai"}}); got.Reason != "canceled" {
		t.Fatalf("canceled member count = %#v", got)
	}
	if response := read("/api/codex-providers?memberSession=bound"); response.Code != http.StatusBadRequest {
		t.Fatalf("unpaired member scope = %d %s", response.Code, response.Body.String())
	}
	response = read("/api/codex-providers?memberSession=bound&memberIdentity=" + strings.Repeat("f", 64))
	view = providerView{}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "unavailable" || view.MemberCounts.Counts != nil || view.MemberCounts.Reason != "identity_changed" {
		t.Fatalf("changed member identity = %d %s", response.Code, response.Body.String())
	}
	if err := os.WriteFile(filepath.Join(summary.Workspace, summary.Root, summary.Slug, "state.md"), []byte("---\nlifecycle: archived\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	response = read("/api/codex-providers?memberSession=bound&memberIdentity=" + identity)
	view = providerView{}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "unsupported" || view.MemberCounts.Reason != "unsupported_scope" {
		t.Fatalf("archived member scope = %d %s", response.Code, response.Body.String())
	}
}

func TestProviderMemberCountsWarmPageSeed(t *testing.T) {
	fixture, identity := providerMemberCountsFullCaller(t, 3)
	readProviderMemberCounts(t, fixture, identity, 3)
	store, err := teamruntime.NewStore(fixture.s.config.UserStateRoot, fixture.s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	seed := fixture.s.providerOverviewJSON(context.Background(), "bound", identity)
	release()
	var view providerView
	if seed == "" || json.Unmarshal([]byte(seed), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Counts["openai"] != 4 {
		t.Fatalf("validated warm page seed = %q", seed)
	}
	if _, err := store.Update(context.Background(), "bound", "origin", false, func(*teamruntime.Roster) error { return nil }); err != nil {
		t.Fatal(err)
	}
	release, err = store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	seed = fixture.s.providerOverviewJSON(context.Background(), "bound", identity)
	release()
	if seed != "" {
		t.Fatalf("changed cached aggregate seeded a page without cold admission: %s", seed)
	}
}

func TestProviderOverviewSeedIsEscapedInSessionPage(t *testing.T) {
	server := newTestServer(t)
	response := httptest.NewRecorder()
	server.render(response, "session", pageData{
		Session: &session.Summary{Manifest: session.Manifest{Slug: "bound"}}, SessionBackend: "codex",
		ProviderOverviewJSON: `{"providers":[{"id":"openai","label":"</div><script>private</script>"}]}`,
	})
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Count(body, "data-provider-overview=") != 1 || strings.Contains(body, "<script>private</script>") || !strings.Contains(body, `data-provider-overview="{`) {
		t.Fatalf("provider seed was missing or unescaped: %d %s", response.Code, body)
	}
}

func TestProviderMemberCountsWarmCacheHardInvalidation(t *testing.T) {
	for _, test := range []struct {
		name   string
		reason string
		change func(*testing.T, *currentRouteFixture)
	}{
		{
			name: "package", reason: "generation_changed",
			change: func(t *testing.T, fixture *currentRouteFixture) { fixture.s.config.PackageRoot = t.TempDir() },
		},
		{
			name: "observation", reason: "identity_changed",
			change: func(t *testing.T, fixture *currentRouteFixture) {
				directory := filepath.Join(fixture.s.config.Workspace, "work", "bound")
				replacement := directory + ".previous"
				if err := os.Rename(directory, replacement); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(directory, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"portal.yml", "plan.md", "state.md"} {
					data, err := os.ReadFile(filepath.Join(replacement, name))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
		{
			name: "authority", reason: "route_changed",
			change: func(t *testing.T, fixture *currentRouteFixture) {
				fixture.authority.CodexBindingRevision++
				data, err := json.Marshal(fixture.authority)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(fixture.paths["authority"], data, 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "roster-removed", reason: "route_changed",
			change: func(t *testing.T, fixture *currentRouteFixture) {
				if err := os.Remove(fixture.paths["roster"]); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "binding-malformed", reason: "generation_changed",
			change: func(t *testing.T, fixture *currentRouteFixture) {
				if err := os.WriteFile(fixture.paths["binding"], []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, identity := providerMemberCountsFullCaller(t, 3)
			readProviderMemberCounts(t, fixture, identity, 3)
			view, err := fixture.s.providerSessionView("bound")
			if err != nil {
				t.Fatal(err)
			}
			test.change(t, fixture)
			counts, ok := fixture.s.cachedProviderMemberCounts(context.Background(), "bound", identity, view.Providers)
			if ok || counts.State != "unavailable" || counts.Reason != test.reason {
				t.Fatalf("changed warm aggregate = %#v, ok=%t", counts, ok)
			}
			key := providerMemberCountsCacheKey{workspace: fixture.s.config.Workspace, slug: "bound"}
			if _, ok := fixture.s.providerCountsCache.lookup(key); ok {
				t.Fatal("hard-invalidated aggregate remained cached")
			}
		})
	}

	t.Run("catalog-provider-set", func(t *testing.T) {
		fixture, identity := providerMemberCountsFullCaller(t, 3)
		readProviderMemberCounts(t, fixture, identity, 3)
		providers := []codexproviders.PublicProvider{{ID: "openai"}, {ID: "pool"}, {ID: "other"}}
		counts, ok := fixture.s.cachedProviderMemberCounts(context.Background(), "bound", identity, providers)
		if ok || counts.Reason != "provider_changed" {
			t.Fatalf("changed provider set = %#v, ok=%t", counts, ok)
		}
	})
}

func providerMemberCountsFullCaller(t testing.TB, members int) (*currentRouteFixture, string) {
	t.Helper()
	fixture := newCurrentRouteFixture(t, members)
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "openai", Providers: []codexproviders.Provider{
		{ID: "openai", Label: "Subscription", Kind: "subscription"},
		{ID: "pool", Label: "Pool", Kind: "codex-lb", BaseURL: "http://127.0.0.1:1/v1", TokenFile: filepath.Join(t.TempDir(), "unused-token")},
	}}
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.paths["catalog"], data, 0600); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(fixture.s.config.Workspace, "bound")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, identity
}

func providerMemberCountsLegacyFullCaller(t testing.TB, members int) (*currentRouteFixture, string) {
	t.Helper()
	fixture, _ := providerMemberCountsFullCaller(t, members)
	binding := fixture.state.Bindings["bound"]
	fixture.state.Schema = 4
	fixture.state.Active = "openai"
	fixture.state.Bindings = map[string]codexproviders.SessionBinding{"other-session": binding}
	fixture.state.Workers = map[string]codexproviders.WorkerSelection{}
	fixture.state.Sessions = map[string]codexproviders.Selection{"bound": {Provider: "pool", RootThreadID: "origin"}}
	data, err := json.Marshal(fixture.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.paths["binding"], data, 0600); err != nil {
		t.Fatal(err)
	}
	fixture.authority.Schema = 1
	fixture.authority.CodexActiveThreadID = ""
	fixture.authority.CodexBindingRevision = 0
	data, err = json.Marshal(fixture.authority)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.paths["authority"], data, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 1\nslug: bound\nrepositories: []\ncreation:\n  state: ready\n  initial_goal_sent: true\ncodex:\n  thread_id: origin\n  socket_path: %s\n  client_version: 0.172.0\n", fixture.state.Socket)
	if err := os.WriteFile(fixture.paths["manifest"], []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(fixture.s.config.Workspace, "bound")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, identity
}

func TestProviderMemberCountsLegacyUnboundCacheAndSeed(t *testing.T) {
	fixture, identity := providerMemberCountsLegacyFullCaller(t, 8)
	if seed := fixture.s.providerOverviewJSON(context.Background(), "bound", identity); seed != "" {
		t.Fatalf("cold legacy overview produced a seed: %s", seed)
	}
	read := func() providerView {
		response := httptest.NewRecorder()
		path := "/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity
		fixture.s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		var view providerView
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
			t.Fatalf("legacy member-count response = %d %s", response.Code, response.Body.String())
		}
		return view
	}
	view := read()
	if view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Counts["pool"] != 9 || view.MemberCounts.Counts["openai"] != 0 || view.MemberCounts.BindingRevision != "0" || view.MemberCounts.RosterRevision == "" {
		t.Fatalf("legacy member counts = %#v", view.MemberCounts)
	}
	store, err := teamruntime.NewStore(fixture.s.config.UserStateRoot, fixture.s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	seed := fixture.s.providerOverviewJSON(context.Background(), "bound", identity)
	release()
	var seeded providerView
	if seed == "" || json.Unmarshal([]byte(seed), &seeded) != nil || seeded.MemberCounts == nil || seeded.MemberCounts.State != "known" || seeded.MemberCounts.Counts["pool"] != 9 || seeded.MemberCounts.BindingRevision != "0" {
		t.Fatalf("validated legacy warm seed = %q", seed)
	}

	fixture.state.Sessions["bound"] = codexproviders.Selection{Provider: "openai", RootThreadID: "origin"}
	data, err := json.Marshal(fixture.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.paths["binding"], data, 0600); err != nil {
		t.Fatal(err)
	}
	release, err = store.TryLockOperation("bound")
	if err != nil {
		t.Fatal(err)
	}
	view = read()
	release()
	if view.MemberCounts == nil || view.MemberCounts.State != "unavailable" || view.MemberCounts.Reason != "route_changed" {
		t.Fatalf("same-revision legacy route change = %#v", view.MemberCounts)
	}
	view = read()
	if view.MemberCounts == nil || view.MemberCounts.State != "known" || view.MemberCounts.Counts["openai"] != 9 || view.MemberCounts.Counts["pool"] != 0 || view.MemberCounts.BindingRevision != "0" {
		t.Fatalf("legacy route recovery = %#v", view.MemberCounts)
	}

	manifest := fmt.Sprintf("schema: 6\nslug: bound\nrepositories: []\ncodex:\n  thread_id: origin\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", fixture.state.Socket)
	if err := os.WriteFile(fixture.paths["manifest"], []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.authority.Schema = 3
	fixture.authority.CodexActiveThreadID = "root-child"
	fixture.authority.CodexBindingRevision = fixture.state.BindingRevision
	data, _ = json.Marshal(fixture.authority)
	if err := os.WriteFile(fixture.paths["authority"], data, 0600); err != nil {
		t.Fatal(err)
	}
	counts, ok := fixture.s.cachedProviderMemberCounts(context.Background(), "bound", identity, view.Providers)
	if ok || counts.State != "unavailable" || counts.Reason != "generation_changed" {
		t.Fatalf("legacy-to-bound transition retained cache = %#v, ok=%t", counts, ok)
	}
}

func readProviderMemberCounts(t testing.TB, fixture *currentRouteFixture, identity string, members int) providerView {
	return readProviderMemberCountsExpected(t, fixture, identity, "openai", members)
}

func readProviderMemberCountsExpected(t testing.TB, fixture *currentRouteFixture, identity, provider string, members int) providerView {
	t.Helper()
	response := httptest.NewRecorder()
	path := "/api/codex-providers?session=bound&memberSession=bound&memberIdentity=" + identity
	fixture.s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	var view providerView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.MemberCounts == nil || view.MemberCounts.State != "known" ||
		view.MemberCounts.Counts[provider] != members+1 || len(view.MemberCounts.Counts) != 2 {
		t.Fatalf("full provider member-count response = %d %s", response.Code, response.Body.String())
	}
	for id, count := range view.MemberCounts.Counts {
		if id != provider && count != 0 {
			t.Fatalf("unexpected provider count %s=%d in %d %s", id, count, response.Code, response.Body.String())
		}
	}
	return view
}

func providerMemberCountWatchPaths(t testing.TB, fixture *currentRouteFixture) map[string]string {
	t.Helper()
	display := fixture.s.operationStore.directory
	if err := os.MkdirAll(display, 0700); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(fixture.s.config.Workspace))
	recovery := filepath.Join(fixture.s.config.UserStateRoot, "session-recovery", hex.EncodeToString(hash[:]))
	return map[string]string{
		"roster": fixture.paths["roster"], "binding": fixture.paths["binding"], "authority": fixture.paths["authority"],
		"catalog": fixture.paths["catalog"], "manifest": fixture.paths["manifest"], "contract": fixture.paths["contract"],
		"baseline": fixture.paths["baseline"], "display": display, "recovery": recovery,
	}
}

func TestProviderMemberCountsFullCallerReadsStayConstant(t *testing.T) {
	var expected map[string]int
	for _, members := range []int{1, 47} {
		t.Run(strconv.Itoa(members), func(t *testing.T) {
			fixture, identity := providerMemberCountsFullCaller(t, members)
			watch := watchRouteFiles(t, providerMemberCountWatchPaths(t, fixture))
			watch.drain(t)
			readProviderMemberCounts(t, fixture, identity, members)
			counts := watch.drain(t)
			if fixture.observer.reads != 0 || counts["baseline"] != 0 || counts["display-writes"] != 0 || counts["recovery-writes"] != 0 {
				t.Fatalf("member-count GET gained native, history or persistence effects: native=%d counts=%v", fixture.observer.reads, counts)
			}
			for _, key := range []string{"roster", "binding", "authority", "catalog", "manifest", "contract"} {
				if counts[key] == 0 {
					t.Fatalf("member-count GET did not exercise %s: %v", key, counts)
				}
			}
			if expected == nil {
				expected = counts
			} else if !reflect.DeepEqual(counts, expected) {
				t.Fatalf("file reads changed with member count: one=%v current=%v", expected, counts)
			}
		})
	}
	var legacyExpected map[string]int
	for _, members := range []int{1, 47} {
		t.Run("legacy-"+strconv.Itoa(members), func(t *testing.T) {
			fixture, identity := providerMemberCountsLegacyFullCaller(t, members)
			watch := watchRouteFiles(t, providerMemberCountWatchPaths(t, fixture))
			watch.drain(t)
			readProviderMemberCountsExpected(t, fixture, identity, "pool", members)
			counts := watch.drain(t)
			if fixture.observer.reads != 0 || counts["baseline"] != 0 || counts["display-writes"] != 0 || counts["recovery-writes"] != 0 {
				t.Fatalf("legacy member-count GET gained native, history or persistence effects: native=%d counts=%v", fixture.observer.reads, counts)
			}
			for _, key := range []string{"roster", "binding", "authority", "catalog", "manifest"} {
				if counts[key] == 0 {
					t.Fatalf("legacy member-count GET did not exercise %s: %v", key, counts)
				}
			}
			if legacyExpected == nil {
				legacyExpected = counts
			} else if !reflect.DeepEqual(counts, legacyExpected) {
				t.Fatalf("legacy file reads changed with member count: one=%v current=%v", legacyExpected, counts)
			}
		})
	}
}

func BenchmarkProviderMemberCountsFullCaller(b *testing.B) {
	for _, members := range []int{1, 47} {
		b.Run(strconv.Itoa(members), func(b *testing.B) {
			fixture, identity := providerMemberCountsFullCaller(b, members)
			watch := watchRouteFiles(b, providerMemberCountWatchPaths(b, fixture))
			readProviderMemberCounts(b, fixture, identity, members)
			watch.drain(b)
			counts := map[string]int{}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				readProviderMemberCounts(b, fixture, identity, members)
				b.StopTimer()
				for key, count := range watch.drain(b) {
					counts[key] += count
				}
				b.StartTimer()
			}
			b.StopTimer()
			for _, key := range []string{"roster", "binding", "authority", "catalog", "manifest", "contract", "baseline", "display-writes", "recovery-writes"} {
				b.ReportMetric(float64(counts[key])/float64(b.N), key+"/op")
			}
			b.ReportMetric(float64(fixture.observer.reads)/float64(b.N), "native-reads/op")
			b.ReportMetric(float64(members), "members")
			if fixture.observer.reads != 0 || counts["baseline"] != 0 || counts["display-writes"] != 0 || counts["recovery-writes"] != 0 {
				b.Fatal("member-count GET gained native, history or persistence effects", fixture.observer.reads, counts)
			}
		})
	}
}

func BenchmarkProviderMemberCountsWarmPageSeed(b *testing.B) {
	fixture, identity := providerMemberCountsFullCaller(b, 47)
	readProviderMemberCounts(b, fixture, identity, 47)
	watch := watchRouteFiles(b, providerMemberCountWatchPaths(b, fixture))
	watch.drain(b)
	counts := map[string]int{}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if seed := fixture.s.providerOverviewJSON(context.Background(), "bound", identity); seed == "" {
			b.Fatal("validated warm cache did not seed the provider overview")
		}
		b.StopTimer()
		for key, count := range watch.drain(b) {
			counts[key] += count
		}
		b.StartTimer()
	}
	b.StopTimer()
	for _, key := range []string{"roster", "binding", "authority", "catalog", "manifest", "contract", "baseline", "display-writes", "recovery-writes"} {
		b.ReportMetric(float64(counts[key])/float64(b.N), key+"/op")
	}
	b.ReportMetric(float64(fixture.observer.reads)/float64(b.N), "native-reads/op")
	if fixture.observer.reads != 0 || counts["baseline"] != 0 || counts["display-writes"] != 0 || counts["recovery-writes"] != 0 {
		b.Fatal("warm seed gained native, history or persistence effects", fixture.observer.reads, counts)
	}
}

func TestRootConversationProviderUsesScopedRegisteredHandler(t *testing.T) {
	for _, test := range []struct {
		provider, label string
		used            [2]int
	}{
		{"openai", "Subscription", [2]int{7, 42}},
		{"pool", "Pool", [2]int{25, 50}},
	} {
		t.Run(test.provider, func(t *testing.T) {
			poolReads, subscriptionReads := 0, 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				poolReads++
				if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer test-secret" {
					t.Error("invalid trusted upstream request")
				}
				_, _ = w.Write([]byte(`{"limits":[],"account_pool_usage":{"primary":75,"secondary":50}}`))
			}))
			defer upstream.Close()
			s := newTestServer(t)
			defer s.Close()
			providerTestCatalog(t, s, upstream.URL)
			catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
			if err != nil {
				t.Fatal(err)
			}
			catalog.InitialProvider = test.provider
			catalogBytes, err := json.Marshal(catalog)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(codexproviders.CatalogPath(), catalogBytes, 0644); err != nil {
				t.Fatal(err)
			}
			s.config.Codex = &limitsCodex{browserContractCodex: &browserContractCodex{}, read: func(context.Context) (codex.AccountRateLimits, error) {
				subscriptionReads++
				return codex.AccountRateLimits{RateLimits: codex.RateLimitSnapshot{LimitID: "codex", Primary: limitWindow(10080, 42), Secondary: limitWindow(300, 7)}}, nil
			}}
			prepareInteractiveConversation(t, s, "example")
			request := func(method, path, origin string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, nil)
				r.Header.Set("Origin", origin)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			alias := "/api/sessions/example/provider"
			canonical := "/codex/conversations/example/provider"
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				if w := request(method, alias, s.config.BaseURL); w.Code != http.StatusNotFound {
					t.Fatalf("%s provider alias = %d", method, w.Code)
				}
			}
			if w := request(http.MethodGet, alias, "https://foreign.example.test"); w.Code != http.StatusForbidden {
				t.Fatalf("foreign provider read = %d", w.Code)
			}
			if poolReads != 0 || subscriptionReads != 0 {
				t.Fatal("refused request reached a provider")
			}
			for _, path := range []string{alias, canonical} {
				w := request(http.MethodGet, path, "")
				var info backend.ProviderInfo
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || info.ThreadID != "thread-1" || info.Generation != "" || info.ProviderID != test.provider || info.ProviderLabel != test.label || info.Usage.State != "available" || info.Usage.Metrics == nil || len(info.Usage.Metrics.Windows) != 2 {
					t.Fatalf("scoped provider %s = %d %s", path, w.Code, w.Body.String())
				}
				for i, duration := range []int64{300, 10080} {
					window := info.Usage.Metrics.Windows[i]
					if window.UsedPercent == nil || *window.UsedPercent != test.used[i] || window.WindowDurationMins == nil || *window.WindowDurationMins != duration {
						t.Fatalf("wrong scoped window %d: %#v", i, window)
					}
				}
				for _, private := range []string{upstream.URL, "private-token", "test-secret", "tokenFile", "baseURL"} {
					if strings.Contains(w.Body.String(), private) {
						t.Fatal("private provider catalog exposed")
					}
				}
			}
			if test.provider == "openai" && (subscriptionReads != 1 || poolReads != 0) || test.provider == "pool" && (poolReads != 1 || subscriptionReads != 0) {
				t.Fatalf("provider reads crossed selection: subscription=%d pool=%d", subscriptionReads, poolReads)
			}
			manifest := filepath.Join(s.config.Workspace, "work", "example", "portal.yml")
			data, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifest, []byte(strings.Replace(string(data), "thread-1", "wrong-thread", 1)), 0644); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{alias, canonical} {
				if w := request(http.MethodGet, path, ""); w.Code != http.StatusNotFound {
					t.Fatalf("changed thread accepted by %s: %d", path, w.Code)
				}
			}
			statePath, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(statePath); !os.IsNotExist(err) {
				t.Fatal("provider read wrote selection state", err)
			}
			if data, err := os.ReadFile(codexproviders.CatalogPath()); err != nil || string(data) != string(catalogBytes) {
				t.Fatal("provider read changed catalog", err)
			}
		})
	}
}

func TestRootSubscriptionProviderPreservesCreditStates(t *testing.T) {
	finite, zero := "17.25", "0"
	for _, tc := range []struct {
		name        string
		credits     *codex.CreditsSnapshot
		unavailable bool
	}{
		{"finite", &codex.CreditsSnapshot{HasCredits: true, Balance: &finite}, false},
		{"zero_false_flag", &codex.CreditsSnapshot{Balance: &zero}, false},
		{"unlimited", &codex.CreditsSnapshot{HasCredits: true, Unlimited: true, Balance: &zero}, false},
		{"nil_balance", &codex.CreditsSnapshot{HasCredits: true}, false},
		{"nil_balance_false_flag", &codex.CreditsSnapshot{}, false},
		{"absent", nil, false},
		{"unavailable", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			providerTestCatalog(t, s, "https://unused.example.test")
			catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
			if err != nil {
				t.Fatal(err)
			}
			catalog.InitialProvider = "openai"
			data, err := json.Marshal(catalog)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(codexproviders.CatalogPath(), data, 0644); err != nil {
				t.Fatal(err)
			}
			s.config.Codex = &limitsCodex{browserContractCodex: &browserContractCodex{}, read: func(context.Context) (codex.AccountRateLimits, error) {
				if tc.unavailable {
					return codex.AccountRateLimits{}, errors.New("private fixture failure")
				}
				return codex.AccountRateLimits{RateLimits: codex.RateLimitSnapshot{LimitID: "codex", Primary: limitWindow(300, 7), Credits: tc.credits}}, nil
			}}
			prepareInteractiveConversation(t, s, "example")
			response := httptest.NewRecorder()
			s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/example/provider", nil))
			var got backend.ProviderInfo
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil || got.ThreadID != "thread-1" || got.Generation != "" || got.ProviderID != "openai" {
				t.Fatal("scoped credit response identity")
			}
			if tc.unavailable {
				if got.Usage.State != "unavailable" || got.Usage.Metrics != nil || strings.Contains(response.Body.String(), "private") {
					t.Fatal("unavailable read invented credits or leaked failure")
				}
				return
			}
			if got.Usage.State != "available" || got.Usage.Metrics == nil || len(got.Usage.Metrics.Windows) != 1 {
				t.Fatal("credit projection changed usage windows")
			}
			var want *backend.ProviderCredits
			if tc.credits != nil {
				want = &backend.ProviderCredits{HasCredits: tc.credits.HasCredits, Unlimited: tc.credits.Unlimited, Balance: tc.credits.Balance}
			}
			if !reflect.DeepEqual(got.Usage.Metrics.Credits, want) || strings.Contains(response.Body.String(), `"credits"`) != (want != nil) {
				t.Fatal("native credit flags, exact balance or absence lost")
			}
		})
	}
}

func TestProviderReservationSurvivesCatalogRemoval(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	path, _ := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	_ = os.MkdirAll(filepath.Dir(path), 0700)
	state := codexproviders.State{Schema: 1, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool", Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "pool", CatalogDigest: strings.Repeat("a", 64), Phase: "recovery-required"}}
	data, _ := json.Marshal(state)
	_ = os.WriteFile(path, data, 0600)
	if s.requireProviderAdmission() == nil {
		t.Fatal("reserved writes admitted")
	}
	if err := os.Remove(codexproviders.CatalogPath()); err != nil {
		t.Fatal(err)
	}
	if s.requireProviderAdmission() == nil {
		t.Fatal("removed catalog hid existing reservation")
	}
}

func TestProviderBindingCannotUseLegacyMissingTrackingAdmission(t *testing.T) {
	s, _, _, _, statePath := boundRecoveryFixture(t)
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(s.config.Workspace, "work", "example")); err != nil {
		t.Fatal(err)
	}
	if err := s.requireProviderAdmission("example"); err == nil {
		t.Fatal("missing marked tracking obtained legacy admission")
	}
	after, err := os.ReadFile(statePath)
	if err != nil || string(after) != string(before) {
		t.Fatal("missing tracking changed provider state", err)
	}
}

func TestScopedProviderPauseDoesNotLeaveAutomaticRecoveryFailed(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	directory := filepath.Join(s.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"state.md": "---\nlifecycle: active\n---\n", "plan.md": "Scoped switch fixture\n"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: thread-1\n  socket_path: " + s.config.CodexSocket + "\n  client_version: 0.163.0\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Find(s.config.Workspace, "example"); err != nil {
		t.Fatal(err)
	}
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	path, _ := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	state := codexproviders.State{Schema: 2, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool", Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai", CatalogDigest: strings.Repeat("a", 64), Phase: "applying", Strategy: "scoped-v1", Session: "example", Stage: "preparing", Sessions: []string{"example"}, Roots: map[string]string{"example": "thread-1"}}}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s.restoreRuntime(context.Background(), "example")
	s.recoveryMu.Lock()
	status := s.recoveryOperations["example"]
	s.recoveryMu.Unlock()
	if status.State == "failed" || status.State == "recovering" {
		t.Fatalf("provider pause poisoned ordinary recovery: %#v", status)
	}
}

func TestCreationProviderSurvivesPreparationAndReceiptRestart(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	receipt := managedCreationReceiptForRestart(t, s, "new")
	receipt.Request.Provider = "openai"
	data, _ := json.Marshal(receipt)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if err := validateCreationReceiptShape(raw); err != nil {
		t.Fatal(err)
	}
	request := preparationCreationRequest(sessionPreparation{Slug: receipt.Request.Slug, Snapshot: &preparationSnapshot{Goal: receipt.Request.Goal, Input: preparationInput{Provider: "openai"}}})
	if request.Provider != "openai" {
		t.Fatal("provider selection lost at preparation handoff")
	}
	a, b := receipt.Request, receipt.Request
	b.Provider = "pool"
	if preparationDigest(a) == preparationDigest(b) {
		t.Fatal("provider is absent from accepted creation identity")
	}
}

func TestProviderTerminalTimingAndControlProjection(t *testing.T) {
	s := newTestServer(t)
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	path, _ := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	o := &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "pool", CatalogDigest: strings.Repeat("a", 64), Phase: "failed", Strategy: "scoped-v1", Stage: "preparing", CreatedAt: "2026-10-18T17:16:58Z", UpdatedAt: "2026-10-18T17:17:04Z"}
	state := codexproviders.State{Schema: 2, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool", Operation: o}
	save := func() {
		data, _ := json.Marshal(state)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	progress := `{"operation":"` + o.ID + `","stage":"capturing-settings","threadLabel":"architect0","updatedAt":"2026-10-18T17:17:02Z","reason":"cold_permissions_unsupported"}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), o.ID+".snapshot.json.progress"), []byte(progress), 0600); err != nil {
		t.Fatal(err)
	}
	view, err := s.providerView()
	if err != nil {
		t.Fatal(err)
	}
	if view.Operation.FinishedAt != o.UpdatedAt || view.Operation.CanCancel || view.Operation.ThreadLabel != "architect0" {
		t.Fatalf("wrong terminal view: %#v", view.Operation)
	}
	o.Phase = "applying"
	save()
	view, err = s.providerView()
	if err != nil || !view.Operation.CanCancel {
		t.Fatalf("preparation cancellation: %#v %v", view.Operation, err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), o.ID+".control.json"), []byte(`{"operation":"`+o.ID+`","cancelRequested":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	view, err = s.providerView()
	if err != nil || view.Operation.CanCancel || !view.Operation.CancelRequested {
		t.Fatalf("pending cancellation: %#v %v", view.Operation, err)
	}
	o.Stage = "switching"
	save()
	view, err = s.providerView()
	if err != nil || view.Operation.CanCancel {
		t.Fatalf("cancel fence: %#v %v", view.Operation, err)
	}
}

func TestAcceptedForkModelsKeepDestinationPurposeAcrossWarmCacheAndSavedRecovery(t *testing.T) {
	server, _, _, _, statePath := boundRecoveryFixture(t)
	defer server.Close()
	selected, err := filepath.EvalSymlinks(server.config.HostProfile)
	if err != nil {
		t.Fatal(err)
	}
	server.config.PackageRoot, server.config.WorkspaceName = selected, "registered"
	write := func(path string, value any) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	contractPath := filepath.Join(selected, "share/workspace-portal/runtime-contract.json")
	contract := map[string]int{"codexProviderBindingStateSchema": 3, "codexProviderForkTransitionPolicy": 1, "codexRuntimeAuthoritySchema": 3}
	write(contractPath, contract)
	catalogPath := os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS")
	write(catalogPath, map[string]any{"schema": 1, "initialProvider": "openai", "providers": []any{map[string]string{"id": "openai", "label": "OpenAI", "kind": "subscription"}, map[string]string{"id": "pool", "label": "Pool", "kind": "codex-lb", "baseURL": "https://pool.test/v1", "tokenFile": "/not-read-token"}}})
	trace := filepath.Join(t.TempDir(), "models.trace")
	host := filepath.Join(selected, "bin/workspace-host")
	if err := os.MkdirAll(filepath.Dir(host), 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + trace + "'\ncat <<'JSON'\n" + `[{"model":"saved-model","displayName":"Saved","supportedReasoningEfforts":[{"reasoningEffort":"high","description":"High"}]}]` + "\nJSON\n"
	if err := os.WriteFile(host, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/codex-providers?session=example", "/api/models?session=example", "/api/models?session=example&provider=pool"} {
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !json.Valid(response.Body.Bytes()) {
			t.Fatal("ordinary marked provider/model route", path, response.Code, response.Body.String())
		}
	}
	contract["codexRuntimeAuthoritySchema"] = 2
	write(contractPath, contract)
	if _, err := server.modelsForSession(context.Background(), "example", "pool"); err == nil {
		t.Fatal("ordinary model warm cache bypassed package proof")
	}
	contract["codexRuntimeAuthoritySchema"] = 3
	write(contractPath, contract)
	source, identity, capture, err := server.creationForkSource(context.Background(), "example")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := session.CompletedRemovalHistory(server.config.Workspace, "destination", server.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	receipt := creationReceipt{Schema: 1, Workspace: server.config.Workspace, Request: creationRequest{Kind: "fork", Slug: "destination", Source: "example", SourceThreadID: source.Codex.ThreadID, SourceIdentity: identity, SourceFork: capture, Model: "saved-model", Effort: "high", Provider: "pool"}, ReceiptID: strings.Repeat("f", 64), DeletionHistorySHA256: epoch, Attempt: 1, State: "running", Phase: "accepted", StartedAt: "2026-11-25T12:00:00Z", UpdatedAt: "2026-11-25T12:00:00Z"}
	if err := server.saveCreation(receipt); err != nil {
		t.Fatal(err)
	}
	server.creations["destination"] = receipt
	assertModels := func() {
		t.Helper()
		models, err := server.modelsForAcceptedFork(context.Background(), receipt)
		if err != nil || len(models) != 1 || models[0].Model != "saved-model" {
			t.Fatal("accepted destination model lookup", models, err)
		}
	}
	assertModels()
	receipt.Validated, receipt.Model, receipt.Effort = true, "saved-model", "high"
	if err := server.updateCreation(receipt); err != nil {
		t.Fatal(err)
	}
	writeCreationBinding(t, server, receipt)
	journalPath := filepath.Join(server.config.Workspace, "worktrees", ".locks", "destination.fork.json")
	journal := map[string]any{"schema": 2, "slug": "destination", "source_slug": "example", "source_thread_id": source.Codex.ThreadID, "state": "creating", "tmux_identity": strings.Repeat("d", 64), "model": "saved-model", "effort": "high", "requested_model": "saved-model", "requested_effort": "high", "provider": "pool", "source_fork": capture, "root_fork": map[string]string{"state": "known", "threadId": "saved-root"}}
	write(journalPath, journal)
	var state codexproviders.State
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state.Sessions = map[string]codexproviders.Selection{"destination": {Provider: "pool", CreationID: strings.Repeat("d", 64), RootThreadID: "saved-root"}}
	binding := state.Bindings["example"]
	binding.Revision = 3
	row := binding.Conversations["thread-1"]
	row.ThreadID = "later-source"
	binding.Conversations["thread-1"] = row
	state.BindingRevision = 3
	state.Bindings["example"] = binding
	write(statePath, state)
	archive := filepath.Join(server.config.Workspace, "archive", "example")
	if err := os.MkdirAll(filepath.Dir(archive), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(server.config.Workspace, "work", "example"), archive); err != nil {
		t.Fatal(err)
	}
	assertModels() // known recovery never resolves today's source or its authority
	if err := os.RemoveAll(archive); err != nil {
		t.Fatal(err)
	}
	assertModels()
	for _, fault := range []string{"capability", "attempt", "receipt", "provider", "journal", "fence"} {
		t.Run(fault, func(t *testing.T) {
			candidate := receipt
			switch fault {
			case "capability":
				contract["codexRuntimeAuthoritySchema"] = 2
				write(contractPath, contract)
				defer func() { contract["codexRuntimeAuthoritySchema"] = 3; write(contractPath, contract) }()
			case "attempt":
				candidate.Attempt++
			case "receipt":
				candidate.ReceiptID = strings.Repeat("e", 64)
			case "provider":
				candidate.Request.Provider = "openai"
			case "journal":
				write(journalPath, map[string]any{})
				defer write(journalPath, journal)
			case "fence":
				state.Operation = &codexproviders.Operation{ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Target: "pool", CatalogDigest: strings.Repeat("e", 64), Phase: "applying"}
				write(statePath, state)
				defer func() { state.Operation = nil; write(statePath, state) }()
			}
			if _, err := server.modelsForAcceptedFork(context.Background(), candidate); err == nil {
				t.Fatal("wrong proof reached warm cache")
			}
		})
	}
	journal["root_fork"] = map[string]string{"state": "intent"}
	write(journalPath, journal)
	selection := state.Sessions["destination"]
	selection.RootThreadID = ""
	state.Sessions["destination"] = selection
	write(statePath, state)
	if _, err := server.modelsForAcceptedFork(context.Background(), receipt); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatal("intent did not stop before model lookup", err)
	}
	// Status persistence before any journal does not grant validation or effects.
	pending := receipt
	pending.Request.Slug = "failed-before-journal"
	pending.ReceiptID = strings.Repeat("9", 64)
	pending.Validated = false
	pending.Model = ""
	pending.Effort = ""
	pending.State = "running"
	if err := server.saveCreation(pending); err != nil {
		t.Fatal(err)
	}
	server.creations[pending.Request.Slug] = pending
	pending.State, pending.Error = "failed", "original admission failed"
	if err := server.updateCreation(pending); err != nil {
		t.Fatal("failure recording depended on absent source", err)
	}
	var saved creationReceipt
	if err := readCreationJSON(server.creationPath(pending.Request.Slug), &saved); err != nil || saved.Validated || saved.State != "failed" {
		t.Fatal(saved, err)
	}
	out, err := os.ReadFile(trace)
	if err != nil || strings.TrimSpace(string(out)) != "provider models registered openai\nprovider models registered pool" {
		t.Fatal("warm-cache admission launched another provider", string(out), err)
	}
}

func TestLegacySessionAdmissionIgnoresUnrelatedWorkerSwitch(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	providerTestCatalog(t, s, "http://127.0.0.1:1")
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"switching", "unrelated"} {
		dir := filepath.Join(s.config.Workspace, "work", slug)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"state.md": "---\nlifecycle: active\n---\n", "plan.md": "Scoped admission fixture\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "portal.yml"), []byte("schema: 1\nslug: "+slug+"\ncodex:\n  thread_id: root-"+slug+"\nrepositories: []\nartifacts: []\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	state := codexproviders.State{Schema: 4, Workspace: s.config.WorkspaceName, Root: s.config.Workspace, Socket: s.config.CodexSocket, Active: "pool", BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{}, Workers: map[string]codexproviders.WorkerSelection{}, Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "forking", Strategy: "fork-v2", Session: "switching", Blockers: []string{}, Sessions: []string{"switching"}, Roots: map[string]string{"switching": "root-switching"}}}
	path, _ := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeWorkerReaderJSON(t, path, state)
	if err := s.requireProviderAdmission("unrelated"); err != nil {
		t.Fatal("unrelated legacy session blocked", err)
	}
	if err := s.requireProviderAdmission("switching"); err == nil {
		t.Fatal("affected session admitted")
	}
}

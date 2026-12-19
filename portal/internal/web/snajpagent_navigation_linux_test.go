package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestSnajpagentRepositoryDetailsInterruptionKeepsHistoryGrant(t *testing.T) {
	for _, query := range []string{snajpagentRepositoryCountQuery, snajpagentRepositoriesQuery} {
		t.Run(query, func(t *testing.T) {
			for _, mode := range []string{"browser cancellation", "navigation deadline", "tracking refresh", "authority loss"} {
				t.Run(mode, func(t *testing.T) {
					f := newProtectedHistoryFixture(t, true, false)
					var checkRepositoryRead func(context.Context) error
					f.openMounted(t, func(ctx context.Context) error {
						if checkRepositoryRead != nil {
							return checkRepositoryRead(ctx)
						}
						return ctx.Err()
					}, func(context.Context) error { return nil })
					token := f.mountedLanding(t)
					slug := f.audience.receipt.Slug
					path := f.config.BaseURL + "/api/sessions/" + slug + "/details?" + query
					read := func(ctx context.Context) (int, string, bool) {
						req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
						req.Header.Set(snajpagentConversationScopeHeader, token)
						w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
						aborted := recordProtectedHistoryAbort(f.server.Handler(), w, req)
						return w.Code, w.Body.String(), aborted
					}
					checkReply := func(ctx context.Context, status int, code string) {
						t.Helper()
						got, body, aborted := read(ctx)
						if aborted || got != status || !strings.Contains(body, code) || strings.Contains(body, "repositoryCountSnapshot") || strings.Contains(body, "repositoriesHTML") {
							t.Errorf("interrupted repository read: %d %q, aborted=%t", got, body, aborted)
						}
					}
					switch mode {
					case "browser cancellation":
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						checkRepositoryRead = func(ctx context.Context) error {
							cancel()
							return ctx.Err()
						}
						if _, body, _ := read(ctx); body != "" {
							t.Errorf("cancelled repository read wrote a response: %q", body)
						}
					case "navigation deadline":
						synctest.Test(t, func(t *testing.T) {
							checkRepositoryRead = func(ctx context.Context) error {
								<-ctx.Done()
								return ctx.Err()
							}
							checkReply(t.Context(), http.StatusServiceUnavailable, "navigation_unavailable")
						})
					case "tracking refresh":
						manifest := filepath.Join(f.config.Workspace, "work", slug, session.ManifestName)
						modified := time.Now()
						checkRepositoryRead = func(context.Context) error {
							modified = modified.Add(time.Second)
							return os.Chtimes(manifest, modified, modified)
						}
						checkReply(t.Context(), http.StatusServiceUnavailable, "navigation_unavailable")
					case "authority loss":
						checkRepositoryRead = func(context.Context) error { return errors.New("fixture admission withdrawn") }
						checkReply(t.Context(), http.StatusNotFound, "conversation_scope_retired")
					}
					checkRepositoryRead = nil
					history := f.mountedRequest(t, f.path, token, nil)
					if mode == "authority loss" {
						assertProtectedHistoryHeld(t, history.ResponseRecorder)
					} else {
						assertProtectedHistoryPage(t, history, f)
					}
				})
			}
		})
	}
}

func protectedMemberLandingFixture(t *testing.T) *protectedHistoryFixture {
	t.Helper()
	f := managedProviderAdmissionFixture(t)
	scope := f.audience.receipt
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	original, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	retainReadySnajpagentTestTeam(t, scope, original, f.server.config.PackageRoot)
	return f
}

func TestSnajpagentProtectedMemberLanding(t *testing.T) {
	f := protectedMemberLandingFixture(t)
	scope := f.audience.receipt
	landing := "/" + scope.Slug + "/"
	plain := f.mountedRequest(t, landing, "", nil)
	const option = `<option value="implementer0" data-member-scope="`
	if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), option) {
		t.Fatalf("canonical landing must publish the scoped Ready option: %d", plain.Code)
	}
	before, order := f.server.snajpagentHistory.observedHistoryGrant(scope)
	for _, query := range []string{"member=unknown0", "member=lead", "member=", "member=implementer0&member=implementer0", "member=implementer0&tab=files", "member=%zz"} {
		w := f.mountedRequest(t, landing+"?"+query, "", nil)
		after, current := f.server.snajpagentHistory.observedHistoryGrant(scope)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), option) || after != before || current != order {
			t.Fatalf("invalid member landing %s: %d", query, w.Code)
		}
	}
	w := f.mountedRequest(t, landing+"?member=implementer0", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), option) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("scoped member landing: %d", w.Code)
	}
	after, current := f.server.snajpagentHistory.observedHistoryGrant(scope)
	if after != before || current != order {
		t.Fatal("member landing installed an additional grant")
	}
}

func TestSnajpagentProtectedMemberLandingBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the mounted member landing regression")
	}
	web := httptest.NewUnstartedServer(nil)
	f := protectedMemberLandingFixture(t)
	f.server.config.BaseURL = "https://" + web.Listener.Addr().String()
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, "member-landing")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("protected member landing: %v\n%s", err, output)
	}
}

func TestSnajpagentProtectedNavigationRoutes(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	slug := f.audience.receipt.Slug
	if err := os.WriteFile(filepath.Join(f.config.Workspace, "work", slug, "note.md"), []byte("read this note"), 0o644); err != nil {
		t.Fatal(err)
	}
	allowed := true
	f.openMounted(t, func(context.Context) error {
		if !allowed {
			return errors.New("fixture admission withdrawn")
		}
		return nil
	}, func(context.Context) error { return nil })
	token := f.mountedLanding(t)
	api := "/api/sessions/" + slug
	assert := func(path, scope string, status int, contains string) {
		t.Helper()
		w := f.mountedRequest(t, path, scope, nil)
		if w.Code != status || !strings.Contains(w.Body.String(), contains) {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	assert("/"+slug+"/?tab=repositories", "", 200, "data-protected-navigation")
	assert("/"+slug+"/?tab=repositories&tab=files", "", 404, "")
	assert("/"+slug+"/?tab=files&extra=x", "", 404, "")
	for _, tab := range []string{"resources", "clusters", "reservations", "monitors"} {
		assert("/"+slug+"/?tab="+tab, "", 200, "data-protected-navigation")
		assert("/"+slug+"/?tab="+tab+"&extra=x", "", 404, "")
		assert("/"+slug+"/?tab="+tab+"&tab="+tab, "", 404, "")
	}
	assert("/"+slug+"/?tab=services", "", 404, "")
	assert(api+"/directory?path=", token, 200, "note.md")
	assert(api+"/details?section=repositories", token, 200, `"repositoryCount":0`)
	assert(api+"/details?section=repository-count", token, 200, `"repositoryCountSnapshot":{"value":0,"known":true`)
	assert(api+"/details?section=repository-count", strings.Repeat("b", 64), 404, "conversation_scope_retired")
	assert("/"+slug+"/", "", 200, "Repositories (0)")
	cache := f.server.reviews()
	cache.discoveryMu.Lock()
	cache.discovery = map[string][]session.Repository{slug: {{Name: "fixture-project", Project: "fixture-project", Branch: "fixture"}}}
	cache.discoveryAt = time.Now()
	cache.discoveryMu.Unlock()
	assert("/"+slug+"/", "", 200, "Repositories (1)")
	assert("/"+slug+"/", "", 200, "<h3>fixture-project</h3>")
	assert(api+"/details?section=repositories", strings.Repeat("b", 64), 404, "conversation_scope_retired")
	assert(api+"/details?section=repository-count", token, 200, `"repositoryCountSnapshot":{"value":1,"known":true`)
	cache.discoveryMu.Lock()
	cache.discoveryErr = errors.New("fixture discovery unavailable")
	cache.discoveryMu.Unlock()
	assert("/"+slug+"/", "", 200, "Repositories (?)")
	assert(api+"/provider-limits", "", 404, "conversation_scope_retired")
	assert(api+"/provider-limits", token, 503, "Limits unavailable.")
	assert(api+"/provider-limits?provider=openai", token, 404, "")
	assert(api+"/file?artifact=note.md", token, 200, "read this note")
	assert(api+"/file/download?artifact=note.md", "", 200, "read this note")
	assert("/files/"+slug+"?artifact=note.md", "", 200, token)
	assert("/artifacts/"+slug+"/note.md", "", 200, "read this note")
	assert(api+"/file?artifact=note.md", "", 404, "conversation_scope_retired")
	assert(api+"/team-stats", token, 404, "")
	monitor := func(scope string) *protectedHistoryResponse {
		return f.mountedRequest(t, api+"/monitors", "", func(r *http.Request) {
			r.Header.Set("X-Session-Observation", scope)
		})
	}
	if got := monitor(token); got.Code != 200 || !strings.Contains(got.Body.String(), "monitor_read_unsupported") {
		t.Fatalf("proved monitor response = %d %s", got.Code, got.Body)
	}
	if got := monitor(strings.Repeat("a", 64)); got.Code != 404 || strings.Contains(got.Body.String(), "monitor_read_unsupported") {
		t.Fatalf("unproved monitor response = %d %s", got.Code, got.Body)
	}
	allowed = false
	assert(api+"/directory?path=", token, 404, "conversation_scope_retired")
	assert(api+"/file/download?artifact=note.md", "", 404, "")
	if f.opens.Load() != 0 || f.host.inspections.Load() != 0 {
		t.Fatal("repository or file navigation opened native history")
	}
}

func TestSnajpagentReviewScopeRetainsArchiveAndIsolatesSession(t *testing.T) {
	workspace := t.TempDir()
	item := session.Repository{Name: "project", Project: "project", Branch: "feature"}
	summary := &session.Summary{Workspace: workspace, Root: "work"}
	summary.Slug = "example"
	summary.Backend = &session.ManifestBackend{Kind: snajpagentNewBackend}
	summary.Backend.SessionIncarnation = strings.Repeat("a", 64)
	work := filepath.Join(workspace, "work", summary.Slug)
	if err := os.MkdirAll(work, 0755); err != nil {
		t.Fatal(err)
	}
	scope, err := repositoryReviewScope(summary, item)
	if err != nil {
		t.Fatal(err)
	}
	cold := filepath.Join(workspace, "archive", summary.Slug)
	if err := os.MkdirAll(filepath.Dir(cold), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(work, cold); err != nil {
		t.Fatal(err)
	}
	summary.Root = "archive"
	item.FinalHeadSHA = strings.Repeat("b", 40)
	got, err := repositoryReviewScope(summary, item)
	if err != nil || got != scope {
		t.Fatalf("archive scope = %s, %v", got, err)
	}
	firstKey := repositoryIncarnationKey(repositoryIncarnation(summary), item.Name)
	summary.Backend.SessionIncarnation = strings.Repeat("b", 64)
	got, err = repositoryReviewScope(summary, item)
	if err != nil || got == scope || repositoryIncarnationKey(repositoryIncarnation(summary), item.Name) == firstKey {
		t.Fatalf("replacement scope = %s, %v", got, err)
	}
}

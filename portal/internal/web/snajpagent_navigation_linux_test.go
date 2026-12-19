package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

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

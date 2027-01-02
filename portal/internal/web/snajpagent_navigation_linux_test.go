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
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestSnajpagentPassiveReadInterruptionKeepsHistoryGrant(t *testing.T) {
	for _, route := range []string{"details?" + snajpagentRepositoryCountQuery, "details?" + snajpagentRepositoriesQuery,
		"tasks", "tasks?count=1", "tasks?id=1", "monitors", "provider-limits"} {
		t.Run(route, func(t *testing.T) {
			for _, mode := range []string{"browser cancellation", "navigation deadline", "tracking refresh", "authority loss"} {
				t.Run(mode, func(t *testing.T) {
					f := newProtectedHistoryFixture(t, true, false)
					var checkRead func(context.Context) error
					f.openMounted(t, func(ctx context.Context) error {
						if checkRead != nil {
							return checkRead(ctx)
						}
						return ctx.Err()
					}, func(context.Context) error { return nil })
					token := f.mountedLanding(t)
					slug := f.audience.receipt.Slug
					path := f.config.BaseURL + "/api/sessions/" + slug + "/" + route
					read := func(ctx context.Context) (int, string, bool) {
						req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
						if route == "monitors" {
							req.Header.Set("X-Session-Observation", token)
						} else {
							req.Header.Set(snajpagentConversationScopeHeader, token)
						}
						w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
						aborted := recordProtectedHistoryAbort(f.server.Handler(), w, req)
						return w.Code, w.Body.String(), aborted
					}
					checkReply := func(ctx context.Context, status int, code string) {
						t.Helper()
						got, body, aborted := read(ctx)
						if aborted || got != status || !strings.Contains(body, code) || strings.Contains(body, "repositoryCountSnapshot") || strings.Contains(body, "repositoriesHTML") {
							t.Errorf("interrupted read: %d %q, aborted=%t", got, body, aborted)
						}
					}
					switch mode {
					case "browser cancellation":
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						checkRead = func(ctx context.Context) error {
							cancel()
							return ctx.Err()
						}
						if _, body, _ := read(ctx); body != "" {
							t.Errorf("cancelled read wrote a response: %q", body)
						}
					case "navigation deadline":
						synctest.Test(t, func(t *testing.T) {
							checkRead = func(ctx context.Context) error {
								<-ctx.Done()
								return ctx.Err()
							}
							checkReply(t.Context(), http.StatusServiceUnavailable, "navigation_unavailable")
						})
					case "tracking refresh":
						manifest := filepath.Join(f.config.Workspace, "work", slug, session.ManifestName)
						modified := time.Now()
						checkRead = func(context.Context) error {
							modified = modified.Add(time.Second)
							return os.Chtimes(manifest, modified, modified)
						}
						checkReply(t.Context(), http.StatusServiceUnavailable, "navigation_unavailable")
					case "authority loss":
						checkRead = func(context.Context) error { return errors.New("fixture admission withdrawn") }
						checkReply(t.Context(), http.StatusNotFound, "conversation_scope_retired")
					}
					checkRead = nil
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
	writeWebTrackingFiles(t, filepath.Join(scope.Workspace, "work", scope.Slug), "complete")
	completed := f.mountedRequest(t, landing, "", nil)
	body := completed.Body.String()
	if completed.Code != http.StatusOK || !strings.Contains(body, option) {
		t.Fatalf("completed landing lost member history: %d", completed.Code)
	}
	if strings.Contains(body, `id="settings-tab-communication"`) {
		t.Fatal("completed work advertised cross-session communication")
	}
	for _, control := range []string{`id="message-form"`, "data-member-direct-key", "data-provider-settings"} {
		if strings.Contains(plain.Body.String(), control) != strings.Contains(body, control) {
			t.Fatalf("completion changed %s", control)
		}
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

func TestSnajpagentChatLandingSkipsRepositoryDiscovery(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	allow := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, allow, allow)
	service := f.server.reviews()
	for _, n := range []int{1, 64} {
		for i := 0; i < n; i++ {
			if err := os.MkdirAll(filepath.Join(f.config.Workspace, "repos", fmt.Sprintf("source-%d.git", i)), 0755); err != nil {
				t.Fatal(err)
			}
		}
		service.discoveryAt = time.Time{}
		token := f.mountedLanding(t)
		if !service.discoveryAt.IsZero() {
			t.Fatalf("chat waited for discovery across %d repositories", n)
		}
		response := f.mountedRequest(t, "/api/sessions/"+f.audience.receipt.Slug+"/details?section=repository-count", token, nil)
		if response.Code != http.StatusOK || service.discoveryAt.IsZero() {
			t.Fatal("separate count read did not refresh discovery")
		}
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
	for _, tab := range []string{"resources", "clusters", "reservations", "monitors", "tasks"} {
		assert("/"+slug+"/?tab="+tab, "", 200, "data-protected-navigation")
		assert("/"+slug+"/?tab="+tab+"&extra=x", "", 404, "")
		assert("/"+slug+"/?tab="+tab+"&tab="+tab, "", 404, "")
	}
	assert("/"+slug+"/?tab=services", "", 404, "")
	assert(api+"/tasks", "", 404, "conversation_scope_retired")
	assert(api+"/tasks", token, 200, `"items":[]`)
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
	assert("/"+slug+"/", "", 200, "Repositories (1~)")
	assert(api+"/details?section=repository-count", token, 200, `"repositoryCountSnapshot":{"value":1,"known":true,"stale":true`)
	cache.discoveryMu.Lock()
	cache.discovery = nil
	cache.discoveryMu.Unlock()
	assert("/"+slug+"/", "", 200, `aria-label="Repositories"`)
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

func TestSnajpagentProtectedWorktreeComparison(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	scope := f.audience.receipt
	_, worktree, _ := reviewWorktreeFixture(t, scope.Workspace, scope.Slug)
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	manifest := filepath.Join(scope.Workspace, "work", scope.Slug, session.ManifestName)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(manifest, strings.Replace(string(data), "repositories: []", "repositories:\n  - name: project\n    project: project\n    branch: feature", 1))
	current := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, current, current)
	token := f.mountedLanding(t)
	providerTestCatalog(t, new(Server), "http://127.0.0.1:1")
	api := "/api/sessions/" + scope.Slug + "/repository-"
	query := "?repository=" + repository.ReviewID("project")
	capture := func(kind, grant, origin string) *protectedHistoryResponse {
		t.Helper()
		return protectedWorktreeComparisonRequest(t, f, api+"comparison"+query, kind, grant, origin)
	}
	checkRefusal := func(w *protectedHistoryResponse, status int, code string) {
		t.Helper()
		if w.Code != status || !strings.Contains(w.Body.String(), code) || strings.Contains(w.Body.String(), `"snapshot"`) {
			t.Fatalf("comparison refusal = %d %s", w.Code, w.Body)
		}
	}

	file := filepath.Join(worktree, "file")
	write(file, "index version\n")
	runWebGit(t, "-C", worktree, "add", "file")
	write(file, "working version\n")
	head := strings.TrimSpace(webGitOutput(t, "-C", worktree, "rev-parse", "HEAD"))

	for _, layer := range []struct{ kind, before, after string }{
		{"staged", "after\n", "index version\n"},
		{"unstaged", "index version\n", "working version\n"},
	} {
		t.Run(layer.kind, func(t *testing.T) {
			w := capture(layer.kind, token, f.config.BaseURL)
			var snapshot reviewComparisonResponse
			if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || w.Code != http.StatusOK ||
				!snapshot.Ephemeral || snapshot.Kind != layer.kind || snapshot.SourceHead != head ||
				!reviewToken(snapshot.Snapshot) || snapshot.Stats.Files != 1 || len(snapshot.Files) != 1 ||
				snapshot.Files[0].Path != "file" || snapshot.Preview == nil ||
				snapshot.Preview.Content.Before.Text != layer.before || snapshot.Preview.Content.After.Text != layer.after {
				t.Fatalf("capture = %d %s (decode: %v)", w.Code, w.Body, err)
			}
			// A later edit must not change the authorized snapshot or its file.
			write(file, "later version\n")
			snapshotQuery := query + "&snapshot=" + snapshot.Snapshot
			checkRefusal(f.mountedRequest(t, api+"comparison"+snapshotQuery, "", nil),
				http.StatusNotFound, "conversation_scope_retired")
			w = f.mountedRequest(t, api+"comparison"+snapshotQuery, token, nil)
			var restored reviewComparisonResponse
			if err := json.Unmarshal(w.Body.Bytes(), &restored); err != nil || w.Code != http.StatusOK ||
				restored.Snapshot != snapshot.Snapshot || restored.Preview == nil ||
				restored.Preview.Content.After.Text != layer.after {
				t.Fatalf("reopened snapshot = %d %s (decode: %v)", w.Code, w.Body, err)
			}
			w = f.mountedRequest(t, api+"file"+snapshotQuery+"&file="+snapshot.Files[0].ID, token, nil)
			var content repository.ReviewContent
			if err := json.Unmarshal(w.Body.Bytes(), &content); err != nil || w.Code != http.StatusOK ||
				content.Before.Text != layer.before || content.After.Text != layer.after {
				t.Fatalf("snapshot file = %d %s (decode: %v)", w.Code, w.Body, err)
			}
			write(file, "working version\n")
		})
	}

	write(file, "index version\n")
	empty := capture("unstaged", token, f.config.BaseURL)
	var snapshot reviewComparisonResponse
	if err := json.Unmarshal(empty.Body.Bytes(), &snapshot); err != nil || empty.Code != http.StatusOK ||
		!reviewToken(snapshot.Snapshot) || snapshot.Files == nil || len(snapshot.Files) != 0 || snapshot.Preview != nil {
		t.Fatalf("empty capture = %d %s (decode: %v)", empty.Code, empty.Body, err)
	}
	reviews := f.server.reviews()
	reviews.mu.Lock()
	delete(reviews.snapshots, snapshot.Snapshot) // The empty snapshot has no preview bytes.
	reviews.mu.Unlock()
	checkRefusal(f.mountedRequest(t, api+"comparison"+query+"&snapshot="+snapshot.Snapshot, token, nil), http.StatusConflict, "expired")
	checkRefusal(capture("staged", strings.Repeat("a", 64), f.config.BaseURL), http.StatusNotFound, "conversation_scope_retired")
	checkRefusal(capture("staged", token, "https://other.example.test"), http.StatusForbidden, "request origin is invalid")

	catalog, state, err := f.server.providerState()
	if err != nil {
		t.Fatal(err)
	}
	state.Operation = &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "preparing", Blockers: []string{}}
	providerPath, err := codexproviders.StatePath(scope.UserStateRoot, scope.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkerReaderJSON(t, providerPath, state)
	if err := f.server.requireSnajpagentProviderAdmission(scope.Slug); err == nil || !strings.Contains(err.Error(), "transition is reserved") {
		t.Fatalf("provider hold fixture: %v", err)
	}
	checkRefusal(capture("staged", token, f.config.BaseURL), http.StatusConflict, "navigation_unavailable")
	if err := os.Remove(providerPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.config.HostProfile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), f.config.HostProfile); err != nil {
		t.Fatal(err)
	}
	checkRefusal(capture("staged", token, f.config.BaseURL), http.StatusNotFound, "conversation_scope_retired")
	if f.opens.Load() != 0 || f.host.inspections.Load() != 0 {
		t.Fatal("repository capture opened native history")
	}
}

func protectedWorktreeComparisonRequest(t *testing.T, f *protectedHistoryFixture, path, kind, token, origin string) *protectedHistoryResponse {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, f.config.BaseURL+path, strings.NewReader(`{"kind":"`+kind+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set(snajpagentConversationScopeHeader, token)
	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.Handler().ServeHTTP(w, req)
	return w
}

func TestSnajpagentArchivedWorktreeComparisonRefused(t *testing.T) {
	f := newArchiveFixture(t, "/nix/store/"+strings.Repeat("a", 32)+"-fixture")
	writeTerminalSnajpagentArchiveFixture(t, f, true)
	f.config.SnajpagentHistory.protected.paging = true
	current := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, current, current)
	token := f.mountedLanding(t)
	api := "/api/sessions/" + f.audience.receipt.Slug
	w := protectedWorktreeComparisonRequest(t, f.protectedHistoryFixture,
		api+"/repository-comparison?repository="+repository.ReviewID("project"), "staged", token, f.config.BaseURL)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "navigation_unavailable") || len(f.server.reviews().snapshots) != 0 {
		t.Fatalf("archived worktree comparison = %d %s", w.Code, w.Body)
	}
	w = f.mountedRequest(t, api+"/details?section=repositories", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"repositoriesHTML"`) {
		t.Fatalf("archived repository inventory = %d %s", w.Code, w.Body)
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

func TestSnajpagentProtectedRepositoryStatus(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	scope := f.audience.receipt
	_, worktree, _ := reviewWorktreeFixture(t, scope.Workspace, scope.Slug)
	head := strings.TrimSpace(webGitOutput(t, "-C", worktree, "rev-parse", "HEAD"))
	manifest := filepath.Join(scope.Workspace, "work", scope.Slug, session.ManifestName)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "repositories: []", "repositories:\n  - name: project\n    project: project\n    branch: feature\n    github: example/project", 1))
	if err := os.WriteFile(manifest, data, 0644); err != nil {
		t.Fatal(err)
	}
	current := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, current, current)
	log := filepath.Join(t.TempDir(), "calls")
	f.server.repository.GH = ciTestExecutable(t, `
echo "$1" >> '`+log+`'
while [ ! -e '`+log+`.ready' ]; do sleep 0.02; done
case "$1" in
  api) echo '{"data":{"repository":{"ref":{"target":{"oid":"`+head+`"}}}}}' ;;
  run) echo '[{"headSha":"`+head+`","workflowName":"Check branch","status":"completed","conclusion":"success"}]' ;;
esac`)
	token := f.mountedLanding(t)
	path := "/api/sessions/" + scope.Slug + "/details?section="
	f.mountedRequest(t, path+"repository-count", token, nil)
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("landing or count queried GitHub")
	}
	first := make(chan *protectedHistoryResponse, 1)
	go func() { first <- f.mountedRequest(t, path+"repositories", token, nil) }()
	for {
		if _, err := os.Stat(log); err == nil {
			break
		}
		select {
		case <-first:
			t.Fatal("inspection ended before GitHub")
		case <-time.After(10 * time.Millisecond):
		}
	}
	runtime := f.server.snajpagentHistory
	free := runtime.publication.TryLock()
	if free {
		runtime.publication.Unlock()
	}
	lock, lockErr := session.LockRuntimeExclusive(f.server.config.AuthorityDir, scope.Slug)
	if lock != nil {
		lock.Close()
	}
	if err := os.WriteFile(log+".ready", nil, 0600); err != nil {
		t.Fatal(err)
	}
	response := <-first
	if !free || lockErr != nil {
		t.Fatalf("GitHub held session locks: %v %v", free, lockErr)
	}
	for _, w := range []*protectedHistoryResponse{response, f.mountedRequest(t, path+"repositories", token, nil)} {
		var result struct{ RepositoriesHTML string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
			!strings.Contains(result.RepositoriesHTML, ">Pushed<") || !strings.Contains(result.RepositoriesHTML, "Check branch") {
			t.Fatalf("repository refresh: %d %s", w.Code, w.Body)
		}
	}
	if calls, err := os.ReadFile(log); err != nil || string(calls) != "api\nrun\n" {
		t.Fatalf("expected one branch and workflow lookup across warm reads: %q, %v", calls, err)
	}
}

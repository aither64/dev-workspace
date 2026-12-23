package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestSessionPageDuringPlanRewrite(t *testing.T) {
	server := newTestServer(t)
	dir := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\nrepositories: []\nartifacts:\n  - label: Implementation plan\n    path: plan.md\n"
	if err := os.WriteFile(filepath.Join(dir, "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, dir, "active")
	check := func(target string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != status {
			t.Fatalf("%s returned %d, want %d", target, w.Code, status)
		}
	}
	const file = "/api/sessions/example/file?artifact=plan.md"
	check("/example/", http.StatusOK)
	if err := os.Remove(filepath.Join(dir, "plan.md")); err != nil {
		t.Fatal(err)
	}
	check("/example/", http.StatusOK)
	check(file, http.StatusNotFound)
	if err := os.WriteFile(filepath.Join(dir, "plan.md"), []byte("restored"), 0600); err != nil {
		t.Fatal(err)
	}
	check(file, http.StatusOK)
}

func TestSessionPageUsesStoredRepositoriesWithoutDiscovery(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\nrepositories:\n  - name: stored\n    project: stored\n    branch: feature\n"
	if err := os.WriteFile(filepath.Join(tracking, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.MkdirAll(filepath.Join(server.config.Workspace, "repos", "broken.git"), 0o755); err != nil {
		t.Fatal(err)
	}

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("session page = %d: %s", page.Code, page.Body.String())
	}
	if body := page.Body.String(); !strings.Contains(body, "<h3>stored</h3>") ||
		strings.Contains(body, "Some live worktrees could not be verified") {
		t.Fatalf("initial repository section = %s", body)
	}
	service := server.reviews()
	service.discoveryMu.Lock()
	discoveryAt := service.discoveryAt
	service.discoveryMu.Unlock()
	if !discoveryAt.IsZero() {
		t.Fatal("initial page invoked live repository discovery")
	}

	details := httptest.NewRecorder()
	server.Handler().ServeHTTP(details, httptest.NewRequest(http.MethodGet, "/api/sessions/example/details", nil))
	if details.Code != http.StatusOK {
		t.Fatalf("session details = %d: %s", details.Code, details.Body.String())
	}
	var payload struct {
		RepositoriesHTML string `json:"repositoriesHTML"`
	}
	if err := json.Unmarshal(details.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload.RepositoriesHTML, "<h3>stored</h3>") ||
		!strings.Contains(payload.RepositoriesHTML, "Some live worktrees could not be verified") {
		t.Fatalf("details did not refresh repository warnings: %s", payload.RepositoriesHTML)
	}
	service.discoveryMu.Lock()
	discoveryAt = service.discoveryAt
	service.discoveryMu.Unlock()
	if discoveryAt.IsZero() {
		t.Fatal("details refresh did not invoke live repository discovery")
	}
}

func TestSessionDetailsDiscoversLateWorktreesAndCuratedArtifacts(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\n"
	writeManifest := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tracking, "portal.yml"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest(manifest)
	writeWebTrackingFiles(t, tracking, "active")
	expireDiscovery := func() {
		server.reviews().discoveryMu.Lock()
		server.reviews().discoveryAt = time.Time{}
		server.reviews().discoveryMu.Unlock()
	}
	// Details must work before a session has a Codex thread.
	readDetails := func() map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/example/details", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("details = %d: %s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("session details can be cached by the browser")
		}
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	before := readDetails()
	if before["repositoryCount"] != float64(0) || before["artifactCount"] != float64(2) {
		t.Fatalf("initial details = %#v", before)
	}

	repository := filepath.Join(server.config.Workspace, "repos", "late.git")
	if err := os.MkdirAll(filepath.Dir(repository), 0o755); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "init", "--bare", "--initial-branch=master", repository)
	runWebGit(t, "--git-dir="+repository, "config", "remote.origin.url", "git@github.com:example-org/late.git")
	seed := t.TempDir()
	runWebGit(t, "init", "--initial-branch=master", seed)
	runWebGit(t, "-C", seed, "config", "user.email", "test@example.invalid")
	runWebGit(t, "-C", seed, "config", "user.name", "Test")
	runWebGit(t, "-C", seed, "commit", "--allow-empty", "-m", "seed")
	head := strings.TrimSpace(webGitOutput(t, "-C", seed, "rev-parse", "HEAD"))
	runWebGit(t, "--git-dir="+repository, "fetch", seed, head+":refs/heads/example")
	worktree := filepath.Join(server.config.Workspace, "worktrees", "example", "late")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "--git-dir="+repository, "worktree", "add", worktree, "example")
	server.repository.GH = filepath.Join(t.TempDir(), "unavailable-gh")
	writeManifest(manifest + "artifacts:\n  - label: Late report\n    path: report.md\n")
	for _, file := range []string{"report.md", "private.md"} {
		if err := os.WriteFile(filepath.Join(tracking, file), []byte("report\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// New worktrees become visible after the shared five-second discovery cache
	// expires. Advance it explicitly instead of making this test sleep.
	expireDiscovery()
	after := readDetails()
	if after["repositoryCount"] != float64(1) || after["artifactCount"] != float64(3) {
		t.Fatalf("refreshed details = %#v", after)
	}
	if html := after["repositoriesHTML"].(string); !strings.Contains(html, "<h3>late</h3>") || !strings.Contains(html, "<code>example</code>") {
		t.Fatalf("new worktree missing from repository section: %s", html)
	}
	if html := after["artifactsHTML"].(string); !strings.Contains(html, `data-artifact-path="report.md"`) || strings.Contains(html, "private.md") {
		t.Fatalf("curated artifact section = %s", html)
	}
	mixedManifest := manifest + "repositories:\n" +
		"  - name: late\n    project: late\n    github: example-org/late\n    branch: recorded\n    default_branch: master\n" +
		"  - name: retired\n    project: late\n    github: example-org/late\n    branch: retired\n    default_branch: master\n" +
		"artifacts:\n  - label: Late report\n    path: report.md\n"
	writeManifest(mixedManifest)
	mixed := readDetails()
	panel := mixed["repositoriesHTML"].(string)
	local, retained, found := strings.Cut(panel, `data-repository-section="retained"`)
	if mixed["repositoryCount"] != float64(2) || !found ||
		!strings.Contains(local, "Local checkouts (1)") || !strings.Contains(local, "<h3>late</h3>") ||
		!strings.Contains(local, "conflicts with its portal registration") ||
		!strings.Contains(local, `data-review-worktree="staged"`) ||
		!strings.Contains(retained, "Branches without a local checkout (1)") || !strings.Contains(retained, "<h3>retired</h3>") ||
		!strings.Contains(retained, `data-review-branch`) || strings.Contains(retained, `data-review-worktree`) {
		t.Fatalf("mixed checkout inventory = %#v", mixed)
	}
	unknownPath := filepath.Join(filepath.Dir(worktree), "retired")
	if err := os.Mkdir(unknownPath, 0o755); err != nil {
		t.Fatal(err)
	}
	unknown := readDetails()["repositoriesHTML"].(string)
	if !strings.Contains(unknown, "Checkout status unverified") ||
		strings.Contains(unknown, "Branches without a local checkout") || strings.Contains(unknown, "Local checkouts (") {
		t.Fatalf("unverified path was counted as a checkout or classified as absent: %s", unknown)
	}
	if err := os.Remove(unknownPath); err != nil {
		t.Fatal(err)
	}
	// An unrelated broken canonical repository must not hide verified worktrees
	// or prevent independently curated artifacts from being refreshed.
	if err := os.MkdirAll(filepath.Join(server.config.Workspace, "repos", "broken.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	expireDiscovery()
	partial := readDetails()
	if partial["repositoryCount"] != float64(2) || partial["artifactCount"] != float64(3) ||
		!strings.Contains(partial["repositoriesHTML"].(string), "Some live worktrees could not be verified") ||
		!strings.Contains(partial["repositoriesHTML"].(string), "<h3>late</h3>") ||
		strings.Contains(partial["repositoriesHTML"].(string), "Local checkouts (") ||
		!strings.Contains(partial["repositoriesHTML"].(string), "Branches without a local checkout (1)") {
		t.Fatalf("partial discovery lost available details: %#v", partial)
	}

	// Removing a curated entry is visible even while repository discovery warns.
	writeManifest(manifest)
	if result := readDetails(); result["artifactCount"] != float64(2) || strings.Contains(result["artifactsHTML"].(string), "report.md") {
		t.Fatalf("removed artifact still offered: %#v", result)
	}
}

func TestArchivedRepositoryPanelPreservesFinalRevision(t *testing.T) {
	server := newTestServer(t)
	final := strings.Repeat("a", 40)
	summary := &session.Summary{Manifest: session.Manifest{Slug: "example"}, Archived: true}
	data := pageData{Session: summary, Repositories: server.repository.Skeleton("example", []session.Repository{{
		Name: "late", Project: "late", GitHub: "example-org/late", Branch: "retained", DefaultBranch: "master",
		InitialBaseSHA: strings.Repeat("b", 40), FinalHeadSHA: final,
	}}, true)}
	server.loadRepositoryCheckoutPresence(&data)
	var fragment bytes.Buffer
	if err := server.templates.ExecuteTemplate(&fragment, "repositories", data); err != nil {
		t.Fatal(err)
	}
	panel := fragment.String()
	if !strings.Contains(panel, `data-repository-head="`+final+`"`) || !strings.Contains(panel, "Final HEAD") ||
		!strings.Contains(panel, `data-review-branch`) ||
		strings.Contains(panel, `data-repository-section=`) || strings.Contains(panel, `data-review-worktree=`) {
		t.Fatalf("archived repository panel = %s", panel)
	}
}

func TestSessionDetailsMissingSession(t *testing.T) {
	response := httptest.NewRecorder()
	newTestServer(t).Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/missing/details", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing session details = %d", response.Code)
	}
}

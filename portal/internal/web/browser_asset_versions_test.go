package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestBrowserAssetVersionsForRetryAndQuestionUI(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := assets.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	versionAfter := func(source, path string, previous int) int {
		t.Helper()
		matches := regexp.MustCompile(regexp.QuoteMeta(path)+`[?]v=([0-9]+)`).FindAllStringSubmatch(source, -1)
		if len(matches) != 1 {
			t.Fatalf("expected one versioned %s, got %d", path, len(matches))
		}
		version, err := strconv.Atoi(matches[0][1])
		if err != nil || version <= previous {
			t.Fatalf("%s reuses cached predecessor identity v%d: %s", path, previous, matches[0][0])
		}
		return version
	}
	// Previously selected modules can remain fresh in a browser's HTTP cache
	// for five minutes and lack the current retry notice presentation.
	// A fresh page must select a new module URL even after an older page
	// warmed that cache. Do not replace this with a missing-export fallback.
	app := read("static/app.js")
	goalHelpers := regexp.MustCompile(`/static/goal-ui[.]js[?]v=([0-9]+)`).FindAllStringSubmatch(app, -1)
	if len(goalHelpers) != 2 {
		t.Fatalf("expected two goal helper imports, got %d", len(goalHelpers))
	}
	for _, helper := range goalHelpers {
		if helper[1] != "5" {
			t.Fatalf("goal helper import did not select v5: %s", helper[0])
		}
	}
	conversationVersion := versionAfter(app, "/codex/assets/conversation.js", 52)
	providerHelpers := regexp.MustCompile(`/static/codex-providers[.]js[?]v=([0-9]+)`).FindAllStringSubmatch(app, -1)
	if len(providerHelpers) != 4 {
		t.Fatalf("expected four provider helper imports, got %d", len(providerHelpers))
	}
	providerVersion := versionAfter(read("templates/session.html"), "/static/codex-providers.js", 16)
	for _, helper := range providerHelpers {
		if helper[1] != strconv.Itoa(providerVersion) {
			t.Fatalf("provider helper import differs from the session preload: %s", helper[0])
		}
	}
	session := read("templates/session.html")
	if preload := versionAfter(session, "/codex/assets/conversation.js", 52); preload != conversationVersion ||
		!strings.Contains(session, `rel="modulepreload" href="/codex/assets/conversation.js?v=`+strconv.Itoa(preload)+`"`) {
		t.Fatal("session must preload the exact module selected by app.js")
	}
	conversationCSS := versionAfter(session, "/codex/assets/conversation.css", 15)
	if creationCSS := versionAfter(read("templates/creation.html"), "/codex/assets/conversation.css", 15); creationCSS != conversationCSS {
		t.Fatalf("creation selects conversation CSS v%d, expected v%d", creationCSS, conversationCSS)
	}
	versionAfter(session, "/static/style.css", 38)
	versionAfter(session, "/static/communication.js", 157)
	for _, identity := range []string{`id="session-actions-toggle"`, `aria-label="More session actions"`, `id="session-actions"`, `popover="auto"`, `id="fork-open"`, `id="archive-session-open"`, `id="revive-session-open"`, `id="delete-session-open"`} {
		if strings.Count(session, identity) != 1 {
			t.Fatalf("session actions must retain one %s", identity)
		}
	}
	limits := read("templates/index.html")
	versionAfter(limits, "/static/preparation.js", 7)
	versionAfter(limits, "/static/style.css", 24)
	for _, identity := range []string{"data-provider-cards", "data-limits-details"} {
		if strings.Count(limits, identity) != 1 {
			t.Fatalf("provider overview must retain one %s", identity)
		}
	}
	for _, removed := range []string{"data-provider-count-status", "data-provider-tabs", "data-provider-panels"} {
		if strings.Contains(limits, removed) {
			t.Fatalf("provider overview retains obsolete %s", removed)
		}
	}
	// All consumers of the changed app entry point select the same fresh
	// bytes, including navigation from index/archival to the conversation.
	var appVersion int
	for _, name := range []string{"session.html", "index.html", "automatic-archival.html"} {
		version := versionAfter(read("templates/"+name), "/static/app.js", 1727)
		if appVersion != 0 && version != appVersion {
			t.Fatalf("%s selects app v%d, expected v%d", name, version, appVersion)
		}
		appVersion = version
	}
	// A new parent module still needs a new child URL: a browser may already
	// hold the old retry_activity bytes under the child's independent cache key.
	server := newTestServer(t)
	for _, path := range []string{"/codex/assets/conversation.css?v=" + strconv.Itoa(conversationCSS), "/static/style.css?v=39", "/static/style.css?v=25"} {
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/css") {
			t.Fatalf("stylesheet %s: %d %s", path, response.Code, response.Header().Get("Content-Type"))
		}
	}
	response := httptest.NewRecorder()
	conversationURL := "/codex/assets/conversation.js?v=" + strconv.Itoa(conversationVersion)
	server.Handler().ServeHTTP(response, httptest.NewRequest("GET", conversationURL, nil))
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	versionAfter(response.Body.String(), "./retry_activity.js", 1)
	goalModuleURLs := regexp.MustCompile(`\./goal-ui[.]js[?]v=([0-9]+)`).FindAllStringSubmatch(response.Body.String(), -1)
	if len(goalModuleURLs) != 2 || goalModuleURLs[0][1] != goalModuleURLs[1][1] {
		t.Fatal("the Goals view and deadline marker must load the same versioned module")
	}
	goalModuleVersion, err := strconv.Atoi(goalModuleURLs[0][1])
	if err != nil || goalModuleVersion <= 13 {
		t.Fatalf("Goals reuses cached predecessor identity: %s", goalModuleURLs[0][0])
	}
}

func TestSessionCodexControlPreloads(t *testing.T) {
	server := newTestServer(t)
	app, err := assets.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		backend   string
		chat      bool
		protected bool
		lifecycle bool
		want      int
	}{
		{name: "Codex", backend: "codex", chat: true, want: 1},
		{name: "protected", backend: "snajpagent", chat: true, protected: true},
		{name: "Pi", backend: "pi", chat: true},
		{name: "Codex without chat", backend: "codex"},
		{name: "lifecycle only", backend: "codex", chat: true, lifecycle: true},
		{name: "unspecified backend", chat: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			server.render(response, "session", pageData{
				Session:        &session.Summary{Manifest: session.Manifest{Slug: "example"}},
				SessionBackend: tc.backend, HasConversation: tc.chat,
				ProtectedLead: tc.protected, LifecycleOnly: tc.lifecycle,
			})
			if response.Code != http.StatusOK {
				t.Fatal(response.Code)
			}
			head, _, ok := strings.Cut(response.Body.String(), "</head>")
			if !ok {
				t.Fatal("missing session head")
			}
			for _, path := range []string{"/static/codex-providers.js", "/static/reset-credits.js"} {
				suffix := regexp.QuoteMeta(path) + `[?]v=[0-9]+`
				imports := regexp.MustCompile(`import\("(`+suffix+`)"\)`).FindAllStringSubmatch(string(app), -1)
				if len(imports) == 0 {
					t.Fatalf("app.js does not import %s", path)
				}
				hints := regexp.MustCompile(`<link rel="modulepreload" href="(`+suffix+`)">`).FindAllStringSubmatch(head, -1)
				if len(hints) != tc.want {
					t.Fatalf("expected %d hints for %s, got %d", tc.want, path, len(hints))
				}
				for _, hint := range hints {
					for _, imported := range imports {
						if hint[1] != imported[1] {
							t.Fatalf("hint %s does not match import %s", hint[1], imported[1])
						}
					}
				}
			}
		})
	}
}

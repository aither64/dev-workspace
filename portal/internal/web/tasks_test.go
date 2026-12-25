package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/tasks"
)

func TestSessionTasksProtectedHTTP(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	current := func(ctx context.Context) error { return ctx.Err() }
	f.openMounted(t, current, current)
	token := f.mountedLanding(t)
	api := "/api/sessions/" + f.audience.receipt.Slug + "/tasks"
	if denied := f.mountedRequest(t, api+"?count=1", strings.Repeat("b", 64), nil); denied.Code != 404 {
		t.Fatal(denied.Code)
	}
	read := f.mountedRequest(t, api, token, nil)
	var data tasks.Result
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &data) != nil || data.Scope == "" {
		t.Fatal(read.Code, read.Body.String())
	}
	create := func(grant string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, f.config.BaseURL+api, strings.NewReader(`{"action":"create","title":"Test"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", f.config.BaseURL)
		req.Header.Set("X-Task-Scope", data.Scope)
		req.Header.Set(snajpagentConversationScopeHeader, grant)
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(w, req)
		return w.Code
	}
	if got := create(strings.Repeat("b", 64)); got != 404 {
		t.Fatal(got)
	}
	if got := create(token); got != 200 {
		t.Fatal(got)
	}
	if count := f.mountedRequest(t, api+"?count=1", token, nil); count.Code != 200 || !strings.Contains(count.Body.String(), `"value":1`) {
		t.Fatal(count.Code, count.Body.String())
	}
	read = f.mountedRequest(t, api, token, nil)
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &data) != nil || len(data.Items) != 1 {
		t.Fatal(read.Code, read.Body.String())
	}
}

func TestSessionTasksHTTP(t *testing.T) {
	s := newPlanDeliveryFixture(t).s
	handler := s.Handler()
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest("GET", "/example/", nil))
	for _, part := range []string{`id="session-tab-tasks"`, `id="task-form"`, "/static/tasks.js"} {
		if !strings.Contains(page.Body.String(), part) {
			t.Fatal(page.Code, part)
		}
	}
	request := func(method, path, origin, scope, body string, status int) tasks.Result {
		t.Helper()
		req := httptest.NewRequest(method, "/api/sessions/example/tasks"+path, strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Task-Scope", scope)
		req.Header.Set("X-Task-Editor", "2")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status || scope == "previous" && !strings.Contains(w.Body.String(), `"code":"task_scope_changed"`) {
			t.Fatal(w.Code, w.Body.String())
		}
		var result tasks.Result
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	count := func(scope string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/sessions/example/tasks?count=1", nil)
		req.Header.Set("X-Task-Scope", scope)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var got countSnapshot
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Known || got.Value != want ||
			strings.Contains(w.Body.String(), "items") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	count("", 0)
	if _, err := os.Stat(filepath.Join(s.config.UserStateRoot, "tasks")); !os.IsNotExist(err) {
		t.Fatal("reading the rail created a task store", err)
	}
	list := request("GET", "", "", "", "", 200)
	if list.ReadOnly || len(list.Items) != 0 || list.Scope == "" {
		t.Fatal(list)
	}
	origin := s.config.BaseURL
	create := `{"action":"create","title":"Capture request","kind":"feature"}`
	request("POST", "", "https://other.invalid", list.Scope, create, 403)
	previousLock := s.config.TransitionLock
	s.config.TransitionLock = filepath.Join(t.TempDir(), "missing-transition.lock")
	request("POST", "", origin, list.Scope, create, 503)
	s.config.TransitionLock = previousLock
	request("POST", "", origin, "previous", create, 409)
	request("POST", "", origin, list.Scope, create, 200)
	legacy := httptest.NewRequest("POST", "/api/sessions/example/tasks", strings.NewReader(`{"action":"update","id":1,"version":1,"priority":"high"}`))
	legacy.Header.Set("Origin", origin)
	legacy.Header.Set("X-Task-Scope", list.Scope)
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, legacy)
	if refused.Code != 409 || !strings.Contains(refused.Body.String(), "Reload the page") {
		t.Fatal(refused.Code, refused.Body.String())
	}
	request("POST", "", origin, list.Scope, `{"action":"update","id":1,"version":1,"note":"In progress","status":"doing"}`, 200)
	detail := request("GET", "?id=1", "", list.Scope, "", 200)
	if len(detail.History) != 2 || detail.Items[0].Status != "doing" {
		t.Fatal(detail)
	}
	request("GET", "", "", "previous", "", 409)
	request("GET", "?count=1", "", "previous", "", 409)
	for _, body := range []string{
		`{"action":"create","kind":"milestone","title":"Ship"}`,
		`{"action":"create","kind":"bug","title":"Blocked","status":"blocked","parent":1,"note":"Need details"}`,
		`{"action":"create","title":"Done","status":"done"}`,
		`{"action":"create","title":"Dropped","status":"dropped"}`,
	} {
		request("POST", "", origin, list.Scope, body, 200)
	}
	count(list.Scope, 2)
	request("POST", "", origin, list.Scope, `{"action":"update","id":1,"version":2,"status":"done"}`, 200)
	count(list.Scope, 1)
}

func TestSessionTasksBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("requires Playwright and Chromium")
	}
	f := newProtectedHistoryFixture(t, true, false)
	current := func(ctx context.Context) error { return ctx.Err() }
	web := httptest.NewUnstartedServer(nil)
	f.config.BaseURL = "https://" + web.Listener.Addr().String()
	f.openMounted(t, current, current)
	tracking := filepath.Join(f.config.Workspace, "work", "tracking-only")
	if err := os.MkdirAll(tracking, 0700); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(filepath.Join(tracking, "portal.yml"), []byte("schema: 1\nslug: tracking-only\nrepositories: []\nartifacts: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "../../test/tasks_browser_test.cjs", web.URL, f.audience.receipt.Slug)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

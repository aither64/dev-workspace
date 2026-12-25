package web

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/tasks"
)

func (d pageData) HasTasks() bool {
	return d.Session != nil && !d.LifecycleOnly && (d.Session.Backend == nil || d.Session.Schema == 8) && (!d.ProtectedLead || d.ProtectedNavigation)
}

func (s *Server) tasksAPI(w http.ResponseWriter, r *http.Request, slug string, protected bool) {
	fail := func(code int, msg string) { s.writeJSON(w, code, map[string]string{"error": msg}) }
	conflict := func(err error, message string) {
		if errors.Is(err, tasks.ErrScopeChanged) {
			s.writeJSON(w, http.StatusConflict, map[string]string{"code": "task_scope_changed", "error": tasks.ErrScopeChanged.Error()})
			return
		}
		fail(http.StatusConflict, message)
	}
	req := tasks.Request{Action: "list"}
	expected := r.Header.Get("X-Task-Scope")
	switch r.Method {
	case http.MethodGet:
		if r.URL.RawQuery == "count=1" {
			w.Header().Set("Cache-Control", "no-store")
			m, err := session.FindTracking(s.config.Workspace, slug)
			if err != nil || protected != (m.Backend != nil) {
				fail(409, "Task count unavailable.")
				return
			}
			n, err := tasks.Unfinished(r.Context(), s.config.UserStateRoot, m, expected)
			if err != nil {
				conflict(err, "Task count unavailable.")
				return
			}
			s.writeJSON(w, http.StatusOK, countSnapshot{Known: true, Value: n})
			return
		}
		if id := r.URL.Query().Get("id"); id != "" {
			req.Action = "get"
			req.ID, _ = strconv.Atoi(id)
		}
	case http.MethodPost:
		if expected == "" || !s.validMutation(r) {
			fail(403, "Open the task list again before saving.")
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
		if err != nil {
			fail(400, "Check the size of the task.")
			return
		}
		req, err = tasks.Decode(data)
		if err != nil || req.Session != "" {
			fail(400, "Check the task fields.")
			return
		}
		// Earlier forms reset unknown priorities and always detach child
		// milestones. Refuse their edits instead of silently losing data.
		if (req.Action == "update" || req.Action == "send") && r.Header.Get("X-Task-Editor") != "2" {
			fail(http.StatusConflict, "The task editor changed. Reload the page before saving.")
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	c := tasks.Caller{HostProfile: s.config.HostProfile, Browser: true, Protected: protected, AuthorityDir: s.config.AuthorityDir, Root: s.config.UserStateRoot, Workspace: s.config.Workspace, Slug: slug, Actor: "operator", DevSession: s.config.DevSession}
	result, err := c.Execute(r.Context(), req, expected)
	if err != nil {
		conflict(err, tasks.PublicError(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, result)
}

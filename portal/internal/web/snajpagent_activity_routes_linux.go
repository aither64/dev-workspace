package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func (s *Server) dispatchSnajpagentActivityRoutes(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) != 2 {
		return false
	}
	slug, action := parts[0], parts[1]
	switch action {
	case "team", "team-stats", "team-thread", "communication", "monitors":
	default:
		return false
	}
	tracking, trackingErr := session.FindSnajpagentTracking(s.config.Workspace, slug)
	if trackingErr != nil && !errors.Is(trackingErr, session.ErrIncompleteSnajpagentTracking) && !s.retainedSnajpagentTeam(slug) {
		return false
	}
	if r.URL.EscapedPath() != "/api/sessions/"+slug+"/"+action || tracking == nil || tracking.Archived || tracking.Terminal {
		http.NotFound(w, r)
		return true
	}
	switch action {
	case "team":
		if !s.snajpagentTeamAPI(w, r, tracking) {
			http.NotFound(w, r)
		}
	case "team-stats":
		if !s.snajpagentTeamStatsAPI(w, r, tracking) {
			http.NotFound(w, r)
		}
	case "team-thread":
		if !s.snajpagentTeamThreadAPI(w, r, tracking) {
			http.NotFound(w, r)
		}
	case "communication":
		if !s.snajpagentWebIngress(r) || (r.Method != http.MethodGet && r.Method != http.MethodPost) {
			http.NotFound(w, r)
			return true
		}
		if r.Method == http.MethodPost {
			s.withPortalMutationProviderAdmission(w, r,
				func() error { return s.requireSnajpagentProviderAdmission(slug) },
				func(invocation *piPackageInvocation) { s.communicationAPI(w, r, tracking, invocation) })
		} else {
			s.communicationAPI(w, r, tracking)
		}
	case "monitors":
		s.snajpagentMonitorRead(w, r, slug)
	}
	return true
}

func (s *Server) snajpagentMonitorRead(w http.ResponseWriter, req *http.Request, slug string) {
	observation := req.Header.Values("X-Session-Observation")
	if len(observation) != 1 || !messageDigestPattern.MatchString(observation[0]) ||
		len(req.Header.Values(snajpagentConversationScopeHeader)) != 0 ||
		req.URL.RawQuery != "" || req.URL.ForceQuery {
		http.NotFound(w, req)
		return
	}
	r := req.Clone(req.Context())
	r.Header.Set(snajpagentConversationScopeHeader, observation[0])
	// The same protected audience and passive publication guard establish the
	// unsupported state. Utility/CI storage has no managed producer here.
	if !s.withSnajpagentNavigation(w, r, slug, false, false, r.Method == http.MethodGet,
		func(writer http.ResponseWriter, _ *http.Request, summary *session.Summary, scope string, _ *snajpagentHistoryLead) {
			if summary.Archived {
				http.NotFound(writer, r)
				return
			}
			s.writeJSON(writer, http.StatusOK, monitorViewSnapshot{
				Availability: "unsupported", Observation: scope, ObservedAt: time.Now().UTC(),
				Notice: &monitorViewNotice{Code: "monitor_read_unsupported", Message: "Monitor viewing is not supported."},
				Items:  []monitoroperation.View{},
			})
		}) {
		http.NotFound(w, req)
	}
}

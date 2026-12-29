package web

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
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
	// Use the protected audience for the read and for final publication.
	if !s.withSnajpagentNavigation(w, r, slug, false, false, r.Method == http.MethodGet,
		func(writer http.ResponseWriter, _ *http.Request, summary *session.Summary, scope string, lead *snajpagentHistoryLead) {
			if summary.Archived {
				http.NotFound(writer, r)
				return
			}
			if s.supportsManagedMonitors(lead) {
				items, err := s.managedMonitors().Views(r.Context(), lead.audience.handle.Conversation)
				if err != nil {
					http.Error(writer, "Monitor status unavailable.", http.StatusServiceUnavailable)
					return
				}
				// Protected pages use the scoped selection instead of native thread IDs.
				for i := range items {
					items[i].Owner.ThreadID = scope
					items[i].Recipient.ThreadID = scope
				}
				s.writeJSON(writer, http.StatusOK, monitorViewSnapshot{Availability: "available", Observation: scope, ObservedAt: time.Now().UTC(), Items: items})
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

func (s *Server) supportsManagedMonitors(lead *snajpagentHistoryLead) bool {
	if lead == nil || !s.snajpagentDurableSendConfigured() {
		return false
	}
	marker, err := os.ReadFile(filepath.Join(lead.custody.Spec.Descriptor.AppStorePath, "share/dev-workspace/managed-monitors"))
	return err == nil && string(marker) == "1\n"
}

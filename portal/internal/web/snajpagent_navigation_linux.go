package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

const (
	snajpagentRepositoriesQuery    = "section=repositories"
	snajpagentRepositoryCountQuery = "section=repository-count"
)

var errSnajpagentNavigationScopeChanged = errors.New("protected navigation scope changed")

// Only the existing navigation surfaces opt into strict managed tracking.
func (s *Server) dispatchSnajpagentNavigation(w http.ResponseWriter, r *http.Request, parts []string) bool {
	route := strings.Join(parts[1:], "/")
	post := r.Method == http.MethodPost
	bookmark := route == "file/download"
	switch route {
	case "details":
		if r.URL.RawQuery != snajpagentRepositoriesQuery && r.URL.RawQuery != snajpagentRepositoryCountQuery {
			return false
		}
	case "provider-limits":
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return true
		}
	case "tasks", "file", "file/download", "files", "directory", "artifact-preview",
		"repository-history", "repository-histories", "repository-summary", "repository-counts",
		"repository-comparison", "repository-file", "repository-files", "repository-state", "repository-states":
	default:
		return false
	}
	return s.withSnajpagentNavigation(w, r, parts[0], bookmark, false,
		r.URL.EscapedPath() == "/api/sessions/"+strings.Join(parts, "/") &&
			(r.Method == http.MethodGet || post && (route == "repository-comparison" || route == "tasks")),
		func(writer http.ResponseWriter, request *http.Request, summary *session.Summary, scope string, lead *snajpagentHistoryLead) {
			if route == "tasks" {
				s.tasksAPI(writer, request, parts[0], true)
				return
			}
			if route == "details" {
				count := s.snajpagentRepositoryCount(request.Context(), summary)
				s.writeJSON(writer, http.StatusOK, map[string]any{"conversationScope": scope, "repositoryCountSnapshot": count})
				return
			}
			if route == "provider-limits" {
				s.snajpagentProviderLimits(writer, request, lead)
				return
			}
			s.sessionAPIForSummary(writer, request, parts, summary)
		})
}

func (s *Server) withSnajpagentNavigation(w http.ResponseWriter, req *http.Request, slug string,
	bookmark, issueScope, validRoute bool,
	handler func(http.ResponseWriter, *http.Request, *session.Summary, string, *snajpagentHistoryLead),
) bool {
	scopeValues := req.Header.Values(snajpagentConversationScopeHeader)
	found, err := session.FindSnajpagentTracking(s.config.Workspace, slug)
	if err != nil && !errors.Is(err, session.ErrIncompleteSnajpagentTracking) && len(scopeValues) == 0 {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	runtime := s.snajpagentHistoryIssuer()
	transport := snajpagentHistoryRequestTransport(w, req)
	ingress := s.snajpagentHistoryIngress(req)
	post := req.Method == http.MethodPost
	if post {
		transport = newSnajpagentHistoryTransport(w)
		limit := int64(4096)
		if req.URL.EscapedPath() == "/api/sessions/"+slug+"/tasks" {
			limit = 128 << 10
		}
		ingress = s.snajpagentCanonicalHost(req) && snajpagentPrivateHTTP1(req) &&
			len(req.Header.Values("Origin")) == 1 && s.validMutation(req) &&
			req.ContentLength > 0 && req.ContentLength <= limit && len(req.TransferEncoding) == 0 && req.Body != nil
	}
	refuse := func(status int, code string) {
		refuseSnajpagentHTTP(w, req, func(writer http.ResponseWriter, request *http.Request) {
			if code == "" {
				http.NotFound(writer, request)
				return
			}
			s.writeJSON(writer, status, map[string]string{"code": code, "error": "Session navigation is unavailable."})
		})
	}
	if !validRoute || !ingress || runtime == nil || transport == nil {
		refuse(http.StatusNotFound, "")
		return true
	}

	ctx, cancel := context.WithTimeout(req.Context(), 15*time.Second)
	defer cancel()
	path := req.URL.EscapedPath()
	// These status reads are cancelled together when the tab is hidden.
	// A stalled panel must not force a new landing and reader for chat.
	passiveRead := req.Method == http.MethodGet && (path == "/api/sessions/"+slug+"/tasks" ||
		path == "/api/sessions/"+slug+"/monitors" || path == "/api/sessions/"+slug+"/provider-limits" ||
		path == "/api/sessions/"+slug+"/details" &&
			(req.URL.RawQuery == snajpagentRepositoryCountQuery || req.URL.RawQuery == snajpagentRepositoriesQuery))
	passiveReadUnavailable := func(err error) bool {
		// Interruptions and missing tracking evidence cannot establish scope loss.
		if !passiveRead || errors.Is(err, errSnajpagentHistoryAuthority) || errors.Is(err, errSnajpagentNavigationScopeChanged) {
			return false
		}
		if req.Context().Err() == nil {
			refuse(http.StatusServiceUnavailable, "navigation_unavailable")
		}
		return true
	}
	scope := s.snajpagentHistoryScope(slug)
	grant, order := runtime.observedHistoryGrant(scope)
	scoped := len(scopeValues) != 0
	retired := func() { refuse(http.StatusNotFound, "conversation_scope_retired") }
	if scoped && (len(scopeValues) != 1 || grant == nil || grant.scope != scopeValues[0]) ||
		!scoped && !bookmark {
		retired()
		return true
	}
	if post {
		if _, status := stageSnajpagentHTTPBody(ctx, req, transport); status != 0 {
			refuse(status, "navigation_unavailable")
			return true
		}
	}
	var lead *snajpagentHistoryLead
	var audience snajpagentHistoryAudience
	var tracking *session.Summary
	var recheck func(context.Context) error
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	open := func() {
		if found != nil && found.Archived {
			var archived *snajpagentArchivedHistory
			archived, err = s.openSnajpagentArchivedHistory(ctx, scope)
			if err == nil {
				release = archived.release
				audience, tracking, recheck = archived.audience, &archived.tracking, archived.recheck
			}
		} else if err == nil {
			lead, err = s.openProtectedHistoryLead(ctx, scope)
			if err == nil {
				release = lead.release
				audience = lead.audience
				tracking, err = readySnajpagentNavigationTracking(lead)
				recheck = func(ctx context.Context) error {
					current, err := lead.reopen(ctx, scope)
					if err != nil {
						if lead.authorityLost {
							return errSnajpagentHistoryAuthority
						}
						return err
					}
					if !reflect.DeepEqual(current, lead.custody) {
						return errSnajpagentNavigationScopeChanged
					}
					currentTracking, err := readySnajpagentNavigationTracking(lead)
					if err != nil || !reflect.DeepEqual(currentTracking, tracking) {
						return sessionlaunch.ErrHeld
					}
					return nil
				}
			}
		}
	}
	open()
	// GitHub may take seconds. Keep both the publication lock and the
	// session locks free during inspection, then verify the same audience
	// and tracking again before publishing any card.
	if err == nil && path == "/api/sessions/"+slug+"/details" && req.URL.RawQuery == snajpagentRepositoriesQuery && scoped && grant.audience == audience {
		if current, _ := runtime.observedHistoryGrant(scope); current != grant {
			retired()
			return true
		}
		if err = recheck(ctx); err == nil {
			original := tracking
			release()
			release = nil
			handler = s.prepareSnajpagentRepositories(ctx, original)
			open()
			if err == nil && !reflect.DeepEqual(original, tracking) {
				err = sessionlaunch.ErrHeld
			}
		}
	}
	scopeChanged := scoped && recheck != nil && grant.audience != audience
	if err != nil || scopeChanged {
		switch {
		case errors.Is(err, errSnajpagentHistoryAuthority):
			runtime.clearHistoryGrants(order, false)
		case !scopeChanged && passiveReadUnavailable(err):
			return true
		case errors.Is(err, errSnajpagentHistoryBusy):
			refuse(http.StatusServiceUnavailable, "navigation_unavailable")
			return true
		case scoped:
			runtime.retireHistoryGrant(grant)
		}
		retired()
		return true
	}
	if post && (s.requireCurrentHostProfileIdentity() != nil || s.requireSnajpagentProviderAdmission(slug) != nil) {
		refuse(http.StatusConflict, "navigation_unavailable")
		return true
	}
	if issueScope {
		grant = runtime.replaceHistoryGrant(&audience)
		if grant == nil {
			retired()
			return true
		}
		scoped = true
	}
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	verify := func(ctx context.Context) error {
		if scoped && runtime.grants[scope] != grant {
			return errSnajpagentNavigationScopeChanged
		}
		return recheck(ctx)
	}
	if err := verify(ctx); err != nil {
		if !passiveReadUnavailable(err) {
			retired()
		}
		return true
	}

	transport.refusal = ctx
	transport.checkPublication = verify
	defer transport.abortUnfinished()
	pageScope := ""
	if scoped {
		pageScope = grant.scope
	}
	handler(transport, req.WithContext(ctx), tracking, pageScope, lead)
	transport.finish()
	return true
}

func readySnajpagentNavigationTracking(lead *snajpagentHistoryLead) (*session.Summary, error) {
	scope := lead.audience.receipt
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || !snajpagentLiveWork(tracking) || !matchesSnajpagentCreation(tracking, lead.receipt, "ready") {
		return nil, sessionlaunch.ErrHeld
	}
	return tracking, nil
}

func (s *Server) snajpagentRepositoryInventory(ctx context.Context, summary *session.Summary) ([]session.Repository, error) {
	if summary.Archived {
		return summary.Repositories, nil
	}
	return s.activeRepositories(ctx, summary)
}

func (s *Server) snajpagentRepositoryCount(ctx context.Context, summary *session.Summary) countSnapshot {
	repositories, err := s.snajpagentRepositoryInventory(ctx, summary)
	return snajpagentInventoryCount(repositories, err)
}

// Discovery spans the whole workspace. An incomplete scan can still
// identify registered worktrees here. Never infer zero from a failed scan.
func snajpagentInventoryCount(repositories []session.Repository, err error) countSnapshot {
	return countSnapshot{Known: err == nil || len(repositories) > 0, Value: len(repositories), Stale: err != nil && len(repositories) > 0}
}

// Chat must not start or wait for Git discovery across the workspace.
// The existing count and Repositories reads still refresh the full inventory.
func (s *Server) loadSnajpagentRepositoryPage(data *pageData) {
	repositories := data.Session.Repositories
	var err error
	if !data.Session.Archived {
		service := s.reviews()
		service.discoveryMu.Lock()
		fresh := time.Since(service.discoveryAt) < repositoryDiscoveryTTL
		discovered, discoveryErr := service.discovery[data.Session.Slug], service.discoveryErr
		service.discoveryMu.Unlock()
		if !fresh {
			// Only a registered name can contribute without Git proof. If
			// another directory could add a checkout, keep the count partial.
			entries, readErr := repositoryCheckoutEntries(s.config.Workspace, data.Session.Slug)
			for _, repo := range repositories {
				delete(entries, repo.Name)
			}
			partial := readErr != nil
			for _, dir := range entries {
				partial = partial || dir
			}
			if partial {
				n := len(repositories)
				data.RepositoryCount = countSnapshot{Known: n > 0, Value: n, Stale: n > 0}
				return
			}
		} else {
			repositories, err = session.MergeActiveRepositories(repositories, discovered)
			err = errors.Join(discoveryErr, err)
		}
	}
	data.RepositoryCount = snajpagentInventoryCount(repositories, err)
	if err != nil {
		return
	}
	data.Repositories = s.repository.Skeleton(data.Session.Slug, repositories, data.Session.Archived)
	s.loadRepositoryCheckoutPresence(data)
}

func (s *Server) prepareSnajpagentRepositories(ctx context.Context, summary *session.Summary) func(http.ResponseWriter, *http.Request, *session.Summary, string, *snajpagentHistoryLead) {
	inspection := *summary
	repositories, err := s.snajpagentRepositoryInventory(ctx, summary)
	inspection.Repositories = repositories
	var data pageData
	if err == nil {
		data = pageData{Session: summary, Repositories: s.repositories(ctx, &inspection)}
		s.loadRepositoryCheckoutPresence(&data)
	}
	return func(w http.ResponseWriter, _ *http.Request, summary *session.Summary, scope string, _ *snajpagentHistoryLead) {
		if err != nil {
			s.writeReviewError(w, summary, err)
			return
		}
		var fragment strings.Builder
		if err := s.templates.ExecuteTemplate(&fragment, "repositories", data); err != nil {
			s.writeReviewError(w, summary, err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"repositoriesHTML": fragment.String(), "conversationScope": scope, "repositoryCount": len(data.Repositories)})
	}
}

// The protected picker writes exactly one canonical member query.
func snajpagentNavigationMember(raw string) string {
	address, found := strings.CutPrefix(raw, "member=")
	if !found || address == "lead" || !memberConversationAddress.MatchString(address) {
		return ""
	}
	return address
}

func admitsSnajpagentNavigationMember(address string, view *teamManagementView) bool {
	if address == "" {
		return true
	}
	if view != nil {
		for _, row := range view.Rows {
			if row.Address == address && row.ProtectedHistory && row.Scope != "" {
				return true
			}
		}
	}
	return false
}

func validSnajpagentNavigationQuery(raw string) bool {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	switch values.Get("tab") {
	case "files", "artifacts", "resources", "clusters", "reservations", "monitors", "tasks":
		return len(values) == 1 && len(values["tab"]) == 1
	case "repositories":
	default:
		return false
	}
	for key, entry := range values {
		if len(entry) != 1 || entry[0] == "" {
			return false
		}
		value := entry[0]
		switch key {
		case "tab":
		case "repository", "review", "snapshot", "file":
			if !reviewToken(value) {
				return false
			}
		case "commit":
			if !repositoryObjectID(value) {
				return false
			}
		case "view":
			if value != "file" && value != "diff" {
				return false
			}
		case "layout":
			if value != "split" && value != "unified" {
				return false
			}
		case "version":
			if value != "old" && value != "new" {
				return false
			}
		case "kind":
			if value != "staged" && value != "unstaged" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

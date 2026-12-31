package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type providerView struct {
	Providers       []codexproviders.PublicProvider `json:"providers"`
	Active          string                          `json:"active"`
	Operation       *publicProviderOperation        `json:"operation,omitempty"`
	Default         string                          `json:"default"`
	Session         string                          `json:"session,omitempty"`
	Inherited       bool                            `json:"inherited"`
	WorkerOverrides bool                            `json:"workerOverrides,omitempty"`
	MemberCounts    *providerMemberCountsView       `json:"memberCounts,omitempty"`
}

type providerMemberCountsView struct {
	Session         string         `json:"session"`
	Identity        string         `json:"identity"`
	State           string         `json:"state"`
	Counts          map[string]int `json:"counts,omitempty"`
	RosterRevision  string         `json:"rosterRevision,omitempty"`
	BindingRevision string         `json:"bindingRevision,omitempty"`
	Generation      string         `json:"generation,omitempty"`
	Reason          string         `json:"reason,omitempty"`
	ObservedAt      string         `json:"observedAt,omitempty"`
}

// The legacy native resolver registers this adapter. Shared portal reads never
// choose a native global endpoint from a backend name.
type codexScopedProviderInfo struct {
	server                *Server
	slug, address, thread string
}

func (p codexScopedProviderInfo) ReadProvider(ctx context.Context, id backend.Identity) (backend.ProviderInfo, error) {
	if id.ConversationID != p.thread {
		return backend.ProviderInfo{}, errors.New("conversation identity changed")
	}
	result := backend.ProviderInfo{ThreadID: id.ConversationID, Generation: id.Generation,
		ObservedAt: time.Now().UTC(), Usage: backend.ProviderUsage{State: "unavailable", Reason: "usage_unavailable"}}
	view, err := p.server.providerSessionView(p.slug)
	if err == nil {
		view.Active, err = p.server.providerForWorker(p.slug, p.address)
	}
	limitsID := view.Active
	if errors.Is(err, os.ErrNotExist) {
		// Legacy hosts without a route catalog use the native subscription.
		result.ProviderID, result.ProviderLabel = "openai", "OpenAI"
	} else if err != nil {
		return result, err
	} else {
		for _, provider := range view.Providers {
			if provider.ID == view.Active {
				result.ProviderID, result.ProviderLabel = provider.ID, provider.Label
			}
		}
	}
	limits, err := p.server.loadProviderLimits(ctx, limitsID)
	if err == nil {
		result.Usage = scopedProviderUsage(limits)
	}
	return result, nil
}

type publicProviderOperation struct {
	ID              string   `json:"id"`
	Target          string   `json:"target"`
	Phase           string   `json:"phase"`
	Blockers        []string `json:"blockers"`
	Message         string   `json:"message,omitempty"`
	Session         string   `json:"session,omitempty"`
	Worker          string   `json:"worker,omitempty"`
	Stage           string   `json:"stage,omitempty"`
	Thread          string   `json:"thread,omitempty"`
	ThreadLabel     string   `json:"threadLabel,omitempty"`
	CanCancel       bool     `json:"canCancel"`
	CancelRequested bool     `json:"cancelRequested,omitempty"`
	Dismissed       bool     `json:"dismissed,omitempty"`
	FinishedAt      string   `json:"finishedAt,omitempty"`
	Completed       int      `json:"completed"`
	Total           int      `json:"total"`
	CreatedAt       string   `json:"createdAt,omitempty"`
	UpdatedAt       string   `json:"updatedAt,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

func (s *Server) providerState() (codexproviders.Catalog, codexproviders.State, error) {
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return catalog, codexproviders.State{}, err
	}
	state, err := codexproviders.ReadState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, catalog)
	return catalog, state, err
}

func (s *Server) providerView() (providerView, error) {
	return s.providerSessionView("")
}

func (s *Server) providerSessionView(slug string) (providerView, error) {
	catalog, state, err := s.providerState()
	if err != nil {
		return providerView{}, err
	}
	view := providerView{Providers: []codexproviders.PublicProvider{}, Active: state.Active, Default: state.Active, Session: slug, Inherited: true}
	if slug != "" {
		summary, err := session.Find(s.config.Workspace, slug)
		if err != nil {
			return providerView{}, err
		}
		view.Active = state.Provider(slug, summary.Codex.ThreadID)
		selection, selected := state.Sessions[slug]
		view.Inherited = !selected || selection.RootThreadID != summary.Codex.ThreadID
		for _, worker := range state.Workers {
			if worker.Key.Slug == slug && worker.Key.RootThreadID == summary.Codex.ThreadID {
				view.WorkerOverrides = true
				break
			}
		}
	}
	for _, provider := range catalog.Providers {
		view.Providers = append(view.Providers, provider.Public())
	}
	if o := state.Operation; o != nil {
		view.Operation = &publicProviderOperation{ID: o.ID, Target: o.Target, Phase: o.Phase, Blockers: o.Blockers, Message: o.Message, Session: o.Session, Stage: o.Stage, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt}
		if o.Worker != nil {
			view.Operation.Worker = o.Worker.Member
		}
		view.Operation.CancelRequested, view.Operation.Dismissed = o.CancelRequested, o.Dismissed
		view.Operation.CanCancel = !o.CancelRequested && (o.Phase == "waiting" || o.Strategy == "scoped-v1" && o.Phase == "applying" && (o.Stage == "quiescing" || o.Stage == "preparing") || codexproviders.IsForkStrategy(o.Strategy) && (o.Phase == "applying" || o.Phase == "recovery-required") && o.Stage == "preparing")
		if o.Phase == "applied" || o.Phase == "failed" || o.Phase == "canceled" {
			view.Operation.FinishedAt = o.UpdatedAt
		}
		if o.Strategy == "scoped-v1" {
			path := filepath.Join(s.config.UserStateRoot, "providers", s.config.WorkspaceName, o.ID+".snapshot.json.progress")
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && info.Size() <= 64*1024 {
				data, err := os.ReadFile(path)
				var progress struct {
					Operation   string `json:"operation"`
					Stage       string `json:"stage"`
					Thread      string `json:"thread"`
					ThreadLabel string `json:"threadLabel"`
					Completed   int    `json:"completed"`
					Total       int    `json:"total"`
					UpdatedAt   string `json:"updatedAt"`
					Reason      string `json:"reason"`
				}
				if err == nil && json.Unmarshal(data, &progress) == nil && progress.Operation == o.ID {
					view.Operation.Stage, view.Operation.Thread = progress.Stage, progress.Thread
					view.Operation.ThreadLabel = progress.ThreadLabel
					view.Operation.Completed, view.Operation.Total = progress.Completed, progress.Total
					view.Operation.UpdatedAt, view.Operation.Reason = progress.UpdatedAt, progress.Reason
				}
			}
		}
	}
	return view, nil
}

func (s *Server) codexProviders(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("session")
	if slug != "" && !session.ValidSlug(slug) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid provider session"})
		return
	}
	view, err := s.providerSessionView(slug)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Providers unavailable"})
		return
	}
	memberSession, memberIdentity := r.URL.Query().Get("memberSession"), r.URL.Query().Get("memberIdentity")
	if (memberSession == "") != (memberIdentity == "") || memberSession != "" && (!session.ValidSlug(memberSession) || !messageDigestPattern.MatchString(memberIdentity)) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid provider member scope"})
		return
	}
	if memberSession != "" {
		view.MemberCounts = s.providerMemberCounts(r.Context(), memberSession, memberIdentity, view.Providers)
	}
	s.writeJSON(w, http.StatusOK, view)
}

func unavailableProviderMemberCounts(slug, identity, reason string) *providerMemberCountsView {
	return &providerMemberCountsView{Session: slug, Identity: identity, State: "unavailable", Reason: reason}
}

func (s *Server) providerMemberCounts(ctx context.Context, slug, identity string, providers []codexproviders.PublicProvider) *providerMemberCountsView {
	result, _ := s.readProviderMemberCounts(ctx, slug, identity, providers, true)
	return result
}

func (s *Server) cachedProviderMemberCounts(ctx context.Context, slug, identity string, providers []codexproviders.PublicProvider) (*providerMemberCountsView, bool) {
	return s.readProviderMemberCounts(ctx, slug, identity, providers, false)
}

func (s *Server) providerOverviewJSON(ctx context.Context, slug, identity string) string {
	view, err := s.providerSessionView(slug)
	if err != nil {
		return ""
	}
	counts, ok := s.cachedProviderMemberCounts(ctx, slug, identity, view.Providers)
	if !ok || counts.State != "known" {
		return ""
	}
	view.MemberCounts = counts
	data, err := json.Marshal(view)
	if err != nil {
		return ""
	}
	return string(data)
}

func providerMemberCountIDsEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func providerMemberCountMap(counts teamruntime.ProviderMemberCounts, providers []codexproviders.PublicProvider) (map[string]int, bool) {
	known := make(map[string]int, len(providers))
	for _, provider := range providers {
		if provider.ID == "" {
			return nil, false
		}
		if _, exists := known[provider.ID]; exists {
			return nil, false
		}
		known[provider.ID] = 0
	}
	for provider, count := range counts.Counts {
		if _, ok := known[provider]; !ok || count < 0 {
			return nil, false
		}
		known[provider] = count
	}
	return known, len(known) > 0
}

func (s *Server) providerMemberCountsKnown(slug, identity string, counts teamruntime.ProviderMemberCounts, providers []codexproviders.PublicProvider, observedAt time.Time) (*providerMemberCountsView, bool) {
	known, ok := providerMemberCountMap(counts, providers)
	if !ok {
		return unavailableProviderMemberCounts(slug, identity, "provider_changed"), false
	}
	generationInput := strings.Join([]string{s.config.PackageRoot, counts.Incarnation, identity}, "\x00")
	generationSum := sha256.Sum256([]byte(generationInput))
	return &providerMemberCountsView{
		Session: slug, Identity: identity, State: "known", Counts: known,
		RosterRevision: strconv.FormatUint(counts.RosterRevision, 10), BindingRevision: strconv.FormatUint(counts.BindingRevision, 10),
		Generation: hex.EncodeToString(generationSum[:]), ObservedAt: observedAt.UTC().Format(time.RFC3339Nano),
	}, true
}

func (s *Server) validateProviderMemberCountContext(ctx context.Context, slug, identity string, summary *session.Summary, store *teamruntime.Store, counts teamruntime.ProviderMemberCounts, providerIDs []string) string {
	if ctx.Err() != nil {
		return "canceled"
	}
	again, err := session.Find(s.config.Workspace, slug)
	if err != nil || again.Root != summary.Root || again.Codex != summary.Codex || again.Archived != summary.Archived {
		return "identity_changed"
	}
	after, err := session.ObservationIdentity(again.Workspace, again.Slug, filepath.Join(again.Workspace, again.Root, again.Slug), again.Codex.ThreadID)
	if err != nil || after != identity {
		return "identity_changed"
	}
	if err := store.ValidateCurrentProviderMemberCounts(slug, summary.Codex.ThreadID, counts); err != nil {
		return "route_changed"
	}
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return "generation_changed"
	}
	fresh, err := s.providerView()
	if err != nil {
		return "provider_changed"
	}
	freshProviderIDs, ok := providerMemberCountsProviderIDs(fresh.Providers)
	if !ok || !providerMemberCountIDsEqual(freshProviderIDs, providerIDs) {
		return "provider_changed"
	}
	if ctx.Err() != nil {
		return "canceled"
	}
	return ""
}

func (s *Server) readProviderMemberCounts(ctx context.Context, slug, identity string, providers []codexproviders.PublicProvider, allowCold bool) (*providerMemberCountsView, bool) {
	result := unavailableProviderMemberCounts(slug, identity, "validation_failed")
	key := providerMemberCountsCacheKey{workspace: s.config.Workspace, slug: slug}
	invalidate := func(reason string) (*providerMemberCountsView, bool) {
		s.providerCountsCache.invalidate(key)
		result.Reason = reason
		return result, false
	}
	_, unlockTransition, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		if ctx.Err() != nil {
			result.Reason = "canceled"
		} else {
			result.Reason = "busy"
		}
		return result, false
	}
	defer unlockTransition()
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return invalidate("generation_changed")
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil {
		return invalidate("identity_changed")
	}
	if summary.Archived || summary.Lifecycle == "archived" || summary.Codex.ThreadID == "" || summary.Backend != nil {
		s.providerCountsCache.invalidate(key)
		return &providerMemberCountsView{Session: slug, Identity: identity, State: "unsupported", Reason: "unsupported_scope"}, false
	}
	directory := filepath.Join(summary.Workspace, summary.Root, summary.Slug)
	observed, err := session.ObservationIdentity(summary.Workspace, summary.Slug, directory, summary.Codex.ThreadID)
	if err != nil || observed != identity {
		return invalidate("identity_changed")
	}
	runtimeLock, err := session.LockRuntimeShared(s.config.AuthorityDir, slug)
	if err != nil {
		result.Reason = "busy"
		return result, false
	}
	defer runtimeLock.Close()
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return invalidate("validation_failed")
	}
	providerIDs, ok := providerMemberCountsProviderIDs(providers)
	if !ok {
		return invalidate("provider_changed")
	}
	changed := false
	if cached, found := s.providerCountsCache.lookup(key); found {
		reason := ""
		if cached.identity != identity || cached.root != summary.Codex.ThreadID {
			reason = "identity_changed"
		} else if cached.packageRoot != s.config.PackageRoot {
			reason = "generation_changed"
		} else if !providerMemberCountIDsEqual(cached.providerIDs, providerIDs) {
			reason = "provider_changed"
		} else if _, valid := providerMemberCountMap(cached.counts, providers); !valid {
			reason = "provider_changed"
		} else {
			reason = s.validateProviderMemberCountContext(ctx, slug, identity, summary, store, cached.counts, providerIDs)
		}
		if reason == "" {
			view, valid := s.providerMemberCountsKnown(slug, identity, cached.counts, providers, cached.observedAt)
			return view, valid
		}
		if reason == "canceled" {
			result.Reason = reason
			return result, false
		}
		s.providerCountsCache.invalidate(key)
		result.Reason, changed = reason, true
	}
	if !allowCold {
		return result, false
	}
	token := s.providerCountsCache.begin(key)
	release, err := store.TryLockOperation(slug)
	if err != nil {
		if changed {
			result.Reason = "route_changed"
		} else {
			result.Reason = "busy"
		}
		return result, false
	}
	defer release()
	if ctx.Err() != nil {
		result.Reason = "canceled"
		return result, false
	}
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return invalidate("generation_changed")
	}
	counts, err := store.CurrentProviderMemberCounts(slug, summary.Codex.ThreadID)
	if err != nil {
		return invalidate("route_unavailable")
	}
	if _, valid := providerMemberCountMap(counts, providers); !valid {
		return invalidate("provider_changed")
	}
	if reason := s.validateProviderMemberCountContext(ctx, slug, identity, summary, store, counts, providerIDs); reason != "" {
		if reason == "canceled" {
			result.Reason = reason
			return result, false
		}
		return invalidate(reason)
	}
	entry := providerMemberCountsCacheEntry{
		counts: cloneProviderMemberCounts(counts), identity: identity, root: summary.Codex.ThreadID,
		packageRoot: s.config.PackageRoot, providerIDs: append([]string(nil), providerIDs...), observedAt: time.Now().UTC(),
	}
	if !s.providerCountsCache.publish(key, token, entry) {
		result.Reason = "route_changed"
		return result, false
	}
	view, valid := s.providerMemberCountsKnown(slug, identity, counts, providers, entry.observedAt)
	return view, valid
}

func (s *Server) providerMutation(w http.ResponseWriter, r *http.Request, cancel bool) {
	recover := strings.HasSuffix(r.URL.Path, "/recover")
	dismiss := strings.HasSuffix(r.URL.Path, "/dismiss")
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ProviderID     string `json:"providerId"`
		IdempotencyKey string `json:"idempotencyKey"`
		OperationID    string `json:"operationId"`
		Session        string `json:"session"`
		Inherit        bool   `json:"inherit"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	if body.Session != "" {
		if !session.ValidSlug(body.Session) {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid provider session"})
			return
		}
		if summary, err := session.Find(s.config.Workspace, body.Session); err != nil || summary.Archived || summary.Codex.ThreadID == "" {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Provider session is unavailable"})
			return
		}
	}
	catalog, _, err := s.providerState()
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Providers unavailable"})
		return
	}
	action := "request"
	arguments := []string{body.ProviderID, body.IdempotencyKey}
	if cancel || recover || dismiss {
		action = "cancel"
		if recover {
			action = "recover"
		}
		if dismiss {
			action = "dismiss"
		}
		arguments = []string{body.OperationID}
		if !queueClientMessageIDPattern.MatchString(body.OperationID) {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid provider operation"})
			return
		}
	} else if _, err = catalog.Find(body.ProviderID); err != nil || !queueClientMessageIDPattern.MatchString(body.IdempotencyKey) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid provider request"})
		return
	}
	if !cancel && !recover && !dismiss && body.Session != "" {
		arguments = append(arguments, "--session", body.Session)
	}
	if body.Inherit {
		if cancel || recover || dismiss || body.Session == "" {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Select a session to use the workspace default"})
			return
		}
		arguments = append(arguments, "--inherit")
	}
	// The host command takes the generation/request locks itself. Holding a
	// second transition lock here would deadlock its exclusive apply admission.
	ctx, stop := context.WithTimeout(r.Context(), 15*time.Second)
	defer stop()
	command := exec.CommandContext(ctx, filepath.Join(s.config.HostProfile, "bin/workspace-host"), append([]string{"provider", action, s.config.WorkspaceName}, arguments...)...)
	diagnostic := boundedCoordinationBuffer{limit: 4096, truncate: true}
	command.Stderr = &diagnostic
	if err := command.Run(); err != nil {
		commandContextErr, requestContextErr := ctx.Err(), r.Context().Err()
		processState, exitCode := "unavailable", "unavailable"
		if command.ProcessState != nil {
			processState = command.ProcessState.String()
			exitCode = fmt.Sprint(command.ProcessState.ExitCode())
		}
		// Keep private host diagnostics on the existing portal journal route.
		// Promoted ReadFrom can bypass the buffer's Write cap; limit only this
		// excerpt, leaving the public classification input unchanged.
		stderr := diagnostic.String()
		stderrAtLimit := len(stderr) >= 4096
		if len(stderr) > 4096 {
			stderr = stderr[:4096]
		}
		s.config.Logger.Printf("provider request host failure action=%s error_type=%T error=%q command_context=%q request_context=%q process_state=%q exit_code=%s stderr_at_limit=%t stderr_prefix=%q",
			action, err, err.Error(), fmt.Sprint(commandContextErr), fmt.Sprint(requestContextErr), processState, exitCode, stderrAtLimit, stderr)
		message := "Provider request could not be accepted. Refresh its status and retry."
		if strings.Contains(diagnostic.String(), "workspace package transition is in progress") {
			message = "A workspace package update is in progress. Retry after it finishes."
		}
		if strings.Contains(diagnostic.String(), "another provider request is pending") {
			message = "A provider switch is already running. Its progress is shown below."
		}
		if strings.Contains(diagnostic.String(), "provider preparation has ended") {
			message = "Preparation has ended. Check the switch result or use its recovery action."
		}
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": message})
		return
	}
	view, err := s.providerSessionView(body.Session)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Provider status unavailable"})
		return
	}
	s.writeJSON(w, http.StatusAccepted, view)
}

// providerAdmissionObservation is local to one read. It must not be retained as
// permission for a later action, which needs its own fresh admission.
type providerAdmissionObservation struct {
	summaries map[string]*session.Summary
	state     codexproviders.State
}

func (s *Server) requireProviderAdmission(slugs ...string) error {
	_, err := s.observeProviderAdmission(slugs...)
	return err
}

// Managed callers have their own authority and use schema-8 tracking only
// to select the exact target of the workspace provider-state checks.
func (s *Server) requireSnajpagentProviderAdmission(slug string) error {
	return s.checkSnajpagentProviderTracking(slug, false)
}

// Only controls for the existing live team accept completed work. Background
// dispatch, cross-session communication and cold starts still require active work.
func (s *Server) requireSnajpagentTeamAdmission(slug string) error {
	return s.checkSnajpagentProviderTracking(slug, true)
}

func (s *Server) checkSnajpagentProviderTracking(slug string, liveTeam bool) error {
	summary, err := session.FindSnajpagentTracking(s.config.Workspace, slug)
	if err != nil {
		return err
	}
	if !snajpagentLiveWork(summary) || !liveTeam && summary.Lifecycle != "active" || summary.Creation.State != "ready" {
		return errors.New("managed provider admission requires ready work")
	}
	observation := providerAdmissionObservation{summaries: map[string]*session.Summary{slug: summary}}
	_, err = s.observeUnmarkedProviderAdmission(observation, slug)
	return err
}

func (s *Server) observeProviderAdmission(slugs ...string) (providerAdmissionObservation, error) {
	var observation providerAdmissionObservation
	var marked *session.Summary
	summaries := map[string]*session.Summary{}
	observation.summaries = summaries
	for _, slug := range slugs {
		if slug == "" {
			continue
		}
		summary, err := session.Find(s.config.Workspace, slug)
		if errors.Is(err, os.ErrNotExist) {
			// Legacy journal recovery can outlive tracking. A retained binding
			// below still requires its marked manifest and cannot fall back.
			continue
		}
		if err != nil {
			return observation, err
		}
		summaries[slug] = summary
		if summary.Codex.BindingSchema >= 3 && (marked == nil || summary.Codex.BindingSchema > marked.Codex.BindingSchema) {
			marked = summary
		}
	}
	if marked != nil {
		identity, err := readHostProfileIdentity(s.config.HostProfile)
		selected, selectErr := filepath.EvalSymlinks(s.config.HostProfile)
		if err != nil || selectErr != nil || identity != s.hostProfile || s.config.PackageRoot == "" || selected != s.config.PackageRoot {
			return observation, errors.New("marked admission package generation changed")
		}
		data, err := os.ReadFile(filepath.Join(selected, "share", "workspace-portal", "runtime-contract.json"))
		var contract map[string]json.RawMessage
		if err != nil || session.DecodePiCreationJSON(data, &contract, 64<<10) != nil || !supportsProviderContract(contract, marked.Codex.BindingSchema) {
			return observation, errors.New("selected package cannot admit Codex bindings")
		}
		catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
		if err != nil {
			return observation, err
		}
		state, err := codexproviders.ReadBindingState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, catalog)
		if err == nil && !supportsProviderContract(contract, state.Schema) {
			return observation, errors.New("selected package cannot read current Codex bindings")
		}
		if err != nil {
			return observation, err
		}
		observation.state = state
		for _, slug := range slugs {
			summary := summaries[slug]
			if summary == nil {
				return observation, errors.New("marked admission scope is incomplete")
			}
			if summary.Codex.BindingSchema >= 3 {
				binding, ok := state.Bindings[slug]
				if (summary.Schema != 6 && summary.Schema != 7) || summary.Codex.SocketPath != s.config.CodexSocket || !ok || binding.RootThreadID != summary.Codex.ThreadID {
					return observation, errors.New("marked admission origin changed")
				}
			} else if _, ok := state.Bindings[slug]; ok {
				return observation, errors.New("binding has no marked manifest")
			}
			if state.BlocksSession(slug, summary.Codex.ThreadID) {
				return observation, errors.New("workspace provider transition is reserved; wait for completion or recover it")
			}
		}
		return observation, nil
	}

	return s.observeUnmarkedProviderAdmission(observation, slugs...)
}

func (s *Server) observeUnmarkedProviderAdmission(observation providerAdmissionObservation, slugs ...string) (providerAdmissionObservation, error) {
	_, state, err := s.providerState()
	if errors.Is(err, os.ErrNotExist) {
		// A removed catalog must not hide an existing reservation.
		path, pathErr := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
		if pathErr != nil {
			if s.config.WorkspaceName == "" {
				return observation, nil
			}
			return observation, pathErr
		}
		if _, stateErr := os.Lstat(path); errors.Is(stateErr, os.ErrNotExist) {
			return observation, nil
		}
	}
	if err != nil {
		return observation, err
	}
	observation.state = state
	for _, slug := range slugs {
		if _, bound := state.Bindings[slug]; bound {
			return observation, errors.New("retained binding has no marked manifest")
		}
	}
	if state.Operation.Reserved() {
		if state.Operation.Strategy == "scoped-v1" || state.Operation.Strategy == "fork-v2" {
			if len(slugs) == 0 {
				return observation, nil
			}
			for _, slug := range slugs {
				if slug == "" {
					return observation, errors.New("provider admission scope is incomplete")
				}
				summary := observation.summaries[slug]
				if summary == nil {
					return observation, errors.New("provider admission scope is unavailable")
				}
				if state.BlocksSession(slug, summary.Codex.ThreadID) {
					return observation, errors.New("workspace provider transition is reserved; wait for completion or recover it")
				}
			}
			return observation, nil
		}
		return observation, errors.New("workspace provider transition is reserved; wait for completion or recover it")
	}
	return observation, nil
}

// New packages admit the retained uniform schema as well as mixed workers;
// marked schema-4 sessions require all three matching reader capabilities.
func supportsProviderContract(contract map[string]json.RawMessage, required int) bool {
	modern := string(contract["codexProviderBindingStateSchema"]) == "4" &&
		string(contract["codexProviderForkTransitionPolicy"]) == "2" &&
		string(contract["codexRuntimeAuthoritySchema"]) == "4"
	legacy := string(contract["codexProviderBindingStateSchema"]) == "3" &&
		string(contract["codexProviderForkTransitionPolicy"]) == "1" &&
		string(contract["codexRuntimeAuthoritySchema"]) == "3"
	return modern || required == 3 && legacy
}

func (s *Server) validateCreationProvider(id string) error {
	if id == "" {
		return nil
	}
	catalog, _, err := s.providerState()
	if err != nil {
		return errors.New("provider catalog is unavailable")
	}
	_, err = catalog.Find(id)
	return err
}

func (s *Server) loadProviderLimits(ctx context.Context, id string) (codexLimitsSnapshot, error) {
	catalog, state, err := s.providerState()
	if errors.Is(err, os.ErrNotExist) && id == "" {
		if err := s.requireProviderAdmission(); err != nil {
			return codexLimitsSnapshot{}, err
		}
		return s.loadCodexLimits(ctx)
	}
	if err != nil {
		return codexLimitsSnapshot{}, err
	}
	if id == "" {
		id = state.Active
	}
	p, err := catalog.Find(id)
	if err != nil {
		return codexLimitsSnapshot{}, err
	}
	if p.Kind == "subscription" {
		result, err := s.loadCodexLimits(ctx)
		result.Provider = p.Public()
		result.CanReset = result.CanReset && state.Active == p.ID && !state.Operation.Reserved()
		return result, err
	}
	credential, err := codexproviders.CaptureCredential(p)
	if err != nil {
		return codexLimitsSnapshot{}, err
	}
	return s.loadCapturedProviderLimits(ctx, catalog.Digest, p, credential)
}

func (s *Server) loadCapturedProviderLimits(ctx context.Context, catalogDigest string, p codexproviders.Provider, credential codexproviders.CredentialSnapshot) (codexLimitsSnapshot, error) {
	key := catalogDigest + "/" + p.ID + "/" + credential.CacheIdentity()
	s.codexLimitsMu.Lock()
	if s.providerLimits == nil {
		s.providerLimits = map[string]*codexLimitsCall{}
	}
	if call := s.providerLimits[key]; call != nil {
		complete := false
		select {
		case <-call.done:
			complete = true
		default:
		}
		if !complete || time.Since(call.result.UpdatedAt) < 30*time.Second {
			s.codexLimitsMu.Unlock()
			defer readStage(ctx, "limits_cache_wait")()
			select {
			case <-call.done:
				return call.result, call.err
			case <-ctx.Done():
				return codexLimitsSnapshot{}, ctx.Err()
			}
		}
	}
	if len(s.providerLimits) > 128 {
		s.providerLimits = map[string]*codexLimitsCall{}
	}
	call := &codexLimitsCall{done: make(chan struct{})}
	s.providerLimits[key] = call
	s.codexLimitsMu.Unlock()
	readCtx, stop := context.WithTimeout(s.operationContext, 10*time.Second)
	defer stop()
	metrics, err := codexproviders.ReadMetricsWithCredential(readCtx, p, credential)
	call.err = err
	if err == nil {
		call.result = codexLimitsSnapshot{Windows: []codex.RateLimitWindow{}, Provider: p.Public(), Metrics: &metrics, UpdatedAt: time.Now().UTC()}
		for _, entry := range []struct {
			key      string
			duration int64
		}{{"primary", 300}, {"secondary", 10080}} {
			if remaining, ok := metrics.PoolRemaining[entry.key]; ok {
				duration := entry.duration
				call.result.Windows = append(call.result.Windows, codex.RateLimitWindow{UsedPercent: int(100 - remaining), WindowDurationMins: &duration})
			}
		}
	}
	s.codexLimitsMu.Lock()
	if err != nil {
		delete(s.providerLimits, key)
	}
	close(call.done)
	s.codexLimitsMu.Unlock()
	return call.result, call.err
}

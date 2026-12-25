package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

const (
	codexMessageDiscoveryOperation = "message/discovery"
	codexMessageDiscoveryCursor    = "X-Workspace-Message-Discovery"
	codexMessageDiscoveryBudget    = 30 * time.Second // The conversation operation window.
	codexMessageDiscoveryStartTime = 7 * time.Second
	codexMessageDiscoveryScopeTime = 3 * time.Second
)

type codexMessageFirstUseClient interface {
	OfferMessageFirstUse(context.Context, workspacecodex.MessageDiscoveryScope) ([]string, error)
	TakeMessageFirstUse(workspacecodex.MessageDiscoveryScope, string) (func(context.Context) context.Context, func())
}

type codexMessageDiscoveryClient interface {
	SupportsMessageDiscovery() bool
	ReadyReadContext() func(context.Context) context.Context
	AdvanceConversationMessageIndex(context.Context, time.Time, time.Time, workspacecodex.MessageDiscoveryScope, string, [32]byte) (string, error)
}

func (s *Server) codexMessageDiscoveryClient() codexMessageDiscoveryClient {
	client, ok := s.config.Codex.(codexMessageDiscoveryClient)
	if !ok || !client.SupportsMessageDiscovery() {
		return nil
	}
	return client
}

func (s *Server) codexMessageFirstUseClient() codexMessageFirstUseClient {
	client, ok := s.config.Codex.(codexMessageFirstUseClient)
	if !ok || s.codexMessageDiscoveryClient() == nil {
		return nil
	}
	return client
}

func codexDiscoveryReadUnavailable(err error) bool {
	var transport *codex.TransportError
	return errors.As(err, &transport) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func (s *Server) codexMessageDiscovery(w http.ResponseWriter, r *http.Request, slug, member string) {
	entry := time.Now()
	w.Header().Set("Cache-Control", "no-store")
	client := s.codexMessageDiscoveryClient()
	conditions, origins := r.Header.Values("X-Workspace-Worker-Condition"), r.Header.Values("Origin")
	cursors := r.Header.Values(codexMessageDiscoveryCursor)
	if client == nil || r.Method != http.MethodGet || r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.RawQuery != "" ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(conditions) != 1 || len(conditions[0]) > 512 || len(cursors) > 1 {
		http.NotFound(w, r)
		return
	}
	if len(origins) > 1 || len(origins) == 1 && !s.validMutation(r) {
		s.writeError(w, r, http.StatusForbidden, "request origin is not allowed")
		return
	}
	owner, claimed, ok := strings.Cut(conditions[0], "/")
	if !ok || !messageDigestPattern.MatchString(owner) || claimed == "" {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithDeadline(client.ReadyReadContext()(r.Context()), entry.Add(codexMessageDiscoveryBudget))
	defer cancel()
	stop := context.AfterFunc(s.operationContext, cancel)
	defer stop()
	check := func() bool {
		ctx, cancel := context.WithTimeout(ctx, codexMessageDiscoveryScopeTime)
		defer cancel()
		status := s.checkCodexMessageDiscoveryScope(ctx, slug, member, owner, claimed)
		switch status {
		case http.StatusOK:
			return true
		case http.StatusServiceUnavailable:
			s.writeError(w, r, status, http.StatusText(status))
		default:
			s.writeError(w, r, status, "The selected worker changed. Reload the session.")
		}
		return false
	}
	if !check() {
		return
	}
	deadline, _ := ctx.Deadline()
	scope := workspacecodex.MessageDiscoveryScope{Slug: slug, Member: member, Owner: owner, Thread: claimed}
	if len(cursors) == 1 && cursors[0] == "fresh" {
		allocator := s.codexMessageFirstUseClient()
		if allocator == nil {
			http.NotFound(w, r)
			return
		}
		ids, err := allocator.OfferMessageFirstUse(ctx, scope)
		if err != nil {
			if check() {
				s.writeError(w, r, http.StatusServiceUnavailable, http.StatusText(http.StatusServiceUnavailable))
			}
			return
		}
		if !check() {
			return
		}
		s.writeJSON(w, http.StatusOK, struct {
			IDs []string `json:"clientUserMessageIds"`
		}{ids})
		return
	}
	next, err := client.AdvanceConversationMessageIndex(ctx, entry.Add(codexMessageDiscoveryStartTime), deadline.Add(-codexMessageDiscoveryScopeTime),
		scope, r.Header.Get(codexMessageDiscoveryCursor), s.messageDiscoveryKey)
	if err != nil {
		if codexDiscoveryReadUnavailable(err) {
			// Ownership could have changed while paging outside the scope locks.
			if check() {
				s.writeError(w, r, http.StatusServiceUnavailable, http.StatusText(http.StatusServiceUnavailable))
			}
		} else {
			s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		}
		return
	}
	if !check() {
		return
	}
	if next != "" {
		w.Header().Set(codexMessageDiscoveryCursor, next)
	}
	s.writeJSON(w, http.StatusOK, struct {
		Complete bool `json:"complete"`
	}{next == ""})
}

// Keep transition, runtime and roster ownership only during each check. No
// attachment preparation, recipient lock or provider effect belongs here.
func (s *Server) checkCodexMessageDiscoveryScope(ctx context.Context, slug, member, owner, claimed string) int {
	_, release, err := s.acquireTransitionContext(ctx, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer release()
	runtime, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, slug)
	if err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return http.StatusServiceUnavailable
		}
		return http.StatusPreconditionFailed
	}
	defer runtime.Close()
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return http.StatusPreconditionFailed
	}
	unlock, err := store.TryLockOperationShared(ctx, slug)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer unlock()
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil || summary.Archived || summary.Terminal || s.requireCurrentHostProfileFor(slug) != nil ||
		s.requireMaintenanceAdmission() != nil {
		return http.StatusPreconditionFailed
	}
	if receipt, ok := s.currentCreation(slug); ok && receipt.blocksSession() {
		return http.StatusPreconditionFailed
	}
	if pending, err := session.PendingLifecycle(s.config.Workspace, slug); err != nil || pending != "" {
		return http.StatusPreconditionFailed
	}
	tracked := *summary
	transportStatus := func() int {
		// A temporary transport failure cannot hide a local denial.
		identity, err := monitorViewIdentity(&tracked)
		if err != nil || identity != owner || codexMessageDiscoveryThread(store, &tracked, member) != claimed ||
			s.recoveryHeld(slug, claimed) || !s.codexRetainedRuntimeReady(&tracked) {
			return http.StatusPreconditionFailed
		}
		authority, ready := s.codexReadyRuntimeAuthority(&tracked)
		if !ready {
			return http.StatusPreconditionFailed
		}
		if err := authority.VerifyTmux(ctx, s.config.Tmux); err != nil && ctx.Err() == nil {
			return http.StatusPreconditionFailed
		}
		return http.StatusServiceUnavailable
	}
	err = s.normalizeInteractivity(ctx, summary)
	if codexDiscoveryReadUnavailable(err) {
		return transportStatus()
	}
	if ctx.Err() != nil {
		return http.StatusServiceUnavailable
	}
	if !summary.Interactive {
		return http.StatusPreconditionFailed
	}
	identity, err := monitorViewIdentity(summary)
	if err != nil || identity != owner {
		return http.StatusPreconditionFailed
	}
	thread := summary.Tmux.CodexThreadID
	if member != "" {
		thread = codexMessageDiscoveryThread(store, summary, member)
		if thread != claimed {
			return http.StatusPreconditionFailed
		}
		err = s.config.VerifyThread(ctx, thread, filepath.Join(s.config.Workspace, "work", slug))
		if codexDiscoveryReadUnavailable(err) {
			return transportStatus()
		}
		if ctx.Err() != nil {
			return http.StatusServiceUnavailable
		}
		if err != nil {
			return http.StatusPreconditionFailed
		}
	}
	if thread == "" || thread != claimed || s.recoveryHeld(slug, thread) {
		return http.StatusPreconditionFailed
	}
	if ctx.Err() != nil || s.operationContext.Err() != nil {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

// Resolve only the tracked target. Current native verification is separate.
func codexMessageDiscoveryThread(store *teamruntime.Store, summary *session.Summary, member string) string {
	original := summary.Codex.ThreadID
	if member != "" {
		target, err := readyConversationMember(store, summary.Slug, summary.Codex.ThreadID, member)
		if err != nil {
			return ""
		}
		original = target.Thread
	}
	if summary.Codex.BindingSchema < 3 {
		return original
	}
	if member == "" {
		member = "lead"
	}
	current, err := store.ResolveConversation(summary.Slug, summary.Codex.ThreadID, member, original)
	if err != nil {
		return ""
	}
	return current.ThreadID
}

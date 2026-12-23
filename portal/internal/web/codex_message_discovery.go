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
	"golang.org/x/sys/unix"
)

const (
	codexMessageDiscoveryOperation = "message/discovery"
	codexMessageDiscoveryBudget    = 10 * time.Second
	codexMessageDiscoveryScopeTime = 3 * time.Second
)

type codexMessageDiscoveryClient interface {
	SupportsMessageDiscovery() bool
	ReadyReadContext() func(context.Context) context.Context
	AdvanceConversationMessageIndex(context.Context, string) (bool, error)
}

func (s *Server) codexMessageDiscoveryClient() codexMessageDiscoveryClient {
	client, ok := s.config.Codex.(codexMessageDiscoveryClient)
	if !ok || !client.SupportsMessageDiscovery() {
		return nil
	}
	return client
}

func (s *Server) codexMessageDiscovery(w http.ResponseWriter, r *http.Request, slug, member string) {
	w.Header().Set("Cache-Control", "no-store")
	client := s.codexMessageDiscoveryClient()
	conditions, origins := r.Header.Values("X-Workspace-Worker-Condition"), r.Header.Values("Origin")
	if client == nil || r.Method != http.MethodGet || r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.RawQuery != "" ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(conditions) != 1 || len(conditions[0]) > 512 {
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

	ctx, cancel := context.WithTimeout(client.ReadyReadContext()(r.Context()), codexMessageDiscoveryBudget)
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
	pages, finish := context.WithDeadline(ctx, deadline.Add(-codexMessageDiscoveryScopeTime))
	complete, err := client.AdvanceConversationMessageIndex(pages, claimed)
	finish()
	if err != nil {
		var transport *codex.TransportError
		if errors.As(err, &transport) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			s.writeError(w, r, http.StatusServiceUnavailable, http.StatusText(http.StatusServiceUnavailable))
		} else {
			s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		}
		return
	}
	if !check() {
		return
	}
	s.writeJSON(w, http.StatusOK, struct {
		Complete bool `json:"complete"`
	}{complete})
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
		s.requireMaintenanceAdmission() != nil || s.requireProviderAdmission(slug) != nil {
		return http.StatusPreconditionFailed
	}
	if receipt, ok := s.currentCreation(slug); ok && receipt.blocksSession() {
		return http.StatusPreconditionFailed
	}
	if pending, err := session.PendingLifecycle(s.config.Workspace, slug); err != nil || pending != "" {
		return http.StatusPreconditionFailed
	}
	s.normalizeInteractivity(ctx, summary)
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
		target, err := readyConversationMember(store, slug, summary.Codex.ThreadID, member)
		if err != nil {
			return http.StatusPreconditionFailed
		}
		thread = target.Thread
		if summary.Codex.BindingSchema >= 3 {
			current, err := store.ResolveConversation(slug, summary.Codex.ThreadID, member, target.Thread)
			if err != nil {
				return http.StatusPreconditionFailed
			}
			thread = current.ThreadID
		}
		if thread != claimed || s.config.VerifyThread(ctx, thread, filepath.Join(s.config.Workspace, "work", slug)) != nil {
			if ctx.Err() != nil {
				return http.StatusServiceUnavailable
			}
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

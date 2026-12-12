package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// SnajpagentHistoryServices supplies the candidate's trusted live observation
// and redaction admission. The server derives all native paths from custody
// and startup configuration. By default the observer verifies the exact
// current writer, executable and full owner on its passive SV/1 connection,
// including while a CLI controller is attached.
type SnajpagentHistoryServices struct {
	HostStateRoot string
	Redaction     func(context.Context, agentbackend.ExecutionHandle) (SnajpagentHistoryRedaction, error)
	observeOwner  func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner) (sessionview.State, error)
}

// SnajpagentHistoryRedaction authorizes one immutable revision for the exact
// lead generation through response publication. Release ends that admission.
// An explicit empty Literals slice represents an authorized empty snapshot.
type SnajpagentHistoryRedaction struct {
	Target   agentbackend.ExecutionHandle
	Revision string
	Literals []string
	Release  func()
}

type snajpagentHistoryRuntime struct {
	services SnajpagentHistoryServices
	helpers  *history.HelperPool
	key      [32]byte
}

func newSnajpagentHistoryRuntime(services *SnajpagentHistoryServices) *snajpagentHistoryRuntime {
	if services == nil || services.Redaction == nil ||
		services.HostStateRoot == "/" || !filepath.IsAbs(services.HostStateRoot) ||
		filepath.Clean(services.HostStateRoot) != services.HostStateRoot {
		return nil
	}
	runtime := &snajpagentHistoryRuntime{services: *services, helpers: history.NewHelperPool()}
	if runtime.services.observeOwner == nil {
		runtime.services.observeOwner = ownerlaunch.ObserveState
	}
	if _, err := rand.Read(runtime.key[:]); err != nil {
		return nil
	}
	return runtime
}

func (s *Server) snajpagentHistoryHandler() (http.Handler, error) {
	if s.snajpagentHistory == nil {
		return nil, nil
	}
	return conversation.NewBackendHandler(conversation.BackendOptions{
		Resolver:       conversation.BackendResolverFunc(s.resolveSnajpagentHistory),
		AllowedOrigins: s.trustedOrigins, BasePath: "/codex", Shutdown: s.stopping, Logger: s.config.Logger,
	})
}

func (s *Server) resolveSnajpagentHistory(ctx context.Context, request conversation.ResolveRequest) (target conversation.BackendTarget, err error) {
	defer readStage(ctx, "resolve")()
	runtime := s.snajpagentHistory
	slug, member, valid := parseTeamConversationID(request.ID)
	if runtime == nil || !valid || member != "" || request.Mutation || request.Method != http.MethodGet ||
		request.Operation != "thread/page" || s.config.TransitionLock == "" {
		return target, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.operationContext, cancel)
	var releaseRuntime, releaseRedaction func()
	release := func() {
		if releaseRedaction != nil {
			releaseRedaction()
		}
		if releaseRuntime != nil {
			releaseRuntime()
		}
		stop()
		cancel()
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	// An unrelated or unready slug must not take a destination lock. The shared
	// runtime lock excludes creation and lifecycle changes. OpenLead rereads the
	// binding under that lock before use.
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	binding, err := store.LoadRetained(slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" || len(binding.Conversations) != 1 {
		return target, sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return target, err
	}
	lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		unlock()
		return target, err
	}
	releaseRuntime = func() {
		_ = lock.Close()
		unlock()
	}

	custody, err := s.openSnajpagentHistoryLead(ctx, transition, store, binding)
	if err != nil {
		return target, err
	}
	instance := filepath.Join(runtime.services.HostStateRoot, "instances", custody.Spec.Descriptor.InstanceID)
	if custody.Spec.InstanceDirectory != instance || custody.Spec.Descriptor.AppStorePath != s.config.PackageRoot ||
		custody.Spec.Worker.WorkingDirectory != filepath.Join(binding.Workspace, "work", slug) ||
		custody.Spec.WorkspaceUID != uint32(os.Geteuid()) {
		return target, sessionlaunch.ErrConflict
	}
	dotdir := filepath.Join(instance, "members", "lead", "dotdir")
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: binding.Workspace, Slug: slug, Incarnation: binding.SessionIncarnation},
		Backend: binding.Backend, Member: "lead", Incarnation: custody.Spec.LeadIncarnation, NativeID: custody.Owner.SessionID,
	}
	handle := agentbackend.ExecutionHandle{Conversation: ref, Generation: custody.Owner.InstanceID}
	redaction, err := runtime.services.Redaction(ctx, handle)
	releaseRedaction = redaction.Release
	if ctx.Err() != nil {
		return target, ctx.Err()
	}
	if err != nil || redaction.Target != handle || redaction.Literals == nil || redaction.Revision == "" || releaseRedaction == nil {
		return target, errors.New("snajpagent history redaction is unavailable")
	}
	source, err := runtime.helpers.Source(history.HelperAdmission{
		Conversation: ref, Executable: executable, Dotdir: dotdir, LiveOwner: handle.Generation,
		RedactionRevision: redaction.Revision, Redactions: redaction.Literals,
	})
	if err != nil {
		return target, err
	}
	state, err := runtime.services.observeOwner(ctx, dotdir, executable, custody.Owner)
	if ctx.Err() != nil {
		return target, ctx.Err()
	}
	if err != nil || state.Sequence < custody.Input.Sequence || state.End == 0 {
		return target, errors.New("snajpagent history live owner observation is unavailable")
	}
	status := "idle"
	if state.Active {
		status = "active"
	}
	// Retire old cursors on a redaction revision change even after the
	// replacement helper has served a newest page for the same lead.
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: ref.Session.Incarnation + ":" + redaction.Revision,
		ConversationID: ref.NativeID, Directory: custody.Spec.Worker.WorkingDirectory, Generation: handle.Generation}
	reader, err := history.NewReader(history.View{
		Identity: id, Conversation: ref, Status: status,
		Watermark: history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
	}, source, runtime.key)
	if err != nil {
		return target, err
	}
	return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: reader, Page: reader},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

func (s *Server) openSnajpagentHistoryLead(ctx context.Context, transition *os.File, store session.BackendBindingStore, binding session.BackendBinding) (sessionlaunch.LeadCustody, error) {
	slug := binding.Slug
	tracking, err := session.FindSnajpagentTracking(store.Workspace, slug)
	if err != nil || tracking.Archived || tracking.Lifecycle != "active" || tracking.ForkedFrom != "" ||
		tracking.Creation.State != "ready" || tracking.Backend.SessionIncarnation != binding.SessionIncarnation {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	receipt, _, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil || receipt.ReceiptID != binding.CreationReceiptID || receipt.Request.Sensitive != tracking.Sensitive {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	ids := receipt.Snajpagent
	controller := sessionlaunch.Controller{Bindings: store}
	return controller.OpenLead(ctx, sessionlaunch.CreationRef{
		Session:   agentbackend.SessionRef{Workspace: store.Workspace, Slug: slug, Incarnation: ids.SessionIncarnation},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation,
		HostInstanceID: ids.HostInstanceID, HostRequestID: ids.HostRequestID, WorkerRequestID: ids.WorkerRequestID,
		ConfigDigest: ids.ConfigDigest, InitialOperationID: receipt.Request.InitialInput.OperationID,
	}, binding, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
		if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
			return sessionlaunch.ErrHeld
		}
		if err := s.requireCurrentHostProfile(); err != nil {
			return err
		}
		if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != s.config.PackageRoot {
			return sessionlaunch.ErrHeld
		}
		if operation, err := session.PendingLifecycle(store.Workspace, slug); err != nil || operation != "" {
			return sessionlaunch.ErrHeld
		}
		return nil
	})
}

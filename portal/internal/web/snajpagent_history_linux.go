package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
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
	protected     *snajpagentProtectedHistoryServices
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

	grantChange sync.Mutex
	publication sync.RWMutex
	grant       *snajpagentHistoryGrant
	closed      bool
}

func newSnajpagentHistoryRuntime(services *SnajpagentHistoryServices) *snajpagentHistoryRuntime {
	if services == nil || (services.Redaction == nil) == (services.protected == nil) ||
		services.HostStateRoot == "/" || !filepath.IsAbs(services.HostStateRoot) ||
		filepath.Clean(services.HostStateRoot) != services.HostStateRoot {
		return nil
	}
	runtime := &snajpagentHistoryRuntime{services: *services}
	if services.protected == nil {
		runtime.helpers = history.NewHelperPool()
		if runtime.services.observeOwner == nil {
			runtime.services.observeOwner = ownerlaunch.ObserveState
		}
	} else {
		protected := *services.protected
		if protected.host == nil {
			host, err := hostcontroller.New(services.HostStateRoot, protected.hostHelper)
			if err != nil {
				return nil
			}
			protected.host = host
		}
		if protected.open == nil {
			protected.open = openSnajpagentProtectedSource
		}
		runtime.services.protected = &protected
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
	handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
		Resolver:       conversation.BackendResolverFunc(s.resolveSnajpagentHistory),
		AllowedOrigins: s.trustedOrigins, BasePath: "/codex", Shutdown: s.stopping, Logger: s.config.Logger,
	})
	if err != nil {
		return nil, err
	}
	if s.snajpagentHistory.services.protected != nil {
		return s.snajpagentHistory.protectedHandler(handler), nil
	}
	return handler, nil
}

func (s *Server) resolveSnajpagentHistory(ctx context.Context, request conversation.ResolveRequest) (target conversation.BackendTarget, err error) {
	defer readStage(ctx, "resolve")()
	runtime := s.snajpagentHistory
	slug, member, valid := parseTeamConversationID(request.ID)
	if runtime == nil || !valid || member != "" || request.Mutation || request.Method != http.MethodGet ||
		request.Operation != "thread/page" || s.config.TransitionLock == "" {
		return target, sessionlaunch.ErrHeld
	}
	if runtime.services.protected != nil {
		return s.resolveSnajpagentProtectedHistory(ctx, slug)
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
	custody, err := controller.OpenLead(ctx, sessionlaunch.CreationRef{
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
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	if !matchesSnajpagentLeadCommitment(custody, receipt) {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return custody, nil
}

const snajpagentHistoryWriteTimeout = 5 * time.Second

type snajpagentHistoryHost interface {
	Inspect(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error)
	ObserveReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
	ExchangeWorker(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerOperation, supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error)
}

type snajpagentProtectedHistoryServices struct {
	hostHelper string
	host       snajpagentHistoryHost
	open       func(context.Context, *history.HelperPool, snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error)
}

type snajpagentProtectedSourceRequest struct {
	dotdir, executable, cgroup string
	owner                      ownerlaunch.Owner
	ref                        agentbackend.ConversationRef
	policyRevision, initialID  string
	initialSequence            uint64
}

type snajpagentPinnedHistory struct {
	source  history.Source
	bound   history.Watermark
	recheck func(context.Context) error
	close   func()
}

func openSnajpagentProtectedSource(ctx context.Context, pool *history.HelperPool, request snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
	pin, err := ownerlaunch.PinJournal(ctx, request.dotdir, request.executable, request.owner, request.cgroup)
	if err != nil {
		return snajpagentPinnedHistory{}, err
	}
	snapshot, err := pin.Snapshot()
	if err != nil {
		pin.Close()
		return snajpagentPinnedHistory{}, err
	}
	source, err := pool.ProtectedSource(history.ProtectedAdmission{
		Conversation: request.ref, Pin: pin, PolicyRevision: request.policyRevision,
		InitialSequence: request.initialSequence, InitialID: request.initialID,
	})
	if err != nil {
		pin.Close()
		return snajpagentPinnedHistory{}, err
	}
	return snajpagentPinnedHistory{
		source: source, bound: history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256},
		recheck: pin.Recheck, close: pin.Close,
	}, nil
}

// This grant is private to the disposable trusted caller. It only authorizes
// one registered original lead. Neither Origin nor the opaque scope header
// grants access. The caller must attach the grant to the authenticated context.
type snajpagentHistoryAudience struct {
	receipt        SnajpagentReceiptScope
	handle         agentbackend.ExecutionHandle
	sensitive      bool
	policyRevision string
}

type snajpagentHistoryGrant struct {
	audience snajpagentHistoryAudience
	scope    string
	ctx      context.Context
	cancel   context.CancelFunc
	helpers  *history.HelperPool
}

type snajpagentHistoryGrantKey struct{}
type snajpagentHistoryWriteKey struct{}

// replaceHistoryGrant takes an already authenticated local audience. Passing
// nil revokes it. There is no browser issuer. Serialize rotations so the old
// pool is canceled and joined before allocating a successor.
func (r *snajpagentHistoryRuntime) replaceHistoryGrant(audience *snajpagentHistoryAudience) *snajpagentHistoryGrant {
	if r.services.protected == nil {
		return nil
	}
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.retireHistoryGrant(false)
	if audience == nil || r.closed || !audience.receipt.valid() || audience.policyRevision == "" {
		return nil
	}
	ref := audience.handle.Conversation
	if ref.Backend != snajpagentNewBackend || ref.Member != "lead" ||
		ref.Session.Workspace != audience.receipt.Workspace || ref.Session.Slug != audience.receipt.Slug ||
		!messageDigestPattern.MatchString(ref.Session.Incarnation) || !messageDigestPattern.MatchString(ref.Incarnation) {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	grant := &snajpagentHistoryGrant{audience: *audience, scope: planDigest(rand.Text()), ctx: ctx, cancel: cancel, helpers: history.NewHelperPool()}
	r.publication.Lock()
	r.grant = grant
	r.publication.Unlock()
	return grant
}

// grantChange is held by the caller. An admitted write keeps publication
// shared through the handler's deferred release. The old pool is stopped
// outside publication so cancellation never waits for a reader under it.
func (r *snajpagentHistoryRuntime) retireHistoryGrant(closeRuntime bool) {
	r.publication.Lock()
	old := r.grant
	r.grant = nil
	r.closed = r.closed || closeRuntime
	r.publication.Unlock()
	if old != nil {
		old.cancel()
		old.helpers.Close()
	}
}

func (r *snajpagentHistoryRuntime) close() {
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.retireHistoryGrant(true)
	if r.helpers != nil {
		r.helpers.Close()
	}
}

func (r *snajpagentHistoryRuntime) currentHistoryGrant(ctx context.Context) *snajpagentHistoryGrant {
	grant, _ := ctx.Value(snajpagentHistoryGrantKey{}).(*snajpagentHistoryGrant)
	r.publication.RLock()
	defer r.publication.RUnlock()
	if ctx.Err() != nil || grant != r.grant {
		return nil
	}
	return grant
}

func (r *snajpagentHistoryRuntime) protectedHandler(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		grant := r.currentHistoryGrant(req.Context())
		scope := req.Header.Values("X-Workspace-Conversation-Scope")
		if grant == nil || len(scope) != 1 || scope[0] != grant.scope {
			http.NotFound(w, req)
			return
		}
		transport := newSnajpagentHistoryTransport(w)
		if transport == nil || req.Method != http.MethodGet || req.ProtoMajor != 1 || req.ProtoMinor > 1 ||
			req.ContentLength != 0 || len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
			http.NotFound(w, req)
			return
		}
		handler.ServeHTTP(transport, req.WithContext(context.WithValue(req.Context(), snajpagentHistoryWriteKey{}, transport)))
	})
}

type snajpagentHistoryTerminal interface {
	FlushError() error
	SetWriteDeadline(time.Time) error
}

type snajpagentHistoryTransport struct {
	http.ResponseWriter
	terminal    snajpagentHistoryTerminal
	wrote       bool
	writeFailed bool
}

func newSnajpagentHistoryTransport(w http.ResponseWriter) *snajpagentHistoryTransport {
	// This is the only transparent wrapper on the portal's HTTP path. A
	// bare Flusher or arbitrary wrapper cannot attest the terminal write.
	end := w
	if diagnostics, ok := end.(*readDiagnosticWriter); ok {
		end = diagnostics.Unwrap()
	}
	terminal, ok := end.(snajpagentHistoryTerminal)
	if !ok {
		return nil
	}
	return &snajpagentHistoryTransport{ResponseWriter: w, terminal: terminal}
}

func (w *snajpagentHistoryTransport) boundWrite(ctx context.Context) error {
	deadline := time.Now().Add(snajpagentHistoryWriteTimeout)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	return w.terminal.SetWriteDeadline(deadline)
}

func (w *snajpagentHistoryTransport) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.wrote = w.wrote || n > 0
	w.writeFailed = w.writeFailed || err != nil || n != len(data)
	return n, err
}

// Commit the admitted page through both HTTP/1 buffers before releasing its
// authorities. FlushError observes the local connection write, which does not
// prove client receipt. net/http may try a final lower-buffer flush on abort.
func (w *snajpagentHistoryTransport) finish() {
	failed := !w.wrote || w.writeFailed
	if failed {
		_ = w.terminal.SetWriteDeadline(time.Now().Add(-time.Second))
	}
	if err := w.terminal.FlushError(); err != nil || failed {
		_ = w.terminal.SetWriteDeadline(time.Now().Add(-time.Second))
		panic(http.ErrAbortHandler)
	}
	_ = w.terminal.SetWriteDeadline(time.Time{})
}

func (s *Server) resolveSnajpagentProtectedHistory(ctx context.Context, slug string) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if grant == nil || transport == nil {
		return target, sessionlaunch.ErrHeld
	}
	audience := grant.audience
	scope := SnajpagentReceiptScope{WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace, UserStateRoot: s.config.UserStateRoot, Slug: slug}
	if audience.receipt != scope {
		return target, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var unlockTransition, unlockRuntime, unpin, unlockPublication func()
	release := func() {
		defer func() {
			for _, fn := range []func(){unlockPublication, unpin, unlockRuntime, unlockTransition} {
				if fn != nil {
					fn()
				}
			}
			stopGrant()
			stopServer()
			cancel()
		}()
		if unlockPublication != nil {
			transport.finish()
		}
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := store.LoadRetained(slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" ||
		binding.Revision != 3 || len(binding.Conversations) != 1 ||
		binding.SessionIncarnation != audience.handle.Conversation.Session.Incarnation {
		return target, sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	unlockTransition = unlock
	lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	unlockRuntime = func() { _ = lock.Close() }
	lockFile, err := lock.DuplicateForChild()
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	unlockRuntime = func() {
		_ = lockFile.Close()
		_ = lock.Close()
	}
	currentLock := filepath.Join(s.config.AuthorityDir, slug+".lock")
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: binding.CreationReceiptID}
	admit := func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope || grant.ctx.Err() != nil || ctx.Err() != nil || !sameSnajpagentHistoryLock(lockFile, currentLock) ||
			s.requireRegisteredWorkspace(ctx, transition) != nil || s.requireCurrentHostProfile() != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		selected, err := filepath.EvalSymlinks(s.config.HostProfile)
		if err != nil || selected != s.config.PackageRoot {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, slug); err != nil || pending != "" ||
			session.RequireNoPendingRemoval(scope.Workspace, slug, scope.UserStateRoot) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, slug, scope.UserStateRoot)
		if err != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		result := admission
		result.DeletionHistorySHA256 = epoch
		return result, nil
	}

	// Decode the original accepted plain-text input only while admitted. Pass
	// receipt identity and original byte digest to the ready-custody reader.
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	_ = retained.directory.Close()
	if retained.facts.Sensitive != audience.sensitive || retained.receipt.Request.InitialInput.Text == "" ||
		len(retained.receipt.Request.InitialInput.AttachmentIDs) != 0 {
		return target, sessionlaunch.ErrHeld
	}
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	custody, err := OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	instance := filepath.Join(runtime.services.HostStateRoot, "instances", custody.Spec.Descriptor.InstanceID)
	ref := audience.handle.Conversation
	if custody.Spec.InstanceDirectory != instance || custody.Spec.Descriptor.AppStorePath != s.config.PackageRoot ||
		custody.Spec.Worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", slug) ||
		custody.Spec.WorkspaceUID == 0 || custody.Spec.WorkspaceUID != uint32(os.Geteuid()) ||
		ref.Incarnation != custody.Spec.LeadIncarnation || ref.NativeID != custody.Owner.SessionID ||
		audience.handle.Generation != custody.Owner.InstanceID {
		return target, sessionlaunch.ErrHeld
	}
	services := runtime.services.protected
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	pinned, err := services.open(ctx, grant.helpers, snajpagentProtectedSourceRequest{
		dotdir: filepath.Join(instance, "members", "lead", "dotdir"), executable: filepath.Join(s.config.PackageRoot, "bin", "snajpagent"),
		cgroup: group, owner: custody.Owner, ref: ref, policyRevision: audience.policyRevision,
		initialID: retained.facts.Creation.InitialOperationID, initialSequence: custody.Input.Sequence,
	})
	unpin = pinned.close
	if err != nil || pinned.source == nil || pinned.close == nil || pinned.recheck == nil {
		return target, sessionlaunch.ErrHeld
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: audience.handle.Generation}
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: "idle", Watermark: pinned.bound}, pinned.source, runtime.key)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}

	page := &snajpagentProtectedHistoryPage{Reader: reader, ctx: ctx, publish: func() error {
		runtime.publication.RLock()
		publish := false
		defer func() {
			if !publish {
				runtime.publication.RUnlock()
			}
		}()
		if runtime.grant != grant || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		current, err := OpenSnajpagentReadyLead(ctx, scope, binding, admit)
		if err != nil || !reflect.DeepEqual(current, custody) {
			return sessionlaunch.ErrHeld
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
		if err != nil || currentGroup != group || pinned.recheck(ctx) != nil || ctx.Err() != nil || transport.boundWrite(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		unlockPublication = runtime.publication.RUnlock
		publish = true
		return nil
	}}
	return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: reader, Page: page},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

func sameSnajpagentHistoryLock(file *os.File, path string) bool {
	var held, named unix.Stat_t
	return unix.Fstat(int(file.Fd()), &held) == nil && held.Mode&unix.S_IFMT == unix.S_IFREG &&
		held.Mode&0o777 == 0o600 && held.Uid == uint32(os.Geteuid()) &&
		unix.Lstat(path, &named) == nil && held.Dev == named.Dev && held.Ino == named.Ino
}

func verifySnajpagentHistoryOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody) (string, error) {
	fresh, err := host.Inspect(ctx, lead.Host)
	if err != nil || fresh.Outcome != hostcontroller.Running || fresh.RequestRef != lead.Host || fresh.InvocationRef != lead.Running.InvocationRef ||
		fresh.MainPID <= 0 || fresh.MainPID != lead.Running.MainPID {
		return "", sessionlaunch.ErrHeld
	}
	spec := lead.Spec
	ready, err := host.ObserveReady(ctx, spec.Descriptor, fresh, filepath.Join(spec.InstanceDirectory, "control.sock"), spec.WorkspaceUID)
	if err != nil || ready != lead.Supervisor {
		return "", sessionlaunch.ErrHeld
	}
	reply, err := host.ExchangeWorker(ctx, fresh, ready, spec.WorkspaceUID, supervisor.WorkerWireInspect, lead.Worker)
	expected := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
		Operation: supervisor.WorkerWireInspect, Host: ready.WorkerHost(), Worker: lead.Worker}
	if err != nil || reply.Request != expected || reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil ||
		reply.Receipt.State != supervisor.WorkerReady || reply.Receipt.RequestID != lead.Worker.RequestID ||
		reply.Receipt.Owner != lead.Owner || reply.Receipt.PreviousOwner != (ownerlaunch.Owner{}) {
		return "", sessionlaunch.ErrHeld
	}
	return fresh.ControlGroup, nil
}

type snajpagentProtectedHistoryPage struct {
	*history.Reader
	ctx     context.Context
	publish func() error
}

func (p *snajpagentProtectedHistoryPage) ReadPage(ctx context.Context, id backend.Identity, cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
	if cursor != "" {
		return backend.TranscriptPage{}, &backend.CursorError{Code: "transcript_reset_required"}
	}
	if err := ctx.Err(); err != nil {
		return backend.TranscriptPage{}, err
	}
	page, err := p.Reader.ReadPage(p.ctx, id, "")
	if err != nil {
		return backend.TranscriptPage{}, err
	}
	if page.HasOlder || page.OlderCursor != nil || len(page.Entries) != 2 {
		return backend.TranscriptPage{}, history.ErrInvalidPage
	}
	if err := p.publish(); err != nil {
		return backend.TranscriptPage{}, err
	}
	return page, nil
}

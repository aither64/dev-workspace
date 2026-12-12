package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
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
	grants      map[SnajpagentReceiptScope]*snajpagentHistoryGrant
	nextGrant   uint64
	closed      bool
}

func snajpagentHistoryServices(config Config) *SnajpagentHistoryServices {
	installed := config.SnajpagentNew
	if installed == nil {
		return config.SnajpagentHistory
	}
	if installed.CheckHistoryPair == nil || config.SnajpagentHistory != nil {
		return nil
	}
	return &SnajpagentHistoryServices{
		HostStateRoot: installed.HostStateRoot,
		protected: &snajpagentProtectedHistoryServices{
			hostHelper: installed.HostHelper, checkPair: installed.CheckHistoryPair, requireCommittedLead: true,
		},
	}
}

func newSnajpagentHistoryRuntime(services *SnajpagentHistoryServices) *snajpagentHistoryRuntime {
	if services == nil || (services.Redaction == nil) == (services.protected == nil) ||
		services.HostStateRoot == "/" || !filepath.IsAbs(services.HostStateRoot) ||
		filepath.Clean(services.HostStateRoot) != services.HostStateRoot {
		return nil
	}
	runtime := &snajpagentHistoryRuntime{
		services: *services, grants: make(map[SnajpagentReceiptScope]*snajpagentHistoryGrant),
	}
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
	// An installed issuer needs an independent recheck of the qualified
	// app and native executable. Private test callers can supply a grant
	// directly without enabling a browser issuer.
	checkPair            func(context.Context) error
	requireCommittedLead bool
	open                 func(context.Context, *history.HelperPool, snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error)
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

const maxSnajpagentHistoryGrants = 8 // One protected lead per warm helper slot.

type snajpagentHistoryAudience struct {
	receipt        SnajpagentReceiptScope
	handle         agentbackend.ExecutionHandle
	sensitive      bool
	receiptSHA256  string
	deletionEpoch  string
	policyRevision string
}

type snajpagentHistoryGrant struct {
	audience       snajpagentHistoryAudience
	scope          string
	policyRevision string
	order          uint64
	ctx            context.Context
	cancel         context.CancelFunc
	helpers        *history.HelperPool
}

type snajpagentHistoryGrantKey struct{}
type snajpagentHistoryWriteKey struct{}

// The caller supplies an admitted audience. Keep the same scope across tabs
// and wait for an evicted pool to stop before handing out a new slot.
func (r *snajpagentHistoryRuntime) replaceHistoryGrant(audience *snajpagentHistoryAudience) *snajpagentHistoryGrant {
	if r.services.protected == nil {
		return nil
	}
	if audience == nil {
		r.clearHistoryGrants(0, false)
		return nil
	}
	ref := audience.handle.Conversation
	if !audience.receipt.valid() || audience.policyRevision == "" ||
		ref.Backend != snajpagentNewBackend || ref.Member != "lead" ||
		ref.Session.Workspace != audience.receipt.Workspace || ref.Session.Slug != audience.receipt.Slug ||
		!messageDigestPattern.MatchString(ref.Session.Incarnation) || !messageDigestPattern.MatchString(ref.Incarnation) {
		return nil
	}

	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	if r.closed {
		r.publication.Unlock()
		return nil
	}
	old := r.grants[audience.receipt]
	if old != nil && old.audience == *audience {
		r.publication.Unlock()
		return old
	}
	if old == nil && len(r.grants) >= maxSnajpagentHistoryGrants {
		for _, grant := range r.grants {
			if old == nil || grant.order < old.order {
				old = grant
			}
		}
	}
	if old != nil {
		delete(r.grants, old.audience.receipt)
	}
	r.publication.Unlock()
	closeSnajpagentHistoryGrant(old)

	ctx, cancel := context.WithCancel(context.Background())
	r.publication.Lock()
	r.nextGrant++
	grant := &snajpagentHistoryGrant{
		audience: *audience, scope: planDigest(rand.Text()), policyRevision: planDigest(rand.Text()),
		order: r.nextGrant, ctx: ctx, cancel: cancel, helpers: history.NewHelperPool(),
	}
	r.grants[audience.receipt] = grant
	r.publication.Unlock()
	return grant
}

func closeSnajpagentHistoryGrant(grant *snajpagentHistoryGrant) {
	if grant != nil {
		grant.cancel()
		grant.helpers.Close()
	}
}

// An old request can withdraw only the entry it observed. Remove entries
// under publication, then cancel and join outside that lock.
func (r *snajpagentHistoryRuntime) retireHistoryGrant(observed *snajpagentHistoryGrant) {
	if observed == nil {
		return
	}
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	if r.grants[observed.audience.receipt] != observed {
		r.publication.Unlock()
		return
	}
	delete(r.grants, observed.audience.receipt)
	r.publication.Unlock()
	closeSnajpagentHistoryGrant(observed)
}

// A failed shared authority recheck withdraws grants through its observed revision.
// A newer grant has its own admission and is outside that observation.
func (r *snajpagentHistoryRuntime) clearHistoryGrants(through uint64, closing bool) {
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	var retired []*snajpagentHistoryGrant
	for scope, grant := range r.grants {
		if through == 0 || grant.order <= through {
			retired = append(retired, grant)
			delete(r.grants, scope)
		}
	}
	r.closed = r.closed || closing
	r.publication.Unlock()
	for _, grant := range retired {
		closeSnajpagentHistoryGrant(grant)
	}
}

func (r *snajpagentHistoryRuntime) close() {
	r.clearHistoryGrants(0, true)
	if r.helpers != nil {
		r.helpers.Close()
	}
}

func (r *snajpagentHistoryRuntime) currentHistoryGrant(ctx context.Context) *snajpagentHistoryGrant {
	grant, _ := ctx.Value(snajpagentHistoryGrantKey{}).(*snajpagentHistoryGrant)
	r.publication.RLock()
	defer r.publication.RUnlock()
	if ctx.Err() != nil || grant == nil || grant != r.grants[grant.audience.receipt] {
		return nil
	}
	return grant
}

const snajpagentConversationScopeHeader = "X-Workspace-Conversation-Scope"

func (s *Server) snajpagentHistoryIssuer() *snajpagentHistoryRuntime {
	runtime := s.snajpagentHistory
	if runtime == nil || runtime.services.protected == nil || runtime.services.protected.checkPair == nil {
		return nil
	}
	return runtime
}

func (s *Server) snajpagentCanonicalHost(req *http.Request) bool {
	canonical, err := url.Parse(s.config.BaseURL)
	return err == nil && canonical.Scheme == "https" && req.Host == canonical.Host
}

func (s *Server) snajpagentHistoryIngress(req *http.Request) bool {
	if !s.snajpagentCanonicalHost(req) || req.Method != http.MethodGet || req.ContentLength != 0 ||
		len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
		return false
	}
	origins := req.Header.Values("Origin")
	return len(origins) == 0 || (len(origins) == 1 && s.validMutation(req))
}

func (s *Server) dispatchSnajpagentHistory(w http.ResponseWriter, req *http.Request, handler http.Handler, slug, member, operation string) bool {
	values := req.Header.Values(snajpagentConversationScopeHeader)
	managed := false
	for _, value := range values {
		if messageDigestPattern.MatchString(value) {
			managed = true
			break
		}
	}
	if !managed {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if handler == nil || s.snajpagentHistory.services.protected == nil ||
		len(values) != 1 || member != "" || operation != "thread/page" ||
		req.Method != http.MethodGet || req.URL.RawQuery != "" || req.URL.ForceQuery ||
		req.URL.EscapedPath() != "/codex/conversations/"+slug+"/thread/page" {
		http.NotFound(w, req)
		return true
	}

	if runtime := s.snajpagentHistoryIssuer(); runtime != nil {
		if !s.snajpagentHistoryIngress(req) {
			http.NotFound(w, req)
			return true
		}
		scope := s.snajpagentHistoryScope(slug)
		runtime.publication.RLock()
		grant := runtime.grants[scope]
		runtime.publication.RUnlock()
		if grant == nil || grant.scope != values[0] {
			s.writeJSON(w, http.StatusNotFound, map[string]string{
				"code": "conversation_scope_retired", "error": "Conversation backend is unavailable.",
			})
			return true
		}
		req = req.WithContext(context.WithValue(req.Context(), snajpagentHistoryGrantKey{}, grant))
	}
	handler.ServeHTTP(w, req)
	return true
}

func (r *snajpagentHistoryRuntime) observedHistoryGrant(scope SnajpagentReceiptScope) (*snajpagentHistoryGrant, uint64) {
	r.publication.RLock()
	defer r.publication.RUnlock()
	return r.grants[scope], r.nextGrant
}

func (s *Server) snajpagentHistoryLanding(w http.ResponseWriter, req *http.Request, slug string) bool {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil {
		return false
	}
	_, trackingErr := session.FindSnajpagentTracking(s.config.Workspace, slug)
	if trackingErr != nil && !errors.Is(trackingErr, session.ErrIncompleteSnajpagentTracking) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	transport := snajpagentHistoryRequestTransport(w, req)
	if !s.snajpagentHistoryIngress(req) || req.URL.EscapedPath() != "/"+slug+"/" ||
		req.URL.RawQuery != "" || req.URL.ForceQuery || transport == nil {
		http.NotFound(w, req)
		return true
	}
	scope := s.snajpagentHistoryScope(slug)
	old, observed := runtime.observedHistoryGrant(scope)
	ctx := req.Context()
	hold := func() { s.writeError(w, req, http.StatusConflict, "Conversation backend is unavailable.") }
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryAuthority) && observed != 0 {
			runtime.clearHistoryGrants(observed, false)
		} else if ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy) {
			runtime.retireHistoryGrant(old)
		}
		hold()
		return true
	}
	defer lead.release()
	grant := runtime.replaceHistoryGrant(&lead.audience)
	if grant == nil {
		hold()
		return true
	}
	runtime.publication.RLock()
	current, err := OpenSnajpagentReadyLead(ctx, scope, lead.binding, lead.admit)
	if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, lead.custody) {
		through := runtime.nextGrant
		runtime.publication.RUnlock()
		if lead.authorityLost {
			runtime.clearHistoryGrants(through, false)
		} else if ctx.Err() == nil {
			runtime.retireHistoryGrant(grant)
		}
		hold()
		return true
	}
	defer runtime.publication.RUnlock()
	if transport.boundWrite(ctx) != nil {
		hold()
		return true
	}
	s.render(transport, "session", pageData{
		ProtectedLead: true, SessionBackend: string(snajpagentNewBackend), ConversationScope: grant.scope,
		Session: &session.Summary{Manifest: session.Manifest{Slug: slug, Sensitive: lead.audience.sensitive}},
	})
	transport.finish()
	return true
}

// Dashboard reads share discovery with the ordinary list and only keep
// request-local custody. They never install a grant or start a helper.
func (s *Server) withSnajpagentWorkLinks(w http.ResponseWriter, req *http.Request, publish func(http.ResponseWriter, []string)) {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil || !s.snajpagentHistoryIngress(req) {
		publish(w, nil)
		return
	}
	transport := snajpagentHistoryRequestTransport(w, req)
	if transport == nil {
		publish(w, nil)
		return
	}
	slugs := session.DiscoverSnajpagentWork(s.config.Workspace)
	if len(slugs) == 0 || s.config.TransitionLock == "" {
		publish(w, nil)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 200*time.Millisecond)
	defer cancel()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		publish(w, nil)
		return
	}
	var admitted []*snajpagentHistoryLead
	release := func() {
		for _, lead := range admitted {
			lead.release()
		}
		admitted = nil
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}
	defer release()
	withhold := func() {
		release()
		publish(w, nil)
	}

	// Reserve separate time for exact per-lead rechecks and the final
	// common admission. Lock contention never waits or modifies grants.
	deadline, _ := ctx.Deadline()
	candidates, stopCandidates := context.WithDeadline(ctx, deadline.Add(-100*time.Millisecond))
	defer stopCandidates()
	if s.checkSnajpagentHistoryAuthority(candidates, transition, true) != nil {
		withhold()
		return
	}
	for _, slug := range slugs {
		if candidates.Err() != nil {
			break
		}
		scope := s.snajpagentHistoryScope(slug)
		lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, slug)
		if err != nil {
			continue
		}
		lead, err := s.openProtectedHistoryLeadLocked(candidates, scope, lock, nil)
		if err == nil {
			admitted = append(admitted, lead)
		}
	}
	stopCandidates()
	rechecks, stopRechecks := context.WithDeadline(ctx, deadline.Add(-40*time.Millisecond))
	defer stopRechecks()
	var links []string
	for _, lead := range admitted {
		if rechecks.Err() != nil {
			break
		}
		scope := lead.audience.receipt
		current, err := OpenSnajpagentReadyLead(rechecks, scope, lead.binding, lead.admit)
		if err == nil && reflect.DeepEqual(current, lead.custody) {
			links = append(links, scope.Slug)
		}
	}
	if len(links) == 0 || s.checkSnajpagentHistoryAuthority(ctx, transition, true) != nil ||
		transport.boundWrite(req.Context()) != nil {
		withhold()
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	publish(transport, links)
	transport.finish()
}

func (r *snajpagentHistoryRuntime) protectedHandler(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		grant := r.currentHistoryGrant(req.Context())
		scope := req.Header.Values(snajpagentConversationScopeHeader)
		if grant == nil || len(scope) != 1 || scope[0] != grant.scope {
			http.NotFound(w, req)
			return
		}
		transport := snajpagentHistoryRequestTransport(w, req)
		if transport == nil {
			http.NotFound(w, req)
			return
		}
		handler.ServeHTTP(transport, req.WithContext(context.WithValue(req.Context(), snajpagentHistoryWriteKey{}, transport)))
	})
}

func snajpagentHistoryRequestTransport(w http.ResponseWriter, req *http.Request) *snajpagentHistoryTransport {
	if req.Method != http.MethodGet || req.ProtoMajor != 1 || req.ProtoMinor > 1 ||
		req.ContentLength != 0 || len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
		return nil
	}
	return newSnajpagentHistoryTransport(w)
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

var (
	errSnajpagentHistoryAuthority = errors.New("protected history authority changed")
	errSnajpagentHistoryBusy      = errors.New("protected history locks are busy")
)

type snajpagentHistoryLead struct {
	audience      snajpagentHistoryAudience
	binding       session.BackendBinding
	custody       sessionlaunch.LeadCustody
	admit         SnajpagentReceiptAdmit
	release       func()
	authorityLost bool
}

func (s *Server) snajpagentHistoryScope(slug string) SnajpagentReceiptScope {
	return SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: slug,
	}
}

func (s *Server) checkSnajpagentHistoryAuthority(ctx context.Context, transition *os.File, work bool) error {
	services := s.snajpagentHistory.services.protected
	held := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if services.checkPair != nil {
			return errSnajpagentHistoryAuthority
		}
		return sessionlaunch.ErrHeld
	}
	if s.requireRegisteredWorkspace(ctx, transition) != nil || s.requireCurrentHostProfileIdentity() != nil {
		return held()
	}
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil || selected != s.config.PackageRoot {
		return held()
	}
	if services.checkPair != nil {
		var err error
		if work {
			err = maintenance.RequireWorkReadAdmission(ctx, s.config.UserStateRoot, s.config.HostProfile)
		} else {
			err = s.requireMaintenanceAdmission()
		}
		if err != nil || ctx.Err() != nil || services.checkPair(ctx) != nil {
			return held()
		}
	}
	return ctx.Err()
}

// Open the same historical receipt and ready lead for landing and for the
// protected page. No probe, native helper or grant creation occurs here.
func (s *Server) openProtectedHistoryLead(ctx context.Context, scope SnajpagentReceiptScope) (*snajpagentHistoryLead, error) {
	if !scope.valid() || s.config.TransitionLock == "" {
		return nil, sessionlaunch.ErrHeld
	}
	admissionCtx, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopWaiting()
	transition, unlock, err := s.acquireTransitionContext(admissionCtx, unix.LOCK_SH)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errSnajpagentHistoryBusy
		}
		return nil, sessionlaunch.ErrHeld
	}
	keepTransition := false
	defer func() {
		if !keepTransition {
			unlock()
		}
	}()
	check := func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	lockRead := session.LockRuntimeSharedContext
	if s.snajpagentHistoryIssuer() != nil {
		lockRead = session.LockExistingRuntimeSharedContext
	}
	lock, err := lockRead(admissionCtx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errSnajpagentHistoryBusy
		}
		return nil, sessionlaunch.ErrHeld
	}
	stopWaiting()
	lead, err := s.openProtectedHistoryLeadLocked(ctx, scope, lock, check)
	if err != nil {
		return nil, err
	}
	closeRuntime := lead.release
	lead.release = func() {
		closeRuntime()
		unlock()
	}
	keepTransition = true
	return lead, nil
}

// The caller owns transition SH. A nil check is used only when Work owns
// common admission for the whole batch. This function takes the runtime lock.
func (s *Server) openProtectedHistoryLeadLocked(ctx context.Context, scope SnajpagentReceiptScope, lock *session.RuntimeLock, check func(context.Context) error) (result *snajpagentHistoryLead, err error) {
	var lockFile *os.File
	closeRuntime := func() {
		if lockFile != nil {
			_ = lockFile.Close()
		}
		_ = lock.Close()
	}
	defer func() {
		if result == nil {
			closeRuntime()
		}
	}()
	if !scope.valid() || ctx.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	lockFile, err = lock.DuplicateForChild()
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	currentLock := filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")
	if !sameSnajpagentHistoryLock(lockFile, currentLock) {
		return nil, sessionlaunch.ErrHeld
	}
	store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := store.LoadRetained(scope.Slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" ||
		binding.Revision != 3 || len(binding.Conversations) != 1 {
		return nil, sessionlaunch.ErrHeld
	}
	lead := &snajpagentHistoryLead{binding: binding, release: closeRuntime}
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: binding.CreationReceiptID}
	lead.admit = func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope || ctx.Err() != nil || !sameSnajpagentHistoryLock(lockFile, currentLock) {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if check != nil {
			if err := check(ctx); err != nil {
				lead.authorityLost = errors.Is(err, errSnajpagentHistoryAuthority)
				return SnajpagentReceiptAdmission{}, err
			}
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || (admission.DeletionHistorySHA256 != "" && admission.DeletionHistorySHA256 != epoch) {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		current := admission
		current.DeletionHistorySHA256 = epoch
		return current, nil
	}

	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, lead.admit)
	if err != nil {
		if lead.authorityLost {
			return nil, errSnajpagentHistoryAuthority
		}
		return nil, sessionlaunch.ErrHeld
	}
	_ = retained.directory.Close()
	if retained.receipt.Request.InitialInput.Text == "" || len(retained.receipt.Request.InitialInput.AttachmentIDs) != 0 {
		return nil, sessionlaunch.ErrHeld
	}
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	admission.DeletionHistorySHA256 = retained.facts.DeletionHistorySHA256
	custody, err := OpenSnajpagentReadyLead(ctx, scope, binding, lead.admit)
	if err != nil {
		if lead.authorityLost {
			return nil, errSnajpagentHistoryAuthority
		}
		return nil, sessionlaunch.ErrHeld
	}
	if s.snajpagentHistory.services.protected.requireCommittedLead && custody.Spec.Worker.ManagedNewV1 == "" {
		return nil, sessionlaunch.ErrHeld
	}
	instance := filepath.Join(s.snajpagentHistory.services.HostStateRoot, "instances", custody.Spec.Descriptor.InstanceID)
	if custody.Spec.InstanceDirectory != instance || custody.Spec.Descriptor.AppStorePath != s.config.PackageRoot ||
		custody.Spec.Worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) ||
		custody.Spec.WorkspaceUID == 0 || custody.Spec.WorkspaceUID != uint32(os.Geteuid()) {
		return nil, sessionlaunch.ErrHeld
	}
	lead.custody = custody
	lead.audience = snajpagentHistoryAudience{
		receipt: scope, sensitive: retained.facts.Sensitive, receiptSHA256: retained.facts.ReceiptSHA256,
		deletionEpoch: retained.facts.DeletionHistorySHA256, policyRevision: "protected-initial-v2",
		handle: agentbackend.ExecutionHandle{
			Conversation: agentbackend.ConversationRef{
				Session: retained.facts.Creation.Session, Backend: binding.Backend, Member: "lead",
				Incarnation: custody.Spec.LeadIncarnation, NativeID: custody.Owner.SessionID,
			},
			Generation: custody.Owner.InstanceID,
		},
	}
	return lead, nil
}

func (s *Server) resolveSnajpagentProtectedHistory(ctx context.Context, slug string) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	scope := s.snajpagentHistoryScope(slug)
	if grant == nil || transport == nil || grant.audience.receipt != scope {
		return target, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var lead *snajpagentHistoryLead
	var unpin, unlockPublication func()
	var retire bool
	var withdrawThrough uint64
	mounted := runtime.services.protected.checkPair != nil
	runtime.publication.RLock()
	observedOrder := runtime.nextGrant
	runtime.publication.RUnlock()
	release := func() {
		defer func() {
			if unlockPublication != nil {
				unlockPublication()
			}
			if unpin != nil {
				unpin()
			}
			if lead != nil {
				lead.release()
			}
			stopGrant()
			stopServer()
			cancel()
			if mounted && withdrawThrough != 0 {
				runtime.clearHistoryGrants(withdrawThrough, false)
			} else if mounted && retire {
				runtime.retireHistoryGrant(grant)
			}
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

	lead, err = s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		retire = ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy)
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			withdrawThrough = observedOrder
		}
		return target, sessionlaunch.ErrHeld
	}
	audience := grant.audience
	if audience.handle != lead.audience.handle || audience.sensitive != lead.audience.sensitive ||
		(mounted && audience != lead.audience) {
		retire = true
		return target, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	ref := audience.handle.Conversation
	instance := custody.Spec.InstanceDirectory
	services := runtime.services.protected
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	pinned, err := services.open(ctx, grant.helpers, snajpagentProtectedSourceRequest{
		dotdir: filepath.Join(instance, "members", "lead", "dotdir"), executable: filepath.Join(s.config.PackageRoot, "bin", "snajpagent"),
		cgroup: group, owner: custody.Owner, ref: ref, policyRevision: grant.policyRevision,
		initialID: custody.Input.RequestID, initialSequence: custody.Input.Sequence,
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
		if runtime.grants[scope] != grant || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		current, err := OpenSnajpagentReadyLead(ctx, scope, lead.binding, lead.admit)
		if err != nil || !reflect.DeepEqual(current, custody) {
			retire = ctx.Err() == nil
			if lead.authorityLost {
				withdrawThrough = runtime.nextGrant
			}
			return sessionlaunch.ErrHeld
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
		if err != nil || currentGroup != group || pinned.recheck(ctx) != nil || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		// The installed declaration can change while waiting for the owner or
		// journal, even though we still hold the transition and runtime locks.
		if mounted && services.checkPair(ctx) != nil {
			if ctx.Err() == nil {
				withdrawThrough = runtime.nextGrant
			}
			return sessionlaunch.ErrHeld
		}
		if transport.boundWrite(ctx) != nil || ctx.Err() != nil {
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

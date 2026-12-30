//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const (
	snajpagentProviderResponseLimit = 512 << 10
	snajpagentProviderBudget        = 30 * time.Second
)

type snajpagentProviderRequestKey struct{}

// snajpagentProviderRequest is immutable request authority except for the
// shared handler's lock and release bookkeeping. It never outlives the HTTP
// request and never replaces or cancels the underlying history grant.
type snajpagentProviderRequest struct {
	server           *Server
	runtime          *snajpagentHistoryRuntime
	grant            *snajpagentHistoryGrant
	custody          sessionlaunch.LeadCustody
	launch           *primaryselection.SelectionLaunch
	providerIdentity snajpagentCreationIdentity
	identity         backend.Identity
	method           string
	operation        string
	ctx              context.Context

	mu         sync.Mutex
	locked     bool
	released   bool
	discard    bool
	background bool
}

func (s *Server) serveSnajpagentProvider(w http.ResponseWriter, req *http.Request, slug, operation string) {
	runtime := s.snajpagentHistory
	w.Header().Set("Cache-Control", "no-store")
	transport := newSnajpagentHistoryTransport(w)
	if runtime == nil || runtime.provider == nil || transport == nil || !snajpagentPrivateHTTP1(req) ||
		req.URL.EscapedPath() != "/codex/conversations/"+slug+"/"+operation || req.URL.ForceQuery ||
		!snajpagentProviderMethod(req.Method, operation) || !s.snajpagentCanonicalHost(req) {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return
	}
	if req.Method == http.MethodGet {
		if req.ContentLength != 0 || len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return
		}
	} else {
		origins := req.Header.Values("Origin")
		if len(origins) != 1 || origins[0] != s.config.BaseURL || req.ContentLength <= 0 || req.Body == nil ||
			len(req.TransferEncoding) != 0 {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return
		}
	}

	ctx, cancel := context.WithTimeout(req.Context(), snajpagentProviderBudget)
	defer cancel()
	stopServer := context.AfterFunc(s.operationContext, cancel)
	defer stopServer()
	access, err := s.freezeSnajpagentProvider(ctx, req.Method, operation, slug)
	if err != nil {
		s.withholdSnajpagentProvider(ctx, transport)
		return
	}
	stopGrant := context.AfterFunc(access.grant.ctx, cancel)
	defer stopGrant()
	if req.Method == http.MethodPost {
		if _, status := stageSnajpagentHTTPBody(ctx, req, transport); status != 0 {
			if ctx.Err() != nil {
				transport.abort()
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
	}
	if access.check(ctx) != nil {
		s.withholdSnajpagentProvider(ctx, transport)
		return
	}
	var staged snajpagentProviderResponse
	request := req.WithContext(context.WithValue(ctx, snajpagentProviderRequestKey{}, access))
	runtime.provider.ServeHTTP(&staged, request)
	access.mu.Lock()
	released, discard := access.released, access.discard
	access.mu.Unlock()
	if !released || discard || !staged.complete() || !s.publishSnajpagentProvider(ctx, transport, access, &staged) {
		s.withholdSnajpagentProvider(ctx, transport)
	}
}

func snajpagentProviderMethod(method, operation string) bool {
	switch operation {
	case "worker-provider":
		return method == http.MethodGet || method == http.MethodPost
	case "worker-provider/models", "worker-provider/operation":
		return method == http.MethodGet
	default:
		return false
	}
}

func (s *Server) checkSnajpagentProviderOperator(ctx context.Context, write bool) error {
	installed := s.config.SnajpagentNew
	if installed == nil || !installed.ManagedSessionV1 || installed.CheckOperator == nil ||
		(installed.GatewayTurns != GatewayTurnsWrite && (write || installed.GatewayTurns != GatewayTurnsRead)) {
		return sessionlaunch.ErrHeld
	}
	return installed.CheckOperator(ctx)
}

func (s *Server) freezeSnajpagentProvider(ctx context.Context, method, operation, slug string) (*snajpagentProviderRequest, error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	scope := s.snajpagentHistoryScope(slug)
	if grant == nil || grant.audience.receipt != scope ||
		s.checkSnajpagentProviderOperator(ctx, method == http.MethodPost) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer lead.release()
	return s.bindProviderRequest(ctx, lead, grant, method, operation, false)
}

func (s *Server) bindProviderRequest(ctx context.Context, lead *snajpagentHistoryLead, grant *snajpagentHistoryGrant, method, operation string, background bool) (*snajpagentProviderRequest, error) {
	if lead.audience != grant.audience || !snajpagentCanSelectPrimary(lead.custody.Spec.Worker) ||
		(operation != "worker-provider/operation" && (s.config.SnajpagentNew.checkRunningProvider(ctx, lead.receipt.Snajpagent) != nil ||
			s.bindSnajpagentSelectionLaunch(ctx, lead, nil) != nil)) {
		return nil, sessionlaunch.ErrHeld
	}
	ref := grant.audience.handle.Conversation
	access := &snajpagentProviderRequest{
		server: s, runtime: s.snajpagentHistory, grant: grant, background: background, custody: lead.custody,
		launch: lead.selectionLaunch, providerIdentity: lead.receipt.Snajpagent, method: method, operation: operation, ctx: ctx,
		identity: backend.Identity{
			BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
			Directory: lead.custody.Spec.Worker.WorkingDirectory, Generation: grant.audience.handle.Generation,
		},
	}
	if access.check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return access, nil
}

func (a *snajpagentProviderRequest) current(ctx context.Context) bool {
	if ctx.Err() != nil || a.ctx.Err() != nil || a.grant.ctx.Err() != nil {
		return false
	}
	a.runtime.publication.RLock()
	defer a.runtime.publication.RUnlock()
	if a.background {
		return !a.runtime.closed
	}
	return a.runtime.grants[a.grant.audience.receipt] == a.grant
}

// Only a previously admitted Save can create a retry record. The original
// Unix connection belongs to that Save, not to the worker that finishes it.
func (s *Server) checkRetainedSettings(ctx context.Context) error {
	installed := s.config.SnajpagentNew
	if installed == nil || !installed.ManagedSessionV1 || installed.CheckOperator == nil ||
		installed.GatewayTurns != GatewayTurnsWrite || installed.CheckAuthority == nil {
		return sessionlaunch.ErrHeld
	}
	return installed.CheckAuthority(ctx)
}

func (a *snajpagentProviderRequest) checkAuthority(ctx context.Context) error {
	if a.background {
		if a.method != http.MethodPost || a.operation != "worker-provider" {
			return sessionlaunch.ErrHeld
		}
		return a.server.checkRetainedSettings(ctx)
	}
	return a.server.checkSnajpagentProviderOperator(ctx, a.method == http.MethodPost)
}

func (a *snajpagentProviderRequest) check(ctx context.Context) error {
	if !a.current(ctx) {
		return sessionlaunch.ErrHeld
	}
	services := a.runtime.services.protected
	if (a.operation != "worker-provider/operation" && a.server.config.SnajpagentNew.checkRunningProvider(ctx, a.providerIdentity) != nil) ||
		a.checkAuthority(ctx) != nil ||
		services.checkPair == nil || services.checkPair(ctx) != nil || !a.current(ctx) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (a *snajpagentProviderRequest) Verify(ctx context.Context, identity backend.Identity) error {
	if identity != a.identity {
		return sessionlaunch.ErrHeld
	}
	return a.check(ctx)
}

func (a *snajpagentProviderRequest) Lock(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.locked || a.released || a.method != http.MethodPost || a.check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	a.locked = true
	return nil
}

func (a *snajpagentProviderRequest) Unlock() {
	a.mu.Lock()
	a.locked = false
	a.mu.Unlock()
}

func (a *snajpagentProviderRequest) release() {
	a.mu.Lock()
	if a.locked {
		a.discard = true
	}
	a.released = true
	a.mu.Unlock()
}

func (s *Server) resolveSnajpagentProvider(ctx context.Context, request conversation.ResolveRequest) (conversation.BackendTarget, error) {
	access, _ := ctx.Value(snajpagentProviderRequestKey{}).(*snajpagentProviderRequest)
	if access == nil || access.server != s || request.ID != access.grant.audience.receipt.Slug ||
		request.Method != access.method || request.Operation != access.operation ||
		request.Mutation != (request.Method == http.MethodPost) || access.check(ctx) != nil {
		return conversation.BackendTarget{}, sessionlaunch.ErrHeld
	}
	client := s.primaryClient(access)
	bounded := snajpagentProviderClient{access: access, client: client}
	return conversation.BackendTarget{
		Identity:     access.identity,
		Operations:   backend.Operations{Verify: access, WorkerProvider: bounded},
		Capabilities: conversation.Capabilities{WorkerProvider: true},
		MutationLock: access, Release: access.release,
	}, nil
}

func (s *Server) primaryClient(access *snajpagentProviderRequest) primaryselection.Client {
	return primaryselection.Client{
		Store: primaryselection.Store{Root: s.config.UserStateRoot,
			Managed: &primaryselection.ManagedStorage{WorkspaceName: s.config.WorkspaceName}},
		Admit: access.admit,
	}
}

func (a *snajpagentProviderRequest) admit(ctx context.Context, identity backend.Identity, access primaryselection.Access) (
	primaryselection.Admission, error,
) {
	return a.admitLocked(ctx, identity, access, false)
}

func (a *snajpagentProviderRequest) admitLocked(ctx context.Context, identity backend.Identity,
	access primaryselection.Access, dispatch bool,
) (result primaryselection.Admission, resultErr error) {
	if identity != a.identity || a.check(ctx) != nil ||
		access == primaryselection.Change && a.runtime.services.protected.gatewayTurns != GatewayTurnsWrite {
		return result, sessionlaunch.ErrHeld
	}
	transition, unlockTransition, err := a.server.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return result, err
	}
	keepTransition := false
	defer func() {
		if !keepTransition {
			unlockTransition()
		}
	}()
	var checkClaim func() error
	var releaseClaim func()
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(transition, a.server.config.TransitionLock) ||
			a.server.checkSnajpagentHistoryAuthority(ctx, transition, false) != nil || a.check(ctx) != nil ||
			(checkClaim != nil && checkClaim() != nil) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return result, err
	}
	lockRuntime := session.LockRuntimeExclusiveContext
	if access == primaryselection.ReadSelection || access == primaryselection.ReadModels {
		lockRuntime = session.LockExistingRuntimeSharedContext
	}
	runtimeLock, err := lockRuntime(ctx, a.server.config.AuthorityDir, a.grant.audience.receipt.Slug)
	if err != nil {
		return result, err
	}
	lead, err := a.server.openProtectedHistoryLeadLocked(ctx, a.grant.audience.receipt, runtimeLock, check)
	if err != nil {
		return result, err
	}
	// Separate admission entries, including post-sync dispatch, inspect independently.
	var fresh hostcontroller.HostObservation
	if lead.audience != a.grant.audience || !reflect.DeepEqual(lead.custody, a.custody) ||
		(a.launch != nil && (a.server.bindSnajpagentSelectionLaunch(ctx, lead, &fresh) != nil ||
			!sameSnajpagentSelectionLaunch(lead.selectionLaunch, a.launch))) {
		lead.release()
		return result, sessionlaunch.ErrHeld
	}
	keepTransition = true
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		fresh = hostcontroller.HostObservation{}
		if releaseClaim != nil {
			releaseClaim()
		}
		lead.release()
		unlockTransition()
	}
	scope := primaryselection.Scope{
		Session:       a.grant.audience.handle.Conversation.Session,
		DeletionEpoch: a.grant.audience.deletionEpoch, ReceiptID: lead.custody.Spec.ReceiptID,
		ReceiptSHA256: a.grant.audience.receiptSHA256, LeadIncarnation: lead.custody.Spec.LeadIncarnation,
		NativeSessionID: lead.custody.Owner.SessionID, BindingRevision: lead.originalBinding.Revision,
	}
	result = primaryselection.Admission{
		Scope: scope, Check: check, Release: release,
		Live: func(ctx context.Context) (primaryselection.LiveLead, error) {
			if released || a.server.config.SnajpagentNew.checkRunningProvider(ctx, a.providerIdentity) != nil {
				return primaryselection.LiveLead{}, sessionlaunch.ErrHeld
			}
			current, err := lead.reopen(ctx, a.grant.audience.receipt)
			if err != nil || !reflect.DeepEqual(current, lead.custody) {
				return primaryselection.LiveLead{}, sessionlaunch.ErrHeld
			}
			host, observed, worker, err := observeSnajpagentSelectionOwner(ctx, a.runtime.services.protected.host, current, &fresh)
			if err != nil {
				return primaryselection.LiveLead{}, err
			}
			launch, err := a.server.snajpagentSelectionLaunch(ctx, current, lead.receipt, &fresh)
			if err != nil || a.launch != nil && !sameSnajpagentSelectionLaunch(launch, a.launch) {
				return primaryselection.LiveLead{}, sessionlaunch.ErrHeld
			}
			return primaryselection.LiveLead{Custody: current, OriginalBinding: lead.originalBinding, Host: host, Supervisor: observed, Worker: worker, Selection: launch}, nil
		},
		Catalog: func(ctx context.Context, owner ownerlaunch.Owner, state sessionview.State) (primaryselection.Catalog, error) {
			if released || owner != lead.custody.Owner || state.SettingsRevision == "" {
				return primaryselection.Catalog{}, sessionlaunch.ErrHeld
			}
			launch, err := a.server.snajpagentSelectionLaunch(ctx, lead.custody, lead.receipt, &fresh)
			if err != nil || !sameSnajpagentSelectionLaunch(launch, a.launch) {
				return primaryselection.Catalog{}, sessionlaunch.ErrHeld
			}
			catalog := launch.Catalog
			catalog.SettingsRevision = state.SettingsRevision
			return catalog, nil
		},
	}
	menu := a.runtime.services.protected.selectionMenu
	if lead.custody.Spec.Worker.FixedPrimarySelection || a.providerIdentity.OriginalEffortFallback {
		menu = a.server.config.SnajpagentNew.teamMenu(lead.custody.Spec.Descriptor.AppStorePath, lead.receipt)
	}
	if menu == nil && (access == primaryselection.ReadSelection || access == primaryselection.Change) {
		release()
		return primaryselection.Admission{}, sessionlaunch.ErrHeld
	}
	if access == primaryselection.ReadSelection {
		menu := menu.Clone()
		var originalEffort string
		if menu.FallbackOriginalEffort {
			if a.launch == nil {
				release()
				return primaryselection.Admission{}, sessionlaunch.ErrHeld
			}
			originalEffort = a.launch.Initial.Effort
		}
		result.Observations = func(ctx context.Context, owner ownerlaunch.Owner, state sessionview.State) (*backend.WorkerProviderObservations, error) {
			if owner != lead.custody.Owner {
				return nil, sessionlaunch.ErrHeld
			}
			return snajpagentProviderObservations(ctx, a.server.config.SnajpagentNew, menu, originalEffort, state, check)
		}
	}
	if access == primaryselection.Change {
		result.BeforeSelection = func(ctx context.Context, state sessionview.State, target sessionview.PrimarySettings) error {
			if check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			if (target.Provider == string(providerconfig.Gateway) || lead.custody.Spec.Worker.FixedPrimarySelection) &&
				!snajpagentGatewayKeyReadable(menu.Profiles[0].KeyFile) {
				return &backend.WorkerProviderError{Code: "invalid_target"}
			}
			if target.Provider != string(providerconfig.Subscription) && menu.Fallback == nil {
				return ctx.Err()
			}
			enrollment, err := snajpagentWriterEnrollment(ctx, a.server.config.SnajpagentNew, state, check)
			if err != nil || enrollment == "" {
				return sessionlaunch.ErrHeld
			}
			if enrollment != EnrollmentValid {
				return &backend.WorkerProviderError{Code: "invalid_target"}
			}
			return nil
		}
		if dispatch {
			return result, nil
		}
		result.Preflight = func(ctx context.Context, selected primaryselection.Scope, origin primaryselection.Origin,
			requestID string, store *inputdelivery.ManagedStore,
		) error {
			guard := snajpagentDeliveryStore{
				managed: store, scope: inputdelivery.ManagedProvisionScope{
					WorkspaceName: a.server.config.WorkspaceName, Workspace: a.server.config.Workspace, StoreVersion: 2,
				},
			}
			var err error
			checkClaim, releaseClaim, err = a.server.lockSnajpagentWriterClaims(ctx, guard, unix.LOCK_EX)
			if err != nil {
				return err
			}
			return a.server.preflightSnajpagentProvider(ctx, transition, guard, lead.writerCustody(), selected, origin, requestID)
		}
		result.AdmitDispatch = func(ctx context.Context) (primaryselection.Admission, error) {
			return a.admitLocked(ctx, identity, primaryselection.Change, true)
		}
	}
	return result, nil
}

func (s *Server) publishSnajpagentProvider(ctx context.Context, transport *snajpagentHistoryTransport,
	access *snajpagentProviderRequest, response *snajpagentProviderResponse,
) bool {
	if access.check(ctx) != nil {
		return false
	}
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	transition, unlock, err := s.acquireTransitionContext(wait, unix.LOCK_SH)
	if err != nil {
		return false
	}
	defer unlock()
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(transition, s.config.TransitionLock) ||
			s.checkSnajpagentHistoryAuthority(ctx, transition, false) != nil || access.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	lock, err := session.LockExistingRuntimeSharedContext(wait, s.config.AuthorityDir, access.grant.audience.receipt.Slug)
	if err != nil {
		return false
	}
	cancel()
	lead, err := s.openProtectedHistoryLeadLocked(ctx, access.grant.audience.receipt, lock, check)
	if err != nil {
		return false
	}
	defer lead.release()
	if lead.audience != access.grant.audience || !reflect.DeepEqual(lead.custody, access.custody) ||
		(access.launch != nil && (s.bindSnajpagentSelectionLaunch(ctx, lead, nil) != nil ||
			!sameSnajpagentSelectionLaunch(lead.selectionLaunch, access.launch))) ||
		access.check(ctx) != nil || transport.boundWrite(ctx) != nil {
		return false
	}
	writeSnajpagentProviderResponse(ctx, transport, response.status, response.body.Bytes())
	return true
}

func (s *Server) withholdSnajpagentProvider(ctx context.Context, transport *snajpagentHistoryTransport) {
	if ctx.Err() != nil || s.operationContext.Err() != nil || transport.boundWrite(ctx) != nil {
		transport.abort()
	}
	writeSnajpagentProviderResponse(ctx, transport, http.StatusServiceUnavailable,
		[]byte("{\"code\":\"provider_unavailable\",\"error\":\"worker provider is unavailable\"}\n"))
}

func writeSnajpagentProviderResponse(ctx context.Context, transport *snajpagentHistoryTransport, status int, body []byte) {
	expire := func() { _ = transport.terminal.SetWriteDeadline(time.Now().Add(-time.Second)) }
	ended := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		expire()
		close(ended)
	})
	flushed := false
	defer func() {
		if !stop() {
			<-ended
		}
		if !flushed || ctx.Err() != nil {
			expire()
			if flushed {
				transport.abort()
			}
		}
	}()
	if ctx.Err() != nil {
		transport.abort()
	}
	transport.Header().Set("Content-Type", "application/json")
	transport.Header().Set("Cache-Control", "no-store")
	transport.WriteHeader(status)
	if n, err := transport.Write(body); err != nil || n != len(body) || ctx.Err() != nil {
		transport.abort()
	}
	transport.finish()
	flushed = true
}

var errSnajpagentProviderResponse = errors.New("invalid private worker provider response")

type snajpagentProviderResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
	failed bool
}

func (w *snajpagentProviderResponse) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *snajpagentProviderResponse) WriteHeader(status int) {
	if w.status != 0 || status < 200 || status > 599 {
		w.failed = true
		return
	}
	w.status = status
}

func (w *snajpagentProviderResponse) Write(data []byte) (int, error) {
	if w.failed || w.status == 0 || w.body.Len() != 0 || len(data) == 0 || len(data) > snajpagentProviderResponseLimit {
		w.failed = true
		return 0, errSnajpagentProviderResponse
	}
	return w.body.Write(data)
}

func (w *snajpagentProviderResponse) complete() bool {
	return !w.failed && w.status != 0 && w.header.Get("Content-Type") == "application/json" && json.Valid(w.body.Bytes())
}

type snajpagentProviderEncodingBudget int

func (b *snajpagentProviderEncodingBudget) take(overhead int, fields ...string) bool {
	*b -= snajpagentProviderEncodingBudget(overhead)
	for _, field := range fields {
		if *b < 0 || len(field) > int(*b)/6 {
			return false
		}
		*b -= snajpagentProviderEncodingBudget(6 * len(field))
	}
	return *b >= 0
}

func (b *snajpagentProviderEncodingBudget) state(state backend.WorkerProviderState) bool {
	if !b.take(256, state.Daybreak, state.Revision, state.ProviderID, state.DefaultProviderID, state.Model, state.ReasoningEffort) {
		return false
	}
	for _, choice := range state.Choices {
		if !b.take(64, choice.ID, choice.Label) {
			return false
		}
	}
	if o := state.Observations; o != nil {
		for _, profile := range o.Profiles {
			if !b.take(64, profile.ProviderID, profile.State) {
				return false
			}
		}
		if f := o.Fallback; f != nil && !b.take(128, f.ProviderID, f.Model, f.ReasoningEffort) {
			return false
		}
		if r := o.LastCompleted; r != nil && !b.take(128, r.ProviderID, r.Model, r.ReasoningEffort) {
			return false
		}
		if d := o.FallbackStatus; d != nil && (!b.take(64, d.Status) || d.Program != nil && !b.take(0, *d.Program)) {
			return false
		}
	}
	return true
}

func (b *snajpagentProviderEncodingBudget) models(models []backend.Model) bool {
	for _, model := range models {
		if !b.take(512, model.ID, model.Model, model.DisplayName, model.Description, model.DefaultReasoningEffort) {
			return false
		}
		for _, option := range model.SupportedReasoningEfforts {
			if !b.take(128, option.ReasoningEffort, option.Description) {
				return false
			}
		}
	}
	return true
}

func (b *snajpagentProviderEncodingBudget) operation(operation backend.WorkerProviderOperation) bool {
	request := operation.Requested
	if !b.take(512, operation.OperationID, operation.State, operation.Reason, request.OperationID, request.ExpectedRevision) {
		return false
	}
	for _, field := range []*string{request.ProviderID, request.Model, request.ReasoningEffort} {
		if field != nil && !b.take(0, *field) {
			return false
		}
	}
	return operation.Applied == nil || b.state(*operation.Applied)
}

type snajpagentProviderClient struct {
	access *snajpagentProviderRequest
	client interface {
		backend.WorkerProviderClient
		waitingSettingsClient
	}
}

func (c snajpagentProviderClient) check(ctx context.Context, id backend.Identity) error {
	if id != c.access.identity {
		return sessionlaunch.ErrHeld
	}
	return c.access.check(ctx)
}

func (c snajpagentProviderClient) discard() error {
	c.access.mu.Lock()
	c.access.discard = true
	c.access.mu.Unlock()
	return errSnajpagentProviderResponse
}

func (c snajpagentProviderClient) ReadWorkerProvider(ctx context.Context, id backend.Identity) (backend.WorkerProviderState, error) {
	if err := c.check(ctx, id); err != nil {
		return backend.WorkerProviderState{}, err
	}
	result, err := c.client.ReadWorkerProvider(ctx, id)
	budget := snajpagentProviderEncodingBudget(snajpagentProviderResponseLimit)
	if err == nil && !budget.state(result) {
		return backend.WorkerProviderState{}, c.discard()
	}
	return result, err
}

func (c snajpagentProviderClient) WorkerProviderModels(ctx context.Context, id backend.Identity, provider string) ([]backend.Model, error) {
	if err := c.check(ctx, id); err != nil {
		return nil, err
	}
	result, err := c.client.WorkerProviderModels(ctx, id, provider)
	budget := snajpagentProviderEncodingBudget(snajpagentProviderResponseLimit)
	if err == nil && !budget.models(result) {
		return nil, c.discard()
	}
	return result, err
}

func (c snajpagentProviderClient) ChangeWorkerProvider(ctx context.Context, id backend.Identity,
	change backend.WorkerProviderChange,
) (backend.WorkerProviderOperation, error) {
	if err := c.check(ctx, id); err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	return c.bounded(c.changeOrWait(ctx, id, change))
}

func (c snajpagentProviderClient) ReadWorkerProviderOperation(ctx context.Context, id backend.Identity,
	operation string,
) (backend.WorkerProviderOperation, error) {
	if err := c.check(ctx, id); err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	if result, found, err := c.savedChange(ctx, operation); found || err != nil {
		return c.bounded(result, err)
	}
	return c.bounded(c.client.ReadWorkerProviderOperation(ctx, id, operation))
}

func (c snajpagentProviderClient) bounded(result backend.WorkerProviderOperation, err error) (backend.WorkerProviderOperation, error) {
	budget := snajpagentProviderEncodingBudget(snajpagentProviderResponseLimit)
	if err == nil && !budget.operation(result) {
		return backend.WorkerProviderOperation{}, c.discard()
	}
	return result, err
}

package web

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

// This capability is supplied by the trusted Web embedding. Installed
// declaration decoding and the passive history reader never supply it.
type snajpagentWebNew struct {
	gateway string
	runtime snajpagentNewRuntime
}

func (s *Server) snajpagentWebIngress(r *http.Request) bool {
	canonical, err := url.Parse(s.config.BaseURL)
	if err != nil || canonical.Scheme != "https" || r.Host != canonical.Host ||
		r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.RawQuery != "" {
		return false
	}
	origins := r.Header.Values("Origin")
	if r.Method == http.MethodPost {
		return len(origins) == 1 && origins[0] == s.config.BaseURL
	}
	return len(origins) == 0 || (len(origins) == 1 && origins[0] == s.config.BaseURL)
}

func (s *Server) snajpagentWebCanRead() bool {
	return s.config.snajpagentWebNew != nil && s.config.EnableInternalSnajpagentCreation && s.snajpagentHistoryIssuer() != nil
}

func (s *Server) snajpagentWebCapability() *snajpagentWebNew {
	candidate := s.config.snajpagentWebNew
	if candidate == nil || !s.snajpagentWebCanRead() || s.installedTeams == nil || s.installedTeams.Managed ||
		candidate.runtime.managedPolicy == nil || candidate.gateway == "openai" || !codexproviders.ValidID(candidate.gateway) {
		return nil
	}
	app, state := s.managedNewRuntimeScope(candidate.runtime)
	if app != s.config.PackageRoot || state != s.snajpagentHistory.services.HostStateRoot {
		return nil
	}
	if installed := s.config.SnajpagentNew; installed != nil && (!installed.GatewayTextV1 || installed.GatewayProvider != candidate.gateway) {
		return nil
	}
	for _, name := range []string{"static/app.js", "static/preparation.js", "static/creation.js"} {
		if _, err := fs.Stat(assets, name); err != nil {
			return nil
		}
	}
	return candidate
}

func (s *Server) snajpagentWebRead(ctx context.Context, transition *os.File, optional bool) error {
	if !s.snajpagentWebCanRead() {
		return sessionlaunch.ErrHeld
	}
	return s.checkSnajpagentHistoryAuthority(ctx, transition, optional)
}

func (s *Server) snajpagentNewGateway(r *http.Request) string {
	capability := s.snajpagentWebCapability()
	if capability == nil || !s.snajpagentWebIngress(r) {
		return ""
	}
	transition, unlock, err := s.acquireTransitionContext(r.Context(), unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return ""
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
	defer cancel()
	if s.snajpagentWebRead(ctx, transition, true) != nil {
		return ""
	}
	return capability.gateway
}

func (s *Server) snajpagentWebRuntime() snajpagentNewRuntime {
	runtime := s.config.snajpagentWebNew.runtime
	policy := runtime.managedPolicy
	runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
		capability := s.snajpagentWebCapability()
		if capability == nil || policy == nil || receipt.Request.HostProvider != capability.gateway ||
			receipt.Request.Profile != providerconfig.Gateway {
			return sessionlaunch.ErrHeld
		}
		return policy(ctx, receipt)
	}
	runtime.retainedPolicy = func(ctx context.Context, transition *os.File) error {
		return s.snajpagentWebRead(ctx, transition, false)
	}
	return runtime
}

func managedHTTPStatus(record sessionPreparation, state string) preparationStatus {
	status := managedNewStatus(record, state, nil)
	status.URL = "/creations/" + record.RequestID + "/"
	return status
}

func (s *Server) writeManagedPreparationHold(w http.ResponseWriter, r *http.Request, id string, err error) {
	if errors.Is(err, sessionlaunch.ErrConflict) || errors.Is(err, errPreparationOccupied) {
		s.writeError(w, r, http.StatusConflict, "Creation status changed. Reload before retrying.")
		return
	}
	s.writePreparationError(w, r, id, http.StatusServiceUnavailable, errPreparationPersistenceUnconfirmed)
}

func (s *Server) createManagedPreparation(w http.ResponseWriter, r *http.Request, transition *os.File) {
	if !s.snajpagentWebIngress(r) || !s.snajpagentWebCanRead() {
		http.NotFound(w, r)
		return
	}
	id, input, err := preparationForm(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return
	}
	if input.Provider == "openai" {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return
	}
	if err := s.snajpagentWebRead(r.Context(), transition, false); err != nil {
		http.NotFound(w, r)
		return
	}
	runtime := s.snajpagentWebRuntime()
	if capability := s.snajpagentWebCapability(); capability == nil || capability.gateway != input.Provider {
		runtime.managedPolicy = nil
	}
	start := make(chan struct{})
	record, _, err := s.handoffManagedNewLocked(r.Context(), transition, id, input, runtime, managedNewHandoffOptions{
		checkRead: runtime.retainedPolicy, confirm: true,
		accept: func(record sessionPreparation, grant *snajpagentProvisionGrant) error {
			if grant != nil {
				return s.launchManagedNewLocked(record, runtime, grant, start)
			}
			return nil
		},
	})
	close(start)
	if err != nil {
		s.writeManagedPreparationHold(w, r, id, err)
		return
	}
	status := managedHTTPStatus(record, "running")
	if r.Header.Get("Accept") == "application/json" {
		s.writeJSON(w, http.StatusAccepted, status)
		return
	}
	http.Redirect(w, r, status.URL, http.StatusSeeOther)
}

func (s *Server) launchManagedNewLocked(record sessionPreparation, runtime snajpagentNewRuntime, grant *snajpagentProvisionGrant, start <-chan struct{}) error {
	if s.closing || record.State != "handed_off" {
		return sessionlaunch.ErrHeld
	}
	if work := s.preparationWork[record.RequestID]; work.dispatched && !work.stopped {
		return nil
	}
	work := preparationWork{attempt: record.Attempt, dispatched: true}
	s.preparationWork[record.RequestID] = work
	s.operationWG.Add(1)
	go func() {
		defer s.operationWG.Done()
		defer func() {
			s.operationMu.Lock()
			work.stopped = true
			s.preparationWork[record.RequestID] = work
			s.operationMu.Unlock()
		}()
		select {
		case <-s.operationContext.Done():
		case <-start:
			_, _ = s.runAcceptedManagedNew(s.operationContext, record, runtime, grant)
		}
	}()
	return nil
}

func (s *Server) confirmManagedPreparationStatus(r *http.Request, id string, page bool) (preparationStatusSnapshot, bool, error) {
	var zero preparationStatusSnapshot
	if !s.snajpagentWebCanRead() || !s.snajpagentWebIngress(r) {
		return zero, false, nil
	}
	transition, unlock, err := s.acquireTransitionContext(r.Context(), unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		// The ordinary path owns its existing transition-wait behavior.
		return zero, false, nil
	}
	var destination *session.RuntimeLock
	release := func() {
		if destination != nil {
			_ = destination.Close()
		}
		unlock()
	}
	keep := false
	defer func() {
		if !keep {
			release()
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
	defer cancel()
	if s.snajpagentWebRead(ctx, transition, true) != nil {
		return zero, false, nil
	}
	record, err := s.readManagedPreparation(id)
	if err != nil {
		return zero, false, nil
	}
	if !page {
		receipt := r.Header.Values("X-Workspace-Preparation-Receipt")
		if len(receipt) != 1 || receipt[0] != record.ReceiptID {
			return zero, true, nil
		}
	}
	if record.State != "handed_off" {
		return zero, true, errPreparationPersistenceUnconfirmed
	}
	if record.Managed.Profile != providerconfig.Gateway {
		return zero, true, nil
	}
	if !s.operationMu.TryLock() {
		return zero, true, errPreparationPersistenceUnconfirmed
	}
	work := s.preparationWork[id]
	s.operationMu.Unlock()
	status := managedHTTPStatus(record, "running")
	if !work.dispatched || work.stopped {
		destination, err = session.TryLockExistingRuntimeShared(s.config.AuthorityDir, record.Slug)
		if err != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
		status, err = s.managedPreparationStatus(ctx, transition, record)
		if err != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
	}
	if s.snajpagentWebRead(ctx, transition, true) != nil {
		return zero, true, nil
	}
	keep = true
	return preparationStatusSnapshot{managed: &status, release: release}, true, nil
}

func (s *Server) managedPreparationStatus(ctx context.Context, transition *os.File, record sessionPreparation) (preparationStatus, error) {
	runtime := s.snajpagentWebRuntime()
	status, err := s.inspectManagedNewLocked(ctx, transition, record.RequestID, record.ReceiptID, runtime)
	if err != nil {
		return preparationStatus{}, err
	}
	status.URL = "/creations/" + record.RequestID + "/"
	canRetry := false
	status.CanRetry = &canRetry
	if status.State == "ready" {
		// The landing uses its exact original owner and receipt check. This
		// read only proves that its destination is currently authorized.
		readLock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, record.Slug)
		if err != nil {
			return preparationStatus{}, err
		}
		lead, err := s.openProtectedHistoryLeadLocked(ctx, s.snajpagentHistoryScope(record.Slug), readLock, func(ctx context.Context) error {
			return s.snajpagentWebRead(ctx, transition, true)
		})
		if err == nil {
			defer lead.release()
			if lead.binding.CreationReceiptID == record.ReceiptID {
				status.CanonicalURL = "/" + record.Slug + "/"
				return status, nil
			}
		}
		status = managedHTTPStatus(record, "paused")
		status.CanRetry = &canRetry
		return status, nil
	}
	if status.State == "paused" {
		runtime.AppStorePath, runtime.HostStateRoot = s.managedNewRuntimeScope(runtime)
		spec := newSnajpagentLaunchSpec(record.managedReceipt(), runtime)
		controller := &sessionlaunch.Controller{
			Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace},
		}
		progress, _, issuance, err := s.inspectSnajpagentNewInput(controller, spec, record.managedReceipt())
		if err == nil && progress.Phase != sessionlaunch.Ready {
			root, rootErr := os.Readlink(spec.PackageRoot)
			canRetry = issuance != nil || (s.snajpagentWebCapability() != nil && rootErr == nil && root == spec.Descriptor.AppStorePath)
		}
	}
	return status, nil
}

func (s *Server) mutateManagedPreparation(w http.ResponseWriter, r *http.Request, transition *os.File, id, action string) bool {
	if !s.snajpagentWebCanRead() || !s.snajpagentWebIngress(r) || s.snajpagentWebRead(r.Context(), transition, false) != nil {
		return false
	}
	record, err := s.readManagedPreparation(id)
	if err != nil {
		return false
	}
	if action != "retry" || record.State != "handed_off" || record.Managed.Profile != providerconfig.Gateway {
		http.NotFound(w, r)
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
		Attempt   int    `json:"attempt"`
	}
	if !s.decodeJSON(w, r, &body) {
		return true
	}
	if body.ReceiptID != record.ReceiptID || body.Attempt != record.Attempt {
		s.writeManagedPreparationHold(w, r, id, sessionlaunch.ErrConflict)
		return true
	}
	runtime := s.snajpagentWebRuntime()
	start := make(chan struct{})
	accepted, _, err := s.handoffManagedNewLocked(r.Context(), transition, id, record.Snapshot.Input, runtime, managedNewHandoffOptions{
		checkRead: runtime.retainedPolicy, retryID: body.ReceiptID,
		accept: func(record sessionPreparation, _ *snajpagentProvisionGrant) error {
			return s.launchManagedNewLocked(record, runtime, nil, start)
		},
	})
	close(start)
	if err != nil {
		s.writeManagedPreparationHold(w, r, id, err)
		return true
	}
	s.writeJSON(w, http.StatusAccepted, managedHTTPStatus(accepted, "running"))
	return true
}

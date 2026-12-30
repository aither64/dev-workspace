package web

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

// The installed composition and the injected HTTP fixture use the same
// preparation routes. Installed read authority survives action withdrawal.
type snajpagentWebNew struct {
	gateway string
	runtime snajpagentNewRuntime
}

func (s *Server) composeInstalledSnajpagentWebNew() {
	installed := s.config.SnajpagentNew
	if s.config.snajpagentWebNew != nil || !s.config.EnableInternalSnajpagentCreation ||
		installed == nil || installed.CheckHistoryPair == nil || installed.CheckAuthority == nil {
		return
	}
	history := s.snajpagentHistoryIssuer()
	if history == nil || !history.services.protected.requireCommittedLead {
		return
	}
	runtime := snajpagentNewRuntime{
		installedWeb: true, gatewayTurns: installed.GatewayTurns,
		nativeTeamNew: installed.CheckNativeTeam != nil,
	}
	switch installed.GatewayTurns {
	case "":
		if installed.GatewayTextV1 {
			runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
				if receipt.Request.AutomaticGoal || len(receipt.Request.InitialInput.AttachmentIDs) != 0 {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
		}
	case GatewayTurnsRead, GatewayTurnsWrite:
		if installed.GatewayTextV1 {
			return
		}
		if installed.GatewayTurns == GatewayTurnsWrite {
			s.bindInstalledPairedNew(&runtime, installed)
		}
	default:
		return
	}
	s.config.snajpagentWebNew = &snajpagentWebNew{gateway: installed.GatewayProvider, runtime: runtime}
}

func (s *Server) snajpagentWebIngress(r *http.Request) bool {
	if !s.snajpagentCanonicalHost(r) || r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.RawQuery != "" {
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
	if candidate == nil || !s.snajpagentWebCanRead() || s.installedTeams == nil ||
		candidate.runtime.managedPolicy == nil || candidate.gateway == "openai" || !codexproviders.ValidID(candidate.gateway) {
		return nil
	}
	app, state := s.managedNewRuntimeScope(candidate.runtime)
	if app != s.config.PackageRoot || state != s.snajpagentHistory.services.HostStateRoot {
		return nil
	}
	if installed := s.config.SnajpagentNew; installed != nil {
		if installed.GatewayProvider != candidate.gateway {
			return nil
		}
		switch installed.GatewayTurns {
		case "":
			if !installed.GatewayTextV1 {
				return nil
			}
		case GatewayTurnsWrite:
			if installed.GatewayTextV1 || candidate.runtime.openProvisionedDelivery == nil {
				return nil
			}
		default:
			return nil
		}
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
	runtime.gatewayTurns = s.snajpagentGatewayTurns()
	policy := runtime.managedPolicy
	if policy != nil && s.snajpagentWebCapability() != nil {
		runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
			capability := s.snajpagentWebCapability()
			if capability == nil || !receipt.matchesInstalledProvider(capability.gateway) {
				return sessionlaunch.ErrHeld
			}
			return policy(ctx, receipt)
		}
	} else {
		runtime.managedPolicy = nil
	}
	runtime.retainedPolicy = func(ctx context.Context, transition *os.File) error {
		return s.snajpagentWebRead(ctx, transition, false)
	}
	return runtime
}

func managedHTTPStatus(record sessionPreparation, state string) preparationStatus {
	status := managedNewStatus(record, state, nil)
	status.Slug = ""
	status.URL = "/creations/" + record.RequestID + "/"
	return status
}

func (s *Server) writeManagedPreparationHold(w http.ResponseWriter, r *http.Request, id string, err error) {
	if errors.Is(err, errPreparationDaybreakPreset) {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"requestId": id, "code": "preparation_daybreak_rejected", "error": err.Error(),
		})
		return
	}
	var enrollmentRefusal managedNewEnrollmentRefusal
	if errors.As(err, &enrollmentRefusal) {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"requestId": id, "code": "preparation_provider_rejected", "error": enrollmentRefusal.Error(),
		})
		return
	}
	if errors.Is(err, errManagedNewDirectPair) {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"requestId": id, "code": "preparation_provider_rejected", "error": err.Error(),
		})
		return
	}
	if errors.Is(err, sessionlaunch.ErrConflict) || errors.Is(err, errPreparationOccupied) {
		s.writeError(w, r, http.StatusConflict, "Creation status changed. Reload before retrying.")
		return
	}
	s.writePreparationError(w, r, id, http.StatusServiceUnavailable, errPreparationPersistenceUnconfirmed)
}

func (s *Server) suggestManagedSessionName(w http.ResponseWriter, r *http.Request) {
	if !s.snajpagentWebIngress(r) || !s.snajpagentWebCanRead() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, session.MaxFormRequestBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return
	}
	id, input, err := preparationFormWithFiles(r, true, true)
	if err != nil || input.Backend != snajpagentNewBackend || input.CustomName != "" ||
		strings.TrimSpace(input.RawPrompt) == "" || s.uploadStore == nil ||
		s.uploadStore.ValidateInitialText(input.RawPrompt) != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return
	}
	s.operationMu.Lock()
	if s.closing {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusServiceUnavailable, errSessionNaming.Error())
		return
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	defer s.operationWG.Done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.operationContext, cancel)
	defer stop()

	// Only the two local admission passes borrow transition SH. Inference
	// must run without that lock or any preparation/destination locks.
	check := func(base string) (string, error) {
		lockCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		transition, unlock, err := s.acquireSnajpagentCreationTransition(lockCtx)
		if err != nil {
			return "", err
		}
		defer unlock()
		if err := s.admitManagedNameSuggestion(ctx, transition, id, input); err != nil || base == "" {
			return "", err
		}
		return s.availableManagedSessionName(ctx, transition, input.Date, base)
	}
	if _, err := check(""); err != nil {
		s.writeManagedNamingHold(w, r, id, input.DaybreakPreset != "", err)
		return
	}
	base, _, err := s.namePreparation(ctx, input.RawPrompt, input.Provider)
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, errSessionNaming.Error())
		return
	}
	name, err := check(base)
	if err != nil {
		s.writeManagedNamingHold(w, r, id, input.DaybreakPreset != "", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"requestId": id, "name": name})
}

func (s *Server) writeManagedNamingHold(w http.ResponseWriter, r *http.Request, id string, marked bool, err error) {
	if errors.Is(err, errPreparationDaybreakPreset) || marked && errors.Is(err, errManagedNewDirectPair) {
		s.writeManagedPreparationHold(w, r, id, err)
		return
	}
	s.writeError(w, r, http.StatusServiceUnavailable, errSessionNaming.Error())
}

func (s *Server) admitManagedNameSuggestion(ctx context.Context, transition *os.File, id string, input preparationInput) error {
	capability := s.snajpagentWebCapability()
	installed := s.config.SnajpagentNew
	if capability == nil || !capability.runtime.installedWeb || input.Provider != capability.gateway && input.Provider != "openai" ||
		installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil ||
		s.requireSnajpagentRetainedAuthority(ctx, transition) != nil || s.snajpagentWebRead(ctx, transition, false) != nil ||
		s.requireProviderAdmission() != nil ||
		len(input.Attachments) != 0 && s.checkFreshSnajpagentNewUpload(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if _, path, err := s.readPreparationUUID(id); err != nil || path != "" {
		return sessionlaunch.ErrHeld
	}
	goals := input.AutomaticGoals != nil && *input.AutomaticGoals
	config, err := s.managedNewProviderSelection(ctx, input)
	if err != nil {
		return err
	}
	if goals && (!s.snajpagentAutomaticGoalsSupported(ctx) ||
		input.Team.Present && installed.checkNativeTeamGoals(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	if input.Team.Present {
		if _, err := s.managedNewPreset(ctx, input); err != nil {
			return err
		}
	} else if input.Provider != "openai" {
		identity := s.freshSnajpagentProviderIdentity(input)
		if menu := installed.providerMenu(identity); menu != nil {
			if err := installed.checkSelectionMenu(ctx, identity); err != nil {
				return err
			}
			if _, err := prepareSnajpagentLeadConfig(config, identity, menu); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func (s *Server) availableManagedSessionName(ctx context.Context, transition *os.File, date, base string) (string, error) {
	records, err := s.scanCreationReservations(ctx)
	if err != nil {
		return "", err
	}
	bySlug := indexCreationReservations(records)
	admit := func(ctx context.Context, slug string) error {
		if err := s.requireSnajpagentRetainedAuthority(ctx, transition); err != nil {
			return err
		}
		return s.requireCurrentHostProfileFor(slug)
	}
	for number := 1; number <= maxPreparationMappings+1; number++ {
		name := suffixedSessionName(base, number)
		slug := date + "-" + name
		pending := bySlug[slug]
		if pending == nil {
			pending = map[string]sessionPreparation{}
		}
		occupancy, err := s.readCreationOccupancyFrom(ctx, slug, nil, admit, pending)
		if err != nil {
			return "", err
		}
		if occupancy.State == creationOccupied {
			continue
		}
		if occupancy.State != creationFree {
			return "", sessionlaunch.ErrHeld
		}
		if err := session.CheckCreationDestinationIdle(s.config.AuthorityDir, slug); err != nil {
			return "", err
		}
		return name, ctx.Err()
	}
	return "", errPreparationOccupied
}

func (s *Server) createManagedPreparation(w http.ResponseWriter, r *http.Request, transition *os.File) (afterMutation func()) {
	if !s.snajpagentWebIngress(r) || !s.snajpagentWebCanRead() {
		http.NotFound(w, r)
		return
	}
	peer, cli := managedNewCLI(r.Context())
	id, input, err := preparationFormWithFiles(r, !cli, false)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid session request")
		return
	}
	if cli && (peer.check(r.Context(), s.snajpagentNewPairedPackage()) != nil ||
		input.Plan != nil || input.AutomaticGoals == nil || *input.AutomaticGoals ||
		r.Header.Get("Accept") != "application/json") {
		http.NotFound(w, r)
		return
	}
	if err := s.snajpagentWebRead(r.Context(), transition, false); err != nil {
		http.NotFound(w, r)
		return
	}
	if installed := s.config.SnajpagentNew; input.Provider == "openai" && (installed == nil || installed.DirectSelectionMenu == nil) {
		saved, err := s.readManagedPreparation(id)
		if errors.Is(err, os.ErrNotExist) || err == nil && !saved.Managed.Identity.NativeDirect {
			s.writeError(w, r, http.StatusBadRequest, "invalid session request")
			return
		}
	}
	runtime := s.snajpagentWebRuntime()
	if capability := s.snajpagentWebCapability(); capability == nil || capability.gateway != input.Provider && input.Provider != "openai" {
		runtime.managedPolicy = nil
	}
	var discovery *managedNewDiscovery
	if runtime.installedWeb && runtime.managedPolicy != nil {
		discovery = &managedNewDiscovery{}
	}
	attempt := func(transition *os.File) (sessionPreparation, error) {
		start := make(chan struct{})
		defer close(start)
		record, _, err := s.handoffManagedNewLocked(r.Context(), transition, id, input, runtime, managedNewHandoffOptions{
			checkRead: runtime.retainedPolicy, confirm: true, discovery: discovery,
			accept: func(record sessionPreparation, grant *snajpagentProvisionGrant) error {
				if grant != nil {
					return s.launchManagedNewLocked(record, runtime, grant, start)
				}
				return nil
			},
		})
		return record, err
	}
	respond := func(record sessionPreparation, err error) {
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
	record, err := attempt(transition)
	if errors.Is(err, errManagedNewNeedsDiscovery) {
		// The first attempt has released destination and shared metadata
		// locks. The route also releases transition SH before discovery.
		return func() {
			discovery.err = s.discoverManagedNewModels(r.Context(), discovery, runtime)
			// Even a failed discovery may have raced an exact saved winner.
			s.withCreationMutation(w, r, func(transition *os.File) { respond(attempt(transition)) })
		}
	}
	respond(record, err)
	return
}

func (s *Server) discoverManagedNewModels(ctx context.Context, discovery *managedNewDiscovery, runtime snajpagentNewRuntime) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.operationContext, cancel)
	defer stop()
	receipt := discovery.receipt
	s.bindNewFilePolicy(&runtime, discovery.packageRoot)
	check := func(ctx context.Context) error {
		if err := s.operationContext.Err(); err != nil {
			return err
		}
		lockCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		transition, release, err := s.acquireTransitionContext(lockCtx, unix.LOCK_SH)
		if err != nil {
			return err
		}
		defer release()
		if err := s.snajpagentWebRead(ctx, transition, false); err != nil {
			return err
		}
		if peer, cli := managedNewCLI(ctx); cli && peer.check(ctx, discovery.packageRoot) != nil {
			return sessionlaunch.ErrHeld
		}
		return s.snajpagentFirstReceiptCheck(transition, receipt, runtime.managedPolicy)(ctx)
	}
	if err := check(ctx); err != nil {
		return err
	}
	selected, err := s.authorizeInstalledSnajpagentProvider(ctx, receipt, check)
	if err != nil {
		return err
	}
	if selected != discovery.config {
		return sessionlaunch.ErrConflict
	}
	return nil
}

func (s *Server) launchManagedNewLocked(record sessionPreparation, runtime snajpagentNewRuntime, grant *snajpagentProvisionGrant, start <-chan struct{}) error {
	if s.closing || record.State != "handed_off" {
		return sessionlaunch.ErrHeld
	}
	if work := s.preparationWork[record.RequestID]; work.dispatched && !work.stopped {
		return nil
	}
	work := preparationWork{attempt: record.Attempt, dispatched: true, managedProvision: grant}
	s.preparationWork[record.RequestID] = work
	s.operationWG.Add(1)
	go func() {
		defer s.operationWG.Done()
		defer func() {
			s.operationMu.Lock()
			work.stopped = true
			work.managedProvision = nil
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

// A retained New writer may confirm only its exact handed-off
// receipt. The transport must still prove the currently selected CLI.
func (s *Server) isSavedManagedNewHandoff(record sessionPreparation) bool {
	installed := s.config.SnajpagentNew
	if record.State != "handed_off" || installed == nil {
		return false
	}
	writer := installed.primaryPairedWriter(record.Managed.Package)
	return writer != nil && (writer == installed.SavedNWriter || writer == installed.SavedRWriter || slices.Contains(installed.SavedOrdinaryWriters, writer))
}

func (s *Server) checkManagedNewCLIReceipt(ctx context.Context, peer managedNewCLIPeer, record sessionPreparation, confirmSaved bool) error {
	if record.Snapshot.Input.Plan != nil || len(record.Snapshot.Input.Attachments) != 0 {
		return sessionlaunch.ErrHeld
	}
	app := record.Managed.Package
	if confirmSaved {
		if !s.isSavedManagedNewHandoff(record) || record.Managed.HostStateRoot != s.config.SnajpagentNew.HostStateRoot {
			return sessionlaunch.ErrHeld
		}
		if err := s.requireSnajpagentWriter(ctx, app); err != nil {
			return err
		}
		app = s.snajpagentNewPairedPackage()
	}
	return peer.check(ctx, app)
}

func (s *Server) confirmManagedPreparationStatus(r *http.Request, id string, page bool) (preparationStatusSnapshot, bool, error) {
	var zero preparationStatusSnapshot
	peer, cli := managedNewCLI(r.Context())
	if cli && (page || peer.check(r.Context(), s.snajpagentNewPairedPackage()) != nil) {
		return zero, true, nil
	}
	if !s.snajpagentWebCanRead() || !s.snajpagentWebIngress(r) {
		return zero, false, nil
	}
	transition, unlock, err := s.acquireTransitionContext(r.Context(), unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		if cli && errors.Is(err, unix.EWOULDBLOCK) {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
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
	confirmSaved := cli && s.isSavedManagedNewHandoff(record)
	if cli && s.checkManagedNewCLIReceipt(ctx, peer, record, confirmSaved) != nil {
		return zero, true, nil
	}
	if record.State != "handed_off" {
		return zero, true, errPreparationPersistenceUnconfirmed
	}
	if record.Managed.Profile != providerconfig.Gateway && !record.Managed.Identity.NativeDirect {
		return zero, true, nil
	}
	// A busy status read can still mount the accepted request's inert page.
	// Its existing receipt-bound poll proves status and any available actions.
	busy := func() (preparationStatusSnapshot, bool, error) {
		if cli || s.checkManagedNewReceipt(record) != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
		if s.snajpagentWebRead(ctx, transition, true) != nil {
			return zero, true, nil
		}
		keep = true
		if !page {
			return preparationStatusSnapshot{release: release}, true, errPreparationStatusBusy
		}
		status := managedHTTPStatus(record, "running")
		return preparationStatusSnapshot{managed: &status, release: release}, true, nil
	}
	if !s.operationMu.TryLock() {
		return busy()
	}
	work := s.preparationWork[id]
	unconfirmed := confirmSaved && s.preparationUnconfirmed[id] != ""
	s.operationMu.Unlock()
	if unconfirmed {
		return zero, true, errPreparationPersistenceUnconfirmed
	}
	status := managedHTTPStatus(record, "running")
	if confirmSaved && work.dispatched && !work.stopped {
		if work.attempt != record.Attempt || s.checkManagedNewReceipt(record) != nil ||
			s.requireSnajpagentCreationAdmission(ctx, transition, record.managedReceipt()) != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
	}
	if !work.dispatched || work.stopped {
		destination, err = session.TryLockExistingRuntimeShared(s.config.AuthorityDir, record.Slug)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return busy()
		}
		if err != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
		// Once the Full lead is tracked, status must prove the live room.
		// The receipt admission above keeps its short deadline.
		if record.Schema == managedTeamPreparationSchema && snajpagentNewTeamLeadTracked(record.managedReceipt()) && ctx.Err() == nil {
			roomCtx, stopReading := context.WithTimeout(r.Context(), snajpagentTeamReadTimeout)
			defer stopReading()
			ctx = roomCtx
		}
		runtime := s.snajpagentWebRuntime()
		status, err = s.inspectManagedNewLocked(ctx, transition, record.RequestID, record.ReceiptID, runtime)
		if err != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
		if status.State == "ready" && record.Schema == managedNewPreparationSchema && ctx.Err() == nil {
			// Use one bounded request context for the landing proof and final
			// authority check after the short read has confirmed Ready.
			landingCtx, stopReading := context.WithTimeout(r.Context(), snajpagentTeamReadTimeout)
			defer stopReading()
			ctx = landingCtx
		}
		status, err = s.managedPreparationStatus(ctx, transition, record, status, runtime)
		if err != nil {
			return zero, true, errPreparationPersistenceUnconfirmed
		}
	}
	if err := s.snajpagentWebRead(ctx, transition, true); err != nil {
		// This poll already proved its receipt. Treat local proof expiry
		// as a transient read failure.
		if !page && errors.Is(err, context.DeadlineExceeded) &&
			ctx.Err() == context.DeadlineExceeded && r.Context().Err() == nil {
			return zero, true, errors.New(http.StatusText(http.StatusServiceUnavailable))
		}
		return zero, true, nil
	}
	if cli && s.checkManagedNewCLIReceipt(ctx, peer, record, confirmSaved) != nil {
		return zero, true, nil
	}
	keep = true
	return preparationStatusSnapshot{managed: &status, release: release}, true, nil
}

func (s *Server) managedPreparationStatus(ctx context.Context, transition *os.File, record sessionPreparation, status preparationStatus, runtime snajpagentNewRuntime) (preparationStatus, error) {
	status.URL = "/creations/" + record.RequestID + "/"
	status.Slug = ""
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
				status.Slug = record.Slug
				status.CanonicalURL = "/" + record.Slug + "/"
				return status, nil
			}
		}
		status = managedHTTPStatus(record, "paused")
		status.CanRetry = &canRetry
		return status, nil
	}
	if status.State == "paused" {
		if status.Detail == "room-startup" {
			canRetry = runtime.nativeTeamNew && !s.managedNewRoomClosing(record) &&
				s.snajpagentNewTeamAvailableFor(ctx, record.Managed.Identity)
			return status, nil
		}
		_, runtime.HostStateRoot = s.managedNewRuntimeScope(runtime)
		runtime.AppStorePath = record.Managed.Package
		spec := newSnajpagentLaunchSpec(record.managedReceipt(), runtime)
		controller := &sessionlaunch.Controller{
			Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace},
		}
		spec, err := inspectSnajpagentNewLaunchSpec(ctx, controller, spec)
		if err != nil {
			return status, nil
		}
		progress, _, issuance, err := s.inspectSnajpagentNewInput(controller, spec, record.managedReceipt())
		if err == nil {
			if progress.Phase == sessionlaunch.Ready {
				canRetry = snajpagentReadyTrackingPending(record.managedReceipt(), progress, issuance)
			} else {
				root, rootErr := os.Readlink(spec.PackageRoot)
				canRetry = issuance != nil || record.Snapshot.Input.Plan == nil &&
					(s.snajpagentWebCapability() != nil && rootErr == nil && root == spec.Descriptor.AppStorePath)
			}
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
	if action != "retry" || record.State != "handed_off" || record.Managed.Profile != providerconfig.Gateway && !record.Managed.Identity.NativeDirect {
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

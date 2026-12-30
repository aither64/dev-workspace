package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"github.com/google/uuid"
)

// Private dormant entry. A future caller must provide authorization before
// entering this operation and close the cross-process ordinary Go direct-install
// occupancy gap before enabling it. Public parsing and routing do not call it.
func (s *Server) executeManagedNew(ctx context.Context, id string, input preparationInput, runtime snajpagentNewRuntime) (preparationStatus, error) {
	if !validPreparationID(id) {
		return preparationStatus{}, sessionlaunch.ErrConflict
	}
	work := preparationWork{attempt: 1, dispatched: true}
	s.operationMu.Lock()
	if s.closing || (s.preparationWork[id].dispatched && !s.preparationWork[id].stopped) {
		s.operationMu.Unlock()
		return preparationStatus{}, sessionlaunch.ErrHeld
	}
	s.preparationWork[id] = work
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	defer s.operationWG.Done()
	defer func() {
		s.operationMu.Lock()
		work.stopped = true
		s.preparationWork[id] = work
		s.operationMu.Unlock()
	}()
	record, grant, err := s.handoffManagedNew(ctx, id, input, runtime)
	if err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	if status, err := s.inspectManagedNew(ctx, id, record.ReceiptID, runtime); err != nil || status.State != "paused" {
		return status, err
	}

	if progress, err := s.runAcceptedManagedNew(ctx, record, runtime, grant); err != nil {
		status := managedNewStatus(record, "paused", err)
		status.Detail = string(progress.Phase)
		return status, err
	}
	return s.inspectManagedNew(ctx, id, record.ReceiptID, runtime)
}

func (s *Server) runAcceptedManagedNew(ctx context.Context, record sessionPreparation, runtime snajpagentNewRuntime, grant *snajpagentProvisionGrant) (sessionlaunch.Progress, error) {
	s.bindNewFilePolicy(&runtime, record.Managed.Package)
	runtime.provision = grant
	runtime.AppStorePath = record.Managed.Package
	if s.snajpagentGatewayTurns() != "" {
		runtime.accepted = &record
	}
	runtime.Render = func(ctx context.Context, receipt snajpagentCreationReceipt) (string, error) {
		if !receipt.sameRequest(record.managedReceipt()) {
			return "", sessionlaunch.ErrConflict
		}
		return s.readManagedNewWire(ctx, record)
	}
	receipt := record.managedReceipt()
	if receipt.Request.Team == nil {
		return s.runTrackedSnajpagentNew(ctx, receipt, runtime)
	}
	if !runtime.nativeTeamNew || receipt.Snajpagent.GoalPolicyV1 && s.config.SnajpagentNew.checkNativeTeamGoals(ctx) != nil {
		return sessionlaunch.Progress{}, sessionlaunch.ErrHeld
	}
	var progress sessionlaunch.Progress
	if !snajpagentNewTeamLeadTracked(receipt) {
		var err error
		progress, err = s.runTrackedSnajpagentNew(ctx, receipt, runtime)
		if err != nil {
			return progress, err
		}
		if progress.Phase != sessionlaunch.Ready || !snajpagentNewTeamLeadTracked(receipt) {
			return progress, sessionlaunch.ErrHeld
		}
	}
	// The initial input and r3 are durable. No creation or exclusive
	// destination lock remains held across supervisor reentry.
	return progress, s.continueSnajpagentNewTeam(ctx, receipt)
}

func managedNewStatus(record sessionPreparation, state string, err error) preparationStatus {
	if record.Managed == nil {
		return preparationStatus{}
	}
	status := preparationStatus{
		RequestID: record.RequestID, ReceiptID: record.ReceiptID, Backend: snajpagentNewBackend,
		Slug: record.Slug, Attempt: record.Attempt, PreparationAttempt: record.Attempt,
		StartedAt: record.StartedAt, UpdatedAt: record.UpdatedAt, State: state, Phase: record.Phase,
	}
	if err != nil || state == "paused" {
		status.Error = "The original managed session initialization is held."
	}
	return status
}

func (s *Server) managedNewRuntimeScope(runtime snajpagentNewRuntime) (app, state string) {
	if installed := s.config.SnajpagentNew; installed != nil {
		return s.config.PackageRoot, installed.HostStateRoot
	}
	return runtime.AppStorePath, runtime.HostStateRoot
}

func (s *Server) lockFreshSnajpagentWriter(ctx context.Context, input preparationInput, runtime snajpagentNewRuntime, original string) (string, func(), error) {
	installed := s.config.SnajpagentNew
	if input.Plan != nil || installed == nil {
		return original, nil, nil
	}
	return s.lockSnajpagentWriterIntake(ctx, runtime, original, installed.PairedWriter)
}

func (s *Server) lockFreshSnajpagentWholeForkWriter(ctx context.Context, runtime snajpagentNewRuntime, original string) (string, func(), error) {
	return s.lockSnajpagentWriterIntake(ctx, runtime, original, s.config.SnajpagentNew.wholeForkWriter())
}

func (s *Server) lockSnajpagentWriterIntake(ctx context.Context, runtime snajpagentNewRuntime, original string, pair *SnajpagentPairedWriter) (string, func(), error) {
	if !runtime.installedWeb || pair == nil {
		return original, nil, nil
	}
	if pair.Fresh == nil {
		return "", nil, sessionlaunch.ErrHeld
	}
	release, err := pair.Fresh(ctx)
	if err != nil || release == nil {
		return "", nil, sessionlaunch.ErrHeld
	}
	if err := s.requireSnajpagentWriter(ctx, pair.PackageRoot); err != nil {
		release()
		return "", nil, err
	}
	return pair.PackageRoot, release, nil
}

type managedNewHandoffOptions struct {
	checkRead func(context.Context, *os.File) error
	confirm   bool
	retryID   string
	accept    func(sessionPreparation, *snajpagentProvisionGrant) error
	discovery *managedNewDiscovery
	plan      *snajpagentPlanHandoff
}

var errManagedNewNeedsDiscovery = errors.New("managed New requires model discovery")

// Discovery is local to one exact submitted body, across the two locked
// handoff decisions. The first receipt is a projection, never a reservation.
type managedNewDiscovery struct {
	receipt     snajpagentCreationReceipt
	config      providerconfig.Config
	packageRoot string
	err         error
}

func (s *Server) handoffManagedNew(ctx context.Context, id string, input preparationInput, runtime snajpagentNewRuntime) (sessionPreparation, *snajpagentProvisionGrant, error) {
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return sessionPreparation{}, nil, err
	}
	defer unlock()
	return s.handoffManagedNewLocked(ctx, transition, id, input, runtime, managedNewHandoffOptions{})
}

// The caller owns transition SH. Register any worker under operationMu and
// let its caller release the preparation locks before starting it.
func (s *Server) handoffManagedNewLocked(ctx context.Context, transition *os.File, id string, input preparationInput, runtime snajpagentNewRuntime, options managedNewHandoffOptions) (record sessionPreparation, grant *snajpagentProvisionGrant, resultErr error) {
	var zero sessionPreparation
	wire, valid := managedNewInput(input)
	slug, err := creationDestination(input.CustomName, input.Date)
	if err != nil || !valid || !validPreparationID(id) || s.requireCreationWriter() != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	if input.AutomaticGoals != nil && *input.AutomaticGoals {
		installed := s.config.SnajpagentNew
		if s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalPolicy == nil ||
			installed.CheckGoalPolicy(ctx) != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
	}
	if len(input.Attachments) != 0 {
		unlock, err := s.lockCreationUploads(ctx)
		if err != nil {
			return zero, nil, err
		}
		defer unlock()
	} else {
		if err := s.uploadCreationMu.Lock(ctx); err != nil {
			return zero, nil, err
		}
		defer s.uploadCreationMu.Unlock()
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.closing {
		return zero, nil, sessionlaunch.ErrHeld
	}
	work := s.preparationWork[id]
	active := options.checkRead != nil && work.dispatched && !work.stopped
	peer, cli := managedNewCLI(ctx)
	// An exact CLI repeat can recover the receipt from a lost handoff reply.
	confirmCLI := cli && active && options.confirm && options.retryID == ""
	redeciding := options.checkRead != nil && options.confirm && options.discovery != nil && options.discovery.receipt.ReceiptID != ""
	confirming := confirmCLI || redeciding
	var winner *snajpagentProvisionGrant
	if active {
		if !confirming || work.managedProvision == nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
		grant := work.managedProvision
		grant.handoffMu.Lock()
		if grant.handoffActive {
			winner = grant
			defer grant.handoffMu.Unlock()
		} else {
			grant.handoffMu.Unlock()
		}
	}
	if winner != nil || confirmCLI {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
	}
	var verifyPlan func(context.Context) error
	if winner == nil && options.plan != nil {
		var release func()
		verifyPlan, release, err = s.lockSnajpagentPlanHandoff(ctx, transition, slug, *options.plan)
		if err != nil {
			return zero, nil, err
		}
		defer release()
	} else if winner == nil {
		creation, err := session.LockCreation(s.config.AuthorityDir, slug)
		if err != nil {
			return zero, nil, err
		}
		defer creation.Close()
		var destination *session.RuntimeLock
		if options.checkRead != nil {
			destination, err = session.LockRuntimeExclusive(s.config.AuthorityDir, slug)
		} else {
			destination, err = session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug)
		}
		if err != nil {
			return zero, nil, err
		}
		defer destination.Close()
	}
	var confirmSaved bool
	if options.accept != nil && !active {
		defer func() {
			if resultErr != nil || confirmSaved {
				return
			}
			// A confirmed handoff belongs to the server even when the
			// client goes away before reading the acknowledgment.
			if options.checkRead != nil {
				if err := options.checkRead(s.operationContext, transition); err != nil {
					resultErr = err
					return
				}
			}
			resultErr = options.accept(record, grant)
		}()
	}
	if err := s.requireSnajpagentRetainedAuthority(ctx, transition); err != nil {
		return zero, nil, err
	}
	if options.checkRead != nil {
		if err := options.checkRead(ctx, transition); err != nil {
			return zero, nil, err
		}
	}
	if runtime.installedWeb && runtime.managedPolicy != nil {
		policy := runtime.managedPolicy
		runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
			if err := s.snajpagentWebRead(ctx, transition, false); err != nil {
				return err
			}
			return policy(ctx, receipt)
		}
	}
	runtime.gatewayTurns = s.snajpagentGatewayTurns()
	app, state := s.managedNewRuntimeScope(runtime)
	if app != s.config.PackageRoot {
		return zero, nil, sessionlaunch.ErrHeld
	}
	schema := managedNewInputVersion(input)
	digest := versionedPreparationDigest(input, schema)
	record, err = s.readManagedPreparation(id)
	if errors.Is(err, os.ErrNotExist) {
		if active || options.retryID != "" || runtime.managedPolicy == nil ||
			(runtime.gatewayTurns != "" && (runtime.gatewayTurns != GatewayTurnsWrite || options.checkRead == nil || options.discovery == nil || runtime.openProvisionedDelivery == nil)) {
			return zero, nil, sessionlaunch.ErrHeld
		}
		if len(input.Attachments) != 0 && s.checkFreshSnajpagentNewUpload(ctx) != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
		app, release, err := s.lockFreshSnajpagentWriter(ctx, input, runtime, app)
		if err != nil {
			return zero, nil, err
		}
		if release != nil {
			// Exclude close-new through reservation publication. Return
			// the lock before running any model discovery.
			defer release()
		}
		if cli && peer.check(ctx, app) != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		return s.publishManagedNewLocked(ctx, transition, sessionPreparation{
			Schema: schema, InputVersion: schema, Workspace: s.config.Workspace,
			RequestID: id, InputDigest: digest, Attempt: 1, State: "running", Phase: "reserving", StartedAt: now, UpdatedAt: now,
			Base: input.CustomName, NamingOutcome: "custom", Slug: slug, Snapshot: &preparationSnapshot{Input: input, Goal: wire},
			Managed: &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: app, HostStateRoot: state},
		}, runtime, options.discovery, verifyPlan)
	}
	if err != nil {
		return zero, nil, err
	}
	if record.Slug != slug || record.InputDigest != digest || record.Managed.HostStateRoot != state ||
		options.discovery != nil && options.discovery.receipt.ReceiptID != "" && options.discovery.packageRoot != record.Managed.Package {
		return zero, nil, sessionlaunch.ErrConflict
	}
	s.bindNewFilePolicy(&runtime, record.Managed.Package)
	confirmSaved = cli && options.checkRead != nil && options.confirm && options.retryID == "" && s.isSavedManagedNewHandoff(record)
	if cli && s.checkManagedNewCLIReceipt(ctx, peer, record, confirmSaved) != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	if err := s.requireSnajpagentWriter(ctx, record.Managed.Package); err != nil {
		return zero, nil, err
	}
	if options.checkRead != nil && record.Managed.Profile != providerconfig.Gateway && !record.Managed.Identity.NativeDirect {
		return record, nil, sessionlaunch.ErrConflict
	}
	if options.retryID != "" && (record.State != "handed_off" || record.ReceiptID != options.retryID) {
		return record, nil, sessionlaunch.ErrConflict
	}
	if (confirming && record.State != "handed_off") || (active && record.Attempt != work.attempt) {
		return zero, nil, sessionlaunch.ErrHeld
	}
	if !confirming && !confirmSaved {
		s.preparations[id] = record
	}
	receipt := record.managedReceipt()
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return record, nil, err
	}
	confirmPublication := func() error {
		if err := s.confirmManagedNewPublication(ctx, record, work.managedProvision); err != nil {
			return err
		}
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			return err
		}
		return options.checkRead(ctx, transition)
	}
	confirmCLIReceipt := func() (sessionPreparation, *snajpagentProvisionGrant, error) {
		if err := confirmPublication(); err != nil {
			return zero, nil, err
		}
		if err := s.checkManagedNewCLIReceipt(ctx, peer, record, confirmSaved); err != nil {
			return zero, nil, err
		}
		return record, nil, nil
	}
	if confirmCLI && (!confirmSaved || winner != nil) {
		// The worker owns initialization. Confirm its publication without
		// inspecting mutable launch progress or returning a provisioning grant.
		return confirmCLIReceipt()
	}
	var expected *sessionPreparation
	if record.State != "handed_off" {
		expected = &record
	}
	occupancy, err := s.readCreationOccupancy(ctx, slug, expected, func(ctx context.Context, _ string) error {
		return s.requireSnajpagentCreationAdmission(ctx, transition, receipt)
	})
	if err != nil {
		return record, nil, errors.Join(sessionlaunch.ErrHeld, err)
	}
	if occupancy.ManagedReceipt == nil {
		if active || options.retryID != "" || record.State != "running" || record.Phase != "reserving" ||
			len(input.Attachments) == 0 || !occupancy.Reserved || occupancy.State != creationSameReservation {
			return record, nil, sessionlaunch.ErrHeld
		}
		return s.resumeManagedFileReservation(ctx, transition, record, runtime)
	}
	if confirmSaved {
		// This confirmation owns destination exclusion and proved occupancy.
		// The saved writer never receives a new provisioning grant.
		return confirmCLIReceipt()
	}
	if err := s.checkManagedNewReceipt(record); err != nil {
		// A future recovery operation may prove the first receipt absent and
		// publish only that exact metadata under these locks. Recovery must
		// carry no authority to write runtime config or register its GC root.
		return record, nil, err
	}
	if receipt.Request.Team != nil && record.State == "handed_off" && snajpagentNewTeamLeadTracked(receipt) {
		// Model work may still be held, or the roster may extend beyond
		// r3. With the exact retained New already matched, a status POST
		// can acknowledge it and an explicit retry can re-open startup.
		if options.confirm {
			if redeciding {
				if err := confirmPublication(); err != nil {
					return zero, nil, err
				}
			}
			return record, nil, nil
		}
		if options.retryID != "" && s.managedNewRoomClosing(record) {
			return record, nil, sessionlaunch.ErrConflict
		}
		if options.retryID == "" || !runtime.nativeTeamNew || !s.snajpagentNewTeamAvailableFor(ctx, receipt.Snajpagent) {
			return record, nil, sessionlaunch.ErrHeld
		}
		return record, nil, nil
	}
	runtime.AppStorePath, runtime.HostStateRoot = record.Managed.Package, state
	runtime.gatewayTurns = s.snajpagentGatewayTurns()
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	if installed := s.config.SnajpagentNew; installed != nil {
		spec.Worker.AllowPrimarySelection = !receipt.Snajpagent.NativeDirect && receipt.Request.Team == nil && receipt.Request.Fork == nil && installed.receiptMenu(receipt) != nil
	}
	freshSelectable := spec.Worker.AllowPrimarySelection
	controller := &sessionlaunch.Controller{
		Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace},
	}
	spec, err = inspectSnajpagentNewLaunchSpec(ctx, controller, spec)
	if err != nil {
		return record, nil, err
	}
	progress, _, issuance, err := s.inspectSnajpagentNewInput(controller, spec, receipt)
	if err != nil {
		return record, nil, err
	}
	if record.State != "handed_off" && (issuance != nil || snajpagentMayHaveWorker(progress.Phase)) {
		return record, nil, sessionlaunch.ErrHeld
	}
	if options.retryID != "" && progress.Phase == sessionlaunch.Ready && !snajpagentReadyTrackingPending(receipt, progress, issuance) {
		return record, nil, sessionlaunch.ErrConflict
	}
	if options.retryID != "" && receipt.Request.Plan != nil && issuance == nil && progress.Phase != sessionlaunch.Ready {
		return record, nil, sessionlaunch.ErrHeld
	}
	if options.checkRead != nil {
		if err := options.checkRead(ctx, transition); err != nil {
			return record, nil, err
		}
	}
	if options.confirm && record.State == "handed_off" {
		if redeciding {
			if err := confirmPublication(); err != nil {
				return zero, nil, err
			}
		}
		return record, nil, nil
	}
	if issuance != nil {
		return record, nil, nil
	}
	if spec.Worker.AllowPrimarySelection != freshSelectable {
		return record, nil, sessionlaunch.ErrHeld
	}
	if s.installedSnajpagentNeedsEnrollment(receipt) && snajpagentMayHaveWorker(progress.Phase) {
		// The handed-off worker must prove the original live peer before
		// dependent admission. This retry carries no provisioning grant.
		return record, nil, nil
	}
	if runtime.managedPolicy == nil {
		return record, nil, sessionlaunch.ErrHeld
	}
	admit := func(ctx context.Context) error {
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			return err
		}
		if runtime.retainedPolicy != nil {
			return runtime.retainedPolicy(ctx, transition)
		}
		return nil
	}
	if err := s.requireSnajpagentNewAction(ctx, receipt, runtime.managedPolicy, admit); err != nil {
		return record, nil, err
	}

	if runtime.gatewayTurns != "" {
		if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, admit); err != nil {
			return record, nil, err
		}
	}
	if record.State != "handed_off" {
		if err := syncPreparationDirectory(s.creationDirectory()); err != nil {
			return record, nil, err
		}
		if err := s.requireSnajpagentNewAction(ctx, receipt, runtime.managedPolicy, admit); err != nil {
			return record, nil, err
		}
		record, err = s.finishManagedNewHandoffLocked(ctx, record)
	}
	return record, nil, err
}

// Confirm the exact original handoff under the publisher's metadata lock.
// The caller either holds destination exclusion or the live local worker's
// witness for that same exclusion. This path never adopts or repairs state.
func (s *Server) confirmManagedNewPublication(ctx context.Context, record sessionPreparation, winner *snajpagentProvisionGrant) error {
	if s.preparationUnconfirmed[record.RequestID] != "" {
		return sessionlaunch.ErrHeld
	}
	want, err := record.managedReceipt().encode()
	if err != nil {
		return err
	}
	if winner != nil && (winner.server != s || winner.receiptSHA != planDigest(string(want))) {
		return sessionlaunch.ErrConflict
	}
	digest := preparationDigest(record)
	return s.withExistingCreationMetadataContext(ctx, func() error {
		current, path, err := s.readPreparationUUID(record.RequestID)
		if err != nil {
			return err
		}
		if path == "" || preparationDigest(current) != digest {
			return sessionlaunch.ErrHeld
		}
		_, raw, err := s.readSnajpagentCreationReceipt(record.Slug)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, want) {
			return sessionlaunch.ErrConflict
		}
		if err := s.confirmObservedPreparation(filepath.Dir(path)); err != nil {
			return err
		}
		return s.syncPreparationDirectory(s.creationDirectory())
	})
}

// Only an exact retained closing room can veto the existing Retry path.
func (s *Server) managedNewRoomClosing(record sessionPreparation) bool {
	store, err := teamruntime.NewStore(s.config.UserStateRoot, record.Workspace)
	if err != nil {
		return false
	}
	roster, err := store.LoadSnajpagent(record.Slug)
	return err == nil && roster.RootCreationID == record.ReceiptID &&
		roster.SessionIncarnation == record.Managed.Identity.SessionIncarnation &&
		roster.RoomIRC != nil && roster.RoomIRC.State == "closing"
}

// A committed original input permits only completion of its existing
// creating tracking. Missing or already ready tracking offers no HTTP Retry.
func snajpagentReadyTrackingPending(receipt snajpagentCreationReceipt, progress sessionlaunch.Progress, issuance *snajpagentInitialInputIssuance) bool {
	if issuance == nil || proveSnajpagentReadyInput(receipt, progress, *issuance) != nil {
		return false
	}
	summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	return err == nil && matchesSnajpagentTracking(summary, receipt, "prepare")
}

func (s *Server) readManagedPreparation(id string) (sessionPreparation, error) {
	var zero sessionPreparation
	if !validPreparationID(id) {
		return zero, sessionlaunch.ErrConflict
	}
	record, path, err := s.readPreparationUUID(id)
	if err != nil {
		return zero, err
	}
	if path == "" {
		return zero, os.ErrNotExist
	}
	if !record.managedNew() || record.RequestID != id || record.Managed.WorkspaceName != s.config.WorkspaceName {
		return zero, sessionlaunch.ErrConflict
	}
	return record, nil
}

func (s *Server) publishManagedNewLocked(ctx context.Context, transition *os.File, record sessionPreparation, runtime snajpagentNewRuntime, discovery *managedNewDiscovery, verifyPlan func(context.Context) error) (sessionPreparation, *snajpagentProvisionGrant, error) {
	var zero sessionPreparation
	if err := s.requireSnajpagentWriter(ctx, record.Managed.Package); err != nil {
		return zero, nil, err
	}
	s.bindNewFilePolicy(&runtime, record.Managed.Package)
	if record.Snapshot.Input.Plan != nil && verifyPlan == nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	id, slug := record.RequestID, record.Slug
	pending, err := s.scanCreationReservations(ctx)
	if err != nil {
		return zero, nil, err
	}
	occupancy, err := s.readCreationOccupancyFrom(ctx, slug, nil, func(ctx context.Context, slug string) error {
		if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
			return err
		}
		if err := s.requireCurrentHostProfileFor(slug); err != nil {
			return err
		}
		return s.requireMaintenanceAdmission()
	}, pending)
	if err != nil {
		return zero, nil, err
	}
	if occupancy.State != creationFree {
		return zero, nil, errPreparationOccupied
	}
	if err := s.requireCodexSessionBackend(slug); err != nil {
		return zero, nil, err
	}
	record.Epoch = occupancy.Epoch
	if runtime.installedWeb {
		// Check the borrowed transition and exact installed action before
		// reading the provider selection that will become the frozen config.
		capability := s.snajpagentWebCapability()
		if capability == nil || capability.gateway != record.Snapshot.Input.Provider && record.Snapshot.Input.Provider != "openai" {
			return zero, nil, sessionlaunch.ErrHeld
		}
		if err := s.snajpagentWebRead(ctx, transition, false); err != nil {
			return zero, nil, err
		}
	}
	if len(record.Snapshot.Input.Attachments) != 0 {
		if s.checkSnajpagentNewUpload(ctx, record.Managed.Package) != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
		input := record.Snapshot.Input
		wire, projection, err := s.uploadStore.PreviewPreparation(ctx, id, input.UploadScope, input.RawPrompt, input.Attachments)
		if err != nil {
			return zero, nil, err
		}
		_, digest, err := snajpagentAttachmentProjection(wire, projection)
		if err != nil {
			return zero, nil, err
		}
		record.Snapshot.Goal, record.Snapshot.PrivateInputSHA256 = wire, digest
	}
	if record.Schema == managedTeamPreparationSchema {
		if !runtime.installedWeb || discovery == nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
		preset, err := s.managedNewPreset(ctx, record.Snapshot.Input)
		if err != nil {
			return zero, nil, err
		}
		team, err := freezeSnajpagentNewTeam(preset, discovery.receipt.Request.Team)
		if err != nil {
			return zero, nil, err
		}
		record.Snapshot.ManagedTeam = team
	}
	if discovery != nil && discovery.receipt.ReceiptID != "" {
		// Solo IRC names use the lead incarnation in the discovered config.
		// Keep that identity while freezing the current selection again.
		record.Managed.Identity.LeadIncarnation = discovery.receipt.Snajpagent.LeadIncarnation
	}
	config, err := s.freezeManagedPreparation(ctx, &record, runtime.Provider)
	if err != nil {
		return zero, nil, err
	}
	receipt := record.managedReceipt()
	peer, cli := managedNewCLI(ctx)
	admit := func(ctx context.Context) error {
		if cli && peer.check(ctx, record.Managed.Package) != nil {
			return sessionlaunch.ErrHeld
		}
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			return err
		}
		if err := s.requireSnajpagentWriter(ctx, record.Managed.Package); err != nil {
			return err
		}
		if runtime.retainedPolicy != nil {
			return runtime.retainedPolicy(ctx, transition)
		}
		return nil
	}
	if s.installedSnajpagentNeedsEnrollment(receipt) && s.config.SnajpagentNew.OpenSubscriptionEnrollment != nil {
		if err := s.checkSnajpagentNewActionPolicy(ctx, receipt, runtime.managedPolicy, admit); err != nil {
			return zero, nil, err
		}
	}
	pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil {
		return zero, nil, err
	}
	if pin != nil {
		defer pin.Close()
		var err error
		if runtime.installedWeb && (receipt.Snajpagent.NativeDirect || receipt.Request.Kind == "new") {
			err = s.sampleFreshManagedNewEnrollment(ctx, receipt, record.Managed.Package, runtime.managedPolicy, admit, pin)
		} else {
			err = pin.sampleValid(ctx)
		}
		if err != nil {
			return zero, nil, err
		}
	}
	if err := s.requireSnajpagentNewActionWithPin(ctx, receipt, runtime.managedPolicy, admit, pin); err != nil {
		return zero, nil, err
	}
	if len(receipt.Request.InitialInput.AttachmentIDs) == 0 {
		if _, err := s.readManagedNewWire(ctx, record); err != nil {
			return zero, nil, err
		}
	}
	if discovery == nil {
		if err := s.requireSnajpagentFirstReceiptAdmissionWithPin(ctx, transition, receipt, runtime.managedPolicy, pin); err != nil {
			return zero, nil, err
		}
	} else {
		check := s.snajpagentFirstReceiptCheck(transition, receipt, runtime.managedPolicy)
		if err := check(ctx); err != nil {
			return zero, nil, err
		}
		if discovery.receipt.ReceiptID == "" {
			discovery.receipt, discovery.config, discovery.packageRoot = receipt, config, record.Managed.Package
			return zero, nil, errManagedNewNeedsDiscovery
		}
		if discovery.err != nil {
			return zero, nil, discovery.err
		}
		if discovery.packageRoot != record.Managed.Package || discovery.config != config || discovery.receipt.DeletionHistorySHA256 != receipt.DeletionHistorySHA256 ||
			discovery.receipt.Request.PreparationDigest != receipt.Request.PreparationDigest ||
			discovery.receipt.Snajpagent.NativeDirect != receipt.Snajpagent.NativeDirect ||
			discovery.receipt.Snajpagent.PrimaryDaybreak != receipt.Snajpagent.PrimaryDaybreak ||
			discovery.receipt.Snajpagent.DaybreakPreset != receipt.Snajpagent.DaybreakPreset ||
			discovery.receipt.Snajpagent.OriginalEffortFallback != receipt.Snajpagent.OriginalEffortFallback ||
			(receipt.Request.Team != nil || receipt.Snajpagent.OriginalEffortFallback) &&
				(discovery.receipt.Snajpagent.NativeTeamFallback != receipt.Snajpagent.NativeTeamFallback ||
					discovery.receipt.Snajpagent.ConfigDigest != receipt.Snajpagent.ConfigDigest) {
			return zero, nil, sessionlaunch.ErrConflict
		}
	}
	if discovery != nil && receipt.Snajpagent.NativeDirect {
		if _, err := s.installedSnajpagentProviderConfig(discovery.receipt); err != nil {
			return zero, nil, err
		}
	}
	if runtime.gatewayTurns != "" {
		if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, admit); err != nil {
			return zero, nil, err
		}
	}
	if verifyPlan != nil {
		if err := verifyPlan(ctx); err != nil {
			return zero, nil, err
		}
	}
	if err := s.requireSnajpagentNewActionWithPin(ctx, receipt, runtime.managedPolicy, admit, pin); err != nil {
		return zero, nil, err
	}
	if receipt.Request.Team != nil && !s.snajpagentFreshNewTeamAvailable(ctx, receipt.Snajpagent, record.Managed.Package) {
		return zero, nil, sessionlaunch.ErrHeld
	}
	if err := s.publishManagedPreparationWithFiles(ctx, record, false, func() error {
		if cli && peer.check(ctx, record.Managed.Package) != nil {
			return sessionlaunch.ErrHeld
		}
		if len(receipt.Request.InitialInput.AttachmentIDs) != 0 {
			if err := s.bindManagedNewFiles(ctx, record, func(ctx context.Context) error {
				if err := admit(ctx); err != nil {
					return err
				}
				if pin != nil {
					return pin.check(ctx)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if pin != nil {
			return pin.check(ctx)
		}
		return nil
	}); err != nil {
		if errors.Is(err, os.ErrExist) {
			return zero, nil, sessionlaunch.ErrConflict
		}
		return zero, nil, err
	}
	record, err = s.readManagedPreparation(id)
	if err != nil || !record.managedReceipt().sameRequest(receipt) {
		return zero, nil, sessionlaunch.ErrConflict
	}
	if err := s.checkManagedNewReceipt(record); err != nil {
		return record, nil, err
	}
	if err := s.requireSnajpagentNewActionWithPin(ctx, receipt, runtime.managedPolicy, admit, pin); err != nil {
		return record, nil, err
	}
	if verifyPlan != nil {
		history := s.snajpagentHistoryIssuer()
		if history == nil || s.checkSnajpagentPlan(ctx, "new") != nil || history.currentHistoryGrant(ctx) == nil {
			return record, nil, sessionlaunch.ErrHeld
		}
	}
	frozen, err := receipt.encode()
	if err != nil {
		return record, nil, err
	}
	grant := &snajpagentProvisionGrant{server: s, receiptSHA: planDigest(string(frozen))}

	record, err = s.finishManagedNewHandoffLocked(ctx, record)
	if err != nil {
		return record, nil, err
	}
	return record, grant, nil
}

func (s *Server) freezeManagedPreparation(ctx context.Context, record *sessionPreparation, config providerconfig.Config) (providerconfig.Config, error) {
	input := record.Snapshot.Input
	fullTeam := record.Snapshot.ManagedTeam != nil
	fullTeamGoals := fullTeam && s.snajpagentGoalLaunchQualified() && s.config.SnajpagentNew.checkNativeTeamGoals(ctx) == nil
	if fullTeam && input.AutomaticGoals != nil && *input.AutomaticGoals &&
		(!fullTeamGoals || !s.snajpagentAutomaticGoalsSupported(ctx)) {
		return config, sessionlaunch.ErrConflict
	}
	profile := providerconfig.Gateway
	installed := s.config.SnajpagentNew
	identity := s.freshSnajpagentProviderIdentity(input)
	direct := identity.NativeDirect
	if input.Provider == "openai" {
		profile = providerconfig.Subscription
	}
	if installed != nil {
		if installed.CheckAuthority == nil || installed.CheckAuthority(ctx) != nil {
			return config, sessionlaunch.ErrHeld
		}
		var err error
		if direct {
			config, err = s.managedNewProviderSelection(ctx, input)
		} else {
			config, err = s.installedSnajpagentSelection(snajpagentNewRequest{
				HostProvider: input.Provider, Profile: profile, Model: input.Model.Value, Effort: input.Effort.Value,
			})
		}
		if err != nil {
			return config, err
		}
	}
	if config.Primary != (providerconfig.Selection{Profile: profile, Model: providerconfig.Model{ID: input.Model.Value, Effort: input.Effort.Value}}) || config.Fallback != nil {
		return config, sessionlaunch.ErrHeld
	}
	var menu *providerconfig.LaunchMenu
	if installed != nil {
		menu = installed.providerMenu(identity)
		if !direct && menu != nil {
			if err := installed.checkSelectionMenu(ctx, identity); err != nil {
				return config, err
			}
		}
	}
	var random [112]byte
	if _, err := rand.Read(random[:]); err != nil {
		return config, err
	}
	var nativeRequests [3]string
	for i := range nativeRequests {
		generated, err := uuid.NewRandom()
		if err != nil {
			return config, err
		}
		nativeRequests[i] = generated.String()
	}
	identity.BackendContract = 1
	identity.SessionIncarnation = hex.EncodeToString(random[32:64])
	identity.LeadIncarnation = record.Managed.Identity.LeadIncarnation
	if identity.LeadIncarnation == "" {
		identity.LeadIncarnation = hex.EncodeToString(random[64:96])
	}
	identity.HostInstanceID, identity.HostRequestID, identity.WorkerRequestID = nativeRequests[0], nativeRequests[1], nativeRequests[2]
	identity.GoalPolicyV1 = fullTeamGoals || !fullTeam && s.snajpagentGoalLaunchQualified()
	if s.snajpagentTeamPackageAvailable() {
		if err := s.config.SnajpagentNew.CheckTeam(ctx); err != nil {
			return config, err
		}
		identity.IRCControlVersion = 1
	}
	if direct && identity.IRCControlVersion != 1 {
		return config, sessionlaunch.ErrHeld
	}
	if fullTeam {
		preset := record.Snapshot.ManagedTeam.Preset
		if identity.IRCControlVersion != 1 ||
			direct && !snajpagentDirectMenuAllowsPreset(menu, preset) ||
			!direct && (menu != nil && (installed.CheckNativeTeamFallback == nil ||
				installed.CheckNativeTeamFallback(ctx) != nil) ||
				!snajpagentFullMenuAllowsPreset(menu, input.Provider, preset)) {
			return config, sessionlaunch.ErrHeld
		}
		identity.IRCControlVersion = 2
		identity.NativeTeamFallback = !direct && menu != nil
		if identity.authBound() && menu != nil && installed.CheckFixedPrimarySelection != nil {
			qualified, err := installed.CheckFixedPrimarySelection(ctx, record.Managed.Package)
			if err != nil {
				return config, sessionlaunch.ErrHeld
			}
			identity.FixedPrimarySelection = qualified
		}
	}
	ini, err := prepareSnajpagentLeadConfig(config, identity, menu)
	if err != nil {
		return config, err
	}
	identity.ConfigDigest = planDigest(string(ini))
	record.ReceiptID, record.Managed.Profile = hex.EncodeToString(random[:32]), profile
	record.Managed.OperationID = hex.EncodeToString(random[96:])
	record.Managed.Identity = identity
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	return config, validatePreparation(*record, s.config.Workspace)
}

// Keep both first links under their existing metadata flock. A clean
// capacity loss reserves neither UUID nor destination. Interruption after
// the first link leaves the original reservation in its ordinary held state.
func (s *Server) publishManagedPreparation(ctx context.Context, record sessionPreparation) error {
	return s.publishManagedPreparationWithFiles(ctx, record, false, nil)
}

func (s *Server) publishManagedPreparationWithFiles(ctx context.Context, record sessionPreparation, resume bool, bind func() error) error {
	return s.withExistingCreationMetadataContext(ctx, func() error {
		current, path, err := s.readPreparationUUID(record.RequestID)
		if err != nil {
			return err
		}
		if !resume && path != "" {
			return os.ErrExist
		}
		if resume && (path == "" || !sameCreationReservation(current, record) || current.State != "running" || current.Phase != "reserving") {
			return sessionlaunch.ErrConflict
		}
		if !record.managedNew() || validateManagedNewPreparation(record) != nil {
			return sessionlaunch.ErrConflict
		}
		data, err := record.managedReceipt().encode()
		if err != nil {
			return err
		}
		if err := s.requireSnajpagentReceiptSlotLocked(record.Slug); err != nil {
			return err
		}
		if !resume {
			if err := s.savePreparationMetadataLockedContext(ctx, record); err != nil {
				return err
			}
		}
		if bind != nil {
			if err := bind(); err != nil {
				return err
			}
		}
		return s.linkSnajpagentCreationReceiptLocked(record.Slug, data)
	})
}

func (s *Server) readManagedNewWire(ctx context.Context, record sessionPreparation) (string, error) {
	if s.uploadStore == nil {
		return "", sessionlaunch.ErrHeld
	}
	input := record.Snapshot.Input
	claim, err := s.uploadStore.ReadPreparationClaim(ctx, uploads.PreparationClaim{
		RequestID: record.RequestID, ScopeID: input.UploadScope, Slug: record.Slug, Epoch: record.Epoch,
		OriginalText: input.RawPrompt, Wire: record.Snapshot.Goal, FileIDs: input.Attachments,
	})
	return claim.Wire, err
}

func (s *Server) checkManagedNewReceipt(record sessionPreparation) error {
	_, raw, err := s.readSnajpagentCreationReceipt(record.Slug)
	if err != nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	want, err := record.managedReceipt().encode()
	if err != nil || !bytes.Equal(raw, want) {
		return sessionlaunch.ErrConflict
	}
	return nil
}

func (s *Server) finishManagedNewHandoffLocked(ctx context.Context, record sessionPreparation) (sessionPreparation, error) {
	record.State, record.Phase = "handed_off", "initializing"
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if s.foreignPreparations[record.RequestID] {
		return record, creationIdentityHeld
	}
	return record, s.withExistingCreationMetadataContext(ctx, func() error { return s.savePreparationMetadataLockedContext(ctx, record) })
}

// Status never repairs evidence or contacts host/native processes. Its Ready
// projection records completion of the original operation, not current liveness.
func (s *Server) inspectManagedNew(ctx context.Context, id, receiptID string, runtime snajpagentNewRuntime) (preparationStatus, error) {
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return preparationStatus{}, err
	}
	defer unlock()
	return s.inspectManagedNewLocked(ctx, transition, id, receiptID, runtime)
}

func (s *Server) inspectManagedNewLocked(ctx context.Context, transition *os.File, id, receiptID string, runtime snajpagentNewRuntime) (preparationStatus, error) {
	if err := s.requireSnajpagentRetainedAuthority(ctx, transition); err != nil {
		return preparationStatus{}, err
	}
	record, err := s.readManagedPreparation(id)
	if err != nil || record.ReceiptID != receiptID {
		return preparationStatus{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	_, state := s.managedNewRuntimeScope(runtime)
	app := record.Managed.Package
	if state != record.Managed.HostStateRoot {
		return managedNewStatus(record, "paused", sessionlaunch.ErrConflict), sessionlaunch.ErrConflict
	}
	if err := s.requireSnajpagentWriter(ctx, app); err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	if record.State != "handed_off" {
		return managedNewStatus(record, "paused", nil), nil
	}
	receipt := record.managedReceipt()
	if err := s.checkManagedNewReceipt(record); err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	if epoch, err := session.CompletedRemovalHistory(record.Workspace, record.Slug, s.config.UserStateRoot); err != nil || epoch != record.Epoch {
		return managedNewStatus(record, "gone", err), nil
	}
	if owner, err := session.PendingLifecycle(record.Workspace, record.Slug); err != nil || owner != "" {
		return managedNewStatus(record, "paused", sessionlaunch.ErrHeld), sessionlaunch.ErrHeld
	}
	if err := session.RequireNoPendingRemoval(record.Workspace, record.Slug, s.config.UserStateRoot); err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	if receipt.Request.Team != nil && snajpagentNewTeamLeadTracked(receipt) {
		config := s.snajpagentTeamConfig(record.Slug)
		if err := s.inspectSnajpagentIRCRoom(ctx, config, receipt.Request.Team); err != nil {
			status := managedNewStatus(record, "paused", nil)
			status.Detail = "room-startup"
			return status, nil
		}
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			return managedNewStatus(record, "paused", err), err
		}
		return managedNewStatus(record, "ready", nil), nil
	}
	runtime.AppStorePath, runtime.HostStateRoot = app, state
	runtime.gatewayTurns = s.snajpagentGatewayTurns()
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	controller := sessionlaunch.Controller{Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}}
	spec, err = inspectSnajpagentNewLaunchSpec(ctx, &controller, spec)
	if err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	progress, err := controller.Inspect(spec)
	if errors.Is(err, os.ErrNotExist) {
		return managedNewStatus(record, "paused", nil), nil
	}
	if err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	if progress.Phase != sessionlaunch.Ready {
		status := managedNewStatus(record, "paused", nil)
		status.Detail = string(progress.Phase)
		return status, nil
	}
	if err := s.proveSnajpagentReadyInput(receipt, progress); err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	summary, err := session.FindSnajpagentTracking(record.Workspace, record.Slug)
	if errors.Is(err, os.ErrNotExist) || (err == nil && matchesSnajpagentTracking(summary, receipt, "prepare")) {
		return managedNewStatus(record, "paused", nil), nil
	}
	if err != nil || !matchesSnajpagentTracking(summary, receipt, "ready") {
		return managedNewStatus(record, "paused", sessionlaunch.ErrConflict), sessionlaunch.ErrConflict
	}
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return managedNewStatus(record, "paused", err), err
	}
	return managedNewStatus(record, "ready", nil), nil
}

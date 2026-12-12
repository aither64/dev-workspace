package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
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

	// No preparation/destination lock remains. The tracked driver takes its
	// own admission and sees only the one-use grant of a fresh publication.
	runtime.provision = grant
	runtime.Render = func(ctx context.Context, receipt snajpagentCreationReceipt) (string, error) {
		if !receipt.sameRequest(record.managedReceipt()) {
			return "", sessionlaunch.ErrConflict
		}
		return s.readManagedNewWire(ctx, record)
	}
	if progress, err := s.runTrackedSnajpagentNew(ctx, record.managedReceipt(), runtime); err != nil {
		status := managedNewStatus(record, "paused", err)
		status.Detail = string(progress.Phase)
		return status, err
	}
	return s.inspectManagedNew(ctx, id, record.ReceiptID, runtime)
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

func (s *Server) handoffManagedNew(ctx context.Context, id string, input preparationInput, runtime snajpagentNewRuntime) (sessionPreparation, *snajpagentProvisionGrant, error) {
	var zero sessionPreparation
	wire, plain := managedNewPlainText(input)
	slug, err := creationDestination(input.CustomName, input.Date)
	if err != nil || !plain || !validPreparationID(id) || runtime.managedPolicy == nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return zero, nil, err
	}
	defer unlock()
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return zero, nil, err
	}
	defer s.uploadCreationMu.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.closing {
		return zero, nil, sessionlaunch.ErrHeld
	}
	creation, err := session.LockCreation(s.config.AuthorityDir, slug)
	if err != nil {
		return zero, nil, err
	}
	defer creation.Close()
	destination, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		return zero, nil, err
	}
	defer destination.Close()
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return zero, nil, err
	}
	if err := s.requireCurrentHostProfile(); err != nil {
		return zero, nil, err
	}
	if err := s.requireMaintenanceAdmission(); err != nil {
		return zero, nil, err
	}
	app, state := s.managedNewRuntimeScope(runtime)
	if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != app || app != s.config.PackageRoot {
		return zero, nil, sessionlaunch.ErrHeld
	}
	digest := versionedPreparationDigest(input, managedNewPreparationSchema)
	record, err := s.readManagedPreparation(id)
	if errors.Is(err, os.ErrNotExist) {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		return s.publishManagedNewLocked(ctx, transition, sessionPreparation{
			Schema: managedNewPreparationSchema, InputVersion: managedNewPreparationSchema, Workspace: s.config.Workspace,
			RequestID: id, InputDigest: digest, Attempt: 1, State: "running", Phase: "reserving", StartedAt: now, UpdatedAt: now,
			Base: input.CustomName, NamingOutcome: "custom", Slug: slug, Snapshot: &preparationSnapshot{Input: input, Goal: wire},
			Managed: &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: app, HostStateRoot: state},
		}, runtime)
	}
	if err != nil {
		return zero, nil, err
	}
	if record.Slug != slug || record.InputDigest != digest || record.Managed.Package != app || record.Managed.HostStateRoot != state {
		return zero, nil, sessionlaunch.ErrConflict
	}
	s.preparations[id] = record
	receipt := record.managedReceipt()
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return record, nil, err
	}
	if err := s.checkManagedNewReceipt(record); err != nil {
		// A future recovery operation may prove the first receipt absent and
		// publish only that exact metadata under these locks. Recovery must
		// carry no authority to write runtime config or register its GC root.
		return record, nil, err
	}
	if record.State != "handed_off" {
		if err := syncPreparationDirectory(s.creationDirectory()); err != nil {
			return record, nil, err
		}
		record, err = s.finishManagedNewHandoffLocked(record)
	}
	return record, nil, err
}

func (s *Server) readManagedPreparation(id string) (sessionPreparation, error) {
	var zero sessionPreparation
	if !validPreparationID(id) {
		return zero, sessionlaunch.ErrConflict
	}
	directory := s.preparationDirectory(false)
	if err := privatePreparationDirectory(directory); err != nil {
		return zero, err
	}
	record, err := readPreparation(s.preparationPath(id, false), s.config.Workspace)
	if err != nil {
		return zero, err
	}
	if !record.managedNew() || record.RequestID != id || record.Managed.WorkspaceName != s.config.WorkspaceName {
		return zero, sessionlaunch.ErrConflict
	}
	return record, nil
}

func (s *Server) publishManagedNewLocked(ctx context.Context, transition *os.File, record sessionPreparation, runtime snajpagentNewRuntime) (sessionPreparation, *snajpagentProvisionGrant, error) {
	var zero sessionPreparation
	id, slug := record.RequestID, record.Slug
	if _, exists := s.preparations[id]; exists {
		return zero, nil, sessionlaunch.ErrConflict
	}
	if _, err := os.Lstat(s.preparationPath(id, true)); !errors.Is(err, os.ErrNotExist) {
		return zero, nil, sessionlaunch.ErrConflict
	}
	if err := s.preparationCapacity(); err != nil {
		return zero, nil, err
	}
	pending, err := readPreparationDirectories(ctx, s.operationStore.directory, s.config.Workspace, []bool{false})
	if err != nil {
		return zero, nil, err
	}
	if len(pending) >= maxUnfinishedPreparations {
		return zero, nil, sessionlaunch.ErrHeld
	}
	for _, current := range pending {
		if current.State != "terminal" && current.Slug == slug {
			return zero, nil, errPreparationOccupied
		}
	}
	occupied, err := s.destinationOccupiedLocked(slug, "")
	if err != nil {
		return zero, nil, err
	}
	if occupied {
		return zero, nil, errPreparationOccupied
	}
	if err := s.requireCodexSessionBackend(slug); err != nil {
		return zero, nil, err
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		return zero, nil, err
	}
	record.Epoch = epoch
	if err := s.freezeManagedPreparation(ctx, &record, runtime.Provider); err != nil {
		return zero, nil, err
	}
	receipt := record.managedReceipt()
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return zero, nil, err
	}
	if err := runtime.managedPolicy(ctx, receipt); err != nil {
		return zero, nil, errors.Join(sessionlaunch.ErrHeld, err)
	}
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return zero, nil, err
	}
	if err := s.publishManagedPreparation(record); err != nil {
		if errors.Is(err, os.ErrExist) {
			return zero, nil, sessionlaunch.ErrConflict
		}
		return zero, nil, err
	}
	record, err = s.readManagedPreparation(id)
	if err != nil || !record.managedReceipt().sameRequest(receipt) {
		return zero, nil, sessionlaunch.ErrConflict
	}
	s.preparations[id] = record
	// Text-only Claim/Bind have no durable catalog entry. Use the original
	// claim reader to verify normalization, with no catalog write or remake.
	if _, err := s.readManagedNewWire(ctx, record); err != nil {
		return record, nil, err
	}
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return record, nil, err
	}
	_, grant, err := s.acceptSnajpagentReceiptLocked(ctx, transition, receipt)
	if err != nil {
		return record, nil, err
	}
	if err := s.checkManagedNewReceipt(record); err != nil {
		return record, nil, err
	}
	record, err = s.finishManagedNewHandoffLocked(record)
	if err != nil {
		return record, nil, err
	}
	return record, grant, nil
}

func (s *Server) freezeManagedPreparation(ctx context.Context, record *sessionPreparation, config providerconfig.Config) error {
	input := record.Snapshot.Input
	profile := providerconfig.Gateway
	if input.Provider == "openai" {
		profile = providerconfig.Subscription
	}
	if installed := s.config.SnajpagentNew; installed != nil {
		if installed.CheckAuthority == nil || installed.CheckAuthority(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		var err error
		config, err = s.authorizeInstalledSnajpagentSelection(ctx, snajpagentNewRequest{
			HostProvider: input.Provider, Profile: profile, Model: input.Model.Value, Effort: input.Effort.Value,
		})
		if err != nil {
			return err
		}
	}
	if config.Primary != (providerconfig.Selection{Profile: profile, Model: providerconfig.Model{ID: input.Model.Value, Effort: input.Effort.Value}}) || config.Fallback != nil {
		return sessionlaunch.ErrHeld
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		return err
	}
	var random [112]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	var nativeRequests [3]string
	for i := range nativeRequests {
		generated, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		nativeRequests[i] = generated.String()
	}
	record.ReceiptID, record.Managed.Profile = hex.EncodeToString(random[:32]), profile
	record.Managed.OperationID = hex.EncodeToString(random[96:])
	record.Managed.Identity = snajpagentCreationIdentity{
		BackendContract: 1, SessionIncarnation: hex.EncodeToString(random[32:64]), LeadIncarnation: hex.EncodeToString(random[64:96]),
		HostInstanceID: nativeRequests[0], HostRequestID: nativeRequests[1], WorkerRequestID: nativeRequests[2], ConfigDigest: planDigest(string(prepared.INI)),
	}
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	return validatePreparation(*record, s.config.Workspace)
}

func (s *Server) publishManagedPreparation(record sessionPreparation) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(data) > maxPreparationBytes {
		return sessionlaunch.ErrHeld
	}
	if err := os.MkdirAll(s.preparationDirectory(false), 0700); err != nil {
		return err
	}
	if err := syncPreparationDirectory(s.operationStore.directory); err != nil {
		return err
	}
	// Both competing portal processes target the same request filename,
	// even if a different intended slug put them under different locks.
	return publishSnajpagentPrivateFile(s.preparationPath(record.RequestID, false), data)
}

func (s *Server) readManagedNewWire(ctx context.Context, record sessionPreparation) (string, error) {
	if s.uploadStore == nil {
		return "", sessionlaunch.ErrHeld
	}
	input := record.Snapshot.Input
	claim, err := s.uploadStore.ReadPreparationClaim(ctx, uploads.PreparationClaim{
		RequestID: record.RequestID, Slug: record.Slug, Epoch: record.Epoch,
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

func (s *Server) finishManagedNewHandoffLocked(record sessionPreparation) (sessionPreparation, error) {
	record.State, record.Phase = "handed_off", "initializing"
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return record, s.savePreparation(record)
}

// Status never repairs evidence or contacts host/native processes. Its Ready
// projection records completion of the original operation, not current liveness.
func (s *Server) inspectManagedNew(ctx context.Context, id, receiptID string, runtime snajpagentNewRuntime) (preparationStatus, error) {
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return preparationStatus{}, err
	}
	defer unlock()
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return preparationStatus{}, err
	}
	if err := s.requireCurrentHostProfile(); err != nil {
		return preparationStatus{}, err
	}
	record, err := s.readManagedPreparation(id)
	if err != nil || record.ReceiptID != receiptID {
		return preparationStatus{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	app, state := s.managedNewRuntimeScope(runtime)
	if app != record.Managed.Package || state != record.Managed.HostStateRoot {
		return managedNewStatus(record, "paused", sessionlaunch.ErrConflict), sessionlaunch.ErrConflict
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
	runtime.AppStorePath, runtime.HostStateRoot = app, state
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	controller := sessionlaunch.Controller{Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}}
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
	return managedNewStatus(record, "ready", nil), nil
}

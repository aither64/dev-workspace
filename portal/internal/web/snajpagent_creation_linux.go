package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// snajpagentPreparedNew is supplied by the already-authorized preparation
// owner. The projection explicitly selects snajpagent. Wire is the actual
// post-render input from the accepted input owner, independent of the raw
// prompt and attachment IDs. The public New parser does not produce this.
type snajpagentPreparedNew struct {
	Preparation   sessionPreparation
	AutomaticGoal bool
	Wire          string
}

func (p snajpagentPreparedNew) matches(receipt snajpagentCreationReceipt) bool {
	record, request := p.Preparation, receipt.Request
	if record.Snapshot == nil || record.Handoff != nil || record.Workspace != receipt.Workspace ||
		record.RequestID != request.PreparationID || record.ReceiptID != receipt.ReceiptID ||
		record.Slug != request.Slug || record.Epoch != receipt.DeletionHistorySHA256 ||
		record.State != "running" || record.Phase != "reserving" ||
		record.InputDigest != versionedPreparationDigest(record.Snapshot.Input, record.InputVersion) ||
		record.SnapshotDigest != preparationDigest(record.Snapshot) || record.SnapshotDigest != request.PreparationDigest ||
		!validCreationRequestText(record.Snapshot.Goal, session.MaxMessageBytes) ||
		!validCreationRequestText(p.Wire, session.MaxMessageBytes) || planDigest(p.Wire) != request.InitialInput.WireSHA256 {
		return false
	}
	input := record.Snapshot.Input
	base, err := creationDestination("session", input.Date)
	if err != nil || !strings.HasPrefix(request.Slug, strings.TrimSuffix(base, "session")) {
		return false
	}
	if input.CustomName != "" {
		slug, err := creationDestination(input.CustomName, input.Date)
		if err != nil || slug != request.Slug {
			return false
		}
	}
	return input.Backend == snajpagentNewBackend && input.PiProviderDigest == "" && record.Snapshot.Pi == nil &&
		record.Snapshot.Preset == nil && input.Team == (preparationValue{}) && input.Catalog == (preparationValue{}) &&
		(len(input.Attachments) == 0 || queueClientMessageIDPattern.MatchString(input.UploadScope)) &&
		input.Sensitive == request.Sensitive && reflect.DeepEqual(input.BrowserNotificationsEnabled, request.BrowserNotificationsEnabled) &&
		input.Provider == request.preparedProvider() && input.Daybreak == receipt.Snajpagent.PrimaryDaybreak && input.Model.Present && input.Model.Value == request.Model &&
		input.Effort.Present && input.Effort.Value == request.Effort && p.AutomaticGoal == request.AutomaticGoal &&
		normalizedCreationGoal(input.RawPrompt) == request.InitialInput.Text && slices.Equal(input.Attachments, request.InitialInput.AttachmentIDs)
}

// acceptSnajpagentCreation is an internal handoff only. The caller owns the
// existing New preparation authorization, visibility and input claim. The
// private receipt becomes the immutable continuation owner before launch.
func (s *Server) acceptSnajpagentCreation(ctx context.Context, prepared snajpagentPreparedNew, receipt snajpagentCreationReceipt) (snajpagentCreationReceipt, error) {
	accepted, _, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
	return accepted, err
}

// Only a certain, exclusive publication supplies this process-local grant.
// The worker consumes it under the same transition and destination admission,
// after reopening the exact receipt. A cold adoption has no grant to replay.
type snajpagentProvisionGrant struct {
	server     *Server
	receiptSHA string
	used       atomic.Bool

	// The worker clears this before releasing its destination locks. A
	// passive confirmation can hold the mutex for one bounded observation.
	handoffMu     sync.Mutex
	handoffActive bool
}

func (g *snajpagentProvisionGrant) claim(s *Server, receiptSHA string) bool {
	return g != nil && g.server == s && g.receiptSHA == receiptSHA && g.used.CompareAndSwap(false, true)
}

func (s *Server) acceptSnajpagentCreationWithProvision(ctx context.Context, prepared snajpagentPreparedNew, receipt snajpagentCreationReceipt) (snajpagentCreationReceipt, *snajpagentProvisionGrant, error) {
	var accepted snajpagentCreationReceipt
	var grant *snajpagentProvisionGrant
	slug := receipt.Request.Slug
	if err := receipt.validate(s.config.WorkspaceName, s.config.Workspace, slug); err != nil {
		return accepted, nil, err
	}
	if !prepared.matches(receipt) {
		return accepted, nil, sessionlaunch.ErrConflict
	}
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return accepted, nil, err
	}
	defer unlock()
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return accepted, nil, err
	}
	defer s.uploadCreationMu.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.closing {
		return accepted, nil, sessionlaunch.ErrHeld
	}
	err = s.withSnajpagentDestination(ctx, transition, receipt, func() error {
		var err error
		accepted, grant, err = s.acceptSnajpagentReceiptLocked(ctx, transition, receipt, nil)
		return err
	})
	return accepted, grant, err
}

// Caller holds transition, preparation and both destination locks.
func (s *Server) acceptSnajpagentReceiptLocked(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt, expected *sessionPreparation) (snajpagentCreationReceipt, *snajpagentProvisionGrant, error) {
	return s.acceptSnajpagentReceiptLockedPolicy(ctx, transition, receipt, expected, nil)
}

func (s *Server) acceptSnajpagentReceiptLockedPolicy(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt,
	expected *sessionPreparation, policy func(context.Context, snajpagentCreationReceipt) error,
) (snajpagentCreationReceipt, *snajpagentProvisionGrant, error) {
	var zero snajpagentCreationReceipt
	slug := receipt.Request.Slug
	readExisting := func() (snajpagentCreationReceipt, []byte, error) {
		prior, data, err := s.readSnajpagentCreationReceipt(slug)
		if err != nil {
			return zero, nil, err
		}
		if !prior.sameRequest(receipt) {
			return zero, nil, sessionlaunch.ErrConflict
		}
		// Confirm durability even if the previous publisher lost its reply.
		return prior, data, syncPreparationDirectory(s.creationDirectory())
	}
	occupancy, err := s.readCreationOccupancy(ctx, slug, expected, func(ctx context.Context, _ string) error {
		return s.requireSnajpagentCreationAdmission(ctx, transition, receipt)
	})
	if err != nil {
		return zero, nil, err
	}
	if occupancy.ManagedReceipt != nil {
		accepted, _, err := readExisting()
		return accepted, nil, err
	}
	if (expected == nil && occupancy.State != creationFree) || (expected != nil && occupancy.State != creationSameReservation) {
		return zero, nil, errPreparationOccupied
	}
	if err := s.requireSnajpagentFirstReceiptAdmission(ctx, transition, receipt, policy); err != nil {
		return zero, nil, err
	}
	if err := s.publishSnajpagentCreationReceipt(receipt); err != nil {
		if errors.Is(err, os.ErrExist) {
			accepted, _, err := readExisting()
			return accepted, nil, err
		}
		return zero, nil, err
	}
	accepted, raw, err := readExisting()
	if err != nil {
		return zero, nil, err
	}
	frozen, err := receipt.encode()
	if err != nil || !bytes.Equal(raw, frozen) {
		return zero, nil, sessionlaunch.ErrConflict
	}
	return accepted, &snajpagentProvisionGrant{server: s, receiptSHA: planDigest(string(raw))}, nil
}

func (s *Server) requireSnajpagentFirstReceiptAdmission(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error) error {
	return s.requireSnajpagentFirstReceiptAdmissionWithPin(ctx, transition, receipt, policy, nil)
}

func (s *Server) requireSnajpagentFirstReceiptAdmissionWithPin(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error, pin *SnajpagentEnrollmentPin) error {
	check := s.snajpagentFirstReceiptCheck(transition, receipt, policy)
	if err := check(ctx); err != nil {
		return err
	}
	if s.config.SnajpagentNew != nil {
		_, err := s.authorizeInstalledSnajpagentProviderWithPin(ctx, receipt, check, pin)
		return err
	}
	return nil
}

func (s *Server) snajpagentFirstReceiptCheck(transition *os.File, receipt snajpagentCreationReceipt, policy func(context.Context, snajpagentCreationReceipt) error) func(context.Context) error {
	slug := receipt.Request.Slug
	return func(ctx context.Context) error {
		return s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, func(ctx context.Context) error {
			if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
				return err
			}
			if err := s.requireProviderAdmission(slug); err != nil {
				return err
			}
			return s.requireCodexSessionBackend(slug)
		})
	}
}

func (s *Server) publishSnajpagentCreationReceipt(receipt snajpagentCreationReceipt) error {
	data, err := receipt.encode()
	if err != nil {
		return err
	}
	return s.withCreationMetadata(func() error {
		if err := s.requireSnajpagentReceiptSlotLocked(receipt.Request.Slug); err != nil {
			return err
		}
		return s.linkSnajpagentCreationReceiptLocked(receipt.Request.Slug, data)
	})
}

func (s *Server) requireSnajpagentReceiptSlotLocked(slug string) error {
	if _, err := os.Lstat(s.creationPath(slug)); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.requireCreationCapacityLocked()
}

func (s *Server) linkSnajpagentCreationReceiptLocked(slug string, data []byte) error {
	if err := os.MkdirAll(s.creationDirectory(), 0700); err != nil {
		return err
	}
	if err := syncPreparationDirectory(s.operationStore.directory); err != nil {
		return err
	}
	return publishSnajpagentPrivateFile(s.creationPath(slug), data)
}

func publishSnajpagentPrivateFile(path string, data []byte) error {
	return publishSnajpagentPrivateFileWithSync(path, data, syncPreparationDirectory)
}

func publishSnajpagentPrivateFileWithSync(path string, data []byte, syncDirectory func(string) error) error {
	directory := filepath.Dir(path)
	if err := privatePreparationDirectory(directory); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".creation-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	// Link publishes the complete private file without replacing an owner.
	// A replay after uncertain directory durability reopens the existing path.
	if err := os.Link(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(directory)
}

func (s *Server) acquireSnajpagentCreationTransition(ctx context.Context) (*os.File, func(), error) {
	if !s.config.EnableInternalSnajpagentCreation || s.config.TransitionLock == "" ||
		s.config.AuthorityDir == "" || s.config.UserStateRoot == "" {
		return nil, nil, sessionlaunch.ErrHeld
	}
	if err := s.requireCreationWriter(); err != nil {
		return nil, nil, err
	}
	return s.acquireTransitionContext(ctx, unix.LOCK_SH)
}

func (s *Server) withSnajpagentDestination(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt, operation func() error) error {
	return s.withSnajpagentDestinationLocks(ctx, transition, receipt, func(_, _ *session.RuntimeLock) error { return operation() })
}

func (s *Server) withSnajpagentDestinationLocks(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt, operation func(*session.RuntimeLock, *session.RuntimeLock) error) error {
	slug := receipt.Request.Slug
	creation, err := session.LockCreation(s.config.AuthorityDir, slug)
	if err != nil {
		return err
	}
	defer creation.Close()
	runtime, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		return err
	}
	defer runtime.Close()
	if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
		return err
	}
	return operation(creation, runtime)
}

// The exact workspace and package fence applies to passive issued work
// independently of the Codex provider catalog or operation state.
func (s *Server) requireSnajpagentRetainedAuthority(ctx context.Context, transition *os.File) error {
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return err
	}
	if err := s.requireCurrentHostProfileIdentity(); err != nil {
		return err
	}
	if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != s.config.PackageRoot {
		return sessionlaunch.ErrHeld
	}
	if installed := s.config.SnajpagentNew; installed != nil {
		if installed.CheckAuthority == nil || installed.CheckAuthority(ctx) != nil {
			return fmt.Errorf("%w: installed snajpagent New authority changed", sessionlaunch.ErrHeld)
		}
	}
	if err := s.requireMaintenanceAdmission(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Server) requireSnajpagentCreationAdmission(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt) error {
	slug := receipt.Request.Slug
	if err := s.requireSnajpagentRetainedAuthority(ctx, transition); err != nil {
		return err
	}
	if owner, err := session.PendingLifecycle(receipt.Workspace, slug); err != nil || owner != "" {
		return fmt.Errorf("%w: destination has unresolved lifecycle state", sessionlaunch.ErrHeld)
	}
	if err := session.RequireNoPendingRemoval(receipt.Workspace, slug, s.config.UserStateRoot); err != nil {
		return err
	}
	epoch, err := session.CompletedRemovalHistory(receipt.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		return err
	}
	if epoch != receipt.DeletionHistorySHA256 {
		return sessionlaunch.ErrConflict
	}
	return nil
}

func (s *Server) snajpagentPairedWriter(app string) *SnajpagentPairedWriter {
	installed := s.config.SnajpagentNew
	if installed == nil || app == "" || app == s.config.PackageRoot {
		return nil
	}
	if pair := installed.primaryPairedWriter(app); pair != nil {
		return pair
	}
	if installed.RetainedPairedWriter != nil && installed.RetainedPairedWriter.PackageRoot == app {
		return installed.RetainedPairedWriter
	}
	return nil
}

func (installed *SnajpagentNewServices) primaryPairedWriter(app string) *SnajpagentPairedWriter {
	if installed == nil || app == "" {
		return nil
	}
	for _, pair := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.PreviousPrimaryWriter, installed.SavedPrimaryWriter, installed.SavedNWriter, installed.SavedRWriter, installed.UpdateWriter} {
		if pair != nil && pair.PackageRoot == app {
			return pair
		}
	}
	for _, pair := range installed.SavedOrdinaryWriters {
		if pair != nil && pair.PackageRoot == app {
			return pair
		}
	}
	return nil
}

// CanBindUpdateWriter keeps a distinct target from shadowing an existing owner.
func (installed *SnajpagentNewServices) CanBindUpdateWriter(app string) bool {
	return installed != nil && app != "" && installed.UpdateWriter == nil &&
		installed.primaryPairedWriter(app) == nil &&
		(installed.RetainedPairedWriter == nil || installed.RetainedPairedWriter.PackageRoot != app)
}

func (installed *SnajpagentNewServices) isPrimaryPairedWriter(app string) bool {
	return installed.primaryPairedWriter(app) != nil
}

// The caller obtains app from the locked reservation or verified custody.
// The paired serving grant cannot stand in for that source.
func (s *Server) requireSnajpagentWriter(ctx context.Context, app string) error {
	if app == s.config.PackageRoot {
		return ctx.Err()
	}
	pair := s.snajpagentPairedWriter(app)
	if pair == nil || pair.Check == nil {
		return sessionlaunch.ErrHeld
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	checkErr := pair.Check(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if checkErr != nil {
		return sessionlaunch.ErrHeld
	}
	return nil
}

// The managed archive launcher still resolves the particular writer under
// the lifecycle locks. Here we only qualify its installed routing entry.
func (s *Server) snajpagentArchiveCommand(ctx context.Context) (string, error) {
	app := s.config.PackageRoot
	if installed := s.config.SnajpagentNew; installed != nil && installed.PairedWriter != nil {
		app = installed.PairedWriter.PackageRoot
	}
	if err := s.requireSnajpagentWriter(ctx, app); err != nil {
		return "", err
	}
	return filepath.Join(app, "bin", "dev-session"), nil
}

// matchesSnajpagentSpec binds the launch controller's projection to the receipt.
// The trusted caller still provisions and verifies the exact package root and
// private instance directories used by every attempt.
func matchesSnajpagentSpec(receipt snajpagentCreationReceipt, spec sessionlaunch.Spec) bool {
	identity, descriptor, worker := receipt.Snajpagent, spec.Descriptor, spec.Worker
	if f := receipt.Request.WholeFork; f != nil {
		if len(f.Roles) == 0 || descriptor.AppStorePath != f.DestinationApp || worker.ForkRole != f.Roles[0].Ref || !worker.ValidForkRole() {
			return false
		}
	} else if !worker.ForkRole.IsZero() {
		return false
	}
	return spec.ReceiptID == receipt.ReceiptID && spec.LeadIncarnation == identity.LeadIncarnation &&
		spec.InitialOperationID == receipt.operationID() &&
		descriptor.Workspace == receipt.Workspace && descriptor.Slug == receipt.Request.Slug &&
		descriptor.Incarnation == identity.SessionIncarnation && descriptor.InstanceID == identity.HostInstanceID &&
		descriptor.RequestID == identity.HostRequestID && worker.ID == identity.WorkerRequestID &&
		worker.ConfigDigest == identity.ConfigDigest && worker.Name == receipt.Request.Slug &&
		worker.GoalPolicyV1 == identity.GoalPolicyV1 && worker.IRCControl == (identity.IRCControlVersion != 0) &&
		identity.matchesProvider(worker) && identity.FixedPrimarySelection == worker.FixedPrimarySelection &&
		matchesSnajpagentNewTeamWorker(worker, receipt.Request.Team) &&
		worker.WorkingDirectory == filepath.Join(receipt.Workspace, "work", receipt.Request.Slug)
}

type snajpagentObservedInput struct {
	Observation snajpagentInitialInputObservation
	Owner       ownerlaunch.Owner
	Native      sessionview.Receipt
}

// snajpagentInputLookup reads the original admitted operation and its exact
// rendered wire digest from the trusted input owner. This seam supplies no send
// or retry method. Loss of either local or native evidence keeps creation held.
type snajpagentInputLookup func(context.Context, sessionlaunch.InitialInputRef) (snajpagentObservedInput, error)

func (s *Server) continueSnajpagentCreation(ctx context.Context, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker) (sessionlaunch.Progress, error) {
	return s.withSnajpagentCreationController(ctx, receipt, spec, host, worker, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
		progress, _, issuance, err := s.inspectSnajpagentNewInput(controller, spec, receipt)
		if err != nil {
			return progress, err
		}
		if issuance != nil {
			return progress, sessionlaunch.ErrHeld
		}
		if spec.Worker.AllowPrimarySelection && snajpagentMayHaveWorker(progress.Phase) {
			return progress, sessionlaunch.ErrHeld
		}
		if err := s.requireSnajpagentUnissuedWorker(receipt, progress); err != nil {
			return progress, err
		}
		action := s.snajpagentActionController(controller, receipt, nil, nil)
		return action.Continue(ctx, spec)
	})
}

func (s *Server) publishSnajpagentCreationReady(ctx context.Context, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker, lookup snajpagentInputLookup) (sessionlaunch.Progress, error) {
	if lookup == nil {
		return sessionlaunch.Progress{}, sessionlaunch.ErrHeld
	}
	return s.withSnajpagentCreationController(ctx, receipt, spec, host, worker, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
		return publishSnajpagentReady(ctx, controller, receipt, spec, lookup)
	})
}

func publishSnajpagentReady(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, lookup snajpagentInputLookup) (sessionlaunch.Progress, error) {
	return controller.PublishReady(ctx, spec, func(ctx context.Context, ref sessionlaunch.InitialInputRef) (sessionview.Receipt, error) {
		observed, err := lookup(ctx, ref)
		if err != nil {
			return sessionview.Receipt{}, err
		}
		binding, err := controller.Bindings.LoadRetained(receipt.Request.Slug)
		if err != nil {
			return sessionview.Receipt{}, err
		}
		target := agentbackend.ExecutionHandle{Conversation: ref.Conversation, Generation: ref.Owner.InstanceID}
		if ref.OperationID != receipt.Request.InitialInput.OperationID || observed.Owner != ref.Owner ||
			!receipt.matchesInitialInput(binding, target, observed.Observation) ||
			!snajpagentCommittedInput(observed.Native, ref.OperationID) {
			return sessionview.Receipt{}, sessionlaunch.ErrHeld
		}
		return observed.Native, nil
	})
}

func (s *Server) withSnajpagentCreationController(ctx context.Context, expected snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker, operation func(context.Context, *sessionlaunch.Controller) (sessionlaunch.Progress, error)) (sessionlaunch.Progress, error) {
	return s.withSnajpagentCreationControllerLocks(ctx, expected, spec, host, worker, func(ctx context.Context, controller *sessionlaunch.Controller, _ snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
		return operation(ctx, controller)
	})
}

func (s *Server) withSnajpagentCreationControllerLocks(ctx context.Context, expected snajpagentCreationReceipt, spec sessionlaunch.Spec, host sessionlaunch.Host, worker sessionlaunch.Worker, operation func(context.Context, *sessionlaunch.Controller, snajpagentTrackingLocks) (sessionlaunch.Progress, error)) (sessionlaunch.Progress, error) {
	return s.withSnajpagentCreationControllerLocksUsing(ctx, expected, spec, host, worker, nil, operation)
}

func (s *Server) withSnajpagentCreationControllerLocksUsing(ctx context.Context, expected snajpagentCreationReceipt, spec sessionlaunch.Spec,
	host sessionlaunch.Host, worker sessionlaunch.Worker,
	withLocks func(context.Context, *os.File, snajpagentCreationReceipt, func(*session.RuntimeLock, *session.RuntimeLock) error) error,
	operation func(context.Context, *sessionlaunch.Controller, snajpagentTrackingLocks) (sessionlaunch.Progress, error),
) (sessionlaunch.Progress, error) {
	var progress sessionlaunch.Progress
	slug := expected.Request.Slug
	if err := expected.validate(s.config.WorkspaceName, s.config.Workspace, slug); err != nil {
		return progress, err
	}
	if !matchesSnajpagentSpec(expected, spec) {
		return progress, sessionlaunch.ErrConflict
	}
	s.operationMu.Lock()
	if s.closing {
		s.operationMu.Unlock()
		return progress, sessionlaunch.ErrHeld
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	defer s.operationWG.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.operationContext, cancel)
	defer stop()

	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return progress, err
	}
	defer unlock()
	if withLocks == nil {
		withLocks = s.withSnajpagentDestinationLocks
	}
	err = withLocks(ctx, transition, expected, func(creation, runtime *session.RuntimeLock) error {
		receipt, raw, err := s.readSnajpagentCreationReceipt(slug)
		if err != nil {
			return err
		}
		if !receipt.sameRequest(expected) {
			return sessionlaunch.ErrConflict
		}
		// Confirm durability even when a prior attempt lost the return from
		// first publication. A receipt with uncertain storage owns no effects.
		if err := syncPreparationDirectory(s.creationDirectory()); err != nil {
			return err
		}
		controller := &sessionlaunch.Controller{
			Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace},
			Host:     host, Worker: worker,
			Admit: func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
				if ref != (agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: slug, Incarnation: receipt.Snajpagent.SessionIncarnation}) || id != receipt.ReceiptID {
					return sessionlaunch.ErrConflict
				}
				if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
					return err
				}
				_, current, err := s.readSnajpagentCreationReceipt(slug)
				if err != nil {
					return err
				}
				if !bytes.Equal(raw, current) {
					return sessionlaunch.ErrConflict
				}
				return nil
			},
		}
		locks := snajpagentTrackingLocks{transition: transition, creation: creation, runtime: runtime, receiptSHA256: planDigest(string(raw))}
		progress, err = operation(ctx, controller, locks)
		return err
	})
	return progress, err
}

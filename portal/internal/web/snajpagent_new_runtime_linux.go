package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

var snajpagentAppStorePath = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+$`)

type snajpagentNewHost interface {
	sessionlaunch.Host
	sessionlaunch.Worker
}

// snajpagentNewRuntime belongs to the trusted internal candidate. The renderer
// reads the original authorized attachment claim; it must never accept new
// content for this receipt. PackageRoot verifies actual Nix GC registration
// and may arrange registration only when register is true.
type snajpagentNewRuntime struct {
	AppStorePath  string
	HostStateRoot string
	HostHelper    string
	Provider      providerconfig.Config
	SelectionMenu *providerconfig.LaunchMenu
	Render        func(context.Context, snajpagentCreationReceipt) (string, error)
	PackageRoot   func(ctx context.Context, root, app string, register bool) error

	// In-process fixture substitutes. The normal candidate uses the installed
	// helper and verifies the native process and socket from the retained owner.
	host        snajpagentNewHost
	verifyOwner func(context.Context, string, string, ownerlaunch.Owner) error
	verifyFork  sessionlaunch.VerifyFork

	// The operation worker carries the grant returned by first acceptance.
	// A continuation reopened after process loss supplies no grant.
	provision *snajpagentProvisionGrant
	// Private operation policy proof. Other internal fixture callers retain
	// their existing contract.
	managedPolicy          func(context.Context, snajpagentCreationReceipt) error
	wholeTeamForkHostCheck *sessionlaunch.WholeTeamForkHostAdmission
	retainedPolicy         func(context.Context, *os.File) error
	installedWeb           bool
	gatewayTurns           GatewayTurnsMode
	// Expose Full Team only once native room startup is qualified by the
	// selected runtime composition.
	nativeTeamNew bool

	// The private caller opens only the already provisioned workspace store
	// with this gate. Open, use and checked close run synchronously under
	// the worker's transition lock. The opener must pass the gate through
	// unchanged so cancellation or withdrawal cannot veto SQLite cleanup.
	openProvisionedDelivery func(context.Context, inputdelivery.Gate) (snajpagentDeliveryStore, error)
	// A Fork supplies a source-aware destination lock owner. The callback
	// keeps both runtime locks and the source Team/conversation exclusion
	// through the child issue and checked store close.
	withDestinationLocks func(context.Context, *os.File, snajpagentCreationReceipt, func(*session.RuntimeLock, *session.RuntimeLock) error) error
	authorizePlan        func(context.Context, snajpagentCreationReceipt) error
	accepted             *sessionPreparation
	discovery            *snajpagentWorkerDiscovery
}

var errSnajpagentWorkerNeedsDiscovery = errors.New("accepted New requires model discovery")

type snajpagentWorkerDiscovery struct {
	config   providerconfig.Config
	progress sessionlaunch.Progress
	missing  bool
	worker   sessionlaunch.OriginalWorkerPreflight
	err      error
}

func (s *Server) runSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) (sessionlaunch.Progress, error) {
	return s.continueSnajpagentNew(ctx, receipt, runtime, false)
}

// runTrackedSnajpagentNew is the internal accepted New workflow that owns
// tracking preparation and ready publication around the same launch controller.
func (s *Server) runTrackedSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) (sessionlaunch.Progress, error) {
	return s.continueSnajpagentNew(ctx, receipt, runtime, true)
}

func (s *Server) continueSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime, track bool) (sessionlaunch.Progress, error) {
	var zero sessionlaunch.Progress
	if err := receipt.validate(s.config.WorkspaceName, s.config.Workspace, receipt.Request.Slug); err != nil {
		return zero, err
	}
	if !s.config.EnableInternalSnajpagentCreation {
		return zero, sessionlaunch.ErrHeld
	}
	if receipt.Snajpagent.GoalPolicyV1 && (s.config.SnajpagentNew == nil ||
		!s.config.SnajpagentNew.ManagedSessionV1 ||
		receipt.Request.Team != nil && s.config.SnajpagentNew.checkNativeTeamGoals(ctx) != nil) {
		return zero, sessionlaunch.ErrHeld
	}
	runtime.gatewayTurns = s.snajpagentGatewayTurns()
	if installed := s.config.SnajpagentNew; installed != nil {
		if mode := runtime.gatewayTurns; mode != "" && ((mode != GatewayTurnsRead && mode != GatewayTurnsWrite) || installed.GatewayTextV1) {
			return zero, sessionlaunch.ErrHeld
		}
		if runtime.AppStorePath == "" {
			runtime.AppStorePath = s.config.PackageRoot
		}
		runtime.HostStateRoot = installed.HostStateRoot
		runtime.HostHelper = installed.HostHelper
		runtime.SelectionMenu = nil
		if selected := installed.receiptMenu(receipt); selected != nil {
			menu := selected.Clone()
			runtime.SelectionMenu = &menu
		}
	}
	if runtime.HostStateRoot == "/" ||
		!filepath.IsAbs(runtime.HostStateRoot) || filepath.Clean(runtime.HostStateRoot) != runtime.HostStateRoot {
		return zero, sessionlaunch.ErrConflict
	}
	if err := s.requireSnajpagentWriter(ctx, runtime.AppStorePath); err != nil {
		return zero, err
	}

	host, verify := runtime.host, runtime.verifyOwner
	if host == nil {
		if !snajpagentAppStorePath.MatchString(runtime.AppStorePath) {
			return zero, sessionlaunch.ErrConflict
		}
		controller, err := hostcontroller.New(runtime.HostStateRoot, runtime.HostHelper)
		if err != nil {
			return zero, err
		}
		host = controller
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	if installed := s.config.SnajpagentNew; installed != nil &&
		(runtime.gatewayTurns == "" || runtime.host == nil || runtime.PackageRoot == nil) {
		runtime.PackageRoot = newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot, spec.PackageRoot, spec.Descriptor.AppStorePath)
	}
	member := filepath.Join(spec.InstanceDirectory, "members", "lead")
	dotdir := filepath.Join(member, "dotdir")
	executable := filepath.Join(runtime.AppStorePath, "bin", "snajpagent")
	boundEndpoint := func(ctx context.Context, ref sessionlaunch.InitialInputRef, cgroup string) (*sessionview.Client, func(context.Context) error, error) {
		if verify != nil {
			return dialSnajpagentInputFixture(ctx, filepath.Join(dotdir, "sessions", ref.Owner.SessionID, "view.sock"), ref)
		}
		return ownerlaunch.ConnectView(ctx, dotdir, executable, ref.Owner, cgroup)
	}
	endpoint := func(ctx context.Context, ref sessionlaunch.InitialInputRef, cgroup string) (*sessionview.Client, func(context.Context) error, error) {
		if verify != nil {
			if err := verify(ctx, dotdir, executable, ref.Owner); err != nil {
				return nil, nil, err
			}
		} else if err := ownerlaunch.VerifyDetached(ctx, dotdir, executable, ref.Owner); err != nil {
			return nil, nil, fmt.Errorf("%w: original native owner unavailable: %w", sessionlaunch.ErrHeld, err)
		}
		return boundEndpoint(ctx, ref, cgroup)
	}
	run := func() (sessionlaunch.Progress, error) {
		return s.withSnajpagentCreationControllerLocksUsing(ctx, receipt, spec, host, host, runtime.withDestinationLocks, func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
			transition := locks.transition
			controller.RequireInstalledStartAdmission = runtime.installedWeb
			if runtime.retainedPolicy != nil {
				if err := runtime.retainedPolicy(ctx, transition); err != nil {
					return sessionlaunch.Progress{}, err
				}
				admit := controller.Admit
				controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
					if err := admit(ctx, ref, id); err != nil {
						return err
					}
					return runtime.retainedPolicy(ctx, transition)
				}
			}
			if record := runtime.accepted; record != nil {
				if runtime.retainedPolicy == nil {
					return sessionlaunch.Progress{}, sessionlaunch.ErrHeld
				}
				current, err := s.readManagedPreparation(record.RequestID)
				if err != nil || preparationDigest(current) != preparationDigest(*record) {
					return sessionlaunch.Progress{}, errors.Join(sessionlaunch.ErrHeld, err)
				}
			}
			receiptSHA := locks.receiptSHA256
			if grant := runtime.provision; track && runtime.installedWeb && grant != nil &&
				grant.server == s && grant.receiptSHA == receiptSHA {
				grant.handoffMu.Lock()
				grant.handoffActive = true
				grant.handoffMu.Unlock()
				defer func() {
					grant.handoffMu.Lock()
					grant.handoffActive = false
					grant.handoffMu.Unlock()
				}()
			}
			if !track {
				locks = snajpagentTrackingLocks{}
			}
			return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, dotdir, endpoint, boundEndpoint, locks, receiptSHA, transition)
		})
	}
	if runtime.accepted != nil {
		runtime.discovery = &snajpagentWorkerDiscovery{}
	}
	progress, err := run()
	if !errors.Is(err, errSnajpagentWorkerNeedsDiscovery) {
		return progress, err
	}
	// The locked callback cleared its winner and closed the store. A
	// gateway attempt discovers models without its locks. Direct uses
	// the qualified native account at startup rather than this helper.
	if !receipt.Snajpagent.NativeDirect {
		query, cancel := context.WithTimeout(ctx, 20*time.Second)
		stop := context.AfterFunc(s.operationContext, cancel)
		if err := s.operationContext.Err(); err != nil {
			runtime.discovery.err = err
		} else {
			runtime.discovery.err = s.readSnajpagentNewModelMembership(query, receipt.Request)
		}
		stop()
		cancel()
	}
	return run()
}

func newSnajpagentLaunchSpec(receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) sessionlaunch.Spec {
	request, ids := receipt.Request, receipt.Snajpagent
	instance := filepath.Join(runtime.HostStateRoot, "instances", ids.HostInstanceID)
	spec := sessionlaunch.Spec{
		Descriptor: supervisor.Descriptor{
			Schema: 1, Workspace: receipt.Workspace, Slug: request.Slug, Incarnation: ids.SessionIncarnation,
			BindingRevision: 1, InstanceID: ids.HostInstanceID, RequestID: ids.HostRequestID, AppStorePath: runtime.AppStorePath,
		},
		Worker: supervisor.WorkerRequest{
			ID: ids.WorkerRequestID, Member: "lead", Action: supervisor.WorkerStart,
			WorkingDirectory: filepath.Join(receipt.Workspace, "work", request.Slug), Name: request.Slug, ConfigDigest: ids.ConfigDigest,
		},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation, InitialOperationID: receipt.operationID(),
		InstanceDirectory: instance, PackageRoot: filepath.Join(instance, "requests", ids.HostRequestID, "package-root"),
		WorkspaceUID: uint32(os.Geteuid()),
	}
	if request.Fork != nil {
		spec.Worker.Fork = request.Fork.Seed
	}
	if f := request.WholeFork; f != nil && len(f.Roles) != 0 {
		spec.Worker.ForkRole = f.Roles[0].Ref
	}
	if runtime.installedWeb || runtime.gatewayTurns != "" || request.Fork != nil || request.WholeFork != nil || ids.GoalPolicyV1 {
		spec.Worker.ManagedNewV1, _ = receipt.managedCommitment()
	}
	spec.Worker.GoalPolicyV1 = ids.GoalPolicyV1
	spec.Worker.AllowPrimarySelection = !ids.NativeDirect && request.Team == nil && request.Fork == nil && request.WholeFork == nil && runtime.SelectionMenu != nil
	spec.Worker.NativeTeamFallback = ids.NativeTeamFallback
	spec.Worker.NativeDirect = ids.NativeDirect
	spec.Worker.FixedPrimarySelection = ids.FixedPrimarySelection
	spec.Worker.PrimaryDaybreak = ids.PrimaryDaybreak
	spec.Worker.IRCControl = ids.IRCControlVersion != 0
	if request.Team != nil {
		spec.Worker.HostContextSHA256 = request.Team.LeadContextSHA256
		packet, _, err := request.Team.leadContext()
		if err == nil {
			spec.Worker.HostContext = packet
		}
	}
	return spec
}

func (s *Server) runSnajpagentNewLocked(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, runtime snajpagentNewRuntime, dotdir string, endpoint, boundEndpoint snajpagentInitialInputEndpoint, locks snajpagentTrackingLocks, receiptSHA string, transition *os.File) (_ sessionlaunch.Progress, resultErr error) {
	if profile, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || profile != s.config.PackageRoot {
		return sessionlaunch.Progress{}, sessionlaunch.ErrHeld
	}
	if err := s.requireSnajpagentWriter(ctx, spec.Descriptor.AppStorePath); err != nil {
		return sessionlaunch.Progress{}, err
	}
	if receipt.Request.Fork != nil {
		return s.runSnajpagentForkLocked(ctx, controller, receipt, spec, runtime, dotdir, locks, receiptSHA, transition)
	}
	if receipt.Request.WholeFork != nil {
		return s.runSnajpagentWholeForkLocked(ctx, controller, receipt, spec, runtime, dotdir, locks, receiptSHA, transition)
	}
	freshSelectable := spec.Worker.AllowPrimarySelection
	spec, err := inspectSnajpagentNewLaunchSpec(ctx, controller, spec)
	if err != nil {
		return sessionlaunch.Progress{}, err
	}
	progress, missing, issuance, err := s.inspectSnajpagentNewInput(controller, spec, receipt)
	if err != nil {
		return progress, err
	}
	if issuance != nil {
		if progress.Phase == sessionlaunch.Ready {
			if runtime.retainedPolicy != nil && !snajpagentReadyTrackingPending(receipt, progress, issuance) {
				return progress, sessionlaunch.ErrHeld
			}
			return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, nil, locks)
		}
		if err := verifySnajpagentNewRoot(ctx, runtime, spec, false); err != nil {
			return progress, err
		}
		if locks.transition != nil {
			summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
			if err != nil || !matchesSnajpagentTracking(summary, receipt, "prepare") {
				return progress, errors.Join(sessionlaunch.ErrHeld, err)
			}
		}
		progress, err = reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, *issuance, endpoint)
		return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, err, locks)
	}
	if spec.Worker.AllowPrimarySelection != freshSelectable {
		return progress, sessionlaunch.ErrHeld
	}
	paired := runtime.gatewayTurns != ""
	if paired && (runtime.gatewayTurns != GatewayTurnsWrite || runtime.openProvisionedDelivery == nil || transition == nil) {
		return progress, sessionlaunch.ErrHeld
	}
	discovery := runtime.discovery
	if discovery != nil && discovery.config != (providerconfig.Config{}) {
		if discovery.err != nil {
			return progress, discovery.err
		}
		if discovery.missing != missing || !reflect.DeepEqual(discovery.progress, progress) {
			return progress, sessionlaunch.ErrHeld
		}
	}
	needsEnrollment := s.installedSnajpagentNeedsEnrollment(receipt)
	if needsEnrollment && snajpagentMayHaveWorker(progress.Phase) &&
		(s.config.SnajpagentNew.OpenSubscriptionEnrollment == nil || !runtime.installedWeb ||
			progress.Phase != sessionlaunch.WorkerIssued && progress.Phase != sessionlaunch.LeadProved) {
		return progress, sessionlaunch.ErrHeld
	}
	ref := agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}
	var originalWorker sessionlaunch.OriginalWorkerPreflight
	if runtime.installedWeb && snajpagentMayHaveWorker(progress.Phase) {
		// Confirm the possible original launch before any unissued work.
		preflight, err := controller.PreflightOriginalWorker(ctx, spec, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
			return controller.Admit(ctx, ref, receipt.ReceiptID)
		})
		if err != nil || preflight.Phase != progress.Phase || preflight.Owner == (ownerlaunch.Owner{}) {
			return progress, errors.Join(sessionlaunch.ErrHeld, err)
		}
		originalWorker = preflight
	}
	policy := runtime.managedPolicy
	if receipt.Request.Plan != nil {
		if runtime.authorizePlan == nil || policy == nil {
			return progress, sessionlaunch.ErrHeld
		}
		policy = func(ctx context.Context, current snajpagentCreationReceipt) error {
			if err := runtime.authorizePlan(ctx, current); err != nil {
				return err
			}
			return runtime.managedPolicy(ctx, current)
		}
	}
	readAdmission := func(ctx context.Context) error { return controller.Admit(ctx, ref, receipt.ReceiptID) }
	if needsEnrollment && s.config.SnajpagentNew.OpenSubscriptionEnrollment != nil {
		if err := s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, readAdmission); err != nil {
			return progress, err
		}
	}
	pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil {
		return progress, err
	}
	var originalLive func(context.Context) error
	if pin != nil {
		defer pin.Close()
		if originalWorker.Owner != (ownerlaunch.Owner{}) {
			observed := progress
			observed.Lead, observed.Observed = originalWorker.Owner, originalWorker.Supervisor
			client, live, err := openSnajpagentEnrollmentPeer(ctx, receipt, observed, endpoint, pin)
			if err != nil {
				return progress, err
			}
			defer client.Close()
			originalLive = live
		}
		if err := pin.sampleValid(ctx); err != nil {
			return progress, err
		}
	} else if needsEnrollment && runtime.installedWeb {
		return progress, sessionlaunch.ErrHeld
	}
	action := s.snajpagentActionController(controller, receipt, policy, pin)
	if pin != nil {
		admit := action.Admit
		action.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
			if err := admit(ctx, ref, id); err != nil {
				return err
			}
			if originalLive != nil {
				return originalLive(ctx)
			}
			return nil
		}
	}
	admit := func() error { return action.Admit(ctx, ref, receipt.ReceiptID) }
	if err := admit(); err != nil {
		return progress, err
	}

	var store snajpagentDeliveryStore
	closeStore := func() error {
		handle := store.managed
		store = snajpagentDeliveryStore{}
		return closeSnajpagentNewDelivery(ctx, handle)
	}
	if discovery != nil {
		selected, err := s.installedSnajpagentSelection(receipt.Request)
		if err == nil {
			err = s.admitInstalledSnajpagentConfigWithPin(ctx, selected, receipt, pin)
		}
		if err != nil {
			return progress, err
		}
		if discovery.config == (providerconfig.Config{}) {
			if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, func(context.Context) error { return admit() }); err != nil {
				return progress, err
			}
			discovery.config, discovery.progress, discovery.missing, discovery.worker = selected, progress, missing, originalWorker
			return progress, errSnajpagentWorkerNeedsDiscovery
		}
		if selected != discovery.config || originalWorker != discovery.worker {
			return progress, sessionlaunch.ErrHeld
		}
		runtime.Provider = selected
		store, err = s.openSnajpagentNewDelivery(ctx, transition, runtime)
		if err != nil {
			return progress, err
		}
		defer func() { resultErr = joinSnajpagentNewClose(resultErr, closeStore()) }()
		if err := admit(); err != nil {
			return progress, err
		}
	}
	var preflight snajpagentInitialInputPreflight
	if paired {
		preflight = func(ctx context.Context, spec sessionlaunch.Spec, progress sessionlaunch.Progress, issuance snajpagentInitialInputIssuance) (check func() error, release func(), err error) {
			if store.managed == nil {
				store, err = s.openSnajpagentNewDelivery(ctx, transition, runtime)
				if err != nil {
					return nil, nil, err
				}
			}
			defer func() {
				err = joinSnajpagentNewClose(err, closeStore())
				if err != nil && release != nil {
					release()
					check, release = nil, nil
				}
			}()
			check, release, err = s.lockSnajpagentWriterClaims(ctx, store, unix.LOCK_SH)
			if err == nil {
				err = s.preflightSnajpagentNew(ctx, transition, store, receipt, spec, progress, issuance)
			}
			if err != nil {
				err = errors.Join(sessionlaunch.ErrHeld, err)
			}
			return check, release, err
		}
	}

	if runtime.Render == nil || runtime.PackageRoot == nil {
		return progress, sessionlaunch.ErrHeld
	}
	wire, err := runtime.Render(ctx, receipt)
	if err != nil {
		return progress, err
	}
	input := receipt.Request.InitialInput
	if !validCreationRequestText(wire, session.MaxMessageBytes) || planDigest(wire) != input.WireSHA256 {
		return progress, sessionlaunch.ErrConflict
	}
	var fileProof *uploads.UploadClaimProof
	if len(input.AttachmentIDs) != 0 {
		if runtime.accepted == nil || !runtime.accepted.managedReceipt().sameRequest(receipt) ||
			s.checkSnajpagentNewUpload(ctx, spec.Descriptor.AppStorePath) != nil {
			return progress, sessionlaunch.ErrHeld
		}
		fileProof, err = s.uploadStore.VerifyPreparationClaim(ctx, managedNewFileClaim(*runtime.accepted), "")
		if err != nil {
			return progress, errors.Join(sessionlaunch.ErrHeld, err)
		}
	}
	if err := admit(); err != nil {
		return progress, err
	}
	if discovery == nil && s.config.SnajpagentNew != nil {
		runtime.Provider, err = s.authorizeInstalledSnajpagentProviderWithPin(ctx, receipt, func(ctx context.Context) error {
			if err := s.checkSnajpagentNewActionPolicy(ctx, receipt, policy, readAdmission); err != nil {
				return err
			}
			if originalLive != nil {
				return originalLive(ctx)
			}
			return nil
		}, pin)
		if err != nil {
			return progress, err
		}
	}
	if pin != nil {
		if err := pin.sampleValid(ctx); err != nil {
			return progress, err
		}
	}
	if preflight != nil && (!runtime.Provider.GatewayExactTokenCountOff || runtime.Provider.Fallback != nil) {
		return progress, sessionlaunch.ErrHeld
	}
	config, err := snajpagentAcceptedProvider(runtime.Provider, receipt, runtime.SelectionMenu)
	if err != nil {
		return progress, err
	}
	if err := admit(); err != nil {
		return progress, err
	}
	create := missing && runtime.provision.claim(s, receiptSHA)
	if !create {
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, false, nil); err != nil {
			return progress, fmt.Errorf("%w: retained runtime provisioning unproved: %w", sessionlaunch.ErrHeld, err)
		}
	}
	if err := admit(); err != nil {
		return progress, err
	}
	if locks.transition != nil {
		if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
			return progress, err
		}
	}
	if err := checkSnajpagentNewPaths(spec); err != nil {
		return progress, err
	}
	if create {
		if err := admit(); err != nil {
			return progress, err
		}
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, true, admit); err != nil {
			return progress, err
		}
	}
	progress, err = action.Continue(ctx, spec)
	if err != nil {
		return progress, err
	}
	if originalWorker.Owner != (ownerlaunch.Owner{}) &&
		(originalWorker.Owner != progress.Lead || originalWorker.Supervisor != progress.Observed || originalWorker.Worker != progress.Worker) {
		return progress, sessionlaunch.ErrHeld
	}
	if pin != nil && receipt.Snajpagent.GoalPolicyV1 && receipt.Request.AutomaticGoal {
		if originalLive == nil {
			client, live, err := openSnajpagentEnrollmentPeer(ctx, receipt, progress, endpoint, pin)
			if err != nil {
				return progress, err
			}
			defer client.Close()
			originalLive = live
		}
		if err := pin.sampleValid(ctx); err != nil {
			return progress, err
		}
	}
	if needsEnrollment && pin == nil {
		return progress, sessionlaunch.ErrHeld
	}
	if err := s.activateInitialSnajpagentGoalPolicy(ctx, receipt, progress, endpoint, boundEndpoint, admit); err != nil {
		return progress, err
	}
	if err := s.dispatchSnajpagentInitialInputLocked(ctx, &action, receipt, spec, progress, wire, endpoint, preflight, pin, fileProof); err != nil {
		return progress, err
	}
	issued, err := s.readSnajpagentInitialInput(receipt)
	if err != nil {
		return progress, fmt.Errorf("%w: initial input issuance unavailable: %w", sessionlaunch.ErrHeld, err)
	}
	progress, err = reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, issued, endpoint)
	return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, err, locks)
}

func (s *Server) runSnajpagentForkLocked(ctx context.Context, controller *sessionlaunch.Controller,
	receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, runtime snajpagentNewRuntime, dotdir string,
	locks snajpagentTrackingLocks, receiptSHA string, transition *os.File,
) (progress sessionlaunch.Progress, resultErr error) {
	request := receipt.Request.Fork
	if request == nil || runtime.SelectionMenu != nil || runtime.gatewayTurns != GatewayTurnsWrite ||
		runtime.openProvisionedDelivery == nil || transition == nil || runtime.PackageRoot == nil {
		return progress, sessionlaunch.ErrHeld
	}
	progress, missing, err := inspectSnajpagentNewProgress(controller, spec)
	if err != nil {
		return progress, err
	}
	if progress.Phase == sessionlaunch.Ready {
		return s.finishSnajpagentForkTracking(ctx, controller, receipt, spec, progress, nil, locks)
	}
	if err := s.requireSnajpagentUnissuedWorker(receipt, progress); err != nil {
		return progress, err
	}
	action := s.snajpagentActionController(controller, receipt, runtime.managedPolicy, nil)
	ref := agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}
	admit := func() error { return action.Admit(ctx, ref, receipt.ReceiptID) }
	if err := admit(); err != nil {
		return progress, err
	}
	if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, func(context.Context) error { return admit() }); err != nil {
		return progress, err
	}
	config, err := snajpagentAcceptedProvider(runtime.Provider, receipt, nil)
	if err != nil {
		return progress, err
	}
	create := missing && runtime.provision.claim(s, receiptSHA)
	if missing && !create {
		return progress, sessionlaunch.ErrHeld
	}
	if !create {
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, false, nil); err != nil {
			return progress, fmt.Errorf("%w: retained Fork provisioning unproved: %w", sessionlaunch.ErrHeld, err)
		}
	}
	if err := admit(); err != nil {
		return progress, err
	}
	if locks.transition != nil {
		if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
			return progress, err
		}
	}
	if err := checkSnajpagentNewPaths(spec); err != nil {
		return progress, err
	}
	if create {
		if err := admit(); err != nil {
			return progress, err
		}
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, true, admit); err != nil {
			return progress, err
		}
	}
	progress, err = action.Continue(ctx, spec)
	if err != nil {
		return progress, err
	}
	verify := runtime.verifyFork
	if verify == nil {
		verify = func(ctx context.Context, fork sessionlaunch.ForkRef) error {
			return verifySnajpagentForkChild(ctx, spec, progress, fork, *request, dotdir)
		}
	}
	progress, err = action.PublishForkReady(ctx, spec, verify)
	return s.finishSnajpagentForkTracking(ctx, controller, receipt, spec, progress, err, locks)
}

func verifySnajpagentForkChild(ctx context.Context, spec sessionlaunch.Spec, progress sessionlaunch.Progress,
	ref sessionlaunch.ForkRef, request snajpagentForkRequest, dotdir string,
) error {
	if ref.OperationID != request.Seed.Operation || ref.Seed != request.Seed || ref.Owner != progress.Lead ||
		ref.Conversation.NativeID != request.Seed.Child || progress.Observed.ControlGroup == "" {
		return sessionlaunch.ErrHeld
	}
	pin, state, err := ownerlaunch.PinJournalWithState(ctx, dotdir, filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent"),
		ref.Owner, progress.Observed.ControlGroup)
	if err != nil {
		return err
	}
	defer pin.Close()
	if spec.Worker.GoalPolicyV1 &&
		(!snajpagentGoalIdle(state, sessionview.Identity{SessionID: ref.Owner.SessionID, InstanceID: ref.Owner.InstanceID}) ||
			state.ActiveGoals.ActiveGoalCount != 0 ||
			state.GoalPolicy != (sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld})) {
		return sessionlaunch.ErrHeld
	}
	snapshot, err := pin.Snapshot()
	if err != nil {
		return err
	}
	bound := history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
	pool := history.NewHelperPool()
	defer pool.Close()
	origin, err := snajpagentForkPageOrigin(request)
	if err != nil {
		return err
	}
	source, err := pool.ProtectedForkPagingSource(history.ForkProtectedAdmission{
		Conversation: ref.Conversation, Pin: pin, PolicyRevision: "protected-fork-v1",
	}, origin)
	if err != nil {
		return err
	}
	page, err := source.ReadHistoryPage(ctx, history.PageRequest{
		Target: ref.Conversation, Watermark: bound, Before: bound.Sequence + 1,
	})
	if err != nil || page.Target != ref.Conversation || page.Watermark != bound || page.More || page.NextBefore != 0 ||
		len(page.Rows) != 2 || page.Rows[0].Role != "user" || page.Rows[0].Text != request.Seed.User ||
		page.Rows[1].Role != "assistant" || page.Rows[1].Text != request.Seed.Assistant ||
		page.Rows[0].TurnID == "" || page.Rows[0].TurnID != page.Rows[1].TurnID {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if err := pin.Recheck(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func snajpagentForkPageOrigin(request snajpagentForkRequest) (history.ForkPageOrigin, error) {
	origin := history.ForkPageOrigin{
		Source: request.Seed.Source, Watermark: history.Watermark{
			Sequence: request.Seed.Watermark.Sequence, End: request.Seed.Watermark.End, SHA256: request.Seed.Watermark.SHA256,
		}, Operation: request.Seed.Operation, SnapshotSHA256: request.SnapshotSHA256,
	}
	if request.Seed.Goals == "" {
		return origin, nil
	}
	digest, err := request.Seed.SHA256()
	origin.SeedSHA256 = digest
	return origin, err
}

func (s *Server) openSnajpagentNewDelivery(ctx context.Context, transition *os.File, runtime snajpagentNewRuntime) (snajpagentDeliveryStore, error) {
	if runtime.openProvisionedDelivery == nil {
		return snajpagentDeliveryStore{}, sessionlaunch.ErrHeld
	}
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return snajpagentDeliveryStore{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	// The worker or handoff owns the lock through cleanup. Only the held
	// lock belongs inside the synchronous store gate.
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := runtime.openProvisionedDelivery(ctx, gate)
	if err == nil {
		// New always borrows a provisioned pair, including on v1.
		if store.scope.WorkspaceName == "" {
			err = sessionlaunch.ErrHeld
		} else {
			_, err = s.snajpagentDeliveryStoreV2(store)
		}
	}
	if err != nil {
		return snajpagentDeliveryStore{}, joinSnajpagentNewClose(errors.Join(sessionlaunch.ErrHeld, err), closeSnajpagentNewDelivery(ctx, store.managed))
	}
	return store, nil
}

func (s *Server) checkSnajpagentNewDelivery(ctx context.Context, transition *os.File, runtime snajpagentNewRuntime, admit func(context.Context) error) (err error) {
	store, err := s.openSnajpagentNewDelivery(ctx, transition, runtime)
	if err != nil {
		return err
	}
	defer func() {
		err = joinSnajpagentNewClose(err, closeSnajpagentNewDelivery(ctx, store.managed))
		if err == nil {
			err = admit(ctx)
		}
	}()
	return admit(ctx)
}

func closeSnajpagentNewDelivery(ctx context.Context, store *inputdelivery.ManagedStore) error {
	if store == nil {
		return nil
	}
	return store.Close(context.WithoutCancel(ctx))
}

func joinSnajpagentNewClose(err, closeErr error) error {
	if closeErr != nil {
		return errors.Join(sessionlaunch.ErrHeld, err, closeErr)
	}
	return err
}

// Inspect the whole retained input claim before opening any action path.
func (s *Server) inspectSnajpagentNewInput(controller *sessionlaunch.Controller, spec sessionlaunch.Spec, receipt snajpagentCreationReceipt) (sessionlaunch.Progress, bool, *snajpagentInitialInputIssuance, error) {
	progress, missing, err := inspectSnajpagentNewProgress(controller, spec)
	if err != nil {
		return progress, false, nil, err
	}
	issue, err := s.readSnajpagentInitialInput(receipt)
	switch {
	case err == nil:
		ref := snajpagentRetainedInitialInputRef(progress, receipt)
		if !issue.matches(receipt, progress.Binding, ref) {
			return progress, false, nil, sessionlaunch.ErrHeld
		}
		return progress, false, &issue, nil
	case !errors.Is(err, os.ErrNotExist), progress.Phase == sessionlaunch.InputProved, progress.Phase == sessionlaunch.Ready:
		return progress, false, nil, sessionlaunch.ErrHeld
	default:
		return progress, missing, nil, nil
	}
}

// A retained continuation with a missing binding is ambiguous. The binding
// reader wraps its missing slot in both ErrNotBound and os.ErrNotExist.
func inspectSnajpagentNewProgress(controller *sessionlaunch.Controller, spec sessionlaunch.Spec) (sessionlaunch.Progress, bool, error) {
	progress, err := controller.Inspect(spec)
	if err == nil {
		return progress, false, nil
	}
	if errors.Is(err, agentbackend.ErrNotBound) || !errors.Is(err, os.ErrNotExist) {
		return progress, false, errors.Join(sessionlaunch.ErrHeld, err)
	}
	// The continuation precedes binding reservation. A binding without
	// its matching continuation cannot authorize a fresh provision.
	if _, err := controller.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
		return progress, false, sessionlaunch.ErrConflict
	}
	return progress, true, nil
}

func (s *Server) installedSnajpagentNeedsEnrollment(receipt snajpagentCreationReceipt) bool {
	installed := s.config.SnajpagentNew
	if installed == nil {
		return false
	}
	menu := installed.receiptMenu(receipt)
	return receipt.Snajpagent.authBound() || receipt.Snajpagent.OriginalEffortFallback || receipt.Request.Profile == providerconfig.Subscription ||
		receipt.Request.Team == nil && menu != nil && len(menu.Profiles) == 2
}

// Standalone callers have no operation pin and cannot adopt a worker that
// may already have opened its own enrollment directory.
func (s *Server) requireSnajpagentUnissuedWorker(receipt snajpagentCreationReceipt, progress sessionlaunch.Progress) error {
	if s.installedSnajpagentNeedsEnrollment(receipt) && snajpagentMayHaveWorker(progress.Phase) {
		return fmt.Errorf("%w: original worker enrollment directory is unproved", sessionlaunch.ErrHeld)
	}
	return nil
}

func snajpagentMayHaveWorker(phase sessionlaunch.Phase) bool {
	switch phase {
	case "", sessionlaunch.Accepted, sessionlaunch.HostIssued, sessionlaunch.HostRunning, sessionlaunch.HostReady:
		return false
	default:
		return true
	}
}

func prepareSnajpagentLeadConfig(config providerconfig.Config, identity snajpagentCreationIdentity,
	menu *providerconfig.LaunchMenu,
) ([]byte, error) {
	if identity.OriginalEffortFallback && (menu == nil || !menu.FallbackOriginalEffort) {
		return nil, sessionlaunch.ErrHeld
	}
	if identity.NativeDirect {
		if identity.IRCControlVersion == 2 {
			return prepareSnajpagentFullRoleConfig(config, "lead", identity, menu)
		}
		if menu == nil {
			return nil, sessionlaunch.ErrHeld
		}
		prepared, err := providerconfig.PrepareDirect(config, *menu, identity.PrimaryDaybreak)
		if err != nil {
			return nil, err
		}
		return snajpagentTeamIRCConfig(prepared.INI, identity.LeadIncarnation), nil
	}
	if identity.IRCControlVersion == 2 {
		return prepareSnajpagentFullRoleConfig(config, "lead", identity, menu)
	}
	if menu == nil && identity.IRCControlVersion == 1 {
		return prepareSnajpagentTeamIRCConfig(config, identity.LeadIncarnation, true)
	}
	var prepared providerconfig.Prepared
	var err error
	if menu != nil {
		worker := menu.Clone()
		if identity.OriginalEffortFallback {
			worker.Initial = config.Primary
		}
		prepared, err = providerconfig.PrepareSelectable(config, worker)
	} else {
		prepared, err = providerconfig.Prepare(config)
	}
	if err != nil {
		return nil, err
	}
	if identity.IRCControlVersion == 1 {
		return snajpagentTeamIRCConfig(prepared.INI, identity.LeadIncarnation), nil
	}
	return prepared.INI, nil
}

func snajpagentAcceptedProvider(config providerconfig.Config, receipt snajpagentCreationReceipt,
	menu *providerconfig.LaunchMenu,
) ([]byte, error) {
	request, identity := receipt.Request, receipt.Snajpagent
	if config.Primary != (providerconfig.Selection{Profile: request.Profile, Model: providerconfig.Model{ID: request.Model, Effort: request.Effort}}) {
		return nil, sessionlaunch.ErrConflict
	}
	if !identity.NativeDirect && menu == nil && identity.IRCControlVersion == 1 {
		return acceptedSnajpagentTeamIRCConfig(config, identity.LeadIncarnation, identity.ConfigDigest)
	}
	ini, err := prepareSnajpagentLeadConfig(config, identity, menu)
	if err != nil {
		return nil, err
	}
	if planDigest(string(ini)) != identity.ConfigDigest {
		return nil, sessionlaunch.ErrConflict
	}
	return ini, nil
}

func checkSnajpagentNewPaths(spec sessionlaunch.Spec) error {
	// Callers prepare the existing workspace destination through the tracking
	// workflow. This step only creates the separate private runtime layout.
	for _, path := range []string{spec.Descriptor.AppStorePath, spec.Worker.WorkingDirectory} {
		if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
			return sessionlaunch.ErrHeld
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return sessionlaunch.ErrHeld
		}
	}
	return nil
}

func provisionSnajpagentNew(ctx context.Context, runtime snajpagentNewRuntime, spec sessionlaunch.Spec, dotdir string, config []byte, create bool, admit func() error) error {
	instance := spec.InstanceDirectory
	request := filepath.Dir(spec.PackageRoot)
	member := filepath.Dir(dotdir)
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(runtime.HostStateRoot)); err != nil || resolved != filepath.Dir(runtime.HostStateRoot) {
		return sessionlaunch.ErrHeld
	}
	for _, directory := range []string{
		runtime.HostStateRoot, filepath.Dir(instance), instance,
		filepath.Join(instance, "tmp"), filepath.Join(instance, "var-tmp"), filepath.Dir(request), request,
		filepath.Dir(member), member, dotdir, filepath.Join(member, "requests"),
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if create {
			if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		if err := privatePreparationDirectory(directory); err != nil {
			return err
		}
		if create {
			if err := syncPreparationDirectory(filepath.Dir(directory)); err != nil {
				return err
			}
		}
	}

	configPath := filepath.Join(member, "config.ini")
	err := verifySnajpagentNewConfig(configPath, config)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := admit(); err != nil {
			return err
		}
		if err := publishSnajpagentPrivateFile(configPath, config); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		err = verifySnajpagentNewConfig(configPath, config)
	}
	if err != nil {
		return err
	}
	if create {
		if err := syncPreparationDirectory(member); err != nil {
			return err
		}
		if err := admit(); err != nil {
			return err
		}
	}
	return verifySnajpagentNewRoot(ctx, runtime, spec, create)
}

func verifySnajpagentNewRoot(ctx context.Context, runtime snajpagentNewRuntime, spec sessionlaunch.Spec, register bool) error {
	if runtime.PackageRoot == nil {
		return sessionlaunch.ErrHeld
	}
	root, app := spec.PackageRoot, spec.Descriptor.AppStorePath
	if target, err := os.Readlink(root); !(register && errors.Is(err, os.ErrNotExist)) && (err != nil || target != app) {
		return sessionlaunch.ErrConflict
	}
	if err := runtime.PackageRoot(ctx, root, app, register); err != nil {
		return fmt.Errorf("%w: application GC-root proof: %w", sessionlaunch.ErrHeld, err)
	}
	if target, err := os.Readlink(root); err != nil || target != app {
		return sessionlaunch.ErrConflict
	}
	return nil
}

func verifySnajpagentNewConfig(path string, expected []byte) error {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || info.Size() != int64(len(expected)) {
		return sessionlaunch.ErrConflict
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(expected))+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(data, expected) {
		return sessionlaunch.ErrConflict
	}
	return nil
}

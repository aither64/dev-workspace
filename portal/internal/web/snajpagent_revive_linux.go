//go:build linux

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/google/uuid"
)

// SnajpagentManagedResumeOptions is the narrow command-owned revive cut. The
// caller keeps the lifecycle transition and both destination locks held.
type SnajpagentManagedResumeOptions struct {
	Config                                Config
	Slug, ArchiveOperationID, OperationID string
	Transition, Creation, Runtime         *os.File
	Check                                 func(context.Context) error
}

// PreflightSnajpagentArchivedResume binds the original sealed archive before
// the tracking restore. The probe never stages a host or a worker.
func PreflightSnajpagentArchivedResume(ctx context.Context, options SnajpagentArchivePreflightOptions) (string, error) {
	record, err := ProveSnajpagentArchivedStopped(ctx, options)
	if err != nil {
		return "", err
	}
	scope := SnajpagentReceiptScope{WorkspaceName: options.Config.WorkspaceName, Workspace: options.Config.Workspace,
		UserStateRoot: options.Config.UserStateRoot, Slug: options.Slug}
	predecessor, err := proveSnajpagentUnissuedArchiveResume(ctx, scope, record)
	if err != nil {
		return "", err
	}
	sample := record.LeadCut()
	launch, err := supervisor.ReadWorkerLaunch(filepath.Dir(sample.Socket), sample.Worker.Host,
		sample.Worker.Worker, sample.Owner, sample.Journal.Executable, options.Config.SnajpagentNew.AuthDirectory)
	if err != nil || launch.Owner != sample.Owner || launch.Predecessor != sample.Worker {
		return "", sessionlaunch.ErrHeld
	}
	if _, err := snajpagentManagedResumeCut(record, launch.Request); err != nil {
		return "", err
	}
	server := Server{config: options.Config}
	var pin *SnajpagentEnrollmentPin
	if record.nativeDirect() {
		pin, _, err = server.openSnajpagentDirectResumeEnrollment(ctx, scope, record)
		if err != nil {
			return "", err
		}
		defer pin.Close()
		if err := pin.sampleValid(ctx); err != nil {
			return "", err
		}
	}
	if err := server.checkSnajpagentResumeLaunch(ctx, scope, sample, launch, predecessor.OriginalApp()); err != nil {
		return "", err
	}
	if record.Cohort != nil {
		if _, err := server.readSnajpagentResumeTeam(ctx, scope, record, 0, predecessor.OriginalApp()); err != nil {
			return "", err
		}
	}
	if pin != nil && pin.check(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return snajpagentArchiveDigest(record)
}

// The archived caller already proved the selected terminal record under
// lifecycle exclusion. Tracking may be restored only while that same whole
// arm is still current and no successor issue has been reserved.
func proveSnajpagentUnissuedArchiveResume(ctx context.Context, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord) (sessionlaunch.LeadCustody, error) {
	controller := snajpagentContinuityReadController(scope)
	var verify sessionlaunch.TeamBindingRead
	if record.Cohort != nil {
		teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
		if err != nil {
			return sessionlaunch.LeadCustody{}, err
		}
		roster, err := teams.LoadSnajpagent(scope.Slug)
		if err != nil || !record.Cohort.matchesTerminalRoster(roster) {
			return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
		}
		verify = func(ctx context.Context, original, current session.BackendBinding) error {
			return errors.Join(ctx.Err(), roster.VerifyBinding(original, current))
		}
	}
	original, err := sessionlaunch.InspectRetained(ctx, controller.Bindings, scope.Slug, verify)
	if err != nil || original.Spec.ReceiptID != record.Sample.ReceiptID {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	lead, err := controller.ArchivedLead(ctx, original, record.resumeArchive())
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	completed, err := controller.CompletedResume(ctx, lead)
	if err != nil || !reflect.DeepEqual(completed, record.CompletedResume) {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return lead, nil
}

func (s *Server) checkSnajpagentResumeLaunch(ctx context.Context, scope SnajpagentReceiptScope, sample SnajpagentArchiveSample,
	launch supervisor.WorkerLaunchProjection, originalApp string,
) error {
	return s.checkSnajpagentRetainedLaunch(ctx, scope, sample, launch, originalApp, false, false, nil)
}

func (s *Server) checkSnajpagentRetainedLaunch(ctx context.Context, scope SnajpagentReceiptScope, sample SnajpagentArchiveSample,
	launch supervisor.WorkerLaunchProjection, originalApp string, initialFilesProved, cold bool, trace *snajpagentColdSourceTrace,
) error {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckHistoryPair == nil || installed.CheckHistoryPair(ctx) != nil ||
		launch.Request.Member != "lead" || launch.Request.HostToolSHA256 != "" || launch.Request.ManagedNewV1 == "" {
		return sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	worker := launch.Request
	var menu *providerconfig.LaunchMenu
	if worker.FixedPrimarySelection {
		if installed.CheckFixedPrimarySelection == nil {
			return sessionlaunch.ErrHeld
		}
		qualified, err := installed.CheckFixedPrimarySelection(ctx, launch.Predecessor.Host.Descriptor.AppStorePath)
		if err != nil || !qualified {
			return sessionlaunch.ErrHeld
		}
	}
	if worker.AllowPrimarySelection || worker.NativeTeamFallback || worker.NativeDirect {
		menu = installed.providerMenu(receipt.Snajpagent)
		if menu == nil || len(menu.Profiles) != 2 || menu.Profiles[0].Native != providerconfig.Gateway ||
			menu.Profiles[1].Native != providerconfig.Subscription {
			return sessionlaunch.ErrHeld
		}
	}
	if err != nil || receipt.ReceiptID != sample.ReceiptID || planDigest(string(raw)) != sample.ReceiptSHA256 ||
		receipt.operationID() != sample.InitialRequestID ||
		!snajpagentArchiveOriginSupported(receipt, installed.ManagedSessionV1) ||
		len(receipt.Request.InitialInput.AttachmentIDs) != 0 && !initialFilesProved ||
		worker.ConfigDigest != receipt.Snajpagent.ConfigDigest || worker.IRCControl != (receipt.Snajpagent.IRCControlVersion != 0) ||
		!matchesSnajpagentNewTeamWorker(worker, receipt.Request.Team) ||
		worker.GoalPolicyV1 != receipt.Snajpagent.GoalPolicyV1 ||
		worker.AllowPrimarySelection && (receipt.Request.Team != nil || receipt.retainedForkSource() != "") ||
		!receipt.Snajpagent.matchesProvider(worker) || receipt.Snajpagent.FixedPrimarySelection != worker.FixedPrimarySelection ||
		worker.NativeTeamFallback && (installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil) ||
		worker.NativeDirect && installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil ||
		receipt.Request.Team != nil && worker.GoalPolicyV1 && installed.checkNativeTeamGoals(ctx) != nil ||
		worker.IRCControl && (installed.CheckTeam == nil || installed.CheckTeam(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	if fork := receipt.Request.WholeFork; fork != nil {
		role := fork.role("lead")
		if sample.InitialSequence != 2 || role == nil || role.Ref.Child != launch.Owner.SessionID ||
			fork.DestinationApp != originalApp ||
			!worker.Fork.IsZero() ||
			!(worker.Action == supervisor.WorkerStart && worker.ForkRole == role.Ref ||
				worker.Action == supervisor.WorkerResume && worker.ForkRole.IsZero()) {
			return sessionlaunch.ErrHeld
		}
	} else if fork := receipt.Request.Fork; fork != nil {
		if sample.InitialSequence != 2 || worker.AllowPrimarySelection || worker.IRCControl ||
			!(worker.Action == supervisor.WorkerStart && worker.Fork == fork.Seed ||
				worker.Action == supervisor.WorkerResume && worker.Fork.IsZero()) {
			return sessionlaunch.ErrHeld
		}
	} else if !worker.Fork.IsZero() || !worker.ForkRole.IsZero() {
		return sessionlaunch.ErrHeld
	}
	commitment, err := receipt.managedCommitment()
	if err != nil || worker.ManagedNewV1 != commitment {
		return sessionlaunch.ErrHeld
	}
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	ini, err := snajpagentAcceptedProvider(config, receipt, menu)
	if err != nil || !bytes.Equal(ini, launch.Config) {
		return sessionlaunch.ErrHeld
	}
	if worker.NativeDirect {
		return ctx.Err() // The caller holds the direct enrollment pin for this attempt.
	}
	if worker.NativeTeamFallback {
		err := installed.checkSelectionMenu(ctx, receipt.Snajpagent)
		if err != nil {
			trace.set("lead_provider_menu", err)
			return sessionlaunch.ErrHeld
		}
		if installed.CheckSubscriptionEnrollment == nil {
			trace.set("lead_enrollment_observation", nil)
			return sessionlaunch.ErrHeld
		}
		state, err := installed.CheckSubscriptionEnrollment(ctx)
		if err != nil {
			trace.set("lead_enrollment_observation", err)
			if cold && snajpagentFixedGatewayFallback(worker, receipt) &&
				errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return errSnajpagentColdReadDeadline
			}
			return sessionlaunch.ErrHeld
		}
		if !snajpagentEnrollmentAdmitsGateway(state, cold && snajpagentFixedGatewayFallback(worker, receipt)) {
			trace.set("lead_enrollment_verdict", nil)
			return sessionlaunch.ErrHeld
		}
	} else if menu != nil {
		return s.admitInstalledSnajpagentConfig(ctx, config, receipt)
	}
	err = checkInstalledSnajpagentEnrollment(ctx, config, installed)
	if err != nil {
		trace.set("lead_gateway", err)
	}
	return err
}

func (s *Server) openSnajpagentDirectResumeEnrollment(ctx context.Context, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord) (*SnajpagentEnrollmentPin, providerconfig.Model, error) {
	var model providerconfig.Model
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || !record.nativeDirect() || !record.matchesReceiptProvider(receipt.Snajpagent) ||
		receipt.ReceiptID != record.Sample.ReceiptID || planDigest(string(raw)) != record.Sample.ReceiptSHA256 ||
		s.config.SnajpagentNew.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
		return nil, model, sessionlaunch.ErrHeld
	}
	pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil || pin == nil {
		return nil, model, sessionlaunch.ErrHeld
	}
	return pin, providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort}, nil
}

func snajpagentArchiveDigest(record SnajpagentArchiveRecord) (string, error) {
	encoded, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	return planDigest(string(encoded)), nil
}

func readSnajpagentRuntimeRevive(scope SnajpagentReceiptScope, operation string, record SnajpagentArchiveRecord) (*session.LifecycleProgress, error) {
	progress, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
	if err != nil || progress == nil || progress.Operation != "revive" || progress.Phase != "runtime_starting" ||
		progress.JournalID != operation || operation == record.OperationID || progress.ManagedRevive == nil ||
		progress.ManagedRevive.ArchiveOperation != record.OperationID {
		return nil, sessionlaunch.ErrHeld
	}
	digest, err := snajpagentArchiveDigest(record)
	if err != nil || progress.ManagedRevive.ArchiveSHA256 != digest {
		return nil, sessionlaunch.ErrHeld
	}
	return progress, nil
}

func recheckSnajpagentRuntimeRevive(scope SnajpagentReceiptScope, original *session.LifecycleProgress, record SnajpagentArchiveRecord) error {
	progress, err := readSnajpagentRuntimeRevive(scope, original.JournalID, record)
	if err != nil || progress.Evidence != original.Evidence {
		return sessionlaunch.ErrHeld
	}
	return nil
}

// ResumeSnajpagentArchivedLead stages or reconciles one successor from the
// terminal archive record. It never repeats New or the native resume write
// after its durable worker issue checkpoint.
func ResumeSnajpagentArchivedLead(ctx context.Context, options SnajpagentManagedResumeOptions) (sessionlaunch.LeadCustody, error) {
	var zero sessionlaunch.LeadCustody
	config, installed := options.Config, options.Config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil || installed.CheckHistoryPair == nil ||
		options.Transition == nil || options.Creation == nil || options.Runtime == nil || ctx.Done() == nil ||
		!messageDigestPattern.MatchString(options.ArchiveOperationID) || !messageDigestPattern.MatchString(options.OperationID) {
		return zero, sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	record, _, err := readSnajpagentArchivedRecord(scope, options.ArchiveOperationID)
	if err != nil || record.Receipt == nil || record.Phase != "drained" ||
		record.nativeTeamFallback() && (installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil) {
		return zero, sessionlaunch.ErrHeld
	}
	progress, err := readSnajpagentRuntimeRevive(scope, options.OperationID, record)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	archiveSHA256 := progress.ManagedRevive.ArchiveSHA256
	roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
	var teamRead *snajpagentArchiveTeamRead
	releaseTeam := func() {}
	fullRoom := record.Cohort != nil && record.Cohort.RoomIRC != nil
	runningRoom := false
	requireTeam := record.Cohort != nil
	var enrolled *SnajpagentEnrollmentPin
	var directModel providerconfig.Model
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil || installed.CheckHistoryPair(ctx) != nil ||
			requireTeam && (installed.CheckTeam == nil || installed.CheckTeam(ctx) != nil) ||
			enrolled != nil && (installed.checkDirectProvider(ctx) != nil || enrolled.check(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		current, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
		if err != nil || current == nil || current.Phase != progress.Phase || current.Evidence != progress.Evidence {
			return sessionlaunch.ErrHeld
		}
		if record.Cohort == nil {
			if _, err := os.Lstat(roster); !errors.Is(err, os.ErrNotExist) {
				return sessionlaunch.ErrHeld
			}
		} else if teamRead != nil {
			current, err := teamRead.store.LoadSnajpagent(scope.Slug)
			archived, _, archiveErr := readSnajpagentArchivedRecord(scope, options.ArchiveOperationID)
			if err != nil || archiveErr != nil || !reflect.DeepEqual(archived, record) {
				return sessionlaunch.ErrHeld
			}
			if !reflect.DeepEqual(current, teamRead.roster) && !runningRoom {
				return sessionlaunch.ErrHeld
			}
		}
		if session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	server := &Server{config: config}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		var zero SnajpagentReceiptAdmission
		if selected != scope || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil {
			return zero, sessionlaunch.ErrHeld
		}
		removed, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || removed != receipt.DeletionHistorySHA256 || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		digest := sha256.Sum256(raw)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: removed,
			ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: hex.EncodeToString(digest[:])}, nil
	}
	facts, err := ReadSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var predecessor sessionlaunch.LeadCustody
	if record.Cohort == nil {
		predecessor, err = openSnajpagentReadyLead(ctx, scope, binding, admit, true)
	} else {
		var release func()
		teamRead, release, err = openSnajpagentArchiveTeamRead(ctx, scope, binding, false)
		if err != nil {
			return zero, err
		}
		releaseTeam = release
		defer func() { releaseTeam() }()
		predecessor, err = openSnajpagentLeadCustody(ctx, scope, binding, admit, true,
			func(ctx context.Context, original, current session.BackendBinding) error {
				teamRead.original = original
				return teamRead.verify(ctx, original, current)
			}, func(receipt snajpagentCreationReceipt) bool {
				return receipt.hasInitialInput() ||
					receipt.Request.WholeFork != nil && snajpagentArchiveOriginSupported(receipt, installed.ManagedSessionV1)
			})
	}
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	controller := snajpagentCommandContinuity(scope, facts.ReceiptSHA256, check, installed.CheckReleasedRecovery)
	archive := record.resumeArchive()
	predecessor, err = controller.ArchivedLead(ctx, predecessor, archive)
	if err != nil {
		return zero, err
	}
	if predecessor.Spec.Descriptor.AppStorePath != config.PackageRoot || !record.matchesProvider(predecessor.Spec.Worker) {
		return zero, sessionlaunch.ErrHeld
	}
	requireTeam = requireTeam || predecessor.Spec.Worker.IRCControl
	if check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	retainedTarget, err := (sessionlifecycle.Retained{Binding: predecessor.Binding,
		Descriptor: predecessor.Spec.Descriptor, Invocation: predecessor.Running.InvocationRef}).Target()
	ready, errReady := json.Marshal(predecessor)
	readyDigest := sha256.Sum256(ready)
	sample := record.LeadCut()
	sequence, operation, originErr := predecessor.Origin()
	if err != nil || errReady != nil || originErr != nil || sample.Target != retainedTarget || record.Drained == nil || *record.Drained != retainedTarget ||
		sample.Owner != predecessor.Owner || sample.Worker.Host != predecessor.Supervisor || sample.Worker.Worker != predecessor.Worker ||
		sample.Worker.EnvironmentDigest == "" || sample.LeadIncarnation != predecessor.Spec.LeadIncarnation ||
		sample.InitialRequestID != operation || sample.InitialSequence != sequence ||
		sample.ReceiptID != facts.Creation.ReceiptID || sample.ReceiptSHA256 != facts.ReceiptSHA256 ||
		sample.ReadySHA256 != hex.EncodeToString(readyDigest[:]) {
		return zero, sessionlaunch.ErrHeld
	}
	cut, err := snajpagentManagedResumeCut(record, predecessor.Spec.Worker)
	if err != nil {
		return zero, err
	}
	if record.nativeDirect() {
		enrolled, directModel, err = server.openSnajpagentDirectResumeEnrollment(ctx, scope, record)
		if err != nil {
			return zero, err
		}
		defer enrolled.Close()
		if err := enrolled.sampleValid(ctx); err != nil {
			return zero, err
		}
	}
	if fullRoom && teamRead.roster.RoomIRC != nil && teamRead.roster.RoomIRC.State == "enabled" {
		current, err := openSnajpagentCommandTeamLead(ctx, scope, binding, admit, teamRead.verify, installed.CheckReleasedRecovery)
		if err != nil || !matchesSnajpagentRoomReviveLink(ctx, &controller, current, record, options.OperationID, archiveSHA256) {
			return zero, sessionlaunch.ErrHeld
		}
		releaseTeam()
		releaseTeam = func() {}
		runningRoom = true
		return current, finishSnajpagentRoomRevive(ctx, options, scope, current, record, check)
	}
	boundaries := snajpagentCommandBoundaries(installed.RecoveryWriterBoundaries, scope, facts.ReceiptSHA256, check)
	continuity, err := readSnajpagentCommandWriterIssuers(ctx, &controller, predecessor, &archive, boundaries)
	files := snajpagentArchiveFiles{epoch: facts.DeletionHistorySHA256, storeVersion: installed.deliveryStoreVersion()}
	if err != nil || checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, &files, record.Cohort != nil, continuity) != nil ||
		installed.ManagedSessionV1 && verifySnajpagentArchivedCommunication(ctx, scope, sample, continuity, check, installed.deliveryStoreVersion()) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	controller.Host, controller.Worker, controller.RequireInstalledStartAdmission = host, host, true
	controller.Admit = func(ctx context.Context, selected agentbackend.SessionRef, id string) error {
		if selected != facts.Creation.Session || id != facts.Creation.ReceiptID || check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		_, err := admit(ctx, scope)
		return err
	}
	link := sessionlaunch.ManagedResumeLink{ArchiveOperation: options.ArchiveOperationID, ArchiveSHA256: archiveSHA256}
	var teamPins *snajpagentResumeTeamPins
	if teamRead != nil {
		if err := checkSnajpagentArchiveCohortAttempts(ctx, scope, predecessor, teamRead, record, check, nil, installed.CheckReleasedRecovery, installed.RecoveryWriterBoundaries); err != nil {
			return zero, err
		}
		teamPins = &snajpagentResumeTeamPins{record: record, check: check, executable: sample.Journal.Executable, enrollment: enrolled}
		defer teamPins.close()
		controller.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{Binding: teamRead.verify,
			Check: teamPins.checkSpec, ReleaseStopped: teamPins.release, VerifyReady: teamPins.verifyReady}
	}
	resume, found, err := controller.InspectManagedResume(ctx, predecessor, options.OperationID, link)
	if err != nil {
		return zero, err
	}
	request := resume.Request
	if !found {
		request, err = newSnajpagentManagedResume(options.OperationID, predecessor, sample, cut)
		if err != nil {
			return zero, err
		}
		request.Archive = &link
	}
	if teamRead != nil {
		plan, err := server.readSnajpagentResumeTeam(ctx, scope, record, len(resume.Members), predecessor.OriginalApp())
		if err != nil || !reflect.DeepEqual(plan.roster, teamRead.roster) {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		teamPins.plan = plan
		if !found {
			request.Cohort, err = plan.build(record)
			if err != nil {
				return zero, err
			}
		}
		if teamPins.checkSpec(ctx, request) != nil || teamPins.open(ctx, len(resume.Members)) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if request.Spec.Worker.ManagedResume.Cut != cut {
		return zero, sessionlaunch.ErrConflict
	}
	leadUnissued := !found || resume.Phase != sessionlaunch.WorkerIssued && resume.Phase != sessionlaunch.LeadProved && resume.Phase != sessionlaunch.Ready
	if leadUnissued {
		launch, err := supervisor.ReadWorkerLaunch(predecessor.Spec.InstanceDirectory, sample.Worker.Host,
			sample.Worker.Worker, sample.Owner, filepath.Join(predecessor.Spec.Descriptor.AppStorePath, "bin", "snajpagent"),
			installed.AuthDirectory)
		if err != nil || launch.Request != predecessor.Spec.Worker || launch.Predecessor != sample.Worker ||
			launch.Owner != sample.Owner || launch.Native.ConfigDigest != predecessor.Spec.Worker.ConfigDigest {
			return zero, sessionlaunch.ErrHeld
		}
		if err := server.checkSnajpagentResumeLaunch(ctx, scope, sample, launch, predecessor.OriginalApp()); err != nil {
			return zero, err
		}
		runtime := snajpagentNewRuntime{AppStorePath: predecessor.Spec.Descriptor.AppStorePath,
			HostStateRoot: installed.HostStateRoot,
			PackageRoot: newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot,
				request.Spec.PackageRoot, predecessor.Spec.Descriptor.AppStorePath)}
		if err := provisionSnajpagentNew(ctx, runtime, request.Spec, launch.Native.Dotdir, launch.Config, !found, func() error {
			return check(ctx)
		}); err != nil {
			return zero, err
		}
	}
	var pin *ownerlaunch.StoppedJournalPin
	if leadUnissued {
		pin, err = ownerlaunch.OpenStoppedJournal(ctx, sample.Journal, func(ctx context.Context, current ownerlaunch.StoppedJournalSnapshot) error {
			if current != sample.Journal || check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			archived, _, err := readSnajpagentArchivedRecord(scope, options.ArchiveOperationID)
			if err != nil || !reflect.DeepEqual(archived, record) {
				return sessionlaunch.ErrHeld
			}
			if err := checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, nil, record.Cohort != nil, continuity); err != nil {
				return err
			}
			if err := files.recheck(ctx); err != nil {
				return err
			}
			observed, err := host.Inspect(ctx, sample.Target.Invocation.RequestRef)
			if err != nil || observed.Outcome != hostcontroller.Stopped || observed.InvocationRef != sample.Target.Invocation {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
		if err != nil {
			return zero, err
		}
		defer pin.Close()
	}
	releaseStopped := func() error {
		if pin == nil {
			return sessionlaunch.ErrHeld
		}
		if err := pin.Recheck(ctx); err != nil {
			return err
		}
		pin.Close()
		pin = nil
		return nil
	}
	result, err := controller.ResumeManaged(ctx, predecessor, request, releaseStopped)
	checkErr := check(ctx)
	if err != nil || checkErr != nil {
		return zero, errors.Join(err, checkErr)
	}
	if enrolled != nil && enrolled.sampleValid(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var fixedMenu *providerconfig.LaunchMenu
	if result.Spec.Worker.FixedPrimarySelection {
		origin, _, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil {
			return zero, sessionlaunch.ErrHeld
		}
		menu, _, err := server.snajpagentFixedPrimaryMenu(ctx, result, origin)
		if err != nil {
			return zero, err
		}
		fixedMenu = &menu
	}
	if err := verifySnajpagentManagedResume(ctx, result, record.Receipt.Proof.Watermark, check, enrolled, directModel, fixedMenu, &files); err != nil {
		return zero, err
	}
	if fullRoom {
		if !matchesSnajpagentRoomReviveLink(ctx, &controller, result, record, options.OperationID, archiveSHA256) {
			return zero, sessionlaunch.ErrHeld
		}
		releaseTeam()
		releaseTeam = func() {}
		runningRoom = true
		if err := finishSnajpagentRoomRevive(ctx, options, scope, result, record, check); err != nil {
			return zero, err
		}
	}
	return result, nil
}

func verifySnajpagentManagedResume(ctx context.Context, successor sessionlaunch.LeadCustody,
	watermark sessionview.DirectWatermark, check func(context.Context) error, enrollment *SnajpagentEnrollmentPin, directModel providerconfig.Model, fixedMenu *providerconfig.LaunchMenu, files *snajpagentArchiveFiles,
) error {
	dotdir := filepath.Join(successor.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(successor.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	client, recheck, err := ownerlaunch.ConnectView(ctx, dotdir, executable, successor.Owner,
		successor.Running.ControlGroup)
	if err != nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	state, stateErr := client.NextState(ctx)
	recheckErr := recheck(ctx)
	if recheckErr == nil {
		recheckErr = files.verifyMount(ctx, successor.Owner, recheck)
	}
	closeErr := client.Close()
	authorityErr := check(ctx)
	selectable := successor.Spec.Worker.AllowPrimarySelection
	if stateErr != nil || recheckErr != nil || closeErr != nil || authorityErr != nil || state.Active || state.ActiveTurnID != "" ||
		state.Sequence != watermark.Sequence || state.End != watermark.End || state.SHA256 != watermark.SHA256 ||
		successor.Spec.Worker.NativeDirect && (enrollment == nil || !enrollment.matches(state)) ||
		(successor.Spec.Worker.NativeDirect || successor.Spec.Worker.FixedPrimarySelection) &&
			!archiveProviderAt(state, successor.Spec.Worker, fixedMenu, directModel) ||
		!snajpagentGoalMarkerMatches(state, successor.Spec.Worker.GoalPolicyV1, selectable) ||
		(successor.Spec.Worker.GoalPolicyV1 &&
			state.GoalPolicy != (sessionview.ManagedGoalPolicy{Selectable: selectable, Phase: sessionview.GoalPolicyHeld})) {
		return errors.Join(sessionlaunch.ErrHeld, stateErr, recheckErr, closeErr, authorityErr)
	}
	detachedErr := ownerlaunch.VerifyDetached(ctx, dotdir, executable, successor.Owner)
	authorityErr = check(ctx)
	if detachedErr != nil || authorityErr != nil {
		return errors.Join(sessionlaunch.ErrHeld, detachedErr, authorityErr)
	}
	return nil
}

func newSnajpagentManagedResume(operation string, predecessor sessionlaunch.LeadCustody,
	sample SnajpagentArchiveSample, cut string,
) (sessionlaunch.ManagedResumeSpec, error) {
	var zero sessionlaunch.ManagedResumeSpec
	hostID, err := uuid.NewRandom()
	if err != nil {
		return zero, err
	}
	workerID, err := uuid.NewRandom()
	if err != nil {
		return zero, err
	}
	next := predecessor.Spec
	next.Descriptor.RequestID = hostID.String()
	next.Descriptor.ReplacesRequestID = predecessor.Spec.Descriptor.RequestID
	next.PackageRoot = filepath.Join(next.InstanceDirectory, "requests", next.Descriptor.RequestID, "package-root")
	next.Worker.ID, next.Worker.Action, next.Worker.Name = workerID.String(), supervisor.WorkerResume, ""
	next.Worker.SessionID, next.Worker.PreviousRequestID = predecessor.Owner.SessionID, predecessor.Spec.Worker.ID
	next.Worker.Fork = ownerlaunch.ForkSeed{}
	next.Worker.ForkRole = ownerlaunch.ForkRoleRef{}
	next.Worker.ManagedResume = supervisor.ManagedResumeProjection{Predecessor: sample.Worker,
		Owner: sample.Owner, ReadySHA256: sample.ReadySHA256, Cut: cut}
	return sessionlaunch.ManagedResumeSpec{OperationID: operation, Spec: next}, nil
}

func snajpagentManagedResumeCut(record SnajpagentArchiveRecord, worker supervisor.WorkerRequest) (string, error) {
	if !record.matchesProvider(worker) || record.Receipt == nil || record.Receipt.Status != sessionview.Prepared || !record.Receipt.ScopedFor(record.Request) {
		return "", sessionlaunch.ErrHeld
	}
	proof, journal := record.Receipt.Proof, record.LeadCut().Journal
	if !proof.DirectCovered || proof.InitialSequence != record.Sample.InitialSequence ||
		proof.InitialRequestID != record.Sample.InitialRequestID || (worker.AllowPrimarySelection || record.authBound()) != (proof.AuthRevision != "") {
		return "", sessionlaunch.ErrHeld
	}
	if record.Cohort != nil && record.authBound() {
		for _, member := range record.Cohort.Members {
			if member.Receipt == nil || member.Receipt.Status != sessionview.Prepared || !member.Receipt.ScopedFor(member.Request) ||
				!member.matchesProof(member.Receipt.Proof, true) || !member.Receipt.Proof.DirectCovered ||
				member.Receipt.Proof.AuthRevision != proof.AuthRevision {
				return "", sessionlaunch.ErrHeld
			}
		}
	}
	return snajpagentResumeJournalCut(journal, proof)
}

func snajpagentResumeJournalCut(journal ownerlaunch.StoppedJournalSnapshot, proof sessionview.PrepareShutdownProof) (string, error) {
	if !proof.DirectCovered || proof.Watermark != archiveShutdownWatermark(journal) {
		return "", sessionlaunch.ErrHeld
	}
	return encodeSnajpagentResumeCut(journal, proof.InitialSequence, proof.InitialRequestID, proof.Startup, proof.AuthRevision)
}

func encodeSnajpagentResumeCut(journal ownerlaunch.StoppedJournalSnapshot, sequence uint64, operation string,
	startup sessionview.StartupAnchor, authRevision string,
) (string, error) {
	parts := []string{
		strconv.FormatUint(journal.Directory.Device, 10), strconv.FormatUint(journal.Directory.Inode, 10),
		strconv.FormatUint(journal.Lock.Device, 10), strconv.FormatUint(journal.Lock.Inode, 10),
		strconv.FormatUint(journal.Journal.Device, 10), strconv.FormatUint(journal.Journal.Inode, 10),
		strconv.FormatUint(journal.Sequence, 10), strconv.FormatUint(journal.End, 10),
		journal.SHA256,
	}
	if startup.Valid() {
		parts = append(parts, "peer", strconv.FormatUint(startup.End, 10), startup.SHA256, startup.ContextSHA256)
	} else {
		parts = append(parts, strconv.FormatUint(sequence, 10), operation)
	}
	if authRevision != "" {
		parts = append(parts, authRevision)
	}
	cut := strings.Join(parts, ":")
	if !ownerlaunch.ValidResumeCut(cut) {
		return "", fmt.Errorf("%w: invalid managed resume cut", sessionlaunch.ErrHeld)
	}
	return cut, nil
}

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type snajpagentArchiveLocks struct {
	transition, creation, runtime *os.File
}

// The parent confirms the named transition SH, creation EX and runtime EX
// on these exact descriptions. It keeps them held through return and cancels
// each original admission lifetime synchronously on withdrawal.
type snajpagentArchiveAccess struct {
	locks   snajpagentArchiveLocks
	target  sessionlifecycle.StopTarget
	confirm func(context.Context, sessionlifecycle.ArchiveRequest, sessionlifecycle.StopTarget, snajpagentArchiveLocks) error
	read    SnajpagentReceiptAdmit
	// The installed lifecycle command supplies its own locked admission.
	// The private sample uses the ordinary pre-preparation fence.
	ownsLifecycle                 bool
	communicationExpected         *SnajpagentArchiveSample
	requireCommunicationExpired   bool
	archiveLifetime, readLifetime context.Context
	team                          *snajpagentArchiveTeamRead
	previous                      *SnajpagentArchiveRecord
}

type snajpagentArchiveTeamRead struct {
	store         *teamruntime.Store
	roster        teamruntime.SnajpagentRoster
	original      session.BackendBinding
	communication archiveCommunicationPlan
}

func (t *snajpagentArchiveTeamRead) verify(ctx context.Context, original, current session.BackendBinding) error {
	roster, err := t.store.LoadSnajpagent(t.roster.Slug)
	if err != nil || !reflect.DeepEqual(roster, t.roster) || roster.VerifyBinding(original, current) != nil ||
		!reflect.DeepEqual(t.original, original) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

type snajpagentArchiveHost interface {
	ValidateRequest(supervisor.Descriptor, hostcontroller.RequestRef) error
	InspectCurrent(context.Context, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
	ObserveReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
	ExchangeWorker(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerOperation, supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error)
}

type snajpagentArchiveServices struct {
	memberMenu          *providerconfig.LaunchMenu
	boundaries          SnajpagentRecoveryWriterBoundaries
	recovery            SnajpagentReleasedRecoveryCheck
	host                snajpagentArchiveHost
	running             *hostcontroller.HostObservation // Only within one passive Full sample.
	hostRoot, gateway   string
	authDirectory       string
	storeVersion        int
	turns, restart      bool
	restartVerifier     string
	restartPackage      string
	restartRelay        snajpagentRestartRelay
	restartLaunch       ownerlaunch.Request
	restartPolicy       func(context.Context, sessionview.State) error
	restartInitialFiles func(context.Context, snajpagentCreationReceipt, agentbackend.ConversationRef, *snajpagentArchiveFiles) error
	detached            func(context.Context, string, string, ownerlaunch.Owner) error
	launch              func(string, supervisor.Observation, supervisor.WorkerRequestRef, ownerlaunch.Owner, string, string) (supervisor.WorkerLaunchProjection, error)
	open                func(context.Context, *history.HelperPool, snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error)
	snapshot            func(context.Context, ownerlaunch.JournalSnapshot, string) (ownerlaunch.StoppedJournalSnapshot, error)
	queueEmpty          func(context.Context, ownerlaunch.JournalSnapshot, string, func(context.Context) error) error

	requireEmptyQueue  bool // No native shutdown fence on a subscription refusal.
	holdLastTurnFailed bool // Only the initial Full Room Archive sample.
	verifyArchive      func(context.Context, ownerlaunch.StoppedJournalSnapshot) error
}

type SnajpagentArchiveSample struct {
	Target              sessionlifecycle.StopTarget         `json:"target"`
	Owner               ownerlaunch.Owner                   `json:"owner"`
	LeadIncarnation     string                              `json:"lead_incarnation"`
	ReadySHA256         string                              `json:"ready_sha256"`
	InitialRequestID    string                              `json:"initial_request_id"`
	InitialSequence     uint64                              `json:"initial_seq"`
	ReceiptID           string                              `json:"receipt_id"`
	ReceiptSHA256       string                              `json:"receipt_sha256"`
	Socket              string                              `json:"socket"`
	ControlGroup        string                              `json:"control_group"`
	Journal             ownerlaunch.StoppedJournalSnapshot  `json:"journal"`
	CommunicationSHA256 string                              `json:"communication_sha256,omitempty"`
	ComposerSHA256      string                              `json:"composer_sha256,omitempty"`
	Worker              supervisor.ManagedResumePredecessor `json:"worker"`
	NativeDirect        bool                                `json:"native_direct,omitempty"`
	PrimaryDaybreak     bool                                `json:"primary_daybreak,omitempty"`
}

// preflightSnajpagentArchive samples the original closed lead before any
// preparation. Neither the result nor any underlying observation grants an
// effect or reserves that idle boundary after return. The v1 store keeps every
// logical row and intent intact. SQLite may perform normal WAL housekeeping
// on open and close.
func (s *Server) preflightSnajpagentArchive(ctx context.Context, request sessionlifecycle.ArchiveRequest,
	access snajpagentArchiveAccess, services snajpagentArchiveServices,
) (sample SnajpagentArchiveSample, result error) {
	creation := request.Creation
	scope := SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: creation.Session.Slug,
	}
	if !scope.valid() || request.Mode != "archived" || !messageDigestPattern.MatchString(request.OperationID) ||
		creation.Session.Workspace != scope.Workspace || creation.Session != access.target.Session ||
		!messageDigestPattern.MatchString(creation.LeadIncarnation) || access.confirm == nil || access.read == nil ||
		services.host == nil || !filepath.IsAbs(services.hostRoot) || filepath.Clean(services.hostRoot) != services.hostRoot ||
		services.hostRoot == "/" || !codexproviders.ValidID(services.gateway) || services.gateway == "openai" ||
		!s.snajpagentArchiveCatalogCurrent(ctx) || !access.current(ctx) {
		return sample, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopArchive := context.AfterFunc(access.archiveLifetime, cancel)
	defer stopArchive()
	stopRead := context.AfterFunc(access.readLifetime, cancel)
	defer stopRead()

	local := func(ctx context.Context) bool {
		return s.archiveLocksCurrent(scope.Slug, access.locks) && access.current(ctx)
	}
	check := func(ctx context.Context) error {
		if !local(ctx) || access.confirm(ctx, request, access.target, access.locks) != nil || !local(ctx) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if check(ctx) != nil {
		return sample, sessionlaunch.ErrHeld
	}
	ref := agentbackend.ConversationRef{Session: creation.Session, Backend: snajpagentNewBackend,
		Member: "lead", Incarnation: creation.LeadIncarnation}
	release := func() {}
	if access.team == nil {
		var err error
		release, err = s.lockSnajpagentDeliveryDestination(ctx, ref)
		if err != nil {
			return sample, sessionlaunch.ErrHeld
		}
	}
	defer func() {
		result = finishSnajpagentArchive(release, func() bool { return local(ctx) }, result)
		if result != nil {
			sample = SnajpagentArchiveSample{}
		}
	}()

	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		proof, err := access.read(ctx, selected)
		if err != nil || proof.ExpectedReceiptID != creation.ReceiptID || proof.ExpectedReceiptSHA256 == "" ||
			!local(ctx) {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return proof, nil
	}
	lead, retained, err := s.openSnajpagentArchiveLead(ctx, scope, request, access, services, admit)
	if err != nil {
		return sample, sessionlaunch.ErrHeld
	}
	sequence, operation, err := lead.Origin()
	if err != nil {
		return sample, err
	}
	forkOrigin, err := retainedForkPageOrigin(retained.receipt, "lead")
	if err != nil {
		return sample, err
	}
	proof := retained.admission
	installed := s.config.SnajpagentNew
	var menu *providerconfig.LaunchMenu
	var selectableConfig []byte
	if lead.Spec.Worker.FixedPrimarySelection {
		projected, ini, err := s.snajpagentFixedPrimaryMenu(ctx, lead, retained.receipt)
		if err != nil {
			return sample, err
		}
		menu, selectableConfig = &projected, ini
	} else if lead.Spec.Worker.AllowPrimarySelection {
		if installed == nil || installed.checkSelectionMenu(ctx, retained.receipt.Snajpagent) != nil ||
			lead.Spec.Worker.ConfigDigest != retained.receipt.Snajpagent.ConfigDigest {
			return sample, sessionlaunch.ErrHeld
		}
		frozen, err := snajpagentSelectableOrigin(installed.receiptMenu(retained.receipt), retained.receipt)
		if err != nil {
			return sample, sessionlaunch.ErrHeld
		}
		selectableConfig, err = snajpagentAcceptedProvider(selectableProviderConfig(frozen), retained.receipt, &frozen)
		if err != nil {
			return sample, sessionlaunch.ErrHeld
		}
		menu = &frozen
	}
	if lead.Spec.Worker.NativeTeamFallback &&
		(installed == nil || installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil) {
		return sample, sessionlaunch.ErrHeld
	}
	direct := lead.Spec.Worker.NativeDirect
	if direct && (!retained.receipt.Snajpagent.matchesProvider(lead.Spec.Worker) ||
		installed == nil || installed.CheckNativeDirect == nil || installed.CheckNativeDirect(ctx) != nil) {
		return sample, sessionlaunch.ErrHeld
	}
	if retained.receipt.Request.Team != nil && lead.Spec.Worker.GoalPolicyV1 && s.config.SnajpagentNew.checkNativeTeamGoals(ctx) != nil {
		return sample, sessionlaunch.ErrHeld
	}
	readLaunch := services.launch
	if readLaunch == nil {
		readLaunch = supervisor.ReadWorkerLaunch
	}
	projection, err := readLaunch(
		lead.Spec.InstanceDirectory, lead.Supervisor, lead.Worker, lead.Owner,
		filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), services.authDirectory,
	)
	if err != nil || projection.Request != lead.Spec.Worker || projection.Native.AuthDirectory != services.authDirectory ||
		projection.Predecessor.Worker != lead.Worker || menu != nil && !bytes.Equal(projection.Config, selectableConfig) || !local(ctx) {
		return sample, sessionlaunch.ErrHeld
	}
	if err := services.checkUpdateModels(projection); err != nil {
		return sample, err
	}
	ref.NativeID = lead.Owner.SessionID
	issued := lead
	if access.team != nil {
		issued.Binding = access.team.original
	}
	recheck := func(ctx context.Context) error {
		return recheckSnajpagentReceiptAdmission(ctx, scope, admit, proof)
	}
	controller := snajpagentCommandContinuity(scope, retained.facts.ReceiptSHA256, recheck, services.recovery)
	boundaries := snajpagentCommandBoundaries(services.boundaries, scope, retained.facts.ReceiptSHA256, recheck)
	continuity, err := readSnajpagentCommandWriterIssuers(ctx, &controller, lead, nil, boundaries)
	if err != nil {
		return sample, err
	}
	target := stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: ref, Generation: lead.Owner.InstanceID},
		OriginalRoot: lead.Owner.SessionID, BindingRevision: issued.Binding.Revision, Owner: lead.Owner}
	stopStore := stop.Store{Root: scope.UserStateRoot}
	settled, err := stopStore.ReadSettled(target)
	if err != nil && continuity.Incoming != nil {
		settled, err = stopStore.ReadSettledVerified(ctx, target, func(_ context.Context, prior stop.Intent) error {
			interval, ok := continuity.Issuer(prior.Target.Owner)
			if !ok || interval.Outgoing == nil || !interval.Contains(prior.FinalIdle.Sequence, 0) {
				return sessionlaunch.ErrHeld
			}
			return nil // The authenticated final pin must prove the transfer before any effect.
		})
	}
	if err != nil {
		return sample, sessionlaunch.ErrHeld
	}
	model := providerconfig.Model{ID: retained.receipt.Request.Model, Effort: retained.receipt.Request.Effort}
	files := snajpagentArchiveFiles{epoch: proof.DeletionHistorySHA256}
	if services.restart && (services.restartInitialFiles == nil || services.restartInitialFiles(ctx, retained.receipt, ref, &files) != nil) {
		return sample, sessionlaunch.ErrHeld
	}
	last, communicationPlan, composer, err := readSnajpagentArchiveInputs(ctx, scope, ref, issued, proof, settled, services, menu, model, recheck, lead.Binding.Revision, &files, retained.receipt.Request.Team != nil, continuity)
	if err != nil || recheck(ctx) != nil ||
		communicationPlan.cut.Digest != "" && (s.config.SnajpagentNew == nil || s.config.SnajpagentNew.CheckTeam == nil || s.config.SnajpagentNew.CheckTeam(ctx) != nil) ||
		access.requireCommunicationExpired && (communicationPlan.cut.Active || communicationPlan.cut.DisconnectPending) {
		return sample, sessionlaunch.ErrHeld
	}
	reopen := func(ctx context.Context) error {
		current, retained, err := s.openSnajpagentArchiveLead(ctx, scope, request, access, services, admit)
		if err != nil || retained.admission != proof || !reflect.DeepEqual(current, lead) ||
			menu != nil && installed.checkSelectionMenu(ctx, retained.receipt.Snajpagent) != nil ||
			direct && installed.CheckNativeDirect(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	verifySettled := func(ctx context.Context, pin ownerlaunch.JournalSnapshot, control string, state sessionview.State) error {
		confirmed, err := s.readSnajpagentHistoryStop(ctx, target, continuity, pin, control, state, recheck)
		if settled.Issuer == (stop.Target{}) {
			if confirmed.Issuer != target {
				return sessionlaunch.ErrHeld
			}
			confirmed.Issuer = stop.Target{}
		}
		if err != nil || confirmed != settled {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	ready, err := json.Marshal(lead)
	if err != nil {
		return sample, sessionlaunch.ErrHeld
	}
	digest := sha256.Sum256(ready)
	sample = SnajpagentArchiveSample{
		Target: access.target, Owner: lead.Owner, LeadIncarnation: lead.Spec.LeadIncarnation,
		ReadySHA256:      hex.EncodeToString(digest[:]),
		InitialRequestID: operation, InitialSequence: sequence,
		ReceiptID: proof.ExpectedReceiptID, ReceiptSHA256: proof.ExpectedReceiptSHA256,
		Socket: filepath.Join(lead.Spec.InstanceDirectory, "control.sock"), ControlGroup: lead.Running.ControlGroup,
		Worker: projection.Predecessor, CommunicationSHA256: communicationPlan.cut.Digest,
		ComposerSHA256: composer.Digest,
	}
	if access.team == nil {
		sample.NativeDirect, sample.PrimaryDaybreak = direct, lead.Spec.Worker.PrimaryDaybreak
	}
	var queueCut *ownerlaunch.StoppedJournalSnapshot
	if previous := access.previous; previous != nil && previous.Request.Generation != 0 {
		expected := previous.LeadCut()
		cut := expected.Journal
		expected.Journal = ownerlaunch.StoppedJournalSnapshot{}
		if sample != expected {
			return sample, sessionlaunch.ErrHeld
		}
		queueCut = &cut
		services.requireEmptyQueue = previous.subscriptionRefused()
	}
	if services.restart {
		services.restartLaunch = projection.Native
		services.restartPolicy = func(ctx context.Context, state sessionview.State) error {
			return s.checkSnajpagentLeadGoalPolicy(ctx, retained.receipt, lead, false, state)
		}
	}
	snapshot, err := verifySnajpagentArchiveIdle(ctx, services, lead, ref, settled, last, recheck, reopen, local, access.team, continuity, verifySettled, menu, forkOrigin, queueCut, model)
	if services.restart && (snajpagentRestartPreflightRace(err) || errors.Is(err, errSnajpagentUpdateReplay)) && local(ctx) && files.recheck(ctx) == nil {
		return sample, err
	}
	if err != nil || !local(ctx) || files.recheck(ctx) != nil || !composer.coveredBy(history.Watermark{
		Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256,
	}) {
		return sample, sessionlaunch.ErrHeld
	}
	sample.Journal = snapshot
	if services.restart && (communicationPlan.cut.Active || communicationPlan.cut.DisconnectPending ||
		!communicationPlan.settledAt(sample.Journal.Sequence) || files.verifyMount(ctx, lead.Owner, recheck) != nil) {
		return SnajpagentArchiveSample{}, sessionlaunch.ErrHeld
	}
	if access.team != nil {
		access.team.communication = communicationPlan
	}
	if access.communicationExpected != nil {
		if sample != *access.communicationExpected || check(ctx) != nil {
			return SnajpagentArchiveSample{}, sessionlaunch.ErrHeld
		}
		store, err := openSnajpagentArchiveDelivery(ctx, scope, services.storeVersion, recheck)
		if err != nil {
			return SnajpagentArchiveSample{}, err
		}
		err = communicationPlan.expire(ctx, scope, ref, store, sample.CommunicationSHA256, false, recheck)
		if err := errors.Join(err, store.Close(context.WithoutCancel(ctx))); err != nil {
			return SnajpagentArchiveSample{}, err
		}
	}
	return sample, nil
}

// The destination release can outlast the original admission. Check both
// lifetimes and the borrowed names after it, without a waiting callback.
func finishSnajpagentArchive(release func(), current func() bool, result error) error {
	release()
	if result == nil && !current() {
		return sessionlaunch.ErrHeld
	}
	return result
}

func (a snajpagentArchiveAccess) current(ctx context.Context) bool {
	return a.archiveLifetime != nil && a.readLifetime != nil && a.archiveLifetime.Done() != nil &&
		a.readLifetime.Done() != nil && a.archiveLifetime.Err() == nil && a.readLifetime.Err() == nil && ctx.Err() == nil
}

func (s *Server) archiveLocksCurrent(slug string, locks snajpagentArchiveLocks) bool {
	return locks.transition != nil && locks.creation != nil && locks.runtime != nil &&
		sameSnajpagentHistoryLock(locks.transition, s.config.TransitionLock) &&
		sameSnajpagentHistoryLock(locks.creation, filepath.Join(s.config.AuthorityDir, slug+".creation.lock")) &&
		sameSnajpagentHistoryLock(locks.runtime, filepath.Join(s.config.AuthorityDir, slug+".lock"))
}

func (s *Server) openSnajpagentArchiveLead(ctx context.Context, scope SnajpagentReceiptScope, request sessionlifecycle.ArchiveRequest,
	access snajpagentArchiveAccess, services snajpagentArchiveServices, admit SnajpagentReceiptAdmit,
) (sessionlaunch.LeadCustody, admittedSnajpagentReceipt, error) {
	var zero sessionlaunch.LeadCustody
	var noReceipt admittedSnajpagentReceipt
	var noProof SnajpagentReceiptAdmission
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	if err := retained.directory.Close(); err != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	retained.directory = nil
	input := retained.receipt.Request
	direct := retained.receipt.Snajpagent.NativeDirect
	providerMatches := !direct && input.Profile == providerconfig.Gateway && input.HostProvider == services.gateway ||
		direct && input.Profile == providerconfig.Subscription && input.HostProvider == "openai"
	if retained.facts.Creation != request.Creation || !providerMatches || !snajpagentArchiveOriginSupported(retained.receipt, services.turns) ||
		input.Fork != nil && access.team != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	if !access.ownsLifecycle && s.requireSnajpagentCreationAdmission(ctx, access.locks.transition, retained.receipt) != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil || len(binding.Conversations) == 0 || access.team == nil && len(binding.Conversations) != 1 || binding.Conversations[0].Address != "lead" ||
		binding.Conversations[0].Incarnation != request.Creation.LeadIncarnation {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	frozen := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if recheckSnajpagentReceiptAdmission(ctx, selected, admit, retained.admission) != nil {
			return noProof, sessionlaunch.ErrHeld
		}
		return retained.admission, nil
	}
	var lead sessionlaunch.LeadCustody
	if access.team == nil {
		lead, err = OpenSnajpagentReadyLead(ctx, scope, binding, frozen)
	} else {
		lead, err = openSnajpagentCommandTeamLead(ctx, scope, binding, frozen, access.team.verify, services.recovery)
	}
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" ||
		!matchesWholeForkBinding(input.WholeFork, lead.Binding, true) ||
		lead.Spec.WorkspaceUID == 0 ||
		lead.Spec.WorkspaceUID != uint32(os.Geteuid()) ||
		lead.Spec.InstanceDirectory != filepath.Join(services.hostRoot, "instances", lead.Spec.Descriptor.InstanceID) ||
		lead.Spec.Worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	app := lead.Spec.Descriptor.AppStorePath
	if err := s.requireSnajpagentWriter(ctx, app); err != nil {
		packages, err := ReadSnajpagentRecoveryPackages(ctx, scope, lead, nil, frozen, services.recovery)
		if err != nil || len(packages.Recovery) == 0 || packages.CurrentApp != app ||
			s.requireSnajpagentRecoveryCommandWriter(ctx, app) != nil {
			return zero, noReceipt, sessionlaunch.ErrHeld
		}
	}
	target, err := (sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}).Target()
	if err != nil || target != access.target ||
		!emptySnajpagentClaimDirectory(scope.UserStateRoot, (primaryselection.Store{Root: scope.UserStateRoot}).RetainedDirectory(scope.Workspace)) {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	if access.team != nil {
		return lead, retained, nil
	}
	team := userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace)
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "codex-teams", filepath.Base(team))
	if err != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	var info unix.Stat_t
	err = unix.Fstatat(int(directory.Fd()), scope.Slug+".json", &info, unix.AT_SYMLINK_NOFOLLOW)
	closeErr := directory.Close()
	if !errors.Is(err, os.ErrNotExist) || closeErr != nil {
		return zero, noReceipt, sessionlaunch.ErrHeld
	}
	return lead, retained, nil
}

func snajpagentArchiveOriginSupported(receipt snajpagentCreationReceipt, qualified bool) bool {
	request := receipt.Request
	if request.WholeFork != nil {
		whole, err := supervisor.ReadNativeWholeForkMarker(request.WholeFork.DestinationApp)
		return qualified && receipt.Schema == snajpagentWholeForkReceiptSchema && err == nil && whole
	}
	if request.Fork != nil {
		return qualified && receipt.Schema == snajpagentForkReceiptSchema
	}
	if !receipt.hasInitialInput() {
		return false
	}
	initial := request.InitialInput
	if len(initial.AttachmentIDs) != 0 {
		return qualified && messageDigestPattern.MatchString(initial.PrivateInputSHA256)
	}
	return initial.Text != "" && (qualified || !request.AutomaticGoal)
}

func (s *Server) snajpagentArchiveCatalogCurrent(ctx context.Context) bool {
	if s.installedTeams == nil {
		return false
	}
	installed := s.config.SnajpagentNew
	return !s.installedTeams.Managed || s.installedTeams.Catalog.FullExecutionAccess() &&
		installed != nil && installed.CheckTeam != nil && installed.CheckTeam(ctx) == nil
}

func openSnajpagentArchiveDelivery(ctx context.Context, scope SnajpagentReceiptScope, storeVersion int,
	check func(context.Context) error,
) (*inputdelivery.ManagedStore, error) {
	return inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: storeVersion,
	}, func(ctx context.Context, run func() error) error {
		// Close only releases this handle under the borrowed exclusion.
		if ctx.Done() != nil && check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return run()
	})
}

func readSnajpagentArchiveInputs(ctx context.Context, scope SnajpagentReceiptScope, ref agentbackend.ConversationRef,
	lead sessionlaunch.LeadCustody, proof SnajpagentReceiptAdmission, settled stop.Settled, services snajpagentArchiveServices,
	menu *providerconfig.LaunchMenu, model providerconfig.Model, check func(context.Context) error, bindingThrough uint64, files *snajpagentArchiveFiles, cohort bool, continuity ...sessionlaunch.WriterContinuity,
) (uint64, archiveCommunicationPlan, archiveComposerCut, error) {
	var zero archiveCommunicationPlan
	var composer archiveComposerCut
	last, operation, err := lead.Origin()
	if err != nil {
		return 0, zero, composer, err
	}
	communications, err := communication.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return 0, zero, composer, err
	}
	cut, err := communications.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || check(ctx) != nil {
		return 0, zero, composer, sessionlaunch.ErrHeld
	}
	storeVersion := services.storeVersion
	store, err := openSnajpagentArchiveDelivery(ctx, scope, storeVersion, check)
	if err != nil {
		return 0, zero, composer, err
	}
	pending := false
	if storeVersion == 2 {
		pending, err = store.SelectionPending(ctx)
	} else if storeVersion != 1 {
		err = inputdelivery.ErrInvalid
	}
	team := false
	if err == nil && !pending && bindingThrough == lead.Binding.Revision {
		team, err = store.HasMemberAttempts(ctx, ref.Session)
	}
	var plan archiveCommunicationPlan
	if err == nil && !pending && !team {
		plan, err = readArchiveCommunication(ctx, store, cut, ref, lead, bindingThrough, continuity...)
	}
	if err == nil && !pending && !team {
		var seq uint64
		seq, err = readSnajpagentArchiveDirectCut(ctx, store, scope, ref, lead, proof, settled, files, cohort, continuity...)
		last = max(last, seq)
	}
	if err == nil && !pending && !team {
		var stopID string
		stopID, err = archiveComposerStopID(scope.UserStateRoot, ref, settled)
		if err == nil {
			composerScope := archiveComposerScope{ref: ref, owner: lead.Owner, binding: lead.Binding.Revision,
				receipt: proof, initialID: operation, configDigest: lead.Spec.Worker.ConfigDigest,
				provider: services.gateway, menu: menu, stop: settled, stopID: stopID,
				nativeDirect: lead.Spec.Worker.NativeDirect, primaryDaybreak: lead.Spec.Worker.PrimaryDaybreak,
				fixedPrimarySelection: lead.Spec.Worker.FixedPrimarySelection, directModel: model}
			if len(continuity) == 1 {
				composerScope.continuity = continuity[0]
			}
			if err = composerScope.readRetiredStops(ctx, store, scope.UserStateRoot); err == nil {
				composer, err = readArchiveComposerCut(ctx, store, ref.Session, composerScope.matches)
			}
		}
	}
	closeErr := store.Close(context.WithoutCancel(ctx))
	if pending || team || err != nil || closeErr != nil {
		return 0, zero, archiveComposerCut{}, sessionlaunch.ErrHeld
	}
	communicationSequence, err := plan.resolve(ctx, lead, check)
	if err != nil {
		return 0, zero, archiveComposerCut{}, err
	}
	return max(last, communicationSequence, composer.Last), plan, composer, ctx.Err()
}

func readSnajpagentArchiveDirectCut(ctx context.Context, store *inputdelivery.ManagedStore, scope SnajpagentReceiptScope, ref agentbackend.ConversationRef,
	lead sessionlaunch.LeadCustody, proof SnajpagentReceiptAdmission, settled stop.Settled, files *snajpagentArchiveFiles, cohort bool,
	continuity ...sessionlaunch.WriterContinuity,
) (uint64, error) {
	var last uint64
	err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if cohort && row.Key.Member != "lead" {
			// The cohort scan joins member attempts to their own sealed writers.
			return true
		}
		issuer := lead
		var interval sessionlaunch.WriterInterval
		if len(continuity) == 1 && row.Claim != nil {
			var ok bool
			interval, ok = continuity[0].ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
			if !ok || !interval.ContainsFrontier(sessionview.DirectWatermark(row.Intent.Frontier)) {
				return false
			}
			issuer.Owner = interval.Owner
		}
		seq, selection, ok := snajpagentArchiveDirectSequence(ref, issuer, proof, settled, row)
		if !ok || interval.Outgoing != nil && seq != 0 && !interval.Contains(seq, 0) {
			return false
		}
		if selection != nil && seq != 0 && files != nil && files.admit(ctx, scope, ref, row, selection, seq) != nil {
			return false
		}
		last = max(last, seq, row.Intent.Frontier.Sequence)
		return true
	})
	return last, err
}

func snajpagentArchiveDirectSequence(ref agentbackend.ConversationRef, lead sessionlaunch.LeadCustody,
	proof SnajpagentReceiptAdmission, settled stop.Settled, row inputdelivery.ManagedAttempt,
) (uint64, *snajpagentDirectFiles, bool) {
	if row.Retired || !row.InputIssued || row.Claim == nil || row.Key.Member != ref.Member ||
		row.Key.Conversation != ref.Incarnation {
		return 0, nil, false
	}
	id := row.Claim.RequestID
	if id == lead.Spec.InitialOperationID || id == settled.PauseID || id == settled.CancelID {
		return 0, nil, false
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil ||
		detail.ProtectedDirectRevision != "" && !messageDigestPattern.MatchString(detail.ProtectedDirectRevision) {
		return 0, nil, false
	}
	if detail.Files != nil && (detail.PlanContext != "" || detail.Files.Scope == "" || len(detail.Files.IDs) == 0 ||
		!messageDigestPattern.MatchString(detail.Files.CaptionSHA256) || !messageDigestPattern.MatchString(detail.Files.PrivateInputSHA256)) {
		return 0, nil, false
	}
	intent := snajpagentDirectIntent{Recipient: ref, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
		Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier),
		ProtectedDirectRevision: detail.ProtectedDirectRevision, Files: detail.Files, PlanContext: detail.PlanContext,
		Ordinary: detail.Protocol == inputdelivery.ManagedOrdinarySubmitProtocol}
	delivery := snajpagentDirectDelivery{intent: intent, key: row.Key, admission: proof,
		access: snajpagentDirectAccess{Owner: lead.Owner}}
	want := delivery.reservation(id, row.Intent.ControllerGeneration)
	if detail.PlanContext != "" {
		planKey, plan := strings.CutPrefix(detail.PlanContext, "plan:")
		turn, digest, valid := strings.Cut(planKey, ":")
		if !plan || !valid || !snajpagentNativeID.MatchString(turn) || !messageDigestPattern.MatchString(digest) ||
			intent.Text != "Implement the plan." || detail.ProtectedDirectRevision == "" {
			return 0, nil, false
		}
	}
	if !reflect.DeepEqual(want.Intent, row.Intent) || *want.Claim != *row.Claim {
		return 0, nil, false
	}
	if intent.Ordinary {
		receipt, matched, err := snajpagentSavedOrdinaryReceipt(row)
		return receipt.Sequence, nil, matched && err == nil &&
			(receipt.Status == sessionview.Committed || receipt.Status == sessionview.Rejected || receipt.Status == sessionview.Discarded)
	}
	owner := sessionview.Identity{SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID}
	var guard []string
	if detail.ProtectedDirectRevision != "" {
		guard = append(guard, detail.ProtectedDirectRevision)
	}
	request, err := delivery.directRequest(row, owner, guard...)
	if err != nil {
		return 0, nil, false
	}
	receipt, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	return receipt.Sequence, detail.Files, err == nil && (receipt.Status == sessionview.Committed || receipt.Status == sessionview.Rejected)
}

type snajpagentArchiveCurrentHost struct {
	snajpagentArchiveHost
	invocation hostcontroller.InvocationRef
	running    *hostcontroller.HostObservation
	check      func(context.Context) error
}

func (h snajpagentArchiveCurrentHost) Inspect(ctx context.Context, request hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	if request != h.invocation.RequestRef || h.check(ctx) != nil {
		return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
	}
	if h.running != nil {
		if h.running.InvocationRef != h.invocation {
			return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
		}
		return *h.running, nil
	}
	return h.InspectCurrent(ctx, h.invocation)
}

// inspectSnajpagentArchiveBoundary proves the retained host and lead afresh.
// The observation can cover only the passive checks between these boundaries.
func inspectSnajpagentArchiveBoundary(ctx context.Context, host snajpagentArchiveHost, lead sessionlaunch.LeadCustody,
	check func(context.Context) error,
) (hostcontroller.HostObservation, error) {
	var zero hostcontroller.HostObservation
	if check(ctx) != nil || host.ValidateRequest(lead.Spec.Descriptor, lead.Host) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	fresh, err := host.InspectCurrent(ctx, lead.Running.InvocationRef)
	if err != nil || fresh != lead.Running || fresh.Outcome != hostcontroller.Running {
		return zero, sessionlaunch.ErrHeld
	}
	current := snajpagentArchiveCurrentHost{snajpagentArchiveHost: host, invocation: lead.Running.InvocationRef, check: check}
	if _, err := verifySnajpagentRunningOwner(ctx, current, lead, fresh); err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return fresh, nil
}

func (h snajpagentArchiveCurrentHost) verifyOwner(ctx context.Context, lead sessionlaunch.LeadCustody) (string, error) {
	if h.check(ctx) != nil || h.ValidateRequest(lead.Spec.Descriptor, lead.Host) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return verifySnajpagentHistoryOwner(ctx, h, lead)
}

func (h snajpagentArchiveCurrentHost) ObserveReady(ctx context.Context, descriptor supervisor.Descriptor,
	observation hostcontroller.HostObservation, socket string, uid uint32,
) (supervisor.Observation, error) {
	if h.check(ctx) != nil {
		return supervisor.Observation{}, sessionlaunch.ErrHeld
	}
	return h.snajpagentArchiveHost.ObserveReady(ctx, descriptor, observation, socket, uid)
}

func (h snajpagentArchiveCurrentHost) ExchangeWorker(ctx context.Context, observation hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, operation supervisor.WorkerOperation, worker supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	if h.check(ctx) != nil {
		return supervisor.WorkerWireReply{}, sessionlaunch.ErrHeld
	}
	return h.snajpagentArchiveHost.ExchangeWorker(ctx, observation, ready, uid, operation, worker)
}

func verifySnajpagentArchiveIdle(ctx context.Context, services snajpagentArchiveServices, lead sessionlaunch.LeadCustody,
	ref agentbackend.ConversationRef, settled stop.Settled, last uint64, check, reopen func(context.Context) error,
	local func(context.Context) bool, team *snajpagentArchiveTeamRead, continuity sessionlaunch.WriterContinuity,
	verifySettled func(context.Context, ownerlaunch.JournalSnapshot, string, sessionview.State) error,
	menu *providerconfig.LaunchMenu, fork *history.ForkPageOrigin, queueCut *ownerlaunch.StoppedJournalSnapshot, model providerconfig.Model,
) (ownerlaunch.StoppedJournalSnapshot, error) {
	host := snajpagentArchiveCurrentHost{snajpagentArchiveHost: services.host, invocation: lead.Running.InvocationRef, running: services.running, check: check}
	verifyOwner := func(ctx context.Context) (string, error) { return host.verifyOwner(ctx, lead) }
	writer := snajpagentArchiveWriterIdle{dotdir: filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
		executable: filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), owner: lead.Owner,
		ref: ref, initial: lead.Input, fork: fork, settled: settled, worker: lead.Spec.Worker, menu: menu, last: last,
		directModel: model,
		emptyQueue:  services.restart || team != nil || fork != nil || continuity.Incoming != nil, queueCut: queueCut,
		continuity: continuity, verifySettled: verifySettled}
	return verifySnajpagentArchiveWriterIdle(ctx, services, writer, verifyOwner, check, reopen, local)
}

type snajpagentArchiveWriterIdle struct {
	continuity         sessionlaunch.WriterContinuity
	dotdir, executable string
	owner              ownerlaunch.Owner
	ref                agentbackend.ConversationRef
	initial            sessionview.Receipt
	startup            sessionview.StartupAnchor
	fork               *history.ForkPageOrigin
	memberDirect       func(context.Context, uint64) (*history.MemberDirectInputs, error)
	settled            stop.Settled
	last               uint64
	worker             supervisor.WorkerRequest
	menu               *providerconfig.LaunchMenu
	directModel        providerconfig.Model
	emptyQueue         bool
	// A validated binding names this exact cut. Prepared proves its Queue;
	// an unresolved binding defers that proof to the caller's passive lookup.
	queueCut      *ownerlaunch.StoppedJournalSnapshot
	verifySettled func(context.Context, ownerlaunch.JournalSnapshot, string, sessionview.State) error
}

func verifySnajpagentArchiveWriterIdle(ctx context.Context, services snajpagentArchiveServices, writer snajpagentArchiveWriterIdle,
	verifyOwner func(context.Context) (string, error), check, reopen func(context.Context) error, local func(context.Context) bool,
) (ownerlaunch.StoppedJournalSnapshot, error) {
	var zero ownerlaunch.StoppedJournalSnapshot
	group, err := verifyOwner(ctx)
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	dotdir, executable := writer.dotdir, writer.executable
	if services.detached == nil {
		services.detached = ownerlaunch.VerifyDetached
	}
	if services.open == nil {
		services.open = openSnajpagentProtectedSource
	}
	if services.detached(ctx, dotdir, executable, writer.owner) != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	// This reader still requires full protected coverage. The command issuer
	// interval cannot establish it across a context recovery boundary.
	if snajpagentHasRecoveryIssuerBoundary(writer.continuity) {
		return zero, sessionlaunch.ErrHeld
	}
	var continuity *history.ProtectedContinuity
	if writer.continuity.Incoming != nil {
		if !services.turns {
			return zero, sessionlaunch.ErrHeld
		}
		if writer.startup.Valid() {
			continuity, err = snajpagentProtectedPeerContinuity(writer.continuity, writer.owner, writer.startup, nil)
		} else if writer.fork != nil {
			continuity, err = snajpagentProtectedForkContinuity(writer.continuity, writer.owner, nil)
		} else {
			continuity, err = snajpagentProtectedContinuity(writer.continuity, writer.owner, writer.initial.Sequence, writer.initial.RequestID, nil)
		}
		if err != nil {
			return zero, err
		}
	}
	replay := services.restart && services.restartVerifier != ""
	memberDirect := writer.memberDirect
	if replay {
		memberDirect = nil
	} // Read once at the exact replay cut below.
	pool := history.NewHelperPool()
	defer pool.Close()
	pin, err := services.open(ctx, pool, snajpagentProtectedSourceRequest{
		dotdir: dotdir, executable: executable, cgroup: group, owner: writer.owner, ref: writer.ref,
		policyRevision: "protected-pairs-v1", initialID: writer.initial.RequestID, initialSequence: writer.initial.Sequence, paging: true, turns: services.turns,
		fork: writer.fork, startup: writer.startup, continuity: continuity, memberDirect: memberDirect,
	})
	if pin.close != nil {
		defer pin.close()
	}
	bound := pin.bound
	if services.restart && snajpagentRestartPreflightRace(err) && check(ctx) == nil {
		return zero, err
	}
	if err != nil || pin.close == nil || pin.observe == nil || pin.source == nil ||
		bound.Sequence < writer.last || bound.Sequence > math.MaxInt64 || bound.End == 0 || bound.End > math.MaxInt64 ||
		!messageDigestPattern.MatchString(bound.SHA256) || pin.snapshot.Owner != writer.owner ||
		pin.snapshot.Dotdir != dotdir || pin.snapshot.Executable != executable ||
		bound != (history.Watermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}) ||
		writer.queueCut != nil && pin.snapshot != writer.queueCut.JournalSnapshot ||
		check(ctx) != nil || !archiveJournalAtEOF(pin.snapshot) {
		return zero, sessionlaunch.ErrHeld
	}
	if writer.continuity.Incoming != nil && !writer.continuity.Through(pin.snapshot) {
		return zero, sessionlaunch.ErrHeld
	}
	settled := writer.settled
	if settled.FinalIdle != (stop.Bound{}) && (settled.FinalIdle != stop.Bound(bound) || writer.continuity.Incoming != nil) {
		state, err := pin.observe(ctx)
		if services.restart && snajpagentRestartPreflightRace(err) && check(ctx) == nil {
			return zero, err
		}
		if err != nil || writer.verifySettled == nil || writer.verifySettled(ctx, pin.snapshot, group, state) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		settled.FinalIdle, settled.GoalSetRevision = stop.Bound(bound), state.ActiveGoals.GoalSetRevision
	}
	idle := func(ctx context.Context) (sessionview.State, error) {
		state, err := pin.observe(ctx)
		if err != nil {
			if services.restart && snajpagentRestartPreflightRace(err) {
				return state, err
			}
			return state, sessionlaunch.ErrHeld
		}
		if state.Startup != writer.startup || !archiveIdleAt(state, writer.owner, bound, settled, writer.worker, writer.menu, writer.directModel) {
			return state, sessionlaunch.ErrHeld
		}
		return state, nil
	}
	if services.queueEmpty == nil {
		services.queueEmpty = verifySnajpagentArchiveQueueEmpty
	}
	first, err := idle(ctx)
	if err != nil {
		return zero, err
	}
	if check(ctx) != nil || !services.restart && (services.requireEmptyQueue || writer.emptyQueue && writer.queueCut == nil) &&
		services.queueEmpty(ctx, pin.snapshot, group, check) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if services.verifyArchive != nil {
		// A valid native journal need not have a renderable chat page.
		// Verify the sealed snapshot below, after the second idle observation.
		if services.restart || !services.turns || writer.fork != nil || !writer.continuity.ForkOrigin.Role.IsZero() {
			return zero, sessionlaunch.ErrHeld
		}
	} else if replay {
		// A Full Update restores the native journal. Use the same frozen
		// launch and cursor as the successor, without reading public rows.
		if writer.fork != nil || !writer.continuity.ForkOrigin.Role.IsZero() || !services.turns {
			return zero, sessionlaunch.ErrHeld
		}
	} else if !writer.continuity.ForkOrigin.Role.IsZero() {
		if writer.fork == nil || proveWholeForkArchiveIdle(ctx, writer, pin) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	} else {
		page, err := pin.source.ReadHistoryPage(ctx, history.PageRequest{Target: writer.ref, Watermark: bound, Before: bound.Sequence + 1})
		if services.restart && snajpagentRestartPreflightRace(err) && check(ctx) == nil {
			return zero, err
		}
		if err != nil || page.Target != writer.ref || page.Watermark != bound || !services.turns && (len(page.Rows) == 0 || len(page.Rows)%2 != 0) {
			return zero, sessionlaunch.ErrHeld
		}
		// Native Prepare refuses a terminal failure even after a passive tail.
		if services.holdLastTurnFailed && page.LastTurnFailed {
			return zero, sessionlaunch.ErrHeld
		}
	}
	pool.Close()
	if reopen(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if current, err := verifyOwner(ctx); err != nil || current != group || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if services.detached(ctx, dotdir, executable, writer.owner) != nil || !local(ctx) {
		return zero, sessionlaunch.ErrHeld
	}
	final, err := idle(ctx)
	if err != nil {
		return zero, err
	}
	if snajpagentCanSelectPrimary(writer.worker) && (first.SettingsRevision != final.SettingsRevision ||
		first.Provider != final.Provider || first.Model != final.Model || first.Effort != final.Effort) ||
		!archiveJournalAtEOF(pin.snapshot) {
		return zero, sessionlaunch.ErrHeld
	}
	if services.restart {
		if services.restartPolicy != nil && services.restartPolicy(ctx, final) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if err := verifySnajpagentRestartBoundary(ctx, pin.snapshot, group, check, replay, services.restartRelay); err != nil {
			return zero, err
		}
	}
	if services.snapshot == nil {
		services.snapshot = ownerlaunch.SnapshotStoppedJournal
	}
	stopped, err := services.snapshot(ctx, pin.snapshot, group)
	if err != nil || check(ctx) != nil || !local(ctx) || writer.queueCut != nil && stopped != *writer.queueCut {
		return zero, sessionlaunch.ErrHeld
	}
	if services.verifyArchive != nil {
		if services.verifyArchive(ctx, stopped) != nil || check(ctx) != nil || !local(ctx) || pin.recheck == nil || pin.recheck(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if replay {
		var inputs *history.MemberDirectInputs
		if writer.memberDirect != nil {
			inputs, err = writer.memberDirect(ctx, stopped.Sequence)
			if err != nil {
				return zero, err
			}
		}
		admission, err := snajpagentTeamReplayAdmission(writer.continuity, stopped, inputs)
		if err != nil {
			return zero, err
		}
		through, revision, err := stop.ReadTeamUpdateEOF(ctx, stopped, services.restartVerifier, services.restartLaunch, writer.initial.Sequence, writer.initial.RequestID, writer.startup, true, admission)
		if err != nil || revision == "" || through != (sessionview.DirectWatermark{Sequence: stopped.Sequence, End: stopped.End, SHA256: stopped.SHA256}) {
			return zero, errSnajpagentUpdateReplay
		}
		if check(ctx) != nil || !local(ctx) || pin.recheck(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if writer.continuity.Incoming != nil {
		if _, err := writer.continuity.Seal(stopped); err != nil {
			return zero, err
		}
	}
	return stopped, nil
}

func archiveIdleAt(state sessionview.State, owner ownerlaunch.Owner, bound history.Watermark, settled stop.Settled,
	worker supervisor.WorkerRequest, menu *providerconfig.LaunchMenu, directModel providerconfig.Model,
) bool {
	goals := state.ActiveGoals
	return !state.Active && state.ActiveTurnID == "" &&
		snajpagentGoalMarkerMatches(state, worker.GoalPolicyV1, worker.AllowPrimarySelection) &&
		archiveProviderAt(state, worker, menu, directModel) &&
		goals.Owner == (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) &&
		goals.TurnID == "" && goals.ActiveGoalCount == 0 && goals.GoalSetRevision <= bound.Sequence &&
		bound == (history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) &&
		(settled.FinalIdle == (stop.Bound{}) ||
			settled.FinalIdle == stop.Bound(bound) && settled.GoalSetRevision == goals.GoalSetRevision)
}

func archiveProviderAt(state sessionview.State, worker supervisor.WorkerRequest, menu *providerconfig.LaunchMenu, directModel providerconfig.Model) bool {
	if worker.FixedPrimarySelection {
		return messageDigestPattern.MatchString(state.SettingsRevision) &&
			snajpagentArchiveMenuHost(menu, state.Provider, state.Model, state.Effort) != ""
	}
	if worker.IRCStartupPeer && menu != nil {
		return state.Provider == teamWorkerProvider(worker) && messageDigestPattern.MatchString(state.SettingsRevision) &&
			teamWorkerAllows(teamWorkerModels(menu, state.Provider), state.Model, state.Effort)
	}
	if worker.NativeDirect {
		return state.Provider == string(providerconfig.Subscription) && state.Model == directModel.ID && state.Effort == directModel.Effort
	}
	if !worker.AllowPrimarySelection {
		return state.Provider == string(providerconfig.Gateway)
	}
	return messageDigestPattern.MatchString(state.SettingsRevision) &&
		snajpagentArchiveMenuHost(menu, state.Provider, state.Model, state.Effort) != ""
}

func snajpagentArchiveMenuHost(menu *providerconfig.LaunchMenu, provider, model, effort string) string {
	if menu == nil {
		return ""
	}
	for _, profile := range menu.Profiles {
		if string(profile.Native) != provider {
			continue
		}
		for _, row := range profile.Models {
			if row.ID == model && slices.Contains(row.Efforts, effort) {
				return profile.HostProvider
			}
		}
		break
	}
	return ""
}

func archiveJournalAtEOF(snapshot ownerlaunch.JournalSnapshot) bool {
	directory := filepath.Join(snapshot.Dotdir, "sessions", snapshot.Owner.SessionID)
	var dir, journal unix.Stat_t
	return snapshot.Directory.Inode != 0 && snapshot.Journal.Inode != 0 &&
		unix.Lstat(directory, &dir) == nil && dir.Mode&unix.S_IFMT == unix.S_IFDIR &&
		(ownerlaunch.JournalFileID{Device: dir.Dev, Inode: dir.Ino}) == snapshot.Directory &&
		unix.Lstat(filepath.Join(directory, "journal.bin"), &journal) == nil && journal.Mode&unix.S_IFMT == unix.S_IFREG &&
		(ownerlaunch.JournalFileID{Device: journal.Dev, Inode: journal.Ino}) == snapshot.Journal &&
		journal.Size == int64(snapshot.End)
}

// verifySnajpagentArchiveQueueEmpty reads the installed passive queue at the
// same writer cut used by protected history. It acquires no controller.
func verifySnajpagentArchiveQueueEmpty(ctx context.Context, snapshot ownerlaunch.JournalSnapshot, cgroup string,
	check func(context.Context) error,
) (result error) {
	if check == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	client, peer, err := ownerlaunch.ConnectView(ctx, snapshot.Dotdir, snapshot.Executable, snapshot.Owner, cgroup)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, client.Close()) }()
	page, err := client.ReadQueuePage(ctx, client.Identity(), nil)
	want := sessionview.DirectWatermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
	if err != nil || !archiveQueueEmpty(page, want) || peer(ctx) != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return ctx.Err()
}

func archiveQueueEmpty(page sessionview.QueuePage, want sessionview.DirectWatermark) bool {
	return page.Watermark == want && len(page.Entries) == 0 && page.Next == nil
}

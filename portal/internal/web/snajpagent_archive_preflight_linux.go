package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// SnajpagentArchivePreflightOptions is the narrow command-owned archive cut.
// The caller keeps all three inherited lock descriptions and its explicit
// lifecycle authority live through return.
type SnajpagentArchivePreflightOptions struct {
	Config                Config
	Slug                  string
	OperationID           string
	Transition            *os.File
	Creation              *os.File
	Runtime               *os.File
	GatewayProvider       string
	Operation             string
	ArchivedFrom          string
	InProgressFinalizedAt string
	AllowPendingPrivacy   bool
	DrainSample           *SnajpagentArchiveSample
	CommunicationExpected *SnajpagentArchiveSample
	CompletedResume       **sessionlaunch.ManagedResumeRecord
	ExpectedRecord        *SnajpagentArchiveRecord
	ReadArchivedNative    func(app string) (string, error)
	ArchiveVerifier       string
	Check                 func(context.Context) error
	restartRelay          snajpagentRestartRelay
	restartInitialFiles   func(context.Context, snajpagentCreationReceipt, agentbackend.ConversationRef, *snajpagentArchiveFiles) error
}

func (o SnajpagentArchivePreflightOptions) useNativeRoomArchive(installed *SnajpagentNewServices, receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody) bool {
	// Revive and deletion of archived tracking must reprove the same
	// sealed journal even if no protected display page can be produced.
	archived := o.ArchivedFrom != "" && (o.Operation == "revive" || o.Operation == "delete")
	return (o.Operation == "archive" || archived) && o.ArchiveVerifier != "" && installed.ManagedSessionV1 &&
		receipt.Request.Team != nil && receipt.Request.WholeFork == nil && lead.Spec.Worker.FixedPrimarySelection &&
		lead.Spec.Descriptor.AppStorePath == o.Config.PackageRoot
}

// A selectable Solo can also lose display coverage after a tool call.
// Use the same sealed native boundary for Archive. Resume still requires
// its own proof and never inherits an archive-only refusal.
func (o SnajpagentArchivePreflightOptions) soloVerifier(installed *SnajpagentNewServices, receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody) string {
	if !installed.ManagedSessionV1 {
		return ""
	}
	if o.Operation == "delete" && o.ArchivedFrom != "" {
		return stoppedSoloVerifier(receipt, lead)
	}
	if o.Operation == "archive" && lead.Spec.Descriptor.AppStorePath == o.Config.PackageRoot && stoppedSoloVerifier(receipt, lead) != "" {
		return o.ArchiveVerifier
	}
	return ""
}

// After Stop the original qualified writer can verify its own settled EOF.
// Live archive_eof still requires the separate paired verifier.
func stoppedSoloVerifier(receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody) string {
	if receipt.Request.Team == nil && receipt.Request.Kind == "new" && receipt.Request.Fork == nil &&
		receipt.Request.WholeFork == nil && lead.Spec.Worker.AllowPrimarySelection {
		return filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	}
	return ""
}

// PreflightSnajpagentArchive samples the original owner without changing it.
func PreflightSnajpagentArchive(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveSample, error) {
	return preflightSnajpagentArchiveCommand(ctx, options, nil, nil)
}

// DrainSnajpagentArchive is the active command's sealed solo cut. Only
// an uncertain Stop or an already-stopped re-entry can need reconciliation.
func DrainSnajpagentArchive(ctx context.Context, options SnajpagentArchivePreflightOptions, fresh bool) error {
	record := options.ExpectedRecord
	if record == nil || !record.CanDrainSolo(options.Operation) ||
		options.DrainSample == nil || *options.DrainSample != record.Sample ||
		options.ArchivedFrom != "" || !record.Valid(options.OperationID, options.Config.Workspace, options.Slug) {
		return sessionlaunch.ErrHeld
	}
	return drainSnajpagentSolo(ctx, fresh, func(tryStopped *bool) error {
		_, err := preflightSnajpagentArchiveCommand(ctx, options, nil, tryStopped)
		return err
	}, func() error {
		return recoverSnajpagentArchiveDrain(ctx, options, record.Sample, true)
	})
}

func drainSnajpagentSolo(ctx context.Context, fresh bool, live func(*bool) error, stopped func() error) error {
	// Prepared does not say whether the solo command reached Stop. A
	// reopened live owner needs the same sealed sample as a fresh one.
	tryStopped := !fresh
	err := live(&tryStopped)
	if err == nil || !tryStopped || ctx.Err() != nil {
		return err
	}
	return stopped()
}

type snajpagentArchiveCohortPreflight struct {
	previous   *SnajpagentArchiveRecord
	reconciled SnajpagentArchiveRecord
	cohort     SnajpagentArchiveCohort
	completed  *sessionlaunch.ManagedResumeRecord
}

// SampleSnajpagentArchiveCohort captures one complete, passive cohort cut.
func SampleSnajpagentArchiveCohort(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveRecord, error) {
	var team snajpagentArchiveCohortPreflight
	sample, err := preflightSnajpagentArchiveCommand(ctx, options, &team, nil)
	if err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	id, err := archiveCohortRequestID()
	if err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	schema := 4
	if team.completed != nil {
		schema = 5
	}
	record := SnajpagentArchiveRecord{Schema: schema, Phase: "sampled", OperationID: options.OperationID, Sample: sample,
		Cohort: &team.cohort, CompletedResume: team.completed,
		Request: sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: sample.Owner.SessionID, InstanceID: sample.Owner.InstanceID},
			RequestID: id, Watermark: archiveShutdownWatermark(sample.Journal)}}
	if !record.Valid(options.OperationID, options.Config.Workspace, options.Slug) {
		return SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
	}
	return record, nil
}

// RecheckSnajpagentArchiveCohort reconciles the exact closing IRC pair before
// any final sample. It freezes the sole final cut, or rechecks the cut already
// recorded and expires only the exact fenced delivery reservations and grants.
func RecheckSnajpagentArchiveCohort(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord,
) (SnajpagentArchiveRecord, error) {
	if record.Cohort == nil || matchingArchiveCohortOperation(options, record) != nil ||
		(record.Phase != "quiescing" && record.Phase != "bound" && record.Phase != "prepared") {
		return SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
	}
	if record.Phase == "quiescing" && record.Cohort.Final == nil &&
		(record.Cohort.RoomIRC != nil || record.Cohort.ReleaseGeneration() != "") {
		if options.Operation == "archive" && record.Cohort.RoomIRC != nil {
			// Check the ordinary owner chain before the first Room CAS. A
			// released chain needs this Archive's own joined/retirement proof.
			config := options.Config
			scope := SnajpagentReceiptScope{Workspace: config.Workspace, WorkspaceName: config.WorkspaceName,
				UserStateRoot: config.UserStateRoot, Slug: options.Slug}
			check := func(ctx context.Context) error {
				if options.Check == nil || options.Check(ctx) != nil || matchingArchiveCohortOperation(options, record) != nil {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			_, _, lead, unlock, err := openSnajpagentLifecycleRoomCohort(ctx, scope, record, check, nil, false,
				record.Cohort.matchesRosterTransition)
			if err != nil {
				return SnajpagentArchiveRecord{}, err
			}
			unlock()
			if lead.Owner != record.Sample.Owner || lead.Worker != record.Sample.Worker.Worker ||
				lead.Supervisor != record.Sample.Worker.Host || inputdelivery.Digest(lead) != record.Sample.ReadySHA256 {
				return SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
			}
		}
		if _, err := revokeSnajpagentArchiveIRC(ctx, options, record); err != nil {
			return SnajpagentArchiveRecord{}, err
		}
	}
	team := snajpagentArchiveCohortPreflight{previous: &record}
	if _, err := preflightSnajpagentArchiveCommand(ctx, options, &team, nil); err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	return team.reconciled, nil
}

func preflightSnajpagentArchiveCommand(ctx context.Context, options SnajpagentArchivePreflightOptions,
	team *snajpagentArchiveCohortPreflight, tryStopped *bool,
) (SnajpagentArchiveSample, error) {
	var zero SnajpagentArchiveSample
	config := options.Config
	installed := config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil ||
		options.Transition == nil || options.Creation == nil || options.Runtime == nil || ctx.Done() == nil ||
		(options.DrainSample != nil) != (tryStopped != nil) {
		return zero, sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	server := &Server{config: config, installedTeams: &teams}
	if err != nil || !server.snajpagentArchiveCatalogCurrent(ctx) {
		return zero, sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil ||
			installed.ManagedSessionV1 && (installed.CheckHistoryPair == nil || installed.CheckHistoryPair(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if err := checkSnajpagentArchiveOperation(options); err != nil {
		return zero, err
	}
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
	archiveRequest := sessionlifecycle.ArchiveRequest{OperationID: options.OperationID, Mode: "archived", Creation: facts.Creation}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var teamRead *snajpagentArchiveTeamRead
	var lead sessionlaunch.LeadCustody
	if team == nil {
		lead, err = OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	} else {
		if options.DrainSample != nil || options.CommunicationExpected != nil || installed.CheckTeam == nil || installed.CheckTeam(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		var release func()
		teamRead, release, err = openSnajpagentArchiveTeamRead(ctx, scope, binding, false)
		if err != nil {
			return zero, err
		}
		defer release()
		lead, err = openSnajpagentCommandTeamLead(ctx, scope, binding, admit, func(ctx context.Context, original, current session.BackendBinding) error {
			teamRead.original = original
			return teamRead.verify(ctx, original, current)
		}, installed.CheckReleasedRecovery)
	}
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || planDigest(string(raw)) != facts.ReceiptSHA256 ||
		!receipt.Snajpagent.matchesProvider(lead.Spec.Worker) ||
		(receipt.Request.Team != nil) != (teamRead != nil && teamRead.roster.RoomIRC != nil) ||
		receipt.Request.Team != nil && !matchesSnajpagentFullLifecycleRoster(receipt, teamRead.roster) {
		return zero, sessionlaunch.ErrHeld
	}
	if team != nil || options.CompletedResume != nil || options.ExpectedRecord != nil {
		controller := snajpagentCommandContinuity(scope, facts.ReceiptSHA256, check, installed.CheckReleasedRecovery)
		completed, err := controller.CompletedResume(ctx, lead)
		if err != nil {
			return zero, err
		}
		if options.ExpectedRecord != nil && !reflect.DeepEqual(options.ExpectedRecord.CompletedResume, completed) {
			return zero, sessionlaunch.ErrConflict
		}
		if options.CompletedResume != nil {
			*options.CompletedResume = completed
		}
		if team != nil {
			team.completed = completed
			if team.previous != nil && (!team.previous.matchesReceiptProvider(receipt.Snajpagent) ||
				!reflect.DeepEqual(team.previous.CompletedResume, completed)) {
				return zero, sessionlaunch.ErrConflict
			}
		}
	}
	target, err := (sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}).Target()
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	var contactsClosed bool
	if team != nil && team.previous != nil && team.previous.Phase == "quiescing" && lead.Spec.Worker.IRCControl {
		if matchingArchiveCohortOperation(options, *team.previous) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		contactsClosed, err = fenceSnajpagentLeadContacts(ctx, host, lead)
		if err != nil || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	}
	locks := snajpagentArchiveLocks{transition: options.Transition, creation: options.Creation, runtime: options.Runtime}
	confirm := func(ctx context.Context, request sessionlifecycle.ArchiveRequest, current sessionlifecycle.StopTarget,
		got snajpagentArchiveLocks,
	) error {
		if request != archiveRequest || current != target || got != locks {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	var previous *SnajpagentArchiveRecord
	if team != nil {
		previous = team.previous
	} else {
		previous, err = previousSnajpagentArchiveQueueRecord(options)
		if err != nil {
			return zero, err
		}
	}
	access := snajpagentArchiveAccess{locks: locks, target: target, confirm: confirm, read: admit, ownsLifecycle: true, previous: previous,
		archiveLifetime: ctx, readLifetime: ctx, communicationExpected: options.CommunicationExpected,
		requireCommunicationExpired: options.DrainSample != nil, team: teamRead}
	services := snajpagentArchiveServices{host: host, hostRoot: installed.HostStateRoot, gateway: options.GatewayProvider,
		recovery: installed.CheckReleasedRecovery, boundaries: installed.RecoveryWriterBoundaries,
		authDirectory: installed.AuthDirectory, storeVersion: installed.deliveryStoreVersion(), turns: installed.ManagedSessionV1,
		restart: options.Operation == snajpagentRestartOperation, restartInitialFiles: options.restartInitialFiles}
	if verifier := options.soloVerifier(installed, receipt, lead); verifier != "" {
		services.verifyArchive = func(ctx context.Context, snapshot ownerlaunch.StoppedJournalSnapshot) error {
			return stop.VerifyArchiveEOF(ctx, snapshot, verifier, true)
		}
	}
	var teamCheck func(context.Context) error
	if services.restart && team != nil && len(installed.UpdateSources) != 0 {
		if installed.UpdateWriter == nil || !snajpagentUpdatePackageRoot(installed.UpdateWriter.PackageRoot) {
			return zero, sessionlaunch.ErrHeld
		}
		services.restartRelay = options.restartRelay
		services.restartPackage = installed.UpdateWriter.PackageRoot
		services.restartVerifier, err = server.teamUpdateVerifier(ctx, lead.Spec.Descriptor.AppStorePath, services.restartPackage)
		if err != nil {
			return zero, err
		}
	}
	if team != nil {
		teamCheck = func(ctx context.Context) error {
			if check(ctx) != nil || installed.CheckTeam(ctx) != nil || !server.archiveLocksCurrent(scope.Slug, locks) {
				return sessionlaunch.ErrHeld
			}
			return teamRead.verify(ctx, teamRead.original, binding)
		}
		if teamRead.roster.RoomIRC != nil {
			fresh, err := inspectSnajpagentArchiveBoundary(ctx, host, lead, teamCheck)
			if err != nil {
				return zero, err
			}
			services.running = &fresh
			services.holdLastTurnFailed = options.Operation == "archive" && previous == nil
			if previous != nil && previous.NeedsArchiveVerifier() && !options.useNativeRoomArchive(installed, receipt, lead) {
				return zero, sessionlaunch.ErrHeld
			}
			if options.useNativeRoomArchive(installed, receipt, lead) {
				services.verifyArchive = func(ctx context.Context, snapshot ownerlaunch.StoppedJournalSnapshot) error {
					return stop.VerifyArchiveEOF(ctx, snapshot, options.ArchiveVerifier, true)
				}
			}
		}
	}
	sample, err := server.preflightSnajpagentArchive(ctx, archiveRequest, access, services)
	if services.restart && snajpagentRestartPreflightRace(err) && check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if team != nil {
		var previous *SnajpagentArchiveCohort
		if team.previous != nil {
			previous = team.previous.Cohort
		}
		if receipt.Request.Team != nil && peerSelectionSupported(lead.Spec.Descriptor.AppStorePath) {
			services.memberMenu = installed.teamMenu(lead.Spec.Descriptor.AppStorePath, receipt)
		}
		cohort, attempts, err := sampleSnajpagentArchiveMembers(ctx, services, scope, lead, sample, teamRead.roster, previous, teamCheck)
		if services.restart && snajpagentRestartPreflightRace(err) && teamCheck(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if err != nil || teamCheck(ctx) != nil {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if services.running != nil {
			if _, err := inspectSnajpagentArchiveBoundary(ctx, host, lead, teamCheck); err != nil {
				return zero, err
			}
		}
		if services.restart && (len(attempts.retire) != 0 || len(attempts.settle) != 0) {
			return zero, sessionlaunch.ErrHeld
		}
		team.cohort = cohort
		if team.previous != nil {
			team.reconciled, err = reconcileSnajpagentArchiveCohort(ctx, options, scope, *team.previous, sample, team.cohort,
				teamRead, attempts, contactsClosed, teamCheck)
			if err != nil {
				return zero, err
			}
		}
	}
	if tryStopped != nil {
		// Once the live cut is available, a mismatch or a failure after
		// acknowledgement must hold. Only an uncertain Stop can recover.
		*tryStopped = false
		if *options.DrainSample != sample {
			return zero, sessionlaunch.ErrHeld
		}
		current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
			Invocation: lead.Running.InvocationRef}
		drainCheck := func(ctx context.Context) error {
			return checkSnajpagentActiveDrain(ctx, options, *options.ExpectedRecord, check)
		}
		if drainCheck(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if err := stopSnajpagentArchiveHost(ctx, host, current, sample.Target); err != nil {
			*tryStopped = true
			return zero, err
		}
		if _, err := observeSnajpagentArchiveStopped(ctx, host, sample.Target, drainCheck); err != nil {
			return zero, err
		}
		if err := proveSnajpagentArchiveStopped(ctx, sample, check); err != nil {
			return zero, err
		}
		if installed.ManagedSessionV1 {
			if err := proveSnajpagentTerminalLeadPage(ctx, scope, lead, *options.ExpectedRecord, check, options.soloVerifier(installed, receipt, lead)); err != nil {
				return zero, err
			}
		}
		if drainCheck(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
	}
	return sample, nil
}

func previousSnajpagentArchiveQueueRecord(options SnajpagentArchivePreflightOptions) (*SnajpagentArchiveRecord, error) {
	previous := options.ExpectedRecord
	if previous == nil || previous.Request.Generation == 0 {
		return nil, nil
	}
	// A bound solo sample returns to the command for original-ID lookup.
	// Recheck the sealed sample before draining the exact target.
	if previous.Cohort != nil || options.ArchivedFrom != "" || options.CommunicationExpected != nil ||
		options.DrainSample == nil && previous.Phase != "bound" ||
		options.DrainSample != nil && (!previous.CanDrainSolo(options.Operation) || *options.DrainSample != previous.Sample) ||
		matchingArchiveCohortOperation(options, *previous) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return previous, nil
}

func checkSnajpagentArchiveOperation(options SnajpagentArchivePreflightOptions) error {
	progress, err := session.PendingLifecycleProgress(options.Config.Workspace, options.Slug)
	if options.Operation == snajpagentRestartOperation {
		if err != nil || progress != nil || options.DrainSample != nil || options.ExpectedRecord != nil ||
			options.CommunicationExpected != nil || options.ArchivedFrom != "" {
			return sessionlaunch.ErrHeld
		}
		return session.RequireNoPendingRemoval(options.Config.Workspace, options.Slug, options.Config.UserStateRoot)
	}
	archivedRevive := options.Operation == "revive" && options.ArchivedFrom != "" && options.DrainSample != nil
	if err != nil || (!archivedRevive && options.Operation != "archive" && options.Operation != "delete") ||
		options.CommunicationExpected != nil && (progress == nil || options.DrainSample != nil || options.ArchivedFrom != "") ||
		progress != nil && (progress.Operation != options.Operation || progress.JournalID != options.OperationID) {
		return sessionlaunch.ErrHeld
	}
	if (options.Operation == "archive" || archivedRevive) &&
		session.RequireNoPendingRemoval(options.Config.Workspace, options.Slug, options.Config.UserStateRoot) != nil {
		return sessionlaunch.ErrHeld
	}
	return nil
}

// RecoverSnajpagentArchiveDrain passively reproves an already published
// drain. Only DrainSnajpagentArchive can request a terminal acknowledgement.
func RecoverSnajpagentArchiveDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	sample SnajpagentArchiveSample,
) error {
	return recoverSnajpagentArchiveDrain(ctx, options, sample, false)
}

func recoverSnajpagentArchiveDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	sample SnajpagentArchiveSample, reconcile bool,
) error {
	config := options.Config
	installed := config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil || options.DrainSample == nil ||
		*options.DrainSample != sample || ctx.Done() == nil {
		return sessionlaunch.ErrHeld
	}
	if err := checkSnajpagentArchiveOperation(options); err != nil {
		return err
	}
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	server := &Server{config: config, installedTeams: &teams}
	if err != nil || !server.snajpagentArchiveCatalogCurrent(ctx) {
		return sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil ||
			installed.ManagedSessionV1 && (installed.CheckHistoryPair == nil || installed.CheckHistoryPair(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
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
	if err != nil || facts.Creation.Session != sample.Target.Session {
		return sessionlaunch.ErrHeld
	}
	receipt, raw, receiptErr := readSnajpagentLifecycleReceipt(scope)
	if receiptErr != nil || planDigest(string(raw)) != facts.ReceiptSHA256 ||
		!(SnajpagentArchiveRecord{Sample: sample}).matchesReceiptProvider(receipt.Snajpagent) ||
		sample.NativeDirect && (installed.CheckNativeDirect == nil || installed.CheckNativeDirect(ctx) != nil) ||
		!snajpagentArchiveOriginSupported(receipt, installed.ManagedSessionV1) {
		return sessionlaunch.ErrHeld
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	var lead sessionlaunch.LeadCustody
	tracking, trackingErr := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if trackingErr != nil {
		return sessionlaunch.ErrHeld
	}
	if options.ArchivedFrom != "" || tracking.Archived || tracking.Lifecycle == "archived" && options.InProgressFinalizedAt != "" {
		origin := options.ArchivedFrom
		finalized := options.InProgressFinalizedAt
		switch {
		case origin != "" && (options.Operation == "delete" || options.Operation == "revive" ||
			options.Operation == "archive" && origin == options.OperationID):
			archived, at, err := readSnajpagentArchivedRecord(scope, origin)
			if err != nil || archived.Sample != sample ||
				options.ExpectedRecord != nil && !reflect.DeepEqual(archived, *options.ExpectedRecord) {
				return sessionlaunch.ErrHeld
			}
			finalized = at
		case origin == "" && options.Operation == "archive" && finalized != "":
			origin = options.OperationID
		default:
			return sessionlaunch.ErrHeld
		}
		roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
		_, rosterErr := os.Lstat(roster)
		if !errors.Is(rosterErr, os.ErrNotExist) {
			return sessionlaunch.ErrHeld
		}
		if tracking.Archived {
			if !matchesSnajpagentArchivedTracking(tracking, receipt, origin) || tracking.FinalizedAt != finalized ||
				!matchesSnajpagentMovedArchivePrivacy(scope, options, facts.Sensitive, !reconcile) {
				return sessionlaunch.ErrHeld
			}
		} else {
			// A crash can leave work tracking after the state or manifest
			// write, but before the directory moves into archive.
			projected := *tracking
			projected.Lifecycle = "active"
			if options.Operation != "archive" || options.ArchivedFrom != "" ||
				!matchesSnajpagentTracking(&projected, receipt, "ready") ||
				!matchesRetainedSnajpagentPrivacy(scope, facts.Sensitive) ||
				(tracking.ArchiveOperationID == "" && tracking.FinalizedAt != "") ||
				(tracking.ArchiveOperationID != "" && (tracking.ArchiveOperationID != origin || tracking.FinalizedAt != finalized)) {
				return sessionlaunch.ErrHeld
			}
		}
		controller := snajpagentContinuityController(scope)
		lead, err = controller.OpenOriginalLead(ctx, facts.Creation, binding, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
			_, err := admit(ctx, scope)
			return err
		})
		if err == nil {
			switch {
			case options.ArchivedFrom != "":
				archived, _, readErr := readSnajpagentArchivedRecord(scope, options.ArchivedFrom)
				if readErr != nil {
					return readErr
				}
				lead, err = openSnajpagentArchivedPredecessor(ctx, scope, lead, archived)
			case options.ExpectedRecord != nil:
				lead, err = openSnajpagentArchivedPredecessor(ctx, scope, lead, *options.ExpectedRecord)
			}
		}
	} else {
		lead, err = OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	}
	if err != nil || !receipt.Snajpagent.matchesProvider(lead.Spec.Worker) ||
		verifySnajpagentLifecycleOrigin(scope, receipt, lead, binding) != nil {
		return sessionlaunch.ErrHeld
	}
	app := lead.Spec.Descriptor.AppStorePath
	if app != config.PackageRoot {
		if options.ArchivedFrom == "" || options.Operation == "revive" || !receipt.supportsForeignArchivedRead() ||
			newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot, lead.Spec.PackageRoot, app)(ctx, lead.Spec.PackageRoot, app, false) != nil {
			return sessionlaunch.ErrHeld
		}
		selected, err := os.Readlink(filepath.Join(config.PackageRoot, "bin", "snajpagent"))
		native, nativeErr := os.Readlink(filepath.Join(app, "bin", "snajpagent"))
		if err != nil || nativeErr != nil || native == "" {
			return sessionlaunch.ErrHeld
		}
		if selected != native {
			if !installed.ManagedSessionV1 || !tracking.Archived || !readForeignSoloDelete(options, app, native, receipt) {
				return sessionlaunch.ErrHeld
			}
			controller := snajpagentContinuityReadController(scope)
			if resume, err := controller.CompletedResume(ctx, lead); err != nil || resume != nil {
				return sessionlaunch.ErrHeld
			}
		}
	}
	if check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	var continuity []sessionlaunch.WriterContinuity
	if record := options.ExpectedRecord; record != nil {
		proof, err := loadSnajpagentLeadWriterContinuity(ctx, scope, lead, record)
		if err != nil {
			return err
		}
		continuity = append(continuity, proof)
	}
	var files *snajpagentArchiveFiles
	if options.Operation == "revive" {
		files = &snajpagentArchiveFiles{epoch: receipt.DeletionHistorySHA256, storeVersion: installed.deliveryStoreVersion()}
	}
	if err := checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, files, false, continuity...); err != nil {
		return err
	}
	current, err := retainedSnajpagentDrainedLead(lead, facts.ReceiptSHA256, sample)
	if err != nil || host.ValidateRequest(current.Descriptor, sample.Target.Invocation.RequestRef) != nil {
		return sessionlaunch.ErrHeld
	}
	stopped, err := observeSnajpagentArchiveStopped(ctx, host, sample.Target, check)
	if err != nil {
		return err
	}
	if reconcile {
		if err := proveSnajpagentArchiveStopped(ctx, sample, check); err != nil {
			return err
		}
		if err := reconcileSnajpagentArchiveStop(ctx, host, current, sample.Target, stopped, func(ctx context.Context) error {
			return checkSnajpagentActiveDrain(ctx, options, *options.ExpectedRecord, check)
		}); err != nil {
			return err
		}
	}
	if err := proveSnajpagentArchiveStopped(ctx, sample, check); err != nil {
		return err
	}
	if installed.ManagedSessionV1 {
		if options.ExpectedRecord == nil {
			return sessionlaunch.ErrHeld
		}
		if err := proveSnajpagentTerminalLeadPage(ctx, scope, lead, *options.ExpectedRecord, check, options.soloVerifier(installed, receipt, lead)); err != nil {
			return err
		}
	}
	if len(continuity) != 0 && installed.ManagedSessionV1 {
		if err := verifySnajpagentArchivedCommunication(ctx, scope, sample, continuity[0], check, installed.deliveryStoreVersion()); err != nil {
			return err
		}
		if _, err := readArchivedSnajpagentStop(ctx, scope.UserStateRoot, archiveCommunicationRef(sample), sample.Journal, continuity[0], check); err != nil {
			return err
		}
	}
	if reconcile {
		return checkSnajpagentActiveDrain(ctx, options, *options.ExpectedRecord, check)
	}
	return nil
}

func matchesSnajpagentMovedArchivePrivacy(scope SnajpagentReceiptScope, options SnajpagentArchivePreflightOptions, sensitive, passive bool) bool {
	if matchesRetainedSnajpagentArchivedPrivacy(scope, sensitive) {
		return true
	}
	// The Ruby tracking save owns the marker update after the passive proof.
	return sensitive && passive && options.AllowPendingPrivacy && options.Operation == "archive" &&
		options.ArchivedFrom == "" && options.InProgressFinalizedAt != "" && matchesRetainedSnajpagentPrivacy(scope, true)
}

func readForeignSoloDelete(options SnajpagentArchivePreflightOptions, app, native string, receipt snajpagentCreationReceipt) bool {
	return options.Operation == "delete" && options.ArchivedFrom != "" && options.ExpectedRecord != nil &&
		readForeignStoppedSoloNew(app, native, receipt, *options.ExpectedRecord, options.ReadArchivedNative)
}

func proveSnajpagentTerminalLeadPage(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	record SnajpagentArchiveRecord, check func(context.Context) error, verifier string,
) error {
	sample := record.LeadCut()
	var fork *history.ForkPageOrigin
	if lead.Phase == sessionlaunch.ForkProved {
		receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil || planDigest(string(raw)) != sample.ReceiptSHA256 || receipt.retainedForkSource() == "" || !matchesSnajpagentLeadCommitment(lead, receipt) {
			return sessionlaunch.ErrHeld
		}
		fork, err = retainedForkPageOrigin(receipt, "lead")
		if err != nil {
			return err
		}
	}
	writers, err := loadSnajpagentLeadWriterContinuity(ctx, scope, lead, &record)
	if err != nil {
		return err
	}
	return proveSnajpagentStoppedCut(ctx, verifier, archiveCommunicationRef(sample), sample.Journal, writers, sample.InitialSequence, sample.InitialRequestID, fork, check)
}

func proveSnajpagentStoppedProtectedPage(ctx context.Context, ref agentbackend.ConversationRef, journal ownerlaunch.StoppedJournalSnapshot,
	writers sessionlaunch.WriterContinuity, sequence uint64, operation string, fork *history.ForkPageOrigin, check func(context.Context) error,
	memberInputs ...*history.MemberDirectInputs,
) error {
	return proveSnajpagentStoppedCut(ctx, "", ref, journal, writers, sequence, operation, fork, check, memberInputs...)
}

func proveSnajpagentStoppedCut(ctx context.Context, verifier string, ref agentbackend.ConversationRef, journal ownerlaunch.StoppedJournalSnapshot,
	writers sessionlaunch.WriterContinuity, sequence uint64, operation string, fork *history.ForkPageOrigin, check func(context.Context) error,
	memberInputs ...*history.MemberDirectInputs,
) error {
	if snajpagentHasRecoveryIssuerBoundary(writers) {
		return sessionlaunch.ErrHeld
	}
	var continuity *history.ProtectedContinuity
	var err error
	policy := "protected-pairs-v1"
	var startup sessionview.StartupAnchor
	role := writers.ForkOrigin.Role
	if !role.IsZero() && (fork == nil || fork.RoleRef() != role) {
		return sessionlaunch.ErrHeld
	}
	if writers.Startup != nil {
		if (fork != nil) != !role.IsZero() || sequence != 0 || operation != "" {
			return sessionlaunch.ErrHeld
		}
		startup = *writers.Startup
		continuity, err = snajpagentProtectedPeerContinuity(writers, journal.Owner, startup, &journal)
	} else if fork == nil {
		continuity, err = snajpagentProtectedContinuity(writers, journal.Owner, sequence, operation, &journal)
	} else {
		if sequence != 2 || operation != fork.Operation {
			return sessionlaunch.ErrHeld
		}
		continuity, err = snajpagentProtectedForkContinuity(writers, journal.Owner, &journal)
		sequence, operation, policy = 0, "", "protected-fork-v1"
	}
	if err != nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if verifier != "" {
		if fork != nil || !role.IsZero() {
			return sessionlaunch.ErrHeld
		}
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, journal, func(ctx context.Context, _ ownerlaunch.StoppedJournalSnapshot) error { return check(ctx) })
		if err != nil {
			return err
		}
		defer pin.Close()
		if err := stop.VerifyArchiveEOF(ctx, journal, verifier, false); err != nil {
			return err
		}
		return pin.Recheck(ctx)
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: ref.Incarnation, ConversationID: ref.NativeID,
		Directory: filepath.Join(ref.Session.Workspace, "work", ref.Session.Slug), Generation: journal.Owner.InstanceID}
	admission := history.StoppedProtectedAdmission{Conversation: ref, Identity: id, Journal: journal, PolicyRevision: policy,
		InitialSequence: sequence, InitialID: operation, Turns: true, Continuity: continuity, Fork: fork, Startup: startup}
	if len(memberInputs) == 1 {
		admission.MemberDirect = memberInputs[0]
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	pool := history.NewHelperPool()
	defer pool.Close()
	reader, err := pool.OpenStoppedProtectedReader(ctx, admission, key, func(ctx context.Context, supplied history.StoppedProtectedAdmission) error {
		if supplied != admission {
			return sessionlaunch.ErrConflict
		}
		return check(ctx)
	})
	if err != nil {
		return err
	}
	defer reader.Close()
	if !role.IsZero() {
		if err := proveWholeForkPages(ctx, reader.Reader, id); err != nil {
			return err
		}
	} else if _, err := reader.ReadPage(ctx, id, ""); err != nil {
		return err
	}
	return reader.Recheck(ctx)
}

func readSnajpagentLifecycleReceipt(scope SnajpagentReceiptScope) (snajpagentCreationReceipt, []byte, error) {
	dir, err := openRetainedSnajpagentReceiptDirectory(scope)
	if err != nil {
		return snajpagentCreationReceipt{}, nil, err
	}
	receipt, data, err := readSnajpagentCreationReceiptAt(dir, scope.WorkspaceName, scope.Workspace, scope.Slug)
	return receipt, data, errors.Join(err, dir.Close())
}

func retainedSnajpagentDrainedLead(lead sessionlaunch.LeadCustody, receiptSHA string,
	sample SnajpagentArchiveSample,
) (sessionlifecycle.Retained, error) {
	ready, err := json.Marshal(lead)
	sequence, operation, originErr := lead.Origin()
	if err != nil || originErr != nil || planDigest(string(ready)) != sample.ReadySHA256 || receiptSHA != sample.ReceiptSHA256 ||
		lead.Owner != sample.Owner || sample.InitialSequence != sequence || sample.InitialRequestID != operation {
		return sessionlifecycle.Retained{}, sessionlaunch.ErrHeld
	}
	current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}
	if target, err := current.Target(); err != nil || target != sample.Target {
		return sessionlifecycle.Retained{}, sessionlaunch.ErrHeld
	}
	return current, nil
}

func verifySnajpagentDrainedLead(ctx context.Context, host *hostcontroller.Controller, lead sessionlaunch.LeadCustody,
	receiptSHA string, sample SnajpagentArchiveSample, check func(context.Context) error,
) error {
	current, err := retainedSnajpagentDrainedLead(lead, receiptSHA, sample)
	if err != nil || host.ValidateRequest(current.Descriptor, sample.Target.Invocation.RequestRef) != nil {
		return sessionlaunch.ErrHeld
	}
	if _, err := observeSnajpagentArchiveStopped(ctx, host, sample.Target, check); err != nil {
		return err
	}
	return proveSnajpagentArchiveStopped(ctx, sample, check)
}

type snajpagentArchiveDrainHost interface {
	sessionlifecycle.Host
	InspectCurrent(context.Context, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
}

func stopSnajpagentArchiveHost(ctx context.Context, host snajpagentArchiveDrainHost, current sessionlifecycle.Retained,
	target sessionlifecycle.StopTarget,
) error {
	proof, err := (sessionlifecycle.Controller{Host: host}).Stop(ctx, current, target)
	if err != nil || proof.Target() != target {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return nil
}

func snajpagentArchiveHostStopped(got hostcontroller.HostObservation, target sessionlifecycle.StopTarget) bool {
	return got.InvocationRef == target.Invocation && got.Outcome == hostcontroller.Stopped &&
		got.MainPID == 0 && got.ErrorCode == ""
}

func observeSnajpagentArchiveStopped(ctx context.Context, host snajpagentArchiveDrainHost, target sessionlifecycle.StopTarget,
	check func(context.Context) error,
) (hostcontroller.HostObservation, error) {
	if ctx.Err() != nil || check(ctx) != nil {
		return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
	}
	got, err := host.InspectCurrent(ctx, target.Invocation)
	if err != nil || !snajpagentArchiveHostStopped(got, target) || check(ctx) != nil || ctx.Err() != nil {
		return hostcontroller.HostObservation{}, errors.Join(err, sessionlaunch.ErrHeld)
	}
	return got, nil
}

// Under the original command's continuous exclusion, a current terminal
// observation allows only reconciliation of the original host receipt.
func reconcileSnajpagentArchiveStop(ctx context.Context, host snajpagentArchiveDrainHost,
	current sessionlifecycle.Retained, target sessionlifecycle.StopTarget, stopped hostcontroller.HostObservation,
	check func(context.Context) error,
) error {
	if !snajpagentArchiveHostStopped(stopped, target) || ctx.Err() != nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := stopSnajpagentArchiveHost(ctx, host, current, target); err != nil {
		return err
	}
	got, err := observeSnajpagentArchiveStopped(ctx, host, target, check)
	if err != nil || got != stopped {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return nil
}

func checkSnajpagentActiveDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	record SnajpagentArchiveRecord, check func(context.Context) error,
) error {
	locks := snajpagentArchiveLocks{transition: options.Transition, creation: options.Creation, runtime: options.Runtime}
	server := Server{config: options.Config}
	if ctx.Err() != nil || check(ctx) != nil || !server.archiveLocksCurrent(options.Slug, locks) ||
		matchingArchiveCohortOperation(options, record) != nil {
		return sessionlaunch.ErrHeld
	}
	tracking, err := session.FindSnajpagentTracking(options.Config.Workspace, options.Slug)
	if err != nil || tracking.Archived || tracking.Lifecycle != "active" || tracking.ArchiveOperationID != "" {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// ProveSnajpagentArchivedStopped returns the original drained archive evidence
// after rechecking the same stopped invocation and sealed journal.
func ProveSnajpagentArchivedStopped(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveRecord, error) {
	config := options.Config
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	record, _, err := readSnajpagentArchivedRecord(scope, options.ArchivedFrom)
	if err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	if record.Cohort != nil {
		if err := ProveSnajpagentCohortDrain(ctx, options, record); err != nil {
			return SnajpagentArchiveRecord{}, err
		}
		return record, nil
	}
	options.DrainSample = &record.Sample
	options.ExpectedRecord = &record
	if err := RecoverSnajpagentArchiveDrain(ctx, options, record.Sample); err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	return record, nil
}

func proveSnajpagentArchiveStopped(ctx context.Context, sample SnajpagentArchiveSample,
	check func(context.Context) error,
) error {
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, sample.Journal,
		func(ctx context.Context, supplied ownerlaunch.StoppedJournalSnapshot) error {
			if supplied != sample.Journal || check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return nil
		})
	if err != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	defer pin.Close()
	if err := pin.Recheck(ctx); err != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return nil
}

// openSnajpagentArchiveTeamRead borrows the caller's runtime exclusion. It
// retains the roster and takes destination locks in literal key order.
func openSnajpagentArchiveTeamRead(ctx context.Context, scope SnajpagentReceiptScope, binding session.BackendBinding, coldRead bool) (
	*snajpagentArchiveTeamRead, func(), error,
) {
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, nil, err
	}
	unlock, err := store.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return nil, nil, err
	}
	releases := []func(){unlock}
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	roster, err := store.LoadSnajpagent(scope.Slug)
	if err != nil || binding.Revision != roster.Revision+3 || len(binding.Conversations) != len(roster.Members)+1 {
		release()
		return nil, nil, errors.Join(err, sessionlaunch.ErrHeld)
	}
	keys := []string{roster.SessionIncarnation + "/" + roster.LeadIncarnation}
	for _, m := range roster.Members {
		if m.Ready == nil {
			release()
			return nil, nil, sessionlaunch.ErrHeld
		}
		keys = append(keys, roster.SessionIncarnation+"/"+m.Incarnation)
	}
	slices.Sort(keys)
	lockConversation := store.LockConversation
	if coldRead {
		// Each cold opener reproves every stopped writer. Sharing these
		// locks prevents overlapping History reads from serializing that work.
		lockConversation = store.LockConversationShared
	}
	for _, key := range keys {
		unlock, err := lockConversation(ctx, scope.Slug, key)
		if err != nil {
			release()
			return nil, nil, err
		}
		releases = append(releases, unlock)
	}
	return &snajpagentArchiveTeamRead{store: store, roster: roster}, release, nil
}

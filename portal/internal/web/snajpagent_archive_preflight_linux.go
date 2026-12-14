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
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
	DrainSample           *SnajpagentArchiveSample
	CommunicationExpected *SnajpagentArchiveSample
	CompletedResume       **sessionlaunch.ManagedResumeRecord
	ExpectedRecord        *SnajpagentArchiveRecord
	Check                 func(context.Context) error
}

// PreflightSnajpagentArchive samples the original owner without changing it.
// Once the caller supplies the exact durable prepared target, it may perform
// that target's single host drain. Lifecycle publication and cleanup remain the
// command owner's responsibility.
func PreflightSnajpagentArchive(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveSample, error) {
	return preflightSnajpagentArchiveCommand(ctx, options, nil)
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
	sample, err := preflightSnajpagentArchiveCommand(ctx, options, &team)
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
	if record.Phase == "quiescing" && record.Cohort.IRC != nil && record.Cohort.Final == nil {
		if _, err := revokeSnajpagentArchiveIRC(ctx, options, record); err != nil {
			return SnajpagentArchiveRecord{}, err
		}
	}
	team := snajpagentArchiveCohortPreflight{previous: &record}
	if _, err := preflightSnajpagentArchiveCommand(ctx, options, &team); err != nil {
		return SnajpagentArchiveRecord{}, err
	}
	return team.reconciled, nil
}

func preflightSnajpagentArchiveCommand(ctx context.Context, options SnajpagentArchivePreflightOptions,
	team *snajpagentArchiveCohortPreflight,
) (SnajpagentArchiveSample, error) {
	var zero SnajpagentArchiveSample
	config := options.Config
	installed := config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil ||
		options.Transition == nil || options.Creation == nil || options.Runtime == nil || ctx.Done() == nil {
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
		teamRead, release, err = openSnajpagentArchiveTeamRead(ctx, scope, binding)
		if err != nil {
			return zero, err
		}
		defer release()
		lead, err = OpenSnajpagentTeamLead(ctx, scope, binding, admit, func(ctx context.Context, original, current session.BackendBinding) error {
			teamRead.original = original
			return teamRead.verify(ctx, original, current)
		})
	}
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if team != nil || options.CompletedResume != nil || options.ExpectedRecord != nil {
		controller := snajpagentContinuityController(scope)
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
			if team.previous != nil && !reflect.DeepEqual(team.previous.CompletedResume, completed) {
				return zero, sessionlaunch.ErrConflict
			}
		}
	}
	target, err := (sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}).Target()
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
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
		authDirectory: installed.AuthDirectory, storeVersion: installed.deliveryStoreVersion(), turns: installed.ManagedSessionV1}
	sample, err := server.preflightSnajpagentArchive(ctx, archiveRequest, access, services)
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if team != nil {
		teamCheck := func(ctx context.Context) error {
			if check(ctx) != nil || installed.CheckTeam(ctx) != nil || !server.archiveLocksCurrent(scope.Slug, locks) {
				return sessionlaunch.ErrHeld
			}
			return teamRead.verify(ctx, teamRead.original, binding)
		}
		var previous *SnajpagentArchiveCohort
		if team.previous != nil {
			previous = team.previous.Cohort
		}
		var attempts archiveTeamAttempts
		team.cohort, attempts, err = sampleSnajpagentArchiveMembers(ctx, services, scope, lead, sample, teamRead.roster, previous, teamCheck)
		if err != nil || teamCheck(ctx) != nil {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if team.previous != nil {
			team.reconciled, err = reconcileSnajpagentArchiveCohort(ctx, options, scope, *team.previous, sample, team.cohort,
				teamRead, attempts, teamCheck)
			if err != nil {
				return zero, err
			}
		}
	}
	if options.DrainSample != nil {
		if installed.ManagedSessionV1 && (options.ExpectedRecord == nil ||
			options.ExpectedRecord.Phase != "prepared" || options.ExpectedRecord.Sample != *options.DrainSample ||
			!options.ExpectedRecord.Valid(options.OperationID, scope.Workspace, scope.Slug)) {
			return zero, sessionlaunch.ErrHeld
		}
		current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
			Invocation: lead.Running.InvocationRef}
		if *options.DrainSample != sample {
			return zero, sessionlaunch.ErrHeld
		}
		proof, err := (sessionlifecycle.Controller{Host: host}).Stop(ctx, current, sample.Target)
		if err != nil || proof.Target() != sample.Target || check(ctx) != nil {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if err := proveSnajpagentArchiveStopped(ctx, sample, check); err != nil {
			return zero, err
		}
		if installed.ManagedSessionV1 {
			if err := proveSnajpagentTerminalLeadPage(ctx, scope, lead, *options.ExpectedRecord, check); err != nil {
				return zero, err
			}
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
	// Only a prepared sample may supply an exact drain target.
	if previous.Cohort != nil || options.ArchivedFrom != "" || options.CommunicationExpected != nil ||
		options.DrainSample == nil && previous.Phase != "bound" ||
		options.DrainSample != nil && (previous.Phase != "prepared" || *options.DrainSample != previous.Sample) ||
		matchingArchiveCohortOperation(options, *previous) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return previous, nil
}

func checkSnajpagentArchiveOperation(options SnajpagentArchivePreflightOptions) error {
	progress, err := session.PendingLifecycleProgress(options.Config.Workspace, options.Slug)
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

// RecoverSnajpagentArchiveDrain proves an already stopped exact target after
// a lost host reply. The positive native preparation is supplied by the
// caller's durable record; this path never reconnects to the stopped owner or
// issues another native action.
func RecoverSnajpagentArchiveDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	sample SnajpagentArchiveSample,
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
				!matchesRetainedSnajpagentArchivedPrivacy(scope, facts.Sensitive) {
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
	if err != nil || verifySnajpagentLifecycleOrigin(scope, receipt, lead, binding) != nil {
		return sessionlaunch.ErrHeld
	}
	app := lead.Spec.Descriptor.AppStorePath
	if app != config.PackageRoot {
		selected, err := os.Readlink(filepath.Join(config.PackageRoot, "bin", "snajpagent"))
		native, nativeErr := os.Readlink(filepath.Join(app, "bin", "snajpagent"))
		if options.ArchivedFrom == "" || err != nil || nativeErr != nil || native == "" || selected != native ||
			newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot, lead.Spec.PackageRoot, app)(ctx, lead.Spec.PackageRoot, app, false) != nil {
			return sessionlaunch.ErrHeld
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
	if err := checkSnajpagentArchiveDeliveries(ctx, scope, sample, check, continuity...); err != nil {
		return err
	}
	if err := verifySnajpagentDrainedLead(ctx, host, lead, facts.ReceiptSHA256, sample, check); err != nil {
		return err
	}
	if installed.ManagedSessionV1 {
		if options.ExpectedRecord == nil {
			return sessionlaunch.ErrHeld
		}
		if err := proveSnajpagentTerminalLeadPage(ctx, scope, lead, *options.ExpectedRecord, check); err != nil {
			return err
		}
	}
	if len(continuity) != 0 && installed.ManagedSessionV1 {
		if err := verifySnajpagentArchivedCommunication(ctx, scope, sample, continuity[0], check, installed.deliveryStoreVersion()); err != nil {
			return err
		}
		_, err := readArchivedSnajpagentStop(ctx, scope.UserStateRoot, archiveCommunicationRef(sample), sample.Journal, continuity[0], check)
		return err
	}
	return nil
}

func proveSnajpagentTerminalLeadPage(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	record SnajpagentArchiveRecord, check func(context.Context) error,
) error {
	sample := record.LeadCut()
	var fork *history.ForkPageOrigin
	if lead.Phase == sessionlaunch.ForkProved {
		receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil || planDigest(string(raw)) != sample.ReceiptSHA256 || receipt.Request.Fork == nil || !matchesSnajpagentLeadCommitment(lead, receipt) {
			return sessionlaunch.ErrHeld
		}
		origin, err := snajpagentForkPageOrigin(*receipt.Request.Fork)
		if err != nil {
			return err
		}
		fork = &origin
	}
	writers, err := loadSnajpagentLeadWriterContinuity(ctx, scope, lead, &record)
	if err != nil {
		return err
	}
	return proveSnajpagentStoppedProtectedPage(ctx, archiveCommunicationRef(sample), sample.Journal, writers, sample.InitialSequence, sample.InitialRequestID, fork, check)
}

func proveSnajpagentStoppedProtectedPage(ctx context.Context, ref agentbackend.ConversationRef, journal ownerlaunch.StoppedJournalSnapshot,
	writers sessionlaunch.WriterContinuity, sequence uint64, operation string, fork *history.ForkPageOrigin, check func(context.Context) error,
) error {
	var continuity *history.ProtectedContinuity
	var err error
	policy := "protected-pairs-v1"
	if fork == nil {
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
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: ref.Incarnation, ConversationID: ref.NativeID,
		Directory: filepath.Join(ref.Session.Workspace, "work", ref.Session.Slug), Generation: journal.Owner.InstanceID}
	admission := history.StoppedProtectedAdmission{Conversation: ref, Identity: id, Journal: journal, PolicyRevision: policy,
		InitialSequence: sequence, InitialID: operation, Turns: true, Continuity: continuity, Fork: fork}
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
	if _, err := reader.ReadPage(ctx, id, ""); err != nil {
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

func verifySnajpagentDrainedLead(ctx context.Context, host *hostcontroller.Controller, lead sessionlaunch.LeadCustody,
	receiptSHA string, sample SnajpagentArchiveSample, check func(context.Context) error,
) error {
	ready, err := json.Marshal(lead)
	sequence, operation, originErr := lead.Origin()
	if err != nil || originErr != nil || planDigest(string(ready)) != sample.ReadySHA256 || receiptSHA != sample.ReceiptSHA256 ||
		lead.Owner != sample.Owner || sample.InitialSequence != sequence || sample.InitialRequestID != operation {
		return sessionlaunch.ErrHeld
	}
	current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}
	target, err := current.Target()
	if err != nil || target != sample.Target || host.ValidateRequest(current.Descriptor, target.Invocation.RequestRef) != nil {
		return sessionlaunch.ErrHeld
	}
	observed, err := host.InspectCurrent(ctx, target.Invocation)
	if err != nil || observed.InvocationRef != target.Invocation || observed.Outcome != hostcontroller.Stopped ||
		observed.MainPID != 0 || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return proveSnajpagentArchiveStopped(ctx, sample, check)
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
		if err := ProveSnajpagentCohortDrain(ctx, options, record, false); err != nil {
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
func openSnajpagentArchiveTeamRead(ctx context.Context, scope SnajpagentReceiptScope, binding session.BackendBinding) (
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
	for _, key := range keys {
		unlock, err := store.LockConversation(ctx, scope.Slug, key)
		if err != nil {
			release()
			return nil, nil, err
		}
		releases = append(releases, unlock)
	}
	return &snajpagentArchiveTeamRead{store: store, roster: roster}, release, nil
}

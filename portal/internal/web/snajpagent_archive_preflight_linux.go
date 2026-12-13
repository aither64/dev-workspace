package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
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
	Check                 func(context.Context) error
}

// PreflightSnajpagentArchive samples the original owner without changing it.
// Once the caller supplies the exact durable prepared target, it may perform
// that target's single host drain. Lifecycle publication and cleanup remain the
// command owner's responsibility.
func PreflightSnajpagentArchive(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveSample, error) {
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
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil {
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
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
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
	access := snajpagentArchiveAccess{locks: locks, target: target, confirm: confirm, read: admit, ownsLifecycle: true,
		archiveLifetime: ctx, readLifetime: ctx, communicationExpected: options.CommunicationExpected,
		requireCommunicationExpired: options.DrainSample != nil}
	sample, err := server.preflightSnajpagentArchive(ctx, archiveRequest, access, snajpagentArchiveServices{
		host: host, hostRoot: installed.HostStateRoot, gateway: options.GatewayProvider,
		authDirectory: installed.AuthDirectory, storeVersion: installed.deliveryStoreVersion(),
	})
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if options.DrainSample != nil {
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
	}
	return sample, nil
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
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil {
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
			if err != nil || archived.Sample != sample {
				return sessionlaunch.ErrHeld
			}
			finalized = at
		case origin == "" && options.Operation == "archive" && finalized != "":
			origin = options.OperationID
		default:
			return sessionlaunch.ErrHeld
		}
		receipt, raw, receiptErr := readSnajpagentLifecycleReceipt(scope)
		roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
		_, rosterErr := os.Lstat(roster)
		if receiptErr != nil || planDigest(string(raw)) != facts.ReceiptSHA256 || !errors.Is(rosterErr, os.ErrNotExist) {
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
		controller := sessionlaunch.Controller{Bindings: session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}}
		lead, err = controller.OpenLead(ctx, facts.Creation, binding, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
			_, err := admit(ctx, scope)
			return err
		})
	} else {
		lead, err = OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	}
	if err != nil {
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
	if check(ctx) != nil || checkSnajpagentArchiveCommunication(ctx, scope.UserStateRoot, sample) != nil {
		return sessionlaunch.ErrHeld
	}
	return verifySnajpagentDrainedLead(ctx, host, lead, facts.ReceiptSHA256, sample, check)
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
	if err != nil || planDigest(string(ready)) != sample.ReadySHA256 || receiptSHA != sample.ReceiptSHA256 ||
		lead.Owner != sample.Owner {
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
	options.DrainSample = &record.Sample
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

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type SnajpagentLifecyclePackageRoute struct {
	ArchivedFrom, ReviveContinuation, RevivePreparation string
	DrainedArchive                                      *SnajpagentArchiveRecord
	ArchiveFinalizedAt                                  string
	AllowPendingArchivePrivacy                          bool
	RequireOrdinaryWriter                               bool
}

type SnajpagentLifecyclePackageRecovery struct {
	Verify SnajpagentReleasedRecoveryCheck
	Check  func(context.Context, SnajpagentRecoveryPackages) error
}

// ResolveSnajpagentLifecyclePackage proves the retained writer package while
// the caller owns the transition and runtime locks. It only routes the
// operation. The ordinary lifecycle reader must still prove its current cut.
func ResolveSnajpagentLifecyclePackage(ctx context.Context, scope SnajpagentReceiptScope, hostRoot, hostHelper, nixStore string,
	check func(context.Context) error, admitPackage func(context.Context, string) error, route SnajpagentLifecyclePackageRoute,
	recovery *SnajpagentLifecyclePackageRecovery,
) (string, error) {
	verifyRoot := func(ctx context.Context, root, app string) error {
		return newSnajpagentRootVerifier(nixStore, hostRoot, root, app)(ctx, root, app, false)
	}
	return resolveSnajpagentLifecycleWriter(ctx, scope, hostRoot, hostHelper, check, admitPackage, verifyRoot, route, recovery)
}

func resolveSnajpagentLifecycleWriter(ctx context.Context, scope SnajpagentReceiptScope, hostRoot, hostHelper string,
	check func(context.Context) error, admitPackage func(context.Context, string) error, verifyRoot func(context.Context, string, string) error,
	route SnajpagentLifecyclePackageRoute, recovery *SnajpagentLifecyclePackageRecovery,
) (string, error) {
	if check == nil || admitPackage == nil ||
		(route.ReviveContinuation != "" || route.RevivePreparation != "") && route.ArchivedFrom == "" ||
		route.ReviveContinuation != "" && route.RevivePreparation != "" ||
		route.DrainedArchive != nil && route.ArchivedFrom != "" ||
		recovery != nil && (recovery.Verify == nil || recovery.Check == nil) {
		return "", sessionlaunch.ErrHeld
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if requireNoSnajpagentUpdate(scope) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		history, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: history}, err
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return "", sessionlaunch.ErrHeld
	}
	defer retained.directory.Close()

	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return "", sessionlaunch.ErrHeld
	}
	unlock, err := teams.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return "", sessionlaunch.ErrHeld
	}
	defer unlock()
	var archive *SnajpagentArchiveRecord
	var revive *session.LifecycleProgress
	switch {
	case route.ArchivedFrom != "":
		record, finalized, err := readSnajpagentArchivedRecord(scope, route.ArchivedFrom)
		if err != nil || record.Sample.ReceiptSHA256 != retained.facts.ReceiptSHA256 {
			return "", sessionlaunch.ErrHeld
		}
		if route.RevivePreparation != "" {
			revive, err = checkSnajpagentMovedRevivePreparation(scope, retained.receipt, record, route.RevivePreparation)
		} else {
			revive, err = checkSnajpagentLifecycleArchiveTracking(scope, retained.receipt, record, finalized, route.ReviveContinuation)
		}
		if err != nil {
			return "", sessionlaunch.ErrHeld
		}
		archive = &record
	case route.DrainedArchive != nil:
		archive = route.DrainedArchive
		if archive.Sample.ReceiptSHA256 != retained.facts.ReceiptSHA256 ||
			checkSnajpagentDrainedArchiveTracking(scope, retained.receipt, route) != nil {
			return "", sessionlaunch.ErrHeld
		}
	}
	frozen := func(ctx context.Context) error {
		if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission); err != nil {
			return err
		}
		if route.RevivePreparation != "" {
			current, err := checkSnajpagentMovedRevivePreparation(scope, retained.receipt, *archive, route.RevivePreparation)
			if err != nil || current.Evidence != revive.Evidence || current.Phase != revive.Phase {
				return sessionlaunch.ErrHeld
			}
			switch current.Phase {
			case "prepared", "tracking_restored", "tracking_committed", "tracking_saved":
				if archive.Cohort != nil {
					roster, err := teams.LoadSnajpagent(scope.Slug)
					if err != nil || !archive.Cohort.matchesTerminalRoster(roster) {
						return sessionlaunch.ErrHeld
					}
				}
			}
		} else if revive != nil && recheckSnajpagentRuntimeRevive(scope, revive, *archive) != nil {
			return sessionlaunch.ErrHeld
		}
		if route.DrainedArchive != nil && checkSnajpagentDrainedArchiveTracking(scope, retained.receipt, route) != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	verifyTeam := func(ctx context.Context, original, current session.BackendBinding) error {
		roster, err := teams.LoadSnajpagent(scope.Slug)
		if err != nil || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		return roster.VerifyBinding(original, current)
	}
	lead, err := sessionlaunch.InspectRetained(ctx, bindings, scope.Slug, verifyTeam)
	spec := lead.Spec
	app := spec.Descriptor.AppStorePath
	if err != nil || lead.Binding.State != "ready" || !matchesSnajpagentSpec(retained.receipt, spec) ||
		spec.WorkspaceUID == 0 || spec.WorkspaceUID != uint32(os.Geteuid()) ||
		spec.InstanceDirectory != filepath.Join(hostRoot, "instances", spec.Descriptor.InstanceID) ||
		admitPackage(ctx, app) != nil {
		return "", sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(hostRoot, hostHelper)
	if err != nil || host.ValidateRequest(spec.Descriptor, lead.Host) != nil ||
		verifyRoot(ctx, spec.PackageRoot, app) != nil ||
		frozen(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	ordinaryOnly := route.RequireOrdinaryWriter || route.RevivePreparation != ""
	controller := snajpagentContinuityController(scope)
	var verifyRecovery SnajpagentReleasedRecoveryCheck
	// The existing Archive/Revive phases lack a sealed joined Room and
	// operation-bound retirement for transferred ownership. Resolve the
	// whole ordinary chain with the released verifier unavailable.
	if recovery != nil && !ordinaryOnly {
		verifyRecovery = recovery.Verify
		bindSnajpagentReleasedRecovery(&controller, scope, retained.facts.ReceiptSHA256, func(ctx context.Context) error {
			return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
		}, verifyRecovery)
	}
	var current sessionlaunch.LeadCustody
	if archive != nil {
		current, err = controller.ArchivedLead(ctx, lead, archive.resumeArchive())
	} else if recovery == nil && !ordinaryOnly {
		current, err = controller.CurrentRetainedLead(ctx, lead)
	} else {
		var verify sessionlaunch.TeamBindingRead
		if lead.Binding.Revision > 3 {
			verify = verifyTeam
		}
		current, _, err = openSnajpagentLeadCustodyWithResume(ctx, scope, lead.Binding, admit, false, verify,
			nil, snajpagentForkPeerStartup{}, verifyRecovery)
	}
	if err != nil {
		return "", err
	}
	if route.RevivePreparation != "" {
		controller.Admit = func(ctx context.Context, selected agentbackend.SessionRef, id string) error {
			if selected != retained.facts.Creation.Session || id != retained.facts.Creation.ReceiptID {
				return sessionlaunch.ErrHeld
			}
			return frozen(ctx)
		}
		controller.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{Binding: verifyTeam}
		link := sessionlaunch.ManagedResumeLink{ArchiveOperation: archive.OperationID, ArchiveSHA256: revive.ManagedRevive.ArchiveSHA256}
		arm, found, err := controller.InspectManagedResume(ctx, current, revive.JournalID, link)
		if err != nil {
			return "", err
		}
		switch revive.Phase {
		case "prepared", "tracking_restored", "tracking_committed", "tracking_saved":
			if found {
				return "", sessionlaunch.ErrHeld
			}
		case "runtime_starting":
		case "runtime_started", "revived":
			if !found || arm.Phase != sessionlaunch.Ready {
				return "", sessionlaunch.ErrHeld
			}
		default:
			return "", sessionlaunch.ErrHeld
		}
	}
	currentApp := current.Spec.Descriptor.AppStorePath
	if current.OriginalApp() != app || frozen(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	if recovery == nil {
		if currentApp == app {
			return app, nil
		}
		if _, adopted := current.AdoptedUpdate(); !adopted || admitPackage(ctx, currentApp) != nil {
			return "", sessionlaunch.ErrHeld
		}
	} else {
		packages, err := ReadSnajpagentRecoveryPackages(ctx, scope, current, archive, admit, verifyRecovery)
		if err != nil || packages.OriginalApp != app || recovery.Check(ctx, packages) != nil || frozen(ctx) != nil {
			return "", errors.Join(err, sessionlaunch.ErrHeld)
		}
		if len(packages.Recovery) == 0 {
			if currentApp != app {
				return "", sessionlaunch.ErrHeld
			}
			return app, nil
		}
	}
	spec = current.Spec
	if spec.WorkspaceUID != lead.Spec.WorkspaceUID || spec.InstanceDirectory != filepath.Join(hostRoot, "instances", spec.Descriptor.InstanceID) ||
		host.ValidateRequest(spec.Descriptor, current.Host) != nil ||
		verifyRoot(ctx, spec.PackageRoot, currentApp) != nil ||
		frozen(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return currentApp, nil
}

func checkSnajpagentDrainedArchiveTracking(scope SnajpagentReceiptScope, receipt snajpagentCreationReceipt,
	route SnajpagentLifecyclePackageRoute,
) error {
	if route.DrainedArchive == nil {
		return sessionlaunch.ErrHeld
	}
	progress, record, err := readSnajpagentManagedDrain(scope.Workspace, scope.Slug)
	if err != nil || progress.Operation != "archive" || progress.Mode != "archived" ||
		record.Phase != "drained" || !reflect.DeepEqual(record, *route.DrainedArchive) {
		return sessionlaunch.ErrHeld
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || tracking == nil {
		return sessionlaunch.ErrHeld
	}
	if tracking.Archived {
		if _, err := time.Parse(time.RFC3339, route.ArchiveFinalizedAt); err != nil ||
			tracking.FinalizedAt != route.ArchiveFinalizedAt ||
			!matchesSnajpagentArchivedTracking(tracking, receipt, record.OperationID) {
			return sessionlaunch.ErrHeld
		}
		switch progress.Phase {
		case "clusters_released", "tracking_archived", "tracking_committed", "tracking_saved", "thread_retired", "runtime_retired", "archived":
		default:
			return sessionlaunch.ErrHeld
		}
		allowPending := route.AllowPendingArchivePrivacy && (progress.Phase == "clusters_released" || progress.Phase == "tracking_archived")
		if !matchesSnajpagentMovedArchivePrivacy(scope, SnajpagentArchivePreflightOptions{
			Operation: "archive", InProgressFinalizedAt: route.ArchiveFinalizedAt, AllowPendingPrivacy: allowPending,
		}, tracking.Sensitive, true) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	projected := *tracking
	if tracking.Lifecycle == "archived" && progress.Phase == "clusters_released" {
		projected.Lifecycle = "active"
	}
	if !matchesSnajpagentTracking(&projected, receipt, "ready") ||
		!matchesRetainedSnajpagentPrivacy(scope, tracking.Sensitive) ||
		(tracking.ArchiveOperationID == "" && tracking.FinalizedAt != "") ||
		(tracking.ArchiveOperationID != "" && (progress.Phase != "clusters_released" ||
			tracking.ArchiveOperationID != record.OperationID || tracking.FinalizedAt != route.ArchiveFinalizedAt)) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func checkSnajpagentLifecycleArchiveTracking(scope SnajpagentReceiptScope, receipt snajpagentCreationReceipt,
	record SnajpagentArchiveRecord, finalized, continuation string,
) (*session.LifecycleProgress, error) {
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || tracking == nil {
		return nil, sessionlaunch.ErrHeld
	}
	if continuation == "" {
		if tracking.FinalizedAt != finalized || !matchesSnajpagentArchivedTracking(tracking, receipt, record.OperationID) ||
			!matchesRetainedSnajpagentArchivedPrivacy(scope, tracking.Sensitive) {
			return nil, sessionlaunch.ErrHeld
		}
		return nil, nil
	}
	progress, err := readSnajpagentRuntimeRevive(scope, continuation, record)
	if err != nil || !matchesSnajpagentTracking(tracking, receipt, "ready") ||
		tracking.ArchiveOperationID != "" || tracking.FinalizedAt != "" ||
		!matchesRetainedSnajpagentPrivacy(scope, tracking.Sensitive) ||
		progress.ManagedRevive.VerifyRestoredTracking(tracking) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return progress, nil
}

// A moved tracking prefix authorizes only the pending bind or restore. The
// ordinary writer chain is independently required by the package selector.
func checkSnajpagentMovedRevivePreparation(scope SnajpagentReceiptScope, receipt snajpagentCreationReceipt,
	record SnajpagentArchiveRecord, operation string,
) (*session.LifecycleProgress, error) {
	progress, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
	if err != nil || progress == nil || progress.Operation != "revive" || progress.JournalID != operation ||
		operation == record.OperationID || progress.ManagedRevive == nil || progress.ManagedRevive.ArchiveOperation != record.OperationID ||
		session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	digest, err := snajpagentArchiveDigest(record)
	if err != nil || progress.ManagedRevive.ArchiveSHA256 != digest ||
		progress.ManagedRevive.VerifyMovedTracking(scope.Workspace, scope.Slug, progress.Phase == "prepared") != nil {
		return nil, sessionlaunch.ErrHeld
	}
	if progress.Phase == "prepared" {
		if !matchesRetainedSnajpagentArchivedPrivacy(scope, receipt.Request.Sensitive) {
			return nil, sessionlaunch.ErrHeld
		}
	} else if !matchesRetainedSnajpagentArchivedPrivacy(scope, receipt.Request.Sensitive) &&
		!matchesRetainedSnajpagentPrivacy(scope, receipt.Request.Sensitive) {
		return nil, sessionlaunch.ErrHeld
	}
	return progress, nil
}

// The browser can reserve a restart before the operation journal exists.
func requireNoSnajpagentUpdate(scope SnajpagentReceiptScope) error {
	operation, exists, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || exists && restartUpdateUnresolved(operation) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

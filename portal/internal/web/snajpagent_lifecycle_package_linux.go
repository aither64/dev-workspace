package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type SnajpagentLifecyclePackageRecovery struct {
	ArchivedFrom string
	Verify       SnajpagentReleasedRecoveryCheck
	Check        func(context.Context, SnajpagentRecoveryPackages) error
}

// ResolveSnajpagentLifecyclePackage proves the original launch package while
// the caller owns the transition and runtime locks. It only routes the
// operation. The ordinary lifecycle reader must still prove its current cut.
func ResolveSnajpagentLifecyclePackage(ctx context.Context, scope SnajpagentReceiptScope, hostRoot, hostHelper, nixStore string,
	check func(context.Context) error, admitPackage func(context.Context, string) error, recovery *SnajpagentLifecyclePackageRecovery,
) (string, error) {
	if check == nil || admitPackage == nil {
		return "", sessionlaunch.ErrHeld
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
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
		newSnajpagentRootVerifier(nixStore, hostRoot, spec.PackageRoot, app)(ctx, spec.PackageRoot, app, false) != nil ||
		recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission) != nil {
		return "", sessionlaunch.ErrHeld
	}
	if recovery == nil {
		return app, nil
	}
	if recovery.Verify == nil || recovery.Check == nil {
		return "", sessionlaunch.ErrHeld
	}
	frozen := func(ctx context.Context) error {
		return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
	}
	controller := snajpagentContinuityController(scope)
	bindSnajpagentReleasedRecovery(&controller, scope, retained.facts.ReceiptSHA256, frozen, recovery.Verify)
	var archive *SnajpagentArchiveRecord
	var current sessionlaunch.LeadCustody
	if recovery.ArchivedFrom != "" {
		record, finalized, err := readSnajpagentArchivedRecord(scope, recovery.ArchivedFrom)
		tracking, trackingErr := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
		if err != nil || trackingErr != nil || tracking == nil || tracking.FinalizedAt != finalized ||
			!matchesSnajpagentArchivedTracking(tracking, retained.receipt, recovery.ArchivedFrom) ||
			!matchesRetainedSnajpagentArchivedPrivacy(scope, tracking.Sensitive) ||
			record.Sample.ReceiptSHA256 != retained.facts.ReceiptSHA256 {
			return "", sessionlaunch.ErrHeld
		}
		archive = &record
		current, err = controller.ArchivedLead(ctx, lead, record.resumeArchive())
		if err != nil {
			return "", err
		}
	} else {
		var verify sessionlaunch.TeamBindingRead
		if lead.Binding.Revision > 3 {
			verify = verifyTeam
		}
		current, _, err = openSnajpagentLeadCustodyWithResume(ctx, scope, lead.Binding, admit, false, verify,
			nil, snajpagentForkPeerStartup{}, recovery.Verify)
		if err != nil {
			return "", err
		}
	}
	packages, err := ReadSnajpagentRecoveryPackages(ctx, scope, current, archive, admit, recovery.Verify)
	if err != nil || packages.OriginalApp != app || recovery.Check(ctx, packages) != nil || frozen(ctx) != nil {
		return "", errors.Join(err, sessionlaunch.ErrHeld)
	}
	if len(packages.Recovery) == 0 {
		return app, nil
	}
	spec = current.Spec
	if spec.WorkspaceUID != lead.Spec.WorkspaceUID || spec.InstanceDirectory != filepath.Join(hostRoot, "instances", spec.Descriptor.InstanceID) ||
		host.ValidateRequest(spec.Descriptor, current.Host) != nil ||
		newSnajpagentRootVerifier(nixStore, hostRoot, spec.PackageRoot, packages.CurrentApp)(ctx, spec.PackageRoot, packages.CurrentApp, false) != nil ||
		frozen(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return packages.CurrentApp, nil
}

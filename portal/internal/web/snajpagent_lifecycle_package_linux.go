package web

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// ResolveSnajpagentLifecyclePackage proves the original launch package while
// the caller owns the transition and runtime locks. It only routes the
// operation. The ordinary lifecycle reader must still prove its current cut.
func ResolveSnajpagentLifecyclePackage(ctx context.Context, scope SnajpagentReceiptScope, hostRoot, hostHelper, nixStore string,
	check func(context.Context) error, admitPackage func(context.Context, string) error,
) (string, error) {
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
	lead, err := sessionlaunch.InspectRetained(ctx, bindings, scope.Slug,
		func(ctx context.Context, original, current session.BackendBinding) error {
			roster, err := teams.LoadSnajpagent(scope.Slug)
			if err != nil || ctx.Err() != nil {
				return sessionlaunch.ErrHeld
			}
			return roster.VerifyBinding(original, current)
		})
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
	return app, nil
}

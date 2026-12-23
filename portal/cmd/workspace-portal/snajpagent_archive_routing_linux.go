package main

import (
	"context"
	"path/filepath"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

// selectSnajpagentLifecycleCommand separates the executable running the
// command from the A profile and from the retained writer selected later.
func selectSnajpagentLifecycleCommand(options serveOptions, executable string) (*portalServingSelection, error) {
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, errSnajpagentArchive
	}
	if resolved == filepath.Join(options.packageRoot, "bin", "workspace-portal") {
		return nil, nil
	}
	selection, err := openFreshPortalServingSelection(options)
	if err != nil || selection.executable != resolved {
		return nil, errSnajpagentArchive
	}
	return selection, nil
}

func resolveSnajpagentLifecyclePackage(ctx context.Context, selection *portalServingSelection, options serveOptions,
	authority snajpagentNewAuthority, slug, archivedFrom string, check func(context.Context) error,
	services *portalweb.SnajpagentNewServices,
) (string, error) {
	if selection == nil {
		return options.packageRoot, nil
	}
	scope := portalweb.SnajpagentReceiptScope{Workspace: options.workspace, WorkspaceName: options.workspaceName,
		UserStateRoot: options.userStateRoot, Slug: slug}
	var recovery *portalweb.SnajpagentLifecyclePackageRecovery
	if selection.recoveryPackage != "" {
		pair, terminal, err := composeSnajpagentCommandRecovery(options, authority, selection, check)
		if err != nil {
			return "", err
		}
		services.CheckReleasedRecovery = terminal
		services.CheckRecoveryCommandPackage = pair.checkPackage
		services.RecoveryWriterBoundaries = pair.writerBoundaries
		recovery = &portalweb.SnajpagentLifecyclePackageRecovery{ArchivedFrom: archivedFrom, Verify: terminal, Check: pair.checkPackages}
	}
	return portalweb.ResolveSnajpagentLifecyclePackage(ctx, scope, authority.StateRoot, authority.HostHelper, authority.NixStore,
		check, func(ctx context.Context, app string) error {
			return checkInstalledSnajpagentWriter(ctx, options, authority, selection, app)
		}, recovery)
}

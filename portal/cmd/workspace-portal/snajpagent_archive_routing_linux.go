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
	authority snajpagentNewAuthority, slug string, check func(context.Context) error,
) (string, error) {
	if selection == nil {
		return options.packageRoot, nil
	}
	scope := portalweb.SnajpagentReceiptScope{Workspace: options.workspace, WorkspaceName: options.workspaceName,
		UserStateRoot: options.userStateRoot, Slug: slug}
	return portalweb.ResolveSnajpagentLifecyclePackage(ctx, scope, authority.StateRoot, authority.HostHelper, authority.NixStore,
		check, func(ctx context.Context, app string) error {
			if app != options.packageRoot && filepath.Join(app, "bin", "workspace-portal") != selection.executable {
				return errSnajpagentArchive
			}
			return checkInstalledSnajpagentWriter(ctx, options, authority, app)
		})
}

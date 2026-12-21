//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
)

var errCommunicationReportForwarder = errors.New("Run this command from the current Full team lead's command tool.")

func communicationSelectedForwarder(ctx context.Context, options communicationAdmissionOptions, executable,
	name, workspace, registry, state, authority, codexSocket, portalSocket, origin string,
) (func() error, error) {
	instance := workspaceRuntimeInstance(name)
	home := os.Getenv("DEV_WORKSPACE_HOST_HOME")
	fd, err := strconv.Atoi(options.descriptor)
	if err != nil || fd < 3 || instance == "" || !canonicalAbsolutePath(home) || !canonicalAbsolutePath(registry) ||
		!privateWorkspaceRuntimeDirectory(instance) || !privateWorkspaceRuntimeDirectory(authority) ||
		authority != filepath.Join(instance, "authority") || codexSocket != filepath.Join(instance, "app-server.sock") ||
		portalSocket != filepath.Join(instance, "portal.sock") || options.lockPath != filepath.Join(state, "transition.lock") {
		return nil, errCommunicationReportForwarder
	}
	registered := workspaceRegistrationCheckMatching(registry, func(binding workspaceBinding) bool {
		return origin == "https://"+binding.Hostname
	})
	if registered == nil || registered(ctx, name, workspace) != nil {
		return nil, errCommunicationReportForwarder
	}
	selection, err := openPortalServingSelection(serveOptions{
		workspace: workspace, workspaceName: name, packageRoot: options.packageRoot,
		hostProfile: options.profile, compatibleServing: true, servingLinksHome: home,
	}, false)
	if err != nil || selection == nil || !selection.freshManagedNew ||
		!selection.hasSeparatePrimary() || selection.executable != executable {
		return nil, errCommunicationReportForwarder
	}
	check := func() error {
		if registered(ctx, name, workspace) != nil || selection.check() != nil ||
			!snajpagentArchiveLock(fd, options.lockPath, "shared") {
			return errCommunicationReportForwarder
		}
		return ctx.Err()
	}
	return check, check()
}

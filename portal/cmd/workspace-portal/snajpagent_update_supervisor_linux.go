//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func installedSnajpagentUpdateSupervisor(ctx context.Context, authority snajpagentNewAuthority,
	paths snajpagentTeamPaths, options serveOptions, current supervisor.Descriptor, app, digest string,
) (string, func(context.Context) error, error) {
	if app == options.packageRoot {
		return "", nil, nil
	}
	targetNative, marker, err := readSnajpagentUpdateTarget(app)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil || current.AppStorePath != app || current.ReplacesRequestID == "" ||
		current.Workspace != options.workspace || snajpagentDirectWriterDigest(marker.Reader) != rebasedViewerReaderSHA256 {
		return "", nil, errPortalServingSelection
	}
	sourceApp := marker.Sources[0]
	read := func(root string) ([]byte, error) {
		return readSnajpagentAuthorityFile(filepath.Join(root, "share/dev-workspace/portal-serving.json"), 0)
	}
	source, err := readSnajpagentUpdateSupervisorSource(options, sourceApp, read)
	if err != nil {
		return "", nil, err
	}
	options.servingLinksHome = authority.OwnerHome
	if err := bindPortalServingLinks(options, source); err != nil {
		return "", nil, err
	}
	incumbentNative, err := snajpagentReadNative(options.packageRoot)
	if err != nil {
		return "", nil, err
	}
	sourceNative, err := snajpagentReadNative(sourceApp)
	if err != nil || snajpagentDirectWriterDigest(sourceNative) != originalNWriterSHA256 ||
		checkPortalServingReader(source.primaryReader, sourceNative) != nil ||
		snajpagentDirectWriterDigest(source.primaryReader) != originalNOwnReaderSHA256 {
		return "", nil, errPortalServingSelection
	}
	catalog, err := loadSnajpagentTeamCatalog(options.packageRoot)
	if err != nil {
		return "", nil, err
	}
	for _, root := range []string{sourceApp, app} {
		peer, err := loadSnajpagentTeamCatalog(root)
		if err != nil || peer.CatalogDigest != catalog.CatalogDigest {
			return "", nil, errPortalServingSelection
		}
	}
	check := func(ctx context.Context) error {
		if source.check() != nil || paths.checkCurrent(ctx, options.packageRoot, authority, incumbentNative) != nil {
			return errPortalServingSelection
		}
		for _, pair := range []struct{ app, native string }{{sourceApp, sourceNative}, {app, targetNative}} {
			selected := options
			selected.packageRoot = pair.app
			native, err := verifySnajpagentGatewayTurnsPackageWith(selected, authority, 0,
				verifySnajpagentNewPackageFiles, snajpagentReadNative)
			if err != nil || native != pair.native {
				return errPortalServingSelection
			}
		}
		return ctx.Err()
	}
	scope := portalweb.SnajpagentReceiptScope{
		WorkspaceName: options.workspaceName, Workspace: options.workspace, UserStateRoot: paths.UserStateRoot, Slug: current.Slug,
	}
	if err := portalweb.CheckSnajpagentUpdateSupervisor(ctx, scope, current, digest, sourceApp, check); err != nil {
		return "", nil, err
	}
	return sourceApp, check, nil
}

func readSnajpagentUpdateSupervisorSource(options serveOptions, sourceApp string, read func(string) ([]byte, error)) (*portalServingSelection, error) {
	source, err := readPortalServingPackageWithPredecessors(options, filepath.Join(sourceApp, "bin", "workspace-portal"), false, read, nil)
	if err != nil || !source.useOwnWriter || !source.freshManagedNew || source.primaryPackage() != sourceApp ||
		source.packageRoot == sourceApp || source.packageRoot == options.packageRoot ||
		source.updatePackage != "" || source.recoveryPackage != "" || source.primaryReader == "" {
		return nil, errPortalServingSelection
	}
	return source, nil
}

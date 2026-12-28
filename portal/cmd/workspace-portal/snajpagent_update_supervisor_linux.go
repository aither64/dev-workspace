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
		current.Workspace != options.workspace {
		return "", nil, errPortalServingSelection
	}

	read := func(root string) ([]byte, error) {
		return readSnajpagentAuthorityFile(filepath.Join(root, "share/dev-workspace/portal-serving.json"), 0)
	}
	var source *portalServingSelection
	var primaryNative string
	if marker.Primary == "" {
		source, err = readSnajpagentUpdateSupervisorSource(options, marker.Sources[0], read)
		if err != nil || snajpagentDirectWriterDigest(marker.Reader) != rebasedViewerReaderSHA256 {
			return "", nil, errPortalServingSelection
		}
	} else {
		var readErr error
		primaryNative, readErr = snajpagentReadNative(marker.Primary)
		if readErr != nil {
			return "", nil, errPortalServingSelection
		}
		source, err = readPortalServingPackage(options, filepath.Join(marker.Primary, "bin", "workspace-portal"), false, read)
		if err != nil || !source.useOwnWriter || !source.freshManagedNew || source.primaryPackage() != marker.Primary ||
			!source.qualifiedUpdateChain(marker.Sources, primaryNative, marker.Reader) || portalServingOrdinaryOwnReaderSHA256 == "" ||
			snajpagentDirectWriterDigest(source.primaryReader) != portalServingOrdinaryOwnReaderSHA256 {
			return "", nil, errPortalServingSelection
		}
	}
	options.servingLinksHome = authority.OwnerHome
	if err := bindPortalServingLinks(options, source); err != nil {
		return "", nil, err
	}
	incumbentNative, err := snajpagentReadNative(options.packageRoot)
	if err != nil {
		return "", nil, err
	}
	// The launch credential and stopped transfer select exactly one of
	// the approved sources. Validate the entire immutable list before Ready.
	natives := map[string]string{app: targetNative}
	for _, root := range marker.Sources {
		expected := originalNWriterSHA256
		if marker.Primary != "" {
			expected = portalServingOrdinaryWriterSHA256
			if prior := source.ordinaryPredecessor(root); prior != nil {
				expected = prior.WriterSHA256
			} else if retained := source.retainedNatives[root]; retained.writer != "" && retained.writer != primaryNative {
				expected = retained.digest
			}
		} else if snajpagentDirectWriterDigest(source.primaryReader) != originalNOwnReaderSHA256 {
			return "", nil, errPortalServingSelection
		}
		native, err := snajpagentReadNative(root)
		if err != nil || snajpagentDirectWriterDigest(native) != expected || checkPortalServingReader(source.primaryReader, native) != nil {
			return "", nil, errPortalServingSelection
		}
		natives[root] = native
	}
	catalog, err := loadSnajpagentTeamCatalog(options.packageRoot)
	if err != nil {
		return "", nil, err
	}
	for root := range natives {
		peer, err := loadSnajpagentTeamCatalog(root)
		if err != nil || peer.CatalogDigest != catalog.CatalogDigest {
			return "", nil, errPortalServingSelection
		}
	}
	check := func(ctx context.Context) error {
		if source.check() != nil || paths.checkCurrent(ctx, options.packageRoot, authority, incumbentNative) != nil {
			return errPortalServingSelection
		}
		for root, expected := range natives {
			selected := options
			selected.packageRoot = root
			native, err := verifySnajpagentGatewayTurnsPackageWith(selected, authority, 0,
				verifySnajpagentNewPackageFiles, snajpagentReadNative)
			if err != nil || native != expected {
				return errPortalServingSelection
			}
		}
		return ctx.Err()
	}
	scope := portalweb.SnajpagentReceiptScope{
		WorkspaceName: options.workspaceName, Workspace: options.workspace, UserStateRoot: paths.UserStateRoot, Slug: current.Slug,
	}
	sourceApp, err := portalweb.CheckSnajpagentUpdateSupervisor(ctx, scope, current, digest, marker.Sources, check)
	if err != nil {
		return "", nil, err
	}
	// Retain only the authenticated source and target for recurring checks.
	natives = map[string]string{sourceApp: natives[sourceApp], app: targetNative}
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

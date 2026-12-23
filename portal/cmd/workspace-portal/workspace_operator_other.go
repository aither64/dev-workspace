//go:build !linux

package main

import (
	"context"
	"net"
	"net/http"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func nginxOperatorConnection() func(context.Context, net.Conn) context.Context { return nil }

func authenticatedWorkspaceRouter(next http.Handler) http.Handler { return next }

func installedPortalOperatorConnection(serveOptions) func(context.Context, net.Conn) context.Context {
	return nil
}

func loadServePairedSnajpagentWriters(context.Context, serveOptions, *portalServingSelection) (*portalweb.SnajpagentPairedWriter, *portalweb.SnajpagentPairedWriter, *portalweb.SnajpagentPairedWriter, *portalweb.SnajpagentPairedWriter, *portalweb.SnajpagentPairedWriter, *portalweb.SnajpagentPairedWriter, error) {
	return nil, nil, nil, nil, nil, nil, errPortalServingSelection
}

func openPortalServingSelection(options serveOptions, _ bool) (*portalServingSelection, error) {
	if options.compatibleServing {
		return nil, errPortalServingSelection
	}
	return nil, nil
}

func checkPortalServingPair([]string) error {
	return errPortalServingSelection
}

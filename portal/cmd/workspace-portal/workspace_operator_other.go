//go:build !linux

package main

import (
	"context"
	"net"
	"net/http"
)

func nginxOperatorConnection() func(context.Context, net.Conn) context.Context { return nil }

func authenticatedWorkspaceRouter(next http.Handler) http.Handler { return next }

func installedPortalOperatorConnection(serveOptions) func(context.Context, net.Conn) context.Context {
	return nil
}

func openPortalServingSelection(options serveOptions) (*portalServingSelection, error) {
	if options.compatibleServing {
		return nil, errPortalServingSelection
	}
	return nil, nil
}

func checkPortalServingPair([]string) error {
	return errPortalServingSelection
}

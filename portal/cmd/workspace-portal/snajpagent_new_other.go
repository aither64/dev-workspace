//go:build !linux

package main

import (
	"context"
	"os"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func loadServeSnajpagentNewCold(context.Context, serveOptions, workspaceRegistrationReader, workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	return nil, nil, nil
}

//go:build !linux

package main

import (
	"context"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func loadServeSnajpagentNew(context.Context, serveOptions, func(context.Context, string, string) error) (*portalweb.SnajpagentNewServices, error) {
	return nil, nil
}

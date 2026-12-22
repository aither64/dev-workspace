package workspacecodex

import (
	"context"
	"errors"
	"os"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
)

// ModelsForDirectory uses the same trusted destination resolver as native
// creation. A selected provider can also be validated before its journal exists.
func (c *Client) ModelsForDirectory(ctx context.Context, cwd, profile, selected string) ([]codex.Model, error) {
	_, models, err := c.ModelsForDirectoryWithProvider(ctx, cwd, profile, selected)
	return models, err
}

// ModelsForDirectoryWithProvider also reports the effective registered route
// used to read the catalog. An unregistered server has no resolved provider.
func (c *Client) ModelsForDirectoryWithProvider(ctx context.Context, cwd, profile, selected string) (string, []codex.Model, error) {
	state, err := c.providerState()
	if err != nil {
		return "", nil, err
	}
	if state == nil {
		if selected != "" {
			return "", nil, errors.New("provider catalog is unavailable")
		}
		models, err := c.Client.ListModels(ctx)
		return "", models, err
	}
	if selected == "" && cwd != "" {
		settings, err := c.providerRequestSettings(ctx, codex.LifecycleRequest{Method: "thread/start", Cwd: cwd})
		if err != nil {
			return "", nil, err
		}
		selected = settings.ModelProvider
	}
	if selected == "" {
		selected = state.Active
	}
	models, err := codexproviders.ReadModels(ctx, profile, c.workspace, os.Getenv("DEV_WORKSPACE_NAME"), selected)
	return selected, models, err
}

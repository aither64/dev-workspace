package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

func projectSnajpagentProvider(catalog codexproviders.Catalog, gatewayID string, request snajpagentNewRequest) (providerconfig.Config, error) {
	var config providerconfig.Config
	gateway, err := catalog.Find(gatewayID)
	if err != nil || gateway.Kind != "codex-lb" {
		return config, sessionlaunch.ErrHeld
	}
	selected, err := catalog.Find(request.HostProvider)
	if err != nil {
		return config, sessionlaunch.ErrHeld
	}
	var native providerconfig.ProfileID
	switch {
	case selected.ID == "openai" && selected.Kind == "subscription":
		native = providerconfig.Subscription
	case selected.ID == gateway.ID && selected.Kind == "codex-lb":
		native = providerconfig.Gateway
	default:
		return config, sessionlaunch.ErrHeld
	}
	if native != request.Profile {
		return config, sessionlaunch.ErrConflict
	}
	return providerconfig.Config{
		GatewayBaseURL: gateway.BaseURL,
		GatewayKeyFile: gateway.TokenFile,
		Primary: providerconfig.Selection{
			Profile: native,
			Model:   providerconfig.Model{ID: request.Model, Effort: request.Effort},
		},
	}, nil
}

func (s *Server) installedSnajpagentProvider(receipt snajpagentCreationReceipt) (providerconfig.Config, error) {
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return config, err
	}
	if _, err := snajpagentAcceptedProvider(config, receipt); err != nil {
		return providerconfig.Config{}, err
	}
	return config, nil
}

func (s *Server) installedSnajpagentSelection(request snajpagentNewRequest) (providerconfig.Config, error) {
	installed := s.config.SnajpagentNew
	catalog, err := codexproviders.ReadCatalog(codexproviders.DefaultCatalog)
	if err != nil {
		return providerconfig.Config{}, fmt.Errorf("%w: installed provider catalog unavailable", sessionlaunch.ErrHeld)
	}
	config, err := projectSnajpagentProvider(catalog, installed.GatewayProvider, request)
	if err != nil {
		return config, err
	}
	return config, checkInstalledSnajpagentEnrollment(config, installed.AuthDirectory)
}

// The gateway uses an installed file reference. Keep credential contents
// inside native execution. A private auth directory is a launch prerequisite
// even for the gateway. Subscription needs separate positive native evidence.
func checkInstalledSnajpagentEnrollment(config providerconfig.Config, authDirectory string) error {
	if config.Primary.Profile != providerconfig.Gateway || config.Fallback != nil {
		return fmt.Errorf("%w: positive native subscription enrollment is unavailable", sessionlaunch.ErrHeld)
	}
	if real, err := filepath.EvalSymlinks(authDirectory); err != nil || real != authDirectory {
		return fmt.Errorf("%w: workspace auth directory unavailable", sessionlaunch.ErrHeld)
	}
	if err := privatePreparationDirectory(authDirectory); err != nil {
		return fmt.Errorf("%w: workspace auth directory unavailable", sessionlaunch.ErrHeld)
	}
	info, err := os.Stat(config.GatewayKeyFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 ||
		unix.Faccessat(unix.AT_FDCWD, config.GatewayKeyFile, unix.R_OK, unix.AT_EACCESS) != nil {
		return fmt.Errorf("%w: installed gateway credential file unavailable", sessionlaunch.ErrHeld)
	}
	return nil
}

func (s *Server) authorizeInstalledSnajpagentProvider(ctx context.Context, receipt snajpagentCreationReceipt) (providerconfig.Config, error) {
	config, err := s.authorizeInstalledSnajpagentSelection(ctx, receipt.Request)
	if err != nil {
		return config, err
	}
	if _, err := snajpagentAcceptedProvider(config, receipt); err != nil {
		return providerconfig.Config{}, err
	}
	return config, nil
}

func (s *Server) authorizeInstalledSnajpagentSelection(ctx context.Context, request snajpagentNewRequest) (providerconfig.Config, error) {
	config, err := s.installedSnajpagentSelection(request)
	if err != nil {
		return config, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	models, err := codexproviders.ReadModels(ctx, s.config.HostProfile, s.config.Workspace, s.config.WorkspaceName, request.HostProvider)
	if err != nil {
		return providerconfig.Config{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	if err := validateModelMembership(models, codex.ThreadSettings{
		Model: request.Model, ReasoningEffort: request.Effort,
	}, false); err != nil {
		return providerconfig.Config{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	// Match a fresh catalog projection after the model query. This holds a
	// withdrawn or changed source even if the old catalog returned a model.
	if err := ctx.Err(); err != nil {
		return providerconfig.Config{}, err
	}
	current, err := s.installedSnajpagentSelection(request)
	if err != nil {
		return providerconfig.Config{}, err
	}
	if current != config {
		return providerconfig.Config{}, sessionlaunch.ErrConflict
	}
	return current, nil
}

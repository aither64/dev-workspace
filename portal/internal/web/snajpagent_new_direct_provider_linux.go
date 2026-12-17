//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

var errManagedNewDirectPair = errors.New("direct subscription model or effort is unavailable")

func (receipt snajpagentCreationReceipt) matchesInstalledProvider(gateway string) bool {
	if receipt.Snajpagent.NativeDirect {
		return receipt.Request.HostProvider == "openai" && receipt.Request.Profile == providerconfig.Subscription
	}
	return receipt.Request.HostProvider == gateway && receipt.Request.Profile == providerconfig.Gateway
}

func (installed *SnajpagentNewServices) providerMenu(identity snajpagentCreationIdentity) *providerconfig.LaunchMenu {
	if identity.NativeDirect {
		return installed.DirectSelectionMenu
	}
	return installed.SelectionMenu
}

// The separate installed authority qualifies direct use without observing
// login. Native startup proves subscription catalog membership.
func (installed *SnajpagentNewServices) checkDirectProvider(ctx context.Context) error {
	if installed == nil || !installed.ManagedSessionV1 || installed.CheckNativeDirect == nil ||
		installed.CheckDirectProviderMenu == nil || !validSnajpagentDirectMenu(installed.DirectSelectionMenu) ||
		installed.DirectSelectionMenu.Profiles[0].HostProvider != installed.GatewayProvider ||
		installed.CheckNativeDirect(ctx) != nil || installed.CheckDirectProviderMenu(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func validSnajpagentDirectMenu(menu *providerconfig.LaunchMenu) bool {
	return menu != nil && menu.Fallback == nil && menu.Initial.Profile == providerconfig.Subscription && menu.Validate() == nil
}

func snajpagentDirectMenuAllowsPreset(menu *providerconfig.LaunchMenu, preset teamruntime.Preset) bool {
	return validSnajpagentDirectMenu(menu) && snajpagentDirectPresetSelection(menu, preset) == nil
}

func snajpagentDirectPresetSelection(menu *providerconfig.LaunchMenu, preset teamruntime.Preset) error {
	// The separate gateway profile supplies the same literal pair for the
	// isolated private IRC reply path.
	allows := func(model, effort string) bool {
		for _, profile := range menu.Profiles {
			if !slices.ContainsFunc(profile.Models, func(row providerconfig.LaunchModel) bool {
				return row.ID == model && slices.Contains(row.Efforts, effort)
			}) {
				return false
			}
		}
		return true
	}
	if !allows(preset.LeadModel, preset.LeadEffort) {
		return fmt.Errorf("%w for lead (%s/%s)", errManagedNewDirectPair, preset.LeadModel, preset.LeadEffort)
	}
	for _, member := range preset.Members {
		if !allows(member.Model, member.Effort) {
			return fmt.Errorf("%w for %s (%s/%s)", errManagedNewDirectPair, member.Address, member.Model, member.Effort)
		}
	}
	return nil
}

func (s *Server) managedNewProviderSelection(ctx context.Context, input preparationInput) (providerconfig.Config, error) {
	installed := s.config.SnajpagentNew
	profile := providerconfig.Gateway
	if input.Provider == "openai" {
		if !s.snajpagentTeamPackageAvailable() || installed.CheckTeam(ctx) != nil {
			return providerconfig.Config{}, sessionlaunch.ErrHeld
		}
		if err := installed.checkDirectProvider(ctx); err != nil {
			return providerconfig.Config{}, err
		}
		profile = providerconfig.Subscription
	}
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
		HostProvider: input.Provider, Profile: profile, Model: input.Model.Value, Effort: input.Effort.Value,
	})
	if err != nil {
		return config, err
	}
	if profile == providerconfig.Subscription {
		if _, err := providerconfig.PrepareDirect(config, *installed.DirectSelectionMenu, input.Daybreak); err != nil {
			return providerconfig.Config{}, fmt.Errorf("%w for lead (%s/%s)", errManagedNewDirectPair, input.Model.Value, input.Effort.Value)
		}
	}
	return config, nil
}

func (s *Server) managedNewPreset(ctx context.Context, input preparationInput) (teamruntime.Preset, error) {
	installed := s.config.SnajpagentNew
	direct := input.Provider == "openai"
	identity := snajpagentCreationIdentity{NativeDirect: direct, NativeTeamFallback: !direct && installed != nil && installed.SelectionMenu != nil}
	if !s.snajpagentNewTeamRouteAvailable(ctx, identity) || s.installedTeams == nil || s.installedTeams.Catalog == nil {
		return teamruntime.Preset{}, sessionlaunch.ErrHeld
	}
	preset, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, input.Team.Value)
	if err != nil || !s.validSnajpagentNewPreset(preset) || preset.CatalogDigest != input.Catalog.Value {
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	if preset.LeadModel != input.Model.Value || preset.LeadEffort != input.Effort.Value {
		if direct {
			return teamruntime.Preset{}, fmt.Errorf("%w for lead. This team uses %s/%s", errManagedNewDirectPair, preset.LeadModel, preset.LeadEffort)
		}
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	if direct {
		if err := snajpagentDirectPresetSelection(installed.DirectSelectionMenu, preset); err != nil {
			return teamruntime.Preset{}, err
		}
	} else if !snajpagentFullMenuAllowsPreset(installed.SelectionMenu, installed.GatewayProvider, preset) {
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	return preset, nil
}

type snajpagentNewProviderOption struct {
	ID            string          `json:"id"`
	Label         string          `json:"label"`
	Daybreak      bool            `json:"daybreak"`
	Models        []backend.Model `json:"models,omitempty"`
	DefaultModel  string          `json:"defaultModel,omitempty"`
	DefaultEffort string          `json:"defaultEffort,omitempty"`
}

func (s *Server) snajpagentNewProviderOptions(ctx context.Context, gateway string) string {
	installed := s.config.SnajpagentNew
	if gateway == "" || !s.snajpagentTeamPackageAvailable() || installed.CheckTeam(ctx) != nil || installed.checkDirectProvider(ctx) != nil {
		return ""
	}
	menu := installed.DirectSelectionMenu
	gatewayProfile, direct := menu.Profiles[0], menu.Profiles[1]
	if gatewayProfile.HostProvider != gateway {
		return ""
	}
	options := struct {
		DefaultProvider string                        `json:"defaultProvider"`
		Providers       []snajpagentNewProviderOption `json:"providers"`
	}{
		DefaultProvider: gateway,
		Providers: []snajpagentNewProviderOption{
			{ID: gateway, Label: gatewayProfile.Label},
			{ID: direct.HostProvider, Label: direct.Label, Daybreak: true,
				DefaultModel: menu.Initial.Model.ID, DefaultEffort: menu.Initial.Model.Effort},
		},
	}
	for _, row := range direct.Models {
		model := backend.Model{ID: row.ID, Model: row.ID, DisplayName: row.ID, DefaultReasoningEffort: row.Efforts[0]}
		for _, effort := range row.Efforts {
			model.SupportedReasoningEfforts = append(model.SupportedReasoningEfforts, backend.ReasoningEffortOption{ReasoningEffort: effort})
		}
		if row.ID == menu.Initial.Model.ID {
			model.DefaultReasoningEffort = menu.Initial.Model.Effort
			model.IsDefault = true
		}
		options.Providers[1].Models = append(options.Providers[1].Models, model)
	}
	data, _ := json.Marshal(options)
	return string(data)
}

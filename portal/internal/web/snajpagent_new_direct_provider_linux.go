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

// A saved launch selects its own model list by reproducing the accepted
// configuration. Only the first workspace menu is offered for new starts.
func (installed *SnajpagentNewServices) receiptMenu(receipt snajpagentCreationReceipt) *providerconfig.LaunchMenu {
	id := receipt.Snajpagent
	if id.ConfigDigest == "" {
		return installed.providerMenu(id)
	}
	base := installed.baseMenu(id)
	if base == nil || !id.NativeDirect && !id.OriginalEffortFallback || len(installed.WorkspaceModels) == 0 {
		return base
	}
	for _, offers := range append([]*providerconfig.LaunchMenu{nil}, installed.WorkspaceModels...) {
		menu := providerconfig.WithModels(base, offers)
		if menu == nil {
			continue
		}
		config := selectableProviderConfig(*menu)
		config.Primary = providerconfig.Selection{Profile: receipt.Request.Profile, Model: providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort}}
		if _, err := snajpagentAcceptedProvider(config, receipt, menu); err == nil {
			return menu
		}
	}
	return nil
}

func (installed *SnajpagentNewServices) providerMenu(identity snajpagentCreationIdentity) *providerconfig.LaunchMenu {
	original := installed.baseMenu(identity)
	if len(installed.WorkspaceModels) == 0 || !identity.NativeDirect && !identity.OriginalEffortFallback {
		return original
	}
	return providerconfig.WithModels(original, installed.WorkspaceModels[0])
}

func (installed *SnajpagentNewServices) baseMenu(identity snajpagentCreationIdentity) *providerconfig.LaunchMenu {
	if identity.NativeDirect {
		if teamruntime.IsBluePreset(identity.DaybreakPreset) {
			return installed.DirectRoleMenu
		}
		return installed.DirectSelectionMenu
	}
	if identity.OriginalEffortFallback {
		return installed.OriginalEffortFallbackMenu
	}
	return installed.SelectionMenu
}

func (installed *SnajpagentNewServices) checkSelectionMenu(ctx context.Context, identity snajpagentCreationIdentity) error {
	if installed == nil || !installed.ManagedSessionV1 || installed.baseMenu(identity) == nil {
		return sessionlaunch.ErrHeld
	}
	if identity.ConfigDigest == "" && len(installed.WorkspaceModels) != 0 && (identity.NativeDirect || identity.OriginalEffortFallback) &&
		(installed.providerMenu(identity) == nil || installed.CheckWorkspaceModels == nil || installed.CheckWorkspaceModels(ctx) != nil) {
		return sessionlaunch.ErrHeld
	}
	if identity.NativeDirect {
		if err := installed.checkDirectProvider(ctx); err != nil {
			return err
		}
		if teamruntime.IsBluePreset(identity.DaybreakPreset) {
			if installed.CheckDirectRoleMenu == nil || !validSnajpagentDirectMenu(installed.DirectRoleMenu) ||
				installed.DirectRoleMenu.Profiles[0].HostProvider != installed.GatewayProvider {
				return sessionlaunch.ErrHeld
			}
			return installed.CheckDirectRoleMenu(ctx)
		}
		return nil
	}
	check := installed.CheckProviderMenu
	if identity.OriginalEffortFallback {
		check = installed.CheckOriginalEffortFallbackMenu
	}
	if check == nil {
		return sessionlaunch.ErrHeld
	}
	return check(ctx)
}

func (s *Server) freshSnajpagentProviderIdentity(input preparationInput) snajpagentCreationIdentity {
	installed := s.config.SnajpagentNew
	direct := input.Provider == "openai" && installed != nil && installed.GatewayTurns != ""
	original := !direct && input.Plan == nil && installed != nil && installed.OriginalEffortFallbackMenu != nil
	return snajpagentCreationIdentity{
		NativeDirect: direct, PrimaryDaybreak: direct && input.Daybreak, DaybreakPreset: input.DaybreakPreset,
		OriginalEffortFallback: original,
		NativeTeamFallback:     !direct && input.Team.Present && installed != nil && (original || installed.SelectionMenu != nil),
	}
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
	return validSnajpagentDirectMenu(menu) && snajpagentDirectPresetSelection(menu, preset, "") == nil
}

func snajpagentProfileAllowsModel(profile providerconfig.LaunchProfile, model, effort string) bool {
	return slices.ContainsFunc(profile.Models, func(row providerconfig.LaunchModel) bool {
		return row.ID == model && slices.Contains(row.Efforts, effort)
	})
}

func snajpagentDirectAllowsRole(menu *providerconfig.LaunchMenu, model, effort string, full bool, marker string) bool {
	if marker != "" && !teamruntime.MatchesDaybreakModel(marker, model) && (model != "gpt-6-luna" || effort != "low") {
		return false
	}
	return snajpagentProfileAllowsModel(menu.Profiles[1], model, effort) &&
		(!full || snajpagentProfileAllowsModel(menu.Profiles[0], model, effort))
}

func snajpagentDirectPresetSelection(menu *providerconfig.LaunchMenu, preset teamruntime.Preset, marker string) error {
	if !validSnajpagentDirectMenu(menu) {
		return errManagedNewDirectPair
	}
	// The separate gateway profile supplies the same literal pair for the
	// isolated private IRC reply path.
	if !snajpagentDirectAllowsRole(menu, preset.LeadModel, preset.LeadEffort, true, marker) {
		return fmt.Errorf("%w for lead (%s/%s)", errManagedNewDirectPair, preset.LeadModel, preset.LeadEffort)
	}
	for _, member := range preset.Members {
		if !snajpagentDirectAllowsRole(menu, member.Model, member.Effort, true, marker) {
			return fmt.Errorf("%w for %s (%s/%s)", errManagedNewDirectPair, member.Address, member.Model, member.Effort)
		}
	}
	return nil
}

func (s *Server) managedNewProviderSelection(ctx context.Context, input preparationInput) (providerconfig.Config, error) {
	installed := s.config.SnajpagentNew
	identity := s.freshSnajpagentProviderIdentity(input)
	if input.DaybreakPreset != "" {
		if err := s.requireDaybreakStartingPreset(input); err != nil {
			return providerconfig.Config{}, err
		}
		if !identity.PrimaryDaybreak || !teamruntime.ValidDirectPreset(identity.DaybreakPreset) {
			return providerconfig.Config{}, errPreparationDaybreakPreset
		}
	}
	profile := providerconfig.Gateway
	if input.Provider == "openai" {
		if !s.snajpagentTeamPackageAvailable() || installed.CheckTeam(ctx) != nil {
			return providerconfig.Config{}, sessionlaunch.ErrHeld
		}
		if err := installed.checkSelectionMenu(ctx, identity); err != nil {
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
		menu := installed.providerMenu(identity)
		_, err := providerconfig.PrepareDirect(config, *menu, input.Daybreak)
		if err != nil || identity.DaybreakPreset != "" && !snajpagentDirectAllowsRole(menu, input.Model.Value, input.Effort.Value, input.Team.Present, identity.DaybreakPreset) {
			return providerconfig.Config{}, fmt.Errorf("%w for lead (%s/%s)", errManagedNewDirectPair, input.Model.Value, input.Effort.Value)
		}
	}
	return config, nil
}

func (s *Server) managedNewPreset(ctx context.Context, input preparationInput) (teamruntime.Preset, error) {
	installed := s.config.SnajpagentNew
	identity := s.freshSnajpagentProviderIdentity(input)
	if !s.snajpagentNewTeamRouteAvailable(ctx, identity) || s.installedTeams == nil || s.installedTeams.Catalog == nil {
		return teamruntime.Preset{}, sessionlaunch.ErrHeld
	}
	preset, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, input.Team.Value)
	if err != nil || !s.validSnajpagentNewPreset(preset) || preset.CatalogDigest != input.Catalog.Value {
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	leadChanged := preset.LeadModel != input.Model.Value || preset.LeadEffort != input.Effort.Value
	if leadChanged && (!identity.allowsStartingLeadOverride() ||
		identity.standardDirect() && !installed.standardDirectLeadOverrideAvailable(ctx)) {
		if identity.NativeDirect {
			return teamruntime.Preset{}, fmt.Errorf("%w for lead. This team uses %s/%s", errManagedNewDirectPair, preset.LeadModel, preset.LeadEffort)
		}
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	preset, err = snajpagentResolveStartingRoles(preset, identity, input.Model.Value, input.Effort.Value)
	if err != nil {
		return teamruntime.Preset{}, err
	}
	menu := installed.providerMenu(identity)
	if identity.NativeDirect {
		if err := snajpagentDirectPresetSelection(menu, preset, identity.DaybreakPreset); err != nil {
			return teamruntime.Preset{}, err
		}
	} else if !snajpagentFullMenuAllowsPreset(menu, installed.GatewayProvider, preset) {
		return teamruntime.Preset{}, sessionlaunch.ErrConflict
	}
	return preset, nil
}

func (identity snajpagentCreationIdentity) standardDirect() bool {
	return identity.NativeDirect && !identity.PrimaryDaybreak
}

func (identity snajpagentCreationIdentity) allowsStartingLeadOverride() bool {
	return identity.DaybreakPreset != "" || identity.OriginalEffortFallback || identity.standardDirect()
}

func (installed *SnajpagentNewServices) standardDirectLeadOverrideAvailable(ctx context.Context) bool {
	// The new companion carries both menus. Recheck the new gateway stanza
	// even when qualification of the direct menu itself is unchanged.
	return installed.checkSelectionMenu(ctx, snajpagentCreationIdentity{OriginalEffortFallback: true}) == nil
}

// Accepted cohorts keep their own model choices. This projection validates a
// fresh choice or compares it against its original source preset on Revive.
func snajpagentResolveStartingRoles(preset teamruntime.Preset, identity snajpagentCreationIdentity, model, effort string) (teamruntime.Preset, error) {
	var err error
	if identity.DaybreakPreset != "" {
		preset, err = teamruntime.ProjectDaybreakPreset(preset, identity.DaybreakPreset)
		if err != nil {
			return teamruntime.Preset{}, err
		}
	}
	if identity.allowsStartingLeadOverride() {
		preset.LeadModel, preset.LeadEffort = model, effort
	}
	return preset, nil
}

type snajpagentNewProviderOption struct {
	ID                     string          `json:"id"`
	Label                  string          `json:"label"`
	Daybreak               bool            `json:"daybreak"`
	Models                 []backend.Model `json:"models,omitempty"`
	DaybreakModels         []backend.Model `json:"daybreakModels,omitempty"`
	FullTeamModels         []backend.Model `json:"fullTeamModels,omitempty"`
	StandardFullTeamModels []backend.Model `json:"standardFullTeamModels,omitempty"`
	StandardLeadOverride   bool            `json:"standardLeadOverride,omitempty"`
	DefaultModel           string          `json:"defaultModel,omitempty"`
	DefaultEffort          string          `json:"defaultEffort,omitempty"`
}

func (s *Server) snajpagentNewProviderOptions(ctx context.Context, gateway string) string {
	installed := s.config.SnajpagentNew
	if gateway == "" || !s.snajpagentTeamPackageAvailable() || installed.CheckTeam(ctx) != nil || installed.checkDirectProvider(ctx) != nil {
		return ""
	}
	directID := snajpagentCreationIdentity{NativeDirect: true}
	menu := installed.providerMenu(directID)
	if menu == nil || installed.checkSelectionMenu(ctx, directID) != nil {
		return ""
	}
	gatewayProfile, direct := menu.Profiles[0], menu.Profiles[1]
	if gatewayProfile.HostProvider != gateway {
		return ""
	}
	gatewayOption := snajpagentNewProviderOption{ID: gateway, Label: gatewayProfile.Label}
	if fallback := installed.providerMenu(snajpagentCreationIdentity{OriginalEffortFallback: true}); fallback != nil &&
		s.snajpagentNewTeamRouteAvailable(ctx, snajpagentCreationIdentity{OriginalEffortFallback: true, NativeTeamFallback: true}) {
		gatewayOption.StandardLeadOverride = true
		gatewayOption.Models = snajpagentNewModels(fallback.Profiles[0].Models, fallback.Initial.Model, func(_, effort string) bool {
			return !fallback.FallbackOriginalEffort || snajpagentProfileAllowsModel(fallback.Profiles[1], fallback.Fallback.Model.ID, effort)
		})
	}
	directOption := snajpagentNewProviderOption{
		ID: direct.HostProvider, Label: direct.Label, Daybreak: true,
		DefaultModel: menu.Initial.Model.ID, DefaultEffort: menu.Initial.Model.Effort,
		Models: snajpagentNewModels(direct.Models, menu.Initial.Model, nil),
	}
	if gatewayOption.StandardLeadOverride || installed.standardDirectLeadOverrideAvailable(ctx) {
		directOption.StandardFullTeamModels = snajpagentNewModels(direct.Models, menu.Initial.Model, func(model, effort string) bool {
			return snajpagentDirectAllowsRole(menu, model, effort, true, "")
		})
		directOption.StandardLeadOverride = len(directOption.StandardFullTeamModels) > 0
	}
	if policy, err := s.directDaybreakStartingPolicy(); err == nil && teamruntime.ValidDirectPreset(policy.DirectPreset()) {
		marker := policy.DirectPreset()
		identity := snajpagentCreationIdentity{NativeDirect: true, PrimaryDaybreak: true, DaybreakPreset: marker}
		if installed.checkSelectionMenu(ctx, identity) == nil {
			menu := installed.providerMenu(identity)
			direct := menu.Profiles[1]
			directOption.DaybreakModels = snajpagentNewModels(direct.Models, menu.Initial.Model, func(model, effort string) bool {
				return snajpagentDirectAllowsRole(menu, model, effort, false, marker)
			})
			directOption.FullTeamModels = snajpagentNewModels(direct.Models, menu.Initial.Model, func(model, effort string) bool {
				return snajpagentDirectAllowsRole(menu, model, effort, true, marker)
			})
		}
	}
	options := struct {
		DefaultProvider string                        `json:"defaultProvider"`
		Providers       []snajpagentNewProviderOption `json:"providers"`
	}{
		DefaultProvider: gateway,
		Providers:       []snajpagentNewProviderOption{gatewayOption, directOption},
	}
	data, _ := json.Marshal(options)
	return string(data)
}

func snajpagentNewModels(rows []providerconfig.LaunchModel, initial providerconfig.Model, allows func(string, string) bool) []backend.Model {
	var models []backend.Model
	for _, row := range rows {
		model := backend.Model{ID: row.ID, Model: row.ID, DisplayName: row.ID}
		for _, effort := range row.Efforts {
			if allows == nil || allows(row.ID, effort) {
				model.SupportedReasoningEfforts = append(model.SupportedReasoningEfforts, backend.ReasoningEffortOption{ReasoningEffort: effort})
			}
		}
		if len(model.SupportedReasoningEfforts) == 0 {
			continue
		}
		model.DefaultReasoningEffort = model.SupportedReasoningEfforts[0].ReasoningEffort
		if row.ID == initial.ID && (allows == nil || allows(row.ID, initial.Effort)) {
			model.DefaultReasoningEffort, model.IsDefault = initial.Effort, true
		}
		models = append(models, model)
	}
	return models
}

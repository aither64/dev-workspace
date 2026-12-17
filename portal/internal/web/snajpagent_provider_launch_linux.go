//go:build linux

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func selectableProviderConfig(menu providerconfig.LaunchMenu) providerconfig.Config {
	gateway := menu.Profiles[0]
	return providerconfig.Config{
		GatewayBaseURL:            gateway.BaseURL,
		GatewayKeyFile:            gateway.KeyFile,
		GatewayExactTokenCountOff: true,
		Primary:                   menu.Initial,
	}
}

func selectionCatalog(menu providerconfig.LaunchMenu, owner ownerlaunch.Owner, config []byte) primaryselection.Catalog {
	digest := sha256.Sum256(config)
	catalog := primaryselection.Catalog{
		AuthorityRevision: menu.AuthorityRevision,
		Revision:          hex.EncodeToString(digest[:]),
		Owner:             owner,
	}
	for _, configured := range menu.Profiles {
		source := primaryselection.Source{
			Provider:       string(configured.Native),
			EndpointSHA256: configured.EndpointSHA256,
			Protocol:       configured.Protocol,
		}
		profile := primaryselection.Profile{
			Choice: backend.ProviderChoice{ID: configured.HostProvider, Label: configured.Label},
			Source: source,
		}
		for _, configuredModel := range configured.Models {
			model := backend.Model{
				ID: configuredModel.ID, Model: configuredModel.ID, DisplayName: configuredModel.ID,
				DefaultReasoningEffort: configuredModel.Efforts[0],
			}
			for _, effort := range configuredModel.Efforts {
				model.SupportedReasoningEfforts = append(model.SupportedReasoningEfforts,
					backend.ReasoningEffortOption{ReasoningEffort: effort})
			}
			profile.Models = append(profile.Models, model)
			catalog.Loaded = append(catalog.Loaded, primaryselection.LoadedModel{
				Source: source, Model: configuredModel.ID, Efforts: append([]string(nil), configuredModel.Efforts...),
			})
		}
		catalog.Profiles = append(catalog.Profiles, profile)
	}
	return catalog
}

func snajpagentSelectableOrigin(selected *providerconfig.LaunchMenu, receipt snajpagentCreationReceipt) (providerconfig.LaunchMenu, error) {
	if selected == nil {
		return providerconfig.LaunchMenu{}, sessionlaunch.ErrHeld
	}
	menu := selected.Clone()
	if receipt.Snajpagent.OriginalEffortFallback {
		menu.Initial.Model = providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort}
	}
	return menu, menu.Validate()
}

func (s *Server) snajpagentSelectionLaunch(ctx context.Context, lead sessionlaunch.LeadCustody, receipt snajpagentCreationReceipt) (
	*primaryselection.SelectionLaunch, error,
) {
	services := s.snajpagentHistory.services.protected
	if services == nil || services.host == nil || !lead.Spec.Worker.AllowPrimarySelection {
		return nil, sessionlaunch.ErrHeld
	}
	selected := services.selectionMenu
	if receipt.Snajpagent.OriginalEffortFallback {
		installed := s.config.SnajpagentNew
		if installed == nil {
			return nil, sessionlaunch.ErrHeld
		}
		selected = installed.providerMenu(receipt.Snajpagent)
	}
	menu, err := snajpagentSelectableOrigin(selected, receipt)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	host, observed, worker, err := observeSnajpagentHistoryOwner(ctx, services.host, lead)
	if err != nil {
		return nil, err
	}
	projection, err := supervisor.ReadWorkerLaunch(
		lead.Spec.InstanceDirectory, observed, lead.Worker, lead.Owner,
		filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), services.authDirectory,
	)
	if err != nil || projection.Request != lead.Spec.Worker || projection.Native.Cgroup != host.ControlGroup ||
		projection.Native.AuthDirectory != services.authDirectory || worker.Receipt == nil || worker.Receipt.Owner != lead.Owner {
		return nil, sessionlaunch.ErrHeld
	}
	config, err := snajpagentAcceptedProvider(selectableProviderConfig(menu), receipt, &menu)
	if err != nil || !bytes.Equal(projection.Config, config) || projection.Native.ConfigDigest != lead.Spec.Worker.ConfigDigest ||
		receipt.Snajpagent.ConfigDigest != lead.Spec.Worker.ConfigDigest {
		return nil, sessionlaunch.ErrHeld
	}
	catalog := selectionCatalog(menu, lead.Owner, projection.Config)
	return &primaryselection.SelectionLaunch{
		Request: projection.Native,
		Catalog: catalog,
		Initial: sessionview.PrimarySettings{
			Provider: string(menu.Initial.Profile), Model: menu.Initial.Model.ID, Effort: menu.Initial.Model.Effort,
		},
	}, nil
}

func sameSnajpagentSelectionLaunch(left, right *primaryselection.SelectionLaunch) bool {
	return left != nil && right != nil && reflect.DeepEqual(left, right)
}

func (s *Server) bindSnajpagentSelectionLaunch(ctx context.Context, lead *snajpagentHistoryLead) error {
	if lead == nil {
		return sessionlaunch.ErrHeld
	}
	launch, err := s.snajpagentSelectionLaunch(ctx, lead.custody, lead.receipt)
	if err != nil {
		return err
	}
	selection := lead.selection
	if launch.Initial != (sessionview.PrimarySettings{
		Provider: selection.Provider, Model: selection.Model, Effort: selection.Effort,
	}) || launch.Request.ConfigDigest != selection.ConfigDigest {
		return sessionlaunch.ErrHeld
	}
	matched := false
	for _, profile := range launch.Catalog.Profiles {
		if profile.Choice.ID == selection.HostProvider && profile.Source.Provider == selection.Provider {
			matched = true
			break
		}
	}
	if !matched {
		return sessionlaunch.ErrHeld
	}
	lead.selectionLaunch = launch
	lead.selection.Selectable = true
	lead.selection.AuthorityRevision = launch.Catalog.AuthorityRevision
	lead.selection.CatalogRevision = launch.Catalog.Revision
	return nil
}

func currentSnajpagentSelection(lead *snajpagentHistoryLead, state sessionview.State) (snajpagentFrontierSelection, error) {
	if state.ProtectedDirectRevision == "" {
		return snajpagentFrontierSelection{}, sessionlaunch.ErrHeld
	}
	return observedSnajpagentSelection(lead, state)
}

func observedSnajpagentSelection(lead *snajpagentHistoryLead, state sessionview.State) (snajpagentFrontierSelection, error) {
	if lead == nil || lead.selectionLaunch == nil ||
		!snajpagentGoalMarkerMatches(state, lead.custody.Spec.Worker.GoalPolicyV1, true) ||
		state.SettingsRevision == "" ||
		state.ProtectedDirectRevision != "" && (state.Active || state.ProtectedDirectRevision != state.SettingsRevision) {
		return snajpagentFrontierSelection{}, sessionlaunch.ErrHeld
	}
	selection := lead.selection
	for _, profile := range lead.selectionLaunch.Catalog.Profiles {
		if profile.Source.Provider != state.Provider {
			continue
		}
		for _, model := range profile.Models {
			if model.Model == state.Model && slices.ContainsFunc(model.SupportedReasoningEfforts,
				func(option backend.ReasoningEffortOption) bool { return option.ReasoningEffort == state.Effort }) {
				selection.HostProvider, selection.Provider = profile.Choice.ID, state.Provider
				selection.Model, selection.Effort = state.Model, state.Effort
				return selection, nil
			}
		}
	}
	return snajpagentFrontierSelection{}, sessionlaunch.ErrHeld
}

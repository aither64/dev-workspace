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
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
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

func snajpagentCanSelectPrimary(worker supervisor.WorkerRequest) bool {
	return worker.AllowPrimarySelection || worker.FixedPrimarySelection
}

func snajpagentFixedProfileMenu(menu providerconfig.LaunchMenu) providerconfig.LaunchMenu {
	menu = menu.Clone()
	if menu.Initial.Profile == providerconfig.Gateway {
		menu.Profiles = menu.Profiles[:1]
		return menu
	}
	gateway, primary := menu.Profiles[0], menu.Profiles[1]
	for i := range primary.Models {
		model := &primary.Models[i]
		model.Efforts = slices.DeleteFunc(model.Efforts, func(effort string) bool {
			return !snajpagentProfileAllowsModel(gateway, model.ID, effort)
		})
	}
	primary.Models = slices.DeleteFunc(primary.Models, func(model providerconfig.LaunchModel) bool {
		return len(model.Efforts) == 0
	})
	menu.Profiles = []providerconfig.LaunchProfile{primary}
	return menu
}

// The accepted digest binds the complete native profile, including the fallback
// settings. The projected menu is only for the lead's current primary pair.
func (s *Server) snajpagentFixedPrimaryMenu(ctx context.Context, lead sessionlaunch.LeadCustody,
	receipt snajpagentCreationReceipt,
) (providerconfig.LaunchMenu, []byte, error) {
	var zero providerconfig.LaunchMenu
	worker, installed := lead.Spec.Worker, s.config.SnajpagentNew
	if installed == nil || installed.CheckFixedPrimarySelection == nil ||
		!worker.FixedPrimarySelection || !receipt.Snajpagent.FixedPrimarySelection ||
		receipt.Request.Team == nil || !matchesSnajpagentLeadCommitment(lead, receipt) ||
		installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	qualified, err := installed.CheckFixedPrimarySelection(ctx, lead.Spec.Descriptor.AppStorePath)
	if err != nil || !qualified {
		return zero, nil, sessionlaunch.ErrHeld
	}
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		return zero, nil, err
	}
	menu := *installed.providerMenu(receipt.Snajpagent)
	ini, err := snajpagentAcceptedProvider(config, receipt, &menu)
	if err != nil {
		return zero, nil, err
	}
	menu.Initial = config.Primary
	return snajpagentFixedProfileMenu(menu), ini, nil
}

func (s *Server) snajpagentSelectionLaunch(ctx context.Context, lead sessionlaunch.LeadCustody, receipt snajpagentCreationReceipt,
	fresh *hostcontroller.HostObservation,
) (
	*primaryselection.SelectionLaunch, error,
) {
	services := s.snajpagentHistory.services.protected
	worker := lead.Spec.Worker
	if services == nil || services.host == nil || !snajpagentCanSelectPrimary(worker) {
		return nil, sessionlaunch.ErrHeld
	}
	var menu providerconfig.LaunchMenu
	var config []byte
	var err error
	if worker.FixedPrimarySelection {
		menu, config, err = s.snajpagentFixedPrimaryMenu(ctx, lead, receipt)
	} else {
		selected := services.selectionMenu
		if receipt.Snajpagent.OriginalEffortFallback {
			installed := s.config.SnajpagentNew
			if installed == nil {
				return nil, sessionlaunch.ErrHeld
			}
			selected = installed.providerMenu(receipt.Snajpagent)
		}
		menu, err = snajpagentSelectableOrigin(selected, receipt)
		if err == nil {
			config, err = snajpagentAcceptedProvider(selectableProviderConfig(menu), receipt, &menu)
		}
	}
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	host, observed, observedWorker, err := observeSnajpagentSelectionOwner(ctx, services.host, lead, fresh)
	if err != nil {
		return nil, err
	}
	projection, err := supervisor.ReadWorkerLaunch(
		lead.Spec.InstanceDirectory, observed, lead.Worker, lead.Owner,
		filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), services.authDirectory,
	)
	if err != nil || projection.Request != lead.Spec.Worker || projection.Native.Cgroup != host.ControlGroup ||
		projection.Native.AuthDirectory != services.authDirectory || observedWorker.Receipt == nil || observedWorker.Receipt.Owner != lead.Owner {
		return nil, sessionlaunch.ErrHeld
	}
	if !bytes.Equal(projection.Config, config) || projection.Native.ConfigDigest != lead.Spec.Worker.ConfigDigest ||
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

// A supplied sample belongs to one continuously locked provider admission.
// Keep reauthenticating the supervisor and worker at each use.
func observeSnajpagentSelectionOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody,
	fresh *hostcontroller.HostObservation,
) (hostcontroller.HostObservation, supervisor.Observation, supervisor.WorkerWireReply, error) {
	if fresh != nil && fresh.Outcome == hostcontroller.Running {
		ready, worker, err := observeSnajpagentRunningOwner(ctx, host, lead, *fresh)
		return *fresh, ready, worker, err
	}
	observed, ready, worker, err := observeSnajpagentHistoryOwner(ctx, host, lead)
	if err == nil && fresh != nil {
		*fresh = observed
	}
	return observed, ready, worker, err
}

func sameSnajpagentSelectionLaunch(left, right *primaryselection.SelectionLaunch) bool {
	return left != nil && right != nil && reflect.DeepEqual(left, right)
}

func (s *Server) bindSnajpagentSelectionLaunch(ctx context.Context, lead *snajpagentHistoryLead, fresh *hostcontroller.HostObservation) error {
	if lead == nil {
		return sessionlaunch.ErrHeld
	}
	launch, err := s.snajpagentSelectionLaunch(ctx, lead.custody, lead.receipt, fresh)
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
	if lead.custody.Spec.Worker.AllowPrimarySelection {
		lead.selection.Selectable = true
		lead.selection.AuthorityRevision = launch.Catalog.AuthorityRevision
		lead.selection.CatalogRevision = launch.Catalog.Revision
	}
	return nil
}

// Delivery already proves the current native owner and reads its scoped state.
// A fixed profile adds no native round trip to newest or queue observations.
func (s *Server) bindSnajpagentDeliverySelection(ctx context.Context, lead *snajpagentHistoryLead) error {
	if !lead.custody.Spec.Worker.FixedPrimarySelection {
		return s.bindSnajpagentSelectionLaunch(ctx, lead, nil)
	}
	menu, config, err := s.snajpagentFixedPrimaryMenu(ctx, lead.custody, lead.receipt)
	if err != nil {
		return err
	}
	lead.selectionLaunch = &primaryselection.SelectionLaunch{Catalog: selectionCatalog(menu, lead.custody.Owner, config)}
	return nil
}

func currentSnajpagentSelection(lead *snajpagentHistoryLead, state sessionview.State) (snajpagentFrontierSelection, error) {
	if lead == nil || state.ProtectedDirectRevision == "" && !lead.custody.Spec.Worker.FixedPrimarySelection {
		return snajpagentFrontierSelection{}, sessionlaunch.ErrHeld
	}
	return observedSnajpagentSelection(lead, state)
}

func observedSnajpagentSelection(lead *snajpagentHistoryLead, state sessionview.State) (snajpagentFrontierSelection, error) {
	if lead == nil || lead.selectionLaunch == nil ||
		!snajpagentGoalMarkerMatches(state, lead.custody.Spec.Worker.GoalPolicyV1, !lead.custody.Spec.Worker.FixedPrimarySelection) ||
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

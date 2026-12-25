package web

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/google/uuid"
)

// Only the first admission attempt generates selectors. The second pass
// under the same request reuses the candidate that model discovery checked.
func freezeSnajpagentNewTeam(preset teamruntime.Preset, candidate *snajpagentNewTeam) (*snajpagentNewTeam, error) {
	if candidate != nil {
		if !reflect.DeepEqual(candidate.Preset, preset) {
			return nil, sessionlaunch.ErrConflict
		}
		return candidate, nil
	}
	team := &snajpagentNewTeam{Preset: preset, AddIDs: make([]string, len(preset.Members))}
	for i := range team.AddIDs {
		id, err := uuid.NewRandom()
		if err != nil {
			return nil, err
		}
		team.AddIDs[i] = id.String()
	}
	_, digest, err := team.renderLeadContext(true)
	if err != nil {
		return nil, err
	}
	for _, member := range preset.Members {
		if _, _, err := team.renderContext(member.Instructions, true); err != nil {
			return nil, err
		}
	}
	team.LeadContextSHA256 = digest
	return team, nil
}

func prepareSnajpagentFullIRCConfig(config providerconfig.Config, address string) ([]byte, error) {
	ini, err := providerconfig.PrepareFixedGateway(config)
	if err != nil {
		return nil, err
	}
	return appendSnajpagentFullIRCConfig(ini, address)
}

func prepareSnajpagentFullFallbackConfig(config providerconfig.Config, address string, menu *providerconfig.LaunchMenu) ([]byte, error) {
	if !validSnajpagentFullFallbackMenu(menu) || config.Primary.Profile != providerconfig.Gateway {
		return nil, sessionlaunch.ErrConflict
	}
	worker := menu.Clone()
	worker.Initial = config.Primary
	prepared, err := providerconfig.PrepareSelectable(config, worker)
	if err != nil {
		return nil, err
	}
	return appendSnajpagentFullIRCConfig(prepared.INI, address)
}

func prepareSnajpagentFullRoleConfig(config providerconfig.Config, address string, identity snajpagentCreationIdentity, menu *providerconfig.LaunchMenu) ([]byte, error) {
	if identity.NativeDirect {
		if menu == nil {
			return nil, sessionlaunch.ErrHeld
		}
		prepared, err := providerconfig.PrepareDirect(config, *menu, identity.PrimaryDaybreak)
		if err != nil {
			return nil, err
		}
		return appendSnajpagentFullIRCConfig(prepared.INI, address)
	}
	if identity.NativeTeamFallback {
		if menu == nil || menu.FallbackOriginalEffort != identity.OriginalEffortFallback {
			return nil, sessionlaunch.ErrHeld
		}
		return prepareSnajpagentFullFallbackConfig(config, address, menu)
	}
	return prepareSnajpagentFullIRCConfig(config, address)
}

// The default room and both identities are immutable for this receipt kind.
func appendSnajpagentFullIRCConfig(ini []byte, address string) ([]byte, error) {
	if !snajpagentFullIRCAddress.MatchString(address) {
		return nil, sessionlaunch.ErrConflict
	}
	return fmt.Appendf(ini, "\n[irc]\nroom_name = #team\nmodel_nick = %s\noperator_nick = operator_%s\n", address, address), nil
}

func validSnajpagentFullFallbackMenu(menu *providerconfig.LaunchMenu) bool {
	return menu != nil && menu.Fallback != nil && menu.Fallback.Daybreak &&
		menu.Initial.Profile == providerconfig.Gateway && menu.Validate() == nil
}

func snajpagentFullMenuAllowsPreset(menu *providerconfig.LaunchMenu, gateway string, preset teamruntime.Preset) bool {
	if menu == nil {
		return true
	}
	if !validSnajpagentFullFallbackMenu(menu) || menu.Profiles[0].HostProvider != gateway {
		return false
	}
	allows := func(model, effort string) bool {
		return slices.ContainsFunc(menu.Profiles[0].Models, func(row providerconfig.LaunchModel) bool {
			return row.ID == model && slices.Contains(row.Efforts, effort)
		})
	}
	if !allows(preset.LeadModel, preset.LeadEffort) {
		return false
	}
	for _, member := range preset.Members {
		if !allows(member.Model, member.Effort) {
			return false
		}
	}
	return true
}

func (s *Server) snajpagentNewTeamAvailable(ctx context.Context) bool {
	installed := s.config.SnajpagentNew
	return installed != nil && s.snajpagentNewTeamAvailableFor(ctx, snajpagentCreationIdentity{NativeTeamFallback: installed.SelectionMenu != nil})
}

func (s *Server) snajpagentNewTeamAvailableFor(ctx context.Context, identity snajpagentCreationIdentity) bool {
	installed := s.config.SnajpagentNew
	return installed != nil && installed.CheckOperator != nil && installed.CheckOperator(ctx) == nil &&
		s.snajpagentNewTeamRouteAvailable(ctx, identity)
}

func (s *Server) snajpagentNewPairedPackage() string {
	if installed := s.config.SnajpagentNew; installed != nil && installed.PairedWriter != nil {
		return installed.PairedWriter.PackageRoot
	}
	return ""
}

func (s *Server) snajpagentFreshNewTeamAvailable(ctx context.Context, identity snajpagentCreationIdentity, app string) bool {
	if peer, cli := managedNewCLI(ctx); cli {
		return peer.check(ctx, app) == nil && s.snajpagentNewTeamRouteAvailable(ctx, identity)
	}
	return s.snajpagentNewTeamAvailableFor(ctx, identity)
}

// The accepted asynchronous worker has its original receipt and current
// package authority. Operator transport provenance belongs to the Web action.
func (s *Server) snajpagentNewTeamActionAvailable(ctx context.Context, identity snajpagentCreationIdentity) bool {
	installed := s.config.SnajpagentNew
	capability := s.snajpagentWebCapability()
	if !s.snajpagentTeamPackageAvailable() || capability == nil || !capability.runtime.nativeTeamNew ||
		installed.GatewayTurns != GatewayTurnsWrite || installed.GatewayTextV1 ||
		installed.CheckNativeTeam == nil {
		return false
	}
	if !identity.NativeTeamFallback {
		return installed.CheckNativeTeam(ctx) == nil
	}
	return validSnajpagentFullFallbackMenu(installed.providerMenu(identity)) &&
		installed.CheckNativeTeamFallback != nil && installed.CheckNativeTeamFallback(ctx) == nil &&
		installed.checkSelectionMenu(ctx, identity) == nil
}

func (s *Server) snajpagentNewTeamRouteAvailable(ctx context.Context, identity snajpagentCreationIdentity) bool {
	return s.snajpagentNewTeamActionAvailable(ctx, identity) &&
		(!identity.NativeDirect || s.config.SnajpagentNew.checkSelectionMenu(ctx, identity) == nil)
}

// Full keeps its original fixed gateway selection. A mixed worker may use
// fallback only under the exact menu that produced its launch digest.
func (s *Server) checkSnajpagentFixedProvider(ctx context.Context, lead *snajpagentHistoryLead) error {
	if lead.custody.Spec.Worker.NativeDirect {
		installed := s.config.SnajpagentNew
		if err := installed.checkRunningProvider(ctx, lead.receipt.Snajpagent); err != nil {
			return err
		}
		_, _, err := s.runningDirectLaunch(lead.custody, lead.receipt)
		return err
	}
	if !lead.custody.Spec.Worker.NativeTeamFallback {
		return ctx.Err()
	}
	return s.config.SnajpagentNew.checkFixedFallbackProvider(ctx, lead.custody.Spec.Worker, lead.receipt)
}

func (installed *SnajpagentNewServices) checkFixedFallbackProvider(ctx context.Context, worker supervisor.WorkerRequest, receipt snajpagentCreationReceipt) error {
	if installed == nil || !receipt.Snajpagent.NativeTeamFallback || receipt.Snajpagent.ConfigDigest != worker.ConfigDigest ||
		installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil ||
		installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := proveSnajpagentFixedFallbackProvider(worker, receipt, installed.receiptMenu(receipt)); err != nil {
		return err
	}
	return ctx.Err()
}

// The caller separately admits the installed Team and menu for this decision.
func proveSnajpagentFixedFallbackProvider(worker supervisor.WorkerRequest, receipt snajpagentCreationReceipt, menu *providerconfig.LaunchMenu) error {
	if !receipt.Snajpagent.NativeTeamFallback || receipt.Snajpagent.ConfigDigest != worker.ConfigDigest ||
		!validSnajpagentFullFallbackMenu(menu) || menu.Profiles[0].HostProvider != receipt.Request.HostProvider {
		return sessionlaunch.ErrHeld
	}
	config := selectableProviderConfig(*menu)
	config.Primary.Model = providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort}
	if _, err := snajpagentAcceptedProvider(config, receipt, menu); err != nil {
		return err
	}
	if snajpagentFixedGatewayFallback(worker, receipt) && !snajpagentGatewayKeyReadable(config.GatewayKeyFile) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (s *Server) eligibleSnajpagentNewPreset(preset teamruntime.Preset) bool {
	return s.eligibleSnajpagentPresetFor(preset, false)
}

func (s *Server) eligibleSnajpagentPresetFor(preset teamruntime.Preset, direct bool) bool {
	if !s.validSnajpagentNewPreset(preset) {
		return false
	}
	installed := s.config.SnajpagentNew
	if direct {
		return installed != nil && snajpagentDirectMenuAllowsPreset(installed.providerMenu(snajpagentCreationIdentity{NativeDirect: true}), preset)
	}
	if installed == nil {
		return true
	}
	menu := installed.providerMenu(snajpagentCreationIdentity{OriginalEffortFallback: installed.OriginalEffortFallbackMenu != nil})
	return snajpagentFullMenuAllowsPreset(menu, installed.GatewayProvider, preset)
}

func (s *Server) validSnajpagentNewPreset(preset teamruntime.Preset) bool {
	if s.installedTeams == nil {
		return false
	}
	catalog := s.installedTeams.Catalog
	if catalog == nil {
		return false
	}
	team, found := catalog.Team(preset.ID)
	for _, member := range preset.Members {
		if !snajpagentFullIRCAddress.MatchString(member.Address) {
			return false
		}
	}
	return found &&
		managedFullTeamID.MatchString(preset.ID) && team.Mode == "development" &&
		team.Lifecycle.Startup == "on_demand" && team.Lifecycle.Communication == "lead_mediated" &&
		len(preset.Members) > 0 && len(preset.Members) <= team.MaxOpenAgents &&
		preset.CatalogDigest == catalog.CatalogDigest && preset.TeamDigest == team.TeamDigest &&
		validDirectTeamPreset(preset) == nil && preset.ValidateCreationSize() == nil
}

func snajpagentNewTeamLeadTracked(receipt snajpagentCreationReceipt) bool {
	summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	return err == nil && matchesSnajpagentTracking(summary, receipt, "ready")
}

func (s *Server) continueSnajpagentNewTeam(ctx context.Context, receipt snajpagentCreationReceipt) error {
	team := receipt.Request.Team
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckNativeTeam == nil || installed.CheckNativeTeam(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	config := s.snajpagentTeamConfig(receipt.Request.Slug)
	// A repeated New checks the exact released room instead of scheduling
	// more work. Other states re-enter only through the startup prefix.
	if s.inspectSnajpagentIRCRoom(ctx, config, team) == nil {
		return nil
	}
	if !s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) {
		return sessionlaunch.ErrHeld
	}
	if receipt.Snajpagent.GoalPolicyV1 && (installed.checkNativeTeamGoals(ctx) != nil ||
		receipt.Request.AutomaticGoal && (installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil)) {
		return sessionlaunch.ErrHeld
	}
	next, err := s.snajpagentIRCStartupFrontier(ctx, config)
	if err != nil {
		return err
	}
	if next < 0 || next > len(team.Preset.Members) {
		return sessionlaunch.ErrConflict
	}
	for i := next; i < len(team.Preset.Members); i++ {
		if err := s.startSnajpagentIRCMember(ctx, config, team.Preset.Members[i], team.AddIDs[i]); err != nil {
			return err
		}
	}
	return s.finalizeSnajpagentIRCRoom(ctx, config, team)
}

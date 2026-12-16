package web

import (
	"context"
	"fmt"
	"reflect"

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
	digest, err := snajpagentNewTeamContextDigest(preset)
	if err != nil {
		return nil, err
	}
	team.LeadContextSHA256 = digest
	return team, nil
}

func snajpagentNewTeamContextDigest(preset teamruntime.Preset) (string, error) {
	team := snajpagentNewTeam{Preset: preset}
	addresses := team.addresses()
	_, digest, err := supervisor.TeamHostContext(preset.LeadInstructions, addresses)
	if err != nil {
		return "", err
	}
	for _, member := range preset.Members {
		if _, _, err := supervisor.TeamHostContext(member.Instructions, addresses); err != nil {
			return "", err
		}
	}
	return digest, nil
}

// The default room and both identities are immutable for this receipt kind.
func prepareSnajpagentFullIRCConfig(config providerconfig.Config, address string) ([]byte, error) {
	if !snajpagentFullIRCAddress.MatchString(address) {
		return nil, sessionlaunch.ErrConflict
	}
	ini, err := providerconfig.PrepareFixedGateway(config)
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(ini, "\n[irc]\nroom_name = #team\nmodel_nick = %s\noperator_nick = operator_%s\n", address, address), nil
}

func (s *Server) snajpagentNewTeamAvailable(ctx context.Context) bool {
	installed := s.config.SnajpagentNew
	capability := s.snajpagentWebCapability()
	return s.snajpagentTeamPackageAvailable() && capability != nil && capability.runtime.nativeTeamNew &&
		installed.GatewayTurns == GatewayTurnsWrite && !installed.GatewayTextV1 && installed.SelectionMenu == nil &&
		installed.CheckOperator != nil && installed.CheckOperator(ctx) == nil &&
		installed.CheckNativeTeam != nil && installed.CheckNativeTeam(ctx) == nil
}

func (s *Server) eligibleSnajpagentNewPreset(preset teamruntime.Preset) bool {
	catalog := s.installedTeams.Catalog
	team, found := catalog.Team(preset.ID)
	for _, member := range preset.Members {
		if !snajpagentFullIRCAddress.MatchString(member.Address) {
			return false
		}
	}
	return found && managedFullTeamID.MatchString(preset.ID) && team.Mode == "development" &&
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

package web

import (
	"regexp"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

var managedFullTeamID = regexp.MustCompile(`^delegated(?:_[0-9]+)?$`)

// Native nicknames fit in 30 bytes, including the operator_ prefix.
var snajpagentFullIRCAddress = regexp.MustCompile(`^[a-z][a-z0-9]{0,20}$`)

// New retains the exact ordered preset used to establish the room and roster.
type snajpagentNewTeam struct {
	Preset            teamruntime.Preset `json:"preset"`
	AddIDs            []string           `json:"addIds"`
	LeadContextSHA256 string             `json:"leadContextSha256"`
}

func validManagedNewTeamInput(input preparationInput) bool {
	if input.Team == (preparationValue{}) && input.Catalog == (preparationValue{}) {
		return true
	}
	return input.Team.Present && managedFullTeamID.MatchString(input.Team.Value) &&
		input.Catalog.Present && messageDigestPattern.MatchString(input.Catalog.Value) &&
		input.Plan == nil
}

func (team *snajpagentNewTeam) addresses() []string {
	addresses := make([]string, 1, len(team.Preset.Members)+1)
	addresses[0] = "lead"
	for _, member := range team.Preset.Members {
		addresses = append(addresses, member.Address)
	}
	return addresses
}

const snajpagentContactLeadInstructions = "Send to an approved cross-session contact only when irc_state lists one current peer_session that exactly matches the requested session, using that route's explicit native irc_send target and peer nickname."

func (team *snajpagentNewTeam) leadContext() (string, string, error) {
	instructions := team.Preset.LeadInstructions + "\n\n" + snajpagentContactLeadInstructions
	return supervisor.TeamHostContext(instructions, team.addresses())
}

func matchesSnajpagentNewTeamWorker(worker supervisor.WorkerRequest, team *snajpagentNewTeam) bool {
	if team == nil {
		return worker.HostContext == "" && worker.HostContextSHA256 == "" && !worker.IRCStartupPeer
	}
	packet, digest, err := team.leadContext()
	return err == nil && worker.IRCControl && !worker.IRCStartupPeer && !worker.AllowPrimarySelection && worker.HostToolSHA256 == "" &&
		digest == team.LeadContextSHA256 && worker.HostContextSHA256 == digest && worker.HostContext == packet
}

func (team *snajpagentNewTeam) member(address string) (teamruntime.MemberSpec, string, bool) {
	if team != nil {
		index := slices.IndexFunc(team.Preset.Members, func(member teamruntime.MemberSpec) bool {
			return member.Address == address
		})
		if index >= 0 {
			return team.Preset.Members[index], team.AddIDs[index], true
		}
	}
	return teamruntime.MemberSpec{}, "", false
}

func (team *snajpagentNewTeam) valid(request snajpagentNewRequest) bool {
	preset := team.Preset
	if request.Kind != "new" || request.HostProvider == "" ||
		(request.Profile != providerconfig.Gateway || request.HostProvider == "openai") &&
			(request.Profile != providerconfig.Subscription || request.HostProvider != "openai") || request.Fork != nil || request.Plan != nil ||
		!managedFullTeamID.MatchString(preset.ID) || validDirectTeamPreset(preset) != nil ||
		preset.ValidateCreationSize() != nil || preset.LeadInstructions == "" ||
		request.Model != preset.LeadModel || request.Effort != preset.LeadEffort ||
		len(preset.Members) == 0 || len(preset.Members) != len(team.AddIDs) {
		return false
	}
	seen := make(map[string]bool, len(team.AddIDs))
	for i, member := range preset.Members {
		id := team.AddIDs[i]
		if !validPreparationID(id) || seen[id] || !snajpagentFullIRCAddress.MatchString(member.Address) ||
			!validSnajpagentCreationSetting(member.Model, 255) ||
			member.Model == "none" || strings.HasPrefix(member.Model, "gpt-daybreak-") ||
			!validSnajpagentCreationSetting(member.Effort, 63) || member.Instructions == "" {
			return false
		}
		seen[id] = true
	}
	_, digest, err := team.leadContext()
	return err == nil && digest == team.LeadContextSHA256
}

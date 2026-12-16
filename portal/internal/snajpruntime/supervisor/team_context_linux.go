//go:build linux

package supervisor

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

type teamHostContext struct {
	Version      int    `json:"v"`
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

// TeamHostContext freezes the saved role and ordered room roster without
// exposing a host function to the model.
func TeamHostContext(instructions string, addresses []string) (string, string, error) {
	if strings.TrimSpace(instructions) == "" || len(addresses) < 2 || addresses[0] != "lead" {
		return "", "", ErrIdentity
	}
	seen := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		if !memberName.MatchString(address) || len("operator_"+address) > 30 || seen[address] {
			return "", "", ErrIdentity
		}
		seen[address] = true
	}
	instructions += "\n\nUse irc_state to inspect the Team room and irc_send for Team communication. " +
		"Address assignments, follow-ups, questions and reports with the recipient's exact @nick. " +
		"Room participants: " + strings.Join(addresses, ", ") + "."
	if !validTeamInstructions(instructions) {
		return "", "", ErrIdentity
	}
	packet, err := json.Marshal(teamHostContext{1, "host_context", instructions})
	if err != nil || len(packet) > 32*1024 {
		return "", "", ErrIdentity
	}
	return string(packet), sumHex(packet), nil
}

func validTeamInstructions(text string) bool {
	return utf8.ValidString(text) && strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0) && len(text) <= 16*1024
}

func validTeamHostContext(packet, digest string) bool {
	var definition teamHostContext
	data := []byte(packet)
	if err := monitoroperation.DecodePiRecord(data, &definition, 32*1024); err != nil ||
		definition.Version != 1 || definition.Type != "host_context" || !validTeamInstructions(definition.Instructions) {
		return false
	}
	canonical, err := json.Marshal(definition)
	return err == nil && string(canonical) == packet && sumHex(data) == digest
}

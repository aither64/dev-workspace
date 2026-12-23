package teamruntime

import (
	"strings"
	"testing"
)

func TestSnajpagentIRCGrantRetainsOriginalRosterWithStructuralSuccessor(t *testing.T) {
	m := SnajpagentRosterMember{Selection: MemberSpec{Address: "implementer0"}, AddID: "12345678-1234-4234-8234-123456789012",
		Incarnation: strings.Repeat("a", 64), Ready: &SnajpagentRosterReady{RosterRevision: 2,
			SessionID: strings.Repeat("2", 32), InstanceID: strings.Repeat("3", 32)}}
	roster := SnajpagentRoster{Revision: 2, Members: []SnajpagentRosterMember{m}}
	grant := SnajpagentIRCGrant{Generation: "22345678-1234-4234-8234-123456789012", State: "enabled", RosterRevision: 2,
		Endpoint: "team/" + strings.Repeat("b", 32), Member: m.Selection.Address,
		AddID: m.AddID, MemberIncarnation: m.Incarnation, LeadSession: strings.Repeat("1", 32), LeadInstance: strings.Repeat("4", 32),
		MemberSession: m.Ready.SessionID, MemberInstance: strings.Repeat("5", 32)}
	if !grant.valid(roster) || roster.Members[0].Ready.InstanceID != strings.Repeat("3", 32) {
		t.Fatal("the successor instance changed or lost the original Ready")
	}
	grant.State = "revoked"
	if !grant.valid(roster) {
		t.Fatal("revoked successor consent lost its retained proof")
	}
	grant.MemberInstance = strings.Repeat("A", 32)
	if grant.valid(roster) {
		t.Fatal("a malformed instance was accepted")
	}
	grant.MemberInstance = grant.LeadInstance
	if grant.valid(roster) {
		t.Fatal("the two roles shared an instance")
	}
}

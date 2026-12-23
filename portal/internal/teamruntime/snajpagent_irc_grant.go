package teamruntime

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"golang.org/x/sys/unix"
)

// SnajpagentIRCGrant records explicit operator consent for one original ready
// lead and one ready member. A closing grant fences traffic before release.
// No native connection or descriptor appears in this record.
type SnajpagentIRCGrant struct {
	Generation        string `json:"generation"`
	State             string `json:"state"`
	RosterRevision    uint64 `json:"rosterRevision"`
	Endpoint          string `json:"endpoint"`
	Member            string `json:"member"`
	MemberIncarnation string `json:"memberIncarnation"`
	AddID             string `json:"addId"`
	LeadSession       string `json:"leadSession"`
	LeadInstance      string `json:"leadInstance"`
	MemberSession     string `json:"memberSession"`
	MemberInstance    string `json:"memberInstance"`
}

func (g SnajpagentIRCGrant) valid(r SnajpagentRoster) bool {
	if !messageIDPattern.MatchString(g.Generation) || !strings.HasPrefix(g.Endpoint, "team/") ||
		!snajpagentNativeID.MatchString(strings.TrimPrefix(g.Endpoint, "team/")) ||
		(g.State != "enabled" && g.State != "closing" && g.State != "revoked") ||
		(g.State != "revoked" && g.RosterRevision != r.Revision) || g.RosterRevision == 0 || g.RosterRevision > r.Revision ||
		!snajpagentNativeID.MatchString(g.LeadSession) || !snajpagentNativeID.MatchString(g.LeadInstance) ||
		!snajpagentNativeID.MatchString(g.MemberInstance) ||
		g.LeadSession == g.MemberSession || g.LeadInstance == g.MemberInstance {
		return false
	}
	for _, m := range r.Members {
		if m.Selection.Address == g.Member {
			return m.Ready != nil && m.AddID == g.AddID && m.Incarnation == g.MemberIncarnation &&
				m.Ready.RosterRevision <= g.RosterRevision && m.Ready.SessionID == g.MemberSession
		}
	}
	return false
}

// WriteSnajpagentIRCGrant uses the existing roster lock and exact CAS. Its
// caller keeps transition, runtime and Team exclusion through the write.
func (s *Store) WriteSnajpagentIRCGrant(ctx context.Context, roster SnajpagentRoster, next SnajpagentIRCGrant, check func(context.Context) error) (SnajpagentRoster, error) {
	var zero SnajpagentRoster
	if check == nil || roster.Workspace != s.workspace || roster.Validate() != nil || roster.RoomIRC != nil || !next.valid(roster) {
		return zero, errSnajpagentRosterConflict
	}
	previous := roster.IRC
	if previous == nil || previous.State == "revoked" {
		if next.State != "enabled" || previous != nil && previous.Generation == next.Generation {
			return zero, errSnajpagentRosterConflict
		}
	} else {
		prior := *previous
		if !(prior.State == "enabled" && next.State == "closing" || prior.State == "closing" && next.State == "revoked") {
			return zero, errSnajpagentRosterConflict
		}
		prior.State = next.State
		if prior != next {
			return zero, errSnajpagentRosterConflict
		}
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	release, err := lockTeamFile(ctx, s.lockPath(roster.Slug), unix.LOCK_EX)
	if err != nil {
		return zero, err
	}
	defer release()
	current, err := s.LoadSnajpagent(roster.Slug)
	if err != nil || !reflect.DeepEqual(roster, current) {
		return zero, errors.Join(err, errSnajpagentRosterConflict)
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	roster.IRC = &next
	if err := monitoroperation.WritePiRecord(s.path(roster.Slug), roster, maxRosterBytes); err != nil {
		return zero, err
	}
	return roster, nil
}

package communication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

type SnajpagentEndpoint struct {
	Backend         string                           `json:"backend"`
	Session         monitoroperation.PiSessionRecord `json:"session"`
	LeadIncarnation string                           `json:"leadIncarnation"`
	NativeID        string                           `json:"nativeId"`
}

var snajpagentID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var snajpagentDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (e SnajpagentEndpoint) Validate() error {
	if e.Backend != "snajpagent" || e.Session.Validate() != nil ||
		!snajpagentDigest.MatchString(e.LeadIncarnation) || !snajpagentID.MatchString(e.NativeID) {
		return piruntime.ErrScope
	}
	return nil
}

func (e SnajpagentEndpoint) conversation() agentbackend.ConversationRef {
	return agentbackend.ConversationRef{Session: e.Session.Ref(), Backend: agentbackend.Kind(e.Backend),
		Member: "lead", Incarnation: e.LeadIncarnation, NativeID: e.NativeID}
}

// SnajpagentDelivery is the private reference to the original destination
// attempt. A separate exact claim owns native issuance and receipt lookup.
type SnajpagentDelivery struct {
	Instance   string `json:"instance"`
	RequestID  string `json:"requestId"`
	Mode       string `json:"mode"`
	WireSHA256 string `json:"wireSha256"`
	Outcome    string `json:"outcome"`
}

func (d SnajpagentDelivery) valid(wire string) bool {
	sum := sha256.Sum256([]byte(wire))
	return wire != "" && d.WireSHA256 == hex.EncodeToString(sum[:]) &&
		snajpagentID.MatchString(d.Instance) && snajpagentID.MatchString(d.RequestID) &&
		(d.Mode == "direct" || d.Mode == "steer") &&
		(d.Outcome == "unknown" || d.Outcome == "pending" || d.Outcome == "accepted" || d.Outcome == "refused")
}

func sameSnajpagentDelivery(prior, next *SnajpagentDelivery) bool {
	if prior == nil {
		return true
	}
	if next == nil {
		return false
	}
	first, second := *prior, *next
	rank := map[string]int{"unknown": 1, "pending": 2, "accepted": 3, "refused": 3}
	progressed := first.Outcome == second.Outcome || rank[first.Outcome] < rank[second.Outcome]
	first.Outcome, second.Outcome = "", ""
	return progressed && first == second
}

// HasSnajpagentExposure is a passive exact-incarnation hold for an original
// ready lead. The lifecycle caller retains exclusive runtime ownership.
func (s *Store) HasSnajpagentExposure(ctx context.Context, lead agentbackend.ConversationRef) (bool, error) {
	if lead.Backend != "snajpagent" || lead.Member != "lead" || lead.Session.Workspace != s.workspace {
		return false, piruntime.ErrScope
	}
	matches := func(endpoint EndpointRecord) bool {
		return endpoint.Snajpagent != nil && endpoint.Conversation() == lead
	}
	var held bool
	err := s.locked(ctx, false, func(st *state) error {
		state := st.aggregate()
		for _, grant := range state.Grants {
			if grant.RevokedAt == nil && (matches(grant.A) || matches(grant.B)) {
				held = true
				return nil
			}
		}
		for _, message := range state.Messages {
			if message.Status == "submitting" && (matches(message.From) || matches(message.To)) &&
				(message.SnajpagentDelivery == nil || message.SnajpagentDelivery.Outcome != "refused") {
				held = true
				break
			}
		}
		return nil
	})
	return held, err
}

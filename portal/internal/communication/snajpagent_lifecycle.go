package communication

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

// SnajpagentLifecycle records only the retiring lead's exact pair membership.
// Local incoming proof is joined to its native claims by the lifecycle owner.
// Outbound native proof belongs to its destination and is preserved here.
type SnajpagentLifecycle struct {
	Digest            string
	Active            bool
	DisconnectPending bool
	Incoming          map[string]SnajpagentLifecycleInput
}

type SnajpagentLifecycleInput struct {
	Record    PiMessageRecord
	Envelope  string
	Selection string
}

func SnajpagentDeliverySelection(grant PiGrantRecord, message PiMessageRecord) string {
	grant.RevokedAt, grant.Reason = nil, ""
	return inputdelivery.Digest([]any{grant, message.From, message.To, message.ID, message.ReplyTo})
}

func snajpagentLifecycleMember(lead agentbackend.ConversationRef, endpoint EndpointRecord) bool {
	return endpoint.Snajpagent != nil && endpoint.Conversation() == lead
}

func snajpagentLifecycleCut(lead agentbackend.ConversationRef, state PiCommunicationState) (SnajpagentLifecycle, error) {
	cut := SnajpagentLifecycle{Incoming: make(map[string]SnajpagentLifecycleInput)}
	if lead.Backend != "snajpagent" || lead.Member != "lead" || lead.Session.Workspace != state.Workspace ||
		!snajpagentID.MatchString(lead.NativeID) || !snajpagentDigest.MatchString(lead.Incarnation) {
		return SnajpagentLifecycle{}, piruntime.ErrScope
	}
	grants := make(map[string]PiGrantRecord)
	for _, grant := range state.Grants {
		if snajpagentLifecycleMember(lead, grant.A) || snajpagentLifecycleMember(lead, grant.B) {
			cut.Active = cut.Active || grant.RevokedAt == nil
			cut.DisconnectPending = cut.DisconnectPending || grant.DisconnectPending()
			grant.RevokedAt, grant.Reason = nil, ""
			grants[grant.ID] = grant
		}
	}
	if len(grants) == 0 {
		return cut, nil
	}
	messages := make(map[string]PiMessageRecord)
	for _, message := range state.Messages {
		grant, belongs := grants[message.GrantID]
		if !belongs {
			continue
		}
		if snajpagentLifecycleMember(lead, message.To) {
			envelope, err := endpointEnvelope(grant, message)
			if err != nil || message.SnajpagentDelivery != nil && message.Envelope != envelope {
				return SnajpagentLifecycle{}, piruntime.ErrConflict
			}
			cut.Incoming[message.ID] = SnajpagentLifecycleInput{Record: message, Envelope: envelope,
				Selection: SnajpagentDeliverySelection(grant, message)}
		} else {
			// The peer destination may later strengthen its own receipt.
			message.Envelope, message.Options, message.Receipt = "", nil, nil
			message.PiDelivery, message.SnajpagentDelivery = nil, nil
		}
		message.Status, message.Detail = "", ""
		if capture := message.SnajpagentDelivery; capture != nil {
			copy := *capture
			copy.Outcome = ""
			message.SnajpagentDelivery = &copy
		}
		messages[message.ID] = message
	}
	cut.Digest = inputdelivery.Digest([]any{lead, grants, messages})
	return cut, nil
}

// InspectSnajpagentLifecycleCuts projects both endpoints from one already
// validated, frozen aggregate for the host's retained inventory.
func InspectSnajpagentLifecycleCuts(state PiCommunicationState) (map[agentbackend.ConversationRef]SnajpagentLifecycle, error) {
	grants := make(map[string][]agentbackend.ConversationRef)
	endpoints := make(map[agentbackend.ConversationRef]*PiCommunicationState)
	for _, grant := range state.Grants {
		for _, endpoint := range []EndpointRecord{grant.A, grant.B} {
			if endpoint.Snajpagent == nil {
				continue
			}
			lead := endpoint.Conversation()
			group := endpoints[lead]
			if group == nil {
				group = &PiCommunicationState{Workspace: state.Workspace}
				endpoints[lead] = group
			}
			group.Grants = append(group.Grants, grant)
			grants[grant.ID] = append(grants[grant.ID], lead)
		}
	}
	for _, message := range state.Messages {
		for _, lead := range grants[message.GrantID] {
			endpoints[lead].Messages = append(endpoints[lead].Messages, message)
		}
	}
	cuts := make(map[agentbackend.ConversationRef]SnajpagentLifecycle, len(endpoints))
	for endpoint, group := range endpoints {
		cut, err := snajpagentLifecycleCut(endpoint, *group)
		if err != nil {
			return nil, err
		}
		cuts[endpoint] = cut
	}
	return cuts, nil
}

func (s *Store) ReadSnajpagentLifecycle(ctx context.Context, lead agentbackend.ConversationRef) (SnajpagentLifecycle, error) {
	var cut SnajpagentLifecycle
	if _, err := os.Lstat(filepath.Join(s.directory, "state.lock")); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(filepath.Join(s.directory, "state.json")); !errors.Is(err, os.ErrNotExist) {
			return cut, piruntime.ErrHeld
		}
	}
	err := s.locked(ctx, false, func(st *state) (err error) {
		cut, err = snajpagentLifecycleCut(lead, st.aggregate())
		return err
	})
	return cut, err
}

// ExpireSnajpagentLifecycle runs only under the caller's durable lifecycle
// fence and matching runtime exclusion. contactsClosed requires the exact
// cohort quiescing proof that native acknowledged shutdown of the local end.
// It never acquires a peer session lock.
func (s Service) ExpireSnajpagentLifecycle(ctx context.Context, lead agentbackend.ConversationRef, expected string, outcomes map[string]string, contactsClosed bool) error {
	return s.Store.locked(ctx, true, func(st *state) error {
		aggregate := st.aggregate()
		cut, err := snajpagentLifecycleCut(lead, aggregate)
		if err != nil || cut.Digest != expected || expected == "" {
			return piruntime.ErrHeld
		}
		changed := cut.Active
		for i := range aggregate.Grants {
			grant := &aggregate.Grants[i]
			if !snajpagentLifecycleMember(lead, grant.A) && !snajpagentLifecycleMember(lead, grant.B) {
				continue
			}
			if grant.RevokedAt == nil {
				revokeEndpoint(&aggregate, grant, "Session archived or deleted", time.Now().UTC())
			} else if contactsClosed && grant.DisconnectPending() {
				grant.Reason = grantRevokedByUser
				changed = true
			}
		}
		for i, message := range aggregate.Messages {
			outcome, included := outcomes[message.ID]
			if !included {
				continue
			}
			if !snajpagentLifecycleMember(lead, message.To) || message.SnajpagentDelivery == nil ||
				(outcome != "accepted" && outcome != "refused") {
				return piruntime.ErrHeld
			}
			if message.SnajpagentDelivery.Outcome == outcome {
				continue
			}
			if err := retainSnajpagentCommunication(message, outcome, func(next PiMessageRecord, _ bool) error {
				if !sameSnajpagentDelivery(message.SnajpagentDelivery, next.SnajpagentDelivery) {
					return piruntime.ErrHeld
				}
				aggregate.Messages[i] = next
				changed = true
				return nil
			}); err != nil {
				return err
			}
		}
		if !changed {
			return nil
		}
		if err := st.replaceAggregate(aggregate); err != nil {
			return err
		}
		return s.Store.save(st)
	})
}

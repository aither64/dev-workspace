package communication

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

var ErrSnajpagentNativeContact = errors.New("Snajpagent communication requires an approved native IRC contact")

const (
	grantRevokedByUser       = "Revoked by user"
	contactDisconnectPending = "Revoked by user. IRC disconnect pending."
)

// Bind the approval to both current lead identities. Existing IRC and
// report approvals and their pending records must never acquire a new route.
func LeadPairScope(a, b EndpointRecord) string {
	if !FullCodexReportPair(a, b) && !(a.Snajpagent != nil && b.Snajpagent != nil) {
		return ""
	}
	return inputdelivery.Digest([]any{"lead-exchange-v1", a, b})
}

func (g PiGrantRecord) exchangeID() string {
	return inputdelivery.Digest([]any{LeadPairScope(g.A, g.B), g.ApprovedBy, g.Approval, g.CreatedAt})[:32]
}

func (g PiGrantRecord) LeadExchange() bool {
	return LeadPairScope(g.A, g.B) != "" && g.ID == g.exchangeID()
}

func (g PiGrantRecord) nativeContact() bool {
	return g.A.Snajpagent != nil && g.B.Snajpagent != nil && !g.LeadExchange()
}

// DisconnectPending uses the existing reason field so older readers retain
// the durable revocation and can still read the entire Communication store.
func (g PiGrantRecord) DisconnectPending() bool {
	return g.RevokedAt != nil && g.nativeContact() && g.Reason == contactDisconnectPending
}

func (s Service) settleContactDisconnect(ctx context.Context, pending PiGrantRecord) error {
	settled := pending
	settled.Reason = grantRevokedByUser
	return s.writeEndpoints(ctx, true, func(st *state) error {
		p := st.aggregate()
		for i, grant := range p.Grants {
			if grant.ID != pending.ID {
				continue
			}
			if reflect.DeepEqual(grant, settled) {
				return nil
			}
			if !pending.DisconnectPending() || !reflect.DeepEqual(grant, pending) {
				return piruntime.ErrConflict
			}
			old, err := json.Marshal(p)
			if err != nil {
				return err
			}
			p.Grants[i] = settled
			if err := validatePiCommunicationTransition(old, p); err != nil {
				return err
			}
			if err := st.replaceAggregate(p); err != nil {
				return err
			}
			return s.Store.save(st)
		}
		return piruntime.ErrConflict
	})
}

func IsSnajpagentLegacySend(caller, peer EndpointRecord, req Request) bool {
	return !IsFullCodexReportSend(caller, peer, req) && (req.Action == "send" || req.Action == "reply") && (caller.Snajpagent != nil || peer.Snajpagent != nil)
}

// ReadSnajpagentLegacySend serves only the exact old outcome. It takes no
// delivery or writer lock and creates no fresh request.
func (s Service) ReadSnajpagentLegacySend(ctx context.Context, caller, peer EndpointRecord, req Request) (EndpointView, error) {
	if err := validateRequest(caller, req); err != nil {
		return EndpointView{}, err
	}
	if req.GrantID != "" {
		return EndpointView{}, piruntime.ErrScope
	}
	view, err := s.ReadEndpoint(ctx, caller)
	if err != nil {
		return EndpointView{}, err
	}
	for _, m := range view.Messages {
		if m.ID != req.MessageID {
			continue
		}
		if !m.From.equal(caller) || !m.To.equal(peer) || m.Text != req.Message || m.ReplyTo != req.ReplyTo {
			return EndpointView{}, errors.New("message ID was already used with different content")
		}
		for _, g := range view.Grants {
			if g.ID == m.GrantID && g.FullCodexReport(s.Store.workspace) {
				return EndpointView{}, piruntime.ErrScope
			}
		}
		view.Messages = []PiMessageRecord{m}
		return view, nil
	}
	return EndpointView{}, ErrSnajpagentNativeContact
}

// WithSnajpagentContact checks the saved grant for the exact two lead
// lineages and holds it through one bounded descriptor write.
func (s *Store) WithSnajpagentContact(ctx context.Context, grant string, leads [2]agentbackend.ConversationRef, run func() error) error {
	return s.locked(ctx, false, func(st *state) error {
		for _, g := range st.aggregate().Grants {
			if g.ID != grant || g.RevokedAt != nil || !g.nativeContact() {
				continue
			}
			a, b := g.A.Conversation(), g.B.Conversation()
			if a == leads[0] && b == leads[1] || a == leads[1] && b == leads[0] {
				return run()
			}
		}
		return ErrSnajpagentNativeContact
	})
}

// WatchSnajpagentContact caches only the last successful file identity. Any
// change requires reading the exact grant again. A watch never renews a link.
func (s *Store) WatchSnajpagentContact(grant string, leads [2]agentbackend.ConversationRef) func(context.Context) error {
	var checked communicationStamp
	var valid bool
	return func(ctx context.Context) error {
		before, err := s.communicationStamp()
		if err != nil {
			return err
		}
		if valid && before == checked {
			return ctx.Err()
		}
		return s.WithSnajpagentContact(ctx, grant, leads, func() error {
			after, err := s.communicationStamp()
			if err != nil || before != after {
				return errors.Join(err, ErrSnajpagentNativeContact)
			}
			checked, valid = after, true
			return ctx.Err()
		})
	}
}

package communication

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

var errSnajpagentCommunicationDispatch = errors.New("original snajpagent delivery requires exact admission")

type SnajpagentTransport interface {
	Lookup(context.Context, PiGrantRecord, PiMessageRecord) (string, error)
}

// SnajpagentSender binds the native claim within the existing managed
// delivery store. persist must finish before the adapter claims issuance.
// recoverOnly permits exact passive lookup and no new native request.
type SnajpagentSender interface {
	Deliver(context.Context, PiGrantRecord, PiMessageRecord, bool, func(SnajpagentDelivery) error, func(func() error) error) (string, error)
}

func (s Service) dispatchSnajpagentCommunication(ctx context.Context, id string) error {
	if s.Snajpagent == nil {
		return piruntime.ErrUnavailable
	}
	var original PiMessageRecord
	var grant PiGrantRecord
	read := func(st *state) error {
		p := st.aggregate()
		for _, m := range p.Messages {
			if m.ID == id {
				original = m
				break
			}
		}
		for _, g := range p.Grants {
			if g.ID == original.GrantID {
				grant = g
				return nil
			}
		}
		return piruntime.ErrScope
	}
	if err := s.Store.locked(ctx, false, read); err != nil {
		return err
	}
	if original.To.Snajpagent == nil || original.Status == "canceled" || original.Status == "delivered" ||
		original.SnajpagentDelivery != nil && original.SnajpagentDelivery.Outcome == "refused" {
		return nil
	}
	replace := func(next PiMessageRecord, requireGrant bool) error {
		err := s.writeEndpoints(ctx, true, func(st *state) error {
			p := st.aggregate()
			old, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if requireGrant {
				live := false
				for _, g := range p.Grants {
					if reflect.DeepEqual(g, grant) && g.RevokedAt == nil {
						live = true
						break
					}
				}
				if !live {
					return piruntime.ErrHeld
				}
			}
			for i, m := range p.Messages {
				if m.ID != id {
					continue
				}
				if !reflect.DeepEqual(m, original) {
					return piruntime.ErrConflict
				}
				p.Messages[i] = next
				if err := validatePiCommunicationTransition(old, p); err != nil {
					return err
				}
				if err := st.replaceAggregate(p); err != nil {
					return err
				}
				return s.Store.save(st)
			}
			return piruntime.ErrScope
		})
		if err == nil {
			original = next
		}
		return err
	}
	if original.SnajpagentDelivery == nil {
		sender, ok := s.Snajpagent.(SnajpagentSender)
		if !ok || !grant.LeadExchange() {
			return piruntime.ErrUnavailable
		}
		from, fromErr := s.resolveEndpoint(original.From.slug())
		to, toErr := s.resolveEndpoint(original.To.slug())
		if fromErr != nil || toErr != nil {
			return piruntime.ErrHeld
		}
		if grant.RevokedAt != nil || !from.equal(original.From) || !to.equal(original.To) {
			next := original
			next.Status, next.Detail = "canceled", "Approval or session identity is no longer valid"
			return replace(next, false)
		}
		if err := s.authorizeEndpoint(ctx, from, true); err != nil {
			return err
		}
		if err := s.authorizeEndpoint(ctx, to, true); err != nil {
			return err
		}
		envelope, err := endpointEnvelope(grant, original)
		if err != nil {
			return err
		}
		prepared := original
		prepared.Envelope = envelope
		persist := func(proof SnajpagentDelivery) error {
			if !proof.valid(envelope) || proof.Outcome != "unknown" {
				return piruntime.ErrScope
			}
			prepared.SnajpagentDelivery, prepared.Status, prepared.Detail = &proof, "submitting", ""
			return replace(prepared, true)
		}
		issue := func(run func() error) error {
			return s.Store.locked(ctx, false, func(st *state) error {
				p := st.aggregate()
				for _, g := range p.Grants {
					if reflect.DeepEqual(g, grant) && g.RevokedAt == nil {
						for _, m := range p.Messages {
							if reflect.DeepEqual(m, original) && m.SnajpagentDelivery != nil {
								return run()
							}
						}
					}
				}
				return piruntime.ErrHeld
			})
		}
		outcome, err := sender.Deliver(ctx, grant, prepared, false, persist, issue)
		return errors.Join(err, retainSnajpagentCommunication(original, outcome, replace))
	}
	outcome, err := s.Snajpagent.Lookup(ctx, grant, original)
	return errors.Join(err, retainSnajpagentCommunication(original, outcome, replace))
}

func retainSnajpagentCommunication(original PiMessageRecord, outcome string, replace func(PiMessageRecord, bool) error) error {
	if original.SnajpagentDelivery == nil || outcome == "" || outcome == "unknown" {
		return nil
	}
	if outcome != "pending" && outcome != "accepted" && outcome != "refused" {
		return piruntime.ErrScope
	}
	next := original
	captured := *original.SnajpagentDelivery
	captured.Outcome = outcome
	next.Status, next.Detail, next.SnajpagentDelivery = "held", "Delivery is unconfirmed", &captured
	if outcome == "refused" {
		next.Detail = "Recipient rejected the message"
	}
	if outcome == "accepted" {
		next.Status, next.Detail = "delivered", ""
	}
	return replace(next, false)
}

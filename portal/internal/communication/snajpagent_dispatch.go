package communication

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

var errSnajpagentCommunicationDispatch = errors.New("original snajpagent delivery requires exact admission")

// SnajpagentTransport looks up an exact retained managed delivery.
type SnajpagentTransport interface {
	Lookup(context.Context, PiGrantRecord, PiMessageRecord) (string, error)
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
	replace := func(next PiMessageRecord, _ bool) error {
		err := s.writeEndpoints(ctx, true, func(st *state) error {
			p := st.aggregate()
			old, err := json.Marshal(p)
			if err != nil {
				return err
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
		return nil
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
	if outcome == "accepted" {
		next.Status, next.Detail = "delivered", ""
	}
	return replace(next, false)
}

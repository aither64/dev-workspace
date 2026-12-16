package communication

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

type retainedSnajpagentLookup struct{ calls int }

func (l *retainedSnajpagentLookup) Lookup(context.Context, PiGrantRecord, PiMessageRecord) (string, error) {
	l.calls++
	return "accepted", nil
}

func TestSnajpagentLegacyPolicyOnlyLooksUpCapturedDelivery(t *testing.T) {
	s, endpoints, _, pi := endpointServiceFixture(t)
	ctx := t.Context()
	source := EndpointRecord{Snajpagent: &SnajpagentEndpoint{
		Backend: "snajpagent", LeadIncarnation: strings.Repeat("1", 64), NativeID: strings.Repeat("2", 32),
		Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: "native", Incarnation: strings.Repeat("3", 64)},
	}}
	endpoints["native"] = source
	peer := endpoints["p"]
	lookup := &retainedSnajpagentLookup{}
	s.Snajpagent = lookup
	grant := PiGrantRecord{ID: newID(), A: peer, B: source, ApprovedBy: peer.Slug(), Approval: "original user message", CreatedAt: time.Now().UTC()}
	retained := PiMessageRecord{ID: newID(), GrantID: grant.ID, From: peer, To: source, Status: "submitting", Text: "old captured input", CreatedAt: grant.CreatedAt}
	var err error
	retained.Envelope, err = endpointEnvelope(grant, retained)
	if err != nil {
		t.Fatal(err)
	}
	retained.SnajpagentDelivery = &SnajpagentDelivery{Instance: newID(), RequestID: newID(), Mode: "direct",
		WireSHA256: inputdelivery.ManagedTextSHA256(retained.Envelope), Outcome: "unknown"}
	pending := PiMessageRecord{ID: newID(), GrantID: grant.ID, From: source, To: peer, Status: "pending", Text: "old unsent input", CreatedAt: grant.CreatedAt}
	if err := s.Store.locked(ctx, true, func(st *state) error {
		if err := st.replaceAggregate(PiCommunicationState{Schema: 2, Workspace: s.Store.workspace,
			Grants: []PiGrantRecord{grant}, Messages: []PiMessageRecord{retained, pending}}); err != nil {
			return err
		}
		return s.Store.save(st)
	}); err != nil {
		t.Fatal(err)
	}
	for _, from := range []EndpointRecord{source, peer} {
		to := peer
		if from.equal(peer) {
			to = source
		}
		for _, action := range []string{"send", "reply"} {
			_, err := s.RunEndpoint(ctx, from, Request{Action: action, Peer: to.Slug(), MessageID: newID(), Message: "fresh", ReplyTo: retained.ID})
			if !errors.Is(err, ErrSnajpagentNativeContact) {
				t.Fatalf("fresh %s from %s: %v", action, from.Slug(), err)
			}
		}
	}
	ids, err := s.PendingEndpointIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != retained.ID {
		t.Fatalf("pending lookup selection: %v, %v", ids, err)
	}
	if err := s.Dispatch(ctx, pending.ID); err != nil || pi.sends != 0 || lookup.calls != 0 {
		t.Fatalf("unsent item was routed: %v", err)
	}
	if err := s.Dispatch(ctx, retained.ID); err != nil || lookup.calls != 1 {
		t.Fatalf("original receipt unavailable: %v", err)
	}
	view, err := s.RunEndpoint(ctx, peer, Request{Action: "send", Peer: source.Slug(), MessageID: retained.ID, Message: retained.Text})
	if err != nil || len(view.Messages) != 1 || view.Messages[0].Status != "delivered" || view.Messages[0].SnajpagentDelivery != nil {
		t.Fatalf("exact historical response: %#v, %v", view, err)
	}
	view, err = s.ReadEndpoint(ctx, source)
	if err != nil || len(view.Messages) != 2 || len(view.Grants) != 1 || view.Grants[0].Approval != grant.Approval {
		t.Fatalf("historical readback changed: %#v, %v", view, err)
	}
}

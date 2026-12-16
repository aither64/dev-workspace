package communication

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

func TestSnajpagentLifecycleExpiresExactLeadAndRetainsCapturedReceipts(t *testing.T) {
	ctx := t.Context()
	workspace := t.TempDir()
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	admissions := 0
	store.Schema2Write = func(_ context.Context, write func() error) error {
		admissions++
		return write()
	}
	managed := func(session, lead, native string) EndpointRecord {
		return EndpointRecord{Snajpagent: &SnajpagentEndpoint{Backend: "snajpagent", LeadIncarnation: strings.Repeat(lead, 64), NativeID: strings.Repeat(native, 32),
			Session: monitoroperation.PiSessionRecord{Workspace: workspace, Slug: "2026-12-13-test", Incarnation: strings.Repeat(session, 64)}}}
	}
	original, successor := managed("a", "b", "c"), managed("d", "e", "f")
	peer := EndpointRecord{Codex: &Identity{Slug: "2026-12-13-peer", Thread: "thread", Incarnation: "incarnation"}}
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	active := PiGrantRecord{ID: strings.Repeat("a", 32), A: original, B: peer, ApprovedBy: original.Slug(), Approval: "fixture consent", CreatedAt: now}
	foreign := active
	foreign.ID, foreign.A = strings.Repeat("b", 32), successor
	makeMessage := func(grant PiGrantRecord, from, to EndpointRecord, id, status string) PiMessageRecord {
		return PiMessageRecord{ID: strings.Repeat(id, 32), GrantID: grant.ID, From: from, To: to, Text: "fixture", CreatedAt: now, Status: status}
	}
	inbound := makeMessage(active, peer, original, "1", "submitting")
	inbound.Envelope, err = endpointEnvelope(active, inbound)
	if err != nil {
		t.Fatal(err)
	}
	inbound.SnajpagentDelivery = &SnajpagentDelivery{Instance: strings.Repeat("1", 32), RequestID: strings.Repeat("2", 32),
		Mode: "direct", WireSHA256: inputdelivery.ManagedTextSHA256(inbound.Envelope), Outcome: "unknown"}
	outbound := makeMessage(active, original, peer, "3", "pending")
	cross := makeMessage(foreign, peer, successor, "4", "pending")
	if err := store.locked(ctx, true, func(st *state) error {
		if err := st.replaceAggregate(PiCommunicationState{Schema: 2, Workspace: workspace,
			Grants: []PiGrantRecord{active, foreign}, Messages: []PiMessageRecord{inbound, outbound, cross}}); err != nil {
			return err
		}
		return store.save(st)
	}); err != nil {
		t.Fatal(err)
	}
	cut, err := store.ReadSnajpagentLifecycle(ctx, original.Conversation())
	if err != nil || !cut.Active || cut.Digest == "" || len(cut.Incoming) != 1 || admissions != 0 {
		t.Fatalf("read-only exact cut unavailable: %v", err)
	}
	service := Service{Store: store}
	if err := service.ExpireSnajpagentLifecycle(ctx, original.Conversation(), strings.Repeat("x", 64), nil, false); err == nil {
		t.Fatal("a crossed cut expired Communication")
	}
	for range 2 {
		if err := service.ExpireSnajpagentLifecycle(ctx, original.Conversation(), cut.Digest, map[string]string{inbound.ID: "accepted"}, false); err != nil {
			t.Fatal(err)
		}
	}
	settled, err := store.ReadSnajpagentLifecycle(ctx, original.Conversation())
	if err != nil || settled.Active || settled.Digest != cut.Digest || settled.Incoming[inbound.ID].Record.Status != "delivered" {
		t.Fatalf("matching cut was lost after expiry: %v", err)
	}
	value, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	state := value.aggregate()
	cuts, err := InspectSnajpagentLifecycleCuts(state)
	if err != nil || len(cuts) != 2 || !reflect.DeepEqual(cuts[original.Conversation()], settled) || !cuts[successor.Conversation()].Active {
		t.Fatal("inventory did not separate the expired original from the active replacement", err)
	}
	if state.Grants[0].RevokedAt == nil || !reflect.DeepEqual(state.Grants[1], foreign) ||
		state.Messages[0].SnajpagentDelivery.RequestID != inbound.SnajpagentDelivery.RequestID ||
		state.Messages[1].Status != "canceled" || !reflect.DeepEqual(state.Messages[2], cross) {
		t.Fatal("expiry affected a replacement, lost receipt custody or left uncaptured local work")
	}
}

func TestSnajpagentLifecycleSettlesPendingDisconnectOnlyWithFence(t *testing.T) {
	s, _, _, _ := endpointServiceFixture(t)
	ctx := t.Context()
	lead := func(slug, hex string) EndpointRecord {
		return EndpointRecord{Snajpagent: &SnajpagentEndpoint{
			Backend: "snajpagent", LeadIncarnation: strings.Repeat(hex, 64), NativeID: strings.Repeat(hex, 32),
			Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: slug, Incarnation: strings.Repeat(hex, 64)},
		}}
	}
	local, peer, other := lead("local", "1"), lead("peer", "2"), lead("other", "3")
	now := time.Now().UTC()
	pending := PiGrantRecord{ID: newID(), A: local, B: peer, ApprovedBy: local.Slug(), Approval: "original reference",
		CreatedAt: now, RevokedAt: &now, Reason: contactDisconnectPending}
	unrelated := PiGrantRecord{ID: newID(), A: peer, B: other, ApprovedBy: peer.Slug(), Approval: "unrelated reference",
		CreatedAt: now, RevokedAt: &now, Reason: contactDisconnectPending}
	if err := s.writeEndpoints(ctx, true, func(st *state) error {
		p := st.aggregate()
		p.Grants = []PiGrantRecord{pending, unrelated}
		if err := st.replaceAggregate(p); err != nil {
			return err
		}
		return s.Store.save(st)
	}); err != nil {
		t.Fatal(err)
	}
	ref := local.Conversation()
	cut, err := s.Store.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || cut.Active || !cut.DisconnectPending || cut.Digest == "" {
		t.Fatalf("pending-only cut unavailable: %#v %v", cut, err)
	}
	if err := s.ExpireSnajpagentLifecycle(ctx, ref, cut.Digest, nil, false); err != nil {
		t.Fatal(err)
	}
	stillPending, err := s.Store.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || !reflect.DeepEqual(stillPending, cut) {
		t.Fatal("expiry without closure discarded pending status", err)
	}
	for range 2 {
		if err := s.ExpireSnajpagentLifecycle(ctx, ref, cut.Digest, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	settled, err := s.Store.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || settled.Active || settled.DisconnectPending || settled.Digest != cut.Digest {
		t.Fatalf("closure changed immutable cut: %#v %v", settled, err)
	}
	view, err := s.ReadEndpoint(ctx, peer)
	if err != nil || len(view.Grants) != 2 || view.Grants[0].Reason != grantRevokedByUser ||
		!view.Grants[0].RevokedAt.Equal(now) || !reflect.DeepEqual(view.Grants[1], unrelated) {
		t.Fatalf("closure altered an unrelated grant: %#v %v", view, err)
	}
}

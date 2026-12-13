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
	if err := service.ExpireSnajpagentLifecycle(ctx, original.Conversation(), strings.Repeat("x", 64), nil); err == nil {
		t.Fatal("a crossed cut expired Communication")
	}
	for range 2 {
		if err := service.ExpireSnajpagentLifecycle(ctx, original.Conversation(), cut.Digest, map[string]string{inbound.ID: "accepted"}); err != nil {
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

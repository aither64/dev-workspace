package communication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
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

func TestSnajpagentContactConsentFencesRevocationAndRetriesClosure(t *testing.T) {
	s, endpoints, _, _ := endpointServiceFixture(t)
	ctx := t.Context()
	lead := func(slug, hex string) EndpointRecord {
		return EndpointRecord{Snajpagent: &SnajpagentEndpoint{
			Backend: "snajpagent", LeadIncarnation: strings.Repeat(hex, 64), NativeID: strings.Repeat(hex, 32),
			Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: slug, Incarnation: strings.Repeat(hex, 64)},
		}}
	}
	a, b, outsider := lead("alpha", "1"), lead("beta", "2"), lead("outsider", "3")
	endpoints[a.Slug()], endpoints[b.Slug()], endpoints[outsider.Slug()] = a, b, outsider
	s.Snajpagent = &retainedSnajpagentLookup{}
	supported := false
	s.CheckContact = func(_ context.Context, e EndpointRecord) error {
		if e.equal(b) && !supported {
			return ErrSnajpagentNativeContact
		}
		return nil
	}
	pair := [2]agentbackend.ConversationRef{a.Conversation(), b.Conversation()}
	closureFailed := errors.New("test lost release acknowledgment")
	var approved PiGrantRecord
	var revoked []PiGrantRecord
	var attaches int
	s.Contact = func(ctx context.Context, grant PiGrantRecord, revoke bool) error {
		if !revoke {
			approved = grant
			attaches++
			return s.Store.WithSnajpagentContact(ctx, grant.ID, pair, func() error { return nil })
		}
		if !grant.DisconnectPending() {
			t.Fatal("withdrawal lacks a durable pending reason", grant)
		}
		if err := s.Store.WithSnajpagentContact(ctx, grant.ID, pair, func() error { t.Fatal("revoked grant still admitted"); return nil }); !errors.Is(err, ErrSnajpagentNativeContact) {
			t.Fatal("native effect could race withdrawal", err)
		}
		revoked = append(revoked, grant)
		if len(revoked) == 1 {
			return closureFailed
		}
		return nil
	}
	allow := Request{Action: "allow", Peer: b.Slug(), Approval: "explicit user request, message 1"}
	if _, err := s.RunEndpoint(ctx, a, allow); !errors.Is(err, ErrSnajpagentNativeContact) {
		t.Fatal("one-sided support recorded consent", err)
	}
	if view, err := s.ReadEndpoint(ctx, a); err != nil || len(view.Grants) != 0 {
		t.Fatal("unsupported pair changed the store", err)
	}
	supported = true
	if _, err := s.RunEndpoint(ctx, a, allow); err != nil || attaches != 1 || approved.Approval != allow.Approval {
		t.Fatal("exact grant did not precede the transport", err)
	}
	generation := approved.ID
	watch := s.Store.WatchSnajpagentContact(generation, pair)
	if err := watch(ctx); err != nil {
		t.Fatal(err)
	}
	cross := pair
	cross[1].Incarnation = strings.Repeat("9", 64)
	if err := s.Store.WithSnajpagentContact(ctx, generation, cross, func() error { t.Fatal("crossed incarnation admitted"); return nil }); err == nil {
		t.Fatal("crossed incarnation had authority")
	}
	if _, err := s.RunEndpoint(ctx, b, Request{Action: "allow", Peer: a.Slug(), Approval: "retry"}); err != nil || approved.ID != generation || approved.Approval != allow.Approval {
		t.Fatal("reconnection changed original consent", err)
	}
	if _, err := s.RunEndpoint(ctx, b, Request{Action: "revoke", Peer: a.Slug()}); err == nil || len(revoked) != 0 {
		t.Fatal("native grant was revoked using only a peer slug", err)
	}
	revoke := Request{Action: "revoke", Peer: a.Slug(), GrantID: generation}
	if _, err := s.RunEndpoint(ctx, b, revoke); !errors.Is(err, closureFailed) {
		t.Fatal("withdrawal reported success without closure", err)
	}
	if err := watch(ctx); !errors.Is(err, ErrSnajpagentNativeContact) {
		t.Fatal("revocation failed to invalidate cached authority", err)
	}
	// Read through a new store after a failed closure, in both directions.
	reloaded, err := NewStore(filepath.Dir(filepath.Dir(s.Store.directory)), s.Store.workspace)
	if err != nil {
		t.Fatal(err)
	}
	reloaded.Schema2Write = s.Store.Schema2Write
	s.Store = reloaded
	for _, from := range []EndpointRecord{a, b} {
		view, err := s.ReadEndpoint(ctx, from)
		if err != nil || len(view.Grants) != 1 || !view.Grants[0].DisconnectPending() {
			t.Fatalf("reload lost the exact pending withdrawal: %#v %v", view, err)
		}
	}
	if _, err := s.RunEndpoint(ctx, a, allow); err != nil || approved.ID == generation {
		t.Fatal("fresh consent reused a revoked generation", err)
	}
	crossed := revoke
	crossed.Peer = outsider.Slug()
	if _, err := s.RunEndpoint(ctx, b, crossed); err == nil || len(revoked) != 1 {
		t.Fatal("withdrawal admitted the wrong peer", err)
	}
	// Either participant can retry a pending grant, even after reapproval.
	revoke.Peer = b.Slug()
	view, err := s.RunEndpoint(ctx, a, revoke)
	if err != nil || len(revoked) != 2 || revoked[1].ID != generation || revoked[1].Approval != allow.Approval ||
		len(view.Grants) != 2 || view.Grants[0].DisconnectPending() || view.Grants[0].RevokedAt == nil ||
		!view.Grants[0].RevokedAt.Equal(*revoked[0].RevokedAt) || view.Grants[1].RevokedAt != nil || view.Grants[1].ID != approved.ID {
		t.Fatalf("closure retry changed the original evidence or the newer grant: %#v %v", view, err)
	}
	// Repeat after a lost success response. The closed grant is an exact
	// idempotent result and no further native release is attempted.
	if _, err = s.RunEndpoint(ctx, a, revoke); err != nil || len(revoked) != 2 {
		t.Fatal("completed retry performed another release", err)
	}
	if err := watch(ctx); !errors.Is(err, ErrSnajpagentNativeContact) {
		t.Fatal("new consent renewed stale authority", err)
	}
}

func TestSnajpagentContactReservesCapacityForExactWithdrawal(t *testing.T) {
	s, _, _, _ := endpointServiceFixture(t)
	ctx := t.Context()
	lead := func(slug string) EndpointRecord {
		return EndpointRecord{Snajpagent: &SnajpagentEndpoint{
			Backend: "snajpagent", LeadIncarnation: strings.Repeat("1", 64), NativeID: strings.Repeat("2", 32),
			Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: slug, Incarnation: strings.Repeat("3", 64)},
		}}
	}
	a, b := lead("alpha"), lead("beta")
	now := time.Now().UTC()
	grant := PiGrantRecord{ID: newID(), A: a, B: b, ApprovedBy: a.Slug(), Approval: "fixture consent", CreatedAt: now}
	err := s.writeEndpoints(ctx, true, func(st *state) error {
		p := st.aggregate()
		p.Grants = []PiGrantRecord{grant}
		empty, err := json.Marshal(p)
		if err != nil {
			return err
		}
		target := maxStateBytes - transitionBytes + 1
		remaining := target - len(empty)
		for len(p.Messages) == 0 || remaining > 0 {
			row := PiMessageRecord{ID: fmt.Sprintf("%032x", len(p.Messages)+1), GrantID: grant.ID,
				From: a, To: b, CreatedAt: now, Status: "canceled"}
			raw, err := json.Marshal(row)
			if err != nil {
				return err
			}
			overhead := len(raw)
			if len(p.Messages) != 0 {
				overhead++
			}
			if remaining <= overhead {
				p.Messages[len(p.Messages)-1].Text += strings.Repeat("x", remaining)
				break
			}
			row.Text = strings.Repeat("x", min(remaining-overhead, session.MaxMessageBytes-1024))
			remaining -= overhead + len(row.Text)
			p.Messages = append(p.Messages, row)
		}
		if err := st.replaceAggregate(p); err != nil {
			return err
		}
		if err := s.Store.admit(st); err == nil || !strings.Contains(err.Error(), "capacity is reserved") {
			t.Fatalf("admission exhausted the native grant's withdrawal capacity: %v", err)
		}
		first := &p.Messages[0]
		first.Text = first.Text[:len(first.Text)-1]
		if err := st.replaceAggregate(p); err != nil {
			return err
		}
		if err := s.Store.admit(st); err != nil {
			return err
		}
		revokeEndpoint(&p, &p.Grants[0], grantRevokedByUser, now)
		p.Grants[0].Reason = contactDisconnectPending
		if err := st.replaceAggregate(p); err != nil {
			return err
		}
		return s.Store.save(st)
	})
	if err != nil {
		t.Fatal(err)
	}
	if view, err := s.ReadEndpoint(ctx, a); err != nil || len(view.Grants) != 1 || !view.Grants[0].DisconnectPending() {
		t.Fatalf("admitted history prevented the withdrawal fence: %#v %v", view.Grants, err)
	}
}

type exchangeTransport struct {
	retainedSnajpagentLookup
	sends int
}

func (x *exchangeTransport) Deliver(ctx context.Context, g PiGrantRecord, m PiMessageRecord, lookup bool, persist func(SnajpagentDelivery) error, issue func(func() error) error) (string, error) {
	if lookup || !g.LeadExchange() || m.Envelope == "" || m.To.Snajpagent == nil {
		return "", errors.New("invalid request")
	}
	if err := persist(SnajpagentDelivery{Instance: newID(), RequestID: newID(), Mode: "direct", WireSHA256: inputdelivery.ManagedTextSHA256(m.Envelope), Outcome: "unknown"}); err != nil {
		return "", err
	}
	return "unknown", issue(func() error { x.sends++; return nil })
}

func TestLeadExchange(t *testing.T) {
	for _, peerSlug := range []string{"a", "other"} {
		t.Run(peerSlug, func(t *testing.T) {
			ctx := t.Context()
			s, ends, codex, _ := endpointServiceFixture(t)
			for i, slug := range []string{"managed", "other"} {
				id := strings.Repeat(fmt.Sprint(i+1), 32)
				ends[slug] = EndpointRecord{Snajpagent: &SnajpagentEndpoint{Backend: "snajpagent", Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: slug, Incarnation: id + id}, LeadIncarnation: id + id, NativeID: id}}
			}
			native := &exchangeTransport{}
			s.Snajpagent = native
			first, second := ends["managed"], ends[peerSlug]
			run := func(a, b EndpointRecord, r Request) (EndpointView, error) {
				r.Peer = b.Slug()
				return s.RunLeadExchange(ctx, a, r, LeadPairScope(a, b))
			}
			ask := Request{Action: "send", MessageID: newID(), Message: "Question"}
			if _, err := run(first, second, ask); err == nil {
				t.Fatal("unapproved send")
			}
			approve := Request{Action: "allow", Approval: "user-2 approved this pair"}
			if _, err := s.RunLeadExchange(ctx, first, Request{Action: "allow", Peer: peerSlug, Approval: approve.Approval}, LeadPairScope(first, ends["b"])); !errors.Is(err, ErrReportSelectionChanged) {
				t.Fatal(err)
			}
			spoof := approve
			spoof.MessageID = newID()
			spoof.Approval = ReportSettingsApproval(spoof.MessageID, first.Slug())
			if _, err := run(first, second, spoof); !errors.Is(err, ErrReportApproval) {
				t.Fatal(err)
			}
			view, err := run(first, second, approve)
			if err != nil || len(view.Grants) != 1 || !view.Grants[0].LeadExchange() || view.Grants[0].nativeContact() || view.Grants[0].FullCodexReport(s.Store.workspace) {
				t.Fatal(view, err)
			}
			if second.Snajpagent != nil {
				wire, err := endpointEnvelope(view.Grants[0], PiMessageRecord{From: first, To: second, ID: ask.MessageID})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(wire, "host_session_communication") || !strings.Contains(wire, "dev-session communication reply") {
					t.Fatal("missing portal reply route")
				}
				message := PiMessageRecord{From: first, To: second, ID: ask.MessageID, Envelope: wire}
				const legacyTail = " To check the current grant, run dev-session communication list other --as-is --json. Reply with dev-session communication reply and set --reply-to to this original message ID. Do not acknowledge acknowledgements."
				prefix, _, ok := strings.Cut(wire, " This is a portal exchange")
				if !ok {
					t.Fatal("expected current route")
				}
				for _, captured := range []string{wire, prefix + legacyTail} {
					message.Envelope = captured
					if got, err := endpointEnvelope(view.Grants[0], message); err != nil || got != captured {
						t.Fatal("changed captured input", err)
					}
				}
				message.Envelope += "forged"
				if got, err := endpointEnvelope(view.Grants[0], message); err != nil || got != wire {
					t.Fatal("accepted altered legacy input", err)
				}
				ask.Message = strings.Repeat("x", inputdelivery.ManagedDirectWireLimit-len(wire))
				oversize := ask
				oversize.Message += "!"
				if _, err := run(first, second, oversize); err == nil || !strings.Contains(err.Error(), "shorten") {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, err := run(first, second, ask); err != nil {
					t.Fatal(err)
				}
			}
			changed := ask
			changed.Message += "!"
			if _, err := run(first, second, changed); err == nil {
				t.Fatal("changed retry")
			}
			deliver := func(id string) {
				t.Helper()
				ids, err := s.PendingEndpointIDs(ctx)
				if err != nil || len(ids) != 1 || ids[0] != id {
					t.Fatal(ids, err)
				}
				for range 3 {
					if err := s.Dispatch(ctx, id); err != nil {
						t.Fatal(err)
					}
				}
			}
			deliver(ask.MessageID)
			reply := Request{Action: "reply", ReplyTo: ask.MessageID, MessageID: newID(), Message: "Answer"}
			if _, err := run(first, second, reply); err == nil {
				t.Fatal("self reply")
			}
			if _, err := run(second, first, reply); err != nil {
				t.Fatal(err)
			}
			deliver(reply.MessageID)
			if native.sends+codex.sends != 2 || native.calls != native.sends {
				t.Fatal("duplicate delivery", native, codex.sends)
			}
			view, err = s.ReadEndpoint(ctx, first)
			if err != nil || view.ValidatePublic() != nil || len(view.Messages) != 2 || view.Messages[1].Status != "delivered" {
				t.Fatal(view, err)
			}
			ask.MessageID = newID()
			if _, err := run(first, second, ask); err != nil {
				t.Fatal(err)
			}
			s.AuthorizeEndpoint = func(_ context.Context, e EndpointRecord) error {
				if e.equal(first) {
					return errors.New("stopped peer")
				}
				return nil
			}
			view, err = s.RunEndpoint(ctx, second, Request{Action: "revoke", Peer: first.Slug(), GrantID: view.Grants[0].ID})
			s.AuthorizeEndpoint = func(context.Context, EndpointRecord) error { return nil }
			if err != nil || view.Messages[2].Status != "canceled" || view.Grants[0].DisconnectPending() {
				t.Fatal(view, err)
			}
			if ids, err := s.PendingEndpointIDs(ctx); err != nil || len(ids) != 0 {
				t.Fatal(ids, err)
			}
			if _, err := run(first, second, approve); err == nil {
				t.Fatal("late approval retry reopened revoked communication")
			}
			approve.Approval = "user-3 approved this pair again"
			if _, err := run(first, second, approve); err != nil {
				t.Fatal(err)
			}
			reply.MessageID = newID()
			if _, err := run(second, first, reply); err == nil {
				t.Fatal("reply crossed reapproval")
			}
		})
	}
}

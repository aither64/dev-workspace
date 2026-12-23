package communication

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

func reportFixture(t *testing.T) (Service, map[string]EndpointRecord, *testTransport, PiGrantRecord, PiMessageRecord) {
	t.Helper()
	s, endpoints, native, _ := endpointServiceFixture(t)
	source := EndpointRecord{Snajpagent: &SnajpagentEndpoint{
		Backend: "snajpagent", LeadIncarnation: strings.Repeat("b", 64), NativeID: strings.Repeat("c", 32),
		Session: monitoroperation.PiSessionRecord{Workspace: s.Store.workspace, Slug: "full", Incarnation: strings.Repeat("a", 64)},
	}}
	endpoints["full"] = source
	s.Snajpagent = &retainedSnajpagentLookup{}
	s.HoldReportRequest = func(_ context.Context, _, _ EndpointRecord, _ Request) (ReportCheck, func(), error) {
		return func(context.Context, time.Time) (time.Time, error) { return time.Time{}, nil }, func() {}, nil
	}
	s.HoldReportEndpoint = func(_ context.Context, _ EndpointRecord) (ReportCheck, func(), error) {
		return func(context.Context, time.Time) (time.Time, error) { return time.Time{}, nil }, func() {}, nil
	}
	legacy := PiGrantRecord{ID: "44444444-4444-4444-4444-444444444444", A: source, B: endpoints["a"],
		ApprovedBy: "full", Approval: "chat/old: earlier synthetic approval", CreatedAt: time.Now().UTC()}
	old := PiMessageRecord{ID: newID(), GrantID: legacy.ID, From: source, To: endpoints["a"], Text: "earlier synthetic report",
		Status: "pending", CreatedAt: legacy.CreatedAt}
	if err := s.Store.locked(t.Context(), true, func(st *state) error {
		if err := st.replaceAggregate(PiCommunicationState{Schema: 2, Workspace: s.Store.workspace,
			Grants: []PiGrantRecord{legacy}, Messages: []PiMessageRecord{old}}); err != nil {
			return err
		}
		return s.Store.save(st)
	}); err != nil {
		t.Fatal(err)
	}
	return s, endpoints, native, legacy, old
}

func reportChatApproval(s Service, caller, peer EndpointRecord, evidence string) Request {
	return Request{Action: "allow", Peer: peer.Slug(), Approval: evidence, ReportPair: ReportPairScope(s.Store.workspace, caller, peer)}
}

func TestFullCodexReportApprovalIsExactAndPreservesLegacy(t *testing.T) {
	s, ids, native, oldGrant, oldMessage := reportFixture(t)
	if _, err := s.RunEndpoint(t.Context(), ids["full"], reportChatApproval(s, ids["full"], ids["a"], oldGrant.Approval)); err == nil {
		t.Fatal("previous approval was promoted to a new report grant")
	}
	allow := reportChatApproval(s, ids["full"], ids["a"], "chat/event-1: synthetic & quoted <approval>")
	var group sync.WaitGroup
	for range 4 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := s.RunEndpoint(t.Context(), ids["full"], allow); err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	view, err := s.ReadEndpoint(t.Context(), ids["full"])
	if err != nil || len(view.Grants) != 2 || !reflect.DeepEqual(view.Grants[0], oldGrant) ||
		len(view.Messages) != 1 || !reflect.DeepEqual(view.Messages[0], oldMessage) || view.ValidatePublic() != nil {
		t.Fatalf("legacy and exact new grant view: %#v %v", view, err)
	}
	grant := view.Grants[1]
	if !grant.FullCodexReport(s.Store.workspace) || oldGrant.FullCodexReport(s.Store.workspace) ||
		grant.Approval != allow.Approval || grant.ApprovedBy != "full" {
		t.Fatal("the active historical row supplied authority or the new grant omitted evidence")
	}
	crossed := grant
	crossed.A, crossed.B = grant.B, grant.A
	if crossed.FullCodexReport(s.Store.workspace) || grant.FullCodexReport("/other") {
		t.Fatal("approval order or workspace was not bound")
	}
	if _, err := s.RunEndpoint(t.Context(), ids["full"], reportChatApproval(s, ids["full"], ids["a"], "missing source")); err == nil {
		t.Fatal("missing source accepted")
	}
	changed := allow
	changed.Approval += " changed"
	if _, err := s.RunEndpoint(t.Context(), ids["full"], changed); err == nil {
		t.Fatal("changed approval accepted")
	}
	if _, err := s.RunEndpoint(t.Context(), ids["b"], reportChatApproval(s, ids["b"], ids["full"], allow.Approval)); err == nil {
		t.Fatal("cross-pair approval accepted")
	}
	if err := s.Dispatch(t.Context(), oldMessage.ID); err != nil || native.sends != 0 {
		t.Fatal("unissued legacy row dispatched", err)
	}
	if _, err := s.RunEndpoint(t.Context(), ids["a"], Request{Action: "revoke", Peer: "full", GrantID: grant.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunEndpoint(t.Context(), ids["full"], allow); err == nil {
		t.Fatal("revoked approval accepted again")
	}
	newApproval := Request{Action: "allow", Peer: "full", Approval: ReportSettingsApproval(newID(), "a")}
	regranted, err := s.RunSettingsReportAllow(t.Context(), ids["a"], newApproval, ReportPairScope(s.Store.workspace, ids["a"], ids["full"]))
	if err != nil || len(regranted.Grants) != 3 || !regranted.Grants[2].FullCodexReport(s.Store.workspace) ||
		regranted.Grants[2].ApprovedBy != "a" || regranted.Grants[2].ID == grant.ID {
		t.Fatalf("distinct receiving-side approval missing: %v", err)
	}
	delayed := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: "expired report"}
	if _, err := s.RunEndpoint(t.Context(), ids["full"], delayed); err == nil {
		t.Fatal("delayed send found a newer grant")
	}
	if _, err := s.RunEndpoint(t.Context(), ids["a"], Request{Action: "revoke", Peer: "full", GrantID: oldGrant.ID}); err != nil {
		t.Fatal("legacy row could not be revoked independently", err)
	}
}

func TestFullCodexReportDeliveryAdmissionAndRecovery(t *testing.T) {
	s, ids, native, old, legacyMessage := reportFixture(t)
	ctx := t.Context()
	view, err := s.RunEndpoint(ctx, ids["full"], reportChatApproval(s, ids["full"], ids["a"], "chat/event-2: synthetic approval"))
	if err != nil {
		t.Fatal(err)
	}
	grant := view.Grants[1]
	send := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: "synthetic <report>"}
	for _, req := range []Request{
		{Action: "send", Peer: "a", MessageID: newID(), Message: send.Message},
		{Action: "send", Peer: "a", GrantID: old.ID, MessageID: newID(), Message: send.Message},
		{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: send.Message, ReplyTo: newID()},
	} {
		if _, err := s.RunEndpoint(ctx, ids["full"], req); err == nil {
			t.Fatalf("unqualified send was accepted: %s", req.GrantID)
		}
	}
	reverse := send
	reverse.Peer = "full"
	if _, err := s.RunEndpoint(ctx, ids["a"], reverse); err == nil {
		t.Fatal("reverse route was accepted")
	}
	withdrawn := s
	withdrawn.HoldReportRequest = func(context.Context, EndpointRecord, EndpointRecord, Request) (ReportCheck, func(), error) {
		checks := 0
		return func(context.Context, time.Time) (time.Time, error) {
			checks++
			if checks > 1 {
				return time.Time{}, piruntime.ErrScope
			}
			return time.Time{}, nil
		}, func() {}, nil
	}
	if _, err := withdrawn.RunEndpoint(ctx, ids["full"], send); !errors.Is(err, piruntime.ErrScope) {
		t.Fatal("source lost authority before publication", err)
	}
	if ids, err := s.PendingEndpointIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatal("withdrawn or historical request scheduled", ids, err)
	}
	if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
		t.Fatal("exact retry failed", err)
	}
	changed := send
	changed.Message += " changed"
	if _, err := s.RunEndpoint(ctx, ids["full"], changed); err == nil {
		t.Fatal("changed text accepted")
	}
	legacy := Request{Action: "send", Peer: "a", MessageID: legacyMessage.ID, Message: legacyMessage.Text}
	if oldView, err := s.ReadSnajpagentLegacySend(ctx, ids["full"], ids["a"], legacy); err != nil || len(oldView.Messages) != 1 {
		t.Fatal("legacy lookup changed", err)
	}
	rows, err := s.PendingEndpoints(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != send.MessageID || !canonicalFullCodexReport(s.Store.workspace, grant, rows[0]) ||
		strings.Contains(rows[0].Envelope, "<report>") || strings.Contains(rows[0].Envelope, grant.Approval) {
		t.Fatalf("invalid queued envelope or selection: %#v %v", rows, err)
	}
	native.held = "execution held"
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 0 {
		t.Fatal("recipient hold failed", err)
	}
	native.held, native.lost = "", true
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 1 {
		t.Fatal("expected one original with lost reply", err)
	}
	restarted, err := NewStore(t.TempDir(), s.Store.workspace)
	if err != nil {
		t.Fatal(err)
	}
	restarted.directory = s.Store.directory
	restarted.Schema2Write = s.Store.Schema2Write
	s.Store = restarted
	if _, err := s.RunEndpoint(ctx, ids["a"], Request{Action: "revoke", Peer: "full", GrantID: grant.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 1 {
		t.Fatal("restart or revocation repeated the original", err)
	}
	result, err := s.ReadEndpoint(ctx, ids["a"])
	if err != nil || len(result.Messages) != 2 || result.Messages[1].Status != "delivered" {
		t.Fatalf("original outcome was not reconciled: %#v %v", result, err)
	}
}

func TestFullCodexReportUsesPriorGrantThroughSubmissionAndDispatch(t *testing.T) {
	s, ids, native, _, _ := reportFixture(t)
	ctx := t.Context()
	allow := reportChatApproval(s, ids["full"], ids["a"], "chat/before-update: synthetic approval")
	view, err := s.RunEndpoint(ctx, ids["full"], allow)
	if err != nil {
		t.Fatal(err)
	}
	grant := view.Grants[1]
	send := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: "finishing report"}
	started := grant.CreatedAt.Add(time.Nanosecond)
	stopping := false
	check := func(_ context.Context, grantAt time.Time) (time.Time, error) {
		if stopping || grantAt.IsZero() || !grantAt.Before(started) {
			return time.Time{}, piruntime.ErrScope
		}
		if !grantAt.Equal(grant.CreatedAt) {
			t.Fatal("Report used a different grant")
		}
		return time.Time{}, nil
	}
	s.HoldReportRequest = func(context.Context, EndpointRecord, EndpointRecord, Request) (ReportCheck, func(), error) {
		return check, func() {}, nil
	}
	s.HoldReportEndpoint = func(context.Context, EndpointRecord) (ReportCheck, func(), error) {
		return check, func() {}, nil
	}
	during := reportChatApproval(s, ids["full"], ids["b"], "chat/during-update: synthetic approval")
	if _, err := s.RunEndpoint(ctx, ids["full"], during); !errors.Is(err, piruntime.ErrScope) {
		t.Fatalf("new approval during Update: %v", err)
	}
	started = grant.CreatedAt
	if _, err := s.RunEndpoint(ctx, ids["full"], send); !errors.Is(err, piruntime.ErrScope) {
		t.Fatalf("later approval authorized submission: %v", err)
	}
	started = grant.CreatedAt.Add(time.Nanosecond)
	if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
		t.Fatalf("admitted turn could not save its report: %v", err)
	}
	native.lost = true
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 1 {
		t.Fatalf("saved report did not issue in grace: %d, %v", native.sends, err)
	}
	pending := send
	pending.MessageID = newID()
	if _, err := s.RunEndpoint(ctx, ids["full"], pending); err != nil {
		t.Fatal(err)
	}
	stopping = true
	if err := s.Dispatch(ctx, pending.MessageID); err != nil || native.sends != 1 {
		t.Fatalf("report issued with Stop pending: %d, %v", native.sends, err)
	}
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 1 {
		t.Fatalf("lost reply led to a new issue: %d, %v", native.sends, err)
	}
	view, err = s.ReadEndpoint(ctx, ids["full"])
	if err != nil || len(view.Messages) != 3 || view.Messages[1].Status != "delivered" || view.Messages[2].Status != "held" {
		t.Fatalf("expected passive reconciliation and a held fresh send: %v", err)
	}
	cut, err := s.Store.ReadSnajpagentLifecycle(ctx, ids["full"].Conversation())
	if err != nil || !cut.Active {
		t.Fatalf("dispatch cleared the active-approval handoff veto: %v", err)
	}
}

func TestFullCodexReportCanonicalIDAndContext(t *testing.T) {
	managed := SnajpagentEndpoint{
		Backend: "snajpagent", LeadIncarnation: strings.Repeat("b", 64), NativeID: strings.Repeat("c", 32),
		Session: monitoroperation.PiSessionRecord{Workspace: "/fixture/communication",
			Slug: "2026-12-21-fixture-full", Incarnation: strings.Repeat("a", 64)},
	}
	codexLead := Identity{"2026-12-21-fixture-codex", "fixture-thread", "fixture-incarnation"}
	g := PiGrantRecord{A: EndpointRecord{Snajpagent: &managed}, B: EndpointRecord{Codex: &codexLead},
		ApprovedBy: managed.Session.Slug, Approval: "fixture-ref-1: synthetic & quoted <approval>"}
	if got := reportGrantID(managed.Session.Workspace, g); got != "7cf8d53c-30fd-9e67-a3f4-e7a4a58b9484" {
		t.Fatal(got)
	}
	g.A, g.B, g.ApprovedBy, g.Approval = g.B, g.A, codexLead.Slug, "fixture-ref-2: synthetic destination approval"
	if got := reportGrantID(managed.Session.Workspace, g); got != "c083a84c-4cde-9dfe-0379-1fecc85941c5" {
		t.Fatal(got)
	}
	options := codex.TurnOptions{Model: "retained", AdditionalContext: map[string]codex.AdditionalContextEntry{"retained": {Value: "unchanged"}}}
	result, err := withFullCodexReportContext(options, g, PiMessageRecord{From: g.B, To: g.A, ID: "report-id"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil || !strings.Contains(string(data), "report-id") || strings.Contains(string(data), g.Approval) || !strings.Contains(string(data), "Replies are unavailable.") ||
		strings.Contains(string(data), "both directions") || result.AdditionalContext["retained"].Value != "unchanged" ||
		result.Model != options.Model || len(options.AdditionalContext) != 1 {
		t.Fatal("report context changed existing settings, gave reply advice, or lost report direction", err)
	}
}

func TestFullCodexReportExpiryBeforeIssue(t *testing.T) {
	for _, endpoint := range []string{"full", "a"} {
		t.Run(endpoint, func(t *testing.T) {
			s, ids, native, _, _ := reportFixture(t)
			ctx := t.Context()
			allowed, err := s.RunEndpoint(ctx, ids["full"], reportChatApproval(s, ids["full"], ids["a"], "chat/expiry: synthetic consent"))
			if err != nil {
				t.Fatal(err)
			}
			grant := allowed.Grants[1]
			send := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: "synthetic pending report"}
			if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
				t.Fatal(err)
			}
			if endpoint == "a" {
				err = s.Expire(ctx, endpoint)
			} else {
				lead := ids["full"].Conversation()
				cut, readErr := s.Store.ReadSnajpagentLifecycle(ctx, lead)
				if readErr != nil {
					t.Fatal(readErr)
				}
				err = s.ExpireSnajpagentLifecycle(ctx, lead, cut.Digest, nil, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 0 {
				t.Fatal("expired report produced a native effect", err)
			}
			view, err := s.ReadEndpoint(ctx, ids["full"])
			if err != nil || view.Grants[1].RevokedAt == nil || view.Messages[1].Status != "canceled" {
				t.Fatalf("expiry did not fence the original: %#v %v", view, err)
			}
		})
	}
}

func TestFullCodexReportEnvelopeLimitBeforeIssue(t *testing.T) {
	s, ids, native, _, _ := reportFixture(t)
	ctx := t.Context()
	view, err := s.RunEndpoint(ctx, ids["full"], reportChatApproval(s, ids["full"], ids["a"], "chat/capacity: synthetic consent"))
	if err != nil {
		t.Fatal(err)
	}
	grant := view.Grants[1]
	send := Request{Action: "send", Peer: "a", GrantID: grant.ID, MessageID: newID(), Message: strings.Repeat("<", 10_000)}
	if _, err := s.RunEndpoint(ctx, ids["full"], send); err != nil {
		t.Fatal(err)
	}
	rows, err := s.PendingEndpoints(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal("admitted near-limit envelope was not scheduled", err)
	}
	tooLarge := send
	tooLarge.MessageID, tooLarge.Message = newID(), strings.Repeat("<", 20_000)
	if _, err := s.RunEndpoint(ctx, ids["full"], tooLarge); err == nil {
		t.Fatal("admission accepted an envelope beyond the native limit")
	}
	if err := s.Dispatch(ctx, send.MessageID); err != nil || native.sends != 1 {
		t.Fatal("admitted exact envelope was not deliverable", err)
	}
	if _, err := s.RunEndpoint(ctx, ids["full"], Request{Action: "revoke", Peer: "a", GrantID: grant.ID}); err != nil {
		t.Fatal("admitted grant could not be revoked", err)
	}
}

func TestFullCodexReportSettingsRejectsReplacementUnderPairLocks(t *testing.T) {
	for _, approvalSide := range []string{"a", "full"} {
		for _, replacement := range []string{"caller", "peer", "other backend"} {
			t.Run(approvalSide+"/"+replacement, func(t *testing.T) {
				s, endpoints, _, historical, _ := reportFixture(t)
				caller, peer := endpoints["full"], endpoints["a"]
				if approvalSide == "a" {
					caller, peer = peer, caller
				}
				scope := ReportPairScope(s.Store.workspace, caller, peer)
				request := Request{Action: "allow", Peer: peer.Slug(), Approval: ReportSettingsApproval(newID(), caller.Slug())}
				originalLock := s.Lock
				s.Lock = func(ctx context.Context, slug string) (func(), error) {
					if slug == "full" { // The second lock sees the intervening replacement.
						target := peer
						if replacement == "caller" {
							target = caller
						}
						switch {
						case replacement == "other backend":
							target = EndpointRecord{Codex: &Identity{Slug: "full", Thread: "replacement", Incarnation: "new"}}
						case target.Codex != nil:
							copy := *target.Codex
							copy.Incarnation = "replacement"
							target.Codex = &copy
						default:
							copy := *target.Snajpagent
							copy.LeadIncarnation = strings.Repeat("d", 64)
							target.Snajpagent = &copy
						}
						endpoints[target.Slug()] = target
					}
					return originalLock(ctx, slug)
				}
				writes := 0
				s.Store.Schema2Write = func(_ context.Context, apply func() error) error {
					writes++
					return apply()
				}
				if got, err := s.RunSettingsReportAllow(t.Context(), caller, request, scope); !errors.Is(err, ErrReportSelectionChanged) || len(got.Grants) != 0 {
					t.Fatalf("changed selection passed: %#v %v", got, err)
				}
				view, err := s.ReadEndpoint(t.Context(), caller)
				if err != nil || writes != 0 || !reflect.DeepEqual(view.Grants, []PiGrantRecord{historical}) {
					t.Fatalf("changed selection modified approvals: %#v %v, writes %d", view, err, writes)
				}
				s.Lock = originalLock
				endpoints[caller.Slug()], endpoints[peer.Slug()] = caller, peer
				if got, err := s.RunSettingsReportAllow(t.Context(), caller, request, scope); err != nil || len(got.Grants) != 2 || writes != 1 {
					t.Fatalf("unchanged exact Settings pair failed: %#v %v, writes %d", got, err, writes)
				}
			})
		}
	}
}

func TestFullCodexReportChatApprovalFencesTheOriginalPair(t *testing.T) {
	for _, cut := range []string{"before submission", "under pair locks", "backend under pair locks", "missing scope"} {
		t.Run(cut, func(t *testing.T) {
			s, endpoints, _, historical, _ := reportFixture(t)
			caller, peer := endpoints["full"], endpoints["a"]
			ctx := t.Context()
			selection, err := s.ReadReportPair(ctx, caller, peer.Slug())
			if err != nil || selection.Source != "full" || selection.Destination != "a" ||
				selection.ReportPair != ReportPairScope(s.Store.workspace, caller, peer) {
				t.Fatalf("read-only pair selection: %#v %v", selection, err)
			}
			reverse, err := s.ReadReportPair(ctx, peer, caller.Slug())
			if err != nil || reverse.Source != selection.Source || reverse.Destination != selection.Destination ||
				reverse.ReportPair == selection.ReportPair {
				t.Fatalf("approving side changed direction or did not change scope: %#v %v", reverse, err)
			}
			approval := Request{Action: "allow", Peer: peer.Slug(), Approval: "chat/42: synthetic user approval", ReportPair: selection.ReportPair}
			replace := func() {
				if cut == "backend under pair locks" {
					copy := *caller.Snajpagent
					copy.Session.Slug = peer.Slug()
					copy.NativeID = strings.Repeat("d", 32)
					endpoints[peer.Slug()] = EndpointRecord{Snajpagent: &copy}
					return
				}
				copy := *peer.Codex
				copy.Incarnation = "replacement"
				endpoints[peer.Slug()] = EndpointRecord{Codex: &copy}
			}
			originalLock := s.Lock
			switch cut {
			case "before submission":
				replace()
			case "missing scope":
				approval.ReportPair = ""
			default:
				s.Lock = func(ctx context.Context, slug string) (func(), error) {
					if slug == caller.Slug() {
						replace()
					}
					return originalLock(ctx, slug)
				}
			}
			writes, contactChecks, contacts := 0, 0, 0
			s.Store.Schema2Write = func(_ context.Context, apply func() error) error {
				writes++
				return apply()
			}
			s.CheckContact = func(context.Context, EndpointRecord) error {
				contactChecks++
				return nil
			}
			s.Contact = func(context.Context, PiGrantRecord, bool) error {
				contacts++
				return nil
			}
			if _, err := s.RunEndpoint(ctx, caller, approval); !errors.Is(err, ErrReportSelectionChanged) {
				t.Fatal("stale or absent proof reached Allow", err)
			}
			view, err := s.ReadEndpoint(ctx, caller)
			if err != nil || writes != 0 || contactChecks != 0 || contacts != 0 ||
				!reflect.DeepEqual(view.Grants, []PiGrantRecord{historical}) {
				t.Fatalf("write/contact escaped the fence: %#v %v writes %d probe %d contact %d", view, err, writes, contactChecks, contacts)
			}
			s.Lock = originalLock
			endpoints[peer.Slug()] = peer
			approval.ReportPair = selection.ReportPair
			allowed, err := s.RunEndpoint(ctx, caller, approval)
			if err != nil || len(allowed.Grants) != 2 {
				t.Fatalf("matching original selection did not approve: %#v %v", allowed, err)
			}
			retry, err := s.RunEndpoint(ctx, caller, approval)
			if err != nil || !reflect.DeepEqual(allowed, retry) || contactChecks != 0 || contacts != 0 {
				t.Fatalf("original exact replay changed approval or contacted IRC: %#v %v", retry, err)
			}
		})
	}
}

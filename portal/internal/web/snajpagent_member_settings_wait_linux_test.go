//go:build linux

package web

import (
	"context"
	"errors"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestTeamWorkerSettingsPendingIsolation(t *testing.T) {
	s := newTestServer(t)
	op := &SnajpagentTeamScope{Roster: &teamruntime.SnajpagentRoster{Slug: "sample", Workspace: s.config.Workspace, SessionIncarnation: "session"}}
	op.Custody.Owner.InstanceID = "lead"
	m := teamruntime.SnajpagentRosterMember{Incarnation: "first", Ready: &teamruntime.SnajpagentRosterReady{SessionID: "peer", InstanceID: "owner"}}
	m.Selection.Address = "implementer0"
	state := sessionview.State{Provider: "gateway", Model: "first", Effort: "high", SettingsRevision: "one", Active: true}
	observed := memberSettings(state)
	w := newMemberChange(op, m, observed, teamRequestBody{Model: "second", Effort: "xhigh"})
	key := memberSettingsKey(op.Roster.Slug, m.Selection.Address)
	if err := s.saveThreadRecord(memberSettingsWait, key, w); err != nil {
		t.Fatal(err)
	}
	state.SettingsRevision = "journal moved"
	current := memberSettings(state)
	if current.Revision != observed.Revision {
		t.Fatal("journal change invalidated settings")
	}
	s.observeMemberChange(op, m, &current)
	if current.Model != "first" || current.Pending == nil || current.Pending.Model != "second" || current.Pending.Effort != "xhigh" {
		t.Fatalf("pending settings %+v", current)
	}
	state.Model = "other"
	if memberSettings(state).Revision == observed.Revision {
		t.Fatal("lost model change")
	}
	for _, edit := range []func(*teamruntime.SnajpagentRosterMember){
		func(copy *teamruntime.SnajpagentRosterMember) { copy.Selection.Address = "implementer1" },
		func(copy *teamruntime.SnajpagentRosterMember) { copy.Incarnation = "second" },
		func(copy *teamruntime.SnajpagentRosterMember) {
			copy.Ready = &teamruntime.SnajpagentRosterReady{SessionID: "peer", InstanceID: "replacement"}
		},
	} {
		other := m
		edit(&other)
		read := observed
		s.observeMemberChange(op, other, &read)
		if read.Pending != nil || w.matches(op, other) {
			t.Fatal("crossed worker boundary")
		}
	}
	w.Unconfirmed = true
	if err := s.saveThreadRecord(memberSettingsWait, key, w); err != nil {
		t.Fatal(err)
	}
	reviewed := observed
	s.observeMemberChange(op, m, &reviewed)
	if !reviewed.Unconfirmed || reviewed.Pending != nil || reviewed.Revision == observed.Revision || reviewed.Revision != w.reviewRevision(observed) {
		t.Fatal("uncertain receipt can be superseded without a fresh read")
	}
	if !retryableMemberRefusal("owner is busy") || retryableMemberRefusal("managed provider settings are fixed") {
		t.Fatal("wrong native retry decision")
	}
}

type memberReceiptFixture struct {
	memberSelectionClient
	saved          sessionview.SelectPrimaryRequest
	calls, lookups int
	status         sessionview.ReceiptStatus
}

func (f *memberReceiptFixture) Identity() sessionview.Identity {
	return sessionview.Identity{SessionID: "peer", InstanceID: "owner"}
}
func (f *memberReceiptFixture) AcquireController(context.Context) (sessionview.Controller, error) {
	return sessionview.Controller{}, nil
}
func (f *memberReceiptFixture) SelectPrimary(_ context.Context, _ sessionview.Controller, r sessionview.SelectPrimaryRequest) (sessionview.SelectPrimaryReceipt, error) {
	f.calls++
	f.saved = r
	if f.status == sessionview.Committed {
		return sessionview.SelectPrimaryReceipt{Request: r, Status: f.status, Applied: r.Target, Boundary: sessionview.SelectionBoundary{Sequence: 1}}, nil
	}
	return sessionview.SelectPrimaryReceipt{}, errors.New("interrupted")
}
func (f *memberReceiptFixture) LookupSelectPrimaryReceipt(_ context.Context, r sessionview.SelectPrimaryRequest) (sessionview.SelectPrimaryReceipt, error) {
	f.lookups++
	if f.saved != r {
		return sessionview.SelectPrimaryReceipt{}, errors.New("wrong request")
	}
	return sessionview.SelectPrimaryReceipt{Request: r, Status: f.status, Applied: r.Target}, nil
}

func TestTeamWorkerRecoversCommittedSelectionBeforeCheckingOriginal(t *testing.T) {
	s := newTestServer(t)
	s.snajpagentHistory = new(snajpagentHistoryRuntime)
	op := &SnajpagentTeamScope{Roster: &teamruntime.SnajpagentRoster{Slug: "sample", Workspace: s.config.Workspace, SessionIncarnation: "session"}}
	op.Custody.Owner.InstanceID = "lead"
	m := teamruntime.SnajpagentRosterMember{Incarnation: "member", Ready: &teamruntime.SnajpagentRosterReady{SessionID: "peer", InstanceID: "owner"}}
	m.Selection.Address = "implementer0"
	state := sessionview.State{Provider: "gateway", Model: "first", Effort: "high", SettingsRevision: "one", Active: true}
	observed := memberSettings(state)
	r := teamRequestBody{Address: m.Selection.Address, MemberScope: s.snajpagentTeamMemberScope(op.Roster, m, "lead"), Model: "second", Effort: "xhigh", SettingsRevision: observed.Revision}
	w := newMemberChange(op, m, observed, r)
	f := new(memberReceiptFixture)
	apply := func(w *memberChange) (teamWorkerSettings, error) {
		return s.selectMemberSettings(t.Context(), op, m, r, w, state, f, func(ctx context.Context) error { return ctx.Err() })
	}
	if _, err := apply(&w); !errors.Is(err, errTeamWorkerUnavailable) || f.calls != 1 {
		t.Fatalf("interrupted change: %v", err)
	}
	var saved memberChange
	key := memberSettingsKey(op.Roster.Slug, m.Selection.Address)
	if err := s.loadThreadRecord(memberSettingsWait, key, &saved); err != nil || saved.Attempt == nil || *saved.Attempt != f.saved {
		t.Fatal("missing durable selection")
	}
	state.Model, state.Effort, state.SettingsRevision = "second", "xhigh", "two"
	f.status = sessionview.Committed
	got, err := apply(&saved)
	if err != nil || f.calls != 1 || f.lookups != 1 || got.Model != "second" {
		t.Fatalf("did not recover committed change: %+v %v", got, err)
	}
	f.status = sessionview.Unknown
	if _, err := apply(&saved); !errors.Is(err, errTeamWorkerUnconfirmed) || f.calls != 1 || f.lookups != 2 {
		t.Fatal("ambiguous request was discarded or reissued")
	}
	saved.Unconfirmed = true
	if err := s.saveThreadRecord(memberSettingsWait, key, saved); err != nil {
		t.Fatal(err)
	}
	if _, err := apply(nil); !errors.Is(err, errTeamWorkerUnconfirmed) || f.calls != 1 {
		t.Fatal("stale Save displaced unresolved receipt")
	}
	// A confirmed retry needs no subsequent live state read. The fixture
	// intentionally has no NextState implementation.
	state.Model, state.Effort, state.SettingsRevision = "first", "high", "three"
	next := newMemberChange(op, m, observed, r)
	f.status = sessionview.Committed
	if got, err := apply(&next); err != nil || got != next.Target || f.calls != 2 {
		t.Fatalf("committed retry still required a live read: %+v %v", got, err)
	}
}

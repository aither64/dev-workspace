package teamruntime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentRosterFirstAddAndOutOfOrderReady(t *testing.T) {
	ctx := t.Context()
	root, workspace := t.TempDir(), t.TempDir()
	slug := "2026-12-13-team-fixture"
	lead := session.BackendConversation{Address: "lead", Incarnation: strings.Repeat("a", 64), State: "creating"}
	initial := session.BackendBinding{Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: workspace, Slug: slug,
		SessionIncarnation: strings.Repeat("b", 64), CreationReceiptID: strings.Repeat("c", 64), Revision: 1,
		State: "creating", Conversations: []session.BackendConversation{lead}}
	store := session.BackendBindingStore{Root: root, Workspace: workspace}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != (agentbackend.SessionRef{Workspace: workspace, Slug: slug, Incarnation: initial.SessionIncarnation}) || receipt != initial.CreationReceiptID {
			t.Fatal("binding admission crossed a receipt boundary")
		}
		return ctx.Err()
	}
	snapshot, err := store.ReserveSnajpagent(ctx, initial, admit)
	if err != nil {
		t.Fatal(err)
	}
	bound := snapshot.Binding()
	bound.Revision, bound.Conversations[0].NativeID = 2, strings.Repeat("1", 32)
	snapshot, err = store.CompareAndSwapSnajpagent(ctx, snapshot, bound, admit)
	if err != nil {
		t.Fatal(err)
	}
	original := snapshot.Binding()
	original.Revision, original.State, original.Conversations[0].State = 3, "ready", "ready"
	snapshot, err = store.CompareAndSwapSnajpagent(ctx, snapshot, original, admit)
	if err != nil {
		t.Fatal(err)
	}
	team, err := NewStore(root, workspace)
	if err != nil {
		t.Fatal(err)
	}
	release, err := team.LockOperation(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	prove := func(ctx context.Context, _ SnajpagentRosterMember) error { return ctx.Err() }
	first := SnajpagentRosterMember{Selection: MemberSpec{Role: "implementer", Address: "implementer0",
		Model: "fixture-model", Effort: "low", Behavior: "implementer", Access: "workspace_write"},
		AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("d", 64),
		AddedAt: time.Now().UTC(), PriorBindingRevision: 3, GrantDigest: strings.Repeat("e", 64),
		CatalogDigest: strings.Repeat("f", 64), PackageRoot: "/nix/store/fixture", ExecutionAccess: "full_access",
		ToolPolicyDigest: strings.Repeat("f", 64), ConfigDigest: strings.Repeat("a", 64)}
	r1 := SnajpagentRoster{Schema: snajpagentRosterSchema, Backend: original.Backend, BackendContract: original.BackendContract,
		Workspace: workspace, Slug: slug, RootCreationID: original.CreationReceiptID, SessionIncarnation: original.SessionIncarnation,
		LeadIncarnation: lead.Incarnation, Revision: 1, Members: []SnajpagentRosterMember{first}}
	if err := team.PublishSnajpagentRoster(ctx, nil, r1, prove); err != nil {
		t.Fatal(err)
	}
	if err := r1.VerifyBinding(original, snapshot.Binding()); err == nil {
		t.Fatal("the roster-only Add admitted a partial binding")
	}
	snapshot, err = store.AppendSnajpagentMember(ctx, snapshot,
		session.BackendConversation{Address: first.Selection.Address, Incarnation: first.Incarnation, State: "creating"}, admit)
	if err != nil {
		t.Fatal(err)
	}
	r2 := r1
	r2.Revision = 2
	second := first
	second.Selection.Address, second.Index = "implementer1", 1
	second.AddID, second.Incarnation = "87654321-4321-4321-8321-cba987654321", strings.Repeat("f", 64)
	second.PriorBindingRevision, second.PriorRosterRevision = 4, 1
	r2.Members = append(slices.Clone(r2.Members), second)
	if err := r1.VerifyBinding(original, snapshot.Binding()); err != nil {
		t.Fatal(err)
	}
	if err := team.PublishSnajpagentRoster(ctx, &r1, r2, prove); err != nil {
		t.Fatal(err)
	}
	prior := snapshot
	snapshot, err = store.AppendSnajpagentMember(ctx, snapshot,
		session.BackendConversation{Address: second.Selection.Address, Incarnation: second.Incarnation, State: "creating"}, admit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendSnajpagentMember(ctx, prior,
		session.BackendConversation{Address: "implementer2", Incarnation: strings.Repeat("9", 64), State: "creating"}, admit); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("stale Add CAS: %v", err)
	}
	r3 := r2
	r3.Revision = 3
	r3.Members = slices.Clone(r2.Members)
	r3.Members[0].Ready = &SnajpagentRosterReady{RosterRevision: 3, BindingRevision: 6, MessageID: first.AddID,
		InputID: strings.Repeat("2", 32), SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32)}
	if err := team.PublishSnajpagentRoster(ctx, &r2, r3, nil); err == nil {
		t.Fatal("Ready publication accepted without an independent verifier")
	}
	if err := team.PublishSnajpagentRoster(ctx, &r2, r3, prove); err != nil {
		t.Fatal(err)
	}
	if r3.VerifyBinding(original, snapshot.Binding()) == nil {
		t.Fatal("partially published Ready admitted an ordinary read")
	}
	ready := snapshot.Binding()
	ready.Revision, ready.Conversations[1].State, ready.Conversations[1].NativeID = 6, "ready", r3.Members[0].Ready.SessionID
	snapshot, err = store.CompareAndSwapSnajpagent(ctx, snapshot, ready, admit)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := team.LoadSnajpagent(slug)
	if err != nil || !reflect.DeepEqual(retained, r3) || retained.VerifyBinding(original, snapshot.Binding()) != nil {
		t.Fatalf("cold roster and binding failed to join: %v", err)
	}
	foreign := snapshot.Binding()
	foreign.Conversations[1], foreign.Conversations[2] = foreign.Conversations[2], foreign.Conversations[1]
	if retained.VerifyBinding(original, foreign) == nil {
		t.Fatal("ordered Add proof admitted a reordered suffix")
	}
}

func TestSnajpagentPeerReadyUsesStartupAndExactAdd(t *testing.T) {
	roster := snajpagentStartupRosterForTest(t)
	member := roster.Members[0]
	if err := roster.Validate(); err != nil {
		t.Fatal(err)
	}
	prior, ok := roster.BeforeLastPeerReady(member.Selection.Address, member.AddID)
	if !ok || prior.Revision != 1 || prior.Members[0].Ready != nil {
		t.Fatal("original Add could not rejoin its startup Ready")
	}
	if _, ok := roster.BeforeLastReady(member.Selection.Address, member.AddID); ok {
		t.Fatal("legacy assignment could recover peer startup")
	}
	member.Ready.InputID = strings.Repeat("3", 32)
	if roster.Validate() == nil {
		t.Fatal("peer Ready accepted a synthetic input ID")
	}
	member.Ready.InputID = ""
	member.Ready.Startup.ContextSHA256 = strings.Repeat("0", 64)
	if roster.Validate() == nil {
		t.Fatal("peer Ready accepted a substituted context")
	}
}

func snajpagentStartupRosterForTest(t *testing.T) SnajpagentRoster {
	t.Helper()
	contextDigest := strings.Repeat("c", 64)
	member := SnajpagentRosterMember{
		Selection: MemberSpec{Role: "implementer", Address: "implementer0", Model: "model", Effort: "high",
			Behavior: "implementer", Access: "workspace_write"},
		AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("a", 64),
		AddedAt: time.Now().UTC(), PriorBindingRevision: 3, GrantDigest: strings.Repeat("d", 64),
		CatalogDigest: strings.Repeat("e", 64), PackageRoot: "/nix/store/fixture", ExecutionAccess: "full_access",
		HostContextSHA256: contextDigest, ConfigDigest: strings.Repeat("f", 64),
		Ready: &SnajpagentRosterReady{RosterRevision: 2, BindingRevision: 5, SessionID: strings.Repeat("1", 32),
			InstanceID: strings.Repeat("2", 32), Startup: &sessionview.StartupAnchor{
				Sequence: 1, End: 235, SHA256: strings.Repeat("b", 64), ContextSHA256: contextDigest}},
	}
	return SnajpagentRoster{Schema: snajpagentRosterSchema, Backend: "snajpagent", BackendContract: 1,
		Workspace: t.TempDir(), Slug: "2026-12-16-peer-start", RootCreationID: strings.Repeat("d", 64),
		SessionIncarnation: strings.Repeat("b", 64), LeadIncarnation: strings.Repeat("9", 64),
		Revision: 2, Members: []SnajpagentRosterMember{member}}
}

func TestRoomRecoveryResamplesOnlyOnConflict(t *testing.T) {
	for _, tc := range []struct {
		issue   error
		recover bool
		reads   int
	}{
		{nil, false, 1}, {errSnajpagentRosterConflict, true, 2}, {errSnajpagentRosterConflict, false, 2}, {errors.New("read error"), false, 1},
	} {
		reads := 0
		got, err := loadRoomRecovery("test", func(string) (SnajpagentRoster, error) {
			reads++
			return SnajpagentRoster{Revision: uint64(reads)}, nil
		}, func(r SnajpagentRoster) (SnajpagentRoster, error) {
			if r.Revision == 2 && tc.recover {
				return r, nil
			}
			return r, tc.issue
		})
		want := tc.issue
		if tc.recover {
			want = nil
		}
		if err != want || reads != tc.reads || got.Revision != uint64(reads) {
			t.Fatalf("read count %d, revision %d, error %v", reads, got.Revision, err)
		}
	}
}

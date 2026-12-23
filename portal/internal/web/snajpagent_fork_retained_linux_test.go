package web

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestWholeForkRetainedBindingRequiresOrderedReadyRoles(t *testing.T) {
	fork := wholeForkReceiptFixture(t, true).Request.WholeFork
	binding := session.BackendBinding{}
	for _, role := range fork.Roles {
		binding.Conversations = append(binding.Conversations, session.BackendConversation{
			Address: role.Ref.Address, NativeID: role.Ref.Child, State: "ready",
		})
	}
	if !matchesWholeForkBinding(fork, binding, true) {
		t.Fatal("exact ordered cohort was refused")
	}
	prefix := binding
	prefix.Conversations = prefix.Conversations[:1]
	if !matchesWholeForkBinding(fork, prefix, false) || matchesWholeForkBinding(fork, prefix, true) {
		t.Fatal("private startup prefix could be used as a complete cohort")
	}
	for name, replace := range map[string]func([]session.BackendConversation){
		"crossed child":   func(seats []session.BackendConversation) { seats[1].NativeID = seats[0].NativeID },
		"crossed address": func(seats []session.BackendConversation) { seats[1].Address = seats[0].Address },
		"reordered seats": func(seats []session.BackendConversation) { seats[0], seats[1] = seats[1], seats[0] },
		"unready seat":    func(seats []session.BackendConversation) { seats[1].State = "creating" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := binding
			changed.Conversations = slices.Clone(binding.Conversations)
			replace(changed.Conversations)
			if matchesWholeForkBinding(fork, changed, true) {
				t.Fatal("mismatched cohort was admitted")
			}
		})
	}
}

func TestWholeForkStartupOnlyAdmitsExactCreatingTail(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	fork, team := receipt.Request.WholeFork, receipt.Request.Team
	for _, pending := range []int{1, 2} {
		var roster teamruntime.SnajpagentRoster
		binding := session.BackendBinding{}
		for i, role := range fork.Roles[:pending+1] {
			seat := session.BackendConversation{
				Address: role.Ref.Address, Incarnation: role.SourceIncarnation, NativeID: role.Ref.Child, State: "ready",
			}
			if i != 0 {
				roster.Members = append(roster.Members, teamruntime.SnajpagentRosterMember{
					Selection: team.Preset.Members[i-1], AddID: team.AddIDs[i-1], Incarnation: seat.Incarnation,
					Ready: &teamruntime.SnajpagentRosterReady{SessionID: role.Ref.Child, Startup: role.SourceStartup},
				})
			}
			if i == pending {
				seat.State, seat.NativeID = "creating", ""
			}
			binding.Conversations = append(binding.Conversations, seat)
		}
		last := &roster.Members[pending-1]
		ready := last.Ready
		last.Ready = nil
		startup := snajpagentForkPeerStartup{roster: &roster, address: last.Selection.Address, addID: last.AddID}
		t.Run(startup.address, func(t *testing.T) {
			if !startup.matches(receipt, binding) || matchesWholeForkBinding(fork, binding, false) || matchesWholeForkBinding(fork, binding, true) {
				t.Fatal("only exact startup may reopen the creating peer")
			}
			wrong := startup
			wrong.addID = team.AddIDs[len(team.AddIDs)-1]
			if wrong.matches(receipt, binding) {
				t.Fatal("a different Add could reopen the pending role")
			}
			for _, change := range []func([]session.BackendConversation){
				func(seats []session.BackendConversation) { seats[pending].NativeID = fork.Roles[pending].Ref.Child },
				func(seats []session.BackendConversation) { seats[pending].Incarnation = seats[0].Incarnation },
				func(seats []session.BackendConversation) { seats[pending].Address = fork.Roles[pending+1].Ref.Address },
				func(seats []session.BackendConversation) {
					seats[pending-1].State, seats[pending-1].NativeID = "creating", ""
				},
				func(seats []session.BackendConversation) { seats[pending-1].NativeID = fork.Roles[pending].Ref.Child },
			} {
				changed := binding
				changed.Conversations = slices.Clone(binding.Conversations)
				change(changed.Conversations)
				if startup.matches(receipt, changed) {
					t.Fatal("a crossed, prematurely bound or out-of-order role could reopen")
				}
			}
			last.Ready = ready
			if !startup.matches(receipt, binding) {
				t.Fatal("roster-first Ready with the exact native child was refused")
			}
			last.Ready.SessionID = fork.Roles[0].Ref.Child
			if startup.matches(receipt, binding) {
				t.Fatal("roster-first Ready accepted a crossed child")
			}
			last.Ready.SessionID = fork.Roles[pending].Ref.Child
			roster.RoomIRC = &teamruntime.SnajpagentIRCRoom{}
			if startup.matches(receipt, binding) {
				t.Fatal("an existing Room gained startup custody")
			}
		})
	}
}

func TestWholeForkArchiveProvesEachSeedPage(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, false)
	role := receipt.Request.WholeFork.Roles[0].Ref
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/workspace", Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: receipt.Snajpagent.LeadIncarnation, NativeID: role.Child,
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: ref.Incarnation, ConversationID: ref.NativeID, Directory: "/workspace/work/child"}
	bound := history.Watermark{Sequence: 2, End: 128, SHA256: strings.Repeat("a", 64)}
	cutError := errors.New("terminal seed page lost its proof")
	for _, terminalErr := range []error{nil, cutError} {
		var before, ordinals []uint64
		source := protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			before, ordinals = append(before, req.Before), append(ordinals, req.SeedBefore)
			page := history.NativePage{Target: ref, Watermark: bound}
			switch len(before) {
			case 1:
				page.More, page.NextBefore, page.NextSeedBefore = true, 2, 3
			case 2:
				page.More, page.NextBefore, page.NextSeedBefore = true, 2, 2
			case 3:
				return page, terminalErr
			default:
				t.Fatal("extra page requested after terminal seed proof")
			}
			return page, nil
		})
		reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: "idle",
			Watermark: bound, ForkRoleSHA256: role.SHA256}, source, [32]byte{1})
		if err != nil {
			t.Fatal(err)
		}
		if err := proveWholeForkPages(t.Context(), reader, id); !errors.Is(err, terminalErr) ||
			!slices.Equal(before, []uint64{3, 2, 2}) || !slices.Equal(ordinals, []uint64{0, 3, 2}) {
			t.Fatalf("seed requests %v/%v, result %v, want %v", before, ordinals, err, terminalErr)
		}
	}
}

func TestWholeForkReviveRetainsFrozenRoleSettings(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	current := receipt.Request.Team.Preset
	saved := &receipt.Request.Team.Preset
	saved.Members = slices.Clone(saved.Members)
	saved.Members[0].Model = "inherited-choice"
	if !matchesSnajpagentRetainedFullPreset(nil, current, receipt) {
		t.Fatal("saved Fork model was compared to the catalog default")
	}
	rotated := current
	rotated.CatalogDigest = strings.Repeat("b", 64)
	if matchesSnajpagentRetainedFullPreset(nil, rotated, receipt) {
		t.Fatal("changed catalog admitted the retained cohort")
	}
	receipt.Request.WholeFork = nil
	if matchesSnajpagentRetainedFullPreset(nil, current, receipt) {
		t.Fatal("ordinary Full gained permission to change the original preset")
	}
}

func TestWholeForkLinkedResumeClearsSeeds(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	fork := receipt.Request.WholeFork
	leadRole, peerRole := fork.Roles[0].Ref, fork.Roles[1].Ref
	predecessor := sessionlaunch.LeadCustody{
		Spec: sessionlaunch.Spec{
			Worker: supervisor.WorkerRequest{ID: "original-lead", ForkRole: leadRole, ManagedNewV1: leadRole.SHA256},
		},
		Owner: ownerlaunch.Owner{SessionID: leadRole.Child},
	}
	next, err := newSnajpagentManagedResume("operation", predecessor, SnajpagentArchiveSample{}, "sealed-lead-cut")
	if err != nil {
		t.Fatal(err)
	}
	lead := next.Spec.Worker
	if !lead.Fork.IsZero() || !lead.ForkRole.IsZero() || lead.SessionID != leadRole.Child ||
		lead.ManagedNewV1 != leadRole.SHA256 || lead.Action != supervisor.WorkerResume {
		t.Fatal("linked lead resume changed the child or retained seed data")
	}

	startup := sessionview.StartupAnchor{
		Sequence: 1, End: 128, SHA256: strings.Repeat("a", 64),
		ContextSHA256: strings.Repeat("b", 64),
	}
	peer := supervisor.WorkerLaunchProjection{
		Request: supervisor.WorkerRequest{ID: "original-peer", ForkRole: peerRole, IRCStartupPeer: true},
		Owner:   ownerlaunch.Owner{SessionID: peerRole.Child},
	}
	plan := snajpagentResumeTeamPlan{launches: []supervisor.WorkerLaunchProjection{peer}, cuts: []string{"sealed-peer-cut"}}
	cohort, err := plan.build(SnajpagentArchiveRecord{Cohort: &SnajpagentArchiveCohort{
		Members: []SnajpagentArchiveMemberSeal{{Startup: startup}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	member := cohort.Members[0]
	if !member.Request.Fork.IsZero() || !member.Request.ForkRole.IsZero() ||
		member.Request.SessionID != peerRole.Child || member.Request.Action != supervisor.WorkerResume ||
		member.Startup == nil || *member.Startup != startup || member.FirstInput != (sessionview.Receipt{}) {
		t.Fatal("linked peer resume changed Startup or retained seed data")
	}
}

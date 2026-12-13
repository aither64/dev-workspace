//go:build linux

package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentArchiveIRCRequiresOriginalClaimAndCompletedRosterPrefix(t *testing.T) {
	workspace := t.TempDir()
	ref := agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-13-example", Incarnation: strings.Repeat("a", 64)}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32), PID: 50, StartTicks: 99,
		BootID: "11111111-1111-4111-8111-111111111111"}
	caller := teamruntime.SnajpagentTeamCaller{Session: ref, Member: "implementer0", Incarnation: strings.Repeat("b", 64),
		Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}}
	const generation = "22222222-2222-4222-8222-222222222222"
	roster := teamruntime.SnajpagentRoster{Workspace: workspace, Revision: 4, Members: []teamruntime.SnajpagentRosterMember{
		{Selection: teamruntime.MemberSpec{Address: caller.Member}, Ready: &teamruntime.SnajpagentRosterReady{RosterRevision: 2}},
		{Selection: teamruntime.MemberSpec{Address: "implementer1"}, PriorRosterRevision: 2, Ready: &teamruntime.SnajpagentRosterReady{RosterRevision: 4}},
	}}
	id := strings.Repeat("c", 32)
	digest := inputdelivery.ManagedTextSHA256("disposable text")
	row := inputdelivery.ManagedAttempt{Schema: 1, Key: snajpagentIRCKey(caller, id), InputIssued: true,
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: id},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedIRC, Caller: caller.Member, Target: owner.SessionID,
			Incarnation: caller.Incarnation, BindingRevision: 5, Selection: strings.Repeat("d", 64), ControllerGeneration: 7,
			Operation: id, Wire: digest, TextSHA256: digest, Detail: snajpagentIRCDetail(owner, teamruntime.SnajpagentIRCGrant{Generation: generation})},
		InputProof: inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, RequestID: id, Sequence: 5,
			Event: "irc_event_v2", Detail: json.RawMessage(`{"schema":1}`)}}
	initial := strings.Repeat("e", 32)
	if !archiveIRCIntentMatches(row, roster, caller, owner, initial) {
		t.Fatal("an accepted historical outcome at the original complete roster prefix was held")
	}
	for _, change := range []func(*inputdelivery.ManagedAttempt){
		func(r *inputdelivery.ManagedAttempt) { r.Intent.BindingRevision = 6 },
		func(r *inputdelivery.ManagedAttempt) { r.Intent.ControllerGeneration = 0 },
		func(r *inputdelivery.ManagedAttempt) { r.Intent.Wire = strings.Repeat("f", 64) },
		func(r *inputdelivery.ManagedAttempt) { r.InputProof.Event = "input_received" },
		func(r *inputdelivery.ManagedAttempt) { r.InputProof.RequestID = initial },
	} {
		altered := row
		change(&altered)
		if archiveIRCIntentMatches(altered, roster, caller, owner, initial) {
			t.Fatal("a changed historical outcome was accepted")
		}
	}
	wrongOwner := owner
	wrongOwner.StartTicks++
	if archiveIRCIntentMatches(row, roster, caller, wrongOwner, initial) || archiveIRCIntentMatches(row, roster, caller, owner, id) {
		t.Fatal("the row redirected to another process or collided with initial input")
	}
}

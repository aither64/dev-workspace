//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentTeamOperatorRequiresIndependentTransport(t *testing.T) {
	binding := session.BackendBinding{Backend: "snajpagent", Workspace: t.TempDir(), Slug: "2026-12-13-team",
		State: "ready", Revision: 3, SessionIncarnation: "session", CreationReceiptID: "receipt",
		Conversations: []session.BackendConversation{{Address: "lead", State: "ready", Incarnation: "lead", NativeID: "native"}}}
	scope := SnajpagentTeamScopeKey(binding)
	if scope == "" {
		t.Fatal("original ready lead did not produce scope")
	}
	binding.Revision++
	binding.Conversations = append(binding.Conversations, session.BackendConversation{Address: "implementer0", State: "creating"})
	if SnajpagentTeamScopeKey(binding) != scope {
		t.Fatal("a member reservation rotated the original lead scope")
	}
	binding.CreationReceiptID = "replacement"
	if SnajpagentTeamScopeKey(binding) == scope {
		t.Fatal("a replacement reused the original lead scope")
	}

	type requestIdentity struct{}
	original := context.WithValue(t.Context(), requestIdentity{}, true)
	r := httptest.NewRequestWithContext(original, http.MethodPost, "https://workspace.example/api/sessions/2026-12-13-team/team", nil)
	r.Header.Set("Origin", "https://workspace.example")
	r.Header.Set(SnajpagentTeamScopeHeader, scope)
	s := &Server{config: Config{SnajpagentNew: &SnajpagentNewServices{CheckTeam: func(context.Context) error { return nil }}}}
	if s.checkSnajpagentTeamOperator(t.Context(), r) == nil {
		t.Fatal("package compatibility and caller headers granted operator admission")
	}
	withdrawn := errors.New("fixture transport authority withdrawn")
	s.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error {
		if ctx.Value(requestIdentity{}) != true {
			t.Fatal("operator check did not receive the original request")
		}
		return withdrawn
	}
	if !errors.Is(s.checkSnajpagentTeamOperator(t.Context(), r), withdrawn) {
		t.Fatal("transport withdrawal did not hold the action")
	}
}

func TestSnajpagentIRCGrantRequiresBothCurrentOwners(t *testing.T) {
	lead := sessionlaunch.LeadCustody{Owner: ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32)}}
	member := teamruntime.SnajpagentReadyMember{
		Caller:    teamruntime.SnajpagentTeamCaller{Member: "implementer0", Incarnation: strings.Repeat("a", 64)},
		WorkerRef: supervisor.WorkerRequestRef{AddID: "12345678-1234-4234-8234-123456789012"},
		Worker: supervisor.WorkerReceipt{Owner: ownerlaunch.Owner{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32)},
			PreviousOwner: ownerlaunch.Owner{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("5", 32)}},
	}
	grant := teamruntime.SnajpagentIRCGrant{LeadSession: lead.Owner.SessionID, LeadInstance: lead.Owner.InstanceID,
		Member: member.Caller.Member, MemberIncarnation: member.Caller.Incarnation, AddID: member.WorkerRef.AddID,
		MemberSession: member.Worker.Owner.SessionID, MemberInstance: member.Worker.Owner.InstanceID}
	if !matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("the current pair did not match")
	}
	grant.MemberInstance = member.Worker.PreviousOwner.InstanceID
	if matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("a mixed current and original pair matched")
	}
	grant.MemberInstance, grant.LeadInstance = member.Worker.Owner.InstanceID, strings.Repeat("6", 32)
	if matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("a replaced lead matched")
	}
}

func TestSnajpagentMemberHistoryScopeRotatesAcrossArchiveAndResume(t *testing.T) {
	s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{}}
	member := teamruntime.SnajpagentRosterMember{AddID: "12345678-1234-4234-8234-123456789012", Incarnation: strings.Repeat("a", 64),
		Ready: &teamruntime.SnajpagentRosterReady{SessionID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32)}}
	roster := &teamruntime.SnajpagentRoster{Workspace: t.TempDir(), Slug: "2026-12-13-example", RootCreationID: strings.Repeat("d", 64), Revision: 2}
	active := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("1", 32))
	archived := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("2", 64))
	resumed := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("3", 32))
	if active == "" || archived == "" || resumed == "" || active == archived || active == resumed || archived == resumed {
		t.Fatal("a replaced custody reused a protected member scope")
	}
}

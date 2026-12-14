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
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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

func TestSnajpagentMemberActivitySamplesAfterSelectedProof(t *testing.T) {
	for _, mode := range []string{"delayed proof", "caller cancelled", "proof withdrawn"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), snajpagentTeamReadTimeout)
			defer cancel()
			owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			proof := teamruntime.SnajpagentReadyMember{
				Caller: teamruntime.SnajpagentTeamCaller{Member: "implementer0"},
				Worker: supervisor.WorkerReceipt{Owner: owner},
			}
			verified, sampled := 0, 0
			err := withSnajpagentMemberActivitySample(ctx, func(parent context.Context) (teamruntime.SnajpagentReadyMember, error) {
				verified++
				switch mode {
				case "caller cancelled":
					cancel()
				case "proof withdrawn":
					return proof, teamruntime.ErrSnajpagentTeamHeld
				default:
					return proof, delayProtectedHostInspect(parent)
				}
				return proof, nil
			}, func(native context.Context, selected teamruntime.SnajpagentReadyMember) error {
				sampled++
				parentDeadline, _ := ctx.Deadline()
				deadline, ok := native.Deadline()
				if !ok || !deadline.Before(parentDeadline) || selected.Caller.Member != proof.Caller.Member || selected.Worker.Owner != owner {
					t.Fatal("native selected member escaped the Team proof or its shorter sample budget")
				}
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
						return err
					}
					if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
						"seq": 2, "end": 200, "sha256": planDigest("member-cut"), "schema": 4,
						"active": false, "managed_new_off_v1": 1,
						"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
					}}); err != nil {
						return err
					}
					return w.closed()
				})
				defer awaitInitialInputPeer(t, done)
				client, err := sessionview.Dial(native, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
				if err != nil {
					return err
				}
				defer client.Close()
				recheck := func(ctx context.Context) error { return ctx.Err() }
				snapshot, _, err := readSnajpagentMemberActivity(native, client, recheck, "", "", selected.Worker.Owner, "", "selected-member-scope")
				if err != nil || snapshot.ThreadID != "selected-member-scope" || snapshot.CurrentState != "idle" {
					t.Fatalf("read selected-member activity = %+v, %v", snapshot, err)
				}
				return recheck(native)
			})
			if mode == "delayed proof" {
				if err != nil || verified != 1 || sampled != 1 {
					t.Fatalf("delayed selected proof = %v, proof calls %d, native samples %d", err, verified, sampled)
				}
			} else if err == nil || verified != 1 || sampled != 0 {
				t.Fatalf("failed selected proof = %v, proof calls %d, native samples %d", err, verified, sampled)
			}
		})
	}
}

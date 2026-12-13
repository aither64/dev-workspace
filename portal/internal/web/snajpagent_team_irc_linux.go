//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func (s *Server) setSnajpagentIRC(ctx context.Context, w http.ResponseWriter, config SnajpagentTeamConfig, request teamRequestBody) (resultErr error) {
	enable := request.Action == "irc-enable"
	if enable != request.ConfirmIRC || !queueClientMessageIDPattern.MatchString(request.MessageID) || request.Address == "" || request.Role != "" ||
		request.Preset != "" || request.To != "" || request.From != "" || request.Message != "" ||
		request.modelProvided || request.effortProvided {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	op, err := OpenSnajpagentTeamScope(ctx, config, enable, true, "", nil)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, op.Close(ctx)) }()
	if op.Roster == nil || !op.Custody.Spec.Worker.IRCControl {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if enable {
		for _, member := range op.Roster.Members {
			if member.Ready == nil {
				return teamruntime.ErrSnajpagentTeamHeld
			}
		}
	}
	host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	lead := op.Custody
	member, exists := op.member(request.Address)
	if !exists || member.Ready == nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return err
	}
	proof, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member)
	if err != nil {
		return err
	}
	executable := filepath.Join(config.PackageRoot, "bin", "snajpagent")
	memberView, memberPeer, err := ownerlaunch.ConnectView(ctx, proof.Caller.Identity.Directory, executable, proof.Worker.Owner, lead.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer memberView.Close()
	check := func(ctx context.Context) error { return errors.Join(op.Check(ctx), memberPeer(ctx)) }
	var grant teamruntime.SnajpagentIRCGrant
	if enable {
		if op.Roster.IRC != nil && op.Roster.IRC.State != "revoked" {
			grant = *op.Roster.IRC
			if grant.State != "enabled" || grant.Member != request.Address || grant.Generation != request.MessageID {
				return teamruntime.ErrSnajpagentTeamConflict
			}
		} else {
			grant = teamruntime.SnajpagentIRCGrant{
				State: "enabled", Generation: request.MessageID, RosterRevision: op.Roster.Revision,
				Endpoint: "team/" + inputdelivery.Digest([]any{"same-team-irc", op.Roster.Scope(), op.Roster.RootCreationID})[:32],
				Member:   member.Selection.Address, MemberIncarnation: member.Incarnation, AddID: member.AddID,
				LeadSession: lead.Owner.SessionID, LeadInstance: lead.Owner.InstanceID,
				MemberSession: proof.Worker.Owner.SessionID, MemberInstance: proof.Worker.Owner.InstanceID,
			}
			updated, err := op.teams.WriteSnajpagentIRCGrant(ctx, *op.Roster, grant, check)
			if err != nil {
				return err
			}
			op.Roster = &updated
		}
	} else {
		if op.Roster.IRC == nil || op.Roster.IRC.Member != request.Address || op.Roster.IRC.Generation != request.MessageID {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		grant = *op.Roster.IRC
		if grant.State == "revoked" {
			s.writeJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
			return nil
		}
		if grant.State == "enabled" {
			grant.State = "closing"
			updated, err := op.teams.WriteSnajpagentIRCGrant(ctx, *op.Roster, grant, op.Check)
			if err != nil {
				return err
			}
			op.Roster = &updated
		}
	}
	if err := op.Close(ctx); err != nil {
		return err
	}
	observed, err := OpenSnajpagentTeamScope(ctx, config, enable, false, "", nil)
	if err != nil {
		return err
	}
	defer observed.Close(ctx)
	if observed.Roster == nil || observed.Roster.IRC == nil || *observed.Roster.IRC != grant {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, observed.Custody)
	if err != nil {
		return err
	}
	operation, expected := "irc-release", "released"
	if enable {
		operation, expected = "irc-activate", "attached"
	}
	reply, err := host.ExchangeIRC(ctx, fresh, ready, observed.Custody.Spec.WorkspaceUID, supervisor.IRCWireRequest{
		Version: 1, Operation: operation, Host: ready.WorkerHost(), Member: grant.Member, Generation: grant.Generation,
	})
	if err != nil || reply.Outcome != expected || observed.Check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if enable {
		s.writeJSON(w, http.StatusOK, map[string]string{"state": "attached", "generation": grant.Generation})
		_ = http.NewResponseController(w).Flush()
		return nil
	}
	if err := observed.Close(ctx); err != nil {
		return err
	}
	final, err := OpenSnajpagentTeamScope(ctx, config, false, true, "", nil)
	if err != nil {
		return err
	}
	defer final.Close(ctx)
	if final.Roster == nil || final.Roster.IRC == nil || *final.Roster.IRC != grant {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	grant.State = "revoked"
	if _, err := final.teams.WriteSnajpagentIRCGrant(ctx, *final.Roster, grant, final.Check); err != nil {
		return err
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
	_ = http.NewResponseController(w).Flush()
	return nil
}

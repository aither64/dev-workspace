//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
	observed, err := OpenSnajpagentTeamScope(ctx, config, enable, false, "", nil)
	if err != nil {
		return err
	}
	defer func() {
		if observed != nil {
			resultErr = errors.Join(resultErr, observed.Close(ctx))
		}
	}()
	if observed.Roster == nil || !observed.Custody.Spec.Worker.IRCControl ||
		observed.Custody.Spec.Worker.HostContextSHA256 != "" ||
		enable && !snajpagentFixedIRCWorker(observed.Custody.Spec.Worker) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if enable {
		for _, member := range observed.Roster.Members {
			if member.Ready == nil {
				return teamruntime.ErrSnajpagentTeamHeld
			}
		}
	}
	lead, prior := observed.Custody, *observed.Roster
	member, exists := observed.member(request.Address)
	if !exists || member.Ready == nil || observed.Check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if !enable {
		if prior.IRC == nil || prior.IRC.Member != request.Address || prior.IRC.Generation != request.MessageID {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		if prior.IRC.State == "revoked" {
			s.publishSnajpagentTeamJSON(ctx, w, map[string]string{"state": "revoked"})
			return nil
		}
	}
	helper := s.config.SnajpagentNew.HostHelper
	proof, err := observed.VerifyReadyMember(ctx, member.Selection.Address, helper)
	if err != nil {
		return err
	}
	leadView, memberView, peers, closePeers, err := openSnajpagentIRCPeers(ctx, observed, proof)
	if err != nil {
		return err
	}
	defer closePeers()
	if enable && !snajpagentIRCPrivatePair(leadView, memberView) || peers(ctx) != nil || observed.Check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if err := observed.Close(ctx); err != nil {
		return err
	}
	op, err := OpenSnajpagentTeamScope(ctx, config, enable, true, "", nil)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, op.Close(ctx)) }()
	if op.Roster == nil || !reflect.DeepEqual(*op.Roster, prior) || !reflect.DeepEqual(op.Custody, lead) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	check := func(ctx context.Context) error {
		return errors.Join(op.Check(ctx), peers(ctx), checkSnajpagentIRCMember(ctx, op, member, proof))
	}
	if err := check(ctx); err != nil {
		return err
	}
	var grant teamruntime.SnajpagentIRCGrant
	if enable && (prior.IRC == nil || prior.IRC.State == "revoked") {
		grant = teamruntime.SnajpagentIRCGrant{State: "enabled", Generation: request.MessageID, RosterRevision: prior.Revision,
			Endpoint: snajpagentTeamIRCEndpoint(prior),
			Member:   member.Selection.Address, MemberIncarnation: member.Incarnation, AddID: member.AddID,
			LeadSession: lead.Owner.SessionID, LeadInstance: lead.Owner.InstanceID,
			MemberSession: proof.Worker.Owner.SessionID, MemberInstance: proof.Worker.Owner.InstanceID}
		if _, err := op.teams.WriteSnajpagentIRCGrant(ctx, prior, grant, check); err != nil {
			return err
		}
	} else {
		grant = *prior.IRC
		if grant.Member != request.Address || grant.Generation != request.MessageID || !matchesSnajpagentIRCGrant(grant, lead, proof) ||
			enable && grant.State != "enabled" {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		if !enable && grant.State == "enabled" {
			grant.State = "closing"
			if _, err := op.teams.WriteSnajpagentIRCGrant(ctx, prior, grant, check); err != nil {
				return err
			}
		}
	}
	if err := op.Close(ctx); err != nil {
		return err
	}
	observed, err = OpenSnajpagentTeamScope(ctx, config, enable, false, "", nil)
	if err != nil {
		return err
	}
	if observed.Roster == nil || observed.Roster.IRC == nil || *observed.Roster.IRC != grant ||
		!reflect.DeepEqual(observed.Custody, lead) || peers(ctx) != nil || checkSnajpagentIRCMember(ctx, observed, member, proof) != nil {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	host, err := hostcontroller.New(config.HostStateRoot, helper)
	if err != nil {
		return err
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
	if err != nil || reply.Outcome != expected || peers(ctx) != nil || observed.Check(ctx) != nil {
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
	if final.Roster == nil || final.Roster.IRC == nil || *final.Roster.IRC != grant || !reflect.DeepEqual(final.Custody, lead) {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	grant.State = "revoked"
	if _, err := final.teams.WriteSnajpagentIRCGrant(ctx, *final.Roster, grant, func(ctx context.Context) error {
		return errors.Join(final.Check(ctx), peers(ctx), checkSnajpagentIRCMember(ctx, final, member, proof))
	}); err != nil {
		return err
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
	_ = http.NewResponseController(w).Flush()
	return nil
}

func snajpagentFixedIRCWorker(worker supervisor.WorkerRequest) bool {
	return worker.IRCControl && !worker.AllowPrimarySelection && worker.Fork.IsZero()
}

func snajpagentTeamIRCEndpoint(roster teamruntime.SnajpagentRoster) string {
	return "team/" + inputdelivery.Digest([]any{"same-team-irc", roster.Scope(), roster.RootCreationID})[:32]
}

func snajpagentIRCPrivatePair(lead, member *sessionview.Client) bool {
	return lead.SupportsPrivateIRC() && member.SupportsPrivateIRC()
}

func matchesSnajpagentIRCGrant(grant teamruntime.SnajpagentIRCGrant, lead sessionlaunch.LeadCustody,
	member teamruntime.SnajpagentReadyMember,
) bool {
	return grant.LeadSession == lead.Owner.SessionID && grant.LeadInstance == lead.Owner.InstanceID &&
		grant.Member == member.Caller.Member && grant.MemberIncarnation == member.Caller.Incarnation &&
		grant.AddID == member.WorkerRef.AddID && grant.MemberSession == member.Worker.Owner.SessionID &&
		grant.MemberInstance == member.Worker.Owner.InstanceID
}

func checkSnajpagentIRCMember(ctx context.Context, op *SnajpagentTeamScope, member teamruntime.SnajpagentRosterMember,
	want teamruntime.SnajpagentReadyMember,
) error {
	store, err := op.Delivery(ctx)
	if err != nil {
		return err
	}
	got, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody)
	if err != nil || got != want {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return ctx.Err()
}

func openSnajpagentIRCPeers(ctx context.Context, op *SnajpagentTeamScope, member teamruntime.SnajpagentReadyMember) (
	*sessionview.Client, *sessionview.Client, func(context.Context) error, func(), error,
) {
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	group := op.Custody.Supervisor.ControlGroup
	lead, leadPeer, err := ownerlaunch.ConnectView(ctx, op.leadCaller().Identity.Directory, executable, op.Custody.Owner, group)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	worker, workerPeer, err := ownerlaunch.ConnectView(ctx, member.Caller.Identity.Directory, executable, member.Worker.Owner, group)
	if err != nil {
		lead.Close()
		return nil, nil, nil, nil, err
	}
	return lead, worker, func(ctx context.Context) error { return errors.Join(leadPeer(ctx), workerPeer(ctx)) },
		func() { lead.Close(); worker.Close() }, nil
}

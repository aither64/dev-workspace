//go:build linux

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func (s *Server) snajpagentIRCAction(ctx context.Context, w http.ResponseWriter, config SnajpagentTeamConfig, request teamRequestBody) error {
	send := request.Action == "irc-send"
	read := request.Action == "irc-read"
	lookup := request.Action == "irc-lookup"
	if !send && !read && !lookup && request.Action != "irc-status" || request.IRC == nil ||
		request.From != "" || request.Role != "" || request.To != "" || request.Preset != "" ||
		request.modelProvided || request.effortProvided || request.ConfirmIRC || (!send && request.Message != "") {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	op, err := OpenSnajpagentTeamScope(ctx, config, send, false, "", nil)
	if err != nil {
		return err
	}
	defer op.Close(ctx)
	if op.Roster == nil || op.Roster.IRC == nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	grant := *op.Roster.IRC
	if grant.Generation != request.IRC.Generation || grant.State != "enabled" && !lookup ||
		(request.Address != "lead" && request.Address != grant.Member) {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	caller, owner := op.leadCaller(), op.Custody.Owner
	if owner.SessionID != grant.LeadSession || owner.InstanceID != grant.LeadInstance {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	group := op.Custody.Supervisor.ControlGroup
	executable := filepath.Join(config.PackageRoot, "bin", "snajpagent")
	var client *sessionview.Client
	var checkPeer func(context.Context) error
	if !lookup || request.Address != "lead" {
		member, err := op.VerifyReadyMember(ctx, grant.Member, s.config.SnajpagentNew.HostHelper)
		if err != nil || !matchesSnajpagentIRCGrant(grant, op.Custody, member) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		leadView, memberView, peers, closePeers, err := openSnajpagentIRCPeers(ctx, op, member)
		if err != nil {
			return err
		}
		defer closePeers()
		client, checkPeer = leadView, peers
		if request.Address != "lead" {
			caller, owner, client = member.Caller, member.Worker.Owner, memberView
		}
	} else {
		host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
		if err != nil {
			return err
		}
		group, err := verifySnajpagentHistoryOwner(ctx, host, op.Custody)
		if err != nil {
			return err
		}
		client, checkPeer, err = ownerlaunch.ConnectView(ctx, caller.Identity.Directory, executable, owner, group)
		if err != nil {
			return err
		}
		defer client.Close()
	}
	if send || lookup {
		release, err := op.teams.LockConversation(ctx, caller.Session.Slug, caller.Session.Incarnation+"/"+caller.Incarnation)
		if err != nil {
			return err
		}
		defer release()
	}

	check := func(ctx context.Context) error { return errors.Join(op.Check(ctx), checkPeer(ctx)) }
	if lookup {
		status, err := lookupSnajpagentIRC(ctx, op, caller, owner, client, request.MessageID, grant, check)
		if err != nil {
			return err
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]string{"state": status})
		return nil
	}
	state, err := client.NextState(ctx)
	if err != nil {
		return err
	}
	routes, err := client.IRCRoutes(ctx, grant.Endpoint)
	if err != nil {
		return err
	}
	type routeView struct {
		Token     string `json:"token"`
		Identity  string `json:"identity"`
		Room      string `json:"room,omitempty"`
		Peer      string `json:"peer,omitempty"`
		Connected bool   `json:"connected"`
		CanSend   bool   `json:"canSend"`
	}
	public := make([]routeView, 0, len(routes))
	var selected sessionview.IRCObservation
	for _, route := range routes {
		if route.Route.Room == "" && route.Route.Peer == "" {
			continue
		}
		// Freeze only the designated room or current Team's other local
		// identity. A native route object alone confers no cross-peer right.
		if route.Route.Room != "" && route.Route.Room != "#team" ||
			route.Route.Peer != "" && !snajpagentTeamIRCPeer(route.Route.Peer, request.Address, op.Roster.LeadIncarnation, grant.MemberIncarnation) {
			continue
		}
		token := s.signedSnajpagentIRC([]any{caller.Session, caller.Incarnation, caller.Owner, grant.Generation, route.Route})
		if token == request.IRC.Route {
			selected = route
		}
		canSend := route.Connected && route.Route.Identity == "operator" && (route.Route.Room == "" || route.Joined) &&
			s.snajpagentGatewayTurns() == GatewayTurnsWrite
		public = append(public, routeView{token, route.Route.Identity, route.Route.Room, route.Route.Peer, route.Connected, canSend})
	}
	watermark := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	boundary := s.signedSnajpagentIRC([]any{caller.Owner, grant.Generation, watermark})
	if !read && !send {
		if err := check(ctx); err != nil {
			return err
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"routes": public, "boundary": boundary})
		return nil
	}
	if selected.Route == (sessionview.IRCRoute{}) || request.IRC.Boundary != boundary {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if read {
		pin, err := ownerlaunch.PinJournal(ctx, caller.Identity.Directory, executable, owner, group)
		if err != nil {
			return err
		}
		defer pin.Close()
		snapshot, err := pin.Snapshot()
		if err != nil || snapshot.Sequence != watermark.Sequence || snapshot.End != watermark.End || snapshot.SHA256 != watermark.SHA256 {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		page, err := client.ReadIRC(ctx, selected, watermark, request.IRC.Before)
		if err != nil || check(ctx) != nil || pin.Recheck(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"rows": page.Rows, "before": page.NextBefore,
			"more": page.More, "streamReset": page.StreamReset, "boundary": boundary})
		return nil
	}
	outcome, err := s.submitSnajpagentIRC(ctx, op, caller, owner, client, selected, request, grant, check)
	if err != nil {
		return err
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]string{"state": outcome})
	return nil
}

func snajpagentTeamIRCPeer(nick, address, lead, member string) bool {
	if address == "lead" {
		return nick == "agent_"+member[:16] || nick == "operator_"+member[:16]
	}
	return nick == "agent_"+lead[:16] || nick == "operator_"+lead[:16]
}

func (s *Server) signedSnajpagentIRC(value any) string {
	data, _ := json.Marshal(value)
	key := s.snajpagentHistory.key
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("team-irc-v1\x00"))
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func snajpagentIRCKey(caller teamruntime.SnajpagentTeamCaller, id string) inputdelivery.ManagedKey {
	return inputdelivery.ManagedKey{Kind: inputdelivery.ManagedIRC, Session: caller.Session, Member: caller.Member,
		Conversation: caller.Owner.SessionID, ExternalID: id}
}

func lookupSnajpagentIRC(ctx context.Context, op *SnajpagentTeamScope, caller teamruntime.SnajpagentTeamCaller, owner ownerlaunch.Owner,
	client *sessionview.Client, id string, grant teamruntime.SnajpagentIRCGrant, check func(context.Context) error,
) (string, error) {
	store, err := op.Delivery(ctx)
	if err != nil {
		return "unknown", err
	}
	row, err := store.Load(ctx, snajpagentIRCKey(caller, id))
	if err != nil || !row.InputIssued || row.Claim == nil || row.Claim.InstanceID != owner.InstanceID ||
		row.Intent.Incarnation != caller.Incarnation || string(row.Intent.Detail) != string(snajpagentIRCDetail(owner, grant)) {
		return "unknown", nil
	}
	switch row.InputProof.State {
	case inputdelivery.ManagedProofAccepted:
		return "accepted", check(ctx)
	case inputdelivery.ManagedProofRefused:
		return "refused", check(ctx)
	}
	receipt, err := client.LookupReceipt(ctx, row.Claim.RequestID)
	if err != nil || receipt.Status != sessionview.Committed || receipt.Event != "irc_event_v2" || receipt.Sequence == 0 {
		return "unknown", check(ctx)
	}
	resolved := row
	resolved.InputProof = inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, RequestID: row.Claim.RequestID,
		Event: receipt.Event, Sequence: receipt.Sequence, Detail: json.RawMessage(`{"schema":1}`)}
	won, err := store.CAS(ctx, &row, resolved, func(ctx context.Context, next inputdelivery.ManagedAttempt) error {
		if next.Key != row.Key {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		return check(ctx)
	})
	if err != nil || !won {
		return "unknown", err
	}
	return "accepted", check(ctx)
}

func (s *Server) submitSnajpagentIRC(ctx context.Context, op *SnajpagentTeamScope, caller teamruntime.SnajpagentTeamCaller,
	owner ownerlaunch.Owner, client *sessionview.Client, route sessionview.IRCObservation, request teamRequestBody,
	grant teamruntime.SnajpagentIRCGrant, check func(context.Context) error,
) (string, error) {
	if !snajpagentNativeID.MatchString(request.MessageID) || !validCreationRequestText(request.Message, 20_000) ||
		route.Route.Identity != "operator" || !route.Connected || route.Route.Room != "" && !route.Joined {
		return "refused", teamruntime.ErrSnajpagentTeamPolicy
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return "unknown", err
	}
	key := snajpagentIRCKey(caller, request.MessageID)
	digest := inputdelivery.ManagedTextSHA256(request.Message)
	selection := inputdelivery.Digest([]any{grant.Generation, route.Route, digest})
	previous, err := store.Load(ctx, key)
	if err == nil {
		if previous.Intent.Selection != selection || previous.Intent.TextSHA256 != digest {
			return "unknown", teamruntime.ErrSnajpagentTeamConflict
		}
		return lookupSnajpagentIRC(ctx, op, caller, owner, client, request.MessageID, grant, check)
	}
	if !errors.Is(err, inputdelivery.ErrNotFound) {
		return "unknown", err
	}
	inputID := op.Custody.Input.RequestID
	if caller.Member != "lead" {
		member, exists := op.member(caller.Member)
		if !exists || member.Ready == nil {
			return "refused", teamruntime.ErrSnajpagentTeamHeld
		}
		inputID = member.Ready.InputID
	}
	if request.MessageID == inputID {
		return "refused", teamruntime.ErrSnajpagentTeamConflict
	}
	prior, err := client.LookupReceipt(ctx, request.MessageID)
	if err != nil || prior.Status != sessionview.Unknown || check(ctx) != nil {
		return "refused", teamruntime.ErrSnajpagentTeamConflict
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return "unknown", err
	}
	row := inputdelivery.ManagedAttempt{Schema: 1, Key: key, Claim: &inputdelivery.ManagedClaim{
		SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: request.MessageID},
		Intent: inputdelivery.ManagedIntent{Caller: caller.Member, Target: owner.SessionID, Incarnation: caller.Incarnation,
			BindingRevision: op.Custody.Binding.Revision, Selection: selection,
			Operation: request.MessageID, Mode: inputdelivery.ManagedIRC, Wire: digest,
			ControllerGeneration: controller.Generation, TextSHA256: digest, Detail: snajpagentIRCDetail(owner, grant)}}
	save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) error {
		if err := check(ctx); err != nil {
			return err
		}
		won, err := store.CAS(ctx, prior, next, func(ctx context.Context, attempt inputdelivery.ManagedAttempt) error {
			if attempt.Key != key {
				return teamruntime.ErrSnajpagentTeamConflict
			}
			return ctx.Err()
		})
		if err == nil && !won {
			return inputdelivery.ErrConflict
		}
		return err
	}
	if err := save(nil, row); err != nil {
		return "unknown", err
	}
	issued := row
	issued.InputIssued = true
	if err := save(&row, issued); err != nil {
		return "unknown", err
	}
	receipt, err := client.SubmitIRC(ctx, controller, route, request.MessageID, request.Message, check)
	if err != nil {
		return "unknown", nil
	}
	proof := inputdelivery.ManagedInputProof{RequestID: request.MessageID, Detail: json.RawMessage(`{"schema":1}`)}
	switch receipt.Status {
	case sessionview.Committed:
		proof.State, proof.Event, proof.Sequence = inputdelivery.ManagedProofAccepted, "irc_event_v2", receipt.Sequence
	case sessionview.Rejected, sessionview.Discarded:
		proof.State = inputdelivery.ManagedProofRefused
	default:
		return "unknown", nil
	}
	settled := issued
	settled.InputProof = proof
	if err := save(&issued, settled); err != nil {
		return "unknown", err
	}
	return string(proof.State), check(ctx)
}

func snajpagentIRCDetail(owner ownerlaunch.Owner, grant teamruntime.SnajpagentIRCGrant) []byte {
	value, _ := json.Marshal(map[string]any{"boot": owner.BootID, "generation": grant.Generation, "pid": owner.PID, "schema": 1, "start": owner.StartTicks})
	return value
}

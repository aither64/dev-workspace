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
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentIRCRouteView struct {
	Token     string `json:"token"`
	Key       string `json:"key,omitempty"`
	Identity  string `json:"identity"`
	Room      string `json:"room,omitempty"`
	Peer      string `json:"peer,omitempty"`
	Connected bool   `json:"connected"`
	CanSend   bool   `json:"canSend"`
}

func (s *Server) snajpagentIRCAction(ctx context.Context, w http.ResponseWriter, config SnajpagentTeamConfig, request teamRequestBody,
	handle string,
) (resultErr error) {
	send := request.Action == "irc-send"
	read := request.Action == "irc-read"
	lookup := request.Action == "irc-lookup"
	if !send && !read && !lookup && request.Action != "irc-status" || request.IRC == nil ||
		request.From != "" || request.Role != "" || request.To != "" || request.Preset != "" ||
		request.modelProvided || request.effortProvided || request.ConfirmIRC || (!send && request.Message != "") {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	if request.IRC.Retained {
		if handle != "" || send || lookup || request.IRC.Generation != "" || request.MessageID != "" ||
			(!read && (request.IRC.Route != "" || request.IRC.Boundary != "" || request.IRC.Before != 0)) {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		return s.snajpagentRetainedIRC(ctx, w, config, request)
	}
	var stage string
	if read && request.MessageID == "" && request.Address == "lead" && snajpagentNativeID.MatchString(request.IRC.Generation) {
		stage = "team_scope"
		start := time.Now()
		// The step's deferred cleanup cancels its own context before this
		// runs. Keep the caller context, which still records real cancellation.
		defer func(caller context.Context) {
			s.logSnajpagentRoomRead(caller, stage, time.Since(start), resultErr)
		}(ctx)
	}
	config.roomOperator = true
	op, err := OpenSnajpagentTeamScope(ctx, config, send, false, "", nil)
	if err != nil {
		return err
	}
	defer op.Close(ctx)
	if op.Roster == nil || !lookup && !snajpagentFixedIRCWorker(op.Custody.Spec.Worker) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	automatic := op.Custody.Spec.Worker.HostContextSHA256 != ""
	if handle != "" && (!automatic || !read || request.Address != "lead" || request.MessageID != "") {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	if !automatic {
		stage = ""
	}
	step := func(next string) {
		if stage != "" {
			stage = next
		}
	}
	step("room_authority")
	var grant teamruntime.SnajpagentIRCGrant
	if automatic {
		room := op.Roster.RoomIRC
		if room == nil || request.Address != "lead" || len(room.Owners) < 2 || room.Endpoint != snajpagentTeamIRCEndpoint(*op.Roster) ||
			room.SupervisorSHA256 != inputdelivery.Digest(op.Custody.Supervisor.WorkerHost()) ||
			room.Owners[0].WorkerSHA256 != inputdelivery.Digest(op.Custody.Worker) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		grant = teamruntime.SnajpagentIRCGrant{Generation: room.Generation, Endpoint: room.Endpoint, State: room.State,
			LeadSession: room.Owners[0].Session, LeadInstance: room.Owners[0].Instance}
		if send {
			if err := s.admitSnajpagentIRCRoomOperator(ctx, op, *room); err != nil {
				return err
			}
		}
	} else {
		if op.Roster.IRC == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		grant = *op.Roster.IRC
	}
	if grant.Generation != request.IRC.Generation || grant.State != "enabled" && !lookup ||
		(request.Address != "lead" && request.Address != grant.Member) {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	caller, owner := op.leadCaller(), op.Custody.Owner
	if owner.SessionID != grant.LeadSession || owner.InstanceID != grant.LeadInstance {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	group := op.Custody.Supervisor.ControlGroup
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	var readStep *snajpagentRoomReadStep
	if handle != "" {
		// A continuation can arrive while the prior response is finishing
		// publication. Wait for its live floor before taking a fresh pin.
		ctx, readStep, err = s.beginSnajpagentRoomReadStep(ctx, op, executable, *request.IRC, handle)
		if err != nil {
			return err
		}
		defer readStep.step.Discard()
		if lane := readStep.step.Lane(); lane != 0 && lane != history.ReadStepRoom {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		stopGrant := context.AfterFunc(readStep.grant.ctx, cancel)
		defer stopGrant()
	}
	var client *sessionview.Client
	var checkPeer func(context.Context) error
	var roomPin *ownerlaunch.ExactHistoryJournalPin
	if !automatic && (!lookup || request.Address != "lead") {
		member, err := op.VerifyReadyMember(ctx, grant.Member, s.config.SnajpagentNew.HostHelper)
		if err != nil || !matchesSnajpagentIRCGrant(grant, op.Custody, member) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		leadView, memberView, peers, closePeers, err := openSnajpagentIRCPeers(ctx, op, member)
		if err != nil {
			return err
		}
		defer closePeers()
		if !lookup && !snajpagentIRCPrivatePair(leadView, memberView) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		client, checkPeer = leadView, peers
		if request.Address != "lead" {
			caller, owner, client = member.Caller, member.Worker.Owner, memberView
		}
	} else {
		step("host_owner")
		host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
		if err != nil {
			return err
		}
		group, err := verifySnajpagentHistoryOwner(ctx, host, op.Custody)
		if err != nil {
			return err
		}
		step("native_view")
		if automatic && read && request.MessageID == "" {
			roomPin, client, checkPeer, err = ownerlaunch.ConnectRoomHistory(ctx, caller.Identity.Directory, executable, owner, group)
		} else {
			client, checkPeer, err = ownerlaunch.ConnectView(ctx, caller.Identity.Directory, executable, owner, group)
		}
		if err != nil {
			return err
		}
		defer client.Close()
		if roomPin != nil {
			defer roomPin.Close()
		}
		if automatic && !lookup && !client.SupportsPrivateIRC() {
			return teamruntime.ErrSnajpagentTeamHeld
		}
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
	var state sessionview.State
	if roomPin != nil {
		state = roomPin.State
	} else {
		state, err = client.NextState(ctx)
		if err != nil {
			return err
		}
	}
	if send && automatic && op.Custody.Spec.Worker.GoalPolicyV1 {
		receipt, err := op.fullGoalReceipt()
		if err != nil || s.checkSnajpagentLeadGoalPolicy(ctx, receipt, op.Custody, receipt.Request.AutomaticGoal, state) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
	}
	step("joined_route")
	routes, err := snajpagentLiveIRCRoutes(ctx, client, grant.Endpoint, op.Custody.Spec.Worker)
	if err != nil {
		return err
	}
	public := make([]snajpagentIRCRouteView, 0, len(routes))
	var selected sessionview.IRCObservation
	for _, route := range routes {
		if automatic && !isSnajpagentRoomOperatorRoute(route, grant.Endpoint) {
			continue
		}
		if route.Route.Room == "" && route.Route.Peer == "" {
			continue
		}
		// Freeze only the designated room or current Team's other local
		// identity. A native route object alone confers no cross-peer right.
		if route.Route.Room != "" && route.Route.Room != "#team" ||
			route.Route.Peer != "" && (route.Route.Identity != "operator" ||
				!snajpagentTeamIRCPeer(route.Route.Peer, request.Address, op.Roster.LeadIncarnation, grant.MemberIncarnation)) {
			continue
		}
		token := s.snajpagentIRCLiveRouteToken(caller, grant.Generation, route.Route)
		if token == request.IRC.Route {
			selected = route
		}
		canSend := route.Connected && route.Route.Identity == "operator" && (route.Route.Room == "" || route.Joined) &&
			s.snajpagentGatewayTurns() == GatewayTurnsWrite
		public = append(public, snajpagentIRCRouteView{Token: token, Identity: route.Route.Identity,
			Room: route.Route.Room, Peer: route.Route.Peer, Connected: route.Connected, CanSend: canSend})
	}
	if automatic && len(public) != 1 {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	watermark := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	boundary := s.signedSnajpagentIRC([]any{caller.Owner, grant.Generation, watermark})
	if !read && !send {
		if err := check(ctx); err != nil {
			return err
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"routes": public, "boundary": boundary}, check)
		return nil
	}
	if selected.Route == (sessionview.IRCRoute{}) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if readStep != nil && readStep.step.Lane() == history.ReadStepRoom {
		// A continuation is signed for its frozen cut. The current
		// watermark can advance while this same Room remains joined.
		if !s.validSnajpagentRoomContinuation(caller, grant.Generation, grant.Endpoint, selected, *request.IRC, readStep.step.Cut()) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return s.publishSnajpagentPublicRoom(ctx, w, op, roomPin, executable, selected,
			request.IRC.Boundary, request.IRC.Before, check, step, readStep)
	}
	if request.IRC.Boundary != boundary {
		if !automatic || !read || request.MessageID != "" || request.IRC.Before > watermark.Sequence {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return s.publishSnajpagentRoomBoundaryStale(ctx, w, request.IRC.Boundary, check)
	}
	if read {
		step("journal_pin")
		var recheckPin func(context.Context) error
		if roomPin != nil {
			recheckPin = func(ctx context.Context) error { return roomPin.RecheckRoomPrefix(ctx, selected) }
		} else if automatic {
			exactPin, err := ownerlaunch.PinExactHistoryJournal(ctx, caller.Identity.Directory, executable, owner, group, watermark)
			if err != nil {
				return err
			}
			defer exactPin.Close()
			recheckPin = exactPin.Recheck
		} else {
			pin, err := ownerlaunch.PinJournal(ctx, caller.Identity.Directory, executable, owner, group)
			if err != nil {
				return err
			}
			defer pin.Close()
			snapshot, err := pin.Snapshot()
			if err != nil || snapshot.Sequence != watermark.Sequence || snapshot.End != watermark.End || snapshot.SHA256 != watermark.SHA256 {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			recheckPin = pin.Recheck
		}
		// The new connection's native page can contain only joins.
		// Skip that read, but keep the same authority and prefix checks
		// so an intervening append still gives the browser a fresh boundary.
		var page sessionview.IRCPage
		publicRoom := op.journalRoom && roomPin != nil && readStep != nil && isSnajpagentRoomOperatorRoute(selected, grant.Endpoint)
		if !publicRoom {
			step("native_read")
			page, err = readSnajpagentIRCPage(ctx, request.IRC.Before, automatic, func(before uint64) (sessionview.IRCPage, error) {
				return client.ReadIRC(ctx, selected, watermark, before)
			})
			publicRoom = useSnajpagentPublicRoom(err, roomPin != nil, selected, grant.Endpoint)
			if err != nil && !publicRoom {
				return err
			}
		}
		step("publication_authority")
		if check(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		step("room_prefix")
		if err := recheckPin(ctx); err != nil {
			return s.snajpagentRoomReadResult(ctx, w, request.IRC.Boundary, check, err)
		}
		if publicRoom {
			return s.publishSnajpagentPublicRoom(ctx, w, op, roomPin, executable, selected, boundary, request.IRC.Before, check, step, readStep)
		}
		if roomPin != nil {
			roomPin.SetRoomTimestamps(ctx, page.Rows)
		}
		if readStep != nil {
			return s.publishSnajpagentRoomReadResult(ctx, w, readStep.grant, page, boundary, false, nil,
				func(ctx context.Context) error {
					return errors.Join(check(ctx), recheckPin(ctx), s.checkSnajpagentRoomStepReader(ctx, executable, readStep))
				})
		}
		s.publishSnajpagentTeamJSON(ctx, w, snajpagentLiveIRCPage(page, boundary, automatic),
			func(ctx context.Context) error { return errors.Join(check(ctx), recheckPin(ctx)) })
		return nil
	}
	outcome, err := s.submitSnajpagentIRC(ctx, op, caller, owner, client, selected, request, grant, check)
	if err != nil {
		return err
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]string{"state": outcome})
	return nil
}

// A native page spans journal events, including tool calls. Follow empty
// windows on the same connection and watermark. ReadIRC verifies each
// response, including strict cursor descent, before returning it.
func readSnajpagentIRCPage(ctx context.Context, before uint64, room bool, read func(uint64) (sessionview.IRCPage, error)) (sessionview.IRCPage, error) {
	// Leave time for publication and return a usable cursor even for a
	// long span without messages. Each native window covers up to 100 events.
	const maxPages = 8
	page, err := read(before)
	for n := 1; n < maxPages && room && err == nil && page.More && !page.StreamReset && len(page.Rows) == 0; n++ {
		if err := ctx.Err(); err != nil {
			return sessionview.IRCPage{}, err
		}
		next, readErr := read(page.NextBefore)
		if readErr == sessionview.ErrIRCHistoryUnavailable {
			// A temporary refusal after a valid page must not switch
			// readers. The caller still rechecks the owner and prefix.
			break
		}
		page, err = next, readErr
	}
	return page, err
}

func (s *Server) snajpagentIRCLiveRouteToken(caller teamruntime.SnajpagentTeamCaller, generation string, route sessionview.IRCRoute) string {
	return s.signedSnajpagentIRC([]any{caller.Session, caller.Incarnation, caller.Owner, generation, route})
}

func (s *Server) validSnajpagentRoomContinuation(caller teamruntime.SnajpagentTeamCaller, generation, endpoint string,
	route sessionview.IRCObservation, request teamIRCRequest, frozen history.Watermark,
) bool {
	return request.Generation == generation && request.Before <= frozen.Sequence &&
		isSnajpagentRoomOperatorRoute(route, endpoint) &&
		request.Route == s.snajpagentIRCLiveRouteToken(caller, generation, route.Route) &&
		request.Boundary == s.signedSnajpagentIRC([]any{caller.Owner, generation, sessionview.DirectWatermark(frozen)})
}

// Record only closed categories for a Room read that returned a hold.
func (s *Server) logSnajpagentRoomRead(ctx context.Context, stage string, elapsed time.Duration, err error) {
	if stage == "" || err == nil || s.config.Logger == nil {
		return
	}
	cause := errors.Join(ctx.Err(), err)
	category := "held"
	switch {
	case errors.Is(cause, context.DeadlineExceeded), errors.Is(cause, os.ErrDeadlineExceeded):
		category = "deadline"
	case errors.Is(cause, context.Canceled):
		return
	case errors.Is(cause, os.ErrPermission):
		category = "permission"
	case errors.Is(cause, os.ErrNotExist):
		category = "missing"
	case errors.Is(cause, history.ErrProtectedUnsupported):
		category = "unsupported_coverage"
	case errors.Is(cause, history.ErrProtectedCoverage):
		category = "contradicted_coverage"
	case errors.Is(cause, history.ErrHelperLimit):
		category = "reader_limit"
	case errors.Is(cause, history.ErrInvalidPage), errors.Is(cause, sessionview.ErrProtocol):
		category = "protocol"
	case errors.Is(cause, sessionview.ErrIRCHistoryUnavailable):
		category = "native_unavailable"
	}
	if takeDiagnosticLog(&s.readDiagnostics.lastRoomLog) {
		s.config.Logger.Printf("snajpagent_room_read stage=%s category=%s elapsed_ms=%d", stage, category, elapsed.Milliseconds())
	}
}

func (s *Server) snajpagentRoomReadResult(ctx context.Context, w http.ResponseWriter, supplied string, check func(context.Context) error, err error) error {
	if errors.Is(err, ownerlaunch.ErrRoomBoundaryAdvanced) {
		return s.publishSnajpagentRoomBoundaryStale(ctx, w, supplied, check)
	}
	return err
}

// The selected live route and authority must already be admitted. The opaque
// boundary's shape does not establish that it was previously issued.
func (s *Server) publishSnajpagentRoomBoundaryStale(ctx context.Context, w http.ResponseWriter, supplied string, check func(context.Context) error) error {
	if len(supplied) != sha256.Size*2 {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	decoded, err := hex.DecodeString(supplied)
	if err != nil || hex.EncodeToString(decoded) != supplied || check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	s.publishSnajpagentTeamJSONStatus(ctx, w, http.StatusConflict, map[string]string{
		"error": "Team roster is unavailable.", "code": "irc_boundary_stale",
	}, check)
	return nil
}

func snajpagentLiveIRCPage(page sessionview.IRCPage, boundary string, automatic bool) map[string]any {
	if automatic {
		// In the hosted room the stream echo carries the public chat.
		// Local send transitions remain visible as delivery status.
		for i := range page.Rows {
			row := &page.Rows[i]
			if (row.Kind != "message" && row.Kind != "notice") || row.Direction != "outgoing" ||
				row.SendID == "" || row.Stream != "" || row.Sequence != 0 {
				continue
			}
			switch row.State {
			case "pending", "written", "acknowledged", "failed", "uncertain":
				row.Kind, row.Nick, row.Text = "delivery", "", ""
			}
		}
	}
	return map[string]any{"rows": page.Rows, "before": page.NextBefore,
		"more": page.More, "streamReset": page.StreamReset, "boundary": boundary}
}

func isSnajpagentRoomOperatorRoute(route sessionview.IRCObservation, endpoint string) bool {
	return route.Endpoint == endpoint && route.Route.Endpoint == endpoint && route.Route.Room == "#team" &&
		route.Route.Peer == "" && route.Route.Identity == "operator" && route.Connected && route.Joined
}

func snajpagentLiveIRCRoutes(ctx context.Context, client *sessionview.Client, endpoint string, worker supervisor.WorkerRequest) ([]sessionview.IRCObservation, error) {
	if worker.HostContextSHA256 == "" || worker.Action != supervisor.WorkerResume {
		return client.IRCRoutes(ctx, endpoint)
	}
	cut := ownerlaunch.ResumeCutSequence(worker.ManagedResume.Cut)
	if cut == 0 {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	return client.ResumedRoomRoutes(ctx, endpoint, cut)
}

func (s *Server) admitSnajpagentIRCRoomOperator(ctx context.Context, op *SnajpagentTeamScope, room teamruntime.SnajpagentIRCRoom) error {
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return err
	}
	reply, err := host.ExchangeIRC(ctx, fresh, ready, op.Custody.Spec.WorkspaceUID, supervisor.IRCWireRequest{
		Version: 2, Operation: supervisor.IRCRoomOperator, Host: ready.WorkerHost(), Generation: room.Generation,
	})
	if err != nil || reply.Outcome != "running" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return op.Check(ctx)
}

// A saved query belongs to the original local seat. The grant can change
// independently of that journal and is never used to recover its audience.
func (s *Server) snajpagentRetainedIRC(ctx context.Context, w http.ResponseWriter, config SnajpagentTeamConfig, request teamRequestBody) error {
	ctx, cancel := context.WithTimeout(ctx, snajpagentTeamReadTimeout)
	defer cancel()
	op, err := OpenSnajpagentTeamScope(ctx, config, false, false, "", nil)
	if err != nil {
		return err
	}
	defer op.Close(ctx)
	if op.Roster == nil || !snajpagentFixedIRCWorker(op.Custody.Spec.Worker) {
		return teamruntime.ErrSnajpagentTeamHeld
	}

	helper := s.config.SnajpagentNew.HostHelper
	caller, owner := op.leadCaller(), op.Custody.Owner
	group := op.Custody.Supervisor.ControlGroup
	check := op.Check
	addID := ""
	if request.Address == "lead" {
		host, err := hostcontroller.New(config.HostStateRoot, helper)
		if err != nil {
			return err
		}
		group, err = verifySnajpagentHistoryOwner(ctx, host, op.Custody)
		if err != nil {
			return err
		}
		if !op.Custody.Spec.Worker.ManagedResume.IsZero() {
			writers, err := loadSnajpagentLeadWriterContinuity(ctx, config.Scope, op.Custody, nil)
			if err != nil || len(writers.Intervals) < 2 || writers.Owner != owner ||
				writers.Intervals[len(writers.Intervals)-1].ControlGroup != group {
				return teamruntime.ErrSnajpagentTeamHeld
			}
		}
	} else {
		member, exists := op.member(request.Address)
		if !exists || member.Ready == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		proof, err := op.VerifyReadyMember(ctx, request.Address, helper)
		if err != nil {
			return err
		}
		if proof.Worker.PreviousOwner != (ownerlaunch.Owner{}) {
			writers, err := op.memberWriterContinuity(ctx, request.Address, proof)
			if err != nil || len(writers.Intervals) < 2 || writers.Owner != proof.Worker.Owner ||
				writers.FirstOwner.SessionID != member.Ready.SessionID || writers.FirstOwner.InstanceID != member.Ready.InstanceID ||
				writers.Intervals[len(writers.Intervals)-1].ControlGroup != group {
				return teamruntime.ErrSnajpagentTeamHeld
			}
		}
		caller, owner, addID = proof.Caller, proof.Worker.Owner, member.AddID
		check = func(ctx context.Context) error {
			return errors.Join(op.Check(ctx), checkSnajpagentIRCMember(ctx, op, member, proof))
		}
	}
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	client, peer, err := ownerlaunch.ConnectView(ctx, caller.Identity.Directory, executable, owner, group)
	if err != nil {
		return err
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil {
		return err
	}
	routes, err := client.RetainedIRCRoutes(ctx, snajpagentTeamIRCEndpoint(*op.Roster))
	if err != nil {
		return err
	}
	watermark := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	pin, err := ownerlaunch.PinJournal(ctx, caller.Identity.Directory, executable, owner, group)
	if err != nil {
		return err
	}
	defer pin.Close()
	snapshot, err := pin.Snapshot()
	if err != nil || snapshot.Sequence != watermark.Sequence || snapshot.End != watermark.End || snapshot.SHA256 != watermark.SHA256 {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	recheck := func(ctx context.Context) error {
		return errors.Join(check(ctx), peer(ctx), pin.Recheck(ctx))
	}
	scope := snajpagentRetainedIRCSeat(caller, op.Roster.RootCreationID, addID, owner)
	boundary := s.signedSnajpagentIRC([]any{scope, watermark})
	status := request.Action == "irc-status"
	public := make([]snajpagentIRCRouteView, 0, len(routes))
	for _, route := range routes {
		view := s.snajpagentRetainedIRCView(scope, route, watermark)
		if status {
			public = append(public, view)
			continue
		}
		if view.Token != request.IRC.Route || boundary != request.IRC.Boundary {
			continue
		}
		if err := check(ctx); err != nil {
			return err
		}
		page, err := client.ReadRetainedIRC(ctx, route, watermark, request.IRC.Before)
		if err != nil || recheck(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"rows": page.Rows, "before": page.NextBefore,
			"more": page.More, "boundary": boundary}, recheck)
		return nil
	}
	if !status {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"routes": public, "boundary": boundary}, recheck)
	return nil
}

func snajpagentRetainedIRCSeat(caller teamruntime.SnajpagentTeamCaller, root, addID string, owner ownerlaunch.Owner) []any {
	return []any{"retained-operator", caller.Session, root, caller.Member, caller.Incarnation, addID, owner}
}

func (s *Server) snajpagentRetainedIRCView(scope []any, route sessionview.IRCObservation, watermark sessionview.DirectWatermark) snajpagentIRCRouteView {
	return snajpagentIRCRouteView{
		Token:    s.signedSnajpagentIRC([]any{scope, route.Endpoint, route.Route, watermark}),
		Key:      s.signedSnajpagentIRC([]any{scope, route.Endpoint, route.Route}),
		Identity: "operator",
		Peer:     route.Route.Peer,
	}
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

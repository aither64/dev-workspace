package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type snajpagentMemberDirectHost interface {
	snajpagentRoomObserver
	snajpagentReadyMemberObserver
}

var _ snajpagentMemberDirectHost = (*hostcontroller.Controller)(nil)

const snajpagentMemberRefusalHeader = "X-Workspace-Member-Refusal"

type snajpagentMemberDirectRequest struct {
	http      *http.Request
	scope     string
	selection string
	lookup    bool
}

func (s *Server) dispatchSnajpagentMemberDirect(w http.ResponseWriter, r *http.Request, handler http.Handler, slug, member, operation string) {
	scopes := r.Header.Values(snajpagentConversationScopeHeader)
	frontiers := r.Header.Values(snajpagentSendFrontierHeader)
	transport := newSnajpagentHistoryTransport(w)
	if handler == nil || !s.snajpagentProtectedDirect() || r.Method != http.MethodPost || operation != "message" ||
		r.URL.EscapedPath() != "/codex/conversations/"+teamConversationID(slug, member)+"/message" ||
		!s.snajpagentWebIngress(r) || !snajpagentPrivateHTTP1(r) || len(r.TransferEncoding) != 0 ||
		r.Body == nil || r.ContentLength <= 0 || transport == nil ||
		len(scopes) != 1 || !messageDigestPattern.MatchString(scopes[0]) ||
		len(frontiers) != 1 || !messageDigestPattern.MatchString(frontiers[0]) || len(r.Header.Values(snajpagentOrdinarySendHeader)) != 0 {
		refuseSnajpagentHTTP(w, r, http.NotFound)
		return
	}
	body, status := stageSnajpagentHTTPBody(r.Context(), r, transport)
	if status != 0 {
		refuseSnajpagentHTTP(w, r, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		})
		return
	}
	retry, fields := snajpagentStagedDirectFields(body, false)
	if !snajpagentStagedTextDelivery(fields, false) || fields["attachmentIds"] != nil || fields["delivery"] != nil {
		refuseSnajpagentHTTP(w, r, http.NotFound)
		return
	}
	request := snajpagentMemberDirectRequest{http: r, scope: scopes[0], selection: frontiers[0], lookup: retry}
	ctx := context.WithValue(r.Context(), snajpagentMemberDirectRequest{}, request)
	handler.ServeHTTP(w, r.WithContext(ctx))
}

func snajpagentMemberDirectRef(proof teamruntime.SnajpagentReadyMember) agentbackend.ConversationRef {
	return agentbackend.ConversationRef{Session: proof.Caller.Session, Backend: snajpagentNewBackend,
		Member: proof.Caller.Member, Incarnation: proof.Caller.Incarnation, NativeID: proof.Worker.Owner.SessionID}
}

func snajpagentMemberDirectIdle(proof teamruntime.SnajpagentReadyMember, member teamruntime.SnajpagentRosterMember,
	state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
	return proof.Startup != nil && state.Startup == *proof.Startup && state.Startup.Matches(frontier) &&
		!state.Active && state.ActiveTurnID == "" && state.ProtectedDirectRevision == "" &&
		(state.ActiveGoals.Owner == (sessionview.Identity{}) || state.ActiveGoals.Owner == owner && state.ActiveGoals.ActiveGoalCount == 0) &&
		state.Provider == string(providerconfig.Gateway) && (state.Model == member.Selection.Model && state.Effort == member.Selection.Effort ||
		peerSelectionSupported(member.PackageRoot) && messageDigestPattern.MatchString(state.SettingsRevision)) &&
		(sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) == frontier
}

func (s *Server) snajpagentMemberDirectSelection(op *SnajpagentTeamScope, proof teamruntime.SnajpagentReadyMember,
	scope string, state sessionview.State) string {
	key := s.snajpagentHistory.key
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(inputdelivery.Digest([]any{"member-direct-v1", scope, op.Custody.Binding.Revision, op.Roster.RoomIRC.Generation,
		proof.WorkerRef, proof.Worker.Owner, state.Startup, state.Sequence, state.End, state.SHA256,
		state.Provider, state.Model, state.Effort, state.SettingsRevision})))
	return hex.EncodeToString(mac.Sum(nil))
}

func snajpagentMemberDirectRoom(op *SnajpagentTeamScope, proof teamruntime.SnajpagentReadyMember) *teamruntime.SnajpagentIRCRoom {
	room := op.Roster.RoomIRC
	if room == nil || room.State != "enabled" || room.RosterRevision != op.Roster.Revision {
		return nil
	}
	owner := teamruntime.SnajpagentIRCRoomOwner{Address: proof.Caller.Member, WorkerSHA256: inputdelivery.Digest(proof.WorkerRef),
		Session: proof.Worker.Owner.SessionID, Instance: proof.Worker.Owner.InstanceID}
	for _, current := range room.Owners {
		if current == owner {
			return room
		}
	}
	return nil
}

type snajpagentMemberOfferHost interface {
	snajpagentHistoryHost
	BeginMemberOfferStatus(context.Context, context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32,
		supervisor.IRCWireRequest) (func() (supervisor.IRCWireReply, error), error)
}

func (s *Server) verifySnajpagentMemberOfferRoom(ctx context.Context, host snajpagentMemberOfferHost, op *SnajpagentTeamScope,
	proof teamruntime.SnajpagentReadyMember, fresh hostcontroller.HostObservation,
) error {
	room := snajpagentMemberDirectRoom(op, proof)
	if room == nil || op.teams == nil {
		return sessionlaunch.ErrHeld
	}
	release, err := s.snajpagentHistory.memberReady.acquire(ctx, op.Custody.Supervisor, true)
	if err != nil {
		return err
	}
	// Room Status uses the supervisor mutation generation. Let an
	// exclusive delivery or Whole Fork prove its worker without overlap.
	ref := snajpagentMemberDirectRef(proof)
	unlock, err := op.teams.TryLockConversationShared(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
	if err != nil {
		release()
		return err
	}
	var registered, transferred bool
	defer func() {
		if !transferred {
			unlock()
			release()
			if registered {
				s.operationWG.Done()
			}
		}
	}()
	ready, _, err := observeSnajpagentRunningOwner(ctx, host, op.Custody, fresh)
	if err != nil {
		return err
	}
	if room.SupervisorSHA256 != inputdelivery.Digest(ready.WorkerHost()) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	request := supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomStatus,
		Host: ready.WorkerHost(), Generation: room.Generation}
	s.operationMu.Lock()
	if s.closing {
		s.operationMu.Unlock()
		return sessionlaunch.ErrHeld
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	registered = true
	finish, err := host.BeginMemberOfferStatus(ctx, s.operationContext, fresh, ready, op.Custody.Spec.WorkspaceUID, request)
	if err != nil {
		return err
	}
	transferred = true
	result := make(chan error, 1)
	// Only the already-written exchange and its two releases survive a
	// canceled offer. Authority and response publication stay with Activity.
	go func() {
		defer s.operationWG.Done()
		reply, err := finish()
		unlock()
		release()
		if reply.Outcome != "running" {
			err = errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		result <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-result:
		return errors.Join(ctx.Err(), err)
	}
}

func (s *Server) snajpagentMemberDirectOffer(ctx context.Context, host snajpagentMemberOfferHost, op *SnajpagentTeamScope, proof teamruntime.SnajpagentReadyMember,
	fresh hostcontroller.HostObservation, client *sessionview.Client, state sessionview.State, scope string) (selection string, checkDirectory bool) {
	member, exists := op.member(proof.Caller.Member)
	bound := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if !s.snajpagentProtectedDirect() || s.snajpagentGatewayTurns() != GatewayTurnsWrite || !exists || op.Roster == nil ||
		s.config.SnajpagentNew.isRetainedPairedWriter(op.Custody.Spec.Descriptor.AppStorePath) ||
		!client.Supports(sessionview.DirectSubmitCapability) || !client.Supports("receipts") ||
		!snajpagentMemberDirectIdle(proof, member, state, bound, client.Identity()) ||
		snajpagentMemberDirectRoom(op, proof) == nil {
		return "", false
	}
	if op.config.Check(ctx, op.transition, true) != nil {
		readMemberOfferFailure(ctx, "authority")
		return "", false
	}
	if err := s.verifySnajpagentMemberOfferRoom(ctx, host, op, proof, fresh); err != nil {
		if !errors.Is(err, unix.EWOULDBLOCK) {
			readMemberOfferFailure(ctx, "room")
		}
		return "", false
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit)
	if err != nil {
		readMemberOfferFailure(ctx, "receipt")
		return "", false
	}
	defer retained.directory.Close()
	if !s.snajpagentNewTeamRouteAvailable(ctx, retained.receipt.Snajpagent) {
		readMemberOfferFailure(ctx, "provider")
		return "", false
	}
	directReceipt := retained.receipt
	if directReceipt.Request.Team != nil && op.Roster != nil && len(op.Roster.Members) > len(directReceipt.Request.Team.AddIDs) {
		directReceipt.Request.Team, err = directReceipt.Request.Team.withRoster(op.Roster)
		if err != nil {
			return "", false
		}
	}
	allowExpiry, err := s.proveSnajpagentMemberDirectGateway(op.config.PackageRoot, op.Custody.Spec.Worker, directReceipt, member, state)
	if err != nil {
		readMemberOfferFailure(ctx, "enrollment")
		return "", false
	}
	if allowExpiry && retained.receipt.Request.Kind == "new" && retained.receipt.Request.WholeFork == nil {
		// The offer describes the idle cut. The fresh POST samples the
		// selected owner's enrollment separately before it can issue.
		installed := s.config.SnajpagentNew
		if !s.installedSnajpagentNeedsEnrollment(retained.receipt) || installed.OpenSubscriptionEnrollment == nil ||
			!ownerlaunch.MatchesManagedAuthDirectory(installed.AuthDirectory, state.AuthDirectory) || ctx.Err() != nil {
			readMemberOfferFailure(ctx, "enrollment")
			return "", false
		}
		return s.snajpagentMemberDirectSelection(op, proof, scope, state), true
	}
	enrollment, err := s.admitSnajpagentMemberDirectEnrollment(ctx, retained.receipt, state, allowExpiry)
	if err != nil || enrollment != nil && enrollment.Close() != nil || ctx.Err() != nil {
		readMemberOfferFailure(ctx, "enrollment")
		return "", false
	}
	return s.snajpagentMemberDirectSelection(op, proof, scope, state), false
}

// The caller has admitted the current Team route and the selected idle owner.
func (s *Server) proveSnajpagentMemberDirectGateway(app string, lead supervisor.WorkerRequest, receipt snajpagentCreationReceipt,
	member teamruntime.SnajpagentRosterMember, state sessionview.State,
) (bool, error) {
	installed := s.config.SnajpagentNew
	if !installed.isPrimaryPairedWriter(member.PackageRoot) ||
		!snajpagentFixedGatewayFallback(lead, receipt) {
		return false, nil
	}
	selected, addID, found := receipt.Request.Team.member(member.Selection.Address)
	menu := installed.receiptMenu(receipt)
	if !found || member.Selection != selected || member.AddID != addID ||
		state.Provider != string(providerconfig.Gateway) ||
		(state.Model != selected.Model || state.Effort != selected.Effort) &&
			(!teamWorkerSelectable(app, lead, member) || !teamWorkerAllows(teamWorkerModels(installed.teamMenu(app, receipt), state.Provider), state.Model, state.Effort)) ||
		proveSnajpagentFixedFallbackProvider(lead, receipt, menu) != nil {
		return false, sessionlaunch.ErrHeld
	}
	config := selectableProviderConfig(*menu)
	config.Primary.Model = providerconfig.Model{ID: selected.Model, Effort: selected.Effort}
	ini, err := prepareSnajpagentFullRoleConfig(config, selected.Address, receipt.Snajpagent, menu)
	if err != nil || planDigest(string(ini)) != member.ConfigDigest {
		return false, sessionlaunch.ErrHeld
	}
	return true, nil
}

func (s *Server) admitSnajpagentMemberDirectEnrollment(ctx context.Context, receipt snajpagentCreationReceipt,
	state sessionview.State, allowExpiry bool,
) (*SnajpagentEnrollmentPin, error) {
	if !receipt.Snajpagent.authBound() {
		return nil, ctx.Err()
	}
	enrollment, err := s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
	if err != nil || enrollment == nil {
		return nil, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if !enrollment.matches(state) {
		return nil, errors.Join(sessionlaunch.ErrHeld, enrollment.Close())
	}
	timeState, err := enrollment.Sample(ctx)
	if err != nil || !snajpagentEnrollmentAdmitsGateway(timeState, allowExpiry) || enrollment.check(ctx) != nil {
		return nil, errors.Join(sessionlaunch.ErrHeld, enrollment.Close())
	}
	return enrollment, nil
}

type snajpagentMemberDirect struct {
	server     *Server
	team       *SnajpagentTeamScope
	proof      teamruntime.SnajpagentReadyMember
	running    hostcontroller.HostObservation
	ready      supervisor.Observation
	member     teamruntime.SnajpagentRosterMember
	request    snajpagentMemberDirectRequest
	transport  *snajpagentHistoryTransport
	inputEvent string
	refusal    bool // An exact lookup proved a retained terminal refusal.
	identity   backend.Identity
	release    func()
	publishing bool
}

func (s *Server) resolveSnajpagentMemberDirect(ctx context.Context, slug, address string,
	request snajpagentMemberDirectRequest) (_ conversation.BackendTarget, result error) {
	var zero conversation.BackendTarget
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if transport == nil || !s.snajpagentProtectedDirect() {
		return zero, sessionlaunch.ErrHeld
	}
	team, err := OpenSnajpagentTeamScope(ctx, s.snajpagentTeamRequestConfig(request.http, slug), false, false, "", nil)
	if err != nil {
		return zero, err
	}
	var releaseDestination func()
	release := func() {
		if releaseDestination != nil {
			releaseDestination()
		}
		_ = team.Close(ctx)
	}
	defer func() {
		if result != nil {
			release()
		}
	}()
	member, exists := team.member(address)
	if !exists || request.scope != s.snajpagentTeamMemberScope(team.Roster, member, team.Custody.Owner.InstanceID) {
		return zero, sessionlaunch.ErrHeld
	}
	candidate, err := team.currentReadyMember(ctx, address)
	if err != nil || candidate.Startup == nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	ref := snajpagentMemberDirectRef(candidate)
	releaseDestination, err = s.lockSnajpagentDeliveryConversation(ctx, ref, true)
	if err != nil {
		return zero, err
	}
	host, ok := s.snajpagentHistory.services.protected.host.(snajpagentMemberDirectHost)
	if !ok {
		return zero, sessionlaunch.ErrHeld
	}
	running, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, team.Custody)
	if err != nil {
		return zero, err
	}
	proof, err := team.verifyReadyMemberObserved(ctx, address, host, running, ready)
	if err != nil || proof.Startup == nil || snajpagentMemberDirectRef(proof) != ref ||
		proof.WorkerRef != candidate.WorkerRef || proof.Worker != candidate.Worker {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	identity := proof.Caller.Identity
	identity.ScopeKey = request.scope
	op := &snajpagentMemberDirect{server: s, team: team, proof: proof, running: running, ready: ready, member: member, request: request,
		transport: transport, identity: identity, release: release}
	return conversation.BackendTarget{
		Identity: identity, Operations: backend.Operations{Verify: op, Send: op},
		Capabilities: conversation.Capabilities{Send: !request.lookup}, LookupSend: op.Send,
		MutationLock: op, Release: release,
	}, nil
}

func (op *snajpagentMemberDirect) Verify(ctx context.Context, id backend.Identity) error {
	if id != op.identity {
		return sessionlaunch.ErrHeld
	}
	return op.team.Check(ctx)
}

func (op *snajpagentMemberDirect) Lock(ctx context.Context) error { return op.team.Check(ctx) }

func (op *snajpagentMemberDirect) Unlock() {
	if op.publishing {
		op.transport.finish()
	}
}

func (op *snajpagentMemberDirect) Send(ctx context.Context, id backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
	if request.Retry != op.request.lookup || request.Delivery != "" || op.Verify(ctx, id) != nil {
		return backend.SendResult{Outcome: backend.Unknown}, sessionlaunch.ErrHeld
	}
	result, err := op.deliver(ctx, request)
	if op.team.Check(ctx) != nil || op.transport.boundJSON(op.request.http.Context()) != nil {
		return backend.SendResult{Outcome: backend.Unknown}, sessionlaunch.ErrHeld
	}
	if errors.Is(err, sessionview.ErrControllerBusy) && result.Outcome == backend.NotSubmitted {
		op.transport.Header().Set("X-Workspace-Controller-Busy", "1")
		err = nil
	}
	if err == nil && result.Outcome == backend.Accepted && op.inputEvent != "" {
		op.transport.Header().Set(snajpagentInputEventHeader, op.inputEvent)
	}
	if err == nil && request.Retry && result.Outcome == backend.NotSubmitted && op.refusal {
		op.transport.Header().Set(snajpagentMemberRefusalHeader, "1")
	}
	op.publishing = true
	return result, err
}

func (op *snajpagentMemberDirect) deliver(ctx context.Context, request backend.SendRequest) (backend.SendResult, error) {
	unknown := backend.SendResult{Outcome: backend.Unknown}
	notSent := backend.SendResult{Outcome: backend.NotSubmitted}
	team, proof := op.team, op.proof
	retained, err := openAdmittedSnajpagentReceipt(ctx, team.config.Scope, team.admit)
	if err != nil {
		return unknown, err
	}
	defer retained.directory.Close()
	admission := retained.admission
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	store, err := team.Delivery(ctx)
	if err != nil {
		return unknown, err
	}
	ref := snajpagentMemberDirectRef(proof)
	owner := proof.Worker.Owner
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: request.ClientUserMessageID}
	checkRead := func(ctx context.Context) error {
		current, err := readAdmittedSnajpagentReceipt(ctx, team.config.Scope, team.admit, admission, retained.directory)
		if err != nil || current.facts != retained.facts {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		return team.Check(ctx)
	}
	delivery := snajpagentDirectDelivery{
		intent: snajpagentDirectIntent{Recipient: ref, BrowserID: request.ClientUserMessageID, Text: request.Message, Selection: op.request.selection},
		key:    key, access: snajpagentDirectAccess{Owner: owner, inputEvent: &op.inputEvent}, admission: admission, store: store,
		checkRead: checkRead, bindingRevision: team.Custody.Binding.Revision,
	}
	row, err := store.Load(ctx, key)
	if err == nil {
		return op.lookup(ctx, delivery, row)
	}
	if !errors.Is(err, inputdelivery.ErrNotFound) {
		return unknown, err
	}
	// A receipt check can reach the destination before the original Send.
	if request.Retry {
		return unknown, checkRead(ctx)
	}
	// The retained writer can lose strict History on first-turn compaction.
	// Keep the original receipt lookup above available for already saved attempts.
	if op.server.config.SnajpagentNew.isRetainedPairedWriter(team.Custody.Spec.Descriptor.AppStorePath) {
		return notSent, checkRead(ctx)
	}
	checkWrite := func(ctx context.Context) error {
		if err := checkRead(ctx); err != nil {
			return err
		}
		if team.config.Check(ctx, team.transition, true) != nil {
			return snajpagentDirectActionDenied{sessionlaunch.ErrHeld}
		}
		return nil
	}
	checkAction := func(ctx context.Context) error {
		if err := checkWrite(ctx); err != nil {
			return err
		}
		if !op.server.snajpagentNewTeamRouteAvailable(ctx, retained.receipt.Snajpagent) {
			return snajpagentDirectActionDenied{sessionlaunch.ErrHeld}
		}
		return nil
	}
	if err := checkWrite(ctx); err != nil {
		return notSent, err
	}
	services := op.server.snajpagentHistory.services.protected
	host, ok := services.host.(snajpagentRoomObserver)
	room := snajpagentMemberDirectRoom(team, proof)
	if !ok || room == nil || op.ready != team.Custody.Supervisor {
		return notSent, sessionlaunch.ErrHeld
	}
	if err := exchangeObservedSnajpagentIRCRoom(ctx, host, team.Custody, op.running, op.ready, *room, true); err != nil {
		return notSent, err
	}
	dotdir, binary, group := op.path()
	openPin := services.direct.pin
	if openPin == nil {
		openPin = openSnajpagentDirectPin
	}
	pin, err := openPin(ctx, dotdir, binary, owner, group)
	if err != nil {
		return notSent, nil
	}
	defer pin.close()
	delivery.intent.Frontier = sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	id := proof.Caller.Owner
	idle := func(state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
		return snajpagentMemberDirectIdle(proof, op.member, state, frontier, owner) &&
			hmac.Equal([]byte(op.request.selection), []byte(op.server.snajpagentMemberDirectSelection(team, proof, op.request.scope, state)))
	}
	if !idle(pin.initial, delivery.intent.Frontier, id) {
		return notSent, nil
	}
	if err := checkAction(ctx); err != nil {
		return notSent, err
	}
	directReceipt := retained.receipt
	if directReceipt.Request.Team != nil && team.Roster != nil && len(team.Roster.Members) > len(directReceipt.Request.Team.AddIDs) {
		directReceipt.Request.Team, err = directReceipt.Request.Team.withRoster(team.Roster)
		if err != nil {
			return notSent, err
		}
	}
	allowExpiry, err := op.server.proveSnajpagentMemberDirectGateway(team.config.PackageRoot, team.Custody.Spec.Worker, directReceipt, op.member, pin.initial)
	if err != nil {
		return notSent, err
	}
	var checkEnrollment func(context.Context) error
	enrollment, err := op.server.admitSnajpagentMemberDirectEnrollment(ctx, retained.receipt, pin.initial, allowExpiry)
	if err != nil {
		return notSent, err
	}
	if enrollment != nil {
		defer enrollment.Close()
		checkEnrollment = enrollment.check
	}
	var nativeID [16]byte
	if _, err := rand.Read(nativeID[:]); err != nil {
		return notSent, err
	}
	requestID := hex.EncodeToString(nativeID[:])
	guard := snajpagentDeliveryStore{managed: store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: team.config.Scope.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: 2,
	}}
	if err := op.server.requireSnajpagentManagedClaimMisses(ctx, guard, ref, owner, requestID); err != nil {
		return notSent, err
	}
	client, peer, err := op.connect(ctx)
	if err != nil {
		return notSent, err
	}
	defer client.Close()
	if client.Identity() != id || !client.Supports(sessionview.DirectSubmitCapability) || !client.Supports("receipts") ||
		peer(ctx) != nil || checkAction(ctx) != nil {
		return notSent, nil
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return notSent, err
	}
	delivery.access.Client = client
	delivery.recheck = func(ctx context.Context) error { return errors.Join(checkRead(ctx), peer(ctx)) }
	live := snajpagentDirectLive{client: client, controller: controller, pin: pin, idle: idle,
		ready: team.Check, recheck: delivery.recheck, checkEnrollment: checkEnrollment,
		checkAction: func(ctx context.Context) error { return errors.Join(checkAction(ctx), peer(ctx)) }}
	result, err := delivery.issue(ctx, snajpagentDirectIssue{RequestID: requestID}, live, nil)
	if err == nil && result.Outcome == backend.Accepted {
		op.server.continueSnajpagentWork(ref.Session)
	}
	return result, err
}

func (op *snajpagentMemberDirect) path() (string, string, string) {
	return op.proof.Caller.Identity.Directory, filepath.Join(op.team.config.PackageRoot, "bin", "snajpagent"),
		op.team.Custody.Supervisor.ControlGroup
}

func (op *snajpagentMemberDirect) connect(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
	connect := op.server.snajpagentHistory.services.protected.direct.connect
	if connect == nil {
		connect = ownerlaunch.ConnectView
	}
	dotdir, binary, group := op.path()
	return connect(ctx, dotdir, binary, op.proof.Worker.Owner, group)
}

func (op *snajpagentMemberDirect) lookup(ctx context.Context, delivery snajpagentDirectDelivery, row inputdelivery.ManagedAttempt) (backend.SendResult, error) {
	unknown := backend.SendResult{Outcome: backend.Unknown}
	owner := op.proof.Worker.Owner
	delivery.intent.Frontier = sessionview.DirectWatermark(row.Intent.Frontier)
	if row.Claim == nil || row.Retired || row.Intent.BindingRevision > delivery.bindingRevision {
		return unknown, sessionlaunch.ErrHeld
	}
	issuer := snajpagentMemberDirectIssuer(row)
	delivery.access.Owner = issuer
	delivery.bindingRevision = row.Intent.BindingRevision
	original := delivery.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	if !reflect.DeepEqual(row.Intent, original.Intent) || *row.Claim != *original.Claim {
		return unknown, sessionlaunch.ErrHeld
	}
	if issuer != owner {
		writers, err := op.team.memberWriterContinuity(ctx, op.proof.Caller.Member, op.proof)
		previous, found := writers.Issuer(issuer)
		if err != nil || !found || previous.Outgoing == nil || !archiveTeamTerminal(row) {
			return unknown, sessionlaunch.ErrHeld
		}
		interval, ok := snajpagentMemberDirectInterval(row, writers, previous.Outgoing.Sequence)
		_, receiptErr := snajpagentMemberDirectReceipt(row, delivery.intent.Recipient, issuer, delivery.admission)
		if !ok || interval.Owner != issuer || receiptErr != nil || !row.InputIssued || delivery.checkRead(ctx) != nil {
			return unknown, sessionlaunch.ErrHeld
		}
		op.refusal = row.InputProof.State == inputdelivery.ManagedProofRefused
		result := snajpagentComposerResult(row, row.InputProof)
		return delivery.withInputEvent(result, row.InputProof.Sequence, row.InputProof.Event), nil
	}
	if !row.InputIssued {
		return backend.SendResult{Outcome: backend.NotSubmitted}, delivery.checkRead(ctx)
	}
	client, peer, err := op.connect(ctx)
	if err != nil {
		return unknown, err
	}
	defer client.Close()
	delivery.access.Client = client
	delivery.recheck = func(ctx context.Context) error { return errors.Join(delivery.checkRead(ctx), peer(ctx)) }
	adapter, identity, request, err := delivery.bind(row)
	if err != nil {
		return unknown, err
	}
	saved, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	if err != nil {
		return unknown, err
	}
	observed, err := adapter.LookupClient(ctx, identity, client, saved, delivery.recheck)
	if err != nil {
		return unknown, err
	}
	result, err := delivery.retain(ctx, &row, request, saved, observed)
	// The marker requires a terminal receipt retained under this attempt.
	// A saved unissued claim has no such receipt.
	op.refusal = err == nil && row.InputProof.State == inputdelivery.ManagedProofRefused
	return result, err
}

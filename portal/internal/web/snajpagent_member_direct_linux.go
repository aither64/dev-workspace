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
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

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

func snajpagentMemberDirectIdle(proof teamruntime.SnajpagentReadyMember, selected teamruntime.MemberSpec,
	state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
	return proof.Startup != nil && state.Startup == *proof.Startup && state.Startup.Matches(frontier) &&
		!state.Active && state.ActiveTurnID == "" && state.ProtectedDirectRevision == "" &&
		(state.ActiveGoals.Owner == (sessionview.Identity{}) || state.ActiveGoals.Owner == owner && state.ActiveGoals.ActiveGoalCount == 0) &&
		state.Provider == string(providerconfig.Gateway) && state.Model == selected.Model && state.Effort == selected.Effort &&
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

func (s *Server) checkSnajpagentMemberDirectRun(ctx context.Context, op *SnajpagentTeamScope, proof teamruntime.SnajpagentReadyMember) error {
	room := op.Roster.RoomIRC
	if room == nil || room.State != "enabled" || room.RosterRevision != op.Roster.Revision {
		return sessionlaunch.ErrHeld
	}
	owner := teamruntime.SnajpagentIRCRoomOwner{Address: proof.Caller.Member, WorkerSHA256: inputdelivery.Digest(proof.WorkerRef),
		Session: proof.Worker.Owner.SessionID, Instance: proof.Worker.Owner.InstanceID}
	for _, current := range room.Owners {
		if current == owner {
			return exchangeSnajpagentIRCRoom(ctx, op.config, s.config.SnajpagentNew.HostHelper, op.Custody, *room, true)
		}
	}
	return sessionlaunch.ErrHeld
}

func (s *Server) snajpagentMemberDirectOffer(ctx context.Context, op *SnajpagentTeamScope, proof teamruntime.SnajpagentReadyMember,
	client *sessionview.Client, state sessionview.State, scope string) string {
	member, exists := op.member(proof.Caller.Member)
	bound := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if !s.snajpagentProtectedDirect() || !exists || op.Roster == nil ||
		s.config.SnajpagentNew.isRetainedPairedWriter(op.Custody.Spec.Descriptor.AppStorePath) ||
		!client.Supports(sessionview.DirectSubmitCapability) || !client.Supports("receipts") ||
		!snajpagentMemberDirectIdle(proof, member.Selection, state, bound, client.Identity()) ||
		op.config.Check(ctx, op.transition, true) != nil || s.checkSnajpagentMemberDirectRun(ctx, op, proof) != nil {
		return ""
	}
	return s.snajpagentMemberDirectSelection(op, proof, scope, state)
}

type snajpagentMemberDirect struct {
	server     *Server
	team       *SnajpagentTeamScope
	proof      teamruntime.SnajpagentReadyMember
	member     teamruntime.SnajpagentRosterMember
	request    snajpagentMemberDirectRequest
	transport  *snajpagentHistoryTransport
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
	proof, err := team.VerifyReadyMember(ctx, address, s.config.SnajpagentNew.HostHelper)
	if err != nil || proof.Startup == nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	releaseDestination, err = s.lockSnajpagentDeliveryConversation(ctx, snajpagentMemberDirectRef(proof), true)
	if err != nil {
		return zero, err
	}
	identity := proof.Caller.Identity
	identity.ScopeKey = request.scope
	op := &snajpagentMemberDirect{server: s, team: team, proof: proof, member: member, request: request,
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
		key:    key, access: snajpagentDirectAccess{Owner: owner}, admission: admission, store: store,
		checkRead: checkRead, bindingRevision: team.Custody.Binding.Revision,
	}
	row, err := store.Load(ctx, key)
	if err == nil {
		return op.lookup(ctx, delivery, row)
	}
	if !errors.Is(err, inputdelivery.ErrNotFound) {
		return unknown, err
	}
	// The retained writer can lose strict History on first-turn compaction.
	// Keep the original receipt lookup above available for already saved attempts.
	if request.Retry || op.server.config.SnajpagentNew.isRetainedPairedWriter(team.Custody.Spec.Descriptor.AppStorePath) {
		return notSent, checkRead(ctx)
	}
	checkAction := func(ctx context.Context) error {
		if err := checkRead(ctx); err != nil {
			return err
		}
		if team.config.Check(ctx, team.transition, true) != nil ||
			!op.server.snajpagentNewTeamRouteAvailable(ctx, retained.receipt.Snajpagent) {
			return snajpagentDirectActionDenied{sessionlaunch.ErrHeld}
		}
		return nil
	}
	if err := checkAction(ctx); err != nil {
		return notSent, err
	}
	if err := op.server.checkSnajpagentMemberDirectRun(ctx, team, proof); err != nil {
		return notSent, err
	}
	dotdir, binary, group := op.path()
	pin, err := openSnajpagentDirectPin(ctx, dotdir, binary, owner, group)
	if err != nil {
		return notSent, nil
	}
	defer pin.close()
	delivery.intent.Frontier = sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	id := proof.Caller.Owner
	idle := func(state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
		return snajpagentMemberDirectIdle(proof, op.member.Selection, state, frontier, owner) &&
			hmac.Equal([]byte(op.request.selection), []byte(op.server.snajpagentMemberDirectSelection(team, proof, op.request.scope, state)))
	}
	if !idle(pin.initial, delivery.intent.Frontier, id) {
		return notSent, nil
	}
	var checkEnrollment func(context.Context) error
	if retained.receipt.Snajpagent.authBound() {
		enrollment, err := op.server.openInstalledSnajpagentNewEnrollment(ctx, retained.receipt)
		if err != nil || enrollment == nil {
			return notSent, errors.Join(err, sessionlaunch.ErrHeld)
		}
		defer enrollment.Close()
		if !enrollment.matches(pin.initial) || enrollment.sampleValid(ctx) != nil {
			return notSent, sessionlaunch.ErrHeld
		}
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
	client, peer, err := ownerlaunch.ConnectView(ctx, dotdir, binary, owner, group)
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
	return delivery.issue(ctx, snajpagentDirectIssue{RequestID: requestID}, live, nil)
}

func (op *snajpagentMemberDirect) path() (string, string, string) {
	return op.proof.Caller.Identity.Directory, filepath.Join(op.team.config.PackageRoot, "bin", "snajpagent"),
		op.team.Custody.Supervisor.ControlGroup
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
		return snajpagentComposerResult(row, row.InputProof), nil
	}
	if !row.InputIssued {
		return backend.SendResult{Outcome: backend.NotSubmitted}, delivery.checkRead(ctx)
	}
	dotdir, binary, group := op.path()
	client, peer, err := ownerlaunch.ConnectView(ctx, dotdir, binary, owner, group)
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
	return delivery.retain(ctx, &row, request, saved, observed)
}

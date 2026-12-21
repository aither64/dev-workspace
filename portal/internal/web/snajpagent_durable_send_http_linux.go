package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

type snajpagentDurableSendKey struct{}
type snajpagentDurableMemberRequestKey struct{}

type snajpagentDurableMemberRequest struct {
	http  *http.Request
	token string
}

func isSnajpagentDurableSendOperation(operation string) bool {
	return operation == "deliveries" || strings.HasPrefix(operation, "deliveries/")
}

func (s *Server) snajpagentDurableSendConfigured() bool {
	installed := s.config.SnajpagentNew
	return installed != nil && installed.DurableSend && installed.GatewayTurns == GatewayTurnsWrite &&
		installed.CheckOperator != nil && s.snajpagentProtectedDirect() && s.snajpagentDurableSendReady() &&
		s.snajpagentHistory.services.protected.storeVersion == 2
}

func (s *Server) snajpagentDurableMemberConfigured() bool {
	return s.snajpagentDurableSendConfigured() && s.config.SnajpagentNew.DurableMemberSend
}

func (s *Server) dispatchSnajpagentDurableMember(w http.ResponseWriter, req *http.Request, handler http.Handler, slug, member, operation string) {
	tokens := req.Header.Values(snajpagentConversationScopeHeader)
	if handler == nil || !s.snajpagentDurableMemberConfigured() || len(tokens) != 1 ||
		!messageDigestPattern.MatchString(tokens[0]) || req.URL.ForceQuery ||
		req.URL.EscapedPath() != "/codex/conversations/"+teamConversationID(slug, member)+"/"+operation {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return
	}
	if s.stageSnajpagentDurableSend(w, req) {
		staged := snajpagentDurableMemberRequest{http: req, token: tokens[0]}
		handler.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), snajpagentDurableMemberRequestKey{}, staged)))
	}
}

func (s *Server) stageSnajpagentDurableSend(w http.ResponseWriter, req *http.Request) bool {
	refuse := func(status int) bool {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, http.StatusText(status), status) })
		return false
	}
	if req.URL.RawQuery != "" || !snajpagentPrivateHTTP1(req) || len(req.TransferEncoding) != 0 {
		return refuse(http.StatusNotFound)
	}
	if req.Method == http.MethodGet {
		if !s.snajpagentHistoryIngress(req) {
			return refuse(http.StatusNotFound)
		}
	} else {
		origins := req.Header.Values("Origin")
		if !s.snajpagentCanonicalHost(req) || len(origins) != 1 || origins[0] != s.config.BaseURL {
			return refuse(http.StatusNotFound)
		}
		switch req.Method {
		case http.MethodPost:
			transport := newSnajpagentHistoryTransport(w)
			if req.Body == nil || req.ContentLength <= 0 || transport == nil {
				return refuse(http.StatusNotFound)
			}
			if _, status := stageSnajpagentHTTPBody(req.Context(), req, transport); status != 0 {
				return refuse(status)
			}
		case http.MethodDelete:
			if req.ContentLength != 0 || req.Body != nil && req.Body != http.NoBody {
				return refuse(http.StatusBadRequest)
			}
		default:
			return refuse(http.StatusMethodNotAllowed)
		}
	}
	*req = *req.WithContext(context.WithValue(req.Context(), snajpagentDurableSendKey{}, true))
	return true
}

type snajpagentDurableSendRequest struct {
	server          *Server
	runtime         *snajpagentHistoryRuntime
	grant           *snajpagentHistoryGrant
	transport       *snajpagentHistoryTransport
	ctx             context.Context
	identity        backend.Identity
	ref             agentbackend.ConversationRef
	lead            *snajpagentHistoryLead
	member          *snajpagentDurableMember
	store           *inputdelivery.ManagedStore
	publicationHeld bool

	checkClaims   func() error
	releaseClaims func()
}

func (s *Server) resolveSnajpagentDurableSend(ctx context.Context, slug string, mutation bool) (conversation.BackendTarget, error) {
	var zero conversation.BackendTarget
	enabled, _ := ctx.Value(snajpagentDurableSendKey{}).(bool)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if !enabled || transport == nil || !s.snajpagentDurableSendConfigured() {
		return zero, sessionlaunch.ErrHeld
	}
	runtime := s.snajpagentHistory
	grant, _ := ctx.Value(snajpagentHistoryGrantKey{}).(*snajpagentHistoryGrant)
	if grant == nil || grant.audience.archived || !grant.audience.lookupSend || grant.audience.receipt != s.snajpagentHistoryScope(slug) {
		return zero, sessionlaunch.ErrHeld
	}
	ref := grant.audience.handle.Conversation
	if ref.Member != "lead" || !filepath.IsAbs(filepath.Join(ref.Session.Workspace, "work", slug)) {
		return zero, sessionlaunch.ErrHeld
	}
	op := &snajpagentDurableSendRequest{server: s, runtime: runtime, grant: grant, transport: transport, ctx: ctx}
	return op.target(grant.audience.handle, mutation), nil
}

func (s *Server) resolveSnajpagentDurableMember(ctx context.Context, slug, address string, mutation bool) (conversation.BackendTarget, error) {
	var zero conversation.BackendTarget
	staged, _ := ctx.Value(snajpagentDurableMemberRequestKey{}).(snajpagentDurableMemberRequest)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if staged.http == nil || transport == nil || !s.snajpagentDurableMemberConfigured() {
		return zero, sessionlaunch.ErrHeld
	}
	open := s.openSnajpagentDurableMemberRead
	if mutation {
		open = s.openSnajpagentDurableMemberWrite
	}
	member, err := open(ctx, staged.http, slug, address, staged.token)
	if err != nil {
		return zero, err
	}
	available, err := member.store.IntakeAvailable(ctx)
	if err != nil || !available || !member.qualifiedWriter() {
		return zero, errors.Join(err, sessionlaunch.ErrHeld, member.close(ctx))
	}
	op := &snajpagentDurableSendRequest{server: s, member: member, store: member.store, transport: transport, ctx: ctx}
	return op.target(member.destination.Handle, mutation), nil
}

// The member inbox follows the same execution custody as an individual
// receipt. The scope is a browser binding, not request authorization.
func snajpagentDurableMemberScope(handle agentbackend.ExecutionHandle, owner, receiptID, receiptSHA256, deletionEpoch string) string {
	return inputdelivery.Digest([]any{"snajpagent-member-delivery-v2", handle, owner, receiptID, receiptSHA256, deletionEpoch})
}

func (op *snajpagentDurableSendRequest) target(handle agentbackend.ExecutionHandle, mutation bool) conversation.BackendTarget {
	// Scope survives a portal restart. Authorization always uses the current
	// lead grant or the selected member token with independently held custody.
	ref := handle.Conversation
	var scope string
	if op.member != nil {
		d := op.member.destination
		scope = snajpagentDurableMemberScope(handle, d.OwnerInstance, d.ReceiptID, d.ReceiptSHA256, d.DeletionEpoch)
	} else {
		scope = inputdelivery.Digest([]any{"snajpagent-durable-send-v2", ref.Session, ref.Member, ref.Incarnation})
	}
	op.ref = ref
	op.identity = backend.Identity{BackendID: string(ref.Backend), ScopeKey: scope, ConversationID: ref.NativeID,
		Directory: filepath.Join(ref.Session.Workspace, "work", ref.Session.Slug), Generation: handle.Generation}
	target := conversation.BackendTarget{Identity: op.identity, Operations: backend.Operations{Verify: op, DeliveriesV2: op},
		Capabilities: conversation.Capabilities{DurableDeliveryV2: true}, Release: op.release}
	if mutation {
		target.MutationLock = op
	}
	return target
}

func (op *snajpagentDurableSendRequest) Verify(ctx context.Context, identity backend.Identity) error {
	if identity != op.identity {
		return sessionlaunch.ErrHeld
	}
	if op.member != nil {
		return op.checkPublication(ctx)
	}
	if op.checkOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	scope := op.grant.audience.receipt
	lead, err := op.server.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		return err
	}
	op.lead = lead
	if lead.audience != op.grant.audience || lead.custody.Spec.Worker.WorkingDirectory != identity.Directory ||
		op.server.snajpagentDurableDirectWriter(lead) == nil {
		return sessionlaunch.ErrHeld
	}
	op.runtime.publication.RLock()
	op.publicationHeld = true
	if err := op.checkPublication(ctx); err != nil {
		return err
	}
	op.store, err = op.server.openSnajpagentDisplayStore(ctx, op.grant)
	return err
}

func (op *snajpagentDurableSendRequest) checkOperator(ctx context.Context) error {
	if ctx.Err() != nil || op.server.operationContext.Err() != nil || op.grant.ctx.Err() != nil ||
		!op.server.snajpagentDurableSendConfigured() || op.server.config.SnajpagentNew.CheckOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (op *snajpagentDurableSendRequest) checkPublication(ctx context.Context) error {
	if op.member != nil {
		if !op.server.snajpagentDurableMemberConfigured() || !op.member.qualifiedWriter() {
			return sessionlaunch.ErrHeld
		}
		return op.member.check(ctx)
	}
	scope := op.grant.audience.receipt
	if !op.publicationHeld || op.runtime.grants[scope] != op.grant ||
		!sameSnajpagentHistoryLock(op.lead.transition, op.server.config.TransitionLock) ||
		op.checkOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	_, err := op.lead.admit(ctx, scope)
	return err
}

func (op *snajpagentDurableSendRequest) Lock(ctx context.Context) error {
	if err := op.checkPublication(ctx); err != nil {
		return err
	}
	store := snajpagentDeliveryStore{managed: op.store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: op.server.config.WorkspaceName, Workspace: op.ref.Session.Workspace, StoreVersion: 2,
	}}
	// The existing reciprocal writer slot excludes Stop intent publication
	// and provider changes during this short local transaction.
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	check, unlock, err := op.server.lockSnajpagentWriterClaims(wait, store, unix.LOCK_EX)
	if err != nil {
		cancel()
		return err
	}
	op.checkClaims = check
	op.releaseClaims = func() {
		unlock()
		cancel()
	}
	return nil
}

func (op *snajpagentDurableSendRequest) Unlock() {
	if op.releaseClaims != nil {
		op.releaseClaims()
		op.checkClaims, op.releaseClaims = nil, nil
	}
}

func (op *snajpagentDurableSendRequest) release() {
	if op.member != nil {
		defer op.member.close(op.ctx)
	}
	if op.lead != nil {
		defer op.lead.release()
	}
	if op.publicationHeld {
		defer op.runtime.publication.RUnlock()
	}
	if op.store != nil && op.member == nil {
		defer op.store.Close(context.WithoutCancel(op.ctx))
	}
	if op.transport.single && op.transport.wrote {
		op.transport.finish()
	}
}

func (op *snajpagentDurableSendRequest) preparePublication(ctx context.Context) error {
	op.Unlock()
	if err := op.checkPublication(ctx); err != nil {
		return err
	}
	if err := op.transport.boundJSON(op.ctx); err != nil {
		return err
	}
	op.transport.checkPublication = op.checkPublication
	return nil
}

func (op *snajpagentDurableSendRequest) key(id string) inputdelivery.ManagedIntakeKey {
	ref := op.ref
	return inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id}
}

func (op *snajpagentDurableSendRequest) destination(ctx context.Context) (inputdelivery.ManagedIntakeDestination, error) {
	if op.member != nil {
		return op.member.destination, op.member.checkWrite(ctx)
	}
	lead, audience := op.lead, op.grant.audience
	if err := op.server.checkSnajpagentLeadSend(ctx, audience.receipt, lead); err != nil {
		return inputdelivery.ManagedIntakeDestination{}, err
	}
	// A pre-admission Drop tombstone needs custody but has no settings or
	// Stop selector. The store compares its exact destination incarnation.
	tombstone := inputdelivery.Digest("snajpagent-durable-drop-v2")
	return inputdelivery.ManagedIntakeDestination{
		Handle: audience.handle, ReceiptID: lead.binding.CreationReceiptID, ReceiptSHA256: audience.receiptSHA256,
		BindingRevision: lead.originalBinding.Revision, DeletionEpoch: audience.deletionEpoch, OwnerInstance: lead.custody.Owner.InstanceID,
		SettingsSHA256: tombstone, PolicySHA256: tombstone,
	}, nil
}

func (op *snajpagentDurableSendRequest) selectDestination(ctx context.Context, dest inputdelivery.ManagedIntakeDestination) (inputdelivery.ManagedIntakeDestination, error) {
	if op.member != nil {
		return dest, nil
	}
	target := stop.Target{Execution: dest.Handle, OriginalRoot: op.lead.custody.Owner.SessionID,
		BindingRevision: dest.BindingRevision, Owner: op.lead.custody.Owner}
	stopID, err := (stop.Store{Root: op.grant.audience.receipt.UserStateRoot}).ObserveIntakeBarrier(target)
	if err != nil {
		return dest, err
	}
	settings, policy, _, err := op.server.snajpagentDurableLeadFingerprints(ctx, op.lead, op.store)
	if err != nil {
		return dest, err
	}
	dest.StopOperationID, dest.SettingsSHA256, dest.PolicySHA256 = stopID, settings, policy
	return dest, nil
}

func snajpagentDurableSendSelection(destination inputdelivery.ManagedIntakeDestination) string {
	return inputdelivery.Digest([]any{"snajpagent-local-delivery-selection-v2", destination})
}

func (op *snajpagentDurableSendRequest) admitLocked(ctx context.Context) error {
	if ctx.Err() != nil || op.ctx.Err() != nil || op.server.operationContext.Err() != nil || op.checkClaims == nil {
		return sessionlaunch.ErrHeld
	}
	if op.member != nil {
		if !op.server.snajpagentDurableMemberConfigured() || op.server.config.SnajpagentNew.CheckOperator(op.ctx) != nil {
			return sessionlaunch.ErrHeld
		}
	} else if op.grant.ctx.Err() != nil || op.runtime.grants[op.grant.audience.receipt] != op.grant {
		return sessionlaunch.ErrHeld
	}
	return op.checkClaims()
}

func durableSendError(err error) error {
	var wire *backend.DeliveryError
	switch {
	case err == nil || errors.As(err, &wire):
		return err
	case errors.Is(err, inputdelivery.ErrNotFound):
		return &backend.DeliveryError{Code: "delivery_not_found"}
	case errors.Is(err, inputdelivery.ErrConflict):
		return &backend.DeliveryError{Code: "delivery_conflict"}
	case errors.Is(err, inputdelivery.ErrCapacity):
		return &backend.DeliveryError{Code: "delivery_capacity"}
	case errors.Is(err, sessionlaunch.ErrHeld):
		return &backend.DeliveryError{Code: "delivery_forbidden"}
	default:
		return &backend.DeliveryError{Code: "delivery_unavailable"}
	}
}

func (op *snajpagentDurableSendRequest) DeliveriesV2(ctx context.Context, _ backend.Identity) (backend.DeliveryCollectionV2, error) {
	const recentLimit = 100
	out := backend.DeliveryCollectionV2{Version: 2, Scope: op.identity.ScopeKey}
	key := op.key("")
	var rows []inputdelivery.ManagedIntake
	var err error
	if op.member != nil {
		rows, err = op.store.ListMemberIntake(ctx, key, op.member.destination, recentLimit)
	} else {
		rows, err = op.store.ListIntake(ctx, key, recentLimit)
	}
	if err != nil {
		return out, op.publishStatus(ctx, err)
	}
	if dest, err := op.destination(ctx); err == nil {
		out.Modes = []backend.DeliveryMode{backend.DeliverySend}
		if selected, err := op.selectDestination(ctx, dest); err == nil {
			out.CanEnqueue, out.Selection = true, snajpagentDurableSendSelection(selected)
		}
	}
	recent := 0
	for _, row := range slices.Backward(rows) {
		status, err := op.status(ctx, row)
		if err != nil {
			return out, op.publishStatus(ctx, err)
		}
		switch status.State {
		case backend.DeliverySent, backend.DeliveryNotSent, backend.DeliveryWithdrawn:
			if recent == recentLimit {
				continue
			}
			recent++
		}
		out.Entries = append(out.Entries, status)
	}
	slices.Reverse(out.Entries)
	return out, durableSendError(op.preparePublication(ctx))
}

func (op *snajpagentDurableSendRequest) DeliveryV2(ctx context.Context, _ backend.Identity, id string) (backend.DeliveryStatusV2, error) {
	return op.respond(ctx, op.store.LoadIntake, op.key(id))
}

func (op *snajpagentDurableSendRequest) AdmitDeliveryV2(ctx context.Context, _ backend.Identity, input backend.DeliveryRequestV2) (backend.DeliveryStatusV2, error) {
	if input.Mode != backend.DeliverySend || len(input.AttachmentIDs) != 0 || !validSnajpagentOrdinaryText(input.Message) {
		return backend.DeliveryStatusV2{}, &backend.DeliveryError{Code: "delivery_invalid"}
	}
	return op.respond(ctx, func(ctx context.Context, key inputdelivery.ManagedIntakeKey) (inputdelivery.ManagedIntake, error) {
		dest, err := op.destination(ctx)
		if err != nil {
			return inputdelivery.ManagedIntake{}, err
		}
		request := inputdelivery.ManagedIntakeRequest{
			Mode: inputdelivery.ManagedIntakeSend, Message: input.Message, SelectionSHA256: input.Selection,
		}
		selected, err := op.selectDestination(ctx, dest)
		if err != nil {
			// Without positive selection proof, recover only an existing ID.
			row, err := op.store.ResolvePlainIntake(ctx, key, dest, request, false, op.admitLocked)
			if errors.Is(err, inputdelivery.ErrNotFound) {
				return row, &backend.DeliveryError{Code: "delivery_unavailable"}
			}
			return row, err
		}
		if input.Selection != snajpagentDurableSendSelection(selected) {
			return op.store.ResolvePlainIntake(ctx, key, selected, request, true, op.admitLocked)
		}
		row, err := op.store.AdmitIntake(ctx, key, selected, request, op.admitLocked)
		if err == nil && row.State == inputdelivery.ManagedIntakeQueued {
			op.server.wakeSnajpagentDurableSend()
		}
		return row, err
	}, op.key(input.ClientUserMessageID))
}

func (op *snajpagentDurableSendRequest) DropDeliveryV2(ctx context.Context, _ backend.Identity, id string) (backend.DeliveryStatusV2, error) {
	return op.respond(ctx, func(ctx context.Context, key inputdelivery.ManagedIntakeKey) (inputdelivery.ManagedIntake, error) {
		dest, err := op.destination(ctx)
		if err != nil {
			return inputdelivery.ManagedIntake{}, err
		}
		row, err := op.store.DropIntake(ctx, key, dest, op.admitLocked)
		if err == nil && row.State == inputdelivery.ManagedIntakeDropped {
			op.server.wakeSnajpagentDurableSend()
		}
		return row, err
	}, op.key(id))
}

func (op *snajpagentDurableSendRequest) respond(ctx context.Context,
	read func(context.Context, inputdelivery.ManagedIntakeKey) (inputdelivery.ManagedIntake, error), key inputdelivery.ManagedIntakeKey,
) (backend.DeliveryStatusV2, error) {
	row, err := read(ctx, key)
	op.Unlock()
	if err != nil {
		return backend.DeliveryStatusV2{}, op.publishStatus(ctx, err)
	}
	out, err := op.status(ctx, row)
	if errors.Is(err, inputdelivery.ErrConflict) {
		// The worker may settle between loading a row and reading its link.
		// Refresh the exact row without repeating the mutation.
		row, err = op.store.LoadIntake(ctx, key)
		if err == nil {
			out, err = op.status(ctx, row)
		}
	}
	return out, op.publishStatus(ctx, err)
}

func (op *snajpagentDurableSendRequest) publishStatus(ctx context.Context, err error) error {
	if check := op.preparePublication(ctx); check != nil {
		return durableSendError(check)
	}
	return durableSendError(err)
}

func (op *snajpagentDurableSendRequest) status(ctx context.Context, row inputdelivery.ManagedIntake) (backend.DeliveryStatusV2, error) {
	out := backend.DeliveryStatusV2{Version: 2, Scope: op.identity.ScopeKey, Sequence: uint64(row.Sequence), ClientUserMessageID: row.Key.ID}
	if op.member != nil {
		current, saved := op.member.destination, row.Destination
		if current.Handle != saved.Handle || current.OwnerInstance != saved.OwnerInstance ||
			current.ReceiptID != saved.ReceiptID || current.ReceiptSHA256 != saved.ReceiptSHA256 ||
			current.DeletionEpoch != saved.DeletionEpoch {
			return out, sessionlaunch.ErrHeld
		}
	}
	if row.Request != nil {
		switch row.Request.Mode {
		case inputdelivery.ManagedIntakeSend:
			out.Mode = backend.DeliverySend
		case inputdelivery.ManagedIntakeSteer:
			out.Mode = backend.DeliverySteer
		case inputdelivery.ManagedIntakeQueue:
			out.Mode = backend.DeliveryQueue
		}
	}
	switch row.State {
	case inputdelivery.ManagedIntakeQueued:
		out.State = backend.DeliveryQueued
	case inputdelivery.ManagedIntakeDropped:
		out.State = backend.DeliveryWithdrawn
	case inputdelivery.ManagedIntakeNotSent:
		out.State = backend.DeliveryNotSent
	case inputdelivery.ManagedIntakeDispatching, inputdelivery.ManagedIntakeSent:
		attempt, err := op.store.LoadIntakeAttempt(ctx, row)
		if err != nil {
			return out, err
		}
		proof := attempt.InputProof
		switch {
		case proof.State == inputdelivery.ManagedProofAccepted:
			if out.Mode != backend.DeliverySend || proof.Event != "input_received" || proof.Sequence == 0 {
				return out, inputdelivery.ErrInvalid
			}
			out.State = backend.DeliverySent
			out.Receipt = &backend.DeliveryReceiptV2{EventKind: proof.Event, EventSequence: proof.Sequence, TurnID: proof.TurnID}
		case row.State == inputdelivery.ManagedIntakeSent:
			return out, inputdelivery.ErrInvalid
		case proof.State == inputdelivery.ManagedProofPending:
			out.State = backend.DeliveryPending
		case proof.State == inputdelivery.ManagedProofUnknown:
			out.State = backend.DeliveryUnknown
		default:
			out.State = backend.DeliveryDispatching
		}
	default:
		return out, inputdelivery.ErrInvalid
	}
	return out, nil
}

// Landing already holds the same local Ready and publication guards as status.
func (s *Server) setSnajpagentDurableSendLanding(ctx context.Context, data *pageData, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead) {
	if !s.snajpagentDurableSendConfigured() || !grant.audience.lookupSend || s.snajpagentDurableDirectWriter(lead) == nil {
		return
	}
	op := snajpagentDurableSendRequest{server: s, runtime: s.snajpagentHistory, grant: grant, lead: lead, publicationHeld: true}
	if op.checkPublication(ctx) != nil {
		return
	}
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		return
	}
	defer store.Close(context.WithoutCancel(ctx))
	available, err := store.IntakeAvailable(ctx)
	if err != nil || !available || op.checkPublication(ctx) != nil {
		return
	}
	op.store = store
	var selection string
	if destination, err := op.destination(ctx); err == nil {
		if selected, err := op.selectDestination(ctx, destination); err == nil {
			selection = snajpagentDurableSendSelection(selected)
		}
	}
	if op.checkPublication(ctx) == nil {
		data.ProtectedDurableDelivery = true
		data.ProtectedDeliverySelection = selection
	}
}

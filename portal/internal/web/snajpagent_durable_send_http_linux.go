package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

type snajpagentDurableSendKey struct{}
type snajpagentDurableComposerPostKey struct{}
type snajpagentResolveComposerKey struct{}
type snajpagentDeliveryQueueSequenceKey struct{}

const snajpagentDeliveryReceiptsHeader = "X-Workspace-Delivery-Receipts"

func isSnajpagentDurableSendOperation(operation string) bool {
	return operation == "deliveries" || strings.HasPrefix(operation, "deliveries/")
}

func (s *Server) snajpagentDurableSendConfigured() bool {
	installed := s.config.SnajpagentNew
	return installed != nil && installed.DurableSend && installed.GatewayTurns == GatewayTurnsWrite &&
		installed.CheckOperator != nil && s.snajpagentProtectedDirect() && s.snajpagentDurableSendReady() &&
		s.snajpagentHistory.services.protected.storeVersion == 2
}

func (s *Server) stageSnajpagentDurableSend(w http.ResponseWriter, req *http.Request) bool {
	refuse := func(status int) bool {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, http.StatusText(status), status) })
		return false
	}
	// Older servers reject all query strings on this route. Never turn
	// resolution into an ordinary admission during a rolling update.
	resolve := req.Method == http.MethodPost && req.URL.RawQuery == "resolve=missing"
	if req.URL.RawQuery != "" && !resolve || !snajpagentPrivateHTTP1(req) || len(req.TransferEncoding) != 0 {
		return refuse(http.StatusNotFound)
	}
	if req.Method == http.MethodGet {
		if !s.snajpagentHistoryIngress(req) {
			return refuse(http.StatusNotFound)
		}
		if values := req.Header.Values(snajpagentDeliveryReceiptsHeader); len(values) == 1 && values[0] == "queue-sequence" {
			*req = *req.WithContext(context.WithValue(req.Context(), snajpagentDeliveryQueueSequenceKey{}, true))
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
			body, status := stageSnajpagentHTTPBody(req.Context(), req, transport)
			if status != 0 {
				return refuse(status)
			}
			if resolve {
				req.URL.RawQuery = ""
				*req = *req.WithContext(context.WithValue(req.Context(), snajpagentResolveComposerKey{}, true))
			}
			if s.config.SnajpagentNew.DurableSendComposer {
				// Select the lock order only. The SDK validates the complete body.
				var post struct {
					Mode backend.DeliveryMode `json:"mode"`
				}
				if json.Unmarshal(body, &post) == nil &&
					(post.Mode == backend.DeliverySteer || post.Mode == backend.DeliveryQueue) {
					*req = *req.WithContext(context.WithValue(req.Context(), snajpagentDurableComposerPostKey{}, true))
				}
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
	lead            *snajpagentHistoryLead
	store           *inputdelivery.ManagedStore
	publicationHeld bool
	composerPost    bool
	resolveComposer bool
	recoveredSend   *snajpagentRecoveredSend
	queueSequence   bool

	readComposerContinuity func() (sessionlaunch.WriterContinuity, error)
	checkClaims            func() error
	releaseClaims          func()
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
	if grant == nil || grant.audience.archived || grant.audience.receipt != s.snajpagentHistoryScope(slug) ||
		!grant.audience.lookupSend && (!grant.audience.recovered || s.config.SnajpagentNew.CheckRecoveredDurableSend == nil) {
		return zero, sessionlaunch.ErrHeld
	}
	ref := grant.audience.handle.Conversation
	if ref.Member != "lead" || !filepath.IsAbs(filepath.Join(ref.Session.Workspace, "work", slug)) {
		return zero, sessionlaunch.ErrHeld
	}
	// The receipt namespace survives a portal restart and grant renewal.
	// The live browser grant is independently checked by Verify and through publication.
	scope := inputdelivery.Digest([]any{"snajpagent-durable-send-v2", ref.Session, ref.Member, ref.Incarnation})
	composerPost, _ := ctx.Value(snajpagentDurableComposerPostKey{}).(bool)
	resolve, _ := ctx.Value(snajpagentResolveComposerKey{}).(bool)
	if resolve && (!composerPost || grant.audience.recovered) {
		return zero, sessionlaunch.ErrHeld
	}
	queueSequence, _ := ctx.Value(snajpagentDeliveryQueueSequenceKey{}).(bool)
	op := &snajpagentDurableSendRequest{server: s, runtime: runtime, grant: grant, transport: transport, ctx: ctx,
		resolveComposer: resolve, composerPost: composerPost && !grant.audience.recovered, queueSequence: queueSequence,
		identity: backend.Identity{
			BackendID: string(ref.Backend), ScopeKey: scope, ConversationID: ref.NativeID,
			Directory: filepath.Join(ref.Session.Workspace, "work", slug), Generation: grant.audience.handle.Generation,
		},
	}
	target := conversation.BackendTarget{Identity: op.identity, Operations: backend.Operations{Verify: op, DeliveriesV2: op},
		Capabilities: conversation.Capabilities{DurableDeliveryV2: true}, Release: op.release}
	if mutation {
		target.MutationLock = op
	} else if !grant.audience.recovered {
		op.readComposerContinuity = sync.OnceValues(func() (sessionlaunch.WriterContinuity, error) {
			if err := op.checkPublication(ctx); err != nil {
				return sessionlaunch.WriterContinuity{}, err
			}
			return loadSnajpagentLeadWriterContinuity(ctx, grant.audience.receipt, op.lead.custody, nil)
		})
	}
	return target, nil
}

func (op *snajpagentDurableSendRequest) Verify(ctx context.Context, identity backend.Identity) error {
	if identity != op.identity || op.checkOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	scope := op.grant.audience.receipt
	lead, err := op.server.openProtectedHistoryLeadWithRoom(ctx, scope, nil, op.grant.audience.recovered)
	if err != nil {
		return err
	}
	op.lead = lead
	if lead.audience != op.grant.audience || lead.custody.Spec.Worker.WorkingDirectory != identity.Directory {
		return sessionlaunch.ErrHeld
	}
	if lead.recovered {
		op.recoveredSend, err = op.server.openSnajpagentRecoveredSend(ctx, lead)
		if err != nil {
			return err
		}
	} else if op.server.snajpagentDurableDirectWriter(lead) == nil {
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
	if !op.publicationHeld {
		return sessionlaunch.ErrHeld
	}
	return op.checkPublicationLocked(ctx)
}

func (op *snajpagentDurableSendRequest) checkPublicationLocked(ctx context.Context) error {
	scope := op.grant.audience.receipt
	if op.runtime.grants[scope] != op.grant ||
		!sameSnajpagentHistoryLock(op.lead.transition, op.server.config.TransitionLock) ||
		op.checkOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if op.recoveredSend != nil {
		return op.recoveredSend.check(ctx)
	}
	_, err := op.lead.admit(ctx, scope)
	return err
}

func (op *snajpagentDurableSendRequest) Lock(ctx context.Context) error {
	if op.composerPost {
		return op.checkPublication(ctx)
	}
	return op.lockClaims(ctx)
}

func (op *snajpagentDurableSendRequest) lockClaims(ctx context.Context) error {
	if err := op.checkPublication(ctx); err != nil {
		return err
	}
	scope := op.grant.audience.receipt
	store := snajpagentDeliveryStore{managed: op.store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2,
	}}
	// The existing reciprocal writer slot excludes Stop intent publication
	// and provider changes during this short local transaction.
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	check, unlock, err := op.server.lockSnajpagentWriterClaimsWithWait(ctx, wait, store, unix.LOCK_EX)
	if err != nil {
		return err
	}
	op.checkClaims, op.releaseClaims = check, unlock
	return nil
}

func (op *snajpagentDurableSendRequest) Unlock() {
	if op.releaseClaims != nil {
		op.releaseClaims()
		op.checkClaims, op.releaseClaims = nil, nil
	}
}

func (op *snajpagentDurableSendRequest) release() {
	if op.lead != nil {
		defer op.lead.release()
	}
	if op.publicationHeld {
		defer op.runtime.publication.RUnlock()
	}
	if op.store != nil {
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
	ref := op.grant.audience.handle.Conversation
	return inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id}
}

func (op *snajpagentDurableSendRequest) destination(ctx context.Context) (inputdelivery.ManagedIntakeDestination, error) {
	lead, audience := op.lead, op.grant.audience
	if op.recoveredSend != nil {
		if err := op.checkPublication(ctx); err != nil {
			return inputdelivery.ManagedIntakeDestination{}, err
		}
	}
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
	if op.recoveredSend != nil && op.recoveredSend.checkRoom(ctx) != nil {
		return dest, sessionlaunch.ErrHeld
	}
	return op.server.selectManagedDestination(ctx, op.lead, op.store, dest, op.recoveredSend)
}

func (s *Server) selectManagedDestination(ctx context.Context, lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore, dest inputdelivery.ManagedIntakeDestination, recovered *snajpagentRecoveredSend) (inputdelivery.ManagedIntakeDestination, error) {
	target := stop.Target{Execution: dest.Handle, OriginalRoot: lead.custody.Owner.SessionID,
		BindingRevision: dest.BindingRevision, Owner: lead.custody.Owner}
	stopID, err := (stop.Store{Root: lead.audience.receipt.UserStateRoot}).ObserveIntakeBarrier(target)
	if err != nil {
		return dest, err
	}
	settings, policy, _, err := s.snajpagentDurableLeadFingerprints(ctx, lead, store)
	if err != nil {
		return dest, err
	}
	if recovered != nil {
		policy = recovered.policyDigest(policy)
	}
	dest.StopOperationID, dest.SettingsSHA256, dest.PolicySHA256 = stopID, settings, policy
	return dest, nil
}

func snajpagentDurableSendSelection(destination inputdelivery.ManagedIntakeDestination) string {
	return inputdelivery.Digest([]any{"snajpagent-local-delivery-selection-v2", destination})
}

func (op *snajpagentDurableSendRequest) admitLocked(ctx context.Context) error {
	if ctx.Err() != nil || op.ctx.Err() != nil || op.server.operationContext.Err() != nil || op.grant.ctx.Err() != nil ||
		op.runtime.grants[op.grant.audience.receipt] != op.grant || op.checkClaims == nil {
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
	rows, err := op.store.ListIntake(ctx, op.key(""), recentLimit)
	if err != nil {
		return out, op.publishStatus(ctx, err)
	}
	priorHead := op.recoveredSend != nil && op.hasPriorIntakeHead(rows)
	if dest, err := op.destination(ctx); err == nil {
		out.Modes = []backend.DeliveryMode{backend.DeliverySend}
		if op.composerAllowed(backend.DeliverySteer) {
			out.Modes = append(out.Modes, backend.DeliverySteer)
		}
		if op.composerAllowed(backend.DeliveryQueue) {
			out.Modes = append(out.Modes, backend.DeliveryQueue)
		}
		if !priorHead {
			if selected, err := op.selectDestination(ctx, dest); err == nil {
				out.CanEnqueue, out.Selection = true, snajpagentDurableSendSelection(selected)
			}
		}
	}
	recent := 0
	for _, row := range slices.Backward(rows) {
		// A mounted recovered inbox owns only its current generation. Older
		// rows retain the same WAL order and are never adopted by the browser.
		if op.recoveredSend != nil && row.Destination.Handle != op.lead.audience.handle {
			continue
		}
		status, err := op.status(ctx, row, false)
		if err != nil {
			return out, op.publishStatus(ctx, err)
		}
		// An older tab requires a Queue ID in a sent receipt. Keep the
		// incompatible terminal receipt available by exact ID and leave
		// every outstanding row visible to both client versions.
		if !op.queueSequence && status.State == backend.DeliverySent && status.Mode == backend.DeliveryQueue &&
			status.Receipt != nil && status.Receipt.QueueID == "" {
			continue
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
	return op.respond(ctx, op.store.LoadIntake, op.key(id), true)
}

func (op *snajpagentDurableSendRequest) composerAllowed(mode backend.DeliveryMode) bool {
	if op.recoveredSend != nil {
		return false
	}
	installed := op.server.config.SnajpagentNew
	custody := op.lead.custody
	writer := installed.primaryPairedWriter(custody.Spec.Descriptor.AppStorePath)
	return installed.DurableSendComposer && op.server.snajpagentProtectedComposer() &&
		writer != nil && writer.AllowsFreshDurableComposer &&
		(snajpagentFixedGatewayFallback(custody.Spec.Worker, op.lead.receipt) ||
			mode == backend.DeliverySteer && op.lead.receipt.Request.Team == nil && op.lead.receipt.Request.Fork == nil && op.lead.receipt.Request.WholeFork == nil) &&
		(mode != backend.DeliveryQueue || installed.composerEnqueueAllowed(custody))
}

func (op *snajpagentDurableSendRequest) savedComposerIntake(ctx context.Context, key inputdelivery.ManagedIntakeKey,
	request inputdelivery.ManagedIntakeRequest,
) (inputdelivery.ManagedIntake, error) {
	row, err := op.store.LoadIntake(ctx, key)
	if err != nil {
		return row, err
	}
	if _, err := snajpagentDurableComposerTarget(op.lead, row.Destination); err != nil ||
		(row.Request != nil && !reflect.DeepEqual(*row.Request, request)) {
		return inputdelivery.ManagedIntake{}, inputdelivery.ErrConflict
	}
	return row, nil
}

func (op *snajpagentDurableSendRequest) admitComposer(ctx context.Context, key inputdelivery.ManagedIntakeKey,
	input backend.DeliveryRequestV2,
) (inputdelivery.ManagedIntake, error) {
	var zero inputdelivery.ManagedIntake
	request := inputdelivery.ManagedIntakeRequest{
		Mode: inputdelivery.ManagedIntakeMode(input.Mode), TurnID: input.TurnID, Message: input.Message, SelectionSHA256: input.Selection,
	}
	dest, err := op.destination(ctx)
	if err != nil {
		return zero, err
	}
	if len(input.AttachmentIDs) > 0 {
		request.AttachmentIDs = slices.Clone(input.AttachmentIDs)
		if op.resolveComposer {
			// Exclude the late POST before the exact lookup. A proved miss has
			// no file claim or native frame and never needs upload authority.
			if err := op.lockClaims(ctx); err != nil {
				return zero, err
			}
		}
		// Looking up a saved request must work even after payload loss.
		if saved, err := op.store.LoadIntake(ctx, key); err == nil {
			if saved.Request != nil {
				request.UploadClaimSHA256, request.WireSHA256 = saved.Request.UploadClaimSHA256, saved.Request.WireSHA256
			}
			return op.savedComposerIntake(ctx, key, request)
		} else if !errors.Is(err, inputdelivery.ErrNotFound) {
			return zero, err
		}
		if op.resolveComposer {
			marker := inputdelivery.Digest([]any{"unissued-steer-files", key, request})
			request.WireSHA256, request.UploadClaimSHA256 = marker, marker
			return op.store.ResolveComposerIntake(ctx, key, dest, request, op.admitLocked)
		}
		if !op.composerAllowed(input.Mode) || op.server.previewSteerFiles(ctx, op.lead, key.ID, &request) != nil {
			return zero, &backend.DeliveryError{Code: "delivery_invalid"}
		}
	}
	if op.resolveComposer {
		if err := op.lockClaims(ctx); err != nil {
			return zero, err
		}
		dest, err = op.destination(ctx)
		if err != nil {
			return zero, err
		}
		return op.store.ResolveComposerIntake(ctx, key, dest, request, op.admitLocked)
	}
	if saved, err := op.savedComposerIntake(ctx, key, request); !errors.Is(err, inputdelivery.ErrNotFound) {
		return saved, err
	}
	if !op.composerAllowed(input.Mode) {
		return zero, sessionlaunch.ErrHeld
	}
	dest, err = op.selectDestination(ctx, dest)
	if err != nil {
		return zero, err
	}

	// Native observation holds publication only at its custody checks.
	// The short write path below repeats local authorization and selection.
	op.publicationHeld = false
	op.runtime.publication.RUnlock()
	verifyErr := op.server.verifySnajpagentDurableComposerOffer(ctx, op.lead, op.grant, dest,
		input.Mode, input.TurnID, input.Selection, func(ctx context.Context) error {
			op.runtime.publication.RLock()
			defer op.runtime.publication.RUnlock()
			return op.checkPublicationLocked(ctx)
		})
	op.runtime.publication.RLock()
	op.publicationHeld = true
	if err := op.checkPublication(ctx); err != nil {
		return zero, err
	}
	if verifyErr != nil {
		// If another exact POST won during passive proof, return its receipt.
		if saved, err := op.savedComposerIntake(ctx, key, request); !errors.Is(err, inputdelivery.ErrNotFound) {
			return saved, err
		}
		return zero, composerIntakeOfferError(verifyErr)
	}
	if err := op.lockClaims(ctx); err != nil {
		return zero, err
	}
	current, err := op.destination(ctx)
	if err != nil {
		return zero, err
	}
	current, err = op.selectDestination(ctx, current)
	if err != nil {
		return zero, err
	}
	if current != dest {
		if saved, err := op.savedComposerIntake(ctx, key, request); !errors.Is(err, inputdelivery.ErrNotFound) {
			return saved, err
		}
		return zero, composerIntakeOfferError(errSnajpagentDurableComposerOfferChanged)
	}
	if err := op.checkPublication(ctx); err != nil {
		return zero, err
	}
	if !op.composerAllowed(input.Mode) {
		return zero, sessionlaunch.ErrHeld
	}
	return op.enqueue(ctx, key, dest, request)
}

func (op *snajpagentDurableSendRequest) enqueue(ctx context.Context, key inputdelivery.ManagedIntakeKey, dest inputdelivery.ManagedIntakeDestination, request inputdelivery.ManagedIntakeRequest) (inputdelivery.ManagedIntake, error) {
	row, fresh, err := op.store.AdmitIntakeOnce(ctx, key, dest, request, op.admitLocked)
	if err == nil && row.State == inputdelivery.ManagedIntakeQueued {
		if fresh {
			op.server.continueSnajpagentWork(key.Session)
		}
		op.server.wakeSnajpagentDurableSend()
	}
	return row, err
}

func composerIntakeOfferError(err error) error {
	if errors.Is(err, errSnajpagentDurableComposerOfferChanged) {
		return &backend.DeliveryError{Code: "delivery_selection_changed"}
	}
	return err
}

func (op *snajpagentDurableSendRequest) AdmitDeliveryV2(ctx context.Context, _ backend.Identity, input backend.DeliveryRequestV2) (backend.DeliveryStatusV2, error) {
	if op.composerPost && (len(input.AttachmentIDs) == 0 || input.Mode == backend.DeliverySteer) &&
		snajpagentDurableComposerAction(inputdelivery.ManagedIntakeMode(input.Mode), input.TurnID) != "" &&
		(input.Message != "" || len(input.AttachmentIDs) > 0) && snajpagentPlainDirectCaption(input.Message) &&
		(op.server.uploadStore == nil || op.server.uploadStore.ValidateInitialText(input.Message) == nil) {
		return op.respond(ctx, func(ctx context.Context, key inputdelivery.ManagedIntakeKey) (inputdelivery.ManagedIntake, error) {
			return op.admitComposer(ctx, key, input)
		}, op.key(input.ClientUserMessageID), false)
	}
	if op.resolveComposer || input.Mode != backend.DeliverySend || len(input.AttachmentIDs) != 0 || !validSnajpagentOrdinaryText(input.Message) ||
		op.recoveredSend != nil && input.TurnID != "" {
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
		if op.recoveredSend != nil {
			rows, err := op.store.ListIntake(ctx, key, 0)
			if err != nil {
				return inputdelivery.ManagedIntake{}, err
			}
			if op.hasPriorIntakeHead(rows) {
				row, err := op.store.ResolvePlainIntake(ctx, key, selected, request, false, op.admitLocked)
				if errors.Is(err, inputdelivery.ErrNotFound) {
					return row, &backend.DeliveryError{Code: "delivery_unavailable"}
				}
				return row, err
			}
		}
		if input.Selection != snajpagentDurableSendSelection(selected) {
			return op.store.ResolvePlainIntake(ctx, key, selected, request, true, op.admitLocked)
		}
		return op.enqueue(ctx, key, selected, request)
	}, op.key(input.ClientUserMessageID), false)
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
	}, op.key(id), false)
}

func (op *snajpagentDurableSendRequest) respond(ctx context.Context,
	read func(context.Context, inputdelivery.ManagedIntakeKey) (inputdelivery.ManagedIntake, error), key inputdelivery.ManagedIntakeKey,
	exactLookup bool,
) (backend.DeliveryStatusV2, error) {
	row, err := read(ctx, key)
	op.Unlock()
	if err != nil {
		return backend.DeliveryStatusV2{}, op.publishStatus(ctx, err)
	}
	out, err := op.status(ctx, row, exactLookup)
	if errors.Is(err, inputdelivery.ErrConflict) {
		// The worker may settle between loading a row and reading its link.
		// Refresh the exact row without repeating the mutation.
		row, err = op.store.LoadIntake(ctx, key)
		if err == nil {
			out, err = op.status(ctx, row, exactLookup)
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

func (op *snajpagentDurableSendRequest) status(ctx context.Context, row inputdelivery.ManagedIntake, exactLookup bool) (backend.DeliveryStatusV2, error) {
	out := backend.DeliveryStatusV2{Version: 2, Scope: op.identity.ScopeKey, Sequence: uint64(row.Sequence), ClientUserMessageID: row.Key.ID}
	if op.recoveredSend != nil {
		if row.Destination.Handle != op.lead.audience.handle {
			if !exactLookup || row.Key != op.key(row.Key.ID) || !snajpagentRecoveredPlainIntake(row.Request) ||
				(row.State != inputdelivery.ManagedIntakeSent && row.State != inputdelivery.ManagedIntakeNotSent &&
					row.State != inputdelivery.ManagedIntakeDispatching) {
				return out, inputdelivery.ErrNotFound
			}
			receipt, err := readSnajpagentPriorDurableReceipt(ctx, op.lead, op.store, row,
				op.recoveredSend.writers, op.recoveredSend.check)
			if err != nil {
				return out, err
			}
			out.Mode = backend.DeliverySend
			switch receipt.Status {
			case sessionview.Committed:
				if receipt.Event != "input_received" || receipt.Sequence == 0 {
					return out, inputdelivery.ErrInvalid
				}
				out.State = backend.DeliverySent
				out.Receipt = &backend.DeliveryReceiptV2{EventKind: receipt.Event, EventSequence: receipt.Sequence}
			case sessionview.Rejected:
				out.State = backend.DeliveryNotSent
			default:
				return out, inputdelivery.ErrInvalid
			}
			return out, nil
		}
		if err := op.checkRecoveredSendStatus(ctx, row); err != nil {
			return out, err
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
		if out.Mode != backend.DeliverySend {
			if err := op.checkComposerStatus(ctx, row, attempt); err != nil {
				return out, err
			}
		}
		proof := attempt.InputProof
		switch {
		case proof.State == inputdelivery.ManagedProofAccepted:
			switch out.Mode {
			case backend.DeliverySend:
				if proof.Event != "input_received" {
					return out, inputdelivery.ErrInvalid
				}
			case backend.DeliverySteer:
				if proof.Event != "steering_added" || proof.TurnID != row.Request.TurnID {
					return out, inputdelivery.ErrInvalid
				}
			case backend.DeliveryQueue:
				if proof.Event != "future_turn_queued" || proof.TurnID != "" {
					return out, inputdelivery.ErrInvalid
				}
			default:
				return out, inputdelivery.ErrInvalid
			}
			if proof.Sequence == 0 {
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

// A GET may publish a saved receipt from a sealed predecessor. Keep the
// live link check for mutations and for every row still bound to this owner.
func (op *snajpagentDurableSendRequest) checkComposerStatus(ctx context.Context, row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt) error {
	lead := op.lead
	dest := row.Destination
	if op.readComposerContinuity == nil || dest.OwnerInstance == lead.custody.Owner.InstanceID {
		_, err := snajpagentDurableComposerLink(lead, row, attempt)
		return err
	}
	ref := lead.audience.handle.Conversation
	if dest.Handle.Conversation != ref || dest.Handle.Generation != dest.OwnerInstance ||
		dest.ReceiptID != lead.receipt.ReceiptID || dest.ReceiptSHA256 != lead.audience.receiptSHA256 ||
		dest.DeletionEpoch != lead.audience.deletionEpoch || dest.BindingRevision != lead.originalBinding.Revision {
		return inputdelivery.ErrConflict
	}
	detail, err := snajpagentSavedComposerIntake(ctx, op.store, row, attempt)
	if err != nil {
		return err
	}
	continuity, err := op.readComposerContinuity()
	issuer := ownerlaunch.Owner{SessionID: attempt.Claim.SessionID, InstanceID: attempt.Claim.InstanceID,
		BootID: detail.Boot, PID: detail.PID, StartTicks: detail.Start}
	if err != nil || continuity.Owner != lead.custody.Owner ||
		!snajpagentHistoricalDeliveryInterval(continuity, lead.originalBinding, ref, attempt, issuer) {
		return inputdelivery.ErrConflict
	}
	return nil
}

// Landing already holds the same local Ready and publication guards as status.
func (s *Server) setSnajpagentDurableSendLanding(ctx context.Context, data *pageData, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead) {
	if !s.snajpagentDurableSendConfigured() {
		return
	}
	op := snajpagentDurableSendRequest{server: s, runtime: s.snajpagentHistory, grant: grant, lead: lead, publicationHeld: true}
	if lead.recovered {
		if op.checkOperator(ctx) != nil {
			return
		}
		var err error
		op.recoveredSend, err = s.openSnajpagentRecoveredSend(ctx, lead)
		if err != nil {
			return
		}
	} else if !grant.audience.lookupSend || s.snajpagentDurableDirectWriter(lead) == nil {
		return
	}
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
	var priorHead bool
	if op.recoveredSend != nil {
		rows, err := store.ListIntake(ctx, op.key(""), 0)
		priorHead = err != nil || op.hasPriorIntakeHead(rows)
	}
	var selection string
	if !priorHead {
		if destination, err := op.destination(ctx); err == nil {
			if selected, err := op.selectDestination(ctx, destination); err == nil {
				selection = snajpagentDurableSendSelection(selected)
			}
		}
	}
	if op.checkPublication(ctx) == nil {
		data.ProtectedDurableDelivery = true
		data.ProtectedDeliverySelection = selection
		if op.recoveredSend != nil {
			data.ProtectedRecoveredDeliveryKey = op.recoveredSend.browserKey(lead)
		}
	}
}

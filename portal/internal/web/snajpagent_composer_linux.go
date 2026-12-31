package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const snajpagentQueueFrontierHeader = "X-Workspace-Queue-Frontier"
const snajpagentSteerFrontierHeader = "X-Workspace-Steer-Frontier"

func (p snajpagentQueueProjection) offer(action inputdelivery.ComposerAction, turn string) string {
	exact, err := json.Marshal(struct {
		Action inputdelivery.ComposerAction
		Turn   string
		Target string
	}{
		Action: action, Turn: turn, Target: p.entryID(sessionview.QueueTarget{}),
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, p.key[:])
	mac.Write([]byte("dev-workspace/snajpagent/composer-offer-v1\x00"))
	mac.Write(exact)
	return hex.EncodeToString(mac.Sum(nil))
}

// The retained fixed gateway Full writer can still offer steering after
// losing strict History coverage for a queued turn.
func (installed *SnajpagentNewServices) composerEnqueueAllowed(lead sessionlaunch.LeadCustody) bool {
	worker := lead.Spec.Worker
	return !worker.FixedPrimarySelection || !worker.NativeTeamFallback ||
		!installed.isRetainedPairedWriter(lead.Spec.Descriptor.AppStorePath)
}

func (installed *SnajpagentNewServices) isRetainedPairedWriter(app string) bool {
	if installed == nil || app == "" {
		return false
	}
	pair := installed.RetainedPairedWriter
	if installed.HoldPairedQueue {
		pair = installed.PairedWriter
	}
	return pair != nil && pair.PackageRoot == app
}

type snajpagentComposerInput struct {
	action             inputdelivery.ComposerAction
	id, text, selector string
	retry              bool
}

func (op *snajpagentWebDirect) sendComposer(ctx context.Context, id backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
	input := snajpagentComposerInput{id: request.ClientUserMessageID, text: request.Message, selector: op.selection, retry: request.Retry}
	switch request.Delivery {
	case "followUp":
		input.action = inputdelivery.ComposerEnqueue
	case "steer":
		input.action = inputdelivery.ComposerSteer
	}
	if input.action == "" || request.ActionContext != "" {
		return backend.SendResult{Outcome: backend.Unknown}, sessionlaunch.ErrHeld
	}
	return op.composer(ctx, id, input)
}

func (op *snajpagentWebDirect) MutateQueue(ctx context.Context, id backend.Identity, request backend.QueueMutationRequest) (backend.SendResult, error) {
	input := snajpagentComposerInput{action: inputdelivery.ComposerAction(request.Action), id: request.ClientUserMessageID,
		text: request.Message, selector: request.QueuedSubmissionID, retry: request.Retry}
	if input.action != inputdelivery.ComposerEdit && input.action != inputdelivery.ComposerWithdraw {
		return backend.SendResult{Outcome: backend.Unknown}, sessionlaunch.ErrHeld
	}
	return op.composer(ctx, id, input)
}

func (op *snajpagentWebDirect) composer(ctx context.Context, id backend.Identity, input snajpagentComposerInput) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if !op.held || id != op.identity || op.prepared != nil || !op.server.snajpagentProtectedComposer() ||
		!messageDigestPattern.MatchString(input.selector) || !queueClientMessageIDPattern.MatchString(input.id) ||
		(input.action == inputdelivery.ComposerWithdraw && input.text != "") ||
		(input.action != inputdelivery.ComposerWithdraw && (!validCreationRequestText(input.text, session.MaxMessageBytes) ||
			!snajpagentPlainDirectCaption(input.text))) {
		return held, sessionlaunch.ErrHeld
	}
	ctx, cancel := op.sendContext(ctx, !input.retry && input.action == inputdelivery.ComposerSteer)
	defer cancel()
	operator := op.server.config.SnajpagentNew.CheckOperator
	read := func(ctx context.Context) error {
		if err := operator(ctx); err != nil {
			return err
		}
		return op.recheck(ctx)
	}
	if err := read(ctx); err != nil {
		return held, err
	}
	ref := op.grant.audience.handle.Conversation
	if op.store == nil {
		var err error
		op.store, err = inputdelivery.OpenProvisionedManaged(ctx, op.server.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
			WorkspaceName: op.server.config.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: 2,
		}, func(_ context.Context, run func() error) error { return run() })
		if err != nil {
			return held, err
		}
	}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session, Member: ref.Member,
		Conversation: ref.Incarnation, ExternalID: input.id}
	direct := key
	direct.Kind = inputdelivery.ManagedDirect
	if _, err := op.store.Load(ctx, direct); !errors.Is(err, inputdelivery.ErrNotFound) {
		return held, errors.Join(sessionlaunch.ErrConflict, err)
	}
	row, err := op.store.Load(ctx, key)
	if err != nil && !errors.Is(err, inputdelivery.ErrNotFound) {
		return held, err
	}
	if err := read(ctx); err != nil {
		return held, err
	}
	delivery := snajpagentDirectDelivery{key: key, store: op.store, checkRead: read,
		access: snajpagentDirectAccess{inputEvent: &op.inputEvent}}
	var result backend.SendResult
	renewMissing := input.retry && input.action == inputdelivery.ComposerSteer &&
		errors.Is(err, inputdelivery.ErrNotFound) && op.wantsSendLookupRenewal(ctx, input.id, input.text)
	if renewMissing {
		result, err = backend.SendResult{Outcome: backend.NotSubmitted, Retryable: true}, nil
	} else if input.retry {
		if errors.Is(err, inputdelivery.ErrNotFound) {
			return held, sessionlaunch.ErrHeld
		}
		result, err = op.recoverComposer(ctx, input, row, delivery)
	} else {
		if err == nil {
			return held, sessionlaunch.ErrConflict
		}
		result, err = op.issueComposer(ctx, input, delivery)
		if err == nil && result.Outcome == backend.Accepted &&
			(input.action == inputdelivery.ComposerEnqueue || input.action == inputdelivery.ComposerSteer) {
			op.server.continueSnajpagentWork(ref.Session)
		}
	}
	busy := !input.retry && result.Outcome == backend.NotSubmitted && errors.Is(err, sessionview.ErrControllerBusy)
	if err != nil && !busy {
		return held, err
	}
	if err := op.closeAttachmentStore(ctx); err != nil {
		return held, err
	}
	if (!input.retry && op.checkAction(ctx) != nil) || read(ctx) != nil {
		return held, sessionlaunch.ErrHeld
	}
	op.sendRenewal = !input.retry && input.action == inputdelivery.ComposerSteer &&
		result.Outcome == backend.NotSubmitted && result.Retryable
	op.transport.checkPublication = operator
	if renewMissing {
		if err := op.markSendLookupRenewal(ctx); err != nil {
			return held, err
		}
	}
	return op.publishSend(ctx, result, busy)
}

func (op *snajpagentWebDirect) recoverComposer(ctx context.Context, input snajpagentComposerInput,
	row inputdelivery.ManagedAttempt, delivery snajpagentDirectDelivery,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	lead := op.lead.custody
	var detail snajpagentComposerDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil || !row.InputIssued || row.Retired || row.Claim == nil ||
		row.Intent.ComposerAction != input.action || row.Intent.Wire != input.text || row.Intent.Selection != input.selector ||
		row.Intent.BindingRevision != op.lead.originalBinding.Revision || detail.Schema != 1 ||
		detail.ReceiptID != op.lead.receipt.ReceiptID || detail.ReceiptSHA256 != op.grant.audience.receiptSHA256 ||
		!detail.Settings.valid() || detail.StopOperation != "" && !snajpagentNativeID.MatchString(detail.StopOperation) ||
		((input.action == inputdelivery.ComposerEdit || input.action == inputdelivery.ComposerWithdraw) != (detail.Queue != nil)) {
		return held, sessionlaunch.ErrConflict
	}
	canonical, err := json.Marshal(detail)
	if err != nil || !bytes.Equal(canonical, row.Intent.Detail) {
		return held, sessionlaunch.ErrConflict
	}
	issuer := ownerlaunch.Owner{SessionID: row.Claim.SessionID, InstanceID: row.Claim.InstanceID,
		PID: detail.PID, StartTicks: detail.Start, BootID: detail.Boot}
	if issuer != lead.Owner {
		if detail.Queue != nil {
			identity := sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID}
			if _, err := sessionview.NewQueueMutationRequest(identity, row.Claim.RequestID, row.Intent.ControllerGeneration,
				sessionview.QueueMutationAction(input.action), *detail.Queue, input.text); err != nil {
				return held, err
			}
		}
		var evidence snajpagentDirectProofDetail
		if json.Unmarshal(row.InputProof.Detail, &evidence) != nil || evidence.Schema != 1 {
			return held, sessionlaunch.ErrConflict
		}
		encoded, err := json.Marshal(evidence)
		if err != nil || !bytes.Equal(encoded, row.InputProof.Detail) {
			return held, sessionlaunch.ErrConflict
		}
		result, err := recoverSnajpagentHistoricalDelivery(ctx, op.lead, op.store, row, issuer, delivery.checkRead)
		if err != nil {
			return result, err
		}
		return delivery.withInputEvent(result, row.InputProof.Sequence, row.InputProof.Event), nil
	}
	client, peer, _, err := op.server.connectSnajpagentProtectedOwner(ctx, lead)
	if err != nil {
		return held, err
	}
	defer client.Close()
	check := func(ctx context.Context) error { return errors.Join(peer(ctx), delivery.checkRead(ctx)) }
	if err := check(ctx); err != nil {
		return held, err
	}
	exchange, err := bindSnajpagentComposerNative(client, row, detail)
	if err != nil {
		return held, err
	}
	got, err := exchange.lookup(ctx)
	if err != nil {
		return held, err
	}
	return retainSnajpagentComposer(ctx, delivery, &row, got, check)
}

func (op *snajpagentWebDirect) issueComposer(ctx context.Context, input snajpagentComposerInput,
	delivery snajpagentDirectDelivery,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	lead, srv := op.lead.custody, op.server
	if op.checkAction(ctx) != nil || delivery.checkRead(ctx) != nil ||
		(input.text != "" && srv.uploadStore != nil && srv.uploadStore.ValidateInitialText(input.text) != nil) {
		return held, sessionlaunch.ErrHeld
	}
	var rawID [16]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		return held, err
	}
	requestID := hex.EncodeToString(rawID[:])
	store := snajpagentDeliveryStore{managed: op.store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: srv.config.WorkspaceName, Workspace: delivery.key.Session.Workspace, StoreVersion: 2,
	}}
	handle := op.grant.audience.handle
	client, peer, group, err := srv.connectSnajpagentProtectedOwner(ctx, lead)
	if err != nil {
		return held, err
	}
	defer client.Close()
	read := func(ctx context.Context) error { return errors.Join(peer(ctx), delivery.checkRead(ctx)) }
	state, err := client.NextState(ctx)
	if err != nil || !snajpagentStopExecution(lead, state) {
		return held, sessionlaunch.ErrHeld
	}
	selection, err := srv.snajpagentComposerSelection(ctx, op.lead, state)
	if err != nil {
		return held, err
	}
	services := op.runtime.services.protected
	action := func(ctx context.Context) error {
		if services.admitSend == nil || op.checkAction(ctx) != nil ||
			services.admitSend(ctx, op.grant.audience.receipt, lead, selection) != nil {
			return sessionlaunch.ErrHeld
		}
		return read(ctx)
	}
	if err := action(ctx); err != nil {
		return held, err
	}
	if input.action == inputdelivery.ComposerEnqueue && !srv.config.SnajpagentNew.composerEnqueueAllowed(lead) {
		return backend.SendResult{Outcome: backend.NotSubmitted}, nil
	}
	target := stop.Target{Execution: handle, OriginalRoot: lead.Owner.SessionID, BindingRevision: op.lead.originalBinding.Revision, Owner: lead.Owner}
	bound := snajpagentStopBound(state)
	settled, _, err := srv.readSnajpagentLiveSettledStop(ctx, op.lead, target, group, state, read)
	if err != nil {
		return held, err
	}
	if err := srv.checkSnajpagentDirectStopClaims(ctx, op.transition, store, op.lead.writerCustody(), target, settled, requestID); err != nil {
		return held, err
	}
	projection := snajpagentQueueProjection{key: op.runtime.key, grant: op.grant, target: target,
		selection: selection, settled: settled.OperationID, revision: op.lead.binding.Revision, editable: true}
	feature, turn := "", ""
	switch input.action {
	case inputdelivery.ComposerEnqueue:
		feature = "queue"
		if !state.Active || !client.Supports(sessionview.QueueReadCapability) {
			return held, sessionlaunch.ErrHeld
		}
	case inputdelivery.ComposerSteer:
		feature, turn = string(sessionview.TurnSteer), state.ActiveTurnID
		if state.Active && !snajpagentNativeID.MatchString(turn) || !state.Active && turn != "" {
			return held, sessionlaunch.ErrHeld
		}
	case inputdelivery.ComposerEdit, inputdelivery.ComposerWithdraw:
		feature = sessionview.QueueMutateCapability
		if !client.Supports(sessionview.QueueReadCapability) {
			return held, sessionlaunch.ErrHeld
		}
	}
	if !client.Supports(feature) || !client.Supports("receipts") {
		return held, sessionview.ErrUnsupported
	}
	renewableSteer := input.action == inputdelivery.ComposerSteer && op.allowsSendRenewal(input.id, input.text)
	unsent := backend.SendResult{Outcome: backend.NotSubmitted, Retryable: renewableSteer}
	if input.action == inputdelivery.ComposerSteer && !state.Active {
		// The displayed offer has no target on this proved idle owner. The
		// fresh key missed under exclusion and no controller was acquired.
		return unsent, nil
	}
	if turn != "" || input.action == inputdelivery.ComposerEnqueue {
		if !hmac.Equal([]byte(projection.offer(input.action, turn)), []byte(input.selector)) {
			return unsent, nil
		}
	}
	controller, err := client.AcquireControllerWithReserveRefusal(ctx)
	if err != nil {
		if renewableSteer && errors.Is(err, sessionview.ErrControllerBusy) && !errors.Is(err, sessionview.ErrControllerReservationBusy) {
			return held, err
		}
		if errors.Is(err, sessionview.ErrControllerBusy) && action(ctx) == nil {
			return unsent, sessionview.ErrControllerBusy
		}
		return held, err
	}
	detail := snajpagentComposerDetail{Schema: 1, Boot: lead.Owner.BootID, PID: lead.Owner.PID, Start: lead.Owner.StartTicks,
		ReceiptID: op.lead.receipt.ReceiptID, ReceiptSHA256: op.grant.audience.receiptSHA256,
		Settings: savedSnajpagentComposerSelection(selection), StopOperation: settled.OperationID}
	switch input.action {
	case inputdelivery.ComposerEnqueue:
		// Reobserve under the controller. The qualified native Queue commit
		// preserves a held backlog even if streaming W advances.
		if _, err := client.ReadQueuePage(ctx, client.Identity(), nil); err != nil {
			return held, err
		}
	case inputdelivery.ComposerEdit, inputdelivery.ComposerWithdraw:
		entries, err := projection.read(ctx, client, sessionview.DirectWatermark{})
		if err != nil {
			return held, err
		}
		for _, entry := range entries {
			if hmac.Equal([]byte(entry.row.ID), []byte(input.selector)) &&
				(input.action == inputdelivery.ComposerWithdraw || entry.row.Editable != nil && *entry.row.Editable) {
				detail.Queue = &entry.target
				break
			}
		}
		if detail.Queue == nil {
			return backend.SendResult{Outcome: backend.NotSubmitted}, nil
		}
	}
	detailJSON, err := json.Marshal(detail)
	if err != nil {
		return held, err
	}
	row := inputdelivery.ManagedAttempt{
		Schema: 1, Key: delivery.key,
		Claim: &inputdelivery.ManagedClaim{SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID, RequestID: requestID},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: input.action, Caller: delivery.key.Member,
			Target: delivery.key.Conversation, Incarnation: delivery.key.Conversation, BindingRevision: op.lead.originalBinding.Revision, Selection: input.selector,
			Operation: input.id, Wire: input.text, TurnID: turn, ControllerGeneration: controller.Generation,
			Frontier: inputdelivery.ManagedFrontier(bound), TextSHA256: inputdelivery.ManagedTextSHA256(input.text), Detail: detailJSON},
	}
	exchange, err := bindSnajpagentComposerNative(client, row, detail)
	if err != nil {
		return held, err
	}
	// The native request ID must miss under the original bound controller.
	// Use the basic receipt lookup to notice a claim of any admission kind.
	prior, err := client.LookupReceipt(ctx, requestID)
	if err != nil || prior.Status != sessionview.Unknown || action(ctx) != nil {
		return held, sessionlaunch.ErrHeld
	}
	if err := recheckSnajpagentComposerEnrollment(ctx, srv.config.SnajpagentNew, state, selection, input.action, action, lead.Spec.Worker, op.lead.receipt); err != nil {
		if action(ctx) == nil {
			return backend.SendResult{Outcome: backend.NotSubmitted}, nil
		}
		return held, err
	}
	if err := delivery.save(ctx, nil, row); err != nil {
		if errors.Is(err, inputdelivery.ErrComposerIntakeHead) && action(ctx) == nil {
			return backend.SendResult{Outcome: backend.NotSubmitted}, nil
		}
		return held, err
	}
	issued := row
	issued.InputIssued = true
	if err := action(ctx); err != nil {
		return held, err
	}
	if err := delivery.save(ctx, &row, issued); err != nil {
		if !errors.Is(err, inputdelivery.ErrComposerIntakeHead) || action(ctx) != nil {
			return held, err
		}
		// Intake won between reservation and issue. Preserve the exact
		// claim as never issued before returning the draft to the caller.
		retired := row
		retired.Retired = true
		if retireErr := delivery.save(ctx, &row, retired); retireErr != nil {
			return held, errors.Join(err, retireErr)
		}
		return backend.SendResult{Outcome: backend.NotSubmitted}, nil
	}
	if err := action(ctx); err != nil {
		return held, err
	}
	if err := recheckSnajpagentComposerEnrollment(ctx, srv.config.SnajpagentNew, state, selection, input.action, action, lead.Spec.Worker, op.lead.receipt); err != nil {
		return held, err
	}
	// Only the original Steer Send can enter this passive path, once the
	// issued claim is durable and dispatch has returned an uncertain outcome.
	recoverSteer := func(cause error) (backend.SendResult, error) {
		if input.action != inputdelivery.ComposerSteer {
			return held, cause
		}
		_ = client.Close()
		return op.recoverIssuedSend(ctx, delivery.store, issued, cause, func(ctx context.Context, saved inputdelivery.ManagedAttempt) (backend.SendResult, error) {
			delivery.checkRead = op.checkIssuedSendReceipt
			return op.recoverComposer(ctx, input, saved, delivery)
		})
	}
	got, err := exchange.dispatch(ctx, controller, nil)
	if err != nil {
		return recoverSteer(err)
	}
	result, err := retainSnajpagentComposer(ctx, delivery, &issued, got, read)
	if err != nil {
		return recoverSteer(errors.Join(sessionlaunch.ErrHeld, err))
	}
	if action(ctx) != nil {
		if result.Outcome == backend.Pending && ctx.Err() != nil {
			return recoverSteer(sessionlaunch.ErrHeld)
		}
		return held, sessionlaunch.ErrHeld
	}
	if result.Outcome == backend.Unknown {
		return recoverSteer(nil)
	}
	if result.Outcome != backend.Pending {
		return result, nil
	}
	got, err = exchange.await(ctx)
	if err != nil {
		return recoverSteer(err)
	}
	result, err = retainSnajpagentComposer(ctx, delivery, &issued, got, read)
	if input.action == inputdelivery.ComposerSteer && (err != nil || result.Outcome == backend.Unknown || result.Outcome == backend.Pending) {
		return recoverSteer(err)
	}
	return result, err
}

// The caller still owns destination and lifecycle exclusion. This window can
// retain an already issued receipt after delivery is interrupted. Publication
// still requires the original request, and this window cannot issue input.
func (op *snajpagentWebDirect) recoverIssuedSend(parent context.Context, store *inputdelivery.ManagedStore,
	issued inputdelivery.ManagedAttempt, cause error,
	lookup func(context.Context, inputdelivery.ManagedAttempt) (backend.SendResult, error),
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), time.Second)
	stopServer := context.AfterFunc(op.server.operationContext, cancel)
	stopGrant := context.AfterFunc(op.grant.ctx, cancel)
	defer func() { stopServer(); stopGrant(); cancel() }()
	if err := op.checkIssuedSendReceipt(ctx); err != nil {
		return held, errors.Join(cause, err)
	}
	saved, err := store.Load(ctx, issued.Key)
	original := saved
	original.InputProof = issued.InputProof
	if err != nil || !issued.InputIssued || issued.Retired || issued.Claim == nil || !reflect.DeepEqual(original, issued) {
		return held, errors.Join(cause, err, sessionlaunch.ErrHeld)
	}
	result, err := lookup(ctx, saved)
	if err != nil || result.Outcome != backend.Accepted && result.Outcome != backend.NotSubmitted {
		return held, errors.Join(cause, err)
	}
	return result, nil
}

func (op *snajpagentWebDirect) checkIssuedSendReceipt(ctx context.Context) error {
	installed := op.server.config.SnajpagentNew
	if !op.held || ctx.Err() != nil || op.server.operationContext.Err() != nil || op.grant.ctx.Err() != nil ||
		installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	return op.recheckCustodyLocked(ctx)
}

func snajpagentComposerDependsOnEnrollment(installed *SnajpagentNewServices, selection snajpagentFrontierSelection, worker supervisor.WorkerRequest) bool {
	if worker.HostContextSHA256 != "" {
		return worker.NativeTeamFallback || worker.NativeDirect
	}
	return selection.Provider == string(providerconfig.Subscription) ||
		installed.SelectionMenu != nil && installed.SelectionMenu.Fallback != nil
}

func recheckSnajpagentComposerEnrollment(ctx context.Context, installed *SnajpagentNewServices, state sessionview.State,
	selection snajpagentFrontierSelection, action inputdelivery.ComposerAction, check func(context.Context) error,
	worker supervisor.WorkerRequest, receipt snajpagentCreationReceipt,
) error {
	if action == inputdelivery.ComposerWithdraw || !snajpagentComposerDependsOnEnrollment(installed, selection, worker) {
		return ctx.Err()
	}
	enrollment, err := snajpagentWriterEnrollment(ctx, installed, state, check)
	if err != nil || !snajpagentEnrollmentAdmitsGateway(enrollment, snajpagentGatewayDeliveryAllowsExpiry(worker, receipt, selection)) {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return ctx.Err()
}

func retainSnajpagentComposer(ctx context.Context, delivery snajpagentDirectDelivery, row *inputdelivery.ManagedAttempt,
	got snajpagentComposerReceipt, read func(context.Context) error,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if err := read(ctx); err != nil {
		return held, err
	}
	proof, err := snajpagentComposerProof(*row, got)
	if err != nil {
		return held, err
	}
	save, publish, err := snajpagentComposerCompare(row.InputProof, proof)
	if err != nil {
		return held, err
	}
	if save {
		next := *row
		next.InputProof = proof
		if err := delivery.save(ctx, row, next); err != nil {
			return held, err
		}
		*row = next
	}
	if !publish {
		return held, nil
	}
	if err := read(ctx); err != nil {
		return held, err
	}
	result := snajpagentComposerResult(*row, proof)
	return delivery.withInputEvent(result, proof.Sequence, proof.Event), nil
}

func (op *snajpagentObservation) composerOffers(ctx context.Context, client *sessionview.Client, state sessionview.State, settled stop.Settled,
) (queue, steer string) {
	s := op.server
	services := op.runtime.services.protected
	if !s.snajpagentProtectedComposer() || !state.Active || services.admitSend == nil ||
		s.installedTeams == nil || s.installedTeams.Managed && !op.lead.teamHeld || !client.Supports("receipts") {
		return "", ""
	}
	operator := s.config.SnajpagentNew.CheckOperator
	if operator(ctx) != nil {
		return "", ""
	}
	scope := op.grant.audience.receipt
	if settled.OperationID != "" && (state.Sequence <= settled.FinalIdle.Sequence || state.End <= settled.FinalIdle.End) {
		return "", ""
	}
	selection, err := s.snajpagentComposerSelection(ctx, op.lead, state)
	installed := s.config.SnajpagentNew
	if err != nil || s.checkSnajpagentFixedProvider(ctx, op.lead) != nil ||
		snajpagentComposerDependsOnEnrollment(installed, selection, op.lead.custody.Spec.Worker) &&
			(installed.CheckSubscriptionEnrollment == nil || state.AuthDirectory.Inode == 0) ||
		services.admitSend(ctx, scope, op.lead.custody, selection) != nil {
		return "", ""
	}
	projection := snajpagentQueueProjection{key: op.runtime.key, grant: op.grant, target: op.target,
		selection: selection, settled: settled.OperationID, revision: op.lead.binding.Revision}
	if installed.composerEnqueueAllowed(op.lead.custody) && client.Supports("queue") && client.Supports(sessionview.QueueReadCapability) {
		queue = projection.offer(inputdelivery.ComposerEnqueue, "")
	}
	if client.Supports(string(sessionview.TurnSteer)) && snajpagentNativeID.MatchString(state.ActiveTurnID) {
		steer = projection.offer(inputdelivery.ComposerSteer, state.ActiveTurnID)
	}
	return queue, steer
}

func (s *Server) snajpagentComposerSelection(ctx context.Context, lead *snajpagentHistoryLead,
	state sessionview.State,
) (snajpagentFrontierSelection, error) {
	selection := lead.selection
	if lead.custody.Spec.Worker.FixedPrimarySelection ||
		!lead.custody.Spec.Worker.NativeDirect && lead.receipt.Request.Team == nil && s.snajpagentHistory.services.protected.selectionMenu != nil {
		if err := s.bindSnajpagentDeliverySelection(ctx, lead); err != nil {
			return selection, err
		}
		// An active turn has no idle Direct revision. Its settings and
		// launch catalog still bind the offer and the targeted dispatch.
		resolve := currentSnajpagentSelection
		if state.Active && lead.custody.Spec.Worker.AllowPrimarySelection {
			resolve = observedSnajpagentSelection
		}
		current, err := resolve(lead, state)
		if err != nil {
			return selection, err
		}
		selection = current
	}
	if !validSnajpagentFrontierSelection(selection) ||
		state.Provider != selection.Provider || state.Model != selection.Model || state.Effort != selection.Effort {
		return selection, sessionlaunch.ErrHeld
	}
	return selection, ctx.Err()
}

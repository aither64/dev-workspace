//go:build linux

package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

var (
	errSnajpagentSteerFilesUnavailable       = errors.New("steer attachments unavailable")
	errSnajpagentDurableComposerOfferChanged = errors.New("saved composer offer changed")
	errSnajpagentDurableComposerTargetEnded  = errors.New("saved steer turn ended")
	errSnajpagentDurableComposerStopChanged  = errors.New("saved composer stop barrier superseded")
)

func snajpagentDurableComposerAction(mode inputdelivery.ManagedIntakeMode, turn string) inputdelivery.ComposerAction {
	switch {
	case mode == inputdelivery.ManagedIntakeSteer && snajpagentNativeID.MatchString(turn):
		return inputdelivery.ComposerSteer
	case mode == inputdelivery.ManagedIntakeQueue && turn == "":
		return inputdelivery.ComposerEnqueue
	default:
		return ""
	}
}

func snajpagentDurableComposerHead(row inputdelivery.ManagedIntake) bool {
	return row.Head && row.Key.Member == "lead" && row.Request != nil &&
		snajpagentDurableComposerAction(row.Request.Mode, row.Request.TurnID) != "" &&
		(len(row.Request.AttachmentIDs) == 0 && row.Request.Message != "" ||
			len(row.Request.AttachmentIDs) > 0 && row.Request.Mode == inputdelivery.ManagedIntakeSteer) &&
		snajpagentPlainDirectCaption(row.Request.Message)
}

func snajpagentDurableComposerTarget(lead *snajpagentHistoryLead, dest inputdelivery.ManagedIntakeDestination) (stop.Target, error) {
	owner := lead.custody.Owner
	if dest.Handle.Conversation.Member != "lead" || dest.Handle != lead.audience.handle ||
		dest.ReceiptID != lead.receipt.ReceiptID || dest.ReceiptSHA256 != lead.audience.receiptSHA256 ||
		dest.DeletionEpoch != lead.audience.deletionEpoch || dest.BindingRevision != lead.originalBinding.Revision ||
		dest.OwnerInstance != owner.InstanceID {
		return stop.Target{}, sessionlaunch.ErrHeld
	}
	return stop.Target{Execution: dest.Handle, OriginalRoot: owner.SessionID, BindingRevision: dest.BindingRevision, Owner: owner}, nil
}

type snajpagentDurableComposerObservation struct {
	client    *sessionview.Client
	state     sessionview.State
	selection snajpagentFrontierSelection
	settled   stop.Settled
	intent    stop.Intent
	read      func(context.Context) error
	action    func(context.Context) error
}

// The supplied gate verifies current custody. HTTP supplies publication
// checks and the worker separately owns destination exclusion.
func (s *Server) observeSnajpagentDurableComposer(ctx context.Context, lead *snajpagentHistoryLead, target stop.Target,
	action inputdelivery.ComposerAction, admit func(context.Context) error,
) (snajpagentDurableComposerObservation, error) {
	var zero snajpagentDurableComposerObservation
	runtime, installed := s.snajpagentHistoryIssuer(), s.config.SnajpagentNew
	if runtime == nil || installed == nil || !installed.ManagedSessionV1 || !runtime.services.protected.turns ||
		action == "" || admit == nil || admit(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	services, custody := runtime.services.protected, lead.custody
	if services.admitSend == nil || s.installedTeams == nil || s.installedTeams.Managed && !lead.teamHeld ||
		action == inputdelivery.ComposerEnqueue && !installed.composerEnqueueAllowed(custody) {
		return zero, sessionlaunch.ErrHeld
	}
	client, peer, group, err := s.connectSnajpagentProtectedOwner(ctx, custody)
	if err != nil {
		return zero, err
	}
	result := zero
	defer func() {
		if result.client == nil {
			_ = client.Close()
		}
	}()
	if !client.Supports("receipts") || !client.Supports("control") ||
		action == inputdelivery.ComposerSteer && !client.Supports(string(sessionview.TurnSteer)) ||
		action == inputdelivery.ComposerEnqueue && (!client.Supports("queue") || !client.Supports(sessionview.QueueReadCapability)) {
		return zero, sessionview.ErrUnsupported
	}
	state, err := client.NextState(ctx)
	_, validActivity := snajpagentActivitySnapshot(state, client.Identity(), target.OriginalRoot)
	if err != nil || !validActivity || !snajpagentStopExecution(custody, state) ||
		state.Active && !snajpagentNativeID.MatchString(state.ActiveTurnID) {
		return zero, sessionlaunch.ErrHeld
	}
	read := func(ctx context.Context) error { return errors.Join(peer(ctx), admit(ctx)) }
	selection, settled, intent, checkAction, err := s.admitSnajpagentLeadInput(ctx, lead, target, group, state, read)
	if err != nil {
		return zero, err
	}
	result = snajpagentDurableComposerObservation{
		client: client, state: state, selection: selection, settled: settled, intent: intent, read: read, action: checkAction,
	}
	return result, nil
}

// Validate the full projection used by Activity. The caller checks exact
// duplicates first, holds operator/publication authority, and rechecks local
// custody, policy, settings and Stop through the short intake transaction.
func (s *Server) verifySnajpagentDurableComposerOffer(ctx context.Context, lead *snajpagentHistoryLead, grant *snajpagentHistoryGrant,
	dest inputdelivery.ManagedIntakeDestination, mode backend.DeliveryMode, turnID, offer string, check func(context.Context) error,
) error {
	action := snajpagentDurableComposerAction(inputdelivery.ManagedIntakeMode(mode), turnID)
	if action == "" || grant == nil || grant.audience != lead.audience || !messageDigestPattern.MatchString(offer) {
		return sessionlaunch.ErrHeld
	}
	target, err := snajpagentDurableComposerTarget(lead, dest)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, snajpagentSnapshotTimeout)
	defer cancel()
	observed, err := s.observeSnajpagentDurableComposer(ctx, lead, target, action, check)
	if err != nil {
		return err
	}
	defer observed.client.Close()
	if observed.settled.OperationID != dest.StopOperationID ||
		observed.settled.OperationID != "" && (observed.state.Sequence <= observed.settled.FinalIdle.Sequence ||
			observed.state.End <= observed.settled.FinalIdle.End) {
		return sessionlaunch.ErrHeld
	}
	if !observed.state.Active || action == inputdelivery.ComposerSteer && observed.state.ActiveTurnID != turnID {
		return errSnajpagentDurableComposerOfferChanged
	}
	projection := snajpagentQueueProjection{key: s.snajpagentHistory.key, grant: grant, target: target,
		selection: observed.selection, settled: observed.settled.OperationID, revision: lead.binding.Revision}
	if !hmac.Equal([]byte(projection.offer(action, turnID)), []byte(offer)) {
		return errSnajpagentDurableComposerOfferChanged
	}
	return observed.action(ctx)
}

func (s *Server) executeSnajpagentDurableComposer(ctx context.Context, lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, admit func(context.Context) error, verifySelection func(context.Context, snajpagentFrontierSelection) error,
) error {
	if store == nil || !snajpagentDurableComposerHead(row) || row.State != inputdelivery.ManagedIntakeQueued ||
		verifySelection == nil ||
		s.uploadStore != nil && s.uploadStore.ValidateInitialText(row.Request.Message) != nil {
		return sessionlaunch.ErrHeld
	}
	target, err := snajpagentDurableComposerTarget(lead, row.Destination)
	if err != nil {
		return err
	}
	action := snajpagentDurableComposerAction(row.Request.Mode, row.Request.TurnID)
	observed, err := s.observeSnajpagentDurableComposer(ctx, lead, target, action, admit)
	if err != nil {
		return err
	}
	client := observed.client
	defer client.Close()
	checkAction := func(ctx context.Context) error {
		if err := observed.action(ctx); err != nil {
			return err
		}
		return verifySelection(ctx, observed.selection)
	}
	installed, worker := s.config.SnajpagentNew, lead.custody.Spec.Worker
	checkEnrollment := func(ctx context.Context) error {
		// Use the enrollment precheck for the same action check when it runs.
		if !snajpagentComposerDependsOnEnrollment(installed, observed.selection, worker) ||
			installed.CheckSubscriptionEnrollment == nil || observed.state.AuthDirectory.Inode == 0 {
			if err := checkAction(ctx); err != nil {
				return err
			}
		}
		var superseded error
		check := func(ctx context.Context) error {
			err := checkAction(ctx)
			if errors.Is(err, errSnajpagentDurableSendSuperseded) {
				superseded = err
			}
			return err
		}
		err := recheckSnajpagentComposerEnrollment(ctx, installed, observed.state, observed.selection, action, check, worker, lead.receipt)
		if superseded != nil {
			return superseded
		}
		return err
	}
	if err := checkEnrollment(ctx); err != nil {
		return err
	}
	requestID, err := snajpagentGoalRequestID()
	if err != nil {
		return err
	}
	deliveryStore := snajpagentDeliveryStore{managed: store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: row.Key.Session.Workspace, StoreVersion: 2,
	}}
	if err := s.checkSnajpagentDirectStopClaims(ctx, lead.transition, deliveryStore, lead.writerCustody(), target, observed.settled, requestID); err != nil {
		return err
	}
	if err := checkAction(ctx); err != nil {
		return err
	}
	if observed.settled.OperationID != row.Destination.StopOperationID {
		if observed.settled.OperationID == "" {
			return sessionlaunch.ErrHeld
		}
		return errSnajpagentDurableComposerStopChanged
	}
	if action == inputdelivery.ComposerSteer && (!observed.state.Active || observed.state.ActiveTurnID != row.Request.TurnID) {
		return errSnajpagentDurableComposerTargetEnded
	}
	if !observed.state.Active || observed.settled.OperationID != "" &&
		(observed.state.Sequence <= observed.settled.FinalIdle.Sequence || observed.state.End <= observed.settled.FinalIdle.End) {
		return sessionlaunch.ErrHeld
	}
	wire := row.Request.Message
	var checkFiles func(context.Context) error
	if len(row.Request.AttachmentIDs) != 0 {
		wire, checkFiles, err = s.openSteerFiles(ctx, lead, row)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errSnajpagentSteerFilesUnavailable
		}
	}
	controller, err := client.AcquireControllerWithReserveRefusal(ctx)
	if err != nil {
		return err
	}
	if action == inputdelivery.ComposerEnqueue {
		// Match the existing queue adapter, including its qualified held backlog.
		if _, err := client.ReadQueuePage(ctx, client.Identity(), nil); err != nil {
			return err
		}
	}
	owner, dest := lead.custody.Owner, row.Destination
	detail := snajpagentComposerDetail{Schema: 1, Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
		ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256, Settings: savedSnajpagentComposerSelection(observed.selection),
		StopOperation: observed.settled.OperationID, UploadClaimSHA256: row.Request.UploadClaimSHA256}
	detailJSON, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	attemptID := inputdelivery.ManagedIntakeAttemptID(row)
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: row.Key.Session,
		Member: row.Key.Member, Conversation: row.Key.Conversation, ExternalID: attemptID}
	attempt := inputdelivery.ManagedAttempt{
		Schema: 1, Key: key, InputIssued: true,
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: requestID},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: action, Caller: key.Member,
			Target: key.Conversation, Incarnation: key.Conversation, BindingRevision: dest.BindingRevision,
			Selection: row.Request.SelectionSHA256, Operation: attemptID, Wire: wire, TurnID: row.Request.TurnID,
			ControllerGeneration: controller.Generation, Frontier: inputdelivery.ManagedFrontier(snajpagentStopBound(observed.state)),
			TextSHA256: inputdelivery.ManagedTextSHA256(wire), Detail: detailJSON},
	}
	exchange, err := bindSnajpagentComposerNative(client, attempt, detail)
	if err != nil {
		return err
	}
	prior, err := client.LookupReceipt(ctx, requestID)
	if err != nil || prior.Status != sessionview.Unknown {
		return sessionlaunch.ErrHeld
	}
	if err := checkEnrollment(ctx); err != nil {
		return err
	}
	// Serialize only the local barrier recheck and commit with Stop publication.
	// A failed or uncertain commit leaves the worker to reopen the exact head.
	err = func() error {
		wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		check, release, err := s.lockSnajpagentWriterClaims(wait, deliveryStore, unix.LOCK_EX)
		if err != nil {
			return err
		}
		defer release()
		settled, err := (stop.Store{Root: s.config.UserStateRoot}).ReadSettledVerified(ctx, target, func(ctx context.Context, current stop.Intent) error {
			if !reflect.DeepEqual(current, observed.intent) {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
		if err != nil || settled != observed.settled {
			return sessionlaunch.ErrHeld
		}
		issue := func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, snajpagentSnapshotTimeout)
			defer cancel()
			won, err := store.IssueIntake(ctx, row, attempt, func(context.Context, inputdelivery.ManagedAttempt) error { return check() })
			if err == nil && !won {
				return inputdelivery.ErrConflict
			}
			return err
		}
		if pass := snajpagentPlainSendPassFrom(ctx); pass != nil {
			return pass.commit(ctx, issue)
		}
		return issue(ctx)
	}()
	if err != nil {
		return err
	}
	delivery := snajpagentDirectDelivery{key: attempt.Key, store: store, checkRead: observed.read}
	if err := checkEnrollment(ctx); err != nil {
		return s.finishUnwrittenSnajpagentComposer(ctx, store, row, attempt, delivery, err)
	}
	if checkFiles != nil {
		if err := checkFiles(ctx); err != nil {
			return s.finishUnwrittenSnajpagentComposer(ctx, store, row, attempt, delivery, err)
		}
	}
	return s.dispatchSnajpagentIssuedComposer(ctx, store, row, attempt, delivery, exchange, controller)
}

func (s *Server) dispatchSnajpagentIssuedComposer(ctx context.Context, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, issued inputdelivery.ManagedAttempt, delivery snajpagentDirectDelivery,
	exchange snajpagentComposerExchange, controller sessionview.Controller,
) error {
	pass := snajpagentPlainSendPassFrom(ctx)
	mayHaveIssued := false
	receipt, err := exchange.dispatch(ctx, controller, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if pass != nil {
			if err := pass.enterFrame(ctx); err != nil {
				return err
			}
		}
		mayHaveIssued = true
		return nil
	})
	if err != nil {
		if !mayHaveIssued {
			return s.finishUnwrittenSnajpagentComposer(ctx, store, row, issued, delivery, err)
		}
		return err
	}
	result, err := retainSnajpagentComposer(ctx, delivery, &issued, receipt, delivery.checkRead)
	if err != nil || result.Outcome != backend.Pending {
		return err
	}
	// The native worker checks the originating controller again at append.
	// Keep it attached through admission, within the worker's issue deadline.
	// A lost reply leaves this attempt pending for passive lookup.
	receipt, err = exchange.await(ctx)
	if err != nil {
		return err
	}
	_, err = retainSnajpagentComposer(ctx, delivery, &issued, receipt, delivery.checkRead)
	return err
}

// The issuer reaches this branch only after the winning link commit and
// before entering the native adapter. A temporary veto preserves the head.
func (s *Server) finishUnwrittenSnajpagentComposer(ctx context.Context, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, issued inputdelivery.ManagedAttempt, delivery snajpagentDirectDelivery, veto error,
) error {
	if len(row.Request.AttachmentIDs) != 0 || errors.Is(veto, errSnajpagentDurableSendSuperseded) {
		// Stop or the pass deadline may have cancelled the issuer already.
		// Persist the proof before relinquishing the destination guard.
		cleanup, cancel := context.WithTimeout(s.operationContext, time.Second)
		defer cancel()
		return errors.Join(veto, saveSnajpagentIssuedNonissue(cleanup, issued, delivery.save))
	}
	return errors.Join(veto, s.requeueSnajpagentIssuedNonissue(store, row, issued, delivery.checkRead))
}

// Check the frozen selection, Stop barrier and claim before using a
// saved attempt. LoadIntakeAttempt has already checked its table link.
func snajpagentDurableComposerClaim(row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt) (snajpagentComposerDetail, error) {
	var detail snajpagentComposerDetail
	if row.Request == nil {
		return detail, inputdelivery.ErrConflict
	}
	action := snajpagentDurableComposerAction(row.Request.Mode, row.Request.TurnID)
	dest := row.Destination
	if action == "" || attempt.Retired || attempt.Key != row.AttemptKey() || attempt.Key.Kind != inputdelivery.ManagedComposer ||
		attempt.Intent.ComposerAction != action || attempt.Intent.Selection != row.Request.SelectionSHA256 || attempt.Claim == nil ||
		attempt.Claim.SessionID != dest.Handle.Conversation.NativeID || attempt.Claim.InstanceID != dest.OwnerInstance ||
		json.Unmarshal(attempt.Intent.Detail, &detail) != nil || detail.Schema != 1 || detail.Queue != nil ||
		detail.UploadClaimSHA256 != row.Request.UploadClaimSHA256 || detail.Boot == "" || detail.PID <= 0 || detail.Start == 0 || !detail.Settings.valid() ||
		detail.ReceiptID != dest.ReceiptID || detail.ReceiptSHA256 != dest.ReceiptSHA256 || detail.StopOperation != dest.StopOperationID {
		return detail, inputdelivery.ErrConflict
	}
	canonical, err := json.Marshal(detail)
	if err != nil || !bytes.Equal(canonical, attempt.Intent.Detail) {
		return detail, inputdelivery.ErrConflict
	}
	return detail, nil
}

func snajpagentDurableComposerLink(lead *snajpagentHistoryLead, row inputdelivery.ManagedIntake,
	attempt inputdelivery.ManagedAttempt,
) (snajpagentComposerDetail, error) {
	detail, err := snajpagentDurableComposerClaim(row, attempt)
	owner := lead.custody.Owner
	if err != nil || attempt.Claim.SessionID != owner.SessionID || attempt.Claim.InstanceID != owner.InstanceID ||
		detail.Boot != owner.BootID || detail.PID != owner.PID || detail.Start != owner.StartTicks {
		return detail, inputdelivery.ErrConflict
	}
	if proof := attempt.InputProof; proof.State == inputdelivery.ManagedProofRefused &&
		!snajpagentIssuedNonissue(attempt) && !snajpagentComposerProofDetail(proof.Detail) {
		return detail, inputdelivery.ErrConflict
	}
	return detail, nil
}

// A retained terminal result survives loss of live custody. Verify the
// original claim index before settling it without a native connection.
func snajpagentSavedComposerIntake(ctx context.Context, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt,
) (snajpagentComposerDetail, error) {
	detail, err := snajpagentDurableComposerClaim(row, attempt)
	if err != nil {
		return detail, err
	}
	proof := attempt.InputProof
	switch proof.State {
	case inputdelivery.ManagedProofAccepted:
		if proof.Sequence <= attempt.Intent.Frontier.Sequence || !snajpagentComposerProofDetail(proof.Detail) {
			return detail, inputdelivery.ErrConflict
		}
	case inputdelivery.ManagedProofRefused:
		if !snajpagentIssuedNonissue(attempt) && !snajpagentComposerProofDetail(proof.Detail) {
			return detail, inputdelivery.ErrConflict
		}
	default:
		return detail, inputdelivery.ErrConflict
	}
	indexed, err := store.Claimed(ctx, *attempt.Claim)
	if err != nil || !reflect.DeepEqual(indexed, attempt) {
		return detail, errors.Join(inputdelivery.ErrConflict, err)
	}
	return detail, nil
}

func (s *Server) lookupSnajpagentDurableComposer(ctx context.Context, lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, admit func(context.Context) error,
) error {
	if store == nil || !row.Head || row.State != inputdelivery.ManagedIntakeDispatching || row.Request == nil ||
		admit == nil || admit(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if _, err := snajpagentDurableComposerTarget(lead, row.Destination); err != nil {
		return err
	}
	attempt, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return err
	}
	detail, err := snajpagentDurableComposerLink(lead, row, attempt)
	if err != nil {
		return err
	}
	if attempt.InputProof.State == inputdelivery.ManagedProofAccepted || attempt.InputProof.State == inputdelivery.ManagedProofRefused {
		return admit(ctx)
	}
	client, peer, _, err := s.connectSnajpagentProtectedOwner(ctx, lead.custody)
	if err != nil {
		return err
	}
	defer client.Close()
	read := func(ctx context.Context) error { return errors.Join(peer(ctx), admit(ctx)) }
	if err := read(ctx); err != nil {
		return err
	}
	exchange, err := bindSnajpagentComposerNative(client, attempt, detail)
	if err != nil {
		return err
	}
	receipt, err := exchange.lookup(ctx)
	if err != nil {
		return err
	}
	delivery := snajpagentDirectDelivery{key: attempt.Key, store: store, checkRead: read}
	_, err = retainSnajpagentComposer(ctx, delivery, &attempt, receipt, read)
	return err
}

// advanceSnajpagentDurableComposer runs only under the common worker's exact
// lead and destination exclusion. It never uses the Direct renewal path.
func (s *Server) advanceSnajpagentDurableComposer(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake, admit func(context.Context) error,
) error {
	if !s.config.SnajpagentNew.DurableSendComposer {
		return sessionlaunch.ErrHeld
	}
	current := row
	switch row.State {
	case inputdelivery.ManagedIntakeDispatching:
		if err := s.lookupSnajpagentDurableComposer(ctx, lead, store, row, admit); err != nil {
			return err
		}
	case inputdelivery.ManagedIntakeQueued:
		if row.Attempt != 0 {
			prior, err := store.LoadIntakeAttempt(ctx, row)
			if err != nil || !snajpagentIssuedNonissue(prior) {
				return errors.Join(inputdelivery.ErrConflict, err)
			}
			if _, err := snajpagentDurableComposerLink(lead, row, prior); err != nil {
				return err
			}
		}
		var selected snajpagentDurableDirect
		if err := s.bindSnajpagentDurableSelection(ctx, lead, store, row, &selected); err != nil {
			if errors.Is(err, errSnajpagentDurableSendSuperseded) {
				return s.refuseSnajpagentDurableSend(ctx, store, row, admit)
			}
			return err
		}
		verifySelection := func(ctx context.Context, selection snajpagentFrontierSelection) error {
			var selected snajpagentDurableDirect
			if err := s.bindSnajpagentDurableSelection(ctx, lead, store, row, &selected); err != nil {
				return err
			}
			return selected.selection(ctx, selection)
		}
		issueErr := s.executeSnajpagentDurableComposer(ctx, lead, store, row, admit, verifySelection)
		var err error
		current, err = store.LoadIntake(ctx, row.Key)
		if err != nil {
			return errors.Join(issueErr, err)
		}
		if current.State != inputdelivery.ManagedIntakeDispatching {
			if !reflect.DeepEqual(current, row) {
				return nil
			}
			if errors.Is(issueErr, errSnajpagentDurableSendSuperseded) ||
				errors.Is(issueErr, errSnajpagentSteerFilesUnavailable) || errors.Is(issueErr, errSnajpagentDurableComposerStopChanged) || errors.Is(issueErr, errSnajpagentDurableComposerTargetEnded) {
				return s.refuseSnajpagentDurableSend(ctx, store, current, admit)
			}
			return issueErr
		}
	default:
		return nil
	}

	// A persisted terminal event can settle now. Anything inconclusive
	// remains tied to this exact private attempt for a later passive lookup.
	attempt, err := store.LoadIntakeAttempt(ctx, current)
	if err != nil {
		return err
	}
	if _, err := snajpagentDurableComposerLink(lead, current, attempt); err != nil {
		return err
	}
	if err := admit(ctx); err != nil {
		return err
	}
	if err := s.settleSteerFiles(ctx, current, attempt); err != nil {
		return err
	}
	_, err = store.ReconcileIntake(ctx, current, time.Now().Add(time.Second).UnixMilli())
	return err
}

// Peer messages and composer actions share recipient policy and native Stop
// continuity. The caller holds the destination and checks again at issue.
func (s *Server) admitSnajpagentLeadInput(ctx context.Context, lead *snajpagentHistoryLead, target stop.Target, group string, state sessionview.State, read func(context.Context) error) (snajpagentFrontierSelection, stop.Settled, stop.Intent, func(context.Context) error, error) {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil || runtime.services.protected == nil || runtime.services.protected.admitSend == nil {
		return snajpagentFrontierSelection{}, stop.Settled{}, stop.Intent{}, nil, sessionlaunch.ErrHeld
	}
	services, custody := runtime.services.protected, lead.custody
	selection, err := s.snajpagentComposerSelection(ctx, lead, state)
	if err != nil {
		return selection, stop.Settled{}, stop.Intent{}, nil, err
	}
	checkAction := func(ctx context.Context) error {
		if read(ctx) != nil || s.checkSnajpagentFixedProvider(ctx, lead) != nil ||
			s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, state) != nil ||
			services.admitSend(ctx, lead.audience.receipt, custody, selection) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if err := checkAction(ctx); err != nil {
		return selection, stop.Settled{}, stop.Intent{}, nil, err
	}
	settled, intent, err := s.readSnajpagentLiveSettledStop(ctx, lead, target, group, state, read)
	if err != nil {
		return selection, stop.Settled{}, stop.Intent{}, nil, err
	}

	return selection, settled, intent, checkAction, nil
}

package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

const snajpagentInputEventHeader = "X-Workspace-Input-Event"
const snajpagentSendRenewalHeader = "X-Workspace-Send-Renewal"
const snajpagentSendRenewalDirect = "direct"

var (
	errSnajpagentDirectReserved     = fmt.Errorf("%w: original direct reservation is unissued", sessionlaunch.ErrHeld)
	errSnajpagentDirectSelection    = fmt.Errorf("%w: displayed direct selection changed", sessionlaunch.ErrHeld)
	errSnajpagentDirectExpiredOffer = fmt.Errorf("%w: displayed direct offer expired", errSnajpagentDirectSelection)
	errSnajpagentDirectBeforeEffect = fmt.Errorf("%w: direct admission refused before control", sessionlaunch.ErrHeld)
)

type snajpagentDirectIntent struct {
	Recipient                  agentbackend.ConversationRef
	BrowserID, Text, Selection string
	PlanContext                string
	Ordinary                   bool
	ProtectedDirectRevision    string
	Frontier                   sessionview.DirectWatermark
	Files                      *snajpagentDirectFiles
	Caption                    string
	PrivateInput               *sessionview.PrivateInput
}

func (i snajpagentDirectIntent) validPlanContext() bool {
	if i.PlanContext == "" {
		return true
	}
	context, ok := strings.CutPrefix(i.PlanContext, "plan:")
	turn, digest, valid := strings.Cut(context, ":")
	return ok && valid && snajpagentNativeID.MatchString(turn) && messageDigestPattern.MatchString(digest) &&
		i.Text == "Implement the plan." && i.Files == nil && i.PrivateInput == nil
}

// The caller owns transition SH. Client and Recheck are supplied only for
// passive recovery. Fresh work acquires its own single attested controller.
type snajpagentDirectAccess struct {
	Transition *os.File
	Provision  inputdelivery.ManagedProvisionScope
	Read       SnajpagentReceiptAdmit
	Client     *sessionview.Client
	Owner      ownerlaunch.Owner
	Recheck    func(context.Context) error
	closeStore func(context.Context, *inputdelivery.ManagedStore) error
	store      *inputdelivery.ManagedStore

	// Mounted Send supplies the already held destination and read fence.
	destination    *snajpagentHistoryLead
	renewLookup    bool
	reservedLookup *bool
	resumeCheck    func(context.Context) error
	openPassive    func(context.Context, sessionlaunch.LeadCustody) (*sessionview.Client, func(context.Context) error, error)
	readAttached   func(context.Context, sessionlaunch.LeadCustody) (bool, error)
	ordinaryEvent  func(string)
	inputEvent     *string
	recoverIssued  func(context.Context, snajpagentDirectDelivery, inputdelivery.ManagedAttempt, error) (backend.SendResult, error)
}

type snajpagentDirectIssue struct {
	RequestID       string
	host            snajpagentHistoryHost
	action          func(context.Context, snajpagentDirectIntent) error
	plan            func(context.Context, *snajpagentDirectIntent) error
	selection       func(context.Context, snajpagentDirectIntent, ownerlaunch.JournalSnapshot, sessionview.State) error
	enrollment      func(context.Context, sessionview.State) (string, error)
	ordinary        func(context.Context, snajpagentDirectPin, *inputdelivery.ManagedStore) (snajpagentOrdinaryAdmission, error)
	native          snajpagentDirectNative
	stop            stop.Settled
	readStop        func(context.Context, stop.Target, ownerlaunch.JournalSnapshot, string, sessionview.State) error
	bindingRevision uint64
	files           func(context.Context) (*uploads.UploadClaimProof, error)
	waitForTimer    func(context.Context, *sessionview.Client, snajpagentDirectPin, *inputdelivery.ManagedStore) error
	checkStop       func(context.Context, stop.Settled) error
	commitIssue     func(context.Context, *inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt) error
	onUnwritten     func(inputdelivery.ManagedAttempt, func(context.Context) error) error
	store           *inputdelivery.ManagedStore
	renewableOffer  bool
	allowRenewal    bool
	recheckReserve  bool
	renewalProved   bool

	// A paired action is valid only immediately before a full admitted
	// custody reopen. All other action checks use action.
	actionBeforeReady func(context.Context, snajpagentDirectIntent) error
}

// deliverSnajpagentDirect operates on the existing managed store. Opening the
// existing store borrows the caller's transition lock only for this call.
func (s *Server) deliverSnajpagentDirect(ctx context.Context, intent snajpagentDirectIntent,
	access snajpagentDirectAccess, issue *snajpagentDirectIssue,
) (result backend.SendResult, err error) {
	result.Outcome = backend.Unknown
	ref := intent.Recipient
	scope := SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: ref.Session.Slug,
	}
	if !scope.valid() || ref.Session.Workspace != scope.Workspace || ref.Backend != snajpagentNewBackend ||
		ref.Member != "lead" || !messageDigestPattern.MatchString(ref.Incarnation) ||
		!snajpagentNativeID.MatchString(ref.NativeID) || !intent.validPlanContext() ||
		s.requireRegisteredWorkspace(ctx, access.Transition) != nil {
		return result, sessionlaunch.ErrHeld
	}
	admission, err := checkSnajpagentReceiptAdmission(ctx, scope, access.Read)
	if err != nil || admission.ExpectedReceiptID == "" || admission.ExpectedReceiptSHA256 == "" {
		return result, sessionlaunch.ErrHeld
	}
	read := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || s.requireRegisteredWorkspace(ctx, access.Transition) != nil ||
			recheckSnajpagentReceiptAdmission(ctx, scope, access.Read, admission) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return admission, nil
	}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: intent.BrowserID}
	checkRead := func(ctx context.Context) error {
		_, err := read(ctx, scope)
		return err
	}
	if access.Provision.WorkspaceName != scope.WorkspaceName || access.Provision.Workspace != scope.Workspace ||
		access.Provision.StoreVersion < 0 || access.Provision.StoreVersion > 2 {
		return result, sessionlaunch.ErrHeld
	}
	provision := inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: access.Provision.StoreVersion,
	}
	store := access.store
	if store == nil {
		gate := func(_ context.Context, run func() error) error { return run() }
		store, err = inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot, provision, gate)
		if err != nil {
			return result, err
		}
		defer func() {
			closeStore := func(ctx context.Context, store *inputdelivery.ManagedStore) error { return store.Close(ctx) }
			if access.closeStore != nil {
				closeStore = access.closeStore
			}
			closeErr := closeStore(context.WithoutCancel(ctx), store)
			_, readErr := read(ctx, scope)
			if closeErr != nil || readErr != nil {
				result = backend.SendResult{Outcome: backend.Unknown}
				err = errors.Join(err, closeErr, readErr)
			}
		}()
	}
	if err := checkRead(ctx); err != nil {
		return result, err
	}

	// Resolve the logical attempt before inspecting candidate native IDs or
	// entering the fresh claim path.
	row, err := store.Load(ctx, key)
	if err != nil && !errors.Is(err, inputdelivery.ErrNotFound) {
		return result, err
	}
	if access.destination != nil && provision.StoreVersion == 2 {
		if err := requireSnajpagentComposerKeyMiss(ctx, store, key); err != nil {
			return result, err
		}
	}
	missing := errors.Is(err, inputdelivery.ErrNotFound)
	if access.Owner.SessionID != ref.NativeID || !snajpagentNativeID.MatchString(access.Owner.InstanceID) ||
		access.Owner.PID <= 0 || access.Owner.StartTicks == 0 || access.Owner.BootID == "" {
		return result, sessionlaunch.ErrHeld
	}
	delivery := snajpagentDirectDelivery{
		intent: intent, key: key, access: access, uploads: s.uploadStore, admission: admission, store: store, checkRead: checkRead,
	}
	if !missing && !row.Retired && !row.InputIssued && access.resumeCheck != nil {
		if err := delivery.proveReservation(ctx, scope, read, row, issue != nil); err != nil {
			return result, err
		}
		if issue == nil {
			// This key already belongs to Direct, so the browser must
			// keep it in that mode even if it later observes a Steer offer.
			if access.reservedLookup != nil {
				*access.reservedLookup = true
			}
			return backend.SendResult{Outcome: backend.NotSubmitted, Retryable: true}, nil
		}
		delivery.reserved = &row
	} else if !missing && issue != nil && delivery.mayReissue(row) &&
		delivery.proveReservation(ctx, scope, read, row, true) == nil {
		delivery.reserved = &row
	} else if !missing {
		if issue == nil && intent.Files != nil {
			if !matchSnajpagentDirectFiles(row, intent.Files) {
				return result, sessionlaunch.ErrConflict
			}
			delivery.intent.Text = row.Intent.Wire
		}
		return s.recoverSnajpagentDirect(ctx, scope, read, delivery, row, issue)
	}
	if delivery.reserved != nil {
		if issue.RequestID != "" && issue.RequestID != row.Claim.RequestID {
			return result, sessionlaunch.ErrConflict
		}
		issue.RequestID = row.Claim.RequestID
	}

	// Both scoped keys just missed under destination exclusion. This
	// describes the ledger at this cut and grants no right to issue here.
	if issue == nil && access.renewLookup && access.destination != nil && provision.StoreVersion == 2 {
		if err := checkRead(ctx); err != nil {
			return result, err
		}
		return backend.SendResult{Outcome: backend.NotSubmitted, Retryable: true}, nil
	}

	if issue == nil || (intent.Files != nil && issue.files == nil) || issue.host == nil || issue.action == nil || issue.selection == nil ||
		access.Client != nil || access.Recheck != nil {
		return result, sessionlaunch.ErrHeld
	}
	if missing && intent.Files != nil && access.destination != nil && provision.StoreVersion == 2 && issue.commitIssue == nil {
		err := store.CheckLegacyDirectIntake(ctx, key)
		if err == inputdelivery.ErrDirectIntakeHead {
			return result, delivery.releaseFilesBlockedByIntake(ctx, issue, nil)
		}
		if err != nil {
			return result, err
		}
	}
	if issue.RequestID == "" && access.destination != nil {
		var requestID [16]byte
		if _, err := rand.Read(requestID[:]); err != nil {
			return result, err
		}
		issue.RequestID = hex.EncodeToString(requestID[:])
	}
	claim := snajpagentDeliveryClaim{Recipient: ref, Owner: access.Owner, RequestID: issue.RequestID}
	guard := snajpagentDeliveryStore{managed: store, scope: access.Provision}
	lateKey := func() error {
		row, err := store.Load(ctx, key)
		if delivery.reserved != nil {
			if err != nil || !reflect.DeepEqual(row, *delivery.reserved) {
				return errors.Join(inputdelivery.ErrConflict, err)
			}
			return nil
		}
		if err == nil {
			return inputdelivery.ErrConflict
		}
		if !errors.Is(err, inputdelivery.ErrNotFound) {
			return err
		}
		return nil
	}
	freshKeys := func() error {
		if err := lateKey(); err != nil {
			return err
		}
		return requireSnajpagentComposerKeyMiss(ctx, store, key)
	}
	dispatch := func(proved snajpagentDeliveryClaim) error {
		if proved != claim {
			return sessionlaunch.ErrHeld
		}
		if err := checkRead(ctx); err != nil {
			return err
		}
		if access.destination != nil {
			if err := lateKey(); err != nil {
				return err
			}
		}
		openLead := func(ctx context.Context) (sessionlaunch.LeadCustody, error) {
			return delivery.readyLead(ctx, scope, read)
		}
		var files *uploads.UploadClaimProof
		if issue.files != nil {
			if err := issue.action(ctx, delivery.intent); err != nil || checkRead(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			var err error
			files, err = issue.files(ctx)
			if err != nil {
				if errors.Is(err, uploads.ErrUploadCustody) && ctx.Err() == nil && checkRead(ctx) == nil {
					delivery.settleFiles(ctx, "")
					result = backend.SendResult{Outcome: backend.NotSubmitted}
					return nil
				}
				return err
			}
			private, digest, err := snajpagentAttachmentProjection(delivery.intent.Text, files.Projection)
			if err != nil || digest != delivery.intent.Files.PrivateInputSHA256 {
				return sessionlaunch.ErrConflict
			}
			delivery.intent.PrivateInput = private
		}
		original, originalStop := delivery.intent, issue.stop
		started := time.Now()
		live, err := openSnajpagentDirectLive(ctx, &delivery.intent, *issue, checkRead, openLead)
		rechecked := false
		// Files and retained Direct can only recheck an explicit refusal of
		// reserve. Keep the existing request, exclusion and pending file claim.
		recheckReserve := issue.recheckReserve && err == sessionview.ErrControllerReservationBusy
		if (issue.allowRenewal || recheckReserve) && shouldRecheckDirectAdmission(ctx, err) {
			if errors.Is(err, sessionview.ErrControllerReservationBusy) {
				if err := waitDirectControllerRelease(ctx); err != nil {
					return err
				}
			}
			if err := checkRead(ctx); err != nil {
				return err
			}
			if err := freshKeys(); err != nil {
				return err
			}
			if recheckReserve && files != nil {
				// Prove the same pending selection and pinned payload after
				// the wait. The issue path still checks the worker's mount.
				if err := files.Recheck(ctx); err != nil {
					return err
				}
			}
			rechecked = true
			delivery.intent, issue.stop = original, originalStop
			live, err = openSnajpagentDirectLive(ctx, &delivery.intent, *issue, checkRead, openLead)
		}
		if err != nil {
			snajpagentDurableFailed(ctx, err)
			if delivery.reserved != nil {
				// Keep the original lookup and earlier offer available. This
				// request did not change the durable reservation.
				return err
			}
			if issue.allowRenewal {
				s.logSnajpagentDirectHold(directAdmissionReason(err), started, rechecked)
			}
			// This key just missed under destination exclusion. The only
			// supported refusals here precede any reservation or input. The
			// Web owner still fences the result with current read and action.
			if access.destination != nil && (errors.Is(err, errSnajpagentDirectBeforeEffect) ||
				errors.Is(err, errSnajpagentDirectSelection) || errors.Is(err, sessionview.ErrControllerBusy)) {
				delivery.settleFiles(ctx, "")
				result = backend.SendResult{Outcome: backend.NotSubmitted}
				expired := errors.Is(err, errSnajpagentDirectExpiredOffer)
				timer := errors.Is(err, errSnajpagentDirectTimerWaiting)
				var passive snajpagentDirectAdmissionFailure
				timerTransient := ctx.Err() == nil && !errors.Is(err, context.Canceled) &&
					(errors.Is(err, errSnajpagentDirectTimerUnavailable) ||
						errors.As(err, &passive) && passive.reason == "timer_proof" && passive.transient)
				renewal := issue.allowRenewal && (expired || errors.Is(err, errSnajpagentDirectActivePin) ||
					errors.Is(err, sessionview.ErrControllerReservationBusy) || timer || timerTransient)
				if renewal || issue.renewableOffer && provision.StoreVersion == 2 && (expired || timer) {
					if err := freshKeys(); err != nil {
						return err
					}
					result.Retryable = true
					issue.renewalProved = renewal
				}
				if errors.Is(err, sessionview.ErrControllerBusy) {
					return sessionview.ErrControllerBusy
				}
				return nil
			}
			return err
		}
		defer live.close()
		delivery.access.Client = live.client
		delivery.recheck = live.recheck
		if delivery.intent.Ordinary {
			result, err = delivery.issueOrdinary(ctx, *issue, live)
		} else {
			result, err = delivery.issue(ctx, *issue, live, files)
		}
		return err
	}
	if access.destination != nil {
		destination := access.destination
		issue.bindingRevision = destination.originalBinding.Revision
		issue.store = store
		if delivery.reserved != nil {
			issue.actionBeforeReady = nil
			action := issue.action
			issue.action = func(ctx context.Context, fresh snajpagentDirectIntent) error {
				if err := access.resumeCheck(ctx); err != nil {
					return err
				}
				return action(ctx, fresh)
			}
			check := issue.selection
			issue.selection = func(ctx context.Context, fresh snajpagentDirectIntent, snapshot ownerlaunch.JournalSnapshot, state sessionview.State) error {
				var saved snajpagentDirectIntentDetail
				prior := delivery.reserved
				if json.Unmarshal(prior.Intent.Detail, &saved) != nil ||
					fresh.ProtectedDirectRevision != saved.ProtectedDirectRevision ||
					prior.InputIssued && fresh.Frontier != sessionview.DirectWatermark(prior.Intent.Frontier) {
					return sessionlaunch.ErrHeld
				}
				return check(ctx, fresh, snapshot, state)
			}
		}
		issue.readStop = func(ctx context.Context, target stop.Target, pin ownerlaunch.JournalSnapshot, group string, state sessionview.State) error {
			settled, err := s.readSnajpagentDirectStop(ctx, destination, target, pin, group, state, checkRead)
			if err != nil {
				return err
			}
			if delivery.reserved != nil && settled.OperationID != "" {
				prior := delivery.reserved.Intent.Frontier
				bound := settled.FinalIdle
				equal := prior.Sequence == bound.Sequence && prior.End == bound.End && prior.SHA256 == bound.SHA256
				// For an already issued row, a barrier at the same cut
				// cannot establish that the saved offer included it.
				if (!equal || delivery.reserved.InputIssued) && (prior.Sequence <= bound.Sequence || prior.End <= bound.End) {
					return sessionlaunch.ErrHeld
				}
			}
			if err := s.checkSnajpagentDirectStopClaim(ctx, access.Transition, guard, destination.writerCustody(), target, settled, claim.RequestID, delivery.reserved); err != nil {
				return err
			}
			if issue.checkStop != nil {
				if err := issue.checkStop(ctx, settled); err != nil {
					return err
				}
			}
			issue.stop = settled
			return nil
		}
		err = dispatch(claim)
		return result, err
	} else {
		err = s.withSnajpagentDeliveryClaim(ctx, access.Transition, guard, claim, read, lateKey, dispatch)
	}
	return result, err
}

func requireSnajpagentComposerKeyMiss(ctx context.Context, store *inputdelivery.ManagedStore, direct inputdelivery.ManagedKey) error {
	direct.Kind = inputdelivery.ManagedComposer
	if _, err := store.Load(ctx, direct); err == nil {
		return inputdelivery.ErrConflict
	} else if !errors.Is(err, inputdelivery.ErrNotFound) {
		return err
	}
	return nil
}

func (s *Server) logSnajpagentDirectHold(reason string, start time.Time, rechecked bool) {
	s.config.Logger.Printf("protected_direct_held reason=%s duration_ms=%d rechecked=%t", reason, time.Since(start).Milliseconds(), rechecked)
}

type snajpagentWebDirectKey struct{}

type snajpagentWebDirect struct {
	server         *Server
	runtime        *snajpagentHistoryRuntime
	grant          *snajpagentHistoryGrant
	lead           *snajpagentHistoryLead
	transition     *os.File
	transport      *snajpagentHistoryTransport
	identity       backend.Identity
	selection      string
	ordinary       bool
	ordinaryEvent  string
	inputEvent     string
	sendRenewal    bool
	reservedLookup bool
	timerWait      *history.Watermark
	ctx            context.Context
	release        func()
	held           bool
	publishing     bool
	retire         bool
	withdraw       uint64
	prepared       *snajpagentPreparedSendFiles
	store          *inputdelivery.ManagedStore
}

func (s *Server) resolveSnajpagentWebDirect(ctx context.Context, slug string) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	scope := s.snajpagentHistoryScope(slug)
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	selection, _ := ctx.Value(snajpagentWebDirectKey{}).(string)
	queueMutation, _ := ctx.Value(snajpagentWebQueueMutationKey{}).(bool)
	composer := s.snajpagentProtectedComposer() && s.config.SnajpagentNew.CheckOperator(ctx) == nil
	if grant == nil || !grant.audience.lookupSend || grant.audience.receipt != scope || transport == nil ||
		(queueMutation && !composer || !queueMutation && !messageDigestPattern.MatchString(selection)) {
		return target, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	op := &snajpagentWebDirect{server: s, runtime: runtime, grant: grant, transport: transport, selection: selection, ctx: ctx}
	var unlockTransition, unlockDestination func()
	op.release = func() {
		if op.publishing {
			runtime.publication.RUnlock()
		}
		if op.store != nil {
			_ = op.closeAttachmentStore(ctx)
		}
		if unlockDestination != nil {
			unlockDestination()
		}
		if op.lead != nil {
			op.lead.release()
		}
		if unlockTransition != nil {
			unlockTransition()
		}
		stopServer()
		stopGrant()
		cancel()
		if op.withdraw != 0 {
			runtime.clearHistoryGrants(op.withdraw, false)
		} else if op.retire {
			runtime.retireHistoryGrant(grant)
		}
	}
	defer func() {
		if err != nil {
			op.release()
		}
	}()

	// The shared resolver returns capabilities by value before invoking
	// MutationLock.Lock. Acquire the lock owner's lease here, after the
	// bounded body is already in memory, to check its live Send capability.
	budget := 200 * time.Millisecond
	plainDirect, _ := ctx.Value(snajpagentWebPlainDirectKey{}).(bool)
	plainSend, _ := ctx.Value(snajpagentWebPlainSendKey{}).(bool)
	fileLookup, _ := ctx.Value(snajpagentWebDirectFileLookupKey{}).(bool)
	if plainDirect || composer && plainSend || fileLookup {
		budget = snajpagentSnapshotTimeout
	}
	started := time.Now()
	wait, stopWaiting := context.WithTimeout(ctx, budget)
	defer stopWaiting()
	op.transition, unlockTransition, err = s.acquireTransitionContext(wait, unix.LOCK_SH)
	if err != nil || op.transition == nil {
		if plainDirect {
			s.logSnajpagentDirectHold("transition_lock", started, false)
		}
		return target, sessionlaunch.ErrHeld
	}
	_, observed := runtime.observedHistoryGrant(scope)
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(op.transition, s.config.TransitionLock) {
			return errSnajpagentHistoryAuthority
		}
		return s.checkSnajpagentHistoryAuthority(ctx, op.transition, false)
	}
	slugLock, err := session.LockExistingRuntimeSharedContext(wait, s.config.AuthorityDir, slug)
	stopWaiting()
	if err != nil {
		if plainDirect {
			s.logSnajpagentDirectHold("runtime_lock", started, false)
		}
		return target, err
	}
	op.lead, err = s.openProtectedHistoryLeadLocked(ctx, scope, slugLock, check)
	if err != nil {
		if plainDirect {
			reason := "custody"
			if errors.Is(err, errSnajpagentHistoryBusy) {
				reason = "team_lock"
			}
			s.logSnajpagentDirectHold(reason, started, false)
		}
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			op.withdraw = observed
		}
		return target, err
	}
	ref := grant.audience.handle.Conversation
	// Custody verification uses the operation context. Start the destination
	// lock wait only when the verified lead is ready to acquire it.
	destinationBudget := 200 * time.Millisecond
	textDelivery, _ := ctx.Value(snajpagentWebTextDeliveryKey{}).(bool)
	waitForSnapshot := textDelivery
	if fileLookup && !queueMutation {
		pair := s.pairedSnajpagentFileWriter(op.lead)
		waitForSnapshot = waitForSnapshot || pair != nil && pair.CheckFileRecovery != nil
	}
	if waitForSnapshot && op.lead.audience == grant.audience && !op.lead.audience.archived {
		destinationBudget = snajpagentSnapshotTimeout
	}
	destinationWait, stopDestination := context.WithTimeout(ctx, destinationBudget)
	unlockDestination, err = op.lead.lockDeliveryDestination(destinationWait, s, ref)
	stopDestination()
	if err != nil {
		if plainDirect {
			s.logSnajpagentDirectHold("destination_lock", started, false)
		}
		return target, err
	}
	if err := op.recheck(ctx); err != nil {
		return target, err
	}
	worker := op.lead.custody.Spec.Worker
	isFixed := worker.NativeDirect || op.lead.receipt.Request.Team != nil || runtime.services.protected.selectionMenu == nil
	selectionReady := isFixed && !worker.FixedPrimarySelection || s.bindSnajpagentDeliverySelection(ctx, op.lead) == nil
	lead := op.lead.custody
	op.identity = backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: lead.Spec.Worker.WorkingDirectory, Generation: grant.audience.handle.Generation}
	op.ordinary, _ = ctx.Value(snajpagentWebOrdinarySendKey{}).(bool)
	stagedRetry, _ := ctx.Value(snajpagentWebDirectRetryKey{}).(bool)
	canSend := !stagedRetry && selectionReady && op.checkAction(ctx) == nil
	if queueMutation {
		return conversation.BackendTarget{
			Identity: op.identity, Operations: backend.Operations{Verify: op, QueueMutate: op},
			Capabilities:        conversation.Capabilities{QueueMutate: canSend},
			LookupQueueMutation: op.MutateQueue, MutationLock: op, Release: op.release,
		}, nil
	}
	target = conversation.BackendTarget{
		Identity: op.identity, Operations: backend.Operations{Verify: op, Send: op},
		Capabilities: conversation.Capabilities{Send: canSend}, LookupSend: op.Send,
		MutationLock: op, Release: op.release,
	}
	if composer {
		target.LookupDelivery = op.Send
		target.Capabilities.InputDelivery = canSend
	}
	files := s.snajpagentDirectFileChecks(op.lead, runtime.services.protected)
	if files.upload != nil && !op.ordinary {
		target.Attachments = op
	}
	if files.recovery != nil && !op.ordinary {
		target.LookupSendAttachments = op.lookupFiles
	}
	return target, nil
}

func (op *snajpagentWebDirect) Verify(ctx context.Context, id backend.Identity) error {
	if id != op.identity {
		return sessionlaunch.ErrHeld
	}
	return op.recheck(ctx)
}

func (op *snajpagentWebDirect) Lock(ctx context.Context) error {
	if op.held {
		return sessionlaunch.ErrHeld
	}
	if err := op.recheck(ctx); err != nil {
		return err
	}
	op.held = true
	return nil
}

func (op *snajpagentWebDirect) Unlock() {
	// Release is deferred by the shared handler even if the bounded
	// transport aborts or an intermediate verification failed.
	if op.publishing {
		op.transport.finish()
	}
	op.held = false
}

func (op *snajpagentWebDirect) recheck(ctx context.Context) error {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	return op.recheckLocked(ctx)
}

func (op *snajpagentWebDirect) recheckLocked(ctx context.Context) error {
	if op.sendLifetimeErr(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return op.recheckCustodyLocked(ctx)
}

func (op *snajpagentWebDirect) recheckCustodyLocked(ctx context.Context) error {
	scope := op.grant.audience.receipt
	if op.runtime.grants[scope] != op.grant || ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	lead := op.lead
	if lead.audience != op.grant.audience || lead.custody.Spec.Worker.ManagedNewV1 == "" {
		op.retire = true
		return sessionlaunch.ErrHeld
	}
	current, err := lead.reopen(ctx, scope)
	if err != nil || !reflect.DeepEqual(current, lead.custody) {
		if ctx.Err() == nil && op.sendLifetimeErr(ctx) == nil {
			if lead.authorityLost {
				op.withdraw = op.runtime.nextGrant
			} else {
				op.retire = true
			}
		}
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (op *snajpagentWebDirect) checkAction(ctx context.Context) error {
	return op.server.checkSnajpagentLeadSend(ctx, op.grant.audience.receipt, op.lead)
}

func (s *Server) checkSnajpagentLeadSend(ctx context.Context, scope SnajpagentReceiptScope, lead *snajpagentHistoryLead) error {
	admit := s.snajpagentHistory.services.protected.admitSend
	if admit == nil || s.installedTeams == nil || s.installedTeams.Managed && !lead.teamHeld {
		return sessionlaunch.ErrHeld
	}
	if err := s.checkSnajpagentFixedProvider(ctx, lead); err != nil {
		return err
	}
	if _, plan := ctx.Value(snajpagentPlanRequestKey{}).(implementPlanRequest); plan && (lead.custody.Spec.Worker.NativeDirect || s.checkSnajpagentPlan(ctx, "same") != nil) {
		return sessionlaunch.ErrHeld
	}
	return admit(ctx, scope, lead.custody, lead.selection)
}

func (op *snajpagentWebDirect) readAdmission(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
	op.runtime.publication.RLock()
	defer op.runtime.publication.RUnlock()
	if op.runtime.grants[scope] != op.grant || ctx.Err() != nil || op.sendLifetimeErr(ctx) != nil {
		return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
	}
	return op.lead.admit(ctx, scope)
}

func (op *snajpagentWebDirect) Send(ctx context.Context, identity backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
	if request.Delivery != "" && !op.ordinary {
		return op.sendComposer(ctx, identity, request)
	}
	return op.send(ctx, identity, request, nil)
}

type snajpagentAdmittedSendKey struct{}

// The shared handler supplies the admitted context after validation and
// locking. Keep its absolute deadline and bind it to server and grant loss.
// The original request still governs resolution, locking and HTTP publication.
func (op *snajpagentWebDirect) sendContext(parent context.Context, fresh bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	staged, _ := parent.Value(snajpagentWebPlainSendKey{}).(bool)
	_, bounded := parent.Deadline()
	if !fresh || !staged || !bounded || op.ordinary || !op.server.snajpagentSendRenewalWriter(op.lead) {
		stop := context.AfterFunc(op.ctx, cancel)
		return ctx, func() { stop(); cancel() }
	}
	ctx = context.WithValue(ctx, snajpagentAdmittedSendKey{}, op)
	stopServer := context.AfterFunc(op.server.operationContext, cancel)
	stopGrant := context.AfterFunc(op.grant.ctx, cancel)
	if op.sendLifetimeErr(ctx) != nil {
		cancel()
	}
	return ctx, func() { stopServer(); stopGrant(); cancel() }
}

func (op *snajpagentWebDirect) sendLifetimeErr(ctx context.Context) error {
	if ctx.Value(snajpagentAdmittedSendKey{}) == op {
		if err := op.server.operationContext.Err(); err != nil {
			return err
		}
		return op.grant.ctx.Err()
	}
	return op.ctx.Err()
}

func (op *snajpagentWebDirect) allowsSendRenewal(id, text string) bool {
	return !op.ordinary && validSnajpagentOrdinaryText(text) && queueClientMessageIDPattern.MatchString(id) &&
		op.server.snajpagentProtectedComposer() && op.server.snajpagentSendRenewalWriter(op.lead)
}

func (s *Server) snajpagentSendRenewalWriter(lead *snajpagentHistoryLead) bool {
	installed, app := s.config.SnajpagentNew, lead.custody.Spec.Descriptor.AppStorePath
	return s.snajpagentHistory.services.protected.storeVersion == 2 &&
		installed.isPrimaryPairedWriter(app) && !installed.isRetainedPairedWriter(app)
}

func (installed *SnajpagentNewServices) allowsDirectReadmission(app string) bool {
	writer := installed.primaryPairedWriter(app)
	return writer != nil && writer.AllowsDirectReadmission
}

func (op *snajpagentWebDirect) wantsSendLookupRenewal(ctx context.Context, id, text string) bool {
	requested, _ := ctx.Value(snajpagentWebSendLookupRenewalKey{}).(bool)
	return requested && op.allowsSendRenewal(id, text)
}

func (op *snajpagentWebDirect) markSendLookupRenewal(ctx context.Context) error {
	check := func(ctx context.Context) error {
		if err := op.server.config.SnajpagentNew.CheckOperator(ctx); err != nil {
			return err
		}
		return op.checkAction(ctx)
	}
	if err := check(ctx); err != nil {
		return err
	}
	op.sendRenewal = true
	op.transport.checkPublication = check
	return nil
}

func (op *snajpagentWebDirect) send(ctx context.Context, identity backend.Identity, request backend.SendRequest, files *snajpagentDirectFiles) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	plan, isPlan := ctx.Value(snajpagentPlanRequestKey{}).(implementPlanRequest)
	if op.ordinary && (isPlan || files != nil || op.prepared != nil || !validSnajpagentOrdinaryText(request.Message)) {
		return held, sessionlaunch.ErrHeld
	}
	if isPlan && (files != nil || op.prepared != nil || request.Message != snajpagentImplementPlanText ||
		request.ActionContext != "plan:"+plan.PlanTurnID+":"+plan.PlanSHA256) {
		return held, sessionlaunch.ErrHeld
	}
	if !op.held || identity != op.identity || request.Delivery != "" || (!isPlan && request.ActionContext != "") ||
		(request.Message == "" && files == nil) || len(request.Message) > session.MaxMessageBytes {
		return held, sessionlaunch.ErrHeld
	}
	ctx, cancel := op.sendContext(ctx, !request.Retry && !isPlan && files == nil && op.prepared == nil)
	defer cancel()
	if err := op.recheck(ctx); err != nil {
		return held, err
	}

	lead := op.lead.custody
	services := op.runtime.services.protected
	read := op.readAdmission
	if isPlan {
		read = func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if err := op.server.checkSnajpagentPlan(ctx, "recover"); err != nil {
				return SnajpagentReceiptAdmission{}, err
			}
			return op.readAdmission(ctx, scope)
		}
	}
	var caption string
	var private *sessionview.PrivateInput
	if files != nil {
		caption, request.Message = request.Message, ""
		read = func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if err := op.checkFileRecovery(ctx); err != nil {
				return SnajpagentReceiptAdmission{}, err
			}
			return op.readAdmission(ctx, scope)
		}
	} else if prepared := op.prepared; prepared != nil {
		if request.Retry || request.ClientUserMessageID != prepared.claim.Attempt || request.Message != prepared.claim.Wire {
			return held, sessionlaunch.ErrHeld
		}
		files, caption, private = &prepared.files, prepared.claim.Text, prepared.private
	} else if op.server.uploadStore != nil && op.server.uploadStore.ValidateInitialText(request.Message) != nil {
		return held, sessionlaunch.ErrHeld
	}
	sentFresh := false
	installed := op.server.config.SnajpagentNew
	var issue *snajpagentDirectIssue
	if !request.Retry {
		allowGatewayExpiry := false
		issue = &snajpagentDirectIssue{
			host: services.host, native: *services.direct,
			renewableOffer: !op.ordinary && !isPlan && files == nil && services.storeVersion == 2 &&
				installed.isPrimaryPairedWriter(lead.Spec.Descriptor.AppStorePath) &&
				!installed.isRetainedPairedWriter(lead.Spec.Descriptor.AppStorePath),
			allowRenewal: !isPlan && files == nil && op.allowsSendRenewal(request.ClientUserMessageID, request.Message),
			recheckReserve: !op.ordinary && !isPlan && services.storeVersion == 2 &&
				(private != nil || files == nil && installed.isRetainedPairedWriter(lead.Spec.Descriptor.AppStorePath)),
			action: func(ctx context.Context, _ snajpagentDirectIntent) error {
				sentFresh = true
				if files != nil {
					if err := op.checkUpload(ctx); err != nil {
						return err
					}
				}
				return op.checkAction(ctx)
			},
			selection: func(ctx context.Context, _ snajpagentDirectIntent, snapshot ownerlaunch.JournalSnapshot, state sessionview.State) error {
				if err := op.server.checkSnajpagentEffectiveGoalPolicy(ctx, op.lead, state); err != nil {
					return errors.Join(errSnajpagentDirectSelection, err)
				}
				if isPlan {
					return ctx.Err()
				}
				pinned := snajpagentPinnedHistory{
					snapshot: snapshot, bound: history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256},
				}
				selection, err := op.server.snajpagentDirectSelectionAtState(op.lead, state)
				if err != nil {
					return errors.Join(errSnajpagentDirectSelection, err)
				}
				current := snajpagentSendFrontier(op.runtime.key, op.grant, lead.Owner, pinned, selection, state, issue.stop.OperationID, op.lead.binding.Revision)
				if op.ordinary && current != "" {
					current = snajpagentOrdinarySendFrontier(op.runtime.key, current)
				}
				if current == "" {
					return errSnajpagentDirectSelection
				}
				allowGatewayExpiry = snajpagentGatewayDeliveryAllowsExpiry(lead.Spec.Worker, op.lead.receipt, selection)
				if !hmac.Equal([]byte(current), []byte(op.selection)) {
					if files != nil && op.idleFileSelection(ctx, selection, issue.stop.OperationID) {
						return ctx.Err()
					}
					if issue.renewableOffer {
						return errSnajpagentDirectExpiredOffer
					}
					return errSnajpagentDirectSelection
				}
				return ctx.Err()
			},
		}
		if op.ordinary {
			issue.ordinary = op.proveOrdinary
		}
		if issue.renewableOffer && installed.waitsForDirectTimer(lead.Spec.Descriptor.AppStorePath) {
			issue.waitForTimer = op.waitForProvedTimer
		}
		if lead.Spec.Worker.NativeTeamFallback || lead.Spec.Worker.NativeDirect {
			issue.enrollment = func(ctx context.Context, state sessionview.State) (string, error) {
				return op.server.snajpagentDirectEnrollment(ctx, state, allowGatewayExpiry, op.checkAction)
			}
		}
		if isPlan {
			issue.plan = func(ctx context.Context, intent *snajpagentDirectIntent) error {
				proposal, err := op.server.captureSnajpagentPlan(ctx, op.grant, op.lead)
				proposal.stopOperation = issue.stop.OperationID
				if err != nil || !messageDigestPattern.MatchString(proposal.revision) ||
					!proposal.matches(op.runtime.key, op.grant, op.lead, plan, intent.Selection) {
					return errSnajpagentDirectSelection
				}
				intent.Frontier, intent.ProtectedDirectRevision = sessionview.DirectWatermark(proposal.bound), proposal.revision
				return nil
			}
		}
		if op.prepared != nil && private != nil {
			issue.files = func(ctx context.Context) (*uploads.UploadClaimProof, error) {
				return op.server.uploadStore.VerifySendClaim(ctx, op.prepared.claim)
			}
		}
	}
	renewLookup := request.Retry && !isPlan && files == nil &&
		op.wantsSendLookupRenewal(ctx, request.ClientUserMessageID, request.Message)
	var resumeCheck func(context.Context) error
	var readAttached func(context.Context, sessionlaunch.LeadCustody) (bool, error)
	if renewLookup || issue != nil && issue.allowRenewal && files == nil {
		resumeCheck = func(ctx context.Context) error {
			if err := installed.CheckOperator(ctx); err != nil {
				return err
			}
			return op.checkAction(ctx)
		}
		if installed.allowsDirectReadmission(lead.Spec.Descriptor.AppStorePath) {
			readAttached = func(ctx context.Context, custody sessionlaunch.LeadCustody) (bool, error) {
				ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
				defer cancel()
				group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
				if err != nil {
					return false, err
				}
				return services.direct.controllerAttached(ctx, custody, group)
			}
		}
	}
	var recoverIssued func(context.Context, snajpagentDirectDelivery, inputdelivery.ManagedAttempt, error) (backend.SendResult, error)
	if !op.ordinary && !request.Retry && !isPlan && files == nil && installed != nil && installed.CheckOperator != nil {
		recoverIssued = op.recoverIssuedDirect
	}
	result, err := op.server.deliverSnajpagentDirect(ctx, snajpagentDirectIntent{
		Recipient: op.grant.audience.handle.Conversation,
		BrowserID: request.ClientUserMessageID, Text: request.Message, Selection: op.selection, PlanContext: request.ActionContext, Ordinary: op.ordinary, Files: files, Caption: caption, PrivateInput: private,
	}, snajpagentDirectAccess{
		Transition: op.transition, Read: read, Owner: lead.Owner, store: op.store,
		Provision: inputdelivery.ManagedProvisionScope{
			WorkspaceName: op.server.config.WorkspaceName,
			Workspace:     op.server.config.Workspace,
			StoreVersion:  op.runtime.services.protected.storeVersion,
		},
		destination:    op.lead,
		renewLookup:    renewLookup,
		reservedLookup: &op.reservedLookup,
		resumeCheck:    resumeCheck,
		readAttached:   readAttached,
		recoverIssued:  recoverIssued,
		ordinaryEvent:  func(event string) { op.ordinaryEvent = event },
		inputEvent:     &op.inputEvent,
		openPassive: func(ctx context.Context, custody sessionlaunch.LeadCustody) (*sessionview.Client, func(context.Context) error, error) {
			group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
			if err != nil {
				return nil, nil, err
			}
			connect := services.direct.connect
			if connect == nil {
				connect = ownerlaunch.ConnectView
			}
			return connect(ctx, filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
				filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), lead.Owner, group)
		},
	}, issue)
	if sentFresh && err == nil && result.Outcome == backend.Accepted {
		op.server.continueSnajpagentWork(op.grant.audience.handle.Conversation.Session)
	}
	filesReleased := err == errSnajpagentLegacyFileHeadRefused
	if filesReleased {
		result, err = backend.SendResult{Outcome: backend.NotSubmitted}, nil
	}
	busy := !request.Retry && sentFresh && result.Outcome == backend.NotSubmitted &&
		errors.Is(err, sessionview.ErrControllerBusy)
	if err != nil && !busy {
		return held, err
	}

	if err := op.closeAttachmentStore(ctx); err != nil {
		return held, err
	}
	if files != nil && request.Retry {
		if err := op.checkFileRecovery(ctx); err != nil {
			return held, err
		}
	}
	if sentFresh && (op.checkAction(ctx) != nil || files != nil && op.checkUpload(ctx) != nil) {
		return held, sessionlaunch.ErrHeld
	}
	if files != nil && request.Retry {
		op.transport.checkPublication = op.checkFileRecovery
	} else if files != nil && sentFresh {
		op.transport.checkPublication = op.checkUpload
	}
	if isPlan {
		op.transport.checkPublication = func(ctx context.Context) error {
			if err := op.server.checkSnajpagentPlan(ctx, plan.Action); err != nil {
				return err
			}
			return op.recheckLocked(ctx)
		}
	}
	if renewLookup && result.Outcome == backend.NotSubmitted && result.Retryable {
		if err := op.markSendLookupRenewal(ctx); err != nil {
			return held, err
		}
	}
	if issue != nil && issue.renewalProved {
		if err := installed.CheckOperator(ctx); err != nil {
			return held, err
		}
		op.sendRenewal = true
		op.transport.checkPublication = installed.CheckOperator
	}
	result, err = op.publishSend(ctx, result, busy && !isPlan)
	if filesReleased && err == nil {
		op.transport.Header().Set(snajpagentSendAttachmentsHeader, "released")
	}
	return result, err
}

// Direct execution binds current settings from its proved native state.
// The caller separately admits the action that selected those settings.
func (s *Server) snajpagentDirectSelectionAtState(lead *snajpagentHistoryLead, state sessionview.State) (snajpagentFrontierSelection, error) {
	selection := lead.selection
	if lead.custody.Spec.Worker.FixedPrimarySelection || selection.Selectable && s.snajpagentHistory.services.protected.selectionMenu != nil {
		return currentSnajpagentSelection(lead, state)
	}
	return selection, nil
}

func (s *Server) snajpagentDirectEnrollment(ctx context.Context, state sessionview.State, allowGatewayExpiry bool,
	check func(context.Context) error,
) (string, error) {
	installed := s.config.SnajpagentNew
	value, err := snajpagentWriterEnrollment(ctx, installed, state, check)
	if err != nil || !snajpagentEnrollmentAdmitsGateway(value, allowGatewayExpiry) {
		return "", errors.Join(sessionlaunch.ErrHeld, err)
	}
	return installed.AuthDirectory, ctx.Err()
}

func (native *snajpagentDirectNative) controllerAttached(ctx context.Context, custody sessionlaunch.LeadCustody, group string) (bool, error) {
	read := native.readAttached
	if read == nil {
		read = ownerlaunch.ReadControllerAttached
	}
	dotdir, executable := snajpagentStopPaths(custody)
	return read(ctx, dotdir, executable, custody.Owner, group)
}

func (op *snajpagentWebDirect) publishSend(ctx context.Context, result backend.SendResult, busy bool) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if ctx.Err() != nil || op.ctx.Err() != nil {
		return held, sessionlaunch.ErrHeld
	}
	op.runtime.publication.RLock()
	if err := op.recheckLocked(op.ctx); err != nil {
		op.runtime.publication.RUnlock()
		return held, err
	}
	// The shared dispatch context ends before Unlock. Publication belongs
	// to the outer operation that still owns transition and destination.
	if ctx.Err() != nil || op.ctx.Err() != nil || op.transport.boundJSON(op.ctx) != nil {
		op.runtime.publication.RUnlock()
		return held, sessionlaunch.ErrHeld
	}
	if ctx.Err() != nil || op.ctx.Err() != nil {
		op.transport.abortUnfinished()
		op.runtime.publication.RUnlock()
		panic(http.ErrAbortHandler)
	}
	if result.Outcome == backend.NotSubmitted && result.Retryable && op.timerWait != nil {
		op.grant.directTimerWait.Store(op.timerWait)
	}
	if result.Outcome == backend.NotSubmitted && result.Retryable && op.sendRenewal {
		renewal := "1"
		if op.reservedLookup {
			renewal = snajpagentSendRenewalDirect
		}
		op.transport.Header().Set(snajpagentSendRenewalHeader, renewal)
	}
	if busy {
		op.transport.Header().Set("X-Workspace-Controller-Busy", "1")
	}
	if op.ordinary && result.Outcome == backend.Accepted && op.ordinaryEvent != "" {
		op.transport.Header().Set(snajpagentOrdinaryEventHeader, op.ordinaryEvent)
	}
	if result.Outcome == backend.Accepted && op.inputEvent != "" {
		op.transport.Header().Set(snajpagentInputEventHeader, op.inputEvent)
	}
	op.publishing = true
	return result, nil
}

type snajpagentDirectDelivery struct {
	intent          snajpagentDirectIntent
	key             inputdelivery.ManagedKey
	access          snajpagentDirectAccess
	uploads         *uploads.Store
	admission       SnajpagentReceiptAdmission
	store           *inputdelivery.ManagedStore
	checkRead       func(context.Context) error
	recheck         func(context.Context) error
	bindingRevision uint64
	reserved        *inputdelivery.ManagedAttempt
	commitIssue     func(context.Context, *inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt) error
}

// Only a validated, durably retained receipt supplies this response metadata.
func (d snajpagentDirectDelivery) withInputEvent(result backend.SendResult, sequence uint64, event string) backend.SendResult {
	if result.Outcome != backend.Accepted || d.access.inputEvent == nil || d.intent.PlanContext != "" ||
		sequence == 0 || sequence > math.MaxInt64 {
		return result
	}
	switch event {
	case "input_received", "steering_added", "future_turn_queued":
		*d.access.inputEvent = fmt.Sprintf("event/%d/%s", sequence, event)
	}
	return result
}

type snajpagentDirectIntentDetail struct {
	Boot                    string                 `json:"boot"`
	Files                   *snajpagentDirectFiles `json:"files,omitempty"`
	PID                     int32                  `json:"pid"`
	PlanContext             string                 `json:"plan_context,omitempty"`
	Protocol                string                 `json:"protocol,omitempty"`
	ProtectedDirectRevision string                 `json:"protected_direct_revision,omitempty"`
	ReceiptID               string                 `json:"receipt_id"`
	ReceiptSHA256           string                 `json:"receipt_sha256"`
	Schema                  int                    `json:"schema"`
	Start                   uint64                 `json:"start"`
}

func (d snajpagentDirectDelivery) reservation(id string, generation uint64) inputdelivery.ManagedAttempt {
	owner := d.access.Owner
	revision := d.bindingRevision
	if revision == 0 {
		revision = 3
	}
	protocol := ""
	if d.intent.Ordinary {
		protocol = inputdelivery.ManagedOrdinarySubmitProtocol
	}
	// Flat canonical detail extends the indexed native identity with the
	// process and exact accepted receipt that qualified it.
	detail, _ := json.Marshal(snajpagentDirectIntentDetail{
		Boot: owner.BootID, PID: owner.PID, PlanContext: d.intent.PlanContext, Protocol: protocol, ProtectedDirectRevision: d.intent.ProtectedDirectRevision,
		ReceiptID: d.admission.ExpectedReceiptID, ReceiptSHA256: d.admission.ExpectedReceiptSHA256,
		Schema: 1, Start: owner.StartTicks, Files: d.intent.Files,
	})
	return inputdelivery.ManagedAttempt{
		Schema: 1, Key: d.key,
		Intent: inputdelivery.ManagedIntent{
			Caller: d.key.Member, Target: d.key.Conversation, Incarnation: d.intent.Recipient.Incarnation,
			BindingRevision: revision, Selection: d.intent.Selection, Operation: d.intent.BrowserID,
			Mode: inputdelivery.ManagedDirect, Wire: d.intent.Text, ControllerGeneration: generation,
			Frontier: inputdelivery.ManagedFrontier(d.intent.Frontier), TextSHA256: inputdelivery.ManagedTextSHA256(d.intent.Text), Detail: detail,
		},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: id},
	}
}

func (d snajpagentDirectDelivery) mayReissue(row inputdelivery.ManagedAttempt) bool {
	return !row.Retired && row.InputIssued && reflect.DeepEqual(row.InputProof, inputdelivery.ManagedInputProof{}) &&
		d.access.readAttached != nil && d.access.resumeCheck != nil
}

// proveReservation joins a saved plain Direct to its current mounted owner. A
// fresh POST proves its new selector separately against the live pin.
func (d snajpagentDirectDelivery) proveReservation(ctx context.Context, scope SnajpagentReceiptScope, read SnajpagentReceiptAdmit,
	row inputdelivery.ManagedAttempt, fresh bool,
) error {
	if d.access.destination == nil || d.access.Provision.StoreVersion != 2 || row.Claim == nil || row.Retired ||
		row.InputIssued && !d.mayReissue(row) || row.Key != d.key || row.Key.Member != "lead" ||
		d.intent.Ordinary || d.intent.Files != nil || d.intent.PrivateInput != nil || d.intent.PlanContext != "" {
		return sessionlaunch.ErrHeld
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil {
		return sessionlaunch.ErrHeld
	}
	original := d
	original.bindingRevision = d.access.destination.originalBinding.Revision
	original.intent.Frontier = sessionview.DirectWatermark(row.Intent.Frontier)
	original.intent.ProtectedDirectRevision = detail.ProtectedDirectRevision
	if fresh {
		original.intent.Selection = row.Intent.Selection
	}
	canonical := original.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	canonical.InputIssued = row.InputIssued
	if !reflect.DeepEqual(row, canonical) {
		return sessionlaunch.ErrConflict
	}
	indexed, err := d.store.Claimed(ctx, *row.Claim)
	if err != nil || !reflect.DeepEqual(indexed, row) {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if _, err := d.readyLead(ctx, scope, read); err != nil {
		return err
	}
	if err := d.access.resumeCheck(ctx); err != nil {
		return err
	}
	return d.checkRead(ctx)
}

func (d snajpagentDirectDelivery) bind(row inputdelivery.ManagedAttempt) (*inputadapter.DirectAdapter, backend.Identity, sessionview.DirectRequest, error) {
	identity := backend.Identity{BackendID: string(d.intent.Recipient.Backend), ConversationID: row.Claim.SessionID,
		ScopeKey: row.Key.Conversation, Directory: row.Key.Session.Workspace, Generation: row.Claim.InstanceID}
	target := inputadapter.Target{Identity: identity, OwnerInstance: row.Claim.InstanceID}
	attempt := inputadapter.Attempt{Identity: identity, OwnerInstance: row.Claim.InstanceID,
		Request:      backend.SendRequest{ClientUserMessageID: row.Claim.RequestID, Message: row.Intent.Wire},
		PrivateInput: d.intent.PrivateInput}
	if d.intent.Files != nil {
		attempt.PrivateInputSHA256 = d.intent.Files.PrivateInputSHA256
	}
	generation, frontier := row.Intent.ControllerGeneration, sessionview.DirectWatermark(row.Intent.Frontier)
	guard := []string(nil)
	if d.intent.ProtectedDirectRevision != "" {
		guard = append(guard, d.intent.ProtectedDirectRevision)
	}
	request, err := d.directRequest(row, d.access.Client.Identity(), guard...)
	if err != nil {
		return nil, identity, request, err
	}
	adapter, err := inputadapter.BindDirect(target, attempt, generation, frontier, guard...)
	return adapter, identity, request, err
}

func (d snajpagentDirectDelivery) directRequest(row inputdelivery.ManagedAttempt, issuer sessionview.Identity, guard ...string) (sessionview.DirectRequest, error) {
	request, err := sessionview.NewDirectRequest(issuer, row.Claim.RequestID, row.Intent.ControllerGeneration,
		sessionview.DirectWatermark(row.Intent.Frontier), row.Intent.Wire, guard...)
	if err == nil && d.intent.Files != nil {
		request.PrivateInputSHA256 = d.intent.Files.PrivateInputSHA256
	}
	return request, err
}

func (d snajpagentDirectDelivery) issue(ctx context.Context, issue snajpagentDirectIssue,
	live snajpagentDirectLive, files *uploads.UploadClaimProof,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	row := d.reservation(issue.RequestID, live.controller.Generation)
	if prior := d.reserved; prior != nil && prior.InputIssued {
		if live.controller.Generation <= prior.Intent.ControllerGeneration {
			return held, sessionlaunch.ErrHeld
		}
		// Once the newer exclusive controller is bound to this instance,
		// the old controller can no longer admit any buffered frame. Check
		// its exact tuple before checking and committing the replacement.
		_, _, oldRequest, err := d.bind(*prior)
		if err != nil {
			return held, err
		}
		if err := live.admit(ctx, oldRequest); err != nil {
			return held, err
		}
		row = *prior
		row.Intent.ControllerGeneration = live.controller.Generation
		row.Intent.Selection = d.intent.Selection
	}
	snajpagentDurableStage(ctx, "bind_request")
	adapter, identity, request, err := d.bind(row)
	if err != nil {
		return held, err
	}
	admit := func() error { return live.admit(ctx, request) }
	if files != nil {
		if err := checkSnajpagentAttachmentVisibility(ctx, d.access.Owner, files, live.recheck); err != nil {
			if ctx.Err() == nil && live.checkAction(ctx) == nil {
				d.settleFiles(ctx, "")
				return backend.SendResult{Outcome: backend.NotSubmitted}, nil
			}
			return held, err
		}
	}
	d.commitIssue = issue.commitIssue
	issued, err := d.saveIssued(ctx, row, admit)
	if err != nil {
		if issue.onUnwritten != nil && issued.InputIssued {
			return held, errors.Join(err, issue.onUnwritten(issued, d.checkRead))
		}
		if err == inputdelivery.ErrDirectIntakeHead && files != nil && d.reserved == nil && d.commitIssue == nil {
			prior, readErr := d.store.Load(ctx, d.key)
			if errors.Is(readErr, inputdelivery.ErrNotFound) {
				return held, d.releaseFilesBlockedByIntake(ctx, &issue, nil)
			}
			if readErr != nil || !reflect.DeepEqual(prior, row) {
				return held, errors.Join(err, readErr)
			}
			return held, d.releaseFilesBlockedByIntake(ctx, &issue, &prior)
		}
		return held, err
	}
	checkFrame := live.checkAction
	if files != nil || live.checkEnrollment != nil {
		// DispatchClient has one pre-frame and one post-frame callback.
		// After possible issue the original receipt is independent of the
		// enrollment directory and attachment visibility.
		beforeFrame := true
		checkFrame = func(ctx context.Context) error {
			if err := live.checkAction(ctx); err != nil {
				return err
			}
			if !beforeFrame {
				return nil
			}
			beforeFrame = false
			if files != nil {
				if err := checkSnajpagentAttachmentVisibility(ctx, d.access.Owner, files, live.recheck); err != nil {
					return err
				}
				if err := live.checkAction(ctx); err != nil {
					return err
				}
			}
			if live.checkEnrollment != nil {
				return live.checkEnrollment(ctx)
			}
			return nil
		}
	}
	// DispatchClient reaches submission only after the first callback
	// succeeds. Some exits never call it. After success, ignore later
	// callback outcomes when deciding whether a frame was possible.
	mayHaveIssued := false
	var timing *snajpagentPlainSendTiming
	if d.access.recoverIssued != nil || issue.onUnwritten != nil {
		check := checkFrame
		pass := snajpagentPlainSendPassFrom(ctx)
		checkFrame = func(ctx context.Context) error {
			err := check(ctx)
			if err == nil && !mayHaveIssued {
				if issue.onUnwritten != nil && pass != nil {
					err = pass.enterFrame(ctx)
					if err == nil && timing != nil {
						timing.framePermitted = timing.elapsed()
					}
				}
				mayHaveIssued = err == nil
			}
			return err
		}
	}
	recover := func(cause error) (backend.SendResult, error) {
		if !mayHaveIssued || d.access.recoverIssued == nil {
			return held, cause
		}
		_ = live.client.Close()
		return d.access.recoverIssued(ctx, d, issued, cause)
	}
	timing = snajpagentDurableStage(ctx, "frame")
	observation, err := adapter.DispatchClient(ctx, identity, d.access.Client, live.controller, checkFrame)
	replyAt := timing.elapsed()
	if err != nil {
		if issue.onUnwritten != nil && !mayHaveIssued {
			return held, errors.Join(err, issue.onUnwritten(issued, d.checkRead))
		}
		var actionDenied snajpagentDirectActionDenied
		receipt := observation.Native
		if errors.As(err, &actionDenied) && receipt.ScopedFor(request) && receipt.Status != sessionview.Unknown {
			// Send authorization was withdrawn after the frame. Retain the
			// witness only under renewed read, peer and original Ready proof.
			// The caller still receives the uncertain outcome and we do not wait.
			if readErr := live.recheck(ctx); readErr != nil {
				return held, errors.Join(err, readErr)
			}
			if custodyErr := live.ready(ctx); custodyErr != nil {
				return held, errors.Join(err, custodyErr)
			}
			_, saveErr := d.retain(ctx, &issued, request, sessionview.DirectReceipt{}, observation)
			return held, errors.Join(err, saveErr)
		}
		return recover(err)
	}
	retainReply := func(saved sessionview.DirectReceipt, observed inputadapter.DirectResult, at time.Duration) (backend.SendResult, error) {
		result, err := d.retain(ctx, &issued, request, saved, observed)
		receipt := observed.Native
		if timing != nil && err == nil && result.Outcome == backend.Accepted &&
			receipt.Status == sessionview.Committed && receipt.ScopedFor(request) &&
			issued.InputProof.State == inputdelivery.ManagedProofAccepted && issued.InputProof.Sequence == receipt.Sequence {
			timing.nativeReply = at
		}
		return result, err
	}
	snajpagentDurableStage(ctx, "receipt")
	settled, err := retainReply(sessionview.DirectReceipt{}, observation, replyAt)
	if d.access.recoverIssued != nil && (err != nil || settled.Outcome == backend.Unknown) {
		return recover(err)
	}
	if err != nil || settled.Outcome != backend.Pending {
		return settled, err
	}
	if issue.commitIssue != nil {
		// Only the fresh plain worker has onUnwritten. Readmission and
		// misses leave the saved Pending for normal passive reconciliation.
		if issue.onUnwritten == nil || issued.InputProof.State != inputdelivery.ManagedProofPending ||
			!d.access.Client.BufferCommittedDirectReceipt(ctx, request) {
			return settled, nil
		}
	}
	// The Pending CAS completed before reading settlement on the same client.
	observation, err = adapter.AwaitClient(ctx, identity, d.access.Client, observation.Native, d.recheck)
	replyAt = timing.elapsed()
	if err != nil {
		return recover(err)
	}
	pending, err := snajpagentSavedDirectReceipt(issued.InputProof, request)
	if err != nil {
		return held, err
	}
	settled, err = retainReply(pending, observation, replyAt)
	if d.access.recoverIssued != nil && (err != nil || settled.Outcome == backend.Unknown || settled.Outcome == backend.Pending) {
		return recover(err)
	}
	return settled, err
}

func (op *snajpagentWebDirect) recoverIssuedDirect(ctx context.Context, d snajpagentDirectDelivery, issued inputdelivery.ManagedAttempt, cause error) (backend.SendResult, error) {
	scope := op.grant.audience.receipt
	read := func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope || op.server.requireRegisteredWorkspace(ctx, op.transition) != nil || op.checkIssuedSendReceipt(ctx) != nil ||
			recheckSnajpagentReceiptAdmission(ctx, scope, op.lead.admit, d.admission) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return d.admission, nil
	}
	d.checkRead = func(ctx context.Context) error {
		_, err := read(ctx, scope)
		return err
	}
	return op.recoverIssuedSend(ctx, d.store, issued, cause, func(ctx context.Context, saved inputdelivery.ManagedAttempt) (backend.SendResult, error) {
		return op.server.recoverSnajpagentDirect(ctx, scope, read, d, saved, nil)
	})
}

func (s *Server) recoverSnajpagentDirect(ctx context.Context, scope SnajpagentReceiptScope, read SnajpagentReceiptAdmit,
	d snajpagentDirectDelivery, row inputdelivery.ManagedAttempt, issue *snajpagentDirectIssue,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	// A store wait may outlive the read admission, even for an unissued row.
	if _, err := read(ctx, scope); err != nil {
		return held, err
	}
	if row.Claim == nil || row.Retired {
		return held, agentbackend.ErrBindingConflict
	}
	if d.access.destination != nil {
		d.intent.Frontier = sessionview.DirectWatermark(row.Intent.Frontier)
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.PlanContext != d.intent.PlanContext ||
		d.intent.Ordinary != (detail.Protocol == inputdelivery.ManagedOrdinarySubmitProtocol) ||
		detail.Protocol != "" && detail.Protocol != inputdelivery.ManagedOrdinarySubmitProtocol ||
		detail.PlanContext != "" && !messageDigestPattern.MatchString(detail.ProtectedDirectRevision) ||
		!reflect.DeepEqual(detail.Files, d.intent.Files) {
		return held, agentbackend.ErrBindingConflict
	}
	d.intent.ProtectedDirectRevision = detail.ProtectedDirectRevision
	current := d.access.Owner
	issuer := ownerlaunch.Owner{SessionID: row.Claim.SessionID, InstanceID: row.Claim.InstanceID,
		PID: detail.PID, StartTicks: detail.Start, BootID: detail.Boot}
	if issuer != current {
		if d.access.destination == nil || issue != nil {
			return held, agentbackend.ErrBindingConflict
		}
		d.access.Owner = issuer
	}
	original := d.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	if !reflect.DeepEqual(row.Intent, original.Intent) || *row.Claim != *original.Claim ||
		(d.access.destination == nil && issue != nil && issue.RequestID != row.Claim.RequestID) {
		return held, agentbackend.ErrBindingConflict
	}
	if !row.InputIssued {
		return held, errSnajpagentDirectReserved
	}
	if d.intent.Ordinary && (issuer != current || issue != nil || d.access.destination == nil) {
		return held, agentbackend.ErrBindingConflict
	}
	if issuer != current {
		var guard []string
		if detail.ProtectedDirectRevision != "" {
			guard = []string{detail.ProtectedDirectRevision}
		}
		request, err := d.directRequest(row, sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID}, guard...)
		if err != nil {
			return held, err
		}
		if _, err := snajpagentSavedDirectReceipt(row.InputProof, request); err != nil {
			return held, err
		}
		result, err := recoverSnajpagentHistoricalDelivery(ctx, d.access.destination, d.store, row, issuer, d.checkRead)
		if err != nil {
			return result, err
		}
		return d.withInputEvent(result, row.InputProof.Sequence, row.InputProof.Event), nil
	}
	// The older direct fixture borrows only transition SH. Mounted Send
	// already owns runtime, Team and destination exclusion through response.
	if d.access.destination == nil {
		if issue != nil {
			return held, sessionlaunch.ErrHeld
		}
		runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
		if err != nil {
			return held, err
		}
		defer runtime.Close()
	}
	custody, err := d.readyLead(ctx, scope, read)
	if err != nil {
		return held, err
	}
	if d.access.openPassive != nil {
		d.access.Client, d.access.Recheck, err = d.access.openPassive(ctx, custody)
		if err != nil {
			return held, err
		}
		defer d.access.Client.Close()
	}
	native := sessionview.Identity{SessionID: d.access.Owner.SessionID, InstanceID: d.access.Owner.InstanceID}
	if d.access.Client == nil || d.access.Recheck == nil || d.access.Client.Identity() != native {
		return held, sessionlaunch.ErrHeld
	}
	d.recheck = func(ctx context.Context) error {
		if err := d.access.Recheck(ctx); err != nil {
			return err
		}
		_, err := read(ctx, scope)
		return err
	}
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	if d.intent.Ordinary {
		return d.recoverOrdinary(ctx, row)
	}
	adapter, identity, request, err := d.bind(row)
	if err != nil {
		return held, err
	}
	saved, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	if err != nil {
		return held, err
	}
	if issue == nil && d.access.renewLookup && d.mayReissue(row) && d.proveReservation(ctx, scope, read, row, false) == nil {
		status := func(ctx context.Context) (bool, error) { return d.access.readAttached(ctx, custody) }
		observation, absent, err := adapter.LookupClientBeforeAdmission(ctx, identity, d.access.Client, status, d.recheck)
		if err != nil {
			return held, err
		}
		if absent {
			if err := d.access.resumeCheck(ctx); err != nil {
				return held, err
			}
			if err := d.recheck(ctx); err != nil {
				return held, err
			}
			if d.access.reservedLookup != nil {
				*d.access.reservedLookup = true
			}
			return backend.SendResult{Outcome: backend.NotSubmitted, Retryable: true}, nil
		}
		return d.retain(ctx, &row, request, saved, observation)
	}
	observation, err := adapter.LookupClient(ctx, identity, d.access.Client, saved, d.recheck)
	if err != nil {
		return held, err
	}
	return d.retain(ctx, &row, request, saved, observation)
}

func (d snajpagentDirectDelivery) readyLead(ctx context.Context, scope SnajpagentReceiptScope, read SnajpagentReceiptAdmit) (sessionlaunch.LeadCustody, error) {
	if destination := d.access.destination; destination != nil {
		current, err := destination.reopenAdmitted(ctx, scope, read)
		if err != nil || !reflect.DeepEqual(current, destination.custody) || current.Owner != d.access.Owner ||
			destination.audience.handle.Conversation != d.intent.Recipient {
			return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
		}
		return current, nil
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	ref := d.intent.Recipient
	if err != nil || binding.Backend != ref.Backend || binding.SessionIncarnation != ref.Session.Incarnation ||
		binding.Revision != 3 || len(binding.Conversations) != 1 ||
		binding.Conversations[0] != (session.BackendConversation{Address: "lead", Incarnation: ref.Incarnation, State: "ready", NativeID: ref.NativeID}) {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, read)
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" || lead.Owner != d.access.Owner {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return lead, nil
}

// saveIssued fences the original attempt across all three admission checks.
// Once the issued CAS starts, uncertainty is recoverable only by lookup.
func (d snajpagentDirectDelivery) saveIssued(ctx context.Context, row inputdelivery.ManagedAttempt, admit func() error) (inputdelivery.ManagedAttempt, error) {
	var zero inputdelivery.ManagedAttempt
	snajpagentDurableStage(ctx, "pre_commit")
	if err := admit(); err != nil {
		return zero, err
	}
	issued := row
	issued.InputIssued = true
	if d.commitIssue != nil {
		// The accepted intake row replaces the legacy unissued row. Only
		// a transaction joining that exact head to this native claim can
		// authorize the effect. Do not retry on uncertain persistence.
		if err := d.checkRead(ctx); err != nil {
			return zero, err
		}
		snajpagentDurableStage(ctx, "issue_commit")
		if err := d.commitIssue(ctx, d.reserved, issued); err != nil {
			return zero, err
		}
		snajpagentDurableStage(ctx, "post_commit")
		if err := admit(); err != nil {
			// Only the acknowledged caller may use this row as evidence
			// that the final check reached no frame.
			return issued, err
		}
		return issued, nil
	}
	prior := &row
	if d.reserved == nil {
		if err := d.save(ctx, nil, row); err != nil {
			return zero, err
		}
		if err := admit(); err != nil {
			return zero, err
		}
	} else {
		prior = d.reserved
		if err := d.access.resumeCheck(ctx); err != nil {
			return zero, err
		}
	}
	if err := d.save(ctx, prior, issued); err != nil {
		return zero, err
	}
	if err := admit(); err != nil {
		return zero, err
	}
	return issued, nil
}

func (d snajpagentDirectDelivery) save(ctx context.Context, prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) error {
	if err := d.checkRead(ctx); err != nil {
		return err
	}
	admit := func(ctx context.Context, candidate inputdelivery.ManagedAttempt) error {
		if !reflect.DeepEqual(candidate, next) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	var won bool
	var err error
	if d.reserved != nil && prior == d.reserved && prior.InputIssued {
		won, err = d.store.ReissueUnadmittedDirect(ctx, *prior, next, admit)
	} else if d.reserved != nil && prior == d.reserved {
		won, err = d.store.IssueReservedDirect(ctx, *prior, next, admit)
	} else {
		won, err = d.store.CAS(ctx, prior, next, admit)
	}
	if err != nil {
		// An uncertain commit never grants permission to send. Read only the
		// original key; the next caller must still enter the passive path.
		if readErr := d.checkRead(ctx); readErr != nil {
			return errors.Join(err, readErr)
		}
		_, readErr := d.store.Load(ctx, d.key)
		if errors.Is(readErr, inputdelivery.ErrNotFound) {
			readErr = nil
		}
		if err == inputdelivery.ErrDirectIntakeHead && readErr == nil {
			return err
		}
		return errors.Join(err, readErr)
	}
	if !won {
		return inputdelivery.ErrConflict
	}
	return nil
}

func (d snajpagentDirectDelivery) retain(ctx context.Context, row *inputdelivery.ManagedAttempt, request sessionview.DirectRequest,
	saved sessionview.DirectReceipt, observed inputadapter.DirectResult,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	receipt := observed.Native
	// The store orders Pending above uncertainty. The adapter may return a
	// newer scoped Unknown while the durable row still retains Pending.
	if receipt != saved && receipt.Scoped && !(saved.Status == sessionview.Pending && receipt.Status == sessionview.Unknown) {
		proof, err := snajpagentDirectProof(receipt, request)
		if err != nil {
			return held, err
		}
		next := *row
		next.InputProof = proof
		if err := d.save(ctx, row, next); err != nil {
			return held, err
		}
		*row = next
	}
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	switch receipt.Status {
	case sessionview.Committed:
		d.settleFiles(ctx, fmt.Sprintf("event/%d/input_received", receipt.Sequence))
	case sessionview.Rejected:
		d.settleFiles(ctx, "")
	}
	result := observed.SendResult
	if result.Outcome == backend.Accepted {
		result.Receipt.ClientUserMessageID = d.intent.BrowserID
	}
	return d.withInputEvent(result, row.InputProof.Sequence, row.InputProof.Event), nil
}

// The claim and intent already carry the full original request. Detail encodes
// the only remaining receipt field, its bounded diagnostic, in a closed shape.
type snajpagentDirectProofDetail struct {
	Diagnostic string `json:"diagnostic"`
	Schema     int    `json:"schema"`
}

func snajpagentDirectProof(receipt sessionview.DirectReceipt, request sessionview.DirectRequest) (inputdelivery.ManagedInputProof, error) {
	if receipt.Detail == inputdelivery.ManagedDirectNonissueDiagnostic {
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	return encodeSnajpagentDirectProof(receipt, request)
}

func encodeSnajpagentDirectProof(receipt sessionview.DirectReceipt, request sessionview.DirectRequest) (inputdelivery.ManagedInputProof, error) {
	if !receipt.ScopedFor(request) {
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	state := inputdelivery.ManagedProofUnknown
	switch receipt.Status {
	case sessionview.Pending:
		state = inputdelivery.ManagedProofPending
	case sessionview.Committed:
		state = inputdelivery.ManagedProofAccepted
	case sessionview.Rejected:
		state = inputdelivery.ManagedProofRefused
	}
	detail, err := json.Marshal(snajpagentDirectProofDetail{Diagnostic: receipt.Detail, Schema: 1})
	return inputdelivery.ManagedInputProof{State: state, RequestID: request.RequestID,
		Event: receipt.Event, Sequence: receipt.Sequence, Detail: detail}, err
}

func snajpagentSavedDirectReceipt(proof inputdelivery.ManagedInputProof, request sessionview.DirectRequest) (sessionview.DirectReceipt, error) {
	if proof.State == "" {
		return sessionview.DirectReceipt{}, nil
	}
	var detail snajpagentDirectProofDetail
	if json.Unmarshal(proof.Detail, &detail) != nil || detail.Schema != 1 ||
		detail.Diagnostic == inputdelivery.ManagedDirectNonissueDiagnostic && proof.State != inputdelivery.ManagedProofRefused {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	status := sessionview.Unknown
	switch proof.State {
	case inputdelivery.ManagedProofPending:
		status = sessionview.Pending
	case inputdelivery.ManagedProofAccepted:
		status = sessionview.Committed
	case inputdelivery.ManagedProofRefused:
		status = sessionview.Rejected
	}
	receipt := sessionview.DirectReceipt{Request: request, Status: status, Scoped: true,
		Sequence: proof.Sequence, Event: proof.Event, Detail: detail.Diagnostic}
	expected, err := encodeSnajpagentDirectProof(receipt, request)
	if err != nil || expected.State != proof.State || expected.RequestID != proof.RequestID ||
		proof.TurnID != "" || !bytes.Equal(expected.Detail, proof.Detail) {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	return receipt, nil
}

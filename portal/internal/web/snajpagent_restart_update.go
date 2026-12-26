package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"
)

const restartUpdateKind = "restart-update"

var restartUpdateVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,127}$`)

func validRestartUpdateVersion(version string) bool { return restartUpdateVersion.MatchString(version) }

type restartUpdateOffer struct {
	Slug                string `json:"slug"`
	TargetID            string `json:"targetId,omitempty"`
	SessionTargetID     string `json:"sessionTargetId,omitempty"`
	SourceVersion       string `json:"sourceVersion,omitempty"`
	TargetVersion       string `json:"targetVersion,omitempty"`
	InterruptAvailable  bool   `json:"interruptAvailable,omitempty"`
	GoalResumeAvailable bool   `json:"goalResumeAvailable,omitempty"`
	Code                string `json:"code,omitempty"`
	Error               string `json:"error,omitempty"`
}

type restartUpdateRequest struct {
	TargetID        string `json:"targetId"`
	ReceiptID       string `json:"receiptId,omitempty"`
	AllowInterrupt  bool   `json:"allowInterrupt,omitempty"`
	AllowGoalResume bool   `json:"allowGoalResume,omitempty"`
}

const (
	restartUpdateChanged     = "The session or version changed. Review the update again."
	restartUpdateUnsupported = "There’s no compatible update for this session."
	restartUpdateUnproved    = "The saved update could not be verified."
	restartUpdateExpired     = "The update window ended before the session stopped."
)

var errSnajpagentRestartUnsupportedSeat = errors.New("A session agent cannot verify that it is ready to restart.")

func (s *Server) restartUpdateOperator(ctx context.Context) bool {
	if peer, cli := managedNewCLI(ctx); cli {
		return peer.check(ctx, s.snajpagentNewPairedPackage()) == nil
	}
	return s.managedLifecycleOperator(ctx)
}

func (s *Server) snajpagentRestartUpdateStatusAllowed(r *http.Request, slug string, op lifecycleOperation) bool {
	if !s.snajpagentWebIngress(r) || !s.restartUpdateOperator(r.Context()) {
		return false
	}
	if op.State == "idle" {
		return true
	}
	return op.Kind == restartUpdateKind && s.restartUpdateSessionTarget(slug) == op.Options.SessionTargetID
}

func (s *Server) restartUpdateSessionTarget(slug string) string {
	return restartUpdateTrackingTarget(s.config.Workspace, slug)
}

func restartUpdateTrackingTarget(workspace, slug string) string {
	summary, err := session.FindSnajpagentTracking(workspace, slug)
	if err != nil || summary.Archived || summary.Backend == nil || summary.Backend.Kind != snajpagentNewBackend {
		return ""
	}
	identity, _ := lifecycleTargetIdentity(summary)
	return identity
}

func (s *Server) snajpagentRestartUpdateAPI(w http.ResponseWriter, r *http.Request, slug string) {
	if !s.snajpagentWebIngress(r) || !s.restartUpdateOperator(r.Context()) {
		http.NotFound(w, r)
		return
	}
	var request restartUpdateRequest
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		const maxBody = 4096
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil || session.DecodePiCreationJSON(data, &request, maxBody) != nil ||
			!messageDigestPattern.MatchString(request.TargetID) ||
			request.AllowGoalResume && !request.AllowInterrupt ||
			request.ReceiptID != "" && (!messageDigestPattern.MatchString(request.ReceiptID) || request.AllowInterrupt) {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid update request."})
			return
		}
	default:
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		s.writeRestartUpdateError(w, slug, http.StatusServiceUnavailable, "temporary", "The workspace is changing. Try again shortly.")
		return
	}
	defer unlock()
	if s.requireRegisteredWorkspace(ctx, transition) != nil || s.requireCurrentHostProfileIdentity() != nil ||
		!s.restartUpdateOperator(ctx) {
		http.NotFound(w, r)
		return
	}
	owner, err := session.PendingLifecycle(s.config.Workspace, slug)
	if err != nil || owner != "" {
		s.writeRestartUpdateError(w, slug, http.StatusConflict, "lifecycle_pending", "Another lifecycle operation must finish before this update.")
		return
	}
	current, exists, revision := s.captureLifecycleOperation(slug)
	trackingID := s.restartUpdateSessionTarget(slug)
	if trackingID == "" {
		s.writeRestartUpdateError(w, slug, http.StatusConflict, "unsupported", restartUpdateUnsupported)
		return
	}
	operationID, targetID, err := s.snajpagentUpdatePending(slug)
	if err != nil {
		s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", restartUpdateUnproved)
		return
	}
	pending := operationID != "" || targetID != "" ||
		exists && (current.Kind != restartUpdateKind && current.State != "complete" || restartUpdateUnresolved(current))
	if r.Method == http.MethodGet {
		offer := s.readRestartUpdateOffer(ctx, slug, trackingID, pending)
		s.writeJSON(w, http.StatusOK, offer)
		return
	}

	var options lifecycleOperationOptions
	var allowInterrupt, allowGoalResume bool
	if request.ReceiptID != "" {
		if !exists || current.Kind != restartUpdateKind || request.ReceiptID != current.ReceiptID ||
			request.TargetID != current.Options.TargetID || current.Options.SessionTargetID != trackingID ||
			operationID == "" || operationID != current.Options.JournalID || targetID != current.Options.TargetID {
			s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", restartUpdateUnproved)
			return
		}
		if current.State == "running" {
			s.writeJSON(w, http.StatusAccepted, current)
			return
		}
		options = current.Options
	} else {
		if exists && restartUpdateUnresolved(current) &&
			current.Options.TargetID == request.TargetID && current.Options.SessionTargetID == trackingID {
			s.writeJSON(w, http.StatusAccepted, current)
			return
		}
		offer := s.readRestartUpdateOffer(ctx, slug, trackingID, pending)
		if offer.TargetID != request.TargetID {
			if offer.Error == "" {
				offer.Code, offer.Error = "target_changed", restartUpdateChanged
			}
			offer.TargetID = ""
			s.writeJSON(w, http.StatusConflict, offer)
			return
		}
		if request.AllowInterrupt && !offer.InterruptAvailable || request.AllowGoalResume && !offer.GoalResumeAvailable {
			s.writeRestartUpdateError(w, slug, http.StatusConflict, "target_changed", restartUpdateChanged)
			return
		}
		allowInterrupt, allowGoalResume = request.AllowInterrupt, request.AllowGoalResume
		operationID, err = newLifecycleOperationID()
		if err != nil {
			s.writeRestartUpdateError(w, slug, http.StatusInternalServerError, "temporary", "Could not create the update receipt.")
			return
		}
		options = lifecycleOperationOptions{TargetID: offer.TargetID, JournalID: operationID,
			SourceVersion: offer.SourceVersion, TargetVersion: offer.TargetVersion, SessionTargetID: trackingID}
	}
	s.acceptRestartUpdate(ctx, w, slug, current, exists, revision, request.ReceiptID, options, allowInterrupt, allowGoalResume)
}

func (s *Server) readRestartUpdateOffer(ctx context.Context, slug, trackingID string, pending bool) restartUpdateOffer {
	response := restartUpdateOffer{Slug: slug, SessionTargetID: trackingID}
	if pending {
		response.Code, response.Error = "held", "An unfinished lifecycle operation already owns this session."
		return response
	}
	preflight, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	offer, err := s.snajpagentUpdateOffer(preflight, slug)
	response.Code = offer.Code
	if validRestartUpdateVersion(offer.SourceVersion) {
		response.SourceVersion = offer.SourceVersion
	}
	if validRestartUpdateVersion(offer.TargetVersion) {
		response.TargetVersion = offer.TargetVersion
	}
	switch {
	case s.restartUpdateSessionTarget(slug) != trackingID:
		response.Code, response.Error = "target_changed", restartUpdateChanged
	case offer.Code == "already_current" && response.TargetVersion != "":
		response.Error = "This session already runs Snajpagent " + response.TargetVersion + "."
	case offer.Code == "unsupported" && errors.Is(err, errSnajpagentRestartUnsupportedSeat):
		response.Error = errSnajpagentRestartUnsupportedSeat.Error()
	case offer.Code == "unsupported":
		response.Error = restartUpdateUnsupported
	case preflight.Err() != nil:
		response.Code, response.Error = "temporary", "Could not check whether the session is ready to restart."
	case err != nil && offer.Code == "held":
		response.Error = boundedLifecycleError(err.Error())
	case err != nil || offer.Code != "" || !messageDigestPattern.MatchString(offer.TargetID) ||
		response.SourceVersion == "" || response.TargetVersion == "":
		response.Code, response.Error = "unsupported", restartUpdateUnsupported
	default:
		response.TargetID, response.InterruptAvailable = offer.TargetID, offer.InterruptAvailable
		response.GoalResumeAvailable = offer.GoalResumeAvailable
	}
	return response
}

func (s *Server) acceptRestartUpdate(ctx context.Context, w http.ResponseWriter, slug string, current lifecycleOperation,
	existed bool, revision uint64, retry string, options lifecycleOperationOptions, allowInterrupt, allowGoalResume bool,
) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	op := lifecycleOperation{
		Slug: slug, Kind: restartUpdateKind, Managed: true, State: "running", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/" + slug + "/", Attempt: 1, Options: options,
		ReceiptID: options.JournalID,
	}

	if !s.restartUpdateOperator(ctx) {
		s.writeRestartUpdateError(w, slug, http.StatusForbidden, "denied", "Request refused.")
		return
	}
	if s.restartUpdateSessionTarget(slug) != options.SessionTargetID {
		s.writeRestartUpdateError(w, slug, http.StatusConflict, "target_changed", restartUpdateChanged)
		return
	}
	s.operationMu.Lock()
	saved, present := s.operations[slug]
	if ctx.Err() != nil || s.closing || existed != present || s.operationRevisions[slug] != revision ||
		existed && !sameLifecycleOperation(current, saved) {
		s.operationMu.Unlock()
		s.writeRestartUpdateError(w, slug, http.StatusConflict, "target_changed", restartUpdateChanged)
		return
	}
	if retry != "" {
		confirmed, err := s.readRestartUpdateStopIntent(current)
		if err != nil || confirmed.State != "paused" {
			s.operationMu.Unlock()
			s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", restartUpdateUnproved)
			return
		}
		if expired, ok := expireSnajpagentRestartStarting(confirmed, time.Now()); ok {
			err := s.replaceLifecycleOperationLocked(slug, expired)
			s.operationMu.Unlock()
			if err != nil {
				s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", restartUpdateUnproved)
				return
			}
			s.requestDisplayRefresh(true)
			s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", expired.Error)
			return
		}
		if confirmed.Phase == "starting" && snajpagentRestartMayHaveInterrupted(confirmed) {
			s.operationMu.Unlock()
			s.writeRestartUpdateError(w, slug, http.StatusConflict, "held", confirmed.Error)
			return
		}
		op.ReceiptID, op.StartedAt, op.Attempt = confirmed.ReceiptID, confirmed.StartedAt, confirmed.Attempt+1
		op.Options = confirmed.Options
		if snajpagentRestartMayHaveInterrupted(confirmed) {
			op.Error = confirmed.Error
		}
		if confirmed.Options.JournalExpected {
			op.Phase = "stopping"
		}
	}
	store := s.operationStore.restartUpdateStore()
	if err := store.reserveOperation(slug, op); err != nil {
		s.operationMu.Unlock()
		s.writeRestartUpdateError(w, slug, http.StatusInsufficientStorage, "temporary", "Could not save another lifecycle receipt.")
		return
	}
	if err := s.replaceLifecycleOperationLocked(slug, op); err != nil {
		if persisted, found, readErr := readSnajpagentUpdateReceipt(s.snajpagentHistoryScope(slug)); readErr == nil &&
			found && sameLifecycleRequest(op, persisted) {
			persisted.State = "paused"
			if !snajpagentRestartMayHaveInterrupted(persisted) {
				persisted.Error = restartUpdateUnproved
			}
			s.operations[slug] = persisted
			s.operationRevisions[slug]++
			s.publishLifecycleSnapshot(slug, persisted, time.Time{})
		}
		s.operationMu.Unlock()
		s.writeRestartUpdateError(w, slug, http.StatusInternalServerError, "temporary", "Could not save the update receipt.")
		return
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	s.requestDisplayRefresh(true)
	goalAccepted := retry == "" && allowInterrupt && allowGoalResume
	go s.runRestartUpdateJob(op, retry == "" && allowInterrupt, goalAccepted)
	if goalAccepted {
		s.writeJSON(w, http.StatusAccepted, restartUpdateResponse{op, "pending"})
		return
	}
	s.writeJSON(w, http.StatusAccepted, op)
}

func (s *Server) writeRestartUpdateError(w http.ResponseWriter, slug string, status int, code, message string) {
	s.writeJSON(w, status, restartUpdateOffer{Slug: slug, Code: code, Error: message})
}

// Two store files can retain terminal history for the same slug. An
// unresolved acceptance always wins over terminal history, never over a
// different unfinished operation.
func mergeRestartUpdateReceipts(operations, updates map[string]lifecycleOperation) error {
	for slug, update := range updates {
		ordinary, exists := operations[slug]
		if exists && ordinary.State != "complete" && restartUpdateUnresolved(update) {
			return errors.New("conflicting lifecycle receipts for " + slug)
		}
		updateTime, _ := time.Parse(time.RFC3339Nano, update.UpdatedAt)
		ordinaryTime, _ := time.Parse(time.RFC3339Nano, ordinary.UpdatedAt)
		if !exists || restartUpdateUnresolved(update) ||
			ordinary.State == "complete" && updateTime.After(ordinaryTime) {
			operations[slug] = update
		}
	}
	return nil
}

func restartUpdateUnresolved(op lifecycleOperation) bool {
	return op.Kind == restartUpdateKind && op.State != "complete" &&
		!(op.State == "failed" && op.Phase == "not_started")
}

func validRestartUpdatePhase(op lifecycleOperation) bool {
	switch op.State {
	case "complete":
		return op.Phase == "complete" && op.Options.JournalExpected && !op.UpdateRetryable
	case "failed":
		return op.Phase == "not_started" && !op.Options.JournalExpected && !op.UpdateRetryable
	case "running", "paused":
		return op.Phase == "starting" && !op.Options.JournalExpected ||
			op.Phase == "stopping" && op.Options.JournalExpected
	default:
		return false
	}
}

func snajpagentRestartMayHaveInterrupted(op lifecycleOperation) bool {
	return op.Error == errSnajpagentRestartInterrupted.Error()
}

func restartUpdateDeadlineReached(op lifecycleOperation, now time.Time) bool {
	deadline, err := snajpagentRestartWaitUntil(op.StartedAt, now)
	return err == nil && !now.Before(deadline)
}

// Expire only after the caller has joined the saved receipt: its durable
// starting phase proves service Stop was unissued, even if work was affected.
func expireSnajpagentRestartStarting(op lifecycleOperation, now time.Time) (lifecycleOperation, bool) {
	if op.State != "paused" || op.Phase != "starting" || op.Options.JournalExpected || op.Options.JournalEvidence != "" {
		return op, false
	}
	if !restartUpdateDeadlineReached(op, now) {
		return op, false
	}
	op.State, op.Phase, op.UpdateRetryable = "failed", "not_started", false
	if !snajpagentRestartMayHaveInterrupted(op) {
		op.Error = restartUpdateExpired
	}
	op.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
	op.FinishedAt = op.UpdatedAt
	return op, true
}

// Save the possible outcome before sending any cutoff. A process exit after a
// native effect then retains the warning in the existing receipt. The warning
// carries no consent or authority to interrupt on retry.
func (s *Server) recordSnajpagentInterruptPossibility(ctx context.Context, expected lifecycleOperation) error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	current, exists, err := s.currentRestartUpdateReceipt(expected.Slug)
	if err != nil || !exists || expected.Attempt != 1 || expected.Phase != "starting" ||
		!sameRunningSnajpagentRestart(current, expected) || current.Error != "" || snajpagentRestartAdmissionError(ctx) != nil {
		return errors.Join(err, snajpagentRestartAdmissionError(ctx), errors.New(restartUpdateUnproved))
	}
	current.Error = errSnajpagentRestartInterrupted.Error()
	current.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return s.replaceLifecycleOperationLocked(expected.Slug, current)
}

// The executor owns the external transition and session locks. The receipt
// comparison and durable write are the final admission before the conditional
// Stop exchange. A visible stopping receipt always means possible issue.
func (s *Server) commitSnajpagentUpdateStop(ctx context.Context, slug, targetID, operationID, cutSHA256 string) error {
	if !messageDigestPattern.MatchString(cutSHA256) {
		return errors.New(restartUpdateUnproved)
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	op, exists, err := s.currentRestartUpdateReceipt(slug)
	if err != nil {
		return err
	}
	if !exists || op.State != "running" || op.Options.TargetID != targetID ||
		op.Options.JournalID != operationID || snajpagentRestartAdmissionError(ctx) != nil {
		return errors.New(restartUpdateUnproved)
	}
	if op.Phase != "starting" || op.Options.JournalExpected || op.Options.JournalEvidence != "" {
		return errors.New(restartUpdateUnproved)
	}
	op.Phase = "stopping"
	op.Options.JournalExpected = true
	op.Options.JournalEvidence = cutSHA256
	op.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := snajpagentRestartAdmissionError(ctx); err != nil {
		return err
	}
	if err := s.replaceLifecycleOperationLocked(slug, op); err != nil {
		return err
	}
	return snajpagentRestartAdmissionError(ctx)
}

// Caller holds operationMu. In particular, a failed directory sync after a
// rename cannot turn an uncertain Stop-intent publication into no effect.
func (s *Server) currentRestartUpdateReceipt(slug string) (lifecycleOperation, bool, error) {
	current, exists := s.operations[slug]
	if !exists || current.Kind != restartUpdateKind {
		return lifecycleOperation{}, false, nil
	}
	current, err := s.readRestartUpdateStopIntent(current)
	return current, err == nil, err
}

func (s *Server) readRestartUpdateStopIntent(current lifecycleOperation) (lifecycleOperation, error) {
	saved, exists, err := readSnajpagentUpdateReceipt(s.snajpagentHistoryScope(current.Slug))
	if err != nil {
		return current, err
	}
	if !exists || !sameLifecycleRequest(saved, current) ||
		current.Options.JournalEvidence != "" && current.Options.JournalEvidence != saved.Options.JournalEvidence {
		return current, errors.New(restartUpdateUnproved)
	}
	if saved.Error == errSnajpagentRestartInterrupted.Error() {
		current.Error = saved.Error
	}
	switch saved.Phase {
	case "complete", "not_started":
		return saved, nil
	case "stopping":
		current.Phase = "stopping"
		current.Options.JournalExpected = true
		current.Options.JournalEvidence = saved.Options.JournalEvidence
	case "starting":
		if current.Options.JournalExpected {
			return current, errors.New(restartUpdateUnproved)
		}
	}
	return current, nil
}

type restartUpdateResponse struct {
	lifecycleOperation
	GoalResumeOutcome string `json:"goalResumeOutcome"`
}

type restartUpdateGoalNotice struct {
	receipt, target, journal string
	attempt                  int
	outcome                  string
}

// This authorized status projection never enters a lifecycle receipt or CAS.
func (s *Server) restartUpdateStatusProjection(op lifecycleOperation) any {
	if op.State == "running" {
		return op
	}
	s.operationMu.Lock()
	notice := s.restartGoalNotices[op.Slug]
	current, exists := s.operations[op.Slug]
	s.operationMu.Unlock()
	var outcome string
	if exists && sameLifecycleRequest(current, op) &&
		notice.receipt == op.ReceiptID && notice.target == op.Options.TargetID &&
		notice.journal == op.Options.JournalID && notice.attempt == op.Attempt {
		outcome = notice.outcome
	}
	if outcome == "" && snajpagentRestartMayHaveInterrupted(op) && op.Options.JournalExpected &&
		messageDigestPattern.MatchString(op.Options.JournalEvidence) && (op.Phase == "stopping" || op.Phase == "complete") {
		outcome = "unconfirmed"
	}
	if outcome == "" {
		return op
	}
	if (outcome == "resumed" || outcome == "unconfirmed") && snajpagentRestartMayHaveInterrupted(op) {
		op.Error = snajpagentRestartPossibleEffects
	}
	return restartUpdateResponse{op, outcome}
}

func (s *Server) recordRestartUpdateGoalNotice(started lifecycleOperation, goal *snajpagentRestartGoal) {
	if goal == nil {
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if op, found := s.operations[started.Slug]; !found || !sameLifecycleRequest(op, started) {
		return
	}
	outcome := "not_needed"
	if goal.expected {
		outcome = "unconfirmed"
		if goal.resumed {
			outcome = "resumed"
		}
	}
	if s.restartGoalNotices == nil {
		s.restartGoalNotices = make(map[string]restartUpdateGoalNotice)
	}
	s.restartGoalNotices[started.Slug] = restartUpdateGoalNotice{receipt: started.ReceiptID,
		target: started.Options.TargetID, journal: started.Options.JournalID, attempt: started.Attempt, outcome: outcome}
}

func (s *Server) runRestartUpdateJob(started lifecycleOperation, allowInterrupt, allowGoalResume bool) {
	defer s.operationWG.Done()
	ctx, cancel := context.WithTimeout(s.operationContext, 12*time.Minute)
	defer cancel()
	slug := started.Slug
	var goal *snajpagentRestartGoal
	if allowGoalResume {
		goal = &snajpagentRestartGoal{}
	}
	workerErr := s.runSnajpagentUpdate(ctx, started, allowInterrupt, goal)
	s.recordRestartUpdateGoalNotice(started, goal)

	err := s.withCurrentGeneration(func() error {
		s.operationMu.Lock()
		current, exists, err := s.currentRestartUpdateReceipt(slug)
		s.operationMu.Unlock()
		if err != nil || !exists || !sameLifecycleRequest(current, started) {
			return errors.Join(err, errors.New(restartUpdateUnproved))
		}
		if !restartUpdateUnresolved(current) {
			return nil
		}
		original := current
		current.State = "paused"
		if current.Error == errSnajpagentRestartInterrupted.Error() || errors.Is(workerErr, errSnajpagentRestartInterrupted) {
			current.Error = errSnajpagentRestartInterrupted.Error()
		} else if errors.Is(workerErr, context.DeadlineExceeded) && current.Phase == "starting" &&
			ctx.Err() == nil && restartUpdateDeadlineReached(current, time.Now()) {
			current.Error = restartUpdateExpired
		} else if errors.Is(workerErr, errSnajpagentRoomRelay) {
			current.Error = errSnajpagentRoomRelay.Error()
		} else if errors.Is(workerErr, errSnajpagentUpdateReplay) {
			current.Error = errSnajpagentUpdateReplay.Error()
		} else if errors.Is(workerErr, errSnajpagentRestartDrain) {
			current.Error = restartUpdateUnproved
		} else if workerErr != nil {
			current.Error = boundedLifecycleError(workerErr.Error())
		}
		// With the durable pre-Stop phase still intact, a finished
		// invocation could not have attempted Stop. Interrupted work
		// retains the same receipt for an explicit re-entry.
		if current.Phase == "starting" && workerErr != nil && ctx.Err() == nil {
			current.State, current.Phase = "failed", "not_started"
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		current.UpdatedAt, current.FinishedAt = now, now
		if workerErr == nil {
			// Confirm the released successor within the existing job deadline.
			current = s.observeRestartUpdateWithin(ctx, current)
		} else {
			current = s.observeRestartUpdate(s.operationContext, current)
		}
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		live, exists, err := s.currentRestartUpdateReceipt(slug)
		if err != nil {
			return err
		}
		if !exists || !sameLifecycleOperation(live, original) {
			return nil
		}
		if workerErr == nil && current.State == "complete" && ctx.Err() != nil {
			return ctx.Err()
		}
		return s.replaceLifecycleOperationLocked(slug, current)
	})
	if err != nil {
		s.config.Logger.Printf("persist restart update for %s: %v", slug, err)
		s.operationMu.Lock()
		current, exists := s.operations[slug]
		if exists && restartUpdateUnresolved(current) && sameLifecycleRequest(current, started) {
			current.State = "paused"
			if current.Error == errSnajpagentRestartInterrupted.Error() || errors.Is(workerErr, errSnajpagentRestartInterrupted) {
				current.Error = errSnajpagentRestartInterrupted.Error()
			} else {
				current.Error = restartUpdateUnproved
			}
			s.operations[slug] = current
			s.operationRevisions[slug]++
			s.publishLifecycleSnapshot(slug, current, time.Time{})
		}
		s.operationMu.Unlock()
	}
	s.requestDisplayRefresh(true)
}

// A stopped landing may precede the first background refresh after the
// portal restarts. Coalesce with that refresh through the same receipt CAS.
func (s *Server) refreshRestartUpdateStatus(ctx context.Context, viewed lifecycleOperation, explicit bool) lifecycleOperation {
	original, exists, revision := s.captureLifecycleOperation(viewed.Slug)
	if !exists || !sameLifecycleRequest(viewed, original) {
		return viewed
	}
	if explicit {
		if viewed.State != "paused" || viewed.Phase != "stopping" || !sameRestartUpdateStatusCut(viewed, original) {
			return viewed
		}
		proof, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		observed := original
		if original.State == "paused" && original.Phase == "stopping" {
			observed = s.observeRestartUpdateWithin(proof, original)
		}
		if current, ok := s.finishExplicitRestartUpdateStatus(proof, original, observed); ok {
			return current
		}
		return viewed
	}
	if original.State != "paused" {
		return viewed
	}
	proof, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	updated := s.observeRestartUpdate(proof, original)
	if sameLifecycleOperation(updated, original) {
		return viewed
	}
	accepted, err := s.acceptLifecycleReconciliation(original.Slug, original, true, revision, updated, true, updated)
	if err != nil || !accepted {
		return viewed
	}
	return updated
}

func sameRestartUpdateStatusCut(a, b lifecycleOperation) bool {
	return a.Kind == restartUpdateKind && sameLifecycleRequest(a, b) && a.Options.JournalExpected && b.Options.JournalExpected &&
		messageDigestPattern.MatchString(a.Options.JournalEvidence) && a.Options.JournalEvidence == b.Options.JournalEvidence
}

func (s *Server) finishExplicitRestartUpdateStatus(ctx context.Context, original, observed lifecycleOperation) (lifecycleOperation, bool) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	current, exists := s.operations[original.Slug]
	if !exists || !sameRestartUpdateStatusCut(original, current) || !sameRestartUpdateStatusCut(original, observed) ||
		(current.State != "paused" || current.Phase != "stopping") && (current.State != "complete" || current.Phase != "complete") {
		return lifecycleOperation{}, false
	}
	saved, found, err := readSnajpagentUpdateReceipt(s.snajpagentHistoryScope(original.Slug))
	_, cli := managedNewCLI(ctx)
	if err != nil || !found || !sameLifecycleOperation(saved, current) || !cli || !s.restartUpdateOperator(ctx) ||
		s.restartUpdateSessionTarget(original.Slug) != original.Options.SessionTargetID || ctx.Err() != nil {
		return lifecycleOperation{}, false
	}
	if current.State == "complete" {
		return current, true
	}
	if original.State != "paused" || original.Phase != "stopping" {
		return lifecycleOperation{}, false
	}
	// The display worker may have refreshed diagnostics on this cut while
	// Status proved completion. Keep the current warning and reuse that proof.
	if observed.State == "complete" && observed.Phase == "complete" {
		current.State, current.Phase = observed.State, observed.Phase
		current.UpdatedAt, current.FinishedAt = observed.UpdatedAt, observed.FinishedAt
		current.UpdateRetryable = false
		if !snajpagentRestartMayHaveInterrupted(current) {
			current.Error = ""
		}
	} else if sameLifecycleOperation(current, original) {
		current = observed
	}
	if !sameLifecycleOperation(saved, current) {
		if ctx.Err() != nil || s.replaceLifecycleOperationLocked(current.Slug, current) != nil {
			return lifecycleOperation{}, false
		}
		s.publishLifecycleSnapshot(current.Slug, current, time.Now().UTC())
	}
	return current, true
}

// Status checks only reconcile the exact accepted request. They never start a
// worker or convert absent native state into the success of an operation.
func (s *Server) observeRestartUpdate(ctx context.Context, op lifecycleOperation) lifecycleOperation {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.observeRestartUpdateWithin(ctx, op)
}

func (s *Server) observeRestartUpdateWithin(ctx context.Context, op lifecycleOperation) lifecycleOperation {
	if ctx.Err() != nil {
		return op
	}
	op.UpdateRetryable = false
	if !restartUpdateUnresolved(op) || op.State == "running" {
		return op
	}
	if s.restartUpdateSessionTarget(op.Slug) == op.Options.SessionTargetID {
		current, err := s.readRestartUpdateStopIntent(op)
		if err != nil {
			if op.Error != errSnajpagentRestartInterrupted.Error() {
				op.Error = restartUpdateUnproved
			}
			return op
		}
		op = current
		if !restartUpdateUnresolved(op) {
			return op
		}
		if expired, ok := expireSnajpagentRestartStarting(op, time.Now()); ok {
			return expired
		}
		if op.Phase == "starting" && snajpagentRestartMayHaveInterrupted(op) {
			return op
		}
		if op.Phase == "stopping" {
			if op.Options.JournalEvidence == "" {
				if !snajpagentRestartMayHaveInterrupted(op) {
					op.Error = restartUpdateUnproved
				}
				return op
			}
			complete, err := s.readSnajpagentUpdateComplete(ctx, s.snajpagentHistoryScope(op.Slug), op.Options.JournalID, op.Options.TargetID)
			if err == nil && complete && ctx.Err() == nil {
				op.State, op.Phase = "complete", "complete"
				if !snajpagentRestartMayHaveInterrupted(op) {
					op.Error = ""
				}
				now := time.Now().UTC().Format(time.RFC3339Nano)
				op.UpdatedAt, op.FinishedAt = now, now
				return op
			}
		}
		id, target, err := s.snajpagentUpdatePending(op.Slug)
		if err == nil && id == op.Options.JournalID && target == op.Options.TargetID {
			op.UpdateRetryable = true
			return op
		}
	}
	if op.Error == "" {
		op.Error = restartUpdateUnproved
	}
	return op
}

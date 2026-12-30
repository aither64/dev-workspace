//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const snajpagentDurableSendSlots = 4

var errSnajpagentDurableSendCustody = errors.New("saved delivery custody is unavailable")
var errSnajpagentDurablePriorHead = errors.New("saved delivery is held by a previous owner")

func snajpagentDurablePlainHead(row inputdelivery.ManagedIntake) bool {
	return row.Head && row.Key.Member == "lead" && row.Request != nil && row.Request.Mode == inputdelivery.ManagedIntakeSend &&
		len(row.Request.AttachmentIDs) == 0 && validSnajpagentOrdinaryText(row.Request.Message)
}

func (s *Server) openSnajpagentDurableStore(ctx context.Context, gate inputdelivery.Gate) (*inputdelivery.ManagedStore, error) {
	return inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace, StoreVersion: 2,
	}, gate)
}

func (s *Server) startSnajpagentDurableSend(ctx context.Context) error {
	installed := s.config.SnajpagentNew
	if installed == nil || !installed.DurableSend {
		return nil
	}
	if !s.snajpagentProtectedDirect() || installed.CheckAuthority == nil ||
		s.snajpagentHistory.services.protected.storeVersion != 2 || s.snajpagentHistory.services.protected.admitSend == nil {
		return sessionlaunch.ErrHeld
	}
	if err := s.inputDeliveryDatabaseGate(ctx, func() error { return installed.CheckAuthority(ctx) }); err != nil {
		return err
	}
	store, err := s.openSnajpagentDurableStore(ctx, s.inputDeliveryDatabaseGate)
	if err != nil {
		return err
	}
	// Startup must only reopen the explicitly provisioned intake. A
	// missing table can hide accepted requests and must never be recreated.
	if available, err := store.IntakeAvailable(ctx); err != nil || !available {
		return errors.Join(sessionlaunch.ErrHeld, err, store.Close(context.WithoutCancel(ctx)))
	}
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	s.operationWG.Add(1)
	go s.runSnajpagentDurableSend(s.operationContext, store)
	return nil
}

func (s *Server) snajpagentDurableSendReady() bool {
	return s.snajpagentDurableSendWake != nil && s.operationContext.Err() == nil
}

// The worker discovers committed due heads on startup and after wake. A wake
// only shortens the delay to the next indexed scan.
func (s *Server) wakeSnajpagentDurableSend() {
	select {
	case s.snajpagentDurableSendWake <- struct{}{}:
	default:
	}
}

func (s *Server) runSnajpagentDurableSend(ctx context.Context, store *inputdelivery.ManagedStore) {
	defer s.operationWG.Done()
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := store.Close(closeCtx); err != nil {
			s.config.Logger.Print("protected durable delivery store close failed")
		}
	}()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	type result struct {
		ref       agentbackend.ConversationRef
		priorHead bool
	}
	done := make(chan result, snajpagentDurableSendSlots)
	active := make(map[agentbackend.ConversationRef]bool)
	priorHeads := make(map[agentbackend.ConversationRef]bool)
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		const pageSize = 2 * snajpagentDurableSendSlots
		var cursor inputdelivery.ManagedIntakeCursor
		dueAt := time.Now().UnixMilli()
		for len(active) < snajpagentDurableSendSlots && ctx.Err() == nil {
			rows, err := store.DueIntake(ctx, dueAt, cursor, pageSize)
			if err != nil {
				break
			}
			for _, row := range rows {
				ref := row.Destination.Handle.Conversation
				if active[ref] || priorHeads[ref] || ctx.Err() != nil {
					continue
				}
				active[ref] = true
				workers.Add(1)
				go func() {
					defer workers.Done()
					done <- result{ref: ref, priorHead: s.processSnajpagentDurableSend(ctx, store, row)}
				}()
				if len(active) == snajpagentDurableSendSlots {
					break
				}
			}
			if len(rows) < pageSize {
				break
			}
			cursor = rows[len(rows)-1].Cursor()
		}

		select {
		case <-ctx.Done():
			return
		case finished := <-done:
			delete(active, finished.ref)
			if finished.priorHead {
				priorHeads[finished.ref] = true
			}
		case <-s.snajpagentDurableSendWake:
		case <-ticker.C:
			// Recheck a prior owner at the normal cadence without pushing
			// out its durable due time or rediscovering it on completion.
			clear(priorHeads)
		}
	}
}

const snajpagentDurableSendIssueTimeout = 15 * time.Second

type snajpagentDurableHoldKey struct{}

type snajpagentDurableHold struct {
	stage, check, outcome string
	timing                *snajpagentPlainSendTiming
}

// This is caller-local. Inspect children do not write marks.
type snajpagentPlainSendTiming struct {
	started                                 time.Time
	destinationLock, reloadHead             time.Duration
	selectionPolicy, enrollment, timer      time.Duration
	controller, preCommit, issueCommit      time.Duration
	postCommit, framePermitted, nativeReply time.Duration
	owners                                  [3][4]time.Duration
	nextOwner                               int
	invalid                                 bool
}

func (t *snajpagentPlainSendTiming) elapsed() time.Duration {
	if t == nil {
		return 0
	}
	return time.Since(t.started)
}

func (t *snajpagentPlainSendTiming) stage(stage string) {
	var point *time.Duration
	switch stage {
	case "destination_lock":
		point = &t.destinationLock
	case "reload_head":
		point = &t.reloadHead
	case "selection_policy":
		point = &t.selectionPolicy
	case "enrollment":
		point = &t.enrollment
	case "timer":
		point = &t.timer
	case "controller":
		point = &t.controller
	case "pre_commit":
		point = &t.preCommit
	case "issue_commit":
		point = &t.issueCommit
	case "post_commit":
		point = &t.postCommit
	default:
		return
	}
	if *point != 0 {
		t.invalid = true
		return
	}
	*point = t.elapsed()
}

func (t *snajpagentPlainSendTiming) ownerCheck(check string) {
	// Read-only reconciliation after a permitted frame can check custody again.
	if t.framePermitted != 0 {
		return
	}
	var step int
	switch check {
	case "inspect":
		step = 0
	case "ready":
		step = 1
	case "worker":
		step = 2
	case "none":
		step = 3
	default:
		return
	}
	if t.nextOwner/4 >= len(t.owners) || t.nextOwner%4 != step {
		t.invalid = true
		return
	}
	t.owners[t.nextOwner/4][step] = t.elapsed()
	t.nextOwner++
}

func (t *snajpagentPlainSendTiming) line() string {
	if t == nil || t.invalid || t.framePermitted == 0 {
		return ""
	}
	fields := [...]struct {
		name     string
		offset   time.Duration
		optional bool
	}{
		{"destination_lock_ms", t.destinationLock, false},
		{"reload_head_ms", t.reloadHead, false},
		{"inspect_1_ms", t.owners[0][0], false},
		{"ready_1_ms", t.owners[0][1], false},
		{"worker_1_ms", t.owners[0][2], false},
		{"owner_verified_1_ms", t.owners[0][3], false},
		{"selection_policy_ms", t.selectionPolicy, false},
		{"enrollment_ms", t.enrollment, true},
		{"timer_ms", t.timer, true},
		{"controller_ms", t.controller, false},
		{"pre_commit_ms", t.preCommit, false},
		{"inspect_2_ms", t.owners[1][0], false},
		{"ready_2_ms", t.owners[1][1], false},
		{"worker_2_ms", t.owners[1][2], false},
		{"owner_verified_2_ms", t.owners[1][3], false},
		{"issue_commit_ms", t.issueCommit, false},
		{"post_commit_ms", t.postCommit, false},
		{"inspect_3_ms", t.owners[2][0], false},
		{"ready_3_ms", t.owners[2][1], false},
		{"worker_3_ms", t.owners[2][2], false},
		{"owner_verified_3_ms", t.owners[2][3], false},
		{"frame_permitted_ms", t.framePermitted, false},
		{"native_reply_upper_ms", t.nativeReply, true},
	}
	var prior time.Duration
	var line strings.Builder
	line.WriteString("protected_durable_send_first_issue")
	for _, field := range fields {
		ms := field.offset.Milliseconds()
		if field.offset == 0 && field.optional {
			ms = -1
		} else if field.offset == 0 || field.offset < prior {
			return ""
		} else {
			prior = field.offset
		}
		line.WriteByte(' ')
		line.WriteString(field.name)
		line.WriteByte('=')
		line.WriteString(strconv.FormatInt(ms, 10))
	}
	return line.String()
}

func snajpagentDurableStage(ctx context.Context, stage string) *snajpagentPlainSendTiming {
	if hold, _ := ctx.Value(snajpagentDurableHoldKey{}).(*snajpagentDurableHold); hold != nil && hold.outcome == "" {
		hold.stage, hold.check = stage, "none"
		if hold.timing != nil {
			hold.timing.stage(stage)
		}
		return hold.timing
	}
	return nil
}

func snajpagentDurableOwnerCheck(ctx context.Context, check string) {
	if hold, _ := ctx.Value(snajpagentDurableHoldKey{}).(*snajpagentDurableHold); hold != nil && hold.outcome == "" {
		hold.check = check
		if hold.timing != nil {
			hold.timing.ownerCheck(check)
		}
	}
}

func snajpagentDurableFailed(ctx context.Context, err error) {
	if hold, _ := ctx.Value(snajpagentDurableHoldKey{}).(*snajpagentDurableHold); hold != nil && hold.outcome == "" && err != nil {
		hold.outcome = "held"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, os.ErrDeadlineExceeded) {
			hold.outcome = "deadline"
		}
	}
}

// A due index row is only a scheduling hint. Reopen current custody, take the
// existing recipient guard, then read the exact head again before it can act.
func (s *Server) processSnajpagentDurableSend(parent context.Context, discovery *inputdelivery.ManagedStore, due inputdelivery.ManagedIntake) bool {
	return s.processSnajpagentDurableSendWithHead(parent, discovery, due, s.withSnajpagentDurableHead)
}

func (s *Server) processSnajpagentDurableSendWithHead(parent context.Context, discovery *inputdelivery.ManagedStore, due inputdelivery.ManagedIntake,
	withHead func(context.Context, SnajpagentReceiptScope, inputdelivery.ManagedIntake,
		func(*snajpagentHistoryLead, *inputdelivery.ManagedStore, inputdelivery.ManagedIntake) error) error,
) (priorHead bool) {
	budget := snajpagentSnapshotTimeout
	var hold *snajpagentDurableHold
	started := time.Now()
	queued := due.State == inputdelivery.ManagedIntakeQueued
	issuePlain := queued && snajpagentDurablePlainHead(due)
	installed := s.config.SnajpagentNew
	issueComposer := queued && installed != nil && installed.DurableSendComposer && snajpagentDurableComposerHead(due)
	if issuePlain || issueComposer {
		budget = snajpagentDurableSendIssueTimeout
	}
	if issuePlain {
		hold = &snajpagentDurableHold{stage: "custody", check: "none"}
		if due.Revision == 1 && due.Attempt == 0 && due.NextAttemptMS == 0 {
			hold.timing = &snajpagentPlainSendTiming{started: started}
		}
		parent = context.WithValue(parent, snajpagentDurableHoldKey{}, hold)
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	if issuePlain || issueComposer {
		var pass *snajpagentPlainSendPass
		ctx, pass = newSnajpagentPlainSendPass(ctx)
		defer func() {
			pass.finish()
			if hold != nil {
				if line := hold.timing.line(); line != "" {
					s.config.Logger.Print(line)
				}
			}
		}()
	}
	scope := s.snajpagentHistoryScope(due.Key.Session.Slug)
	err := withHead(ctx, scope, due, func(lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore,
		row inputdelivery.ManagedIntake,
	) error {
		// withSnajpagentDurableHead has verified that the reloaded head equals due.
		if lead.recovered && hold != nil {
			hold.timing = nil
		}
		return s.advanceSnajpagentDurableSend(ctx, lead, store, row)
	})
	if errors.Is(err, errSnajpagentDurablePriorHead) {
		return true
	}
	snajpagentDurableFailed(ctx, err)
	if hold != nil && hold.outcome != "" {
		s.config.Logger.Printf("protected_durable_send_held stage=%s check=%s outcome=%s duration_ms=%d",
			hold.stage, hold.check, hold.outcome, time.Since(started).Milliseconds())
	}
	if ctx.Err() == nil && errors.Is(err, errSnajpagentDurableSendCustody) &&
		(snajpagentDurablePlainHead(due) || snajpagentDurableComposerHead(due)) {
		var settled bool
		var settlementErr error
		switch due.State {
		case inputdelivery.ManagedIntakeQueued:
			settled, settlementErr = s.settleRetiredSnajpagentIntake(ctx, due)
		case inputdelivery.ManagedIntakeDispatching:
			settled, settlementErr = s.reconcileRetainedSnajpagentDurableSend(ctx, due)
		}
		if settlementErr == nil && settled {
			return false
		}
	}
	if err != nil && parent.Err() == nil {
		// If another operation or a prior commit advanced the revision, this
		// compare fails. The next scan reads the actual durable state.
		retry, done := context.WithTimeout(parent, time.Second)
		defer done()
		_, _ = discovery.DeferIntake(retry, due, time.Now().Add(2*time.Second).UnixMilli())
	}
	return false
}

func checkSnajpagentDurableHeadOwner(lead *snajpagentHistoryLead, row inputdelivery.ManagedIntake) error {
	if lead.audience.handle == row.Destination.Handle {
		return nil
	}
	if lead.recovered {
		return errSnajpagentDurablePriorHead
	}
	return errSnajpagentDurableSendCustody
}

func (s *Server) withSnajpagentDurableHead(ctx context.Context, scope SnajpagentReceiptScope, due inputdelivery.ManagedIntake,
	run func(*snajpagentHistoryLead, *inputdelivery.ManagedStore, inputdelivery.ManagedIntake) error,
) error {
	recovering := s.config.SnajpagentNew.CheckRecoveredDurableSend != nil
	lead, err := s.openProtectedHistoryLeadWithRoom(ctx, scope, nil, recovering)
	if err != nil {
		return errors.Join(errSnajpagentDurableSendCustody, err)
	}
	defer lead.release()
	if err := checkSnajpagentDurableHeadOwner(lead, due); err != nil {
		return err
	}
	snajpagentDurableStage(ctx, "destination_lock")
	waitBudget := 50 * time.Millisecond
	if pass := snajpagentPlainSendPassFrom(ctx); pass != nil {
		release, err := s.snajpagentPlainSendPriority.register(lead.audience.handle, pass)
		if err != nil {
			return err
		}
		defer release()
		if snajpagentDurablePlainHead(due) {
			// Give short observation holds time to clear before deferring the queued plain head.
			waitBudget = 200 * time.Millisecond
		}
	}
	wait, cancel := context.WithTimeout(ctx, waitBudget)
	unlock, err := lead.lockDeliveryDestination(wait, s, due.Destination.Handle.Conversation)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()
	snajpagentDurableStage(ctx, "reload_head")
	store, err := s.openSnajpagentDurableStore(ctx, func(_ context.Context, call func() error) error { return call() })
	if err != nil {
		return err
	}
	defer store.Close(context.WithoutCancel(ctx))
	row, err := store.LoadIntake(ctx, due.Key)
	if err != nil {
		return err
	}
	if !row.Head || !reflect.DeepEqual(row, due) {
		return nil
	}
	return run(lead, store, row)
}

func (s *Server) advanceSnajpagentDurableSend(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake,
) error {
	ref := row.Destination.Handle.Conversation
	var recovered *snajpagentRecoveredSend
	admit := func(ctx context.Context) error {
		if err := s.config.SnajpagentNew.CheckAuthority(ctx); err != nil {
			return err
		}
		if recovered != nil {
			return recovered.check(ctx)
		}
		current, err := lead.reopen(ctx, lead.audience.receipt)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, lead.custody) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	custodyMatches := row.Destination.Handle == lead.audience.handle &&
		row.Destination.ReceiptID == lead.receipt.ReceiptID && row.Destination.ReceiptSHA256 == lead.audience.receiptSHA256 &&
		row.Destination.DeletionEpoch == lead.audience.deletionEpoch && row.Destination.OwnerInstance == lead.custody.Owner.InstanceID &&
		row.Destination.BindingRevision == lead.originalBinding.Revision
	if !custodyMatches {
		return errSnajpagentDurableSendCustody
	}
	if lead.recovered {
		if !snajpagentDurablePlainHead(row) || row.Request.TurnID != "" {
			return sessionlaunch.ErrHeld
		}
		var err error
		recovered, err = s.openSnajpagentRecoveredSend(ctx, lead)
		if err != nil {
			return err
		}
	} else if row.Request != nil &&
		snajpagentDurableComposerAction(row.Request.Mode, row.Request.TurnID) != "" {
		return s.advanceSnajpagentDurableComposer(ctx, lead, store, row, admit)
	}
	if !snajpagentDurablePlainHead(row) {
		return sessionlaunch.ErrHeld
	}

	job := snajpagentDurableDirect{
		intent: snajpagentDirectIntent{Recipient: ref, Text: row.Request.Message, Selection: row.Request.SelectionSHA256},
		stop:   row.Destination.StopOperationID, admit: admit, recoveredSend: recovered,
	}
	if row.State == inputdelivery.ManagedIntakeDispatching {
		return s.reconcileSnajpagentDurableSend(ctx, lead, store, row, job)
	}
	if row.State != inputdelivery.ManagedIntakeQueued {
		return nil
	}
	if recovered == nil && lead.teamHeld && row.Revision == 1 && row.Attempt == 0 &&
		row.NextAttemptMS == 0 && row.Native == nil && row.Request.TurnID == "" {
		// Only the original queued head under continuous exclusion may
		// pair an action with the immediately following full Ready reopen.
		job.admitBeforeReady = func(ctx context.Context) error {
			if err := s.config.SnajpagentNew.CheckAuthority(ctx); err != nil {
				return err
			}
			admission, err := checkSnajpagentReceiptAdmission(ctx, lead.audience.receipt, lead.admit)
			if err != nil || admission.ExpectedReceiptID != row.Destination.ReceiptID ||
				admission.ExpectedReceiptSHA256 != row.Destination.ReceiptSHA256 ||
				admission.DeletionHistorySHA256 != row.Destination.DeletionEpoch {
				return sessionlaunch.ErrHeld
			}
			if lead.team != nil {
				return lead.team(ctx, lead.originalBinding, lead.binding)
			}
			return ctx.Err()
		}
	}
	snajpagentDurableStage(ctx, "fingerprints")
	if err := s.bindSnajpagentDurableSelection(ctx, lead, store, row, &job); err != nil {
		if errors.Is(err, errSnajpagentDurableSendSuperseded) {
			return s.refuseSnajpagentDurableSend(ctx, store, row, admit)
		}
		return err
	}
	job.intent.BrowserID = inputdelivery.ManagedIntakeAttemptID(row)
	nativeID, err := snajpagentGoalRequestID()
	if err != nil {
		return err
	}
	job.nativeID = nativeID
	job.commit = func(ctx context.Context, prior *inputdelivery.ManagedAttempt, issued inputdelivery.ManagedAttempt) error {
		if prior != nil {
			return sessionlaunch.ErrHeld
		}
		commit := func(ctx context.Context) error {
			won, err := store.IssueIntake(ctx, row, issued, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
			if err == nil && !won {
				return inputdelivery.ErrConflict
			}
			return err
		}
		if pass := snajpagentPlainSendPassFrom(ctx); pass != nil {
			return pass.commit(ctx, commit)
		}
		return commit(ctx)
	}
	job.onUnwritten = func(issued inputdelivery.ManagedAttempt, checkRead func(context.Context) error) error {
		cleanup, cancel := context.WithTimeout(s.operationContext, time.Second)
		defer cancel()
		if err := checkRead(cleanup); err != nil {
			return err
		}
		won, err := store.RequeueUnwrittenIntakeDirect(cleanup, row, issued, time.Now().Add(2*time.Second).UnixMilli())
		if err == nil && !won {
			return inputdelivery.ErrConflict
		}
		return err
	}
	if recovered != nil {
		job.onUnwritten = nil
	}
	result, issueErr := s.executeSnajpagentDurableDirect(ctx, lead, store, job)
	if issueErr != nil {
		snajpagentDurableFailed(ctx, issueErr)
	} else if result.Outcome == backend.Unknown {
		snajpagentDurableFailed(ctx, sessionlaunch.ErrHeld)
	}
	current, err := store.LoadIntake(ctx, row.Key)
	if err != nil {
		return errors.Join(issueErr, err)
	}
	if current.State == inputdelivery.ManagedIntakeDispatching {
		// A persisted terminal or Pending proof can settle immediately.
		// A live lookup is the next due pass if the original frame was lost.
		return s.updateSnajpagentDurableReceipt(ctx, lead, store, current)
	}
	if current.State == inputdelivery.ManagedIntakeQueued && current.Attempt != row.Attempt {
		// The no-frame transaction already scheduled this head. Reopen
		// every guard on the next pass, including any intervening Stop.
		return issueErr
	}
	if errors.Is(issueErr, errSnajpagentDurableSendSuperseded) {
		return s.refuseSnajpagentDurableSend(ctx, store, current, admit)
	}
	if issueErr != nil {
		return issueErr
	}
	_, err = store.DeferIntake(ctx, current, time.Now().Add(time.Second).UnixMilli())
	return err
}

func (s *Server) reconcileSnajpagentDurableSend(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake, job snajpagentDurableDirect,
) error {
	attempt, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return err
	}
	switch attempt.InputProof.State {
	case inputdelivery.ManagedProofAccepted, inputdelivery.ManagedProofRefused:
		return s.updateSnajpagentDurableReceipt(ctx, lead, store, row)
	}
	job.intent.BrowserID = row.AttemptKey().ExternalID
	job.lookupRenewal = job.recoveredSend == nil && attempt.InputProof.State == "" &&
		s.config.SnajpagentNew.allowsDirectReadmission(lead.custody.Spec.Descriptor.AppStorePath)
	result, lookupErr := s.executeSnajpagentDurableDirect(ctx, lead, store, job)
	if lookupErr == nil && job.lookupRenewal && result.Outcome == backend.NotSubmitted && result.Retryable &&
		s.bindSnajpagentDurableSelection(ctx, lead, store, row, &job) == nil {
		job.nativeID = attempt.Claim.RequestID
		job.commit = func(ctx context.Context, prior *inputdelivery.ManagedAttempt, issued inputdelivery.ManagedAttempt) error {
			if prior == nil || !reflect.DeepEqual(*prior, attempt) {
				return inputdelivery.ErrConflict
			}
			won, err := store.ReissueIntakeDirect(ctx, row, *prior, issued,
				func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
			if err == nil && !won {
				return inputdelivery.ErrConflict
			}
			return err
		}
		_, _ = s.executeSnajpagentDurableDirect(ctx, lead, store, job)
	}
	return s.updateSnajpagentDurableReceipt(ctx, lead, store, row)
}

func (s *Server) updateSnajpagentDurableReceipt(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake,
) error {
	attempt, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return err
	}
	next := time.Now().Add(time.Second).UnixMilli()
	if attempt.InputProof.State == inputdelivery.ManagedProofRefused || attempt.InputProof.State == inputdelivery.ManagedProofAccepted {
		receipt, err := snajpagentDurableSavedDirect(ctx, store, row, attempt)
		if err != nil {
			return err
		}
		if s.snajpagentDurableDirectCanRenew(lead, receipt) {
			_, err := store.RetryIntake(ctx, row, next, func(ctx context.Context, current inputdelivery.ManagedAttempt) error {
				if !reflect.DeepEqual(current, attempt) {
					return inputdelivery.ErrConflict
				}
				return ctx.Err()
			})
			return err
		}
	}
	_, err = store.ReconcileIntake(ctx, row, next)
	return err
}

// Once the exact native terminal proof is durable, finishing the original
// intake row needs no current native owner. An absent, pending or unknown
// receipt supplies no permission to retire or retry it.
func (s *Server) reconcileRetainedSnajpagentDurableSend(ctx context.Context, row inputdelivery.ManagedIntake) (bool, error) {
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	transition, unlock, err := s.acquireTransitionContext(wait, unix.LOCK_SH)
	cancel()
	if err != nil {
		return false, err
	}
	defer unlock()
	admit := func() error {
		if err := s.checkSnajpagentHistoryAuthority(ctx, transition, false); err != nil {
			return err
		}
		return s.config.SnajpagentNew.CheckAuthority(ctx)
	}
	if err := admit(); err != nil {
		return false, err
	}
	store, err := s.openSnajpagentDurableStore(ctx, func(_ context.Context, call func() error) error { return call() })
	if err != nil {
		return false, err
	}
	defer store.Close(context.WithoutCancel(ctx))
	attempt, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil || attempt.InputProof.State != inputdelivery.ManagedProofAccepted &&
		attempt.InputProof.State != inputdelivery.ManagedProofRefused {
		return false, err
	}
	if snajpagentDurableComposerHead(row) {
		if _, err := snajpagentSavedComposerIntake(ctx, store, row, attempt); err != nil {
			return false, err
		}
	} else if _, err := snajpagentDurableSavedDirect(ctx, store, row, attempt); err != nil {
		return false, err
	}
	if err := admit(); err != nil {
		return false, err
	}
	if err := s.settleSteerFiles(ctx, row, attempt); err != nil {
		return false, err
	}
	return store.ReconcileIntake(ctx, row, time.Now().UnixMilli())
}

func (s *Server) refuseSnajpagentDurableSend(ctx context.Context, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, admit func(context.Context) error,
) error {
	if row.State != inputdelivery.ManagedIntakeQueued {
		return sessionlaunch.ErrHeld
	}
	_, err := store.RefuseIntake(ctx, row, admit)
	return err
}

type snajpagentDurablePrimary struct {
	HostProvider string
	sessionview.PrimarySettings
}

func (s *Server) bindSnajpagentDurableSelection(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake, job *snajpagentDurableDirect,
) error {
	settings, policy, expected, err := s.snajpagentDurableLeadFingerprints(ctx, lead, store)
	if err != nil {
		return err
	}
	if job.recoveredSend != nil {
		policy = job.recoveredSend.policyDigest(policy)
	}
	if settings != row.Destination.SettingsSHA256 || policy != row.Destination.PolicySHA256 {
		return errSnajpagentDurableSendSuperseded
	}
	job.selection = func(ctx context.Context, current snajpagentFrontierSelection) error {
		if current.HostProvider != expected.HostProvider || current.Provider != expected.Provider ||
			current.Model != expected.Model || current.Effort != expected.Effort {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return nil
}

// The HTTP intake and the worker bind the same local evidence. No live
// journal, browser grant, menu request, or native peer enters this projection.
func (s *Server) snajpagentDurableLeadFingerprints(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore,
) (settings, policy string, expected snajpagentDurablePrimary, err error) {
	worker, request := lead.custody.Spec.Worker, lead.receipt.Request
	if ctx.Err() != nil || lead.originalBinding.Revision == 0 || worker.ConfigDigest == "" || store == nil {
		return "", "", expected, sessionlaunch.ErrHeld
	}
	launch := snajpagentDurablePrimary{HostProvider: request.HostProvider, PrimarySettings: sessionview.PrimarySettings{
		Provider: string(request.Profile), Model: request.Model, Effort: request.Effort,
	}}
	expected = launch
	var applied primaryselection.AppliedSelection
	if worker.FixedPrimarySelection || worker.AllowPrimarySelection {
		ref := lead.audience.handle.Conversation
		scope := primaryselection.Scope{
			Session: ref.Session, DeletionEpoch: lead.audience.deletionEpoch, ReceiptID: lead.custody.Spec.ReceiptID,
			ReceiptSHA256: lead.audience.receiptSHA256, LeadIncarnation: lead.custody.Spec.LeadIncarnation,
			NativeSessionID: lead.custody.Owner.SessionID, BindingRevision: lead.originalBinding.Revision,
		}
		applied, err = primaryselection.ReadAppliedSelection(ctx, store, scope, lead.writerCustody(), func() (sessionlaunch.WriterContinuity, error) {
			return loadSnajpagentLeadWriterContinuity(ctx, lead.audience.receipt, lead.custody, nil)
		})
		if err != nil {
			return "", "", snajpagentDurablePrimary{}, err
		}
		if applied.Sequence != 0 {
			expected = snajpagentDurablePrimary{HostProvider: applied.Choice, PrimarySettings: applied.Settings}
		}
	}
	settings = inputdelivery.Digest([]any{"snajpagent-durable-lead-settings-v1", launch, worker.ConfigDigest,
		worker.ManagedNewV1, worker.FixedPrimarySelection, worker.AllowPrimarySelection, worker.NativeDirect,
		worker.PrimaryDaybreak, worker.NativeTeamFallback, lead.binding.Revision, applied})
	var goal userstate.GoalPolicy
	if worker.GoalPolicyV1 {
		goal, err = s.snajpagentGoalStore().Load(snajpagentGoalPreference(lead.receipt, lead.custody.Owner.SessionID))
		if err != nil || goal.Pending || lead.automaticGoal && goal.Schema == 0 {
			return "", "", snajpagentDurablePrimary{}, errors.Join(sessionlaunch.ErrHeld, err)
		}
	}
	policy = inputdelivery.Digest([]any{"snajpagent-durable-lead-policy-v1", lead.custody.Owner, worker.GoalPolicyV1, lead.automaticGoal, goal})
	return settings, policy, expected, ctx.Err()
}

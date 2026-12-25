//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

var errSnajpagentDurableSendSuperseded = errors.New("saved delivery authority changed")

// A worker obtains these checks from the exact retained head while holding
// the transition, runtime, Team and destination guards. No HTTP grant enters
// the native execution path.
type snajpagentDurableDirect struct {
	intent        snajpagentDirectIntent
	nativeID      string
	stop          string
	admit         func(context.Context) error
	selection     func(context.Context, snajpagentFrontierSelection) error
	lookupRenewal bool
	recoveredSend *snajpagentRecoveredSend
	commit        func(context.Context, *inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt) error
	onUnwritten   func(inputdelivery.ManagedAttempt, func(context.Context) error) error

	admitBeforeReady func(context.Context) error
}

// Without an exact intake commit callback this adapter only reconciles the
// linked claim. A passive bare miss can advance only through the H proof.
func (s *Server) executeSnajpagentDurableDirect(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, job snajpagentDurableDirect,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	snajpagentDurableStage(ctx, "issue_admission")
	scope, custody := lead.audience.receipt, lead.custody
	writer := s.snajpagentDurableDirectWriter(lead)
	installed, services := s.config.SnajpagentNew, s.snajpagentHistory.services.protected
	if installed == nil || installed.CheckAuthority == nil || services.direct == nil ||
		lead.recovered != (job.recoveredSend != nil) || !lead.recovered && writer == nil ||
		services.storeVersion != 2 || store == nil || job.admit == nil ||
		job.intent.Recipient != lead.audience.handle.Conversation || job.intent.Files != nil ||
		job.intent.PrivateInput != nil || job.intent.PlanContext != "" || job.intent.Ordinary ||
		!validSnajpagentOrdinaryText(job.intent.Text) || !queueClientMessageIDPattern.MatchString(job.intent.BrowserID) {
		return held, sessionlaunch.ErrHeld
	}
	read := func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if err := installed.CheckAuthority(ctx); err != nil {
			return SnajpagentReceiptAdmission{}, err
		}
		if job.recoveredSend != nil && job.commit == nil {
			if err := job.recoveredSend.check(ctx); err != nil {
				return SnajpagentReceiptAdmission{}, err
			}
		}
		return lead.admit(ctx, scope)
	}
	scopeForStore := inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2,
	}
	access := snajpagentDirectAccess{Transition: lead.transition, Provision: scopeForStore,
		Read: read, Owner: custody.Owner, store: store, destination: lead,
		openPassive: func(ctx context.Context, current sessionlaunch.LeadCustody) (*sessionview.Client, func(context.Context) error, error) {
			if !reflect.DeepEqual(current, custody) {
				return nil, nil, sessionlaunch.ErrHeld
			}
			client, peer, _, err := s.connectSnajpagentProtectedOwner(ctx, current)
			return client, peer, err
		},
	}

	if job.lookupRenewal && writer != nil && writer.AllowsDirectReadmission {
		access.renewLookup = job.commit == nil
		access.resumeCheck = job.admit
		access.readAttached = func(ctx context.Context, current sessionlaunch.LeadCustody) (bool, error) {
			ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
			defer cancel()
			if !reflect.DeepEqual(current, custody) {
				return false, sessionlaunch.ErrHeld
			}
			group, err := verifySnajpagentHistoryOwner(ctx, services.host, current)
			if err != nil {
				return false, err
			}
			return services.direct.controllerAttached(ctx, current, group)
		}
	}

	var issue *snajpagentDirectIssue
	if job.commit != nil {
		if job.selection == nil || !snajpagentNativeID.MatchString(job.nativeID) {
			return held, sessionlaunch.ErrHeld
		}
		snajpagentDurableStage(ctx, "launch")
		worker := custody.Spec.Worker
		if worker.AllowPrimarySelection && services.selectionMenu == nil {
			return held, sessionlaunch.ErrHeld
		}
		if snajpagentCanSelectPrimary(worker) {
			if err := s.bindSnajpagentDeliverySelection(ctx, lead); err != nil {
				return held, err
			}
		}

		var recoveredCut *SnajpagentRecoveryHistoryProjection
		if job.recoveredSend != nil {
			var err error
			recoveredCut, err = s.openSnajpagentRecoveredSendCut(ctx, lead, job.recoveredSend)
			if err != nil {
				return held, err
			}
			defer recoveredCut.Close()
		}
		selection := lead.selection
		var permitGatewayExpiry bool
		checkAction := func(ctx context.Context, admit func(context.Context) error) error {
			if err := admit(ctx); err != nil {
				return err
			}
			if services.admitSend == nil || s.installedTeams == nil || s.installedTeams.Managed && !lead.teamHeld {
				return sessionlaunch.ErrHeld
			}
			if err := s.checkSnajpagentFixedProvider(ctx, lead); err != nil {
				return err
			}
			if recoveredCut != nil && (job.recoveredSend.checkRoom(ctx) != nil || recoveredCut.Recheck(ctx) != nil) {
				return sessionlaunch.ErrHeld
			}
			return services.admitSend(ctx, scope, custody, selection)
		}
		action := func(ctx context.Context) error { return checkAction(ctx, job.admit) }
		issue = &snajpagentDirectIssue{
			RequestID: job.nativeID, host: services.host, native: *services.direct, commitIssue: job.commit,
			onUnwritten: job.onUnwritten,
			action:      func(ctx context.Context, _ snajpagentDirectIntent) error { return action(ctx) },
			checkStop: func(ctx context.Context, settled stop.Settled) error {
				if settled.OperationID != job.stop {
					return errSnajpagentDurableSendSuperseded
				}
				return ctx.Err()
			},
			selection: func(ctx context.Context, _ snajpagentDirectIntent, snapshot ownerlaunch.JournalSnapshot, state sessionview.State) error {
				if recoveredCut != nil {
					pinned, err := recoveredCut.Admission.Pin.Snapshot()
					if err != nil || state.Active || pinned != snapshot || !job.recoveredSend.writers.Through(snapshot) ||
						recoveredCut.Recheck(ctx) != nil {
						return sessionlaunch.ErrHeld
					}
				}
				current, err := s.snajpagentDirectSelectionAtState(lead, state)
				if err != nil || snapshot.Owner != custody.Owner || !validSnajpagentFrontierSelection(current) ||
					!snajpagentGoalMarkerMatches(state, custody.Spec.Worker.GoalPolicyV1, current.Selectable) ||
					state.Provider != current.Provider || state.Model != current.Model || state.Effort != current.Effort {
					return errSnajpagentDirectSelection
				}
				if err := s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, state); err != nil {
					return err
				}
				if err := job.selection(ctx, current); err != nil {
					return err
				}
				selection = current
				permitGatewayExpiry = snajpagentGatewayDeliveryAllowsExpiry(custody.Spec.Worker, lead.receipt, selection)
				return ctx.Err()
			},
		}
		if job.admitBeforeReady != nil && job.recoveredSend == nil && lead.teamHeld && !job.lookupRenewal {
			issue.actionBeforeReady = func(ctx context.Context, _ snajpagentDirectIntent) error {
				return checkAction(ctx, job.admitBeforeReady)
			}
		}
		if custody.Spec.Worker.NativeTeamFallback || custody.Spec.Worker.NativeDirect {
			issue.enrollment = func(ctx context.Context, state sessionview.State) (string, error) {
				return s.snajpagentDirectEnrollment(ctx, state, permitGatewayExpiry, action)
			}
		}
		if job.recoveredSend != nil || writer.DurableDirectSnapshotReady {
			issue.waitForTimer = s.snajpagentDurableDirectTimerProof
		}
	}
	return s.deliverSnajpagentDirect(ctx, job.intent, access, issue)
}

func (s *Server) snajpagentDurableDirectTimerProof(ctx context.Context, client *sessionview.Client,
	pin snajpagentDirectPin, _ *inputdelivery.ManagedStore,
) error {
	bound := sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	var err error
	if revision := pin.initial.ActiveGoals.GoalSetRevision; revision != 0 {
		err = client.GoalSnapshotReady(wait, bound, revision)
		// D can report a nonzero revision for an empty goal map. Only a
		// positive plain echo on the original peer and cut can clear this hold.
		if errors.Is(err, sessionview.ErrSnapshotConflict) {
			err = client.SnapshotReady(wait, bound)
		}
	} else {
		err = client.SnapshotReady(wait, bound)
	}
	switch {
	case err == nil:
		return wait.Err()
	case errors.Is(err, sessionview.ErrUnsupported), errors.Is(err, sessionview.ErrSnapshotBusy),
		errors.Is(err, sessionview.ErrSnapshotUnavailable), errors.Is(err, sessionview.ErrSnapshotConflict),
		errors.Is(err, sessionview.ErrSnapshotInvalid):
		return errSnajpagentDirectTimerUnavailable
	default:
		return err
	}
}

// These reasons certify pre-append refusal only on the exact qualified
// native writer and an already validated scoped Direct receipt.
func (s *Server) snajpagentDurableDirectCanRenew(lead *snajpagentHistoryLead, receipt sessionview.DirectReceipt) bool {
	if s.snajpagentDurableDirectWriter(lead) == nil || !receipt.Scoped || receipt.Status != sessionview.Rejected || receipt.Sequence != 0 || receipt.Event != "" {
		return false
	}
	switch receipt.Detail {
	case "owner is busy", "stale direct input frontier":
		return true
	default:
		return false
	}
}

// The first durable worker supports only the qualified plain Direct pairs.
// A retained read-only writer never supplies native issue authority.
func (s *Server) snajpagentDurableDirectWriter(lead *snajpagentHistoryLead) *SnajpagentPairedWriter {
	if lead.recovered {
		return nil
	}
	writer := s.config.SnajpagentNew.primaryPairedWriter(lead.custody.Spec.Descriptor.AppStorePath)
	if writer != nil && (writer.AllowsDirectReadmission || writer.DurableDirectSnapshotReady) {
		return writer
	}
	return nil
}

// The intake link already names the exact private key and claim. Rebuild the
// canonical Direct intent and verify the same indexed claim before using its
// saved scoped receipt, including after the live owner is gone.
func snajpagentDurableSavedDirect(ctx context.Context, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt,
) (sessionview.DirectReceipt, error) {
	var detail snajpagentDirectIntentDetail
	if attempt.Retired || attempt.Claim == nil || json.Unmarshal(attempt.Intent.Detail, &detail) != nil ||
		detail.Protocol != "" || detail.PlanContext != "" || detail.Files != nil ||
		detail.PID <= 0 || detail.Start == 0 || detail.Boot == "" {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	owner := ownerlaunch.Owner{SessionID: attempt.Claim.SessionID, InstanceID: attempt.Claim.InstanceID,
		PID: detail.PID, StartTicks: detail.Start, BootID: detail.Boot}
	d := snajpagentDirectDelivery{
		intent: snajpagentDirectIntent{Recipient: row.Destination.Handle.Conversation, BrowserID: row.AttemptKey().ExternalID,
			Text: row.Request.Message, Selection: row.Request.SelectionSHA256,
			Frontier: sessionview.DirectWatermark(attempt.Intent.Frontier), ProtectedDirectRevision: detail.ProtectedDirectRevision},
		key: row.AttemptKey(), access: snajpagentDirectAccess{Owner: owner}, bindingRevision: row.Destination.BindingRevision,
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: row.Destination.ReceiptID, ExpectedReceiptSHA256: row.Destination.ReceiptSHA256},
	}
	expected := d.reservation(attempt.Claim.RequestID, attempt.Intent.ControllerGeneration)
	indexed, err := store.Claimed(ctx, *attempt.Claim)
	if err != nil || !reflect.DeepEqual(indexed, attempt) || !reflect.DeepEqual(expected.Intent, attempt.Intent) || expected.Key != attempt.Key ||
		*expected.Claim != *attempt.Claim {
		return sessionview.DirectReceipt{}, errors.Join(inputdelivery.ErrConflict, err)
	}
	var guard []string
	if detail.ProtectedDirectRevision != "" {
		guard = []string{detail.ProtectedDirectRevision}
	}
	request, err := d.directRequest(attempt, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}, guard...)
	if err != nil {
		return sessionview.DirectReceipt{}, err
	}
	return snajpagentSavedDirectReceipt(attempt.InputProof, request)
}

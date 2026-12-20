package web

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

var (
	errSnajpagentDirectTimerWaiting     = fmt.Errorf("%w: a future timer holds direct input", errSnajpagentDirectBeforeEffect)
	errSnajpagentDirectTimerUnavailable = fmt.Errorf("%w: timer observation timed out", errSnajpagentDirectBeforeEffect)
)

func (s *Server) snajpagentTimerDisplayScope(lead *snajpagentHistoryLead, reader string) bool {
	return s.snajpagentTimerLeadScope(lead) && s.config.SnajpagentNew.SupportsHistoryTimerWakes(reader)
}

func (s *Server) snajpagentTimerLeadScope(lead *snajpagentHistoryLead) bool {
	installed := s.config.SnajpagentNew
	worker := lead.custody.Spec.Worker
	return installed.isPrimaryPairedWriter(lead.custody.Spec.Descriptor.AppStorePath) &&
		installed.SupportsHistoryTimerWakes != nil &&
		!installed.isRetainedPairedWriter(lead.custody.Spec.Descriptor.AppStorePath) &&
		lead.custody.Phase == sessionlaunch.InputProved && lead.binding.State == "ready" &&
		lead.receipt.Request.Kind == "new" && lead.receipt.Request.Team != nil &&
		lead.receipt.Request.Profile == providerconfig.Gateway && worker.FixedPrimarySelection &&
		worker.NativeTeamFallback && !worker.NativeDirect && !worker.AllowPrimarySelection
}

// Only the previous primary needs the Web wait once the fresh writer can
// arbitrate Direct and future timers natively.
func (installed *SnajpagentNewServices) waitsForDirectTimer(app string) bool {
	return installed != nil && installed.SupportsHistoryTimerWakes != nil &&
		(installed.PreviousPrimaryWriter == nil || installed.PreviousPrimaryWriter.PackageRoot == app)
}

func (s *Server) proveSnajpagentFutureTimer(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, store *inputdelivery.ManagedStore, freshSend bool,
) (time.Time, error) {
	var due time.Time
	err := s.proveSnajpagentPublicIdleCut(ctx, grant, lead, pinned, store, nil, func(admission history.PublicDisplayAdmission) error {
		if !s.snajpagentTimerDisplayScope(lead, admission.Reader) {
			return sessionlaunch.ErrHeld
		}
		admission.TimerWakes = true
		verify := func(query context.Context) (time.Time, error) {
			return grant.helpers.VerifyPublicFutureTimer(query, admission)
		}
		var err error
		if freshSend {
			due, err = verifySnajpagentFutureTimerForSend(ctx, verify)
		} else {
			due, err = verify(ctx)
		}
		return err
	})
	return due, err
}

func verifySnajpagentFutureTimerForSend(ctx context.Context, verify func(context.Context) (time.Time, error)) (time.Time, error) {
	// Use the original deadline, leaving the established publication window.
	// The shared helper also applies its own bounded exchange deadline.
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-snajpagentHistoryWriteTimeout))
		defer cancel()
	}
	if ctx.Err() != nil {
		return time.Time{}, errSnajpagentDirectTimerUnavailable
	}
	due, err := verify(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return time.Time{}, errSnajpagentDirectTimerUnavailable
	}
	return due, err
}

func (op *snajpagentWebDirect) waitForProvedTimer(ctx context.Context, client *sessionview.Client,
	pin snajpagentDirectPin, store *inputdelivery.ManagedStore,
) error {
	bound := history.Watermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	return op.waitDirectForTimer(bound, func() (time.Time, error) {
		installed := op.server.config.SnajpagentNew
		if originalSnajpagentPreviousPrimary(installed, op.lead.custody) && op.server.snajpagentTimerLeadScope(op.lead) &&
			client.Supports(sessionview.SnapshotReadyCapability) {
			// The original writer's positive answer excludes both timer
			// stores at the exact cut, including with a blocked goal.
			proved, err := snajpagentDirectSnapshotExcludesTimers(ctx, client, sessionview.DirectWatermark(bound),
				pin.initial.ActiveGoals.GoalSetRevision)
			if proved || err != nil {
				return time.Time{}, err
			}
		}
		if observe := op.runtime.services.protected.direct.futureTimer; observe != nil {
			return observe(ctx, pin, store)
		}
		if pin.journal == nil || pin.observe == nil || !op.server.snajpagentTimerLeadScope(op.lead) {
			return time.Time{}, nil
		}
		pinned := snajpagentPinnedHistory{
			snapshot: pin.snapshot, bound: bound, state: pin.initial, idlePin: pin.journal,
			authDirectory: pin.initial.AuthDirectory, recheck: pin.journal.Recheck, observe: pin.observe,
		}
		return op.server.proveSnajpagentFutureTimer(ctx, op.grant, op.lead, pinned, store, true)
	})
}

func snajpagentDirectSnapshotExcludesTimers(ctx context.Context, client *sessionview.Client,
	bound sessionview.DirectWatermark, goalRevision uint64,
) (bool, error) {
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var err error
	if goalRevision == 0 {
		err = client.SnapshotReady(wait, bound)
	} else {
		err = client.GoalSnapshotReady(wait, bound, goalRevision)
	}
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sessionview.ErrUnsupported), errors.Is(err, sessionview.ErrSnapshotBusy),
		errors.Is(err, sessionview.ErrSnapshotUnavailable), errors.Is(err, sessionview.ErrSnapshotConflict),
		errors.Is(err, sessionview.ErrSnapshotInvalid):
		return false, nil
	default:
		// Malformed replies and transport errors may have closed this
		// client. Do not try to acquire control on an unproved connection.
		return false, err
	}
}

func (op *snajpagentWebDirect) waitDirectForTimer(bound history.Watermark, observe func() (time.Time, error)) error {
	held := op.grant.directTimerWait.Load()
	if held != nil && *held == bound {
		return errSnajpagentDirectTimerWaiting
	}
	due, err := observe()
	if err != nil {
		if errors.Is(err, errSnajpagentDirectTimerUnavailable) {
			return err
		}
		if held != nil {
			return directPassiveFailure("timer_proof", errors.Join(sessionlaunch.ErrHeld, err))
		}
		// In the absence of a retained hold, optional reader coverage
		// leaves the independent native timer admission in effect.
		if errors.Is(err, history.ErrProtectedUnsupported) || errors.Is(err, history.ErrProtectedCoverage) ||
			errors.Is(err, history.ErrHelperLimit) {
			return nil
		}
		failure := directPassiveFailure("timer_proof", errors.Join(errSnajpagentDirectBeforeEffect, err))
		if errors.Is(err, history.ErrHelperUnavailable) {
			return snajpagentDirectAdmissionFailure{reason: "timer_proof", err: failure, transient: true}
		}
		return failure
	}
	if due.IsZero() {
		return nil
	}
	op.timerWait = &bound
	return errSnajpagentDirectTimerWaiting
}

// Once a waiting send has seen an authenticated timer, a newer frontier alone
// cannot unblock it. Reuse the same result at an unchanged cut. Only a proved
// absence at a strictly newer, idle cut releases the existing FIFO.
func (s *Server) holdSnajpagentTimerOffer(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, state sessionview.State, group string,
) bool {
	installed := s.config.SnajpagentNew
	if !installed.waitsForDirectTimer(lead.custody.Spec.Descriptor.AppStorePath) {
		return false
	}
	return grant.holdDirectForTimer(pinned.bound, func() (time.Time, error) {
		wait, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if originalSnajpagentPreviousPrimary(installed, lead.custody) && s.snajpagentTimerLeadScope(lead) {
			proved, err := s.proveSnajpagentTimerOfferSnapshot(wait, lead, pinned, state, group)
			if proved || err != nil {
				return time.Time{}, err
			}
		}
		store, err := s.openSnajpagentDisplayStore(wait, grant)
		if err != nil {
			return time.Time{}, err
		}
		defer store.Close(context.WithoutCancel(ctx))
		return s.proveSnajpagentFutureTimer(wait, grant, lead, pinned, store, false)
	})
}

func (s *Server) proveSnajpagentTimerOfferSnapshot(ctx context.Context, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, offered sessionview.State, group string,
) (bool, error) {
	snapshot := pinned.snapshot
	owner := lead.custody.Owner
	identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	bound := sessionview.DirectWatermark(pinned.bound)
	checkOperator := s.config.SnajpagentNew.CheckOperator
	if checkOperator == nil || checkOperator(ctx) != nil || pinned.active || pinned.idlePin == nil || pinned.observe == nil ||
		snapshot.Owner != owner || snapshot.Sequence != bound.Sequence || snapshot.End != bound.End || snapshot.SHA256 != bound.SHA256 ||
		!snajpagentDirectIdle(offered, bound, identity) {
		return false, sessionlaunch.ErrHeld
	}
	connect := ownerlaunch.ConnectView
	if direct := s.snajpagentHistory.services.protected.direct; direct != nil && direct.connect != nil {
		connect = direct.connect
	}
	client, peer, err := connect(ctx, snapshot.Dotdir, snapshot.Executable, owner, group)
	if err != nil {
		return false, err
	}
	defer client.Close()
	proved, err := snajpagentDirectSnapshotExcludesTimers(ctx, client, bound, offered.ActiveGoals.GoalSetRevision)
	if !proved {
		return false, err
	}
	current, err := pinned.observe(ctx)
	if err != nil || current != offered || peer(ctx) != nil || checkOperator(ctx) != nil {
		return false, sessionlaunch.ErrHeld
	}
	return true, ctx.Err()
}

func (grant *snajpagentHistoryGrant) holdDirectForTimer(bound history.Watermark, observe func() (time.Time, error)) bool {
	held := grant.directTimerWait.Load()
	if held == nil {
		return false
	}
	if bound.Sequence <= held.Sequence || bound.End <= held.End {
		return true
	}
	due, err := observe()
	if err != nil {
		return true
	}
	if !due.IsZero() {
		grant.directTimerWait.CompareAndSwap(held, &bound)
		return true
	}
	return !grant.directTimerWait.CompareAndSwap(held, nil)
}

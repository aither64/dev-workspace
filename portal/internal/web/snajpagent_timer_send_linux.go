package web

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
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
	// Reserve part of the existing proof budget for one re-observation of
	// the same admitted cut. Unsupported coverage and contradictions do not
	// become retryable just because the helper could not prove the timer.
	first, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	due, err := verify(first)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		return due, err
	}
	if ctx.Err() == nil {
		due, err = verify(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			return due, err
		}
	}
	return time.Time{}, errSnajpagentDirectTimerUnavailable
}

func (op *snajpagentWebDirect) waitForProvedTimer(ctx context.Context, pin snajpagentDirectPin, store *inputdelivery.ManagedStore) error {
	bound := history.Watermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	return op.waitDirectForTimer(bound, func() (time.Time, error) {
		if pin.journal == nil || pin.observe == nil || !op.server.snajpagentTimerLeadScope(op.lead) {
			return time.Time{}, nil
		}
		wait, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		pinned := snajpagentPinnedHistory{
			snapshot: pin.snapshot, bound: bound, state: pin.initial, idlePin: pin.journal,
			authDirectory: pin.initial.AuthDirectory, recheck: pin.journal.Recheck, observe: pin.observe,
		}
		return op.server.proveSnajpagentFutureTimer(wait, op.grant, op.lead, pinned, store, true)
	})
}

func (op *snajpagentWebDirect) waitDirectForTimer(bound history.Watermark, observe func() (time.Time, error)) error {
	held := op.grant.directTimerWait.Load()
	if held != nil && *held == bound {
		return errSnajpagentDirectTimerWaiting
	}
	due, err := observe()
	if err != nil {
		if errors.Is(err, errSnajpagentDirectTimerUnavailable) {
			// No positive timer was proved. Leave the existing offer usable
			// for a later explicit Send at the same idle cut.
			return err
		}
		if held != nil {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if due.IsZero() {
		return nil
	}
	op.timerWait = &bound
	return errSnajpagentDirectTimerWaiting
}

// Once a waiting send has seen an authenticated timer, a newer frontier alone
// cannot unblock it. Reuse the same result at an unchanged cut. Only a proved
// absence at a changed, idle cut releases the existing FIFO.
func (s *Server) holdSnajpagentTimerOffer(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory,
) bool {
	if !s.config.SnajpagentNew.waitsForDirectTimer(lead.custody.Spec.Descriptor.AppStorePath) {
		return false
	}
	return grant.holdDirectForTimer(pinned.bound, func() (time.Time, error) {
		wait, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		store, err := s.openSnajpagentDisplayStore(wait, grant)
		if err != nil {
			return time.Time{}, err
		}
		defer store.Close(context.WithoutCancel(ctx))
		return s.proveSnajpagentFutureTimer(wait, grant, lead, pinned, store, false)
	})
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

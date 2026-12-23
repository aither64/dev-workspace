package sessionlifecycle

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
)

// DrainUpdate reconciles the recorded Stop for one selected restart. The
// caller owns the transition, creation and runtime exclusions throughout.
// The unit's existing Stop job owns TERM and its shutdown deadline. This
// method issues a live Stop only through the supplied final admission. A nil
// admission reconciles a possible issue and acknowledges only an exact
// stopped invocation. Admission expires independently of teardown and recovery.
func (c Controller) DrainUpdate(admissionCtx, teardownCtx context.Context, current Retained, issued StopTarget, currentBoot string,
	admitStop, checkStopped func(context.Context) error,
) (DrainProof, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || currentBoot != strings.TrimSpace(string(boot)) {
		return DrainProof{}, errors.Join(ErrHeld, err)
	}
	return c.drainUpdate(admissionCtx, teardownCtx, current, issued, currentBoot, admitStop, checkStopped, func(ctx context.Context) error {
		timer := time.NewTimer(500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	})
}

func (c Controller) drainUpdate(admissionCtx, teardownCtx context.Context, current Retained, issued StopTarget, currentBoot string,
	admitStop, checkStopped, wait func(context.Context) error,
) (DrainProof, error) {
	host, ok := c.Host.(interface {
		InspectCurrent(context.Context, hostcontroller.InvocationRef) (hostcontroller.HostObservation, error)
		StopChecked(context.Context, context.Context, hostcontroller.InvocationRef, func(context.Context, hostcontroller.HostObservation) error) (hostcontroller.HostObservation, error)
	})
	if !ok || currentBoot == "" || checkStopped == nil {
		return DrainProof{}, ErrHeld
	}
	verifyCtx := admissionCtx
	if admitStop == nil {
		var cancel context.CancelFunc
		teardownCtx, cancel = context.WithTimeout(teardownCtx, hostcontroller.HelperTimeout)
		defer cancel()
		verifyCtx = teardownCtx
	}
	if err := c.verify(verifyCtx, current, issued); err != nil {
		return DrainProof{}, err
	}

	sameBoot := currentBoot == issued.Invocation.BootID
	acknowledged := false
	var stopErr error
	if admitStop != nil {
		if !sameBoot {
			return DrainProof{}, ErrHeld
		}
		var admittedAt time.Time
		reply, err := host.StopChecked(admissionCtx, teardownCtx, issued.Invocation, func(ctx context.Context, observed hostcontroller.HostObservation) error {
			if !exactObservation(observed, issued) || observed.Outcome != hostcontroller.Running || observed.MainPID <= 0 {
				return ErrHeld
			}
			if err := admitStop(ctx); err != nil {
				return err
			}
			admittedAt = time.Now()
			return nil
		})
		if admittedAt.IsZero() {
			return DrainProof{}, errors.Join(ErrHeld, err)
		}
		// The grace proof does not spend the post-admission drain budget.
		var cancel context.CancelFunc
		teardownCtx, cancel = context.WithDeadline(teardownCtx, admittedAt.Add(hostcontroller.HelperTimeout))
		defer cancel()
		stopErr = err
		acknowledged = err == nil && exactObservation(reply, issued) && drained(reply)
	}
	for teardownCtx.Err() == nil {
		observed, err := host.InspectCurrent(teardownCtx, issued.Invocation)
		if exactObservation(observed, issued) && drained(observed) && err == nil {
			if sameBoot && !acknowledged {
				// Repeat only the terminal acknowledgment. Fresh host
				// evidence must still be terminal at the helper boundary.
				reply, err := host.StopChecked(teardownCtx, teardownCtx, issued.Invocation, func(ctx context.Context, current hostcontroller.HostObservation) error {
					if current != observed {
						return ErrHeld
					}
					return checkStopped(ctx)
				})
				if err != nil || !exactObservation(reply, issued) || !drained(reply) {
					return DrainProof{}, errors.Join(ErrHeld, stopErr, err)
				}
				confirmed, err := host.InspectCurrent(teardownCtx, issued.Invocation)
				if err != nil || confirmed != observed {
					return DrainProof{}, errors.Join(ErrHeld, stopErr, err)
				}
			}
			if err := checkStopped(teardownCtx); err != nil || teardownCtx.Err() != nil {
				return DrainProof{}, errors.Join(ErrHeld, err, teardownCtx.Err())
			}
			// Cross-boot InspectCurrent stopped already proves a durable
			// drain. Same-boot success requires the exact acknowledgment.
			return DrainProof{target: issued}, nil
		}
		if !sameBoot || acknowledged || !updateDrainCanWait(observed, issued) ||
			admitStop == nil && observed.Outcome == hostcontroller.Running {
			return DrainProof{}, errors.Join(ErrHeld, stopErr, err)
		}
		if waitErr := wait(teardownCtx); waitErr != nil {
			return DrainProof{}, errors.Join(ErrHeld, stopErr, err, waitErr)
		}
	}
	return DrainProof{}, errors.Join(ErrHeld, stopErr, teardownCtx.Err())
}

func updateDrainCanWait(observed hostcontroller.HostObservation, issued StopTarget) bool {
	if exactObservation(observed, issued) && observed.Outcome == hostcontroller.Running && observed.MainPID > 0 {
		return true
	}
	// The incumbent uses this typed unknown while the exact unit has a job
	// or a populated group. It can also hide a changed invocation, so it
	// permits only passive observation. A noncurrent request holds at once.
	return observed.Outcome == hostcontroller.Unknown && observed.RequestRef == issued.Invocation.RequestRef &&
		(observed.ErrorCode == "current_invocation_unproved" || observed.ErrorCode == "instance_busy")
}

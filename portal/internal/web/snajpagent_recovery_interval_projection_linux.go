package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// NewSnajpagentReleasedRecoveryHistory binds the terminal verifier used by
// retained custody to the existing protected Lead and Startup read grants.
func NewSnajpagentReleasedRecoveryHistory(verify SnajpagentReleasedRecoveryCheck) SnajpagentRecoveryHistoryOpen {
	if verify == nil {
		return nil
	}
	return func(ctx context.Context, seat SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error) {
		if !seat.recovered {
			return nil, nil
		}
		source, arm, err := openSnajpagentReleasedRecovery(ctx, seat.Scope, seat.Lead, seat.check, verify)
		if err != nil {
			return nil, err
		}
		return bindSnajpagentReleasedInterval(ctx, seat, source, *arm.Request.Recovery, *arm, seat.check)
	}
}

// bindSnajpagentReleasedInterval is called only after locating the published
// schema-7 arm and reopening its linked stopped source. Check must reprove
// all-seat handback and current read authority under the retained locks.
func bindSnajpagentReleasedInterval(ctx context.Context, seat SnajpagentRecoveryHistorySeat,
	source snajpagentRecoverySource, link sessionlaunch.ManagedRecoveryResumeLink,
	resume sessionlaunch.ManagedResumeRecord, check func(context.Context) error,
) (*SnajpagentRecoveryHistoryProjection, error) {
	address := seat.Conversation.Member
	if address == "lead" {
		if seat.Ready != nil {
			return nil, sessionlaunch.ErrHeld
		}
	} else {
		if seat.Ready == nil || seat.Ready.Caller.Member != address ||
			seat.Ready.Caller.Session != seat.Conversation.Session ||
			seat.Ready.Caller.Incarnation != seat.Conversation.Incarnation {
			return nil, sessionlaunch.ErrHeld
		}
		found := false
		for _, member := range seat.Lead.Members {
			if member.Spec.Request.Member == address && member.Worker == seat.Ready.WorkerRef &&
				member.Ready == seat.Ready.Worker && reflect.DeepEqual(member.Spec.Startup, seat.Ready.Startup) {
				found = true
				break
			}
		}
		if !found {
			return nil, sessionlaunch.ErrHeld
		}
	}
	pinned, err := pinSnajpagentRecoveryInterval(ctx, seat.Scope, source, link, resume, seat.Lead, address, true, check)
	if err != nil {
		return nil, err
	}
	if pinned.Conversation != seat.Conversation {
		pinned.Pin.Close()
		return nil, sessionlaunch.ErrHeld
	}
	proof := pinned.Recovery
	admission := history.ProtectedIntervalAdmission{
		Conversation: pinned.Conversation, Pin: pinned.Pin, Owner: pinned.Owner,
		InitialSeq: pinned.Initial.Sequence, InitialID: pinned.Initial.RequestID,
		Operation: proof.Operation, Predecessor: proof.Predecessor, ConfigSHA256: proof.ConfigSHA256,
		Cut: history.Watermark(proof.Cut), Boundary: history.Watermark(proof.Boundary),
	}
	if pinned.Startup != nil {
		admission.Startup = *pinned.Startup
	}
	return &SnajpagentRecoveryHistoryProjection{Admission: admission, ReceiptSHA256: pinned.ReceiptSHA256,
		Recheck: pinned.Recheck, Close: pinned.Pin.Close}, nil
}

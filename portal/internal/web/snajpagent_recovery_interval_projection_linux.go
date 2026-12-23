package web

import (
	"context"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentReleasedHistoryWriter struct {
	recovery      sessionlaunch.ReleasedRecovery
	receiptSHA256 string
}

// NewSnajpagentReleasedRecoveryHistory binds the terminal verifier to the
// existing protected Lead and Startup read grants.
func NewSnajpagentReleasedRecoveryHistory(provider SnajpagentRecoveryWriterBoundaries) SnajpagentRecoveryHistoryOpen {
	if provider == nil {
		return nil
	}
	return func(ctx context.Context, seat SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error) {
		if !seat.recovered {
			return nil, nil
		}
		selected := seat.released
		if seat.Conversation.Member == "lead" {
			var err error
			selected, err = openSnajpagentReleasedLead(ctx, seat.Scope, seat.Lead, seat.check, provider)
			if err != nil {
				return nil, err
			}
		}
		return bindSnajpagentReleasedInterval(ctx, seat, selected)
	}
}

// projectSnajpagentReleasedInterval is common to live and stopped readers.
// Current custody is still required. For the first successor, the empty
// list of earlier seals keeps the native v1 request.
func projectSnajpagentReleasedInterval(ref agentbackend.ConversationRef, selected sessionlaunch.ReleasedRecovery,
	config string,
) (history.ProtectedIntervalAdmission, error) {
	var zero history.ProtectedIntervalAdmission
	writers := selected.Writers
	intervals, err := writers.ReleasedIntervals()
	if err != nil || selected.Arm.Request.Recovery == nil || writers.Owner.SessionID != ref.NativeID ||
		!messageDigestPattern.MatchString(config) {
		return zero, sessionlaunch.ErrHeld
	}
	first, current := intervals[0], intervals[len(intervals)-1]
	if first.Worker.Member != ref.Member || current.Worker.Member != ref.Member ||
		current.Owner != writers.Owner || writers.Incoming.Executable != filepath.Join(selected.Source.TargetApp, "bin", "snajpagent") {
		return zero, sessionlaunch.ErrHeld
	}
	p := first.Incoming
	chain := history.ReleasedIntervalChain{BoundaryOwner: first.Owner, Lock: p.Lock}
	for _, interval := range intervals[:len(intervals)-1] {
		chain.Seals = append(chain.Seals, *interval.Outgoing)
	}
	admission := history.ProtectedIntervalAdmission{
		Conversation: ref, Owner: writers.Owner, Chain: &chain, ConfigSHA256: config,
		Operation: selected.Source.Operation, Predecessor: p.Owner.InstanceID,
		InitialSeq: writers.FirstInput.Sequence, InitialID: writers.FirstInput.RequestID,
		Cut:      history.Watermark{Sequence: p.Sequence, End: p.End, SHA256: p.SHA256},
		Boundary: history.Watermark(*first.RecoveryBoundary),
	}
	if writers.Startup != nil {
		admission.Startup = *writers.Startup
	}
	return admission, nil
}

func bindSnajpagentReleasedInterval(ctx context.Context, seat SnajpagentRecoveryHistorySeat,
	selected snajpagentReleasedHistoryWriter,
) (*SnajpagentRecoveryHistoryProjection, error) {
	lead, ref, check := seat.Lead, seat.Conversation, seat.check
	writers := selected.recovery.Writers
	custody, err := lead.Binding.Resolve(ref.Member)
	if err != nil || custody != ref || check == nil || check(ctx) != nil ||
		!messageDigestPattern.MatchString(selected.receiptSHA256) {
		return nil, sessionlaunch.ErrHeld
	}
	config, role := lead.Spec.Worker.ConfigDigest, "lead"
	worker, owner := lead.Worker, lead.Owner
	if ref.Member != "lead" {
		role = "startup"
		if seat.Ready == nil || seat.Ready.Caller.Member != ref.Member || seat.Ready.Caller.Session != ref.Session ||
			seat.Ready.Caller.Incarnation != ref.Incarnation || seat.Ready.Startup == nil ||
			!reflect.DeepEqual(seat.Ready.Startup, writers.Startup) {
			return nil, sessionlaunch.ErrHeld
		}
		worker, owner = seat.Ready.WorkerRef, seat.Ready.Worker.Owner
		config = ""
		for _, member := range lead.Members {
			if member.Worker == worker && member.Ready == seat.Ready.Worker &&
				reflect.DeepEqual(member.Spec.Startup, seat.Ready.Startup) {
				config = member.Spec.Request.ConfigDigest
				break
			}
		}
	} else if seat.Ready != nil || writers.Startup != nil || writers.FirstInput != lead.Input {
		return nil, sessionlaunch.ErrHeld
	}
	admission, err := projectSnajpagentReleasedInterval(ref, selected.recovery, config)
	if err != nil || writers.Owner != owner || writers.Intervals[len(writers.Intervals)-1].Worker != worker ||
		selected.recovery.Source.TargetApp != lead.Spec.Descriptor.AppStorePath {
		return nil, sessionlaunch.ErrHeld
	}
	prior := *writers.Incoming
	pin, err := ownerlaunch.PinJournal(ctx, prior.Dotdir, prior.Executable, owner, lead.Running.ControlGroup)
	if err != nil {
		return nil, err
	}
	expected := sessionview.ContextRecovery{
		Operation: admission.Operation, Predecessor: admission.Predecessor, ConfigSHA256: admission.ConfigSHA256,
		Role: role, Status: "released", Cut: sessionview.DirectWatermark(admission.Cut),
		Boundary: sessionview.DirectWatermark(admission.Boundary),
	}
	read := pin.RecheckRecoveryState
	if len(admission.Chain.Seals) != 0 {
		read = pin.RecheckReleasedRecoveryState
	}
	recheck := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		state, err := read(ctx, prior)
		if err != nil || state.Active || state.ContextRecovery != expected {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	snapshot, err := pin.Snapshot()
	if err != nil || !writers.Through(snapshot) || recheck(ctx) != nil {
		pin.Close()
		return nil, sessionlaunch.ErrHeld
	}
	admission.Pin = pin
	return &SnajpagentRecoveryHistoryProjection{Admission: admission, Writers: writers, ReceiptSHA256: selected.receiptSHA256,
		Recheck: recheck, Close: pin.Close}, nil
}

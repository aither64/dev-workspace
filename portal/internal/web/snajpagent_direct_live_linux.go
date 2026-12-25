package web

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

var errSnajpagentDirectActivePin = errors.New("direct pin found an active turn")

type snajpagentDirectAdmissionFailure struct {
	reason    string
	err       error
	transient bool
}

func (e snajpagentDirectAdmissionFailure) Error() string { return e.reason }
func (e snajpagentDirectAdmissionFailure) Unwrap() error { return e.err }

func directPassiveFailure(reason string, err error) error {
	var network net.Error
	timeout := errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout()
	return snajpagentDirectAdmissionFailure{reason: reason, err: err, transient: timeout}
}

func directAdmissionReason(err error) string {
	var failure snajpagentDirectAdmissionFailure
	switch {
	case errors.As(err, &failure):
		return failure.reason
	case errors.Is(err, errSnajpagentDirectExpiredOffer):
		return "offer_changed"
	case errors.Is(err, errSnajpagentDirectTimerWaiting):
		return "timer_waiting"
	case errors.Is(err, errSnajpagentDirectTimerUnavailable):
		return "timer_timeout"
	case errors.Is(err, sessionview.ErrControllerReservationBusy):
		return "controller_busy"
	default:
		return "admission_held"
	}
}

func shouldRecheckDirectAdmission(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= snajpagentHistoryWriteTimeout {
		return false
	}
	var failure snajpagentDirectAdmissionFailure
	return errors.Is(err, errSnajpagentDirectTimerUnavailable) ||
		errors.Is(err, sessionview.ErrControllerReservationBusy) ||
		errors.As(err, &failure) && failure.transient
}

func waitDirectControllerRelease(ctx context.Context) error {
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

type snajpagentDirectPin struct {
	snapshot ownerlaunch.JournalSnapshot
	journal  *ownerlaunch.JournalPin
	initial  sessionview.State
	observe  func(context.Context) (sessionview.State, error)
	close    func()
}

type snajpagentDirectNative struct {
	pin          func(context.Context, string, string, ownerlaunch.Owner, string) (snajpagentDirectPin, error)
	connect      func(context.Context, string, string, ownerlaunch.Owner, string) (*sessionview.Client, func(context.Context) error, error)
	futureTimer  func(context.Context, snajpagentDirectPin, *inputdelivery.ManagedStore) (time.Time, error)
	readAttached func(context.Context, string, string, ownerlaunch.Owner, string) (bool, error)
}

func openSnajpagentDirectPin(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
	pin, active, state, err := ownerlaunch.PinHistoryJournal(ctx, dotdir, executable, owner, group)
	if err != nil {
		return snajpagentDirectPin{}, err
	}
	if active != nil {
		active.Close()
		return snajpagentDirectPin{}, errSnajpagentDirectActivePin
	}
	snapshot, err := pin.Snapshot()
	if err != nil {
		pin.Close()
		return snajpagentDirectPin{}, err
	}
	return snajpagentDirectPin{snapshot: snapshot, journal: pin, initial: state, observe: pin.RecheckState, close: pin.Close}, nil
}

// snajpagentDirectLive holds one attempt's pin and exclusive local ownership
// of one client/controller pair. Nothing here can detach or rebind the client.
type snajpagentDirectLive struct {
	client          *sessionview.Client
	controller      sessionview.Controller
	pin             snajpagentDirectPin
	ready           func(context.Context) error
	recheck         func(context.Context) error
	checkAction     func(context.Context) error
	checkEnrollment func(context.Context) error
	idle            func(sessionview.State, sessionview.DirectWatermark, sessionview.Identity) bool

	checkActionBeforeReady func(context.Context) error
}

// Only a denial from the independent Send grant can leave a newly observed
// receipt eligible for retention under the separate read grant.
type snajpagentDirectActionDenied struct{ error }

func (e snajpagentDirectActionDenied) Unwrap() error { return e.error }

func openSnajpagentDirectLive(ctx context.Context, intent *snajpagentDirectIntent, issue snajpagentDirectIssue,
	read func(context.Context) error, openLead func(context.Context) (sessionlaunch.LeadCustody, error),
) (snajpagentDirectLive, error) {
	var zero snajpagentDirectLive
	checkWithAction := func(ctx context.Context, action func(context.Context, snajpagentDirectIntent) error) error {
		actionErr := action(ctx, *intent)
		// The action check may block. Its result is usable only under a
		// current independent read admission, including on denial.
		if err := read(ctx); err != nil {
			return err
		}
		if actionErr != nil {
			return snajpagentDirectActionDenied{actionErr}
		}
		return ctx.Err()
	}
	check := func(ctx context.Context) error { return checkWithAction(ctx, issue.action) }
	beforeReady := issue.action
	if issue.actionBeforeReady != nil {
		beforeReady = issue.actionBeforeReady
	}
	snajpagentDurableStage(ctx, "authority")
	if err := checkWithAction(ctx, beforeReady); err != nil {
		return zero, err
	}
	lead, err := openLead(ctx)
	if err != nil {
		return zero, directPassiveFailure("custody", err)
	}
	snajpagentDurableStage(ctx, "owner")
	group, err := verifySnajpagentHistoryOwner(ctx, issue.host, lead)
	if err != nil {
		return zero, directPassiveFailure("owner_observation", err)
	}
	// Match the native direct text rules before taking control. Existing
	// keys are resolved by the caller before entering this fresh path.
	first := strings.TrimLeft(intent.Text, " \t\r\n\v\f")
	if !validCreationRequestText(intent.Text, session.MaxMessageBytes) || strings.Trim(intent.Text, " \t\r\n") == "" ||
		(strings.HasPrefix(first, "/") && !strings.HasPrefix(first, "//")) {
		return zero, directPassiveFailure("input_validation", errSnajpagentDirectBeforeEffect)
	}
	dotdir := filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	native := issue.native
	if native.pin == nil {
		native.pin = openSnajpagentDirectPin
	}
	if native.connect == nil {
		native.connect = ownerlaunch.ConnectView
	}
	snajpagentDurableStage(ctx, "pin")
	pin, err := native.pin(ctx, dotdir, executable, lead.Owner, group)
	if issue.renewableOffer && errors.Is(err, errSnajpagentDirectActivePin) {
		if err := check(ctx); err != nil {
			return zero, err
		}
		pin, err = native.pin(ctx, dotdir, executable, lead.Owner, group)
	}
	if err != nil {
		// The passive pin can fail without a snapshot, including when a
		// CLI turn has started. It has not acquired a controller or issued.
		reason := "journal_pin"
		if errors.Is(err, errSnajpagentDirectActivePin) {
			reason = "turn_active"
		}
		return zero, directPassiveFailure(reason, errors.Join(errSnajpagentDirectBeforeEffect, err))
	}
	keep := false
	defer func() {
		if !keep {
			pin.close()
		}
	}()
	id := sessionview.Identity{SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID}
	bindingRevision := issue.bindingRevision
	if bindingRevision == 0 {
		bindingRevision = lead.Binding.Revision
	}
	target := stop.Target{
		Execution:    agentbackend.ExecutionHandle{Conversation: intent.Recipient, Generation: lead.Owner.InstanceID},
		OriginalRoot: lead.Owner.SessionID, BindingRevision: bindingRevision, Owner: lead.Owner,
	}
	snajpagentDurableStage(ctx, "stop")
	if issue.readStop != nil {
		if err := issue.readStop(ctx, target, pin.snapshot, group, pin.initial); err != nil {
			return zero, directPassiveFailure("stop_proof", err)
		}
	} else if !verifySnajpagentStopContinuation(ctx, issue.stop, target, pin.snapshot, group, pin.initial, read) {
		return zero, errSnajpagentDirectBeforeEffect
	}
	if issue.plan != nil {
		if err := issue.plan(ctx, intent); err != nil {
			return zero, err
		}
	}
	if intent.PlanContext != "" && (intent.Frontier == (sessionview.DirectWatermark{}) ||
		!messageDigestPattern.MatchString(intent.ProtectedDirectRevision) || intent.ProtectedDirectRevision != pin.initial.ProtectedDirectRevision) {
		return zero, errSnajpagentDirectSelection
	}
	if intent.Frontier == (sessionview.DirectWatermark{}) {
		intent.Frontier = sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	}
	snajpagentDurableStage(ctx, "idle")
	if !snajpagentDirectIdle(pin.initial, intent.Frontier, id) {
		return zero, directPassiveFailure("idle_proof", errSnajpagentDirectBeforeEffect)
	}
	intent.ProtectedDirectRevision = pin.initial.ProtectedDirectRevision
	snajpagentDurableStage(ctx, "authority")
	if err := check(ctx); err != nil {
		return zero, err
	}
	snajpagentDurableStage(ctx, "selection_policy")
	selectionErr := issue.selection(ctx, *intent, pin.snapshot, pin.initial)
	if selectionErr != nil && !errors.Is(selectionErr, errSnajpagentDirectExpiredOffer) {
		return zero, directPassiveFailure("selection_or_policy", selectionErr)
	}
	snajpagentDurableStage(ctx, "authority")
	if err := check(ctx); err != nil {
		return zero, err
	}
	var ordinary snajpagentOrdinaryAdmission
	if intent.Ordinary {
		if issue.ordinary == nil || pin.initial.ProtectedDirectRevision != "" {
			return zero, errSnajpagentDirectBeforeEffect
		}
		ordinary, err = issue.ordinary(ctx, pin, issue.store)
		if err != nil {
			return zero, errors.Join(errSnajpagentDirectBeforeEffect, err)
		}
	}
	snajpagentDurableStage(ctx, "native_peer")
	client, peer, err := native.connect(ctx, dotdir, executable, lead.Owner, group)
	if err != nil {
		return zero, directPassiveFailure("native_connection", err)
	}
	defer func() {
		if !keep {
			_ = client.Close()
		}
	}()
	capability := sessionview.DirectSubmitCapability
	if intent.Ordinary {
		capability = "submit"
	}
	if client.Identity() != id || !client.Supports(capability) || !client.Supports("receipts") {
		return zero, directPassiveFailure("native_capability", sessionview.ErrUnsupported)
	}
	authBound := lead.Spec.Worker.NativeTeamFallback || lead.Spec.Worker.NativeDirect
	var checkEnrollment func(context.Context) error
	if intent.ProtectedDirectRevision != "" || authBound {
		snajpagentDurableStage(ctx, "native_state")
		state, err := client.NextState(ctx)
		if err != nil {
			return zero, directPassiveFailure("native_state", errors.Join(errSnajpagentDirectBeforeEffect, err))
		}
		if !snajpagentGoalMarkerMatches(state, lead.Spec.Worker.GoalPolicyV1, !authBound) ||
			state.GoalPolicy != pin.initial.GoalPolicy || state.ProtectedDirectRevision != intent.ProtectedDirectRevision ||
			state.Provider != pin.initial.Provider || state.Model != pin.initial.Model || state.Effort != pin.initial.Effort {
			return zero, directPassiveFailure("native_state_mismatch", errSnajpagentDirectBeforeEffect)
		}
		if authBound {
			if state.AuthDirectory != pin.initial.AuthDirectory || issue.enrollment == nil {
				return zero, directPassiveFailure("enrollment_identity", errSnajpagentDirectSelection)
			}
		}
		if state.Active || state.ActiveTurnID != "" ||
			(sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != intent.Frontier {
			advanced := state.Sequence > pin.initial.Sequence && state.End > pin.initial.End &&
				!state.Active && state.ActiveTurnID == ""
			if advanced && peer(ctx) != nil {
				return zero, sessionlaunch.ErrHeld
			}
			return zero, snajpagentDirectAdmissionFailure{
				reason: "native_cut_changed", err: errSnajpagentDirectBeforeEffect, transient: advanced,
			}
		}
		if authBound {
			snajpagentDurableStage(ctx, "enrollment")
			path, err := issue.enrollment(ctx, state)
			if err != nil {
				return zero, directPassiveFailure("enrollment", errors.Join(errSnajpagentDirectSelection, err))
			}
			directory := state.AuthDirectory
			checkEnrollment = func(ctx context.Context) error {
				if !ownerlaunch.MatchesManagedAuthDirectory(path, directory) {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
		}
	}
	recheck := func(ctx context.Context) error {
		if err := peer(ctx); err != nil {
			return err
		}
		return read(ctx)
	}
	checkAction := func(ctx context.Context) error {
		if err := peer(ctx); err != nil {
			return err
		}
		return check(ctx)
	}
	if err := checkAction(ctx); err != nil {
		return zero, err
	}
	if issue.waitForTimer != nil {
		snajpagentDurableStage(ctx, "timer")
		if err := issue.waitForTimer(ctx, client, pin, issue.store); err != nil {
			return zero, err
		}
		if err := checkAction(ctx); err != nil {
			return zero, err
		}
	}
	// A replacement offer is safe to request only after the current passive
	// owner, capability, policy, enrollment and action checks succeed.
	if selectionErr != nil {
		return zero, selectionErr
	}
	snajpagentDurableStage(ctx, "controller")
	controller, err := client.AcquireControllerWithReserveRefusal(ctx)
	if err != nil {
		if errors.Is(err, sessionview.ErrControllerBusy) {
			if checkAction(ctx) != nil || issue.allowRenewal && !errors.Is(err, sessionview.ErrControllerReservationBusy) {
				return zero, directPassiveFailure("controller_unconfirmed", sessionlaunch.ErrHeld)
			}
			return zero, err
		}
		// Once acquisition has begun, a lost reply must never reopen it.
		return zero, snajpagentDirectAdmissionFailure{reason: "controller_unconfirmed", err: err}
	}
	if intent.Ordinary && !ordinary.matchesController(controller) {
		return zero, errSnajpagentDirectBeforeEffect
	}
	ready := func(ctx context.Context) error {
		snajpagentDurableOwnerCheck(ctx, "custody")
		current, err := openLead(ctx)
		if err != nil || !reflect.DeepEqual(current, lead) {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, issue.host, current)
		if err != nil || currentGroup != group {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		return nil
	}
	checkActionBeforeReady := func(ctx context.Context) error {
		if err := peer(ctx); err != nil {
			return err
		}
		return checkWithAction(ctx, beforeReady)
	}
	keep = true
	return snajpagentDirectLive{client: client, controller: controller, pin: pin,
		ready: ready, recheck: recheck, checkAction: checkAction, checkActionBeforeReady: checkActionBeforeReady, checkEnrollment: checkEnrollment}, nil
}

func (l snajpagentDirectLive) close() {
	_ = l.client.Close()
	l.pin.close()
}

func (l snajpagentDirectLive) admit(ctx context.Context, request sessionview.DirectRequest) error {
	if err := l.admitInput(ctx, request.Watermark, request.Owner, request.ProtectedDirectRevision); err != nil {
		return err
	}
	receipt, err := l.client.LookupDirectReceipt(ctx, request)
	if err != nil || receipt != (sessionview.DirectReceipt{Request: request, Status: sessionview.Unknown}) {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return l.checkAction(ctx)
}

func (l snajpagentDirectLive) admitInput(ctx context.Context, frontier sessionview.DirectWatermark, owner sessionview.Identity, revision string) error {
	check := l.checkActionBeforeReady
	if check == nil {
		check = l.checkAction
	}
	if err := check(ctx); err != nil {
		return err
	}
	if err := l.ready(ctx); err != nil {
		return err
	}
	snajpagentDurableOwnerCheck(ctx, "pin")
	state, err := l.pin.observe(ctx)
	initial := l.pin.initial
	idle := l.idle
	if idle == nil {
		idle = snajpagentDirectIdle
	}
	if err != nil || !idle(state, frontier, owner) ||
		state.GoalPolicy != initial.GoalPolicy ||
		state.ActiveGoals.GoalSetRevision != initial.ActiveGoals.GoalSetRevision || state.ProtectedDirectRevision != revision ||
		state.Provider != initial.Provider || state.Model != initial.Model || state.Effort != initial.Effort {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return l.checkAction(ctx)
}

// The existing pin establishes the owner and idle state. A retained Stop
// additionally fixes the first explicit follow-up to its final bound and
// goal-set revision, without releasing old queue or retry work.
func matchesSnajpagentDirectStop(state sessionview.State, settled stop.Settled) bool {
	bound := stop.Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	return settled == (stop.Settled{}) ||
		settled.FinalIdle == bound && settled.GoalSetRevision == state.ActiveGoals.GoalSetRevision
}

// A later idle cut needs the original owner's bounded journal proof. The
// caller already owns destination exclusion and keeps the selected pin.
func verifySnajpagentStopContinuation(ctx context.Context, settled stop.Settled, target stop.Target,
	snapshot ownerlaunch.JournalSnapshot, group string, state sessionview.State, read func(context.Context) error,
) bool {
	if matchesSnajpagentDirectStop(state, settled) {
		return true
	}
	bound := stop.Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if state.Active || bound.Sequence <= settled.FinalIdle.Sequence || bound.End <= settled.FinalIdle.End ||
		snapshot.Owner != target.Owner || snapshot.Sequence != bound.Sequence ||
		snapshot.End != bound.End || snapshot.SHA256 != bound.SHA256 {
		return false
	}
	return verifySnajpagentStopChain(ctx, settled, target, snapshot.Dotdir, snapshot.Executable, group, bound,
		func(live sessionview.State) bool {
			return snajpagentDirectIdle(live, sessionview.DirectWatermark(bound), state.ActiveGoals.Owner) &&
				live.ActiveGoals.GoalSetRevision == state.ActiveGoals.GoalSetRevision && live.ProtectedDirectRevision == state.ProtectedDirectRevision &&
				live.Provider == state.Provider && live.Model == state.Model && live.Effort == state.Effort
		}, read)
}

func verifySnajpagentStopChain(ctx context.Context, settled stop.Settled, target stop.Target, dotdir, executable, group string,
	bound stop.Bound, match func(sessionview.State) bool, read func(context.Context) error,
) bool {
	reader := snajpagentStopChainReader(target, dotdir, executable, group, match, read)
	return reader.VerifyChain(ctx, target, settled.FinalIdle, bound) == nil
}

func snajpagentStopChainReader(target stop.Target, dotdir, executable, group string,
	match func(sessionview.State) bool, read func(context.Context) error,
) stop.EvidenceReader {
	return stop.EvidenceReader{
		Admit: func(ctx context.Context, want stop.Target) (stop.EvidenceSource, error) {
			if want != target || read(ctx) != nil {
				return stop.EvidenceSource{}, stop.ErrHeld
			}
			dir, journal, live, recheck, err := ownerlaunch.OpenStopJournal(ctx, dotdir, executable, target.Owner, group)
			source := stop.EvidenceSource{Target: target, Dotdir: dotdir, Executable: executable,
				Directory: dir, Journal: journal, Live: &live}
			if err != nil || recheck == nil || !match(live) {
				return source, stop.ErrHeld
			}
			source.Recheck = func(ctx context.Context) error {
				if err := recheck(ctx); err != nil {
					return err
				}
				return read(ctx)
			}
			return source, nil
		},
		VerifyHelper: func(ctx context.Context, selected string) error {
			if selected != executable {
				return stop.ErrHeld
			}
			return read(ctx)
		},
	}
}

func snajpagentDirectIdle(state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
	bound := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	mode := state.ManagedNewOffV1 && state.ProtectedDirectRevision == "" ||
		state.ManagedNewSelectV1 && state.ProtectedDirectRevision != ""
	if state.GoalPolicy.Present() {
		mode = state.GoalPolicy.Phase == sessionview.GoalPolicyActive &&
			state.GoalPolicy.Selectable == (state.ProtectedDirectRevision != "")
	}
	return !state.Active && state.ActiveTurnID == "" && mode && bound == frontier &&
		state.ActiveGoals.Owner == owner && state.ActiveGoals.ActiveGoalCount == 0 && state.ActiveGoals.TurnID == ""
}

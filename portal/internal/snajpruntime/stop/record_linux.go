package stop

import (
	"encoding/hex"
	"math"
	"path/filepath"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// Target is an already admitted lead. Its complete identity stays fixed for
// the life of the Stop, including across a portal restart.
type Target struct {
	Execution       agentbackend.ExecutionHandle
	OriginalRoot    string
	BindingRevision uint64
	Owner           ownerlaunch.Owner
}

type Bound = sessionview.GoalPauseWatermark

// Terminal is limited to journal metadata for the exact requested turn.
// Through is the verified chain boundary containing Sequence.
type Terminal struct {
	TurnID   string
	Kind     TerminalKind
	Sequence uint64
	Through  Bound
	Origin   string
	Reason   string
}

type TerminalKind string

const (
	TurnCompleted       TerminalKind = "turn_completed"
	TurnCompletedSilent TerminalKind = "turn_completed_silent"
	TurnFailed          TerminalKind = "turn_failed"
	TurnInterrupted     TerminalKind = "turn_interrupted"
)

type Stage string

const (
	Unissued Stage = "unissued"
	Issued   Stage = "issued"
	Resolved Stage = "resolved"
)

// Problem is a stable outcome code. Owner and provider diagnostics stay out
// of the private intent and the shared StopResult.
type Problem string

const (
	AuthorityChanged Problem = "authority_changed"
	ControllerHeld   Problem = "controller_unavailable"
	ReceiptUnknown   Problem = "receipt_unknown"
	ReceiptPending   Problem = "receipt_pending"
	ReceiptInvalid   Problem = "receipt_invalid"
	Refused          Problem = "refused"
	PausePartial     Problem = "pause_partial"
	GoalStateChanged Problem = "goal_state_changed"
	TerminalUnproved Problem = "terminal_unproved"
	TurnChanged      Problem = "turn_changed"
	TurnEndedOther   Problem = "turn_ended_other"
	IdleUnproved     Problem = "idle_unproved"
	StorageUnproved  Problem = "storage_unproved"
	PauseUnproved    Problem = "pause_unproved"
)

type PauseStage struct {
	Stage   Stage
	Receipt sessionview.GoalPauseReceipt
	Problem Problem
}

type CancelStage struct {
	From    Bound
	Stage   Stage
	Receipt sessionview.TurnReceipt
	Problem Problem
}

// Intent is the durable hold and its evidence. A caller may inspect this
// record after an incomplete response. The coordinator never clears a hold.
type Intent struct {
	Schema      int
	OperationID string
	Target      Target
	Initial     Bound
	Goals       sessionview.ActiveGoals
	PauseID     string
	CancelID    string
	Pause       PauseStage
	Cancel      CancelStage
	Terminal    Terminal
	FinalIdle   Bound
	Reconcile   Problem
	Conflict    Problem
}

func (i Intent) pauseRequest() sessionview.GoalPauseRequest {
	return sessionview.GoalPauseRequest{
		Owner: i.Goals.Owner, RequestID: i.PauseID,
		TurnID: i.Goals.TurnID, GoalSetRevision: i.Goals.GoalSetRevision,
	}
}

func (i Intent) cancelRequest() sessionview.TurnRequest {
	return sessionview.TurnRequest{Owner: i.Goals.Owner, RequestID: i.CancelID, TurnID: i.Goals.TurnID}
}

func (i Intent) result() backend.StopResult {
	result := backend.StopResult{
		GoalPaused:     i.pauseComplete(),
		Interrupted:    i.interruptionProved(),
		Idle:           i.FinalIdle != (Bound{}) && i.Reconcile == "",
		PauseError:     string(i.Pause.Problem),
		InterruptError: string(i.Cancel.Problem),
		ReconcileError: string(i.Reconcile),
	}
	if !result.GoalPaused && result.PauseError == "" {
		result.PauseError = string(PauseUnproved)
	}
	return result
}

func (i Intent) pauseComplete() bool {
	return i.Pause.Stage == Resolved && i.Pause.Problem == "" &&
		(i.Pause.Receipt.Status == sessionview.Noop || i.Pause.Receipt.Status == sessionview.Committed)
}

func (i Intent) interruptionProved() bool {
	return i.Cancel.Stage == Resolved && i.Cancel.Receipt.Status == sessionview.Committed &&
		i.Terminal.Kind == TurnInterrupted && i.Terminal.Sequence > i.Cancel.Receipt.Sequence &&
		i.Terminal.Origin == "user" && i.Terminal.Reason == "cancelled"
}

func (t Target) valid() bool {
	ref := t.Execution.Conversation
	return validConversation(ref) && t.BindingRevision > 0 && lowerHex(t.OriginalRoot, 32) &&
		lowerHex(ref.NativeID, 32) && t.Owner.SessionID == ref.NativeID &&
		lowerHex(t.Owner.InstanceID, 32) && t.Execution.Generation == t.Owner.InstanceID &&
		t.Owner.PID > 0 && t.Owner.StartTicks > 0 && validBootID(t.Owner.BootID)
}

func validConversation(ref agentbackend.ConversationRef) bool {
	workspace := ref.Session.Workspace
	return workspace != "/" && filepath.IsAbs(workspace) && filepath.Clean(workspace) == workspace &&
		ref.Backend == "snajpagent" && ref.Member == "lead" && len(ref.Session.Slug) <= 256 &&
		session.ValidSlug(ref.Session.Slug) && lowerHex(ref.Session.Incarnation, 64) &&
		lowerHex(ref.Incarnation, 64)
}

func validBootID(id string) bool {
	return len(id) == 36 && id[8] == '-' && id[13] == '-' && id[18] == '-' && id[23] == '-' &&
		lowerHex(strings.ReplaceAll(id, "-", ""), 32)
}

func lowerHex(value string, length int) bool {
	if len(value) != length || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (t Target) native() sessionview.Identity {
	return sessionview.Identity{SessionID: t.Owner.SessionID, InstanceID: t.Owner.InstanceID}
}

func (t Target) observation(state sessionview.State) (Bound, bool) {
	bound := Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	goals := state.ActiveGoals
	return bound, validBound(bound) && goals.Owner == t.native() && goals.TurnID == state.ActiveTurnID &&
		(state.Active == (goals.TurnID != "")) && (goals.TurnID == "" || lowerHex(goals.TurnID, 32)) &&
		goals.GoalSetRevision <= bound.Sequence && goals.ActiveGoalCount <= math.MaxInt64
}

func validBound(b Bound) bool {
	return b.Sequence > 0 && b.Sequence <= math.MaxInt64 && b.End > 0 && b.End <= math.MaxInt64 && lowerHex(b.SHA256, 64)
}

func follows(before, after Bound) bool {
	return validBound(after) && (before == after ||
		(after.Sequence > before.Sequence && after.End > before.End))
}

func (t Terminal) valid(turn string, initial Bound) bool {
	if turn == "" || t.TurnID != turn || t.Sequence <= initial.Sequence ||
		t.Sequence > t.Through.Sequence || !follows(initial, t.Through) {
		return false
	}
	switch t.Kind {
	case TurnCompleted, TurnCompletedSilent, TurnFailed:
		return t.Origin == "" && t.Reason == ""
	case TurnInterrupted:
		return (t.Origin == "user" || t.Origin == "recovery" || t.Origin == "output") &&
			(t.Reason == "cancelled" || t.Reason == "process_lost" || t.Reason == "output_lost" || t.Reason == "session_recovered")
	default:
		return false
	}
}

func (t Terminal) natural() bool { return t.Kind == TurnCompleted || t.Kind == TurnCompletedSilent }

func (i Intent) classifyPause(r sessionview.GoalPauseReceipt) (Stage, Problem) {
	if r.Request != i.pauseRequest() {
		return Issued, ReceiptInvalid
	}
	before := i.Goals.GoalSetRevision
	hasBound := r.Watermark != (Bound{})
	if hasBound {
		if !follows(i.Initial, r.Watermark) || r.PausedCount > r.Watermark.Sequence-i.Initial.Sequence {
			return Issued, ReceiptInvalid
		}
	} else if r.PausedCount != 0 {
		return Issued, ReceiptInvalid
	}
	if r.ActiveGoalCount != 0 || (r.Status != sessionview.Noop && r.Status != sessionview.Committed && r.GoalSetRevision != 0) {
		return Issued, ReceiptInvalid
	}
	switch r.Status {
	case sessionview.Noop:
		if hasBound && i.Goals.ActiveGoalCount == 0 && r.PausedCount == 0 && r.GoalSetRevision == before {
			return Resolved, ""
		}
	case sessionview.Committed:
		if hasBound && r.PausedCount > 0 && r.PausedCount == i.Goals.ActiveGoalCount &&
			r.GoalSetRevision > i.Initial.Sequence && r.GoalSetRevision <= r.Watermark.Sequence &&
			r.PausedCount <= r.GoalSetRevision-i.Initial.Sequence {
			return Resolved, ""
		}
	case sessionview.Pending:
		if !hasBound {
			return Issued, ReceiptPending
		}
	case sessionview.Partial:
		if hasBound && r.PausedCount > 0 && r.PausedCount < i.Goals.ActiveGoalCount {
			return Resolved, PausePartial
		}
	case sessionview.Unknown:
		if r.PausedCount == 0 || r.PausedCount < i.Goals.ActiveGoalCount {
			return Issued, ReceiptUnknown
		}
	case sessionview.Rejected:
		if r.PausedCount == 0 {
			return Resolved, Refused
		}
	}
	return Issued, ReceiptInvalid
}

func (i Intent) classifyCancel(r sessionview.TurnReceipt) (Stage, Problem) {
	if r.Request != i.cancelRequest() || r.Operation != sessionview.TurnCancel || r.RequestID != i.CancelID {
		return Issued, ReceiptInvalid
	}
	if r.Status == sessionview.Committed {
		if r.Event == "turn_cancel_requested" && r.Sequence > i.Cancel.From.Sequence && r.Sequence <= math.MaxInt64 {
			return Resolved, ""
		}
		return Issued, ReceiptInvalid
	}
	if r.Sequence != 0 || r.Event != "" {
		return Issued, ReceiptInvalid
	}
	switch r.Status {
	case sessionview.Pending:
		return Issued, ReceiptPending
	case sessionview.Rejected:
		return Resolved, Refused
	case sessionview.Unknown:
		return Issued, ReceiptUnknown
	default:
		return Issued, ReceiptInvalid
	}
}

func (i Intent) valid() bool {
	if i.Schema != 1 || !i.Target.valid() || !lowerHex(i.OperationID, 32) || !lowerHex(i.PauseID, 32) ||
		!lowerHex(i.CancelID, 32) || i.PauseID == i.CancelID || i.OperationID == i.PauseID || i.OperationID == i.CancelID ||
		!validBound(i.Initial) || i.Goals.Owner != i.Target.native() || i.Goals.GoalSetRevision > i.Initial.Sequence ||
		i.Goals.ActiveGoalCount > math.MaxInt64 || (i.Goals.TurnID != "" && !lowerHex(i.Goals.TurnID, 32)) {
		return false
	}
	if !validStage(i.Pause.Stage, i.Pause.Receipt.Status) || !validStage(i.Cancel.Stage, i.Cancel.Receipt.Status) {
		return false
	}
	if i.Pause.Receipt != (sessionview.GoalPauseReceipt{}) {
		stage, problem := i.classifyPause(i.Pause.Receipt)
		if stage != i.Pause.Stage || problem == ReceiptInvalid || (stage == Resolved && problem != i.Pause.Problem) {
			return false
		}
	}
	if i.Cancel.Stage == Unissued {
		if i.Cancel.From != (Bound{}) || i.Cancel.Receipt != (sessionview.TurnReceipt{}) {
			return false
		}
	} else if !i.pauseComplete() || i.Goals.TurnID == "" || !follows(i.Pause.Receipt.Watermark, i.Cancel.From) {
		return false
	}
	if i.Cancel.Receipt != (sessionview.TurnReceipt{}) {
		stage, problem := i.classifyCancel(i.Cancel.Receipt)
		if stage != i.Cancel.Stage || problem == ReceiptInvalid ||
			(stage == Resolved && problem != "" && problem != i.Cancel.Problem) {
			return false
		}
	}
	if i.Terminal != (Terminal{}) && !i.Terminal.valid(i.Goals.TurnID, i.Initial) {
		return false
	}
	return (i.Conflict == "" || i.Conflict == TurnChanged || i.Conflict == GoalStateChanged) &&
		(i.FinalIdle == (Bound{}) || (i.pauseComplete() && follows(i.latestBound(), i.FinalIdle) &&
			i.FinalIdle.Sequence >= i.Cancel.Receipt.Sequence && (i.Goals.TurnID == "" || i.Terminal.Kind != "") &&
			(i.Conflict == "" || i.Reconcile != "")))
}

func validStage(stage Stage, status sessionview.ReceiptStatus) bool {
	switch stage {
	case Unissued:
		return status == ""
	case Issued:
		return status == "" || status == sessionview.Pending || status == sessionview.Unknown
	case Resolved:
		return status != ""
	default:
		return false
	}
}

func (i Intent) latestBound() Bound {
	latest := i.Initial
	for _, bound := range []Bound{i.Pause.Receipt.Watermark, i.Cancel.From, i.Terminal.Through} {
		if bound.Sequence > latest.Sequence {
			latest = bound
		}
	}
	return latest
}

package sessionview

import (
	"bytes"
	"context"
	"math"
)

const (
	GoalPauseCapability               = "pause_active_goals"
	Noop                ReceiptStatus = "noop"
	Partial             ReceiptStatus = "partial"
)

// ActiveGoals describes the continuation state at one passive observation.
// The revision belongs to this exact owner. An empty TurnID means idle.
type ActiveGoals struct {
	Owner           Identity
	TurnID          string
	GoalSetRevision uint64
	ActiveGoalCount uint64
}

// GoalPauseRequest freezes the owner, turn (empty for idle) and revision
// observed by the caller. Retain the request for passive recovery.
type GoalPauseRequest struct {
	Owner           Identity
	RequestID       string
	TurnID          string
	GoalSetRevision uint64
}

// GoalPauseWatermark locates the native verified journal prefix. The caller
// verifies the advertised bound against retained bytes before reading history.
type GoalPauseWatermark struct {
	Sequence uint64
	End      uint64
	SHA256   string
}

// GoalPauseReceipt reports continuation effects only. A nonzero Watermark
// bounds PausedCount. ActiveGoalCount and GoalSetRevision describe the result
// for Noop and Committed. An Unknown without a bound carries no effect evidence.
type GoalPauseReceipt struct {
	Request         GoalPauseRequest
	Status          ReceiptStatus
	PausedCount     uint64
	Watermark       GoalPauseWatermark
	ActiveGoalCount uint64
	GoalSetRevision uint64
}

// PauseActiveGoals sends one exact pause request through the bound controller.
// The owner compares the observation at admission. Use passive lookup after
// a lost response. Every new dispatch requires an independently admitted intent.
func (c *Client) PauseActiveGoals(ctx context.Context, controller Controller, target GoalPauseRequest) (GoalPauseReceipt, error) {
	unknown := GoalPauseReceipt{Request: target, Status: Unknown}
	if err := c.checkGoalPause(target); err != nil {
		return unknown, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	if err := c.checkController(controller, GoalPauseCapability); err != nil {
		return unknown, err
	}
	if c.pendingID != "" {
		return unknown, ErrPendingReceipt
	}
	var turn any
	if target.TurnID != "" {
		turn = target.TurnID
	}
	request := map[string]any{
		"type": GoalPauseCapability, "id": target.RequestID, "generation": c.generation,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"turn_id": turn, "goal_set_revision": target.GoalSetRevision,
	}
	if err := c.send(ctx, request); err != nil {
		return unknown, err
	}
	reply, err := c.expect(ctx, "result", target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeGoalPauseReceipt(reply, target, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingPause = target.RequestID, target
	}
	return receipt, nil
}

// AwaitGoalPauseReceipt reads the terminal receipt for a pause positively
// queued on this connection. The original owner and expectation must match.
func (c *Client) AwaitGoalPauseReceipt(ctx context.Context, target GoalPauseRequest) (GoalPauseReceipt, error) {
	unknown := GoalPauseReceipt{Request: target, Status: Unknown}
	if err := c.checkGoalPause(target); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingPause != target {
		return unknown, ErrInvalidInput
	}
	if c.terminalPause.Status == "" {
		stop, err := c.startIO(ctx, true)
		if err != nil {
			return unknown, err
		}
		defer stop()
		reply, err := c.expect(ctx, "result", target.RequestID)
		if err != nil {
			return unknown, err
		}
		if err := c.retainTerminal(reply); err != nil {
			return unknown, c.fail(ctx, err)
		}
	}
	receipt := c.terminalPause
	c.pendingID, c.pendingPause, c.terminalPause = "", GoalPauseRequest{}, GoalPauseReceipt{}
	return receipt, nil
}

// LookupGoalPauseReceipt queries only the original ID on the original owner.
// Pending stays pending. A lookup miss or changed owner leaves effects unknown.
func (c *Client) LookupGoalPauseReceipt(ctx context.Context, target GoalPauseRequest) (GoalPauseReceipt, error) {
	unknown := GoalPauseReceipt{Request: target, Status: Unknown}
	if err := c.checkGoalPause(target); err != nil {
		return unknown, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	reply, err := c.lookupResult(ctx, target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeGoalPauseReceipt(reply, target, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func (c *Client) checkGoalPause(target GoalPauseRequest) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !c.Supports(GoalPauseCapability) {
		return ErrUnsupported
	}
	if !lowerHex(target.RequestID, 32) || (target.TurnID != "" && !lowerHex(target.TurnID, 32)) ||
		target.GoalSetRevision > math.MaxInt64 {
		return ErrInvalidInput
	}
	return nil
}

func decodeGoalPauseReceipt(reply message, target GoalPauseRequest, lookup bool) (GoalPauseReceipt, error) {
	var id string
	receipt := GoalPauseReceipt{Request: target}
	if !reply.read("id", &id) || id != target.RequestID || !reply.read("status", &receipt.Status) {
		return GoalPauseReceipt{}, protocolField("goal pause receipt identity")
	}
	if receipt.Status == Unknown && lookup && len(reply) == 3 {
		return receipt, nil
	}
	var operation string
	if !reply.read("operation", &operation) || operation != GoalPauseCapability ||
		!matchesGoalPause(reply["expected"], target) {
		return GoalPauseReceipt{}, protocolField("goal pause receipt expectation")
	}
	if receipt.Status == Pending {
		if len(reply) != 5 {
			return GoalPauseReceipt{}, ErrProtocol
		}
		return receipt, nil
	}
	var draftCleared uint64
	if !reply.read("draft_cleared", &draftCleared) || draftCleared != 0 {
		return GoalPauseReceipt{}, protocolField("goal pause draft")
	}
	// Native generic refusal and fallback unknown carry no journal witness.
	if receipt.Status == Rejected || receipt.Status == Unknown {
		var seq uint64
		var reason string
		if len(reply) == 8 && reply.read("seq", &seq) && seq == 0 &&
			reply.read("event", &reason) && reason != "" {
			return receipt, nil
		}
	}
	if err := readGoalPausePrefix(reply, &receipt); err != nil {
		return GoalPauseReceipt{}, err
	}
	return receipt, nil
}

func matchesGoalPause(raw []byte, target GoalPauseRequest) bool {
	inner, err := decodeObject(raw)
	var owner Identity
	var revision uint64
	if err != nil || len(inner) != 4 ||
		!inner.read("session", &owner.SessionID) || !inner.read("instance", &owner.InstanceID) ||
		owner != target.Owner || !inner.read("goal_set_revision", &revision) || revision != target.GoalSetRevision {
		return false
	}
	if target.TurnID == "" {
		return bytes.Equal(inner["turn_id"], []byte("null"))
	}
	var turn string
	return inner.read("turn_id", &turn) && turn == target.TurnID
}

func readGoalPausePrefix(reply message, receipt *GoalPauseReceipt) error {
	bound, err := decodeObject(reply["watermark"])
	w := &receipt.Watermark
	before := receipt.Request.GoalSetRevision
	if err != nil || len(bound) != 3 || !bound.read("seq", &w.Sequence) ||
		!bound.read("end", &w.End) || !bound.read("sha256", &w.SHA256) ||
		!validJournalBoundary(w.Sequence, w.End, w.SHA256) || w.Sequence == 0 || w.Sequence < before ||
		!reply.read("paused_count", &receipt.PausedCount) || receipt.PausedCount > w.Sequence-before {
		return protocolField("goal pause verified prefix")
	}
	fields := 8
	if reply["detail"] != nil {
		var detail string
		if !reply.read("detail", &detail) || detail == "" {
			return protocolField("goal pause detail")
		}
		fields++
	}
	switch receipt.Status {
	case Noop, Committed:
		fields += 2
		if !reply.read("active_goal_count", &receipt.ActiveGoalCount) || receipt.ActiveGoalCount != 0 ||
			!reply.read("goal_set_revision", &receipt.GoalSetRevision) ||
			receipt.GoalSetRevision < before || receipt.GoalSetRevision > w.Sequence ||
			receipt.PausedCount > receipt.GoalSetRevision-before ||
			(receipt.Status == Noop && (receipt.PausedCount != 0 || receipt.GoalSetRevision != before)) ||
			(receipt.Status == Committed && receipt.PausedCount == 0) {
			return protocolField("goal pause resulting state")
		}
	case Partial:
		if receipt.PausedCount == 0 {
			return protocolField("goal pause partial prefix")
		}
	case Unknown:
	case Rejected:
		if receipt.PausedCount != 0 {
			return protocolField("goal pause rejected prefix")
		}
	default:
		return ErrProtocol
	}
	if len(reply) != fields {
		return ErrProtocol
	}
	return nil
}

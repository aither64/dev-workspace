package sessionview

import (
	"context"
	"math"
	"unicode/utf8"
)

type QueueMutationAction string

const (
	QueueEdit     QueueMutationAction = "edit"
	QueueWithdraw QueueMutationAction = "withdraw"
)

func (a QueueMutationAction) event() string {
	if a == QueueEdit {
		return "future_turn_edited"
	}
	return "future_turn_cancelled"
}

// QueueMutationRequest freezes one exact native edit or withdrawal, including
// the original controller generation and both queue sequences.
type QueueMutationRequest struct {
	Owner      Identity
	RequestID  string
	Generation uint64
	Action     QueueMutationAction
	Target     QueueTarget
	TextSHA256 string
}

func NewQueueMutationRequest(owner Identity, id string, generation uint64, action QueueMutationAction, target QueueTarget, text string) (QueueMutationRequest, error) {
	req := QueueMutationRequest{Owner: owner, RequestID: id, Generation: generation, Action: action, Target: target}
	if action == QueueEdit {
		if !queueTextValid(text) {
			return QueueMutationRequest{}, ErrInvalidInput
		}
		req.TextSHA256 = directTextDigest(text)
	} else if text != "" {
		return QueueMutationRequest{}, ErrInvalidInput
	}
	if !req.valid() {
		return QueueMutationRequest{}, ErrInvalidInput
	}
	return req, nil
}

func (r QueueMutationRequest) valid() bool {
	return lowerHex(r.Owner.SessionID, 32) && lowerHex(r.Owner.InstanceID, 32) &&
		lowerHex(r.RequestID, 32) && r.Generation > 0 && r.Generation <= math.MaxInt64 && r.Target.valid() &&
		(r.Action == QueueEdit && lowerHex(r.TextSHA256, 64) || r.Action == QueueWithdraw && r.TextSHA256 == "")
}

type QueueMutationReceipt struct {
	Request  QueueMutationRequest
	Status   ReceiptStatus
	Scoped   bool
	Sequence uint64
	Event    string
	Detail   string
}

func (r QueueMutationReceipt) ScopedFor(target QueueMutationRequest) bool {
	if !r.Scoped || r.Request != target {
		return false
	}
	switch r.Status {
	case Pending:
		return r.Sequence == 0 && r.Event == "" && r.Detail == ""
	case Committed:
		return r.Sequence > 0 && r.Sequence <= math.MaxInt64 && r.Event == target.Action.event() && r.Detail == ""
	case Rejected, Unknown:
		return r.Sequence == 0 && r.Event == "" && len(r.Detail) <= maxDirectDetailBytes && utf8.ValidString(r.Detail)
	default:
		return false
	}
}

func (c *Client) checkQueueMutation(target QueueMutationRequest) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !c.Supports(QueueMutateCapability) || !c.Supports("receipts") {
		return ErrUnsupported
	}
	if !target.valid() {
		return ErrInvalidInput
	}
	return nil
}

// MutateQueue submits exactly one action; it never falls back to terminal
// commands or uses a current queue ordinal.
func (c *Client) MutateQueue(ctx context.Context, controller Controller, target QueueMutationRequest, text string) (QueueMutationReceipt, error) {
	if err := c.checkQueueMutation(target); err != nil {
		return QueueMutationReceipt{}, err
	}
	if target.Action == QueueEdit && (!queueTextValid(text) || directTextDigest(text) != target.TextSHA256) ||
		target.Action == QueueWithdraw && text != "" {
		return QueueMutationReceipt{}, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return QueueMutationReceipt{}, err
	}
	defer done()
	if err := c.checkController(controller, QueueMutateCapability); err != nil {
		return QueueMutationReceipt{}, err
	}
	if controller.Generation != target.Generation {
		return QueueMutationReceipt{}, ErrStaleController
	}
	if c.pendingID != "" {
		return QueueMutationReceipt{}, ErrPendingReceipt
	}
	unknown := QueueMutationReceipt{Request: target, Status: Unknown}
	request := map[string]any{"type": QueueMutateCapability, "id": target.RequestID, "generation": target.Generation,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID, "action": target.Action,
		"queue_id": target.Target.QueueID, "queue_seq": target.Target.QueueSeq, "text_seq": target.Target.TextSeq}
	if target.Action == QueueEdit {
		request["text"] = text
	}
	reply, err := c.sendSubmission(ctx, request, target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeQueueMutationReceipt(reply, target, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingQueue = target.RequestID, target
	}
	return receipt, nil
}

// AwaitQueueMutationReceipt uses only the original connection and exact
// Pending expectation. A lost connection requires passive lookup.
func (c *Client) AwaitQueueMutationReceipt(ctx context.Context, target QueueMutationRequest) (QueueMutationReceipt, error) {
	unknown := QueueMutationReceipt{Request: target, Status: Unknown}
	if err := c.checkQueueMutation(target); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingQueue != target {
		return unknown, ErrInvalidInput
	}
	if c.terminalQueue.Status == "" {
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
	receipt := c.terminalQueue
	c.pendingID, c.pendingQueue, c.terminalQueue = "", QueueMutationRequest{}, QueueMutationReceipt{}
	return receipt, nil
}

func (c *Client) LookupQueueMutationReceipt(ctx context.Context, target QueueMutationRequest) (QueueMutationReceipt, error) {
	unknown := QueueMutationReceipt{Request: target, Status: Unknown}
	if err := c.checkQueueMutation(target); err != nil {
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
	receipt, err := decodeQueueMutationReceipt(reply, target, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func decodeQueueMutationReceipt(reply message, target QueueMutationRequest, lookup bool) (QueueMutationReceipt, error) {
	receipt := QueueMutationReceipt{Request: target}
	var kind, id string
	if !reply.read("type", &kind) || kind != "result" || !reply.read("id", &id) ||
		id != target.RequestID || !reply.read("status", &receipt.Status) {
		return QueueMutationReceipt{}, protocolField("queue mutation identity")
	}
	if lookup && receipt.Status == Unknown && len(reply) == 3 {
		return receipt, nil
	}
	var operation string
	if !reply.read("operation", &operation) || operation != QueueMutateCapability ||
		!matchesQueueMutationExpectation(reply["expected"], target) {
		return QueueMutationReceipt{}, protocolField("queue mutation expectation")
	}
	receipt.Scoped = true
	if receipt.Status == Pending {
		if len(reply) != 5 {
			return QueueMutationReceipt{}, ErrProtocol
		}
		return receipt, nil
	}
	var event string
	var draftCleared uint64
	if len(reply) != 8 || !reply.read("seq", &receipt.Sequence) || !reply.read("event", &event) ||
		!reply.read("draft_cleared", &draftCleared) || draftCleared != 0 {
		return QueueMutationReceipt{}, protocolField("queue mutation settlement")
	}
	if receipt.Status == Committed {
		receipt.Event = event
	} else {
		receipt.Detail = event
	}
	if !receipt.ScopedFor(target) {
		return QueueMutationReceipt{}, protocolField("queue mutation proof")
	}
	return receipt, nil
}

func matchesQueueMutationExpectation(raw []byte, target QueueMutationRequest) bool {
	fields, err := decodeObject(raw)
	if err != nil {
		return false
	}
	var actual QueueMutationRequest
	entry, valid := decodeQueueTarget(fields)
	if !valid {
		return false
	}
	actual.RequestID, actual.Target = target.RequestID, entry
	wantCount := 7
	if target.Action == QueueEdit {
		wantCount++
		if !fields.read("text_sha256", &actual.TextSHA256) {
			return false
		}
	}
	return len(fields) == wantCount && fields.read("session", &actual.Owner.SessionID) &&
		fields.read("instance", &actual.Owner.InstanceID) && fields.read("generation", &actual.Generation) &&
		fields.read("action", &actual.Action) && actual == target
}

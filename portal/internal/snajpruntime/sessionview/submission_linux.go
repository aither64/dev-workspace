package sessionview

import (
	"context"
	"encoding/json"
	"math"
)

type ReceiptStatus string

const (
	Pending   ReceiptStatus = "pending"
	Prepared  ReceiptStatus = "prepared"
	Committed ReceiptStatus = "committed"
	Rejected  ReceiptStatus = "rejected"
	Discarded ReceiptStatus = "discarded"
	Unknown   ReceiptStatus = "unknown"
)

// Receipt reports native input admission. Only a Committed receipt establishes
// the journal event and sequence. A committed turn may still be running.
type Receipt struct {
	RequestID string
	Status    ReceiptStatus
	Sequence  uint64
	Event     string
}

// Submit sends one plain rollout submission with the caller's exact ID. It
// sends neither a route nor a draft revision, preserving the shared CLI draft.
func (c *Client) Submit(ctx context.Context, controller Controller, id, text string) (Receipt, error) {
	return c.submit(ctx, controller, "submit", id, text, nil)
}

// SubmitPrivate sends one managed initial input with the upload owner's
// exact projection. It never falls back to an unannotated Submit.
func (c *Client) SubmitPrivate(ctx context.Context, controller Controller, id, text string, private PrivateInput) (Receipt, error) {
	if !validInput(id, text) {
		return Receipt{}, ErrInvalidInput
	}
	if _, err := private.Digest(text); err != nil {
		return Receipt{}, err
	}
	return c.submitAdmission(ctx, controller, "submit", id, turnExpectation{}, map[string]any{
		"text": text, "private_input": private,
	}, nil)
}

// Queue submits one future rollout input with the caller's exact ID.
func (c *Client) Queue(ctx context.Context, controller Controller, id, text string) (Receipt, error) {
	return c.QueueWithFrameCheck(ctx, controller, id, text, nil)
}

// QueueWithFrameCheck calls the issuer's gate only after local admission and
// immediately before the adapter may send its first input frame.
func (c *Client) QueueWithFrameCheck(ctx context.Context, controller Controller, id, text string, beforeFrame func(context.Context) error) (Receipt, error) {
	return c.submit(ctx, controller, "queue", id, text, beforeFrame)
}

func (c *Client) submit(ctx context.Context, controller Controller, operation, id, text string, beforeFrame func(context.Context) error) (Receipt, error) {
	if !validInput(id, text) {
		return Receipt{}, ErrInvalidInput
	}
	return c.submitAdmission(ctx, controller, operation, id, turnExpectation{}, map[string]any{"text": text}, beforeFrame)
}

func (c *Client) submitAdmission(ctx context.Context, controller Controller, operation, id string, turn turnExpectation, request map[string]any, beforeFrame func(context.Context) error) (Receipt, error) {
	done, err := c.begin(ctx, true)
	if err != nil {
		return Receipt{}, err
	}
	defer done()
	if err := c.checkController(controller, operation); err != nil {
		return Receipt{}, err
	}
	if c.pendingID != "" {
		return Receipt{}, ErrPendingReceipt
	}
	unknown := Receipt{RequestID: id, Status: Unknown}
	request["type"], request["generation"], request["id"] = operation, c.generation, id
	if beforeFrame != nil {
		if err := beforeFrame(ctx); err != nil {
			return unknown, err
		}
	}
	reply, err := c.sendSubmission(ctx, request, id)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeReceipt(reply, id, turn, false)
	if err != nil || (receipt.Status == Unknown && turn == (turnExpectation{})) {
		return unknown, c.fail(ctx, ErrProtocol)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingTurn = id, turn
	}
	return receipt, nil
}

func (c *Client) sendSubmission(ctx context.Context, request map[string]any, id string) (message, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if len(data) <= maxFramePayload-fragmentHeaderSize {
		if err := writeMessage(c.conn, data); err != nil {
			return nil, c.fail(ctx, err)
		}
		return c.expect(ctx, "result", id)
	}
	// The native peer finishes publishing a state before reading more input.
	// Drain state while a multi-frame input can be writing past socket capacity.
	written := make(chan error, 1)
	go func() {
		err := writeMessage(c.conn, data)
		if err != nil {
			err = c.fail(ctx, err)
		}
		written <- err
	}()
	reply, err := c.expect(ctx, "result", id)
	if writeErr := <-written; writeErr != nil {
		return nil, writeErr
	}
	return reply, err
}

// AwaitReceipt receives the terminal result of a submission positively queued
// on this connection. After a lost connection, use lookup with the original ID.
func (c *Client) AwaitReceipt(ctx context.Context, id string) (Receipt, error) {
	if !lowerHex(id, 32) {
		return Receipt{}, ErrInvalidInput
	}
	return c.awaitReceipt(ctx, id, turnExpectation{})
}

func (c *Client) awaitReceipt(ctx context.Context, id string, turn turnExpectation) (Receipt, error) {
	unknown := Receipt{RequestID: id, Status: Unknown}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingID != id || c.pendingTurn != turn || c.pendingPause.RequestID != "" ||
		c.pendingSelect.RequestID != "" || c.pendingDirect.RequestID != "" || c.pendingShutdown.RequestID != "" ||
		c.pendingGoal.RequestID != "" || c.pendingQueue.RequestID != "" {
		return unknown, ErrInvalidInput
	}
	if c.terminal.Status == "" {
		stop, err := c.startIO(ctx, true)
		if err != nil {
			return unknown, err
		}
		defer stop()
		reply, err := c.expect(ctx, "result", id)
		if err != nil {
			return unknown, err
		}
		if err := c.retainTerminal(reply); err != nil {
			return unknown, c.fail(ctx, err)
		}
	}
	receipt := c.terminal
	c.pendingID, c.pendingTurn, c.terminal = "", turnExpectation{}, Receipt{}
	return receipt, nil
}

// LookupReceipt queries the original ID without sending input or taking a
// controller. An Unknown reply cannot establish that the input was never sent.
func (c *Client) LookupReceipt(ctx context.Context, id string) (Receipt, error) {
	if !lowerHex(id, 32) {
		return Receipt{}, ErrInvalidInput
	}
	return c.lookupReceipt(ctx, id, turnExpectation{})
}

func (c *Client) lookupReceipt(ctx context.Context, id string, turn turnExpectation) (Receipt, error) {
	unknown := Receipt{RequestID: id, Status: Unknown}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	if turn.operation != "" && !c.Supports(string(turn.operation)) {
		return unknown, ErrUnsupported
	}
	reply, err := c.lookupResult(ctx, id)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeReceipt(reply, id, turn, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

// lookupResult runs with the client operation lock and request deadline held.
func (c *Client) lookupResult(ctx context.Context, id string) (message, error) {
	if !c.Supports("receipts") {
		return nil, ErrUnsupported
	}
	if c.pendingID != "" {
		return nil, ErrPendingReceipt
	}
	if err := c.send(ctx, map[string]any{"type": "receipt", "id": id}); err != nil {
		return nil, err
	}
	return c.expect(ctx, "result", id)
}

func (c *Client) retainTerminal(reply message) error {
	if c.pendingID == "" || c.terminal.Status != "" {
		return ErrProtocol
	}
	if c.pendingGoal.RequestID != "" {
		if c.terminalGoal.Status != "" {
			return ErrProtocol
		}
		receipt, err := c.decodeGoalReceipt(reply, c.pendingGoal, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalGoal = receipt
		return nil
	}
	if c.pendingQueue.RequestID != "" {
		if c.terminalQueue.Status != "" {
			return ErrProtocol
		}
		receipt, err := decodeQueueMutationReceipt(reply, c.pendingQueue, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalQueue = receipt
		return nil
	}
	if c.pendingPause.RequestID != "" {
		if c.terminalPause.Status != "" {
			return ErrProtocol
		}
		receipt, err := decodeGoalPauseReceipt(reply, c.pendingPause, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalPause = receipt
		return nil
	}
	if c.pendingSelect.RequestID != "" {
		if c.terminalSelect.Status != "" {
			return ErrProtocol
		}
		receipt, err := decodeSelectPrimaryReceipt(reply, c.pendingSelect, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalSelect = receipt
		return nil
	}
	if c.pendingDirect.RequestID != "" {
		if c.terminalDirect.Status != "" {
			return ErrProtocol
		}
		receipt, err := decodeDirectReceipt(reply, c.pendingDirect, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalDirect = receipt
		return nil
	}
	if c.pendingShutdown.RequestID != "" {
		if c.terminalShutdown.Status != "" {
			return ErrProtocol
		}
		receipt, err := decodePrepareShutdownReceipt(reply, c.pendingShutdown, false)
		if err != nil || receipt.Status == Pending {
			return ErrProtocol
		}
		c.terminalShutdown = receipt
		return nil
	}
	receipt, err := decodeReceipt(reply, c.pendingID, c.pendingTurn, false)
	if err != nil || (receipt.Status == Unknown && c.pendingTurn == (turnExpectation{})) || receipt.Status == Pending {
		return ErrProtocol
	}
	c.terminal = receipt
	return nil
}

func decodeReceipt(reply message, id string, turn turnExpectation, lookup bool) (Receipt, error) {
	var receipt Receipt
	if !reply.read("id", &receipt.RequestID) || receipt.RequestID != id || !lowerHex(id, 32) ||
		!reply.read("status", &receipt.Status) {
		return Receipt{}, protocolField("receipt identity")
	}
	exact := turn.operation != ""
	basicFields := 3
	if exact {
		if receipt.Status == Unknown && lookup && len(reply) == basicFields {
			// A passive miss has the original bare shape. It proves no
			// exact identity beyond the ID on this owner's connection.
			return receipt, nil
		}
		var echoedTurn string
		if !reply.read("turn_id", &echoedTurn) || echoedTurn != turn.id {
			return Receipt{}, protocolField("receipt turn")
		}
		basicFields++
	}
	if receipt.Status == Pending || (receipt.Status == Unknown && !exact) {
		if len(reply) != basicFields {
			return Receipt{}, ErrProtocol
		}
		return receipt, nil
	}
	switch receipt.Status {
	case Committed, Discarded, Rejected, Unknown:
		var sequence, draftCleared uint64
		var event string
		if len(reply) != basicFields+3 || !reply.read("seq", &sequence) || sequence > math.MaxInt64 ||
			!reply.read("event", &event) || !reply.read("draft_cleared", &draftCleared) || draftCleared > math.MaxInt64 {
			return Receipt{}, ErrProtocol
		}
		if exact && (draftCleared != 0 || receipt.Status == Discarded ||
			(receipt.Status == Committed && event != turn.operation.witness()) ||
			(receipt.Status != Committed && sequence != 0)) {
			return Receipt{}, protocolField("exact turn admission")
		}
		if receipt.Status == Committed {
			if sequence == 0 || !journalEventName(event) {
				return Receipt{}, ErrProtocol
			}
			receipt.Sequence, receipt.Event = sequence, event
		}
	default:
		return Receipt{}, ErrProtocol
	}
	return receipt, nil
}

func journalEventName(event string) bool {
	if event == "" {
		return false
	}
	for i := range len(event) {
		if ch := event[i]; !(ch >= 'a' && ch <= 'z') && !(ch >= '0' && ch <= '9') && ch != '_' {
			return false
		}
	}
	return true
}

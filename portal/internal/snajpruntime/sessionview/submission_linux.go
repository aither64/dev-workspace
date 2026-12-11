package sessionview

import (
	"context"
	"encoding/json"
	"math"
)

type ReceiptStatus string

const (
	Pending   ReceiptStatus = "pending"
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
	return c.submit(ctx, controller, "submit", id, text)
}

// Queue submits one future rollout input with the caller's exact ID.
func (c *Client) Queue(ctx context.Context, controller Controller, id, text string) (Receipt, error) {
	return c.submit(ctx, controller, "queue", id, text)
}

func (c *Client) submit(ctx context.Context, controller Controller, operation, id, text string) (Receipt, error) {
	if !validInput(id, text) {
		return Receipt{}, ErrInvalidInput
	}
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
	reply, err := c.sendSubmission(ctx, operation, id, text)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeReceipt(reply, id)
	if err != nil || receipt.Status == Unknown {
		return unknown, c.fail(ctx, ErrProtocol)
	}
	if receipt.Status == Pending {
		c.pendingID = id
	}
	return receipt, nil
}

func (c *Client) sendSubmission(ctx context.Context, operation, id, text string) (message, error) {
	data, err := json.Marshal(map[string]any{"type": operation, "generation": c.generation, "id": id, "text": text})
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
	unknown := Receipt{RequestID: id, Status: Unknown}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingID != id {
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
	c.pendingID, c.terminal = "", Receipt{}
	return receipt, nil
}

// LookupReceipt queries the original ID without sending input or taking a
// controller. An Unknown reply cannot establish that the input was never sent.
func (c *Client) LookupReceipt(ctx context.Context, id string) (Receipt, error) {
	if !lowerHex(id, 32) {
		return Receipt{}, ErrInvalidInput
	}
	unknown := Receipt{RequestID: id, Status: Unknown}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	if !c.Supports("receipts") {
		return unknown, ErrUnsupported
	}
	if c.pendingID != "" {
		return unknown, ErrPendingReceipt
	}
	if err := c.send(ctx, map[string]any{"type": "receipt", "id": id}); err != nil {
		return unknown, err
	}
	reply, err := c.expect(ctx, "result", id)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeReceipt(reply, id)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func (c *Client) retainTerminal(reply message) error {
	if c.pendingID == "" || c.terminal.Status != "" {
		return ErrProtocol
	}
	receipt, err := decodeReceipt(reply, c.pendingID)
	if err != nil || receipt.Status == Unknown || receipt.Status == Pending {
		return ErrProtocol
	}
	c.terminal = receipt
	return nil
}

func decodeReceipt(reply message, id string) (Receipt, error) {
	var receipt Receipt
	if !reply.read("id", &receipt.RequestID) || receipt.RequestID != id || !lowerHex(id, 32) ||
		!reply.read("status", &receipt.Status) {
		return Receipt{}, protocolField("receipt identity")
	}
	switch receipt.Status {
	case Pending, Unknown:
		if len(reply) != 3 {
			return Receipt{}, ErrProtocol
		}
	case Committed, Discarded, Rejected:
		var sequence, draftCleared uint64
		var event string
		if len(reply) != 6 || !reply.read("seq", &sequence) || sequence > math.MaxInt64 ||
			!reply.read("event", &event) || !reply.read("draft_cleared", &draftCleared) || draftCleared > math.MaxInt64 {
			return Receipt{}, ErrProtocol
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

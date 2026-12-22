package sessionview

import (
	"context"
	"strings"
)

// TurnOperation identifies the original exact-turn operation for receipt
// validation. Both operations address the rollout.
type TurnOperation string

const (
	TurnSteer     TurnOperation = "steer"
	TurnCancel    TurnOperation = "cancel_turn"
	maxSteerBytes               = 256 << 10 // Native SNAG_MAX_STEERING_TEXT.
)

func (op TurnOperation) witness() string {
	switch op {
	case TurnSteer:
		return "steering_added"
	case TurnCancel:
		return "turn_cancel_requested"
	default:
		return ""
	}
}

// TurnRequest binds one caller-assigned request ID and target turn to the
// admitted owner. The caller retains the original operation and text for
// one-shot dispatch and never reuses or resubmits an uncertain request.
type TurnRequest struct {
	Owner     Identity
	RequestID string
	TurnID    string
}

type turnExpectation struct {
	id        string
	operation TurnOperation
}

// TurnReceipt carries the exact request and its admission evidence. For an
// unknown result the identity identifies the request being reconciled.
// A committed cancellation records intent. Interruption and goal pause
// require separate evidence.
type TurnReceipt struct {
	Request   TurnRequest
	Operation TurnOperation
	Receipt
}

// Steer sends text to the exact active turn using the bound controller. The
// native owner compares the turn at admission, regardless of cached state.
func (c *Client) Steer(ctx context.Context, controller Controller, target TurnRequest, text string) (TurnReceipt, error) {
	return c.SteerWithFrameCheck(ctx, controller, target, text, nil)
}

// SteerWithFrameCheck applies the issuer's gate immediately before possible
// input on the exact native turn, after the adapter's local checks.
func (c *Client) SteerWithFrameCheck(ctx context.Context, controller Controller, target TurnRequest, text string, beforeFrame func(context.Context) error) (TurnReceipt, error) {
	if !validInput(target.RequestID, text) || len(text) > maxSteerBytes || strings.Trim(text, " \t\r\n") == "" ||
		(strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "//")) {
		return TurnReceipt{}, ErrInvalidInput
	}
	return c.submitTurn(ctx, controller, target, TurnSteer, map[string]any{"turn_id": target.TurnID, "text": text}, beforeFrame)
}

// CancelTurn requests cancellation intent for the exact active turn using
// the bound controller. It does not claim that a turn stopped or pause a goal.
func (c *Client) CancelTurn(ctx context.Context, controller Controller, target TurnRequest) (TurnReceipt, error) {
	return c.submitTurn(ctx, controller, target, TurnCancel, map[string]any{"turn_id": target.TurnID}, nil)
}

func (c *Client) submitTurn(ctx context.Context, controller Controller, target TurnRequest, op TurnOperation, request map[string]any, beforeFrame func(context.Context) error) (TurnReceipt, error) {
	if err := c.checkTurn(target, op); err != nil {
		return TurnReceipt{}, err
	}
	receipt, err := c.submitAdmission(ctx, controller, string(op), target.RequestID, turnExpectation{target.TurnID, op}, request, beforeFrame)
	return TurnReceipt{target, op, receipt}, err
}

// AwaitTurnReceipt reads the terminal outcome of an exact request positively
// queued on this connection. After a loss, inspect the original owner using
// LookupTurnReceipt.
func (c *Client) AwaitTurnReceipt(ctx context.Context, target TurnRequest, op TurnOperation) (TurnReceipt, error) {
	if err := c.checkTurn(target, op); err != nil {
		return TurnReceipt{}, err
	}
	receipt, err := c.awaitReceipt(ctx, target.RequestID, turnExpectation{target.TurnID, op})
	return TurnReceipt{target, op, receipt}, err
}

// LookupTurnReceipt is passive and sends only the original request ID. It
// checks the returned turn and operation's admission event. A missing receipt
// or a changed owner instance leaves the original effect unknown.
func (c *Client) LookupTurnReceipt(ctx context.Context, target TurnRequest, op TurnOperation) (TurnReceipt, error) {
	if err := c.checkTurn(target, op); err != nil {
		return TurnReceipt{target, op, Receipt{RequestID: target.RequestID, Status: Unknown}}, err
	}
	receipt, err := c.lookupReceipt(ctx, target.RequestID, turnExpectation{target.TurnID, op})
	return TurnReceipt{target, op, receipt}, err
}

func (c *Client) checkTurn(target TurnRequest, op TurnOperation) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !lowerHex(target.RequestID, 32) || !lowerHex(target.TurnID, 32) || op.witness() == "" {
		return ErrInvalidInput
	}
	return nil
}

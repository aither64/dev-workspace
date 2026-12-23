package sessionview

import (
	"context"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const PrepareShutdownCapability = "prepare_shutdown"

// PrepareShutdownRequest freezes the one owner, controller and idle binary
// frontier that may be sealed for lifecycle recovery.
type PrepareShutdownRequest struct {
	Owner      Identity
	RequestID  string
	Generation uint64
	Watermark  DirectWatermark
}

func (r PrepareShutdownRequest) valid() bool {
	return lowerHex(r.Owner.SessionID, 32) && lowerHex(r.Owner.InstanceID, 32) &&
		lowerHex(r.RequestID, 32) && r.Generation > 0 && r.Generation <= math.MaxInt64 &&
		r.Watermark.Sequence > 0 && validJournalBoundary(r.Watermark.Sequence, r.Watermark.End, r.Watermark.SHA256)
}

// PrepareShutdownProof is the native terminal proof for the exact sealed
// frontier. AuthRevision is present only for a proved mixed owner.
type PrepareShutdownProof struct {
	Watermark        DirectWatermark
	DirectCovered    bool
	InitialSequence  uint64
	InitialRequestID string
	AuthRevision     string
	Startup          StartupAnchor `json:",omitzero"`
}

func (p PrepareShutdownProof) valid(target PrepareShutdownRequest) bool {
	if p.Watermark != target.Watermark || p.AuthRevision != "" && (!p.DirectCovered || !validAuthRevision(p.AuthRevision)) {
		return false
	}
	if p.Startup != (StartupAnchor{}) {
		// The lifecycle reader matches an uncovered peer to its original
		// mixed launch before accepting retirement.
		return p.Startup.Matches(p.Watermark) && p.InitialSequence == 0 && p.InitialRequestID == ""
	}
	return p.InitialSequence > 0 && p.InitialSequence <= p.Watermark.Sequence && lowerHex(p.InitialRequestID, 32)
}

// PrepareShutdownReceipt distinguishes an attributed Pending, terminal proof,
// terminal refusal and a bare passive miss.
type PrepareShutdownReceipt struct {
	Request PrepareShutdownRequest
	Status  ReceiptStatus
	Scoped  bool
	Proof   PrepareShutdownProof
	Detail  string
}

func (r PrepareShutdownReceipt) ScopedFor(target PrepareShutdownRequest) bool {
	if !r.Scoped || r.Request != target {
		return false
	}
	switch r.Status {
	case Pending:
		return r.Proof == (PrepareShutdownProof{}) && r.Detail == ""
	case Prepared:
		return r.Detail == "" && r.Proof.valid(target)
	case Rejected:
		return r.Proof == (PrepareShutdownProof{}) && len(r.Detail) <= maxDirectDetailBytes && utf8.ValidString(r.Detail)
	default:
		return false
	}
}

// PrepareShutdown asks the exact bound controller to seal one idle frontier.
// A Pending result is not success. After a lost reply callers use only the
// original request with LookupPrepareShutdownReceipt.
func (c *Client) PrepareShutdown(ctx context.Context, controller Controller, target PrepareShutdownRequest) (PrepareShutdownReceipt, error) {
	if err := c.checkPrepareShutdown(target); err != nil {
		return PrepareShutdownReceipt{}, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return PrepareShutdownReceipt{}, err
	}
	defer done()
	if err := c.checkController(controller, PrepareShutdownCapability); err != nil {
		return PrepareShutdownReceipt{}, err
	}
	if controller.Generation != target.Generation {
		return PrepareShutdownReceipt{}, ErrStaleController
	}
	if c.pendingID != "" {
		return PrepareShutdownReceipt{}, ErrPendingReceipt
	}
	state := c.state.State
	if state.Active || state.Sequence != target.Watermark.Sequence || state.End != target.Watermark.End ||
		state.SHA256 != target.Watermark.SHA256 {
		return PrepareShutdownReceipt{}, ErrRefused
	}
	unknown := PrepareShutdownReceipt{Request: target, Status: Unknown}
	reply, err := c.sendSubmission(ctx, map[string]any{
		"type": PrepareShutdownCapability, "generation": target.Generation, "id": target.RequestID,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID, "watermark": target.Watermark,
	}, target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodePrepareShutdownReceipt(reply, target, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingShutdown = target.RequestID, target
	}
	return receipt, nil
}

func (c *Client) AwaitPrepareShutdownReceipt(ctx context.Context, target PrepareShutdownRequest) (PrepareShutdownReceipt, error) {
	unknown := PrepareShutdownReceipt{Request: target, Status: Unknown}
	if err := c.checkPrepareShutdown(target); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingShutdown != target {
		return unknown, ErrInvalidInput
	}
	if c.terminalShutdown.Status == "" {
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
	receipt := c.terminalShutdown
	c.pendingID, c.pendingShutdown, c.terminalShutdown = "", PrepareShutdownRequest{}, PrepareShutdownReceipt{}
	return receipt, nil
}

func (c *Client) LookupPrepareShutdownReceipt(ctx context.Context, target PrepareShutdownRequest) (PrepareShutdownReceipt, error) {
	unknown := PrepareShutdownReceipt{Request: target, Status: Unknown}
	if err := c.checkPrepareShutdown(target); err != nil {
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
	receipt, err := decodePrepareShutdownReceipt(reply, target, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func (c *Client) checkPrepareShutdown(target PrepareShutdownRequest) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !c.Supports(PrepareShutdownCapability) || !c.Supports("receipts") {
		return ErrUnsupported
	}
	if !target.valid() {
		return ErrInvalidInput
	}
	return nil
}

func decodePrepareShutdownReceipt(reply message, target PrepareShutdownRequest, lookup bool) (PrepareShutdownReceipt, error) {
	receipt := PrepareShutdownReceipt{Request: target}
	var kind, id string
	if !reply.read("type", &kind) || kind != "result" || !reply.read("id", &id) || id != target.RequestID ||
		!reply.read("status", &receipt.Status) {
		return PrepareShutdownReceipt{}, protocolField("shutdown preparation identity")
	}
	if lookup && receipt.Status == Unknown && len(reply) == 3 {
		return receipt, nil
	}
	var operation string
	if !reply.read("operation", &operation) || operation != PrepareShutdownCapability ||
		!matchesPrepareShutdownExpectation(reply["expected"], target) {
		return PrepareShutdownReceipt{}, protocolField("shutdown preparation expectation")
	}
	receipt.Scoped = true
	if receipt.Status == Pending {
		if len(reply) != 5 {
			return PrepareShutdownReceipt{}, ErrProtocol
		}
		return receipt, nil
	}
	var draftCleared uint64
	if !reply.read("draft_cleared", &draftCleared) || draftCleared != 0 {
		return PrepareShutdownReceipt{}, protocolField("shutdown preparation draft")
	}
	switch receipt.Status {
	case Prepared:
		fields := 10
		if _, present := reply["startup"]; present {
			fields--
		}
		if _, present := reply["auth_revision"]; present {
			fields++
		}
		if len(reply) != fields || !readPrepareShutdownProof(reply, &receipt.Proof) || !receipt.ScopedFor(target) {
			return PrepareShutdownReceipt{}, protocolField("shutdown preparation proof")
		}
	case Rejected:
		var sequence uint64
		if len(reply) != 8 || !reply.read("seq", &sequence) || sequence != 0 || !reply.read("event", &receipt.Detail) ||
			!receipt.ScopedFor(target) {
			return PrepareShutdownReceipt{}, protocolField("shutdown preparation refusal")
		}
	default:
		return PrepareShutdownReceipt{}, ErrProtocol
	}
	return receipt, nil
}

func matchesPrepareShutdownExpectation(raw []byte, target PrepareShutdownRequest) bool {
	expected, err := decodeObject(raw)
	if err != nil || len(expected) != 4 {
		return false
	}
	var actual PrepareShutdownRequest
	actual.RequestID = target.RequestID
	watermark, err := decodeObject(expected["watermark"])
	return err == nil && len(watermark) == 3 && expected.read("session", &actual.Owner.SessionID) &&
		expected.read("instance", &actual.Owner.InstanceID) && expected.read("generation", &actual.Generation) &&
		watermark.read("seq", &actual.Watermark.Sequence) && watermark.read("end", &actual.Watermark.End) &&
		watermark.read("sha256", &actual.Watermark.SHA256) && actual == target
}

func readPrepareShutdownProof(reply message, proof *PrepareShutdownProof) bool {
	watermark, err := decodeObject(reply["watermark"])
	if err != nil || len(watermark) != 3 || !watermark.read("seq", &proof.Watermark.Sequence) ||
		!watermark.read("end", &proof.Watermark.End) || !watermark.read("sha256", &proof.Watermark.SHA256) ||
		!reply.read("direct_covered", &proof.DirectCovered) {
		return false
	}
	if _, present := reply["auth_revision"]; present && (!reply.read("auth_revision", &proof.AuthRevision) || proof.AuthRevision == "") {
		return false
	}
	if raw, present := reply["startup"]; present {
		if reply["initial_seq"] != nil || reply["initial_request_id"] != nil {
			return false
		}
		anchor, ok := readStartupAnchor(raw)
		proof.Startup = anchor
		return ok
	}
	return reply.read("initial_seq", &proof.InitialSequence) && reply.read("initial_request_id", &proof.InitialRequestID)
}

func validAuthRevision(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 5 || !lowerHex(parts[0], 32) {
		return false
	}
	for i, part := range parts[1:] {
		if part == "" || len(part) > 1 && part[0] == '0' {
			return false
		}
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || i < 2 && n == 0 || i == 3 && n > 999999999 {
			return false
		}
	}
	return true
}

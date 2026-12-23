package sessionview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"syscall"
	"unicode/utf8"
)

const (
	DirectSubmitCapability = "submit_direct"
	maxDirectDetailBytes   = 255
)

// DirectWatermark is the exact idle journal boundary admitted by the caller.
type DirectWatermark struct {
	Sequence uint64 `json:"seq"`
	End      uint64 `json:"end"`
	SHA256   string `json:"sha256"`
}

// DirectRequest freezes the expectation for one direct submission. Keep it
// through passive recovery, including the original controller generation.
type DirectRequest struct {
	Owner                   Identity
	RequestID               string
	Generation              uint64
	Watermark               DirectWatermark
	TextSHA256              string
	ProtectedDirectRevision string
	PrivateInputSHA256      string
}

// NewDirectRequest commits the exact text without retaining it in the witness.
func NewDirectRequest(owner Identity, id string, generation uint64, watermark DirectWatermark, text string,
	protectedDirectRevision ...string) (DirectRequest, error) {
	if !validInput(id, text) || len(protectedDirectRevision) > 1 {
		return DirectRequest{}, ErrInvalidInput
	}
	request := DirectRequest{Owner: owner, RequestID: id, Generation: generation,
		Watermark: watermark, TextSHA256: directTextDigest(text)}
	if len(protectedDirectRevision) == 1 {
		request.ProtectedDirectRevision = protectedDirectRevision[0]
		if !lowerHex(request.ProtectedDirectRevision, 64) {
			return DirectRequest{}, ErrInvalidInput
		}
	}
	if !request.valid() {
		return DirectRequest{}, ErrInvalidInput
	}
	return request, nil
}

func directTextDigest(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}

func (r DirectRequest) valid() bool {
	return lowerHex(r.Owner.SessionID, 32) && lowerHex(r.Owner.InstanceID, 32) &&
		lowerHex(r.RequestID, 32) && r.Generation > 0 && r.Generation <= math.MaxInt64 &&
		r.Watermark.Sequence > 0 && validJournalBoundary(r.Watermark.Sequence, r.Watermark.End, r.Watermark.SHA256) &&
		lowerHex(r.TextSHA256, 64) &&
		(r.ProtectedDirectRevision == "" || lowerHex(r.ProtectedDirectRevision, 64)) &&
		(r.PrivateInputSHA256 == "" || lowerHex(r.PrivateInputSHA256, 64))
}

// DirectReceipt separates an exact scoped observation from a bare unknown
// result. Detail is the owner's diagnostic for a scoped refusal or uncertainty.
type DirectReceipt struct {
	Request  DirectRequest
	Status   ReceiptStatus
	Scoped   bool
	Sequence uint64
	Event    string
	Detail   string
}

// ScopedFor checks the identity and shape of an already observed or retained
// receipt. The caller remains responsible for the provenance of saved evidence.
func (r DirectReceipt) ScopedFor(target DirectRequest) bool {
	if !r.Scoped || r.Request != target {
		return false
	}
	switch r.Status {
	case Pending:
		return r.Sequence == 0 && r.Event == "" && r.Detail == ""
	case Committed:
		// The owner appends the input immediately after the frozen boundary.
		sequence := target.Watermark.Sequence
		return sequence > 0 && sequence < math.MaxInt64 && r.Sequence == sequence+1 &&
			r.Event == "input_received" && r.Detail == ""
	case Rejected, Unknown:
		return r.Sequence == 0 && r.Event == "" && len(r.Detail) <= maxDirectDetailBytes && utf8.ValidString(r.Detail)
	default:
		return false
	}
}

// SubmitDirect sends one plain rollout submission with the exact original
// lease and boundary. The owner checks eligibility at commit. A zero receipt
// with an error means the client did not enter the submission exchange.
func (c *Client) SubmitDirect(ctx context.Context, controller Controller, target DirectRequest, text string) (DirectReceipt, error) {
	return c.submitDirect(ctx, controller, target, text, nil)
}

// SubmitPrivateDirect requires both the full text commitment and the original
// private input commitment before entering the conditional append exchange.
func (c *Client) SubmitPrivateDirect(ctx context.Context, controller Controller, target DirectRequest, text string, private PrivateInput) (DirectReceipt, error) {
	return c.submitDirect(ctx, controller, target, text, &private)
}

func (c *Client) submitDirect(ctx context.Context, controller Controller, target DirectRequest, text string, private *PrivateInput) (DirectReceipt, error) {
	if err := c.checkDirect(target); err != nil {
		return DirectReceipt{}, err
	}
	if !validInput(target.RequestID, text) || directTextDigest(text) != target.TextSHA256 {
		return DirectReceipt{}, ErrInvalidInput
	}
	if private == nil {
		if target.PrivateInputSHA256 != "" {
			return DirectReceipt{}, ErrInvalidInput
		}
	} else if digest, err := private.Digest(text); err != nil || digest != target.PrivateInputSHA256 {
		return DirectReceipt{}, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return DirectReceipt{}, err
	}
	defer done()
	if err := c.checkController(controller, DirectSubmitCapability); err != nil {
		return DirectReceipt{}, err
	}
	if controller.Generation != target.Generation {
		return DirectReceipt{}, ErrStaleController
	}
	if c.pendingID != "" {
		return DirectReceipt{}, ErrPendingReceipt
	}
	if err := ctx.Err(); err != nil {
		return DirectReceipt{}, err
	}
	if target.ProtectedDirectRevision != "" && !c.matchesProtectedDirectOffer(target) {
		return DirectReceipt{}, ErrRefused
	}
	unknown := DirectReceipt{Request: target, Status: Unknown}
	request := map[string]any{
		"type": DirectSubmitCapability, "id": target.RequestID, "generation": target.Generation,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"watermark": target.Watermark, "text": text,
	}
	if target.ProtectedDirectRevision != "" {
		request["protected_direct_revision"] = target.ProtectedDirectRevision
	}
	if private != nil {
		request["private_input"] = *private
	}
	reply, err := c.sendSubmission(ctx, request, target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeDirectReceipt(reply, target, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingDirect = target.RequestID, target
	}
	return receipt, nil
}

func (c *Client) matchesProtectedDirectOffer(target DirectRequest) bool {
	state := c.state.State
	return state.ProtectedDirectRevision == target.ProtectedDirectRevision &&
		state.Sequence == target.Watermark.Sequence && state.End == target.Watermark.End &&
		state.SHA256 == target.Watermark.SHA256
}

// BufferCommittedDirectReceipt tries one receive after the caller has saved
// the exact Pending receipt. Use only on a connection that will now close.
// On a hit AwaitDirectReceipt consumes the buffered proof without socket I/O.
func (c *Client) BufferCommittedDirectReceipt(ctx context.Context, target DirectRequest) bool {
	if target.PrivateInputSHA256 != "" || c.checkDirect(target) != nil || c.lock(ctx) != nil {
		return false
	}
	defer c.mu.Unlock()
	if ctx.Err() != nil || c.pendingDirect != target || c.pendingID != target.RequestID || c.generation != target.Generation {
		return false
	}
	if c.terminalDirect.Status != "" {
		return c.terminalDirect.Status == Committed && c.terminalDirect.ScopedFor(target)
	}
	raw, err := c.conn.SyscallConn()
	if err != nil {
		return false
	}
	var frame [frameHeaderSize + maxFramePayload]byte
	var n int
	var receiveErr error
	if err := raw.Control(func(fd uintptr) {
		n, _, receiveErr = syscall.Recvfrom(int(fd), frame[:], syscall.MSG_DONTWAIT)
	}); err != nil || receiveErr != nil || n <= 0 || ctx.Err() != nil {
		return false
	}
	reply, err := readMessage(bytes.NewReader(frame[:n]))
	var status ReceiptStatus
	return err == nil && reply.read("status", &status) && status == Committed &&
		ctx.Err() == nil && c.retainTerminal(reply) == nil
}

// AwaitDirectReceipt reads the pushed settlement after an observed Pending
// on this connection. The whole original expectation must still match.
func (c *Client) AwaitDirectReceipt(ctx context.Context, target DirectRequest) (DirectReceipt, error) {
	unknown := DirectReceipt{Request: target, Status: Unknown}
	if err := c.checkDirect(target); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingDirect != target {
		return unknown, ErrInvalidInput
	}
	if c.terminalDirect.Status == "" {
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
	receipt := c.terminalDirect
	c.pendingID, c.pendingDirect, c.terminalDirect = "", DirectRequest{}, DirectReceipt{}
	return receipt, nil
}

// LookupDirectReceipt asks the original owner for one request ID. It sends
// neither a controller request nor the input. A bare miss has Scoped false.
func (c *Client) LookupDirectReceipt(ctx context.Context, target DirectRequest) (DirectReceipt, error) {
	unknown := DirectReceipt{Request: target, Status: Unknown}
	if err := c.checkDirect(target); err != nil {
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
	receipt, err := decodeDirectReceipt(reply, target, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func (c *Client) checkDirect(target DirectRequest) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !c.Supports(DirectSubmitCapability) || !c.Supports("receipts") {
		return ErrUnsupported
	}
	if !target.valid() {
		return ErrInvalidInput
	}
	return nil
}

func decodeDirectReceipt(reply message, target DirectRequest, lookup bool) (DirectReceipt, error) {
	receipt := DirectReceipt{Request: target}
	var kind, id string
	if !reply.read("type", &kind) || kind != "result" || !reply.read("id", &id) ||
		id != target.RequestID || !reply.read("status", &receipt.Status) {
		return DirectReceipt{}, protocolField("direct submission identity")
	}
	if lookup && receipt.Status == Unknown && len(reply) == 3 {
		return receipt, nil
	}
	var operation string
	if !reply.read("operation", &operation) || operation != DirectSubmitCapability ||
		!matchesDirectExpectation(reply["expected"], target) {
		return DirectReceipt{}, protocolField("direct submission expectation")
	}
	receipt.Scoped = true
	if receipt.Status == Pending {
		if len(reply) != 5 {
			return DirectReceipt{}, ErrProtocol
		}
		return receipt, nil
	}

	var event string
	var draftCleared uint64
	if len(reply) != 8 || !reply.read("seq", &receipt.Sequence) || !reply.read("event", &event) ||
		!reply.read("draft_cleared", &draftCleared) || draftCleared != 0 {
		return DirectReceipt{}, protocolField("direct submission settlement")
	}
	if receipt.Status == Committed {
		receipt.Event = event
	} else {
		receipt.Detail = event
	}
	if !receipt.ScopedFor(target) {
		return DirectReceipt{}, protocolField("direct submission proof")
	}
	return receipt, nil
}

func matchesDirectExpectation(raw []byte, target DirectRequest) bool {
	expected, err := decodeObject(raw)
	fields := 5
	if target.ProtectedDirectRevision != "" {
		fields++
	}
	if target.PrivateInputSHA256 != "" {
		fields++
	}
	if err != nil || len(expected) != fields {
		return false
	}
	var actual DirectRequest
	actual.RequestID = target.RequestID
	if target.ProtectedDirectRevision != "" &&
		!expected.read("protected_direct_revision", &actual.ProtectedDirectRevision) {
		return false
	}
	if target.PrivateInputSHA256 != "" && !expected.read("private_input_sha256", &actual.PrivateInputSHA256) {
		return false
	}
	watermark, err := decodeObject(expected["watermark"])
	return err == nil && len(watermark) == 3 &&
		expected.read("session", &actual.Owner.SessionID) && expected.read("instance", &actual.Owner.InstanceID) &&
		expected.read("generation", &actual.Generation) && expected.read("text_sha256", &actual.TextSHA256) &&
		watermark.read("seq", &actual.Watermark.Sequence) && watermark.read("end", &actual.Watermark.End) &&
		watermark.read("sha256", &actual.Watermark.SHA256) && actual == target
}

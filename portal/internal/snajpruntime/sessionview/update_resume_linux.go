package sessionview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

const UpdateResumeCapability = "update_resume_v1"

const (
	UpdateResumeHeld     UpdateResumeStatus = "held"
	UpdateResumeJoining  UpdateResumeStatus = "joining"
	UpdateResumeReleased UpdateResumeStatus = "released"
)

type UpdateResumeStatus string

// UpdateResumeTarget binds the one fresh owner to its staged operation and
// original sealed cut. The caller verifies the exact launch and physical
// journal before release, and the protected prefix on subsequent reads.
type UpdateResumeTarget struct {
	Owner       Identity
	OperationID string
	Cut         DirectWatermark
}

func (r UpdateResumeTarget) valid() bool {
	return lowerHex(r.Owner.SessionID, 32) && lowerHex(r.Owner.InstanceID, 32) &&
		lowerHex(r.OperationID, 32) && r.Cut.Sequence > 0 && validJournalBoundary(r.Cut.Sequence, r.Cut.End, r.Cut.SHA256)
}

type UpdateResumeState struct {
	UpdateResumeTarget
	Status UpdateResumeStatus
}

// Matches reports identity and staged-cut equality. The caller authorizes the
// phase and verifies the protected prefix and, during Full join, the Room.
func (s UpdateResumeState) Matches(target UpdateResumeTarget) bool {
	return target.valid() && s.UpdateResumeTarget == target &&
		(s.Status == UpdateResumeHeld || s.Status == UpdateResumeJoining || s.Status == UpdateResumeReleased)
}

func (s UpdateResumeState) follows(prior UpdateResumeState) bool {
	if prior.Status == "" {
		return true
	}
	if !s.Matches(prior.UpdateResumeTarget) {
		return false
	}
	switch prior.Status {
	case UpdateResumeHeld:
		return true
	case UpdateResumeJoining:
		return s.Status == UpdateResumeJoining || s.Status == UpdateResumeReleased
	case UpdateResumeReleased:
		return s.Status == UpdateResumeReleased
	}
	return false
}

func decodeUpdateResumeState(raw []byte, current DirectWatermark) (UpdateResumeState, error) {
	var state UpdateResumeState
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != 3 || !fields.read("operation_id", &state.OperationID) ||
		!lowerHex(state.OperationID, 32) || !fields.read("status", &state.Status) {
		return UpdateResumeState{}, protocolField("update resume state")
	}
	if cut, ok := readUpdateResumeCut(fields["cut"]); ok {
		state.Cut = cut
	} else {
		return UpdateResumeState{}, protocolField("update resume cut")
	}
	switch state.Status {
	case UpdateResumeHeld:
		if current == state.Cut {
			return state, nil
		}
	case UpdateResumeJoining:
		if current.Sequence > state.Cut.Sequence && current.End > state.Cut.End {
			return state, nil
		}
	case UpdateResumeReleased:
		if current == state.Cut || current.Sequence > state.Cut.Sequence && current.End > state.Cut.End {
			return state, nil
		}
	}
	return UpdateResumeState{}, protocolField("update resume boundary")
}

// ReleaseUpdate asks the exact bound controller to consume its staged hold.
// The caller must observe the matching state on this connection. A Full
// caller separately proves the linked joining head and common Room RUN before
// issuing. Reopen the same owner to prove release and the protected prefix,
// including after reply loss. A new eligible connection uses a fresh receipt
// ID because the owner can retain a rejection from a disconnected controller.
// The boolean reports a committed reply to this connection's own release.
// An already released observation is still success with no new receipt.
func (c *Client) ReleaseUpdate(ctx context.Context, controller Controller, target UpdateResumeTarget) (bool, error) {
	if c.identity != target.Owner {
		return false, ErrIdentity
	}
	if !target.valid() {
		return false, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return false, err
	}
	defer done()
	if err := c.checkController(controller, UpdateResumeCapability); err != nil {
		return false, err
	}
	if c.pendingID != "" {
		return false, ErrPendingReceipt
	}
	state := c.state.UpdateResume
	if !state.Matches(target) {
		return false, ErrRefused
	}
	if state.Status == UpdateResumeReleased {
		return false, nil
	}
	if c.updateReleaseIssued {
		return false, ErrInProgress
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false, err
	}
	c.updateReleaseIssued = true
	err = c.releaseUpdate(ctx, target, hex.EncodeToString(nonce[:]))
	return err == nil, err
}

func (c *Client) releaseUpdate(ctx context.Context, target UpdateResumeTarget, receiptID string) error {
	const operation = "release_update"
	if err := c.send(ctx, map[string]any{
		"type": operation, "id": receiptID, "generation": c.generation,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"operation_id": target.OperationID, "cut": target.Cut,
	}); err != nil {
		return err
	}
	for {
		reply, err := c.expect(ctx, "result", receiptID)
		if err != nil {
			return err
		}
		var id, name string
		var status ReceiptStatus
		if !reply.read("id", &id) || id != receiptID ||
			!reply.read("operation", &name) || name != operation || !reply.read("status", &status) ||
			!matchesUpdateReleaseExpected(reply["expected"], target) {
			return c.fail(ctx, protocolField("update release receipt"))
		}
		if status == Pending && len(reply) == 5 {
			continue
		}
		var cleared, seq uint64
		var event string
		if len(reply) != 8 || !reply.read("draft_cleared", &cleared) || cleared != 0 ||
			!reply.read("seq", &seq) || seq != 0 || !reply.read("event", &event) {
			return c.fail(ctx, protocolField("update release result"))
		}
		switch {
		case status == Committed && event == "":
			return nil
		case status == Rejected && event != "" && len(event) <= maxDirectDetailBytes:
			return ErrRefused
		default:
			return c.fail(ctx, protocolField("update release outcome"))
		}
	}
}

func matchesUpdateReleaseExpected(raw []byte, target UpdateResumeTarget) bool {
	fields, err := decodeObject(raw)
	var got UpdateResumeTarget
	if err != nil || len(fields) != 4 ||
		!fields.read("operation_id", &got.OperationID) || !fields.read("session", &got.Owner.SessionID) ||
		!fields.read("instance", &got.Owner.InstanceID) {
		return false
	}
	cut, ok := readUpdateResumeCut(fields["cut"])
	got.Cut = cut
	return ok && got == target
}

func readUpdateResumeCut(raw []byte) (DirectWatermark, bool) {
	var cut DirectWatermark
	fields, err := decodeObject(raw)
	ok := err == nil && len(fields) == 3 && fields.read("seq", &cut.Sequence) &&
		fields.read("end", &cut.End) && fields.read("sha256", &cut.SHA256) && cut.Sequence != 0 &&
		validJournalBoundary(cut.Sequence, cut.End, cut.SHA256)
	return cut, ok
}

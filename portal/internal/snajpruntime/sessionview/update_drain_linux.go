package sessionview

import (
	"bytes"
	"context"
	"math"
)

const (
	UpdateDrainCapability     = "update_drain_v1"
	UpdateInterruptCapability = "update_interrupt_v1"
	UpdateGoalPauseCapability = "update_goal_pause_v1"
)

// UpdateDrain owns the unbound reservation for one operation. Close releases
// it without changing the owner’s policy or adding controller authority.
type UpdateDrain struct {
	client          *Client
	generation      uint64
	operationID     string
	interruptIssued bool
}

// ReserveUpdateDrain uses this dedicated client for the lifetime of the hold.
// The acknowledgement proves a scheduling fence. Read state and receipts on
// a separate passive connection.
func (c *Client) ReserveUpdateDrain(ctx context.Context, operationID string) (*UpdateDrain, error) {
	if !lowerHex(operationID, 32) {
		return nil, ErrInvalidInput
	}
	if !c.Supports(UpdateDrainCapability) || !c.Supports("control") {
		return nil, ErrUnsupported
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return nil, err
	}
	defer done()
	if c.generation != 0 {
		return nil, ErrControllerBusy
	}
	generation, err := c.reserve(ctx)
	if err != nil {
		return nil, c.fail(ctx, err)
	}
	drain := &UpdateDrain{client: c, generation: generation, operationID: operationID}
	if err := drain.confirm(ctx); err != nil {
		return nil, err
	}
	return drain, nil
}

// Check confirms this same reservation on its original connection.
func (d *UpdateDrain) Check(ctx context.Context) error {
	done, err := d.client.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	return d.confirm(ctx)
}

func (d *UpdateDrain) confirm(ctx context.Context) error {
	c := d.client
	if err := c.send(ctx, map[string]any{
		"type": "drain_update", "generation": d.generation, "session": c.identity.SessionID,
		"instance": c.identity.InstanceID, "operation_id": d.operationID,
	}); err != nil {
		return c.fail(ctx, err)
	}
	reply, err := c.expect(ctx, "update_draining", "")
	if err != nil {
		return c.fail(ctx, err)
	}
	var generation uint64
	var owner Identity
	var operationID string
	if len(reply) != 5 || !reply.read("generation", &generation) || generation != d.generation ||
		!reply.read("session", &owner.SessionID) || !reply.read("instance", &owner.InstanceID) || owner != c.identity ||
		!reply.read("operation_id", &operationID) || operationID != d.operationID {
		return c.fail(ctx, protocolField("update drain acknowledgement"))
	}
	if err := ctx.Err(); err != nil {
		return c.fail(ctx, err)
	}
	return nil
}

// SupportsInterrupt reports the capability negotiated on this reservation.
func (d *UpdateDrain) SupportsInterrupt() bool {
	return d.client.Supports(UpdateInterruptCapability)
}

// SupportsGoalPause reports scoped pause proof support on this reservation.
func (d *UpdateDrain) SupportsGoalPause() bool {
	return d.SupportsInterrupt() && d.client.Supports(UpdateGoalPauseCapability)
}

// UpdateGoalPauseProof identifies one committed goal-only pause. The caller
// still must match its original admission and the independently sealed cut.
type UpdateGoalPauseProof struct {
	GoalID           string
	Revision         uint64
	PolicyGeneration uint64
	Sequence         uint64
	Watermark        DirectWatermark
}

// Interrupt requests one exact cutoff under this drain reservation. Its reply
// acknowledges admission only. A caller must separately prove safe closure.
func (d *UpdateDrain) Interrupt(ctx context.Context, turnID string, goalSetRevision uint64) error {
	_, err := d.interrupt(ctx, turnID, goalSetRevision, false)
	return err
}

// InterruptGoal requests the same one-shot cutoff with a scoped proof. A nil
// proof acknowledges admission without proving a goal eligible for Resume.
func (d *UpdateDrain) InterruptGoal(ctx context.Context, goalSetRevision uint64) (*UpdateGoalPauseProof, error) {
	return d.interrupt(ctx, "", goalSetRevision, true)
}

func (d *UpdateDrain) interrupt(ctx context.Context, turnID string, goalSetRevision uint64, goalProof bool) (*UpdateGoalPauseProof, error) {
	c := d.client
	if !d.SupportsInterrupt() || goalProof && !d.SupportsGoalPause() {
		return nil, ErrUnsupported
	}
	if turnID != "" && !lowerHex(turnID, 32) || goalSetRevision > math.MaxInt64 {
		return nil, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return nil, err
	}
	defer done()
	if d.interruptIssued {
		return nil, ErrInProgress
	}
	d.interruptIssued = true
	request := map[string]any{
		"type": "interrupt_update", "generation": d.generation, "session": c.identity.SessionID,
		"instance": c.identity.InstanceID, "operation_id": d.operationID,
		"turn_id": turnID, "goal_set_revision": goalSetRevision,
	}
	fields := 7
	if goalProof {
		request["goal_pause_proof"] = true
		fields++
	}
	if err := c.send(ctx, request); err != nil {
		return nil, err
	}
	reply, err := c.expect(ctx, "update_interrupt_accepted", "")
	if err != nil {
		return nil, err
	}
	var generation, revision uint64
	var owner Identity
	var operationID, turn string
	if len(reply) != fields || !reply.read("generation", &generation) || generation != d.generation ||
		!reply.read("session", &owner.SessionID) || !reply.read("instance", &owner.InstanceID) || owner != c.identity ||
		!reply.read("operation_id", &operationID) || operationID != d.operationID ||
		!reply.read("turn_id", &turn) || turn != turnID ||
		!reply.read("goal_set_revision", &revision) || revision != goalSetRevision {
		return nil, c.fail(ctx, protocolField("update interrupt acknowledgement"))
	}
	if !goalProof || bytes.Equal(reply["goal_pause_proof"], []byte("null")) {
		return nil, ctx.Err()
	}
	proof, ok := readUpdateGoalPauseProof(reply["goal_pause_proof"], revision)
	if !ok {
		return nil, c.fail(ctx, protocolField("update goal pause proof"))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &proof, nil
}

func readUpdateGoalPauseProof(raw []byte, priorSet uint64) (UpdateGoalPauseProof, bool) {
	var proof UpdateGoalPauseProof
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != 5 || !fields.read("goal_id", &proof.GoalID) || !lowerHex(proof.GoalID, 32) ||
		!fields.read("revision", &proof.Revision) || proof.Revision == 0 || proof.Revision > math.MaxInt64 ||
		!fields.read("policy_generation", &proof.PolicyGeneration) || proof.PolicyGeneration == 0 || proof.PolicyGeneration > math.MaxInt64 ||
		!fields.read("seq", &proof.Sequence) || proof.Sequence <= priorSet {
		return UpdateGoalPauseProof{}, false
	}
	cut, ok := readUpdateResumeCut(fields["watermark"])
	proof.Watermark = cut
	return proof, ok && proof.Sequence <= cut.Sequence
}

func (d *UpdateDrain) Close() error { return d.client.Close() }

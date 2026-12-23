package sessionview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	GoalMutateCapability       = "goal_mutate"
	GoalPolicyCapability       = "goal_policy"
	GoalPolicyMarker           = "managed_goal_policy_v1"
	UpdateGoalResumeCapability = "update_goal_resume_v1"
)

type GoalPolicyPhase string

const (
	GoalPolicyHeld      GoalPolicyPhase = "held"
	GoalPolicyInstalled GoalPolicyPhase = "installed"
	GoalPolicyActive    GoalPolicyPhase = "active"
)

// ManagedGoalPolicy describes the live owner-local policy, independently of
// the saved preference or the owner's ability to change primary providers.
type ManagedGoalPolicy struct {
	Selectable bool
	Generation uint64
	Enabled    bool
	Phase      GoalPolicyPhase
}

func (p ManagedGoalPolicy) Present() bool { return p.Phase != "" }

func decodeManagedGoalPolicy(raw []byte) (ManagedGoalPolicy, error) {
	var p ManagedGoalPolicy
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != 4 ||
		!fields.read("selectable", &p.Selectable) ||
		!fields.read("policy_generation", &p.Generation) || p.Generation > math.MaxInt64 ||
		!fields.read("enabled", &p.Enabled) || !fields.read("phase", &p.Phase) {
		return ManagedGoalPolicy{}, protocolField("managed goal policy")
	}
	switch p.Phase {
	case GoalPolicyHeld, GoalPolicyInstalled, GoalPolicyActive:
	default:
		return ManagedGoalPolicy{}, protocolField("managed goal policy phase")
	}
	if p.Generation == 0 && (p.Enabled || p.Phase == GoalPolicyInstalled) {
		return ManagedGoalPolicy{}, protocolField("initial managed goal policy")
	}
	return p, nil
}

func (p ManagedGoalPolicy) follows(old ManagedGoalPolicy) bool {
	if !old.Present() {
		return true
	}
	if p.Selectable != old.Selectable || p.Generation < old.Generation {
		return false
	}
	if p.Generation > old.Generation || p == old {
		return true
	}
	return p.Generation != 0 && p.Enabled == old.Enabled &&
		(old.Phase == GoalPolicyHeld || old.Phase == GoalPolicyInstalled && p.Phase == GoalPolicyActive)
}

// GoalBudget distinguishes omitted, unlimited and positive finite budgets.
type GoalBudget struct {
	Present   bool
	Unlimited bool
	Tokens    uint64
}

type GoalAction string

const (
	GoalCreate     GoalAction = "create"
	GoalEdit       GoalAction = "edit"
	GoalPause      GoalAction = "pause"
	GoalResume     GoalAction = "resume"
	GoalClear      GoalAction = "clear"
	GoalHoldPolicy GoalAction = "hold"
	GoalInstall    GoalAction = "install"
	GoalActivate   GoalAction = "activate"
)

// GoalRequest freezes one exact controller operation for passive receipt
// recovery. Generate RequestID once and keep it through reconciliation.
type GoalRequest struct {
	Owner            Identity
	RequestID        string
	GoalSetRevision  uint64
	PolicyGeneration uint64
	// UpdateWatermark is the successor frontier verified before optional
	// post-Update Resume. Ordinary goal mutations leave it empty.
	UpdateWatermark DirectWatermark
	Action          GoalAction
	GoalID          string
	Objective       string
	Budget          GoalBudget
	Enabled         bool
}

func (r GoalRequest) operation() string {
	switch r.Action {
	case GoalHoldPolicy, GoalInstall, GoalActivate:
		return GoalPolicyCapability
	default:
		return GoalMutateCapability
	}
}

func (r GoalRequest) valid() bool {
	if !lowerHex(r.RequestID, 32) || r.GoalSetRevision > math.MaxInt64 ||
		r.PolicyGeneration > math.MaxInt64 {
		return false
	}
	if r.UpdateWatermark != (DirectWatermark{}) {
		cut := r.UpdateWatermark
		if r.Action != GoalResume || cut.Sequence < r.GoalSetRevision || cut.Sequence == 0 ||
			cut.Sequence >= math.MaxInt64 || !validJournalBoundary(cut.Sequence, cut.End, cut.SHA256) {
			return false
		}
	}
	if r.operation() == GoalPolicyCapability {
		return r.GoalID == "" && r.Objective == "" && r.Budget == (GoalBudget{}) &&
			(r.Action != GoalHoldPolicy || r.PolicyGeneration < math.MaxInt64) &&
			(r.Action == GoalHoldPolicy || r.PolicyGeneration > 0)
	}
	if r.Enabled || r.Budget.Tokens > math.MaxInt64 ||
		(!r.Budget.Present && r.Budget != (GoalBudget{})) ||
		(r.Budget.Present && r.Budget.Unlimited != (r.Budget.Tokens == 0)) ||
		(r.Objective != "" && (!validSetting(r.Objective, maxPromptBytes) ||
			strings.TrimSpace(r.Objective) == "" || utf8.RuneCountInString(r.Objective) > 4000)) {
		return false
	}
	if r.Action == GoalCreate {
		return r.GoalID == "" && r.Objective != ""
	}
	if !lowerHex(r.GoalID, 32) {
		return false
	}
	switch r.Action {
	case GoalEdit:
		return r.Objective != "" || r.Budget.Present
	case GoalPause, GoalResume, GoalClear:
		return r.Objective == "" && !r.Budget.Present
	default:
		return false
	}
}

func (r GoalRequest) fields(receipt bool) map[string]any {
	fields := map[string]any{
		"session": r.Owner.SessionID, "instance": r.Owner.InstanceID,
		"goal_set_revision": r.GoalSetRevision, "policy_generation": r.PolicyGeneration,
		"action": string(r.Action),
	}
	if r.operation() == GoalPolicyCapability {
		fields["enabled"] = r.Enabled
		return fields
	}
	if r.GoalID != "" {
		fields["goal_id"] = r.GoalID
	}
	if r.UpdateWatermark != (DirectWatermark{}) {
		fields["update_watermark"] = r.UpdateWatermark
	}
	if r.Objective != "" {
		if receipt {
			digest := sha256.Sum256([]byte(r.Objective))
			fields["objective_sha256"] = hex.EncodeToString(digest[:])
		} else {
			fields["objective"] = r.Objective
		}
	}
	if r.Budget.Present {
		fields["token_budget"] = nil
		if !r.Budget.Unlimited {
			fields["token_budget"] = r.Budget.Tokens
		}
	}
	return fields
}

// GoalReceipt carries proof only for its exact operation and expectation.
// An unscoped Unknown is a passive lookup miss.
type GoalReceipt struct {
	Request         GoalRequest
	Status          ReceiptStatus
	Scoped          bool
	Sequence        uint64
	Event           string
	GoalID          string
	GoalSetRevision uint64
	Watermark       SelectionBoundary
	Policy          ManagedGoalPolicy
}

func (c *Client) checkGoal(r GoalRequest) error {
	if r.Owner != c.identity {
		return ErrIdentity
	}
	if !c.Supports(GoalPolicyCapability) || !c.Supports(r.operation()) ||
		r.UpdateWatermark != (DirectWatermark{}) && !c.Supports(UpdateGoalResumeCapability) {
		return ErrUnsupported
	}
	if !r.valid() {
		return ErrInvalidInput
	}
	return nil
}

// ApplyGoal sends one exact operation on the current controller.
func (c *Client) ApplyGoal(ctx context.Context, controller Controller, r GoalRequest) (GoalReceipt, error) {
	unknown := GoalReceipt{Request: r, Status: Unknown}
	if err := c.checkGoal(r); err != nil {
		return unknown, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	if err := c.checkController(controller, r.operation()); err != nil {
		return unknown, err
	}
	if c.pendingID != "" {
		return unknown, ErrPendingReceipt
	}
	fields := r.fields(false)
	fields["type"], fields["id"], fields["generation"] = r.operation(), r.RequestID, c.generation
	if err := c.send(ctx, fields); err != nil {
		return unknown, err
	}
	reply, err := c.expect(ctx, "result", r.RequestID)
	if err != nil {
		return unknown, err
	}
	result, err := c.decodeGoalReceipt(reply, r, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if result.Status == Pending {
		c.pendingID, c.pendingGoal = r.RequestID, r
	}
	return result, nil
}

func (c *Client) AwaitGoalReceipt(ctx context.Context, r GoalRequest) (GoalReceipt, error) {
	unknown := GoalReceipt{Request: r, Status: Unknown}
	if err := c.checkGoal(r); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingGoal != r {
		return unknown, ErrInvalidInput
	}
	if c.terminalGoal.Status == "" {
		stop, err := c.startIO(ctx, true)
		if err != nil {
			return unknown, err
		}
		defer stop()
		reply, err := c.expect(ctx, "result", r.RequestID)
		if err != nil {
			return unknown, err
		}
		if err := c.retainTerminal(reply); err != nil {
			return unknown, c.fail(ctx, err)
		}
	}
	result := c.terminalGoal
	c.pendingID, c.pendingGoal, c.terminalGoal = "", GoalRequest{}, GoalReceipt{}
	return result, nil
}

func (c *Client) LookupGoalReceipt(ctx context.Context, r GoalRequest) (GoalReceipt, error) {
	unknown := GoalReceipt{Request: r, Status: Unknown}
	if err := c.checkGoal(r); err != nil {
		return unknown, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	reply, err := c.lookupResult(ctx, r.RequestID)
	if err != nil {
		return unknown, err
	}
	result, err := c.decodeGoalReceipt(reply, r, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return result, nil
}

func (c *Client) decodeGoalReceipt(reply message, r GoalRequest, lookup bool) (GoalReceipt, error) {
	result, err := decodeGoalReceipt(reply, r, lookup)
	if err != nil || !result.Policy.Present() {
		return result, err
	}
	// A historical receipt can precede the observed generation, but the
	// actual selection mode stays fixed for the life of this owner.
	observed := c.state.GoalPolicy
	if (result.Policy.Selectable && !c.Supports(SelectPrimaryCapability)) ||
		(observed.Present() && result.Policy.Selectable != observed.Selectable) {
		return GoalReceipt{}, protocolField("goal policy receipt selection")
	}
	return result, nil
}

func decodeGoalReceipt(reply message, r GoalRequest, lookup bool) (GoalReceipt, error) {
	result := GoalReceipt{Request: r}
	var kind, id, operation string
	if !reply.read("type", &kind) || kind != "result" ||
		!reply.read("id", &id) || id != r.RequestID || !reply.read("status", &result.Status) {
		return GoalReceipt{}, protocolField("goal receipt identity")
	}
	if lookup && result.Status == Unknown && len(reply) == 3 {
		return result, nil
	}
	if !reply.read("operation", &operation) || operation != r.operation() ||
		!matchesGoalExpectation(reply["expected"], r.fields(true)) {
		return GoalReceipt{}, protocolField("goal receipt expectation")
	}
	result.Scoped = true
	if result.Status == Pending && len(reply) == 5 {
		return result, nil
	}
	var draftCleared uint64
	if !reply.read("draft_cleared", &draftCleared) || draftCleared != 0 ||
		!reply.read("seq", &result.Sequence) || !reply.read("event", &result.Event) {
		return GoalReceipt{}, protocolField("goal receipt terminal")
	}
	switch result.Status {
	case Rejected, Unknown:
		if len(reply) == 8 && result.Sequence == 0 {
			switch result.Event {
			case "conflict", "missing", "busy", "unavailable", "unknown":
				return result, nil
			}
		}
	case Committed, Noop:
		if result.readProof(reply) {
			return result, nil
		}
	}
	return GoalReceipt{}, protocolField("goal receipt proof")
}

func matchesGoalExpectation(raw []byte, expected map[string]any) bool {
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != len(expected) {
		return false
	}
	for key, expectedValue := range expected {
		switch v := expectedValue.(type) {
		case string:
			var value string
			if !fields.read(key, &value) || value != v {
				return false
			}
		case uint64:
			var value uint64
			if !fields.read(key, &value) || value != v {
				return false
			}
		case bool:
			var value bool
			if !fields.read(key, &value) || value != v {
				return false
			}
		case DirectWatermark:
			if cut, ok := readUpdateResumeCut(fields[key]); !ok || cut != v {
				return false
			}
		case nil:
			if !bytes.Equal(fields[key], []byte("null")) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (r *GoalReceipt) readProof(reply message) bool {
	bound, err := decodeObject(reply["watermark"])
	if len(reply) != 11 || !reply.read("goal_set_revision", &r.GoalSetRevision) ||
		err != nil || len(bound) != 3 || !bound.read("seq", &r.Watermark.Sequence) ||
		!bound.read("end", &r.Watermark.End) || !bound.read("sha256", &r.Watermark.SHA256) ||
		!validJournalBoundary(r.Watermark.Sequence, r.Watermark.End, r.Watermark.SHA256) ||
		r.GoalSetRevision > r.Watermark.Sequence {
		return false
	}
	request := r.Request
	if request.operation() == GoalPolicyCapability {
		r.Policy, err = decodeManagedGoalPolicy(reply[GoalPolicyMarker])
		return err == nil && r.Status == Committed && r.Sequence == 0 && r.Event == "" &&
			r.GoalSetRevision == request.GoalSetRevision && request.matchesPolicy(r.Policy)
	}
	if !reply.read("goal_id", &r.GoalID) || !lowerHex(r.GoalID, 32) ||
		request.GoalID != "" && request.GoalID != r.GoalID {
		return false
	}
	if request.UpdateWatermark != (DirectWatermark{}) &&
		(r.Status != Committed || r.Sequence != request.UpdateWatermark.Sequence+1) {
		return false
	}
	if r.Status == Noop {
		return request.Action != GoalCreate && r.Sequence == 0 && r.Event == "" &&
			r.GoalSetRevision == request.GoalSetRevision
	}
	events := map[GoalAction]string{GoalCreate: "goal_started", GoalEdit: "goal_reworded",
		GoalPause: "goal_paused", GoalResume: "goal_resumed", GoalClear: "goal_cancelled"}
	return r.Event == events[request.Action] && r.Sequence == r.GoalSetRevision &&
		request.GoalSetRevision < r.Sequence
}

func (r GoalRequest) matchesPolicy(p ManagedGoalPolicy) bool {
	if p.Enabled != r.Enabled {
		return false
	}
	switch r.Action {
	case GoalHoldPolicy:
		return p.Phase == GoalPolicyHeld && p.Generation == r.PolicyGeneration+1
	case GoalInstall:
		return p.Phase == GoalPolicyInstalled && p.Generation == r.PolicyGeneration
	case GoalActivate:
		return p.Phase == GoalPolicyActive && p.Generation == r.PolicyGeneration
	default:
		return false
	}
}

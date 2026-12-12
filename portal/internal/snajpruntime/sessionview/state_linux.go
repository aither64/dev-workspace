package sessionview

import (
	"bytes"
	"context"
	"math"
	"strings"
)

// State describes one observed native journal boundary and next-turn settings.
// The journal reader must verify the advertised digest against retained bytes.
type State struct {
	Sequence    uint64
	End         uint64
	SHA256      string
	Schema      uint64
	Active      bool
	Provider    string
	Model       string
	Effort      string
	ServiceTier string
	// SettingsRevision binds the primary tuple to this observation and live
	// owner. It is empty when the owner lacks SelectPrimaryCapability.
	SettingsRevision string
	// ActiveTurnID is empty when there is no active turn or an older owner
	// has not published the ID.
	ActiveTurnID string
	// ActiveGoals is present when the owner advertises GoalPauseCapability.
	// Its zero value has no owner and carries no goal observation.
	ActiveGoals ActiveGoals
	// ManagedNewOffV1 attests that the original managed New policy is in effect.
	ManagedNewOffV1 bool
}

// NextState returns the latest unread observation or waits for the owner to
// publish one. Waiting does not write to the owner or reserve a controller.
func (c *Client) NextState(ctx context.Context) (State, error) {
	done, err := c.begin(ctx, false)
	if err != nil {
		return State{}, err
	}
	defer done()
	for !c.stateUnread {
		reply, kind, err := c.receive(ctx)
		if err != nil {
			return State{}, err
		}
		switch kind {
		case "state":
		case "result":
			if err := c.retainTerminal(reply); err != nil {
				return State{}, c.fail(ctx, err)
			}
		default:
			return State{}, c.fail(ctx, ErrProtocol)
		}
	}
	c.stateUnread = false
	return c.state, nil
}

func decodeState(reply message, previous State, goalOwner Identity, selectPrimary bool) (State, error) {
	if len(reply) != 2 || reply["state"] == nil {
		return State{}, ErrProtocol
	}
	inner, err := decodeObject(reply["state"])
	if err != nil {
		return State{}, err
	}
	var state State
	if !inner.read("seq", &state.Sequence) ||
		!inner.read("end", &state.End) ||
		!inner.read("sha256", &state.SHA256) ||
		!inner.read("schema", &state.Schema) || state.Schema < 2 || state.Schema > 4 ||
		!inner.read("active", &state.Active) || !inner.read("provider", &state.Provider) ||
		!inner.read("model", &state.Model) || !inner.read("effort", &state.Effort) ||
		!inner.read("service_tier", &state.ServiceTier) {
		return State{}, protocolField("state")
	}
	if _, present := inner["managed_new_off_v1"]; present {
		var policy uint8
		if !inner.read("managed_new_off_v1", &policy) || policy != 1 {
			return State{}, protocolField("managed New policy")
		}
		state.ManagedNewOffV1 = true
	}
	if previous.Schema != 0 && state.ManagedNewOffV1 != previous.ManagedNewOffV1 {
		return State{}, protocolField("managed New policy changed")
	}
	if !validJournalBoundary(state.Sequence, state.End, state.SHA256) {
		return State{}, protocolField("journal boundary")
	}
	if turn, present := inner["active_turn_id"]; present {
		if bytes.Equal(turn, []byte("null")) {
			if state.Active {
				return State{}, protocolField("active turn")
			}
		} else if !state.Active || !inner.read("active_turn_id", &state.ActiveTurnID) ||
			!lowerHex(state.ActiveTurnID, 32) {
			return State{}, protocolField("active turn")
		}
	}
	if previous.Schema != 0 && (state.End < previous.End || state.Sequence < previous.Sequence ||
		state.Schema < previous.Schema || (state.End == previous.End) != (state.Sequence == previous.Sequence) ||
		(state.End == previous.End && state.SHA256 != previous.SHA256)) {
		return State{}, protocolField("journal boundary regressed")
	}
	if selectPrimary {
		settings := PrimarySettings{Provider: state.Provider, Model: state.Model, Effort: state.Effort}
		if !inner.read("settings_revision", &state.SettingsRevision) ||
			!lowerHex(state.SettingsRevision, 64) || !settings.valid() ||
			(state.SettingsRevision == previous.SettingsRevision &&
				(state.Sequence != previous.Sequence || state.Provider != previous.Provider ||
					state.Model != previous.Model || state.Effort != previous.Effort)) {
			return State{}, protocolField("primary settings")
		}
	}
	if goalOwner != (Identity{}) {
		goals := ActiveGoals{Owner: goalOwner, TurnID: state.ActiveTurnID}
		if inner["active_turn_id"] == nil ||
			!inner.read("active_goal_count", &goals.ActiveGoalCount) || goals.ActiveGoalCount > math.MaxInt64 ||
			!inner.read("goal_set_revision", &goals.GoalSetRevision) || goals.GoalSetRevision > state.Sequence ||
			goals.GoalSetRevision < previous.ActiveGoals.GoalSetRevision ||
			(previous.ActiveGoals.Owner != (Identity{}) &&
				goals.GoalSetRevision == previous.ActiveGoals.GoalSetRevision &&
				goals.ActiveGoalCount != previous.ActiveGoals.ActiveGoalCount) {
			return State{}, protocolField("active goals")
		}
		state.ActiveGoals = goals
	}
	return state, nil
}

func validJournalBoundary(seq, end uint64, digest string) bool {
	return seq <= math.MaxInt64 && end <= math.MaxInt64 && lowerHex(digest, 64) &&
		(end == 0) == (seq == 0) && (end != 0 || strings.Trim(digest, "0") == "")
}

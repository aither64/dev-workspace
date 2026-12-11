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
	// ActiveTurnID is empty when there is no active turn or an older owner
	// has not published the ID.
	ActiveTurnID string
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

func decodeState(reply message, previous State) (State, error) {
	if len(reply) != 2 || reply["state"] == nil {
		return State{}, ErrProtocol
	}
	inner, err := decodeObject(reply["state"])
	if err != nil {
		return State{}, err
	}
	var state State
	if !inner.read("seq", &state.Sequence) || state.Sequence > math.MaxInt64 ||
		!inner.read("end", &state.End) || state.End > math.MaxInt64 ||
		!inner.read("sha256", &state.SHA256) || !lowerHex(state.SHA256, 64) ||
		!inner.read("schema", &state.Schema) || state.Schema < 2 || state.Schema > 4 ||
		!inner.read("active", &state.Active) || !inner.read("provider", &state.Provider) ||
		!inner.read("model", &state.Model) || !inner.read("effort", &state.Effort) ||
		!inner.read("service_tier", &state.ServiceTier) {
		return State{}, protocolField("state")
	}
	if (state.End == 0) != (state.Sequence == 0) ||
		(state.End == 0 && strings.Trim(state.SHA256, "0") != "") {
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
	return state, nil
}

package sessionview

import (
	"bytes"
	"context"
	"math"
	"strconv"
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
	// ActiveGoals is present when the owner advertises GoalPauseCapability or
	// GoalReadCapability. Its zero value carries no goal observation.
	ActiveGoals ActiveGoals
	// ManagedNewOffV1 attests that the original managed New policy is in effect.
	ManagedNewOffV1 bool
	// ManagedNewSelectV1 attests that the managed New selection opt-in is in effect.
	ManagedNewSelectV1 bool
	// GoalPolicy is the negotiated managed lead policy. A zero value is absent.
	GoalPolicy ManagedGoalPolicy
	// Routing observations are optional and have no part in settings CAS.
	LastCompleted    CompletedResponseRoute
	FallbackDaybreak FallbackDaybreakObservation
	// AuthDirectory identifies the original writer's open managed directory.
	AuthDirectory ManagedAuthDirectory
	// ProtectedDirectRevision is an idle one-shot offer for a conditional
	// direct submission. It is empty when this exact observation has no offer.
	ProtectedDirectRevision string
	Startup                 StartupAnchor
	ContextRecovery         ContextRecovery
	UpdateResume            UpdateResumeState
}

// Directory evidence stays in the connection's observation. NextState exposes
// the same journal and settings view to existing callers.
type stateObservation struct {
	State
	authDirectory managedAuthDirectory
	irc           []ircStateRoute
}

type ManagedAuthDirectory struct {
	Device, Inode uint64
}

type managedAuthDirectory struct {
	device uint64
	inode  uint64 // Zero denotes an absent directory observation.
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
	return c.state.State, nil
}

func decodeState(reply message, previous stateObservation, goalOwner Identity, selectPrimary bool) (stateObservation, error) {
	if len(reply) != 2 || reply["state"] == nil {
		return stateObservation{}, ErrProtocol
	}
	inner, err := decodeObject(reply["state"])
	if err != nil {
		return stateObservation{}, err
	}
	var state stateObservation
	if !inner.read("seq", &state.Sequence) ||
		!inner.read("end", &state.End) ||
		!inner.read("sha256", &state.SHA256) ||
		!inner.read("schema", &state.Schema) || state.Schema < 2 || state.Schema > 4 ||
		!inner.read("active", &state.Active) || !inner.read("provider", &state.Provider) ||
		!inner.read("model", &state.Model) || !inner.read("effort", &state.Effort) ||
		!inner.read("service_tier", &state.ServiceTier) {
		return stateObservation{}, protocolField("state")
	}
	if _, present := inner["managed_new_off_v1"]; present {
		var policy uint8
		if !inner.read("managed_new_off_v1", &policy) || policy != 1 {
			return stateObservation{}, protocolField("managed New policy")
		}
		state.ManagedNewOffV1 = true
	}
	if _, present := inner["managed_new_select_v1"]; present {
		var policy uint8
		if !inner.read("managed_new_select_v1", &policy) || policy != 1 || !selectPrimary {
			return stateObservation{}, protocolField("managed New selection policy")
		}
		state.ManagedNewSelectV1 = true
	}
	if raw, present := inner[GoalPolicyMarker]; present {
		policy, err := decodeManagedGoalPolicy(raw)
		// The command can be advertised even when the launch policy is fixed.
		if err != nil || (policy.Selectable && !selectPrimary) || !policy.follows(previous.GoalPolicy) {
			return stateObservation{}, protocolField("managed goal policy")
		}
		state.GoalPolicy = policy
	}
	if state.ManagedNewOffV1 && state.ManagedNewSelectV1 ||
		state.GoalPolicy.Present() && (state.ManagedNewOffV1 || state.ManagedNewSelectV1) {
		return stateObservation{}, protocolField("managed New policy")
	}
	if previous.Schema != 0 && (state.ManagedNewOffV1 != previous.ManagedNewOffV1 ||
		state.ManagedNewSelectV1 != previous.ManagedNewSelectV1 ||
		state.GoalPolicy.Present() != previous.GoalPolicy.Present()) {
		return stateObservation{}, protocolField("managed New policy changed")
	}
	if raw, present := inner["managed_auth_directory_v1"]; present {
		directory, err := decodeManagedAuthDirectory(raw)
		if err != nil {
			return stateObservation{}, err
		}
		state.authDirectory = directory
		state.AuthDirectory = ManagedAuthDirectory{Device: directory.device, Inode: directory.inode}
	}
	if previous.Schema != 0 && state.authDirectory != previous.authDirectory {
		return stateObservation{}, protocolField("managed auth directory changed")
	}
	if !validJournalBoundary(state.Sequence, state.End, state.SHA256) {
		return stateObservation{}, protocolField("journal boundary")
	}
	if raw, present := inner[ContextRecoveryCapability]; present {
		state.ContextRecovery, err = decodeContextRecovery(raw, state.State, previous.ContextRecovery)
		if err != nil {
			return stateObservation{}, err
		}
	} else if previous.ContextRecovery != (ContextRecovery{}) {
		return stateObservation{}, protocolField("context recovery binding disappeared")
	}
	if raw, present := inner[UpdateResumeCapability]; present {
		update, err := decodeUpdateResumeState(raw, DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256})
		if err != nil {
			return stateObservation{}, err
		}
		if update.Status == UpdateResumeJoining && state.Active {
			return stateObservation{}, protocolField("active update join")
		}
		state.UpdateResume = update
	}
	if raw, present := inner["startup"]; present {
		anchor, ok := readStartupAnchor(raw)
		state.Startup = anchor
		// Native can advertise the command while the peer's launch policy keeps settings fixed.
		if !ok || !anchor.Matches(DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) ||
			(selectPrimary && !state.ManagedNewOffV1) {
			return stateObservation{}, protocolField("managed IRC peer startup")
		}
	}
	if previous.Schema != 0 && previous.Startup != state.Startup {
		return stateObservation{}, protocolField("managed IRC peer startup changed")
	}
	state.LastCompleted = decodeCompletedResponseRoute(inner["last_completed_response"], state.Sequence)
	state.FallbackDaybreak = decodeFallbackDaybreakObservation(inner["fallback_daybreak"])
	if turn, present := inner["active_turn_id"]; present {
		if bytes.Equal(turn, []byte("null")) {
			if state.Active {
				return stateObservation{}, protocolField("active turn")
			}
		} else if !state.Active || !inner.read("active_turn_id", &state.ActiveTurnID) ||
			!lowerHex(state.ActiveTurnID, 32) {
			return stateObservation{}, protocolField("active turn")
		}
	}
	if previous.Schema != 0 && (state.End < previous.End || state.Sequence < previous.Sequence ||
		state.Schema < previous.Schema || (state.End == previous.End) != (state.Sequence == previous.Sequence) ||
		(state.End == previous.End && state.SHA256 != previous.SHA256)) {
		return stateObservation{}, protocolField("journal boundary regressed")
	}
	if selectPrimary {
		// Managed selection revisions track settings independently of journal
		// progress. The journal boundary is checked separately above.
		settings := PrimarySettings{Provider: state.Provider, Model: state.Model, Effort: state.Effort}
		if !inner.read("settings_revision", &state.SettingsRevision) ||
			!lowerHex(state.SettingsRevision, 64) || !settings.valid() ||
			(state.SettingsRevision == previous.SettingsRevision &&
				(state.Provider != previous.Provider ||
					state.Model != previous.Model || state.Effort != previous.Effort)) {
			return stateObservation{}, protocolField("primary settings")
		}
	}
	if _, present := inner["protected_direct_revision"]; present {
		if !inner.read("protected_direct_revision", &state.ProtectedDirectRevision) ||
			!lowerHex(state.ProtectedDirectRevision, 64) || state.Active || state.Sequence == 0 ||
			!(state.ManagedNewSelectV1 || state.GoalPolicy.Selectable) ||
			state.ProtectedDirectRevision != state.SettingsRevision {
			return stateObservation{}, protocolField("protected direct revision")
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
			return stateObservation{}, protocolField("active goals")
		}
		state.ActiveGoals = goals
	}
	state.irc, err = decodeIRCObservations(inner)
	if err != nil {
		return stateObservation{}, err
	}
	return state, nil
}

func decodeManagedAuthDirectory(raw []byte) (managedAuthDirectory, error) {
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != 2 {
		return managedAuthDirectory{}, protocolField("managed auth directory")
	}
	device, deviceOK := parseDirectoryNumber(fields["dev"])
	inode, inodeOK := parseDirectoryNumber(fields["ino"])
	if !deviceOK || !inodeOK || inode == 0 {
		return managedAuthDirectory{}, protocolField("managed auth directory")
	}
	return managedAuthDirectory{device: device, inode: inode}, nil
}

func parseDirectoryNumber(raw []byte) (uint64, bool) {
	const maxDecimalString = len(`"18446744073709551615"`)
	if len(raw) < 3 || len(raw) > maxDecimalString || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return 0, false
	}
	digits := raw[1 : len(raw)-1]
	if len(digits) > 1 && digits[0] == '0' {
		return 0, false
	}
	value, err := strconv.ParseUint(string(digits), 10, 64)
	return value, err == nil
}

func validJournalBoundary(seq, end uint64, digest string) bool {
	return seq <= math.MaxInt64 && end <= math.MaxInt64 && lowerHex(digest, 64) &&
		(end == 0) == (seq == 0) && (end != 0 || strings.Trim(digest, "0") == "")
}

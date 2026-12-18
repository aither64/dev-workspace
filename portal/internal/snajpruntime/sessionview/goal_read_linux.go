package sessionview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	GoalReadCapability = "goal_read"
	goalPageRows       = 64
	maxGoalDetailBytes = 64 << 10
)

var (
	ErrGoalConflict    = errors.New("SV/1 goal observation conflicts")
	ErrGoalUnavailable = errors.New("SV/1 goal observation unavailable")
	ErrGoalMissing     = errors.New("SV/1 goal ID missing")
)

// GoalReadScope freezes the owner and set revision from State.ActiveGoals.
type GoalReadScope struct {
	Owner           Identity
	GoalSetRevision uint64
	Policy          ManagedGoalPolicy
}

type GoalStatus string

const (
	GoalActive        GoalStatus = "active"
	GoalPaused        GoalStatus = "paused"
	GoalBlocked       GoalStatus = "blocked"
	GoalCompleted     GoalStatus = "completed"
	GoalCancelled     GoalStatus = "cancelled"
	GoalReplaced      GoalStatus = "replaced"
	GoalUsageLimited  GoalStatus = "usage_limited"
	GoalBudgetLimited GoalStatus = "budget_limited"
)

// GoalRow describes one directory entry. Revision counts changes to wording.
// Compare the goal-set revision in GoalReadScope for lifecycle transitions.
type GoalRow struct {
	ID         string
	Status     GoalStatus
	Revision   uint64
	Locked     bool
	Turns      uint64
	Parent     *string
	ReplacedBy *string
	Accounting *GoalAccounting
}

// GoalAccounting is absent for an unknown legacy budget. Inside the
// projection a nil budget means unlimited and nil totals mean unknown.
type GoalAccounting struct {
	TokenBudget *int64
	TokensUsed  *int64
	ActiveMS    *int64
}

// GoalPage retains native directory order. A non-nil Next is the cut for the
// next request in the same scope. Only an empty first page establishes absence.
type GoalPage struct {
	Goals []GoalRow
	Next  *string
}

type GoalField string

const (
	GoalObjective GoalField = "objective"
	GoalBlocker   GoalField = "blocker"
	GoalWaitFor   GoalField = "wait_for"
)

// ReadGoalPage requests one passive page. Pass nil for the first page, then
// pass the previous Next. On ErrGoalConflict restart with a fresh observation.
func (c *Client) ReadGoalPage(ctx context.Context, scope GoalReadScope, after *string) (GoalPage, error) {
	return c.readGoalPage(ctx, scope, after, false)
}

func (c *Client) ReadGoalAccountingPage(ctx context.Context, scope GoalReadScope, after *string) (GoalPage, error) {
	if !scope.Policy.Present() {
		return GoalPage{}, ErrInvalidInput
	}
	return c.readGoalPage(ctx, scope, after, true)
}

func (c *Client) readGoalPage(ctx context.Context, scope GoalReadScope, after *string, accounting bool) (GoalPage, error) {
	var cut string
	if after != nil {
		cut = *after
		if !lowerHex(cut, 32) {
			return GoalPage{}, ErrInvalidInput
		}
		after = &cut
	}
	var page GoalPage
	request := map[string]any{"after": after}
	if accounting {
		request["accounting"] = true
	}
	err := c.readGoal(ctx, scope, GoalReadCapability, "goal_page", request,
		func(reply message) error {
			var err error
			page, err = decodeGoalPage(reply, cut, accounting)
			return err
		})
	if err != nil {
		return GoalPage{}, err
	}
	return page, nil
}

// ReadGoalField requests one complete field without reserving the controller.
// A nil value and nil error means the optional field is absent. A missing
// addressed goal returns ErrGoalMissing.
func (c *Client) ReadGoalField(ctx context.Context, scope GoalReadScope, id string, field GoalField) (*string, error) {
	var maxBytes int
	switch field {
	case GoalObjective:
		maxBytes = maxPromptBytes
	case GoalBlocker, GoalWaitFor:
		maxBytes = maxGoalDetailBytes
	default:
		return nil, ErrInvalidInput
	}
	if !lowerHex(id, 32) {
		return nil, ErrInvalidInput
	}
	var value *string
	err := c.readGoal(ctx, scope, "goal_field", "goal_field", map[string]any{"goal_id": id, "field": field},
		func(reply message) error {
			var err error
			value, err = decodeGoalField(reply, id, field, maxBytes)
			return err
		})
	if err != nil {
		return nil, err
	}
	return value, nil
}

func (c *Client) readGoal(ctx context.Context, scope GoalReadScope, requestType, replyType string,
	request map[string]any, decode func(message) error,
) error {
	if scope.Owner != c.identity {
		return ErrIdentity
	}
	if !c.Supports(GoalReadCapability) {
		return ErrUnsupported
	}
	if scope.Policy.Present() && !c.Supports(GoalPolicyCapability) {
		return ErrUnsupported
	}
	if scope.GoalSetRevision > math.MaxInt64 {
		return ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if scope.Policy.Present() && scope.Policy != c.state.GoalPolicy {
		return ErrGoalConflict
	}
	request["type"], request["session"], request["instance"] = requestType, scope.Owner.SessionID, scope.Owner.InstanceID
	request["goal_set_revision"] = scope.GoalSetRevision
	if err := c.send(ctx, request); err != nil {
		return err
	}
	reply, err := c.expect(ctx, replyType, "")
	if err != nil {
		return err
	}
	if err := decodeGoalReply(reply, scope, requestType == "goal_field"); err != nil {
		if errors.Is(err, ErrProtocol) || errors.Is(err, ErrIdentity) {
			return c.fail(ctx, err)
		}
		if requestType == "goal_field" && (err == ErrGoalMissing || err == ErrGoalUnavailable) &&
			(c.state.ActiveGoals.GoalSetRevision > scope.GoalSetRevision ||
				scope.Policy.Present() && scope.Policy != c.state.GoalPolicy) {
			return ErrGoalConflict
		}
		return err
	}
	if err := decode(reply); err != nil {
		return c.fail(ctx, err)
	}
	if c.state.ActiveGoals.GoalSetRevision > scope.GoalSetRevision ||
		scope.Policy.Present() && scope.Policy != c.state.GoalPolicy {
		return ErrGoalConflict
	}
	return ctx.Err()
}

func decodeGoalReply(reply message, scope GoalReadScope, field bool) error {
	var owner Identity
	var revision uint64
	var status string
	if !reply.read("session", &owner.SessionID) || !lowerHex(owner.SessionID, 32) ||
		!reply.read("instance", &owner.InstanceID) || !lowerHex(owner.InstanceID, 32) ||
		!reply.read("goal_set_revision", &revision) || revision > math.MaxInt64 || !reply.read("status", &status) {
		return protocolField("goal reply scope")
	}
	if owner != scope.Owner {
		return ErrIdentity
	}
	if status == "ok" {
		if revision != scope.GoalSetRevision {
			return protocolField("goal reply revision")
		}
		return nil
	}
	if len(reply) != 5 {
		return protocolField("goal error reply")
	}
	switch status {
	case "conflict":
		return ErrGoalConflict
	case "unavailable":
		if field && revision != scope.GoalSetRevision {
			return ErrGoalConflict
		}
		return ErrGoalUnavailable
	case "invalid":
		return ErrInvalidInput
	case "missing":
		if field && revision == scope.GoalSetRevision {
			return ErrGoalMissing
		}
	}
	return protocolField("goal reply status")
}

func decodeGoalPage(reply message, cut string, accounting bool) (GoalPage, error) {
	var raw []json.RawMessage
	if len(reply) != 7 || !reply.read("goals", &raw) || len(raw) > goalPageRows {
		return GoalPage{}, protocolField("goal page")
	}
	next, ok := nullableGoalID(reply, "next")
	if !ok || (next != nil && len(raw) != goalPageRows) {
		return GoalPage{}, protocolField("goal page cut")
	}
	page := GoalPage{Goals: make([]GoalRow, len(raw)), Next: next}
	seen := make(map[string]bool, len(raw))
	for i, item := range raw {
		row, err := decodeGoalRow(item, accounting)
		if err != nil {
			return GoalPage{}, err
		}
		if row.ID == cut || seen[row.ID] {
			return GoalPage{}, protocolField("repeated goal page ID")
		}
		seen[row.ID], page.Goals[i] = true, row
	}
	if next != nil && *next != page.Goals[len(page.Goals)-1].ID {
		return GoalPage{}, protocolField("goal page cut")
	}
	return page, nil
}

func decodeGoalRow(raw []byte, accounting bool) (GoalRow, error) {
	fields, err := decodeObject(raw)
	var row GoalRow
	if err != nil || len(fields) != 7 && !(accounting && len(fields) == 10) ||
		!fields.read("id", &row.ID) || !lowerHex(row.ID, 32) ||
		!fields.read("status", &row.Status) || !fields.read("revision", &row.Revision) ||
		row.Revision == 0 || row.Revision > math.MaxInt64 || !fields.read("locked", &row.Locked) ||
		!fields.read("turns", &row.Turns) || row.Turns > math.MaxInt64 {
		return GoalRow{}, protocolField("goal row")
	}
	switch row.Status {
	case GoalActive, GoalPaused, GoalBlocked, GoalCompleted, GoalCancelled, GoalReplaced:
	case GoalUsageLimited, GoalBudgetLimited:
		if !accounting {
			return GoalRow{}, protocolField("goal row status")
		}
	default:
		return GoalRow{}, protocolField("goal row status")
	}
	parent, parentOK := nullableGoalID(fields, "parent")
	replacedBy, replacementOK := nullableGoalID(fields, "replaced_by")
	if !parentOK || !replacementOK {
		return GoalRow{}, protocolField("goal row lineage")
	}
	row.Parent, row.ReplacedBy = parent, replacedBy
	if len(fields) == 10 {
		budget, budgetOK := nullableGoalCount(fields, "token_budget", 1)
		tokens, tokensOK := nullableGoalCount(fields, "tokens_used", 0)
		elapsed, elapsedOK := nullableGoalCount(fields, "active_ms", 0)
		if !budgetOK || !tokensOK || !elapsedOK {
			return GoalRow{}, protocolField("goal row accounting")
		}
		row.Accounting = &GoalAccounting{TokenBudget: budget, TokensUsed: tokens, ActiveMS: elapsed}
	}
	return row, nil
}

func nullableGoalCount(fields message, key string, minimum int64) (*int64, bool) {
	if bytes.Equal(fields[key], []byte("null")) {
		return nil, true
	}
	var value int64
	if !fields.read(key, &value) || value < minimum {
		return nil, false
	}
	return &value, true
}

func nullableGoalID(fields message, key string) (*string, bool) {
	if bytes.Equal(fields[key], []byte("null")) {
		return nil, true
	}
	var id string
	if !fields.read(key, &id) || !lowerHex(id, 32) {
		return nil, false
	}
	return &id, true
}

func decodeGoalField(reply message, id string, field GoalField, maxBytes int) (*string, error) {
	var gotID string
	var gotField GoalField
	if len(reply) != 8 || !reply.read("goal_id", &gotID) || gotID != id ||
		!reply.read("field", &gotField) || gotField != field {
		return nil, protocolField("goal field identity")
	}
	raw := reply["value"]
	if field != GoalObjective && bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var value string
	if !reply.read("value", &value) || len(value) == 0 || len(value) > maxBytes ||
		strings.ContainsRune(value, 0) ||
		(strings.ContainsRune(value, utf8.RuneError) && !validGoalTextEscapes(raw)) {
		return nil, protocolField("goal field value")
	}
	return &value, nil
}

// encoding/json substitutes U+FFFD for an unpaired surrogate escape. Walk
// the already parsed JSON string only if that substitution is possible.
func validGoalTextEscapes(raw []byte) bool {
	for {
		i := bytes.IndexByte(raw, '\\')
		if i < 0 {
			return true
		}
		raw = raw[i+1:]
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		code, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		if code >= 0xDC00 && code <= 0xDFFF {
			return false
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			raw = raw[6:]
		}
	}
}

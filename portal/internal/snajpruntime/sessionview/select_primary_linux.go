package sessionview

import (
	"context"
	"strings"
	"unicode/utf8"
)

const SelectPrimaryCapability = "select_primary"

// PrimarySettings is the literal next-turn provider, model and effort tuple.
type PrimarySettings struct {
	Provider string
	Model    string
	Effort   string
}

// SelectPrimaryRequest freezes the approved target and the revision observed
// on the original live owner. Retain all fields for passive receipt recovery.
type SelectPrimaryRequest struct {
	Owner                    Identity
	RequestID                string
	ExpectedSettingsRevision string
	Target                   PrimarySettings
}

// SelectionBoundary is the owner-verified journal position after selection
// and any associated maintenance append.
type SelectionBoundary struct {
	Sequence uint64
	End      uint64
	SHA256   string
}

// SelectPrimaryReceipt reports a single scoped operation. Only Committed carries
// selection proof. Sequence and Event identify the selection append when Changed
// is true. Detail holds the owner's diagnostic on attributed refusal or uncertainty.
type SelectPrimaryReceipt struct {
	Request          SelectPrimaryRequest
	Status           ReceiptStatus
	Changed          bool
	Sequence         uint64
	Event            string
	Applied          PrimarySettings
	SettingsRevision string
	Boundary         SelectionBoundary
	Detail           string
}

// SelectPrimary sends one exact settings request on the bound controller.
// A protocol refusal returns an error. For uncertain delivery, use lookup with
// the original request on a passive connection to its exact owner.
func (c *Client) SelectPrimary(ctx context.Context, controller Controller, target SelectPrimaryRequest) (SelectPrimaryReceipt, error) {
	unknown := SelectPrimaryReceipt{Request: target, Status: Unknown}
	if err := c.checkSelectPrimary(target); err != nil {
		return unknown, err
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return unknown, err
	}
	defer done()
	if err := c.checkController(controller, SelectPrimaryCapability); err != nil {
		return unknown, err
	}
	if c.pendingID != "" {
		return unknown, ErrPendingReceipt
	}
	request := map[string]any{
		"type": SelectPrimaryCapability, "id": target.RequestID, "generation": c.generation,
		"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"expected_settings_revision": target.ExpectedSettingsRevision,
		"provider":                   target.Target.Provider, "model": target.Target.Model, "effort": target.Target.Effort,
	}
	if err := c.send(ctx, request); err != nil {
		return unknown, err
	}
	reply, err := c.expect(ctx, "result", target.RequestID)
	if err != nil {
		return unknown, err
	}
	receipt, err := decodeSelectPrimaryReceipt(reply, target, false)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	if receipt.Status == Pending {
		c.pendingID, c.pendingSelect = target.RequestID, target
	}
	return receipt, nil
}

// AwaitSelectPrimaryReceipt consumes the terminal result of a selection
// positively queued on this connection. The entire original request must match.
func (c *Client) AwaitSelectPrimaryReceipt(ctx context.Context, target SelectPrimaryRequest) (SelectPrimaryReceipt, error) {
	unknown := SelectPrimaryReceipt{Request: target, Status: Unknown}
	if err := c.checkSelectPrimary(target); err != nil {
		return unknown, err
	}
	if err := c.lock(ctx); err != nil {
		return unknown, err
	}
	defer c.mu.Unlock()
	if c.pendingSelect != target {
		return unknown, ErrInvalidInput
	}
	if c.terminalSelect.Status == "" {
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
	receipt := c.terminalSelect
	c.pendingID, c.pendingSelect, c.terminalSelect = "", SelectPrimaryRequest{}, SelectPrimaryReceipt{}
	return receipt, nil
}

// LookupSelectPrimaryReceipt passively queries a retained request on its
// original live owner. A bare lookup miss carries no operation evidence.
func (c *Client) LookupSelectPrimaryReceipt(ctx context.Context, target SelectPrimaryRequest) (SelectPrimaryReceipt, error) {
	unknown := SelectPrimaryReceipt{Request: target, Status: Unknown}
	if err := c.checkSelectPrimary(target); err != nil {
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
	receipt, err := decodeSelectPrimaryReceipt(reply, target, true)
	if err != nil {
		return unknown, c.fail(ctx, err)
	}
	return receipt, nil
}

func (c *Client) checkSelectPrimary(target SelectPrimaryRequest) error {
	if c.identity != target.Owner {
		return ErrIdentity
	}
	if !c.Supports(SelectPrimaryCapability) {
		return ErrUnsupported
	}
	if !lowerHex(target.RequestID, 32) || !lowerHex(target.ExpectedSettingsRevision, 64) ||
		!target.Target.valid() {
		return ErrInvalidInput
	}
	return nil
}

func (s PrimarySettings) valid() bool {
	// Native bounds from scoped_control and snag_json_bounded_string.
	return validSetting(s.Provider, 63) && validSetting(s.Model, 255) && validSetting(s.Effort, 63)
}

func validSetting(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func decodeSelectPrimaryReceipt(reply message, target SelectPrimaryRequest, lookup bool) (SelectPrimaryReceipt, error) {
	receipt := SelectPrimaryReceipt{Request: target}
	var kind, id string
	if !reply.read("type", &kind) || kind != "result" ||
		!reply.read("id", &id) || id != target.RequestID || !reply.read("status", &receipt.Status) {
		return SelectPrimaryReceipt{}, protocolField("primary settings receipt identity")
	}
	if lookup && receipt.Status == Unknown && len(reply) == 3 {
		return receipt, nil
	}
	expected, err := decodeObject(reply["expected"])
	var operation, session, instance, revision string
	if err != nil || len(expected) != 6 ||
		!reply.read("operation", &operation) || operation != SelectPrimaryCapability ||
		!expected.read("session", &session) || session != target.Owner.SessionID ||
		!expected.read("instance", &instance) || instance != target.Owner.InstanceID ||
		!expected.read("settings_revision", &revision) || revision != target.ExpectedSettingsRevision ||
		!matchesPrimarySettings(expected, target.Target) {
		return SelectPrimaryReceipt{}, protocolField("primary settings receipt expectation")
	}
	if receipt.Status == Pending && len(reply) == 5 {
		return receipt, nil
	}

	var draftCleared uint64
	if !reply.read("draft_cleared", &draftCleared) || draftCleared != 0 ||
		!reply.read("seq", &receipt.Sequence) || !reply.read("event", &receipt.Event) {
		return SelectPrimaryReceipt{}, protocolField("primary settings receipt terminal")
	}
	switch receipt.Status {
	case Rejected, Unknown:
		if len(reply) != 8 || receipt.Sequence != 0 || receipt.Event == "" {
			return SelectPrimaryReceipt{}, protocolField("primary settings refusal")
		}
		receipt.Detail, receipt.Event = receipt.Event, ""
	case Committed:
		if err := readSelectionProof(reply, &receipt); err != nil {
			return SelectPrimaryReceipt{}, err
		}
	default:
		return SelectPrimaryReceipt{}, ErrProtocol
	}
	return receipt, nil
}

func readSelectionProof(reply message, receipt *SelectPrimaryReceipt) error {
	applied, appliedErr := decodeObject(reply["applied"])
	boundary, boundErr := decodeObject(reply["boundary"])
	bound := &receipt.Boundary
	if len(reply) != 12 || appliedErr != nil || len(applied) != 3 ||
		!readPrimarySettings(applied, &receipt.Applied) || receipt.Applied != receipt.Request.Target ||
		boundErr != nil || len(boundary) != 3 || !boundary.read("seq", &bound.Sequence) ||
		!boundary.read("end", &bound.End) || !boundary.read("sha256", &bound.SHA256) ||
		!validJournalBoundary(bound.Sequence, bound.End, bound.SHA256) || bound.Sequence == 0 ||
		!reply.read("settings_revision", &receipt.SettingsRevision) ||
		!lowerHex(receipt.SettingsRevision, 64) || !reply.read("changed", &receipt.Changed) {
		return protocolField("primary settings selection proof")
	}
	sameRevision := receipt.SettingsRevision == receipt.Request.ExpectedSettingsRevision
	if receipt.Changed {
		if receipt.Sequence == 0 || receipt.Sequence > bound.Sequence ||
			receipt.Event != "model_selection_changed" || sameRevision {
			return protocolField("primary settings change proof")
		}
	} else if receipt.Sequence != 0 || receipt.Event != "" || !sameRevision {
		return protocolField("primary settings no-op proof")
	}
	return nil
}

func matchesPrimarySettings(fields message, settings PrimarySettings) bool {
	var actual PrimarySettings
	return readPrimarySettings(fields, &actual) && actual == settings
}

func readPrimarySettings(fields message, settings *PrimarySettings) bool {
	return fields.read("provider", &settings.Provider) && fields.read("model", &settings.Model) &&
		fields.read("effort", &settings.Effort)
}

package sessionview

import "context"

const ContextRecoveryCapability = "context_recovery_v1"

const contextRecoveryReleaseCommand = "release_context_recovery"

// ContextRecovery is scoped by the authenticated session view identity.
// The boundary records a context gap, and grants no access to its prefix.
type ContextRecovery struct {
	Operation, Predecessor, ConfigSHA256, Role string
	Cut, Boundary                              DirectWatermark
	Status                                     string
}

// ContextRecoveryReleaseRef is the exact intent recorded before native issue.
// Keep it for passive reconciliation even when the command reply is lost.
type ContextRecoveryReleaseRef struct {
	RequestID  string          `json:"request_id"`
	Generation uint64          `json:"generation"`
	Owner      Identity        `json:"owner"`
	Recovery   ContextRecovery `json:"recovery"`
}

func (r ContextRecoveryReleaseRef) valid() bool {
	return lowerHex(r.RequestID, 32) && r.Generation > 0 && r.Recovery.Status == "joining"
}

func decodeContextRecovery(raw []byte, current State, previous ContextRecovery) (ContextRecovery, error) {
	var recovery ContextRecovery
	fields, err := decodeObject(raw)
	if err != nil || len(fields) != 7 ||
		!fields.read("operation", &recovery.Operation) || !lowerHex(recovery.Operation, 32) ||
		!fields.read("predecessor", &recovery.Predecessor) || !lowerHex(recovery.Predecessor, 32) ||
		!fields.read("config_sha256", &recovery.ConfigSHA256) || !lowerHex(recovery.ConfigSHA256, 64) ||
		!fields.read("role", &recovery.Role) || recovery.Role != "lead" && recovery.Role != "startup" ||
		!readContextRecoveryWatermark(fields["cut"], &recovery.Cut) ||
		!readContextRecoveryWatermark(fields["boundary"], &recovery.Boundary) ||
		!fields.read("status", &recovery.Status) {
		return ContextRecovery{}, protocolField("context recovery")
	}
	cut, boundary := recovery.Cut, recovery.Boundary
	if boundary.Sequence != cut.Sequence+1 || boundary.End <= cut.End || current.Sequence < boundary.Sequence ||
		current.Sequence == boundary.Sequence && (current.End != boundary.End || current.SHA256 != boundary.SHA256) ||
		current.Sequence > boundary.Sequence && current.End <= boundary.End {
		return ContextRecovery{}, protocolField("context recovery boundary")
	}
	phase := contextRecoveryPhase(recovery.Status)
	if phase == 0 || phase < 3 && current.Active ||
		phase == 2 && current.Sequence == boundary.Sequence {
		return ContextRecovery{}, protocolField("context recovery state")
	}
	if previous != (ContextRecovery{}) {
		if phase < contextRecoveryPhase(previous.Status) {
			return ContextRecovery{}, protocolField("context recovery phase regressed")
		}
		previous.Status = recovery.Status
		if recovery != previous {
			return ContextRecovery{}, protocolField("context recovery binding changed")
		}
	}
	return recovery, nil
}

func readContextRecoveryWatermark(raw []byte, value *DirectWatermark) bool {
	fields, err := decodeObject(raw)
	return err == nil && len(fields) == 3 && fields.read("seq", &value.Sequence) &&
		fields.read("end", &value.End) && fields.read("sha256", &value.SHA256) &&
		value.Sequence > 0 && value.End > 0 && validJournalBoundary(value.Sequence, value.End, value.SHA256)
}

func contextRecoveryPhase(status string) int {
	switch status {
	case "held":
		return 1
	case "joining":
		return 2
	case "released":
		return 3
	default:
		return 0
	}
}

// VerifyInitialRecovery checks the first state before admitting the launch.
// Later passive reads can observe durable connection events before JOIN.
func (s State) VerifyInitialRecovery(operation, predecessor, configuration, role string, cut DirectWatermark) error {
	r := s.ContextRecovery
	if r.Status != "held" || r.Operation != operation || r.Predecessor != predecessor ||
		r.ConfigSHA256 != configuration || r.Role != role || r.Cut != cut || s.Active ||
		s.Sequence != r.Boundary.Sequence || s.End != r.Boundary.End || s.SHA256 != r.Boundary.SHA256 {
		return protocolField("held context recovery binding")
	}
	return nil
}

// ReleaseContextRecovery issues a previously recorded receipt for this exact
// owner and joining boundary. The caller must prove Room RUN and protection
// under admission first. After any issue, including a lost reply, reconcile
// through passive proof of the same owner and operation before opening ingress.
func (c *Client) ReleaseContextRecovery(ctx context.Context, controller Controller, owner Identity,
	target ContextRecovery, receiptID string,
) error {
	if owner != c.identity {
		return ErrIdentity
	}
	ref := ContextRecoveryReleaseRef{RequestID: receiptID, Generation: controller.Generation, Owner: owner, Recovery: target}
	if !ref.valid() {
		return ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if err := c.checkController(controller, ContextRecoveryCapability); err != nil {
		return err
	}
	if c.pendingID != "" {
		return ErrPendingReceipt
	}
	if c.contextRecoveryReleaseIssued {
		return ErrInProgress
	}
	if c.state.ContextRecovery != target {
		return ErrRefused
	}
	c.contextRecoveryReleaseIssued = true
	if err := c.send(ctx, map[string]any{
		"type": contextRecoveryReleaseCommand, "id": receiptID, "generation": c.generation,
		"session": owner.SessionID, "instance": owner.InstanceID, "operation": target.Operation,
		"predecessor": target.Predecessor, "config_sha256": target.ConfigSHA256, "role": target.Role,
		"cut": target.Cut, "boundary": target.Boundary,
	}); err != nil {
		return err
	}
	for {
		reply, err := c.expect(ctx, "result", receiptID)
		if err != nil {
			return err
		}
		status, err := decodeContextRecoveryRelease(reply, ref, false)
		if err != nil {
			return c.fail(ctx, err)
		}
		if status == Pending {
			continue
		}
		if status == Committed {
			return nil
		}
		return ErrRefused
	}
}

// LookupContextRecoveryRelease confirms the previously issued exact native
// receipt without acquiring a controller or sending the release again.
func (c *Client) LookupContextRecoveryRelease(ctx context.Context, ref ContextRecoveryReleaseRef) error {
	if ref.Owner != c.identity {
		return ErrIdentity
	}
	if !ref.valid() {
		return ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if !c.Supports(ContextRecoveryCapability) {
		return ErrUnsupported
	}
	reply, err := c.lookupResult(ctx, ref.RequestID)
	if err != nil {
		return err
	}
	status, err := decodeContextRecoveryRelease(reply, ref, true)
	if err != nil {
		return c.fail(ctx, err)
	}
	switch status {
	case Committed:
		return nil
	case Pending:
		return ErrPendingReceipt
	default:
		return ErrRefused
	}
}

func decodeContextRecoveryRelease(reply message, ref ContextRecoveryReleaseRef, lookup bool) (ReceiptStatus, error) {
	var id, operation string
	var status ReceiptStatus
	if !reply.read("id", &id) || id != ref.RequestID || !reply.read("status", &status) {
		return "", protocolField("context recovery release identity")
	}
	if lookup && status == Unknown && len(reply) == 3 {
		return status, nil
	}
	if !reply.read("operation", &operation) || operation != contextRecoveryReleaseCommand ||
		!matchesRecoveryReleaseExpected(reply["expected"], ref.Generation, ref.Owner, ref.Recovery) {
		return "", protocolField("context recovery release receipt")
	}
	if status == Pending && len(reply) == 5 {
		return status, nil
	}
	var cleared, seq uint64
	var event string
	if len(reply) != 8 || !reply.read("draft_cleared", &cleared) || cleared != 0 ||
		!reply.read("seq", &seq) || seq != 0 || !reply.read("event", &event) ||
		!(status == Committed && event == "" || status == Rejected && event != "" && len(event) <= maxDirectDetailBytes) {
		return "", protocolField("context recovery release result")
	}
	return status, nil
}

func matchesRecoveryReleaseExpected(raw []byte, generation uint64, owner Identity, target ContextRecovery) bool {
	fields, err := decodeObject(raw)
	var got ContextRecovery
	var who Identity
	var boundGeneration uint64
	return err == nil && len(fields) == 9 && fields.read("generation", &boundGeneration) && boundGeneration == generation &&
		fields.read("session", &who.SessionID) && fields.read("instance", &who.InstanceID) && who == owner &&
		fields.read("operation", &got.Operation) && fields.read("predecessor", &got.Predecessor) &&
		fields.read("config_sha256", &got.ConfigSHA256) && fields.read("role", &got.Role) &&
		readContextRecoveryWatermark(fields["cut"], &got.Cut) &&
		readContextRecoveryWatermark(fields["boundary"], &got.Boundary) &&
		got.Operation == target.Operation && got.Predecessor == target.Predecessor &&
		got.ConfigSHA256 == target.ConfigSHA256 && got.Role == target.Role &&
		got.Cut == target.Cut && got.Boundary == target.Boundary
}

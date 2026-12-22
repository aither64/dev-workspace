package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
)

// PublicFailedDirectInput is the prior committed plain Direct identified by
// the delivery inventory. The helper proves its role in the final failed turn.
type PublicFailedDirectInput struct {
	Sequence    uint64
	Predecessor Watermark
	WireSHA256  string
	RequestID   string
	InstanceID  string
}

type publicFailedDirectSelection struct {
	Sequence    uint64          `json:"seq"`
	Predecessor helperWatermark `json:"predecessor"`
	WireSHA256  string          `json:"wire_sha256"`
	RequestID   string          `json:"request_id,omitempty"`
	InstanceID  string          `json:"instance,omitempty"`
}

type publicFailedDirectRequest struct {
	publicDisplayRequest
	FailedDirect publicFailedDirectSelection `json:"failed_direct"`
}

const failedDirectRequestBytes = 256
const failedDirectIdentityBytes = len(`,"request_id":"","instance":""`) + 2*32

func (input PublicFailedDirectInput) selection(mode FailedDirectProofMode) (publicFailedDirectSelection, int, error) {
	if !lowerHex(input.RequestID, 32) || !lowerHex(input.InstanceID, 32) {
		return publicFailedDirectSelection{}, 0, ErrSourceLost
	}
	selected := publicFailedDirectSelection{
		Sequence: input.Sequence, Predecessor: helperWatermark(input.Predecessor), WireSHA256: input.WireSHA256,
	}
	limit := helperRequestBytes + failedDirectRequestBytes
	switch mode {
	case FailedDirectLegacy:
	case FailedDirectBound:
		selected.RequestID, selected.InstanceID = input.RequestID, input.InstanceID
		limit += failedDirectIdentityBytes
	default:
		return publicFailedDirectSelection{}, 0, ErrSourceLost
	}
	return selected, limit, nil
}

// VerifyPublicFailedDirect verifies the exact idle cut. It returns no rows or
// diagnostic text and grants no input authority.
func (p *HelperPool) VerifyPublicFailedDirect(ctx context.Context, admission PublicDisplayAdmission,
	input PublicFailedDirectInput, mode FailedDirectProofMode,
) error {
	if admission.Pin == nil || admission.ActivePin != nil || admission.Conversation.Member != "lead" ||
		admission.Startup.Valid() || admission.ManagedPlain != nil || input.Predecessor.Sequence < admission.InitialSequence ||
		!input.Predecessor.valid() || input.Sequence <= input.Predecessor.Sequence ||
		input.Sequence-input.Predecessor.Sequence != 1 || !lowerHex(input.WireSHA256, 64) {
		return ErrSourceLost
	}
	selected, limit, err := input.selection(mode)
	if err != nil {
		return err
	}
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return err
	}
	helper := source.helper
	snapshot, bound := helper.key.protected.source, helper.pagingBound
	if input.Sequence >= bound.Sequence || input.Predecessor.End >= bound.End {
		return ErrSourceLost
	}
	for _, file := range admission.PrivateInputs {
		if file.Sequence == input.Sequence {
			return ErrSourceLost
		}
	}
	request := publicFailedDirectRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: helperWatermark(bound),
			Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
			Through: bound.Sequence, InputSHA: source.inputSHA256},
		FailedDirect: selected,
	}
	return source.verifyFailedDirect(ctx, request, limit)
}

func (source publicDisplaySource) verifyFailedDirect(ctx context.Context, request publicFailedDirectRequest, limit int) error {
	var refusal error
	_, err := runHelper(ctx, source.helper, false, func(slot *helperSlot) (struct{}, error) {
		fields, err := slot.child.exchangeProtectedLimit(request, limit)
		if err != nil {
			return struct{}{}, err
		}
		err = decodePublicFailedDirect(fields, source.helper.key.ref.NativeID, request)
		if errors.Is(err, ErrProtectedUnsupported) || errors.Is(err, ErrProtectedCoverage) || errors.Is(err, ErrHelperLimit) {
			// An expected negative predicate leaves the warm display helper
			// usable for Older. A malformed exchange still retires it.
			refusal = err
			return struct{}{}, nil
		}
		return struct{}{}, err
	})
	if err != nil {
		return err
	}
	return refusal
}

func decodePublicFailedDirect(fields helperFields, session string, request publicFailedDirectRequest) error {
	var kind, owner, turn string
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return protectedRefusal(fields, kind)
	}
	echo, err := json.Marshal(request)
	bound, ok := readHelperWatermark(fields["page_watermark"])
	var sequence uint64
	if kind != "protected_failed_direct" || len(fields) != 6 ||
		!fields.read("session", &owner) || owner != session || err != nil ||
		!bytes.Equal(fields["request"], echo) || !ok || helperWatermark(bound) != request.Watermark ||
		!fields.read("turn_id", &turn) || !lowerHex(turn, 32) ||
		!fields.read("failed_seq", &sequence) || sequence <= request.FailedDirect.Sequence || sequence > bound.Sequence ||
		(request.FailedDirect.RequestID != "" && sequence == bound.Sequence) {
		return ErrSourceLost
	}
	return nil
}

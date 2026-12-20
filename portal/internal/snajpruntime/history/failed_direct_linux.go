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
}

type publicFailedDirectSelection struct {
	Sequence    uint64          `json:"seq"`
	Predecessor helperWatermark `json:"predecessor"`
	WireSHA256  string          `json:"wire_sha256"`
}

type publicFailedDirectRequest struct {
	publicDisplayRequest
	FailedDirect publicFailedDirectSelection `json:"failed_direct"`
}

const failedDirectRequestBytes = 256

// VerifyPublicFailedDirect verifies the exact idle cut. It returns no rows or
// diagnostic text and grants no input authority.
func (p *HelperPool) VerifyPublicFailedDirect(ctx context.Context, admission PublicDisplayAdmission, input PublicFailedDirectInput) error {
	if admission.Pin == nil || admission.ActivePin != nil || admission.Conversation.Member != "lead" ||
		admission.Startup.Valid() || admission.ManagedPlain != nil || input.Predecessor.Sequence < admission.InitialSequence ||
		!input.Predecessor.valid() || input.Sequence <= input.Predecessor.Sequence ||
		input.Sequence-input.Predecessor.Sequence != 1 || !lowerHex(input.WireSHA256, 64) {
		return ErrSourceLost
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
		FailedDirect: publicFailedDirectSelection{input.Sequence, helperWatermark(input.Predecessor), input.WireSHA256},
	}
	var refusal error
	_, err = runHelper(ctx, helper, false, func(slot *helperSlot) (struct{}, error) {
		fields, err := slot.child.exchangeProtectedLimit(request, helperRequestBytes+failedDirectRequestBytes)
		if err != nil {
			return struct{}{}, err
		}
		err = decodePublicFailedDirect(fields, admission.Conversation.NativeID, request)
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
		!fields.read("failed_seq", &sequence) || sequence <= request.FailedDirect.Sequence || sequence > bound.Sequence {
		return ErrSourceLost
	}
	return nil
}

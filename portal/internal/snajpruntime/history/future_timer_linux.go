package history

import (
	"context"
	"errors"
	"time"
)

type publicFutureTimerRequest struct {
	publicDisplayRequest
	FutureTimer uint8 `json:"future_timer"`
}

// VerifyPublicFutureTimer observes an idle lead at its exact pinned cut. The
// native reader supplies only the earliest proved deadline, never a timer ID
// or payload. This result grants no input authority.
func (p *HelperPool) VerifyPublicFutureTimer(ctx context.Context, admission PublicDisplayAdmission) (time.Time, error) {
	if !admission.TimerWakes || admission.Pin == nil || admission.ActivePin != nil ||
		admission.Conversation.Member != "lead" || admission.Startup.Valid() ||
		admission.MemberRoom != "" || admission.DisplayCeiling != (Watermark{}) {
		return time.Time{}, ErrSourceLost
	}
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return time.Time{}, err
	}
	helper := source.helper
	snapshot, bound := helper.key.protected.source, helper.pagingBound
	request := publicFutureTimerRequest{
		publicDisplayRequest: publicDisplayRequest{Watermark: helperWatermark(bound),
			Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
			Through: bound.Sequence, InputSHA: source.inputSHA256},
		FutureTimer: 1,
	}
	var refusal error
	due, err := runHelper(ctx, helper, false, func(slot *helperSlot) (time.Time, error) {
		if !slot.child.timerWakes {
			refusal = ErrProtectedUnsupported
			return time.Time{}, nil
		}
		fields, err := slot.child.exchangeProtectedLimit(request, helperRequestBytes+len(`,"future_timer":1`))
		if err != nil {
			return time.Time{}, err
		}
		due, err := decodePublicFutureTimer(fields, admission.Conversation.NativeID, request)
		if errors.Is(err, ErrProtectedUnsupported) || errors.Is(err, ErrProtectedCoverage) || errors.Is(err, ErrHelperLimit) {
			refusal = err
			return time.Time{}, nil
		}
		return due, err
	})
	if err != nil {
		return time.Time{}, err
	}
	return due, refusal
}

func decodePublicFutureTimer(fields helperFields, session string, req publicFutureTimerRequest) (time.Time, error) {
	var kind, owner string
	var dueMS *int64
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return time.Time{}, protectedRefusal(fields, kind)
	}
	echo := readProtectedObject(fields["request"], 7)
	bound, boundOK := readHelperWatermark(fields["page_watermark"])
	watermark, watermarkOK := readHelperWatermark(echo["watermark"])
	var through, before uint64
	var inputSHA string
	var futureTimer uint8
	if kind != "protected_future_timer" || len(fields) != 5 ||
		!fields.read("session", &owner) || owner != session ||
		!boundOK || helperWatermark(bound) != req.Watermark ||
		len(echo) != 7 || !watermarkOK || helperWatermark(watermark) != req.Watermark ||
		!echoesProtectedFile(echo["directory"], req.Directory) || !echoesProtectedFile(echo["journal"], req.Journal) ||
		!echo.read("through", &through) || through != req.Through || !echo.read("before", &before) || before != req.Before ||
		!echo.read("input_sha256", &inputSHA) || inputSHA != req.InputSHA ||
		!echo.read("future_timer", &futureTimer) || futureTimer != 1 || futureTimer != req.FutureTimer ||
		!fields.read("due_ms", &dueMS) || dueMS == nil || *dueMS < 0 {
		return time.Time{}, ErrSourceLost
	}
	if *dueMS == 0 {
		return time.Time{}, nil
	}
	return time.UnixMilli(*dueMS), nil
}

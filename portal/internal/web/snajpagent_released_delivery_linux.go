//go:build linux

package web

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

// readSnajpagentPriorDurableReceipt uses the exact v2 intake row and the
// already admitted current lead's issuer chain. It reads no native socket
// and leaves the physical intake head under its existing owner.
func readSnajpagentPriorDurableReceipt(ctx context.Context, lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore,
	row inputdelivery.ManagedIntake, continuity sessionlaunch.WriterContinuity, check func(context.Context) error,
) (sessionview.DirectReceipt, error) {
	var zero sessionview.DirectReceipt
	if lead == nil || store == nil || check == nil || check(ctx) != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	ref, dest := lead.audience.handle.Conversation, row.Destination
	if ref.Member != "lead" || continuity.Owner != lead.custody.Owner ||
		dest.OwnerInstance == lead.custody.Owner.InstanceID || dest.Handle.Conversation != ref ||
		dest.Handle.Generation != dest.OwnerInstance || dest.ReceiptID != lead.receipt.ReceiptID ||
		dest.ReceiptSHA256 != lead.audience.receiptSHA256 || dest.DeletionEpoch != lead.audience.deletionEpoch ||
		dest.BindingRevision != lead.originalBinding.Revision ||
		row.Key.Session != ref.Session || row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation ||
		row.Request == nil || row.Request.Mode != inputdelivery.ManagedIntakeSend || len(row.Request.AttachmentIDs) != 0 ||
		(row.State != inputdelivery.ManagedIntakeSent && row.State != inputdelivery.ManagedIntakeNotSent &&
			row.State != inputdelivery.ManagedIntakeDispatching) {
		return zero, inputdelivery.ErrConflict
	}
	attempt, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return zero, err
	}
	receipt, err := snajpagentDurableSavedDirect(ctx, store, row, attempt)
	if err != nil || ((row.State == inputdelivery.ManagedIntakeNotSent && receipt.Status != sessionview.Rejected) ||
		(row.State != inputdelivery.ManagedIntakeNotSent && receipt.Status != sessionview.Committed)) {
		return zero, inputdelivery.ErrConflict
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(attempt.Intent.Detail, &detail) != nil {
		return zero, inputdelivery.ErrConflict
	}
	issuer := ownerlaunch.Owner{SessionID: receipt.Request.Owner.SessionID, InstanceID: receipt.Request.Owner.InstanceID,
		PID: detail.PID, StartTicks: detail.Start, BootID: detail.Boot}
	boundary := slices.IndexFunc(continuity.Intervals, func(interval sessionlaunch.WriterInterval) bool {
		return interval.RecoveryBoundary != nil
	})
	if boundary < 0 || !slices.ContainsFunc(continuity.Intervals[boundary:], func(interval sessionlaunch.WriterInterval) bool {
		return interval.Owner == issuer
	}) || !snajpagentHistoricalDeliveryInterval(continuity, lead.originalBinding, ref, attempt, issuer) {
		return zero, inputdelivery.ErrConflict
	}
	b := *continuity.Intervals[boundary].RecoveryBoundary
	if !snajpagentBoundFollows(ownerlaunch.JournalSnapshot{Sequence: b.Sequence, End: b.End, SHA256: b.SHA256},
		stop.Bound(attempt.Intent.Frontier)) {
		return zero, inputdelivery.ErrConflict
	}
	current, err := store.LoadIntakeAttempt(ctx, row)
	if err != nil || !reflect.DeepEqual(current, attempt) || check(ctx) != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return receipt, nil
}

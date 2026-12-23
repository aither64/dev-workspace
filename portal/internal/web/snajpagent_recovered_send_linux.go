package web

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentRecoveredSend struct {
	writers   sessionlaunch.WriterContinuity
	boundary  sessionview.DirectWatermark
	operation string
	check     func(context.Context) error
	checkRoom func(context.Context) error
}

// The separate installed capability qualifies a measured lasting writer and
// interval reader. Retained custody alone never enables native issue.
func (s *Server) openSnajpagentRecoveredSend(ctx context.Context, lead *snajpagentHistoryLead) (*snajpagentRecoveredSend, error) {
	installed := s.config.SnajpagentNew
	worker := lead.custody.Spec.Worker
	if !lead.recovered || !lead.teamHeld || lead.team == nil || !worker.FixedPrimarySelection || worker.NativeDirect ||
		lead.receipt.Request.Team == nil || lead.receipt.Request.WholeFork != nil || lead.audience.handle.Conversation.Member != "lead" ||
		!s.snajpagentDurableSendConfigured() || installed.CheckRecoveredDurableSend == nil ||
		installed.OpenRecoveryHistory == nil || installed.OpenRecoveryIntervalReader == nil ||
		installed.RecoveryWriterBoundaries == nil || lead.checkRecovery == nil {
		return nil, sessionlaunch.ErrHeld
	}
	scope := lead.audience.receipt
	app := lead.custody.Spec.Descriptor.AppStorePath
	read := func(ctx context.Context) error {
		_, err := lead.admit(ctx, scope)
		return err
	}
	check := func(ctx context.Context) error {
		current, err := lead.reopen(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, lead.custody) {
			return sessionlaunch.ErrHeld
		}
		reader, err := installed.OpenRecoveryIntervalReader(ctx, app, filepath.Join(app, "bin", "snajpagent"))
		if err != nil || reader == "" {
			return sessionlaunch.ErrHeld
		}
		return installed.CheckRecoveredDurableSend(ctx, app, reader)
	}
	if err := check(ctx); err != nil {
		return nil, err
	}

	// The lineage proof is the same one used by the retained command. A
	// receipt lookup must work while the current protected turn is active.
	release, err := openSnajpagentReleasedWriter(ctx, scope, lead.custody, read, installed.RecoveryWriterBoundaries)
	if err != nil || release.Writers.Owner != lead.custody.Owner || len(release.Boundaries) == 0 {
		return nil, sessionlaunch.ErrHeld
	}
	// The provider verifies native terminal order: Startup seats, then lead.
	boundary := release.Boundaries[len(release.Boundaries)-1].Boundary
	if boundary.Sequence == 0 || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, err
	}
	checkRoom := func(ctx context.Context) error {
		roster, err := teams.LoadSnajpagentRoomRecovery(scope.Slug)
		if err != nil || roster.VerifyBinding(lead.originalBinding, lead.binding) != nil ||
			roster.RoomIRC == nil || roster.RoomIRC.Recovery == nil ||
			roster.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomDesired || roster.RoomIRC.State != "enabled" ||
			roster.RoomIRC.SupervisorSHA256 != inputdelivery.Digest(lead.custody.Supervisor.WorkerHost()) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return &snajpagentRecoveredSend{
		writers: release.Writers, boundary: boundary, operation: release.Source.Operation, check: check, checkRoom: checkRoom,
	}, nil
}

func (p *snajpagentRecoveredSend) browserKey(lead *snajpagentHistoryLead) string {
	scope := lead.audience
	return inputdelivery.Digest([]any{"snajpagent-recovered-durable-browser-v1", scope.handle,
		scope.receiptSHA256, scope.deletionEpoch, p.operation, p.boundary})
}

func (p *snajpagentRecoveredSend) policyDigest(policy string) string {
	return inputdelivery.Digest([]any{"snajpagent-recovered-durable-policy-v1", policy, p.writers.Owner, p.operation, p.boundary})
}

// A fresh frame requires the admitted post-B cut of this exact writer.
// Status recovery deliberately does not require the writer to be idle.
func (s *Server) openSnajpagentRecoveredSendCut(ctx context.Context, lead *snajpagentHistoryLead,
	proof *snajpagentRecoveredSend,
) (*SnajpagentRecoveryHistoryProjection, error) {
	seat := SnajpagentRecoveryHistorySeat{
		Scope: lead.audience.receipt, Lead: lead.custody, Conversation: lead.audience.handle.Conversation,
		recovered: true, check: proof.check,
	}
	p, err := s.openSnajpagentRecoveryHistory(ctx, seat, true)
	if err != nil {
		return nil, err
	}
	if p.Close == nil || p.Recheck == nil || p.Admission.Pin == nil ||
		p.Admission.Conversation != seat.Conversation || p.Admission.Owner != lead.custody.Owner ||
		p.ReceiptSHA256 != lead.audience.receiptSHA256 || p.Admission.Operation != proof.operation ||
		p.Admission.Boundary != history.Watermark(proof.boundary) {
		if p.Close != nil {
			p.Close()
		}
		return nil, sessionlaunch.ErrHeld
	}
	return p, nil
}

func (op *snajpagentDurableSendRequest) hasPriorIntakeHead(rows []inputdelivery.ManagedIntake) bool {
	for _, row := range rows {
		if row.Head && row.Destination.Handle != op.lead.audience.handle {
			return true
		}
	}
	return false
}

func snajpagentRecoveredPlainIntake(request *inputdelivery.ManagedIntakeRequest) bool {
	return request != nil && request.Mode == inputdelivery.ManagedIntakeSend && request.TurnID == "" &&
		len(request.AttachmentIDs) == 0 && validSnajpagentOrdinaryText(request.Message)
}

func (op *snajpagentDurableSendRequest) checkRecoveredSendStatus(ctx context.Context, row inputdelivery.ManagedIntake) error {
	lead := op.lead
	dest := row.Destination
	if row.Key != op.key(row.Key.ID) || dest.Handle != lead.audience.handle ||
		dest.Handle.Generation != dest.OwnerInstance || dest.ReceiptID != lead.receipt.ReceiptID ||
		dest.ReceiptSHA256 != lead.audience.receiptSHA256 || dest.DeletionEpoch != lead.audience.deletionEpoch ||
		dest.BindingRevision != lead.originalBinding.Revision {
		return inputdelivery.ErrNotFound
	}
	if row.Request == nil {
		if row.State == inputdelivery.ManagedIntakeDropped {
			return nil
		}
		return inputdelivery.ErrNotFound
	}
	if !snajpagentRecoveredPlainIntake(row.Request) {
		return inputdelivery.ErrNotFound
	}
	if row.Attempt == 0 {
		return nil
	}
	attempt, err := op.store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return err
	}
	if _, err := snajpagentDurableSavedDirect(ctx, op.store, row, attempt); err != nil {
		return err
	}
	writers := op.recoveredSend.writers
	issuer, ok := writers.ClaimedBy(attempt.Claim.SessionID, attempt.Claim.InstanceID)
	var detail snajpagentDirectIntentDetail
	if !ok || issuer.Owner.InstanceID != dest.OwnerInstance ||
		json.Unmarshal(attempt.Intent.Detail, &detail) != nil || detail.PID != issuer.Owner.PID ||
		detail.Start != issuer.Owner.StartTicks || detail.Boot != issuer.Owner.BootID ||
		!issuer.ContainsFrontier(sessionview.DirectWatermark(attempt.Intent.Frontier)) ||
		attempt.Intent.Frontier.Sequence < op.recoveredSend.boundary.Sequence {
		return inputdelivery.ErrNotFound
	}
	return nil
}

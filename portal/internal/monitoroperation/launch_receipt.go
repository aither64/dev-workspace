package monitoroperation

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func launchReceiptRequest(op Operation) (LaunchReceiptRequest, error) {
	if op.Pi != nil || op.Launch.State != "submitting" || op.Launch.Receipt != nil ||
		!op.Launch.CreateAttempted || !op.Launch.BootstrapAttempted ||
		op.Launch.ActivatedEpoch != op.Owner.SocketEpoch {
		return LaunchReceiptRequest{}, errors.New("monitor launch has no durable bootstrap and activation identity")
	}
	launch := cloneOperation(op).Launch
	request := LaunchReceiptRequest{
		Workspace: op.Workspace, Owner: op.Owner, OperationID: op.ID, ProjectID: launch.ProjectID,
		ThreadID: launch.ThreadID, BootstrapMarker: launch.BootstrapMarker, Envelope: launch.Envelope,
		MessageID: launch.MessageID, Options: launch.Options,
	}
	return request, request.validate()
}

func (r LaunchReceiptRequest) validate() error {
	u := r.Owner
	if !canonicalPath(r.Workspace) || !canonicalPath(u.Socket) || !session.ValidSlug(u.Slug) ||
		u.RuntimeSchema < 1 || !validOwnerLead(u) || u.SocketEpoch == "" || u.RootThreadID == "" || u.Incarnation == "" ||
		u.RuntimeSchema >= 3 && u.Provider == "" || !validID(r.OperationID) || !validID(r.ProjectID) ||
		r.ThreadID == "" || r.ThreadID == u.RootThreadID || r.ThreadID == u.LeadTarget() ||
		r.BootstrapMarker != utilityBootstrapMarker(r.OperationID, r.ThreadID) ||
		r.MessageID != derivedID(r.OperationID, "launch") || r.Envelope == "" || !bounded(r.Envelope, 40*1024) {
		return errors.New("monitor launch proof has incomplete identity")
	}
	return nil
}

func matchesUtilityIdentity(metadata codex.ThreadMetadata, thread, cwd string) bool {
	return metadata.ID == thread && metadata.Cwd == cwd && metadata.Source == "vscode" && metadata.ForkedFromID == ""
}

// LookupLaunchReceipt obtains evidence only. A matching provider relies on
// the durable submitting record for bootstrap proof. The schema-4 predecessor
// exception verifies that exact marker again and confers no execution authority.
func LookupLaunchReceipt(ctx context.Context, client LaunchReceiptReader, request LaunchReceiptRequest) (LaunchReceiptResult, error) {
	return lookupLaunchReceipt(ctx, client, request, true)
}

func lookupLaunchReceipt(ctx context.Context, client LaunchReceiptReader, request LaunchReceiptRequest, allowPredecessor bool) (LaunchReceiptResult, error) {
	if err := request.validate(); err != nil {
		return LaunchReceiptResult{}, err
	}
	if client == nil {
		return LaunchReceiptResult{}, errors.New("monitor launch receipt namespace is unavailable")
	}
	project, err := client.ReadProject(ctx, request.ProjectID)
	if err != nil || project.ID != request.ProjectID || project.Name != "monitor "+request.OperationID {
		return LaunchReceiptResult{}, errors.Join(err, errors.New("monitor submission project identity changed"))
	}
	cwd := filepath.Join(request.Workspace, "work", request.Owner.Slug)
	thread, err := client.ReadThreadMetadata(ctx, request.ThreadID, true)
	if err != nil || !matchesUtilityIdentity(thread, request.ThreadID, cwd) || thread.ProjectID == nil || *thread.ProjectID != request.ProjectID {
		return LaunchReceiptResult{}, errors.Join(err, errors.New("monitor submission thread identity changed"))
	}
	if request.Owner.RuntimeSchema >= 3 && thread.ModelProvider != request.Owner.Provider {
		if !allowPredecessor || request.Owner.RuntimeSchema != 4 || thread.ModelProvider == "" {
			return LaunchReceiptResult{}, errors.New("monitor submission provider identity changed")
		}
		if err := client.VerifyHeadlessBootstrap(ctx, request.ThreadID, cwd, request.ProjectID, request.BootstrapMarker); err != nil {
			return LaunchReceiptResult{}, err
		}
	}
	receipt, found, err := client.ReconcileSendWithOptions(ctx, request.ThreadID, request.Envelope, request.MessageID, "monitor-launch:"+request.OperationID, request.Options)
	if ctx.Err() != nil {
		return LaunchReceiptResult{}, ctx.Err()
	}
	if err != nil {
		return LaunchReceiptResult{}, err
	}
	if !found && receipt == (codex.SendReceipt{}) {
		return LaunchReceiptResult{State: "unwritten"}, nil
	}
	result := LaunchReceiptResult{State: "accepted", Receipt: &receipt}
	if !found || !result.validFor(request) {
		return LaunchReceiptResult{}, errors.New("monitor launch receipt is not an exact started turn")
	}
	return result, nil
}

func (r LaunchReceiptResult) validFor(request LaunchReceiptRequest) bool {
	switch r.State {
	case "unwritten":
		return r.Receipt == nil
	case "accepted":
		receipt := r.Receipt
		return receipt != nil && receipt.ClientUserMessageID == request.MessageID && receipt.TurnID != "" && !receipt.Steered && receipt.QueuedSubmissionID == ""
	default:
		return false
	}
}

func reconcileLaunchAssignment(ctx context.Context, tx *Transaction, client LaunchReceiptReader, allowPredecessor bool) error {
	request, err := launchReceiptRequest(*tx.Operation)
	if err != nil {
		return err
	}
	result, err := lookupLaunchReceipt(ctx, client, request, allowPredecessor)
	if err != nil {
		return err
	}
	return applyLaunchReceipt(ctx, tx, request, result)
}

func applyLaunchReceipt(ctx context.Context, tx *Transaction, request LaunchReceiptRequest, result LaunchReceiptResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !result.validFor(request) {
		return errors.New("monitor launch proof result is invalid")
	}
	if result.Receipt != nil {
		return saveLaunchReceipt(tx, *result.Receipt)
	}
	state := "unsubmitted"
	if tx.Operation.CanceledAt != nil || tx.Operation.Disposition != "" {
		state = "canceled-unsent"
	}
	return markLaunchUnsubmitted(tx, state, "")
}

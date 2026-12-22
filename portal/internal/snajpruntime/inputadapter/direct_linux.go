package inputadapter

import (
	"context"
	"errors"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// DirectAdapter binds a one-shot conditional submission. The caller owns the
// client, controller, frozen issuance and any saved scoped receipts.
type DirectAdapter struct {
	bound   *Adapter
	request sessionview.DirectRequest
}

// DirectResult carries the strongest scoped receipt separately from the latest
// authorized outcome. Native is empty until a scoped receipt is observed.
type DirectResult struct {
	backend.SendResult
	Native sessionview.DirectReceipt
}

const (
	directUnscoped = iota
	directPending
	directUncertain
	directProved
)

// BindDirect freezes the original lease generation and exact journal boundary.
// The caller acquires the lease on its attested client before claiming issuance.
func BindDirect(target Target, original Attempt, generation uint64, watermark sessionview.DirectWatermark,
	protectedDirectRevision ...string) (*DirectAdapter, error) {
	bound, err := Bind(target, original)
	if err != nil {
		return nil, err
	}
	if original.Request.Delivery != "" || original.Request.ActionContext != "" {
		return nil, sessionview.ErrUnsupported
	}
	request, err := sessionview.NewDirectRequest(sessionview.Identity{
		SessionID: original.Identity.ConversationID, InstanceID: original.OwnerInstance,
	}, original.Request.ClientUserMessageID, generation, watermark, original.Request.Message,
		protectedDirectRevision...)
	if err != nil {
		return nil, err
	}
	request.PrivateInputSHA256 = original.PrivateInputSHA256
	return &DirectAdapter{bound: bound, request: request}, nil
}

// DispatchClient sends once on the caller's existing controller. The caller
// retains a scoped Pending result before entering AwaitClient.
func (a *DirectAdapter) DispatchClient(ctx context.Context, identity backend.Identity,
	client *sessionview.Client, controller sessionview.Controller, recheck func(context.Context) error) (DirectResult, error) {
	if err := a.checkClient(identity, client, recheck, true); err != nil {
		return directResultOf(backend.Unknown), err
	}
	if err := checkClient(ctx, recheck); err != nil {
		return directResultOf(backend.NotSubmitted), err
	}
	var receipt sessionview.DirectReceipt
	var err error
	if private := a.bound.original.PrivateInput; private != nil {
		receipt, err = client.SubmitPrivateDirect(ctx, controller, a.request, a.bound.original.Request.Message, *private)
	} else {
		receipt, err = client.SubmitDirect(ctx, controller, a.request, a.bound.original.Request.Message)
	}
	changed := checkClient(ctx, recheck)
	if err != nil && receipt == (sessionview.DirectReceipt{}) {
		return directResultOf(backend.NotSubmitted), errors.Join(err, changed)
	}
	return directObservation(sessionview.DirectReceipt{}, receipt, err, changed)
}

// AwaitClient waits for a pushed settlement on the same connection. A failed
// wait preserves the caller's original scoped Pending observation.
func (a *DirectAdapter) AwaitClient(ctx context.Context, identity backend.Identity, client *sessionview.Client,
	pending sessionview.DirectReceipt, recheck func(context.Context) error) (DirectResult, error) {
	if pending.Status != sessionview.Pending || !pending.ScopedFor(a.request) {
		return directResultOf(backend.Unknown), sessionview.ErrInvalidInput
	}
	if err := a.checkClient(identity, client, recheck, true); err != nil {
		return directObservation(pending, sessionview.DirectReceipt{}, err, nil)
	}
	if err := checkClient(ctx, recheck); err != nil {
		return directObservation(pending, sessionview.DirectReceipt{}, err, nil)
	}
	receipt, err := client.AwaitDirectReceipt(ctx, a.request)
	return directObservation(pending, receipt, err, checkClient(ctx, recheck))
}

// LookupClient passively asks the original owner for one request ID. The
// caller may supply its strongest saved scoped receipt or a zero receipt.
// An unscoped miss changes neither the saved witness nor dispatch authority.
func (a *DirectAdapter) LookupClient(ctx context.Context, identity backend.Identity, client *sessionview.Client,
	saved sessionview.DirectReceipt, recheck func(context.Context) error) (DirectResult, error) {
	result, _, err := a.lookupClient(ctx, identity, client, saved, nil, recheck)
	return result, err
}

// LookupClientBeforeAdmission is for an issued Direct with no saved receipt
// on an attested writer that retains receipts for the lifetime of the instance.
// The caller must fence competing admissions and read fresh controller status
// for that same owner. Only a detached status followed by a bare miss proves
// the original controller ceased to hold input control without admitting the
// request. A failed status read still allows ordinary receipt reconciliation.
func (a *DirectAdapter) LookupClientBeforeAdmission(ctx context.Context, identity backend.Identity, client *sessionview.Client,
	readAttached func(context.Context) (bool, error), recheck func(context.Context) error) (DirectResult, bool, error) {
	return a.lookupClient(ctx, identity, client, sessionview.DirectReceipt{}, readAttached, recheck)
}

func (a *DirectAdapter) lookupClient(ctx context.Context, identity backend.Identity, client *sessionview.Client,
	saved sessionview.DirectReceipt, readAttached func(context.Context) (bool, error),
	recheck func(context.Context) error) (DirectResult, bool, error) {
	if saved != (sessionview.DirectReceipt{}) && !saved.ScopedFor(a.request) {
		return directResultOf(backend.Unknown), false, sessionview.ErrInvalidInput
	}
	if err := a.checkClient(identity, client, recheck, false); err != nil {
		result, err := directObservation(saved, sessionview.DirectReceipt{}, err, nil)
		return result, false, err
	}
	if err := checkClient(ctx, recheck); err != nil {
		result, err := directObservation(saved, sessionview.DirectReceipt{}, err, nil)
		return result, false, err
	}
	detached := false
	if readAttached != nil {
		attached, err := readAttached(ctx)
		detached = err == nil && !attached
	}
	receipt, err := client.LookupDirectReceipt(ctx, a.request)
	result, err := directObservation(saved, receipt, err, checkClient(ctx, recheck))
	notAdmitted := err == nil && detached && !receipt.Scoped && receipt.Status == sessionview.Unknown
	return result, notAdmitted, err
}

func (a *DirectAdapter) checkClient(identity backend.Identity, client *sessionview.Client,
	recheck func(context.Context) error, dispatch bool) error {
	if recheck == nil || !a.bound.lookupIdentity(identity) || (dispatch && !a.bound.dispatchIdentity(identity)) {
		return agentbackend.ErrStaleExecution
	}
	if !a.bound.sameClient(client) {
		return sessionview.ErrIdentity
	}
	return nil
}

func directObservation(saved, current sessionview.DirectReceipt, operationErr, changed error) (DirectResult, error) {
	result := directResultOf(backend.Unknown)
	result.Native = saved
	prior, latest := directProofStrength(saved), directProofStrength(current)
	if prior == directProved && latest == directProved && saved != current {
		return result, errors.Join(operationErr, changed, agentbackend.ErrBindingConflict)
	}
	if latest > prior {
		result.Native = current
	}
	if err := errors.Join(operationErr, changed); err != nil {
		return result, err
	}
	if !current.Scoped || latest < prior {
		return result, nil
	}
	switch current.Status {
	case sessionview.Pending:
		result.Outcome = backend.Pending
	case sessionview.Rejected:
		result.Outcome = backend.NotSubmitted
	case sessionview.Committed:
		result.Outcome = backend.Accepted
		result.Receipt = backend.SendReceipt{ClientUserMessageID: current.Request.RequestID}
	}
	return result, nil
}

func directProofStrength(receipt sessionview.DirectReceipt) int {
	if !receipt.Scoped {
		return directUnscoped
	}
	switch receipt.Status {
	case sessionview.Pending:
		return directPending
	case sessionview.Unknown:
		return directUncertain
	case sessionview.Committed, sessionview.Rejected:
		return directProved
	default:
		return directUnscoped
	}
}

func directResultOf(outcome backend.SendOutcome) DirectResult {
	return DirectResult{SendResult: backend.SendResult{Outcome: outcome}}
}

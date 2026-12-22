// Package inputadapter maps an admitted composer attempt to one SV/1 owner.
package inputadapter

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// Target is the caller's authorized conversation and current owner routing.
type Target struct {
	Identity      backend.Identity
	OwnerInstance string
	SocketPath    string
}

// Attempt freezes the original routing, owner and input before any dispatch.
// Request.ClientUserMessageID is the admitted native request ID.
type Attempt struct {
	Identity      backend.Identity
	OwnerInstance string
	Request       backend.SendRequest
	PrivateInput  *sessionview.PrivateInput
	// A passive lookup can carry the immutable commitment without retaining
	// the optional annotation body.
	PrivateInputSHA256 string
}

// Result preserves the native admission witness separately from the shared
// outcome. Native is the last verified receipt, including Pending when a
// terminal response could not be established.
type Result struct {
	backend.SendResult
	Native sessionview.Receipt
}

var ErrUnexpectedAdmission = errors.New("SV/1 committed an unexpected composer event")

// Adapter is bound to an immutable attempt. The caller owns authorization,
// persistence and the one-shot dispatch claim. A recovery caller only looks up
// the original attempt, even if a replacement owner is now available.
type Adapter struct {
	target   Target
	original Attempt
}

var _ backend.Sender = (*Adapter)(nil)

func Bind(target Target, original Attempt) (*Adapter, error) {
	if target.Identity.BackendID != "snajpagent" || target.Identity.ScopeKey == "" ||
		!nativeID(target.Identity.ConversationID) || target.Identity.Generation == "" ||
		original.Identity.Generation == "" || !nativeID(target.OwnerInstance) ||
		!nativeID(original.OwnerInstance) || withGeneration(original.Identity, target.Identity.Generation) != target.Identity {
		return nil, agentbackend.ErrBindingConflict
	}
	if !nativeID(original.Request.ClientUserMessageID) || original.Request.Retry ||
		original.Request.Message == "" || !utf8.ValidString(original.Request.Message) ||
		strings.ContainsRune(original.Request.Message, 0) {
		return nil, sessionview.ErrInvalidInput
	}
	if original.PrivateInput != nil {
		annotation := *original.PrivateInput
		annotation.Literals = slices.Clone(annotation.Literals)
		digest, err := annotation.Digest(original.Request.Message)
		if err != nil || digest != original.PrivateInputSHA256 {
			return nil, sessionview.ErrInvalidInput
		}
		original.PrivateInput = &annotation
	}
	return &Adapter{target: target, original: original}, nil
}

// Send satisfies the shared sender. Retry only queries the admitted native ID.
func (a *Adapter) Send(ctx context.Context, identity backend.Identity, request backend.SendRequest) (backend.SendResult, error) {
	lookup := request.Retry
	request.Retry = false
	if request != a.original.Request {
		return backend.SendResult{Outcome: backend.Unknown}, agentbackend.ErrBindingConflict
	}
	if lookup {
		result, err := a.Lookup(ctx, identity)
		return result.SendResult, err
	}
	result, err := a.Dispatch(ctx, identity)
	return result.SendResult, err
}

// Dispatch sends the immutable attempt once under a controller held through
// the bounded terminal receipt wait. Closing the connection releases control.
func (a *Adapter) Dispatch(ctx context.Context, identity backend.Identity) (Result, error) {
	if !a.dispatchIdentity(identity) {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	feature, err := a.dispatchFeature()
	if err != nil {
		return resultOf(backend.NotSubmitted), err
	}
	client, err := a.dial(ctx)
	if err != nil {
		if errors.Is(err, sessionview.ErrIdentity) {
			return resultOf(backend.Unknown), err
		}
		return resultOf(backend.NotSubmitted), err
	}
	defer client.Close()
	return a.dispatchClient(ctx, client, nil, feature, nil)
}

// DispatchClient sends through an already-attested client without dialing or
// closing it. Recheck preserves the caller's admission for this exact peer.
func (a *Adapter) DispatchClient(ctx context.Context, identity backend.Identity,
	client *sessionview.Client, recheck func(context.Context) error) (Result, error) {
	if !a.dispatchIdentity(identity) {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	feature, err := a.dispatchFeature()
	if err != nil {
		return resultOf(backend.NotSubmitted), err
	}
	if recheck == nil {
		return resultOf(backend.NotSubmitted), agentbackend.ErrStaleExecution
	}
	return a.dispatchClient(ctx, client, recheck, feature, nil)
}

// DispatchClientWithPending is DispatchClient with one synchronous durable
// checkpoint after a verified Pending receipt and before its terminal wait.
// The checkpoint runs at most once and receives the exact Pending result by
// value. A failed or uncertain checkpoint stops settlement without retrying it.
func (a *Adapter) DispatchClientWithPending(ctx context.Context, identity backend.Identity,
	client *sessionview.Client, recheck func(context.Context) error,
	checkpoint func(context.Context, Result) error) (Result, error) {
	if !a.dispatchIdentity(identity) {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	feature, err := a.dispatchFeature()
	if err != nil {
		return resultOf(backend.NotSubmitted), err
	}
	if recheck == nil || checkpoint == nil {
		return resultOf(backend.NotSubmitted), agentbackend.ErrStaleExecution
	}
	return a.dispatchClient(ctx, client, recheck, feature, checkpoint)
}

func (a *Adapter) dispatchClient(ctx context.Context, client *sessionview.Client,
	recheck func(context.Context) error, feature string,
	checkpoint func(context.Context, Result) error) (Result, error) {
	if !a.sameClient(client) {
		return resultOf(backend.Unknown), sessionview.ErrIdentity
	}
	if err := checkClient(ctx, recheck); err != nil {
		return resultOf(backend.NotSubmitted), err
	}
	request := a.original.Request
	if !client.Supports(feature) || !client.Supports("receipts") {
		return resultOf(backend.NotSubmitted), sessionview.ErrUnsupported
	}
	controller, err := client.AcquireController(ctx)
	if changed := checkClient(ctx, recheck); changed != nil {
		return resultOf(backend.NotSubmitted), joined(changed, err)
	}
	if err != nil {
		return resultOf(backend.NotSubmitted), err
	}
	var receipt sessionview.Receipt
	switch {
	case a.original.PrivateInput != nil && feature == "submit":
		receipt, err = client.SubmitPrivate(ctx, controller, request.ClientUserMessageID, request.Message, *a.original.PrivateInput)
	case a.original.PrivateInputSHA256 != "":
		return resultOf(backend.NotSubmitted), sessionview.ErrInvalidInput
	case feature == "queue":
		receipt, err = client.Queue(ctx, controller, request.ClientUserMessageID, request.Message)
	default:
		receipt, err = client.Submit(ctx, controller, request.ClientUserMessageID, request.Message)
	}
	if changed := checkClient(ctx, recheck); changed != nil {
		if err != nil && receipt == (sessionview.Receipt{}) {
			return resultOf(backend.NotSubmitted), joined(changed, err)
		}
		result := resultOf(backend.Unknown)
		if receipt != (sessionview.Receipt{}) {
			result.Native = receipt
		}
		return result, joined(changed, err)
	}
	if err != nil {
		outcome := backend.NotSubmitted
		if receipt.Status == sessionview.Unknown {
			outcome = backend.Unknown
		}
		result := resultOf(outcome)
		result.Native = receipt
		return result, err
	}
	if receipt.Status == sessionview.Pending {
		if checkpoint != nil {
			pending, projectErr := a.project(receipt)
			if projectErr != nil {
				return pending, projectErr
			}
			if checkpointErr := checkpoint(ctx, pending); checkpointErr != nil {
				result := resultOf(backend.Unknown)
				result.Native = receipt
				return result, checkpointErr
			}
			if changed := checkClient(ctx, recheck); changed != nil {
				result := resultOf(backend.Unknown)
				result.Native = receipt
				return result, changed
			}
		}
		final, err := client.AwaitReceipt(ctx, request.ClientUserMessageID)
		if changed := checkClient(ctx, recheck); changed != nil {
			result := resultOf(backend.Unknown)
			result.Native = receipt
			if err == nil {
				result.Native = final
			}
			return result, joined(changed, err)
		}
		if err != nil {
			result := resultOf(backend.Unknown)
			result.Native = receipt
			return result, err
		}
		receipt = final
	}
	return a.project(receipt)
}

// Lookup never reserves control or dispatches input. If the owner changed,
// its in-memory ledger cannot answer for the original instance.
func (a *Adapter) Lookup(ctx context.Context, identity backend.Identity) (Result, error) {
	if !a.lookupIdentity(identity) {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	client, err := a.dial(ctx)
	if err != nil {
		return resultOf(backend.Unknown), err
	}
	defer client.Close()
	return a.lookupClient(ctx, client, nil)
}

// LookupClient passively queries the original request on an already-attested
// client. It never acquires control, dispatches input, dials or closes.
func (a *Adapter) LookupClient(ctx context.Context, identity backend.Identity,
	client *sessionview.Client, recheck func(context.Context) error) (Result, error) {
	if !a.lookupIdentity(identity) {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	if recheck == nil {
		return resultOf(backend.Unknown), agentbackend.ErrStaleExecution
	}
	return a.lookupClient(ctx, client, recheck)
}

func (a *Adapter) lookupClient(ctx context.Context, client *sessionview.Client,
	recheck func(context.Context) error) (Result, error) {
	if !a.sameClient(client) {
		return resultOf(backend.Unknown), sessionview.ErrIdentity
	}
	if err := checkClient(ctx, recheck); err != nil {
		return resultOf(backend.Unknown), err
	}
	receipt, err := client.LookupReceipt(ctx, a.original.Request.ClientUserMessageID)
	if changed := checkClient(ctx, recheck); changed != nil {
		result := resultOf(backend.Unknown)
		if err == nil {
			result.Native = receipt
		}
		return result, joined(changed, err)
	}
	if err != nil {
		result := resultOf(backend.Unknown)
		result.Native = receipt
		return result, err
	}
	return a.project(receipt)
}

func (a *Adapter) project(receipt sessionview.Receipt) (Result, error) {
	result := resultOf(backend.Unknown)
	result.Native = receipt
	switch receipt.Status {
	case sessionview.Unknown:
	case sessionview.Pending:
		result.Outcome = backend.Pending
	case sessionview.Rejected, sessionview.Discarded:
		result.Outcome = backend.NotSubmitted
	case sessionview.Committed:
		var valid bool
		switch a.original.Request.Delivery {
		case "":
			valid = receipt.Event == "input_received" || receipt.Event == "steering_added" || receipt.Event == "future_turn_queued"
		case "followUp":
			valid = receipt.Event == "future_turn_queued"
		}
		if !valid || a.original.Request.ActionContext != "" {
			return result, ErrUnexpectedAdmission
		}
		result.Outcome = backend.Accepted
		result.Receipt = backend.SendReceipt{
			ClientUserMessageID: receipt.RequestID,
			Steered:             receipt.Event == "steering_added",
		}
	default:
		return result, sessionview.ErrProtocol
	}
	return result, nil
}

func (a *Adapter) sameOwner() bool { return a.target.OwnerInstance == a.original.OwnerInstance }

func (a *Adapter) dispatchIdentity(identity backend.Identity) bool {
	return identity == a.target.Identity && identity == a.original.Identity && a.sameOwner()
}

func (a *Adapter) lookupIdentity(identity backend.Identity) bool {
	return identity == a.target.Identity && a.sameOwner()
}

func (a *Adapter) dispatchFeature() (string, error) {
	if a.original.Request.ActionContext != "" ||
		a.original.PrivateInputSHA256 != "" && (a.original.PrivateInput == nil || a.original.Request.Delivery != "") {
		return "", sessionview.ErrUnsupported
	}
	switch a.original.Request.Delivery {
	case "":
		return "submit", nil
	case "followUp":
		return "queue", nil
	default:
		// Submit cannot require that a specific turn is still active.
		return "", sessionview.ErrUnsupported
	}
}

func (a *Adapter) sameClient(client *sessionview.Client) bool {
	expected := sessionview.Identity{
		SessionID: a.original.Identity.ConversationID, InstanceID: a.original.OwnerInstance,
	}
	return client != nil && client.Identity() == expected
}

func checkClient(ctx context.Context, recheck func(context.Context) error) error {
	if recheck == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheck(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func joined(changed, operation error) error {
	if operation != nil {
		return errors.Join(changed, operation)
	}
	return changed
}

func (a *Adapter) dial(ctx context.Context) (*sessionview.Client, error) {
	return sessionview.Dial(ctx, a.target.SocketPath, sessionview.Identity{
		SessionID: a.original.Identity.ConversationID, InstanceID: a.original.OwnerInstance,
	})
}

func resultOf(outcome backend.SendOutcome) Result {
	return Result{SendResult: backend.SendResult{Outcome: outcome}}
}

func withGeneration(identity backend.Identity, generation string) backend.Identity {
	identity.Generation = generation
	return identity
}

func nativeID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := range len(value) {
		if ch := value[i]; !(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

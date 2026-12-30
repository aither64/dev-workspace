package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentComposerDetail struct {
	Boot              string                   `json:"boot"`
	PID               int32                    `json:"pid"`
	Queue             *sessionview.QueueTarget `json:"queue,omitempty"`
	ReceiptID         string                   `json:"receipt_id"`
	ReceiptSHA256     string                   `json:"receipt_sha256"`
	Schema            int                      `json:"schema"`
	Settings          snajpagentSavedSelection `json:"settings"`
	Start             uint64                   `json:"start"`
	StopOperation     string                   `json:"stop_operation,omitempty"`
	UploadClaimSHA256 string                   `json:"upload_claim_sha256,omitempty"`
}

// The store checks canonical JSON recursively, including settings.
type snajpagentSavedSelection struct {
	AuthorityRevision string `json:"authority_revision"`
	CatalogRevision   string `json:"catalog_revision"`
	ConfigDigest      string `json:"config_digest"`
	Effort            string `json:"effort"`
	HostProvider      string `json:"host_provider"`
	Model             string `json:"model"`
	NativeDirect      bool   `json:"native_direct,omitempty"`
	PrimaryDaybreak   bool   `json:"primary_daybreak,omitempty"`
	Provider          string `json:"provider"`
	Selectable        bool   `json:"selectable"`
}

func savedSnajpagentComposerSelection(selection snajpagentFrontierSelection) snajpagentSavedSelection {
	return snajpagentSavedSelection{AuthorityRevision: selection.AuthorityRevision, CatalogRevision: selection.CatalogRevision,
		ConfigDigest: selection.ConfigDigest, Effort: selection.Effort, HostProvider: selection.HostProvider,
		Model: selection.Model, Provider: selection.Provider, Selectable: selection.Selectable, NativeDirect: selection.NativeDirect, PrimaryDaybreak: selection.PrimaryDaybreak}
}

func (s snajpagentSavedSelection) valid() bool {
	return validSnajpagentFrontierSelection(snajpagentFrontierSelection{
		AuthorityRevision: s.AuthorityRevision, CatalogRevision: s.CatalogRevision, ConfigDigest: s.ConfigDigest,
		Effort: s.Effort, HostProvider: s.HostProvider, Model: s.Model, Provider: s.Provider, Selectable: s.Selectable, NativeDirect: s.NativeDirect, PrimaryDaybreak: s.PrimaryDaybreak,
	})
}

type snajpagentComposerReceipt struct {
	sessionview.Receipt
	diagnostic string
}

type snajpagentComposerExchange struct {
	dispatch func(context.Context, sessionview.Controller, func(context.Context) error) (snajpagentComposerReceipt, error)
	await    func(context.Context) (snajpagentComposerReceipt, error)
	lookup   func(context.Context) (snajpagentComposerReceipt, error)
}

func bindSnajpagentComposerNative(client *sessionview.Client, row inputdelivery.ManagedAttempt,
	detail snajpagentComposerDetail,
) (snajpagentComposerExchange, error) {
	var zero snajpagentComposerExchange
	claim, intent := row.Claim, row.Intent
	if claim == nil || client.Identity() != (sessionview.Identity{SessionID: claim.SessionID, InstanceID: claim.InstanceID}) ||
		!client.Supports("receipts") {
		return zero, sessionview.ErrIdentity
	}
	id, text := claim.RequestID, intent.Wire
	ordinary := func(receipt sessionview.Receipt, err error) (snajpagentComposerReceipt, error) {
		return snajpagentComposerReceipt{Receipt: receipt}, err
	}
	switch intent.ComposerAction {
	case inputdelivery.ComposerEnqueue:
		return snajpagentComposerExchange{
			dispatch: func(ctx context.Context, controller sessionview.Controller, beforeFrame func(context.Context) error) (snajpagentComposerReceipt, error) {
				return ordinary(client.QueueWithFrameCheck(ctx, controller, id, text, beforeFrame))
			},
			await: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return ordinary(client.AwaitReceipt(ctx, id))
			},
			lookup: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return ordinary(client.LookupReceipt(ctx, id))
			},
		}, nil
	case inputdelivery.ComposerSteer:
		target := sessionview.TurnRequest{Owner: client.Identity(), RequestID: id, TurnID: intent.TurnID}
		steer := func(receipt sessionview.TurnReceipt, err error) (snajpagentComposerReceipt, error) {
			return ordinary(receipt.Receipt, err)
		}
		return snajpagentComposerExchange{
			dispatch: func(ctx context.Context, controller sessionview.Controller, beforeFrame func(context.Context) error) (snajpagentComposerReceipt, error) {
				return steer(client.SteerWithFrameCheck(ctx, controller, target, text, beforeFrame))
			},
			await: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return steer(client.AwaitTurnReceipt(ctx, target, sessionview.TurnSteer))
			},
			lookup: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return steer(client.LookupTurnReceipt(ctx, target, sessionview.TurnSteer))
			},
		}, nil
	case inputdelivery.ComposerEdit, inputdelivery.ComposerWithdraw:
		if detail.Queue == nil {
			return zero, inputdelivery.ErrInvalid
		}
		target, err := sessionview.NewQueueMutationRequest(client.Identity(), id, intent.ControllerGeneration,
			sessionview.QueueMutationAction(intent.ComposerAction), *detail.Queue, text)
		if err != nil {
			return zero, err
		}
		mutation := func(receipt sessionview.QueueMutationReceipt, err error) (snajpagentComposerReceipt, error) {
			if err != nil || !receipt.ScopedFor(target) {
				return snajpagentComposerReceipt{}, err
			}
			return snajpagentComposerReceipt{Receipt: sessionview.Receipt{
				RequestID: receipt.Request.RequestID, Status: receipt.Status, Sequence: receipt.Sequence, Event: receipt.Event,
			}, diagnostic: receipt.Detail}, nil
		}
		return snajpagentComposerExchange{
			dispatch: func(ctx context.Context, controller sessionview.Controller, _ func(context.Context) error) (snajpagentComposerReceipt, error) {
				return mutation(client.MutateQueue(ctx, controller, target, text))
			},
			await: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return mutation(client.AwaitQueueMutationReceipt(ctx, target))
			},
			lookup: func(ctx context.Context) (snajpagentComposerReceipt, error) {
				return mutation(client.LookupQueueMutationReceipt(ctx, target))
			},
		}, nil
	default:
		return zero, inputdelivery.ErrInvalid
	}
}

func snajpagentComposerProof(row inputdelivery.ManagedAttempt, got snajpagentComposerReceipt) (inputdelivery.ManagedInputProof, error) {
	if got.Status == sessionview.Unknown || got.Status == "" {
		return inputdelivery.ManagedInputProof{}, nil
	}
	proof := inputdelivery.ManagedInputProof{RequestID: got.RequestID, TurnID: row.Intent.TurnID, Sequence: got.Sequence, Event: got.Event}
	switch got.Status {
	case sessionview.Committed:
		proof.State = inputdelivery.ManagedProofAccepted
	case sessionview.Rejected:
		proof.State = inputdelivery.ManagedProofRefused
	case sessionview.Discarded:
		if row.Intent.ComposerAction != inputdelivery.ComposerEnqueue {
			return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
		}
		proof.State = inputdelivery.ManagedProofRefused
	case sessionview.Pending:
		proof.State = inputdelivery.ManagedProofPending
	default:
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	proof.Detail, _ = json.Marshal(snajpagentDirectProofDetail{Diagnostic: got.diagnostic, Schema: 1})
	row.InputProof = proof
	return proof, row.Validate(row.Key.Session.Workspace)
}

func snajpagentComposerResult(row inputdelivery.ManagedAttempt, proof inputdelivery.ManagedInputProof) backend.SendResult {
	result := backend.SendResult{Outcome: backend.Unknown}
	switch proof.State {
	case inputdelivery.ManagedProofAccepted:
		result.Outcome = backend.Accepted
		result.Receipt = backend.SendReceipt{ClientUserMessageID: row.Key.ExternalID, TurnID: proof.TurnID,
			Steered: row.Intent.ComposerAction == inputdelivery.ComposerSteer}
	case inputdelivery.ManagedProofPending:
		result.Outcome = backend.Pending
	case inputdelivery.ManagedProofRefused:
		result.Outcome = backend.NotSubmitted
	}
	return result
}

// A passive miss leaves the saved proof intact. A conflicting terminal
// observation is an ambiguity and cannot replace earlier evidence.
func snajpagentComposerCompare(prior, observed inputdelivery.ManagedInputProof) (store, publish bool, err error) {
	switch observed.State {
	case "":
		return false, false, nil
	case inputdelivery.ManagedProofPending:
		if prior.State == inputdelivery.ManagedProofAccepted || prior.State == inputdelivery.ManagedProofRefused {
			return false, false, nil
		}
		return prior.State != observed.State, true, nil
	}
	if prior.State == inputdelivery.ManagedProofAccepted || prior.State == inputdelivery.ManagedProofRefused {
		if prior.State != observed.State || prior.RequestID != observed.RequestID || prior.TurnID != observed.TurnID ||
			prior.Sequence != observed.Sequence || prior.Event != observed.Event || !bytes.Equal(prior.Detail, observed.Detail) {
			return false, false, errors.Join(agentbackend.ErrBindingConflict, inputdelivery.ErrConflict)
		}
		return false, true, nil
	}
	return true, true, nil
}

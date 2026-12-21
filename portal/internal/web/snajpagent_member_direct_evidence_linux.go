package web

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func snajpagentMemberDirectReceipt(row inputdelivery.ManagedAttempt, ref agentbackend.ConversationRef,
	issuer ownerlaunch.Owner, proof SnajpagentReceiptAdmission) (sessionview.DirectReceipt, error) {
	evidence, err := inspectSnajpagentMemberDirect(row, ref, issuer, proof)
	if evidence.noFrame {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	return evidence.receipt, err
}

type snajpagentMemberDirectEvidence struct {
	request sessionview.DirectRequest
	receipt sessionview.DirectReceipt
	noFrame bool
}

func inspectSnajpagentMemberDirect(row inputdelivery.ManagedAttempt, ref agentbackend.ConversationRef,
	issuer ownerlaunch.Owner, proof SnajpagentReceiptAdmission) (snajpagentMemberDirectEvidence, error) {
	var zero snajpagentMemberDirectEvidence
	if row.Key.Kind != inputdelivery.ManagedDirect || row.Key.Session != ref.Session || row.Key.Member != ref.Member ||
		ref.Member == "lead" || row.Key.Conversation != ref.Incarnation || issuer.SessionID != ref.NativeID ||
		row.Claim == nil || !messageDigestPattern.MatchString(row.Intent.Selection) ||
		!messageDigestPattern.MatchString(proof.ExpectedReceiptID) || !messageDigestPattern.MatchString(proof.ExpectedReceiptSHA256) {
		return zero, sessionlaunch.ErrHeld
	}
	delivery := snajpagentDirectDelivery{key: row.Key, access: snajpagentDirectAccess{Owner: issuer}, admission: proof,
		bindingRevision: row.Intent.BindingRevision,
		intent: snajpagentDirectIntent{Recipient: ref, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
			Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier)}}
	original := delivery.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	if !reflect.DeepEqual(original.Intent, row.Intent) || *original.Claim != *row.Claim {
		return zero, sessionlaunch.ErrHeld
	}
	owner := sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID}
	request, err := delivery.directRequest(row, owner)
	if err != nil {
		return zero, err
	}
	return decodeSnajpagentMemberDirect(row, request)
}

func decodeSnajpagentMemberDirect(row inputdelivery.ManagedAttempt, request sessionview.DirectRequest) (snajpagentMemberDirectEvidence, error) {
	if request.ProtectedDirectRevision != "" {
		return snajpagentMemberDirectEvidence{}, inputdelivery.ErrInvalid
	}
	evidence := snajpagentMemberDirectEvidence{request: request, noFrame: snajpagentIssuedNonissue(row)}
	if evidence.noFrame {
		return evidence, nil
	}
	if row.InputProof.State == "" {
		evidence.receipt = sessionview.DirectReceipt{Request: request, Status: sessionview.Unknown}
		return evidence, nil
	}
	var err error
	evidence.receipt, err = snajpagentSavedDirectReceipt(row.InputProof, request)
	return evidence, err
}

func snajpagentMemberDirectInterval(row inputdelivery.ManagedAttempt, writers sessionlaunch.WriterContinuity,
	through uint64) (sessionlaunch.WriterInterval, bool) {
	if row.Claim == nil || writers.Startup == nil || !writers.Startup.Valid() {
		return sessionlaunch.WriterInterval{}, false
	}
	interval, ok := writers.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
	bound := sessionview.DirectWatermark(row.Intent.Frontier)
	return interval, ok && row.Intent.BindingRevision >= interval.FromRevision && row.Intent.BindingRevision <= interval.Binding.Revision &&
		writers.Startup.Matches(bound) && bound.Sequence <= through && interval.ContainsFrontier(bound) &&
		(row.InputProof.Sequence == 0 || row.InputProof.Sequence > bound.Sequence &&
			row.InputProof.Sequence <= through && interval.Contains(row.InputProof.Sequence, through))
}

// Inputs are tied to the selected member's frozen journal and admitted
// receipts. The native helper still owns the public text and masking.
func readSnajpagentMemberDirectInputs(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.ConversationRef,
	writers sessionlaunch.WriterContinuity, through uint64, proof SnajpagentReceiptAdmission) (*history.MemberDirectInputs, error) {
	return readSnajpagentMemberDirectEvidence(ctx, store, ref, writers, through, proof, nil)
}

type snajpagentMemberDirectCommit struct {
	attempt inputdelivery.ManagedAttempt
	receipt sessionview.DirectReceipt
}

func readSnajpagentMemberDirectEvidence(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.ConversationRef,
	writers sessionlaunch.WriterContinuity, through uint64, proof SnajpagentReceiptAdmission, latest *snajpagentMemberDirectCommit,
) (*history.MemberDirectInputs, error) {
	inputs := history.MemberDirectInputs{}
	err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != ref.Member {
			return true
		}
		if row.Key.Conversation != ref.Incarnation {
			return false
		}
		if row.Retired || !row.InputIssued || row.Intent.Frontier.Sequence >= through || row.InputProof.Sequence > through {
			return true
		}
		issuer, ok := snajpagentMemberDirectInterval(row, writers, through)
		if !ok {
			return false
		}
		evidence, err := inspectSnajpagentMemberDirect(row, ref, issuer.Owner, proof)
		if err != nil {
			return false
		}
		receipt := evidence.receipt
		if evidence.noFrame || receipt.Status != sessionview.Committed {
			return true
		}
		if _, exists := inputs[receipt.Sequence]; exists {
			return false
		}
		inputs[receipt.Sequence] = history.MemberDirectInput{Request: receipt.Request.RequestID, Instance: issuer.Owner.InstanceID}
		if latest != nil && issuer.Owner == writers.Owner && receipt.Sequence > latest.receipt.Sequence {
			// A member Direct can commit only from idle, so an open Direct
			// turn must follow the latest committed Direct from this writer.
			*latest = snajpagentMemberDirectCommit{attempt: row, receipt: receipt}
		}
		return true
	})
	return &inputs, err
}

func snajpagentMemberDirectIssuer(row inputdelivery.ManagedAttempt) ownerlaunch.Owner {
	var detail snajpagentDirectIntentDetail
	if row.Claim == nil || json.Unmarshal(row.Intent.Detail, &detail) != nil {
		return ownerlaunch.Owner{}
	}
	return ownerlaunch.Owner{SessionID: row.Claim.SessionID, InstanceID: row.Claim.InstanceID, BootID: detail.Boot,
		PID: detail.PID, StartTicks: detail.Start}
}

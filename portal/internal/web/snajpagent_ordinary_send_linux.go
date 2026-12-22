package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const snajpagentOrdinaryEventHeader = "X-Workspace-Ordinary-Event"

type snajpagentWebOrdinarySendKey struct{}

func validSnajpagentOrdinaryText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed != "" && !strings.HasPrefix(trimmed, "/") &&
		validCreationRequestText(text, session.MaxMessageBytes)
}

func snajpagentStagedOrdinaryFields(fields map[string]json.RawMessage) bool {
	var text string
	if json.Unmarshal(fields["message"], &text) != nil || !validSnajpagentOrdinaryText(text) {
		return false
	}
	for name := range fields {
		switch name {
		case "message", "clientUserMessageId", "retry":
		default:
			return false
		}
	}
	return true
}

// Cheap scope exclusion before opening the ledger or the paired private reader.
func (s *Server) snajpagentOrdinarySendScope(lead *snajpagentHistoryLead) bool {
	if lead == nil || lead.binding.State != "ready" ||
		!snajpagentLeadBindingPrefix(lead.binding, lead.originalBinding, lead.audience.handle.Conversation) ||
		lead.custody.Phase != sessionlaunch.InputProved || lead.receipt.Schema != snajpagentTeamNewReceiptSchema ||
		lead.receipt.Request.Kind != "new" || lead.receipt.Request.Team == nil ||
		lead.receipt.Request.Profile != providerconfig.Gateway {
		return false
	}
	worker := lead.custody.Spec.Worker
	return worker.Action == supervisor.WorkerStart && worker.ManagedResume.IsZero() &&
		managedFullTeamID.MatchString(lead.receipt.Request.Team.Preset.ID) &&
		worker.NativeTeamFallback && !worker.NativeDirect && !worker.AllowPrimarySelection &&
		s.config.SnajpagentNew.isRetainedPairedWriter(lead.custody.Spec.Descriptor.AppStorePath)
}

type snajpagentOrdinaryAdmission struct {
	ProofInput     snajpagentOrdinaryFailedDirect
	LastGeneration uint64
}

func (a snajpagentOrdinaryAdmission) matchesController(controller sessionview.Controller) bool {
	return a.LastGeneration > 0 && a.LastGeneration < math.MaxInt64 &&
		controller.Generation == a.LastGeneration+1 && !controller.UnroutedDrafts
}

func readSnajpagentOrdinaryAdmission(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, bound history.Watermark,
) (snajpagentOrdinaryAdmission, error) {
	var admission snajpagentOrdinaryAdmission
	if store == nil || bound.Sequence == 0 {
		return admission, sessionlaunch.ErrHeld
	}
	ref := lead.audience.handle.Conversation
	// ReadDirect has no generation ordering. Identify the possible failure
	// input and check the position of settled ordinary receipts after the scan.
	type settledOrdinary struct {
		generation, sequence uint64
		frontier             history.Watermark
	}
	var ordinaryReceipts []settledOrdinary
	refused := make(map[uint64]bool)
	var committed uint64
	err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation {
			return true
		}
		frontier := history.Watermark(row.Intent.Frontier)
		if row.Retired || !row.InputIssued || frontier.Sequence > bound.Sequence ||
			frontier.Sequence == bound.Sequence && frontier != bound {
			return false
		}
		if receipt, ordinary, err := snajpagentPublicOrdinaryReceipt(lead, row); ordinary || err != nil {
			if err != nil || row.Intent.Incarnation != ref.Incarnation {
				return false
			}
			switch receipt.Status {
			case sessionview.Committed, sessionview.Rejected, sessionview.Discarded:
				ordinaryReceipts = append(ordinaryReceipts, settledOrdinary{
					generation: row.Intent.ControllerGeneration, sequence: receipt.Sequence, frontier: frontier,
				})
				return true
			default:
				return false
			}
		}
		request, receipt, err := snajpagentPublicDirectReceipt(lead, row)
		attached := errors.Is(err, errSnajpagentPublicHistoryDelivery)
		if err != nil && !attached {
			return false
		}
		generation := row.Intent.ControllerGeneration
		plain := !attached && request.PrivateInputSHA256 == "" && request.ProtectedDirectRevision == ""
		switch receipt.Status {
		case sessionview.Committed:
			if receipt.Sequence >= bound.Sequence || generation == committed {
				return false
			}
			if generation > committed {
				committed = generation
				admission.ProofInput = snajpagentOrdinaryFailedDirect{}
				if plain {
					admission.ProofInput = snajpagentOrdinaryFailedDirect{
						Sequence: receipt.Sequence, Predecessor: history.Watermark(request.Watermark), WireSHA256: request.TextSHA256,
						RequestID: request.RequestID, InstanceID: request.Owner.InstanceID,
					}
				}
			}
		case sessionview.Rejected:
			if _, duplicate := refused[generation]; duplicate {
				return false
			}
			refused[generation] = plain
		default:
			return false
		}
		return true
	})
	_, crossed := refused[committed]
	if err != nil || committed == 0 || crossed || admission.ProofInput.Sequence == 0 {
		return snajpagentOrdinaryAdmission{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	predecessor := admission.ProofInput.Predecessor
	for _, prior := range ordinaryReceipts {
		if prior.generation >= committed || prior.sequence > predecessor.Sequence ||
			prior.frontier != predecessor && (prior.frontier.Sequence >= predecessor.Sequence || prior.frontier.End >= predecessor.End) {
			return snajpagentOrdinaryAdmission{}, sessionlaunch.ErrHeld
		}
	}
	admission.LastGeneration = committed
	for generation := range refused {
		if generation > admission.LastGeneration {
			admission.LastGeneration = generation
		}
	}
	if admission.LastGeneration-committed > uint64(len(refused)) {
		return snajpagentOrdinaryAdmission{}, sessionlaunch.ErrHeld
	}
	for generation := committed + 1; generation <= admission.LastGeneration; generation++ {
		if !refused[generation] {
			return snajpagentOrdinaryAdmission{}, sessionlaunch.ErrHeld
		}
	}
	owner := lead.custody.Owner
	terminal := func(row inputdelivery.ManagedAttempt) bool {
		if row.Claim == nil || row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID {
			return true
		}
		switch row.InputProof.State {
		case inputdelivery.ManagedProofAccepted, inputdelivery.ManagedProofUnexpected, inputdelivery.ManagedProofRefused:
			return row.InputIssued && row.InputProof.Sequence <= bound.Sequence
		default:
			return false
		}
	}
	for _, read := range []func(context.Context, agentbackend.SessionRef, func(inputdelivery.ManagedAttempt) bool) error{
		store.ReadComposer, store.ReadCommunication,
	} {
		if err := read(ctx, ref.Session, terminal); err != nil {
			return snajpagentOrdinaryAdmission{}, err
		}
	}
	for _, kind := range []inputdelivery.ManagedKind{inputdelivery.ManagedReport, inputdelivery.ManagedIRC} {
		if err := store.ReadTeamLifecycle(ctx, ref.Session, kind, terminal); err != nil {
			return snajpagentOrdinaryAdmission{}, err
		}
	}
	return admission, ctx.Err()
}

func (op *snajpagentWebDirect) proveOrdinary(ctx context.Context, pin snajpagentDirectPin, store *inputdelivery.ManagedStore) (snajpagentOrdinaryAdmission, error) {
	if pin.journal == nil || !op.server.snajpagentOrdinarySendScope(op.lead) {
		return snajpagentOrdinaryAdmission{}, sessionlaunch.ErrHeld
	}
	bound := history.Watermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	pinned := snajpagentPinnedHistory{
		snapshot: pin.snapshot, bound: bound, state: pin.initial, idlePin: pin.journal,
		authDirectory: pin.initial.AuthDirectory, recheck: pin.journal.Recheck, observe: pin.observe,
	}
	admission, err := readSnajpagentOrdinaryAdmission(ctx, op.lead, store, bound)
	if err != nil {
		return snajpagentOrdinaryAdmission{}, err
	}
	if err := op.server.proveSnajpagentOrdinaryTerminal(ctx, op.grant, op.lead, pinned, store, admission.ProofInput); err != nil {
		return snajpagentOrdinaryAdmission{}, err
	}
	return admission, op.checkAction(ctx)
}

type snajpagentOrdinaryProofDetail struct {
	Protocol string                    `json:"protocol"`
	Status   sessionview.ReceiptStatus `json:"status"`
}

func snajpagentOrdinaryInputProof(row inputdelivery.ManagedAttempt, receipt sessionview.Receipt) (inputdelivery.ManagedInputProof, error) {
	proof := inputdelivery.ManagedInputProof{
		RequestID: receipt.RequestID, Event: receipt.Event, Sequence: receipt.Sequence,
	}
	if row.Claim == nil || receipt.RequestID != row.Claim.RequestID {
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	switch receipt.Status {
	case sessionview.Pending, sessionview.Rejected, sessionview.Discarded:
		if receipt.Event != "" || receipt.Sequence != 0 {
			return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
		}
		proof.State = inputdelivery.ManagedProofPending
		if receipt.Status != sessionview.Pending {
			proof.State = inputdelivery.ManagedProofRefused
		}
	case sessionview.Committed:
		if receipt.Sequence <= row.Intent.Frontier.Sequence || receipt.Sequence > math.MaxInt64 {
			return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
		}
		switch receipt.Event {
		case "input_received":
			proof.State = inputdelivery.ManagedProofUnexpected
			if receipt.Sequence == row.Intent.Frontier.Sequence+1 {
				proof.State = inputdelivery.ManagedProofAccepted
			}
		case "steering_added", "future_turn_queued":
			proof.State = inputdelivery.ManagedProofUnexpected
		default:
			return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
		}
	default:
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	proof.Detail, _ = json.Marshal(snajpagentOrdinaryProofDetail{Protocol: inputdelivery.ManagedOrdinarySubmitProtocol, Status: receipt.Status})
	return proof, nil
}

func snajpagentSavedOrdinaryReceipt(row inputdelivery.ManagedAttempt) (sessionview.Receipt, bool, error) {
	var intent snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &intent) != nil || intent.Protocol != inputdelivery.ManagedOrdinarySubmitProtocol {
		return sessionview.Receipt{}, false, nil
	}
	canonical, err := json.Marshal(intent)
	if err != nil || !bytes.Equal(canonical, row.Intent.Detail) ||
		row.Key.Kind != inputdelivery.ManagedDirect || row.Key.Member != "lead" || !row.InputIssued ||
		row.Claim == nil || row.Validate(row.Key.Session.Workspace) != nil ||
		intent.Schema != 1 || intent.Files != nil || intent.PlanContext != "" || intent.ProtectedDirectRevision != "" ||
		intent.PID <= 0 || intent.Start == 0 || intent.Boot == "" || !validSnajpagentOrdinaryText(row.Intent.Wire) ||
		!messageDigestPattern.MatchString(intent.ReceiptID) || !messageDigestPattern.MatchString(intent.ReceiptSHA256) {
		return sessionview.Receipt{}, true, inputdelivery.ErrInvalid
	}
	proof := row.InputProof
	if proof.State == "" {
		return sessionview.Receipt{}, true, nil
	}
	var detail snajpagentOrdinaryProofDetail
	if json.Unmarshal(proof.Detail, &detail) != nil {
		return sessionview.Receipt{}, true, inputdelivery.ErrInvalid
	}
	receipt := sessionview.Receipt{RequestID: proof.RequestID, Event: proof.Event, Sequence: proof.Sequence, Status: detail.Status}
	expected, err := snajpagentOrdinaryInputProof(row, receipt)
	if err != nil || expected.State != proof.State || !bytes.Equal(expected.Detail, proof.Detail) {
		return sessionview.Receipt{}, true, inputdelivery.ErrInvalid
	}
	return receipt, true, nil
}

func (d snajpagentDirectDelivery) issueOrdinary(ctx context.Context, issue snajpagentDirectIssue, live snajpagentDirectLive) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	row := d.reservation(issue.RequestID, live.controller.Generation)
	admit := func() error {
		if err := live.admitInput(ctx, d.intent.Frontier, live.client.Identity(), ""); err != nil {
			return err
		}
		if live.checkEnrollment != nil {
			if err := live.checkEnrollment(ctx); err != nil {
				return err
			}
		}
		found, err := live.client.LookupReceipt(ctx, issue.RequestID)
		if err != nil || found != (sessionview.Receipt{RequestID: issue.RequestID, Status: sessionview.Unknown}) {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		return live.checkAction(ctx)
	}
	issued, err := d.saveIssued(ctx, row, admit)
	if err != nil {
		return held, err
	}
	receipt, err := live.client.Submit(ctx, live.controller, issue.RequestID, d.intent.Text)
	if err != nil {
		return held, err
	}
	if err := d.retainOrdinary(ctx, &issued, receipt); err != nil {
		return held, err
	}
	if err := live.checkAction(ctx); err != nil {
		return held, err
	}
	if receipt.Status == sessionview.Pending {
		receipt, err = live.client.AwaitReceipt(ctx, issue.RequestID)
		if err != nil {
			return held, err
		}
		if err := d.retainOrdinary(ctx, &issued, receipt); err != nil {
			return held, err
		}
		if err := live.checkAction(ctx); err != nil {
			return held, err
		}
	}
	return d.ordinaryResult(receipt), nil
}

func (d snajpagentDirectDelivery) recoverOrdinary(ctx context.Context, row inputdelivery.ManagedAttempt) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	saved, ordinary, err := snajpagentSavedOrdinaryReceipt(row)
	if !ordinary || err != nil {
		return held, errors.Join(sessionlaunch.ErrHeld, err)
	}
	if saved.Status == sessionview.Committed || saved.Status == sessionview.Rejected || saved.Status == sessionview.Discarded {
		return d.ordinaryResult(saved), d.recheck(ctx)
	}
	receipt, err := d.access.Client.LookupReceipt(ctx, row.Claim.RequestID)
	if err != nil {
		return held, err
	}
	if receipt.Status == sessionview.Unknown {
		return held, d.recheck(ctx)
	}
	if err := d.retainOrdinary(ctx, &row, receipt); err != nil {
		return held, err
	}
	return d.ordinaryResult(receipt), nil
}

func (d snajpagentDirectDelivery) retainOrdinary(ctx context.Context, row *inputdelivery.ManagedAttempt, receipt sessionview.Receipt) error {
	if err := d.recheck(ctx); err != nil {
		return err
	}
	proof, err := snajpagentOrdinaryInputProof(*row, receipt)
	if err != nil {
		return err
	}
	if row.InputProof.State != proof.State || row.InputProof.Event != proof.Event || row.InputProof.Sequence != proof.Sequence ||
		!bytes.Equal(row.InputProof.Detail, proof.Detail) {
		next := *row
		next.InputProof = proof
		if err := d.save(ctx, row, next); err != nil {
			return err
		}
		*row = next
	}
	return d.recheck(ctx)
}

func (d snajpagentDirectDelivery) ordinaryResult(receipt sessionview.Receipt) backend.SendResult {
	switch receipt.Status {
	case sessionview.Committed:
		if d.access.ordinaryEvent != nil {
			d.access.ordinaryEvent(receipt.Event)
		}
		result := backend.SendResult{Outcome: backend.Accepted,
			Receipt: backend.SendReceipt{ClientUserMessageID: d.intent.BrowserID, Steered: receipt.Event == "steering_added"}}
		return d.withInputEvent(result, receipt.Sequence, receipt.Event)
	case sessionview.Pending:
		return backend.SendResult{Outcome: backend.Pending}
	case sessionview.Rejected, sessionview.Discarded:
		return backend.SendResult{Outcome: backend.NotSubmitted}
	default:
		return backend.SendResult{Outcome: backend.Unknown}
	}
}

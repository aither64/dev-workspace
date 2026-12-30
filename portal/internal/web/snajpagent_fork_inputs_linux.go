//go:build linux

package web

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentForkInputs struct {
	issuedDirect    bool
	initialSequence uint64
	initialID       string
	initialSHA256   string
	inputs          map[uint64]snajpagentPublicInput
}

// Match the original event, rather than a row's position in a consuming
// turn. Multiple Steers can be consumed by the same response.
func (p *snajpagentForkInputs) consume(seq uint64, event, request, turn, text string, retainedB bool) bool {
	if seq == p.initialSequence && seq != 0 {
		if event != "input_received" || request != p.initialID || inputdelivery.ManagedTextSHA256(text) != p.initialSHA256 {
			return false
		}
		p.initialSequence = 0
		return true
	}
	expected, exists := p.inputs[seq]
	if !exists || inputdelivery.ManagedTextSHA256(text) != expected.textSHA256 {
		return false
	}
	if expected.steerTurn != "" {
		if event != "steering_added" || request != expected.claim.RequestID || turn != expected.steerTurn {
			return false
		}
	} else if event != "input_received" || request != expected.claim.RequestID && !(retainedB && request == "") {
		return false
	}
	delete(p.inputs, seq)
	return true
}

func (p *snajpagentForkInputs) complete() bool {
	return p.initialSequence == 0 && len(p.inputs) == 0
}

func (s *Server) readSnajpagentForkInputs(ctx context.Context, lead *snajpagentHistoryLead, op *SnajpagentTeamScope,
	cohort *snajpagentForkCohort, store *inputdelivery.ManagedStore,
) (map[string]snajpagentForkInputs, error) {
	initial := lead.receipt.Request.InitialInput
	if !snajpagentCommittedInput(lead.custody.Input, initial.OperationID) || planDigest(initial.Text) != initial.WireSHA256 {
		return nil, sessionlaunch.ErrHeld
	}
	inputs := make(map[string]snajpagentForkInputs, len(cohort.seats))
	seats := make(map[string]snajpagentForkSeat, len(cohort.seats))
	writers := make(map[string]sessionlaunch.WriterContinuity, len(cohort.seats))
	for _, seat := range cohort.seats {
		address := seat.ref.Member
		seats[address] = seat
		proof := snajpagentForkInputs{inputs: make(map[uint64]snajpagentPublicInput)}
		if address == "lead" {
			proof.initialSequence, proof.initialID, proof.initialSHA256 = seat.initial.Sequence, seat.initial.RequestID, initial.WireSHA256
		} else {
			continuity, err := op.memberWriterContinuity(ctx, address, seat.member)
			if err != nil {
				return nil, err
			}
			writers[address] = continuity
		}
		inputs[address] = proof
	}
	ref := lead.audience.handle.Conversation
	receipt := SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID, ExpectedReceiptSHA256: lead.audience.receiptSHA256}
	if err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		seat, ok := seats[row.Key.Member]
		if !ok || row.Key.Conversation != seat.ref.Incarnation {
			return false
		}
		if row.Retired {
			return !row.InputIssued
		}
		if !row.InputIssued || row.Claim == nil || row.Intent.Frontier.Sequence > seat.state.Sequence || row.InputProof.Sequence > seat.state.Sequence {
			return false
		}
		proof := inputs[seat.ref.Member]
		proof.issuedDirect = true
		inputs[seat.ref.Member] = proof
		if seat.ref.Member == "lead" {
			_, files, valid := snajpagentArchiveDirectSequence(seat.ref, lead.writerCustody(), receipt, stop.Settled{}, row)
			if !valid || files != nil && row.InputProof.State == inputdelivery.ManagedProofAccepted {
				return false
			}
		} else {
			issuer, ok := snajpagentMemberDirectInterval(row, writers[seat.ref.Member], seat.state.Sequence)
			if !ok {
				return false
			}
			proof, err := snajpagentMemberDirectReceipt(row, seat.ref, issuer.Owner, receipt)
			if err != nil || proof.Status != sessionview.Committed && proof.Status != sessionview.Rejected {
				return false
			}
		}
		if row.InputProof.State == inputdelivery.ManagedProofRefused {
			return true
		}
		var detail snajpagentDirectIntentDetail
		return json.Unmarshal(row.Intent.Detail, &detail) == nil && detail.PlanContext == "" && detail.Files == nil &&
			putSnajpagentForkInput(inputs[seat.ref.Member], row, "", row.Intent.Wire)
	}); err != nil {
		return nil, err
	}
	worker := lead.custody.Spec.Worker
	composer := archiveComposerScope{ref: ref, owner: lead.custody.Owner, binding: lead.originalBinding.Revision,
		receipt: receipt, initialID: initial.OperationID, configDigest: worker.ConfigDigest, provider: lead.receipt.Request.HostProvider,
		menu: s.config.SnajpagentNew.receiptMenu(lead.receipt), nativeDirect: worker.NativeDirect, primaryDaybreak: worker.PrimaryDaybreak,
		fixedPrimarySelection: worker.FixedPrimarySelection, directModel: providerconfig.Model{ID: lead.receipt.Request.Model, Effort: lead.receipt.Request.Effort}}
	if err := composer.readRetiredStops(ctx, store, lead.audience.receipt.UserStateRoot); err != nil {
		return nil, err
	}
	bound := seats["lead"].state.Sequence
	if err := store.ReadComposer(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !composer.matches(row) || row.Intent.Frontier.Sequence > bound || row.InputProof.Sequence > bound {
			return false
		}
		if row.Retired || row.InputProof.State == inputdelivery.ManagedProofRefused {
			return true
		}
		if row.Intent.ComposerAction != inputdelivery.ComposerSteer || row.InputProof.Event != "steering_added" {
			return false
		}
		// Fork has no transfer protocol for the source session's uploads.
		if !snajpagentForkPlainSteer(row) {
			return false
		}
		text := row.Intent.Wire
		if len(text) > 0 && text[0] == '/' {
			if len(text) < 2 || text[1] != '/' {
				return false
			}
			text = text[1:]
		}
		return putSnajpagentForkInput(inputs["lead"], row, row.Intent.TurnID, text)
	}); err != nil {
		return nil, err
	}
	if op.Roster != nil {
		if err := readSnajpagentForkTeamInputs(ctx, op, store, seats); err != nil {
			return nil, err
		}
	}
	return inputs, nil
}

func readSnajpagentForkTeamInputs(ctx context.Context, op *SnajpagentTeamScope, store *inputdelivery.ManagedStore,
	seats map[string]snajpagentForkSeat,
) error {
	custody, roster := op.Custody, *op.Roster
	roles := make(map[string]teamruntime.SnajpagentLifecycleMember, len(roster.Members))
	for _, member := range roster.Members {
		seat, ok := seats[member.Selection.Address]
		if !ok {
			return sessionlaunch.ErrHeld
		}
		roles[seat.ref.Member] = teamruntime.SnajpagentLifecycleMember{Member: member, Original: seat.member, Ready: seat.member, Cut: seat.state.Sequence}
	}
	bound := seats["lead"].state.Sequence
	caller := op.leadCaller()
	if err := teamruntime.ReadSnajpagentLifecycleTeam(ctx, store, caller, custody.Owner,
		filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), custody.Supervisor.ControlGroup, roles,
		func(row inputdelivery.ManagedAttempt) bool {
			return row.Claim != nil && row.Claim.RequestID != custody.Input.RequestID && snajpagentForkDeliverySettled(row, bound)
		}); err != nil {
		return err
	}
	return store.ReadTeamLifecycle(ctx, roster.Scope(), inputdelivery.ManagedIRC, func(row inputdelivery.ManagedAttempt) bool {
		seat, ok := seats[row.Key.Member]
		if !ok || !snajpagentForkDeliverySettled(row, seat.state.Sequence) {
			return false
		}
		recipient := caller
		if seat.ref.Member != "lead" {
			recipient = seat.member.Caller
		}
		return archiveIRCIntentMatches(row, roster, recipient, seat.owner, seat.initial.RequestID)
	})
}

func snajpagentForkDeliverySettled(row inputdelivery.ManagedAttempt, bound uint64) bool {
	if row.Retired {
		return !row.InputIssued
	}
	return row.InputIssued && archiveTeamTerminal(row) && row.InputProof.Sequence <= bound
}

func snajpagentForkPlainSteer(row inputdelivery.ManagedAttempt) bool {
	var detail snajpagentComposerDetail
	return json.Unmarshal(row.Intent.Detail, &detail) == nil && detail.UploadClaimSHA256 == ""
}

func putSnajpagentForkInput(inputs snajpagentForkInputs, row inputdelivery.ManagedAttempt, turn, text string) bool {
	seq := row.InputProof.Sequence
	if _, exists := inputs.inputs[seq]; exists || seq <= inputs.initialSequence ||
		row.InputProof.State != inputdelivery.ManagedProofAccepted || seq <= row.Intent.Frontier.Sequence {
		return false
	}
	inputs.inputs[seq] = snajpagentPublicInput{claim: *row.Claim, predecessor: row.Intent.Frontier,
		textSHA256: inputdelivery.ManagedTextSHA256(text), steerTurn: turn}
	return true
}

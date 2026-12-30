//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func archiveCommunicationRef(sample SnajpagentArchiveSample) agentbackend.ConversationRef {
	return agentbackend.ConversationRef{Backend: snajpagentNewBackend, Session: sample.Target.Session,
		Member: "lead", Incarnation: sample.LeadIncarnation, NativeID: sample.Owner.SessionID}
}

func checkSnajpagentArchiveCommunication(ctx context.Context, stateRoot string, sample SnajpagentArchiveSample) error {
	ref := archiveCommunicationRef(sample)
	store, err := communication.NewStore(stateRoot, ref.Session.Workspace)
	if err != nil {
		return err
	}
	cut, err := store.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || cut.Active || cut.Digest != sample.CommunicationSHA256 {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// Compare both retained sides for a terminal solo or Team archive.
func verifySnajpagentArchivedCommunication(ctx context.Context, scope SnajpagentReceiptScope, sample SnajpagentArchiveSample,
	continuity sessionlaunch.WriterContinuity, check func(context.Context) error, version int,
) (result error) {
	if sample.CommunicationSHA256 == "" && version != 2 {
		return checkSnajpagentArchiveCommunication(ctx, scope.UserStateRoot, sample)
	}
	comms, err := communication.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return err
	}
	ref := archiveCommunicationRef(sample)
	cut, err := comms.ReadSnajpagentLifecycle(ctx, ref)
	if err != nil || cut.Active || cut.Digest != sample.CommunicationSHA256 {
		return sessionlaunch.ErrHeld
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, version, check)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	issuer := sessionlaunch.LeadCustody{
		Owner: sample.Owner, Binding: session.BackendBinding{Revision: 3},
		Spec: sessionlaunch.Spec{InitialOperationID: sample.InitialRequestID},
	}
	plan, err := readArchiveCommunication(ctx, store, cut, ref, issuer, sample.Target.BindingRevision, continuity)
	if err != nil || !plan.settledAt(sample.Journal.Sequence) {
		return sessionlaunch.ErrHeld
	}
	return check(ctx)
}

type archiveCommunicationAttempt struct {
	row   inputdelivery.ManagedAttempt
	proof inputdelivery.ManagedInputProof
}

type archiveCommunicationPlan struct {
	cut      communication.SnajpagentLifecycle
	attempts []archiveCommunicationAttempt
}

func (p archiveCommunicationPlan) settledAt(sequence uint64) bool {
	for _, attempt := range p.attempts {
		if !attempt.row.InputIssued {
			if !attempt.row.Retired {
				return false
			}
			continue
		}
		capture := p.cut.Incoming[attempt.row.Key.ExternalID].Record.SnajpagentDelivery
		if capture == nil || capture.Outcome != string(attempt.proof.State) ||
			(attempt.proof.State != inputdelivery.ManagedProofAccepted && attempt.proof.State != inputdelivery.ManagedProofRefused) ||
			attempt.proof.Sequence > sequence {
			return false
		}
	}
	return true
}

func readArchiveCommunication(ctx context.Context, store *inputdelivery.ManagedStore, cut communication.SnajpagentLifecycle,
	ref agentbackend.ConversationRef, lead sessionlaunch.LeadCustody, bindingThrough uint64,
	continuity ...sessionlaunch.WriterContinuity,
) (archiveCommunicationPlan, error) {
	plan := archiveCommunicationPlan{cut: cut}
	seen := make(map[string]bool)
	err := store.ReadCommunication(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		original, exists := cut.Incoming[row.Key.ExternalID]
		issuer, through := lead, bindingThrough
		if len(continuity) == 1 && row.Claim != nil {
			interval, ok := continuity[0].ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
			if !ok || row.Intent.BindingRevision < interval.FromRevision || row.Intent.BindingRevision > interval.Binding.Revision ||
				row.Intent.Frontier.Sequence != 0 && !interval.ContainsFrontier(sessionview.DirectWatermark(row.Intent.Frontier)) ||
				interval.Outgoing != nil && row.InputIssued && !archiveTeamTerminal(row) ||
				interval.Outgoing != nil && row.InputProof.Sequence != 0 && !interval.Contains(row.InputProof.Sequence, 0) {
				return false
			}
			issuer.Owner, through = interval.Owner, interval.Binding.Revision
		}
		if !exists || seen[row.Key.ExternalID] || !archiveCommunicationMatches(row, original, ref, issuer, through) {
			return false
		}
		seen[row.Key.ExternalID] = true
		plan.attempts = append(plan.attempts, archiveCommunicationAttempt{row: row, proof: row.InputProof})
		return true
	})
	if err != nil {
		return archiveCommunicationPlan{}, err
	}
	for id, original := range cut.Incoming {
		if original.Record.SnajpagentDelivery != nil && !seen[id] {
			return archiveCommunicationPlan{}, sessionlaunch.ErrHeld
		}
	}
	return plan, nil
}

func archiveCommunicationMatches(row inputdelivery.ManagedAttempt, original communication.SnajpagentLifecycleInput,
	ref agentbackend.ConversationRef, lead sessionlaunch.LeadCustody, bindingThrough uint64,
) bool {
	claim, intent, record := row.Claim, row.Intent, original.Record
	if claim == nil || row.Key.Conversation != ref.NativeID || row.Key.Member != "lead" || claim.SessionID != lead.Owner.SessionID ||
		claim.InstanceID != lead.Owner.InstanceID || claim.RequestID == lead.Spec.InitialOperationID ||
		claim.RequestID != inputdelivery.Digest([]string{"snajpagent-communication", original.Selection, record.ID})[:32] ||
		intent.Caller != record.From.Slug() || intent.Incarnation != ref.Incarnation || intent.BindingRevision < lead.Binding.Revision || intent.BindingRevision > bindingThrough ||
		intent.Selection != original.Selection || intent.Wire != original.Envelope || intent.TextSHA256 != inputdelivery.ManagedTextSHA256(original.Envelope) ||
		row.Retired && row.InputIssued {
		return false
	}
	var detail struct {
		Revision string `json:"revision"`
	}
	if json.Unmarshal(intent.Detail, &detail) != nil || string(intent.Detail) != string(snajpagentCommunicationDetail(lead.Owner, detail.Revision)) {
		return false
	}
	mode := "steer"
	if intent.TurnID == "" {
		mode = "direct"
	} else if detail.Revision != "" {
		return false
	}
	capture := record.SnajpagentDelivery
	if capture == nil {
		return !row.InputIssued
	}
	if capture.Instance != claim.InstanceID || capture.RequestID != claim.RequestID || capture.Mode != mode ||
		capture.WireSHA256 != intent.TextSHA256 {
		return false
	}
	switch capture.Outcome {
	case "accepted":
		return row.InputIssued && row.InputProof.State == inputdelivery.ManagedProofAccepted
	case "refused":
		return row.Retired && !row.InputIssued || row.InputIssued && row.InputProof.State == inputdelivery.ManagedProofRefused
	case "pending":
		return row.InputIssued && (row.InputProof.State == inputdelivery.ManagedProofPending ||
			row.InputProof.State == inputdelivery.ManagedProofAccepted || row.InputProof.State == inputdelivery.ManagedProofRefused)
	case "unknown":
		return true
	default:
		return false
	}
}

// resolve checks only the retained writer and original native request. It
// never acquires a controller and leaves storage untouched during preflight.
func (p *archiveCommunicationPlan) resolve(ctx context.Context, lead sessionlaunch.LeadCustody, check func(context.Context) error) (uint64, error) {
	var latest uint64
	var client *sessionview.Client
	var peer func(context.Context) error
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()
	for i := range p.attempts {
		attempt := &p.attempts[i]
		if !attempt.row.InputIssued {
			continue
		}
		if attempt.proof.State != inputdelivery.ManagedProofAccepted && attempt.proof.State != inputdelivery.ManagedProofRefused {
			if attempt.row.Claim == nil || attempt.row.Claim.SessionID != lead.Owner.SessionID || attempt.row.Claim.InstanceID != lead.Owner.InstanceID {
				return 0, sessionlaunch.ErrHeld
			}
			if client == nil {
				var err error
				client, peer, err = ownerlaunch.ConnectView(ctx, filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
					filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), lead.Owner, lead.Supervisor.ControlGroup)
				if err != nil {
					return 0, err
				}
			}
			if check(ctx) != nil || peer(ctx) != nil {
				return 0, sessionlaunch.ErrHeld
			}
			proof, err := lookupArchiveCommunication(ctx, client, attempt.row)
			if err != nil || check(ctx) != nil || peer(ctx) != nil {
				return 0, sessionlaunch.ErrHeld
			}
			attempt.proof = proof
		}
		latest = max(latest, attempt.proof.Sequence)
	}
	return latest, ctx.Err()
}

func lookupArchiveCommunication(ctx context.Context, client *sessionview.Client, row inputdelivery.ManagedAttempt) (inputdelivery.ManagedInputProof, error) {
	intent := row.Intent
	id := row.Claim.RequestID
	proof := inputdelivery.ManagedInputProof{RequestID: id, TurnID: intent.TurnID, Detail: json.RawMessage(`{"schema":1}`)}
	var status sessionview.ReceiptStatus
	if intent.TurnID == "" {
		var detail struct {
			Revision string `json:"revision"`
		}
		if json.Unmarshal(intent.Detail, &detail) != nil {
			return proof, sessionlaunch.ErrHeld
		}
		var revisions []string
		if detail.Revision != "" {
			revisions = append(revisions, detail.Revision)
		}
		target, err := sessionview.NewDirectRequest(client.Identity(), id, intent.ControllerGeneration,
			sessionview.DirectWatermark(intent.Frontier), intent.Wire, revisions...)
		if err != nil {
			return proof, err
		}
		receipt, err := client.LookupDirectReceipt(ctx, target)
		if err != nil || !receipt.ScopedFor(target) {
			return proof, sessionlaunch.ErrHeld
		}
		status, proof.Event, proof.Sequence = receipt.Status, receipt.Event, receipt.Sequence
	} else {
		target := sessionview.TurnRequest{Owner: client.Identity(), RequestID: id, TurnID: intent.TurnID}
		receipt, err := client.LookupTurnReceipt(ctx, target, sessionview.TurnSteer)
		if err != nil || receipt.Request != target || receipt.Operation != sessionview.TurnSteer {
			return proof, sessionlaunch.ErrHeld
		}
		status, proof.Event, proof.Sequence = receipt.Status, receipt.Event, receipt.Sequence
	}
	switch status {
	case sessionview.Committed:
		proof.State = inputdelivery.ManagedProofAccepted
	case sessionview.Rejected:
		proof.State = inputdelivery.ManagedProofRefused
	default:
		return proof, sessionlaunch.ErrHeld
	}
	next := row
	next.InputProof = proof
	return proof, next.Validate(row.Key.Session.Workspace)
}

func (p archiveCommunicationPlan) expire(ctx context.Context, scope SnajpagentReceiptScope, ref agentbackend.ConversationRef,
	store *inputdelivery.ManagedStore, expected string, contactsClosed bool, check func(context.Context) error,
) error {
	if expected == "" || expected != p.cut.Digest || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	for _, attempt := range p.attempts {
		next := attempt.row
		if !next.InputIssued {
			if next.Retired {
				continue
			}
			next.Retired = true
		} else {
			if next.InputProof.State == attempt.proof.State {
				continue
			}
			next.InputProof = attempt.proof
		}
		won, err := store.CAS(ctx, &attempt.row, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return check(ctx) })
		if err != nil || !won {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	communications, err := communication.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return err
	}
	communications.Schema2Write = func(ctx context.Context, run func() error) error {
		if err := check(ctx); err != nil {
			return err
		}
		return run()
	}
	outcomes := make(map[string]string)
	for _, attempt := range p.attempts {
		if attempt.row.InputIssued {
			outcomes[attempt.row.Key.ExternalID] = string(attempt.proof.State)
		} else if p.cut.Incoming[attempt.row.Key.ExternalID].Record.SnajpagentDelivery != nil {
			outcomes[attempt.row.Key.ExternalID] = "refused"
		}
	}
	if err := (communication.Service{Store: communications}).ExpireSnajpagentLifecycle(ctx, ref, expected, outcomes, contactsClosed); err != nil {
		return err
	}
	return check(ctx)
}

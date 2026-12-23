//go:build linux

package teamruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// snajpagentManagedRecords is the private Team projection over the one managed
// delivery ledger. The caller supplies admission from already-held authority;
// it must inspect only its frozen in-memory facts and acquire no lock or I/O.
type snajpagentManagedRecords struct {
	store *inputdelivery.ManagedStore
	admit inputdelivery.ManagedAdmission
}

type snajpagentManagedAdmissionError struct{ err error }

func (e *snajpagentManagedAdmissionError) Error() string { return e.err.Error() }
func (e *snajpagentManagedAdmissionError) Unwrap() error { return e.err }

func newSnajpagentManagedRecords(store *inputdelivery.ManagedStore, admit inputdelivery.ManagedAdmission) snajpagentTeamRecords {
	return &snajpagentManagedRecords{store: store, admit: admit}
}

type snajpagentManagedAssignmentIntent struct {
	Version      int                         `json:"version"`
	Session      agentbackend.SessionRef     `json:"session"`
	Lead         SnajpagentTeamCaller        `json:"lead"`
	AddID        string                      `json:"add_id"`
	Member       SnajpagentTeamMemberRoute   `json:"member"`
	WorkerHost   supervisor.WorkerHostRef    `json:"worker_host"`
	Worker       supervisor.WorkerRequestRef `json:"worker"`
	MessageID    string                      `json:"message_id"`
	FirstInputID string                      `json:"first_input_id,omitempty"`
}

type snajpagentManagedReportIntent struct {
	Version        int                     `json:"version"`
	Session        agentbackend.SessionRef `json:"session"`
	Member         SnajpagentTeamCaller    `json:"member"`
	Lead           SnajpagentTeamCaller    `json:"lead"`
	LeadOwner      ownerlaunch.Owner       `json:"lead_owner"`
	LeadDotdir     string                  `json:"lead_dotdir"`
	LeadExecutable string                  `json:"lead_executable"`
	LeadCgroup     string                  `json:"lead_cgroup"`
	MessageID      string                  `json:"message_id"`
	AssignmentID   string                  `json:"assignment_id"`
}

type snajpagentManagedWorkerDetail struct {
	Receipt *supervisor.WorkerReceipt `json:"receipt,omitempty"`
}

type snajpagentManagedInputDetail struct {
	Receipt *sessionview.Receipt `json:"receipt,omitempty"`
}

type snajpagentManagedReportDetail struct {
	Receipt *sessionview.TurnReceipt `json:"receipt,omitempty"`
}

func (s *snajpagentManagedRecords) Assignment(ctx context.Context, session agentbackend.SessionRef, member string) (snajpagentTeamAssignmentRecord, bool, error) {
	if s == nil || s.store == nil {
		return snajpagentTeamAssignmentRecord{}, false, ErrSnajpagentTeamUnavailable
	}
	attempt, err := s.store.Load(ctx, inputdelivery.ManagedKey{Kind: inputdelivery.ManagedAssignment, Session: session, Member: member})
	if errors.Is(err, inputdelivery.ErrNotFound) {
		return snajpagentTeamAssignmentRecord{}, false, nil
	}
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, false, managedTeamStoreError(err)
	}
	record, err := snajpagentAssignmentFromManaged(attempt)
	return record, err == nil, err
}

func (s *snajpagentManagedRecords) ReserveAssignment(ctx context.Context, record snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	next, err := snajpagentAssignmentToManaged(record)
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, err
	}
	won, err := s.cas(ctx, nil, next)
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, s.classifyCAS(ctx, err, next)
	}
	if !won {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
	}
	return record, nil
}

func (s *snajpagentManagedRecords) BindAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	before, after, err := snajpagentManagedAssignmentPair(prior, next)
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, err
	}
	won, err := s.cas(ctx, &before, after)
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, s.classifyCAS(ctx, err, after)
	}
	if !won {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
	}
	return next, nil
}

func (s *snajpagentManagedRecords) UpdateAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) error {
	before, after, err := snajpagentManagedAssignmentPair(prior, next)
	if err != nil {
		return err
	}
	won, err := s.cas(ctx, &before, after)
	if err != nil {
		return s.classifyCAS(ctx, err, after)
	}
	if !won {
		return ErrSnajpagentTeamConflict
	}
	return nil
}

func (s *snajpagentManagedRecords) Report(ctx context.Context, session agentbackend.SessionRef, member, id string) (snajpagentTeamReportRecord, bool, error) {
	if s == nil || s.store == nil {
		return snajpagentTeamReportRecord{}, false, ErrSnajpagentTeamUnavailable
	}
	attempt, err := s.store.Load(ctx, inputdelivery.ManagedKey{Kind: inputdelivery.ManagedReport, Session: session, Member: member, ExternalID: id})
	if errors.Is(err, inputdelivery.ErrNotFound) {
		return snajpagentTeamReportRecord{}, false, nil
	}
	if err != nil {
		return snajpagentTeamReportRecord{}, false, managedTeamStoreError(err)
	}
	record, err := snajpagentReportFromManaged(attempt)
	return record, err == nil, err
}

func (s *snajpagentManagedRecords) ReserveReport(ctx context.Context, record snajpagentTeamReportRecord) (snajpagentTeamReportRecord, error) {
	next, err := snajpagentReportToManaged(record)
	if err != nil {
		return snajpagentTeamReportRecord{}, err
	}
	won, err := s.cas(ctx, nil, next)
	if err != nil {
		return snajpagentTeamReportRecord{}, s.classifyCAS(ctx, err, next)
	}
	if !won {
		return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
	}
	return record, nil
}

func (s *snajpagentManagedRecords) UpdateReport(ctx context.Context, prior, next snajpagentTeamReportRecord) error {
	before, after, err := snajpagentManagedReportPair(prior, next)
	if err != nil {
		return err
	}
	won, err := s.cas(ctx, &before, after)
	if err != nil {
		return s.classifyCAS(ctx, err, after)
	}
	if !won {
		return ErrSnajpagentTeamConflict
	}
	return nil
}

func (s *snajpagentManagedRecords) cas(ctx context.Context, prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) (bool, error) {
	if s == nil || s.store == nil || s.admit == nil {
		return false, ErrSnajpagentTeamUnavailable
	}
	expected := next
	return s.store.CAS(ctx, prior, next, func(ctx context.Context, candidate inputdelivery.ManagedAttempt) error {
		if !reflect.DeepEqual(candidate, expected) {
			return inputdelivery.ErrInvalid
		}
		if err := s.admit(ctx, candidate); err != nil {
			return &snajpagentManagedAdmissionError{err: err}
		}
		return nil
	})
}

func (s *snajpagentManagedRecords) classifyCAS(ctx context.Context, err error, next inputdelivery.ManagedAttempt) error {
	if err == nil || errors.Is(err, errSnajpagentTeamIDCollision) {
		return err
	}
	var denied *snajpagentManagedAdmissionError
	if errors.As(err, &denied) {
		return denied.err
	}
	if errors.Is(err, inputdelivery.ErrConflict) && next.Claim != nil && s != nil && s.store != nil {
		claimed, claimErr := s.store.Claimed(ctx, *next.Claim)
		if claimErr == nil && claimed.Key != next.Key {
			return errSnajpagentTeamIDCollision
		}
	}
	return managedTeamStoreError(err)
}

func managedTeamStoreError(err error) error {
	if errors.Is(err, inputdelivery.ErrInvalid) || errors.Is(err, inputdelivery.ErrConflict) || errors.Is(err, inputdelivery.ErrNotFound) {
		return ErrSnajpagentTeamConflict
	}
	return err
}

func snajpagentManagedAssignmentPair(prior, next snajpagentTeamAssignmentRecord) (inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt, error) {
	before, err := snajpagentAssignmentToManaged(prior)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, inputdelivery.ManagedAttempt{}, err
	}
	after, err := snajpagentAssignmentToManaged(next)
	return before, after, err
}

func snajpagentManagedReportPair(prior, next snajpagentTeamReportRecord) (inputdelivery.ManagedAttempt, inputdelivery.ManagedAttempt, error) {
	before, err := snajpagentReportToManaged(prior)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, inputdelivery.ManagedAttempt{}, err
	}
	after, err := snajpagentReportToManaged(next)
	return before, after, err
}

func snajpagentAssignmentToManaged(record snajpagentTeamAssignmentRecord) (inputdelivery.ManagedAttempt, error) {
	if record.Schema != 1 || !validAssignmentBinding(record) {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	detail := snajpagentManagedAssignmentIntent{Version: 1, Session: record.Session, Lead: record.Lead,
		AddID: record.AddID, Member: record.Member, WorkerHost: record.WorkerHost, Worker: record.WorkerRef,
		MessageID: record.MessageID, FirstInputID: record.FirstInputID}
	raw, err := snajpagentManagedDetail(detail)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	attempt := inputdelivery.ManagedAttempt{Schema: 1,
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedAssignment, Session: record.Session, Member: record.Member.Member},
		Intent: inputdelivery.ManagedIntent{Caller: "lead", Target: record.Member.Member, Incarnation: record.Member.Incarnation,
			BindingRevision: 1, Selection: inputdelivery.Digest(raw), Operation: record.WorkerRef.RequestID,
			Mode: inputdelivery.ManagedAssignment, Wire: record.Wire, Detail: raw},
		ReadyPublished: record.Ready,
	}
	if record.State != SnajpagentTeamReserved {
		attempt.WorkerIssued = true
	}
	worker, err := snajpagentWorkerProofToManaged(record)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, err
	}
	attempt.WorkerProof = worker
	if record.NativeID != "" {
		attempt.Claim = &inputdelivery.ManagedClaim{SessionID: record.Owner.SessionID, InstanceID: record.Owner.InstanceID, RequestID: record.NativeID}
	}
	if snajpagentAssignmentInputIssued(record) {
		attempt.InputIssued = true
	}
	input, err := snajpagentInputProofToManaged(record)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, err
	}
	attempt.InputProof = input
	if err := attempt.Validate(record.Session.Workspace); err != nil {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	return attempt, nil
}

func snajpagentReportToManaged(record snajpagentTeamReportRecord) (inputdelivery.ManagedAttempt, error) {
	if record.Schema != 1 {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	detail := snajpagentManagedReportIntent{Version: 1, Session: record.Session, Member: record.Member, Lead: record.Lead,
		LeadOwner: record.LeadOwner, LeadDotdir: record.LeadDotdir, LeadExecutable: record.LeadExecutable,
		LeadCgroup: record.LeadCgroup, MessageID: record.MessageID, AssignmentID: record.AssignmentID}
	raw, err := snajpagentManagedDetail(detail)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	attempt := inputdelivery.ManagedAttempt{Schema: 1,
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedReport, Session: record.Session,
			Member: record.Member.Member, ExternalID: record.MessageID},
		Intent: inputdelivery.ManagedIntent{Caller: record.Member.Member, Target: "lead", Incarnation: record.Member.Incarnation,
			BindingRevision: 1, Selection: inputdelivery.Digest(raw), Operation: record.MessageID,
			Mode: inputdelivery.ManagedReport, Wire: record.Wire, TurnID: record.TurnID, Detail: raw},
		Claim: &inputdelivery.ManagedClaim{SessionID: record.LeadOwner.SessionID,
			InstanceID: record.LeadOwner.InstanceID, RequestID: record.NativeID},
	}
	if record.State != SnajpagentTeamReserved {
		attempt.InputIssued = true
	}
	proof, err := snajpagentReportProofToManaged(record)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, err
	}
	attempt.InputProof = proof
	if err := attempt.Validate(record.Session.Workspace); err != nil {
		return inputdelivery.ManagedAttempt{}, ErrSnajpagentTeamConflict
	}
	return attempt, nil
}

func snajpagentWorkerProofToManaged(record snajpagentTeamAssignmentRecord) (inputdelivery.ManagedWorkerProof, error) {
	var state inputdelivery.ManagedProofState
	if record.Worker != nil {
		if record.Worker.RequestID != record.WorkerRef.RequestID {
			return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
		}
		switch record.Worker.State {
		case supervisor.WorkerPending:
			if record.State != SnajpagentTeamPending || record.NativeID != "" {
				return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
			}
			state = inputdelivery.ManagedProofPending
		case supervisor.WorkerUnknown:
			if record.State != SnajpagentTeamUnknown || record.NativeID != "" {
				return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
			}
			state = inputdelivery.ManagedProofUnknown
		case supervisor.WorkerReady:
			if record.NativeID == "" {
				if record.State != SnajpagentTeamWorkerProved {
					return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
				}
			} else {
				switch record.State {
				case SnajpagentTeamWorkerProved, SnajpagentTeamInputIssued, SnajpagentTeamPending,
					SnajpagentTeamUnknown, SnajpagentTeamAccepted, SnajpagentTeamRefused:
				default:
					return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
				}
			}
			state = inputdelivery.ManagedProofReady
		case supervisor.WorkerRefused:
			if record.State != SnajpagentTeamRefused || record.NativeID != "" {
				return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
			}
			state = inputdelivery.ManagedProofRefused
		default:
			return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
		}
	} else if record.NativeID == "" {
		switch record.State {
		case SnajpagentTeamPending:
			state = inputdelivery.ManagedProofPending
		case SnajpagentTeamUnknown:
			return inputdelivery.ManagedWorkerProof{}, nil
		case SnajpagentTeamRefused:
			return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
		}
	}
	if state == "" {
		return inputdelivery.ManagedWorkerProof{}, nil
	}
	raw, err := snajpagentManagedDetail(snajpagentManagedWorkerDetail{Receipt: record.Worker})
	if err != nil {
		return inputdelivery.ManagedWorkerProof{}, ErrSnajpagentTeamConflict
	}
	proof := inputdelivery.ManagedWorkerProof{State: state, RequestID: record.WorkerRef.RequestID, Detail: raw}
	if state == inputdelivery.ManagedProofReady {
		proof.OwnerSession, proof.OwnerInstance = record.Worker.Owner.SessionID, record.Worker.Owner.InstanceID
	}
	return proof, nil
}

func snajpagentAssignmentInputIssued(record snajpagentTeamAssignmentRecord) bool {
	if record.NativeID == "" || record.Worker == nil || record.Worker.State != supervisor.WorkerReady {
		return false
	}
	switch record.State {
	case SnajpagentTeamInputIssued, SnajpagentTeamPending, SnajpagentTeamUnknown,
		SnajpagentTeamAccepted, SnajpagentTeamRefused:
		return true
	default:
		return false
	}
}

func snajpagentInputProofToManaged(record snajpagentTeamAssignmentRecord) (inputdelivery.ManagedInputProof, error) {
	if record.Receipt != nil && record.Receipt.RequestID != record.NativeID {
		return inputdelivery.ManagedInputProof{}, ErrSnajpagentTeamConflict
	}
	if !snajpagentAssignmentInputIssued(record) {
		return inputdelivery.ManagedInputProof{}, nil
	}
	if record.State == SnajpagentTeamInputIssued {
		return inputdelivery.ManagedInputProof{}, nil
	}
	if record.State == SnajpagentTeamUnknown && record.Receipt == nil {
		return inputdelivery.ManagedInputProof{}, nil
	}
	state, event, sequence, err := snajpagentReceiptProjection(record.State, record.Receipt)
	if err != nil || state == "" {
		return inputdelivery.ManagedInputProof{}, err
	}
	raw, err := snajpagentManagedDetail(snajpagentManagedInputDetail{Receipt: record.Receipt})
	if err != nil {
		return inputdelivery.ManagedInputProof{}, ErrSnajpagentTeamConflict
	}
	return inputdelivery.ManagedInputProof{State: state, RequestID: record.NativeID, Event: event, Sequence: sequence, Detail: raw}, nil
}

func snajpagentReportProofToManaged(record snajpagentTeamReportRecord) (inputdelivery.ManagedInputProof, error) {
	if record.Receipt != nil && !sameReportReceiptIdentity(record, *record.Receipt) {
		return inputdelivery.ManagedInputProof{}, ErrSnajpagentTeamConflict
	}
	if record.State == SnajpagentTeamReserved || record.State == SnajpagentTeamInputIssued {
		return inputdelivery.ManagedInputProof{}, nil
	}
	if record.State == SnajpagentTeamUnknown && record.Receipt == nil {
		return inputdelivery.ManagedInputProof{}, nil
	}
	var receipt *sessionview.Receipt
	if record.Receipt != nil {
		if record.Receipt.Status == sessionview.Discarded {
			return inputdelivery.ManagedInputProof{}, ErrSnajpagentTeamConflict
		}
		receipt = &record.Receipt.Receipt
	}
	state, event, sequence, err := snajpagentReceiptProjection(record.State, receipt)
	if err != nil || state == "" {
		return inputdelivery.ManagedInputProof{}, err
	}
	raw, err := snajpagentManagedDetail(snajpagentManagedReportDetail{Receipt: record.Receipt})
	if err != nil {
		return inputdelivery.ManagedInputProof{}, ErrSnajpagentTeamConflict
	}
	return inputdelivery.ManagedInputProof{State: state, RequestID: record.NativeID, Event: event,
		Sequence: sequence, TurnID: record.TurnID, Detail: raw}, nil
}

func snajpagentReceiptProjection(state SnajpagentTeamState, receipt *sessionview.Receipt) (inputdelivery.ManagedProofState, string, uint64, error) {
	if receipt == nil {
		if state == SnajpagentTeamUnknown {
			return inputdelivery.ManagedProofUnknown, "", 0, nil
		}
		return "", "", 0, ErrSnajpagentTeamConflict
	}
	switch receipt.Status {
	case sessionview.Unknown:
		if state != SnajpagentTeamUnknown {
			return "", "", 0, ErrSnajpagentTeamConflict
		}
		return inputdelivery.ManagedProofUnknown, "", 0, nil
	case sessionview.Pending:
		if state != SnajpagentTeamPending {
			return "", "", 0, ErrSnajpagentTeamConflict
		}
		return inputdelivery.ManagedProofPending, "", 0, nil
	case sessionview.Committed:
		if state == SnajpagentTeamAccepted {
			return inputdelivery.ManagedProofAccepted, receipt.Event, receipt.Sequence, nil
		}
		if state == SnajpagentTeamUnknown &&
			(receipt.Event == "future_turn_queued" || receipt.Event == "steering_added") &&
			receipt.Sequence > 0 {
			return inputdelivery.ManagedProofUnexpected, receipt.Event, receipt.Sequence, nil
		}
		return "", "", 0, ErrSnajpagentTeamConflict
	case sessionview.Rejected, sessionview.Discarded:
		if state != SnajpagentTeamRefused {
			return "", "", 0, ErrSnajpagentTeamConflict
		}
		return inputdelivery.ManagedProofRefused, "", 0, nil
	default:
		return "", "", 0, ErrSnajpagentTeamConflict
	}
}

func snajpagentAssignmentFromManaged(attempt inputdelivery.ManagedAttempt) (snajpagentTeamAssignmentRecord, error) {
	if attempt.Retired {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamHeld
	}
	var detail snajpagentManagedAssignmentIntent
	if !snajpagentDecodeManagedDetail(attempt.Intent.Detail, &detail) || detail.Version != 1 {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
	}
	record := snajpagentTeamAssignmentRecord{Schema: 1, Session: detail.Session, Lead: detail.Lead, AddID: detail.AddID,
		Member: detail.Member, WorkerHost: detail.WorkerHost, WorkerRef: detail.Worker, MessageID: detail.MessageID, FirstInputID: detail.FirstInputID,
		Wire: attempt.Intent.Wire, Ready: attempt.ReadyPublished, State: SnajpagentTeamReserved}
	if attempt.WorkerIssued {
		record.State = SnajpagentTeamWorkerIssued
	}
	if attempt.WorkerProof.State != "" {
		var proof snajpagentManagedWorkerDetail
		if !snajpagentDecodeManagedDetail(attempt.WorkerProof.Detail, &proof) {
			return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
		}
		record.Worker = proof.Receipt
		switch attempt.WorkerProof.State {
		case inputdelivery.ManagedProofUnknown:
			record.State = SnajpagentTeamUnknown
		case inputdelivery.ManagedProofPending:
			record.State = SnajpagentTeamPending
		case inputdelivery.ManagedProofReady:
			record.State = SnajpagentTeamWorkerProved
		case inputdelivery.ManagedProofRefused:
			record.State = SnajpagentTeamRefused
		default:
			return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
		}
	}
	if attempt.Claim != nil {
		record.NativeID = attempt.Claim.RequestID
		if record.Worker == nil || record.Worker.State != supervisor.WorkerReady {
			return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
		}
		record.Owner = record.Worker.Owner
		record.Identity = backend.Identity{BackendID: "snajpagent", ScopeKey: record.Member.ScopeKey,
			ConversationID: record.Owner.SessionID, Directory: record.Member.Directory, Generation: record.Owner.InstanceID}
	}
	if attempt.InputIssued {
		record.State = SnajpagentTeamInputIssued
	}
	if attempt.InputProof.State != "" {
		var proof snajpagentManagedInputDetail
		if !snajpagentDecodeManagedDetail(attempt.InputProof.Detail, &proof) {
			return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
		}
		record.Receipt = proof.Receipt
		state, ok := snajpagentStateFromManagedProof(attempt.InputProof.State)
		if !ok {
			return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
		}
		record.State = state
	}
	roundTrip, err := snajpagentAssignmentToManaged(record)
	if err != nil || !reflect.DeepEqual(roundTrip, attempt) {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
	}
	return record, nil
}

func snajpagentReportFromManaged(attempt inputdelivery.ManagedAttempt) (snajpagentTeamReportRecord, error) {
	if attempt.Retired {
		return snajpagentTeamReportRecord{}, ErrSnajpagentTeamHeld
	}
	var detail snajpagentManagedReportIntent
	if !snajpagentDecodeManagedDetail(attempt.Intent.Detail, &detail) || detail.Version != 1 || attempt.Claim == nil {
		return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
	}
	record := snajpagentTeamReportRecord{Schema: 1, Session: detail.Session, Member: detail.Member, Lead: detail.Lead,
		LeadOwner: detail.LeadOwner, LeadDotdir: detail.LeadDotdir, LeadExecutable: detail.LeadExecutable,
		LeadCgroup: detail.LeadCgroup, TurnID: attempt.Intent.TurnID, MessageID: detail.MessageID,
		NativeID: attempt.Claim.RequestID, AssignmentID: detail.AssignmentID, Wire: attempt.Intent.Wire,
		State: SnajpagentTeamReserved}
	if attempt.InputIssued {
		record.State = SnajpagentTeamInputIssued
	}
	if attempt.InputProof.State != "" {
		var proof snajpagentManagedReportDetail
		if !snajpagentDecodeManagedDetail(attempt.InputProof.Detail, &proof) {
			return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
		}
		record.Receipt = proof.Receipt
		state, ok := snajpagentStateFromManagedProof(attempt.InputProof.State)
		if !ok {
			return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
		}
		record.State = state
	}
	roundTrip, err := snajpagentReportToManaged(record)
	if err != nil || !reflect.DeepEqual(roundTrip, attempt) {
		return snajpagentTeamReportRecord{}, ErrSnajpagentTeamConflict
	}
	return record, nil
}

func snajpagentStateFromManagedProof(state inputdelivery.ManagedProofState) (SnajpagentTeamState, bool) {
	switch state {
	case inputdelivery.ManagedProofUnknown:
		return SnajpagentTeamUnknown, true
	case inputdelivery.ManagedProofPending:
		return SnajpagentTeamPending, true
	case inputdelivery.ManagedProofAccepted:
		return SnajpagentTeamAccepted, true
	case inputdelivery.ManagedProofUnexpected:
		return SnajpagentTeamUnknown, true
	case inputdelivery.ManagedProofRefused:
		return SnajpagentTeamRefused, true
	default:
		return "", false
	}
}

func snajpagentManagedDetail(value any) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var canonical any
	if err := decoder.Decode(&canonical); err != nil {
		return nil, err
	}
	data, err = json.Marshal(canonical)
	return json.RawMessage(data), err
}

func snajpagentDecodeManagedDetail(data json.RawMessage, value any) bool {
	if len(data) == 0 || json.Unmarshal(data, value) != nil {
		return false
	}
	exact, err := snajpagentManagedDetail(value)
	return err == nil && bytes.Equal(data, exact)
}

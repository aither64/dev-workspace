package monitoroperation

import (
	"context"
	"errors"
	"os"
)

var ErrCapacity = errors.New("monitor utility concurrency is full; prior execution must be proved terminated")
var errCanceledID = errors.New("monitor ID was canceled before registration")

// Submission projects durable evidence. The utility receipt, source process
// and outcome delivery have separate lifetimes.
type Submission struct {
	Phase       string `json:"phase"`
	SourceState string `json:"sourceState,omitempty"`
}

func (s *Store) submission(op Operation) (Submission, error) {
	source, err := s.sourceState(op)
	if err != nil {
		return Submission{}, err
	}
	phase := "registered"
	switch {
	case op.CanceledAt != nil:
		phase = "cancelled"
		if source == "not_launched" {
			phase = "cancelled_before_launch"
		}
	case op.Launch.TerminatedAt != nil:
		phase = "terminal"
	case op.Launch.Receipt != nil:
		phase = "launched"
	case op.Launch.State != "unsubmitted" && (op.Launch.CreateAttempted || op.Launch.ProjectID != ""):
		phase = "launching"
	}
	return Submission{Phase: phase, SourceState: source}, nil
}

// LookupResult contains no utility instructions, source argv or lead events.
// Explicit successful lookups still return the full original acknowledgement.
type LookupResult struct {
	Schema     int                   `json:"schema"`
	Workspace  string                `json:"workspace"`
	Owner      Owner                 `json:"owner"`
	ID         string                `json:"id,omitempty"`
	Phase      string                `json:"phase"`
	Reason     string                `json:"reason,omitempty"`
	Operations map[string]Submission `json:"operations"`
}

// Match SameLeadOwner. A cancellation must survive reconnect and a new turn,
// and must never reserve an unregistered ID for a different lead.
func canceledIDPath(path string, owner Owner) string {
	return path + ".canceled-" + digest([]string{owner.Slug, owner.RootThreadID, owner.Incarnation, owner.Socket, owner.LeadTarget()})
}

func checkCanceledID(path string, owner Owner) error {
	_, err := os.Lstat(canceledIDPath(path, owner))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errCanceledID
}

type LookupRequest struct {
	ID          string
	Cancel      bool
	FailedStart *StartRequest
	Cause       error
}

// Lookup is only for a verified current lead. Recheck the session after
// acquiring admission. Never infer absence from a helper's exit status.
func (s *Service) Lookup(ctx context.Context, owner Owner, caller string, req LookupRequest) (any, error) {
	id, start := req.ID, req.FailedStart
	if caller == "" || caller != owner.LeadTarget() {
		return nil, errors.New("monitor lookup requires the exact lead")
	}
	unlock, err := s.LockSession(ctx, owner.Slug)
	if err != nil {
		return nil, err
	}
	defer unlock()
	current, err := s.Resolve(owner.Slug)
	if err != nil || current.Slug != owner.Slug || current.RootThreadID != owner.RootThreadID || current.Incarnation != owner.Incarnation || current.LeadTarget() != caller {
		return nil, errors.New("monitor lookup owner changed")
	}
	result := LookupResult{Schema: Schema, Workspace: s.Store.workspace, Owner: current, ID: id, Phase: "not_found"}
	if id == "" && !req.Cancel && start == nil {
		ops, err := s.Store.List(ctx, current.Slug)
		if err != nil {
			return nil, err
		}
		result.Phase = "inventory"
		result.Operations = make(map[string]Submission)
		for _, op := range ops {
			if op.Pi != nil || !SameLeadOwner(current, op.Owner) || op.Disposition == "archived" {
				continue
			}
			summary, err := s.Store.submission(op)
			if err != nil {
				return nil, err
			}
			result.Operations[op.ID] = summary
		}
		return result, nil
	}
	// This is the same per-ID lock used by both reservation paths. Recheck
	// both formats while holding it, even when an earlier read saw ENOENT.
	tx, err := s.Store.lockObserver(ctx, id, true)
	if err != nil {
		return nil, err
	}
	defer tx.close()
	if tx.native != nil && tx.native.Pi == nil && SameLeadOwner(current, tx.native.Owner) {
		// Registration can win between an initial missing read and admission.
		// Keep session admission while transferring to the native transaction.
		if req.Cancel {
			tx.close()
			op, err := s.cancelAdmitted(ctx, current, id)
			if err != nil {
				return nil, err
			}
			return s.AcknowledgeNative(ctx, op)
		}
		if start == nil || tx.native.RequestDigest == digest(*start) {
			return s.AcknowledgeNative(ctx, *tx.native)
		}
	}
	if tx.record != nil || tx.native != nil {
		return nil, errors.New("monitor ID is already registered")
	}
	path, _ := s.Store.path(id)
	if req.Cancel {
		// A timed-out helper may still reach reservation after this cancellation.
		if err := s.Store.writeRecord(canceledIDPath(path, current), []byte(id)); err != nil {
			return nil, err
		}
	}
	if start != nil {
		result.Phase = "not_registered"
		result.Reason = "admission_failed"
		if errors.Is(req.Cause, ErrCapacity) {
			result.Reason = "capacity_full"
		}
		if errors.Is(req.Cause, errCanceledID) {
			result.Reason = "cancelled_before_registration"
		}
	}
	return result, nil
}

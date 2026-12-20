//go:build linux

package inputdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
)

// IssueReservedDirect advances one exact unissued Web lead Direct reservation.
// The caller holds destination exclusion and proves the original owner, the
// absence of a native receipt and fresh action admission for next. The callback
// runs under the store's short write transaction and must perform no native I/O.
// Only an acknowledged commit with a successful gate permits dispatch.
func (s *ManagedStore) IssueReservedDirect(ctx context.Context, prior, next ManagedAttempt, admit ManagedAdmission) (bool, error) {
	if !prior.fresh() {
		return false, ErrInvalid
	}
	expected := prior
	expected.InputIssued = true
	expected.Intent.Frontier = next.Intent.Frontier
	return s.issueExactDirect(ctx, prior, next, expected, nil, admit)
}

// ReissueUnadmittedDirect advances an issued reservation whose original frame
// was never admitted. The caller must attest the supported H owner and, under
// destination exclusion and the newly bound exclusive controller, prove the
// original ID absent on that same native instance before entering the store.
// The exact saved frontier and both IDs remain fixed. A retained input proof,
// an uncertain commit or a stale prior supplies no permission to dispatch.
func (s *ManagedStore) ReissueUnadmittedDirect(ctx context.Context, prior, next ManagedAttempt, admit ManagedAdmission) (bool, error) {
	return s.reissueUnadmittedDirect(ctx, prior, next, nil, admit)
}

// ReissueIntakeDirect applies the same narrow H nonadmission exception to
// the exact linked FIFO head. The caller still owes the original native
// proof under destination exclusion. No new native claim is allocated.
func (s *ManagedStore) ReissueIntakeDirect(ctx context.Context, job ManagedIntake, prior, next ManagedAttempt, admit ManagedAdmission) (bool, error) {
	if job.State != ManagedIntakeDispatching || !job.Head || job.Request == nil || job.Request.Mode != ManagedIntakeSend ||
		len(job.Request.AttachmentIDs) != 0 || job.AttemptKey() != prior.Key || !reflect.DeepEqual(job.Native, prior.Claim) {
		return false, ErrInvalid
	}
	return s.reissueUnadmittedDirect(ctx, prior, next, &job, admit)
}

func (s *ManagedStore) reissueUnadmittedDirect(ctx context.Context, prior, next ManagedAttempt, job *ManagedIntake, admit ManagedAdmission) (bool, error) {
	if !prior.InputIssued || prior.Retired || prior.InputProof.State != "" ||
		next.Intent.ControllerGeneration <= prior.Intent.ControllerGeneration {
		return false, ErrInvalid
	}
	return s.issueExactDirect(ctx, prior, next, prior, job, admit)
}

func (s *ManagedStore) issueExactDirect(ctx context.Context, prior, next, expected ManagedAttempt, job *ManagedIntake, admit ManagedAdmission) (bool, error) {
	if s.version != 2 || s.provisionedWorkspaceName == "" || admit == nil ||
		prior.Validate(s.workspace) != nil || next.Validate(s.workspace) != nil ||
		!plainReservedDirect(prior) {
		return false, ErrInvalid
	}
	expected.Intent.ControllerGeneration = next.Intent.ControllerGeneration
	expected.Intent.Selection = next.Intent.Selection
	if !reflect.DeepEqual(expected, next) {
		return false, ErrInvalid
	}
	before, err := encodeManaged(prior)
	if err != nil {
		return false, err
	}
	body, err := encodeManaged(next)
	if err != nil {
		return false, err
	}

	won := false
	err = s.access(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")

		key := prior.Key
		current, err := s.load(ctx, key)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, prior) {
			return nil
		}
		if job == nil {
			if err := s.checkLegacyIntake(ctx, next); err != nil {
				return err
			}
		} else {
			if available, err := s.intakeAvailable(ctx); err != nil || !available {
				return errors.Join(ErrInvalid, err)
			}
			current, same, err := s.sameIntake(ctx, *job)
			if err != nil || !same {
				return err
			}
			if !intakeMatchesAttempt(current, prior, key.ExternalID) {
				return ErrConflict
			}
		}
		composer := key
		composer.Kind = ManagedComposer
		if _, err := s.load(ctx, composer); err == nil {
			return ErrConflict
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if pending, err := s.selectionPending(ctx); err != nil {
			return err
		} else if pending {
			return ErrConflict
		}
		if err := admit(ctx, next); err != nil {
			return err
		}

		claim := prior.Claim
		result, err := s.db.ExecContext(ctx, `UPDATE managed_attempts SET body=?
WHERE kind=? AND session_workspace=? AND session_slug=? AND session_incarnation=? AND member=? AND conversation=? AND external_id=?
AND native_session=? AND native_instance=? AND native_id=? AND body=? AND proof IS NULL`,
			body, key.Kind, key.Session.Workspace, key.Session.Slug, key.Session.Incarnation, key.Member, key.Conversation, key.ExternalID,
			claim.SessionID, claim.InstanceID, claim.RequestID, before)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil || affected != 1 {
			return err
		}
		if err := s.commit(ctx); err != nil {
			return err
		}
		won = true
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	return won && err == nil, err
}

func plainReservedDirect(row ManagedAttempt) bool {
	if row.Key.Kind != ManagedDirect || row.Key.Member != "lead" || !managedUUID.MatchString(row.Key.ExternalID) ||
		row.Key.Conversation != row.Intent.Incarnation || row.Intent.BindingRevision != 3 {
		return false
	}
	wire := strings.TrimSpace(row.Intent.Wire)
	if wire == "" || strings.HasPrefix(wire, "/") {
		return false
	}
	var detail struct {
		Files       json.RawMessage `json:"files"`
		PlanContext json.RawMessage `json:"plan_context"`
		Protocol    json.RawMessage `json:"protocol"`
	}
	return json.Unmarshal(row.Intent.Detail, &detail) == nil &&
		detail.Files == nil && detail.PlanContext == nil && detail.Protocol == nil
}

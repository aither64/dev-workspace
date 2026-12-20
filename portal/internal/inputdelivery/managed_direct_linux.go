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
	return s.issueExactDirect(ctx, prior, next, expected, admit)
}

// ReissueUnadmittedDirect advances an issued reservation whose original frame
// was never admitted. The caller must attest the supported H owner and, under
// destination exclusion and the newly bound exclusive controller, prove the
// original ID absent on that same native instance before entering the store.
// The exact saved frontier and both IDs remain fixed. A retained input proof,
// an uncertain commit or a stale prior supplies no permission to dispatch.
func (s *ManagedStore) ReissueUnadmittedDirect(ctx context.Context, prior, next ManagedAttempt, admit ManagedAdmission) (bool, error) {
	if !prior.InputIssued || prior.Retired || prior.InputProof.State != "" ||
		next.Intent.ControllerGeneration <= prior.Intent.ControllerGeneration {
		return false, ErrInvalid
	}
	return s.issueExactDirect(ctx, prior, next, prior, admit)
}

func (s *ManagedStore) issueExactDirect(ctx context.Context, prior, next, expected ManagedAttempt, admit ManagedAdmission) (bool, error) {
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

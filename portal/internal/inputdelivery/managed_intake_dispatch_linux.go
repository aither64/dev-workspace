//go:build linux

package inputdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
)

func (s *ManagedStore) sameIntake(ctx context.Context, prior ManagedIntake) (ManagedIntake, bool, error) {
	if !prior.Key.valid(s.workspace, true) || prior.Sequence <= 0 || prior.Revision <= 0 {
		return ManagedIntake{}, false, ErrInvalid
	}
	current, err := s.loadIntake(ctx, prior.Key)
	if err != nil {
		return ManagedIntake{}, false, err
	}
	return current, reflect.DeepEqual(current, prior), nil
}

func (s *ManagedStore) updateIntake(ctx context.Context, prior, next ManagedIntake) error {
	var nativeID any
	if next.Native != nil {
		nativeID = next.Native.RequestID
	}
	result, err := s.db.ExecContext(ctx, "UPDATE "+managedIntakeTable+
		" SET state=?,revision=?,due_ms=?,head=?,attempt=?,native_id=? WHERE sequence=? AND revision=?",
		next.State, next.Revision, next.NextAttemptMS, next.Head, next.Attempt, nativeID, prior.Sequence, prior.Revision)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(ErrConflict, err)
	}
	return nil
}

func (s *ManagedStore) finishIntake(ctx context.Context, prior ManagedIntake, state ManagedIntakeState) (ManagedIntake, error) {
	next := prior
	next.State, next.NextAttemptMS, next.Head = state, 0, false
	next.Revision++
	if err := s.updateIntake(ctx, prior, next); err != nil {
		return ManagedIntake{}, err
	}
	if prior.Head {
		_, err := s.db.ExecContext(ctx, "UPDATE "+managedIntakeTable+
			" SET head=1,revision=revision+1 WHERE sequence=(SELECT sequence FROM "+managedIntakeTable+
			" WHERE "+managedIntakeWhere+" AND "+managedIntakeActive+" ORDER BY sequence LIMIT 1)", prior.Key.args()...)
		if err != nil {
			return ManagedIntake{}, err
		}
	}
	return next, nil
}

func intakeMatchesAttempt(job ManagedIntake, next ManagedAttempt, id string) bool {
	r, d := job.Request, job.Destination
	if r == nil || next.Key != job.Key.managed(r.kind(), id) ||
		next.Intent.Incarnation != job.Key.Conversation || next.Intent.BindingRevision != d.BindingRevision ||
		next.Intent.TurnID != r.TurnID || next.Claim == nil ||
		next.Claim.SessionID != d.Handle.Conversation.NativeID || next.Claim.InstanceID != d.OwnerInstance {
		return false
	}
	action := ComposerAction("")
	switch r.Mode {
	case ManagedIntakeSteer:
		action = ComposerSteer
	case ManagedIntakeQueue:
		action = ComposerEnqueue
	}
	if next.Intent.ComposerAction != action {
		return false
	}
	if r.WireSHA256 == "" && next.Intent.Wire != r.Message || r.WireSHA256 != "" && next.Intent.TextSHA256 != r.WireSHA256 {
		return false
	}
	var detail struct {
		ReceiptID     string          `json:"receipt_id"`
		ReceiptSHA256 string          `json:"receipt_sha256"`
		PlanContext   json.RawMessage `json:"plan_context"`
	}
	return json.Unmarshal(next.Intent.Detail, &detail) == nil && detail.ReceiptID == d.ReceiptID &&
		detail.ReceiptSHA256 == d.ReceiptSHA256 && detail.PlanContext == nil
}

// IssueIntake couples the first durable native issue with the exact current
// FIFO head. Only an acknowledged true permits one native frame. A stale
// snapshot or uncertain commit never grants permission to issue.
func (s *ManagedStore) IssueIntake(ctx context.Context, prior ManagedIntake, issued ManagedAttempt, admit ManagedAdmission) (bool, error) {
	unissued := issued
	unissued.InputIssued = false
	if admit == nil || prior.Attempt < 0 || prior.Attempt == math.MaxInt64 ||
		issued.Validate(s.workspace) != nil || !unissued.fresh() || !validManagedTransition(unissued, issued) ||
		!intakeMatchesAttempt(prior, issued, ManagedIntakeAttemptID(prior)) {
		return false, ErrInvalid
	}
	body, err := encodeManaged(issued)
	if err != nil {
		return false, err
	}
	won := false
	err = s.writeIntake(ctx, func(ctx context.Context) error {
		current, same, err := s.sameIntake(ctx, prior)
		if err != nil || !same || current.State != ManagedIntakeQueued || !current.Head {
			return err
		}
		if err := s.checkIntakeLegacyKeys(ctx, current.Key, current.Key.ID); err != nil {
			return err
		}
		if err := s.checkIntakeLegacyKeys(ctx, current.Key, issued.Key.ExternalID); err != nil {
			return err
		}
		if err := s.checkClaim(ctx, nil, issued); err != nil {
			return err
		}
		if pending, err := s.selectionPending(ctx); err != nil {
			return err
		} else if pending {
			return ErrConflict
		}
		if err := admit(ctx, issued); err != nil {
			return err
		}
		if err := s.insertManagedAttempt(ctx, issued, body); err != nil {
			return err
		}
		next := current
		next.State = ManagedIntakeDispatching
		next.Revision++
		next.Attempt++
		next.Native = issued.Claim
		if err := s.updateIntake(ctx, current, next); err != nil {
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

func (s *ManagedStore) intakeAttempt(ctx context.Context, r ManagedIntake) (ManagedAttempt, error) {
	if r.Attempt == 0 || r.Native == nil || r.Request == nil {
		return ManagedAttempt{}, ErrNotFound
	}
	attempt, err := s.load(ctx, r.AttemptKey())
	if err != nil {
		return ManagedAttempt{}, err
	}
	if !attempt.InputIssued || !reflect.DeepEqual(attempt.Claim, r.Native) ||
		!intakeMatchesAttempt(r, attempt, r.AttemptKey().ExternalID) {
		return ManagedAttempt{}, ErrInvalid
	}
	return attempt, nil
}

// LoadIntakeAttempt passively reads the exact current managed record,
// including native proof committed before the intake was next reconciled.
func (s *ManagedStore) LoadIntakeAttempt(ctx context.Context, prior ManagedIntake) (ManagedAttempt, error) {
	var out ManagedAttempt
	err := s.withIntake(ctx, func(ctx context.Context) error {
		current, same, err := s.sameIntake(ctx, prior)
		if err != nil {
			return err
		}
		if !same {
			return ErrConflict
		}
		out, err = s.intakeAttempt(ctx, current)
		return err
	})
	return out, err
}

func (s *ManagedStore) DeferIntake(ctx context.Context, prior ManagedIntake, nextMS int64) (bool, error) {
	if nextMS <= 0 {
		return false, ErrInvalid
	}
	return s.changeIntakeHead(ctx, prior, func(ctx context.Context, current ManagedIntake) error {
		next := current
		next.NextAttemptMS = nextMS
		next.Revision++
		return s.updateIntake(ctx, current, next)
	})
}

func (s *ManagedStore) changeIntakeHead(ctx context.Context, prior ManagedIntake, change func(context.Context, ManagedIntake) error) (bool, error) {
	won := false
	err := s.writeIntake(ctx, func(ctx context.Context) error {
		current, same, err := s.sameIntake(ctx, prior)
		if err != nil || !same || !current.Head {
			return err
		}
		if err := change(ctx, current); err != nil {
			return err
		}
		won = true
		return nil
	})
	return won && err == nil, err
}

// RefuseIntake retires an exact unissued head after an authoritative
// pre-effect refusal, for example a superseding Stop. It never retires an
// uncertain issued input.
func (s *ManagedStore) RefuseIntake(ctx context.Context, prior ManagedIntake, admit func(context.Context) error) (bool, error) {
	if admit == nil || prior.State != ManagedIntakeQueued {
		return false, ErrInvalid
	}
	return s.changeIntakeHead(ctx, prior, func(ctx context.Context, current ManagedIntake) error {
		if err := admit(ctx); err != nil {
			return err
		}
		_, err := s.finishIntake(ctx, current, ManagedIntakeNotSent)
		return err
	})
}

// ReconcileIntake publishes the strongest linked native proof. An empty,
// pending, unknown or unexpected proof retains the head and its native ID.
func (s *ManagedStore) ReconcileIntake(ctx context.Context, prior ManagedIntake, nextMS int64) (bool, error) {
	if prior.State != ManagedIntakeDispatching || nextMS <= 0 {
		return false, ErrInvalid
	}
	return s.changeIntakeHead(ctx, prior, func(ctx context.Context, current ManagedIntake) error {
		attempt, err := s.intakeAttempt(ctx, current)
		if err != nil {
			return err
		}
		switch attempt.InputProof.State {
		case ManagedProofAccepted:
			_, err = s.finishIntake(ctx, current, ManagedIntakeSent)
		case ManagedProofRefused:
			_, err = s.finishIntake(ctx, current, ManagedIntakeNotSent)
		default:
			next := current
			next.NextAttemptMS = nextMS
			next.Revision++
			err = s.updateIntake(ctx, current, next)
		}
		return err
	})
}

// RetryIntake is distinct from observing refusal. The worker must qualify
// the exact terminal native proof as transient before invoking it, then
// recheck that evidence in admit without acquiring locks or doing I/O.
// The refused attempt and its native claim remain intact.
func (s *ManagedStore) RetryIntake(ctx context.Context, prior ManagedIntake, nextMS int64, admit ManagedAdmission) (bool, error) {
	if prior.State != ManagedIntakeDispatching || prior.Request == nil || prior.Request.Mode != ManagedIntakeSend ||
		nextMS <= 0 || admit == nil {
		return false, ErrInvalid
	}
	return s.changeIntakeHead(ctx, prior, func(ctx context.Context, current ManagedIntake) error {
		attempt, err := s.intakeAttempt(ctx, current)
		if err != nil {
			return err
		}
		if attempt.Retired || attempt.InputProof.State != ManagedProofRefused {
			return ErrConflict
		}
		if err := admit(ctx, attempt); err != nil {
			return err
		}
		next := current
		next.State, next.NextAttemptMS = ManagedIntakeQueued, nextMS
		next.Revision++
		return s.updateIntake(ctx, current, next)
	})
}

// ErrComposerIntakeHead certifies that a different pending delivery blocked
// a fresh legacy Steer or Queue claim before the managed write.
var ErrComposerIntakeHead = fmt.Errorf("durable delivery is ahead of Composer: %w", ErrConflict)

// ErrDirectIntakeHead certifies that a different pending delivery blocked
// a legacy Direct reservation or its transition to issued.
var ErrDirectIntakeHead = fmt.Errorf("durable delivery is ahead of Direct: %w", ErrConflict)

// CheckLegacyDirectIntake checks the legacy FIFO and UUID fences before
// opening a native controller. It does not replace the issue-time CAS.
func (s *ManagedStore) CheckLegacyDirectIntake(ctx context.Context, key ManagedKey) error {
	if s.version != 2 || key.Kind != ManagedDirect || key.validate(s.workspace) != nil {
		return ErrInvalid
	}
	return s.access(ctx, func(ctx context.Context) error { return s.legacyIntakeConflict(ctx, key, "") })
}

// Legacy native proof updates and retirement remain available. Fresh claims
// may neither reuse an admitted UUID (even a tombstone) nor overtake a head.
func (s *ManagedStore) checkLegacyIntake(ctx context.Context, next ManagedAttempt) error {
	key := next.Key
	if key.Kind != ManagedDirect && key.Kind != ManagedComposer {
		return nil
	}
	return s.legacyIntakeConflict(ctx, key, next.Intent.ComposerAction)
}

func (s *ManagedStore) legacyIntakeConflict(ctx context.Context, key ManagedKey, action ComposerAction) error {
	available, err := s.intakeAvailable(ctx)
	if err != nil || !available {
		return err
	}
	k := ManagedIntakeKey{Session: key.Session, Member: key.Member, Conversation: key.Conversation, ID: key.ExternalID}
	// Native queue edits and removals operate on already enqueued content.
	// They share the UUID fence, but do not compete for a new input slot.
	const (
		sameID = iota + 1
		pendingHead
	)
	query := "SELECT CASE WHEN EXISTS(SELECT 1 FROM " + managedIntakeTable + " WHERE " + managedIntakeWhere + " AND id=?) THEN ?"
	args := append(k.args(), k.ID, sameID)
	if action != ComposerEdit && action != ComposerWithdraw {
		query += " WHEN EXISTS(SELECT 1 FROM " + managedIntakeTable + " WHERE " + managedIntakeWhere + " AND head=1) THEN ?"
		args = append(args, k.args()...)
		args = append(args, pendingHead)
	}
	var conflict int
	if err := s.db.QueryRowContext(ctx, query+" ELSE 0 END", args...).Scan(&conflict); err != nil {
		return err
	}
	if conflict == pendingHead {
		if key.Kind == ManagedDirect {
			return ErrDirectIntakeHead
		}
		if action == ComposerSteer || action == ComposerEnqueue {
			return ErrComposerIntakeHead
		}
	}
	if conflict != 0 {
		return ErrConflict
	}
	return nil
}

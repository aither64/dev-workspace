//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// ManagedSelectionRecord is the storage-only projection of one issued primary
// selection. Key uses member lead, the lead incarnation as Conversation and
// the external operation UUID. Issued and Proof remain opaque to inputdelivery;
// the owner must validate both against the indexed key and native claim.
type ManagedSelectionRecord struct {
	Key    ManagedKey
	Claim  ManagedClaim
	Issued []byte
	Proof  []byte
}

// ManagedSelectionValidator validates the owner's canonical issued and proof
// bytes without acquiring locks or performing I/O.
type ManagedSelectionValidator func(ManagedSelectionRecord) error

func (r ManagedSelectionRecord) clone() ManagedSelectionRecord {
	r.Issued = bytes.Clone(r.Issued)
	r.Proof = bytes.Clone(r.Proof)
	return r
}

func (r ManagedSelectionRecord) valid(workspace string, validate ManagedSelectionValidator) error {
	if validate == nil || !r.validProjection(workspace) {
		return ErrInvalid
	}
	return validate(r.clone())
}

func (r ManagedSelectionRecord) validProjection(workspace string) bool {
	return r.Key.Kind == ManagedSelection && r.Key.validateBase(workspace) == nil && r.Key.Member == "lead" &&
		managedHex(r.Key.Conversation, 64) && managedUUID.MatchString(r.Key.ExternalID) && r.Claim.valid() &&
		validManagedSelectionPayload(r.Issued, r.Proof)
}

func validManagedSelectionPayload(issued, proof []byte) bool {
	return len(issued) > 0 && len(issued) <= managedDetailLimit &&
		(proof == nil || (len(proof) > 0 && len(proof) <= managedDetailLimit-len(issued)))
}

// LoadSelection loads one exact external UUID through the v2 selection index.
// It never scans historical delivery rows.
func (s *ManagedStore) LoadSelection(ctx context.Context, uuid string, validate ManagedSelectionValidator) (ManagedSelectionRecord, error) {
	if s.version != 2 || !managedUUID.MatchString(uuid) || validate == nil {
		return ManagedSelectionRecord{}, ErrInvalid
	}
	var out ManagedSelectionRecord
	err := s.access(ctx, func(ctx context.Context) error {
		var err error
		out, err = s.loadSelection(ctx, uuid, validate)
		return err
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		out = ManagedSelectionRecord{}
	}
	return out, err
}

// SelectionPending reports the single v2 unresolved selection hold. The query
// is covered by managed_selection_pending and does not decode a record.
func (s *ManagedStore) SelectionPending(ctx context.Context) (bool, error) {
	if s.version != 2 {
		return false, ErrInvalid
	}
	var pending bool
	err := s.access(ctx, func(ctx context.Context) error {
		var err error
		pending, err = s.selectionPending(ctx)
		return err
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		pending = false
	}
	return pending, err
}

func (s *ManagedStore) selectionPending(ctx context.Context) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		"SELECT 1 FROM managed_attempts WHERE kind=? AND proof IS NULL", ManagedSelection).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

// ReserveSelection atomically stores the immutable issued bytes and native
// claim. Only the acknowledged first insert wins; a commit error is uncertain
// and must be reconciled with LoadSelection.
func (s *ManagedStore) ReserveSelection(ctx context.Context, record ManagedSelectionRecord, validate ManagedSelectionValidator) (bool, error) {
	if s.version != 2 || record.Proof != nil || record.valid(s.workspace, validate) != nil {
		return false, ErrInvalid
	}
	record = record.clone()
	won := false
	err := s.access(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")
		current, err := s.loadSelection(ctx, record.Key.ExternalID, validate)
		switch {
		case err == nil:
			if sameManagedSelectionIssue(current, record) {
				return nil
			}
			return ErrConflict
		case !errors.Is(err, ErrNotFound):
			return err
		}
		held, err := s.selectionPending(ctx)
		if err != nil {
			return err
		}
		if held {
			return ErrConflict
		}
		if err := s.checkSelectionClaim(ctx, record.Claim); err != nil {
			return err
		}
		_, err = s.db.ExecContext(ctx, `INSERT INTO managed_attempts
(kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id,native_session,native_instance,native_id,body,proof)
VALUES(?,?,?,?,?,?,?,?,?,?,?,NULL)`, record.Key.Kind, record.Key.Session.Workspace, record.Key.Session.Slug,
			record.Key.Session.Incarnation, record.Key.Member, record.Key.Conversation, record.Key.ExternalID,
			record.Claim.SessionID, record.Claim.InstanceID, record.Claim.RequestID, record.Issued)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "constraint") {
				return ErrConflict
			}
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
	if err != nil {
		won = false
	}
	return won, err
}

// FinishSelection fills the terminal proof once against the exact immutable
// issue. Every terminal outcome releases only the unresolved workspace hold;
// the logical key and native claim remain.
func (s *ManagedStore) FinishSelection(ctx context.Context, issued ManagedSelectionRecord, proof []byte, validate ManagedSelectionValidator) (bool, error) {
	if s.version != 2 || issued.Proof != nil || proof == nil ||
		!validManagedSelectionPayload(issued.Issued, proof) || issued.valid(s.workspace, validate) != nil {
		return false, ErrInvalid
	}
	issued = issued.clone()
	next := issued.clone()
	next.Proof = bytes.Clone(proof)
	if next.valid(s.workspace, validate) != nil {
		return false, ErrInvalid
	}
	won := false
	err := s.access(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")
		current, err := s.loadSelection(ctx, issued.Key.ExternalID, validate)
		if err != nil {
			return err
		}
		if current.Key != issued.Key || current.Claim != issued.Claim || !bytes.Equal(current.Issued, issued.Issued) {
			return ErrConflict
		}
		if current.Proof != nil {
			if bytes.Equal(current.Proof, next.Proof) {
				return nil
			}
			return ErrConflict
		}
		result, err := s.db.ExecContext(ctx, `UPDATE managed_attempts SET proof=?
WHERE kind=? AND session_workspace=? AND session_slug=? AND session_incarnation=? AND member=? AND conversation=? AND external_id=?
AND native_session=? AND native_instance=? AND native_id=? AND body=? AND proof IS NULL`, next.Proof,
			issued.Key.Kind, issued.Key.Session.Workspace, issued.Key.Session.Slug, issued.Key.Session.Incarnation,
			issued.Key.Member, issued.Key.Conversation, issued.Key.ExternalID, issued.Claim.SessionID,
			issued.Claim.InstanceID, issued.Claim.RequestID, issued.Issued)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return ErrConflict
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
	if err != nil {
		won = false
	}
	return won, err
}

const managedSelectionRead = `SELECT
CASE WHEN typeof(kind)='text' AND typeof(session_workspace)='text' AND typeof(session_slug)='text'
 AND typeof(session_incarnation)='text' AND typeof(member)='text' AND typeof(conversation)='text'
 AND typeof(external_id)='text' THEN kind ELSE '' END,
session_workspace,session_slug,session_incarnation,member,conversation,substr(CAST(external_id AS BLOB),1,37),
CASE WHEN typeof(native_session)='text' THEN substr(CAST(native_session AS BLOB),1,33) END,
CASE WHEN typeof(native_instance)='text' THEN substr(CAST(native_instance AS BLOB),1,33) END,
CASE WHEN typeof(native_id)='text' THEN substr(CAST(native_id AS BLOB),1,33) END,
typeof(body),length(body),
CASE WHEN typeof(body)='blob' AND length(body)>0 AND
 (proof IS NULL OR (typeof(proof)='blob' AND length(proof)>0)) AND
 length(body)+coalesce(length(proof),0)<=?1 THEN body END,
typeof(proof),length(proof),
CASE WHEN typeof(body)='blob' AND length(body)>0 AND
 (proof IS NULL OR (typeof(proof)='blob' AND length(proof)>0)) AND
 length(body)+coalesce(length(proof),0)<=?1 THEN proof END
FROM managed_attempts`

func (s *ManagedStore) loadSelection(ctx context.Context, uuid string, validate ManagedSelectionValidator) (ManagedSelectionRecord, error) {
	row := s.db.QueryRowContext(ctx, managedSelectionRead+` WHERE kind=?2 AND external_id=?3`, managedDetailLimit, ManagedSelection, uuid)
	record, err := s.scanManagedSelection(row)
	if err != nil {
		return ManagedSelectionRecord{}, err
	}
	if record.Key.ExternalID != uuid || validate(record.clone()) != nil {
		return ManagedSelectionRecord{}, ErrInvalid
	}
	return record, nil
}

func (s *ManagedStore) scanManagedSelection(row interface{ Scan(...any) error }) (ManagedSelectionRecord, error) {
	var kind string
	var workspace, slug, incarnation, member, conversation, external string
	var nativeSession, nativeInstance, nativeID sql.NullString
	var body, proof []byte
	var bodyLength int64
	var proofLength sql.NullInt64
	var bodyType, proofType string
	err := row.Scan(&kind, &workspace, &slug, &incarnation, &member, &conversation, &external, &nativeSession, &nativeInstance,
		&nativeID, &bodyType, &bodyLength, &body, &proofType, &proofLength, &proof)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedSelectionRecord{}, ErrNotFound
	}
	if err != nil {
		return ManagedSelectionRecord{}, err
	}
	validProof := proofType == "null" && !proofLength.Valid && proof == nil ||
		proofType == "blob" && proofLength.Valid && proofLength.Int64 > 0 &&
			proofLength.Int64 <= int64(managedDetailLimit)-bodyLength && int64(len(proof)) == proofLength.Int64
	if bodyType != "blob" || bodyLength <= 0 || bodyLength > managedDetailLimit || int64(len(body)) != bodyLength || !validProof {
		return ManagedSelectionRecord{}, ErrInvalid
	}
	if !nativeSession.Valid || !nativeInstance.Valid || !nativeID.Valid {
		return ManagedSelectionRecord{}, ErrInvalid
	}
	record := ManagedSelectionRecord{
		Key: ManagedKey{Kind: ManagedKind(kind), Session: agentbackend.SessionRef{Workspace: workspace, Slug: slug, Incarnation: incarnation}, Member: member,
			Conversation: conversation, ExternalID: external},
		Claim:  ManagedClaim{SessionID: nativeSession.String, InstanceID: nativeInstance.String, RequestID: nativeID.String},
		Issued: bytes.Clone(body), Proof: bytes.Clone(proof),
	}
	if !record.validProjection(s.workspace) {
		return ManagedSelectionRecord{}, ErrInvalid
	}
	return record, nil
}

func (s *ManagedStore) checkSelectionClaim(ctx context.Context, claim ManagedClaim) error {
	var one int
	err := s.db.QueryRowContext(ctx,
		"SELECT 1 FROM managed_attempts WHERE native_session=? AND native_instance=? AND native_id=?",
		claim.SessionID, claim.InstanceID, claim.RequestID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrConflict
}

func sameManagedSelection(left, right ManagedSelectionRecord) bool {
	return sameManagedSelectionIssue(left, right) &&
		(left.Proof == nil) == (right.Proof == nil) && bytes.Equal(left.Proof, right.Proof)
}

func sameManagedSelectionIssue(left, right ManagedSelectionRecord) bool {
	return left.Key == right.Key && left.Claim == right.Claim && bytes.Equal(left.Issued, right.Issued)
}

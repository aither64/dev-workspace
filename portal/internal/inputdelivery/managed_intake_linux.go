//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// Intake has an independent schema version. The provisioned managed store,
// its original tables and PRAGMA user_version retain their v2 contract.
const managedIntakeTable = "managed_intake_v1"

const managedIntakeSchema = `CREATE TABLE managed_intake_v1 (
 sequence INTEGER PRIMARY KEY CHECK(sequence>0),
 workspace TEXT NOT NULL,
 slug TEXT NOT NULL,
 incarnation TEXT NOT NULL,
 member TEXT NOT NULL,
 conversation TEXT NOT NULL,
 id TEXT NOT NULL,
 destination BLOB NOT NULL CHECK(length(destination) BETWEEN 1 AND 16384),
 request BLOB CHECK(request IS NULL OR length(request) BETWEEN 1 AND 131072),
 state TEXT NOT NULL CHECK(state IN ('queued','dispatching','sent','not_sent','dropped')),
 revision INTEGER NOT NULL CHECK(revision>0),
 due_ms INTEGER NOT NULL CHECK(due_ms>=0),
 head INTEGER NOT NULL CHECK(head IN (0,1)),
 attempt INTEGER NOT NULL CHECK(attempt>=0),
 native_id TEXT,
 UNIQUE(workspace,slug,incarnation,member,conversation,id),
 CHECK(request IS NOT NULL OR (state='dropped' AND attempt=0)),
 CHECK((attempt=0 AND native_id IS NULL) OR (attempt>0 AND length(native_id)=32 AND native_id IS NOT NULL)),
 CHECK(state NOT IN ('dispatching','sent') OR attempt>0),
 CHECK(state!='dispatching' OR head=1),
 CHECK(state IN ('queued','dispatching') OR (head=0 AND due_ms=0))
) STRICT`

const (
	managedIntakeRecipient = "workspace,slug,incarnation,member,conversation"
	managedIntakeActive    = "state IN ('queued','dispatching')"
	managedIntakeFIFO      = "CREATE INDEX managed_intake_v1_fifo ON managed_intake_v1(" + managedIntakeRecipient + ",sequence) WHERE " + managedIntakeActive
	managedIntakeHead      = "CREATE UNIQUE INDEX managed_intake_v1_head ON managed_intake_v1(" + managedIntakeRecipient + ") WHERE head=1"
	managedIntakeDue       = "CREATE INDEX managed_intake_v1_due ON managed_intake_v1(due_ms,sequence) WHERE head=1"
	managedIntakeRecent    = "CREATE INDEX managed_intake_v1_recent ON managed_intake_v1(" + managedIntakeRecipient + ",sequence) WHERE state IN ('sent','not_sent','dropped')"
	managedIntakeWhere     = "workspace=? AND slug=? AND incarnation=? AND member=? AND conversation=?"
	managedIntakeColumns   = "workspace,slug,incarnation,member,conversation,id,sequence,revision,state,head,due_ms,attempt,native_id,destination,request"
	managedIntakeListLimit = 100
	managedIntakeCapacity  = 20
)

type ManagedIntakeMode string

const (
	ManagedIntakeSend  ManagedIntakeMode = "send"
	ManagedIntakeSteer ManagedIntakeMode = "steer"
	ManagedIntakeQueue ManagedIntakeMode = "queue"
)

type ManagedIntakeState string

const (
	ManagedIntakeQueued      ManagedIntakeState = "queued"
	ManagedIntakeDispatching ManagedIntakeState = "dispatching"
	ManagedIntakeSent        ManagedIntakeState = "sent"
	ManagedIntakeNotSent     ManagedIntakeState = "not_sent"
	ManagedIntakeDropped     ManagedIntakeState = "dropped"
)

// Conversation is the retained seat incarnation used by the legacy logical
// key. Execution generation and mode must not open another UUID namespace.
type ManagedIntakeKey struct {
	Session                  agentbackend.SessionRef
	Member, Conversation, ID string
}

// ManagedIntakeDestination is frozen evidence for independently checking
// execution authority. No browser token or credential belongs here.
type ManagedIntakeDestination struct {
	Handle                       agentbackend.ExecutionHandle
	ReceiptID, ReceiptSHA256     string
	BindingRevision              uint64
	DeletionEpoch, OwnerInstance string
	StopOperationID              string
	SettingsSHA256, PolicySHA256 string
}

type ManagedIntakeRequest struct {
	Mode              ManagedIntakeMode
	Message           string
	AttachmentIDs     []string
	SelectionSHA256   string
	TurnID            string
	UploadClaimSHA256 string
	WireSHA256        string
}

// ManagedIntake is private storage data, not an HTTP representation.
// Request is nil only on a tombstone created before the first admission.
// Native is the linked legacy key and claim when Attempt is nonzero.
type ManagedIntake struct {
	Key           ManagedIntakeKey
	Destination   ManagedIntakeDestination
	Request       *ManagedIntakeRequest
	Sequence      int64
	Revision      int64
	State         ManagedIntakeState
	Head          bool
	NextAttemptMS int64
	Attempt       int64
	Native        *ManagedClaim
}

type ManagedIntakeCursor struct {
	DueMS, Sequence int64
}

func (r ManagedIntake) Cursor() ManagedIntakeCursor {
	return ManagedIntakeCursor{DueMS: r.NextAttemptMS, Sequence: r.Sequence}
}

func (r ManagedIntake) AttemptKey() ManagedKey {
	if r.Attempt == 0 || r.Request == nil {
		return ManagedKey{}
	}
	return r.Key.managed(r.Request.kind(), managedIntakeAttemptID(r.Key, r.Attempt))
}

// ManagedIntakeAttemptID is the private logical ID for the next attempt. All
// prior links can be derived from the retained ordinal and immutable key.
func ManagedIntakeAttemptID(r ManagedIntake) string {
	return managedIntakeAttemptID(r.Key, r.Attempt+1)
}

func managedIntakeAttemptID(key ManagedIntakeKey, attempt int64) string {
	sum := Digest(struct {
		Schema  string
		Key     ManagedIntakeKey
		Attempt int64
	}{"snajpagent-intake-attempt-v1", key, attempt})
	// UUIDv8 reserves the version and variant fields for this local derivation.
	return sum[:8] + "-" + sum[8:12] + "-8" + sum[13:16] + "-8" + sum[17:20] + "-" + sum[20:32]
}

func (k ManagedIntakeKey) args() []any {
	return []any{k.Session.Workspace, k.Session.Slug, k.Session.Incarnation, k.Member, k.Conversation}
}

func (k ManagedIntakeKey) managed(kind ManagedKind, id string) ManagedKey {
	return ManagedKey{Kind: kind, Session: k.Session, Member: k.Member, Conversation: k.Conversation, ExternalID: id}
}

func (k ManagedIntakeKey) valid(workspace string, withID bool) bool {
	return k.managed(ManagedDirect, k.ID).validateBase(workspace) == nil &&
		managedHex(k.Conversation, 64) && (!withID || managedUUID.MatchString(k.ID))
}

func (d ManagedIntakeDestination) valid(k ManagedIntakeKey) bool {
	ref := d.Handle.Conversation
	return ref.Backend == "snajpagent" && ref.Session == k.Session && ref.Member == k.Member &&
		ref.Incarnation == k.Conversation && managedHex(ref.NativeID, 32) &&
		managedScalar(d.Handle.Generation, 4096) && managedHex(d.ReceiptID, 64) && managedHex(d.ReceiptSHA256, 64) &&
		d.BindingRevision > 0 && managedHex(d.DeletionEpoch, 64) && managedHex(d.OwnerInstance, 32) &&
		(d.StopOperationID == "" || idPattern.MatchString(d.StopOperationID)) &&
		managedHex(d.SettingsSHA256, 64) && managedHex(d.PolicySHA256, 64)
}

func (d ManagedIntakeDestination) sameCustody(other ManagedIntakeDestination) bool {
	d.SettingsSHA256, d.PolicySHA256, d.StopOperationID = other.SettingsSHA256, other.PolicySHA256, other.StopOperationID
	return d == other
}

func (r ManagedIntakeRequest) kind() ManagedKind {
	if r.Mode == ManagedIntakeSend {
		return ManagedDirect
	}
	return ManagedComposer
}

func (r ManagedIntakeRequest) plainLead(k ManagedIntakeKey) bool {
	return k.Member == "lead" && r.Mode == ManagedIntakeSend && len(r.AttachmentIDs) == 0
}

func (r ManagedIntakeRequest) valid(k ManagedIntakeKey) bool {
	if !managedHex(r.SelectionSHA256, 64) || strings.TrimSpace(r.Message) != r.Message ||
		strings.HasPrefix(r.Message, "/") && !strings.HasPrefix(r.Message, "//") ||
		r.Message != "" && !managedWire(r.kind(), r.Message) || len(r.AttachmentIDs) > 50 {
		return false
	}
	files := len(r.AttachmentIDs) > 0
	if files {
		if (r.Mode != ManagedIntakeSend && r.Mode != ManagedIntakeSteer) || !managedHex(r.UploadClaimSHA256, 64) || !managedHex(r.WireSHA256, 64) {
			return false
		}
		seen := make(map[string]bool, len(r.AttachmentIDs))
		for _, id := range r.AttachmentIDs {
			if !managedUUID.MatchString(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
	} else if r.Message == "" || r.UploadClaimSHA256 != "" || r.WireSHA256 != "" {
		return false
	}
	switch r.Mode {
	case ManagedIntakeSend:
		return r.TurnID == "" && (!files || k.Member == "lead")
	case ManagedIntakeSteer:
		return k.Member == "lead" && managedHex(r.TurnID, 32)
	case ManagedIntakeQueue:
		return k.Member == "lead" && r.TurnID == ""
	default:
		return false
	}
}

func decodeManagedIntakeJSON[T any](data []byte, target *T) bool {
	if json.Unmarshal(data, target) != nil {
		return false
	}
	canonical, err := json.Marshal(target)
	return err == nil && bytes.Equal(canonical, data)
}

type intakeScanner interface {
	Scan(...any) error
}

func (s *ManagedStore) scanIntake(row intakeScanner) (ManagedIntake, error) {
	var r ManagedIntake
	var destination, request []byte
	var nativeID sql.NullString
	err := row.Scan(&r.Key.Session.Workspace, &r.Key.Session.Slug, &r.Key.Session.Incarnation, &r.Key.Member,
		&r.Key.Conversation, &r.Key.ID, &r.Sequence, &r.Revision, &r.State, &r.Head, &r.NextAttemptMS, &r.Attempt,
		&nativeID, &destination, &request)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedIntake{}, ErrNotFound
	}
	if err != nil {
		return ManagedIntake{}, err
	}
	if !r.Key.valid(s.workspace, true) || !decodeManagedIntakeJSON(destination, &r.Destination) || !r.Destination.valid(r.Key) {
		return ManagedIntake{}, ErrInvalid
	}
	if request != nil {
		r.Request = new(ManagedIntakeRequest)
		if !decodeManagedIntakeJSON(request, r.Request) || !r.Request.valid(r.Key) {
			return ManagedIntake{}, ErrInvalid
		}
	}
	if nativeID.Valid {
		r.Native = &ManagedClaim{SessionID: r.Destination.Handle.Conversation.NativeID, InstanceID: r.Destination.OwnerInstance, RequestID: nativeID.String}
		if !r.Native.valid() {
			return ManagedIntake{}, ErrInvalid
		}
	}
	return r, nil
}

func (s *ManagedStore) intakeSupported() bool {
	return s.version == 2 && s.provisionedWorkspaceName != ""
}

func (s *ManagedStore) intakeAvailable(ctx context.Context) (bool, error) {
	if !s.intakeSupported() || s.intakeReady {
		return s.intakeReady, nil
	}
	found, err := validateManagedIntakeSchema(ctx, s.db)
	if err == nil && found {
		s.intakeReady = true
	}
	return found, err
}

// IntakeAvailable passively detects the initialized, qualified private schema.
func (s *ManagedStore) IntakeAvailable(ctx context.Context) (bool, error) {
	var available bool
	err := s.access(ctx, func(ctx context.Context) error {
		var err error
		available, err = s.intakeAvailable(ctx)
		return err
	})
	return available, err
}

// HasIntakeWork supplies a lifecycle check under the caller's transition and
// destination guards. A head represents all outstanding rows at its seat.
func (s *ManagedStore) HasIntakeWork(ctx context.Context, session agentbackend.SessionRef) (bool, error) {
	if managedSessionValid(session, s.workspace) != nil {
		return false, ErrInvalid
	}
	var pending bool
	err := s.access(ctx, func(ctx context.Context) error {
		available, err := s.intakeAvailable(ctx)
		if err != nil || !available {
			return err
		}
		return s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+managedIntakeTable+
			" WHERE workspace=? AND slug=? AND incarnation=? AND head=1)",
			session.Workspace, session.Slug, session.Incarnation).Scan(&pending)
	})
	return pending, err
}

// HasRecipientIntakeWork passively checks one retained seat for outstanding
// intake, including an unissued FIFO head. Older stores have no intake work.
func (s *ManagedStore) HasRecipientIntakeWork(ctx context.Context, key ManagedIntakeKey) (bool, error) {
	if !key.valid(s.workspace, false) {
		return false, ErrInvalid
	}
	var pending bool
	err := s.access(ctx, func(ctx context.Context) error {
		available, err := s.intakeAvailable(ctx)
		if err != nil || !available {
			return err
		}
		pending, err = s.intakeHasHead(ctx, key)
		return err
	})
	return pending, err
}

func validateManagedIntakeSchema(ctx context.Context, conn *sql.Conn) (bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name,type,tbl_name,sql FROM sqlite_master
WHERE (tbl_name='managed_intake_v1' AND sql IS NOT NULL)
   OR name IN ('managed_intake_v1','managed_intake_v1_fifo','managed_intake_v1_head','managed_intake_v1_due','managed_intake_v1_recent')`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	want := map[string]string{
		managedIntakeTable: managedIntakeSchema, "managed_intake_v1_fifo": managedIntakeFIFO,
		"managed_intake_v1_head": managedIntakeHead, "managed_intake_v1_due": managedIntakeDue, "managed_intake_v1_recent": managedIntakeRecent,
	}
	seen := 0
	for rows.Next() {
		var name, kind, table, schema string
		if err := rows.Scan(&name, &kind, &table, &schema); err != nil {
			return false, err
		}
		if table != managedIntakeTable || schema != want[name] ||
			(name == managedIntakeTable && kind != "table") || (name != managedIntakeTable && kind != "index") {
			return false, ErrInvalid
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if seen != 0 && seen != len(want) {
		return false, ErrInvalid
	}
	return seen != 0, nil
}

// InitializeIntake explicitly installs or verifies the additive schema. A
// compatible writable portal calls this under its normal transition gate
// before exposing admission. Ordinary reads never create the table.
func (s *ManagedStore) InitializeIntake(ctx context.Context) error {
	if !s.intakeSupported() {
		return ErrInvalid
	}
	return s.access(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")
		found, err := validateManagedIntakeSchema(ctx, s.db)
		if err != nil {
			return err
		}
		if !found {
			schema := strings.Join([]string{managedIntakeSchema, managedIntakeFIFO, managedIntakeHead, managedIntakeDue, managedIntakeRecent}, ";")
			if _, err := s.db.ExecContext(ctx, schema); err != nil {
				return err
			}
			if valid, err := validateManagedIntakeSchema(ctx, s.db); err != nil || !valid {
				return errors.Join(ErrInvalid, err)
			}
		}
		if err := s.commit(ctx); err != nil {
			return err
		}
		s.intakeReady = true
		return nil
	})
}

func (s *ManagedStore) withIntake(ctx context.Context, run func(context.Context) error) error {
	return s.access(ctx, func(ctx context.Context) error {
		found, err := s.intakeAvailable(ctx)
		if err != nil {
			return err
		}
		if !found {
			return ErrInvalid
		}
		return run(ctx)
	})
}

func (s *ManagedStore) writeIntake(ctx context.Context, run func(context.Context) error) error {
	return s.withIntake(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")
		if err := run(ctx); err != nil {
			return err
		}
		return s.commit(ctx)
	})
}

func (s *ManagedStore) loadIntake(ctx context.Context, k ManagedIntakeKey) (ManagedIntake, error) {
	return s.scanIntake(s.db.QueryRowContext(ctx, "SELECT "+managedIntakeColumns+" FROM "+managedIntakeTable+
		" WHERE "+managedIntakeWhere+" AND id=?", append(k.args(), k.ID)...))
}

func (s *ManagedStore) LoadIntake(ctx context.Context, k ManagedIntakeKey) (out ManagedIntake, err error) {
	if !k.valid(s.workspace, true) {
		return out, ErrInvalid
	}
	err = s.withIntake(ctx, func(ctx context.Context) error {
		var e error
		out, e = s.loadIntake(ctx, k)
		return e
	})
	return out, err
}

// ListIntake returns all outstanding and up to recentLimit terminal rows in
// FIFO order. Only the recipient portion of k is used.
func (s *ManagedStore) ListIntake(ctx context.Context, k ManagedIntakeKey, recentLimit int) (out []ManagedIntake, err error) {
	if !k.valid(s.workspace, false) || recentLimit < 0 || recentLimit > managedIntakeListLimit {
		return nil, ErrInvalid
	}
	err = s.withIntake(ctx, func(ctx context.Context) error {
		args := append(k.args(), k.args()...)
		args = append(args, recentLimit)
		query := "SELECT " + managedIntakeColumns + " FROM " + managedIntakeTable + " WHERE " + managedIntakeWhere + " AND " + managedIntakeActive +
			" UNION ALL SELECT * FROM (SELECT " + managedIntakeColumns + " FROM " + managedIntakeTable + " WHERE " + managedIntakeWhere +
			" AND state IN ('sent','not_sent','dropped') ORDER BY sequence DESC LIMIT ?) ORDER BY sequence"
		out, err = s.intakeRows(ctx, query, args...)
		return err
	})
	return out, err
}

func (s *ManagedStore) intakeRows(ctx context.Context, query string, args ...any) ([]ManagedIntake, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManagedIntake
	for rows.Next() {
		r, err := s.scanIntake(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DueIntake scans the partial due-head index. A cursor permits bounded
// pagination when earlier due heads are already in the worker's active set.
func (s *ManagedStore) DueIntake(ctx context.Context, nowMS int64, after ManagedIntakeCursor, limit int) (out []ManagedIntake, err error) {
	if nowMS < 0 || after.DueMS < 0 || after.Sequence < 0 || limit < 1 || limit > managedIntakeListLimit {
		return nil, ErrInvalid
	}
	err = s.withIntake(ctx, func(ctx context.Context) error {
		out, err = s.intakeRows(ctx, "SELECT "+managedIntakeColumns+" FROM "+managedIntakeTable+
			" WHERE head=1 AND due_ms<=? AND (due_ms,sequence)>(?,?) ORDER BY due_ms,sequence LIMIT ?",
			nowMS, after.DueMS, after.Sequence, limit)
		return err
	})
	return out, err
}

func (s *ManagedStore) intakeHasHead(ctx context.Context, k ManagedIntakeKey) (bool, error) {
	var head bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+managedIntakeTable+
		" WHERE "+managedIntakeWhere+" AND head=1)", k.args()...).Scan(&head)
	return head, err
}

func (s *ManagedStore) checkIntakeLegacyKeys(ctx context.Context, k ManagedIntakeKey, id string) error {
	for _, kind := range []ManagedKind{ManagedDirect, ManagedComposer} {
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM managed_attempts
WHERE kind IN (?1,CAST(?1 AS BLOB)) AND session_workspace IN (?2,CAST(?2 AS BLOB))
  AND session_slug IN (?3,CAST(?3 AS BLOB)) AND session_incarnation IN (?4,CAST(?4 AS BLOB))
  AND member IN (?5,CAST(?5 AS BLOB)) AND conversation IN (?6,CAST(?6 AS BLOB))
  AND external_id IN (?7,CAST(?7 AS BLOB)))`,
			kind, k.Session.Workspace, k.Session.Slug, k.Session.Incarnation, k.Member, k.Conversation, id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrConflict
		}
	}
	return nil
}

func (s *ManagedStore) insertIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination,
	request *ManagedIntakeRequest, state ManagedIntakeState) (ManagedIntake, error) {
	if err := s.checkIntakeLegacyKeys(ctx, k, k.ID); err != nil {
		return ManagedIntake{}, err
	}
	dest, err := json.Marshal(d)
	if err != nil || len(dest) > 16384 {
		return ManagedIntake{}, ErrInvalid
	}
	head := false
	if state == ManagedIntakeQueued {
		var count int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+managedIntakeTable+
			" WHERE "+managedIntakeWhere+" AND "+managedIntakeActive+" LIMIT ?)",
			append(k.args(), managedIntakeCapacity)...).Scan(&count); err != nil {
			return ManagedIntake{}, err
		}
		if count >= managedIntakeCapacity {
			return ManagedIntake{}, ErrCapacity
		}
		if exists, err := s.intakeHasHead(ctx, k); err != nil {
			return ManagedIntake{}, err
		} else {
			head = !exists
		}
	}
	var input []byte
	if request != nil {
		input, err = json.Marshal(request)
		if err != nil || len(input) > 131072 {
			return ManagedIntake{}, ErrInvalid
		}
	}
	result, err := s.db.ExecContext(ctx, "INSERT INTO "+managedIntakeTable+" ("+managedIntakeRecipient+
		",id,destination,request,state,revision,due_ms,head,attempt) VALUES (?,?,?,?,?,?,?,?,?,1,0,?,0)",
		append(k.args(), k.ID, dest, input, state, head)...)
	if err != nil {
		return ManagedIntake{}, err
	}
	sequence, err := result.LastInsertId()
	return ManagedIntake{Key: k, Destination: d, Request: request, Sequence: sequence, Revision: 1, State: state, Head: head}, err
}

// AdmitIntake commits before returning a public delivery receipt. admit
// rechecks authority already held by the caller, without locks or native I/O.
func (s *ManagedStore) AdmitIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination, r ManagedIntakeRequest, admit func(context.Context) error) (ManagedIntake, error) {
	row, _, err := s.AdmitIntakeOnce(ctx, k, d, r, admit)
	return row, err
}

// AdmitIntakeOnce also reports whether this transaction created the row.
// Receipt recovery must not reopen work that has since completed.
func (s *ManagedStore) AdmitIntakeOnce(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination, r ManagedIntakeRequest, admit func(context.Context) error) (ManagedIntake, bool, error) {
	return s.admitIntake(ctx, k, d, r, ManagedIntakeQueued, admit)
}

// ResolvePlainIntake recovers an exact plain lead delivery under current
// custody. A caller that has proved a changed selection can fence a missing
// ID with a terminal no-issue row in the same transaction. An unavailable
// selection permits recovery only.
func (s *ManagedStore) ResolvePlainIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination,
	r ManagedIntakeRequest, selectionChanged bool, admit func(context.Context) error) (ManagedIntake, error) {
	if !r.plainLead(k) {
		return ManagedIntake{}, ErrInvalid
	}
	var onMiss ManagedIntakeState
	if selectionChanged {
		onMiss = ManagedIntakeNotSent
	}
	row, _, err := s.admitIntake(ctx, k, d, r, onMiss, admit)
	return row, err
}

// ResolveComposerIntake never enqueues. If the original POST is still in
// flight, serialize with it and make the winning outcome final for this ID.
func (s *ManagedStore) ResolveComposerIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination,
	r ManagedIntakeRequest, admit func(context.Context) error) (ManagedIntake, error) {
	if k.Member != "lead" || r.Mode != ManagedIntakeSteer && r.Mode != ManagedIntakeQueue {
		return ManagedIntake{}, ErrInvalid
	}
	row, _, err := s.admitIntake(ctx, k, d, r, ManagedIntakeNotSent, admit)
	return row, err
}

func (s *ManagedStore) admitIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination,
	r ManagedIntakeRequest, onMiss ManagedIntakeState, admit func(context.Context) error) (ManagedIntake, bool, error) {
	if admit == nil || !k.valid(s.workspace, true) || !d.valid(k) || !r.valid(k) {
		return ManagedIntake{}, false, ErrInvalid
	}
	r.AttachmentIDs = slices.Clone(r.AttachmentIDs)
	if len(r.AttachmentIDs) == 0 {
		r.AttachmentIDs = nil
	}
	var out ManagedIntake
	var inserted bool
	err := s.writeIntake(ctx, func(ctx context.Context) error {
		if err := admit(ctx); err != nil {
			return err
		}
		current, err := s.loadIntake(ctx, k)
		switch {
		case errors.Is(err, ErrNotFound):
			if onMiss == "" {
				return err
			}
			inserted = true
			out, err = s.insertIntake(ctx, k, d, &r, onMiss)
			return err
		case err != nil:
			return err
		case !current.Destination.sameCustody(d):
			return ErrConflict
		case current.Request != nil:
			// A stale-selector refusal records the custody verified at
			// refusal time, even if the original selection later returns.
			unissuedRefusal := current.State == ManagedIntakeNotSent && current.Attempt == 0 && k.Member == "lead" && len(r.AttachmentIDs) == 0
			if !reflect.DeepEqual(*current.Request, r) ||
				onMiss == ManagedIntakeQueued && current.Destination != d && !unissuedRefusal {
				return ErrConflict
			}
		}
		out = current
		return nil
	})
	if err != nil {
		return ManagedIntake{}, false, err
	}
	return out, inserted, nil
}

// DropIntake creates a tombstone even if the first POST has not arrived.
// An issued row is returned as-is, with its original native lookup identity.
func (s *ManagedStore) DropIntake(ctx context.Context, k ManagedIntakeKey, d ManagedIntakeDestination, admit func(context.Context) error) (ManagedIntake, error) {
	if admit == nil || !k.valid(s.workspace, true) || !d.valid(k) {
		return ManagedIntake{}, ErrInvalid
	}
	var out ManagedIntake
	err := s.writeIntake(ctx, func(ctx context.Context) error {
		if err := admit(ctx); err != nil {
			return err
		}
		current, err := s.loadIntake(ctx, k)
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = s.insertIntake(ctx, k, d, nil, ManagedIntakeDropped)
			return err
		case err != nil:
			return err
		case !current.Destination.sameCustody(d):
			return ErrConflict
		case current.State == ManagedIntakeQueued:
			out, err = s.finishIntake(ctx, current, ManagedIntakeDropped)
			return err
		default:
			out = current
			return nil
		}
	})
	if err != nil {
		return ManagedIntake{}, err
	}
	return out, nil
}

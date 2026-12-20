//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

const (
	managedDetailLimit     = 64 << 10
	managedRecordLimit     = 512 << 10
	managedDirectWireLimit = 20_000
	// Team validates a 20,000-byte message before adding its fixed envelope.
	// These are the resulting exact maxima for a 64-byte member name.
	managedAssignmentWireLimit = 20_237
	managedReportWireLimit     = 20_096
	managedAttemptsSchema      = `CREATE TABLE managed_attempts (
 kind TEXT NOT NULL,
 session_workspace TEXT NOT NULL,
 session_slug TEXT NOT NULL,
 session_incarnation TEXT NOT NULL,
 member TEXT NOT NULL,
 conversation TEXT NOT NULL,
 external_id TEXT NOT NULL,
 native_session TEXT,
 native_instance TEXT,
 native_id TEXT,
 body BLOB NOT NULL,
 PRIMARY KEY(kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id),
 CHECK((native_session IS NULL AND native_instance IS NULL AND native_id IS NULL) OR
       (native_session IS NOT NULL AND native_instance IS NOT NULL AND native_id IS NOT NULL))
)`
	managedAttemptsSchemaV2 = `CREATE TABLE managed_attempts (
 kind TEXT NOT NULL,
 session_workspace TEXT NOT NULL,
 session_slug TEXT NOT NULL,
 session_incarnation TEXT NOT NULL,
 member TEXT NOT NULL,
 conversation TEXT NOT NULL,
 external_id TEXT NOT NULL,
 native_session TEXT,
 native_instance TEXT,
 native_id TEXT,
 body BLOB NOT NULL,
 proof BLOB,
 PRIMARY KEY(kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id),
 CHECK((native_session IS NULL AND native_instance IS NULL AND native_id IS NULL) OR
       (native_session IS NOT NULL AND native_instance IS NOT NULL AND native_id IS NOT NULL)),
 CHECK(kind != 'selection' OR native_session IS NOT NULL),
 CHECK(kind = 'selection' OR proof IS NULL),
 CHECK(typeof(body) = 'blob'),
 CHECK(proof IS NULL OR typeof(proof) = 'blob'),
 CHECK(kind != 'selection' OR (length(body) > 0 AND
       (proof IS NULL OR length(proof) > 0) AND
       length(body) + coalesce(length(proof),0) <= 65536))
)`
	managedNativeClaimSchema       = `CREATE UNIQUE INDEX managed_native_claim ON managed_attempts(native_session,native_instance,native_id) WHERE native_session IS NOT NULL`
	managedSelectionExternalSchema = `CREATE UNIQUE INDEX managed_selection_external ON managed_attempts(external_id) WHERE kind='selection'`
	managedSelectionPendingSchema  = `CREATE UNIQUE INDEX managed_selection_pending ON managed_attempts(kind) WHERE kind='selection' AND proof IS NULL`
)

const managedStoreSchema = `CREATE TABLE metadata (id INTEGER PRIMARY KEY CHECK(id=1), version INTEGER NOT NULL, workspace TEXT NOT NULL);
` + managedAttemptsSchema + `;
` + managedNativeClaimSchema + `;
PRAGMA user_version=1;`

const managedStoreSchemaV2 = `CREATE TABLE metadata (id INTEGER PRIMARY KEY CHECK(id=1), version INTEGER NOT NULL, workspace TEXT NOT NULL);
` + managedAttemptsSchemaV2 + `;
` + managedNativeClaimSchema + `;
` + managedSelectionExternalSchema + `;
` + managedSelectionPendingSchema + `;
PRAGMA user_version=2;`

// Project TEXT as bytes, retaining one extra byte to expose an oversized
// value. Other storage classes produce an invalid empty key or claim. The
// matched rows and the order of the original indexed columns stay intact.
const managedDirectReadQuery = `SELECT
CASE WHEN typeof(kind)='text' AND typeof(session_workspace)='text' AND typeof(session_slug)='text' AND
          typeof(session_incarnation)='text' AND typeof(member)='text'
     THEN substr(CAST(member AS BLOB),1,64+1) ELSE X'' END,
CASE WHEN typeof(conversation)!='text' THEN X'00' WHEN conversation='' THEN ''
     ELSE substr(CAST(conversation AS BLOB),1,4096+1) END,
CASE WHEN typeof(external_id)!='text' THEN X'00' WHEN external_id='' THEN ''
     ELSE substr(CAST(external_id AS BLOB),1,36+1) END,
CASE typeof(native_session) WHEN 'text' THEN substr(CAST(native_session AS BLOB),1,32+1) WHEN 'null' THEN NULL ELSE X'00' END,
CASE typeof(native_instance) WHEN 'text' THEN substr(CAST(native_instance AS BLOB),1,32+1) WHEN 'null' THEN NULL ELSE X'00' END,
CASE typeof(native_id) WHEN 'text' THEN substr(CAST(native_id AS BLOB),1,32+1) WHEN 'null' THEN NULL ELSE X'00' END,
CASE WHEN typeof(body)='blob' THEN length(body) END,
CASE WHEN typeof(body)='blob' AND length(body) BETWEEN 1 AND ? THEN body END
FROM managed_attempts
WHERE kind IN (?2,CAST(?2 AS BLOB))
  AND session_workspace IN (?3,CAST(?3 AS BLOB))
  AND session_slug IN (?4,CAST(?4 AS BLOB))
  AND session_incarnation IN (?5,CAST(?5 AS BLOB))
ORDER BY kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id`

const managedTeamExistsQuery = `SELECT EXISTS(
SELECT 1 FROM managed_attempts
WHERE kind IN (?1,CAST(?1 AS BLOB),?2,CAST(?2 AS BLOB),?6,CAST(?6 AS BLOB),?7,CAST(?7 AS BLOB),?8,CAST(?8 AS BLOB))
  AND session_workspace IN (?3,CAST(?3 AS BLOB))
  AND session_slug IN (?4,CAST(?4 AS BLOB))
  AND session_incarnation IN (?5,CAST(?5 AS BLOB))
)`

type ManagedKind string

const (
	ManagedAssignment    ManagedKind = "assignment"
	ManagedPeerStartup   ManagedKind = "peer-startup"
	ManagedReport        ManagedKind = "report"
	ManagedDirect        ManagedKind = "direct"
	ManagedCommunication ManagedKind = "communication"
	ManagedIRC           ManagedKind = "irc"
	ManagedSelection     ManagedKind = "selection"
	ManagedComposer      ManagedKind = "composer"
)

// ManagedOrdinarySubmitProtocol is reserved for lead Direct-key rows dispatched
// with the explicitly selected ordinary native Submit protocol.
const ManagedOrdinarySubmitProtocol = "ordinary-v1"

type ManagedProofState string

const (
	ManagedProofUnknown    ManagedProofState = "unknown"
	ManagedProofPending    ManagedProofState = "pending"
	ManagedProofReady      ManagedProofState = "ready"
	ManagedProofAccepted   ManagedProofState = "accepted"
	ManagedProofRefused    ManagedProofState = "refused"
	ManagedProofUnexpected ManagedProofState = "unexpected"
)

var (
	managedSlug   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]*$`)
	managedMember = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	managedUUID   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// ManagedKey is the exact logical idempotency key. Assignment deliberately has
// no external ID: one member has one first formal assignment reservation.
type ManagedKey struct {
	Kind         ManagedKind
	Session      agentbackend.SessionRef
	Member       string
	Conversation string
	ExternalID   string
}

type ManagedFrontier struct {
	Sequence uint64
	End      uint64
	SHA256   string
}

// ManagedIntent is immutable. Detail is canonical caller-owned JSON for facts
// such as the Add and staged worker reference which this package must retain
// but cannot interpret without a reverse dependency.
type ComposerAction string

const (
	ComposerEnqueue  ComposerAction = "enqueue"
	ComposerEdit     ComposerAction = "edit"
	ComposerWithdraw ComposerAction = "withdraw"
	ComposerSteer    ComposerAction = "steer"
)

func (a ComposerAction) event() string {
	switch a {
	case ComposerEnqueue:
		return "future_turn_queued"
	case ComposerEdit:
		return "future_turn_edited"
	case ComposerWithdraw:
		return "future_turn_cancelled"
	case ComposerSteer:
		return "steering_added"
	default:
		return ""
	}
}

type ManagedIntent struct {
	ComposerAction       ComposerAction `json:",omitempty"`
	Caller, Target       string
	Incarnation          string
	BindingRevision      uint64
	Selection            string
	Operation            string
	Mode                 ManagedKind
	Wire                 string
	TurnID               string
	ControllerGeneration uint64
	Frontier             ManagedFrontier
	TextSHA256           string
	Detail               json.RawMessage
}

type ManagedClaim struct {
	SessionID, InstanceID, RequestID string
}

type ManagedWorkerProof struct {
	State                       ManagedProofState
	RequestID                   string
	OwnerSession, OwnerInstance string
	Detail                      json.RawMessage `json:",omitempty"`
}

type ManagedInputProof struct {
	State     ManagedProofState
	RequestID string
	Event     string
	Sequence  uint64
	TurnID    string
	Detail    json.RawMessage `json:",omitempty"`
}

// ManagedAttempt holds one complete operation. Worker and input issuance are
// separate once-only claims. Retirement never clears the original key, native
// claim or strongest proof.
type ManagedAttempt struct {
	Schema         int
	Key            ManagedKey
	Intent         ManagedIntent
	Claim          *ManagedClaim
	WorkerIssued   bool
	WorkerProof    ManagedWorkerProof
	InputIssued    bool
	InputProof     ManagedInputProof
	ReadyPublished bool
	Retired        bool
}

// ManagedAdmission runs inside the caller-supplied transition gate and the
// short SQLite write transaction. It must only inspect already-held authority
// and destination claims; it must not acquire locks or perform native I/O.
type ManagedAdmission func(context.Context, ManagedAttempt) error

type ManagedStore struct {
	db                       *sql.Conn
	pool                     *sql.DB
	workspace, path          string
	version                  int
	provisionedWorkspaceName string
	intakeReady              bool
	gate                     Gate
	mu                       sync.Mutex
	closed                   bool
	closeErr                 error
	stopCtx                  context.Context
	stop                     context.CancelFunc
	active                   sync.WaitGroup
	commit                   func(context.Context) error
}

func ManagedPath(root, workspace string) string {
	return filepath.Join(userstate.WorkspaceDirectory(root, "snajpagent", workspace), "delivery.sqlite")
}

// CreateManaged is the raw schema-v1 creation primitive used only by the
// offline ProvisionManaged boundary and its fixtures. It refuses an existing
// file; service and recovery callers must use OpenProvisionedManaged.
func CreateManaged(ctx context.Context, root, workspace string, gate Gate) (*ManagedStore, error) {
	return openManagedVersion(ctx, root, workspace, gate, privateSQLiteCreate, true, 1)
}

// OpenManaged is the raw existing-database primitive used by the provisioning
// boundary and unactivated private callers and fixtures. It creates neither
// directory nor database; service and cold-recovery callers must use
// OpenProvisionedManaged.
func OpenManaged(ctx context.Context, root, workspace string, gate Gate) (*ManagedStore, error) {
	return openManagedVersion(ctx, root, workspace, gate, privateSQLiteExisting, false, 1)
}

func openManagedVersion(ctx context.Context, root, workspace string, gate Gate, mode privateSQLiteMode, initialize bool, version int) (*ManagedStore, error) {
	if gate == nil || version != 1 && version != 2 || !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return nil, ErrInvalid
	}
	stopCtx, stop := context.WithCancel(context.Background())
	s := &ManagedStore{workspace: workspace, path: ManagedPath(root, workspace), version: version, gate: gate, stopCtx: stopCtx, stop: stop}
	err := gate(ctx, func() error {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			companion := s.path + suffix
			if _, err := os.Lstat(companion); err == nil {
				if initialize {
					return ErrConflict
				}
				if err := private(companion, false); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		var pool *sql.DB
		var conn *sql.Conn
		var err error
		if initialize {
			pool, conn, err = openPrivateSQLite(ctx, s.path, mode)
		} else {
			pool, conn, err = openExistingPrivateSQLite(ctx, s.path)
		}
		if err != nil {
			if initialize && errors.Is(err, os.ErrExist) {
				return ErrConflict
			}
			return err
		}
		s.pool, s.db = pool, conn
		if err = s.initialize(ctx, initialize); err != nil {
			conn.Close()
			pool.Close()
			return err
		}
		s.commit = func(ctx context.Context) error {
			_, err := s.db.ExecContext(ctx, "COMMIT")
			return err
		}
		return nil
	})
	if err != nil {
		stop()
		return nil, err
	}
	return s, nil
}

func (s *ManagedStore) initialize(ctx context.Context, create bool) error {
	if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer s.db.ExecContext(context.Background(), "ROLLBACK")
	if !create {
		// Provisioned v1 persists WAL. Observe it on this locked connection;
		// assigning a mode here could mutate and adopt a lookalike database.
		var journalMode string
		if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			return err
		}
		if journalMode != "wal" {
			return ErrInvalid
		}
	}
	if create {
		var version int
		if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		var tables int
		if version != 0 {
			return ErrInvalid
		}
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
			return err
		}
		if tables != 0 {
			return ErrInvalid
		}
		schema := managedStoreSchema
		if s.version == 2 {
			schema = managedStoreSchemaV2
		}
		if _, err := s.db.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, "INSERT INTO metadata VALUES(1,?,?)", s.version, s.workspace); err != nil {
			return err
		}
	}
	if err := validateManagedSchema(ctx, s.db, s.workspace, s.version); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "COMMIT")
	return err
}
func validateManagedSchema(ctx context.Context, connection *sql.Conn, workspace string, expectedVersion int) error {
	var version, storedVersion, triggerCount int
	var storedWorkspace, tableSchema, indexSchema string
	if err := connection.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != expectedVersion {
		return ErrInvalid
	}
	if err := connection.QueryRowContext(ctx, "SELECT version,workspace FROM metadata WHERE id=1").Scan(&storedVersion, &storedWorkspace); err != nil {
		return err
	}
	if storedVersion != expectedVersion || storedWorkspace != workspace {
		return ErrInvalid
	}
	if err := connection.QueryRowContext(ctx,
		"SELECT sql FROM sqlite_master WHERE type='table' AND name='managed_attempts' AND tbl_name='managed_attempts'").Scan(&tableSchema); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalid
		}
		return err
	}
	if err := connection.QueryRowContext(ctx,
		"SELECT sql FROM sqlite_master WHERE type='index' AND name='managed_native_claim' AND tbl_name='managed_attempts'").Scan(&indexSchema); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalid
		}
		return err
	}
	wantTable := managedAttemptsSchema
	if expectedVersion == 2 {
		wantTable = managedAttemptsSchemaV2
	}
	if tableSchema != wantTable || indexSchema != managedNativeClaimSchema {
		return ErrInvalid
	}
	if expectedVersion == 2 {
		indexes := map[string]string{
			"managed_native_claim":       managedNativeClaimSchema,
			"managed_selection_external": managedSelectionExternalSchema,
			"managed_selection_pending":  managedSelectionPendingSchema,
		}
		rows, err := connection.QueryContext(ctx,
			"SELECT name,sql FROM sqlite_master WHERE type='index' AND tbl_name='managed_attempts' AND sql IS NOT NULL ORDER BY name")
		if err != nil {
			return err
		}
		defer rows.Close()
		seen := 0
		for rows.Next() {
			var name, schema string
			if err := rows.Scan(&name, &schema); err != nil {
				return err
			}
			if indexes[name] != schema {
				return ErrInvalid
			}
			seen++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if seen != len(indexes) {
			return ErrInvalid
		}
	}
	if err := connection.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name='managed_attempts'").Scan(&triggerCount); err != nil {
		return err
	}
	if triggerCount != 0 {
		return ErrInvalid
	}
	return nil
}

func (s *ManagedStore) access(ctx context.Context, run func(context.Context) error) error {
	s.mu.Lock()
	if s.closed || s.stopCtx.Err() != nil {
		s.mu.Unlock()
		return sql.ErrConnDone
	}
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.stopCtx, cancel)
	defer func() { stop(); cancel() }()
	return s.gate(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return sql.ErrConnDone
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return run(ctx)
	})
}

func (s *ManagedStore) Close(ctx context.Context) error {
	s.stop()
	s.mu.Lock()
	if s.closed {
		err := s.closeErr
		s.mu.Unlock()
		return err
	}
	s.closed = true
	s.mu.Unlock()
	s.active.Wait()
	err := s.gate(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return errors.Join(s.db.Close(), s.pool.Close())
	})
	if err != nil {
		err = errors.Join(ErrDeferredClose, err)
	}
	s.mu.Lock()
	s.closeErr = err
	s.mu.Unlock()
	return err
}

func (s *ManagedStore) Load(ctx context.Context, key ManagedKey) (ManagedAttempt, error) {
	if key.validate(s.workspace) != nil || key.Kind == ManagedComposer && s.version != 2 {
		return ManagedAttempt{}, ErrInvalid
	}
	var out ManagedAttempt
	err := s.access(ctx, func(ctx context.Context) error {
		var err error
		out, err = s.load(ctx, key)
		return err
	})
	return out, err
}

// HasTeamAttempts checks for assignment, report or Communication evidence at the exact
// session prefix, irrespective of its body's validity or retention state.
// The caller keeps its exclusion through use of an absence result.
func (s *ManagedStore) HasTeamAttempts(ctx context.Context, session agentbackend.SessionRef) (bool, error) {
	return s.hasLifecycleAttempts(ctx, session, ManagedCommunication)
}

func (s *ManagedStore) hasLifecycleAttempts(ctx context.Context, session agentbackend.SessionRef, extra ManagedKind) (bool, error) {
	if managedSessionValid(session, s.workspace) != nil {
		return false, ErrInvalid
	}
	var found bool
	err := s.access(ctx, func(ctx context.Context) error {
		return s.db.QueryRowContext(ctx, managedTeamExistsQuery, ManagedAssignment, ManagedReport,
			session.Workspace, session.Slug, session.Incarnation, extra, ManagedIRC, ManagedPeerStartup).Scan(&found)
	})
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return found, nil
}

// HasMemberAttempts includes retained IRC claims even if their roster is gone.
func (s *ManagedStore) HasMemberAttempts(ctx context.Context, session agentbackend.SessionRef) (bool, error) {
	return s.hasLifecycleAttempts(ctx, session, ManagedIRC)
}

// ReadDirect validates every direct attempt at the exact session primary-key
// prefix and passes it to check in deterministic key order. check must be a
// pure in-memory predicate over facts collected before this call. The caller
// must not use any predicate result unless ReadDirect returns nil: later rows,
// cancellation, SQL close, or the enclosing admission can still fail.
func (s *ManagedStore) ReadDirect(ctx context.Context, session agentbackend.SessionRef, check func(ManagedAttempt) bool) error {
	return s.readLifecycleAttempts(ctx, session, ManagedDirect, check)
}

func (s *ManagedStore) ReadCommunication(ctx context.Context, session agentbackend.SessionRef, check func(ManagedAttempt) bool) error {
	return s.readLifecycleAttempts(ctx, session, ManagedCommunication, check)
}

func (s *ManagedStore) ReadComposer(ctx context.Context, session agentbackend.SessionRef, check func(ManagedAttempt) bool) error {
	return s.readLifecycleAttempts(ctx, session, ManagedKind("composer"), check)
}

// ReadTeamLifecycle uses the same protected primary-key scan for each Team
// kind. A first-assignment reservation can exist before a native claim.
func (s *ManagedStore) ReadTeamLifecycle(ctx context.Context, session agentbackend.SessionRef, kind ManagedKind, check func(ManagedAttempt) bool) error {
	switch kind {
	case ManagedAssignment, ManagedReport, ManagedIRC, ManagedPeerStartup:
		return s.readLifecycleAttempts(ctx, session, kind, check)
	default:
		return ErrInvalid
	}
}

func (s *ManagedStore) readLifecycleAttempts(ctx context.Context, session agentbackend.SessionRef, kind ManagedKind, check func(ManagedAttempt) bool) error {
	if check == nil || managedSessionValid(session, s.workspace) != nil {
		return ErrInvalid
	}
	err := s.access(ctx, func(ctx context.Context) error {
		rows, err := s.db.QueryContext(ctx, managedDirectReadQuery, managedRecordLimit, kind,
			session.Workspace, session.Slug, session.Incarnation)
		if err != nil {
			return err
		}
		closeRows := func(result error) error {
			return errors.Join(result, rows.Close())
		}
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				return closeRows(err)
			}
			var member, conversation, external string
			var nativeSession, nativeInstance, nativeID sql.NullString
			var bodySize sql.NullInt64
			var data []byte
			if err := rows.Scan(&member, &conversation, &external, &nativeSession, &nativeInstance, &nativeID, &bodySize, &data); err != nil {
				return closeRows(err)
			}
			if !bodySize.Valid || bodySize.Int64 < 1 || bodySize.Int64 > managedRecordLimit || int64(len(data)) != bodySize.Int64 {
				return closeRows(ErrInvalid)
			}
			indexed := ManagedKey{Kind: kind, Session: session, Member: member, Conversation: conversation, ExternalID: external}
			claim := ManagedClaim{SessionID: nativeSession.String, InstanceID: nativeInstance.String, RequestID: nativeID.String}
			unclaimedAssignment := (kind == ManagedAssignment || kind == ManagedPeerStartup) && !nativeSession.Valid && !nativeInstance.Valid && !nativeID.Valid
			if indexed.validate(s.workspace) != nil || (!unclaimedAssignment && !claim.valid()) {
				return closeRows(ErrInvalid)
			}
			record, err := decodeManagedIndexed(data, s.workspace, nativeSession, nativeInstance, nativeID)
			if err != nil || record.Key != indexed {
				return closeRows(ErrInvalid)
			}
			if !check(record) {
				return closeRows(ErrInvalid)
			}
			if err := ctx.Err(); err != nil {
				return closeRows(err)
			}
		}
		if err := rows.Err(); err != nil {
			return closeRows(err)
		}
		if err := ctx.Err(); err != nil {
			return closeRows(err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *ManagedStore) Claimed(ctx context.Context, claim ManagedClaim) (ManagedAttempt, error) {
	if !claim.valid() {
		return ManagedAttempt{}, ErrInvalid
	}
	var out ManagedAttempt
	err := s.access(ctx, func(ctx context.Context) error {
		var kind string
		var workspace, slug, incarnation, member, conversation, external string
		var nativeSession, nativeInstance, nativeID sql.NullString
		var data []byte
		err := s.db.QueryRowContext(ctx, `SELECT kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id,
native_session,native_instance,native_id,body
FROM managed_attempts WHERE native_session=? AND native_instance=? AND native_id=?`,
			claim.SessionID, claim.InstanceID, claim.RequestID).
			Scan(&kind, &workspace, &slug, &incarnation, &member, &conversation, &external,
				&nativeSession, &nativeInstance, &nativeID, &data)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if ManagedKind(kind) == ManagedComposer && s.version != 2 {
			return ErrInvalid
		}
		if ManagedKind(kind) == ManagedSelection {
			return ErrConflict
		}
		out, err = decodeManagedIndexed(data, s.workspace, nativeSession, nativeInstance, nativeID)
		indexed := ManagedKey{Kind: ManagedKind(kind), Session: agentbackend.SessionRef{Workspace: workspace, Slug: slug, Incarnation: incarnation},
			Member: member, Conversation: conversation, ExternalID: external}
		if err == nil && (out.Key != indexed || out.Claim == nil || *out.Claim != claim) {
			return ErrInvalid
		}
		return err
	})
	return out, err
}

// CAS returns true only for the caller whose write durably commits. Equal or
// stale rows return false. A commit error is uncertain: callers must Load the
// original key and never infer permission to repeat an effect.
func (s *ManagedStore) CAS(ctx context.Context, prior *ManagedAttempt, next ManagedAttempt, admit ManagedAdmission) (bool, error) {
	if admit == nil || next.Validate(s.workspace) != nil || next.Key.Kind == ManagedComposer && s.version != 2 {
		return false, ErrInvalid
	}
	if prior != nil {
		if prior.Validate(s.workspace) != nil || prior.Key != next.Key || prior.Intent.identityChanged(next.Intent) {
			return false, ErrInvalid
		}
	}
	body, err := encodeManaged(next)
	if err != nil {
		return false, err
	}
	var before []byte
	if prior != nil {
		before, err = encodeManaged(*prior)
		if err != nil {
			return false, err
		}
	}
	won := false
	err = s.access(ctx, func(ctx context.Context) error {
		if _, err := s.db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "ROLLBACK")
		current, err := s.load(ctx, next.Key)
		switch {
		case errors.Is(err, ErrNotFound):
			if prior != nil {
				return ErrNotFound
			}
			if !next.fresh() {
				return ErrInvalid
			}
		case err != nil:
			return err
		default:
			if current.Intent.identityChanged(next.Intent) {
				return ErrConflict
			}
			if prior == nil || !reflect.DeepEqual(current, *prior) || reflect.DeepEqual(current, next) {
				return nil
			}
			if !validManagedTransition(*prior, next) {
				return ErrInvalid
			}
		}
		// The native claim still uses the shared unique index. Direct and
		// Composer additionally share the same logical browser ID space.
		if s.version == 2 && prior == nil && next.Key.Member == "lead" {
			other := next.Key
			switch other.Kind {
			case ManagedDirect:
				other.Kind = ManagedComposer
			case ManagedComposer:
				other.Kind = ManagedDirect
			}
			if other.Kind != next.Key.Kind {
				if _, err := s.load(ctx, other); err == nil {
					return ErrConflict
				} else if !errors.Is(err, ErrNotFound) {
					return err
				}
			}
		}
		if s.version == 2 && managedFreshWriter(prior, next) {
			if err := s.checkLegacyIntake(ctx, next); err != nil {
				return err
			}
			held, err := s.selectionPending(ctx)
			if err != nil {
				return err
			}
			if held {
				return ErrConflict
			}
		}
		if err := admit(ctx, next); err != nil {
			return err
		}
		if err := s.checkClaim(ctx, prior, next); err != nil {
			return err
		}
		claim := managedClaimColumns(next.Claim)
		if prior == nil {
			err = s.insertManagedAttempt(ctx, next, body)
		} else {
			var result sql.Result
			result, err = s.db.ExecContext(ctx, `UPDATE managed_attempts SET native_session=?,native_instance=?,native_id=?,body=?
WHERE kind=? AND session_workspace=? AND session_slug=? AND session_incarnation=? AND member=? AND conversation=? AND external_id=? AND body=?`,
				claim[0], claim[1], claim[2], body, next.Key.Kind, next.Key.Session.Workspace, next.Key.Session.Slug,
				next.Key.Session.Incarnation, next.Key.Member, next.Key.Conversation, next.Key.ExternalID, before)
			if err == nil {
				var affected int64
				affected, err = result.RowsAffected()
				if err == nil && affected != 1 {
					return nil
				}
			}
		}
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
	return won, err
}

func (s *ManagedStore) insertManagedAttempt(ctx context.Context, next ManagedAttempt, body []byte) error {
	key, claim := next.Key, managedClaimColumns(next.Claim)
	_, err := s.db.ExecContext(ctx, `INSERT INTO managed_attempts
(kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id,native_session,native_instance,native_id,body)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`, key.Kind, key.Session.Workspace, key.Session.Slug, key.Session.Incarnation,
		key.Member, key.Conversation, key.ExternalID, claim[0], claim[1], claim[2], body)
	return err
}

func managedFreshWriter(prior *ManagedAttempt, next ManagedAttempt) bool {
	if prior == nil {
		return true
	}
	return prior.Claim == nil && next.Claim != nil || !prior.WorkerIssued && next.WorkerIssued ||
		!prior.InputIssued && next.InputIssued
}

func (s *ManagedStore) load(ctx context.Context, key ManagedKey) (ManagedAttempt, error) {
	var nativeSession, nativeInstance, nativeID sql.NullString
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT native_session,native_instance,native_id,body FROM managed_attempts
WHERE kind=? AND session_workspace=? AND session_slug=? AND session_incarnation=? AND member=? AND conversation=? AND external_id=?`,
		key.Kind, key.Session.Workspace, key.Session.Slug, key.Session.Incarnation, key.Member, key.Conversation, key.ExternalID).
		Scan(&nativeSession, &nativeInstance, &nativeID, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedAttempt{}, ErrNotFound
	}
	if err != nil {
		return ManagedAttempt{}, err
	}
	record, err := decodeManagedIndexed(data, s.workspace, nativeSession, nativeInstance, nativeID)
	if err != nil || record.Key != key {
		return ManagedAttempt{}, ErrInvalid
	}
	return record, nil
}

func (s *ManagedStore) checkClaim(ctx context.Context, prior *ManagedAttempt, next ManagedAttempt) error {
	if next.Claim == nil || prior != nil && reflect.DeepEqual(prior.Claim, next.Claim) {
		return nil
	}
	var kind string
	var workspace, slug, incarnation, member, conversation, external string
	err := s.db.QueryRowContext(ctx, `SELECT kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id
FROM managed_attempts WHERE native_session=? AND native_instance=? AND native_id=?`,
		next.Claim.SessionID, next.Claim.InstanceID, next.Claim.RequestID).
		Scan(&kind, &workspace, &slug, &incarnation, &member, &conversation, &external)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	claimed := ManagedKey{Kind: ManagedKind(kind), Session: agentbackend.SessionRef{Workspace: workspace, Slug: slug, Incarnation: incarnation},
		Member: member, Conversation: conversation, ExternalID: external}
	if claimed != next.Key {
		return ErrConflict
	}
	return nil
}

func managedClaimColumns(claim *ManagedClaim) [3]any {
	if claim == nil {
		return [3]any{nil, nil, nil}
	}
	return [3]any{claim.SessionID, claim.InstanceID, claim.RequestID}
}

func decodeManaged(data []byte, workspace string) (ManagedAttempt, error) {
	var record ManagedAttempt
	if len(data) == 0 || len(data) > managedRecordLimit || json.Unmarshal(data, &record) != nil {
		return record, ErrInvalid
	}
	exact, err := json.Marshal(record)
	if err != nil || !bytes.Equal(data, exact) || record.Validate(workspace) != nil {
		return record, ErrInvalid
	}
	return record, nil
}

func encodeManaged(record ManagedAttempt) ([]byte, error) {
	data, err := json.Marshal(record)
	if err != nil || len(data) == 0 || len(data) > managedRecordLimit {
		return nil, ErrInvalid
	}
	return data, nil
}

func decodeManagedIndexed(data []byte, workspace string, session, instance, request sql.NullString) (ManagedAttempt, error) {
	record, err := decodeManaged(data, workspace)
	if err != nil {
		return ManagedAttempt{}, err
	}
	if record.Claim == nil {
		if session.Valid || instance.Valid || request.Valid {
			return ManagedAttempt{}, ErrInvalid
		}
		return record, nil
	}
	if !session.Valid || !instance.Valid || !request.Valid || session.String != record.Claim.SessionID ||
		instance.String != record.Claim.InstanceID || request.String != record.Claim.RequestID {
		return ManagedAttempt{}, ErrInvalid
	}
	return record, nil
}

func (k ManagedKey) validate(workspace string) error {
	if k.validateBase(workspace) != nil {
		return ErrInvalid
	}
	switch k.Kind {
	case ManagedAssignment, ManagedPeerStartup:
		if k.Member == "lead" || k.Conversation != "" || k.ExternalID != "" {
			return ErrInvalid
		}
	case ManagedReport:
		if k.Member == "lead" || k.Conversation != "" || !idPattern.MatchString(k.ExternalID) {
			return ErrInvalid
		}
	case ManagedDirect, ManagedComposer:
		if k.Kind == ManagedComposer && (k.Member != "lead" || !managedHex(k.Conversation, 64)) {
			return ErrInvalid
		}
		if !managedScalar(k.Conversation, 4096) || !idPattern.MatchString(k.ExternalID) {
			return ErrInvalid
		}
	case ManagedCommunication:
		if k.Member != "lead" || !managedHex(k.Conversation, 32) || !idPattern.MatchString(k.ExternalID) {
			return ErrInvalid
		}
	case ManagedIRC:
		if !managedHex(k.Conversation, 32) || !managedHex(k.ExternalID, 32) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

func (k ManagedKey) validateBase(workspace string) error {
	if managedSessionValid(k.Session, workspace) != nil || !managedMember.MatchString(k.Member) {
		return ErrInvalid
	}
	return nil
}

func managedSessionValid(session agentbackend.SessionRef, workspace string) error {
	if session.Workspace != workspace || !filepath.IsAbs(session.Workspace) || filepath.Clean(session.Workspace) != session.Workspace ||
		!managedSlug.MatchString(session.Slug) || len(session.Slug) > 4096 || !managedHex(session.Incarnation, 64) {
		return ErrInvalid
	}
	return nil
}

func (i ManagedIntent) validate(key ManagedKey) error {
	wireValid := managedWire(key.Kind, i.Wire) || key.Kind == ManagedPeerStartup && i.Wire == ""
	if key.Kind == ManagedComposer && i.ComposerAction == ComposerWithdraw {
		wireValid = i.Wire == ""
	}
	if i.ComposerAction != "" && key.Kind != ManagedComposer ||
		i.Mode != key.Kind || !managedScalar(i.Caller, 4096) || !managedScalar(i.Target, 4096) ||
		!managedHex(i.Incarnation, 64) || i.BindingRevision == 0 || !managedHex(i.Selection, 64) ||
		!idPattern.MatchString(i.Operation) || !wireValid || !managedDetail(i.Detail, true) {
		return ErrInvalid
	}
	switch key.Kind {
	case ManagedAssignment, ManagedPeerStartup:
		if i.Caller != "lead" || i.Target != key.Member || i.TurnID != "" || i.ControllerGeneration != 0 ||
			i.Frontier != (ManagedFrontier{}) || i.TextSHA256 != "" {
			return ErrInvalid
		}
	case ManagedReport:
		if i.Caller != key.Member || i.Target != "lead" || i.Operation != key.ExternalID || !managedHex(i.TurnID, 32) ||
			i.ControllerGeneration != 0 || i.Frontier != (ManagedFrontier{}) || i.TextSHA256 != "" {
			return ErrInvalid
		}
	case ManagedIRC:
		if i.Caller != key.Member || i.Target != key.Conversation || i.Operation != key.ExternalID ||
			i.TurnID != "" || i.ControllerGeneration == 0 || i.ControllerGeneration > math.MaxInt64 ||
			i.Frontier != (ManagedFrontier{}) || !managedHex(i.Wire, 64) || i.Wire != i.TextSHA256 {
			return ErrInvalid
		}
	case ManagedCommunication:
		if i.Target != key.Conversation || i.Operation != key.ExternalID || i.TextSHA256 != ManagedTextSHA256(i.Wire) {
			return ErrInvalid
		}
		if i.TurnID != "" {
			if !managedHex(i.TurnID, 32) || i.ControllerGeneration != 0 || i.Frontier != (ManagedFrontier{}) {
				return ErrInvalid
			}
			break
		}
		fallthrough
	case ManagedDirect, ManagedComposer:
		if (key.Kind != ManagedCommunication && i.Caller != key.Member) || i.Target != key.Conversation || i.Operation != key.ExternalID ||
			i.ControllerGeneration == 0 || i.ControllerGeneration > math.MaxInt64 || i.Frontier.Sequence == 0 ||
			i.Frontier.Sequence > math.MaxInt64 || i.Frontier.End == 0 || i.Frontier.End > math.MaxInt64 ||
			!managedHex(i.Frontier.SHA256, 64) || !managedHex(i.TextSHA256, 64) || i.TextSHA256 != ManagedTextSHA256(i.Wire) {
			return ErrInvalid
		}
		switch key.Kind {
		case ManagedDirect:
			if i.TurnID != "" {
				return ErrInvalid
			}
		case ManagedComposer:
			if i.Incarnation != key.Conversation || i.ComposerAction.event() == "" {
				return ErrInvalid
			}
			if i.ComposerAction == ComposerSteer {
				if !managedHex(i.TurnID, 32) {
					return ErrInvalid
				}
			} else if i.TurnID != "" {
				return ErrInvalid
			}
		}
	}
	return nil
}

func (i ManagedIntent) identityChanged(other ManagedIntent) bool {
	return !reflect.DeepEqual(i, other)
}

func (c ManagedClaim) valid() bool {
	return managedHex(c.SessionID, 32) && managedHex(c.InstanceID, 32) && managedHex(c.RequestID, 32)
}

func (p ManagedWorkerProof) validate() bool {
	if p.State == "" {
		return reflect.DeepEqual(p, ManagedWorkerProof{})
	}
	if !idPattern.MatchString(p.RequestID) || !managedDetail(p.Detail, true) {
		return false
	}
	switch p.State {
	case ManagedProofUnknown, ManagedProofPending, ManagedProofRefused:
		return p.OwnerSession == "" && p.OwnerInstance == ""
	case ManagedProofReady:
		return managedHex(p.OwnerSession, 32) && managedHex(p.OwnerInstance, 32)
	default:
		return false
	}
}

func (p ManagedInputProof) validate(key ManagedKey, intent ManagedIntent, claim *ManagedClaim) bool {
	if p.State == "" {
		return reflect.DeepEqual(p, ManagedInputProof{})
	}
	if claim == nil || p.RequestID != claim.RequestID || !managedDetail(p.Detail, true) {
		return false
	}
	turn := ""
	if key.Kind == ManagedReport || key.Kind == ManagedCommunication || key.Kind == ManagedComposer {
		turn = intent.TurnID
	}
	if p.TurnID != turn {
		return false
	}
	switch p.State {
	case ManagedProofUnknown, ManagedProofPending, ManagedProofRefused:
		return p.Event == "" && p.Sequence == 0
	case ManagedProofUnexpected:
		if p.Sequence == 0 || p.Sequence > math.MaxInt64 {
			return false
		}
		raced := p.Event == "future_turn_queued" || p.Event == "steering_added"
		if key.Kind == ManagedAssignment {
			return raced
		}
		var detail struct {
			Protocol string `json:"protocol"`
		}
		return key.Kind == ManagedDirect && key.Member == "lead" &&
			json.Unmarshal(intent.Detail, &detail) == nil && detail.Protocol == ManagedOrdinarySubmitProtocol &&
			p.Sequence > intent.Frontier.Sequence &&
			(raced || p.Event == "input_received" && p.Sequence > intent.Frontier.Sequence+1)
	case ManagedProofAccepted:
		event := "input_received"
		switch key.Kind {
		case ManagedReport, ManagedCommunication:
			if key.Kind == ManagedCommunication && intent.TurnID == "" {
				break
			}
			event = "steering_added"
		case ManagedComposer:
			event = intent.ComposerAction.event()
		}
		if key.Kind == ManagedIRC {
			event = "irc_event_v2"
		}
		if p.Event != event || p.Sequence == 0 || p.Sequence > math.MaxInt64 {
			return false
		}
		return (key.Kind != ManagedDirect && (key.Kind != ManagedCommunication || intent.TurnID != "")) ||
			p.Sequence == intent.Frontier.Sequence+1
	default:
		return false
	}
}

func (r ManagedAttempt) Validate(workspace string) error {
	if r.Schema != 1 || r.Key.validate(workspace) != nil || r.Intent.validate(r.Key) != nil ||
		(r.Claim != nil && !r.Claim.valid()) || !r.WorkerProof.validate() || !r.InputProof.validate(r.Key, r.Intent, r.Claim) {
		return ErrInvalid
	}
	if !r.WorkerIssued && r.WorkerProof.State != "" || !r.InputIssued && r.InputProof.State != "" || r.InputIssued && r.Claim == nil {
		return ErrInvalid
	}
	switch r.Key.Kind {
	case ManagedAssignment:
		if r.WorkerProof.State != "" && r.WorkerProof.RequestID != r.Intent.Operation {
			return ErrInvalid
		}
		if r.Claim != nil && (r.WorkerProof.State != ManagedProofReady || r.WorkerProof.OwnerSession != r.Claim.SessionID || r.WorkerProof.OwnerInstance != r.Claim.InstanceID) {
			return ErrInvalid
		}
		if r.ReadyPublished && r.InputProof.State != ManagedProofAccepted {
			return ErrInvalid
		}
	case ManagedPeerStartup:
		if r.Claim != nil || r.InputIssued || r.InputProof.State != "" ||
			r.WorkerProof.State != "" && (r.WorkerProof.State != ManagedProofReady || r.WorkerProof.RequestID != r.Intent.Operation) ||
			r.ReadyPublished && r.WorkerProof.State != ManagedProofReady {
			return ErrInvalid
		}
	case ManagedReport, ManagedDirect, ManagedCommunication, ManagedIRC, ManagedComposer:
		if r.Claim == nil || r.WorkerIssued || !reflect.DeepEqual(r.WorkerProof, ManagedWorkerProof{}) || r.ReadyPublished {
			return ErrInvalid
		}
		if (r.Key.Kind == ManagedCommunication || r.Key.Kind == ManagedIRC) && r.Claim.SessionID != r.Key.Conversation {
			return ErrInvalid
		}
	}
	return nil
}

func (r ManagedAttempt) fresh() bool {
	if r.Retired || r.WorkerIssued || r.WorkerProof.State != "" || r.InputIssued || r.InputProof.State != "" || r.ReadyPublished {
		return false
	}
	if r.Key.Kind == ManagedAssignment || r.Key.Kind == ManagedPeerStartup {
		return r.Claim == nil
	}
	return r.Claim != nil
}

func validManagedTransition(prior, next ManagedAttempt) bool {
	if prior.Schema != next.Schema || prior.Key != next.Key || prior.Intent.identityChanged(next.Intent) ||
		prior.Retired && !next.Retired || prior.WorkerIssued && !next.WorkerIssued || prior.InputIssued && !next.InputIssued ||
		prior.ReadyPublished && !next.ReadyPublished {
		return false
	}
	claimChanged := !reflect.DeepEqual(prior.Claim, next.Claim)
	workerIssuedChanged := prior.WorkerIssued != next.WorkerIssued
	workerProofChanged := !reflect.DeepEqual(prior.WorkerProof, next.WorkerProof)
	inputIssuedChanged := prior.InputIssued != next.InputIssued
	inputProofChanged := !reflect.DeepEqual(prior.InputProof, next.InputProof)
	readyChanged := prior.ReadyPublished != next.ReadyPublished
	retiredChanged := prior.Retired != next.Retired
	changes := 0
	for _, changed := range []bool{claimChanged, workerIssuedChanged, workerProofChanged, inputIssuedChanged, inputProofChanged, readyChanged, retiredChanged} {
		if changed {
			changes++
		}
	}
	if changes != 1 {
		return false
	}
	switch {
	case claimChanged:
		return prior.Key.Kind == ManagedAssignment && prior.Claim == nil && next.Claim != nil && !prior.Retired &&
			prior.WorkerProof.State == ManagedProofReady
	case workerIssuedChanged:
		return (prior.Key.Kind == ManagedAssignment || prior.Key.Kind == ManagedPeerStartup) && !prior.WorkerIssued && next.WorkerIssued && !prior.Retired
	case workerProofChanged:
		return prior.WorkerIssued && managedProofAdvance(prior.WorkerProof.State, next.WorkerProof.State, prior.WorkerProof, next.WorkerProof)
	case inputIssuedChanged:
		return !prior.InputIssued && next.InputIssued && prior.Claim != nil && !prior.Retired &&
			(prior.Key.Kind != ManagedAssignment || prior.WorkerProof.State == ManagedProofReady)
	case inputProofChanged:
		return prior.InputIssued && managedProofAdvance(prior.InputProof.State, next.InputProof.State, prior.InputProof, next.InputProof)
	case readyChanged:
		return !prior.ReadyPublished && next.ReadyPublished && !prior.Retired &&
			(prior.Key.Kind == ManagedAssignment && prior.InputProof.State == ManagedProofAccepted ||
				prior.Key.Kind == ManagedPeerStartup && prior.WorkerProof.State == ManagedProofReady)
	case retiredChanged:
		return !prior.Retired && next.Retired
	default:
		return false
	}
}

func managedProofAdvance[T any](priorState, nextState ManagedProofState, prior, next T) bool {
	if reflect.DeepEqual(prior, next) {
		return true
	}
	rank := func(state ManagedProofState) int {
		switch state {
		case "":
			return 0
		case ManagedProofUnknown:
			return 1
		case ManagedProofPending:
			return 2
		case ManagedProofReady, ManagedProofAccepted, ManagedProofRefused, ManagedProofUnexpected:
			return 3
		default:
			return -1
		}
	}
	return rank(nextState) > rank(priorState)
}

func managedScalar(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func managedWire(kind ManagedKind, value string) bool {
	limit := 0
	switch kind {
	case ManagedAssignment:
		limit = managedAssignmentWireLimit
	case ManagedReport:
		limit = managedReportWireLimit
	case ManagedDirect, ManagedComposer:
		limit = managedDirectWireLimit
	case ManagedCommunication:
		limit = managedDirectWireLimit
	case ManagedIRC:
		limit = 64
	}
	return value != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func managedHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := range len(value) {
		if ch := value[i]; !(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

func managedDetail(data json.RawMessage, required bool) bool {
	if len(data) == 0 {
		return !required
	}
	if len(data) > managedDetailLimit || !utf8.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return false
	}
	if _, ok := value.(map[string]any); !ok {
		return false
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return false
	}
	exact, err := json.Marshal(value)
	return err == nil && bytes.Equal(exact, data)
}

func ManagedTextSHA256(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

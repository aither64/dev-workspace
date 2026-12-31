// Package history projects passive native history into shared portal pages.
package history

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

const (
	MaxEntries   = 100
	MaxPageBytes = 512 * 1024
	maxRowID     = 256
)

var (
	// A source returns ErrSourceLost for replaced or unavailable retained
	// history, and ErrBoundExpired when it can no longer certify a prefix.
	ErrSourceLost   = errors.New("retained history source was lost")
	ErrBoundExpired = errors.New("retained history watermark expired")
	ErrInvalidPage  = errors.New("invalid native history projection")
)

// Watermark is the committed sequence, byte end and digest of a canonical
// journal prefix. The source verifies the exact prefix against retained bytes.
type Watermark struct {
	Sequence uint64
	End      uint64
	SHA256   string
}

// View is a fresh, application-admitted snapshot of the exact retained source.
// Status carries independent lifecycle evidence (active, idle or unknown).
type View struct {
	Identity     backend.Identity
	Conversation agentbackend.ConversationRef
	Watermark    Watermark
	Status       string
	// ForkRoleSHA256 binds v3 pagination to the exact admitted private seed.
	ForkRoleSHA256 string
}

// PageRequest has a trusted target. Before is an exclusive canonical sequence,
// starting at Watermark.Sequence+1 for the newest page.
type PageRequest struct {
	Target             agentbackend.ConversationRef
	Watermark          Watermark
	Before             uint64
	SeedBefore         uint64 // exclusive ordinal within a v3 seed, at sequence 2
	Timing             bool   // qualified live Newest only
	SessionTiming      bool   // negotiated lifetime totals at the same live Newest cut
	Activity           bool   // matched Activity reader on live Newest only
	TimingObservedAt   time.Time
	TimingObservedTurn string
}

// NativePage holds chronological rows. A continuation lowers Before and leaves
// earlier sequences to read. A terminal page uses NextBefore 0 or 1.
type NativePage struct {
	Target         agentbackend.ConversationRef
	Watermark      Watermark
	NextBefore     uint64
	NextSeedBefore uint64 `json:"-"`
	More           bool
	Rows           []Row
	DisplayFinalID string         `json:"-"` // masked display selection only
	Timing         TurnTiming     `json:"-"`
	Totals         *SessionTiming `json:"-"`
	Activity       TurnActivity   `json:"-"`
	TimerDueMS     int64          `json:"-"` // earliest pending timer at this exact live cut
	LastTurnFailed bool           `json:"-"` // newest validated protected group ended in failure
	final          *ProtectedFinalAnswer
}

// TurnTiming identifies the latest local turn at the page watermark.
// A zero value is unmeasured. An open turn has no completion time.
type TurnTiming struct {
	TurnID        string
	StartedAtMS   int64
	CompletedAtMS int64
}

// SessionTiming contains disjoint, verified local spans at a Newest watermark.
// The current tail has an anchor but no duration until a matching STATE observation.
type SessionTiming struct {
	// Earlier paired readers report durations without message counts.
	Counts                            *SessionCounts
	CoverageStartMS                   int64
	Complete                          bool
	WorkingMS, IdleMS, UnclassifiedMS int64
	Tail                              string
	TailAtMS                          int64
}

type SessionCounts struct {
	checkpoint            string // bounded private reducer state, never sent to the browser
	Sent, Received, Tools int
}

// TurnActivity reports counts proved for one turn at the page watermark.
// An empty TurnID means no counts were observed.
type TurnActivity struct {
	TurnID              string
	Messages, ToolCalls int
}

// ProtectedFinalAnswer is the separately negotiated native proof of the
// latest full, unchanged final answer at the admitted watermark.
type ProtectedFinalAnswer struct {
	TurnID, ResponseID, ItemID, RowID, Text string
}

type Row struct {
	ID         string
	Role       string // user, assistant, tool or team
	Text       string
	Timestamp  string             // optional, verified RFC3339
	TurnID     string             // optional, verified and stable for this row
	TurnStatus string             // optional, protected close outcome
	Input      ProtectedTurnInput `json:"-"` // private to the application
	tool       *toolDisplay
	irc        *memberIRCDisplay
}

// memberIRCDisplay carries presentation identity from the admitted masked reader.
type memberIRCDisplay struct {
	itemID, nick string
}

// FailedDirectProofMode is established by installed writer and reader
// qualification. Its zero value authorizes neither request shape.
type FailedDirectProofMode uint8

const (
	FailedDirectLegacy FailedDirectProofMode = iota + 1
	FailedDirectBound
)

// ProtectedTurnInput carries a proved direct user row’s private admission.
// The browser projection excludes it.
type ProtectedTurnInput struct {
	Sequence           uint64
	Request            string
	PrivateInputSHA256 string
	NativePlain        bool // paired masked display only, carries no receipt
}

// Source performs one passive, exact-prefix read. It must enforce MaxEntries
// and MaxPageBytes before materializing the response, verify the retained
// target and watermark, and apply native redaction before returning rows.
// A source shared by concurrent readers must support concurrent calls.
type Source interface {
	ReadHistoryPage(context.Context, PageRequest) (NativePage, error)
}

// Reader is bound to an already-admitted view. It owns neither application
// admission nor the lifetime of the native reader.
type Reader struct {
	view   View
	source Source
	key    [32]byte
	scope  [32]byte
}

var (
	_ backend.Verifier   = (*Reader)(nil)
	_ backend.PageReader = (*Reader)(nil)
)

// NewReader takes a portal-owned random cursor key. Keep it stable across
// requests to accept cursors from the same retained history.
func NewReader(view View, source Source, key [32]byte) (*Reader, error) {
	id, ref := view.Identity, view.Conversation
	if source == nil || key == [32]byte{} ||
		!validConversation(ref) || id.BackendID != string(ref.Backend) ||
		!validScopePart(id.ScopeKey) || id.ConversationID != ref.NativeID ||
		!canonicalPath(id.Directory) ||
		!view.Watermark.valid() || (view.ForkRoleSHA256 != "" && !lowerHex(view.ForkRoleSHA256, 64)) {
		return nil, errors.New("invalid admitted history view")
	}
	switch view.Status {
	case "active", "idle", "unknown":
	default:
		return nil, errors.New("invalid admitted history status")
	}
	return &Reader{view: view, source: source, key: key, scope: cursorScope(view)}, nil
}

func validConversation(ref agentbackend.ConversationRef) bool {
	return ref.Backend == "snajpagent" && lowerHex(ref.NativeID, 32) &&
		canonicalPath(ref.Session.Workspace) && validScopePart(ref.Session.Slug) &&
		lowerHex(ref.Session.Incarnation, 64) && validScopePart(ref.Member) &&
		lowerHex(ref.Incarnation, 64)
}

// Verify compares the full identity for this admitted request. ReadPage also
// verifies it for callers outside the shared HTTP handler.
func (r *Reader) Verify(ctx context.Context, id backend.Identity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id != r.view.Identity {
		return cursorReset()
	}
	return nil
}

type readStepPageContextKey struct{}

func (r *Reader) ReadPage(ctx context.Context, id backend.Identity, cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
	if err := r.Verify(ctx, id); err != nil {
		return backend.TranscriptPage{}, err
	}
	bound := r.view.Watermark
	request := PageRequest{Target: r.view.Conversation, Watermark: bound, Before: bound.Sequence + 1}
	if cursor != "" {
		var err error
		request.Watermark, request.Before, request.SeedBefore, err = r.decodeCursor(cursor)
		if err != nil {
			return backend.TranscriptPage{}, err
		}
	}

	if frozen, ok := ctx.Value(readStepPageContextKey{}).(PageRequest); ok {
		if request.Target != frozen.Target || !r.view.Watermark.valid() ||
			(frozen.Watermark != bound && (frozen.Watermark.Sequence >= bound.Sequence || frozen.Watermark.End >= bound.End)) {
			return backend.TranscriptPage{}, cursorReset()
		}
		request = frozen
	}

	native, err := r.source.ReadHistoryPage(ctx, request)
	if ctx.Err() != nil {
		return backend.TranscriptPage{}, ctx.Err()
	}
	switch {
	case errors.Is(err, ErrSourceLost):
		return backend.TranscriptPage{}, cursorReset()
	case errors.Is(err, ErrBoundExpired):
		return backend.TranscriptPage{}, &backend.CursorError{Code: "transcript_cursor_expired"}
	case err != nil:
		return backend.TranscriptPage{}, err
	}
	if native.Target != request.Target || native.Watermark != request.Watermark {
		return backend.TranscriptPage{}, cursorReset()
	}
	progress := native.NextBefore < request.Before
	if native.NextSeedBefore != 0 {
		progress = r.view.ForkRoleSHA256 != "" && native.NextBefore == 2 && native.NextSeedBefore >= 2 &&
			(request.Before > 2 || request.Before == 2 && native.NextSeedBefore < request.SeedBefore)
	}
	if !progress || native.More != (native.NextBefore > 1) ||
		(r.view.ForkRoleSHA256 != "" && native.NextBefore == 2 && native.NextSeedBefore == 0) ||
		(request.Before == 1 && len(native.Rows) != 0) {
		return backend.TranscriptPage{}, ErrInvalidPage
	}
	entries, err := projectRows(native.Rows)
	if err != nil {
		return backend.TranscriptPage{}, err
	}
	result := backend.TranscriptPage{
		Transcript: backend.Transcript{ThreadID: id.ConversationID, Status: r.view.Status, Entries: entries},
		HasOlder:   native.More,
	}
	if native.More {
		token := r.encodeCursor(request.Watermark, native.NextBefore, native.NextSeedBefore)
		result.OlderCursor = &token
	}
	encoded, err := json.Marshal(result)
	// The shared handler writes JSON with a trailing newline.
	if err != nil || len(encoded)+1 > MaxPageBytes {
		return backend.TranscriptPage{}, ErrInvalidPage
	}
	if err := ctx.Err(); err != nil {
		return backend.TranscriptPage{}, err
	}
	return result, nil
}

func projectRows(rows []Row) ([]backend.TranscriptEntry, error) {
	if len(rows) > MaxEntries {
		return nil, ErrInvalidPage
	}
	entries := make([]backend.TranscriptEntry, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	textBytes := 0
	for _, row := range rows {
		if len(row.Text) > MaxPageBytes-textBytes || !plainText(row.Text) ||
			!validRowID(row.ID) || (row.TurnID != "" && !validRowID(row.TurnID)) ||
			(row.TurnStatus != "" && row.TurnID == "") {
			return nil, ErrInvalidPage
		}
		switch row.TurnStatus {
		case "", "completed", "interrupted":
		case "failed":
			if row.Role != "user" && row.Role != "tool" {
				return nil, ErrInvalidPage
			}
		default:
			return nil, ErrInvalidPage
		}
		textBytes += len(row.Text)
		if _, exists := seen[row.ID]; exists {
			return nil, ErrInvalidPage
		}
		seen[row.ID] = struct{}{}
		if row.Timestamp != "" {
			if len(row.Timestamp) > len("2006-01-02T15:04:05.999999999+00:00") {
				return nil, ErrInvalidPage
			}
			if _, err := time.Parse(time.RFC3339Nano, row.Timestamp); err != nil {
				return nil, ErrInvalidPage
			}
		}
		entry := backend.TranscriptEntry{ItemID: row.ID, Text: row.Text, Timestamp: row.Timestamp, TurnID: row.TurnID, TurnStatus: row.TurnStatus}
		switch row.Role {
		case "user":
			entry.Kind = "userMessage"
		case "assistant":
			entry.Kind = "agentMessage"
		case "team":
			if row.irc == nil {
				return nil, ErrInvalidPage
			}
			entry.Kind = "teamMessage"
			entry.ItemID = row.irc.itemID
			entry.Communication = &backend.TranscriptCommunication{Kind: "team", From: row.irc.nick}
		case "tool":
			entry.Kind = "tool"
			entry.Summary = "Tool"
			entry.Activity = &backend.TranscriptActivity{}
			if row.tool != nil {
				entry.Summary = row.tool.name
				entry.Activity.Status = row.tool.status
				entry.Details = row.tool.details
			}
		default:
			return nil, ErrInvalidPage
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (w Watermark) valid() bool {
	if w.Sequence > math.MaxInt64 || w.End > math.MaxInt64 || !lowerHex(w.SHA256, 64) {
		return false
	}
	if w.End == 0 {
		return w.Sequence == 0 && strings.Trim(w.SHA256, "0") == ""
	}
	// A native binary journal can have a verified header before its first row.
	return true
}

func canonicalPath(value string) bool {
	return validScopePart(value) && filepath.IsAbs(value) && filepath.Clean(value) == value
}

func validScopePart(value string) bool {
	return value != "" && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func lowerHex(value string, length int) bool {
	return len(value) == length && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) < 0
}

func validRowID(value string) bool {
	return value != "" && len(value) <= maxRowID && utf8.ValidString(value) &&
		strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) < 0
}

func plainText(value string) bool {
	return utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}) < 0
}

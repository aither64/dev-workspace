package workspacecodex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
)

// ObservationDiagnostic carries policy meaning independently of human text.
type ObservationDiagnostic struct {
	Code     string `json:"code"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

// ObservationFailure contains only finite process-local diagnostic facts. It
// carries no cause object or subject identity and is never part of wire JSON.
type ObservationFailure struct {
	Stage string `json:"-"`
	Code  string `json:"-"`
	Cause string `json:"-"`
}

type ObservationError struct {
	Code, Message string
	failure       ObservationFailure
}

// ObservationFailureOf reads typed facts without adding error wrapping or
// changing errors.Is/As. A lost deeper cause remains explicitly unclassified.
func ObservationFailureOf(err error) ObservationFailure {
	var observation *ObservationError
	if errors.As(err, &observation) && observation.failure.Code != "" {
		return observation.failure
	}
	cause := "unclassified"
	var transport *codex.TransportError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		cause = "deadline"
	case errors.Is(err, context.Canceled):
		cause = "canceled"
	case errors.As(err, &transport):
		cause = "transport"
	case errors.As(err, &observation):
		cause = "observation"
	}
	code := "retained_set_unverified"
	if observation != nil {
		code = safeObservationCode(observation.Code)
	}
	return ObservationFailure{Code: code, Cause: cause}
}

func safeObservationCode(code string) string {
	switch code {
	case "activity_changed", "archived_idle_unverified", "history_invalid", "history_unavailable",
		"identity_changed", "identity_invalid", "identity_unverified", "persistence_unverified",
		"queue_invalid", "queue_unbounded", "queue_unverified", "requests_invalid", "requests_unbounded", "requests_unverified",
		"retry_unverified", "submission_unverified", "transport_unavailable", "absence_unavailable",
		"saved_inventory_changed", "conversation_residue", "loaded_conversation_residue", "loaded_identity_unverified", "submission_residue", "retained_set_unverified", "unclassified":
		return code
	default:
		return "unclassified"
	}
}

// ValidObservationFailure excludes arbitrary codes/causes at the log owner.
// The retained-operation owner separately validates its finite stage names.
func ValidObservationFailure(f ObservationFailure) bool {
	if f.Code == "" || safeObservationCode(f.Code) != f.Code {
		return false
	}
	switch f.Cause {
	case "deadline", "canceled", "transport", "observation", "unclassified":
		return true
	}
	return false
}

func (e *ObservationError) Error() string { return e.Message }

type ThreadObservation struct {
	Schema         int                     `json:"schema"`
	ThreadID       string                  `json:"threadId"`
	Cwd            string                  `json:"cwd"`
	UpdatedAt      int64                   `json:"updatedAt"` // Administrative only; never an inactivity boundary.
	ActivityKnown  bool                    `json:"activityKnown"`
	ActivityToken  string                  `json:"activityToken"`
	LastActivityAt *int64                  `json:"lastActivityAt"`
	Idle           bool                    `json:"idle"`
	Blockers       []string                `json:"blockers"`
	Diagnostics    []ObservationDiagnostic `json:"diagnostics"`
}

type latestTurn struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	StartedAt   *int64 `json:"startedAt"`
	CompletedAt *int64 `json:"completedAt"`
}

func observationFailure(code, message string) error {
	return &ObservationError{Code: code, Message: message}
}

// Transport failures remain distinct from positive identity/receipt refusals
// when the observation crosses the Go/Ruby recovery helper boundary.
func observationReadFailure(err error, code, message string) error {
	var transport *codex.TransportError
	failure := ObservationFailureOf(err)
	var earlier *ObservationError
	if !errors.As(err, &earlier) || earlier.failure.Code == "" {
		failure.Code = safeObservationCode(code)
	}
	if errors.As(err, &transport) {
		return &ObservationError{Code: "transport_unavailable", Message: "Conversation transport is temporarily unavailable.", failure: failure}
	}
	return &ObservationError{Code: code, Message: message, failure: failure}
}

func observationID(value string, required bool) bool {
	if !utf8.ValidString(value) || len(value) > 256 || (required && value == "") {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// The selected protocol returns Unix seconds. A missing historical boundary is
// unknown as a date, while a verified ID/status still supplies a semantic token.
func decodeLatestTurn(data []byte, now time.Time) (*latestTurn, error) {
	fields, err := uniqueArchiveObject(data)
	if err != nil {
		return nil, err
	}
	raw, ok := fields["data"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("turn history has no data array")
	}
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || len(rows) > 1 {
		return nil, errors.New("turn history is not a bounded latest-turn array")
	}
	if len(rows) == 0 {
		for _, name := range []string{"nextCursor", "backwardsCursor"} {
			if value, present := fields[name]; present && string(bytes.TrimSpace(value)) != "null" {
				return nil, errors.New("empty latest-turn history has a cursor")
			}
		}
		return nil, nil
	}
	row, err := uniqueArchiveObject(rows[0])
	if err != nil {
		return nil, err
	}
	var turn latestTurn
	if json.Unmarshal(row["id"], &turn.ID) != nil || !observationID(turn.ID, true) ||
		json.Unmarshal(row["status"], &turn.Status) != nil {
		return nil, errors.New("turn history has an invalid identity/status")
	}
	switch turn.Status {
	case "completed", "failed", "interrupted", "inProgress":
	default:
		return nil, errors.New("turn history has an unknown status")
	}
	for key, dest := range map[string]**int64{"startedAt": &turn.StartedAt, "completedAt": &turn.CompletedAt} {
		if value, present := row[key]; present {
			if json.Unmarshal(value, dest) != nil || (*dest != nil && (**dest <= 0 || **dest > now.Unix())) {
				return nil, errors.New("turn history has an invalid or future boundary")
			}
		}
	}
	if (turn.StartedAt != nil && turn.CompletedAt != nil && *turn.CompletedAt < *turn.StartedAt) ||
		(turn.Status == "inProgress" && turn.CompletedAt != nil) {
		return nil, errors.New("turn history has contradictory boundaries")
	}
	return &turn, nil
}

func (c *Client) latestTurn(ctx context.Context, threadID string) (*latestTurn, error) {
	var raw json.RawMessage
	err := c.Request(ctx, "thread/turns/list", map[string]any{
		"threadId": threadID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
	}, &raw)
	if err != nil {
		return nil, observationReadFailure(err, "history_unavailable", "Latest conversation history is unavailable.")
	}
	turn, err := decodeLatestTurn(raw, time.Now())
	if err != nil {
		return nil, observationFailure("history_invalid", "Latest conversation history is invalid or in the future.")
	}
	return turn, nil
}

func (c *Client) ObserveThread(ctx context.Context, threadID, cwd string) (ThreadObservation, error) {
	state, err := c.ProveArchivedRootThread(ctx, threadID, cwd)
	if err != nil {
		return ThreadObservation{}, observationFailure("identity_unverified", "Conversation identity or persistence cannot be verified.")
	}
	result, err := c.ObserveThreadIdentity(ctx, threadID, cwd, "", state)
	if err != nil {
		return ThreadObservation{}, err
	}
	again, err := c.ProveArchivedRootThread(ctx, threadID, cwd)
	if err != nil || again != state {
		return ThreadObservation{}, observationFailure("identity_changed", "Conversation persistence changed during observation.")
	}
	return result, nil
}

// ObserveThreadIdentity is bounded and read-only. A caller with a retained team
// must bracket this primitive with its owning project/materialization proof.
func (c *Client) ObserveThreadIdentity(ctx context.Context, threadID, cwd, projectID string, state ArchiveState) (ThreadObservation, error) {
	return c.observeThreadIdentity(ctx, threadID, cwd, projectID, state, c.RequireSubmissionAttemptsKnown)
}

// PreparedSend is an exact request-local delivery identity, never a wildcard
// observation exception or permission to submit native work.
type PreparedSend struct {
	Thread           string
	Text, ID, Action string
	Options          codex.TurnOptions
}

func (c *Client) ObserveThreadIdentityExceptPreparedSend(ctx context.Context, threadID, cwd, projectID string, state ArchiveState, prepared PreparedSend) (ThreadObservation, error) {
	return c.observeThreadIdentity(ctx, threadID, cwd, projectID, state, func(ctx context.Context, thread string) error {
		return c.Client.RequireSubmissionAttemptsKnownExceptPreparedSend(ctx, thread, prepared.Text, prepared.ID, prepared.Action, prepared.Options)
	})
}

func (c *Client) observeThreadIdentity(ctx context.Context, threadID, cwd, projectID string, state ArchiveState, known func(context.Context, string) error) (ThreadObservation, error) {
	if !observationID(threadID, true) || !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return ThreadObservation{}, observationFailure("identity_invalid", "Conversation observation requires an exact identity and directory.")
	}
	before, err := c.ReadThreadMetadata(ctx, threadID, false)
	expected := ArchivedThreadIdentity{ThreadID: threadID, Cwd: cwd, ProjectID: projectID, SourceKind: threadSourceKind}
	if err != nil {
		return ThreadObservation{}, observationReadFailure(err, "identity_unverified", "Conversation identity cannot be verified.")
	}
	if validateArchiveMetadata(before, expected) != nil {
		return ThreadObservation{}, observationFailure("identity_unverified", "Conversation identity cannot be verified.")
	}
	turn, err := c.latestTurn(ctx, threadID)
	if err != nil {
		return ThreadObservation{}, err
	}
	result := ThreadObservation{Schema: 1, ThreadID: threadID, Cwd: cwd, UpdatedAt: before.UpdatedAt,
		ActivityKnown: true, Idle: true, Blockers: []string{}, Diagnostics: []ObservationDiagnostic{}}
	busy := func(code, message string) {
		result.Idle = false
		result.Blockers = append(result.Blockers, message)
		result.Diagnostics = append(result.Diagnostics, ObservationDiagnostic{Code: code, Category: "busy", Message: message})
	}
	var retryWork any
	if c.RecoveryRoot != "" && c.workspace != "" {
		scope, err := c.RetryScope(ctx, threadID)
		if err == nil {
			retry, readErr := c.RetryStore().Load(scope)
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return ThreadObservation{}, observationFailure("retry_unverified", "Automatic retry state cannot be verified.")
			}
			if readErr == nil && retry.Owned() {
				busy("automatic_retry", "Codex has pending automatic retry work.")
				retryWork = []any{retry.Phase, retry.Handled, retry.DeadlineMS}
			}
		}
	}
	if turn != nil && turn.Status == "inProgress" {
		busy("active_turn", "Codex has an active turn.")
	}
	requests, queueIDs := [][4]string{}, [][2]string{}
	if state == ArchiveArchived {
		// Reuse the positive vscode/notLoaded/file/loaded-list/turn/submission
		// owner. Cold archived queue/list is unsupported and must never be used.
		if err := c.RequireArchiveThreadIdle(ctx, threadID, cwd, state); err != nil {
			var typed *ObservationError
			if errors.As(err, &typed) && typed.Code == "submission_unverified" {
				return ThreadObservation{}, observationFailure("submission_unverified", "Conversation submissions cannot be proved resolved.")
			}
			return ThreadObservation{}, observationFailure("archived_idle_unverified", "Archived conversation idle state cannot be verified.")
		}
	} else if state == ArchiveActive || state == ArchiveFresh {
		prompts, err := c.PromptsWithItems(ctx, threadID)
		if err != nil {
			return ThreadObservation{}, observationReadFailure(err, "requests_unverified", "Pending conversation requests cannot be verified.")
		}
		if len(prompts) > 256 {
			return ThreadObservation{}, observationFailure("requests_unbounded", "Pending conversation requests exceed the observation bound.")
		}
		for _, prompt := range prompts {
			if prompt.ThreadID != threadID || !observationID(prompt.ID, true) || !observationID(prompt.TurnID, false) || !observationID(prompt.ItemID, false) || !observationID(prompt.Method, true) {
				return ThreadObservation{}, observationFailure("requests_invalid", "Pending conversation request identity is invalid.")
			}
			requests = append(requests, [4]string{prompt.ID, prompt.TurnID, prompt.ItemID, prompt.Method})
		}
		if len(requests) > 0 {
			busy("pending_request", "Codex has pending requests.")
		}
		queue, err := c.ListQueue(ctx, threadID)
		if err != nil {
			return ThreadObservation{}, observationReadFailure(err, "queue_unverified", "Queued conversation input cannot be verified.")
		}
		if len(queue) > 256 {
			return ThreadObservation{}, observationFailure("queue_unbounded", "Queued conversation input exceeds the observation bound.")
		}
		for _, entry := range queue {
			if !observationID(entry.ID, true) || !observationID(entry.ClientUserMessageID, false) {
				return ThreadObservation{}, observationFailure("queue_invalid", "Queued conversation input identity is invalid.")
			}
			queueIDs = append(queueIDs, [2]string{entry.ID, entry.ClientUserMessageID})
		}
		if len(queueIDs) > 0 {
			busy("queued_input", "Codex has queued messages.")
		}
		// The public owner proves resolution but exposes no attempt snapshot.
		// An error is unknown activity; no private ledger or error text is parsed.
		if err := known(ctx, threadID); err != nil {
			return ThreadObservation{}, observationReadFailure(err, "submission_unverified", "Conversation submissions cannot be proved resolved.")
		}
	} else {
		return ThreadObservation{}, observationFailure("persistence_unverified", "Conversation persistence cannot be verified.")
	}
	again, err := c.latestTurn(ctx, threadID)
	if err != nil {
		return ThreadObservation{}, err
	}
	if !reflect.DeepEqual(turn, again) {
		return ThreadObservation{}, observationFailure("activity_changed", "Conversation activity changed during observation.")
	}
	after, err := c.ReadThreadMetadata(ctx, threadID, false)
	if err != nil {
		return ThreadObservation{}, observationReadFailure(err, "identity_changed", "Conversation identity changed during observation.")
	}
	if validateArchiveMetadata(after, expected) != nil || !reflect.DeepEqual(before.Path, after.Path) {
		return ThreadObservation{}, observationFailure("identity_changed", "Conversation identity changed during observation.")
	}
	sort.Slice(requests, func(i, j int) bool { return fmt.Sprint(requests[i]) < fmt.Sprint(requests[j]) })
	sort.Slice(queueIDs, func(i, j int) bool { return fmt.Sprint(queueIDs[i]) < fmt.Sprint(queueIDs[j]) })
	result.ActivityToken = ObservationToken([]any{1, threadID, projectID, turn, requests, queueIDs, "submissions_resolved", retryWork})
	if turn != nil && turn.StartedAt != nil && turn.CompletedAt != nil {
		result.LastActivityAt = turn.CompletedAt
	}
	return result, nil
}

func ObservationToken(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

type archiveBlocker struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Path    *string `json:"path"`
}

type archiveCheckResult struct {
	Schema       int                           `json:"schema"`
	Workspace    string                        `json:"workspace"`
	Slug         string                        `json:"slug"`
	Ready        bool                          `json:"ready"`
	Passed       int                           `json:"passedChecks"`
	Total        int                           `json:"totalChecks"`
	Stage        int                           `json:"readyStage"`
	Count        int                           `json:"blockerCount"`
	Blockers     []archiveBlocker              `json:"blockers"`
	MonitorLocal *monitoroperation.LocalSafety `json:"monitorLocal,omitempty"`
}

// Readiness groups all local monitors into one blocker. Count individual
// reports for repair progress so a partial batch earns another round.
func (r archiveCheckResult) repairCount() int {
	if local := r.MonitorLocal; local != nil && local.CanRequestResolution {
		return r.Count - 1 + len(local.OperationIDs)
	}
	return r.Count
}

// ValidateMonitorArchiveAuthority reuses the ordinary v2 target/receipt proof.
// With no receipt it proves only the target; the CLI must separately prove its
// inherited admitted-parent lock. Coordinates alone never authorize an action.
func ValidateMonitorArchiveAuthority(workspace, stateRoot string, a monitoroperation.ArchiveAuthority) error {
	summary, err := session.Find(workspace, a.Slug)
	if err != nil {
		return err
	}
	if summary.Codex.ThreadID != a.RootThreadID {
		return errors.New("monitor archive retained lead changed")
	}
	target, err := lifecycleTargetIdentity(summary)
	if err != nil {
		return err
	}
	if target != a.TargetID {
		progress, err := session.PendingLifecycleProgress(workspace, a.Slug)
		if err != nil {
			return err
		}
		if progress == nil || progress.Operation != "archive" || progress.JournalID != a.OperationID || progress.Mode != a.Mode {
			return errors.New("monitor archive target changed")
		}
		target, err = lifecycleTargetIdentityAt(summary, "work")
		if err != nil || target != a.TargetID {
			return errors.New("monitor archive retained target changed")
		}
	}
	if a.ReceiptID == "" {
		return nil
	}
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		return err
	}
	operations, err := store.loadReadOnly()
	if err != nil {
		return err
	}
	op, ok := operations[a.Slug]
	if !ok || op.Kind != "archive" || op.ReceiptID != a.ReceiptID || op.Options.JournalID != a.OperationID || op.Options.TargetID != a.TargetID || op.Options.Mode != a.Mode {
		return errors.New("monitor archive receipt changed")
	}
	return RequireObservationReceipts(summary, stateRoot, a.OperationID, a.Mode)
}

// ArchivePreparationInput is expected data from the original accepted owner.
// Absence of CodexTargets preserves the accepted legacy selection.
type ArchivePreparationInput struct {
	Workspace    string                `json:"workspace"`
	Slug         string                `json:"slug"`
	OriginalRoot string                `json:"originalRoot"`
	ReceiptID    string                `json:"receiptId"`
	Attempt      int                   `json:"attempt"`
	JournalID    string                `json:"journalId"`
	TargetID     string                `json:"targetId"`
	CodexTargets *session.CodexTargets `json:"codex_targets,omitempty"`
}

func DecodeArchivePreparationInput(data []byte) (ArchivePreparationInput, error) {
	var expected ArchivePreparationInput
	if err := session.DecodePiCreationJSON(data, &expected, 64<<10); err != nil {
		return expected, err
	}
	if !filepath.IsAbs(expected.Workspace) || filepath.Clean(expected.Workspace) != expected.Workspace ||
		!session.ValidSlug(expected.Slug) || expected.OriginalRoot == "" || len(expected.OriginalRoot) > 512 ||
		!messageDigestPattern.MatchString(expected.ReceiptID) || expected.Attempt < 1 ||
		!messageDigestPattern.MatchString(expected.JournalID) || !messageDigestPattern.MatchString(expected.TargetID) {
		return expected, errors.New("invalid archive preparation expectation")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return expected, err
	}
	if raw, present := fields["codex_targets"]; present && string(raw) == "null" {
		return expected, errors.New("archive preparation targets must be absent or explicit")
	}
	if expected.CodexTargets != nil {
		if err := expected.CodexTargets.Validate(false); err != nil {
			return expected, err
		}
	}
	return expected, nil
}

// ValidateArchivePreparationRead does not adopt a receipt or authorize cleanup.
// The command owner separately proves its synchronous parent and runtime lock.
func ValidateArchivePreparationRead(workspace, stateRoot string, expected ArchivePreparationInput) error {
	if expected.Workspace != workspace {
		return errors.New("archive preparation workspace changed")
	}
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		return err
	}
	operations, err := store.loadArchivePreparation()
	if err != nil {
		return err
	}
	op, found := operations[expected.Slug]
	if !found || op.State != "running" || op.Kind != "archive" || op.Options.Mode != "archived" ||
		op.ReceiptID != expected.ReceiptID || op.Attempt != expected.Attempt || op.Options.JournalID != expected.JournalID ||
		op.Options.TargetID != expected.TargetID || op.Options.TargetLocation != "work" || op.TargetIdentityVersion != lifecycleTargetIdentityVersion ||
		op.Options.JournalExpected || op.Options.JournalEvidence != "" || op.Options.JournalTargetID != "" || op.Options.JournalTargetLocation != "" ||
		!session.SameCodexTargets(op.Options.CodexTargets, expected.CodexTargets) {
		return errors.New("archive preparation receipt changed or is not running")
	}
	positive, err := ValidateLifecycleCommandReceipt(workspace, stateRoot, expected.Slug, LifecycleCommandExpectation{
		Kind: "archive", OperationID: expected.JournalID, OriginalRoot: expected.OriginalRoot, NativeCommand: "team/require-archive-identities", Targets: expected.CodexTargets})
	if err != nil {
		return err
	}
	if !positive {
		return errors.New("archive preparation receipt is missing")
	}
	p, err := store.readArchivePreparation(expected.Slug)
	if err != nil {
		return err
	}
	// Display reconciliation persists preparation phases, while the worker
	// clears a repair before that projection necessarily catches up. Only these
	// closed phase pairs complement the exact current sidecar/receipt proof;
	// phase is neither worker-liveness evidence nor mutation authority.
	phaseAllowed := op.Phase == "starting" || op.Phase == "checking"
	if p.State == "rechecking" {
		phaseAllowed = phaseAllowed || op.Phase == "lead_fixing_blockers" || op.Phase == "rechecking"
	}
	if !p.matches(op) || (p.State != "checking" && p.State != "rechecking") || !phaseAllowed || p.MessageID != "" || p.Message != "" || p.Options != nil || p.Delivery != nil {
		return errors.New("archive preparation is not checking its original request")
	}
	summary, err := session.Find(workspace, expected.Slug)
	if err != nil {
		return err
	}
	if summary.Archived || summary.Codex.ThreadID != expected.OriginalRoot {
		return errors.New("archive preparation original root changed")
	}
	if summary.Codex.BindingSchema >= 3 {
		if expected.CodexTargets == nil || p.Thread != expected.CodexTargets.ThreadID {
			return errors.New("archive preparation bound lead changed")
		}
	} else if expected.CodexTargets != nil || p.Thread != expected.OriginalRoot {
		return errors.New("archive preparation legacy root changed")
	}
	progress, err := session.PendingLifecycleProgress(workspace, expected.Slug)
	if err != nil {
		return err
	}
	if progress != nil {
		return errors.New("archive preparation has a lifecycle journal or prelude")
	}
	if _, err = os.Lstat(filepath.Join(workspace, "worktrees", ".locks", expected.Slug+".archive-cleanup.json")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("archive preparation has a cleanup owner")
	}
	if err = session.RequireNoPendingRemoval(workspace, expected.Slug, stateRoot); err != nil {
		return err
	}
	if err = RequireObservationReceipts(summary, stateRoot, expected.JournalID, "archived"); err != nil {
		return err
	}
	if err = session.RequireRetainedReady(summary, summary.Codex.SocketPath); err != nil {
		return err
	}
	targets, err := teamruntime.NewStore(stateRoot, workspace)
	if err != nil {
		return err
	}
	return targets.ValidateLifecycleSelection(expected.Slug, expected.OriginalRoot, teamruntime.LifecycleSelection{Operation: "archive", Targets: expected.CodexTargets})
}

func (store *lifecycleOperationStore) readArchivePreparation(slug string) (archivePreparation, error) {
	path := filepath.Join(store.directory, "archive-preparations", slug+".json")
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return archivePreparation{}, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return archivePreparation{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0600 {
		return archivePreparation{}, errors.New("archive preparation is not a private owned record")
	}
	data, err := io.ReadAll(io.LimitReader(f, 512*1024+1))
	if err != nil {
		return archivePreparation{}, err
	}
	return decodeArchivePreparation(data, store.workspace, slug)
}

func decodeArchivePreparation(data []byte, workspace, slug string) (archivePreparation, error) {
	var p archivePreparation
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&p)
	if err == nil && decoder.Decode(&struct{}{}) != io.EOF {
		err = errors.New("archive preparation has trailing data")
	}
	if err == nil && (len(data) > 512*1024 || rejectDuplicateCreationJSONKeys(data) != nil || p.Schema != 1 || p.Workspace != workspace || p.Slug != slug || p.Round < 0 || p.NoProgress < 0 ||
		(p.MessageID != "" && (p.Options == nil || p.Message == "" || !queueClientMessageIDPattern.MatchString(p.MessageID)))) {
		err = errors.New("archive preparation identity or delivery is invalid")
	}
	return p, err
}

// Only preparation supplies stdin; all other dev-session callers keep their
// existing command contract and process-group cancellation/Wait behavior.
func (s *Server) runArchivePreparationCheck(ctx context.Context, op lifecycleOperation, p archivePreparation) (string, string, error) {
	if !p.matches(op) {
		return "", "", errors.New("archive preparation sender changed")
	}
	summary, err := session.Find(s.config.Workspace, p.Slug)
	if err != nil {
		return "", "", err
	}
	if _, err = validateLifecycleTarget(summary, p.TargetID, "archive"); err != nil {
		return "", "", err
	}
	// Only normalized tracking can prove an empty conversation scope. Other
	// backends keep their own readiness check and receive no Codex context.
	threadless := session.RequireNormalizedThreadless(summary) == nil
	if summary.Codex.ThreadID == "" && !threadless {
		command := exec.Command(s.config.DevSession, "archive-check", p.Slug, "--as-is", "--json")
		return runDevSessionCommand(ctx, command)
	}
	expected := ArchivePreparationInput{Workspace: s.config.Workspace, Slug: p.Slug, OriginalRoot: summary.Codex.ThreadID, ReceiptID: op.ReceiptID, Attempt: op.Attempt, JournalID: op.Options.JournalID, TargetID: op.Options.TargetID, CodexTargets: op.Options.CodexTargets.Clone()}
	data, err := json.Marshal(expected)
	if err != nil {
		return "", "", err
	}
	if threadless {
		// The parent checks the exact attempt and target on both sides of
		// this synchronous read. The observer separately checks its receipt.
		if expected.CodexTargets != nil || p.Thread != "" || !messageDigestPattern.MatchString(expected.JournalID) {
			return "", "", errors.New("threadless archive preparation changed")
		}
	} else if _, err = DecodeArchivePreparationInput(data); err != nil {
		return "", "", err
	}
	cli := s.config.DevSession
	if !threadless && s.config.CodexViewerCLI != nil {
		cli = s.config.CodexViewerCLI()
		if cli == "" {
			return "", "", errors.New("Codex archive command selection changed")
		}
	}
	command := exec.Command(cli, "archive-check", p.Slug, "--as-is", "--json", "--archive-preparation-input")
	command.Stdin = bytes.NewReader(data)
	return runDevSessionCommand(ctx, command)
}

type archivePreparationStatus struct {
	State      string                    `json:"state"`
	Round      int                       `json:"round"`
	NoProgress int                       `json:"noProgress"`
	Check      *archiveCheckResult       `json:"check,omitempty"`
	History    []archivePreparationRound `json:"history,omitempty"`
}

type archivePreparationRound struct {
	Round    int `json:"round"`
	Passed   int `json:"passedChecks"`
	Blockers int `json:"blockerCount"`
}

// Kept outside lifecycle journals and receipts. Preflight cannot reserve a
// package generation or make an older executor interpret a new journal schema.
type archivePreparation struct {
	Schema           int                       `json:"schema"`
	Workspace        string                    `json:"workspace"`
	Slug             string                    `json:"slug"`
	ReceiptID        string                    `json:"receiptId"`
	Attempt          int                       `json:"attempt"`
	JournalID        string                    `json:"journalId"`
	TargetID         string                    `json:"targetId"`
	Thread           string                    `json:"thread"`
	State            string                    `json:"state"`
	Round            int                       `json:"round"`
	NoProgress       int                       `json:"noProgress"`
	DeliveryFailures int                       `json:"deliveryFailures,omitempty"`
	BestStage        int                       `json:"bestStage"`
	BestCount        int                       `json:"bestCount"`
	Check            *archiveCheckResult       `json:"check,omitempty"`
	MessageID        string                    `json:"messageId,omitempty"`
	Message          string                    `json:"message,omitempty"`
	Options          *codex.TurnOptions        `json:"options,omitempty"`
	Delivery         *codex.SendReceipt        `json:"delivery,omitempty"`
	Error            string                    `json:"error,omitempty"`
	History          []archivePreparationRound `json:"history,omitempty"`
}

func (p archivePreparation) status() *archivePreparationStatus {
	return &archivePreparationStatus{State: p.State, Round: p.Round, NoProgress: p.NoProgress, Check: p.Check, History: p.History}
}

func (p archivePreparation) active() bool {
	return p.State == "checking" || p.State == "lead_fixing_blockers" || p.State == "rechecking" || p.State == "paused"
}

func (p archivePreparation) matches(op lifecycleOperation) bool {
	return op.Kind == "archive" && op.Options.Mode == "archived" && !op.Options.JournalExpected &&
		(op.Options.CodexTargets == nil || op.Options.CodexTargets.ThreadID == p.Thread) &&
		p.ReceiptID == op.ReceiptID && p.Attempt == op.Attempt && p.JournalID == op.Options.JournalID && p.TargetID == op.Options.TargetID
}

type archiveRepairClient interface {
	ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error)
	ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error)
	SendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, error)
	ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error)
	ReadTurnState(context.Context, string) (codex.TurnState, error)
}

func loadedArchiveRepairStatus(status string) bool {
	return status == "idle" || status == "active" || status == "systemError"
}

// Read only turn metadata through the pinned native transport. The accepted
// receipt can outlive later user turns; their status cannot stand in for it.
func archiveRepairTurnStatus(ctx context.Context, client archiveRepairClient, thread, accepted string) (string, error) {
	requester, ok := client.(interface {
		Request(context.Context, string, any, any) error
	})
	if !ok {
		return "", errors.New("The accepted repair turn's history is unavailable.")
	}
	const pageSize = 100
	cursor := ""
	seenCursors, seenTurns := map[string]bool{}, map[string]bool{}
	for pageIndex := 0; pageIndex < 64; pageIndex++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		params := map[string]any{"threadId": thread, "limit": pageSize, "sortDirection": "desc", "itemsView": "notLoaded"}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var raw json.RawMessage
		if err := requester.Request(ctx, "thread/turns/list", params, &raw); err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var page struct {
			Data *[]struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		if rejectDuplicateCreationJSONKeys(raw) != nil || json.Unmarshal(raw, &page) != nil || page.Data == nil || len(*page.Data) > pageSize || (len(*page.Data) == 0 && page.NextCursor != nil) {
			return "", errors.New("The accepted repair turn's history is invalid.")
		}
		if page.NextCursor != nil && (*page.NextCursor == "" || len(*page.NextCursor) > 4096 || *page.NextCursor == cursor || seenCursors[*page.NextCursor]) {
			return "", errors.New("The accepted repair turn's history cursor did not advance.")
		}
		status := ""
		for _, turn := range *page.Data {
			if turn.ID == "" || len(turn.ID) > 4096 || seenTurns[turn.ID] {
				return "", errors.New("The accepted repair turn's history has an invalid identity.")
			}
			seenTurns[turn.ID] = true
			switch turn.Status {
			case "inProgress", "completed", "failed", "interrupted":
			default:
				return "", errors.New("The accepted repair turn's history has an unknown status.")
			}
			if turn.ID == accepted {
				status = turn.Status
			}
		}
		if status != "" {
			return status, nil
		}
		if page.NextCursor == nil {
			return "", errors.New("The accepted repair turn could not be found.")
		}
		cursor = *page.NextCursor
		seenCursors[cursor] = true
	}
	return "", errors.New("The accepted repair turn's history exceeds the read limit.")
}

func (s *Server) archiveRepairComplete(ctx context.Context, client archiveRepairClient, thread, accepted, cwd string) (bool, error) {
	state, err := client.ReadTurnState(ctx, thread)
	if err != nil {
		return false, err
	}
	after, acceptedStatus := "unavailable", "unavailable"
	logRefusal := func(category string) {
		if state.LatestTurnStatus == "completed" || state.LatestTurnStatus == "failed" || state.LatestTurnStatus == "interrupted" {
			s.config.Logger.Printf("archive_repair_refused category=%q accepted=%q accepted_status=%q latest=%q raw_status=%q before_activity=%q after_activity=%q",
				category, accepted, acceptedStatus, state.LatestTurnID, state.LatestTurnStatus, state.Status, after)
		}
	}
	refuse := func(category, message string) (bool, error) {
		logRefusal(category)
		return false, errors.New(message)
	}
	if thread == "" || accepted == "" || state.ThreadID != thread || state.LatestTurnID == "" {
		return refuse("turn_identity", "The accepted repair turn cannot be verified.")
	}
	if !loadedArchiveRepairStatus(state.Status) {
		return refuse("activity_unverified", "The lead's repair activity could not be verified.")
	}
	switch state.LatestTurnStatus {
	case "inProgress":
		return false, nil
	case "completed", "failed", "interrupted":
	default:
		return refuse("turn_status_unverified", "The accepted repair turn cannot be verified.")
	}
	acceptedStatus = state.LatestTurnStatus
	if state.LatestTurnID != accepted {
		acceptedStatus, err = archiveRepairTurnStatus(ctx, client, thread, accepted)
		if err != nil {
			logRefusal("accepted_turn_unverified")
			return false, err
		}
		if acceptedStatus == "inProgress" {
			return false, nil
		}
	}
	// Native history and activity are separate observations. A terminal history
	// projection must not finish preparation while either loaded sample is active.
	// Recheck identity and activity after history, without resuming the thread.
	fresh, err := client.ReadThreadMetadata(ctx, thread, true)
	if err != nil {
		logRefusal("activity_read")
		return false, err
	}
	after, _ = fresh.Status["type"].(string)
	if fresh.ID != thread || fresh.Cwd != cwd {
		return refuse("thread_identity", "native archive lead identity changed")
	}
	if !loadedArchiveRepairStatus(after) {
		return refuse("activity_unverified", "The lead's repair activity could not be verified.")
	}
	if state.Status == "active" || after == "active" {
		return false, nil
	}
	if acceptedStatus == "completed" {
		if state.Status == "idle" && after == "idle" {
			return true, nil
		}
		return refuse("completion_unverified", "The lead's repair completion could not be verified.")
	}
	return refuse("unsuccessful", "The lead's repair turn did not complete successfully; review its conversation.")
}

func (s *Server) archivePreparationPath(slug string) string {
	return filepath.Join(s.operationStore.directory, "archive-preparations", slug+".json")
}

func (s *Server) archivePreparationFor(slug string) (archivePreparation, bool) {
	s.archivePrepMu.Lock()
	defer s.archivePrepMu.Unlock()
	p, ok := s.archivePreparations[slug]
	return p, ok
}

// The caller serializes writes with archivePrepMu. Rename plus directory sync
// gives each delivery intent a durable boundary before any native submission.
func (s *Server) saveArchivePreparationLocked(p archivePreparation) error {
	path := s.archivePreparationPath(p.Slug)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(data) > 512*1024 {
		return errors.New("archive preparation exceeds its storage limit")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".preparation-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = directory.Sync()
	directory.Close()
	if err != nil {
		return err
	}
	if s.archivePreparations == nil {
		s.archivePreparations = make(map[string]archivePreparation)
	}
	s.archivePreparations[p.Slug] = p
	return nil
}

func (s *Server) updateArchivePreparation(expected archivePreparation, change func(*archivePreparation)) (archivePreparation, error) {
	s.archivePrepMu.Lock()
	defer s.archivePrepMu.Unlock()
	current, ok := s.archivePreparations[expected.Slug]
	if !ok || current.ReceiptID != expected.ReceiptID || current.Attempt != expected.Attempt || !current.active() {
		return current, errors.New("archive preparation was canceled or replaced")
	}
	change(&current)
	return current, s.saveArchivePreparationLocked(current)
}

// Called before publishing the ordinary lifecycle receipt while operationMu
// is held. A crash between files can leave only an inert, unmatched sidecar.
func (s *Server) beginArchivePreparation(op lifecycleOperation) error {
	if op.Kind != "archive" || op.Options.Mode != "archived" || op.Options.JournalExpected {
		return nil
	}
	summary, err := s.findLifecycleTracking(op.Slug, op.Kind)
	if err != nil {
		return err
	}
	if summary.Schema == 8 {
		// The managed archive executor performs its own passive preflight
		// against the native owner under lifecycle exclusion.
		return nil
	}
	p := archivePreparation{Schema: 1, Workspace: s.config.Workspace, Slug: op.Slug,
		ReceiptID: op.ReceiptID, Attempt: op.Attempt, JournalID: op.Options.JournalID,
		TargetID: op.Options.TargetID, Thread: summary.Codex.ThreadID,
		State: "checking", BestStage: -1, BestCount: int(^uint(0) >> 1)}
	if op.Options.CodexTargets != nil {
		p.Thread = op.Options.CodexTargets.ThreadID
	}
	s.archivePrepMu.Lock()
	defer s.archivePrepMu.Unlock()
	if previous, ok := s.archivePreparations[op.Slug]; ok && previous.ReceiptID == p.ReceiptID {
		if previous.TargetID != p.TargetID || previous.Thread != p.Thread {
			return errors.New("accepted archive repair target changed")
		}
		// An explicit Retry must reconcile an uncertain delivery from the prior
		// attempt, rather than create a different repair message.
		p.MessageID, p.Message, p.Options, p.Delivery = previous.MessageID, previous.Message, previous.Options, previous.Delivery
		p.Round = previous.Round
	}
	return s.saveArchivePreparationLocked(p)
}

func (s *Server) resumeArchivePreparations() error {
	s.operationMu.Lock()
	candidates := make(map[string]lifecycleOperation)
	for slug, op := range s.operations {
		if op.Kind == "archive" && op.Options.Mode == "archived" && !op.Options.JournalExpected && op.State != "complete" {
			candidates[slug] = op
		}
	}
	s.operationMu.Unlock()
	for slug, original := range candidates {
		path := s.archivePreparationPath(slug)
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var data []byte
		if err == nil {
			data, err = io.ReadAll(io.LimitReader(f, 512*1024+1))
			f.Close()
		}
		var p archivePreparation
		if err == nil {
			p, err = decodeArchivePreparation(data, s.config.Workspace, slug)
		}
		if err != nil {
			s.config.Logger.Printf("read archive preparation for %s: %v", slug, err)
			s.operationMu.Lock()
			if current, ok := s.operations[slug]; ok && current.ReceiptID == original.ReceiptID && current.Attempt == original.Attempt {
				current.State = "failed"
				current.Error = "Archive preparation could not be read. Other sessions remain available; review this preparation before retrying."
				if saveErr := s.replaceLifecycleOperationLocked(slug, current); saveErr != nil {
					s.config.Logger.Printf("park invalid archive preparation: %v", saveErr)
				}
			}
			s.operationMu.Unlock()
			continue
		}
		if !p.matches(original) {
			continue
		} // Orphaned or superseded preparation.
		s.archivePrepMu.Lock()
		if s.archivePreparations == nil {
			s.archivePreparations = make(map[string]archivePreparation)
		}
		s.archivePreparations[p.Slug] = p
		s.archivePrepMu.Unlock()
		if !p.active() {
			continue
		}
		progress, err := session.PendingLifecycleProgress(s.config.Workspace, p.Slug)
		if err != nil || progress != nil {
			continue
		}
		s.operationMu.Lock()
		op, ok := s.operations[slug]
		if !ok || !p.matches(op) {
			s.operationMu.Unlock()
			continue
		}
		op.State = "running"
		err = s.replaceLifecycleOperationLocked(p.Slug, op)
		if err == nil {
			s.operationWG.Add(1)
		}
		s.operationMu.Unlock()
		if err != nil {
			return err
		}
		args := []string{"archive", p.Slug, "--as-is", "--portal-authorized", "--portal-operation-id", p.JournalID}
		go s.runLifecycleJob(op, args)
	}
	return nil
}

func (s *Server) parkArchivePreparations() {
	s.archivePrepMu.Lock()
	defer s.archivePrepMu.Unlock()
	for slug, p := range s.archivePreparations {
		if !p.active() {
			continue
		}
		p.State = "paused"
		if err := s.saveArchivePreparationLocked(p); err != nil {
			s.config.Logger.Printf("park archive preparation: %v", err)
		}
		if op, ok := s.operations[slug]; ok && p.matches(op) {
			op.State = "failed"
			op.Phase = "checking"
			op.Error = "Archive preparation was paused for a portal restart. Retry to continue."
			if err := s.replaceLifecycleOperationLocked(slug, op); err != nil {
				s.config.Logger.Printf("park archive receipt: %v", err)
			}
		}
	}
}

func (s *Server) requireArchivePreparationCurrent(op lifecycleOperation, p archivePreparation) error {
	s.operationMu.Lock()
	current, ok := s.operations[p.Slug]
	closing := s.closing
	s.operationMu.Unlock()
	if closing || !ok || !p.matches(current) || current.State != "running" || !session.SameCodexTargets(current.Options.CodexTargets, op.Options.CodexTargets) {
		return errors.New("archive request changed")
	}
	present, ok := s.archivePreparationFor(p.Slug)
	if !ok || !present.matches(op) || !present.active() {
		return errors.New("archive preparation was canceled")
	}
	return nil
}

var errArchiveRuntimeBusy = errors.New("archive preparation runtime lock is busy")

const archiveRuntimeWaitMessage = "Waiting for session access. Archive preparation will retry automatically."

// Contention keeps the same durable preparation and delivery identity. Each
// attempt releases its admission locks before the bounded, interruptible wait.
func (s *Server) withArchivePreparationAdmission(ctx context.Context, op lifecycleOperation, p archivePreparation, action func(context.Context) error) error {
	delay := 100 * time.Millisecond
	waiting := p.Error == archiveRuntimeWaitMessage
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.requireArchivePreparationCurrent(op, p); err != nil {
			return err
		}
		err := s.tryArchivePreparationAdmission(ctx, op, p, action)
		if !errors.Is(err, errArchiveRuntimeBusy) {
			if err == nil && waiting {
				_, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.Error = "" })
			}
			return err
		}
		if !waiting {
			if _, err := s.updateArchivePreparation(p, func(value *archivePreparation) { value.Error = archiveRuntimeWaitMessage }); err != nil {
				return err
			}
			waiting = true
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < 2*time.Second {
			delay = min(2*time.Second, delay*2)
		}
	}
}

// No admission lock survives a model turn or a polling interval. Only lock
// acquisition has a shared deadline: filesystem readiness can take longer than
// a native call. Native repair and monitor actions own their bounded contexts.
func (s *Server) tryArchivePreparationAdmission(ctx context.Context, op lifecycleOperation, p archivePreparation, action func(context.Context) error) error {
	lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, unlock, err := s.acquireTransitionContext(lockCtx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	if err = s.requireCurrentHostProfileFor(p.Slug); err != nil {
		return err
	}
	if err = s.requireProviderAdmission(p.Slug); err != nil {
		return err
	}
	runtime, err := session.LockRuntimeShared(s.config.AuthorityDir, p.Slug)
	if err != nil {
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("%w: %w", errArchiveRuntimeBusy, err)
		}
		return err
	}
	defer runtime.Close()
	if err := s.requireArchivePreparationReadTarget(op, p); err != nil {
		return err
	}
	return action(ctx)
}

// Reused after the synchronous identity check while the same parent admission
// still holds its locks. A result never becomes authority after owner drift.
func (s *Server) requireArchivePreparationReadTarget(op lifecycleOperation, p archivePreparation) error {
	if err := s.requireCurrentHostProfileFor(p.Slug); err != nil {
		return err
	}
	if err := s.requireArchivePreparationCurrent(op, p); err != nil {
		return err
	}
	progress, err := session.PendingLifecycleProgress(s.config.Workspace, p.Slug)
	if err != nil {
		return err
	}
	if progress != nil {
		return errors.New("session lifecycle changed during preparation")
	}
	summary, err := session.Find(s.config.Workspace, p.Slug)
	if err != nil {
		return err
	}
	if summary.Archived || summary.Codex.ThreadID != "" && summary.Codex.SocketPath != s.config.CodexSocket {
		return errors.New("archive lead identity changed")
	}
	if summary.Codex.BindingSchema >= 3 {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return err
		}
		current, err := store.ResolveConversation(p.Slug, summary.Codex.ThreadID, "lead", summary.Codex.ThreadID)
		if err != nil || current.ThreadID != p.Thread {
			return errors.New("accepted archive repair is no longer the current lead")
		}
		if targets := op.Options.CodexTargets; targets != nil && (current.Key.Incarnation != targets.Incarnation || current.Revision != targets.Revision) {
			return errors.New("accepted archive repair binding changed")
		}
	} else if summary.Codex.ThreadID != p.Thread || op.Options.CodexTargets != nil {
		return errors.New("archive lead identity changed")
	}
	if p.Thread != "" {
		if err := session.RequireRetainedReady(summary, s.config.CodexSocket); err != nil {
			return err
		}
		if err := RequireObservationReceipts(summary, s.config.UserStateRoot, p.JournalID, "archived"); err != nil {
			return err
		}
	}

	if _, err = validateLifecycleTarget(summary, p.TargetID, "archive"); err != nil {
		return err
	}
	return nil
}

type archivePreparationWorker struct {
	receiptID string
	attempt   int
	cancel    context.CancelFunc
}

func (s *Server) runArchivePreparation(ctx context.Context, op lifecycleOperation) error {
	p, ok := s.archivePreparationFor(op.Slug)
	if !ok || !p.matches(op) {
		return nil
	} // Existing journal/legacy operation.
	// Register cancellation under the same lock as the browser cancellation
	// route. A canceled or superseded attempt must not start a new command.
	s.operationMu.Lock()
	current, exists := s.operations[op.Slug]
	if s.closing || !exists || !p.matches(current) || current.State != "running" {
		s.operationMu.Unlock()
		return errors.New("archive request changed")
	}
	ctx, cancel := context.WithCancel(ctx)
	worker := &archivePreparationWorker{receiptID: op.ReceiptID, attempt: op.Attempt, cancel: cancel}
	if s.archivePrepWorkers == nil {
		s.archivePrepWorkers = make(map[string]*archivePreparationWorker)
	}
	s.archivePrepWorkers[op.Slug] = worker
	s.operationMu.Unlock()
	defer func() {
		cancel()
		s.operationMu.Lock()
		if s.archivePrepWorkers[op.Slug] == worker {
			delete(s.archivePrepWorkers, op.Slug)
		}
		s.operationMu.Unlock()
	}()
	if p.State == "paused" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.requireArchivePreparationCurrent(op, p); err != nil {
			return err
		}
		var err error
		p, err = s.updateArchivePreparation(p, func(value *archivePreparation) {
			if value.State != "paused" {
				return
			}
			value.State = "checking"
			if value.MessageID != "" {
				value.State = "lead_fixing_blockers"
			} else if value.Check != nil {
				value.State = "rechecking"
			}
		})
		if err != nil {
			return err
		}
	}
	readerRetries := 0
	conversationRetried := false
	fail := func(err error) error {
		if ctx.Err() == nil {
			_, _ = s.updateArchivePreparation(p, func(value *archivePreparation) {
				value.State = "failed"
				value.Error = boundedLifecycleError(err.Error())
			})
		}
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.MessageID != "" {
			var complete bool
			err := s.withArchivePreparationAdmission(ctx, op, p, func(call context.Context) error {
				call, cancel := context.WithTimeout(call, 3*time.Minute)
				defer cancel()
				message := s.messageLock(p.Slug)
				if err := message.Lock(call); err != nil {
					return err
				}
				defer message.Unlock()
				if err := s.requireArchivePreparationCurrent(op, p); err != nil {
					return err
				}
				client, ok := s.config.Codex.(archiveRepairClient)
				if !ok || p.Thread == "" {
					return errors.New("The retained lead is unavailable for archive cleanup.")
				}
				if s.recoveryHeld(p.Slug, p.Thread) {
					return errors.New("Activate the retained lead before retrying archive preparation.")
				}
				metadata, err := client.ReadThreadMetadata(call, p.Thread, true)
				if err != nil {
					return err
				}
				if metadata.ID != p.Thread || metadata.Cwd != filepath.Join(s.config.Workspace, "work", p.Slug) {
					return errors.New("native archive lead identity changed")
				}
				action := "archive-preparation:" + p.JournalID
				receipt, found, err := client.ReconcileSendWithOptions(call, p.Thread, p.Message, p.MessageID, action, *p.Options)
				if err != nil {
					return err
				}
				if !found {
					receipt, err = client.SendWithOptions(call, p.Thread, p.Message, p.MessageID, action, *p.Options)
					if err != nil {
						return err
					}
				}
				p, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.Delivery = &receipt; value.State = "lead_fixing_blockers" })
				if err != nil {
					return err
				}
				if receipt.TurnID == "" {
					return errors.New("Repair delivery is queued; activate the retained lead and retry using this same delivery.")
				}
				complete, err = s.archiveRepairComplete(call, client, p.Thread, receipt.TurnID, filepath.Join(s.config.Workspace, "work", p.Slug))
				if err != nil {
					return err
				}
				prompts, err := s.config.Codex.PromptsWithItems(call, p.Thread)
				if err != nil {
					return err
				}
				for _, prompt := range prompts {
					if prompt.IsBlocking {
						return errors.New("The lead needs your input before archive cleanup can continue.")
					}
				}
				return nil
			})
			if err != nil {
				var unknown *codex.UnknownSendOutcomeError
				var transport *codex.TransportError
				if ctx.Err() == nil && (errors.As(err, &unknown) || errors.As(err, &transport)) {
					var saveErr error
					p, saveErr = s.updateArchivePreparation(p, func(value *archivePreparation) {
						value.DeliveryFailures++
						value.Error = boundedLifecycleError(err.Error())
					})
					if saveErr != nil {
						return saveErr
					}
					if p.DeliveryFailures < 3 {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-time.After(time.Duration(1<<p.DeliveryFailures) * time.Second):
						}
						continue
					}
				}
				return fail(err)
			}
			if p.DeliveryFailures != 0 {
				p, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.DeliveryFailures = 0; value.Error = "" })
				if err != nil {
					return err
				}
			}
			if !complete {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Second):
				}
				continue
			}
			p, err = s.updateArchivePreparation(p, func(value *archivePreparation) {
				value.MessageID = ""
				value.Message = ""
				value.Options = nil
				value.Delivery = nil
				value.State = "rechecking"
			})
			if err != nil {
				return err
			}
		}
		var result archiveCheckResult
		monitorWaiting := false
		err := s.withArchivePreparationAdmission(ctx, op, p, func(call context.Context) error {
			stdout, stderr, err := s.runArchivePreparationCheck(call, op, p)
			if err != nil {
				return commandFailure("check archive readiness", stdout, stderr, err)
			}
			if err = json.Unmarshal([]byte(stdout), &result); err != nil {
				return errors.New("Archive readiness returned invalid output.")
			}
			if result.Schema != 1 || result.Workspace != s.config.Workspace || result.Slug != p.Slug || result.Passed < 0 || result.Total <= 0 || result.Total > 32 || result.Passed > result.Total || result.Stage < 0 || result.Stage > result.Passed || result.Count < len(result.Blockers) || len(result.Blockers) > 128 || result.Ready != (result.Count == 0) || (result.Ready && (result.Passed != result.Total || result.Stage != result.Total)) || (!result.Ready && len(result.Blockers) == 0) {
				return errors.New("Archive readiness returned inconsistent output.")
			}
			if result.MonitorLocal != nil {
				switch result.MonitorLocal.State {
				case "quiescent", "quiesceable", "blocked":
				default:
					return errors.New("Archive monitor readiness returned invalid output.")
				}
				if result.Ready && result.MonitorLocal.State != "quiescent" {
					return errors.New("Archive monitor readiness returned inconsistent output.")
				}
			}
			if err = s.requireArchivePreparationReadTarget(op, p); err != nil {
				return err
			}
			monitorWaiting, err = s.quiescePreparationMonitors(call, op, p, &result)
			return err
		})
		if err != nil {
			if result.Schema == 1 {
				var saveErr error
				p, saveErr = s.updateArchivePreparation(p, func(value *archivePreparation) { value.Check = &result })
				if saveErr != nil {
					return saveErr
				}
			}
			return fail(err)
		}
		readerWaiting := p.Thread == "" && result.Count == 1 && result.Blockers[0].Code == "saved_reader_unavailable"
		// Native readiness must be proved by the reader. A repair turn cannot
		// establish identity and would add a separate delivery to reconcile.
		conversationBlocked := !monitorWaiting && p.Thread != "" && result.Count == 1 && result.Blockers[0].Code == "conversation"
		if monitorWaiting || readerWaiting || conversationBlocked {
			message, delay := archiveMonitorWaitMessage, 100*time.Millisecond
			switch {
			case readerWaiting:
				message = archiveReaderWaitMessage
				delay = time.Second << min(readerRetries, 3)
				readerRetries++
			case conversationBlocked:
				message, delay = archiveConversationWaitMessage, time.Second
			}
			p, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.Check = &result; value.Error = message })
			if err != nil {
				return err
			}
			if readerWaiting && readerRetries > 6 {
				return fail(errors.New("The saved conversation reader is still unavailable. Check the workspace service and retry the archive."))
			}
			if conversationBlocked {
				if conversationRetried {
					return fail(errors.New("Archive couldn't verify the conversation. Check the preparation details and retry."))
				}
				conversationRetried = true
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			continue // No repair round or no-progress accounting during waits.
		}
		if p.Error == archiveMonitorWaitMessage || p.Error == archiveReaderWaitMessage || p.Error == archiveConversationWaitMessage {
			p, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.Error = "" })
			if err != nil {
				return err
			}
		}
		p, err = s.updateArchivePreparation(p, func(value *archivePreparation) {
			value.Check = &result
			value.History = append(value.History, archivePreparationRound{Round: value.Round, Passed: result.Passed, Blockers: result.Count})
			if len(value.History) > 16 {
				value.History = value.History[len(value.History)-16:]
			}
			remaining := result.repairCount()
			if result.Stage > value.BestStage || (result.Stage == value.BestStage && remaining < value.BestCount) {
				value.BestStage = result.Stage
				value.BestCount = remaining
				value.NoProgress = 0
			} else {
				value.NoProgress++
			}
		})
		if err != nil {
			return err
		}
		if result.Ready {
			_, err = s.updateArchivePreparation(p, func(value *archivePreparation) { value.State = "archiving" })
			return err
		}
		if p.NoProgress >= 3 {
			return fail(errors.New("Archive cleanup made no measurable progress in three repair cycles. Review the lead conversation and blockers before retrying."))
		}
		if p.Thread == "" {
			return fail(errors.New("Archive checks found blockers, but this session has no retained lead. Fix the listed paths and retry."))
		}
		err = s.withArchivePreparationAdmission(ctx, op, p, func(call context.Context) error {
			call, cancel := context.WithTimeout(call, 3*time.Minute)
			defer cancel()
			client, ok := s.config.Codex.(archiveRepairClient)
			if !ok {
				return errors.New("The retained lead is unavailable for archive cleanup.")
			}
			settings, err := client.ReadThreadSettings(call, p.Thread)
			if err != nil {
				return err
			}
			instructions := ""
			summary, err := session.Find(s.config.Workspace, p.Slug)
			if err != nil {
				return err
			}
			roster, err := s.loadTeamRoster(summary)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if roster != nil {
				instructions = roster.LeadInstructions
			}
			message := "The user requested archival of this session. Prepare it for archive: pause normal development, repair only the session-owned local blockers below, and finish this turn. Keep the lead available. Do not run archive/delete/stop, change shared infrastructure, rewrite Git history, invent ownership, or edit lifecycle journals/receipts. Do not resume queued user work. If operator input is required, explain why and request it. The portal will independently recheck readiness and retry archival.\n\n"
			if local := result.MonitorLocal; local != nil && local.CanRequestResolution {
				ids := local.OperationIDs[:min(12, len(local.OperationIDs))]
				message += "Check monitor_operation status for each ID below. Inspect the original utility turn and its tool results. Only if the source and every owned cell and tool session have ended, call monitor_operation resolve with operationId, a stable resolutionId, evidence and detail. An exit code or idle turn alone is insufficient. Leave uncertain work unresolved. Do not rerun or interrupt commands.\n" + strings.Join(ids, "\n") + "\n\n"
			}
			for index, blocker := range result.Blockers {
				if index >= 12 {
					break
				}
				text := blocker.Message
				if len(text) > 512 {
					text = text[:512]
				}
				message += fmt.Sprintf("- [%s] %s\n", blocker.Code, text)
			}
			digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", p.JournalID, p.Round+1)))
			id := hex.EncodeToString(digest[:16])
			id = fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
			policy, err := workspacecodex.CurrentLeadThreadPolicy(ctx, s.config.UserStateRoot, s.config.Workspace, p.Slug, summary.Codex.ThreadID, instructions)
			if err != nil {
				return err
			}
			options := codex.TurnOptions{Model: settings.Model, ReasoningEffort: settings.ReasoningEffort, ThreadPolicy: policy}
			p, err = s.updateArchivePreparation(p, func(value *archivePreparation) {
				value.Round++
				value.MessageID = id
				value.Message = message
				value.Options = &options
				value.State = "lead_fixing_blockers"
			})
			return err
		})
		if err != nil {
			return fail(err)
		}
	}
}

func (p archivePreparation) canceledOperation(op lifecycleOperation) lifecycleOperation {
	op.State = "failed"
	op.Phase = "canceled"
	op.Error = p.Error
	return op
}

func (s *Server) cancelArchivePreparation(w http.ResponseWriter, r *http.Request, slug string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
		Attempt   int    `json:"attempt"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	// Wait for an already admitted send to finish before revoking later sends.
	message := s.messageLock(slug)
	if err := message.Lock(r.Context()); err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	defer message.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	op, ok := s.operations[slug]
	s.archivePrepMu.Lock()
	defer s.archivePrepMu.Unlock()
	p, exists := s.archivePreparations[slug]
	if !ok || !exists || body.ReceiptID != op.ReceiptID || !p.matches(op) || !p.active() {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Archive preparation is no longer cancelable."})
		return
	}
	// Retry keeps the receipt ID. A delayed click must not revoke a new attempt.
	if body.Attempt < 1 || body.Attempt != op.Attempt {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Reload the page to review the current archive attempt."})
		return
	}
	p.State = "canceled"
	p.Error = "Archive preparation canceled. An accepted cleanup turn may finish, but archival will not start."
	if err := s.saveArchivePreparationLocked(p); err != nil {
		s.writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if worker := s.archivePrepWorkers[slug]; worker != nil && worker.receiptID == p.ReceiptID && worker.attempt == p.Attempt {
		worker.cancel()
	}
	op = p.canceledOperation(op)
	if err := s.replaceLifecycleOperationLocked(slug, op); err != nil {
		s.writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, struct {
		lifecycleOperation
		Preparation *archivePreparationStatus `json:"archivePreparation"`
	}{op, p.status()})
}

const archiveReaderWaitMessage = "Waiting for the saved conversation reader. Archive preparation will retry automatically."
const archiveMonitorWaitMessage = "Waiting for local CI observation to stop. Archive preparation will continue automatically."
const archiveConversationWaitMessage = "Checking the conversation again…"

// Called immediately after the ordinary readiness check in the same admission.
// No record lock is held while the original request owner cancels and joins.
func (s *Server) quiescePreparationMonitors(ctx context.Context, op lifecycleOperation, p archivePreparation, result *archiveCheckResult) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	summary, err := session.Find(s.config.Workspace, p.Slug)
	if err != nil {
		return false, err
	}
	if _, err := validateLifecycleTarget(summary, p.TargetID, "archive"); err != nil || summary.Archived || summary.Codex.ThreadID != "" && summary.Codex.SocketPath != s.config.CodexSocket {
		return false, errors.New("archive monitor original root changed")
	}
	originalRoot := summary.Codex.ThreadID
	// The validated CLI result already proved native and observer safety in
	// this admission. Repeating native proof spends the same deadline twice.
	// This sample is not cached; the ordinary executor revalidates readiness.
	if result.MonitorLocal != nil && result.MonitorLocal.State == "quiescent" {
		return false, nil
	}
	store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return false, err
	}
	controller, err := s.ciController()
	if err != nil {
		return false, err
	}
	client, _ := s.config.Codex.(monitoroperation.LifecycleClient)
	lifecycle := monitoroperation.Lifecycle{Store: store, Client: client, Observer: controller}
	previous := result.MonitorLocal
	if previous != nil && previous.State == "blocked" && p.Thread != "" && result.Count == len(result.Blockers) &&
		slices.ContainsFunc(result.Blockers, func(b archiveBlocker) bool { return b.Code == "monitor_local" }) {
		incarnation, err := session.ObservationIdentity(s.config.Workspace, p.Slug, filepath.Join(s.config.Workspace, "work", p.Slug), originalRoot)
		if err != nil {
			return false, err
		}
		lifecycle.ArchiveRepairOwner = &monitoroperation.Owner{Slug: p.Slug, RootThreadID: originalRoot, LeadThreadID: p.Thread,
			RuntimeSchema: summary.Codex.BindingSchema, Socket: s.config.CodexSocket, Incarnation: incarnation}
	}
	safety, err := lifecycle.AssessLocalSafety(ctx, p.Slug, originalRoot)
	if err != nil {
		return false, err
	}
	result.MonitorLocal = &safety
	switch safety.State {
	case "quiescent":
		return previous != nil && previous.State != "quiescent", nil
	case "blocked":
		if !safety.CanRequestResolution {
			return false, errors.New(safety.Reason)
		}
	case "quiesceable":
	default:
		return false, errors.New("Monitor local readiness is unavailable.")
	}
	// The capped blocker examples cannot prove that the last coordination check
	// passed. Only the complete fresh ordinary result can admit this action.
	if result.Count != len(result.Blockers) {
		return false, errors.New("Archive readiness has too many blockers to verify monitor shutdown admission.")
	}
	for _, blocker := range result.Blockers {
		if blocker.Code == "coordination" {
			return false, errors.New(blocker.Message)
		}
	}
	if safety.CanRequestResolution {
		return false, nil // Still blocked. Run the normal bounded repair and full recheck.
	}
	authority := monitoroperation.ArchiveAuthority{Slug: p.Slug, RootThreadID: originalRoot, OperationID: p.JournalID, ReceiptID: p.ReceiptID, TargetID: p.TargetID, Mode: op.Options.Mode}
	lifecycle.AuthorizeArchive = func(call context.Context, a monitoroperation.ArchiveAuthority) error {
		if a != authority {
			return errors.New("Archive monitor authority changed.")
		}
		if err := s.requireArchivePreparationCurrent(op, p); err != nil {
			return err
		}
		if err := s.requireCurrentHostProfileFor(p.Slug); err != nil {
			return err
		}
		if err := s.requireProviderAdmission(p.Slug); err != nil {
			return err
		}
		if err := ValidateMonitorArchiveAuthority(s.config.Workspace, s.config.UserStateRoot, a); err != nil {
			return err
		}
		current, err := monitoroperation.IdentityFor(s.config.Workspace, p.Slug)
		if err != nil {
			return err
		}
		current.Socket = s.config.CodexSocket
		records, err := store.ListObservers(call, p.Slug)
		if err != nil {
			return err
		}
		for _, record := range records {
			if !monitoroperation.SameOwner(current, record.Owner) {
				return errors.New("Monitor observation owner changed.")
			}
		}
		return nil
	}
	if err := lifecycle.BeginArchiveQuiescence(ctx, authority); err != nil {
		return false, err
	}
	joined, err := lifecycle.CompleteArchiveQuiescence(ctx, authority)
	if err != nil {
		return false, err
	}
	if joined.State == "blocked" {
		current, err := lifecycle.AssessLocalSafety(ctx, p.Slug, originalRoot)
		if err != nil {
			return false, err
		}
		result.MonitorLocal = &current
		if current.State == "blocked" {
			return false, errors.New(current.Reason)
		}
	}
	return true, nil // Always repeat full authoritative readiness after detachment.
}

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

const (
	lifecycleOperationStoreSchema   = 2
	maxLifecycleOperationStoreBytes = 256 * 1024
	maxLifecycleOperationRecords    = 512
)

type lifecycleOperationStore struct {
	workspace      string
	directory      string
	path           string
	restartUpdates bool
	syncDirectory  func(*os.File) error
}

type lifecycleOperationStorePayload struct {
	Schema     int                  `json:"schema"`
	Workspace  string               `json:"workspace"`
	Operations []lifecycleOperation `json:"operations"`
}

// LifecycleCommandExpectation carries existing native operands. It conveys no
// selected ID or permission; main still owns phase, package and native proof.
type LifecycleCommandExpectation struct {
	Kind, OperationID, OriginalRoot, NativeCommand string
	Force                                          *bool
	Targets                                        *session.CodexTargets
}

func ValidateLifecycleCommandReceipt(workspace, stateRoot, slug string, expected LifecycleCommandExpectation) (bool, error) {
	if !session.ValidSlug(slug) || !messageDigestPattern.MatchString(expected.OperationID) {
		return false, errors.New("invalid lifecycle command owner")
	}
	allowed := false
	switch expected.Kind {
	case "archive":
		allowed = expected.NativeCommand == "thread/quiesce-explicit" || expected.NativeCommand == "thread/retire" ||
			expected.NativeCommand == "team/archive-explicit" || expected.NativeCommand == "team/archive" || expected.NativeCommand == "team/archive-retained" || expected.NativeCommand == "team/require-archived" || expected.NativeCommand == "team/require-archive-ready" || expected.NativeCommand == "team/require-archive-identities"
	case "delete":
		allowed = expected.NativeCommand == "thread/retire" || expected.NativeCommand == "team/archive" || expected.NativeCommand == "team/retire" || expected.NativeCommand == "team/prepare-delete"
	case "revive":
		allowed = expected.NativeCommand == "thread/create" || expected.NativeCommand == "team/revive"
	}
	if !allowed {
		return false, errors.New("native command differs from its lifecycle operation")
	}
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		return false, err
	}
	operations, err := store.loadReadOnly()
	if err != nil {
		return false, err
	}
	op, found := operations[slug]
	if !found {
		return false, nil
	}
	if op.State == "complete" && op.Options.JournalID != expected.OperationID {
		return false, nil // A strictly loaded prior terminal receipt is history.
	}
	if op.State != "running" && op.State != "paused" && op.State != "failed" || op.Kind != expected.Kind || op.Options.JournalID != expected.OperationID ||
		!session.SameCodexTargets(op.Options.CodexTargets, expected.Targets) {
		return false, errors.New("accepted lifecycle command receipt changed or is complete")
	}
	force := op.Options.Force
	if expected.Kind == "archive" && expected.NativeCommand == "thread/retire" {
		force = op.Options.Mode == "archived"
	}
	if expected.Force != nil && force != *expected.Force && !(expected.Kind == "delete" && *expected.Force) || expected.Kind == "delete" && op.Options.DeletedThreadID != expected.OriginalRoot {
		return false, errors.New("accepted lifecycle command operands changed")
	}
	if (expected.NativeCommand == "thread/quiesce-explicit" || expected.NativeCommand == "team/archive-explicit") && op.Options.Mode != "archived" {
		return false, errors.New("accepted lifecycle command is not explicit archive")
	}
	summary, err := session.Find(workspace, slug)
	if err != nil || summary.Codex.ThreadID != expected.OriginalRoot {
		return false, errors.New("accepted lifecycle command original tracking is unavailable or changed")
	}
	target, location := op.Options.TargetID, op.Options.TargetLocation
	if expected.Kind == "archive" && target == "" && op.Options.JournalExpected {
		// Status discovery can record a CLI-owned operation after it starts.
		// That receipt has a journal target, not a browser confirmation target.
		progress, err := session.PendingLifecycleProgress(workspace, slug)
		if err != nil || progress == nil || op.Options.JournalEvidence == "" || progress.Operation != expected.Kind || progress.JournalID != expected.OperationID ||
			!progress.RootRecorded || !observationRootMatches(expected.OriginalRoot, progress.RetainedThreadID) ||
			!lifecycleJournalEvidenceMatches(workspace, op, *progress) {
			return false, errors.New("accepted lifecycle command journal changed")
		}
		target, location = op.Options.JournalTargetID, op.Options.JournalTargetLocation
	}
	identity, err := lifecycleTargetIdentityAt(summary, location)
	if err != nil || identity != target {
		return false, errors.New("accepted lifecycle command original target changed")
	}
	return true, nil
}

func (options *lifecycleOperationOptions) UnmarshalJSON(data []byte) error {
	if err := rejectDuplicateCreationJSONKeys(data); err != nil {
		return err
	}
	type plain lifecycleOperationOptions
	var value plain
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if raw, present := fields["codex_targets"]; present {
		targets, err := session.DecodeCodexTargets(raw)
		if err != nil {
			return err
		}
		value.CodexTargets = &targets
	}
	*options = lifecycleOperationOptions(value)
	return nil
}

func newLifecycleOperationStore(workspace, configuredStateRoot string) (*lifecycleOperationStore, error) {
	stateRoot := configuredStateRoot
	if stateRoot == "" {
		stateHome := os.Getenv("XDG_STATE_HOME")
		if stateHome == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fmt.Errorf("find lifecycle operation state home: %w", err)
			}
			stateHome = filepath.Join(home, ".local", "state")
		}
		absoluteStateHome, err := filepath.Abs(stateHome)
		if err != nil {
			return nil, fmt.Errorf("resolve lifecycle operation state home: %w", err)
		}
		stateRoot = filepath.Join(absoluteStateHome, "dev-workspaces")
	} else {
		absoluteStateRoot, err := filepath.Abs(stateRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve lifecycle operation state root: %w", err)
		}
		stateRoot = absoluteStateRoot
	}
	directory := userstate.WorkspaceDirectory(stateRoot, "portal", workspace)
	return &lifecycleOperationStore{
		workspace: workspace,
		directory: directory,
		path:      filepath.Join(directory, "lifecycle-operations.json"),
	}, nil
}

func (store *lifecycleOperationStore) restartUpdateStore() *lifecycleOperationStore {
	return &lifecycleOperationStore{
		workspace: store.workspace, directory: store.directory,
		path: filepath.Join(store.directory, "restart-update-operations.json"), restartUpdates: true,
		syncDirectory: store.syncDirectory,
	}
}

func readSnajpagentUpdateReceipt(scope SnajpagentReceiptScope) (lifecycleOperation, bool, error) {
	if !scope.valid() {
		return lifecycleOperation{}, false, errors.New("invalid restart update receipt scope")
	}
	store, err := newLifecycleOperationStore(scope.Workspace, scope.UserStateRoot)
	if err != nil {
		return lifecycleOperation{}, false, err
	}
	// The native worker must see the exact durable running acceptance.
	operations, err := store.restartUpdateStore().loadWithRunningProjection(false, false)
	op, exists := operations[scope.Slug]
	return op, exists, err
}

func (store *lifecycleOperationStore) validateOperation(operation lifecycleOperation) error {
	if (operation.Kind == restartUpdateKind) != store.restartUpdates {
		return errors.New("lifecycle receipt is in the wrong store")
	}
	return validateLifecycleOperation(operation)
}

// Keep each store independent, including terminal rows temporarily shadowed
// by a newer operation from the other store for the same slug.
func (store *lifecycleOperationStore) saveOperation(slug string, next *lifecycleOperation) error {
	records, err := store.loadWithRunningProjection(true, false)
	if err != nil {
		return err
	}
	if next == nil {
		delete(records, slug)
	} else {
		records[slug] = *next
	}
	return store.save(records)
}

func (store *lifecycleOperationStore) reserveOperation(slug string, next lifecycleOperation) error {
	records, err := store.loadWithRunningProjection(true, false)
	if err != nil {
		return err
	}
	return store.canPersistTerminalOutcomes(records, slug, next)
}

func (store *lifecycleOperationStore) load() (map[string]lifecycleOperation, error) {
	return store.loadWithDirectoryRepair(true)
}

// Observation never repairs modes or writes receipt state.
func (store *lifecycleOperationStore) loadReadOnly() (map[string]lifecycleOperation, error) {
	return store.loadWithDirectoryRepair(false)
}

func (store *lifecycleOperationStore) loadWithDirectoryRepair(repair bool) (map[string]lifecycleOperation, error) {
	return store.loadWithRunningProjection(repair, true)
}

// Preparation admission needs the durable state, not the restart projection.
// This reader grants no worker authority and never repairs or saves the store.
func (store *lifecycleOperationStore) loadArchivePreparation() (map[string]lifecycleOperation, error) {
	return store.loadWithRunningProjection(false, false)
}

func (store *lifecycleOperationStore) loadWithRunningProjection(repair, projectRunning bool) (map[string]lifecycleOperation, error) {
	if err := store.inspectDirectoryMode(repair); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make(map[string]lifecycleOperation), nil
		}
		return nil, err
	}
	file, err := store.open()
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]lifecycleOperation), nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxLifecycleOperationStoreBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read lifecycle operation state: %w", err)
	}
	if len(data) > maxLifecycleOperationStoreBytes {
		return nil, errors.New("lifecycle operation state exceeds 256 KiB")
	}
	if err := rejectDuplicateCreationJSONKeys(data); err != nil {
		return nil, err
	}
	if !repair {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return nil, err
		}
		if raw := fields["operations"]; len(raw) == 0 || string(raw) == "null" {
			return nil, errors.New("lifecycle operation state has no records array")
		}
	}
	var payload lifecycleOperationStorePayload
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode lifecycle operation state: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("lifecycle operation state contains trailing data")
	}
	if (payload.Schema != 1 && payload.Schema != lifecycleOperationStoreSchema) || payload.Workspace != store.workspace {
		return nil, errors.New("lifecycle operation state has the wrong workspace identity")
	}
	// Absence retains predecessor receipts. Explicit null/zero is not a
	// version or attempt and must not masquerade as an omitted optional field.
	var shape struct {
		Operations []map[string]json.RawMessage `json:"operations"`
	}
	if err := json.Unmarshal(data, &shape); err != nil {
		return nil, err
	}
	for _, fields := range shape.Operations {
		for _, name := range []string{"targetIdentityVersion", "attempt"} {
			if raw, present := fields[name]; present {
				var value int
				if string(raw) == "null" || json.Unmarshal(raw, &value) != nil || value < 1 ||
					(name == "targetIdentityVersion" && value != lifecycleTargetIdentityVersion) {
					return nil, fmt.Errorf("invalid optional lifecycle %s", name)
				}
			}
		}
	}
	if len(payload.Operations) > maxLifecycleOperationRecords {
		return nil, errors.New("lifecycle operation state has too many records")
	}
	operations := make(map[string]lifecycleOperation, len(payload.Operations))
	for _, operation := range payload.Operations {
		if err := store.validateOperation(operation); err != nil {
			return nil, fmt.Errorf("validate lifecycle operation state: %w", err)
		}
		if _, duplicate := operations[operation.Slug]; duplicate {
			return nil, fmt.Errorf("lifecycle operation state repeats session %s", operation.Slug)
		}
		// A process-local goroutine cannot survive a portal restart. Journal
		// reconciliation will either keep this paused or prove it completed.
		if projectRunning {
			if operation.State == "running" {
				operation.State = "paused"
			}
			operation.UpdateRetryable = false
		}
		operations[operation.Slug] = operation
	}
	return operations, nil
}

func (store *lifecycleOperationStore) save(operations map[string]lifecycleOperation) error {
	if len(operations) > maxLifecycleOperationRecords {
		return errors.New("too many lifecycle operation records")
	}
	if err := store.ensureDirectory(); err != nil {
		return err
	}
	data, err := store.encode(operations)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(store.directory, ".lifecycle-operations-*.tmp")
	if err != nil {
		return fmt.Errorf("create lifecycle operation state: %w", err)
	}
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		_ = os.Remove(temporary.Name())
		return fmt.Errorf("make lifecycle operation state private: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write lifecycle operation state: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync lifecycle operation state: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close lifecycle operation state: %w", err)
	}
	if err := os.Rename(temporaryPath, store.path); err != nil {
		return fmt.Errorf("replace lifecycle operation state: %w", err)
	}
	removeTemporary = false
	directory, err := os.Open(store.directory)
	if err != nil {
		return fmt.Errorf("open lifecycle operation state directory: %w", err)
	}
	defer directory.Close()
	syncDirectory := (*os.File).Sync
	if store.syncDirectory != nil {
		syncDirectory = store.syncDirectory
	}
	if err := syncDirectory(directory); err != nil {
		return fmt.Errorf("sync lifecycle operation state directory: %w", err)
	}
	return nil
}

func (store *lifecycleOperationStore) encode(operations map[string]lifecycleOperation) ([]byte, error) {
	if len(operations) > maxLifecycleOperationRecords {
		return nil, errors.New("too many lifecycle operation records")
	}
	payload := lifecycleOperationStorePayload{
		Schema: lifecycleOperationStoreSchema, Workspace: store.workspace,
		Operations: make([]lifecycleOperation, 0, len(operations)),
	}
	for _, operation := range operations {
		if err := store.validateOperation(operation); err != nil {
			return nil, fmt.Errorf("validate lifecycle operation state: %w", err)
		}
		payload.Operations = append(payload.Operations, operation)
	}
	sort.Slice(payload.Operations, func(i, j int) bool {
		return payload.Operations[i].Slug < payload.Operations[j].Slug
	})
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode lifecycle operation state: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxLifecycleOperationStoreBytes {
		return nil, errors.New("lifecycle operation state exceeds 256 KiB")
	}
	return data, nil
}

func (store *lifecycleOperationStore) canPersistTerminalOutcomes(
	operations map[string]lifecycleOperation, slug string, started lifecycleOperation,
) error {
	candidates := make(map[string]lifecycleOperation, len(operations)+1)
	for key, operation := range operations {
		if operation.State == "running" {
			operation = reserveLifecycleTerminalOutcome(operation)
		}
		candidates[key] = operation
	}
	candidates[slug] = reserveLifecycleTerminalOutcome(started)
	_, err := store.encode(candidates)
	return err
}

func reserveLifecycleTerminalOutcome(operation lifecycleOperation) lifecycleOperation {
	operation.State = "failed"
	operation.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	operation.Error = strings.Repeat("x", maxLifecycleOperationErrorBytes)
	if operation.Kind == restartUpdateKind {
		operation.State, operation.Phase = "paused", "stopping"
		operation.Options.JournalExpected = true
		operation.Options.JournalEvidence = strings.Repeat("a", 64)
		operation.UpdateRetryable = true
	}
	return operation
}

func (store *lifecycleOperationStore) open() (*os.File, error) {
	fd, err := syscall.Open(store.path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), store.path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("inspect lifecycle operation state: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Uid != uint32(os.Geteuid()) ||
		info.Mode().Perm() != 0o600 || info.Size() > maxLifecycleOperationStoreBytes {
		file.Close()
		return nil, errors.New("lifecycle operation state is not a private owner-only file")
	}
	return file, nil
}

func (store *lifecycleOperationStore) ensureDirectory() error {
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		return fmt.Errorf("create lifecycle operation state directory: %w", err)
	}
	return store.inspectDirectory()
}

func (store *lifecycleOperationStore) inspectDirectory() error {
	return store.inspectDirectoryMode(true)
}

func (store *lifecycleOperationStore) inspectDirectoryMode(repair bool) error {
	info, err := os.Lstat(store.directory)
	if err != nil {
		return fmt.Errorf("inspect lifecycle operation state directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("lifecycle operation state directory is unsafe")
	}
	if info.Mode().Perm() != 0o700 {
		if !repair {
			return errors.New("lifecycle operation state directory is not private")
		}
		if err := os.Chmod(store.directory, 0o700); err != nil {
			return fmt.Errorf("make lifecycle operation state directory private: %w", err)
		}
	}
	return nil
}

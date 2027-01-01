package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const maxLifecycleJournalBytes = 64 * 1024

// MaxManagedCohortLifecycleBytes matches the native archive pair and cleanup
// budget. The larger envelope can carry a completed Resume with all custody.
const MaxManagedCohortLifecycleBytes = 1 << 20

// CodexTargets is immutable selection owned by the first lifecycle receipt,
// prelude or journal. Absence remains an accepted legacy choice forever.
type CodexTargets struct {
	Incarnation string              `json:"incarnation"`
	Revision    uint64              `json:"revision"`
	ThreadID    string              `json:"threadId"`
	Members     []CodexTargetMember `json:"members"`
}
type CodexTargetMember struct {
	Member           string  `json:"member"`
	OriginalThreadID *string `json:"originalThreadId"`
	ThreadID         *string `json:"threadId"`
}

func (targets CodexTargets) Validate(allowUnstarted bool) error {
	validThread := func(id string) bool { return id != "" && len(id) <= 512 && !strings.ContainsAny(id, "\x00\t\r\n ") }
	if !validLifecycleJournalID(targets.Incarnation) || targets.Revision == 0 || !validThread(targets.ThreadID) || targets.Members == nil {
		return errors.New("invalid captured Codex lifecycle identity")
	}
	originals, native := map[string]bool{}, map[string]bool{targets.ThreadID: true}
	prior := ""
	for _, m := range targets.Members {
		if !codexproviders.ValidID(m.Member) || m.Member == "lead" || m.Member <= prior {
			return errors.New("captured Codex members are not unique and sorted")
		}
		prior = m.Member
		if m.OriginalThreadID == nil || m.ThreadID == nil {
			if !allowUnstarted || m.OriginalThreadID != nil || m.ThreadID != nil {
				return errors.New("captured Codex member has no exact paired identity")
			}
			continue
		}
		if !validThread(*m.OriginalThreadID) || !validThread(*m.ThreadID) || originals[*m.OriginalThreadID] || native[*m.ThreadID] {
			return errors.New("duplicate or invalid captured Codex member identity")
		}
		originals[*m.OriginalThreadID], native[*m.ThreadID] = true, true
	}
	data, err := json.Marshal(targets)
	if err != nil || len(data) > maxLifecycleJournalBytes {
		return errors.New("captured Codex targets exceed 64 KiB")
	}
	return nil
}
func (targets *CodexTargets) Clone() *CodexTargets {
	if targets == nil {
		return nil
	}
	copy := *targets
	if targets.Members != nil {
		copy.Members = make([]CodexTargetMember, len(targets.Members))
	}
	for i, m := range targets.Members {
		copy.Members[i] = m
		if m.OriginalThreadID != nil {
			value := *m.OriginalThreadID
			copy.Members[i].OriginalThreadID = &value
		}
		if m.ThreadID != nil {
			value := *m.ThreadID
			copy.Members[i].ThreadID = &value
		}
	}
	return &copy
}
func SameCodexTargets(a, b *CodexTargets) bool { return reflect.DeepEqual(a, b) }
func DecodeCodexTargets(data []byte) (CodexTargets, error) {
	var result CodexTargets
	if len(data) == 0 || len(data) > maxLifecycleJournalBytes || !utf8.Valid(data) {
		return result, errors.New("invalid captured Codex target bytes")
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	scan.UseNumber()
	if err := checkBackendJSONValue(scan, 0, true); err != nil {
		return result, err
	}
	if _, err := scan.Token(); !errors.Is(err, io.EOF) {
		return result, errors.New("trailing captured Codex targets")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return result, err
	}
	if len(fields) != 4 || len(fields["incarnation"]) == 0 || len(fields["revision"]) == 0 || len(fields["threadId"]) == 0 || len(fields["members"]) == 0 {
		return result, errors.New("incomplete captured Codex targets")
	}
	type plain CodexTargets
	var decoded plain
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return result, err
	}
	var members []map[string]json.RawMessage
	if err := json.Unmarshal(fields["members"], &members); err != nil {
		return result, err
	}
	if members == nil {
		return result, errors.New("captured Codex members must be explicit")
	}
	for _, m := range members {
		if len(m) != 3 || len(m["member"]) == 0 || len(m["originalThreadId"]) == 0 || len(m["threadId"]) == 0 {
			return result, errors.New("incomplete captured Codex member")
		}
	}
	result = CodexTargets(decoded)
	return result, result.Validate(true)
}
func (targets *CodexTargets) UnmarshalJSON(data []byte) error {
	value, err := DecodeCodexTargets(data)
	if err != nil {
		return err
	}
	*targets = value
	return nil
}

// Decode only the existing top-level capture with its nullable deletion tuple.
// Other fields retain the ordinary backend reader's recursive null refusal.
func decodeLifecycleObject(data []byte, maximum int) (map[string]json.RawMessage, *CodexTargets, error) {
	fields, err := readLifecycleObject(data, maximum)
	if err != nil {
		return nil, nil, err
	}
	targets, err := validateLifecycleFields(fields)
	return fields, targets, err
}

func readLifecycleObject(data []byte, maximum int) (map[string]json.RawMessage, error) {
	if len(data) == 0 || len(data) > maximum || !utf8.Valid(data) {
		return nil, errors.New("invalid lifecycle record size or encoding")
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	scan.UseNumber()
	if err := checkBackendJSONValue(scan, 0, true); err != nil {
		return nil, err
	}
	if _, err := scan.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing lifecycle JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, errors.New("lifecycle record must be one object")
	}
	return fields, nil
}

// readLargeManagedLifecycleObject projects the managed envelope only. The
// owning command still validates native proofs before using the retained record.
func readLargeManagedLifecycleObject(data []byte, operation string) (map[string]json.RawMessage, error) {
	fields, err := readLifecycleObject(data, MaxManagedCohortLifecycleBytes)
	if err != nil {
		return nil, err
	}
	invalid := errors.New("oversize lifecycle record has no matching managed cohort")
	if fields["pi"] != nil || fields["codex_targets"] != nil {
		return nil, invalid
	}
	var envelope struct {
		Schema                          int
		Workspace, Slug, Mode, Tracking string
		OperationID                     string `json:"operation_id"`
		ArchiveOperation                string `json:"snajpagent_archive_operation"`
		Snajpagent                      struct {
			Schema      int
			OperationID string `json:"operation_id"`
			Sample      struct {
				Target struct {
					Session struct{ Workspace, Slug string }
				}
			}
			Cohort *struct {
				Members []json.RawMessage
				RoomIRC json.RawMessage `json:"room_irc"`
			}
			CompletedResume json.RawMessage `json:"completed_resume"`
		}
	}
	if json.Unmarshal(data, &envelope) != nil || !validLifecycleJournalID(envelope.OperationID) ||
		envelope.Workspace == "" || !ValidSlug(envelope.Slug) {
		return nil, invalid
	}
	record := envelope.Snajpagent
	expectedOperation := envelope.OperationID
	switch operation {
	case "archive":
		if envelope.Schema != 6 || envelope.Mode != "archived" || string(fields["retained_thread_id"]) != "null" {
			return nil, invalid
		}
	case "delete":
		if envelope.Schema != 3 || (envelope.Tracking != "work" && envelope.Tracking != "archive") {
			return nil, invalid
		}
		if envelope.Tracking == "archive" {
			expectedOperation = envelope.ArchiveOperation
			if !validLifecycleJournalID(expectedOperation) {
				return nil, invalid
			}
		} else if envelope.ArchiveOperation != "" {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	if record.OperationID != expectedOperation || record.Cohort == nil || len(record.Cohort.Members) == 0 ||
		record.Sample.Target.Session.Workspace != envelope.Workspace || record.Sample.Target.Session.Slug != envelope.Slug {
		return nil, invalid
	}
	switch record.Schema {
	case 4:
		if record.CompletedResume != nil {
			return nil, invalid
		}
	case 5:
		var completed struct {
			Phase   string
			Members []json.RawMessage
			Request struct {
				Cohort *struct{ Members []json.RawMessage }
			}
		}
		if json.Unmarshal(record.CompletedResume, &completed) != nil || completed.Phase != "ready" ||
			completed.Request.Cohort == nil || len(completed.Members) == 0 ||
			len(completed.Request.Cohort.Members) != len(completed.Members) {
			return nil, invalid
		}
		// A live Full room can append workers after Resume. The current
		// archive seal must retain the resumed workers in order.
		if record.Cohort.RoomIRC != nil && len(completed.Members) != len(record.Cohort.Members) {
			if len(completed.Members) > len(record.Cohort.Members) {
				return nil, invalid
			}
			for i, raw := range completed.Members {
				var ready struct{ Worker struct{ Member string } }
				var seal struct {
					Worker struct{ Worker struct{ Member string } }
				}
				if json.Unmarshal(raw, &ready) != nil || json.Unmarshal(record.Cohort.Members[i], &seal) != nil ||
					ready.Worker.Member == "" || ready.Worker.Member != seal.Worker.Worker.Member {
					return nil, invalid
				}
			}
		}
	default:
		return nil, invalid
	}
	return fields, nil
}

// ValidateLargeManagedArchive checks the expanded managed envelope. The
// caller binds it to the inventory location and validates terminal evidence.
func ValidateLargeManagedArchive(data []byte) error {
	fields, err := readLargeManagedLifecycleObject(data, "archive")
	if err != nil {
		return err
	}
	// The qualifying managed envelope records the absent Codex root as null.
	delete(fields, "retained_thread_id")
	if _, err := validateLifecycleFields(fields); err != nil {
		return err
	}
	_, err = managedDrainEvidence(fields["snajpagent"])
	return err
}

func validateLifecycleFields(fields map[string]json.RawMessage) (*CodexTargets, error) {
	var targets *CodexTargets
	for name, raw := range fields {
		if name == "codex_targets" {
			value, err := DecodeCodexTargets(raw)
			if err != nil {
				return nil, err
			}
			targets = &value
			continue
		}
		if err := checkBackendJSON(json.NewDecoder(bytes.NewReader(raw)), 0); err != nil {
			return nil, err
		}
	}
	if _, pi := fields["pi"]; pi && targets != nil {
		return nil, errors.New("Pi lifecycle cannot carry Codex targets")
	}
	return targets, nil
}

type LifecycleCommandInput struct {
	OperationID string        `json:"operation_id"`
	Targets     *CodexTargets `json:"codex_targets,omitempty"`
}

// This projection supplies expected data only. Command owners separately prove
// operation, phase, package, locks and deletion eligibility before any effects.
func DecodeLifecycleCommandInput(data []byte) (LifecycleCommandInput, error) {
	fields, targets, err := decodeLifecycleObject(data, maxLifecycleJournalBytes)
	if err != nil {
		return LifecycleCommandInput{}, err
	}
	for name := range fields {
		if name != "operation_id" && name != "codex_targets" {
			return LifecycleCommandInput{}, errors.New("unknown lifecycle command field")
		}
	}
	var operationID string
	if err := json.Unmarshal(fields["operation_id"], &operationID); err != nil || !validLifecycleJournalID(operationID) {
		return LifecycleCommandInput{}, errors.New("lifecycle command operation identity is missing")
	}
	return LifecycleCommandInput{OperationID: operationID, Targets: targets}, nil
}

// ValidateDeletionJournalTargets checks only the existing envelope/capture.
// The deletion owner must still validate its complete journal, authority,
// phase, original root and unstarted eligibility from these same bytes.
func ValidateDeletionJournalTargets(data []byte) (*CodexTargets, error) {
	_, targets, err := decodeLifecycleObject(data, maxLifecycleJournalBytes)
	return targets, err
}

type LifecycleProgress struct {
	CodexTargets           *CodexTargets        `json:"-"`
	ServicePrelude         bool                 `json:"-"`
	ServicePreludeEvidence string               `json:"-"`
	Operation              string               `json:"operation"`
	Phase                  string               `json:"phase"`
	Mode                   string               `json:"mode,omitempty"`
	Force                  bool                 `json:"force,omitempty"`
	JournalID              string               `json:"journalId,omitempty"`
	Evidence               string               `json:"-"`
	RetainedThreadID       *string              `json:"-"`
	RootRecorded           bool                 `json:"-"`
	ManagedDrain           bool                 `json:"-"`
	ManagedRevive          *ManagedReviveOrigin `json:"-"`
	UpdatedAt              time.Time            `json:"updatedAt"`
}

type ManagedReviveOrigin struct {
	ArchiveOperation, ArchiveSHA256                   string
	PlanSHA256, TargetStateSHA256, TargetPortalSHA256 string
	OriginalStateSHA256, OriginalPortalSHA256         string
}

// PendingLifecycles discovers lifecycle journals, including deletions whose
// tracked session directory has already moved to private recovery storage.
func PendingLifecycles(workspace string) (map[string]LifecycleProgress, error) {
	root := filepath.Join(workspace, "worktrees", ".locks")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]LifecycleProgress{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect lifecycle journal directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("lifecycle journal directory is unsafe")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read lifecycle journal directory: %w", err)
	}
	candidates := make(map[string]struct{})
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), serviceCleanupSuffix) {
			slug := strings.TrimSuffix(entry.Name(), serviceCleanupSuffix)
			if ValidSlug(slug) {
				candidates[slug] = struct{}{}
			}
		}
		for _, journal := range LifecycleJournals() {
			suffix := "." + journal.Name + ".json"
			if strings.HasSuffix(entry.Name(), suffix) {
				slug := strings.TrimSuffix(entry.Name(), suffix)
				if ValidSlug(slug) {
					candidates[slug] = struct{}{}
				}
			}
		}
	}
	result := make(map[string]LifecycleProgress, len(candidates))
	for slug := range candidates {
		progress, progressErr := PendingLifecycleProgress(workspace, slug)
		if progressErr != nil {
			return nil, progressErr
		}
		if progress != nil {
			result[slug] = *progress
		}
	}
	return result, nil
}

var lifecyclePhases = map[string]map[string]struct{}{
	"archive": phaseSet(
		"prepared", "quiesced", "clusters_released", "tracking_archived",
		"tracking_committed", "tracking_saved", "thread_retired", "runtime_retired", "archived",
	),
	"delete": phaseSet(
		"prepared", "validated", "thread_retiring", "thread_retired",
		"clusters_released", "worktrees_removed", "runtime_retired",
		"tracking_preserved", "tracking_committed", "removed",
	),
	"revive": phaseSet(
		"prepared", "tracking_restored", "tracking_committed", "tracking_saved", "runtime_starting",
		"runtime_started", "revived",
	),
}

// ValidLifecyclePhase exposes the existing journal vocabulary to read-only
// projections without duplicating or extending lifecycle command mappings.
func ValidLifecyclePhase(operation, phase string) bool {
	_, ok := lifecyclePhases[operation][phase]
	return ok
}

func phaseSet(values ...string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

// PendingLifecycle returns the high-level operation that owns a session slug.
// Unsafe or conflicting journal state is reported as an error so browser
// mutations fail closed until the matching CLI operation repairs it.
func PendingLifecycle(workspace, slug string) (string, error) {
	if !ValidSlug(slug) {
		return "", errors.New("invalid session slug")
	}
	root := filepath.Join(workspace, "worktrees", ".locks")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect lifecycle journal directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("lifecycle journal directory is unsafe")
	}

	operation := ""
	for _, journal := range LifecycleJournals() {
		path := filepath.Join(root, slug+"."+journal.Name+".json")
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("inspect lifecycle journal: %w", err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || !ok ||
			stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o600 ||
			info.Size() > MaxManagedCohortLifecycleBytes {
			return "", fmt.Errorf("lifecycle journal is unsafe: %s", path)
		}
		if info.Size() > maxLifecycleJournalBytes {
			if _, found, err := readLifecycleProgressFile(path, slug, workspace, journal.Command, nil); err != nil {
				return "", err
			} else if !found {
				continue
			}
		}
		if operation != "" && operation != journal.Command {
			return "", fmt.Errorf("conflicting lifecycle journals reserve session %s", slug)
		}
		operation = journal.Command
	}
	prelude, err := readServiceCleanupProgress(workspace, slug)
	if err != nil {
		return "", err
	}
	if prelude != nil {
		if operation != "" {
			if _, err := PendingLifecycleProgress(workspace, slug); err != nil {
				return "", err
			}
		}
		if operation != "" && operation != prelude.Operation {
			return "", fmt.Errorf("conflicting lifecycle journals reserve session %s", slug)
		}
		operation = prelude.Operation
	}
	return operation, nil
}

// PendingLifecycleProgress reads the journal phase for presentation. The
// public command remains the recovery authority; this function never mutates
// or attempts to infer a completed transition.
func PendingLifecycleProgress(workspace, slug string) (*LifecycleProgress, error) {
	return pendingLifecycleProgress(workspace, slug, nil)
}

// ReadManagedDrainProgress returns the private managed record from the same
// validated observation that selected the sole local lifecycle operation.
func ReadManagedDrainProgress(workspace, slug string) (*LifecycleProgress, json.RawMessage, error) {
	var drain managedDrainRead
	progress, err := pendingLifecycleProgress(workspace, slug, &drain)
	if err != nil {
		return nil, nil, err
	}
	return progress, drain.record, nil
}

type managedDrainRead struct {
	record   json.RawMessage
	original any
	legacy   string
}

// MatchesLegacyDrainEvidence checks receipts saved before the first shutdown
// write reordered nested object keys. Recreate the original typed encoding
// only if it preserves every frozen field, including large integer values.
func MatchesLegacyDrainEvidence(workspace, slug string, progress LifecycleProgress, expected string, original any) bool {
	drain := managedDrainRead{original: original}
	current, err := pendingLifecycleProgress(workspace, slug, &drain)
	return err == nil && current != nil && current.ManagedDrain && current.Operation == progress.Operation &&
		current.JournalID == progress.JournalID && current.Evidence == progress.Evidence && expected != "" && drain.legacy == expected
}

func pendingLifecycleProgress(workspace, slug string, drain *managedDrainRead) (*LifecycleProgress, error) {
	if !ValidSlug(slug) {
		return nil, errors.New("invalid session slug")
	}
	root := filepath.Join(workspace, "worktrees", ".locks")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect lifecycle journal directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("lifecycle journal directory is unsafe")
	}

	var progress *LifecycleProgress
	for _, journal := range LifecycleJournals() {
		candidate, found, readErr := readLifecycleProgressFile(
			filepath.Join(root, slug+"."+journal.Name+".json"), slug, workspace, journal.Command, drain,
		)
		if readErr != nil {
			return nil, readErr
		}
		if !found {
			continue
		}
		if progress != nil {
			return nil, fmt.Errorf("conflicting lifecycle journals reserve session %s", slug)
		}
		progress = candidate
	}
	prelude, err := readServiceCleanupProgress(workspace, slug)
	if err != nil {
		return nil, err
	}
	return combineServiceCleanup(progress, prelude, slug)
}

func readLifecycleProgressFile(
	path, slug, workspace, operation string, drain *managedDrainRead,
) (*LifecycleProgress, bool, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open lifecycle journal progress: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("inspect open lifecycle journal progress: %w", err)
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	limit := maxLifecycleJournalBytes
	if operation == "archive" || operation == "delete" {
		limit = MaxManagedCohortLifecycleBytes
	}
	if !opened.Mode().IsRegular() || !ok || stat.Uid != uint32(os.Geteuid()) ||
		opened.Mode().Perm() != 0o600 || opened.Size() > int64(limit) {
		return nil, false, errors.New("open lifecycle journal progress is unsafe")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, false, fmt.Errorf("read lifecycle journal progress: %w", err)
	}
	if len(data) > limit {
		return nil, false, errors.New("lifecycle journal progress exceeds its size limit")
	}
	var fields map[string]json.RawMessage
	if len(data) <= maxLifecycleJournalBytes {
		fields, err = readLifecycleObject(data, maxLifecycleJournalBytes)
	} else {
		fields, err = readLargeManagedLifecycleObject(data, operation)
	}
	if err != nil {
		return nil, false, err
	}
	// Legacy progress explicitly records a threadless retained root as null.
	// This exception belongs only to progress, not command or deletion input.
	threadless := bytes.Equal(bytes.TrimSpace(fields["retained_thread_id"]), []byte("null"))
	if threadless {
		delete(fields, "retained_thread_id")
	}
	targets, err := validateLifecycleFields(fields)
	if err != nil {
		return nil, false, err
	}
	var payload struct {
		Schema      int    `json:"schema"`
		Slug        string `json:"slug"`
		Workspace   string `json:"workspace"`
		Phase       string `json:"phase"`
		Mode        string `json:"mode"`
		Force       *bool  `json:"force"`
		OperationID string `json:"operation_id"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, false, fmt.Errorf("decode lifecycle journal progress: %w", err)
	}
	if payload.Slug != slug || payload.Workspace != workspace {
		return nil, false, errors.New("lifecycle journal progress has the wrong session identity")
	}
	if _, ok := lifecyclePhases[operation][payload.Phase]; !ok {
		return nil, false, fmt.Errorf("lifecycle journal has an invalid %s phase", operation)
	}
	if operation == "archive" && payload.Mode != "complete" && payload.Mode != "abandoned" && payload.Mode != "archived" {
		return nil, false, errors.New("archive journal progress has an invalid mode")
	}
	if operation == "delete" && payload.Force == nil {
		return nil, false, errors.New("delete journal progress has no force setting")
	}
	if !validLifecycleJournalID(payload.OperationID) {
		return nil, false, errors.New("lifecycle journal has an invalid operation identity")
	}
	var managedRevive *ManagedReviveOrigin
	if operation == "revive" && payload.Schema == 7 {
		var origin ManagedReviveOrigin
		var local bool
		var lifecycle string
		if targets != nil || fields["pi"] != nil || !threadless ||
			json.Unmarshal(fields["lifecycle"], &lifecycle) != nil || lifecycle != "archived" ||
			json.Unmarshal(fields["archive_operation_id"], &origin.ArchiveOperation) != nil ||
			json.Unmarshal(fields["snajpagent_archive_sha256"], &origin.ArchiveSHA256) != nil ||
			json.Unmarshal(fields["snajpagent_tracking_local"], &local) != nil ||
			json.Unmarshal(fields["plan_sha256"], &origin.PlanSHA256) != nil ||
			json.Unmarshal(fields["target_state_sha256"], &origin.TargetStateSHA256) != nil ||
			json.Unmarshal(fields["target_portal_sha256"], &origin.TargetPortalSHA256) != nil ||
			!validLifecycleJournalID(origin.ArchiveOperation) || !validLifecycleJournalID(origin.ArchiveSHA256) ||
			!validLifecycleJournalID(origin.PlanSHA256) || !validLifecycleJournalID(origin.TargetStateSHA256) ||
			!validLifecycleJournalID(origin.TargetPortalSHA256) ||
			(local && payload.Phase == "tracking_committed") || (!local && payload.Phase == "tracking_saved") {
			return nil, false, errors.New("managed revive journal has an invalid archived owner")
		}
		for key, value := range map[string]*string{
			"state_sha256": &origin.OriginalStateSHA256, "portal_sha256": &origin.OriginalPortalSHA256,
		} {
			if raw, present := fields[key]; present && (json.Unmarshal(raw, value) != nil || !validLifecycleJournalID(*value)) {
				return nil, false, errors.New("managed revive journal has invalid original tracking")
			}
		}
		managedRevive = &origin
	} else if fields["snajpagent_archive_sha256"] != nil || fields["snajpagent_tracking_local"] != nil {
		return nil, false, errors.New("unexpected managed revive journal fields")
	}
	force := false
	if payload.Force != nil {
		force = *payload.Force
	}
	// The command owns full journal validation and tracking projections. The
	// portal binds retries to immutable journal bytes, excluding progress and
	// the documented deletion force/inventory updates.
	var immutable map[string]any
	if err := json.Unmarshal(data, &immutable); err != nil {
		return nil, false, err
	}
	if targets != nil {
		if err := targets.Validate(operation == "delete"); err != nil {
			return nil, false, err
		}
		immutable["codex_targets"] = targets
	}
	delete(immutable, "phase")
	record := fields["snajpagent"]
	managedDrain := record != nil && (operation == "archive" && payload.Schema == 6 || operation == "delete" && payload.Schema == 3)
	if managedDrain {
		if drain != nil {
			drain.record = record
		}
		evidence, err := managedDrainEvidence(record)
		if err != nil {
			return nil, false, err
		}
		// The CLI initially stores a typed record. Later Go writes use maps.
		// Sort nested object keys too, without rounding inode or sequence IDs.
		canonical, err := canonicalDrainJSON(evidence)
		if err != nil {
			return nil, false, err
		}
		immutable["snajpagent"] = canonical
	}
	if pi, ok := immutable["pi"].(map[string]any); ok {
		encoded, _ := json.Marshal(pi)
		if err := validatePiLifecycleField(encoded, workspace, slug); err != nil {
			return nil, false, err
		}
		delete(pi, "terminal")
	}
	if operation == "delete" {
		for _, key := range []string{"state", "force", "git_tracked", "worktrees", "worktrees_sealed"} {
			delete(immutable, key)
		}
	}
	encoded, err := json.Marshal(immutable)
	if err != nil {
		return nil, false, err
	}
	if managedDrain && drain != nil && drain.original != nil {
		if err := json.Unmarshal(record, drain.original); err != nil {
			return nil, false, err
		}
		original, err := json.Marshal(drain.original)
		if err != nil {
			return nil, false, err
		}
		frozen, err := managedDrainEvidence(original)
		if err != nil {
			return nil, false, err
		}
		ordered, err := canonicalDrainJSON(frozen)
		if err != nil || !bytes.Equal(ordered, immutable["snajpagent"].(json.RawMessage)) {
			return nil, false, errors.New("managed drain original record changed")
		}
		immutable["snajpagent"] = frozen
		legacy, err := json.Marshal(immutable)
		if err != nil {
			return nil, false, err
		}
		drain.legacy = fmt.Sprintf("%x", sha256.Sum256(legacy))
	}
	var retained *string
	root, rootRecorded := immutable["retained_thread_id"]
	if rootRecorded && root != nil {
		value, ok := root.(string)
		if !ok || value == "" {
			return nil, false, errors.New("lifecycle journal has an invalid retained root")
		}
		retained = &value
	}
	return &LifecycleProgress{
		CodexTargets: targets, Operation: operation, Phase: payload.Phase, Mode: payload.Mode,
		Force: force, JournalID: payload.OperationID, UpdatedAt: opened.ModTime(),
		Evidence: fmt.Sprintf("%x", sha256.Sum256(encoded)), RetainedThreadID: retained, RootRecorded: rootRecorded,
		ManagedDrain: managedDrain, ManagedRevive: managedRevive,
	}, true, nil
}

func canonicalDrainJSON(data json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func managedDrainEvidence(data json.RawMessage) (json.RawMessage, error) {
	var record, request map[string]json.RawMessage
	if json.Unmarshal(data, &record) != nil || json.Unmarshal(record["prepare"], &request) != nil ||
		record["sample"] == nil || record["phase"] == nil || request["Generation"] == nil {
		return nil, errors.New("managed drain journal has no frozen request")
	}
	delete(record, "phase")
	delete(record, "receipt")
	delete(record, "drained")
	delete(request, "Generation")
	if record["cohort"] != nil {
		var schema int
		completed := bytes.TrimSpace(record["completed_resume"])
		if json.Unmarshal(record["schema"], &schema) != nil ||
			!(schema == 4 && len(completed) == 0 || schema == 5 && len(completed) > 0 && completed[0] == '{') {
			return nil, errors.New("managed drain journal has an unsupported cohort")
		}
		// Freeze only shutdown progress. The previous Resume stays in the
		// retry evidence in full, with its owner and all member custody.
		if err := freezeManagedDrainCohort(record); err != nil {
			return nil, err
		}
		delete(request, "Watermark")
	}
	prepare, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	record["prepare"] = prepare
	return json.Marshal(record)
}

func freezeManagedDrainCohort(record map[string]json.RawMessage) error {
	var cohort map[string]json.RawMessage
	var members []map[string]json.RawMessage
	if json.Unmarshal(record["cohort"], &cohort) != nil || json.Unmarshal(cohort["members"], &members) != nil || len(members) == 0 {
		return errors.New("managed drain journal has no frozen cohort")
	}
	for _, member := range members {
		var request map[string]json.RawMessage
		if json.Unmarshal(member["prepare"], &request) != nil || request["RequestID"] == nil || request["Owner"] == nil {
			return errors.New("managed drain journal has no frozen member request")
		}
		delete(request, "Generation")
		delete(request, "Watermark")
		delete(member, "receipt")
		prepare, err := json.Marshal(request)
		if err != nil {
			return err
		}
		member["prepare"] = prepare
	}
	frozen, err := json.Marshal(members)
	if err != nil {
		return err
	}
	cohort["members"] = frozen
	delete(cohort, "final")
	record["cohort"], err = json.Marshal(cohort)
	return err
}

func validLifecycleJournalID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			if character < 'a' || character > 'f' {
				return false
			}
		}
	}
	return true
}

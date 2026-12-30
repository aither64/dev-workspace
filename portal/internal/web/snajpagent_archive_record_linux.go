//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

var (
	snajpagentArchiveRequestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	archiveCodexThreadID       = regexp.MustCompile(`^[0-9A-Za-z-]+$`)
	archiveRepositoryName      = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]*$`)
	archiveRepositoryHead      = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// SnajpagentArchiveRecord is the backend-owned portion of the ordinary
// lifecycle journal and its recovery copy. It is not a second registry.
type SnajpagentArchiveRecord struct {
	Schema          int                                 `json:"schema"`
	Phase           string                              `json:"phase"`
	OperationID     string                              `json:"operation_id"`
	Sample          SnajpagentArchiveSample             `json:"sample"`
	Request         sessionview.PrepareShutdownRequest  `json:"prepare"`
	Receipt         *sessionview.PrepareShutdownReceipt `json:"receipt,omitempty"`
	Drained         *sessionlifecycle.StopTarget        `json:"drained,omitempty"`
	Cohort          *SnajpagentArchiveCohort            `json:"cohort,omitempty"`
	CompletedResume *sessionlaunch.ManagedResumeRecord  `json:"completed_resume,omitempty"`
}

// A selectable Solo can refuse to certify subscription coverage even
// when idle. Keep that refusal as evidence, never as a resume proof.
func (r SnajpagentArchiveRecord) subscriptionRefused() bool {
	return r.Cohort == nil && !r.Sample.NativeDirect && r.Receipt != nil &&
		r.Receipt.Status == sessionview.Rejected && r.Receipt.ScopedFor(r.Request) &&
		r.Receipt.Detail == "subscription credential protection is unavailable"
}

// CanDrainSolo limits shutdown without a resume proof to Archive.
func (r SnajpagentArchiveRecord) CanDrainSolo(operation string) bool {
	return r.Cohort == nil && (r.Phase == "prepared" ||
		operation == "archive" && r.Phase == "rejected" && r.subscriptionRefused())
}

func (r SnajpagentArchiveRecord) nativeTeamFallback() bool {
	return r.Cohort != nil && r.Cohort.NativeTeamFallback
}

func (r SnajpagentArchiveRecord) providerIdentity() snajpagentCreationIdentity {
	if r.Cohort != nil {
		return r.Cohort.providerIdentity()
	}
	return snajpagentCreationIdentity{NativeDirect: r.Sample.NativeDirect, PrimaryDaybreak: r.Sample.PrimaryDaybreak}
}

func (r SnajpagentArchiveRecord) nativeDirect() bool {
	return r.providerIdentity().NativeDirect
}

func (r SnajpagentArchiveRecord) authBound() bool {
	return r.providerIdentity().authBound()
}

func (r SnajpagentArchiveRecord) matchesProvider(worker supervisor.WorkerRequest) bool {
	return r.providerIdentity().matchesProvider(worker)
}

func (r SnajpagentArchiveRecord) matchesReceiptProvider(identity snajpagentCreationIdentity) bool {
	frozen := r.providerIdentity()
	return frozen.NativeTeamFallback == identity.NativeTeamFallback && frozen.NativeDirect == identity.NativeDirect &&
		frozen.PrimaryDaybreak == identity.PrimaryDaybreak
}

func optionalArchiveProviderFlags(fields map[string]json.RawMessage) bool {
	for field, value := range fields {
		canonical := strings.ToLower(field)
		if (canonical == "native_direct" || canonical == "primary_daybreak") && (field != canonical || string(value) != "true") {
			return false
		}
	}
	return true
}

// Decode both the terminal and in-progress archive records with the same
// true-only provider flags. Explicit false cannot stand in for old omission.
func (r *SnajpagentArchiveRecord) UnmarshalJSON(data []byte) error {
	type record SnajpagentArchiveRecord
	var next record
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&next); err != nil {
		return err
	}
	var flags struct {
		Sample map[string]json.RawMessage `json:"sample"`
		Cohort map[string]json.RawMessage `json:"cohort"`
	}
	if err := json.Unmarshal(data, &flags); err != nil || !optionalArchiveProviderFlags(flags.Sample) ||
		!optionalArchiveProviderFlags(flags.Cohort) {
		return sessionlifecycle.ErrHeld
	}
	*r = SnajpagentArchiveRecord(next)
	return nil
}

// Valid requires the exact lifecycle scope and every projected stopped key.
func (r SnajpagentArchiveRecord) Valid(operation, workspace, slug string) bool {
	journal := r.LeadCut().Journal
	communication, composer := r.Sample.CommunicationSHA256, r.Sample.ComposerSHA256
	validSchema := r.Schema == 1 && communication == "" && composer == "" ||
		r.Schema == 2 && messageDigestPattern.MatchString(communication) && composer == "" ||
		r.Schema == 3 && messageDigestPattern.MatchString(composer) && (communication == "" || messageDigestPattern.MatchString(communication)) ||
		(r.Schema == 4 || r.Schema == 5) && (communication == "" || messageDigestPattern.MatchString(communication)) &&
			(composer == "" || messageDigestPattern.MatchString(composer))
	if !validSchema || r.OperationID != operation || !snajpagentArchiveRequestID.MatchString(r.Request.RequestID) ||
		r.Sample.Target.Session.Workspace != workspace || r.Sample.Target.Session.Slug != slug ||
		!messageDigestPattern.MatchString(r.Sample.Target.Session.Incarnation) ||
		!messageDigestPattern.MatchString(r.Sample.Target.BindingDigest) ||
		!messageDigestPattern.MatchString(r.Sample.LeadIncarnation) ||
		!messageDigestPattern.MatchString(r.Sample.ReadySHA256) ||
		!messageDigestPattern.MatchString(r.Sample.ReceiptID) || !messageDigestPattern.MatchString(r.Sample.ReceiptSHA256) ||
		!snajpagentArchiveRequestID.MatchString(r.Sample.InitialRequestID) || r.Sample.InitialSequence == 0 ||
		r.Sample.InitialSequence > journal.Sequence || r.Sample.InitialRequestID == r.Request.RequestID ||
		r.Request.Owner != (sessionview.Identity{SessionID: r.Sample.Owner.SessionID, InstanceID: r.Sample.Owner.InstanceID}) ||
		r.Request.Watermark != (sessionview.DirectWatermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256}) ||
		journal.Owner != r.Sample.Owner || journal.Directory.Inode == 0 || journal.Journal.Inode == 0 || journal.Lock.Inode == 0 ||
		journal.Directory == journal.Journal || journal.Directory == journal.Lock || journal.Journal == journal.Lock ||
		r.Sample.ControlGroup != r.Sample.Target.Invocation.ControlGroup {
		return false
	}
	if (r.Schema == 5) != (r.CompletedResume != nil) || r.Schema == 4 && r.Cohort == nil {
		return false
	}
	if r.Sample.PrimaryDaybreak && !r.Sample.NativeDirect || r.Cohort != nil && r.Sample.NativeDirect {
		return false
	}
	if r.Receipt != nil && r.Receipt.Status == sessionview.Prepared &&
		(r.Receipt.Proof.InitialSequence != r.Sample.InitialSequence || r.Receipt.Proof.InitialRequestID != r.Sample.InitialRequestID) {
		return false
	}
	if r.Sample.NativeDirect && r.Receipt != nil && r.Receipt.Status == sessionview.Prepared &&
		r.Receipt.Proof.DirectCovered != (r.Receipt.Proof.AuthRevision != "") {
		return false
	}
	if prior := r.CompletedResume; prior != nil {
		if !prior.Complete() || prior.Request.Archive != nil && (!prior.Request.Archive.Valid() ||
			prior.Request.Archive.ArchiveOperation == operation || prior.Request.Cold != nil) ||
			prior.Request.Cold != nil && (!prior.Request.Cold.Valid() ||
				prior.Request.Cold.OperationID != prior.Request.OperationID || prior.Request.Cold.OperationID == operation) ||
			prior.Host == nil || prior.Running == nil || prior.Owner == nil || prior.Worker == nil || prior.Supervisor == nil ||
			*prior.Owner != r.Sample.Owner || *prior.Worker != r.Sample.Worker.Worker ||
			*prior.Supervisor != r.Sample.Worker.Host || prior.Running.InvocationRef != r.Sample.Target.Invocation {
			return false
		}
	}
	if r.Cohort != nil {
		if (r.Schema != 4 && r.Schema != 5) || !r.Cohort.valid(r) {
			return false
		}
	} else if r.Sample.Target.BindingRevision != 3 {
		return false
	}
	worker := r.Sample.Worker
	host := worker.Host
	if !worker.Valid() || host.Descriptor.Workspace != workspace || host.Descriptor.Slug != slug ||
		host.Descriptor.Incarnation != r.Sample.Target.Session.Incarnation ||
		host.Descriptor.InstanceID != r.Sample.Target.Invocation.InstanceID ||
		host.Descriptor.RequestID != r.Sample.Target.Invocation.RequestID ||
		host.Digest != r.Sample.Target.Invocation.Digest || host.BootID != r.Sample.Target.Invocation.BootID ||
		host.InvocationID != r.Sample.Target.Invocation.InvocationID || host.ControlGroup != r.Sample.ControlGroup ||
		worker.Worker.Member != "lead" {
		return false
	}
	switch r.Phase {
	case "sampled", "quiescing":
		return (r.Phase == "sampled" || communication != "" || r.Cohort != nil) && r.Request.Generation == 0 && r.Receipt == nil && r.Drained == nil
	case "bound":
		return r.Request.Generation > 0 && r.Request.Generation <= math.MaxInt64 && r.Drained == nil &&
			(r.Receipt == nil || r.Cohort != nil && r.leadShutdownRecorded())
	case "prepared":
		return r.Request.Generation > 0 && r.leadShutdownRecorded() && r.Drained == nil
	case "draining":
		return r.Cohort != nil && r.Request.Generation > 0 && r.leadShutdownRecorded() && r.Drained == nil
	case "rejected":
		return r.Request.Generation > 0 && r.Receipt != nil && (r.Receipt.Status == sessionview.Rejected || r.Cohort != nil && r.Receipt.Status == sessionview.Prepared) &&
			r.Receipt.ScopedFor(r.Request) && r.Drained == nil
	case "drained":
		return r.Request.Generation > 0 && (r.leadShutdownRecorded() || r.subscriptionRefused()) && r.Drained != nil && *r.Drained == r.Sample.Target
	default:
		return false
	}
}

func readSnajpagentArchivedRecord(scope SnajpagentReceiptScope, operation string) (SnajpagentArchiveRecord, string, error) {
	var zero SnajpagentArchiveRecord
	if !scope.valid() || !messageDigestPattern.MatchString(operation) {
		return zero, "", sessionlifecycle.ErrHeld
	}
	archive := userstate.WorkspaceDirectory(scope.UserStateRoot, "archived-worktrees", scope.Workspace)
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "archived-worktrees",
		filepath.Base(archive), scope.Slug, operation)
	if err != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	defer directory.Close()
	file, err := openRetainedSnajpagentFile(directory, "lifecycle.json")
	if err != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	defer file.Close()
	data, err := readSnajpagentPrivateRecord(file, 1<<20)
	if err != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	return decodeSnajpagentArchivedRecord(data, scope.Workspace, scope.Slug, operation)
}

// ValidateSnajpagentArchivedRecord recognizes managed terminal evidence in the
// shared compatibility scan. The caller has already checked file ownership and
// supplies the workspace, slug and operation from the inventory location.
func ValidateSnajpagentArchivedRecord(data []byte, workspace, slug, operation string) error {
	_, _, err := decodeSnajpagentArchivedRecord(data, workspace, slug, operation)
	return err
}

func decodeSnajpagentArchivedRecord(data []byte, workspace, slug, operation string) (SnajpagentArchiveRecord, string, error) {
	var zero SnajpagentArchiveRecord
	if !json.Valid(data) || rejectDuplicateCreationJSONKeys(data) != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	fields, err := rawCreationObject(data)
	if err != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	required := map[string]bool{
		"schema": true, "slug": true, "workspace": true, "operation_id": true, "phase": true, "mode": true,
		"proven_heads": true, "finalized_at": true, "retained_thread_id": true, "target_tracking_sha256": true,
		"snajpagent": true,
	}
	for key := range fields {
		if !required[key] && key != "codex_targets" {
			return zero, "", sessionlifecycle.ErrHeld
		}
	}
	for key := range required {
		if _, present := fields[key]; !present {
			return zero, "", sessionlifecycle.ErrHeld
		}
	}
	var identity struct {
		Schema       int                   `json:"schema"`
		Slug         string                `json:"slug"`
		Workspace    string                `json:"workspace"`
		OperationID  string                `json:"operation_id"`
		Phase        string                `json:"phase"`
		Mode         string                `json:"mode"`
		FinalizedAt  string                `json:"finalized_at"`
		Tracking     string                `json:"target_tracking_sha256"`
		Thread       *string               `json:"retained_thread_id"`
		ProvenHeads  map[string]string     `json:"proven_heads"`
		CodexTargets *session.CodexTargets `json:"codex_targets"`
	}
	if json.Unmarshal(data, &identity) != nil || identity.Schema != 6 || identity.Slug != slug ||
		identity.Workspace != workspace || identity.OperationID != operation || identity.Phase != "archived" ||
		identity.Mode != "archived" || !messageDigestPattern.MatchString(identity.Tracking) ||
		identity.Thread != nil && !archiveCodexThreadID.MatchString(*identity.Thread) ||
		identity.ProvenHeads == nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	if _, captured := fields["codex_targets"]; captured &&
		(identity.Thread == nil || identity.CodexTargets == nil || identity.CodexTargets.Validate(false) != nil) {
		return zero, "", sessionlifecycle.ErrHeld
	}
	for name, head := range identity.ProvenHeads {
		if !archiveRepositoryName.MatchString(name) || !archiveRepositoryHead.MatchString(head) {
			return zero, "", sessionlifecycle.ErrHeld
		}
	}
	if _, err := time.Parse(time.RFC3339, identity.FinalizedAt); err != nil {
		return zero, "", sessionlifecycle.ErrHeld
	}
	decoder := json.NewDecoder(bytes.NewReader(fields["snajpagent"]))
	decoder.DisallowUnknownFields()
	var record SnajpagentArchiveRecord
	if decoder.Decode(&record) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) ||
		record.Phase != "drained" || !record.Valid(operation, workspace, slug) {
		return zero, "", sessionlifecycle.ErrHeld
	}
	return record, identity.FinalizedAt, nil
}

func matchesSnajpagentArchivedTracking(summary *session.Summary, receipt snajpagentCreationReceipt, operation string) bool {
	forkedFrom, goalSHA, initialSent := "", planDigest(receipt.Request.InitialInput.Text), true
	if source := receipt.retainedForkSource(); source != "" {
		forkedFrom, goalSHA, initialSent = source, "", false
	}
	return summary != nil && summary.Archived && summary.Terminal && summary.Root == "archive" &&
		summary.Workspace == receipt.Workspace && summary.Lifecycle == "archived" && summary.Schema == 8 &&
		summary.ArchiveOperationID == operation && summary.ForkedFrom == forkedFrom &&
		summary.Sensitive == receipt.Request.Sensitive && summary.Backend != nil &&
		summary.Backend.Kind == snajpagentNewBackend && summary.Backend.Contract == 1 &&
		summary.Backend.SessionIncarnation == receipt.Snajpagent.SessionIncarnation &&
		summary.Creation.State == "ready" && summary.Creation.GoalSHA256 == goalSHA && summary.Creation.InitialGoalSent == initialSent
}

type snajpagentArchivedHistory struct {
	audience         snajpagentHistoryAudience
	record           SnajpagentArchiveRecord
	tracking         session.Summary
	runtimeLock      *os.File
	unlock           func()
	recheck          func(context.Context) error
	authorityLost    bool
	leadContinuity   sessionlaunch.WriterContinuity
	leadFork         *history.ForkPageOrigin
	memberContinuity func(context.Context, string) (sessionlaunch.WriterContinuity, error)
}

func (a *snajpagentArchivedHistory) release() {
	if a.runtimeLock != nil {
		_ = a.runtimeLock.Close()
	}
	if a.unlock != nil {
		a.unlock()
	}
}

func (s *Server) openSnajpagentArchivedHistory(ctx context.Context, scope SnajpagentReceiptScope) (result *snajpagentArchivedHistory, err error) {
	if !scope.valid() || s.config.TransitionLock == "" {
		return nil, sessionlaunch.ErrHeld
	}
	admissionCtx, stopWaiting := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stopWaiting()
	transition, unlock, err := s.acquireTransitionContext(admissionCtx, unix.LOCK_SH)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errSnajpagentHistoryBusy
		}
		return nil, sessionlaunch.ErrHeld
	}
	keepTransition := false
	defer func() {
		if !keepTransition {
			unlock()
		}
	}()
	checkAuthority := func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
	}
	if err := checkAuthority(ctx); err != nil {
		return nil, err
	}
	lock, err := session.LockExistingRuntimeSharedContext(admissionCtx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errSnajpagentHistoryBusy
		}
		return nil, sessionlaunch.ErrHeld
	}
	archived, err := s.openSnajpagentArchivedHistoryLocked(ctx, scope, transition, lock, checkAuthority)
	if err != nil {
		return nil, err
	}
	closeLock := archived.unlock
	archived.unlock = func() { closeLock(); unlock() }
	keepTransition = true
	return archived, nil
}

// The locked opener borrows transition and takes custody of lock, even on refusal.
func (s *Server) openSnajpagentArchivedHistoryLocked(ctx context.Context, scope SnajpagentReceiptScope,
	transition *os.File, lock *session.RuntimeLock, checkAuthority func(context.Context) error,
) (result *snajpagentArchivedHistory, err error) {
	defer func() {
		if result == nil {
			_ = lock.Close()
		}
	}()
	lockFile, err := lock.DuplicateForChild()
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	defer func() {
		if result == nil {
			_ = lockFile.Close()
		}
	}()
	currentLock := filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")
	if !sameSnajpagentHistoryLock(lockFile, currentLock) {
		return nil, sessionlaunch.ErrHeld
	}

	readScope := func(ctx context.Context) (*session.Summary, SnajpagentArchiveRecord, string, error) {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(lockFile, currentLock) {
			return nil, SnajpagentArchiveRecord{}, "", sessionlaunch.ErrHeld
		}
		if err := checkAuthority(ctx); err != nil {
			return nil, SnajpagentArchiveRecord{}, "", err
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return nil, SnajpagentArchiveRecord{}, "", sessionlaunch.ErrHeld
		}
		tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
		if err != nil || tracking.Backend == nil || tracking.ArchiveOperationID == "" {
			return nil, SnajpagentArchiveRecord{}, "", sessionlaunch.ErrHeld
		}
		record, finalizedAt, err := readSnajpagentArchivedRecord(scope, tracking.ArchiveOperationID)
		if err != nil || finalizedAt != tracking.FinalizedAt || record.Sample.Target.Session.Incarnation != tracking.Backend.SessionIncarnation {
			return nil, SnajpagentArchiveRecord{}, "", sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil {
			return nil, SnajpagentArchiveRecord{}, "", sessionlaunch.ErrHeld
		}
		return tracking, record, epoch, nil
	}
	tracking, record, epoch, err := readScope(ctx)
	if err != nil {
		return nil, err
	}
	archived := &snajpagentArchivedHistory{record: record, tracking: *tracking, runtimeLock: lockFile,
		unlock: func() { _ = lock.Close() }}
	checkFrozen := func(ctx context.Context) error {
		current, currentRecord, currentEpoch, err := readScope(ctx)
		if err != nil {
			archived.authorityLost = errors.Is(err, errSnajpagentHistoryAuthority)
			return err
		}
		if currentEpoch != epoch || !reflect.DeepEqual(current, &archived.tracking) || !reflect.DeepEqual(currentRecord, archived.record) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if record.Cohort != nil {
		options := SnajpagentArchivePreflightOptions{Config: s.config, Slug: scope.Slug, OperationID: record.OperationID,
			ArchivedFrom: record.OperationID, Transition: transition, Runtime: lockFile, Check: checkFrozen}
		if err := proveSnajpagentCohortDrain(ctx, options, record, false, false, true); err != nil {
			return nil, err
		}
	}
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch,
		ExpectedReceiptID: record.Sample.ReceiptID, ExpectedReceiptSHA256: record.Sample.ReceiptSHA256}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || checkFrozen(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return admission, nil
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		if archived.authorityLost {
			return nil, errSnajpagentHistoryAuthority
		}
		return nil, sessionlaunch.ErrHeld
	}
	directoryOpen := true
	defer func() {
		if directoryOpen {
			_ = retained.directory.Close()
		}
	}()
	installed := s.config.SnajpagentNew
	if !matchesSnajpagentArchivedTracking(tracking, retained.receipt, record.OperationID) ||
		!matchesRetainedSnajpagentArchivedPrivacy(scope, retained.facts.Sensitive) ||
		retained.facts.Creation.Session != record.Sample.Target.Session ||
		retained.facts.Creation.LeadIncarnation != record.Sample.LeadIncarnation ||
		retained.facts.ReceiptSHA256 != record.Sample.ReceiptSHA256 ||
		!snajpagentArchiveOriginSupported(retained.receipt, installed != nil && installed.ManagedSessionV1) ||
		retained.receipt.Request.Fork != nil && record.Cohort != nil ||
		(retained.receipt.Request.Team != nil) != (record.Cohort != nil && record.Cohort.RoomIRC != nil) ||
		!record.matchesReceiptProvider(retained.receipt.Snajpagent) ||
		record.nativeDirect() && (installed == nil || installed.CheckNativeDirect == nil || installed.CheckNativeDirect(ctx) != nil) {
		return nil, sessionlaunch.ErrHeld
	}
	binding := session.BackendBinding{Schema: 1, Backend: snajpagentNewBackend,
		BackendContract: retained.receipt.Snajpagent.BackendContract, Workspace: scope.Workspace, Slug: scope.Slug,
		SessionIncarnation: retained.receipt.Snajpagent.SessionIncarnation, CreationReceiptID: retained.receipt.ReceiptID,
		Revision: 3, State: "ready", Conversations: []session.BackendConversation{{Address: "lead",
			Incarnation: record.Sample.LeadIncarnation, State: "ready", NativeID: record.Sample.Owner.SessionID}}}
	var recovery SnajpagentReleasedRecoveryCheck
	if installed != nil {
		recovery = installed.CheckReleasedRecovery
	}
	controller := snajpagentCommandContinuity(scope, retained.facts.ReceiptSHA256, checkFrozen, recovery)
	full, err := controller.Bindings.LoadRetained(scope.Slug)
	if err != nil {
		return nil, err
	}
	read := func(ctx context.Context, selected sessionlaunch.CreationRef) error {
		if selected != retained.facts.Creation {
			return sessionlaunch.ErrConflict
		}
		return checkFrozen(ctx)
	}
	var original sessionlaunch.LeadCustody
	if record.Cohort == nil {
		original, err = controller.OpenOriginalLead(ctx, retained.facts.Creation, full, read)
	} else {
		original, err = controller.OpenOriginalTeamLead(ctx, retained.facts.Creation, full, read,
			func(ctx context.Context, original, current session.BackendBinding) error {
				teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
				if err != nil {
					return err
				}
				roster, err := teams.LoadSnajpagent(scope.Slug)
				if err != nil || !record.Cohort.matchesTerminalRoster(roster) || roster.VerifyBinding(original, current) != nil {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
	}
	if err != nil {
		return nil, err
	}
	if !matchesWholeForkBinding(retained.receipt.Request.WholeFork, full, true) {
		return nil, sessionlaunch.ErrHeld
	}
	if verifySnajpagentLeadOrigin(retained.directory, snajpagentInitialInputName(retained.receipt), retained.receipt, original, binding, original.Owner) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	closeErr := retained.directory.Close()
	directoryOpen = false
	if closeErr != nil {
		return nil, sessionlaunch.ErrHeld
	}
	cut := record.resumeArchive()
	lead, err := controller.ArchivedLead(ctx, original, cut)
	if err != nil {
		return nil, err
	}
	if !record.matchesProvider(lead.Spec.Worker) {
		return nil, sessionlaunch.ErrHeld
	}
	archived.leadContinuity, err = controller.ReadWriterContinuity(ctx, lead, &cut)
	if err != nil {
		return nil, err
	}
	if record.Cohort == nil && checkSnajpagentArchiveDeliveries(ctx, scope, record.Sample, checkFrozen, nil, false, archived.leadContinuity) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	if record.Cohort != nil {
		archived.memberContinuity = func(ctx context.Context, address string) (sessionlaunch.WriterContinuity, error) {
			var zero sessionlaunch.WriterContinuity
			if err := checkFrozen(ctx); err != nil {
				return zero, err
			}
			teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
			if err != nil {
				return zero, err
			}
			release, err := teams.LockOperationShared(ctx, scope.Slug)
			if err != nil {
				return zero, err
			}
			defer release()
			roster, err := teams.LoadSnajpagent(scope.Slug)
			if err != nil || !record.Cohort.matchesTerminalRoster(roster) || roster.VerifyBinding(binding, full) != nil {
				return zero, sessionlaunch.ErrHeld
			}
			var incarnation string
			for _, member := range roster.Members {
				if member.Selection.Address == address {
					incarnation = member.Incarnation
					break
				}
			}
			if incarnation == "" {
				return zero, sessionlaunch.ErrHeld
			}
			unlock, err := teams.LockConversationShared(ctx, scope.Slug, roster.SessionIncarnation+"/"+incarnation)
			if err != nil {
				return zero, err
			}
			defer unlock()
			store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, checkFrozen)
			if err != nil {
				return zero, err
			}
			controller := snajpagentCommandContinuity(scope, retained.facts.ReceiptSHA256, checkFrozen, recovery)
			proof, readErr := readSnajpagentMemberContinuityWith(ctx, &controller, scope, lead, roster, store, address, &record)
			return proof, errors.Join(readErr, store.Close(context.WithoutCancel(ctx)))
		}
	}
	archived.leadFork, err = retainedForkPageOrigin(retained.receipt, "lead")
	if err != nil {
		return nil, err
	}
	if checkFrozen(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	archived.audience = snajpagentHistoryAudience{receipt: scope, archived: true,
		sensitive: retained.facts.Sensitive, receiptSHA256: retained.facts.ReceiptSHA256,
		deletionEpoch: retained.facts.DeletionHistorySHA256, policyRevision: "protected-pairs-v1",
		handle: agentbackend.ExecutionHandle{Conversation: agentbackend.ConversationRef{
			Session: record.Sample.Target.Session, Backend: snajpagentNewBackend, Member: "lead",
			Incarnation: record.Sample.LeadIncarnation, NativeID: record.Sample.Owner.SessionID},
			Generation: record.Sample.Owner.InstanceID}}
	archived.recheck = checkFrozen
	return archived, nil
}

func matchesLegacyDrainEvidence(workspace, slug string, progress session.LifecycleProgress, expected string) bool {
	var record SnajpagentArchiveRecord
	return session.MatchesLegacyDrainEvidence(workspace, slug, progress, expected, &record) && record.Valid(progress.JournalID, workspace, slug)
}

package monitoroperation

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// DiagnosticError retains a fixed proof boundary without changing the existing
// error text. Operator projections validate metadata and omit raw cause text.
type DiagnosticError struct {
	Stage, Category, MonitorID, OwnerSlug string
	Err, Cause                            error
	FirstCause, Substep                   string
	// Proof timing spans the whole utility proof, not an individual RPC/substep.
	ProofTiming                                           bool
	ProofElapsed, ProofEntryRemaining, ProofExitRemaining time.Duration
}

func (e *DiagnosticError) Error() string { return e.Err.Error() }
func (e *DiagnosticError) Unwrap() error { return errors.Join(e.Err, e.Cause) }

func lifecycleDiagnostic(op Operation, stage, category string, err, cause error) error {
	if cause != nil {
		category = "unavailable-proof"
	}
	detail := &DiagnosticError{Stage: stage, Category: category, MonitorID: op.ID, OwnerSlug: op.Owner.Slug, Err: err, Cause: cause}
	if cause != nil {
		detail.FirstCause = DiagnosticCause(cause)
	} else {
		detail.FirstCause = DiagnosticCause(err)
	}
	var archive *workspacecodex.ArchiveProofError
	if errors.As(err, &archive) {
		detail.Substep = archive.Substep
	}
	return detail
}

// DiagnosticCause classifies only this proof's own error chain before a later
// inventory failure can be joined to it. It does not interpret raw error text.
func DiagnosticCause(err error) string {
	// Joined errors preserve order. Classify the original first cause, rather
	// than allowing a later context error to replace it in this projection.
	for depth := 0; err != nil && depth < 32; depth++ {
		if err == context.DeadlineExceeded {
			return "deadline"
		}
		if err == context.Canceled {
			return "cancelled"
		}
		if detail, ok := err.(*DiagnosticError); ok {
			if detail.FirstCause != "" {
				return detail.FirstCause
			}
			if detail.Cause != nil {
				err = detail.Cause
			} else {
				err = detail.Err
			}
			continue
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			causes := joined.Unwrap()
			if len(causes) == 0 {
				break
			}
			err = causes[0]
			continue
		}
		wrapped := errors.Unwrap(err)
		if wrapped == nil {
			break
		}
		err = wrapped
	}
	return "proof-refused"
}

func proofRemaining(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < 0 {
			return 0
		}
		return remaining
	}
	return -1
}

type LifecycleClient interface {
	ReadProject(context.Context, string) (codex.ProjectMetadata, error)
	ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error)
	VerifyHeadlessBootstrap(context.Context, string, string, string, string) error
	ProveArchivedThread(context.Context, string, string, string) (workspacecodex.ArchiveState, error)
	RequireArchiveThreadIdle(context.Context, string, string, workspacecodex.ArchiveState) error
	ArchiveThread(context.Context, string) error
}

// Lifecycle participates only in its caller's existing session admission. It
// never acquires a session lock, resumes a utility, interrupts a command, or
// performs session lifecycle actions. Completed utilities retain their history.
type Lifecycle struct {
	// MaintenanceTiming is optional and confined to one MaintenanceInventory call.
	MaintenanceTiming *MaintenanceTiming
	// MaintenanceProofLimit bounds one complete proof only during maintenance.
	// Ordinary lifecycle, archive and resolution callers leave it unset.
	MaintenanceProofLimit time.Duration
	Store                 *Store
	Client                LifecycleClient
	Observer              CIObserver
	AuthorizeArchive      func(context.Context, ArchiveAuthority) error
	Now                   func() time.Time
	PiProof               PiLifecycleVerifier

	// Only browser preparation can ask its retained lead to reconcile evidence.
	ArchiveRepairOwner *Owner
}

// Pi lifecycle proof is domain tagged and current, never the legacy absence of
// a Codex thread. No implementation is registered before utility/drain support.
type PiLifecycleVerifier interface {
	ProvePiQuiescent(context.Context, PiOperation) error
}

func (l Lifecycle) State(ctx context.Context, op Operation) (workspacecodex.ArchiveState, error) {
	if l.Store == nil || l.Client == nil || op.Workspace != l.Store.workspace || op.Launch.ThreadID == "" || op.Launch.ProjectID == "" {
		return workspacecodex.ArchiveUnknown, lifecycleDiagnostic(op, "native-thread", "uncertain-state", errors.New("monitor utility has no exact retained identity"), nil)
	}
	project, err := l.Client.ReadProject(ctx, op.Launch.ProjectID)
	if err != nil || project.ID != op.Launch.ProjectID || project.Name != "monitor "+op.ID {
		return workspacecodex.ArchiveUnknown, lifecycleDiagnostic(op, "native-project", "identity-mismatch", errors.New("monitor project identity is unproved"), err)
	}
	cwd := filepath.Join(l.Store.workspace, "work", op.Owner.Slug)
	metadata, err := l.Client.ReadThreadMetadata(ctx, op.Launch.ThreadID, true)
	if err != nil || metadata.ID != op.Launch.ThreadID || metadata.Cwd != cwd ||
		metadata.ProjectID != nil && *metadata.ProjectID != op.Launch.ProjectID || metadata.Source != "vscode" || metadata.ForkedFromID != "" {
		return workspacecodex.ArchiveUnknown, lifecycleDiagnostic(op, "native-thread", "identity-mismatch", errors.New("monitor thread identity is unproved"), err)
	}
	if metadata.ProjectID == nil {
		var proofErr error
		if !op.Launch.BootstrapAttempted && op.Launch.Receipt == nil {
			if fresh, ok := l.Client.(interface {
				HeadlessThreadMaterialized(context.Context, string, string, string) (bool, error)
			}); ok {
				materialized, err := fresh.HeadlessThreadMaterialized(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID)
				proofErr = err
				if err == nil && !materialized {
					return workspacecodex.ArchiveFresh, nil
				}
			}
		}
		return workspacecodex.ArchiveUnknown, lifecycleDiagnostic(op, "native-project", "uncertain-state", errors.New("monitor native project is not materialized or exactly proved fresh"), proofErr)
	}
	if op.Launch.BootstrapAttempted {
		if err := l.Client.VerifyHeadlessBootstrap(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID, op.Launch.BootstrapMarker); err != nil {
			return workspacecodex.ArchiveUnknown, lifecycleDiagnostic(op, "native-bootstrap", "unavailable-proof", fmt.Errorf("monitor bootstrap identity is unproved: %w", err), nil)
		}
	}
	state, err := l.Client.ProveArchivedThread(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID)
	if err != nil {
		err = lifecycleDiagnostic(op, "native-archive-state", "unavailable-proof", err, nil)
	}
	return state, err
}

// ProveQuiescent ignores only the external-effects fence, so an exact lead can
// attach evidence without pretending an unknown launch or native send ended.
// It is safe inside Service.CheckResolution's existing operation transaction.
func (l Lifecycle) ProveQuiescent(ctx context.Context, op Operation) (proofErr error) {
	if l.MaintenanceProofLimit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.MaintenanceProofLimit)
		defer cancel()
	}
	started, entryRemaining := time.Now(), proofRemaining(ctx)
	defer func() {
		if l.MaintenanceProofLimit > 0 && proofErr == nil && ctx.Err() != nil {
			// A cooperative client can return nil at expiry. Refuse without
			// inventing a native stage or replacing an earlier proof error.
			proofErr = lifecycleDiagnostic(op, "unknown", "unavailable-proof", ctx.Err(), nil)
		}
		var detail *DiagnosticError
		if errors.As(proofErr, &detail) {
			copy := *detail
			copy.ProofTiming = true
			copy.ProofElapsed, copy.ProofEntryRemaining, copy.ProofExitRemaining = time.Since(started), entryRemaining, proofRemaining(ctx)
			proofErr = &copy
		}
	}()
	if op.Pi != nil {
		if op.Pi.Validate() != nil || op.Pi.Settlement == nil || op.Pi.Settlement.State != "settled" || op.Pi.Launch.TerminatedAt == nil {
			return ErrPiUtilityUnavailable
		}
		if l.PiProof == nil {
			return ErrPiUtilityUnavailable
		}
		return l.PiProof.ProvePiQuiescent(ctx, *op.Pi)
	}
	if err := knownMonitorReceipts(op); err != nil {
		return lifecycleDiagnostic(op, "receipt-proof", "uncertain-state", err, nil)
	}
	return l.proveUtilityQuiescent(ctx, op)
}

func knownMonitorReceipts(op Operation) error {
	if op.Pi != nil {
		return ErrPiUtilityUnavailable
	}
	if (op.Launch.State == "submitting" || op.Launch.State == "running") && op.Launch.Receipt == nil {
		return errors.New("monitor launch submission is still uncertain")
	}
	if op.Launch.Receipt != nil && (op.Launch.Receipt.TurnID == "" || op.Launch.Receipt.QueuedSubmissionID != "") {
		return errors.New("monitor launch has no exact turn receipt")
	}
	for _, event := range op.Events {
		if event.Delivery.Status == "submitting" || event.Delivery.Receipt != nil && event.Delivery.Receipt.TurnID == "" {
			return errors.New("monitor lead submission is still uncertain")
		}
	}
	return nil
}

func canceledPreparation(op Operation) bool {
	if op.CanceledAt == nil || op.Launch.Receipt != nil {
		return false
	}
	return op.Launch.State == "canceled-unsent" || op.Launch.State == "unsubmitted" ||
		// Older resolutions replaced the unsent state with terminated. Their
		// evidence still needs the same fresh, exact prepared-send proof.
		op.Launch.State == "terminated" && op.Launch.Termination == "quiescent" && op.Launch.TerminatedAt != nil && op.Resolution != nil
}

// A lost thread/start reply can leave an empty native project forever.
// The launch transaction must save the thread and bootstrap intent before
// any turn can be sent. Recheck both the native project and the local
// launcher receipt on every proof, including under the retirement lock.
func (l Lifecycle) canceledEmptyProject(ctx context.Context, op Operation) bool {
	if l.Store == nil || op.Workspace != l.Store.workspace || op.CanceledAt == nil || op.Source.Kind != "local" ||
		op.Launch.State != "creating" || !op.Launch.CreateAttempted || op.Launch.ProjectID == "" ||
		op.Launch.ThreadID != "" || op.Launch.BootstrapAttempted || op.Launch.BootstrapMarker != "" ||
		op.Launch.ActivatedEpoch != "" || op.Launch.Receipt != nil || len(op.Events) != 0 ||
		!l.Store.hasFrozenSourceLauncher(op) {
		return false
	}
	client, ok := l.Client.(interface {
		ListThreads(context.Context, codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error)
	})
	if !ok {
		return false
	}
	state, err := l.Store.sourceState(op)
	if err != nil || state != "not_launched" {
		return false
	}
	project, err := l.Client.ReadProject(ctx, op.Launch.ProjectID)
	if err != nil || project.ID != op.Launch.ProjectID || project.Name != "monitor "+op.ID {
		return false
	}
	for _, archived := range []bool{false, true} {
		threads, next, err := client.ListThreads(ctx, codex.ThreadListOptions{ProjectID: project.ID, Archived: &archived,
			ModelProviders: []string{}, SourceKinds: workspacecodex.ArchiveDiscoverySourceKinds(), Limit: 1})
		if err != nil || len(threads) != 0 || next != nil {
			return false
		}
	}
	return ctx.Err() == nil
}

func (l Lifecycle) proveUtilityQuiescent(ctx context.Context, op Operation) error {
	if op.Launch.ThreadID == "" {
		if op.Launch.CreateAttempted && !l.canceledEmptyProject(ctx, op) {
			return lifecycleDiagnostic(op, "native-thread", "uncertain-state", errors.New("monitor thread creation is still uncertain"), nil)
		}
		return nil // No assignment was possible.
	}
	state, err := l.State(ctx, op)
	if err != nil {
		return err
	}
	cwd := filepath.Join(l.Store.workspace, "work", op.Owner.Slug)
	if canceledPreparation(op) {
		// Preserve a definitely-unsubmitted preparation instead of deleting its
		// receipt identity. This exception is exact; other attempts remain fenced.
		if observer, ok := l.Client.(interface {
			IsPreparedSendWithOptions(string, string, string, string, codex.TurnOptions) (bool, error)
			ObserveThreadIdentityExceptPreparedSend(context.Context, string, string, string, workspacecodex.ArchiveState, workspacecodex.PreparedSend) (workspacecodex.ThreadObservation, error)
		}); ok {
			prepared, err := observer.IsPreparedSendWithOptions(op.Launch.ThreadID, op.Launch.Envelope, op.Launch.MessageID, "monitor-launch:"+op.ID, op.Launch.Options)
			if err != nil {
				return lifecycleDiagnostic(op, "receipt-proof", "unavailable-proof", err, nil)
			}
			if prepared {
				observation, err := observer.ObserveThreadIdentityExceptPreparedSend(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID, state,
					workspacecodex.PreparedSend{Text: op.Launch.Envelope, ID: op.Launch.MessageID, Action: "monitor-launch:" + op.ID, Options: op.Launch.Options})
				if err != nil {
					return lifecycleDiagnostic(op, "native-idle", "unavailable-proof", err, nil)
				}
				if !observation.ActivityKnown || !observation.Idle {
					return lifecycleDiagnostic(op, "native-idle", "uncertain-state", errors.New("canceled monitor preparation has unproved native quiescence"), nil)
				}
				return nil
			}
		}
	}
	err = l.Client.RequireArchiveThreadIdle(ctx, op.Launch.ThreadID, cwd, state)
	if err != nil {
		return lifecycleDiagnostic(op, "native-idle", "unavailable-proof", err, nil)
	}
	return nil
}

func (l Lifecycle) RequireIdle(ctx context.Context, slug, root string, executionOnly bool) error {
	operations, err := l.Store.List(ctx, slug)
	if err != nil {
		return &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	for _, op := range operations {
		if op.Owner.RootThreadID != root {
			if op.Disposition != "archived" {
				return lifecycleDiagnostic(op, "owner-match", "identity-mismatch", errors.New("monitor lifecycle inventory has a different retained owner"), nil)
			}
			continue
		}
		if HasUnresolvedEffects(op) {
			return lifecycleDiagnostic(op, "receipt-proof", "uncertain-state", fmt.Errorf("monitor %s retains external work; record exact evidence with monitor resolve", op.ID), nil)
		}
		if err := knownMonitorReceipts(op); err != nil {
			return lifecycleDiagnostic(op, "receipt-proof", "uncertain-state", err, nil)
		}
		if executionOnly && op.Launch.ThreadID != "" && op.Disposition == "" {
			proof, ok := l.Client.(interface {
				RequireThreadTurnsIdle(context.Context, string) error
				ListQueue(context.Context, string) ([]codex.QueueEntry, error)
				RequireSubmissionAttemptsKnown(context.Context, string) error
			})
			if !ok {
				return errors.New("monitor transition execution proof is unavailable")
			}
			if _, err := l.State(ctx, op); err != nil {
				return err
			}
			metadata, err := l.Client.ReadThreadMetadata(ctx, op.Launch.ThreadID, true)
			if err != nil || (metadata.Status["type"] != "idle" && metadata.Status["type"] != "notLoaded") {
				return errors.New("monitor native execution status is not quiescent")
			}
			if err := proof.RequireThreadTurnsIdle(ctx, op.Launch.ThreadID); err != nil {
				return err
			}
			queued, err := proof.ListQueue(ctx, op.Launch.ThreadID)
			if err != nil || len(queued) != 0 {
				return errors.Join(err, errors.New("monitor utility has unconfirmed queued work"))
			}
			if err := proof.RequireSubmissionAttemptsKnown(ctx, op.Launch.ThreadID); err != nil {
				return err
			}
			// Utilities never enroll in automatic turn retry. Read their original
			// storage directly instead of resolving them as retained team roles.
			continue
		}
		if err := l.ProveQuiescent(ctx, op); err != nil {
			return fmt.Errorf("monitor %s is not quiescent: %w", op.ID, err)
		}
	}
	return l.requireObserverIdle(ctx, slug, root, executionOnly)
}

func (l Lifecycle) RequireArchived(ctx context.Context, slug, root string) error {
	if err := l.requireObserverIdle(ctx, slug, root, false); err != nil {
		return err
	}
	if err := l.requireObserverRetired(ctx, slug, root); err != nil {
		return err
	}
	operations, err := l.Store.List(ctx, slug)
	if err != nil {
		return err
	}
	for _, op := range operations {
		if op.Owner.RootThreadID != root {
			continue
		}
		if op.Disposition != "archived" {
			return errors.New("monitor operation retirement is unfinished")
		}
		if op.Launch.ThreadID != "" {
			state, err := l.State(ctx, op)
			if err != nil || state != workspacecodex.ArchiveArchived {
				return errors.Join(err, errors.New("monitor utility is not positively archived"))
			}
		}
	}
	return nil
}

func (l Lifecycle) Revoke(ctx context.Context, slug, root string) error {
	operations, err := l.Store.List(ctx, slug)
	if err != nil {
		return err
	}
	for _, op := range operations {
		if op.Owner.RootThreadID != root {
			if op.Disposition != "archived" {
				return errors.New("monitor revocation has a different retained owner")
			}
			continue
		}
		tx, err := l.Store.Lock(ctx, op.ID)
		if err != nil {
			return err
		}
		if tx.Operation.CanceledAt == nil {
			now := time.Now().UTC()
			tx.Operation.CanceledAt = &now
		}
		for i := range tx.Operation.Events {
			delivery := &tx.Operation.Events[i].Delivery
			if delivery.Status != "accepted" && delivery.Status != "submitting" {
				delivery.Status = "canceled"
			}
		}
		err = tx.Save()
		_ = tx.Close()
		if err != nil {
			return err
		}
	}
	return l.revokeDirectObservers(ctx, slug, root)
}

// Archive is invoked only by the ordinary explicitly authorized lifecycle
// owner. It never interrupts work or clears original submission receipts.
func (l Lifecycle) Archive(ctx context.Context, slug, root string) error {
	if err := l.Revoke(ctx, slug, root); err != nil {
		return err
	}
	if err := l.RequireIdle(ctx, slug, root, false); err != nil {
		return err
	}
	operations, err := l.Store.List(ctx, slug)
	if err != nil {
		return err
	}
	for _, op := range operations {
		if op.Owner.RootThreadID != root {
			continue
		}
		tx, err := l.Store.Lock(ctx, op.ID)
		if err != nil {
			return err
		}
		err = l.archiveLocked(ctx, tx)
		_ = tx.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (l Lifecycle) archiveLocked(ctx context.Context, tx *Transaction) error {
	op := tx.Operation
	if err := l.ProveQuiescent(ctx, *op); err != nil {
		return err
	}
	if op.Pi == nil && op.Launch.ThreadID == "" {
		op.Disposition = "archived"
		return tx.Save()
	}
	state, err := l.State(ctx, *op)
	if err != nil {
		return err
	}
	if state != workspacecodex.ArchiveArchived {
		op.Disposition = "archiving"
		if err := tx.Save(); err != nil {
			return err
		}
		archiveErr := l.Client.ArchiveThread(ctx, op.Launch.ThreadID)
		state, err = l.State(ctx, *op)
		if err != nil || state != workspacecodex.ArchiveArchived {
			return errors.Join(archiveErr, err, errors.New("exact monitor archive outcome remains uncertain"))
		}
	}
	op.Disposition = "archived"
	return tx.Save()
}

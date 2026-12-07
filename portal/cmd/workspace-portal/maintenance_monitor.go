package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// Cold proofs use the registered service's home, independent of the caller's
// workspace. startupTarget also checks the retained unit/root/socket tuple.
func (m maintenanceControl) maintenanceProofHome(o maintenance.Operation, source maintenance.Service) (string, error) {
	binding, _, captured, err := startupTarget(&o, maintenance.StartupGrant{Workspace: source.Workspace, Unit: source.Unit})
	if err != nil {
		return "", err
	}
	if captured == nil || captured.Socket != source.Socket {
		return "", errors.New("maintenance proof service changed")
	}
	return filepath.Join(m.store.Root, "codex-homes", binding.Name), nil
}

func (m maintenanceControl) maintenanceProofClient(o maintenance.Operation, source maintenance.Service) (*workspacecodex.Client, error) {
	home, err := m.maintenanceProofHome(o, source)
	if err != nil {
		return nil, err
	}
	client := newTransitionClient(source.Socket, source.Workspace, m.store.Root)
	client.CodexHome = home
	return client, nil
}

// Utilities are owned execution, never cooperative maintenance participants.
// Their original reports, receipt uncertainty and native effects retain the
// existing monitor proof contract, including ordinary submission ledger bookkeeping.
// It cannot launch,
// resume, cancel, archive or manufacture a continuation for a utility.
func maintenanceMonitorInventory(ctx context.Context, store *monitoroperation.Store, summary session.Summary, socket string, client monitoroperation.LifecycleClient) (monitoroperation.Inventory, error) {
	return maintenanceMonitorInventoryWithView(ctx, store, summary, socket, client, nil)
}

// Only first stop admission needs this final proof: local pause ownership is
// not native quiescence. Recovery after persisted cutover keeps its old path.
func (m maintenanceControl) proveStopUtilities(ctx context.Context, o maintenance.Operation) error {
	for _, source := range o.Services {
		if err := m.sourceCurrent(source); err != nil {
			return err
		}
		summaries, err := session.List(source.Workspace)
		if err != nil {
			return err
		}
		store, err := monitoroperation.NewStore(m.store.Root, source.Workspace)
		if err != nil {
			return err
		}
		client := m.monitorClient
		if client == nil {
			native, err := m.maintenanceProofClient(o, source)
			if err != nil {
				return err
			}
			defer native.Close()
			client = native
		}
		var prepared *monitoroperation.MaintenanceReadView
		for _, summary := range summaries {
			if summary.Archived || summary.Codex.ThreadID == "" || summary.Codex.SocketPath != source.Socket {
				continue
			}
			if prepared == nil {
				prepared, err = prepareMaintenanceMonitorView(ctx, store)
				if err != nil {
					return err
				}
			}
			if _, err := maintenanceMonitorInventoryWithView(ctx, store, summary, source.Socket, client, prepared); err != nil {
				return err
			}
		}
		if _, err := m.maintenanceProofHome(o, source); err != nil {
			return err
		}
		if err := m.sourceCurrent(source); err != nil {
			return err
		}
	}
	return nil
}

// This is a separate, once-per-service cooperative local preparation allowance.
// It does not reset owner proof budgets or the later saved pause deadline.
func prepareMaintenanceMonitorView(ctx context.Context, store *monitoroperation.Store) (*monitoroperation.MaintenanceReadView, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	view, err := monitoroperation.PrepareMaintenanceReadView(ctx, store)
	if err != nil {
		return nil, &monitoroperation.DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	return view, nil
}

const (
	maintenanceMonitorOwnerLimit = 30 * time.Second
	maintenanceMonitorProofLimit = 5 * time.Second
)

func maintenanceMonitorInventoryWithView(ctx context.Context, store *monitoroperation.Store, summary session.Summary, socket string, client monitoroperation.LifecycleClient, prepared *monitoroperation.MaintenanceReadView) (monitoroperation.Inventory, error) {
	return maintenanceMonitorInventoryWithLimits(ctx, store, summary, socket, client, prepared, maintenanceMonitorOwnerLimit, maintenanceMonitorProofLimit)
}

// Limits are injected only by focused context tests; production uses the fixed
// owner budget once and a child budget for each complete serial utility proof.
func maintenanceMonitorInventoryWithLimits(ctx context.Context, store *monitoroperation.Store, summary session.Summary, socket string, client monitoroperation.LifecycleClient, prepared *monitoroperation.MaintenanceReadView, ownerLimit, proofLimit time.Duration) (monitoroperation.Inventory, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, ownerLimit)
	defer cancel()
	timing := monitoroperation.NewMaintenanceTiming(started)
	view, err := (monitoroperation.Lifecycle{Store: store, Client: client, MaintenanceTiming: timing, MaintenanceProofLimit: proofLimit}).MaintenanceInventoryWithView(ctx, summary.Slug, summary.Codex.ThreadID, socket, prepared)
	if err != nil {
		diagnostic := maintenanceMonitorDiagnostic(ctx, started, err)
		log.Print(diagnostic)
		err = &maintenanceMonitorBudgetError{err: err, diagnostic: diagnostic, timing: *timing}
	}
	return view, err
}

// This stderr-only projection is separate from the unchanged refusal reason.
// The first proof cause is not overwritten by an eventual inventory deadline.
func maintenanceMonitorDiagnostic(ctx context.Context, started time.Time, err error) string {
	stage, cause, substep := "unknown", "proof-refused", "unknown"
	elapsed, entry, exit := time.Duration(-1), time.Duration(-1), time.Duration(-1)
	var detail *monitoroperation.DiagnosticError
	if errors.As(err, &detail) {
		switch detail.Stage {
		case "inventory-store", "owner-identity", "owner-match", "receipt-proof", "native-project", "native-thread", "native-bootstrap", "native-archive-state", "native-idle":
			stage = detail.Stage
		}
		cause = detail.FirstCause
		if cause == "" {
			cause = monitoroperation.DiagnosticCause(detail)
		}
		switch detail.Substep {
		case "identity", "home", "metadata-initial", "metadata-identity", "rollout-path", "active-file", "metadata-active-recheck", "active-file-recheck", "archive-directory", "archive-file", "archive-open", "archive-header", "archive-header-identity", "cancel-check", "archive-file-recheck", "metadata-archive-recheck", "metadata-equality", "archive-final-file":
			substep = detail.Substep
		}
		if detail.ProofTiming {
			elapsed, entry, exit = detail.ProofElapsed, detail.ProofEntryRemaining, detail.ProofExitRemaining
		}
	}
	switch cause {
	case "deadline", "cancelled", "proof-refused":
	default:
		cause = "unknown"
	}
	remaining := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		remaining = time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
	}
	return fmt.Sprintf("maintenance_monitor stage=%s cause=%s substep=%s owner_elapsed_ms=%d owner_remaining_ms=%d proof_elapsed_ms=%d proof_entry_remaining_ms=%d proof_exit_remaining_ms=%d", stage, cause, substep, maintenanceDiagnosticMillis(time.Since(started)), maintenanceDiagnosticMillis(remaining), maintenanceDiagnosticMillis(elapsed), maintenanceDiagnosticMillis(entry), maintenanceDiagnosticMillis(exit))
}

// -1 means unavailable; nonnegative values are truncated milliseconds and
// capped at ten minutes for this diagnostic only. Zero can include a sub-ms span.
func maintenanceDiagnosticMillis(duration time.Duration) int64 {
	if duration < 0 {
		return -1
	}
	value := duration.Milliseconds()
	if value > 600000 {
		return 600000
	}
	return value
}

var maintenanceMonitorUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func maintenanceMonitorReason(prefix string, err error) string {
	stage, category, id, slug := "unknown", "unavailable-proof", "unknown", "unknown"
	var detail *monitoroperation.DiagnosticError
	if errors.As(err, &detail) {
		switch detail.Stage {
		case "inventory-store", "owner-identity", "owner-match", "receipt-proof", "native-project", "native-thread", "native-bootstrap", "native-archive-state", "native-idle":
			stage = detail.Stage
		}
		switch detail.Category {
		case "uncertain-state", "identity-mismatch", "unavailable-proof":
			category = detail.Category
		}
		if maintenanceMonitorUUID.MatchString(detail.MonitorID) {
			id = detail.MonitorID
		}
		if len(detail.OwnerSlug) <= 128 && session.ValidSlug(detail.OwnerSlug) {
			slug = detail.OwnerSlug
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		category = "deadline"
	} else if errors.Is(err, context.Canceled) {
		category = "cancelled"
	}
	suffix := ";monitor-stage=" + stage + ";monitor-category=" + category + ";monitor-id=" + id + ";owner-slug=" + slug
	// The prefix contains only the three fixed aggregate categories. Never cut an identity.
	if len(prefix)+len(suffix) > 1024 {
		return prefix + ";monitor-stage=unknown;monitor-category=unavailable-proof;monitor-id=unknown;owner-slug=unknown"
	}
	return prefix + suffix
}

func maintenanceMonitorBlockers(blockers []string, first error) error {
	refusal := maintenanceInventoryBlockers(blockers)
	if first == nil {
		return refusal
	}
	var proof *maintenance.ProofError
	if !errors.As(refusal, &proof) {
		return refusal
	}
	var detail *monitoroperation.DiagnosticError
	if !errors.As(first, &detail) {
		detail = &monitoroperation.DiagnosticError{}
	}
	result := *detail
	result.Err = &maintenance.ProofError{Reason: maintenanceMonitorReason(proof.Reason, first)}
	result.Cause = first
	return &result
}

// This wrapper carries a completed, transient snapshot to the existing owner
// loop. Error identity/text and the first diagnostic cause stay unchanged.
type maintenanceMonitorBudgetError struct {
	err        error
	diagnostic string
	timing     monitoroperation.MaintenanceTiming
}

func (e *maintenanceMonitorBudgetError) Error() string { return e.err.Error() }
func (e *maintenanceMonitorBudgetError) Unwrap() error { return e.err }

const maintenanceBudgetOrdinalMax = 999999999

var maintenanceInventorySequence atomic.Uint64

// Saturation is unavailable (-1), never a duplicate clamped identity.
func nextMaintenanceInvocation() int64 {
	for {
		prior := maintenanceInventorySequence.Load()
		if prior >= maintenanceBudgetOrdinalMax {
			return -1
		}
		if maintenanceInventorySequence.CompareAndSwap(prior, prior+1) {
			return int64(prior + 1)
		}
	}
}
func maintenanceBudgetOrdinal(value int64) int64 {
	if value < 0 || value > maintenanceBudgetOrdinalMax {
		return -1
	}
	return value
}
func maintenanceMonitorBudgetDiagnostic(invocation, owner int64, selected bool, err error) string {
	var detail *maintenanceMonitorBudgetError
	if !errors.As(err, &detail) {
		return ""
	}
	t := detail.timing
	line := fmt.Sprintf("maintenance_monitor_budget process=%d invocation=%d owner=%d selected_first=%t %s", maintenanceBudgetOrdinal(int64(os.Getpid())), maintenanceBudgetOrdinal(invocation), maintenanceBudgetOrdinal(owner), selected, strings.TrimPrefix(detail.diagnostic, "maintenance_monitor "))
	for i, phase := range []string{"store_list", "operation_projection", "observer_list", "observer_projection", "owner_checks", "utility_loop", "observer_recheck", "observer_checks"} {
		line += fmt.Sprintf(" %s_ms=%d", phase, maintenanceDiagnosticMillis(t.Phases[i]))
	}
	line += fmt.Sprintf(" prefix_count=%d prefix_elapsed_ms=%d slowest_ordinal=%d slowest_elapsed_ms=%d first_proof_ordinal=%d total_count=%d total_elapsed_ms=%d first_block_offset_ms=%d tail_elapsed_ms=%d", maintenanceBudgetOrdinal(t.PrefixCount), maintenanceDiagnosticMillis(t.PrefixElapsed), maintenanceBudgetOrdinal(t.SlowestOrdinal), maintenanceDiagnosticMillis(t.SlowestElapsed), maintenanceBudgetOrdinal(t.FirstProofOrdinal), maintenanceBudgetOrdinal(t.TotalCount), maintenanceDiagnosticMillis(t.TotalElapsed), maintenanceDiagnosticMillis(t.FirstBlockOffset), maintenanceDiagnosticMillis(t.TailElapsed))
	return line
}

package monitoroperation

import (
	"context"
	"errors"
	"time"
)

// MaintenanceInventory reuses one validated list pair within this proof only.
// Lists still validate the entire workspace before filtering; no cache survives
// return. Only projections and owner checks intervene before native assessment,
// whose late observer scan rereads every file and may reuse only an identical
// observer decode from this proof. The caller owns the original budget.
func (l Lifecycle) MaintenanceInventory(ctx context.Context, slug, root, socket string) (result Inventory, failure error) {
	defer func() {
		if failure != nil {
			l.MaintenanceTiming.block(-1)
		}
		l.MaintenanceTiming.finish()
	}()
	phase := l.MaintenanceTiming.begin()

	operations, err := l.Store.List(ctx, slug)
	l.MaintenanceTiming.end(0, phase)
	if err != nil {
		return Inventory{}, &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	phase = l.MaintenanceTiming.begin()
	view, err := l.Store.inventoryOperations(operations, slug, root)
	l.MaintenanceTiming.end(1, phase)
	if err != nil {
		return view, &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	observers := newObserverView(l.Store)
	phase = l.MaintenanceTiming.begin()
	records, err := observers.list(ctx, slug)
	l.MaintenanceTiming.end(2, phase)
	if err != nil {
		return view, &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	phase = l.MaintenanceTiming.begin()
	view, err = inventoryObservers(view, records, root)
	l.MaintenanceTiming.end(3, phase)
	if err != nil {
		return view, &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: err}
	}
	phase = l.MaintenanceTiming.begin()
	ownerChecksDone := false
	defer func() {
		if !ownerChecksDone {
			l.MaintenanceTiming.end(4, phase)
		}
	}()
	retained := false
	for _, op := range operations {
		retained = retained || op.Disposition != "archived"
	}
	if !retained && len(records) == 0 {
		return view, nil
	}
	owner, err := identityFor(l.Store.workspace, slug, false)
	if err != nil {
		return view, &DiagnosticError{Stage: "owner-identity", Category: "unavailable-proof", Err: err}
	}
	owner.Socket = socket
	recordedOwner := ""
	for _, op := range operations {
		if op.Disposition != "archived" && !SameOwner(op.Owner, owner) {
			return view, &DiagnosticError{Stage: "owner-match", Category: "identity-mismatch", MonitorID: op.ID, OwnerSlug: op.Owner.Slug, Err: errors.New("monitor maintenance owner changed")}
		}
		if len(view.Unresolved) != 0 && op.ID == view.Unresolved[0] {
			recordedOwner = op.Owner.Slug
		}
	}
	for _, record := range records {
		if !SameOwner(record.Owner, owner) {
			return view, &DiagnosticError{Stage: "owner-match", Category: "identity-mismatch", MonitorID: record.ID, OwnerSlug: record.Owner.Slug, Err: errors.New("monitor maintenance observer owner changed")}
		}
		if len(view.Unresolved) != 0 && record.ID == view.Unresolved[0] {
			recordedOwner = record.Owner.Slug
		}
	}
	if len(view.Unresolved) != 0 {
		return view, &DiagnosticError{Stage: "receipt-proof", Category: "uncertain-state", MonitorID: view.Unresolved[0], OwnerSlug: recordedOwner, Err: errors.New("monitor operation retains uncertain execution or delivery")}
	}
	l.MaintenanceTiming.end(4, phase)
	ownerChecksDone = true
	// Inventory's cached termination marker is not native/effects proof. Reuse
	// the lifecycle proof even for a saved terminal report or an idle wrapper.
	local, err := l.assessLocalSafety(ctx, slug, root, operations, observers.list)
	if err == nil && local.State == "blocked" {
		err = errors.New(local.Reason)
		if local.Diagnostic != nil {
			detail := *local.Diagnostic
			detail.Err, detail.Cause = err, local.Diagnostic
			err = &detail
		}
	}
	return view, err
}

// MaintenanceTiming is a fixed-size, per-owner-call diagnostic accumulator.
// It never owns a deadline, identity, record, or admission decision. Unreached
// spans are -1. Durations use the monotonic clock; tests may replace only now.
type MaintenanceTiming struct {
	Phases                                                     [8]time.Duration
	PrefixCount, SlowestOrdinal, FirstProofOrdinal, TotalCount int64
	PrefixElapsed, SlowestElapsed, TotalElapsed                time.Duration
	FirstBlockOffset, TailElapsed                              time.Duration
	started, blocked                                           time.Time
	now                                                        func() time.Time
}

func NewMaintenanceTiming(started time.Time) *MaintenanceTiming {
	t := &MaintenanceTiming{started: started, now: time.Now, PrefixCount: -1, SlowestOrdinal: -1, FirstProofOrdinal: -1, TotalCount: -1, PrefixElapsed: -1, SlowestElapsed: -1, TotalElapsed: -1, FirstBlockOffset: -1, TailElapsed: -1}
	for i := range t.Phases {
		t.Phases[i] = -1
	}
	return t
}
func (t *MaintenanceTiming) begin() time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.now()
}
func (t *MaintenanceTiming) end(phase int, start time.Time) {
	if t != nil {
		t.Phases[phase] = t.now().Sub(start)
	}
}
func (t *MaintenanceTiming) block(proof int64) {
	if t == nil || !t.blocked.IsZero() {
		return
	}
	t.blocked = t.now()
	t.FirstBlockOffset = t.blocked.Sub(t.started)
	t.FirstProofOrdinal = proof
}
func (t *MaintenanceTiming) finish() {
	if t != nil && !t.blocked.IsZero() {
		t.TailElapsed = t.now().Sub(t.blocked)
	}
}
func (t *MaintenanceTiming) startProofs() {
	if t != nil {
		t.TotalCount, t.TotalElapsed, t.PrefixCount, t.PrefixElapsed = 0, 0, 0, 0
	}
}
func (t *MaintenanceTiming) proof(start time.Time, failed bool) {
	if t == nil {
		return
	}
	elapsed := t.now().Sub(start)
	if t.TotalCount >= 999999999 {
		t.TotalCount = -1
	} else if t.TotalCount >= 0 {
		t.TotalCount++
	}
	t.TotalElapsed += elapsed
	if failed {
		t.block(t.TotalCount)
		return
	}
	if !t.blocked.IsZero() {
		return
	}
	if t.PrefixCount >= 999999999 {
		t.PrefixCount = -1
	} else if t.PrefixCount >= 0 {
		t.PrefixCount++
	}
	t.PrefixElapsed += elapsed
	if t.SlowestOrdinal == -1 || elapsed > t.SlowestElapsed {
		t.SlowestOrdinal, t.SlowestElapsed = t.TotalCount, elapsed
	}
}

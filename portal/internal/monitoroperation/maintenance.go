package monitoroperation

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"time"
)

// MaintenanceInventory keeps the ordinary per-owner path when no prepared view is supplied.
func (l Lifecycle) MaintenanceInventory(ctx context.Context, slug, root, socket string) (Inventory, error) {
	return l.MaintenanceInventoryWithView(ctx, slug, root, socket, nil)
}

// MaintenanceInventoryWithView still discovers and reads current bytes in every
// owner budget. The immutable view only avoids repeating unchanged strict decode.
func (l Lifecycle) MaintenanceInventoryWithView(ctx context.Context, slug, root, socket string, prepared *MaintenanceReadView) (result Inventory, failure error) {
	defer func() {
		if failure != nil {
			l.MaintenanceTiming.block(-1)
		}
		l.MaintenanceTiming.finish()
	}()
	phase := l.MaintenanceTiming.begin()

	var listNative = l.Store.List
	observers := newObserverView(l.Store)
	listObservers := observers.list
	if prepared != nil {
		if prepared.store != l.Store {
			return Inventory{}, &DiagnosticError{Stage: "inventory-store", Category: "unavailable-proof", Err: errors.New("monitor maintenance view belongs to another store")}
		}
		listNative, listObservers = prepared.list, prepared.listObservers
	}
	operations, err := listNative(ctx, slug)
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
	phase = l.MaintenanceTiming.begin()
	records, err := listObservers(ctx, slug)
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
	local, err := l.assessLocalSafety(ctx, slug, root, operations, listObservers)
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

// MaintenanceReadView is scoped to one captured service in one inventory call.
// Preparation has its own cooperative context, performs only strict local reads,
// and freezes the cache before any owner/native proof. Capacity misses always
// take the ordinary decoder; no freshness, projection or native result is cached.
type MaintenanceReadView struct {
	store          *Store
	native         map[string]validatedOperation
	observers      *observerView
	capacity       maintenanceViewCapacity
	reads, decodes uint64
}
type validatedOperation struct {
	info   os.FileInfo
	data   []byte
	record Operation
}
type maintenanceViewCapacity struct {
	records, bytes int
	frozen         bool
}

func (c *maintenanceViewCapacity) keep(size int) bool {
	if c.frozen || c.records >= 256 || size > 16*1024*1024-c.bytes {
		return false
	}
	c.records++
	c.bytes += size
	return true
}
func newMaintenanceReadView(store *Store) *MaintenanceReadView {
	v := &MaintenanceReadView{store: store, native: make(map[string]validatedOperation), observers: newObserverView(store)}
	v.observers.retention = &v.capacity
	return v
}
func PrepareMaintenanceReadView(ctx context.Context, store *Store) (*MaintenanceReadView, error) {
	return newMaintenanceReadView(store).prepare(ctx)
}
func (v *MaintenanceReadView) prepare(ctx context.Context) (*MaintenanceReadView, error) {
	if _, err := v.list(ctx, ""); err != nil {
		return nil, err
	}
	if _, err := v.listObservers(ctx, ""); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.capacity.frozen = true
	return v, nil
}
func (v *MaintenanceReadView) read(ctx context.Context, path string) (Operation, error) {
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	data, info, err := v.store.readOperationBytes(path)
	if err != nil {
		return Operation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	v.reads++
	if prior, ok := v.native[path]; ok && os.SameFile(prior.info, info) && bytes.Equal(prior.data, data) {
		return copyOperationSnapshot(prior.record), nil
	}
	v.decodes++
	op, err := v.store.decodeOperation(path, data)
	if err != nil {
		return Operation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	if _, exists := v.native[path]; !exists && v.capacity.keep(len(data)) {
		v.native[path] = validatedOperation{info: info, data: data, record: copyOperationSnapshot(op)}
	}
	return op, nil
}
func (v *MaintenanceReadView) observer(ctx context.Context, path string) (ObserverRecord, error) {
	if err := ctx.Err(); err != nil {
		return ObserverRecord{}, err
	}
	record, err := v.observers.readContext(ctx, path)
	if err != nil {
		return ObserverRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObserverRecord{}, err
	}
	return record, nil
}
func (v *MaintenanceReadView) list(ctx context.Context, slug string) ([]Operation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result, err := v.store.list(ctx, slug, func(path string) (Operation, error) { return v.read(ctx, path) }, func(path string) (ObserverRecord, error) { return v.observer(ctx, path) })
	if err != nil {
		return nil, err
	}
	return result, ctx.Err()
}
func (v *MaintenanceReadView) listObservers(ctx context.Context, slug string) ([]ObserverRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v.store.listObserversWithNative(ctx, slug, func(path string) (ObserverRecord, error) { return v.observer(ctx, path) }, func(path string) (Operation, error) { return v.read(ctx, path) })
}
func copyOperationSnapshot(op Operation) Operation {
	op.Source.Argv = slices.Clone(op.Source.Argv)
	op.Source.EnvironmentReferences = slices.Clone(op.Source.EnvironmentReferences)
	op.Launch.Options.AdditionalContext = maps.Clone(op.Launch.Options.AdditionalContext)
	op.Launch.Options.ThreadPolicy.MCPServer = observerSnapshotPointer(op.Launch.Options.ThreadPolicy.MCPServer)
	if op.Launch.Options.ThreadPolicy.MCPServer != nil {
		op.Launch.Options.ThreadPolicy.MCPServer.Args = slices.Clone(op.Launch.Options.ThreadPolicy.MCPServer.Args)
	}
	op.Launch.Receipt = observerSnapshotPointer(op.Launch.Receipt)
	op.Launch.TerminatedAt = observerSnapshotPointer(op.Launch.TerminatedAt)
	op.Events = copyMonitorEvents(op.Events)
	op.CanceledAt = observerSnapshotPointer(op.CanceledAt)
	op.Resolution = observerSnapshotPointer(op.Resolution)
	if op.Resolution != nil {
		op.Resolution.Evidence = slices.Clone(op.Resolution.Evidence)
	}
	op.Pi = observerSnapshotPointer(op.Pi)
	if op.Pi != nil {
		p := op.Pi
		p.Source.Argv = slices.Clone(p.Source.Argv)
		p.Source.EnvironmentReferences = slices.Clone(p.Source.EnvironmentReferences)
		p.Launch.Input = observerSnapshotPointer(p.Launch.Input)
		p.Launch.TerminatedAt = observerSnapshotPointer(p.Launch.TerminatedAt)
		p.CanceledAt = observerSnapshotPointer(p.CanceledAt)
		p.Resolution = observerSnapshotPointer(p.Resolution)
		if p.Resolution != nil {
			p.Resolution.Evidence = slices.Clone(p.Resolution.Evidence)
		}
		p.Settlement = observerSnapshotPointer(p.Settlement)
		if p.Settlement != nil {
			p.Settlement.SourceEvidence = slices.Clone(p.Settlement.SourceEvidence)
			p.Settlement.ToolEvidence = slices.Clone(p.Settlement.ToolEvidence)
		}
		p.Events = slices.Clone(p.Events)
		for i := range p.Events {
			event := &p.Events[i]
			event.Report.Evidence = slices.Clone(event.Report.Evidence)
			event.Report.ExitStatus = observerSnapshotPointer(event.Report.ExitStatus)
			event.Delivery.PiDelivery = observerSnapshotPointer(event.Delivery.PiDelivery)
		}
	}
	return op
}

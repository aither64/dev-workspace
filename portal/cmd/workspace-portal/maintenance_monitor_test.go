package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type maintenanceUtilityClient struct {
	monitoroperation.LaunchClient
	operation, cwd, project, thread string
	idleErr                         error
	idleWait                        bool
	idleChecks, mutations           int
	reads                           map[string]int
	readHook                        func(context.Context, string, string) error
	projects, threadProjects        map[string]string
}

func (f *maintenanceUtilityClient) CreateProject(_ context.Context, name, key string) (codex.ProjectMetadata, error) {
	f.mutations++
	f.project = key
	if f.projects == nil {
		f.projects, f.threadProjects = map[string]string{}, map[string]string{}
	}
	f.projects[key] = name
	return codex.ProjectMetadata{ID: key, Name: name}, nil
}
func (f *maintenanceUtilityClient) read(ctx context.Context, stage, id string) error {
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[stage]++
	if f.readHook != nil {
		return f.readHook(ctx, stage, id)
	}
	return nil
}
func (f *maintenanceUtilityClient) ReadProject(ctx context.Context, id string) (codex.ProjectMetadata, error) {
	return codex.ProjectMetadata{ID: id, Name: f.projects[id]}, f.read(ctx, "native-project", id)
}
func (f *maintenanceUtilityClient) StartThreadWithSettings(context.Context, string, map[string]string, codex.ThreadSettings) (string, error) {
	f.mutations++
	f.thread = "utility-" + f.operation
	f.threadProjects[f.thread] = f.project
	return f.thread, nil
}
func (f *maintenanceUtilityClient) ReadThreadMetadata(ctx context.Context, id string, includeTurns bool) (codex.ThreadMetadata, error) {
	stage := "native-thread:false"
	if includeTurns {
		stage = "native-thread:true"
	}
	project := f.threadProjects[id]
	return codex.ThreadMetadata{ID: id, Cwd: f.cwd, ProjectID: &project, Source: "vscode"}, f.read(ctx, stage, id)
}
func (f *maintenanceUtilityClient) BootstrapHeadlessThread(context.Context, string, string, string, string) error {
	f.mutations++
	return nil
}
func (f *maintenanceUtilityClient) VerifyHeadlessBootstrap(ctx context.Context, id, _, _, _ string) error {
	return f.read(ctx, "native-bootstrap", id)
}
func (f *maintenanceUtilityClient) ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error) {
	return codex.SendReceipt{}, false, nil
}
func (f *maintenanceUtilityClient) SendWithOptions(_ context.Context, _ string, _ string, id string, _ string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	f.mutations++
	return codex.SendReceipt{ClientUserMessageID: id, TurnID: "utility-turn"}, nil
}
func (f *maintenanceUtilityClient) ProveArchivedThread(ctx context.Context, id, _, _ string) (workspacecodex.ArchiveState, error) {
	return workspacecodex.ArchiveActive, f.read(ctx, "native-archive-state", id)
}
func (f *maintenanceUtilityClient) RequireArchiveThreadIdle(ctx context.Context, id string, _ string, _ workspacecodex.ArchiveState) error {
	f.idleChecks++
	if err := f.read(ctx, "native-idle", id); err != nil {
		return err
	}
	if f.idleWait {
		<-ctx.Done()
		return errors.Join(f.idleErr, ctx.Err())
	}
	return f.idleErr
}
func (*maintenanceUtilityClient) ArchiveThread(context.Context, string) error {
	panic("maintenance cannot archive a utility")
}

func maintenanceMonitorFixture(t *testing.T, scenarios ...string) (maintenanceControl, maintenance.Operation, *monitoroperation.Service, *maintenanceUtilityClient, monitoroperation.Operation, session.Summary) {
	t.Helper()
	scenario := "completed"
	if len(scenarios) != 0 {
		scenario = scenarios[0]
	}
	m, o := maintenanceIdleHostFixture(t, scenario)
	summary, err := session.Find(m.workspace, "actor")
	if err != nil {
		t.Fatal(err)
	}
	store, err := monitoroperation.NewStore(m.store.Root, m.workspace)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := monitoroperation.IdentityFor(m.workspace, summary.Slug)
	if err != nil {
		t.Fatal(err)
	}
	owner.Socket, owner.SocketEpoch, owner.OriginTurnID, owner.RuntimeSchema = o.Services[0].Socket, o.Services[0].SocketEpoch, "origin", 1
	f := &maintenanceUtilityClient{operation: strings.Repeat("1", 32), cwd: filepath.Join(m.workspace, "work", "actor")}
	if len(scenarios) > 1 {
		f.operation = scenarios[1]
	}
	service := &monitoroperation.Service{Store: store, Client: f,
		ResolveLead: func(context.Context, string) (monitoroperation.Owner, error) { return owner, nil },
		Resolve:     func(string) (monitoroperation.Owner, error) { return owner, nil },
		LockSession: func(context.Context, string) (func(), error) { return func() {}, nil },
		Admit:       func(context.Context, monitoroperation.Owner) error { return nil },
		Activate:    func(context.Context, monitoroperation.Owner, string) error { return nil },
		Policy: func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
			return monitoroperation.UtilityPolicy{PackageRoot: m.workspace, CatalogDigest: strings.Repeat("a", 64), NativeName: "watcher", Model: "gpt-6-luna", Effort: "low", Instructions: "observe only", Sandbox: "danger-full-access", ApprovalPolicy: "never", MaxConcurrent: 1}, nil
		},
	}
	op, err := service.Start(context.Background(), owner.RootThreadID, monitoroperation.StartRequest{ID: f.operation, Brief: "Observe exact disposable check", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: m.workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: f.operation}})
	if err != nil {
		t.Fatal(err)
	}
	return m, o, service, f, op, *summary
}

func TestMaintenanceUtilityInventoryRequiresOriginalEffectsAndNativeProof(t *testing.T) {
	ctx := context.Background()
	m, o, service, f, op, summary := maintenanceMonitorFixture(t)
	before := f.mutations
	view, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f)
	if err == nil || len(view.Threads) != 1 || view.Threads[0].ThreadID != op.Launch.ThreadID {
		t.Fatal("running/unreported utility granted readiness", view, err)
	}
	zero := 0
	if _, err = service.Report(ctx, op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	f.idleErr = errors.New("native effect still active")
	if _, err = maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f); err == nil {
		t.Fatal("terminal report replaced native proof")
	}
	f.idleErr = nil
	if _, err = maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f); err != nil {
		t.Fatal(err)
	}
	tx, err := service.Store.Lock(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Events[0].Delivery.Status = "submitting"
	options := codex.TurnOptions{}
	tx.Operation.Events[0].Delivery.Options = &options
	if err = tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	if _, err = maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f); err == nil {
		t.Fatal("unknown lead receipt granted readiness")
	}
	if f.mutations != before || f.idleChecks != 2 {
		t.Fatal("inventory performed effects or skipped exact proof", f.mutations, before, f.idleChecks)
	}
	// Utility remains outside the cooperative participant list and never gets a
	// notice or continuation even when its wrapper has ended.
	if err = m.inventory(ctx, &o); err == nil {
		t.Fatal("unresolved monitor allowed preparation")
	}
	if len(o.Participants) != 0 || !strings.Contains(strings.Join(o.Blockers, ","), "monitor-operation-unresolved") {
		t.Fatal(o)
	}
}

func TestMaintenanceMonitorAdmissionHoldsEffectsWithoutFencingSourceCompletion(t *testing.T) {
	ctx := context.Background()
	m, o, service, f, op, _ := maintenanceMonitorFixture(t)
	if _, err := m.store.Update(ctx, o.OperationID, 0, func(saved *maintenance.Operation) error { *saved = o; return nil }); err != nil {
		t.Fatal(err)
	}
	client := newCodexClient(o.Services[0].Socket, m.workspace, m.store.Root)
	client.HostProfile = m.store.Profile
	defer client.Close()
	production, err := newMonitorService(m.workspace, m.store.Root, filepath.Join(m.store.Root, "authority"), o.Services[0].Socket, "/unused-package", client)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() error{
		func() error { return production.Admit(ctx, op.Owner) },
		func() error { return production.Activate(ctx, op.Owner, op.Launch.ThreadID) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "maintenance") {
			t.Fatal("new monitor effect not held before native authority", err)
		}
	}
	reportCtx, cancelReport := context.WithTimeout(ctx, time.Second)
	defer cancelReport()
	before := f.mutations
	zero := 0
	report, err := service.Report(reportCtx, op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Status(reportCtx, op.Owner.RootThreadID, op.ID); err != nil {
		t.Fatal(err)
	}
	if len(report.Events) != 1 || report.Events[0].Delivery.Status != "pending" || f.mutations != before {
		t.Fatal("source report activated work", report)
	}
	// Corrupt state is a fence, not an empty operation. No new effect escapes.
	if err = os.WriteFile(m.store.Path(o.OperationID), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = production.Admit(ctx, op.Owner); err == nil {
		t.Fatal("malformed maintenance state admitted launch")
	}
}

func TestMaintenanceMonitorDiagnosticProjection(t *testing.T) {
	const prefix = "prepare-inventory-blocked:monitor-operation-unresolved,retained-member-transition,unowned-loaded-writer"
	const id = "abcdef12-1122-4122-8122-112233441122"
	private := errors.New("PRIVATE /peer/path prompt token")
	for _, tc := range []struct{ name, id, slug, wantID, wantSlug string }{
		{"valid", id, "2026-11-11-owner", id, "2026-11-11-owner"},
		{"unknown", "", "", "unknown", "unknown"},
		{"compact", strings.Repeat("a", 32), "actor", "unknown", "actor"},
		{"control", id + "\nPRIVATE", "actor\nPRIVATE", "unknown", "unknown"},
		{"upper-id", strings.ToUpper(id), "../PRIVATE", "unknown", "unknown"},
		{"oversized", strings.Repeat("a", 2048), strings.Repeat("a", 129), "unknown", "unknown"},
		{"bounded", id, strings.Repeat("a", 128), id, strings.Repeat("a", 128)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := &monitoroperation.DiagnosticError{Stage: "native-idle", Category: "unavailable-proof", MonitorID: tc.id, OwnerSlug: tc.slug, Err: private}
			err := maintenanceMonitorBlockers([]string{"unowned-loaded-writer", "monitor-operation-unresolved", "retained-member-transition", "monitor-operation-unresolved"}, detail)
			reason := maintenanceControlFailureReason(err)
			want := prefix + ";monitor-stage=native-idle;monitor-category=unavailable-proof;monitor-id=" + tc.wantID + ";owner-slug=" + tc.wantSlug
			if reason != want || len(reason) > 1024 || strings.Contains(reason, "PRIVATE") || !errors.Is(err, private) || err.Error() != reason {
				t.Fatalf("unsafe diagnostic/cause: %q", reason)
			}
		})
	}
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		category := "deadline"
		if cause == context.Canceled {
			category = "cancelled"
		}
		detail := &monitoroperation.DiagnosticError{Stage: "PRIVATE", Category: "PRIVATE", MonitorID: id, OwnerSlug: "actor", Err: private, Cause: cause}
		reason := maintenanceMonitorReason(prefix, detail)
		if !strings.Contains(reason, ";monitor-stage=unknown;monitor-category="+category+";") || strings.Contains(reason, "PRIVATE") {
			t.Fatal(reason)
		}
	}
	if got := maintenanceControlFailureReason(maintenanceMonitorBlockers([]string{"retained-member-transition"}, nil)); got != "prepare-inventory-blocked:retained-member-transition" {
		t.Fatal(got)
	}
}

func TestMaintenanceMonitorInventoryRetainsTypedNativeCause(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled, errors.New("PRIVATE native error /path")} {
		_, o, service, f, op, summary := maintenanceMonitorFixture(t)
		zero := 0
		if _, err := service.Report(context.Background(), op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
			t.Fatal(err)
		}
		before := f.mutations
		f.idleErr = cause
		_, err := maintenanceMonitorInventory(context.Background(), service.Store, summary, o.Services[0].Socket, f)
		var detail *monitoroperation.DiagnosticError
		if !errors.Is(err, cause) || !errors.As(err, &detail) || detail.Stage != "native-idle" || detail.MonitorID != op.ID || detail.OwnerSlug != summary.Slug || f.idleChecks != 1 || f.mutations != before {
			t.Fatalf("lost native boundary: %v", err)
		}
		reason := maintenanceControlFailureReason(maintenanceMonitorBlockers([]string{"monitor-operation-unresolved"}, err))
		if strings.Contains(reason, "PRIVATE") || strings.Contains(reason, "/path") {
			t.Fatal(reason)
		}
	}
}

func TestMaintenanceInventoryRetainsMonitorDiagnosticWithoutChangingBlockers(t *testing.T) {
	m, o, _, f, _, _ := maintenanceMonitorFixture(t)
	var budgetOutput bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&budgetOutput)
	defer log.SetOutput(oldWriter)
	before := f.mutations
	err := m.inventory(context.Background(), &o)
	reason := maintenanceControlFailureReason(err)
	if strings.Count(budgetOutput.String(), "maintenance_monitor_budget ") != 1 || strings.Count(budgetOutput.String(), "selected_first=true") != 1 {
		t.Fatal("missing selected first owner summary", budgetOutput.String())
	}

	if !strings.HasPrefix(reason, "prepare-inventory-blocked:monitor-operation-unresolved;") || !strings.Contains(reason, ";monitor-stage=receipt-proof;monitor-category=uncertain-state;monitor-id=unknown;owner-slug=actor") {
		t.Fatal(reason)
	}
	if f.mutations != before || len(o.Blockers) != 1 || o.Blockers[0] != "monitor-operation-unresolved" {
		t.Fatal("diagnostic changed blockers/effects", o.Blockers)
	}
}

func TestMaintenanceMonitorPreRecordDiagnostics(t *testing.T) {
	for _, stage := range []string{"inventory-store", "owner-identity"} {
		t.Run(stage, func(t *testing.T) {
			_, o, service, f, _, summary := maintenanceMonitorFixture(t)
			ctx := context.Background()
			if stage == "inventory-store" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			} else {
				if err := os.Remove(filepath.Join(summary.Workspace, "work", summary.Slug, "portal.yml")); err != nil {
					t.Fatal(err)
				}
			}
			before := f.mutations
			_, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f)
			var detail *monitoroperation.DiagnosticError
			if err == nil || !errors.As(err, &detail) || detail.Stage != stage || detail.MonitorID != "" || detail.OwnerSlug != "" || f.mutations != before {
				t.Fatalf("misattributed pre-record failure: %v", err)
			}
			var budget *maintenanceMonitorBudgetError
			if !errors.As(err, &budget) || budget.timing.PrefixCount != -1 || budget.timing.TotalCount != -1 || budget.timing.FirstProofOrdinal != -1 || budget.timing.Phases[0] < 0 || budget.timing.Phases[5] != -1 {
				t.Fatal("initial failure invented utility timing", err)
			}
			if stage == "inventory-store" && !errors.Is(err, context.Canceled) {
				t.Fatal("lost cancellation", err)
			}
			reason := maintenanceMonitorReason("prepare-inventory-blocked:monitor-operation-unresolved", err)
			if !strings.HasSuffix(reason, ";monitor-id=unknown;owner-slug=unknown") || strings.Contains(reason, summary.Workspace) {
				t.Fatal(reason)
			}
		})
	}
}

func TestMaintenanceMonitorInventoryRetainsNativeDeadlineBeforeObserverFailure(t *testing.T) {
	const id = "abcdef12-1122-4122-8122-112233441122"
	_, o, service, f, op, summary := maintenanceMonitorFixture(t, "completed", id)
	zero := 0
	if _, err := service.Report(context.Background(), op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartCIObservation(context.Background(), op.Owner.RootThreadID, monitoroperation.StartRequest{ID: strings.Repeat("2", 32), Brief: "Observe disposable source", Source: monitoroperation.Source{Kind: "ci", Provider: "github", Repository: "example/project", WorkflowID: "12", RunID: "34", RunAttempt: 1, Commit: strings.Repeat("a", 40)}}); err != nil {
		t.Fatal(err)
	}
	private := errors.New("PRIVATE native cause /path")
	f.idleWait, f.idleErr = true, private
	before := f.mutations
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f)
	var detail *monitoroperation.DiagnosticError
	found := errors.As(err, &detail)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, private) || !found || detail.Stage != "native-idle" || detail.MonitorID != id || detail.OwnerSlug != summary.Slug || f.idleChecks != 1 || f.mutations != before {
		t.Fatalf("lost original native deadline/identity or changed effects: detail=%+v err=%v", detail, err)
	}
	if _, storeErr := service.Store.ListObservers(ctx, summary.Slug); !errors.Is(storeErr, context.DeadlineExceeded) {
		t.Fatal("real observer listing did not refuse exhausted context", storeErr)
	}
	reason := maintenanceControlFailureReason(maintenanceMonitorBlockers([]string{"monitor-operation-unresolved"}, err))
	want := "prepare-inventory-blocked:monitor-operation-unresolved;monitor-stage=native-idle;monitor-category=deadline;monitor-id=" + id + ";owner-slug=" + summary.Slug
	if reason != want || strings.Contains(reason, "PRIVATE") || strings.Contains(reason, "/path") {
		t.Fatalf("unsafe or misattributed maintenance diagnostic: %q", reason)
	}
}

func completeMaintenanceMonitorProof(t *testing.T, service *monitoroperation.Service, f *maintenanceUtilityClient, op monitoroperation.Operation) {
	t.Helper()
	ctx := context.Background()
	zero := 0
	if _, err := service.Report(ctx, op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	service.CheckResolution = (monitoroperation.Lifecycle{Store: service.Store, Client: f}).ProveQuiescent
	if _, err := service.ResolveEffects(ctx, op.Owner.RootThreadID, monitoroperation.ResolutionRequest{OperationID: op.ID, ResolutionID: strings.Repeat("e", 32), Evidence: []string{"disposable joined fixture"}, Detail: "Original synthetic command and native proof completed"}); err != nil {
		t.Fatal(err)
	}
}

func completeMaintenanceObserverProof(t *testing.T, service *monitoroperation.Service, owner monitoroperation.Owner) {
	t.Helper()
	ctx := context.Background()
	service.ObserverEpoch = "disposable-worker"
	record, err := service.StartCIObservation(ctx, owner.RootThreadID, monitoroperation.StartRequest{ID: strings.Repeat("3", 32), Brief: "Observe disposable source", Source: monitoroperation.Source{Kind: "ci", Provider: "github", Repository: "example/project", WorkflowID: "12", RunID: "34", RunAttempt: 1, Commit: strings.Repeat("a", 40)}})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := service.ClaimCIPoll(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	at, zero := time.Now().UTC(), 0
	joined := *claim.Poll
	joined.State, joined.FinishedAt, joined.ExitStatus = "joined", &at, &zero
	joined.Handle = "owned:" + joined.ID
	snapshot := monitoroperation.CISnapshot{Status: "completed", Conclusion: "success", ObservedAt: at, SourceDigest: claim.SourceDigest}
	if _, err := service.CommitCIPoll(ctx, claim, &snapshot, joined, ""); err != nil {
		t.Fatal(err)
	}
}

func maintenanceMonitorProofBytes(t *testing.T, root string) map[string][]byte {
	t.Helper()
	result := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(root, "monitor-operations"), func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		result[path], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMaintenanceMonitorProofCallCounts(t *testing.T) {
	m, o, service, f, op, summary := maintenanceMonitorFixture(t)
	completeMaintenanceMonitorProof(t, service, f, op)
	completeMaintenanceObserverProof(t, service, op.Owner)
	// A valid foreign native record is decoded before the slug filter. Its
	// missing observer counterpart must not count as a decoded body.
	foreign := *service
	owner := op.Owner
	owner.Slug = "unrelated-owner"
	foreign.ResolveLead = func(context.Context, string) (monitoroperation.Owner, error) { return owner, nil }
	foreign.Resolve = func(string) (monitoroperation.Owner, error) { return owner, nil }
	f.operation = strings.Repeat("4", 32)
	cwd := f.cwd
	f.cwd = filepath.Join(m.workspace, "work", owner.Slug)
	_, err := foreign.Start(context.Background(), owner.RootThreadID, monitoroperation.StartRequest{ID: f.operation, Brief: "Unrelated disposable record", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: m.workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: f.operation}})
	f.cwd = cwd
	if err != nil {
		t.Fatal(err)
	}
	before, mutations := maintenanceMonitorProofBytes(t, m.store.Root), f.mutations
	start := service.Store.RecordReads()
	if records, err := service.Store.List(context.Background(), summary.Slug); err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	nativeReads := service.Store.RecordReads() - start
	start = service.Store.RecordReads()
	if records, err := service.Store.ListObservers(context.Background(), summary.Slug); err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	observerReads := service.Store.RecordReads() - start
	if nativeReads != 2 || observerReads != 1 {
		t.Fatalf("decoder/collision boundary changed: native=%d observer=%d", nativeReads, observerReads)
	}
	want := map[string]int{"native-project": 1, "native-thread:true": 1, "native-bootstrap": 1, "native-archive-state": 1, "native-idle": 1}
	for _, mode := range []string{"maintenance", "direct"} {
		f.reads = nil
		start = service.Store.RecordReads()
		pairs := uint64(1)
		if mode == "maintenance" {
			if _, err := maintenanceMonitorInventory(context.Background(), service.Store, summary, o.Services[0].Socket, f); err != nil {
				t.Fatal(err)
			}
		} else {
			pairs = 1
			view, err := (monitoroperation.Lifecycle{Store: service.Store, Client: f}).AssessLocalSafety(context.Background(), summary.Slug, summary.Codex.ThreadID)
			if err != nil || view.State != "quiescent" {
				t.Fatal(view, err)
			}
		}
		reads := service.Store.RecordReads() - start
		expected := nativeReads + observerReads
		if mode == "maintenance" {
			expected += observerReads
		}
		if reads != expected || !reflect.DeepEqual(f.reads, want) {
			t.Fatalf("%s: decoder=%d lifecycle=%v", mode, reads, f.reads)
		}
		t.Logf("%s: decoder=%d initial-list-pairs=%d late-observer=%t lifecycle=%v; absent collision counterparts add zero body reads", mode, reads, pairs, mode == "maintenance", f.reads)
	}
	if f.mutations != mutations || !reflect.DeepEqual(before, maintenanceMonitorProofBytes(t, m.store.Root)) {
		t.Fatal("read-only assessments changed records or native effects")
	}
}

// maintenanceSyntheticDeadline injects expiry at a native proof boundary rather
// than measuring fixture setup time. The production five-second bound still applies.
type maintenanceSyntheticDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (c *maintenanceSyntheticDeadline) Done() <-chan struct{} { return c.done }
func (c *maintenanceSyntheticDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *maintenanceSyntheticDeadline) expire() { c.once.Do(func() { close(c.done) }) }

func TestMaintenanceMonitorSharedProofBudget(t *testing.T) {
	const firstID = "11111111-1111-4111-8111-111111111111"
	const secondID = "22222222-2222-4222-8222-222222222222"
	for _, mode := range []string{"archive", "idle", "earlier-consumer", "first-nondeadline"} {
		t.Run(mode, func(t *testing.T) {
			m, o, service, f, first, summary := maintenanceMonitorFixture(t, "completed", firstID)
			completeMaintenanceMonitorProof(t, service, f, first)
			last := first
			if mode == "earlier-consumer" || mode == "first-nondeadline" {
				f.operation = secondID
				var err error
				last, err = service.Start(context.Background(), first.Owner.RootThreadID, monitoroperation.StartRequest{ID: secondID, Brief: "Second disposable proof", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: m.workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: secondID}})
				if err != nil {
					t.Fatal(err)
				}
				completeMaintenanceMonitorProof(t, service, f, last)
			}
			completeMaintenanceObserverProof(t, service, first.Owner)
			prepared, err := prepareMaintenanceMonitorView(context.Background(), service.Store)
			if err != nil {
				t.Fatal(err)
			}
			before, mutations := maintenanceMonitorProofBytes(t, m.store.Root), f.mutations
			ctx := &maintenanceSyntheticDeadline{Context: context.Background(), done: make(chan struct{})}
			defer ctx.expire()
			enteredStage, enteredThread := "", ""
			gateStage, gateThread := "native-idle", last.Launch.ThreadID
			wantStage, wantID := "native-idle", first.ID
			if mode == "archive" {
				gateStage, wantStage = "native-archive-state", "native-archive-state"
			} else if mode == "earlier-consumer" {
				gateThread, wantStage, wantID = first.Launch.ThreadID, "unknown", first.ID
			} else if mode == "first-nondeadline" {
				wantStage = "native-archive-state"
			}
			private := errors.New("PRIVATE first native protocol cause")
			f.reads = nil
			f.readHook = func(callCtx context.Context, stage, id string) error {
				if mode == "first-nondeadline" && stage == "native-archive-state" && id == first.Launch.ThreadID {
					return private
				}
				if stage == gateStage && id == gateThread {
					enteredStage, enteredThread = stage, id
					ctx.expire()
					<-callCtx.Done()
					if mode == "earlier-consumer" {
						return nil // A nil result at expiry must fail closed on this proof.
					}
				}
				return callCtx.Err()
			}
			_, err = maintenanceMonitorInventoryWithView(ctx, service.Store, summary, o.Services[0].Socket, f, prepared)
			var budget *maintenanceMonitorBudgetError
			if !errors.As(err, &budget) || budget.err == nil || budget.Error() != budget.err.Error() || !errors.Is(err, budget.err) {
				t.Fatal("timing wrapper changed original error", err)
			}
			wantPrefix, wantFirst, wantTotal := int64(0), int64(1), int64(1)
			if mode == "earlier-consumer" {
				wantTotal = 2
			}
			if mode == "first-nondeadline" {
				wantTotal = 2
			}
			if budget.timing.PrefixCount != wantPrefix || budget.timing.FirstProofOrdinal != wantFirst || budget.timing.TotalCount != wantTotal || budget.timing.Phases[5] < 0 || budget.timing.Phases[6] < 0 || budget.timing.TailElapsed < 0 {
				t.Fatalf("wrong prefix/total/tail: %+v", budget.timing)
			}
			var detail *monitoroperation.DiagnosticError
			foundDiagnostic := errors.As(err, &detail)
			stage, category, id, owner := "", "", "", ""
			if foundDiagnostic {
				stage, category, id, owner = detail.Stage, detail.Category, detail.MonitorID, detail.OwnerSlug
			}
			if enteredStage != gateStage || enteredThread != gateThread || !errors.Is(err, context.DeadlineExceeded) || !foundDiagnostic || stage != wantStage || id != wantID || owner != summary.Slug {
				t.Fatalf("lost first proof boundary: entered=%s/%s reads=%v foundDiagnostic=%t stage=%s category=%s id=%s owner=%s context=%v", enteredStage, enteredThread, f.reads, foundDiagnostic, stage, category, id, owner, ctx.Err())
			}
			if mode == "first-nondeadline" && (!errors.Is(detail, private) || errors.Is(detail, context.DeadlineExceeded)) {
				t.Fatalf("later inventory deadline replaced first native cause: stage=%s category=%s id=%s owner=%s", stage, category, id, owner)
			}
			reason := maintenanceMonitorReason("prepare-inventory-blocked:monitor-operation-unresolved", err)
			if !strings.Contains(reason, ";monitor-stage="+wantStage+";monitor-category=deadline;monitor-id="+wantID+";owner-slug="+summary.Slug) || strings.Contains(reason, "PRIVATE") {
				t.Fatal("sanitized reason lost native boundary or exposed private cause")
			}
			t.Logf("%s: first-stage=%s first-id=%s joined-deadline=true lifecycle=%v", mode, detail.Stage, detail.MonitorID, f.reads)
			f.readHook = nil
			view, directErr := (monitoroperation.Lifecycle{Store: service.Store, Client: f}).AssessLocalSafety(context.Background(), summary.Slug, summary.Codex.ThreadID)
			if directErr != nil || view.State != "quiescent" || f.mutations != mutations || !reflect.DeepEqual(before, maintenanceMonitorProofBytes(t, m.store.Root)) {
				t.Fatal("released fixture failed direct proof or changed effects/bytes", view, directErr)
			}
		})
	}
}

func TestMaintenanceCompletedMonitorOwnerRetainsProofWithoutLaunchAuthority(t *testing.T) {
	ctx := context.Background()
	m, o, service, native, op, summary := maintenanceMonitorFixture(t)
	completeMaintenanceMonitorProof(t, service, native, op)
	state := filepath.Join(m.workspace, "work", summary.Slug, "state.md")
	if err := os.WriteFile(state, []byte("---\nlifecycle: complete\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := monitoroperation.IdentityFor(m.workspace, summary.Slug); err == nil {
		t.Fatal("completed session gained new monitor authority")
	}
	before := native.mutations
	if _, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, native); err != nil {
		t.Fatal("settled completed session blocked maintenance", err)
	}
	native.idleErr = errors.New("native utility still running")
	if _, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, native); err == nil {
		t.Fatal("completion replaced native idle proof")
	}
	native.idleErr = nil
	tx, err := service.Store.Lock(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Events[0].Delivery.Status = "submitting"
	tx.Operation.Events[0].Delivery.Options = &codex.TurnOptions{}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	if _, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, native); err == nil {
		t.Fatal("completion replaced receipt proof")
	}
	if native.mutations != before {
		t.Fatal("maintenance changed native state")
	}
}

func TestMaintenanceMonitorFirstCauseProjectionAndExpiredEntry(t *testing.T) {
	first := &monitoroperation.DiagnosticError{Stage: "native-archive-state", FirstCause: "proof-refused", Substep: "metadata-initial", Err: errors.New("PRIVATE /path"), ProofTiming: true, ProofElapsed: time.Millisecond, ProofEntryRemaining: 3 * time.Second, ProofExitRemaining: 2 * time.Second}
	joined := errors.Join(first, context.DeadlineExceeded)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	line := maintenanceMonitorDiagnostic(ctx, time.Now(), joined)
	for _, want := range []string{"stage=native-archive-state", "cause=proof-refused", "substep=metadata-initial", "owner_remaining_ms=0", "proof_elapsed_ms=1", "proof_entry_remaining_ms=3000", "proof_exit_remaining_ms=2000"} {
		if !strings.Contains(line, want) {
			t.Fatal(line, want)
		}
	}
	if strings.Contains(line, "PRIVATE") || !strings.Contains(maintenanceMonitorReason("blocked", joined), "monitor-category=deadline") {
		t.Fatal("changed original aggregate reason or leaked cause", line)
	}
	first.Stage, first.FirstCause, first.Substep = "PRIVATE", "PRIVATE", "PRIVATE"
	first.ProofElapsed = 24 * time.Hour
	line = maintenanceMonitorDiagnostic(ctx, time.Now(), first)
	if strings.Contains(line, "PRIVATE") || !strings.Contains(line, "proof_elapsed_ms=600000") || !strings.Contains(line, "substep=unknown") {
		t.Fatal(line)
	}

	_, o, service, f, _, summary := maintenanceMonitorFixture(t)
	before := f.mutations
	beforeReads := map[string]int{}
	for stage, count := range f.reads {
		beforeReads[stage] = count
	}
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	_, err := maintenanceMonitorInventory(ctx, service.Store, summary, o.Services[0].Socket, f)
	if !errors.Is(err, context.DeadlineExceeded) || f.mutations != before || !reflect.DeepEqual(f.reads, beforeReads) || !strings.Contains(output.String(), "stage=inventory-store cause=deadline") || !strings.Contains(output.String(), "owner_remaining_ms=0") {
		t.Fatal("expired entry changed proof/effects or lost timing", err, f.reads, output.String())
	}
}

func TestMaintenanceMonitorBudgetProjectionCorrelation(t *testing.T) {
	private := errors.New("PRIVATE identity/path")
	original := errors.Join(&monitoroperation.DiagnosticError{Stage: "native-bootstrap", FirstCause: "proof-refused", Err: private}, context.DeadlineExceeded)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	timing := monitoroperation.NewMaintenanceTiming(time.Now())
	wrapped := &maintenanceMonitorBudgetError{err: original, diagnostic: maintenanceMonitorDiagnostic(ctx, time.Now(), original), timing: *timing}
	for invocation := 1; invocation <= 2; invocation++ {
		for owner := 1; owner <= 2; owner++ {
			line := maintenanceMonitorBudgetDiagnostic(int64(invocation), int64(owner), owner == 1, wrapped)
			if len(line) >= 2048 || strings.Contains(line, "PRIVATE") || !strings.Contains(line, fmt.Sprintf("invocation=%d owner=%d selected_first=%t", invocation, owner, owner == 1)) || !strings.Contains(line, "prefix_count=-1") || !strings.Contains(line, "store_list_ms=-1") {
				t.Fatal(line)
			}
		}
	}
	if !errors.Is(wrapped, private) || !errors.Is(wrapped, context.DeadlineExceeded) || wrapped.Unwrap() != original || wrapped.Error() != original.Error() {
		t.Fatal("changed error chain")
	}
	wrapped.timing.TotalCount = maintenanceBudgetOrdinalMax + 1
	wrapped.timing.TotalElapsed = 24 * time.Hour
	line := maintenanceMonitorBudgetDiagnostic(maintenanceBudgetOrdinalMax+1, -1, true, wrapped)
	if !strings.Contains(line, "invocation=-1 owner=-1") || !strings.Contains(line, "total_count=-1 total_elapsed_ms=600000") {
		t.Fatal(line)
	}
	prior := maintenanceInventorySequence.Load()
	defer maintenanceInventorySequence.Store(prior)
	maintenanceInventorySequence.Store(maintenanceBudgetOrdinalMax)
	if nextMaintenanceInvocation() != -1 || nextMaintenanceInvocation() != -1 {
		t.Fatal("overflow invocation duplicated identity")
	}
}

func TestMaintenanceMonitorBudgetSelectsOneOwnerPerInvocation(t *testing.T) {
	m, o, service, native, _, _ := maintenanceMonitorFixture(t)
	cwd := filepath.Join(m.workspace, "work", "second")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"plan.md": "Disposable second owner\n", "state.md": "---\nlifecycle: active\n---\n",
		"portal.yml": fmt.Sprintf("schema: 1\nslug: second\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: second-root\n  socket_path: %s\n  client_version: 0.165.0\n", o.Services[0].Socket),
	} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := monitoroperation.IdentityFor(m.workspace, "second")
	if err != nil {
		t.Fatal(err)
	}
	owner.Socket, owner.SocketEpoch, owner.OriginTurnID, owner.RuntimeSchema = o.Services[0].Socket, o.Services[0].SocketEpoch, "second-origin", 1
	second := *service
	second.ResolveLead = func(context.Context, string) (monitoroperation.Owner, error) { return owner, nil }
	second.Resolve = func(string) (monitoroperation.Owner, error) { return owner, nil }
	native.operation, native.cwd = strings.Repeat("2", 32), cwd
	if _, err := second.Start(context.Background(), owner.RootThreadID, monitoroperation.StartRequest{ID: native.operation, Brief: "Disposable second owner proof", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: m.workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: native.operation}}); err != nil {
		t.Fatal(err)
	}
	before, mutations := maintenanceMonitorProofBytes(t, m.store.Root), native.mutations
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	previousInvocation := ""
	for i := 0; i < 2; i++ {
		output.Reset()
		if err := m.inventory(context.Background(), &o); err == nil {
			t.Fatal("lost original refusal")
		}
		lines := []string{}
		for _, line := range strings.Split(output.String(), "\n") {
			if strings.Contains(line, "maintenance_monitor_budget ") {
				lines = append(lines, line)
			}
		}
		if len(lines) != 2 || strings.Count(strings.Join(lines, "\n"), "selected_first=true") != 1 || !strings.Contains(lines[0], "owner=1 selected_first=true") || !strings.Contains(lines[1], "owner=2 selected_first=false") {
			t.Fatal("wrong owner/selected correlation", output.String())
		}
		first := strings.Fields(strings.Split(lines[0], "maintenance_monitor_budget ")[1])[1]
		last := strings.Fields(strings.Split(lines[1], "maintenance_monitor_budget ")[1])[1]
		if first != last || first == previousInvocation {
			t.Fatal("invocation not shared/unique", lines)
		}
		previousInvocation = first
	}
	if native.mutations != mutations || !reflect.DeepEqual(before, maintenanceMonitorProofBytes(t, m.store.Root)) {
		t.Fatal("diagnostics changed records/native effects")
	}
}

func TestMaintenanceMonitorOwnerAndWholeProofLimits(t *testing.T) {
	if maintenanceMonitorOwnerLimit != 30*time.Second || maintenanceMonitorProofLimit != 5*time.Second {
		t.Fatal("production maintenance policy changed")
	}
	for _, mode := range []string{"timely-serial", "stalled-child", "owner-clips-late-proof", "caller-cancels", "nil-after-expiry", "first-failure", "production"} {
		t.Run(mode, func(t *testing.T) {
			m, o, service, native, first, summary := maintenanceMonitorFixture(t, "completed", "11111111-1111-4111-8111-111111111111")
			completeMaintenanceMonitorProof(t, service, native, first)
			native.operation = "22222222-2222-4222-8222-222222222222"
			second, err := service.Start(context.Background(), first.Owner.RootThreadID, monitoroperation.StartRequest{ID: native.operation, Brief: "Second disposable proof", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: m.workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: native.operation}})
			if err != nil {
				t.Fatal(err)
			}
			completeMaintenanceMonitorProof(t, service, native, second)
			prepared, err := prepareMaintenanceMonitorView(context.Background(), service.Store)
			if err != nil {
				t.Fatal(err)
			}
			before, mutations := maintenanceMonitorProofBytes(t, m.store.Root), native.mutations
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ownerLimit, proofLimit := 500*time.Millisecond, 60*time.Millisecond
			if mode == "owner-clips-late-proof" {
				ownerLimit, proofLimit = 100*time.Millisecond, 300*time.Millisecond
			}
			var calls []string
			var proofContexts []context.Context
			var lateRemaining time.Duration
			private := errors.New("PRIVATE original first failure")
			native.readHook = func(callCtx context.Context, stage, id string) error {
				if stage == "native-project" {
					proofContexts = append(proofContexts, callCtx)
					if len(proofContexts) == 2 && proofContexts[0].Err() == nil {
						t.Fatal("previous proof child survived next record")
					}
				}
				if len(proofContexts) == 0 || callCtx != proofContexts[len(proofContexts)-1] {
					t.Fatal("native substep reset the complete proof context")
				}
				if stage != "native-idle" {
					return callCtx.Err()
				}
				calls = append(calls, id)
				deadline, ok := callCtx.Deadline()
				if !ok {
					t.Fatal("maintenance proof lost its child deadline")
				}
				lateRemaining = time.Until(deadline)
				if mode == "production" {
					if lateRemaining <= 4*time.Second || lateRemaining > maintenanceMonitorProofLimit {
						t.Fatal("production child is not five seconds", lateRemaining)
					}
					return nil
				}
				if mode == "timely-serial" || mode == "owner-clips-late-proof" && id == first.Launch.ThreadID {
					select {
					case <-time.After(40 * time.Millisecond):
						return nil
					case <-callCtx.Done():
						return callCtx.Err()
					}
				}
				if mode == "first-failure" && id == first.Launch.ThreadID {
					return private
				}
				if mode == "caller-cancels" {
					cancel()
				}
				<-callCtx.Done() // Synchronous join of every admitted fixture call.
				if mode == "nil-after-expiry" {
					return nil
				}
				return callCtx.Err()
			}
			started := time.Now()
			if mode == "production" {
				_, err = maintenanceMonitorInventoryWithView(ctx, service.Store, summary, o.Services[0].Socket, native, prepared)
			} else {
				_, err = maintenanceMonitorInventoryWithLimits(ctx, service.Store, summary, o.Services[0].Socket, native, prepared, ownerLimit, proofLimit)
			}
			if mode == "timely-serial" || mode == "production" {
				if err != nil || !reflect.DeepEqual(calls, []string{first.Launch.ThreadID, second.Launch.ThreadID}) {
					t.Fatal("serial terminal resolved history was skipped or refused", calls, err)
				}
				if mode == "timely-serial" && time.Since(started) <= proofLimit {
					t.Fatal("fixture did not exceed former aggregate allowance")
				}
			} else {
				var detail *monitoroperation.DiagnosticError
				if err == nil || !errors.As(err, &detail) || !detail.ProofTiming {
					t.Fatal("lost typed fail-closed proof timing", err)
				}
				switch mode {
				case "caller-cancels":
					if !errors.Is(err, context.Canceled) {
						t.Fatal("caller cancellation lost", err)
					}
				case "first-failure":
					if !errors.Is(err, private) || detail.FirstCause != "proof-refused" || detail.MonitorID != first.ID {
						t.Fatal("later child expiry replaced original first failure", err)
					}
				default:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal("proof expiry lost", err)
					}
				}
				if mode == "nil-after-expiry" && (detail.Stage != "unknown" || detail.Substep != "" || detail.FirstCause != "deadline" || detail.ProofExitRemaining != 0) {
					t.Fatal("nil-after-expiry fabricated a native boundary", detail)
				}
				if mode == "owner-clips-late-proof" && (lateRemaining <= 0 || lateRemaining >= proofLimit/2 || detail.MonitorID != second.ID) {
					t.Fatal("late proof renewed owner deadline", lateRemaining, detail)
				}
			}
			for _, child := range proofContexts {
				if child.Err() == nil {
					t.Fatal("proof child survived inventory return")
				}
			}
			if native.mutations != mutations || !reflect.DeepEqual(before, maintenanceMonitorProofBytes(t, m.store.Root)) {
				t.Fatal("maintenance proof mutated retained records/effects")
			}
		})
	}
}

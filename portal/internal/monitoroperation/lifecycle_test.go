package monitoroperation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type lifecycleFixtureClient struct {
	*launchFixtureClient
	state       workspacecodex.ArchiveState
	idleError   error
	idleWait    bool
	foreign     bool
	archives    int
	lostArchive bool
	fresh       bool
	prepared    bool
}

func (f *lifecycleFixtureClient) ReadThreadMetadata(ctx context.Context, thread string, cold bool) (codex.ThreadMetadata, error) {
	metadata, err := f.launchFixtureClient.ReadThreadMetadata(ctx, thread, cold)
	metadata.Source = "vscode"
	metadata.Status = map[string]any{"type": "idle"}
	if f.fresh {
		metadata.ProjectID = nil
	}
	if f.foreign {
		project := "foreign"
		metadata.ProjectID = &project
	}
	return metadata, err
}
func (f *lifecycleFixtureClient) HeadlessThreadMaterialized(context.Context, string, string, string) (bool, error) {
	return !f.fresh, nil
}
func (f *lifecycleFixtureClient) IsPreparedSendWithOptions(thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	op := f.durable()
	return f.prepared && thread == op.Launch.ThreadID && text == op.Launch.Envelope && id == op.Launch.MessageID &&
		action == "monitor-launch:"+op.ID && reflect.DeepEqual(options, op.Launch.Options), nil
}
func (f *lifecycleFixtureClient) ObserveThreadIdentityExceptPreparedSend(_ context.Context, thread, cwd, project string, state workspacecodex.ArchiveState, prepared workspacecodex.PreparedSend) (workspacecodex.ThreadObservation, error) {
	op := f.durable()
	if thread != op.Launch.ThreadID || project != op.Launch.ProjectID || prepared.ID != op.Launch.MessageID || prepared.Text != op.Launch.Envelope || prepared.Action != "monitor-launch:"+op.ID || !reflect.DeepEqual(prepared.Options, op.Launch.Options) {
		return workspacecodex.ThreadObservation{}, errors.New("wrong prepared exception")
	}
	return workspacecodex.ThreadObservation{ActivityKnown: true, Idle: true}, nil
}
func (f *lifecycleFixtureClient) ProveArchivedThread(context.Context, string, string, string) (workspacecodex.ArchiveState, error) {
	return f.state, nil
}
func (f *lifecycleFixtureClient) RequireArchiveThreadIdle(ctx context.Context, _ string, _ string, _ workspacecodex.ArchiveState) error {
	if f.idleWait {
		<-ctx.Done()
		return errors.Join(f.idleError, ctx.Err())
	}
	return f.idleError
}
func (f *lifecycleFixtureClient) ArchiveThread(context.Context, string) error {
	f.archives++
	f.state = workspacecodex.ArchiveArchived
	if f.lostArchive {
		return errors.New("lost archive acknowledgement")
	}
	return nil
}

func lifecycleFixture(t *testing.T) (*Service, *lifecycleFixtureClient, Lifecycle, Operation) {
	t.Helper()
	service, native, request, _ := operationFixture(t)
	op, err := service.Start(context.Background(), "lead", request)
	if err != nil {
		t.Fatal(err)
	}
	client := &lifecycleFixtureClient{launchFixtureClient: native, state: workspacecodex.ArchiveActive}
	lifecycle := Lifecycle{Store: service.Store, Client: client}
	service.CheckResolution = lifecycle.ProveQuiescent
	return service, client, lifecycle, op
}

func TestMonitorLifecycleResolutionRequiresNativeProofAndPreservesOriginalOutcome(t *testing.T) {
	ctx := context.Background()
	service, client, lifecycle, op := lifecycleFixture(t)
	report := ReportRequest{Slot: "terminal", Outcome: "incomplete", StillRunning: "exact-command", Detail: "lost command status"}
	if _, err := service.Report(ctx, op.Launch.ThreadID, report); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.RequireIdle(ctx, op.Owner.Slug, op.Owner.RootThreadID, false); err == nil {
		t.Fatal("external effects were silently treated as complete")
	}
	if view, err := lifecycle.AssessLocalSafety(ctx, op.Owner.Slug, op.Owner.RootThreadID); err != nil || view.State != "blocked" {
		t.Fatal("legacy unresolved effects escaped local assessment", view, err)
	}
	resolution := ResolutionRequest{OperationID: op.ID, ResolutionID: strings.Repeat("a", 32), Evidence: []string{"exact invocation receipt"}, Detail: "verified command exited"}
	client.idleError = errors.New("utility is still active")
	if _, err := service.ResolveEffects(ctx, "lead", resolution); err == nil {
		t.Fatal("resolution accepted active utility")
	}
	client.idleError = nil
	resolved, err := service.ResolveEffects(ctx, "lead", resolution)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Resolution == nil || !reflect.DeepEqual(resolved.Events[0].Report, report) || client.archives != 0 || client.starts != 1 || client.sends != 1 {
		t.Fatal("resolution changed original outcome or executed native effects", resolved)
	}
	if err := lifecycle.RequireIdle(ctx, op.Owner.Slug, op.Owner.RootThreadID, false); err != nil {
		t.Fatal(err)
	}
	if view, err := lifecycle.AssessLocalSafety(ctx, op.Owner.Slug, op.Owner.RootThreadID); err != nil || view.State != "quiescent" {
		t.Fatal("original evidence resolution did not settle local assessment", view, err)
	}
}

func TestMonitorLifecycleArchivesOnlyExactIdleUtilityAndRecoversLostReply(t *testing.T) {
	ctx := context.Background()
	service, client, lifecycle, op := lifecycleFixture(t)
	zero := 0
	if _, err := service.Report(ctx, op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	client.foreign = true
	if err := lifecycle.Archive(ctx, op.Owner.Slug, op.Owner.RootThreadID); err == nil || client.archives != 0 {
		t.Fatal("archived an unproved project")
	}
	client.foreign = false
	client.lostArchive = true
	if err := lifecycle.Archive(ctx, op.Owner.Slug, op.Owner.RootThreadID); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.Archive(ctx, op.Owner.Slug, op.Owner.RootThreadID); err != nil {
		t.Fatal(err)
	}
	retained, err := service.Store.Get(ctx, op.ID)
	if err != nil || retained.Disposition != "archived" || retained.CanceledAt == nil || client.archives != 1 || client.starts != 1 || client.sends != 1 {
		t.Fatal("retirement was not exact and idempotent", retained, err)
	}
	if err := lifecycle.RequireArchived(ctx, op.Owner.Slug, op.Owner.RootThreadID); err != nil {
		t.Fatal(err)
	}
}

func TestMonitorLifecycleUnknownLaunchAndSubmissionCannotBeResolved(t *testing.T) {
	_, client, lifecycle, op := lifecycleFixture(t)
	for _, change := range []func(*Operation){
		func(op *Operation) { op.Launch.ThreadID = ""; op.Launch.CreateAttempted = true },
		func(op *Operation) { op.Launch.Receipt = nil; op.Launch.State = "submitting" },
		func(op *Operation) { op.Events = []Event{{Delivery: Delivery{Status: "submitting"}}} },
	} {
		candidate := cloneOperation(op)
		change(&candidate)
		if err := lifecycle.ProveQuiescent(context.Background(), candidate); err == nil {
			t.Fatal("unknown native outcome passed resolution proof")
		}
	}
	if client.archives != 0 || client.starts != 1 || client.sends != 1 {
		t.Fatal("proof performed native mutations")
	}
}

func TestMonitorLifecycleTerminalResultSupersedesHistoricalEscalation(t *testing.T) {
	ctx := context.Background()
	service, _, lifecycle, op := lifecycleFixture(t)
	if _, err := service.Report(ctx, op.Launch.ThreadID, ReportRequest{Slot: "escalation", Outcome: "incomplete", StillRunning: "exact CI run", Detail: "operator guidance required"}); err != nil {
		t.Fatal(err)
	}
	exit := 7
	if _, err := service.Report(ctx, op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "failed", ExitStatus: &exit}); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.RequireIdle(ctx, op.Owner.Slug, op.Owner.RootThreadID, false); err != nil {
		t.Fatal("authoritative completion did not supersede historical running identity", err)
	}
}

func TestMonitorLifecycleCanceledPreparationUsesOnlyExactReadOnlyException(t *testing.T) {
	_, client, lifecycle, op := lifecycleFixture(t)
	now := time.Now().UTC()
	op.CanceledAt = &now
	op.Launch.State, op.Launch.Receipt = "unsubmitted", nil
	client.prepared = true
	client.idleError = errors.New("ordinary idle refuses a prepared attempt")
	if err := lifecycle.ProveQuiescent(context.Background(), op); err != nil {
		t.Fatal("exact canceled preparation did not retain its observation exception", err)
	}
	op.Launch.MessageID = strings.Repeat("f", 32)
	if err := lifecycle.ProveQuiescent(context.Background(), op); err == nil {
		t.Fatal("different preparation bypassed ordinary idle proof")
	}
	if client.archives != 0 || client.starts != 1 || client.sends != 1 {
		t.Fatal("preparation observation changed native state")
	}
}

func TestCanceledUnsubmittedResolutionPreservesFreshProofAndInventory(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint("legacy=", legacy), func(t *testing.T) {
			service, client, lifecycle, op := lifecycleFixture(t)
			client.accepted, client.prepared = false, true
			client.idleError = errors.New("ordinary idle refuses prepared input")
			now := time.Now().UTC()
			op.CanceledAt = &now
			op.Launch.Receipt, op.Launch.State = nil, "unsubmitted"
			if err := service.Store.save(op); err != nil {
				t.Fatal(err)
			}
			resolved, err := service.ResolveEffects(context.Background(), "lead", ResolutionRequest{
				OperationID: op.ID, ResolutionID: strings.Repeat("d", 32), Evidence: []string{"no source launch"}, Detail: "Canceled before submission",
			})
			if err != nil || resolved.Launch.State != "canceled-unsent" || resolved.Launch.TerminatedAt == nil || resolved.Launch.Receipt != nil {
				t.Fatalf("resolution lost unsent provenance: %+v %v", resolved.Launch, err)
			}
			if legacy {
				resolved.Launch.State = "terminated"
				if err := service.Store.save(resolved); err != nil {
					t.Fatal(err)
				}
			}
			inventory, err := service.Store.Inventory(context.Background(), op.Owner.Slug, op.Owner.RootThreadID)
			if err != nil || len(inventory.Unresolved) != 0 || len(inventory.Blockers) != 0 {
				t.Fatal("resolved preparation remains fenced", inventory, err)
			}
			if err := lifecycle.RequireIdle(context.Background(), op.Owner.Slug, op.Owner.RootThreadID, false); err != nil {
				t.Fatal(err)
			}
			client.prepared = false
			if err := lifecycle.RequireIdle(context.Background(), op.Owner.Slug, op.Owner.RootThreadID, false); err == nil {
				t.Fatal("resolution replaced fresh receipt proof")
			}
			if client.archives != 0 || client.starts != 1 || client.sends != 1 {
				t.Fatal("resolution caused native effects")
			}
		})
	}
}

func TestMonitorLifecycleCanceledBeforeBootstrapRequiresExactFreshProof(t *testing.T) {
	_, client, lifecycle, op := lifecycleFixture(t)
	now := time.Now().UTC()
	op.CanceledAt = &now
	op.Launch.State, op.Launch.Receipt, op.Launch.BootstrapAttempted = "creating", nil, false
	client.fresh = true
	if err := lifecycle.ProveQuiescent(context.Background(), op); err != nil {
		t.Fatal("exact original fresh utility did not prove quiescent", err)
	}
	op.Launch.BootstrapAttempted = true
	if err := lifecycle.ProveQuiescent(context.Background(), op); err == nil {
		t.Fatal("bootstrap uncertainty adopted missing project metadata")
	}
	if client.archives != 0 || client.starts != 1 || client.sends != 1 {
		t.Fatal("fresh proof recycled, archived, or restarted utility")
	}
}

type diagnosticLifecycleClient struct {
	LifecycleClient
	stage   string
	failure error
	calls   []string
}

func (c *diagnosticLifecycleClient) ReadProject(ctx context.Context, id string) (codex.ProjectMetadata, error) {
	c.calls = append(c.calls, "native-project")
	if c.stage == "native-project" {
		return codex.ProjectMetadata{}, c.failure
	}
	return c.LifecycleClient.ReadProject(ctx, id)
}
func (c *diagnosticLifecycleClient) ReadThreadMetadata(ctx context.Context, id string, cold bool) (codex.ThreadMetadata, error) {
	c.calls = append(c.calls, "native-thread")
	if c.stage == "native-thread" {
		return codex.ThreadMetadata{}, c.failure
	}
	return c.LifecycleClient.ReadThreadMetadata(ctx, id, cold)
}
func (c *diagnosticLifecycleClient) VerifyHeadlessBootstrap(ctx context.Context, id, cwd, project, marker string) error {
	c.calls = append(c.calls, "native-bootstrap")
	if c.stage == "native-bootstrap" {
		return c.failure
	}
	return c.LifecycleClient.VerifyHeadlessBootstrap(ctx, id, cwd, project, marker)
}
func (c *diagnosticLifecycleClient) ProveArchivedThread(ctx context.Context, id, cwd, project string) (workspacecodex.ArchiveState, error) {
	c.calls = append(c.calls, "native-archive-state")
	if c.stage == "native-archive-state" {
		return workspacecodex.ArchiveUnknown, c.failure
	}
	return c.LifecycleClient.ProveArchivedThread(ctx, id, cwd, project)
}
func (c *diagnosticLifecycleClient) RequireArchiveThreadIdle(ctx context.Context, id, cwd string, state workspacecodex.ArchiveState) error {
	c.calls = append(c.calls, "native-idle")
	if c.stage == "native-idle" {
		return c.failure
	}
	return c.LifecycleClient.RequireArchiveThreadIdle(ctx, id, cwd, state)
}
func TestMonitorLifecycleDiagnosticBoundariesPreserveCausesAndOrder(t *testing.T) {
	stages := []string{"native-project", "native-thread", "native-bootstrap", "native-archive-state", "native-idle"}
	for i, stage := range stages {
		for _, cause := range []error{context.DeadlineExceeded, context.Canceled, errors.New("PRIVATE underlying proof")} {
			t.Run(stage+"/"+cause.Error(), func(t *testing.T) {
				_, native, lifecycle, op := lifecycleFixture(t)
				client := &diagnosticLifecycleClient{LifecycleClient: native, stage: stage, failure: cause}
				lifecycle.Client = client
				err := lifecycle.ProveQuiescent(context.Background(), op)
				var detail *DiagnosticError
				if !errors.Is(err, cause) || !errors.As(err, &detail) || detail.Stage != stage || detail.MonitorID != op.ID || detail.OwnerSlug != op.Owner.Slug {
					t.Fatalf("lost boundary/cause: %v", err)
				}
				if !reflect.DeepEqual(client.calls, stages[:i+1]) {
					t.Fatal("changed proof order", client.calls)
				}
				if stage == "native-project" && err.Error() != "monitor project identity is unproved" || stage == "native-thread" && err.Error() != "monitor thread identity is unproved" {
					t.Fatal("legacy error text changed", err)
				}
			})
		}
	}
}

func TestMonitorLocalSafetyDiagnosticIsTransient(t *testing.T) {
	service, native, lifecycle, op := lifecycleFixture(t)
	zero := 0
	if _, err := service.Report(context.Background(), op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	cause := errors.Join(context.DeadlineExceeded, errors.New("PRIVATE /peer/path"))
	lifecycle.Client = &diagnosticLifecycleClient{LifecycleClient: native, stage: "native-project", failure: cause}
	view, err := lifecycle.AssessLocalSafety(context.Background(), op.Owner.Slug, op.Owner.RootThreadID)
	if err != nil || view.State != "blocked" || view.Reason != "monitor project identity is unproved" || !reflect.DeepEqual(view.OperationIDs, []string{op.ID}) || view.Diagnostic == nil || !errors.Is(view.Diagnostic, context.DeadlineExceeded) {
		t.Fatalf("changed local safety: %+v %v", view, err)
	}
	wire, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(wire, &fields); err != nil || len(fields) != 3 || strings.Contains(string(wire), "PRIVATE") || strings.Contains(string(wire), "Diagnostic") {
		t.Fatalf("diagnostic entered wire: %s %v", wire, err)
	}
	decoder := json.NewDecoder(strings.NewReader(strings.TrimSuffix(string(wire), "}") + `,"diagnostic":{}}`))
	decoder.DisallowUnknownFields()
	var decoded LocalSafety
	if err = decoder.Decode(&decoded); err == nil {
		t.Fatal("strict reader admitted new wire field")
	}
}

func TestMonitorLocalSafetyRetainsNativeDiagnosticAfterObserverDeadline(t *testing.T) {
	service, native, lifecycle, op := lifecycleFixture(t)
	zero := 0
	if _, err := service.Report(context.Background(), op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
		t.Fatal(err)
	}
	req := ciRequest(StartRequest{ID: strings.Repeat("2", 32), Brief: "Observe disposable source"})
	if _, err := service.StartCIObservation(context.Background(), "lead", req); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("PRIVATE native proof detail")
	native.idleWait, native.idleError = true, cause
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	view, err := lifecycle.AssessLocalSafety(ctx, op.Owner.Slug, op.Owner.RootThreadID)
	if _, storeErr := service.Store.ListObservers(ctx, op.Owner.Slug); !errors.Is(storeErr, context.DeadlineExceeded) {
		t.Fatal("real observer listing did not exhaust the shared context", storeErr)
	}
	var detail *DiagnosticError
	found := errors.As(err, &detail)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cause) || !found || detail != view.Diagnostic || detail.Stage != "native-idle" || detail.MonitorID != op.ID || detail.OwnerSlug != op.Owner.Slug {
		t.Fatalf("lost earlier native diagnostic/identity after observer deadline: view=%+v err=%v detail=%+v", view, err, detail)
	}
	if view.State != "blocked" || !reflect.DeepEqual(view.OperationIDs, []string{op.ID}) || native.archives != 0 || native.starts != 1 || native.sends != 1 {
		t.Fatal("incomplete inventory changed readiness or native effects", view)
	}
	t.Log("native proof exhausted context; real observer listing refused; original diagnostic and ID remain required")
}

func TestAcceptedUnlaunchedCancellationRequiresNativeAndEffectsProof(t *testing.T) {
	ctx := context.Background()
	service, client, lifecycle, op := lifecycleFixture(t)
	client.idleError = errors.New("utility turn still active")
	canceled, err := service.Cancel(ctx, "lead", op.ID)
	if err != nil || canceled.CanceledAt == nil || canceled.Launch.TerminatedAt != nil || !HasUnresolvedEffects(canceled) {
		t.Fatal("cancel claimed execution ended", err)
	}
	report := ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "Canceled before source command launch; no source attempt", Evidence: []string{"all operation-owned status calls joined; no command tool called"}}
	reported, err := service.Report(ctx, op.Launch.ThreadID, report)
	if err != nil || len(reported.Events) != 1 || reported.Events[0].Delivery.Status != "canceled" || reported.Events[0].Report.ExitStatus != nil {
		t.Fatal("unlaunched cancellation lacks an honest suppressed terminal report", err)
	}
	resolution := ResolutionRequest{OperationID: op.ID, ResolutionID: strings.Repeat("b", 32), Evidence: report.Evidence, Detail: "Source never attempted; all native cells and sessions ended"}
	if _, err := service.ResolveEffects(ctx, "lead", resolution); err == nil {
		t.Fatal("absence evidence bypassed active-native fence")
	}
	client.idleError = nil
	// Even an idle utility and no source command cannot override an uncertain
	// lead submission. Reconciliation must settle the original receipt first.
	tx, err := service.Store.Lock(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Events[0].Delivery.Status = "submitting"
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	if _, err := service.ResolveEffects(ctx, "lead", resolution); err == nil {
		t.Fatal("absence evidence bypassed uncertain receipt")
	}
	tx, err = service.Store.Lock(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Operation.Events[0].Delivery.Status = "canceled"
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	resolved, err := service.ResolveEffects(ctx, "lead", resolution)
	if err != nil || HasUnresolvedEffects(resolved) || resolved.Launch.TerminatedAt == nil || resolved.Launch.State != "terminated" {
		t.Fatal("quiescent unlaunched operation did not resolve", err)
	}
	if !reflect.DeepEqual(resolved.Events, reported.Events) || !reflect.DeepEqual(resolved.Source, op.Source) || !reflect.DeepEqual(resolved.Launch.Receipt, op.Launch.Receipt) {
		t.Fatal("resolution rewrote execution or outcome evidence")
	}
	again, err := service.ResolveEffects(ctx, "lead", resolution)
	if err != nil || !reflect.DeepEqual(again.Resolution, resolved.Resolution) {
		t.Fatal("resolution retry changed proof", err)
	}
	request := StartRequest{op.ID, op.Brief, op.Source, op.CancellationScope}
	if _, err := service.Start(ctx, "lead", request); err != nil || client.sends != 1 || client.starts != 1 {
		t.Fatal("canceled same-ID retry repeated native execution", err)
	}
	if err := lifecycle.RequireIdle(ctx, op.Owner.Slug, op.Owner.RootThreadID, false); err != nil || client.archives != 0 {
		t.Fatal("resolved operation remains fenced or was archived", err)
	}
}

type maintenanceObserverChangeClient struct {
	*lifecycleFixtureClient
	change func()
	calls  int
}

func (c *maintenanceObserverChangeClient) RequireArchiveThreadIdle(ctx context.Context, thread, cwd string, state workspacecodex.ArchiveState) error {
	c.calls++
	if c.calls == 1 {
		c.change()
	}
	return c.lifecycleFixtureClient.RequireArchiveThreadIdle(ctx, thread, cwd, state)
}
func TestMaintenanceObserverViewRechecksAfterNativeProof(t *testing.T) {
	for _, mode := range []string{"unchanged", "inserted", "deleted", "owner-changed", "poll-started", "malformed-foreign", "cancelled", "expired"} {
		t.Run(mode, func(t *testing.T) {
			service, native, lifecycle, op := lifecycleFixture(t)
			tracking := filepath.Join(op.Workspace, "work", op.Owner.Slug)
			if err := os.MkdirAll(tracking, 0700); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{"plan.md": "Disposable observer proof\n", "state.md": "---\nlifecycle: active\n---\n", "portal.yml": "schema: 1\nslug: monitor-test\ncodex:\n  thread_id: lead\nrepositories: []\nartifacts: []\n"} {
				if err := os.WriteFile(filepath.Join(tracking, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			identity, err := IdentityFor(op.Workspace, op.Owner.Slug)
			if err != nil {
				t.Fatal(err)
			}
			op.Owner.Incarnation = identity.Incarnation
			if err := service.Store.save(op); err != nil {
				t.Fatal(err)
			}
			service.ResolveLead = func(context.Context, string) (Owner, error) { return op.Owner, nil }
			service.Resolve = func(string) (Owner, error) { return op.Owner, nil }
			ctx := context.Background()
			zero := 0
			if _, err := service.Report(ctx, op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}); err != nil {
				t.Fatal(err)
			}
			if _, err := service.ResolveEffects(ctx, op.Owner.RootThreadID, ResolutionRequest{OperationID: op.ID, ResolutionID: strings.Repeat("e", 32), Evidence: []string{"joined fixture"}, Detail: "Disposable native proof complete"}); err != nil {
				t.Fatal(err)
			}
			request := ciRequest(StartRequest{ID: strings.Repeat("3", 32), Brief: "Observe disposable source"})
			observer, err := service.StartCIObservation(ctx, op.Owner.RootThreadID, request)
			if err != nil {
				t.Fatal(err)
			}
			path, _ := service.Store.observerPath(observer.ID)
			var cancel context.CancelFunc
			if mode == "cancelled" {
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
			}
			if mode == "expired" {
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			changed := &maintenanceObserverChangeClient{lifecycleFixtureClient: native}
			changed.change = func() {
				switch mode {
				case "inserted":
					request.ID = strings.Repeat("4", 32)
					if _, err := service.StartCIObservation(context.Background(), op.Owner.RootThreadID, request); err != nil {
						t.Fatal(err)
					}
				case "deleted":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "owner-changed":
					observer.Owner.RootThreadID = "different-owner"
					data, _ := json.Marshal(observer)
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
				case "poll-started":
					service.ObserverEpoch = "disposable-proof-worker"
					if _, err := service.ClaimCIPoll(context.Background(), observer.ID); err != nil {
						t.Fatal(err)
					}
				case "malformed-foreign":
					if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				case "cancelled":
					cancel()
				case "expired":
					<-ctx.Done()
				}
			}
			lifecycle.Client = changed
			_, err = lifecycle.MaintenanceInventory(ctx, op.Owner.Slug, op.Owner.RootThreadID, op.Owner.Socket)
			if changed.calls != 1 {
				t.Fatal("native proof changed or skipped", changed.calls, err)
			}
			switch mode {
			case "unchanged", "inserted", "deleted":
				if err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) {
					t.Fatal("cached final scan ignored cancellation", err)
				}
			case "expired":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("cached final scan ignored expired native success", err)
				}
			default:
				if err == nil {
					t.Fatal("post-native observer change ignored")
				}
			}
		})
	}
}

func TestMonitorFirstProofCauseSurvivesLaterObserverDeadline(t *testing.T) {
	service, native, lifecycle, op := lifecycleFixture(t)
	zero := 0
	var err error
	op, err = service.Report(context.Background(), op.Launch.ThreadID, ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero})
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("PRIVATE first proof error")
	client := &diagnosticLifecycleClient{LifecycleClient: native, stage: "native-archive-state", failure: errors.Join(cause, context.DeadlineExceeded)}
	lifecycle.Client = client
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	view, err := lifecycle.assessLocalSafety(ctx, op.Owner.Slug, op.Owner.RootThreadID, []Operation{op}, func(context.Context, string) ([]ObserverRecord, error) {
		return nil, context.DeadlineExceeded
	})
	var detail *DiagnosticError
	if !errors.Is(err, cause) || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &detail) || detail != view.Diagnostic || detail.FirstCause != "proof-refused" || detail.Stage != "native-archive-state" || !detail.ProofTiming || detail.ProofElapsed < 0 || detail.ProofEntryRemaining != -1 || detail.ProofExitRemaining != -1 {
		t.Fatalf("lost first cause/timing or changed joined causes: %+v %v", detail, err)
	}
	if !reflect.DeepEqual(client.calls, []string{"native-project", "native-thread", "native-bootstrap", "native-archive-state"}) {
		t.Fatal(client.calls)
	}
}

func TestMaintenanceTimingFrozenPrefixAndTail(t *testing.T) {
	now := time.Now()
	timing := NewMaintenanceTiming(now)
	timing.now = func() time.Time { return now }
	advance := func(ms int) { now = now.Add(time.Duration(ms) * time.Millisecond) }
	start := timing.begin()
	advance(3)
	timing.end(0, start)
	timing.startProofs()
	for _, ms := range []int{20, 20, 7} {
		start = timing.begin()
		advance(ms)
		timing.proof(start, false)
	}
	start = timing.begin()
	advance(11)
	timing.proof(start, true)
	timing.block(-1) // The existing block callback must not replace the first proof.
	start = timing.begin()
	advance(30)
	timing.proof(start, false)
	advance(5)
	timing.finish()
	if timing.PrefixCount != 3 || timing.PrefixElapsed != 47*time.Millisecond || timing.SlowestOrdinal != 1 || timing.SlowestElapsed != 20*time.Millisecond || timing.FirstProofOrdinal != 4 || timing.TotalCount != 5 || timing.TotalElapsed != 88*time.Millisecond || timing.FirstBlockOffset != 61*time.Millisecond || timing.TailElapsed != 35*time.Millisecond {
		t.Fatalf("wrong frozen summary: %+v", timing)
	}
	if timing.Phases[0] != 3*time.Millisecond || timing.Phases[1] != -1 {
		t.Fatal("unreached phase became zero", timing.Phases)
	}
	initial := NewMaintenanceTiming(now)
	initial.now = timing.now
	initial.block(-1)
	advance(2)
	initial.finish()
	if initial.PrefixCount != -1 || initial.TotalCount != -1 || initial.FirstProofOrdinal != -1 || initial.TailElapsed != 2*time.Millisecond {
		t.Fatalf("initial refusal invented proofs: %+v", initial)
	}
	timing.TotalCount, timing.PrefixCount = 999999999, 999999999
	timing.blocked = time.Time{}
	timing.proof(timing.begin(), false)
	timing.proof(timing.begin(), false)
	if timing.TotalCount != -1 || timing.PrefixCount != -1 {
		t.Fatal("overflow counter regained identity")
	}
}

// Controlled costs are accounting evidence, not a filesystem/native latency claim.
type maintenanceViewProofClient struct {
	LifecycleClient
	operations map[string]Operation
	calls      []string
	elapsed    time.Duration
}

func (f *maintenanceViewProofClient) ReadProject(ctx context.Context, id string) (codex.ProjectMetadata, error) {
	op := f.operations[id]
	f.calls = append(f.calls, "project:"+op.ID)
	return codex.ProjectMetadata{ID: id, Name: "monitor " + op.ID}, ctx.Err()
}
func (f *maintenanceViewProofClient) ReadThreadMetadata(ctx context.Context, id string, _ bool) (codex.ThreadMetadata, error) {
	op := f.operations[id]
	f.calls = append(f.calls, "thread:"+op.ID)
	project := op.Launch.ProjectID
	return codex.ThreadMetadata{ID: id, Cwd: filepath.Join(op.Workspace, "work", op.Owner.Slug), ProjectID: &project, Source: "vscode"}, ctx.Err()
}
func (f *maintenanceViewProofClient) VerifyHeadlessBootstrap(ctx context.Context, id, _, _, _ string) error {
	f.calls = append(f.calls, "bootstrap:"+f.operations[id].ID)
	return ctx.Err()
}
func (f *maintenanceViewProofClient) ProveArchivedThread(ctx context.Context, id, _, _ string) (workspacecodex.ArchiveState, error) {
	f.calls = append(f.calls, "archive:"+f.operations[id].ID)
	return workspacecodex.ArchiveActive, ctx.Err()
}
func (f *maintenanceViewProofClient) RequireArchiveThreadIdle(ctx context.Context, id, _ string, _ workspacecodex.ArchiveState) error {
	f.calls = append(f.calls, "idle:"+f.operations[id].ID)
	f.elapsed += 70 * time.Millisecond
	return ctx.Err()
}
func (*maintenanceViewProofClient) ArchiveThread(context.Context, string) error {
	panic("read view cannot archive")
}

func TestMaintenanceReadViewColdAndSecondOwnerSixtyProofs(t *testing.T) {
	service, native, request, owner := operationFixture(t)
	request.ID = fmt.Sprintf("%032x", 1)
	request.Source.InvocationID = request.ID
	native.opID = request.ID
	first, err := service.Start(context.Background(), owner.RootThreadID, request)
	if err != nil {
		t.Fatal(err)
	}
	// Both retained owners share one service/store and get one immutable prep view.
	owners := []Owner{}
	for _, slug := range []string{"first", "second"} {
		directory := filepath.Join(service.Store.workspace, "work", slug)
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{"plan.md": "Disposable accounting fixture\n", "state.md": "---\nlifecycle: active\n---\n", "portal.yml": fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s-root\n  socket_path: %s\n  client_version: 0.172.0\n", slug, slug, owner.Socket)} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		current, err := IdentityFor(service.Store.workspace, slug)
		if err != nil {
			t.Fatal(err)
		}
		current.Socket, current.SocketEpoch, current.OriginTurnID, current.RuntimeSchema = owner.Socket, owner.SocketEpoch, owner.OriginTurnID, 1
		owners = append(owners, current)
	}
	*owner = owners[0]
	client := &maintenanceViewProofClient{operations: map[string]Operation{}}
	expected := map[string][]string{}
	for index, current := range owners {
		for i := 0; i < 60; i++ {
			op := maintenanceVariant(first, fmt.Sprintf("%032x", index*60+i+1))
			op.Owner = current
			at := time.Now()
			op.Launch.TerminatedAt = &at
			op.Resolution = &Resolution{ID: strings.Repeat("e", 32), At: at, LeadThreadID: current.RootThreadID, Evidence: []string{"synthetic joined proof"}, Detail: "disposable accounting"}
			if err := service.Store.save(op); err != nil {
				t.Fatal(err)
			}
			client.operations[op.Launch.ProjectID] = op
			client.operations[op.Launch.ThreadID] = op
			expected[current.Slug] = append(expected[current.Slug], op.ID)
		}
	}
	before := viewFiles(t, service.Store.directory)
	reads := service.Store.RecordReads()
	view, err := PrepareMaintenanceReadView(context.Background(), service.Store)
	if err != nil {
		t.Fatal(err)
	}
	if view.decodes != 120 || view.reads != 120 || view.observers.decodes != 0 {
		t.Fatal("cold strict decode not confined to prep", view.decodes, view.reads)
	}
	// The measured-shape model assigns 2.2s to the one cold strict preparation;
	// each owner still performs all fresh reads plus its serial 60*70ms proofs.
	cold := 2200 * time.Millisecond
	for _, current := range owners {
		client.calls = nil
		client.elapsed = 0
		prior := view.decodes
		beforeReads := view.reads
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := (Lifecycle{Store: service.Store, Client: client}).MaintenanceInventoryWithView(ctx, current.Slug, current.RootThreadID, current.Socket, view)
		cancel()
		if err != nil {
			t.Fatal(current.Slug, err)
		}
		if view.decodes != prior || len(client.calls) != 300 || client.elapsed != 4200*time.Millisecond {
			t.Fatal("owner repeated strict decode or skipped proofs", view.decodes, len(client.calls), client.elapsed)
		}
		for i, id := range expected[current.Slug] {
			want := []string{"project:" + id, "thread:" + id, "bootstrap:" + id, "archive:" + id, "idle:" + id}
			if !reflect.DeepEqual(client.calls[i*5:(i+1)*5], want) {
				t.Fatal("native call order changed", client.calls[i*5:(i+1)*5])
			}
		}
		// Deterministic accounting, not a real-world latency guarantee.
		freshReads := view.reads - beforeReads
		ownerCost := client.elapsed + time.Duration(freshReads)*2500*time.Microsecond
		if freshReads != 120 || ownerCost != 4500*time.Millisecond || ownerCost >= 5*time.Second || cold+ownerCost <= 5*time.Second {
			t.Fatal("model did not distinguish prep/owner accounting")
		}
	}
	if service.Store.RecordReads()-reads != 360 || view.decodes != 120 || !reflect.DeepEqual(before, viewFiles(t, service.Store.directory)) {
		t.Fatal("fresh read count/record bytes changed", service.Store.RecordReads()-reads)
	}
	other, err := NewStore(t.TempDir(), service.Store.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = (Lifecycle{Store: other, Client: client}).MaintenanceInventoryWithView(context.Background(), owners[0].Slug, owners[0].RootThreadID, owners[0].Socket, view); err == nil {
		t.Fatal("view escaped its captured service/store")
	}
}

// Ordinary lifecycle callers do not inherit maintenance's per-proof policy.
func TestMonitorLifecycleOrdinaryProofKeepsCallerContext(t *testing.T) {
	_, native, lifecycle, op := lifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	client := &maintenanceProofContextClient{lifecycleFixtureClient: native}
	lifecycle.Client = client
	if err := lifecycle.ProveQuiescent(ctx, op); err != nil || client.ctx != ctx || ctx.Err() != nil {
		t.Fatal("maintenance policy escaped into ordinary lifecycle", err)
	}
	lifecycle.MaintenanceProofLimit = 10 * time.Millisecond
	client.wait = true
	err := lifecycle.ProveQuiescent(ctx, op)
	var detail *DiagnosticError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &detail) || client.ctx == ctx || ctx.Err() != nil || detail.ProofEntryRemaining > lifecycle.MaintenanceProofLimit || detail.ProofExitRemaining != 0 {
		t.Fatal("maintenance whole-proof deadline or child timing lost", err)
	}
}

type maintenanceProofContextClient struct {
	*lifecycleFixtureClient
	ctx  context.Context
	wait bool
}

func (c *maintenanceProofContextClient) RequireArchiveThreadIdle(ctx context.Context, _, _ string, _ workspacecodex.ArchiveState) error {
	c.ctx = ctx
	if c.wait {
		<-ctx.Done()
	}
	return nil
}

func TestArchiveCanceledEmptyMonitorProject(t *testing.T) {
	ctx := t.Context()
	service, native, request, owner := operationFixture(t)
	native.lostStart, native.hiddenThread = true, true
	if _, err := service.Start(ctx, "lead", request); err == nil {
		t.Fatal("missing create failure")
	}
	client := &lifecycleFixtureClient{launchFixtureClient: native}
	l := Lifecycle{Store: service.Store, Client: client}
	op, err := service.Store.Get(ctx, request.ID)
	if err != nil || l.ProveQuiescent(ctx, op) == nil {
		t.Fatal("uncanceled creation was admitted", err)
	}
	op, err = service.Cancel(ctx, "lead", request.ID)
	if err != nil || op.CanceledAt == nil || op.Launch.ThreadID != "" || op.Launch.State != "creating" {
		t.Fatal("not a canceled creation", err)
	}
	native.hiddenThread = false
	if l.ProveQuiescent(ctx, op) == nil {
		t.Fatal("visible thread was ignored")
	}
	native.hiddenThread = true
	path, err := service.Store.path(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Store.writeRecord(path+".source", []byte(op.RequestDigest+" launching")); err != nil {
		t.Fatal(err)
	}
	if l.ProveQuiescent(ctx, op) == nil {
		t.Fatal("source launch intent was ignored")
	}
	checkInventory := func(want int) {
		t.Helper()
		raw, err := l.Store.Inventory(ctx, owner.Slug, owner.RootThreadID)
		if err != nil || len(raw.Unresolved) != 1 {
			t.Fatal("ordinary inventory", raw, err)
		}
		view, err := l.ArchiveInventory(ctx, owner.Slug, owner.RootThreadID)
		if err != nil || len(view.Unresolved) != want {
			t.Fatal("archive inventory", view, err)
		}
	}
	checkInventory(1)
	if err := os.Remove(path + ".source"); err != nil {
		t.Fatal(err)
	}
	checkInventory(0)
	native.hiddenThread = false
	checkInventory(1)
	native.hiddenThread = true
	if err := l.Archive(ctx, owner.Slug, owner.RootThreadID); err != nil {
		t.Fatal(err)
	}
	saved, err := service.Store.Get(ctx, request.ID)
	if err != nil || saved.Disposition != "archived" || !saved.Launch.CreateAttempted || saved.Launch.ThreadID != "" ||
		native.starts != 1 || native.sends != 0 || client.archives != 0 {
		t.Fatal("changed launch facts or executed work", err)
	}
}

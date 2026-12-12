//go:build linux

package primaryselection

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const (
	browserID   = "01234567-89ab-cdef-0123-456789abcdef"
	browserNext = "11234567-89ab-cdef-0123-456789abcdef"
	hostID      = "21234567-89ab-cdef-0123-456789abcdef"
	hostRequest = "31234567-89ab-cdef-0123-456789abcdef"
	workerID    = "41234567-89ab-cdef-0123-456789abcdef"
	nativeRoot  = "5123456789abcdef0123456789abcdef"
	nativeOwner = "6123456789abcdef0123456789abcdef"
)

type managedFixture struct {
	Client
	scope   Scope
	id      backend.Identity
	live    LiveLead
	catalog Catalog
	lost    bool
	denied  bool
	events  string
}

func newManagedFixture(t *testing.T, mode string) *managedFixture {
	t.Helper()
	home, workspace := t.TempDir(), t.TempDir()
	scope := Scope{Session: agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-11-managed-primary", Incarnation: strings.Repeat("a", 64)},
		DeletionEpoch: strings.Repeat("b", 64), ReceiptID: strings.Repeat("c", 64), ReceiptSHA256: strings.Repeat("d", 64),
		LeadIncarnation: strings.Repeat("e", 64), NativeSessionID: nativeRoot, BindingRevision: 3}
	instance := filepath.Join(home, "instances", hostID)
	dir := filepath.Join(instance, "members", "lead", "dotdir", "sessions", nativeRoot)
	app := filepath.Join(home, "app")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(app, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(app, "bin", "snajpagent")); err != nil {
		t.Fatal(err)
	}
	group := strings.TrimSpace(strings.TrimPrefix(fixtureFile(t, "/proc/self/cgroup"), "0::"))
	if !absolute(group) {
		t.Skip("requires a non-root cgroup v2")
	}
	boot := strings.TrimSpace(fixtureFile(t, "/proc/sys/kernel/random/boot_id"))
	events := filepath.Join(home, "events")
	validator := filepath.Join(home, "issue-witness")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	child := exec.CommandContext(ctx, exe, "-test.run=^TestManagedPrimaryPeer$")
	child.Env = []string{"MANAGED_PRIMARY_FIXTURE=" + dir, "MANAGED_PRIMARY_MODE=" + mode,
		"MANAGED_PRIMARY_EVENTS=" + events, "MANAGED_PRIMARY_ISSUE=" + validator}
	child.Stderr = os.Stderr
	ready, err := child.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = child.Wait() })
	var mark [1]byte
	if _, err := io.ReadFull(ready, mark[:]); err != nil || mark[0] != 'R' {
		t.Fatalf("managed peer readiness: %q, %v", mark, err)
	}
	proc := fixtureFile(t, fmt.Sprintf("/proc/%d/stat", child.Process.Pid))
	fields := strings.Fields(proc[strings.LastIndex(proc, ") ")+2:])
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerlaunch.Owner{SessionID: nativeRoot, InstanceID: nativeOwner, PID: int32(child.Process.Pid), StartTicks: start, BootID: boot}
	descriptor := supervisor.Descriptor{Schema: 1, Workspace: workspace, Slug: scope.Session.Slug, Incarnation: scope.Session.Incarnation,
		BindingRevision: 1, InstanceID: hostID, RequestID: hostRequest, AppStorePath: app}
	host := hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{
		RequestRef: hostcontroller.RequestRef{InstanceID: hostID, RequestID: hostRequest, Digest: strings.Repeat("a", 64)},
		BootID:     boot, InvocationID: strings.Repeat("b", 32), ControlGroup: group},
		Outcome: hostcontroller.Running, MainPID: child.Process.Pid}
	super := supervisor.Observation{Version: 1, Descriptor: descriptor, Digest: host.Digest, BootID: boot,
		InvocationID: host.InvocationID, ControlGroup: group, PID: host.MainPID, PIDStart: strconv.FormatUint(start, 10)}
	worker := supervisor.WorkerRequestRef{Member: "lead", RequestID: workerID, Digest: strings.Repeat("c", 64)}
	spec := sessionlaunch.Spec{Descriptor: descriptor, InstanceDirectory: instance, WorkspaceUID: uint32(os.Geteuid()),
		ReceiptID: scope.ReceiptID, LeadIncarnation: scope.LeadIncarnation, InitialOperationID: strings.Repeat("d", 32),
		Worker: supervisor.WorkerRequest{ID: workerID}}
	binding := session.BackendBinding{Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: workspace, Slug: scope.Session.Slug,
		SessionIncarnation: scope.Session.Incarnation, CreationReceiptID: scope.ReceiptID, Revision: 3, State: "ready",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: scope.LeadIncarnation, NativeID: nativeRoot, State: "ready"}}}
	custody := sessionlaunch.LeadCustody{Spec: spec, Phase: sessionlaunch.InputProved, Binding: binding, Host: host.RequestRef,
		Running: host, Supervisor: super, Worker: worker, Owner: owner, Input: sessionview.Receipt{
			RequestID: spec.InitialOperationID, Sequence: 1, Status: sessionview.Committed, Event: "input_received"}}
	f := &managedFixture{scope: scope, events: events,
		id: backend.Identity{BackendID: "snajpagent", ScopeKey: scope.Session.Incarnation, ConversationID: nativeRoot,
			Directory: filepath.Join(workspace, "work", scope.Session.Slug), Generation: nativeOwner},
		live: LiveLead{Custody: custody, Host: host, Supervisor: super, Worker: supervisor.WorkerWireReply{
			Outcome: supervisor.WorkerFound, Request: supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
				Operation: supervisor.WorkerWireInspect, Host: super.WorkerHost(), Worker: worker},
			Receipt: &supervisor.WorkerReceipt{RequestID: workerID, State: supervisor.WorkerReady, Owner: owner}}},
	}
	source := Source{Provider: "gateway", EndpointSHA256: strings.Repeat("f", 64), Protocol: "responses"}
	model := func(name string, efforts ...string) backend.Model {
		m := backend.Model{ID: name, Model: name, IsDefault: true, DefaultReasoningEffort: "low"}
		for _, effort := range efforts {
			m.SupportedReasoningEfforts = append(m.SupportedReasoningEfforts, backend.ReasoningEffortOption{ReasoningEffort: effort})
		}
		return m
	}
	f.catalog = Catalog{AuthorityRevision: "authority-1", Revision: "catalog-1", Owner: owner,
		Profiles: []Profile{{Choice: backend.ProviderChoice{ID: "approved-gateway", Label: "Fixture gateway"}, Source: source,
			Models: []backend.Model{model("first", "low", "high"), model("second", "low", "high")}}},
		Loaded: []LoadedModel{{Source: source, Model: "first", Efforts: []string{"low"}},
			{Source: source, Model: "second", Efforts: []string{"high"}}}}
	var lock sync.Mutex
	f.Client = Client{Store: Store{Root: home}, Admit: func(_ context.Context, id backend.Identity, _ Access) (Admission, error) {
		lock.Lock()
		a := Admission{Scope: f.scope, Release: lock.Unlock, Check: func(context.Context) error {
			if f.denied || id != f.id {
				return errEvidence
			}
			return nil
		}, Live: func(context.Context) (LiveLead, error) {
			if f.lost {
				return LiveLead{}, errEvidence
			}
			return f.live, nil
		}, Catalog: func(_ context.Context, _ ownerlaunch.Owner, state sessionview.State) (Catalog, error) {
			result := f.catalog
			result.SettingsRevision = state.SettingsRevision
			return result, nil
		}}
		return a, nil
	}}
	// The peer checks the issued file at the first controller frame.
	path, err := f.Store.path(workspace, browserID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validator, []byte(filepath.Dir(path)), 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func fixtureFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *managedFixture) intent(t *testing.T, id string, model, effort *string) backend.WorkerProviderChange {
	t.Helper()
	state, err := f.ReadWorkerProvider(t.Context(), f.id)
	if err != nil || state.ProviderID != "approved-gateway" || state.Inherited || state.DefaultProviderID != "" {
		t.Fatalf("explicit-only state: %+v, %v", state, err)
	}
	wanted := state.ProviderID
	return backend.WorkerProviderChange{OperationID: id, ExpectedRevision: state.Revision,
		ProviderID: &wanted, Model: model, ReasoningEffort: effort}
}

func providerCode(err error) string {
	var failure *backend.WorkerProviderError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

func (f *managedFixture) withPreflight(t *testing.T, preflight func(context.Context, Scope, Origin, string) error) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "authority")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "transition.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	admit := f.Client.Admit
	f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
		file, err := os.Open(path)
		if err != nil {
			return Admission{}, err
		}
		mode := unix.LOCK_SH
		if access == Change {
			mode = unix.LOCK_EX
		}
		if err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB); err != nil {
			file.Close()
			return Admission{}, err
		}
		runtime, err := session.LockRuntimeExclusiveContext(ctx, root, f.scope.Session.Slug)
		if err != nil {
			file.Close()
			return Admission{}, err
		}
		a, err := admit(ctx, id, access)
		if err != nil {
			runtime.Close()
			file.Close()
			return Admission{}, err
		}
		release := a.Release
		a.Release = func() {
			release()
			runtime.Close()
			file.Close()
		}
		a.Preflight = preflight
		return a, nil
	}
	return path
}

func TestManagedPrimaryFreshPreflight(t *testing.T) {
	for _, name := range []string{"denied", "withdrawn", "canceled", "fresh"} {
		t.Run(name, func(t *testing.T) {
			f := newManagedFixture(t, "noop")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			change := f.intent(t, browserID, nil, nil)
			expected, err := originalLead(f.scope, f.live)
			if err != nil {
				t.Fatal(err)
			}
			var requestID string
			denied := errors.New("fixture preflight denied")
			transition := f.withPreflight(t, func(ctx context.Context, scope Scope, origin Origin, id string) error {
				if scope != f.scope || origin != expected || !hex32.MatchString(id) || requestID != "" ||
					id == strings.ReplaceAll(change.OperationID, "-", "") {
					t.Fatal("preflight lost the exact generated native request")
				}
				if _, err := f.Store.load(scope.Session.Workspace, change.OperationID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("preflight ran after publication: %v", err)
				}
				requestID = id
				switch name {
				case "denied":
					return denied
				case "withdrawn":
					f.denied = true
				case "canceled":
					cancel()
				}
				return nil
			})
			if name == "fresh" {
				direct, err := os.Open(transition)
				if err != nil {
					t.Fatal(err)
				}
				if err := unix.Flock(int(direct.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
					direct.Close()
					t.Fatal(err)
				}
				got, err := f.ChangeWorkerProvider(ctx, f.id, change)
				direct.Close()
				if !errors.Is(err, unix.EWOULDBLOCK) || got.OperationID != "" || requestID != "" {
					t.Fatalf("Change entered a competing shared publication: %+v, %v", got, err)
				}
				store := f.Store
				firstSync := false
				f.Store.syncDir = func(dir string) error {
					if _, err := store.load(f.scope.Session.Workspace, change.OperationID); !firstSync && err == nil {
						firstSync = true
						probe, err := os.Open(transition)
						if err != nil {
							return err
						}
						defer probe.Close()
						if err := unix.Flock(int(probe.Fd()), unix.LOCK_SH|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
							return fmt.Errorf("provider first sync lost transition exclusion: %v", err)
						}
					}
					return store.sync(dir)
				}
				t.Cleanup(func() {
					if !firstSync {
						t.Error("provider publication did not exercise transition exclusion")
					}
				})
			}
			result, err := f.ChangeWorkerProvider(ctx, f.id, change)
			if requestID == "" {
				t.Fatalf("fresh Change skipped preflight: %v", err)
			}
			if name == "fresh" {
				saved, readErr := f.Store.load(f.scope.Session.Workspace, change.OperationID)
				if err != nil || result.State != "completed" || readErr != nil || saved.Request.RequestID != requestID ||
					fixtureFile(t, f.events) != "RS" {
					t.Fatalf("fresh Change failed to use the admitted request: %+v, %v, %v", result, err, readErr)
				}
				got, err := f.ChangeWorkerProvider(ctx, f.id, change)
				if err != nil || !reflect.DeepEqual(got, result) || fixtureFile(t, f.events) != "RS" {
					t.Fatalf("terminal repeat crossed preflight or control: %+v, %v", got, err)
				}
				return
			}
			if providerCode(err) != "provider_unavailable" || result.OperationID != "" {
				t.Fatalf("denied preflight returned an operation: %+v, %v", result, err)
			}
			if _, err := f.Store.load(f.scope.Session.Workspace, change.OperationID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied preflight saved an issue: %v", err)
			}
			if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied preflight reached control: %v", err)
			}
		})
	}
}

func TestManagedPrimaryExactIntentAndHistoricalResult(t *testing.T) {
	f := newManagedFixture(t, "pending")
	stateDir := userFixtureProviderState(t, f.Store.Root)
	model, low, high := "second", "low", "high"
	bad := f.intent(t, browserID, &model, nil)
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, bad); providerCode(err) != "invalid_target" {
		t.Fatalf("preserved low is outside the target row: %v", err)
	}
	models, err := f.WorkerProviderModels(t.Context(), f.id, "approved-gateway")
	if err != nil || len(models) != 2 || models[1].DefaultReasoningEffort != "" ||
		!reflect.DeepEqual(models[1].SupportedReasoningEfforts, []backend.ReasoningEffortOption{{ReasoningEffort: "high"}}) {
		t.Fatalf("exact model intersection: %+v, %v", models, err)
	}
	change := bad
	change.ReasoningEffort = &high
	stale := change
	stale.ExpectedRevision = strings.Repeat("9", 64)
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, stale); providerCode(err) != "stale_revision" {
		t.Fatalf("stale revision admitted: %v", err)
	}

	var first backend.WorkerProviderOperation
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
			if err != nil || got.State != "completed" || got.Applied == nil || got.Applied.Model != model ||
				got.Applied.ReasoningEffort != high || !reflect.DeepEqual(got.Requested, change) {
				t.Errorf("exact operation: %+v, %v", got, err)
			}
		}()
	}
	wg.Wait()
	first, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
	if err != nil || first.Applied == nil || first.State != "completed" {
		t.Fatalf("first record: %+v, %v", first, err)
	}
	bad.ReasoningEffort = &low
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, bad); providerCode(err) != "operation_conflict" {
		t.Fatalf("changed intent reused ID: %v", err)
	}
	if got := fixtureFile(t, f.events); got != "RS" {
		t.Fatalf("expected one reserve and selection, got %q", got)
	}

	firstModel := "first"
	next := f.intent(t, browserNext, &firstModel, &low)
	if got, err := f.ChangeWorkerProvider(t.Context(), f.id, next); err != nil || got.State != "completed" {
		t.Fatalf("later selection: %+v, %v", got, err)
	}
	f.lost, f.catalog.Revision = true, "catalog-2"
	reopened := Client{Store: Store{Root: f.Store.Root}, Admit: f.Admit}
	got, err := reopened.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
	if err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("history changed after later selection and owner loss: %+v, %v", got, err)
	}
	f.denied = true
	if _, err := reopened.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "provider_unavailable" {
		t.Fatalf("historical read discarded current grant: %v", err)
	}
	if fixtureFile(t, stateDir) != "legacy provider file" || fixtureFile(t, f.events) != "RSRS" {
		t.Fatal("historical lookup changed legacy state or used the native connection")
	}
	path, _ := f.Store.path(f.scope.Session.Workspace, browserID)
	if strings.Contains(fixtureFile(t, path), "daybreak") {
		t.Fatal("managed primary invented Daybreak evidence")
	}
	f.denied = false
	f.scope.Session.Slug = "2026-12-11-different-lead"
	f.id.Directory = filepath.Join(f.scope.Session.Workspace, "work", f.scope.Session.Slug)
	if _, err := reopened.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "operation_not_found" {
		t.Fatalf("read revealed another slug's operation: %v", err)
	}
	if _, err := reopened.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "operation_conflict" {
		t.Fatalf("different slug reused a workspace UUID: %v", err)
	}
}

func userFixtureProviderState(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "codex-provider-state.json")
	if err := os.WriteFile(path, []byte("legacy provider file"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestManagedPrimaryPassiveRecoveryAndRefusal(t *testing.T) {
	for _, tc := range []struct{ mode, first, final, reason, events string }{
		{"loss", "recovery_required", "completed", "", "RSL"},
		{"id-only", "recovery_required", "recovery_required", "selection_unresolved", "RSL"},
		{"unknown", "recovery_required", "recovery_required", "selection_unresolved", "RSL"},
		{"malformed", "recovery_required", "recovery_required", "selection_unresolved", "RSL"},
		{"pending-lost", "recovery_required", "running", "", "RSL"},
		{"reject", "failed", "failed", "native_rejected", "RS"},
		{"busy", "failed", "failed", "selection_not_entered", "R"},
		{"noop", "completed", "completed", "", "RS"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newManagedFixture(t, tc.mode)
			change := f.intent(t, browserID, nil, nil)
			got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
			if err != nil || got.State != tc.first {
				t.Fatalf("first: %+v, %v", got, err)
			}
			if tc.mode == "loss" {
				f.lost = true
				got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
				if err != nil || got.State != "recovery_required" || got.Applied != nil {
					t.Fatalf("owner loss published unproved terminal: %+v, %v", got, err)
				}
				f.lost = false
				prior := f.live.Custody.Owner
				f.live.Custody.Owner.StartTicks++
				f.live.Worker.Receipt.Owner = f.live.Custody.Owner
				got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
				if err != nil || got.State != "recovery_required" || fixtureFile(t, f.events) != "RS" {
					t.Fatalf("replacement owner received a reconciliation: %+v, %v", got, err)
				}
				f.live.Custody.Owner, f.live.Worker.Receipt.Owner = prior, prior
			}
			got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
			if err != nil || got.State != tc.final || got.Reason != tc.reason || (got.Applied != nil) != (tc.final == "completed") ||
				fixtureFile(t, f.events) != tc.events {
				t.Fatalf("passive recovery: %+v, %v, frames %q", got, err, fixtureFile(t, f.events))
			}
			saved, err := f.Store.load(f.scope.Session.Workspace, browserID)
			if tc.mode == "noop" && (err != nil || saved.Terminal.Proof.Changed || saved.Terminal.Proof.Sequence != 0 ||
				saved.Terminal.Proof.Event != "" || got.Applied.Revision != change.ExpectedRevision) {
				t.Fatalf("no-op lost exact native proof: %+v, %v", saved.Terminal, err)
			}
			path, _ := f.Store.path(f.scope.Session.Workspace, browserID)
			if strings.Contains(fixtureFile(t, path), "private diagnostic") {
				t.Fatal("native diagnostic was retained")
			}
		})
	}
}

func TestManagedPrimaryAuthorizationAndUnavailableEvidence(t *testing.T) {
	for _, mode := range []string{"old owner", "owner witness", "endpoint", "protocol", "unknown version"} {
		t.Run(mode, func(t *testing.T) {
			f := newManagedFixture(t, mode)
			change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: strings.Repeat("9", 64)}
			provider := "approved-gateway"
			change.ProviderID = &provider
			switch mode {
			case "owner witness":
				f.catalog.Owner.StartTicks++
			case "endpoint":
				f.catalog.Loaded[0].Source.EndpointSHA256 = strings.Repeat("9", 64)
			case "protocol":
				f.catalog.Loaded[0].Source.Protocol = "different"
			case "unknown version":
				path, _ := f.Store.path(f.scope.Session.Workspace, browserID)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(`{"schema":2}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "provider_unavailable" {
				t.Fatalf("unproved operation admitted: %v", err)
			}
			if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-admission failure entered controller: %v", err)
			}
		})
	}
	f := newManagedFixture(t, "noop")
	if _, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "operation_not_found" {
		t.Fatalf("authorized miss: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Store.Root, namespace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("operation lookup created state")
	}
	change := f.intent(t, browserID, nil, nil)
	change.Inherit, change.ProviderID = true, nil
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "invalid_target" {
		t.Fatalf("explicit-only profile accepted inheritance: %v", err)
	}
}

func TestManagedPrimaryModelsOnlyProjectAdmittedFields(t *testing.T) {
	f := newManagedFixture(t, "noop")
	model := &f.catalog.Profiles[0].Models[1]
	const hostModel = `{
		"id":"second", "model":"second", "displayName":"Fixture model", "description":"Public model description",
		"isDefault":true, "defaultReasoningEffort":"low",
		"supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high","description":"High effort"}],
		"availableAccessPrograms":{"cyber":["fixture"],"daybreakAvailability":"available"}
	}`
	if err := json.Unmarshal([]byte(hostModel), model); err != nil {
		t.Fatal(err)
	}
	// Decode through the shared DTO on both pins. On the newer DTO this must
	// actually populate the capability before checking the projection.
	t.Run("host program evidence", func(t *testing.T) {
		if _, supported := reflect.TypeOf(*model).FieldByName("AvailableAccessPrograms"); !supported {
			t.Skip("the pinned shared DTO predates model access programs")
		}
		value := reflect.ValueOf(*model).FieldByName("AvailableAccessPrograms")
		if value.IsNil() || value.Elem().FieldByName("DaybreakAvailability").String() != "available" {
			t.Fatal("the test host model did not carry positive Daybreak availability")
		}
	})
	models, err := f.WorkerProviderModels(t.Context(), f.id, "approved-gateway")
	want := backend.Model{ID: "second", Model: "second", DisplayName: "Fixture model",
		Description:               "Public model description",
		SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: "high", Description: "High effort"}}}
	if err != nil || len(models) != 2 || !reflect.DeepEqual(models[1], want) {
		t.Fatalf("managed models projected unadmitted fields or lost admitted fields: %+v, %v", models, err)
	}
}

func TestManagedPrimarySelectsLiteralGatewayTuple(t *testing.T) {
	const literal = "gpt-daybreak-fixture-gateway-model"
	const program = "fixture-primary-access-program"
	f := newManagedFixture(t, "pending")
	profile := &f.catalog.Profiles[0]
	model := &profile.Models[1]
	model.ID, model.Model = literal, literal
	model.AvailableAccessPrograms = &backend.ModelAccessPrograms{Cyber: []string{program}, DaybreakAvailability: "available"}
	approved := f.catalog.Loaded[1]
	approved.Model = literal
	other := approved
	other.Source.Provider = "other-gateway"
	other.Source.EndpointSHA256 = strings.Repeat("9", 64)
	other.Efforts = []string{"low", "high"}
	f.catalog.Loaded[1] = other

	high := "high"
	withoutSource := f.intent(t, browserID, &model.Model, &high)
	models, err := f.WorkerProviderModels(t.Context(), f.id, profile.Choice.ID)
	if err != nil || len(models) != 1 || models[0].Model != "first" {
		t.Fatalf("same-named foreign source entered the model choices: %+v, %v", models, err)
	}
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, withoutSource); providerCode(err) != "invalid_target" {
		t.Fatalf("missing exact loaded target: %v", err)
	}

	f.catalog.Loaded = append(f.catalog.Loaded, approved)
	f.catalog.Revision = "catalog-2"
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, withoutSource); providerCode(err) != "stale_revision" {
		t.Fatalf("loaded target changed without a fresh revision: %v", err)
	}
	models, err = f.WorkerProviderModels(t.Context(), f.id, profile.Choice.ID)
	want := backend.Model{ID: literal, Model: literal,
		SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: high}}}
	if err != nil || len(models) != 2 || !reflect.DeepEqual(models[1], want) {
		t.Fatalf("literal model lost its exact effort or inherited access metadata: %+v, %v", models, err)
	}
	omittedEffort := f.intent(t, browserID, &model.Model, nil)
	if _, err := f.ChangeWorkerProvider(t.Context(), f.id, omittedEffort); providerCode(err) != "invalid_target" {
		t.Fatalf("inherited current low effort absent from the exact row: %v", err)
	}
	for _, path := range []string{filepath.Join(f.Store.Root, namespace), f.events} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid or stale selection reached issuance or controller reserve: %s, %v", filepath.Base(path), err)
		}
	}

	change := omittedEffort
	change.ReasoningEffort = &high
	got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
	if err != nil || got.State != "completed" || got.Applied == nil || got.Applied.ProviderID != profile.Choice.ID ||
		got.Applied.Model != literal || got.Applied.ReasoningEffort != high || !reflect.DeepEqual(got.Requested, change) {
		t.Fatalf("exact literal selection: %+v, %v", got, err)
	}
	if frames := fixtureFile(t, f.events); frames != "RS" {
		t.Fatalf("expected one reserve and selection, got %q", frames)
	}
	saved, err := f.Store.load(f.scope.Session.Workspace, browserID)
	target := sessionview.PrimarySettings{Provider: approved.Source.Provider, Model: literal, Effort: high}
	initial := sessionview.PrimarySettings{Provider: approved.Source.Provider, Model: "first", Effort: "low"}
	if err != nil || saved.Selected != approved.Source || saved.Observed != initial ||
		saved.CatalogRevision != f.catalog.Revision || saved.AuthorityRevision != f.catalog.AuthorityRevision ||
		saved.Request.Target != target || saved.Request.ExpectedSettingsRevision != fmt.Sprintf("%064x", 4) ||
		saved.Terminal == nil || saved.Terminal.Proof == nil || saved.Terminal.Proof.Request != saved.Request ||
		saved.Terminal.Proof.Status != sessionview.Committed || saved.Terminal.Proof.Applied != target {
		t.Fatalf("stored selection or receipt lost the exact tuple and revisions: %+v, %v", saved, err)
	}
	path, err := f.Store.path(f.scope.Session.Workspace, browserID)
	if err != nil {
		t.Fatal(err)
	}
	if record := fixtureFile(t, path); strings.Contains(record, program) || strings.Contains(record, "availableAccessPrograms") ||
		strings.Contains(record, "access_programs") {
		t.Fatal("advertised access metadata entered the stored operation")
	}
}

func TestManagedPrimaryTerminalPublicationRechecksAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		cancel  bool
		confirm bool
	}{
		{name: "grant revoked after committed sync", mode: "noop"},
		{name: "context canceled after rejected sync", mode: "reject", cancel: true},
		{name: "grant revoked during uncertain save confirmation", mode: "noop", confirm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newManagedFixture(t, tc.mode)
			change := f.intent(t, browserID, nil, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store, terminalSyncs := f.Store, 0
			path, err := store.path(f.scope.Session.Workspace, browserID)
			if err != nil {
				t.Fatal(err)
			}
			f.Store.syncDir = func(dir string) error {
				if err := store.sync(dir); err != nil {
					return err
				}
				if saved, err := store.load(f.scope.Session.Workspace, browserID); dir == filepath.Dir(path) &&
					err == nil && saved.Terminal != nil {
					terminalSyncs++
					if tc.confirm && terminalSyncs == 1 {
						return errors.New("fixture terminal sync acknowledgment lost")
					}
					if tc.cancel {
						cancel()
					} else {
						f.denied = true
					}
				}
				return nil
			}
			got, err := f.ChangeWorkerProvider(ctx, f.id, change)
			if providerCode(err) != "provider_unavailable" || !reflect.DeepEqual(got, backend.WorkerProviderOperation{}) {
				t.Fatalf("terminal result escaped after authority loss: %+v, %v", got, err)
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
			wantSyncs := 1
			if tc.confirm {
				wantSyncs = 2
			}
			saved, err := store.load(f.scope.Session.Workspace, browserID)
			if err != nil || saved.Terminal == nil || terminalSyncs != wantSyncs {
				t.Fatalf("terminal proof or sync steps lost: %+v, %v, syncs=%d", saved.Terminal, err, terminalSyncs)
			}
			f.denied, f.lost, f.Store = false, true, store
			got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
			if err != nil || !reflect.DeepEqual(got, saved.result()) || fixtureFile(t, f.events) != "RS" {
				t.Fatalf("restored grant did not reopen exact terminal without new frames: %+v, %v", got, err)
			}
		})
	}
}

func TestManagedPrimaryPublicationUncertainty(t *testing.T) {
	t.Run("before issue", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		store := f.Store
		f.Store.syncDir = func(dir string) error {
			if dir == store.Root {
				return errors.New("fixture interruption before issue")
			}
			return store.sync(dir)
		}
		if _, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "provider_unavailable" {
			t.Fatalf("unsaved intent appeared durable: %v", err)
		}
		if _, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "operation_not_found" {
			t.Fatalf("pre-publication interruption reserved the operation: %v", err)
		}
		f.Store = store
		if got, err := f.ChangeWorkerProvider(t.Context(), f.id, change); err != nil || got.State != "completed" ||
			fixtureFile(t, f.events) != "RS" {
			t.Fatalf("new first issue failed after storage recovered: %+v, %v", got, err)
		}
	})
	for _, terminalWrites := range []bool{false, true} {
		t.Run(strconv.FormatBool(terminalWrites), func(t *testing.T) {
			f := newManagedFixture(t, "noop")
			change := f.intent(t, browserID, nil, nil)
			var requestID string
			f.withPreflight(t, func(_ context.Context, _ Scope, _ Origin, id string) error {
				if requestID != "" {
					t.Fatal("retained recovery repeated the fresh claim check")
				}
				requestID = id
				return nil
			})
			path, _ := f.Store.path(f.scope.Session.Workspace, browserID)
			block := true
			store := f.Store
			f.Store.syncDir = func(dir string) error {
				if saved, err := store.load(f.scope.Session.Workspace, browserID); block &&
					dir == filepath.Dir(path) && err == nil && (saved.Terminal != nil) == terminalWrites {
					return errors.New("fixture directory sync interrupted")
				}
				return store.sync(dir)
			}
			if _, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "provider_unavailable" {
				t.Fatalf("uncertain publication appeared durable: %v", err)
			}
			saved, err := f.Store.load(f.scope.Session.Workspace, browserID)
			if err != nil || requestID == "" || saved.Request.RequestID != requestID {
				t.Fatalf("uncertain publication changed the original native ID: %+v, %v", saved, err)
			}
			if _, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "provider_unavailable" {
				t.Fatalf("read returned uncertain evidence: %v", err)
			}
			block = false
			got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
			state, frames := "recovery_required", "L"
			if terminalWrites {
				state, frames = "completed", "RS"
			}
			if err != nil || got.State != state || fixtureFile(t, f.events) != frames {
				t.Fatalf("uncertain retry: %+v, %v, frames %q", got, err, fixtureFile(t, f.events))
			}
		})
	}
}

func TestManagedPrimaryFirstPublicationCannotReplaceAcrossSlugs(t *testing.T) {
	f := newManagedFixture(t, "noop")
	change := f.intent(t, browserID, nil, nil)
	a, err := f.admit(t.Context(), f.id, Change)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	view, err := a.observe(t.Context(), f.id, true)
	if err != nil {
		t.Fatal(err)
	}
	defer view.client.Close()
	saved, err := view.issue(a.Scope, change)
	if err != nil {
		t.Fatal(err)
	}
	other := saved
	other.Scope.Session.Slug = "2026-12-11-other-primary"
	other.Requested.ExpectedRevision = view.snapshot(other.Scope).Revision
	calls := make(chan error, 2)
	go func() { calls <- f.Store.save(nil, saved) }()
	go func() { calls <- f.Store.save(nil, other) }()
	first, second := <-calls, <-calls
	if first == nil {
		first, second = second, first
	}
	if !errors.Is(first, os.ErrExist) || second != nil {
		t.Fatalf("first publication replaced an existing record: %v, %v", first, second)
	}
	got, err := f.Store.load(f.scope.Session.Workspace, browserID)
	if err != nil || !reflect.DeepEqual(got, saved) && !reflect.DeepEqual(got, other) {
		t.Fatalf("first publication lost both complete records: %+v, %v", got, err)
	}
}

// The peer is a separate process so attestation exercises SO_PEERCRED and
// F_GETLK. It answers only the private protocol against disposable fixture data.
func TestManagedPrimaryPeer(t *testing.T) {
	dir := os.Getenv("MANAGED_PRIMARY_FIXTURE")
	if dir == "" {
		t.Skip("subprocess fixture")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", fd.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(address, 0600); err != nil {
		t.Fatal(err)
	}
	mode := os.Getenv("MANAGED_PRIMARY_MODE")
	peer := fixturePeer{mode: mode, model: "first", effort: "low", sequence: 4, receipts: make(map[string]wire)}
	_, _ = os.Stdout.WriteString("R")
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		peer.serve(t, conn)
		_ = conn.Close()
	}
}

type wire map[string]any

type fixturePeer struct {
	mode, model, effort string
	sequence            int
	receipts            map[string]wire
}

func (p fixturePeer) revision() string { return fmt.Sprintf("%064x", p.sequence) }

func (p *fixturePeer) serve(t *testing.T, conn *net.UnixConn) {
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if hello := readFixture(t, conn); hello["type"] != "hello" {
		t.Fatal("expected hello")
	}
	features := []string{"observe", "control", "receipts"}
	if p.mode != "old owner" {
		features = append(features, "select_primary")
	}
	if !writeFixture(t, conn, wire{"type": "capabilities", "version": 1, "session": nativeRoot, "instance": nativeOwner, "features": features}) {
		return
	}
	if !writeFixture(t, conn, wire{"type": "state", "state": wire{"seq": p.sequence, "end": 200 * p.sequence,
		"sha256": p.revision(), "schema": 4, "active": false, "provider": "gateway", "model": p.model, "effort": p.effort,
		"service_tier": "", "settings_revision": p.revision()}}) {
		return
	}
	switch request := readFixture(t, conn); request["type"] {
	case nil:
		return
	case "receipt":
		countFixture(t, "L")
		id := request["id"].(string)
		reply := p.receipts[id]
		if reply == nil {
			reply = wire{"type": "result", "id": id, "status": "unknown"}
		}
		writeFixture(t, conn, reply)
	case "reserve":
		p.selectPrimary(t, conn)
	default:
		t.Fatalf("unexpected first frame: %v", request)
	}
}

func (p *fixturePeer) selectPrimary(t *testing.T, conn *net.UnixConn) {
	countFixture(t, "R")
	dir := fixtureFile(t, os.Getenv("MANAGED_PRIMARY_ISSUE"))
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("controller reserved before private issue: %v", err)
	}
	if p.mode == "busy" {
		writeFixture(t, conn, wire{"type": "error", "message": "session already has a controller or reservation"})
		return
	}
	writeFixture(t, conn, wire{"type": "reserved", "generation": 7})
	if commit := readFixture(t, conn); commit["type"] != "commit" || commit["generation"] != float64(7) {
		t.Fatal("controller was not committed on same FD")
	}
	writeFixture(t, conn, wire{"type": "bound", "generation": 7, "unrouted_drafts": false})
	request := readFixture(t, conn)
	// The exact selection request has no access-program option.
	if len(request) != 9 || request["type"] != "select_primary" || request["session"] != nativeRoot || request["instance"] != nativeOwner ||
		request["expected_settings_revision"] != p.revision() || request["provider"] != "gateway" || request["generation"] != float64(7) {
		t.Fatalf("selection changed from observed identity: %v", request)
	}
	id := request["id"].(string)
	var issued bool
	for _, file := range files {
		var saved record
		if err := json.Unmarshal([]byte(fixtureFile(t, file)), &saved); err == nil &&
			saved.Request.RequestID == id && saved.Terminal == nil &&
			saved.Request.Target.Model == request["model"] && saved.Request.Target.Effort == request["effort"] {
			issued = true
		}
	}
	if !issued {
		t.Fatal("selection has no matching issued intent")
	}
	countFixture(t, "S")
	expected := wire{"session": nativeRoot, "instance": nativeOwner, "settings_revision": p.revision(),
		"provider": request["provider"], "model": request["model"], "effort": request["effort"]}
	reply := wire{"type": "result", "id": id, "operation": "select_primary", "expected": expected}
	switch p.mode {
	case "id-only":
		writeFixture(t, conn, wire{"type": "error", "id": id, "message": "private diagnostic"})
		return
	case "reject", "unknown", "malformed":
		reply["status"], reply["seq"], reply["event"], reply["draft_cleared"] = p.mode, 0, "private diagnostic", 0
		if p.mode == "reject" {
			reply["status"] = "rejected"
		}
		if p.mode == "malformed" {
			expected["instance"] = strings.Repeat("a", 32)
			reply["status"] = "rejected"
		}
		writeFixture(t, conn, reply)
		return
	case "pending", "pending-lost":
		reply["status"] = "pending"
		writeFixture(t, conn, reply)
		if p.mode == "pending-lost" {
			p.receipts[id] = reply
			return
		}
	}
	model, effort := request["model"].(string), request["effort"].(string)
	changed := model != p.model || effort != p.effort
	reply["seq"], reply["event"] = 0, ""
	if changed {
		p.sequence += 2
		p.model, p.effort = model, effort
		reply["seq"], reply["event"] = p.sequence-1, "model_selection_changed"
	}
	reply["status"], reply["changed"], reply["draft_cleared"] = "committed", changed, 0
	reply["settings_revision"] = p.revision()
	reply["applied"] = wire{"provider": "gateway", "model": model, "effort": effort}
	reply["boundary"] = wire{"seq": p.sequence, "end": 200 * p.sequence, "sha256": p.revision()}
	p.receipts[id] = reply
	if p.mode != "loss" {
		writeFixture(t, conn, reply)
	}
}

func countFixture(t *testing.T, letter string) {
	t.Helper()
	f, err := os.OpenFile(os.Getenv("MANAGED_PRIMARY_EVENTS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(letter)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

func writeFixture(t *testing.T, conn *net.UnixConn, fields wire) bool {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 24+len(body))
	copy(frame, "SV\x01\x01")
	binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(body)))
	binary.LittleEndian.PutUint64(frame[16:24], uint64(len(body)))
	copy(frame[24:], body)
	_, err = conn.Write(frame)
	return err == nil
}

func readFixture(t *testing.T, conn *net.UnixConn) wire {
	t.Helper()
	var frame [24]byte
	if _, err := io.ReadFull(conn, frame[:]); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	size := binary.LittleEndian.Uint32(frame[4:8])
	if string(frame[:4]) != "SV\x01\x01" || size <= 16 || size > 4096 ||
		binary.LittleEndian.Uint64(frame[8:16]) != 0 || binary.LittleEndian.Uint64(frame[16:24]) != uint64(size-16) {
		t.Fatal("bad fixture frame")
	}
	data := make([]byte, size-16)
	if _, err := io.ReadFull(conn, data); err != nil {
		t.Fatal(err)
	}
	var fields wire
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

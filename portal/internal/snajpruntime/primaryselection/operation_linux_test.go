//go:build linux

package primaryselection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const (
	browserID    = "01234567-89ab-cdef-0123-456789abcdef"
	browserNext  = "11234567-89ab-cdef-0123-456789abcdef"
	browserThird = "91234567-89ab-cdef-0123-456789abcdef"
	hostID       = "21234567-89ab-cdef-0123-456789abcdef"
	hostRequest  = "31234567-89ab-cdef-0123-456789abcdef"
	workerID     = "41234567-89ab-cdef-0123-456789abcdef"
	nativeRoot   = "5123456789abcdef0123456789abcdef"
	nativeOwner  = "6123456789abcdef0123456789abcdef"
)

type managedFixture struct {
	Client
	scope         Scope
	id            backend.Identity
	live          LiveLead
	catalog       Catalog
	lost          bool
	denied        bool
	deniedAccess  map[Access]bool
	accesses      []Access
	events        string
	pairedBefore  func(context.Context) error
	pairedCheck   func(context.Context, string) error
	pairedPhases  []string
	pairedRelease []string
	observations  string
	checkCalls    int
	afterCheck    func(int)
}

func newManagedFixture(t *testing.T, mode string) *managedFixture {
	return newManagedSelectionFixture(t, mode, false, "")
}

func newSelectableManagedFixture(t *testing.T, mode, policy string) *managedFixture {
	return newManagedSelectionFixture(t, mode, true, policy)
}

func newManagedSelectionFixture(t *testing.T, mode string, managed bool, policy string) *managedFixture {
	t.Helper()
	home, workspace := t.TempDir(), t.TempDir()
	scope := Scope{Session: agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-11-managed-primary", Incarnation: strings.Repeat("a", 64)},
		DeletionEpoch: strings.Repeat("b", 64), ReceiptID: strings.Repeat("c", 64), ReceiptSHA256: strings.Repeat("d", 64),
		LeadIncarnation: strings.Repeat("e", 64), NativeSessionID: nativeRoot, BindingRevision: 3}
	instance := filepath.Join(home, "instances", hostID)
	member := filepath.Join(instance, "members", "lead")
	dotdir := filepath.Join(member, "dotdir")
	dir := filepath.Join(dotdir, "sessions", nativeRoot)
	working := filepath.Join(workspace, "work", scope.Session.Slug)
	auth := filepath.Join(home, "auth")
	app := filepath.Join(home, "app")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, working, auth} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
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
	observations := filepath.Join(home, "observations")
	validator := filepath.Join(home, "issue-witness")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	child := exec.CommandContext(ctx, exe, "-test.run=^TestManagedPrimaryPeer$")
	child.Env = []string{"MANAGED_PRIMARY_FIXTURE=" + dir, "MANAGED_PRIMARY_MODE=" + mode,
		"MANAGED_PRIMARY_POLICY=" + policy,
		"MANAGED_PRIMARY_EVENTS=" + events, "MANAGED_PRIMARY_ISSUE=" + validator,
		"MANAGED_PRIMARY_OBSERVATIONS=" + observations,
		"MANAGED_PRIMARY_EXECUTABLE=" + filepath.Join(app, "bin", "snajpagent"),
		"MANAGED_PRIMARY_AUTHORITY=" + filepath.Join(home, "paired-authority"),
		"MANAGED_PRIMARY_SLUG=" + scope.Session.Slug}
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
	config := []byte("[provider gateway]\nname = fixture\n")
	configSHA := sha256.Sum256(config)
	configDigest := hex.EncodeToString(configSHA[:])
	configPath := filepath.Join(member, "config-"+workerID+".ini")
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	workerRequest := supervisor.WorkerRequest{ID: workerID, Member: "lead", Action: supervisor.WorkerStart,
		WorkingDirectory: working, ConfigDigest: configDigest, Name: "fixture managed lead"}
	if managed {
		workerRequest.ManagedNewV1 = strings.Repeat("7", 64)
		workerRequest.AllowPrimarySelection = true
	}
	if policy == "fixed-full" || policy == "fixed-full-update" {
		workerRequest.AllowPrimarySelection = false
		workerRequest.FixedPrimarySelection = true
		workerRequest.NativeTeamFallback = true
		workerRequest.IRCControl = true
		workerRequest.GoalPolicyV1 = true
		var err error
		workerRequest.HostContext, workerRequest.HostContextSHA256, err =
			supervisor.TeamHostContext("Lead the synthetic team.", []string{"lead", "implementer0"})
		if err != nil {
			t.Fatal(err)
		}
	}
	var previousOwner ownerlaunch.Owner
	if policy == "fixed-full-update" {
		previous := super
		previous.Descriptor.RequestID = "71234567-89ab-cdef-0123-456789abcdef"
		previous.Descriptor.AppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-managed-fixture"
		previous.InvocationID = strings.Repeat("7", 32)
		previousOwner = owner
		previousOwner.InstanceID = strings.Repeat("8", 32)
		previousOwner.PID++
		descriptor.ReplacesRequestID = previous.Descriptor.RequestID
		super.Descriptor = descriptor
		prior := workerRequest
		prior.ID = "81234567-89ab-cdef-0123-456789abcdef"
		ref, err := supervisor.LeadStageRef(previous, prior)
		if err != nil {
			t.Fatal(err)
		}
		workerRequest.Action, workerRequest.Name = supervisor.WorkerResume, ""
		workerRequest.SessionID, workerRequest.PreviousRequestID = nativeRoot, prior.ID
		workerRequest.ManagedResume = supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: previous, Worker: ref, EnvironmentDigest: strings.Repeat("a", 64)},
			Owner:       previousOwner, ReadySHA256: strings.Repeat("b", 64), UpdateOperationID: strings.Repeat("c", 64),
			Cut: "1:2:1:3:1:4:3:600:" + strings.Repeat("a", 64) + ":1:" + strings.Repeat("d", 32) + ":" + strings.Repeat("b", 32) + ".1.2.3.4",
		}
	}
	worker, err := supervisor.LeadStageRef(super, workerRequest)
	if err != nil {
		t.Fatal(err)
	}
	spec := sessionlaunch.Spec{Descriptor: descriptor, InstanceDirectory: instance, WorkspaceUID: uint32(os.Geteuid()),
		ReceiptID: scope.ReceiptID, LeadIncarnation: scope.LeadIncarnation, InitialOperationID: strings.Repeat("d", 32),
		Worker: workerRequest}
	binding := session.BackendBinding{Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: workspace, Slug: scope.Session.Slug,
		SessionIncarnation: scope.Session.Incarnation, CreationReceiptID: scope.ReceiptID, Revision: 3, State: "ready",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: scope.LeadIncarnation, NativeID: nativeRoot, State: "ready"}}}
	custody := sessionlaunch.LeadCustody{Spec: spec, Phase: sessionlaunch.InputProved, Binding: binding, Host: host.RequestRef,
		Running: host, Supervisor: super, Worker: worker, Owner: owner, Input: sessionview.Receipt{
			RequestID: spec.InitialOperationID, Sequence: 1, Status: sessionview.Committed, Event: "input_received"}}
	f := &managedFixture{scope: scope, events: events, observations: observations, deniedAccess: make(map[Access]bool),
		id: backend.Identity{BackendID: "snajpagent", ScopeKey: scope.Session.Incarnation, ConversationID: nativeRoot,
			Directory: filepath.Join(workspace, "work", scope.Session.Slug), Generation: nativeOwner},
		live: LiveLead{Custody: custody, Host: host, Supervisor: super, Worker: supervisor.WorkerWireReply{
			Outcome: supervisor.WorkerFound, Request: supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
				Operation: supervisor.WorkerWireInspect, Host: super.WorkerHost(), Worker: worker},
			Receipt: &supervisor.WorkerReceipt{RequestID: workerID, State: supervisor.WorkerReady, Owner: owner, PreviousOwner: previousOwner}}},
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
	if managed {
		launchCatalog := cloneCatalog(f.catalog)
		f.live.Selection = &SelectionLaunch{Request: ownerlaunch.Request{
			Executable: filepath.Join(app, "bin", "snajpagent"), WorkingDirectory: working,
			Dotdir: dotdir, ConfigPath: configPath, AuthDirectory: auth, Name: workerRequest.Name,
			SessionID: workerRequest.SessionID, ResumeCut: workerRequest.ManagedResume.Cut,
			UpdateOperationID: workerRequest.ManagedResume.NativeUpdateOperationID(),
			ManagedNewV1:      workerRequest.ManagedNewV1, ConfigDigest: configDigest, Cgroup: group,
			AllowPrimarySelection: workerRequest.AllowPrimarySelection,
			FixedPrimarySelection: workerRequest.FixedPrimarySelection,
			GoalPolicyV1:          workerRequest.GoalPolicyV1,
			NativeTeamFallback:    workerRequest.NativeTeamFallback, HostContextSHA256: workerRequest.HostContextSHA256,
		}, Catalog: launchCatalog, Initial: sessionview.PrimarySettings{Provider: "gateway", Model: "first", Effort: "low"}}
	}
	var lock sync.Mutex
	f.Client = Client{Store: Store{Root: home}, Admit: func(_ context.Context, id backend.Identity, access Access) (Admission, error) {
		lock.Lock()
		if f.denied || id != f.id || f.deniedAccess[access] {
			lock.Unlock()
			return Admission{}, errEvidence
		}
		f.accesses = append(f.accesses, access)
		a := Admission{Scope: f.scope, Release: lock.Unlock, Check: func(context.Context) error {
			f.checkCalls++
			if f.denied || id != f.id {
				return errEvidence
			}
			if f.afterCheck != nil {
				f.afterCheck(f.checkCalls)
			}
			return nil
		}, Live: func(context.Context) (LiveLead, error) {
			if f.lost {
				return LiveLead{}, errEvidence
			}
			if f.live.Selection != nil {
				data, err := os.ReadFile(f.live.Selection.Request.ConfigPath)
				digest := sha256.Sum256(data)
				if err != nil || hex.EncodeToString(digest[:]) != f.live.Selection.Request.ConfigDigest {
					return LiveLead{}, errEvidence
				}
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

func (f *managedFixture) useProvisionedSelectionStore(t *testing.T) {
	t.Helper()
	const workspaceName = "managed-primary-fixture"
	scope := inputdelivery.ManagedProvisionScope{
		WorkspaceName: workspaceName,
		Workspace:     f.scope.Session.Workspace,
		StoreVersion:  2,
	}
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(f.Store.Root, scope.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	gate := func(ctx context.Context, run func() error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return run()
	}
	store, err := inputdelivery.ProvisionManaged(t.Context(), f.Store.Root, scope, gate,
		func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if got != scope {
				return errEvidence
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.Store.Managed = &ManagedStorage{WorkspaceName: workspaceName}
	if err := os.WriteFile(filepath.Join(f.Store.Root, "issue-witness"),
		[]byte("sqlite:"+inputdelivery.ManagedPath(f.Store.Root, scope.Workspace)), 0600); err != nil {
		t.Fatal(err)
	}
}

func managedSelectionRowCount(t *testing.T, f *managedFixture) int {
	t.Helper()
	path := inputdelivery.ManagedPath(f.Store.Root, f.scope.Session.Workspace)
	database, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var count int
	if err := database.QueryRow("SELECT count(*) FROM managed_attempts WHERE kind='selection'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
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

type managedProviderVerifier struct {
	fixture *managedFixture
	expect  backend.Identity
	seen    []backend.Identity
}

func (v *managedProviderVerifier) Verify(ctx context.Context, id backend.Identity) error {
	v.seen = append(v.seen, id)
	if err := ctx.Err(); err != nil {
		return err
	}
	if v.fixture.denied || id != v.expect {
		return errEvidence
	}
	return nil
}

type managedProviderHandler struct {
	http.Handler
	verifier *managedProviderVerifier
	resolved []conversation.ResolveRequest
	releases int
}

func newManagedProviderHandler(t *testing.T, f *managedFixture, client Client, id backend.Identity) *managedProviderHandler {
	t.Helper()
	result := &managedProviderHandler{verifier: &managedProviderVerifier{fixture: f, expect: f.id}}
	lock := conversation.NewMutationLock()
	handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
		AllowedOrigins: []string{"https://portal.test"}, Logger: log.New(io.Discard, "", 0),
		Resolver: conversation.BackendResolverFunc(func(_ context.Context, request conversation.ResolveRequest) (conversation.BackendTarget, error) {
			if request.ID != "managed-primary" {
				return conversation.BackendTarget{}, errEvidence
			}
			valid := request.Operation == "worker-provider" &&
				(request.Method == http.MethodGet && !request.Mutation || request.Method == http.MethodPost && request.Mutation) ||
				(request.Operation == "worker-provider/models" || request.Operation == "worker-provider/operation") &&
					request.Method == http.MethodGet && !request.Mutation
			if !valid {
				return conversation.BackendTarget{}, errEvidence
			}
			result.resolved = append(result.resolved, request)
			return conversation.BackendTarget{Identity: id,
				Operations:   backend.Operations{Verify: result.verifier, WorkerProvider: client},
				Capabilities: conversation.Capabilities{WorkerProvider: true}, MutationLock: lock,
				Release: func() { result.releases++ }}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	result.Handler = handler
	return result
}

func managedProviderHTTP(h http.Handler, method, route, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/codex/conversations/managed-primary/"+route, strings.NewReader(body))
	request.Header.Set("Origin", "https://portal.test")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	return response
}

func decodeManagedProvider[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if response.Code != status {
		t.Fatalf("provider response = %d %s", response.Code, response.Body.String())
	}
	var result T
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode provider response: %v", err)
	}
	return result
}

func managedProviderBody(t *testing.T, change backend.WorkerProviderChange) string {
	t.Helper()
	data, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func addSecondProvider(f *managedFixture) (Profile, backend.Model) {
	source := Source{Provider: "fixture-second-gateway", EndpointSHA256: strings.Repeat("9", 64), Protocol: "responses"}
	model := backend.Model{ID: "second-profile-model", Model: "second-profile-model", DisplayName: "Second profile model",
		DefaultReasoningEffort: "high", SupportedReasoningEfforts: []backend.ReasoningEffortOption{{ReasoningEffort: "high"}}}
	profile := Profile{Choice: backend.ProviderChoice{ID: "approved-second", Label: "Second fixture profile"},
		Source: source, Models: []backend.Model{model}}
	f.catalog.Revision = "catalog-2"
	f.catalog.Profiles = append(f.catalog.Profiles, profile)
	f.catalog.Loaded = append(f.catalog.Loaded, LoadedModel{Source: source, Model: model.Model, Efforts: []string{"high"}})
	if f.live.Selection != nil {
		launch := cloneSelectionLaunch(*f.live.Selection)
		revision := launch.Catalog.SettingsRevision
		launch.Catalog = cloneCatalog(f.catalog)
		launch.Catalog.SettingsRevision = revision
		f.live.Selection = &launch
	}
	return profile, model
}

func TestManagedPrimaryUsesPublishedSuccessorAndOriginalScope(t *testing.T) {
	f := newSelectableManagedFixture(t, "noop", "")
	live := f.live
	lead := &live.Custody
	original := lead.Owner
	live.OriginalBinding = lead.Binding
	lead.Binding.Revision++
	lead.Binding.Conversations = append(slices.Clone(lead.Binding.Conversations), session.BackendConversation{
		Address: "implementer0", State: "ready", Incarnation: strings.Repeat("3", 64), NativeID: strings.Repeat("3", 32),
	})
	// This proof test never opens the executable. Give the predecessor
	// descriptor the canonical store path required by the staged Resume.
	live.Supervisor.Descriptor.AppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-managed-fixture"
	previousHost, previousWorker := live.Supervisor, lead.Worker
	live.Host.RequestID = "71234567-89ab-cdef-0123-456789abcdef"
	live.Host.InvocationID = strings.Repeat("7", 32)
	live.Supervisor.Descriptor.RequestID = live.Host.RequestID
	live.Supervisor.Descriptor.ReplacesRequestID = previousHost.Descriptor.RequestID
	live.Supervisor.InvocationID = live.Host.InvocationID
	lead.Spec.Descriptor, lead.Supervisor = live.Supervisor.Descriptor, live.Supervisor
	lead.Host, lead.Running = live.Host.RequestRef, live.Host
	lead.Owner.InstanceID = strings.Repeat("8", 32)
	lead.Owner.PID++
	worker := &lead.Spec.Worker
	worker.ID = "81234567-89ab-cdef-0123-456789abcdef"
	worker.Action, worker.Name, worker.SessionID = supervisor.WorkerResume, "", original.SessionID
	worker.PreviousRequestID, worker.AllowPrimarySelection = previousWorker.RequestID, true
	worker.ManagedResume = supervisor.ManagedResumeProjection{
		Predecessor: supervisor.ManagedResumePredecessor{Host: previousHost, Worker: previousWorker, EnvironmentDigest: strings.Repeat("a", 64)},
		Owner:       original, ReadySHA256: strings.Repeat("b", 64),
		Cut: "1:2:1:3:1:4:8:90:" + strings.Repeat("a", 64) + ":1:" + lead.Spec.InitialOperationID,
	}
	ref, err := supervisor.LeadStageRef(live.Supervisor, *worker)
	if err != nil {
		t.Fatal(err)
	}
	lead.Worker, live.Worker.Request.Worker = ref, ref
	live.Worker.Request.Host = live.Supervisor.WorkerHost()
	live.Worker.Receipt = &supervisor.WorkerReceipt{RequestID: worker.ID, State: supervisor.WorkerReady,
		Owner: lead.Owner, PreviousOwner: original}
	launch := cloneSelectionLaunch(*live.Selection)
	launch.Catalog.Owner = lead.Owner
	launch.Request.Executable = filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	launch.Request.Name, launch.Request.SessionID, launch.Request.ResumeCut = "", worker.SessionID, worker.ManagedResume.Cut
	launch.Request.ConfigPath = filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "config-"+worker.ID+".ini")
	live.Selection = &launch

	origin, err := originalLead(f.scope, live)
	if err != nil || origin.Owner != lead.Owner || origin.Owner == original {
		t.Fatalf("current owner with original scope = %+v, %v", origin, err)
	}
	if _, err := selectionLaunch(live, origin); err != nil {
		t.Fatalf("exact successor launch: %v", err)
	}
	for name, change := range map[string]func(*LiveLead){
		"wrong previous owner":    func(bad *LiveLead) { bad.Worker.Receipt.PreviousOwner = ownerlaunch.Owner{} },
		"wrong replacement":       func(bad *LiveLead) { bad.Custody.Spec.Descriptor.ReplacesRequestID = "" },
		"wrong staged session":    func(bad *LiveLead) { bad.Custody.Spec.Worker.SessionID = strings.Repeat("c", 32) },
		"unproved original scope": func(bad *LiveLead) { bad.OriginalBinding = session.BackendBinding{} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := live
			receipt := *bad.Worker.Receipt
			bad.Worker.Receipt = &receipt
			change(&bad)
			if _, err := originalLead(f.scope, bad); err == nil {
				t.Fatal("accepted contradictory successor custody")
			}
		})
	}
	launch.Request.ResumeCut = ""
	if _, err := selectionLaunch(live, origin); err == nil {
		t.Fatal("accepted a launch without the staged Resume cut")
	}
}

func TestManagedPrimarySharedProviderHandler(t *testing.T) {
	t.Run("all four methods retain exact explicit selection", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		profile, model := addSecondProvider(f)
		h := newManagedProviderHandler(t, f, f.Client, f.id)
		state := decodeManagedProvider[backend.WorkerProviderState](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
		if state.DefaultProviderID != "" || state.Inherited || state.ProviderID != "approved-gateway" ||
			state.Model != "first" || state.ReasoningEffort != "low" {
			t.Fatalf("explicit gateway state: %+v", state)
		}
		models := decodeManagedProvider[[]backend.Model](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider/models?providerId="+profile.Choice.ID, ""), http.StatusOK)
		if len(models) != 1 || models[0].Model != model.Model || len(models[0].SupportedReasoningEfforts) != 1 ||
			models[0].SupportedReasoningEfforts[0].ReasoningEffort != "high" {
			t.Fatalf("second profile models: %+v", models)
		}
		high := "high"
		change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: state.Revision,
			ProviderID: &profile.Choice.ID, Model: &model.Model, ReasoningEffort: &high}
		operation := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, change)), http.StatusOK)
		if operation.State != "completed" || !reflect.DeepEqual(operation.Requested, change) || operation.Applied == nil ||
			operation.Applied.ProviderID != profile.Choice.ID || operation.Applied.Model != model.Model ||
			operation.Applied.ReasoningEffort != high {
			t.Fatalf("explicit selection result: %+v", operation)
		}
		read := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""), http.StatusOK)
		if !reflect.DeepEqual(read, operation) || !reflect.DeepEqual(f.accesses,
			[]Access{ReadSelection, ReadModels, Change, ReadOperation}) || fixtureFile(t, f.events) != "RS" ||
			len(h.resolved) != 4 || len(h.verifier.seen) != 4 || h.releases != 4 {
			t.Fatalf("shared method pairing lost identity or effects: read=%+v accesses=%v frames=%q resolved=%d verified=%d released=%d",
				read, f.accesses, fixtureFile(t, f.events), len(h.resolved), len(h.verifier.seen), h.releases)
		}
		for _, id := range h.verifier.seen {
			if id != f.id {
				t.Fatalf("handler substituted identity: %+v", id)
			}
		}
	})

	t.Run("omission no-op replay and invalid inheritance", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		addSecondProvider(f)
		h := newManagedProviderHandler(t, f, f.Client, f.id)
		state := decodeManagedProvider[backend.WorkerProviderState](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
		provider := "approved-gateway"
		change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: state.Revision, ProviderID: &provider}
		body := managedProviderBody(t, change)
		first := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", body), http.StatusOK)
		if first.State != "completed" || first.Applied == nil || first.Applied.Revision != state.Revision ||
			first.Requested.Model != nil || first.Requested.ReasoningEffort != nil {
			t.Fatalf("omitted no-op result: %+v", first)
		}
		for _, response := range []*httptest.ResponseRecorder{
			managedProviderHTTP(h, http.MethodPost, "worker-provider", body),
			managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""),
		} {
			if got := decodeManagedProvider[backend.WorkerProviderOperation](t, response, http.StatusOK); !reflect.DeepEqual(got, first) {
				t.Fatalf("no-op replay changed receipt: %+v", got)
			}
		}
		inherit := backend.WorkerProviderChange{OperationID: browserNext, ExpectedRevision: state.Revision, Inherit: true}
		if response := managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, inherit)); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_target") {
			t.Fatalf("inheritance result = %d %s", response.Code, response.Body.String())
		}
		changedModel := "second"
		conflict := change
		conflict.Model = &changedModel
		if response := managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, conflict)); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "operation_conflict") {
			t.Fatalf("changed replay = %d %s", response.Code, response.Body.String())
		}
		if fixtureFile(t, f.events) != "RS" {
			t.Fatalf("replay or refusal repeated the effect: %q", fixtureFile(t, f.events))
		}
	})

	t.Run("stale revision survives ABA", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		profile, model := addSecondProvider(f)
		h := newManagedProviderHandler(t, f, f.Client, f.id)
		original := decodeManagedProvider[backend.WorkerProviderState](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
		high := "high"
		toSecond := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: original.Revision,
			ProviderID: &profile.Choice.ID, Model: &model.Model, ReasoningEffort: &high}
		second := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, toSecond)), http.StatusOK)
		gateway, first, low := "approved-gateway", "first", "low"
		toGateway := backend.WorkerProviderChange{OperationID: browserNext, ExpectedRevision: second.Applied.Revision,
			ProviderID: &gateway, Model: &first, ReasoningEffort: &low}
		back := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, toGateway)), http.StatusOK)
		if back.Applied == nil || back.Applied.ProviderID != gateway || back.Applied.Revision == original.Revision {
			t.Fatalf("ABA did not advance exact revision: original=%+v back=%+v", original, back)
		}
		stale := toSecond
		stale.OperationID = browserThird
		response := managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, stale))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "stale_revision") ||
			fixtureFile(t, f.events) != "RSRS" {
			t.Fatalf("stale ABA request = %d %s frames=%q", response.Code, response.Body.String(), fixtureFile(t, f.events))
		}
	})

	t.Run("lost replies recover passively across restart", func(t *testing.T) {
		f := newManagedFixture(t, "loss")
		profile, model := addSecondProvider(f)
		h := newManagedProviderHandler(t, f, f.Client, f.id)
		state := decodeManagedProvider[backend.WorkerProviderState](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
		high := "high"
		firstChange := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: state.Revision,
			ProviderID: &profile.Choice.ID, Model: &model.Model, ReasoningEffort: &high}
		issued := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, firstChange)), http.StatusOK)
		if issued.State != "recovery_required" || issued.Applied != nil || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("lost first reply: %+v frames=%q", issued, fixtureFile(t, f.events))
		}
		first := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""), http.StatusOK)
		if first.State != "completed" || first.Applied == nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("passive first recovery: %+v frames=%q", first, fixtureFile(t, f.events))
		}
		gateway, firstModel, low := "approved-gateway", "first", "low"
		laterChange := backend.WorkerProviderChange{OperationID: browserNext, ExpectedRevision: first.Applied.Revision,
			ProviderID: &gateway, Model: &firstModel, ReasoningEffort: &low}
		later := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, laterChange)), http.StatusOK)
		if later.State != "recovery_required" {
			t.Fatalf("later lost reply: %+v", later)
		}
		later = decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserNext, ""), http.StatusOK)
		if later.State != "completed" || later.Applied == nil || fixtureFile(t, f.events) != "RSLRSL" {
			t.Fatalf("later passive recovery: %+v frames=%q", later, fixtureFile(t, f.events))
		}

		reopened := Client{Store: Store{Root: f.Store.Root}, Admit: f.Client.Admit}
		f.lost = true
		f.deniedAccess[Change] = true
		restart := newManagedProviderHandler(t, f, reopened, f.id)
		historical := decodeManagedProvider[backend.WorkerProviderOperation](t,
			managedProviderHTTP(restart, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""), http.StatusOK)
		if !reflect.DeepEqual(historical, first) || len(f.accesses) == 0 ||
			f.accesses[len(f.accesses)-1] != ReadOperation ||
			fixtureFile(t, f.events) != "RSLRSL" {
			t.Fatalf("cold historical read used live control: %+v accesses=%v frames=%q",
				historical, f.accesses, fixtureFile(t, f.events))
		}
		f.lost = false
		denied := laterChange
		denied.OperationID = browserThird
		denied.ExpectedRevision = later.Applied.Revision
		beforeDenied := len(f.accesses)
		response := managedProviderHTTP(restart, http.MethodPost, "worker-provider", managedProviderBody(t, denied))
		var disposition map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &disposition); err != nil {
			t.Fatalf("decode withdrawn write: %v", err)
		}
		if response.Code != http.StatusServiceUnavailable || disposition["code"] != "provider_unavailable" ||
			len(f.accesses) != beforeDenied || fixtureFile(t, f.events) != "RSLRSL" {
			t.Fatalf("withdrawn write = %d %s accesses=%v frames=%q",
				response.Code, response.Body.String(), f.accesses, fixtureFile(t, f.events))
		}
		if _, err := f.Store.load(f.scope.Session.Workspace, browserThird); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("withdrawn write issued an operation: %v", err)
		}
		crossed := f.id
		crossed.Generation = strings.Repeat("7", 32)
		wrong := newManagedProviderHandler(t, f, reopened, crossed)
		if response := managedProviderHTTP(wrong, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""); response.Code != http.StatusNotFound || fixtureFile(t, f.events) != "RSLRSL" {
			t.Fatalf("crossed identity disclosed result: %d %s", response.Code, response.Body.String())
		}
		f.denied = true
		before := len(f.accesses)
		if response := managedProviderHTTP(restart, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""); response.Code != http.StatusNotFound || len(f.accesses) != before || fixtureFile(t, f.events) != "RSLRSL" {
			t.Fatalf("withdrawn read disclosed result: %d %s", response.Code, response.Body.String())
		}
	})
}

func TestManagedPrimaryUpdateDeliverySelection(t *testing.T) {
	f := newSelectableManagedFixture(t, "noop", "fixed-full")
	f.useProvisionedSelectionStore(t)
	f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
	ctx := t.Context()
	model, effort := "second", "high"
	for _, id := range []string{browserID, browserNext} {
		result, err := f.ChangeWorkerProvider(ctx, f.id, f.intent(t, id, &model, &effort))
		if err != nil || result.State != "completed" {
			t.Fatalf("Save failed: %v, %s", err, result.State)
		}
		model, effort = "first", "low"
	}
	insideGate := false
	store, err := inputdelivery.OpenProvisionedManaged(ctx, f.Store.Root, inputdelivery.ManagedProvisionScope{
		WorkspaceName: f.Store.Managed.WorkspaceName, Workspace: f.scope.Session.Workspace, StoreVersion: 2,
	}, func(_ context.Context, run func() error) error {
		insideGate = true
		defer func() { insideGate = false }()
		return run()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	previous := f.live.Custody
	unexpected := func() (sessionlaunch.WriterContinuity, error) {
		t.Fatal("current settings read opened a resume chain")
		return sessionlaunch.WriterContinuity{}, errEvidence
	}
	want, err := ReadAppliedSelection(ctx, store, f.scope, previous, unexpected)
	if err != nil || want.OperationID != browserNext || want.Settings.Model != "first" {
		t.Fatal("failed to read the latest selection before replacement", err)
	}
	current := previous
	current.Owner.InstanceID = strings.Repeat("3", 32)
	current.Spec.Worker.ManagedResume = supervisor.ManagedResumeProjection{
		Owner: previous.Owner, UpdateOperationID: strings.Repeat("a", 64),
		Cut: "1:2:1:3:1:4:10:2000:" + strings.Repeat("a", 64) + ":1:" + previous.Spec.InitialOperationID,
	}
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: previous.Owner, Sequence: 10, End: 2000, SHA256: strings.Repeat("a", 64),
	}}
	binding := previous.Binding
	binding.Revision = 5
	binding.Conversations = append(slices.Clone(binding.Conversations), session.BackendConversation{Address: "implementer0"})
	issuer := sessionlaunch.WriterInterval{Owner: previous.Owner, Worker: previous.Worker, Supervisor: previous.Supervisor,
		ControlGroup: previous.Supervisor.ControlGroup, Binding: binding, Outgoing: &seal}
	chain := func() sessionlaunch.WriterContinuity {
		return sessionlaunch.WriterContinuity{Owner: current.Owner, Intervals: []sessionlaunch.WriterInterval{
			issuer, {Owner: current.Owner, Incoming: &seal},
		}}
	}
	reads := 0
	got, err := ReadAppliedSelection(ctx, store, f.scope, current, func() (sessionlaunch.WriterContinuity, error) {
		if insideGate {
			t.Fatal("read the resume chain under the selection store gate")
		}
		reads++
		return chain(), nil
	})
	if err != nil || got != want || reads != 1 {
		t.Fatalf("after replacement got %+v, %v with %d chain reads", got, err, reads)
	}
	for name, change := range map[string]func(*sessionlaunch.WriterContinuity){
		"wrong successor": func(c *sessionlaunch.WriterContinuity) { c.Owner = previous.Owner },
		"wrong worker":    func(c *sessionlaunch.WriterContinuity) { c.Intervals[0].Worker.Digest = "" },
		"wrong host":      func(c *sessionlaunch.WriterContinuity) { c.Intervals[0].Supervisor.InvocationID = "" },
		"wrong receipt":   func(c *sessionlaunch.WriterContinuity) { c.Intervals[0].Binding.CreationReceiptID = "" },
		"unsealed":        func(c *sessionlaunch.WriterContinuity) { c.Intervals[0].Outgoing = nil },
		"before issuer":   func(c *sessionlaunch.WriterContinuity) { c.Intervals[0].Incoming = &seal },
		"after issuer": func(c *sessionlaunch.WriterContinuity) {
			short := seal
			short.Sequence = want.Sequence - 1
			c.Intervals[0].Outgoing = &short
		},
	} {
		bad := chain()
		change(&bad)
		if _, err := ReadAppliedSelection(ctx, store, f.scope, current,
			func() (sessionlaunch.WriterContinuity, error) { return bad, nil }); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestManagedPrimaryUpdateRequiresExactRelease(t *testing.T) {
	f := newSelectableManagedFixture(t, "noop", "fixed-full-update")
	launch := f.live.Selection
	release := sessionview.UpdateResumeState{
		Status: sessionview.UpdateResumeReleased,
		UpdateResumeTarget: sessionview.UpdateResumeTarget{
			Owner:       sessionview.Identity{SessionID: nativeRoot, InstanceID: nativeOwner},
			OperationID: strings.Repeat("c", 32),
			Cut:         ownerlaunch.ResumeCutWatermark(launch.Request.ResumeCut),
		},
	}
	state := sessionview.State{UpdateResume: release, GoalPolicy: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive}}
	if err := validateManagedState(state, launch, true); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*sessionview.UpdateResumeState){
		"missing":   func(r *sessionview.UpdateResumeState) { *r = sessionview.UpdateResumeState{} },
		"held":      func(r *sessionview.UpdateResumeState) { r.Status = sessionview.UpdateResumeHeld },
		"joining":   func(r *sessionview.UpdateResumeState) { r.Status = sessionview.UpdateResumeJoining },
		"owner":     func(r *sessionview.UpdateResumeState) { r.Owner.InstanceID = nativeRoot },
		"operation": func(r *sessionview.UpdateResumeState) { r.OperationID = nativeRoot },
		"cut":       func(r *sessionview.UpdateResumeState) { r.Cut.End++ },
	} {
		bad := state
		change(&bad.UpdateResume)
		if validateManagedState(bad, launch, false) == nil || validateManagedState(bad, launch, true) == nil {
			t.Errorf("accepted %s release evidence", name)
		}
	}
	origin, err := originalLead(f.scope, f.live)
	if err != nil {
		t.Fatal(err)
	}
	launch.Request.UpdateOperationID = ""
	if _, err := selectionLaunch(f.live, origin); err == nil || validateManagedState(state, launch, false) == nil {
		t.Fatal("accepted unstaged release")
	}
}

func TestManagedFixedFullProviderHTTP(t *testing.T) {
	for _, policy := range []string{"fixed-full", "fixed-full-update"} {
		t.Run(policy, func(t *testing.T) { testManagedFixedFullProviderHTTP(t, policy) })
	}
}

func testManagedFixedFullProviderHTTP(t *testing.T, policy string) {
	f := newSelectableManagedFixture(t, "loss", policy)
	f.live.OriginalBinding = f.live.Custody.Binding
	full := f.live.OriginalBinding
	full.Revision = 5
	full.Conversations = append(slices.Clone(full.Conversations), session.BackendConversation{
		Address: "implementer0", Incarnation: strings.Repeat("a", 64),
		NativeID: strings.Repeat("b", 32), State: "ready",
	})
	f.live.Custody.Binding = full
	f.useProvisionedSelectionStore(t)
	preflights := 0
	transition := f.withPreflight(t, func(ctx context.Context, scope Scope, origin Origin, requestID string, store *inputdelivery.ManagedStore) error {
		if scope != f.scope || origin.Owner != f.live.Custody.Owner || origin.Worker != f.live.Custody.Worker ||
			!hex32.MatchString(requestID) || store == nil {
			t.Fatal("fresh claim lost the original lead and current owner")
		}
		preflights++
		return ctx.Err()
	})

	for range 2 {
		room, err := os.Open(transition)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = room.Close() })
		if err := unix.Flock(int(room.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}

	h := newManagedProviderHandler(t, f, f.Client, f.id)
	before := decodeManagedProvider[backend.WorkerProviderState](t,
		managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
	if before.Model != "first" || before.ReasoningEffort != "low" ||
		len(before.Choices) != 1 || before.ProviderID != before.Choices[0].ID {
		t.Fatal("fixed Full exposed an unexpected primary selection")
	}
	models := decodeManagedProvider[[]backend.Model](t,
		managedProviderHTTP(h, http.MethodGet, "worker-provider/models?providerId="+before.ProviderID, ""), http.StatusOK)
	if len(models) != 2 || models[1].Model != "second" || len(models[1].SupportedReasoningEfforts) != 1 ||
		models[1].SupportedReasoningEfforts[0].ReasoningEffort != "high" {
		t.Fatal("fixed Full did not expose the admitted model and effort")
	}
	model, effort := "second", "high"
	change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: before.Revision,
		ProviderID: &before.ProviderID, Model: &model, ReasoningEffort: &effort}
	first := decodeManagedProvider[backend.WorkerProviderOperation](t,
		managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, change)), http.StatusOK)
	if first.State != "recovery_required" || first.Applied != nil || preflights != 1 {
		t.Fatal("lost reply did not leave exactly one recoverable Save")
	}
	got := decodeManagedProvider[backend.WorkerProviderOperation](t,
		managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""), http.StatusOK)
	if got.State != "completed" || got.Applied == nil || !reflect.DeepEqual(got.Requested, change) ||
		got.Applied.ProviderID != before.ProviderID || got.Applied.Model != model || got.Applied.ReasoningEffort != effort ||
		got.Applied.Revision == before.Revision {
		t.Fatal("same-owner lookup did not recover the selected tuple")
	}
	after := decodeManagedProvider[backend.WorkerProviderState](t,
		managedProviderHTTP(h, http.MethodGet, "worker-provider", ""), http.StatusOK)
	if !reflect.DeepEqual(after, *got.Applied) || managedSelectionRowCount(t, f) != 1 ||
		fixtureFile(t, f.events) != "RSL" || !reflect.DeepEqual(f.live.Custody.Binding, full) {
		t.Fatal("readback changed the expanded binding or issued a second Save")
	}

	f.live.OriginalBinding.Conversations = slices.Clone(f.live.OriginalBinding.Conversations)
	f.live.OriginalBinding.Conversations[0].NativeID = strings.Repeat("c", 32)
	if response := managedProviderHTTP(h, http.MethodGet, "worker-provider", ""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("changed Ready prefix returned %d", response.Code)
	}
	f.live.OriginalBinding.Conversations[0] = full.Conversations[0]
	f.id.Generation = strings.Repeat("f", 32)
	foreign := newManagedProviderHandler(t, f, f.Client, f.id)
	change.OperationID, change.ExpectedRevision = browserNext, after.Revision
	if response := managedProviderHTTP(foreign, http.MethodPost, "worker-provider", managedProviderBody(t, change)); response.Code != http.StatusServiceUnavailable ||
		preflights != 1 || fixtureFile(t, f.events) != "RSL" || managedSelectionRowCount(t, f) != 1 {
		t.Fatal("another generation reached first publication")
	}
}

func TestManagedPrimaryResolveRechecksAdmissionAfterPeer(t *testing.T) {
	t.Run("Await peer failure and cancellation", func(t *testing.T) {
		f := newManagedFixture(t, "peer-fail")
		change := f.intent(t, browserID, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var peerErr error
		got, err, checks := func() (backend.WorkerProviderOperation, error, int) {
			a, err := f.admit(ctx, f.id, Change)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Release()
			selection, err := a.observe(ctx, f.id, true)
			if err != nil {
				t.Fatal(err)
			}
			defer selection.client.Close()
			saved, err := selection.issue(a.Scope, change)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Store.save(nil, saved); err != nil {
				t.Fatal(err)
			}
			recheck := selection.check
			checks := 0
			selection.check = func(ctx context.Context) error {
				checks++
				err := recheck(ctx)
				if checks == 3 {
					peerErr = err
					cancel()
				}
				return err
			}
			opened := &operationStore{legacy: f.Store}
			result, err := f.Client.dispatch(ctx, a, opened, selection, saved)
			return result, err, checks
		}()
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, context.Canceled) ||
			!reflect.DeepEqual(got, backend.WorkerProviderOperation{}) || checks != 3 || peerErr == nil {
			t.Fatalf("canceled result after failed peer check = %+v, %v, checks=%d peer=%v", got, err, checks, peerErr)
		}
		executable := filepath.Join(f.live.Custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
		if err := os.Symlink(mustExecutable(t), executable); err != nil {
			t.Fatalf("restore fixture executable: %v", err)
		}
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || recovered.State != "completed" || recovered.Applied == nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("fresh passive committed recovery = %+v, %v, frames=%q", recovered, err, fixtureFile(t, f.events))
		}
	})

	t.Run("passive Pending peer success and grant loss", func(t *testing.T) {
		f := newManagedFixture(t, "pending-lost")
		change := f.intent(t, browserID, nil, nil)
		issued, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || issued.State != "recovery_required" || issued.Applied != nil || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("issued unresolved selection = %+v, %v, frames=%q", issued, err, fixtureFile(t, f.events))
		}
		var peerErr error
		got, err, checks := func() (backend.WorkerProviderOperation, error, int) {
			a, err := f.admit(t.Context(), f.id, ReadOperation)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Release()
			saved, err := f.Store.load(a.Scope.Session.Workspace, browserID)
			if err != nil {
				t.Fatal(err)
			}
			view, err := a.connect(t.Context(), f.id.Generation, &saved.Origin, false)
			if err != nil {
				t.Fatal(err)
			}
			defer view.client.Close()
			if _, err := view.client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := a.check(t.Context()); err != nil {
				t.Fatal(err)
			}
			receipt, lookupErr := view.client.LookupSelectPrimaryReceipt(t.Context(), saved.Request)
			recheck := view.check
			checks := 0
			view.check = func(ctx context.Context) error {
				checks++
				peerErr = recheck(ctx)
				f.denied = true
				return peerErr
			}
			opened := &operationStore{legacy: f.Store}
			result, err := f.Client.resolve(t.Context(), a, opened, view, saved, receipt, lookupErr)
			return result, err, checks
		}()
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, errEvidence) ||
			!reflect.DeepEqual(got, backend.WorkerProviderOperation{}) || checks != 1 || peerErr != nil {
			t.Fatalf("withdrawn result after valid peer check = %+v, %v, checks=%d peer=%v", got, err, checks, peerErr)
		}
		f.denied = false
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || recovered.State != "running" || recovered.Applied != nil || fixtureFile(t, f.events) != "RSLL" {
			t.Fatalf("fresh passive Pending recovery = %+v, %v, frames=%q", recovered, err, fixtureFile(t, f.events))
		}
	})
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable
}

func (f *managedFixture) withPreflight(t *testing.T, preflight func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error) string {
	t.Helper()
	root := filepath.Join(f.Store.Root, "paired-authority")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "transition.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	admit := f.Client.Admit
	locked := func(ctx context.Context, id backend.Identity, access Access, dispatch bool) (Admission, error) {
		if dispatch && f.pairedBefore != nil {
			if err := f.pairedBefore(ctx); err != nil {
				return Admission{}, err
			}
		}
		file, err := os.Open(path)
		if err != nil {
			return Admission{}, err
		}
		mode := unix.LOCK_SH
		if access == Change && !dispatch && !f.live.Custody.Spec.Worker.FixedPrimarySelection {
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
		phase := "initial"
		if dispatch {
			phase = "dispatch"
		}
		f.pairedPhases = append(f.pairedPhases, phase)
		check := a.Check
		a.Check = func(ctx context.Context) error {
			if f.pairedCheck != nil {
				if err := f.pairedCheck(ctx, phase); err != nil {
					return err
				}
			}
			return check(ctx)
		}
		release := a.Release
		a.Release = func() {
			f.pairedRelease = append(f.pairedRelease, phase)
			release()
			runtime.Close()
			file.Close()
		}
		return a, nil
	}
	f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
		a, err := locked(ctx, id, access, false)
		if err != nil {
			return Admission{}, err
		}
		if access == Change {
			a.Preflight = preflight
			a.AdmitDispatch = func(ctx context.Context) (Admission, error) {
				return locked(ctx, id, access, true)
			}
		}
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
			transition := f.withPreflight(t, func(ctx context.Context, scope Scope, origin Origin, id string, managed *inputdelivery.ManagedStore) error {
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
	t.Run("withdrawn after peer prevents publication", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		transition := f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		peerChecks := 0
		f.Client.afterIssuePeerCheck = func() {
			peerChecks++
			f.denied = true
		}

		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, errEvidence) ||
			got.OperationID != "" || peerChecks != 1 ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial"}) ||
			!reflect.DeepEqual(f.pairedRelease, []string{"initial"}) {
			t.Fatalf("withdrawn publication = %+v, %v peer-checks=%d phases=%v releases=%v",
				got, err, peerChecks, f.pairedPhases, f.pairedRelease)
		}
		if _, err := f.Store.load(f.scope.Session.Workspace, change.OperationID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("withdrawn publication saved an issue: %v", err)
		}
		if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("withdrawn publication reached native control: %v", err)
		}
		file, err := os.Open(transition)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatalf("withdrawn publication retained transition custody: %v", err)
		}
		runtime, err := session.LockRuntimeExclusiveContext(t.Context(), filepath.Dir(transition), f.scope.Session.Slug)
		if err != nil {
			t.Fatalf("withdrawn publication retained runtime custody: %v", err)
		}
		if err := runtime.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestManagedPrimaryPairedDispatchAdmission(t *testing.T) {
	probe := func(path, slug string, free bool) error {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if free {
			if err != nil {
				return fmt.Errorf("transition EX unavailable in dispatch gap: %w", err)
			}
			if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
				return err
			}
		} else {
			if !errors.Is(err, unix.EWOULDBLOCK) {
				return fmt.Errorf("dispatch transition EX result: %w", err)
			}
			if err := unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
				return fmt.Errorf("dispatch transition SH unavailable: %w", err)
			}
		}
		runtime, runtimeErr := session.LockRuntimeExclusive(filepath.Dir(path), slug)
		if free {
			if runtimeErr != nil {
				return fmt.Errorf("runtime EX unavailable in dispatch gap: %w", runtimeErr)
			}
			return runtime.Close()
		}
		if runtime != nil {
			runtime.Close()
		}
		if !errors.Is(runtimeErr, unix.EWOULDBLOCK) {
			return fmt.Errorf("dispatch runtime EX result: %w", runtimeErr)
		}
		return nil
	}
	prepare := func(t *testing.T, mode string) (*managedFixture, *Admission, *operationStore, selection, record) {
		t.Helper()
		f := newManagedFixture(t, mode)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		a, err := f.admit(t.Context(), f.id, Change)
		if err != nil {
			t.Fatal(err)
		}
		var selected selection
		t.Cleanup(func() {
			if selected.client != nil {
				_ = selected.client.Close()
			}
			releaseAdmission(&a)
		})
		selected, err = a.observe(t.Context(), f.id, true)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := selected.issue(a.Scope, change)
		if err != nil {
			t.Fatal(err)
		}
		if a.Preflight == nil {
			t.Fatal("paired fixture omitted Preflight")
		}
		if err := a.Preflight(t.Context(), a.Scope, saved.Origin, saved.Request.RequestID, nil); err != nil {
			t.Fatal(err)
		}
		if err := a.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := selected.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := a.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.save(nil, saved); err != nil {
			t.Fatal(err)
		}
		opened := &operationStore{legacy: f.Store}
		if err := f.reenterDispatch(t.Context(), f.id, &a, &opened, selected, saved); err != nil {
			t.Fatal(err)
		}
		return f, &a, opened, selected, saved
	}

	t.Run("peer withdrawal after controller prevents selection", func(t *testing.T) {
		f, a, opened, selected, saved := prepare(t, "noop")
		check := selected.check
		checks := 0
		selected.check = func(ctx context.Context) error {
			checks++
			err := check(ctx)
			if checks == 2 {
				f.denied = true
			}
			return err
		}
		got, err := f.dispatch(t.Context(), *a, opened, selected, saved)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, errEvidence) ||
			got.OperationID != "" || checks != 2 || fixtureFile(t, f.events) != "R" {
			t.Fatalf("withdrawal inside peer check = %+v, %v, checks=%d frames=%q",
				got, err, checks, fixtureFile(t, f.events))
		}
		retained, loadErr := f.Store.load(f.scope.Session.Workspace, browserID)
		if loadErr != nil || retained.Terminal != nil || !reflect.DeepEqual(retained, saved) {
			t.Fatalf("withdrawal changed issued evidence: %+v, %v", retained, loadErr)
		}
		_ = selected.client.Close()
		releaseAdmission(a)
		if !reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch"}) {
			t.Fatalf("paired release count = %v", f.pairedRelease)
		}
		f.denied = false
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		frames := fixtureFile(t, f.events)
		if err != nil || recovered.State != "recovery_required" || recovered.Applied != nil ||
			frames != "R" && frames != "RL" ||
			!reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch", "initial"}) {
			t.Fatalf("withdrawn selection passive recovery = %+v, %v frames=%q releases=%v",
				recovered, err, frames, f.pairedRelease)
		}
	})

	t.Run("failed controller acquire skips later peer comparison", func(t *testing.T) {
		f, a, opened, selected, saved := prepare(t, "busy")
		check := selected.check
		checks := 0
		selected.check = func(ctx context.Context) error {
			checks++
			return check(ctx)
		}
		got, err := f.dispatch(t.Context(), *a, opened, selected, saved)
		if err != nil || got.State != "failed" || got.Reason != "selection_not_entered" || checks != 1 ||
			fixtureFile(t, f.events) != "R" {
			t.Fatalf("busy controller = %+v, %v, checks=%d frames=%q", got, err, checks, fixtureFile(t, f.events))
		}
		releaseAdmission(a)
		if !reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch"}) {
			t.Fatalf("busy release count = %v", f.pairedRelease)
		}
	})

	t.Run("paired fresh issue requires preflight", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		admit := f.Client.Admit
		f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
			a, err := admit(ctx, id, access)
			if access == Change {
				a.Preflight = nil
			}
			return a, err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial"}) {
			t.Fatalf("paired issue without preflight = %+v, %v phases=%v", got, err, f.pairedPhases)
		}
		if _, err := f.Store.load(f.scope.Session.Workspace, browserID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("paired issue without preflight wrote a record: %v", err)
		}
		if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("paired issue without preflight reached control: %v", err)
		}
	})

	t.Run("fresh winner narrows locks once", func(t *testing.T) {
		f := newManagedFixture(t, "pending")
		change := f.intent(t, browserID, nil, nil)
		observations := fixtureFile(t, f.observations)
		preflights := 0
		path := f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error {
			preflights++
			return nil
		})
		f.pairedBefore = func(context.Context) error {
			return probe(path, f.scope.Session.Slug, true)
		}
		checked := false
		f.pairedCheck = func(_ context.Context, phase string) error {
			if phase != "dispatch" || checked {
				return nil
			}
			checked = true
			return probe(path, f.scope.Session.Slug, false)
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" || got.Applied == nil || !checked || preflights != 1 ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) || fixtureFile(t, f.events) != "RS" ||
			fixtureFile(t, f.observations) != observations+"O" {
			t.Fatalf("paired winner = %+v, %v, checked=%t preflights=%d phases=%v frames=%q observations=%q",
				got, err, checked, preflights, f.pairedPhases, fixtureFile(t, f.events), fixtureFile(t, f.observations))
		}
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" || preflights != 1 ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch", "initial"}) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("terminal replay crossed dispatch admission: %+v, %v, preflights=%d phases=%v frames=%q",
				got, err, preflights, f.pairedPhases, fixtureFile(t, f.events))
		}
	})

	t.Run("gap withdrawal holds issued record", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.pairedBefore = func(context.Context) error {
			f.denied = true
			return nil
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" {
			t.Fatalf("withdrawn dispatch returned a result: %+v, %v", got, err)
		}
		saved, loadErr := f.Store.load(f.scope.Session.Workspace, browserID)
		if loadErr != nil || saved.Terminal != nil || len(f.pairedPhases) != 1 {
			t.Fatalf("withdrawn dispatch lost issued evidence: %+v, %v phases=%v", saved, loadErr, f.pairedPhases)
		}
		f.denied = false
		f.pairedBefore = nil
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "recovery_required" || got.Applied != nil ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "initial", "dispatch"}) || fixtureFile(t, f.events) != "L" {
			t.Fatalf("passive duplicate after withdrawal = %+v, %v phases=%v frames=%q",
				got, err, f.pairedPhases, fixtureFile(t, f.events))
		}
	})

	t.Run("gap catalog drift holds original issue", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.pairedBefore = func(context.Context) error {
			f.catalog.Revision = "catalog-2"
			return nil
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" {
			t.Fatalf("drifted dispatch returned a result: %+v, %v", got, err)
		}
		saved, loadErr := f.Store.load(f.scope.Session.Workspace, browserID)
		if loadErr != nil || saved.Terminal != nil || saved.CatalogRevision != "catalog-1" ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) {
			t.Fatalf("drifted dispatch changed the original issue: %+v, %v phases=%v", saved, loadErr, f.pairedPhases)
		}
		f.catalog.Revision = "catalog-1"
		f.pairedBefore = nil
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "recovery_required" || got.Applied != nil || fixtureFile(t, f.events) != "L" {
			t.Fatalf("drifted issue passive recovery = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
	})

	t.Run("gap terminal proof prevents dispatch", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.pairedBefore = func(context.Context) error {
			saved, err := f.Store.load(f.scope.Session.Workspace, browserID)
			if err != nil {
				return err
			}
			next := saved
			next.Terminal = &terminal{State: "failed", Reason: "selection_not_entered"}
			return f.Store.save(&saved, next)
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) {
			t.Fatalf("competing terminal proof returned a result: %+v, %v phases=%v", got, err, f.pairedPhases)
		}
		f.pairedBefore = nil
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "failed" || got.Reason != "selection_not_entered" ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch", "initial"}) {
			t.Fatalf("terminal replay crossed live handoff: %+v, %v phases=%v", got, err, f.pairedPhases)
		}
		if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("competing terminal proof reached native control: %v", err)
		}
	})

	t.Run("gap cancellation holds original issue", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		ctx, cancel := context.WithCancel(t.Context())
		f.pairedBefore = func(context.Context) error {
			cancel()
			return nil
		}
		got, err := f.ChangeWorkerProvider(ctx, f.id, change)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, context.Canceled) || got.OperationID != "" {
			t.Fatalf("canceled dispatch returned a result: %+v, %v", got, err)
		}
		if saved, loadErr := f.Store.load(f.scope.Session.Workspace, browserID); loadErr != nil || saved.Terminal != nil ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial"}) {
			t.Fatalf("canceled dispatch changed the original issue: %+v, %v phases=%v", saved, loadErr, f.pairedPhases)
		}
	})

	for _, fault := range []string{"partial error", "nested phase"} {
		t.Run(fault+" releases dispatch admission once", func(t *testing.T) {
			f := newManagedFixture(t, "noop")
			change := f.intent(t, browserID, nil, nil)
			f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
			admit := f.Client.Admit
			releases := 0
			failure := errors.New("fixture dispatch admission failed")
			f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
				a, err := admit(ctx, id, access)
				if err != nil || access != Change || a.AdmitDispatch == nil {
					return a, err
				}
				dispatch := a.AdmitDispatch
				a.AdmitDispatch = func(ctx context.Context) (Admission, error) {
					next, err := dispatch(ctx)
					if err != nil {
						return next, err
					}
					release := next.Release
					next.Release = func() {
						releases++
						release()
					}
					if fault == "partial error" {
						return next, failure
					}
					next.AdmitDispatch = func(context.Context) (Admission, error) { return Admission{}, nil }
					return next, nil
				}
				return a, nil
			}
			got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
			if providerCode(err) != "provider_unavailable" || got.OperationID != "" || releases != 1 ||
				!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) {
				t.Fatalf("invalid dispatch admission = %+v, %v, releases=%d phases=%v",
					got, err, releases, f.pairedPhases)
			}
			if fault == "partial error" && !errors.Is(err, failure) {
				t.Fatalf("partial admission lost its error: %v", err)
			}
			if saved, loadErr := f.Store.load(f.scope.Session.Workspace, browserID); loadErr != nil || saved.Terminal != nil {
				t.Fatalf("invalid dispatch admission changed issued evidence: %+v, %v", saved, loadErr)
			}
		})
	}

	t.Run("Pending loss waits for passive receipt", func(t *testing.T) {
		f := newManagedFixture(t, "pending")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.pairedCheck = func(_ context.Context, phase string) error {
			if phase == "dispatch" {
				if data, err := os.ReadFile(f.events); err == nil && string(data) == "RS" {
					f.denied = true
				}
			}
			return nil
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("withdrawn Pending escaped before Await: %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		f.denied = false
		f.pairedCheck = nil
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" || got.Applied == nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("Pending passive recovery = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
	})

	for _, tc := range []struct {
		name     string
		deadline time.Duration
		maximum  time.Duration
	}{
		{name: "one second initial observation", deadline: 5 * time.Second, maximum: 2500 * time.Millisecond},
		{name: "earlier caller deadline", deadline: 100 * time.Millisecond, maximum: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newManagedFixture(t, "observe-stall")
			origin, err := originalLead(f.scope, f.live)
			if err != nil {
				t.Fatal(err)
			}
			provider := "approved-gateway"
			revision := fmt.Sprintf("%064x", 4)
			change := backend.WorkerProviderChange{OperationID: browserID,
				ExpectedRevision: project(f.scope, origin, f.catalog.AuthorityRevision, f.catalog.Revision,
					revision, provider, sessionview.PrimarySettings{Provider: "gateway", Model: "first", Effort: "low"},
					[]backend.ProviderChoice{f.catalog.Profiles[0].Choice}).Revision,
				ProviderID: &provider}
			preflights := 0
			f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error {
				preflights++
				return nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), tc.deadline)
			defer cancel()
			started := time.Now()
			got, err := f.ChangeWorkerProvider(ctx, f.id, change)
			elapsed := time.Since(started)
			if providerCode(err) != "provider_unavailable" ||
				got.OperationID != "" || elapsed > tc.maximum || preflights != 0 {
				t.Fatalf("bounded initial observation = %+v, %v, elapsed=%s preflights=%d",
					got, err, elapsed, preflights)
			}
			if _, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "operation_not_found" {
				t.Fatalf("bounded observation published an operation: %v", err)
			}
			if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("bounded observation reached native control or lookup: %v", err)
			}
		})
	}
}

func TestManagedPrimaryPairedHostObservation(t *testing.T) {
	for _, name := range []string{"delayed host", "earlier caller deadline", "canceled", "withdrawn", "dispatch refused"} {
		t.Run(name, func(t *testing.T) {
			f := newSelectableManagedFixture(t, "noop", "select")
			medium := "medium"
			f.catalog.Profiles[0].Models[0].SupportedReasoningEfforts = append(
				f.catalog.Profiles[0].Models[0].SupportedReasoningEfforts,
				backend.ReasoningEffortOption{ReasoningEffort: medium})
			f.catalog.Loaded[0].Efforts = append(f.catalog.Loaded[0].Efforts, medium)
			addSecondProvider(f)
			f.useProvisionedSelectionStore(t)
			change := f.intent(t, browserID, nil, &medium)
			if err := os.Remove(f.observations); err != nil {
				t.Fatal(err)
			}
			preflights := 0
			f.withPreflight(t, func(ctx context.Context, _ Scope, _ Origin, _ string, store *inputdelivery.ManagedStore) error {
				preflights++
				if store == nil {
					t.Fatal("paired Save did not borrow its v2 store")
				}
				pending, err := store.SelectionPending(ctx)
				if err != nil || pending {
					t.Fatalf("preflight ran after issuance: pending=%t, %v", pending, err)
				}
				return nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "earlier caller deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 200*time.Millisecond)
				defer stop()
			}
			if name == "dispatch refused" {
				f.pairedBefore = func(context.Context) error { return errEvidence }
			}
			initialLive, dispatchLive := 0, 0
			admit := f.Client.Admit
			f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
				a, err := admit(ctx, id, access)
				if err != nil || access != Change {
					return a, err
				}
				initial := a.Live
				a.Live = func(proofCtx context.Context) (LiveLead, error) {
					initialLive++
					switch name {
					case "delayed host":
						timer := time.NewTimer(1300 * time.Millisecond)
						defer timer.Stop()
						select {
						case <-proofCtx.Done():
							return LiveLead{}, proofCtx.Err()
						case <-timer.C:
						}
					case "earlier caller deadline":
						expected, _ := ctx.Deadline()
						actual, ok := proofCtx.Deadline()
						if !ok || !actual.Equal(expected) {
							t.Fatal("host observation did not retain the earlier caller deadline")
						}
						<-proofCtx.Done()
						return LiveLead{}, proofCtx.Err()
					case "canceled":
						cancel()
					case "withdrawn":
						f.denied = true
					}
					return initial(proofCtx)
				}
				dispatch := a.AdmitDispatch
				a.AdmitDispatch = func(ctx context.Context) (Admission, error) {
					next, err := dispatch(ctx)
					if err == nil {
						observe := next.Live
						next.Live = func(ctx context.Context) (LiveLead, error) {
							dispatchLive++
							return observe(ctx)
						}
					}
					return next, err
				}
				return a, nil
			}

			var got backend.WorkerProviderOperation
			var err error
			if name == "delayed host" {
				h := newManagedProviderHandler(t, f, f.Client, f.id)
				got = decodeManagedProvider[backend.WorkerProviderOperation](t,
					managedProviderHTTP(h, http.MethodPost, "worker-provider", managedProviderBody(t, change)), http.StatusOK)
				read := decodeManagedProvider[backend.WorkerProviderOperation](t,
					managedProviderHTTP(h, http.MethodGet, "worker-provider/operation?operationId="+browserID, ""), http.StatusOK)
				if got.State != "completed" || got.Applied == nil || got.Applied.ReasoningEffort != medium ||
					!reflect.DeepEqual(got.Requested, change) || !reflect.DeepEqual(read, got) ||
					preflights != 1 || initialLive != 1 || dispatchLive != 1 ||
					managedSelectionRowCount(t, f) != 1 ||
					fixtureFile(t, f.observations) != "O" || fixtureFile(t, f.events) != "RS" {
					t.Fatalf("delayed host Save did not preserve the exact issue, state and dispatch: initial=%d dispatch=%d preflight=%d",
						initialLive, dispatchLive, preflights)
				}
				return
			}
			got, err = f.ChangeWorkerProvider(ctx, f.id, change)
			want := errEvidence
			switch name {
			case "canceled":
				want = context.Canceled
			case "earlier caller deadline":
				want = context.DeadlineExceeded
			}
			if providerCode(err) != "provider_unavailable" || !errors.Is(err, want) ||
				got.OperationID != "" || initialLive != 1 || dispatchLive != 0 {
				t.Fatalf("refused Save = %+v, %v, initial=%d dispatch=%d", got, err, initialLive, dispatchLive)
			}
			if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused Save entered native control: %v", err)
			}
			f.denied = false
			if name == "dispatch refused" {
				read, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
				if err != nil || read.State != "recovery_required" || read.Applied != nil ||
					!reflect.DeepEqual(read.Requested, change) || preflights != 1 ||
					managedSelectionRowCount(t, f) != 1 || fixtureFile(t, f.events) != "L" {
					t.Fatalf("dispatch refusal lost the original passive receipt: %+v, %v", read, err)
				}
				return
			}
			if _, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID); providerCode(err) != "operation_not_found" ||
				managedSelectionRowCount(t, f) != 0 || preflights != 0 {
				t.Fatalf("fresh refusal reached issuance or preflight: %v, preflights=%d", err, preflights)
			}
			if _, err := os.Stat(f.observations); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fresh refusal observed native STATE: %v", err)
			}
		})
	}
}

func TestManagedPrimarySelectableLaunchAuthorization(t *testing.T) {
	t.Run("positive paired change replay and stale CAS", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		profile, model := addSecondProvider(f)
		state, err := f.ReadWorkerProvider(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		high := "high"
		change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: state.Revision,
			ProviderID: &profile.Choice.ID, Model: &model.Model, ReasoningEffort: &high}
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" || got.Applied == nil || got.Applied.ProviderID != profile.Choice.ID ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) ||
			!reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch"}) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("selectable paired change = %+v, %v phases=%v releases=%v frames=%q",
				got, err, f.pairedPhases, f.pairedRelease, fixtureFile(t, f.events))
		}
		replayed, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || !reflect.DeepEqual(replayed, got) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("selectable replay = %+v, %v frames=%q", replayed, err, fixtureFile(t, f.events))
		}
		stale := change
		stale.OperationID = browserNext
		stale.ExpectedRevision = state.Revision
		if _, err := f.ChangeWorkerProvider(t.Context(), f.id, stale); providerCode(err) != "stale_revision" ||
			fixtureFile(t, f.events) != "RS" {
			t.Fatalf("selectable stale CAS = %v frames=%q", err, fixtureFile(t, f.events))
		}
	})

	t.Run("passive recovery uses frozen launch menu only", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "pending-lost", "select")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "recovery_required" || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("selectable lost reply = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		admit := f.Client.Admit
		f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
			a, err := admit(ctx, id, access)
			if access == ReadOperation {
				a.Catalog = nil
			}
			return a, err
		}
		f.deniedAccess[Change] = true
		f.catalog = Catalog{}
		got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || got.State != "running" || got.Applied != nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("selectable passive recovery = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		if _, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "provider_unavailable" ||
			fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("withdrawn Change repeated an effect: %v frames=%q", err, fixtureFile(t, f.events))
		}
	})

	t.Run("mismatched recovery witness stays passive", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "pending-lost", "select")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "recovery_required" || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("selectable lost reply = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		revision := f.live.Selection.Catalog.Revision
		f.live.Selection.Catalog.Revision = "different-launch-catalog"
		got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || got.State != "recovery_required" || got.Applied != nil || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("mismatched launch witness reached lookup = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		f.live.Selection.Catalog.Revision = revision
		got, err = f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || got.State != "running" || got.Applied != nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("restored launch witness recovery = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
	})

	t.Run("fresh managed issue requires both paired callbacks", func(t *testing.T) {
		for _, mode := range []string{"neither", "preflight only", "dispatch only"} {
			t.Run(mode, func(t *testing.T) {
				f := newSelectableManagedFixture(t, "noop", "select")
				change := f.intent(t, browserID, nil, nil)
				preflights := 0
				if mode != "neither" {
					f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error {
						preflights++
						return nil
					})
					admit := f.Client.Admit
					f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
						a, err := admit(ctx, id, access)
						if access == Change {
							if mode == "preflight only" {
								a.AdmitDispatch = nil
							} else {
								a.Preflight = nil
							}
						}
						return a, err
					}
				}
				got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
				if providerCode(err) != "provider_unavailable" || got.OperationID != "" || preflights != 0 {
					t.Fatalf("managed issue with %s = %+v, %v preflights=%d", mode, got, err, preflights)
				}
				if _, err := f.Store.load(f.scope.Session.Workspace, browserID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("managed issue with %s wrote a record: %v", mode, err)
				}
				if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("managed issue with %s reached control: %v", mode, err)
				}
			})
		}
	})

	t.Run("saved terminal needs no live launch or current menu", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" {
			t.Fatalf("selectable terminal = %+v, %v", got, err)
		}
		f.lost, f.live.Selection, f.catalog = true, nil, Catalog{}
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || !reflect.DeepEqual(recovered, got) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("saved selectable terminal = %+v, %v frames=%q", recovered, err, fixtureFile(t, f.events))
		}
	})

	t.Run("dispatch hook does not supply launch authorization", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.live.Selection = nil
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		provider := "approved-gateway"
		change := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: strings.Repeat("9", 64), ProviderID: &provider}
		if got, err := f.ChangeWorkerProvider(t.Context(), f.id, change); providerCode(err) != "provider_unavailable" ||
			got.OperationID != "" || len(f.pairedPhases) != 1 || len(f.pairedRelease) != 1 {
			t.Fatalf("dispatch hook supplied launch authorization: %+v, %v phases=%v releases=%v",
				got, err, f.pairedPhases, f.pairedRelease)
		}
		if _, err := f.Store.load(f.scope.Session.Workspace, browserID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unauthorized dispatch hook published a record: %v", err)
		}
		if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unauthorized dispatch hook reached control: %v", err)
		}
	})

	for _, test := range []struct {
		name    string
		managed bool
		policy  string
		mutate  func(*managedFixture)
	}{
		{name: "managed off", managed: true, policy: "off"},
		{name: "managed legacy state", managed: true},
		{name: "managed contradictory state", managed: true, policy: "both"},
		{name: "marker without launch", policy: "select"},
		{name: "commitment without launch", managed: true, policy: "select", mutate: func(f *managedFixture) { f.live.Selection = nil }},
		{name: "wrong frozen digest", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.live.Selection.Request.ConfigDigest = strings.Repeat("8", 64)
		}},
		{name: "wrong executable", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.live.Selection.Request.Executable += "-replacement"
		}},
		{name: "wrong original owner", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.live.Selection.Catalog.Owner.StartTicks++
		}},
		{name: "unadmitted initial tuple", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.live.Selection.Initial.Model = "unapproved"
		}},
		{name: "changed launch menu", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.catalog.Revision = "different-catalog"
		}},
		{name: "changed staged request", managed: true, policy: "select", mutate: func(f *managedFixture) {
			f.live.Custody.Spec.Worker.Name = "different managed lead"
		}},
		{name: "lost original owner", managed: true, policy: "select", mutate: func(f *managedFixture) { f.lost = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newManagedSelectionFixture(t, "noop", test.managed, test.policy)
			if test.mutate != nil {
				test.mutate(f)
			}
			if _, err := f.ReadWorkerProvider(t.Context(), f.id); providerCode(err) != "provider_unavailable" {
				t.Fatalf("unproved selectable launch admitted: %v", err)
			}
			if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unproved selectable launch reached control: %v", err)
			}
		})
	}

	t.Run("ordinary peer remains ordinary", func(t *testing.T) {
		f := newManagedFixture(t, "noop")
		state, err := f.ReadWorkerProvider(t.Context(), f.id)
		if err != nil || state.ProviderID != "approved-gateway" || f.live.Selection != nil {
			t.Fatalf("ordinary selection changed: %+v, %v", state, err)
		}
	})
}

func TestManagedPrimarySelectableLaunchFreezesCatalogAtReentry(t *testing.T) {
	f := newSelectableManagedFixture(t, "noop", "select")
	change := f.intent(t, browserID, nil, nil)
	f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
	f.pairedBefore = func(context.Context) error {
		f.catalog.Loaded[0].Efforts[0] = "high"
		return nil
	}
	got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
	if providerCode(err) != "provider_unavailable" || got.OperationID != "" {
		t.Fatalf("same-revision nested catalog change = %+v, %v", got, err)
	}
	if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-revision nested catalog change reached control: %v", err)
	}
	saved, err := f.Store.load(f.scope.Session.Workspace, browserID)
	if err != nil || saved.Terminal != nil {
		t.Fatalf("same-revision nested catalog change lost issued evidence: %+v, %v", saved, err)
	}
}

func TestManagedPrimaryReadProjectionRechecksAdmissionAfterPeer(t *testing.T) {
	for _, operation := range []string{"selection", "models"} {
		t.Run(operation, func(t *testing.T) {
			f := newManagedFixture(t, "noop")
			f.afterCheck = func(checks int) {
				if checks == 3 {
					f.denied = true
				}
			}
			switch operation {
			case "selection":
				got, err := f.ReadWorkerProvider(t.Context(), f.id)
				if providerCode(err) != "provider_unavailable" || !errors.Is(err, errEvidence) ||
					!reflect.DeepEqual(got, backend.WorkerProviderState{}) {
					t.Fatalf("withdrawn selection projection = %+v, %v", got, err)
				}
			case "models":
				got, err := f.WorkerProviderModels(t.Context(), f.id, "approved-gateway")
				if providerCode(err) != "provider_unavailable" || !errors.Is(err, errEvidence) || got != nil {
					t.Fatalf("withdrawn models projection = %+v, %v", got, err)
				}
			}
			if f.checkCalls != 4 {
				t.Fatalf("final peer boundary used %d admission checks", f.checkCalls)
			}
		})
	}
}

func TestManagedPrimarySelectableLaunchRechecksDispatchStage(t *testing.T) {
	f := newSelectableManagedFixture(t, "noop", "select")
	change := f.intent(t, browserID, nil, nil)
	f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
	original := f.live.Custody.Spec.Worker.Name
	f.pairedBefore = func(context.Context) error {
		f.live.Custody.Spec.Worker.Name = "changed after first issue"
		return nil
	}
	got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
	if providerCode(err) != "provider_unavailable" || got.OperationID != "" ||
		!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) ||
		!reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch"}) {
		t.Fatalf("changed dispatch stage = %+v, %v phases=%v releases=%v",
			got, err, f.pairedPhases, f.pairedRelease)
	}
	if _, err := os.Stat(f.events); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("changed dispatch stage reached control: %v", err)
	}
	saved, loadErr := f.Store.load(f.scope.Session.Workspace, browserID)
	if loadErr != nil || saved.Terminal != nil {
		t.Fatalf("changed dispatch stage lost issued evidence: %+v, %v", saved, loadErr)
	}
	f.live.Custody.Spec.Worker.Name = original
	f.pairedBefore = nil
	recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
	if err != nil || recovered.State != "recovery_required" || recovered.Applied != nil || fixtureFile(t, f.events) != "L" {
		t.Fatalf("changed dispatch stage passive recovery = %+v, %v frames=%q",
			recovered, err, fixtureFile(t, f.events))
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
		{"foreground", "failed", "failed", "native_rejected", "RS"},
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
			if tc.mode == "foreground" && got.Reason != "worker_busy" || tc.mode == "reject" && got.Reason != "native_rejected" {
				t.Fatalf("unexpected live disposition %q", got.Reason)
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
			f.withPreflight(t, func(_ context.Context, _ Scope, _ Origin, id string, _ *inputdelivery.ManagedStore) error {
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

func TestManagedPrimaryProvisionedSelectionStore(t *testing.T) {
	t.Run("store gate hands off a successful callback after cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		called := false
		err := unconditionalStoreGate(ctx, func() error {
			called = true
			cancel()
			return nil
		})
		if err != nil || !called || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("canceled successful callback = called=%t gate=%v context=%v", called, err, ctx.Err())
		}
	})

	t.Run("canonical owner projection rejects changed keys claims and payloads", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		change := f.intent(t, browserID, nil, nil)
		a, err := f.admit(t.Context(), f.id, Change)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Release()
		selected, err := a.observe(t.Context(), f.id, true)
		if err != nil {
			t.Fatal(err)
		}
		defer selected.client.Close()
		saved, err := selected.issue(a.Scope, change)
		if err != nil {
			t.Fatal(err)
		}
		projection, err := managedSelectionProjection(saved)
		if err != nil || validateManagedSelection(projection) != nil {
			t.Fatalf("valid projection = %+v, %v", projection, err)
		}
		decoded, err := decodeManagedSelection(projection)
		if err != nil || !reflect.DeepEqual(decoded, saved) {
			t.Fatalf("projection round trip = %+v, %v", decoded, err)
		}
		mutations := []func(*inputdelivery.ManagedSelectionRecord){
			func(value *inputdelivery.ManagedSelectionRecord) { value.Key.Session.Slug = "2026-12-11-other-primary" },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Key.Member = "worker" },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Key.Conversation = strings.Repeat("1", 64) },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Key.ExternalID = browserNext },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Claim.SessionID = strings.Repeat("1", 32) },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Claim.InstanceID = strings.Repeat("2", 32) },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Claim.RequestID = strings.Repeat("3", 32) },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Issued = append(value.Issued, '\n') },
			func(value *inputdelivery.ManagedSelectionRecord) { value.Proof = []byte("{}") },
			func(value *inputdelivery.ManagedSelectionRecord) {
				value.Issued = bytes.Repeat([]byte("x"), maxRecord+1)
			},
		}
		for i, mutate := range mutations {
			candidate := projection
			candidate.Issued = bytes.Clone(projection.Issued)
			candidate.Proof = bytes.Clone(projection.Proof)
			mutate(&candidate)
			if validateManagedSelection(candidate) == nil {
				t.Fatalf("mutation %d passed owner validation", i)
			}
		}
	})

	t.Run("v2 fresh issue requires both paired hooks before observation", func(t *testing.T) {
		for _, hooks := range []string{"neither", "preflight", "dispatch"} {
			t.Run(hooks, func(t *testing.T) {
				f := newManagedFixture(t, "noop")
				f.useProvisionedSelectionStore(t)
				change := f.intent(t, browserID, nil, nil)
				if err := os.Remove(f.observations); err != nil {
					t.Fatal(err)
				}
				admit := f.Client.Admit
				f.Client.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
					a, err := admit(ctx, id, access)
					if err != nil || access != Change {
						return a, err
					}
					switch hooks {
					case "preflight":
						a.Preflight = func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil }
					case "dispatch":
						a.AdmitDispatch = func(ctx context.Context) (Admission, error) {
							return admit(ctx, id, access)
						}
					}
					return a, nil
				}
				got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
				_, observationErr := os.Stat(f.observations)
				_, eventErr := os.Stat(f.events)
				if providerCode(err) != "provider_unavailable" || got.OperationID != "" ||
					!errors.Is(observationErr, os.ErrNotExist) || !errors.Is(eventErr, os.ErrNotExist) ||
					managedSelectionRowCount(t, f) != 0 {
					t.Fatalf("%s hooks admitted fresh v2 issue: %+v, %v observation=%v event=%v",
						hooks, got, err, observationErr, eventErr)
				}
			})
		}
	})

	t.Run("cancellation after open closes before admission release", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		if err := os.Remove(f.observations); err != nil {
			t.Fatal(err)
		}
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		closedBeforeRelease := false
		f.Store.afterManagedOpen = cancel
		f.Store.closeManaged = func(ctx context.Context, store *inputdelivery.ManagedStore) error {
			closedBeforeRelease = len(f.pairedRelease) == 0
			return store.Close(ctx)
		}
		got, err := f.ChangeWorkerProvider(ctx, f.id, change)
		_, observationErr := os.Stat(f.observations)
		_, eventErr := os.Stat(f.events)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, context.Canceled) || got.OperationID != "" ||
			!closedBeforeRelease || !reflect.DeepEqual(f.pairedRelease, []string{"initial"}) ||
			!errors.Is(observationErr, os.ErrNotExist) || !errors.Is(eventErr, os.ErrNotExist) ||
			managedSelectionRowCount(t, f) != 0 {
			t.Fatalf("canceled open handoff = %+v, %v closed-before-release=%t releases=%v observation=%v event=%v",
				got, err, closedBeforeRelease, f.pairedRelease, observationErr, eventErr)
		}
	})

	t.Run("finish requires the exact immutable issue", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		a, err := f.admit(t.Context(), f.id, Change)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Release()
		opened, err := f.openOperationStore(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close(t.Context())
		selected, err := a.observe(t.Context(), f.id, true)
		if err != nil {
			t.Fatal(err)
		}
		defer selected.client.Close()
		saved, err := selected.issue(a.Scope, change)
		if err != nil {
			t.Fatal(err)
		}
		if won, err := opened.save(t.Context(), nil, saved); err != nil || !won {
			t.Fatalf("reserve exact issue: won=%t err=%v", won, err)
		}
		next := saved
		next.Requested.OperationID = browserNext
		next.Terminal = &terminal{State: "failed", Reason: "selection_not_entered"}
		if won, err := opened.save(t.Context(), &saved, next); !errors.Is(err, errEvidence) || won {
			t.Fatalf("changed immutable issue finished: won=%t err=%v", won, err)
		}
		retained, err := opened.load(t.Context(), f.scope.Session.Workspace, browserID)
		if err != nil || retained.Terminal != nil || !reflect.DeepEqual(retained, saved) {
			t.Fatalf("changed finish altered pending issue: %+v, %v", retained, err)
		}
	})

	t.Run("terminal changes survive cold reopen and preserve first result", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		second, model := addSecondProvider(f)
		preflights := 0
		f.withPreflight(t, func(ctx context.Context, _ Scope, _ Origin, _ string, store *inputdelivery.ManagedStore) error {
			preflights++
			if store == nil {
				return errors.New("v2 preflight did not borrow its admitted store")
			}
			pending, err := store.SelectionPending(ctx)
			if err != nil || pending {
				return errors.Join(errEvidence, err)
			}
			return nil
		})

		state, err := f.ReadWorkerProvider(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		high := "high"
		firstChange := backend.WorkerProviderChange{OperationID: browserID, ExpectedRevision: state.Revision,
			ProviderID: &second.Choice.ID, Model: &model.Model, ReasoningEffort: &high}
		first, err := f.ChangeWorkerProvider(t.Context(), f.id, firstChange)
		if err != nil || first.State != "completed" || first.Applied == nil ||
			first.Applied.ProviderID != second.Choice.ID || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("first provisioned selection = %+v, %v frames=%q", first, err, fixtureFile(t, f.events))
		}

		cold := f.Client
		managed := *f.Store.Managed
		cold.Store = Store{Root: f.Store.Root, Managed: &managed}
		f.lost = true
		read, err := cold.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || !reflect.DeepEqual(read, first) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("cold terminal read = %+v, %v frames=%q", read, err, fixtureFile(t, f.events))
		}
		readApplied := func(id, hostProvider string, settings sessionview.PrimarySettings, after uint64) uint64 {
			t.Helper()
			opened, err := cold.Store.open(t.Context(), f.scope)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close(t.Context())
			projected, err := ReadAppliedSelection(t.Context(), opened.managed, f.scope, f.live.Custody, nil)
			if err != nil || projected.Sequence <= after || projected.OperationID != id ||
				projected.Choice != hostProvider || projected.Settings != settings {
				t.Fatalf("retained applied choice = %+v, %v", projected, err)
			}
			return projected.Sequence
		}
		firstSequence := readApplied(browserID, second.Choice.ID, sessionview.PrimarySettings{
			Provider: second.Source.Provider, Model: model.Model, Effort: high,
		}, 0)
		f.lost = false

		state, err = f.ReadWorkerProvider(t.Context(), f.id)
		if err != nil || state.ProviderID != second.Choice.ID {
			t.Fatalf("selected provider after first change = %+v, %v", state, err)
		}
		original := f.catalog.Profiles[0]
		modelID, effort := "first", "low"
		secondChange := backend.WorkerProviderChange{OperationID: browserNext, ExpectedRevision: state.Revision,
			ProviderID: &original.Choice.ID, Model: &modelID, ReasoningEffort: &effort}
		returned, err := f.ChangeWorkerProvider(t.Context(), f.id, secondChange)
		if err != nil || returned.State != "completed" || returned.Applied == nil ||
			returned.Applied.ProviderID != original.Choice.ID || fixtureFile(t, f.events) != "RSRS" {
			t.Fatalf("return provisioned selection = %+v, %v frames=%q", returned, err, fixtureFile(t, f.events))
		}
		readApplied(browserNext, original.Choice.ID, sessionview.PrimarySettings{
			Provider: original.Source.Provider, Model: modelID, Effort: effort,
		}, firstSequence)
		again, err := cold.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || !reflect.DeepEqual(again, first) || fixtureFile(t, f.events) != "RSRS" {
			t.Fatalf("first terminal changed after return = %+v, %v frames=%q", again, err, fixtureFile(t, f.events))
		}
		if _, err := os.Stat(f.Store.RetainedDirectory(f.scope.Session.Workspace)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("managed selection created legacy namespace: %v", err)
		}
		if preflights != 2 {
			t.Fatalf("fresh v2 preflight calls = %d, want 2", preflights)
		}
	})

	t.Run("SQL nonwinner recovers exact issue without redispatch", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.Store.reserveManaged = func(ctx context.Context, store *inputdelivery.ManagedStore,
			record inputdelivery.ManagedSelectionRecord, validate inputdelivery.ManagedSelectionValidator,
		) (bool, error) {
			won, err := store.ReserveSelection(ctx, record, validate)
			if err == nil && won {
				return false, nil
			}
			return won, err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "recovery_required" || got.Applied != nil || fixtureFile(t, f.events) != "L" ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial", "dispatch"}) {
			t.Fatalf("SQL nonwinner recovery = %+v, %v frames=%q phases=%v",
				got, err, fixtureFile(t, f.events), f.pairedPhases)
		}
	})

	t.Run("SQL error wrapping legacy existence stays uncertain", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		wrapped := fmt.Errorf("SQL acknowledgement: %w", os.ErrExist)
		f.Store.reserveManaged = func(ctx context.Context, store *inputdelivery.ManagedStore,
			record inputdelivery.ManagedSelectionRecord, validate inputdelivery.ManagedSelectionValidator,
		) (bool, error) {
			won, err := store.ReserveSelection(ctx, record, validate)
			if err == nil && won {
				return false, wrapped
			}
			return won, err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		_, eventErr := os.Stat(f.events)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, os.ErrExist) || got.OperationID != "" ||
			!errors.Is(eventErr, os.ErrNotExist) || managedSelectionRowCount(t, f) != 1 ||
			!reflect.DeepEqual(f.pairedPhases, []string{"initial"}) {
			t.Fatalf("wrapped SQL existence entered legacy recovery: %+v, %v frames=%v phases=%v",
				got, err, eventErr, f.pairedPhases)
		}
		f.Store.reserveManaged = nil
		recovered, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || recovered.State != "recovery_required" || fixtureFile(t, f.events) != "L" {
			t.Fatalf("wrapped SQL existence lost passive recovery: %+v, %v frames=%q",
				recovered, err, fixtureFile(t, f.events))
		}
	})

	t.Run("lost reserve acknowledgement permits only original passive recovery", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		lost := errors.New("lost reserve acknowledgement")
		f.Store.reserveManaged = func(ctx context.Context, store *inputdelivery.ManagedStore,
			record inputdelivery.ManagedSelectionRecord, validate inputdelivery.ManagedSelectionValidator,
		) (bool, error) {
			won, err := store.ReserveSelection(ctx, record, validate)
			if err == nil && won {
				return false, lost
			}
			return won, err
		}
		change := f.intent(t, browserID, nil, nil)
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		_, statErr := os.Stat(f.events)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, lost) || got.OperationID != "" ||
			!errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("lost reserve acknowledgement = %+v, %v frames=%v", got, err, statErr)
		}
		f.Store.reserveManaged = nil
		recovery := f.Client
		admit := f.Client.Admit
		recovery.Admit = func(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
			a, err := admit(ctx, id, access)
			a.Preflight, a.AdmitDispatch = nil, nil
			return a, err
		}
		recovered, err := recovery.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || recovered.State != "recovery_required" || recovered.Applied != nil || fixtureFile(t, f.events) != "L" {
			t.Fatalf("passive recovery after lost reserve = %+v, %v frames=%q", recovered, err, fixtureFile(t, f.events))
		}
		other := change
		other.OperationID = browserNext
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, other)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" || fixtureFile(t, f.events) != "L" {
			t.Fatalf("unresolved hold admitted another issue = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
	})

	t.Run("failed final close withholds a durable terminal", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		lost := errors.New("selection close failed")
		closeCalls := 0
		f.Store.closeManaged = func(ctx context.Context, store *inputdelivery.ManagedStore) error {
			closeCalls++
			err := store.Close(ctx)
			if closeCalls == 2 {
				return errors.Join(err, lost)
			}
			return err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, lost) || got.OperationID != "" ||
			closeCalls != 2 || fixtureFile(t, f.events) != "RS" ||
			!reflect.DeepEqual(f.pairedRelease, []string{"initial", "dispatch"}) {
			t.Fatalf("failed final close = %+v, %v closes=%d frames=%q releases=%v",
				got, err, closeCalls, fixtureFile(t, f.events), f.pairedRelease)
		}
		f.Store.closeManaged = nil
		read, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || read.State != "completed" || read.Applied == nil || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("durable terminal after failed close = %+v, %v frames=%q", read, err, fixtureFile(t, f.events))
		}
	})

	t.Run("lost terminal acknowledgement uses exact readback", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		lost := errors.New("lost terminal acknowledgement")
		finishCalls := 0
		f.Store.finishManaged = func(ctx context.Context, store *inputdelivery.ManagedStore,
			issued inputdelivery.ManagedSelectionRecord, proof []byte, validate inputdelivery.ManagedSelectionValidator,
		) (bool, error) {
			finishCalls++
			won, err := store.FinishSelection(ctx, issued, proof, validate)
			if err == nil && won {
				return false, lost
			}
			return won, err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if err != nil || got.State != "completed" || got.Applied == nil || finishCalls != 1 || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("lost terminal exact readback = %+v, %v calls=%d frames=%q",
				got, err, finishCalls, fixtureFile(t, f.events))
		}
		f.Store.finishManaged = nil
		read, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || !reflect.DeepEqual(read, got) || fixtureFile(t, f.events) != "RS" {
			t.Fatalf("terminal after lost acknowledgement = %+v, %v frames=%q", read, err, fixtureFile(t, f.events))
		}
	})

	t.Run("failed terminal save recovers passively without redispatch", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		lost := errors.New("terminal save failed")
		f.Store.finishManaged = func(context.Context, *inputdelivery.ManagedStore,
			inputdelivery.ManagedSelectionRecord, []byte, inputdelivery.ManagedSelectionValidator,
		) (bool, error) {
			return false, lost
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		if providerCode(err) != "provider_unavailable" || !errors.Is(err, lost) || got.OperationID != "" ||
			fixtureFile(t, f.events) != "RS" {
			t.Fatalf("failed terminal save = %+v, %v frames=%q", got, err, fixtureFile(t, f.events))
		}
		f.Store.finishManaged = nil
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || recovered.State != "completed" || recovered.Applied == nil || fixtureFile(t, f.events) != "RSL" {
			t.Fatalf("passive terminal recovery = %+v, %v frames=%q", recovered, err, fixtureFile(t, f.events))
		}
	})

	t.Run("withdrawal during issue close blocks dispatch and preserves issue", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		closeCalls := 0
		f.Store.closeManaged = func(ctx context.Context, store *inputdelivery.ManagedStore) error {
			closeCalls++
			err := store.Close(ctx)
			f.denied = true
			return err
		}
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		_, statErr := os.Stat(f.events)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" || closeCalls != 1 ||
			!errors.Is(statErr, os.ErrNotExist) || !reflect.DeepEqual(f.pairedRelease, []string{"initial"}) {
			t.Fatalf("withdrawn issue close = %+v, %v closes=%d frames=%v releases=%v",
				got, err, closeCalls, statErr, f.pairedRelease)
		}
		f.denied = false
		f.Store.closeManaged = nil
		recovered, err := f.ReadWorkerProviderOperation(t.Context(), f.id, browserID)
		if err != nil || recovered.State != "recovery_required" || recovered.Applied != nil || fixtureFile(t, f.events) != "L" {
			t.Fatalf("preserved issue after close withdrawal = %+v, %v frames=%q", recovered, err, fixtureFile(t, f.events))
		}
	})

	t.Run("wrong provisioned identity never falls back to files", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		change := f.intent(t, browserID, nil, nil)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		f.Store.Managed.WorkspaceName = "wrong-managed-primary"
		got, err := f.ChangeWorkerProvider(t.Context(), f.id, change)
		_, statErr := os.Stat(f.events)
		if providerCode(err) != "provider_unavailable" || got.OperationID != "" || !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("wrong provisioned identity = %+v, %v frames=%v", got, err, statErr)
		}
		if _, err := os.Stat(f.Store.RetainedDirectory(f.scope.Session.Workspace)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("wrong provisioned identity reached legacy store: %v", err)
		}
	})

	t.Run("foreign scope remains not found for reads and conflicting for change", func(t *testing.T) {
		f := newSelectableManagedFixture(t, "noop", "select")
		f.useProvisionedSelectionStore(t)
		f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
		change := f.intent(t, browserID, nil, nil)
		if got, err := f.ChangeWorkerProvider(t.Context(), f.id, change); err != nil || got.State != "completed" {
			t.Fatalf("original selection = %+v, %v", got, err)
		}
		foreignScope := f.scope
		foreignScope.Session.Slug = "2026-12-11-managed-primary-other"
		foreignID := f.id
		foreignID.Directory = filepath.Join(foreignScope.Session.Workspace, "work", foreignScope.Session.Slug)
		foreign := f.Client
		admit := f.Client.Admit
		foreign.Admit = func(ctx context.Context, _ backend.Identity, access Access) (Admission, error) {
			a, err := admit(ctx, f.id, access)
			a.Scope = foreignScope
			return a, err
		}
		if got, err := foreign.ReadWorkerProviderOperation(t.Context(), foreignID, browserID); providerCode(err) != "operation_not_found" || got.OperationID != "" {
			t.Fatalf("foreign read = %+v, %v", got, err)
		}
		if got, err := foreign.ChangeWorkerProvider(t.Context(), foreignID, change); providerCode(err) != "operation_conflict" || got.OperationID != "" {
			t.Fatalf("foreign change = %+v, %v", got, err)
		}
		if fixtureFile(t, f.events) != "RS" {
			t.Fatalf("foreign scope reached native: %q", fixtureFile(t, f.events))
		}
	})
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
	peer := fixturePeer{mode: mode, policy: os.Getenv("MANAGED_PRIMARY_POLICY"), provider: "gateway", model: "first", effort: "low", sequence: 4, receipts: make(map[string]wire)}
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
	mode, policy, provider, model, effort string
	sequence                              int
	receipts                              map[string]wire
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
	if p.policy == "fixed-full" || p.policy == "fixed-full-update" {
		features = append(features, sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability)
	}
	if p.policy == "fixed-full-update" {
		features = append(features, sessionview.UpdateResumeCapability)
	}
	if !writeFixture(t, conn, wire{"type": "capabilities", "version": 1, "session": nativeRoot, "instance": nativeOwner, "features": features}) {
		return
	}
	if p.mode == "observe-stall" {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	countFixturePath(t, os.Getenv("MANAGED_PRIMARY_OBSERVATIONS"), "O")
	state := wire{"seq": p.sequence, "end": 200 * p.sequence,
		"sha256": p.revision(), "schema": 4, "active": false, "provider": p.provider, "model": p.model, "effort": p.effort,
		"service_tier": "", "settings_revision": p.revision()}
	switch p.policy {
	case "select":
		state["managed_new_select_v1"] = 1
	case "off":
		state["managed_new_off_v1"] = 1
	case "fixed-full", "fixed-full-update":
		state["active_turn_id"], state["active_goal_count"], state["goal_set_revision"] = nil, 0, 0
		state[sessionview.GoalPolicyMarker] = wire{"selectable": false, "policy_generation": 0, "enabled": false, "phase": "active"}
		if p.policy == "fixed-full-update" {
			state[sessionview.UpdateResumeCapability] = wire{"operation_id": strings.Repeat("c", 32), "status": "released",
				"cut": sessionview.DirectWatermark{Sequence: 3, End: 600, SHA256: strings.Repeat("a", 64)}}
		}
	case "both":
		state["managed_new_select_v1"], state["managed_new_off_v1"] = 1, 1
	}
	if !writeFixture(t, conn, wire{"type": "state", "state": state}) {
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
	if root := os.Getenv("MANAGED_PRIMARY_AUTHORITY"); root != "" {
		path := filepath.Join(root, "transition.lock")
		if _, err := os.Stat(path); err == nil {
			transition, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			// Check exclusion before taking our own shared probe. Release
			// that probe before replying so it cannot block a passive retry.
			if err := unix.Flock(int(transition.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
				_ = transition.Close()
				t.Fatalf("paired dispatch exposed transition EX: %v", err)
			}
			sharedErr := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB)
			if err := errors.Join(sharedErr, transition.Close()); err != nil {
				t.Fatalf("paired dispatch transition SH probe: %v", err)
			}
			runtime, err := session.LockRuntimeExclusive(root, os.Getenv("MANAGED_PRIMARY_SLUG"))
			if runtime != nil {
				runtime.Close()
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				t.Fatalf("paired dispatch exposed runtime EX: %v", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	issue := fixtureFile(t, os.Getenv("MANAGED_PRIMARY_ISSUE"))
	var issuedRecords []record
	if path, ok := strings.CutPrefix(issue, "sqlite:"); ok {
		database, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var body, proof []byte
		err = database.QueryRow("SELECT body,proof FROM managed_attempts WHERE kind='selection' AND proof IS NULL").Scan(&body, &proof)
		closeErr := database.Close()
		var saved record
		if err != nil || closeErr != nil || proof != nil || json.Unmarshal(body, &saved) != nil || !saved.valid() || saved.Terminal != nil {
			t.Fatalf("controller reserved before private SQL issue: query=%v close=%v", err, closeErr)
		}
		issuedRecords = append(issuedRecords, saved)
	} else {
		files, err := filepath.Glob(filepath.Join(issue, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			var saved record
			if err := json.Unmarshal([]byte(fixtureFile(t, file)), &saved); err == nil {
				issuedRecords = append(issuedRecords, saved)
			}
		}
		if len(issuedRecords) == 0 {
			t.Fatal("controller reserved before private file issue")
		}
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
		request["expected_settings_revision"] != p.revision() || request["generation"] != float64(7) {
		t.Fatalf("selection changed from observed identity: %v", request)
	}
	id := request["id"].(string)
	var issued bool
	for _, saved := range issuedRecords {
		if saved.Request.RequestID == id && saved.Terminal == nil &&
			saved.Request.Target.Provider == request["provider"] && saved.Request.Target.Model == request["model"] &&
			saved.Request.Target.Effort == request["effort"] {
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
	case "reject", "foreground", "busy-once", "unknown", "malformed":
		reply["status"], reply["seq"], reply["event"], reply["draft_cleared"] = p.mode, 0, "private diagnostic", 0
		if p.mode == "reject" {
			reply["status"] = "rejected"
		}
		if p.mode == "busy-once" {
			p.mode = "foreground"
			p.sequence++
			defer func() { p.mode = "accept" }()
		}
		if p.mode == "foreground" {
			reply["status"], reply["event"] = "rejected", "owner is busy with foreground work"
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
	provider, model, effort := request["provider"].(string), request["model"].(string), request["effort"].(string)
	changed := provider != p.provider || model != p.model || effort != p.effort
	reply["seq"], reply["event"] = 0, ""
	if changed {
		p.sequence += 2
		p.provider, p.model, p.effort = provider, model, effort
		reply["seq"], reply["event"] = p.sequence-1, "model_selection_changed"
	}
	reply["status"], reply["changed"], reply["draft_cleared"] = "committed", changed, 0
	reply["settings_revision"] = p.revision()
	reply["applied"] = wire{"provider": provider, "model": model, "effort": effort}
	reply["boundary"] = wire{"seq": p.sequence, "end": 200 * p.sequence, "sha256": p.revision()}
	p.receipts[id] = reply
	if p.mode == "peer-fail" {
		if err := os.Remove(os.Getenv("MANAGED_PRIMARY_EXECUTABLE")); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, conn, reply)
		return
	}
	if p.mode != "loss" {
		writeFixture(t, conn, reply)
	}
}

func countFixture(t *testing.T, letter string) {
	t.Helper()
	countFixturePath(t, os.Getenv("MANAGED_PRIMARY_EVENTS"), letter)
}

func countFixturePath(t *testing.T, path, letter string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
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

func TestManagedPrimaryBusyRetryAfterJournalMovement(t *testing.T) {
	f := newSelectableManagedFixture(t, "busy-once", "select")
	f.useProvisionedSelectionStore(t)
	f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
	model, effort := "second", "high"
	original := f.intent(t, browserID, &model, &effort)
	var busy string
	got, err := f.ChangeWithBusy(t.Context(), f.id, original, "", func(request string) error { busy = request; return nil })
	if err != nil || busy == "" || got.Reason != "worker_busy" {
		t.Fatalf("expected busy: %+v %v", got, err)
	}
	got, err = f.ChangeWithBusy(t.Context(), f.id, original, busy, nil)
	if err != nil || got.Reason != "worker_busy" {
		t.Fatalf("lost busy refusal: %+v %v", got, err)
	}
	revision, err := f.RetryRevision(t.Context(), f.id, original)
	if err != nil || revision == "" || revision == original.ExpectedRevision {
		t.Fatalf("refresh: %q %v", revision, err)
	}
	next := original
	next.OperationID = browserNext
	next.ExpectedRevision = revision
	for range 2 {
		got, err = f.ChangeWorkerProvider(t.Context(), f.id, next)
		if err != nil || got.State != "completed" || got.Applied == nil || got.Applied.Model != model || got.Applied.ReasoningEffort != effort {
			t.Fatalf("retry: %+v %v", got, err)
		}
	}
	if _, err = f.RetryRevision(t.Context(), f.id, original); providerCode(err) != "stale_revision" {
		t.Fatalf("stale retry: %v", err)
	}
	if got := fixtureFile(t, f.events); got != "RSRS" {
		t.Fatalf("duplicate native attempt: %q", got)
	}
}

func TestManagedPrimaryBusyInterruptedBeforeTerminal(t *testing.T) {
	f := newSelectableManagedFixture(t, "busy-once", "select")
	f.useProvisionedSelectionStore(t)
	f.withPreflight(t, func(context.Context, Scope, Origin, string, *inputdelivery.ManagedStore) error { return nil })
	model, effort := "second", "high"
	original := f.intent(t, browserID, &model, &effort)
	var busy string
	_, err := f.ChangeWithBusy(t.Context(), f.id, original, "", func(request string) error { busy = request; return context.Canceled })
	if err == nil || busy == "" {
		t.Fatal("expected interruption before terminal save")
	}
	if _, err = f.ChangeWithBusy(t.Context(), f.id, original, busy+"x", nil); err == nil {
		t.Fatal("wrong native request accepted")
	}
	got, err := f.ChangeWithBusy(t.Context(), f.id, original, busy, nil)
	if err != nil || got.Reason != "worker_busy" || fixtureFile(t, f.events) != "RS" {
		t.Fatalf("busy recovery: %+v %v", got, err)
	}
	if rev, err := f.RetryRevision(t.Context(), f.id, original); err != nil || rev == "" {
		t.Fatalf("retry: %q %v", rev, err)
	}
}

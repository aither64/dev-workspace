package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

type pairedNewSplitFixture struct {
	server *Server
	peer   *snajpagentCompositionPeer
	form   url.Values
	dir    string
	scope  inputdelivery.ManagedProvisionScope
	action atomic.Bool
	read   atomic.Bool
	opens  atomic.Int32
	gates  atomic.Int32
	roots  atomic.Int32
	owners atomic.Int32
}

func newPairedNewSplitFixture(t *testing.T, mode GatewayTurnsMode, storeVersion int) *pairedNewSplitFixture {
	t.Helper()
	s, input, runtime := managedNewFixture(t)
	f := &pairedNewSplitFixture{
		peer: newSnajpagentCompositionPeer(), dir: t.TempDir(),
		form: url.Values{
			"backend": {"snajpagent"}, "clientRequestId": {managedTestRequestID}, "name": {input.CustomName},
			"creation_date": {input.Date}, "goal": {input.RawPrompt}, "provider": {input.Provider},
			"model": {input.Model.Value}, "effort": {input.Effort.Value}, "uploadScope": {""},
		},
	}
	f.action.Store(true)
	f.read.Store(true)
	request := snajpagentNewFixture().Request
	request.HostProvider, request.Model, request.Effort = input.Provider, input.Model.Value, input.Effort.Value
	installed, _, _ := installedWorkerFixture(t, s, request)
	installed.GatewayTurns = mode
	installed.ManagedSessionV1 = storeVersion == 2
	installed.HostHelper = "/nix/store/" + strings.Repeat("x", 32) + "-fixture/bin/workspace-snajpagent-host"
	installed.CheckHistoryPair = func(ctx context.Context) error {
		if !f.read.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	runtime.installedWeb, runtime.host = true, f.peer
	runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
		if !f.action.Load() || receipt.Request.PreparationID != managedTestRequestID || receipt.Request.HostProvider != input.Provider {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		if register {
			f.roots.Add(1)
			return os.Symlink(app, root)
		}
		return nil
	}
	scope := inputdelivery.ManagedProvisionScope{
		Workspace: s.config.Workspace, WorkspaceName: s.config.WorkspaceName, StoreVersion: storeVersion,
	}
	f.scope = scope
	state := s.config.UserStateRoot
	runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		f.opens.Add(1)
		managed, err := inputdelivery.OpenProvisionedManaged(ctx, state, scope, func(ctx context.Context, run func() error) error {
			f.gates.Add(1)
			return gate(ctx, run)
		})
		return snajpagentDeliveryStore{managed: managed, scope: scope}, err
	}
	runtime.verifyOwner = func(context.Context, string, string, ownerlaunch.Owner) error {
		f.owners.Add(1)
		return sessionlaunch.ErrHeld
	}
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(state, scope.Workspace)), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, release, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.ProvisionManaged(ctx, state, scope, gate, func(context.Context, inputdelivery.ManagedProvisionScope) error { return nil })
	if err == nil {
		err = store.Close(context.WithoutCancel(ctx))
	}
	release()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("SNAJPAGENT_SPLIT_PROOF", f.dir)
	t.Setenv("SNAJPAGENT_SPLIT_TRANSITION", s.config.TransitionLock)
	models := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
	if err := os.WriteFile(models, []byte(`#!/bin/sh
exec ruby - "$@" <<'RUBY'
exit 2 unless ARGV == %w[provider models example fixture-gateway]
dir = ENV.fetch('SNAJPAGENT_SPLIT_PROOF')
File.open(ENV.fetch('SNAJPAGENT_SPLIT_TRANSITION'), File::RDWR) do |transition|
  transition.flock(File::LOCK_SH)
  call = File.open("#{dir}/calls", File::RDWR | File::CREAT, 0600) do |log|
    log.flock(File::LOCK_EX)
    next_call = log.readlines.length + 1
    log.puts(next_call)
    next_call
  end
  File.write("#{dir}/entered-#{call}", '')
  sleep(0.01) while File.exist?("#{dir}/hold-#{call}")
  exit 9 if File.exist?("#{dir}/fail-#{call}")
  puts '[{"model":"fixture-model","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]'
end
RUBY
`), 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(s.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(child, []byte("#!/bin/sh\nexec ruby "+strconv.Quote(source)+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	config := s.config
	transitionPath := config.TransitionLock
	config.CheckSnajpagentColdAdmission = func(ctx context.Context, lock *os.File) error {
		if !sameSnajpagentHistoryLock(lock, transitionPath) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	config.SnajpagentNew = installed
	config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: installed.GatewayProvider}
	s.Close()
	f.server = reopenManagedNewServer(t, config)
	return f
}

// Reopen with prospective command inputs and let NewContext build the actual
// Web policies. The returned runtime contains only the old fixture's local
// host substitutes for tests that exercise the worker without a real unit.
func (f *pairedNewSplitFixture) useInstalledComposition(t *testing.T, update func(*SnajpagentNewServices)) snajpagentNewRuntime {
	t.Helper()
	config := f.server.config
	fixture := config.snajpagentWebNew.runtime
	config.snajpagentWebNew = nil
	installed := *config.SnajpagentNew
	installed.CheckAuthority = func(ctx context.Context) error {
		if !f.action.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if update != nil {
		update(&installed)
	}
	config.SnajpagentNew = &installed
	f.server.Close()
	f.server = reopenManagedNewServer(t, config)
	return fixture
}

func (f *pairedNewSplitFixture) file(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *pairedNewSplitFixture) entered(t *testing.T, call int) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		_, err := os.Stat(filepath.Join(f.dir, fmt.Sprintf("entered-%d", call)))
		if err == nil {
			return
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			t.Fatalf("helper did not reach call %d: %v", call, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *pairedNewSplitFixture) release(t *testing.T, call int) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, fmt.Sprintf("hold-%d", call))); err != nil {
		t.Fatal(err)
	}
}

func (f *pairedNewSplitFixture) request(ctx context.Context) *httptest.ResponseRecorder {
	s := f.server
	req := httptest.NewRequest(http.MethodPost, s.config.BaseURL+"/sessions", strings.NewReader(f.form.Encode())).WithContext(ctx)
	req.Header.Set("Origin", s.config.BaseURL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, req)
	return response
}

func (f *pairedNewSplitFixture) calls(t *testing.T) int {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(log)))
}

func awaitPairedNewSplit[T any](t *testing.T, done <-chan T) T {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("paired New fixture did not finish")
		var zero T
		return zero
	}
}

func TestPairedNewSplitHandoffPolicyAndDiscovery(t *testing.T) {
	for _, name := range []string{"read", "no store", "withdraw action", "withdraw read", "foreign runtime", "cancel"} {
		t.Run(name, func(t *testing.T) {
			mode := GatewayTurnsWrite
			if name == "read" {
				mode = GatewayTurnsRead
			}
			f := newPairedNewSplitFixture(t, mode, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "no store" {
				path := inputdelivery.ManagedProvisionPath(f.server.config.UserStateRoot, f.server.config.Workspace)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			wantCalls, wantOpens := 0, int32(0)
			var response *httptest.ResponseRecorder
			switch name {
			case "read":
				response = f.request(ctx)
			case "no store":
				wantCalls, wantOpens = 1, 1
				response = f.request(ctx)
			default:
				wantCalls = 1
				f.file(t, "hold-1")
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- f.request(ctx) }()
				f.entered(t, 1)
				switch name {
				case "withdraw action":
					f.action.Store(false)
				case "withdraw read":
					f.read.Store(false)
				case "foreign runtime":
					lock, err := session.LockRuntimeExclusive(f.server.config.AuthorityDir, "2026-12-11-managed")
					if err != nil {
						t.Fatalf("HTTP discovery retained the parent runtime lock: %v", err)
					}
					defer lock.Close()
				case "cancel":
					cancel()
				}
				if name != "cancel" {
					f.release(t, 1)
				}
				response = awaitPairedNewSplit(t, done)
			}
			if response.Code == http.StatusAccepted || response.Code == http.StatusSeeOther {
				t.Fatalf("held paired handoff = %d %s", response.Code, response.Body.String())
			}
			if _, err := f.server.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("held paired handoff retained a record: %v", err)
			}
			if f.calls(t) != wantCalls || f.opens.Load() != wantOpens || f.roots.Load() != 0 || f.owners.Load() != 0 {
				t.Fatalf("held handoff: calls=%d opens=%d roots=%d owners=%d", f.calls(t), f.opens.Load(), f.roots.Load(), f.owners.Load())
			}
		})
	}
}

func TestPairedNewServingLockCoversReservation(t *testing.T) {
	for _, closeDuringDiscovery := range []bool{false, true} {
		name := "reservation holds serving lock"
		if closeDuringDiscovery {
			name = "close wins during discovery"
		}
		t.Run(name, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 1)
			s, ctx := f.server, t.Context()
			path := filepath.Join(t.TempDir(), "serving.lock")
			closer, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer closer.Close()
			exclusive := func() error { return unix.Flock(int(closer.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
			checks := 0
			pair := &SnajpagentPairedWriter{
				PackageRoot: t.TempDir(),
				Fresh: func(ctx context.Context) (func(), error) {
					lock, err := os.Open(path)
					if err != nil {
						return nil, err
					}
					if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
						lock.Close()
						return nil, err
					}
					checks++
					_, err = os.Stat(path + ".closed")
					if !errors.Is(err, os.ErrNotExist) {
						lock.Close()
						return nil, sessionlaunch.ErrHeld
					}
					return func() { lock.Close() }, nil
				},
				Check: func(ctx context.Context) error { return ctx.Err() },
			}
			s.config.SnajpagentNew.PairedWriter = pair
			input := managedNewFixtureInput("managed")
			runtime := s.snajpagentWebRuntime()
			open := runtime.openProvisionedDelivery
			var closeProbe error
			runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
				// This is the confirmed pass, after intake and before the
				// reservation is written. Probe with the close operation's EX.
				closeProbe = exclusive()
				return open(ctx, gate)
			}
			discovery := &managedNewDiscovery{}
			handoff := func() (sessionPreparation, *snajpagentProvisionGrant, error) {
				transition, release, err := s.acquireSnajpagentCreationTransition(ctx)
				if err != nil {
					return sessionPreparation{}, nil, err
				}
				defer release()
				return s.handoffManagedNewLocked(ctx, transition, managedTestRequestID, input, runtime, managedNewHandoffOptions{
					checkRead: runtime.retainedPolicy, confirm: true, discovery: discovery,
				})
			}
			if _, grant, err := handoff(); !errors.Is(err, errManagedNewNeedsDiscovery) || grant != nil {
				t.Fatalf("first handoff: grant=%t, %v", grant != nil, err)
			}
			if err := exclusive(); err != nil {
				t.Fatalf("first pass retained the serving lock across discovery: %v", err)
			}
			if closeDuringDiscovery {
				if err := os.WriteFile(path+".closed", nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := unix.Flock(int(closer.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}
			discovery.err = s.discoverManagedNewModels(ctx, discovery, runtime)
			record, grant, err := handoff()
			if checks != 2 {
				t.Fatalf("expected a fresh intake check on each pass, got %d", checks)
			}
			if closeDuringDiscovery {
				if !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil {
					t.Fatalf("closed intake: grant=%t, %v", grant != nil, err)
				}
				if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("closed intake left a reservation: %v", err)
				}
				if f.opens.Load() != 0 || f.roots.Load() != 0 || f.owners.Load() != 0 || f.peer.started != 0 {
					t.Fatal("closed intake entered delivery or worker admission")
				}
				return
			}
			if !errors.Is(closeProbe, unix.EWOULDBLOCK) {
				t.Fatalf("close could take the serving lock before reservation publication: %v", closeProbe)
			}
			if err != nil || grant == nil || record.Managed.Package != pair.PackageRoot || record.State != "handed_off" {
				t.Fatalf("confirmed paired reservation: state=%s grant=%t, %v", record.State, grant != nil, err)
			}
			if err := exclusive(); err != nil {
				t.Fatalf("completed reservation blocked a close retry: %v", err)
			}
			if err := unix.Flock(int(closer.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}

			// Persist the incumbent launch before switching fresh intake.
			receipt := record.managedReceipt()
			savedRuntime := runtime
			savedRuntime.AppStorePath, savedRuntime.HostStateRoot = record.Managed.Package, record.Managed.HostStateRoot
			savedRuntime.gatewayTurns = GatewayTurnsWrite
			spec := newSnajpagentLaunchSpec(receipt, savedRuntime)
			controller := sessionlaunch.Controller{
				Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace},
				Host:     f.peer, Worker: f.peer,
				Admit: func(ctx context.Context, _ agentbackend.SessionRef, _ string) error { return ctx.Err() },
			}
			progress, err := controller.Continue(ctx, spec)
			if err != nil || progress.Phase != sessionlaunch.LeadProved {
				t.Fatalf("save incumbent launch: phase=%s, %v", progress.Phase, err)
			}

			pair.Fresh = func(context.Context) (func(), error) {
				t.Fatal("used the incumbent for fresh intake")
				return nil, sessionlaunch.ErrHeld
			}
			freshOpen := true
			fresh := &SnajpagentPairedWriter{
				PackageRoot: t.TempDir(),
				Check:       func(ctx context.Context) error { return ctx.Err() },
				Fresh: func(context.Context) (func(), error) {
					if !freshOpen {
						return nil, sessionlaunch.ErrHeld
					}
					return func() {}, nil
				},
			}
			s.config.SnajpagentNew.PairedWriter, s.config.SnajpagentNew.RetainedPairedWriter = fresh, pair
			app, release, err := s.lockFreshSnajpagentWriter(ctx, input, runtime, s.config.PackageRoot)
			if err != nil || app != fresh.PackageRoot || release == nil {
				t.Fatalf("fresh intake selected %q: %v", app, err)
			}
			release()
			freshOpen = false
			if _, _, err := s.lockFreshSnajpagentWriter(ctx, input, runtime, s.config.PackageRoot); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("closed fresh intake: %v", err)
			}
			if command, err := s.snajpagentArchiveCommand(ctx); err != nil || command != filepath.Join(fresh.PackageRoot, "bin", "dev-session") {
				t.Fatalf("archive command selected %q: %v", command, err)
			}
			reopened, grant, err := handoff()
			if err != nil || grant != nil || reopened.Managed.Package != pair.PackageRoot || f.peer.started != 1 || f.peer.workersStarted != 1 {
				t.Fatalf("saved incumbent handoff: grant=%t, host=%d, worker=%d, %v", grant != nil, f.peer.started, f.peer.workersStarted, err)
			}
			s.config.SnajpagentNew.PreviousPrimaryWriter = pair
			s.config.SnajpagentNew.RetainedPairedWriter = &SnajpagentPairedWriter{
				PackageRoot: t.TempDir(), Check: func(context.Context) error { return sessionlaunch.ErrHeld },
			}
			reopened, grant, err = handoff()
			if err != nil || grant != nil || reopened.Managed.Package != pair.PackageRoot || f.peer.started != 1 || f.peer.workersStarted != 1 {
				t.Fatalf("saved previous primary handoff: grant=%t, host=%d, worker=%d, %v", grant != nil, f.peer.started, f.peer.workersStarted, err)
			}
			pair.Check = func(context.Context) error { return sessionlaunch.ErrHeld }
			if _, grant, err := handoff(); !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil || f.peer.started != 1 {
				t.Fatalf("withdrawn incumbent handoff: grant=%t, host=%d, %v", grant != nil, f.peer.started, err)
			}
		})
	}
}

func TestPairedNewSplitOriginalEffortFallback(t *testing.T) {
	for _, changedMenu := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed_menu=%t", changedMenu), func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
			s, ctx := f.server, t.Context()
			input := managedNewFixtureInput(f.form.Get("name"))
			config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
				HostProvider: input.Provider, Profile: providerconfig.Gateway,
				Model: input.Model.Value, Effort: input.Effort.Value,
			})
			if err != nil {
				t.Fatal(err)
			}
			menu := fullFallbackTestMenu(config, input.Provider)
			menu.Profiles[0].Models[0].Efforts = []string{input.Effort.Value}
			menu.Profiles[1].Models = []providerconfig.LaunchModel{{ID: "gpt-6-sol", Efforts: []string{input.Effort.Value}}}
			menu.Fallback.Model = providerconfig.Model{ID: "gpt-6-sol"}
			menu.FallbackOriginalEffort = true
			installed := s.config.SnajpagentNew
			installed.OriginalEffortFallbackMenu = &menu
			installed.CheckOriginalEffortFallbackMenu = func(ctx context.Context) error { return ctx.Err() }
			installed.CheckTeam = installed.CheckOriginalEffortFallbackMenu
			installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
				return EnrollmentValid, ctx.Err()
			}
			s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}

			runtime := s.snajpagentWebRuntime()
			discovery := &managedNewDiscovery{}
			handoff := func() (sessionPreparation, error) {
				transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
				if err != nil {
					return sessionPreparation{}, err
				}
				defer unlock()
				record, _, err := s.handoffManagedNewLocked(ctx, transition, managedTestRequestID, input, runtime,
					managedNewHandoffOptions{checkRead: runtime.retainedPolicy, confirm: true, discovery: discovery})
				return record, err
			}
			if _, err := handoff(); !errors.Is(err, errManagedNewNeedsDiscovery) {
				t.Fatalf("first handoff did not require discovery: %v", err)
			}
			first := discovery.receipt.Snajpagent
			if !first.OriginalEffortFallback || first.IRCControlVersion != 1 {
				t.Fatal("first handoff did not freeze gateway Solo with original-effort fallback and IRC")
			}
			if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("discovery reserved the request prematurely: %v", err)
			}
			if err := s.discoverManagedNewModels(ctx, discovery, runtime); err != nil {
				t.Fatalf("model discovery failed: %v", err)
			}
			if changedMenu {
				menu.Profiles[1].Models = append(menu.Profiles[1].Models,
					providerconfig.LaunchModel{ID: "fixture-new-model", Efforts: []string{"low"}})
			}
			record, err := handoff()
			if f.calls(t) != 1 {
				t.Fatal("New did not perform exactly one model query")
			}
			if changedMenu {
				if !errors.Is(err, sessionlaunch.ErrConflict) {
					t.Fatalf("changed rendered menu returned %v, want conflict", err)
				}
				if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("changed menu left a preparation: %v", err)
				}
				return
			}
			if err != nil || record.State != "handed_off" {
				t.Fatalf("unchanged gateway Solo did not hand off: %v", err)
			}
			final := record.Managed.Identity
			if final.LeadIncarnation != first.LeadIncarnation || final.ConfigDigest != first.ConfigDigest {
				t.Fatal("handoff changed the discovered IRC identity or config")
			}
			saved := record.managedReceipt()
			if _, err := s.installedSnajpagentProviderConfig(saved); err != nil {
				t.Fatalf("accepted config did not reconstruct: %v", err)
			}
			replay, err := handoff()
			if err != nil || !replay.managedReceipt().sameRequest(saved) || f.calls(t) != 1 {
				t.Fatalf("exact request replay changed the saved handoff: %v", err)
			}
		})
	}
}

func TestPairedNewSplitWorkerWait(t *testing.T) {
	for _, name := range []string{"withdraw action", "withdraw read", "runtime contention", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
			s, ctx := f.server, t.Context()
			f.file(t, "hold-2")
			response := f.request(ctx)
			if response.Code != http.StatusAccepted {
				t.Fatalf("paired New handoff = %d %s", response.Code, response.Body.String())
			}
			f.entered(t, 2)
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil {
				t.Fatal(err)
			}
			s.operationMu.Lock()
			work := s.preparationWork[record.RequestID]
			s.operationMu.Unlock()
			if !work.dispatched || work.managedProvision == nil {
				t.Fatal("accepted worker lost its original handoff")
			}
			grant := work.managedProvision
			grant.handoffMu.Lock()
			witness := grant.handoffActive
			grant.handoffMu.Unlock()
			if witness || grant.used.Load() || f.opens.Load() != 2 || f.gates.Load() != 8 {
				t.Fatalf("worker query retained a witness, grant use or open store: witness=%t used=%t opens=%d gates=%d",
					witness, grant.used.Load(), f.opens.Load(), f.gates.Load())
			}

			// Status and an exact replay read the already durable handoff
			// during discovery without starting a second worker or query.
			req := httptest.NewRequest(http.MethodGet, s.config.BaseURL+"/sessions/preparations/"+record.RequestID, nil)
			req.Header.Set("X-Workspace-Preparation-Receipt", record.ReceiptID)
			status, found, err := s.confirmManagedPreparationStatus(req.WithContext(ctx), record.RequestID, false)
			if err != nil || !found || status.managed == nil || status.managed.State != "running" {
				t.Fatalf("competing status: found=%t err=%v", found, err)
			}
			status.release()
			assertPreparationUnconfirmed(t, f.request(ctx), record.RequestID)
			creation, err := session.LockCreation(s.config.AuthorityDir, record.Slug)
			if err != nil {
				t.Fatalf("worker discovery retained creation lock: %v", err)
			}
			runtimeLock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
			if err != nil {
				creation.Close()
				t.Fatalf("worker discovery retained runtime lock: %v", err)
			}

			done := make(chan struct{})
			switch name {
			case "withdraw action":
				f.action.Store(false)
			case "withdraw read":
				f.read.Store(false)
			case "runtime contention":
				// Keep the foreign destination locked through the one reentry.
				defer runtimeLock.Close()
				defer creation.Close()
			case "shutdown":
				go func() { s.Close(); close(done) }()
			}
			if name != "runtime contention" {
				runtimeLock.Close()
				creation.Close()
			}
			if name != "shutdown" {
				f.release(t, 2)
				go func() { s.operationWG.Wait(); close(done) }()
			}
			awaitPairedNewSplit(t, done)
			if f.calls(t) != 2 || f.opens.Load() != 2 || f.gates.Load() != 8 || f.roots.Load() != 0 ||
				f.owners.Load() != 0 || f.peer.started != 0 || grant.used.Load() {
				t.Fatalf("held worker repeated work: calls=%d opens=%d gates=%d roots=%d owners=%d host=%d grant=%t",
					f.calls(t), f.opens.Load(), f.gates.Load(), f.roots.Load(), f.owners.Load(), f.peer.started, grant.used.Load())
			}
			if _, err := s.readSnajpagentInitialInput(record.managedReceipt()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("held worker left issuance: %v", err)
			}
		})
	}
}

func TestPairedNewSplitWorkerRedecidesOriginalInput(t *testing.T) {
	for _, issue := range []bool{false, true} {
		t.Run(fmt.Sprintf("issued=%t", issue), func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
			s, ctx := f.server, t.Context()
			f.file(t, "hold-2")
			wireDone := make(chan error, 1)
			s.config.snajpagentWebNew.runtime.verifyOwner = func(_ context.Context, dotdir, _ string, owner ownerlaunch.Owner) error {
				f.owners.Add(1)
				if !issue || owner != f.peer.owner {
					return sessionlaunch.ErrConflict
				}
				record, err := s.readManagedPreparation(managedTestRequestID)
				if err != nil {
					return err
				}
				directory := filepath.Join(dotdir, "sessions", owner.SessionID)
				if err := os.MkdirAll(directory, 0700); err != nil {
					return err
				}
				original := &pairedNewFixture{receipt: record.managedReceipt(), peer: f.peer}
				startSnajpagentNewRuntimePeerConnections(t, directory, wireDone, 1, func(w *initialInputWirePeer, _ int) error {
					if err := original.exchange(w, true); err != nil {
						return err
					}
					id := record.Managed.OperationID
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, original.nativeResult("committed")); err != nil {
						return err
					}
					return w.closed()
				})
				return nil
			}
			if response := f.request(ctx); response.Code != http.StatusAccepted {
				t.Fatalf("paired New handoff = %d %s", response.Code, response.Body.String())
			}
			f.entered(t, 2)
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil {
				t.Fatal(err)
			}
			runtime := s.snajpagentWebRuntime()
			runtime.AppStorePath, runtime.HostStateRoot = s.managedNewRuntimeScope(runtime)
			receipt := record.managedReceipt()
			spec := newSnajpagentLaunchSpec(receipt, runtime)
			var original []byte
			_, err = s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, f.peer, f.peer,
				func(ctx context.Context, c *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
					if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
						return sessionlaunch.Progress{}, err
					}
					selected, err := s.installedSnajpagentProvider(ctx, receipt)
					if err != nil {
						return sessionlaunch.Progress{}, err
					}
					ini, err := snajpagentAcceptedProvider(selected, receipt, nil)
					if err != nil {
						return sessionlaunch.Progress{}, err
					}
					dotdir := filepath.Join(spec.InstanceDirectory, "members", "lead", "dotdir")
					if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, ini, true, func() error { return nil }); err != nil {
						return sessionlaunch.Progress{}, err
					}
					progress, err := c.Continue(ctx, spec)
					if err != nil || !issue {
						return progress, err
					}
					ref := snajpagentRetainedInitialInputRef(progress, receipt)
					original, err = json.Marshal(snajpagentInitialInputIssuance{
						Schema: 1, ReceiptID: receipt.ReceiptID, Owner: ref.Owner, Wire: record.Snapshot.Goal,
						Observation: compositionInputObservation(ref, receipt.Request.InitialInput).Observation,
					})
					if err != nil {
						return progress, err
					}
					return progress, publishSnajpagentPrivateFile(s.snajpagentInitialInputPath(receipt), original)
				})
			if err != nil {
				t.Fatal(err)
			}
			if issue {
				f.action.Store(false)
				f.file(t, "fail-2")
			}
			f.release(t, 2)
			done := make(chan struct{})
			go func() { s.operationWG.Wait(); close(done) }()
			awaitPairedNewSplit(t, done)

			wantOwners := int32(0)
			wantPhase := sessionlaunch.LeadProved
			if issue {
				awaitInitialInputPeer(t, wireDone)
				assertManagedNewFile(t, s.snajpagentInitialInputPath(receipt), original)
				wantOwners, wantPhase = 1, sessionlaunch.Ready
			}
			controller := sessionlaunch.Controller{Bindings: session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}}
			progress, err := controller.Inspect(spec)
			if err != nil || progress.Phase != wantPhase || f.owners.Load() != wantOwners || f.calls(t) != 2 ||
				f.opens.Load() != 2 || f.gates.Load() != 8 || f.roots.Load() != 1 || f.peer.started != 1 || f.peer.workersStarted != 1 {
				t.Fatalf("redecision = %s, %v; owners=%d models=%d opens=%d gates=%d roots=%d effects=%d/%d",
					progress.Phase, err, f.owners.Load(), f.calls(t), f.opens.Load(), f.gates.Load(), f.roots.Load(), f.peer.started, f.peer.workersStarted)
			}
		})
	}
}

func TestPairedNewSplitWorkerCompletesAndReadReplays(t *testing.T) {
	for _, test := range []struct {
		name                                    string
		version, gates                          int
		collision, terminal, files, pairedFiles bool
	}{
		{name: "private v1 opener", version: 1, gates: 13},
		{name: "file-only", version: 2, gates: 14, files: true},
		{name: "paired file-only", version: 2, gates: 14, files: true, pairedFiles: true},
		{name: "v2 pending on another slug", version: 2, gates: 13, collision: true},
		{name: "v2 terminal exact claim", version: 2, gates: 14, collision: true, terminal: true},
		{name: "v2 unrelated terminal claim", version: 2, gates: 14, terminal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkPairedNewSplitWorker(t, test.version, int32(test.gates), test.collision, test.terminal, test.files, test.pairedFiles)
		})
	}
}

func checkPairedNewSplitWorker(t *testing.T, version int, wantGates int32, collision, terminal, files, pairedFiles bool) {
	t.Helper()
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, version)
	if files {
		f.peer.owner.PID = int32(os.Getpid())
	}
	fixture := f.useInstalledComposition(t, func(services *SnajpagentNewServices) {
		if files {
			services.CheckAttachmentUpload = func(ctx context.Context) error { return ctx.Err() }
			services.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
		}
	})
	s, ctx := f.server, t.Context()
	input := managedNewFixtureInput("managed")
	if files {
		draft, err := s.uploadStore.NewDraft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		staging := &uploads.Backend{Store: s.uploadStore, ScopeID: draft.ID}
		const body = "retained original files"
		file, err := staging.Create(ctx, conversation.UploadRequest{
			ClientID: "00000000-0000-4000-8000-000000000057", Name: "readme.txt", Size: int64(len(body)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := staging.Append(ctx, file.ID, 0, planDigest(body), strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		if _, err := staging.Complete(ctx, file.ID); err != nil {
			t.Fatal(err)
		}
		input.RawPrompt, input.UploadScope, input.Attachments = "", draft.ID, []string{file.ID}
		f.form.Set("goal", "")
		f.form.Set("uploadScope", draft.ID)
		f.form.Set("attachmentIds", file.ID)
	}
	runtime := s.snajpagentWebRuntime()
	runtime.host, runtime.PackageRoot = fixture.host, fixture.PackageRoot
	open := runtime.openProvisionedDelivery
	if open == nil || runtime.managedPolicy == nil {
		t.Fatal("paired write did not compose the real policy and opener")
	}
	runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		f.opens.Add(1)
		return open(ctx, func(ctx context.Context, run func() error) error {
			f.gates.Add(1)
			return gate(ctx, run)
		})
	}
	discovery := &managedNewDiscovery{}
	handoff := func() (sessionPreparation, *snajpagentProvisionGrant, error) {
		transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
		if err != nil {
			return sessionPreparation{}, nil, err
		}
		defer unlock()
		return s.handoffManagedNewLocked(ctx, transition, managedTestRequestID, input, runtime, managedNewHandoffOptions{
			checkRead: runtime.retainedPolicy, confirm: true, discovery: discovery,
		})
	}
	var paired *SnajpagentPairedWriter
	if files {
		installed := s.config.SnajpagentNew
		paired = &SnajpagentPairedWriter{
			PackageRoot: t.TempDir(),
			Check:       func(ctx context.Context) error { return ctx.Err() },
			Fresh:       func(ctx context.Context) (func(), error) { return func() {}, ctx.Err() },
		}
		catalogPath := filepath.Join(s.uploadStore.Directory, "catalog.json")
		before, err := os.ReadFile(catalogPath)
		if err != nil {
			t.Fatal(err)
		}
		admitName := func() error {
			transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
			if err != nil {
				return err
			}
			defer unlock()
			return s.admitManagedNameSuggestion(ctx, transition, managedTestRequestID, input)
		}
		if err := admitName(); err != nil {
			t.Fatalf("ordinary file naming admission failed: %v", err)
		}
		installed.PairedWriter = paired
		if err := admitName(); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("paired file naming admission: %v", err)
		}
		if _, grant, err := handoff(); !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil {
			t.Fatalf("paired fresh attachment reservation: %v", err)
		}
		if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("denied fresh upload left a preparation: %v", err)
		}
		assertManagedNewFile(t, catalogPath, before)
		if pairedFiles {
			installed.CheckAttachmentUpload = nil
			allow := func(ctx context.Context) error { return ctx.Err() }
			paired.CheckDirectUpload, paired.CheckFileContinuity = allow, allow
			if admitName() == nil {
				t.Fatal("paired upload without recovery")
			}
			paired.CheckFileRecovery = allow
			if err := admitName(); err != nil {
				t.Fatalf("paired file naming: %v", err)
			}
		} else {
			installed.PairedWriter = nil
		}
	}
	if _, _, err := handoff(); !errors.Is(err, errManagedNewNeedsDiscovery) {
		t.Fatalf("first handoff decision = %v", err)
	}
	if files {
		catalog, err := os.ReadFile(filepath.Join(s.uploadStore.Directory, "catalog.json"))
		if err != nil || strings.Contains(string(catalog), "preparation:"+managedTestRequestID) {
			t.Fatalf("discovery claimed files: %v", err)
		}
	}
	discovery.err = s.discoverManagedNewModels(ctx, discovery, runtime)
	record, grant, err := handoff()
	if err != nil || grant == nil || record.State != "handed_off" {
		t.Fatalf("fresh handoff = %s, grant=%t, %v", record.State, grant != nil, err)
	}

	// Run the actual accepted worker with the private composition host. This
	// fixture omits the installed system-unit guard, which is independently
	// covered by the existing installed contract.
	runtime.installedWeb = false
	if pairedFiles {
		if record.Managed.Package != paired.PackageRoot {
			t.Fatal("wrong file writer")
		}
		continuity := paired.CheckFileContinuity
		paired.CheckFileContinuity = nil
		if _, err := s.runAcceptedManagedNew(ctx, record, runtime, grant); err == nil || f.peer.started != 0 {
			t.Fatal("revoked file proof launched worker")
		}
		paired.CheckFileContinuity = continuity
	} else if paired != nil {
		// Introducing a pair after acceptance must keep the original file
		// authority available to its already reserved A preparation.
		paired.Fresh = func(context.Context) (func(), error) { return nil, sessionlaunch.ErrHeld }
		s.config.SnajpagentNew.PairedWriter = paired
	}
	receipt := record.managedReceipt()
	if version == 2 && !files {
		f.retainSelection(t, receipt, collision && terminal, terminal)
	}
	participant := &pairedNewFixture{
		server: s, receipt: receipt, peer: f.peer, prepared: snajpagentPreparedNew{Wire: record.Snapshot.Goal},
	}
	wireDone := make(chan error, 1)
	runtime.verifyOwner = func(_ context.Context, dotdir, _ string, owner ownerlaunch.Owner) error {
		if owner != f.peer.owner {
			return sessionlaunch.ErrConflict
		}
		if f.owners.Add(1) != 1 {
			return nil
		}
		if collision {
			t.Error("colliding selection reached the initial-input owner")
			return sessionlaunch.ErrHeld
		}
		if f.opens.Load() != 3 || f.gates.Load() != wantGates {
			return fmt.Errorf("preflight and checked close did not finish: opens=%d gate calls=%d", f.opens.Load(), f.gates.Load())
		}
		directory := filepath.Join(dotdir, "sessions", owner.SessionID)
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		startSnajpagentNewRuntimePeerConnections(t, directory, wireDone, 2, func(w *initialInputWirePeer, index int) error {
			if index == 0 {
				return participant.submit(w, "committed")
			}
			return participant.passiveLookup(w, "committed")
		})
		return nil
	}
	progress, err := s.runAcceptedManagedNew(ctx, record, runtime, grant)
	var wantOwners int32
	if collision {
		if !errors.Is(err, errSnajpagentDeliveryClaimCollision) || progress.Phase != sessionlaunch.LeadProved ||
			progress.Binding.Revision != 2 || progress.Lead != f.peer.owner {
			t.Fatalf("held worker = %s, %v", progress.Phase, err)
		}
		participant.noIssuance(t)
		if retained, err := s.readManagedPreparation(record.RequestID); err != nil ||
			retained.State != "handed_off" || retained.ReceiptID != record.ReceiptID || retained.Attempt != record.Attempt {
			t.Fatalf("hold lost the original handoff: %s, %v", retained.State, err)
		}
	} else {
		if err != nil || progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 || progress.Input.Sequence != 25 {
			select {
			case peerErr := <-wireDone:
				t.Fatalf("accepted worker = %s, %v; peer: %v", progress.Phase, err, peerErr)
			default:
				t.Fatalf("accepted worker = %s, %v", progress.Phase, err)
			}
		}
		awaitInitialInputPeer(t, wireDone)
		wantOwners = 2
		if version == 2 && !files {
			checkManagedSoloReadyStatus(t, s, record)
		}
		if files {
			ref := snajpagentRetainedInitialInputRef(progress, receipt).Conversation
			scope, err := s.uploadStore.ExistingSessionScope(ctx, ref.Session.Slug, snajpagentUploadThread(ref), record.Epoch)
			if err != nil || scope.ID != input.UploadScope {
				t.Fatalf("Ready lost the adopted upload binding: %v", err)
			}
			path := filepath.Join(s.uploadStore.Directory, "files", input.Attachments[0], "file.txt")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !grant.used.Load() || f.calls(t) != 2 || f.opens.Load() != 3 || f.gates.Load() != wantGates ||
		f.owners.Load() != wantOwners || f.roots.Load() != 1 || f.peer.started != 1 || f.peer.workersStarted != 1 {
		t.Fatalf("paired worker repeated work: models=%d opens=%d gates=%d owners=%d roots=%d effects=%d/%d",
			f.calls(t), f.opens.Load(), f.gates.Load(), f.owners.Load(), f.roots.Load(), f.peer.started, f.peer.workersStarted)
	}

	config := s.config
	s.Close()
	installed := *config.SnajpagentNew
	installed.GatewayTurns = GatewayTurnsRead
	config.SnajpagentNew = &installed
	config.snajpagentWebNew = nil
	f.server = reopenManagedNewServer(t, config)
	readRuntime := f.server.snajpagentWebRuntime()
	if readRuntime.managedPolicy != nil || readRuntime.openProvisionedDelivery != nil || !f.server.snajpagentWebCanRead() {
		t.Fatal("paired read either lost recovery or retained a fresh writer")
	}
	response := f.request(ctx)
	var status preparationStatus
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &status) != nil ||
		status.ReceiptID != record.ReceiptID || status.Attempt != record.Attempt || f.calls(t) != 2 ||
		f.opens.Load() != 3 || f.gates.Load() != wantGates || f.owners.Load() != wantOwners {
		t.Fatalf("paired read replay = %d %s", response.Code, response.Body.String())
	}
}

func checkManagedSoloReadyStatus(t *testing.T, s *Server, record sessionPreparation) {
	t.Helper()
	services := s.snajpagentHistory.services.protected
	checkPair := services.checkPair
	defer func() { services.checkPair = checkPair }()

	var deadlines []time.Time
	progressURL := s.config.BaseURL + "/api/session-creations/" + record.RequestID
	get := func(ctx context.Context, address, receipt string, check func(context.Context, int) error) *httptest.ResponseRecorder {
		deadlines = nil
		services.checkPair = func(ctx context.Context) error {
			deadline, _ := ctx.Deadline()
			deadlines = append(deadlines, deadline)
			if check != nil {
				if err := check(ctx, len(deadlines)); err != nil {
					return err
				}
			}
			return checkPair(ctx)
		}
		req := httptest.NewRequest(http.MethodGet, address, nil).WithContext(ctx)
		req.Header.Set("X-Workspace-Preparation-Receipt", receipt)
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, req)
		return response
	}
	checkReady := func(response *httptest.ResponseRecorder) {
		t.Helper()
		var status preparationStatus
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &status) != nil ||
			status.State != "ready" || status.CanonicalURL != "/"+record.Slug+"/" ||
			status.RequestID != record.RequestID || status.ReceiptID != record.ReceiptID || status.Attempt != record.Attempt ||
			len(deadlines) != 6 {
			t.Fatalf("exact Solo Ready status = %d, state %q, authority checks %d", response.Code, status.State, len(deadlines))
		}
	}
	delayLanding := func(ctx context.Context, check int) error {
		if check != 2 {
			return nil
		}
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	ctx := t.Context()
	checkReady(get(ctx, progressURL, record.ReceiptID, nil))
	checkReady(get(ctx, progressURL, record.ReceiptID, delayLanding))
	if !deadlines[1].After(deadlines[0]) {
		t.Fatal("landing reused the cheap receipt deadline")
	}
	for _, deadline := range deadlines[2:] {
		if !deadline.Equal(deadlines[1]) {
			t.Fatal("landing and final authority checks used separate deadlines")
		}
	}
	page := get(ctx, s.config.BaseURL+"/creations/"+record.RequestID+"/", "", delayLanding)
	if page.Code != http.StatusOK || len(deadlines) != 6 || !strings.Contains(page.Body.String(), `data-preparation="`+record.RequestID+`"`) {
		t.Fatalf("exact Solo Ready page = %d, authority checks %d", page.Code, len(deadlines))
	}

	if rejected := get(ctx, progressURL, record.ReceiptID, func(ctx context.Context, _ int) error {
		<-ctx.Done()
		return ctx.Err()
	}); rejected.Code == http.StatusOK || len(deadlines) != 1 {
		t.Fatalf("expired receipt proof = %d, authority checks %d", rejected.Code, len(deadlines))
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	if rejected := get(cancelled, progressURL, record.ReceiptID, func(ctx context.Context, check int) error {
		if check == 2 {
			cancel()
		}
		return ctx.Err()
	}); rejected.Code == http.StatusOK || len(deadlines) != 2 {
		t.Fatalf("cancelled landing = %d, authority checks %d", rejected.Code, len(deadlines))
	}
	if rejected := get(ctx, progressURL, record.ReceiptID, func(_ context.Context, check int) error {
		if check == 6 {
			return sessionlaunch.ErrHeld
		}
		return nil
	}); rejected.Code != http.StatusNotFound || len(deadlines) != 6 {
		t.Fatalf("withdrawn publication authority = %d, authority checks %d", rejected.Code, len(deadlines))
	}
	if rejected := get(ctx, progressURL, strings.Repeat("0", 64), nil); rejected.Code != http.StatusNotFound || len(deadlines) != 1 {
		t.Fatalf("foreign receipt = %d, authority checks %d", rejected.Code, len(deadlines))
	}
	locked, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
	if err != nil {
		t.Fatal(err)
	}
	busy := get(ctx, progressURL, record.ReceiptID, nil)
	if err := locked.Close(); err != nil {
		t.Fatal(err)
	}
	var busyStatus map[string]string
	if busy.Code != http.StatusServiceUnavailable || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) ||
		json.Unmarshal(busy.Body.Bytes(), &busyStatus) != nil || len(busyStatus) != 3 ||
		busyStatus["requestId"] != record.RequestID || busyStatus["code"] != "preparation_status_busy" ||
		busyStatus["error"] != http.StatusText(http.StatusServiceUnavailable) {
		t.Fatalf("busy runtime = %d, authority checks %d", busy.Code, len(deadlines))
	}
	checkReady(get(ctx, progressURL, record.ReceiptID, nil))
}

// Seed through an independent handle under transition EX. Check the original
// row again after the worker and replay have released their handles.
func (f *pairedNewSplitFixture) retainSelection(t *testing.T, receipt snajpagentCreationReceipt, exact, terminal bool) {
	t.Helper()
	const id = "77777777-7777-4777-8777-777777777777"
	const otherID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	owner := f.peer.owner
	progress := sessionlaunch.Progress{Lead: owner, Binding: session.BackendBinding{
		Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Backend: snajpagentNewBackend,
		SessionIncarnation: receipt.Snajpagent.SessionIncarnation,
	}}
	ref := snajpagentRetainedInitialInputRef(progress, receipt).Conversation
	requestID := receipt.Request.InitialInput.OperationID
	if !exact {
		ref.Session.Slug = "2026-12-11-other"
		ref.Session.Incarnation, ref.Incarnation = strings.Repeat("a", 64), strings.Repeat("b", 64)
		owner.SessionID, owner.InstanceID, requestID = strings.Repeat("c", 32), strings.Repeat("d", 32), otherID
		ref.NativeID = owner.SessionID
	}
	ctx := t.Context()
	fixture := deliveryClaimFixture{server: f.server}
	validate := func(inputdelivery.ManagedSelectionRecord) error { return nil }
	var original inputdelivery.ManagedSelectionRecord
	err := fixture.withProvisionedManagedStore(ctx, unix.LOCK_EX, false, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
		seedSnajpagentSelection(t, ctx, store.managed, ref, owner, id, requestID, terminal)
		var err error
		original, err = store.managed.LoadSelection(ctx, id, validate)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := fixture.withProvisionedManagedStore(ctx, unix.LOCK_EX, false, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
			got, err := store.managed.LoadSelection(ctx, id, validate)
			if err == nil && !reflect.DeepEqual(got, original) {
				return errors.New("New changed the retained selection row")
			}
			return err
		}); err != nil {
			t.Error(err)
		}
	})
}

func TestInstalledPairedNewComposition(t *testing.T) {
	for _, test := range []struct {
		name      string
		mode      GatewayTurnsMode
		legacy    bool
		wantRead  bool
		wantWrite bool
	}{
		{name: "write", mode: GatewayTurnsWrite, wantRead: true, wantWrite: true},
		{name: "read", mode: GatewayTurnsRead, wantRead: true},
		{name: "mixed", mode: GatewayTurnsWrite, legacy: true},
		{name: "malformed", mode: "invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, test.mode, 1)
			f.useInstalledComposition(t, func(config *SnajpagentNewServices) { config.GatewayTextV1 = test.legacy })
			s, ctx := f.server, t.Context()
			canRead, canWrite := s.snajpagentWebCanRead(), s.snajpagentWebCapability() != nil
			if canRead != test.wantRead || canWrite != test.wantWrite {
				t.Fatalf("composition read/write=%t/%t, want %t/%t", canRead, canWrite, test.wantRead, test.wantWrite)
			}
			if !canWrite {
				response := f.request(ctx)
				if response.Code == http.StatusAccepted {
					t.Fatalf("held mode accepted fresh work: %s", response.Body.String())
				}
				if f.calls(t) != 0 {
					t.Fatal("held mode queried models")
				}
				return
			}
			runtime := s.snajpagentWebRuntime()
			receipt := snajpagentNewFixture()
			receipt.Workspace = s.config.Workspace
			req := &receipt.Request
			req.HostProvider = s.config.SnajpagentNew.GatewayProvider
			req.InitialInput.BrowserID = req.PreparationID
			req.InitialInput.AttachmentIDs = []string{}
			req.InitialInput.WireSHA256 = planDigest(strings.TrimSpace(req.InitialInput.Text))
			req.InitialInput.PayloadDigest = req.InitialInput.digest()
			if err := runtime.managedPolicy(ctx, receipt); err != nil {
				t.Fatalf("exact gateway receipt was held: %v", err)
			}
			for _, change := range []struct {
				name string
				edit func(*snajpagentCreationReceipt)
			}{
				{"foreign workspace", func(r *snajpagentCreationReceipt) { r.Workspace = "/foreign" }},
				{"foreign registration", func(r *snajpagentCreationReceipt) { r.WorkspaceName = "foreign" }},
				{"foreign gateway", func(r *snajpagentCreationReceipt) { r.Request.HostProvider = "foreign" }},
				{"different attempt", func(r *snajpagentCreationReceipt) { r.Request.PreparationID = preparationTestID(2) }},
				{"automatic goal", func(r *snajpagentCreationReceipt) { r.Request.AutomaticGoal = true }},
				{"different wire", func(r *snajpagentCreationReceipt) { r.Request.InitialInput.WireSHA256 = planDigest("foreign") }},
				{"attachments", func(r *snajpagentCreationReceipt) {
					r.Request.InitialInput.AttachmentIDs = []string{preparationTestID(3)}
				}},
				{"slash command", func(r *snajpagentCreationReceipt) {
					r.Request.InitialInput.Text = "/model"
					r.Request.InitialInput.PayloadDigest = r.Request.InitialInput.digest()
					r.Request.InitialInput.WireSHA256 = planDigest(r.Request.InitialInput.Text)
				}},
			} {
				t.Run(change.name, func(t *testing.T) {
					crossed := receipt
					change.edit(&crossed)
					if err := runtime.managedPolicy(ctx, crossed); err == nil {
						t.Fatal("foreign receipt was admitted")
					}
				})
			}
			if f.calls(t) != 0 {
				t.Fatal("receipt policy queried models")
			}
		})
	}
}

func TestInstalledPairedNewRechecksAutomaticGoalGrant(t *testing.T) {
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
	granted, checks := true, 0
	f.useInstalledComposition(t, func(config *SnajpagentNewServices) {
		config.CheckGoalPolicy = func(ctx context.Context) error {
			checks++
			if !granted {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
	})
	s, ctx := f.server, t.Context()
	if !s.snajpagentGoalLaunchQualified() || s.snajpagentWebCapability() == nil {
		t.Fatal("fixture did not compose a qualified New writer")
	}
	policy := s.snajpagentWebRuntime().managedPolicy
	receipt := snajpagentNewFixture()
	receipt.Workspace = s.config.Workspace
	receipt.Snajpagent.GoalPolicyV1 = true
	request := &receipt.Request
	request.HostProvider, request.AutomaticGoal = s.config.SnajpagentNew.GatewayProvider, true
	input := &request.InitialInput
	input.BrowserID, input.AttachmentIDs = request.PreparationID, []string{}
	input.WireSHA256 = planDigest(strings.TrimSpace(input.Text))
	input.PayloadDigest = input.digest()

	if err := policy(ctx, receipt); err != nil || checks != 1 {
		t.Fatalf("qualified opt-in with its goal grant = %v, checks %d", err, checks)
	}
	granted = false
	if err := policy(ctx, receipt); !errors.Is(err, sessionlaunch.ErrHeld) || checks != 2 {
		t.Fatalf("same opt-in after withdrawing only the goal grant = %v, checks %d", err, checks)
	}
	request.AutomaticGoal = false
	if err := policy(ctx, receipt); err != nil || checks != 2 {
		t.Fatalf("manual-off request needed the automatic goal grant: %v, checks %d", err, checks)
	}
}

func TestInstalledPairedNewUsesExactProvisionedOpen(t *testing.T) {
	for _, name := range []string{"exact", "exact v2", "marker missing", "DB missing", "foreign name", "v2 store with v1 reader", "changed after open", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			version := 1
			if name == "exact v2" || name == "v2 store with v1 reader" {
				version = 2
			}
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, version)
			f.useInstalledComposition(t, func(config *SnajpagentNewServices) {
				if name == "v2 store with v1 reader" {
					config.ManagedSessionV1 = false
				}
			})
			s := f.server
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
				t.Fatal(err)
			}
			marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, s.config.Workspace)
			db := inputdelivery.ManagedPath(s.config.UserStateRoot, s.config.Workspace)
			wantCalls := 4
			switch name {
			case "v2 store with v1 reader":
				wantCalls = 1
			case "marker missing":
				wantCalls = 1
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			case "DB missing":
				wantCalls = 2
				if err := os.Remove(db); err != nil {
					t.Fatal(err)
				}
			case "foreign name":
				wantCalls = 1
				wire, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				foreign := strings.Replace(string(wire), `"workspaceName":"example"`, `"workspaceName":"other"`, 1)
				if foreign == string(wire) {
					t.Fatal("fixture did not change the workspace name")
				}
				if err := os.WriteFile(marker, []byte(foreign), 0600); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				cancel()
				wantCalls = 0
			}

			calls := 0
			gate := func(_ context.Context, run func() error) error {
				calls++
				if name == "changed after open" && calls == 3 {
					if err := os.Remove(marker); err != nil {
						t.Fatal(err)
					}
				}
				return run()
			}
			runtime := s.snajpagentWebRuntime()
			store, err := runtime.openProvisionedDelivery(ctx, gate)
			if name == "exact" || name == "exact v2" {
				if err != nil || store.managed == nil ||
					!store.managed.MatchesManagedScope(s.config.UserStateRoot, f.scope) ||
					!store.managed.MatchesManagedScope(s.config.UserStateRoot, store.scope) {
					t.Fatalf("exact provisioned opener = %v", err)
				}
				cancel()
				if err := store.managed.Close(context.WithoutCancel(ctx)); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || store.managed != nil {
				t.Fatalf("ambiguous state returned a store: %v", err)
			}
			if calls != wantCalls {
				t.Fatalf("borrowed Gate calls = %d, want %d", calls, wantCalls)
			}
			if name == "marker missing" || name == "changed after open" || name == "DB missing" {
				missing := marker
				if name == "DB missing" {
					missing = db
				}
				if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("opener recreated absent storage: %v", err)
				}
			}
			entries, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				target = strings.TrimSuffix(target, " (deleted)")
				if target == db || strings.HasPrefix(target, db+"-") {
					t.Fatal("SQLite handle survived the open/close cut")
				}
			}
			if f.calls(t) != 0 {
				t.Fatal("opener queried models")
			}
		})
	}
}

func TestInstalledPairedNewMountedWorkerRechecksDeclaration(t *testing.T) {
	for _, name := range []string{"write authority", "read pair", "store loss", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 1)
			fixture := f.useInstalledComposition(t, nil)
			s := f.server
			s.config.snajpagentWebNew.runtime.host = fixture.host
			s.config.snajpagentWebNew.runtime.PackageRoot = fixture.PackageRoot
			f.file(t, "hold-2")
			response := f.request(t.Context())
			if response.Code != http.StatusAccepted {
				t.Fatalf("mounted paired handoff = %d %s", response.Code, response.Body.String())
			}
			f.entered(t, 2)
			done := make(chan struct{})
			switch name {
			case "write authority":
				f.action.Store(false)
			case "read pair":
				f.read.Store(false)
			case "store loss":
				marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, s.config.Workspace)
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			case "shutdown":
				go func() { s.Close(); close(done) }()
			}
			if name != "shutdown" {
				f.release(t, 2)
				go func() { s.operationWG.Wait(); close(done) }()
			}
			awaitPairedNewSplit(t, done)
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil || record.State != "handed_off" {
				t.Fatalf("withdrawal changed exact handoff: %s, %v", record.State, err)
			}
			if _, err := s.readSnajpagentInitialInput(record.managedReceipt()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("withdrawn declaration left issuance: %v", err)
			}
			if f.calls(t) != 2 || f.roots.Load() != 0 || f.peer.started != 0 || f.peer.workersStarted != 0 {
				t.Fatal("withdrawal repeated discovery or reached a native or provisioning effect")
			}
		})
	}
}

func TestInstalledPairedNewMountedHandoffRequiresStore(t *testing.T) {
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 1)
	f.useInstalledComposition(t, nil)
	s := f.server
	marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, s.config.Workspace)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	assertPreparationUnconfirmed(t, f.request(t.Context()), managedTestRequestID)
	if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing store left an accepted preparation: %v", err)
	}
	if _, err := os.Lstat(s.creationPath("2026-12-11-managed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing store left a receipt: %v", err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handoff recreated missing provision record: %v", err)
	}
	if f.calls(t) != 1 || f.roots.Load() != 0 || f.peer.started != 0 {
		t.Fatal("missing store repeated discovery or caused an effect")
	}
}

func TestPairedNewWebRejectsWriterChange(t *testing.T) {
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
	s, ctx := f.server, t.Context()
	pair := func(app string) *SnajpagentPairedWriter {
		return &SnajpagentPairedWriter{
			PackageRoot: app, Check: func(ctx context.Context) error { return ctx.Err() },
			Fresh: func(ctx context.Context) (func(), error) { return func() {}, ctx.Err() },
		}
	}
	installed := s.config.SnajpagentNew
	old := pair(t.TempDir())
	installed.PairedWriter = old
	discovery := &managedNewDiscovery{}
	runtime := s.snajpagentWebRuntime()
	attempt := func() (sessionPreparation, *snajpagentProvisionGrant, error) {
		transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
		if err != nil {
			return sessionPreparation{}, nil, err
		}
		defer unlock()
		return s.handoffManagedNewLocked(ctx, transition, managedTestRequestID, managedNewFixtureInput("managed"), runtime, managedNewHandoffOptions{
			checkRead: runtime.retainedPolicy, confirm: true, discovery: discovery,
		})
	}
	if _, grant, err := attempt(); !errors.Is(err, errManagedNewNeedsDiscovery) || grant != nil || discovery.packageRoot != old.PackageRoot {
		t.Fatalf("first discovery decision = %v", err)
	}
	if err := s.discoverManagedNewModels(ctx, discovery, runtime); err != nil {
		t.Fatal(err)
	}
	installed.PairedWriter = pair(t.TempDir())
	if _, grant, err := attempt(); !errors.Is(err, sessionlaunch.ErrConflict) || grant != nil {
		t.Fatalf("app drift with unchanged provider accepted: %v", err)
	}
	if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("app drift left a reservation: %v", err)
	}
	if f.calls(t) != 1 || f.opens.Load() != 0 || f.roots.Load() != 0 {
		t.Fatal("app drift contacted discovery again or began provisioning")
	}
}

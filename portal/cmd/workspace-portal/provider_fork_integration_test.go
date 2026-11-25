//go:build naming_runtime_integration

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

// This case is executable only in the same frozen disposable VM as naming.
// All commands are from the selected package; only model responses are synthetic.
func TestManagedProviderForkPortalIntegration(t *testing.T) {
	t.Log("phase=provider_setup")
	f := newManagedProviderFork(t)
	const target, control = "2026-11-25-portal-fork", "2026-11-25-portal-control"
	f.cli("start", target, "--as-is", "--no-attach", "--team", "solo", "--model", "gpt-5.5", "--effort", "low", "--provider", "openai", "--goal-file", f.goal("PORTAL_ROOT_SEED"))
	f.cli("team", "add", target, "implementer", "--as-is", "--model", "gpt-5.5", "--effort", "low")
	f.cli("start", control, "--as-is", "--no-attach", "--team", "solo", "--model", "gpt-5.5", "--effort", "low", "--provider", "openai", "--goal-file", f.goal("PORTAL_CONTROL_SEED"))
	root := f.summary(target).Codex.ThreadID
	controlRoot := f.summary(control).Codex.ThreadID
	store, err := teamruntime.NewStore(f.state, f.workspace)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	roster, err := store.Load(target, root)
	if err != nil || len(roster.Members) != 1 || roster.Members[0].State != "ready" {
		t.Fatal("supported retained member creation unavailable")
	}
	member := roster.Members[0]
	f.assign(target, member.Address, "PORTAL_MEMBER_SEED")
	f.history(root, "PORTAL_ROOT_SEED")
	f.history(member.Thread, "PORTAL_MEMBER_SEED")
	f.history(controlRoot, "PORTAL_CONTROL_SEED")
	roster, err = store.Load(target, root)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	controlBefore := f.threadSnapshot(controlRoot)
	ancestors := map[string]any{root: f.threadSnapshot(root), member.Thread: f.threadSnapshot(member.Thread)}

	// Hold the first dependent read only after its exact result is durable.
	// The worker cannot proceed to commit or any later participant while held.
	const operation = "f06a5b6c-892e-4de4-a7a8-321c94b96dd1"
	cutRequest := providerForkCutRequest{operation: operation, target: "pool-b", session: target, inherit: true}
	f.arm(operation)
	f.request("/api/codex-providers/switch", map[string]any{"providerId": cutRequest.target, "idempotencyKey": cutRequest.operation, "session": cutRequest.session, "inherit": cutRequest.inherit}, cutRequest)
	t.Log("phase=durable_cut")
	known := f.waitCut(cutRequest)
	journal := f.journal(cutRequest)
	if journal.OperationID != operation || known.State != "known-child" || known.ChildThreadID == "" || journal.Stage != "verifying" {
		f.operationFailure("cut_validation", cutRequest, "result=precommit_child_mismatch")
	}
	for _, projection := range journal.Projections {
		if projection.Recovery || projection.Terminal {
			f.operationFailure("cut_validation", cutRequest, "result=already_projected")
		}
	}
	snapshot := f.read(cutRequest)
	f.settingsCutAbsent = f.settingsSinkAbsent(cutRequest)
	epoch, err := session.SocketIdentity(f.socket)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	beforeForks := f.forkCount(known.SourceThreadID)
	f.stop("provider")
	f.stop("portal")
	if err := f.stopProxy(); err != nil {
		t.Fatal(managedSmokeFailureText(err))
	}
	f.stop("native")
	// Same home, registration owner and original UUID, with a new endpoint.
	f.startNative("restart")
	f.startPortal("restart")
	newEpoch, err := session.SocketIdentity(f.socket)
	if err != nil || newEpoch == epoch {
		t.Fatal("native restart did not establish a new endpoint epoch")
	}
	t.Log("phase=recovery")
	f.prepareSettingsEvidence(cutRequest, newEpoch, snapshot)
	f.request("/api/codex-providers/recover", map[string]any{"operationId": operation, "session": target}, cutRequest)
	first := f.applied(cutRequest)
	if !bytes.Equal(snapshot, f.read(cutRequest)) || f.forkCount(known.SourceThreadID) != beforeForks {
		f.operationFailure("recovery_validation", cutRequest, "result=snapshot_or_fork_changed")
	}
	for _, p := range f.journal(cutRequest).Participants {
		if p.SourceThreadID == known.SourceThreadID && p.ChildThreadID != known.ChildThreadID {
			f.operationFailure("recovery_validation", cutRequest, "result=saved_child_changed")
		}
	}
	firstRoot, firstMember := f.checkSwitch(target, root, member, roster, first, "pool-b", root, member.Thread)
	if _, explicit := first.Sessions[target]; explicit {
		t.Fatal("public inherit retained an explicit override")
	}
	f.continueTerminal(target, firstRoot, "PORTAL_TERMINAL_B", 1)
	f.assign(target, member.Address, "PORTAL_MEMBER_B")
	f.history(firstMember, "PORTAL_MEMBER_B")
	f.assertControl(control, controlRoot, controlBefore)
	for id, before := range ancestors {
		if !reflect.DeepEqual(before, f.threadSnapshot(id)) {
			t.Fatal("source ancestor history/settings changed")
		}
	}

	ancestors[firstRoot], ancestors[firstMember] = f.threadSnapshot(firstRoot), f.threadSnapshot(firstMember)
	secondRoster, err := store.Load(target, root)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	const back = "d77694f8-f1cb-4ca1-b9ec-c280a58bd570"
	backRequest := providerForkCutRequest{operation: back, target: "openai"}
	t.Log("phase=reverse_switch")
	f.request("/api/codex-providers/switch", map[string]any{"providerId": "openai", "idempotencyKey": back}, backRequest)
	second := f.applied(backRequest)
	lastRoot, lastMember := f.checkSwitch(target, root, member, secondRoster, second, "openai", firstRoot, firstMember)
	if second.Active != "openai" {
		t.Fatal("public workspace default did not change")
	}
	f.continueTerminal(target, lastRoot, "PORTAL_TERMINAL_A", 0)
	f.assign(target, member.Address, "PORTAL_MEMBER_A")
	f.history(lastMember, "PORTAL_MEMBER_A")
	f.assertControl(control, controlRoot, controlBefore)
	for id, before := range ancestors {
		if !reflect.DeepEqual(before, f.threadSnapshot(id)) {
			t.Fatal("source ancestor history/settings changed")
		}
	}
	if f.forkCount(root) != 1 || f.forkCount(member.Thread) != 1 || f.forkCount(firstRoot) != 1 || f.forkCount(firstMember) != 1 || f.forkCount(controlRoot) != 0 {
		t.Fatal("participant fork counts do not match the two original operations")
	}
	if f.smoke.proxyFailure.Load() || !f.smoke.checkEgressCount(f.smoke.counter("final_body"), t.Error) {
		t.Fatal("transport or denied-egress boundary failed")
	}
	t.Log("public session inherit A->B and default B->A; original links, known-child before-commit recovery, exact parents/history, managed terminal and member continuation")
}

type managedProviderForkView struct {
	Active    string
	Inherited bool
	Operation *struct{ ID, Phase, Reason string }
}

type managedProviderFork struct {
	providerStopSampled                                             bool
	t                                                               *testing.T
	hard                                                            context.Context
	smoke                                                           *managedSmokeHarness
	historyDelivery                                                 *providerForkHistoryDelivery
	historyRoundTrip                                                *providerForkHistoryRoundTrip
	name, workspace, state, runtime, socket, upstream, portal, tmux string
	env                                                             []string
	units                                                           map[string]*managedSmokeUnit
	unitFiles                                                       []string
	providers                                                       [2]*managedSmokeProvider
	mu                                                              sync.Mutex
	forks                                                           map[string]int
	cutOperation                                                    string
	cut                                                             chan codexproviders.ForkParticipant
	nativeImage                                                     providerForkNativeImage
	nativeEntry                                                     managedSmokeEndpoint
	nativeEntryPath                                                 string
	nativeJoined                                                    bool
	endpointUnaccounted                                             bool
	portalUnaccounted                                               bool
	settingsCutAbsent                                               bool
	settingsSource                                                  *providerForkSnapshot
	settingsDigest, settingsEpoch, settingsPath                     string
}

// This prospective tail gives reporting and teardown an opportunity inside the
// existing Go hard limit. It reduces progress time; it guarantees neither logs
// nor complete cleanup, and never extends a product operation deadline.
func providerForkOperationalContext(hard context.Context) (context.Context, context.CancelFunc, error) {
	deadline, ok := hard.Deadline()
	if !ok {
		return nil, nil, managedSmokeFailure("hard_deadline_unavailable")
	}
	ctx, cancel := context.WithDeadline(hard, deadline.Add(-30*time.Second))
	if err := managedSmokeExpired(ctx); err != nil {
		cancel()
		return nil, nil, err
	}
	return ctx, cancel, nil
}

// Initial unit publication shares the original finite operational owner.
// Validation neither creates a new allowance nor admits already-spent setup.
func providerForkInitialReloadContext(operational context.Context) (context.Context, error) {
	if operational == nil {
		return nil, managedSmokeFailure("result=operational_deadline_unavailable")
	}
	if _, ok := operational.Deadline(); !ok {
		return nil, managedSmokeFailure("result=operational_deadline_unavailable")
	}
	if err := managedSmokeExpired(operational); err != nil {
		return nil, managedSmokeFailure("result=" + managedSmokeContextResult(err))
	}
	return operational, nil
}

// Final configuration reload uses the remaining hard administrative owner,
// unlike quick cleanup's fresh bounds. The existing WaitDelay reserve is an
// opportunity to join, not a completion guarantee or a renewed allowance.
func providerForkFinalReloadContext(hard context.Context) (context.Context, context.CancelFunc, error) {
	if hard == nil {
		return nil, nil, managedSmokeFailure("hard_deadline_unavailable")
	}
	deadline, ok := hard.Deadline()
	if !ok {
		return nil, nil, managedSmokeFailure("hard_deadline_unavailable")
	}
	ctx, cancel := context.WithDeadline(hard, deadline.Add(-2*time.Second))
	return ctx, cancel, nil
}

func newManagedProviderFork(t *testing.T) *managedProviderFork {
	t.Helper()
	f := newManagedProviderForkNative(t)
	f.startPortal("initial")
	return f
}

// The focused case uses the full fixture's exact native setup and cleanup, but
// ends before portal startup, model requests or provider operations.
func TestManagedProviderForkNativeStartupIntegration(t *testing.T) {
	newManagedProviderForkNative(t)
}

func newManagedProviderForkNative(t *testing.T) *managedProviderFork {
	t.Helper()
	hard := managedSmokeScenario(t)
	operational, cancel, err := providerForkOperationalContext(hard)
	if err != nil {
		t.Fatal("phase=provider_setup result=" + managedSmokeContextResult(err))
	}
	t.Cleanup(cancel)
	h := &managedSmokeHarness{t: t, ctx: operational, manifest: managedSmokeManifestFor(t, true), counterChangeDiagnostic: t.Log}
	if !managedSmokeHex(h.manifest.SourceFiles["portal/cmd/workspace-portal/provider_fork_integration_test.go"], 32) {
		t.Fatal("managed portal fixture source is missing from the immutable manifest")
	}
	root, err := os.MkdirTemp("/tmp", "pf-")
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	h.root = root
	f := &managedProviderFork{t: t, hard: hard, smoke: h, name: fmt.Sprintf("portal-fork-%d", os.Getpid()), forks: map[string]int{}, units: map[string]*managedSmokeUnit{}, cut: make(chan codexproviders.ForkParticipant, 1)}
	f.workspace, f.state = filepath.Join(root, "workspace"), filepath.Join(root, "host-state")
	f.runtime = filepath.Join(root, "runtime", f.name)
	f.socket, f.upstream, f.portal, f.tmux = filepath.Join(f.runtime, "app-server.sock"), filepath.Join(f.runtime, "native.sock"), filepath.Join(f.runtime, "portal.sock"), filepath.Join(f.runtime, "tmux.sock")
	t.Cleanup(f.close)
	for _, dir := range []string{"workspace/work", "workspace/archive", "workspace/worktrees", "registry", "home", "xdg-config", "xdg-state", "xdg-cache", filepath.Join("runtime", f.name, "authority"), filepath.Join("host-state", "codex-homes", f.name)} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal("fixture prerequisite or identity unavailable")
		}
	}
	// A selected host profile includes the generation lock used by run-portal.
	managedSmokeWrite(t, filepath.Join(f.state, "transition.lock"), "", 0600)
	if err := os.Symlink(h.manifest.PackageRoot, filepath.Join(root, "profile")); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	registry, _ := json.Marshal(map[string]any{"schema": 1, "workspaces": []any{map[string]any{"name": f.name, "root": f.workspace, "hostname": "managed-smoke.example.test", "aliases": []string{}}}})
	managedSmokeWrite(t, filepath.Join(root, "registry", "registry.json"), string(registry), 0600)
	f.providers = [2]*managedSmokeProvider{managedSmokeNewProvider(t, true), managedSmokeNewProvider(t, true)}
	home := filepath.Join(f.state, "codex-homes", f.name)
	managedSmokeWrite(t, filepath.Join(home, "auth.json"), "{\"auth_mode\":\"apikey\",\"OPENAI_API_KEY\":\"synthetic-fixture-only\"}\n", 0600)
	// Acknowledge only this offer while retaining the fixture's selected model.
	managedSmokeWrite(t, filepath.Join(home, "config.toml"), "model_provider = \"openai\"\nmodel = \"gpt-5.5\"\nmodel_reasoning_effort = \"low\"\napproval_policy = \"never\"\nopenai_base_url = "+strconv.Quote(f.providers[0].url)+"\n[notice.model_migrations]\n\"gpt-5.5\" = \"gpt-6-sol\"\n", 0600)
	token := filepath.Join(root, "registry", "pool.token")
	managedSmokeWrite(t, token, "synthetic-fixture-only\n", 0600)
	catalog, _ := json.Marshal(map[string]any{"schema": 1, "initialProvider": "pool-b", "providers": []any{map[string]any{"id": "openai", "label": "Fixture A", "kind": "subscription"}, map[string]any{"id": "pool-b", "label": "Fixture B", "kind": "codex-lb", "baseURL": f.providers[1].url, "tokenFile": token}}})
	catalogPath := filepath.Join(root, "registry", "providers.json")
	managedSmokeWrite(t, catalogPath, string(catalog), 0600)
	f.env = managedSmokeEnvironment(root, home)
	for i, value := range f.env {
		switch {
		case strings.HasPrefix(value, "XDG_RUNTIME_DIR="):
			f.env[i] = "XDG_RUNTIME_DIR=/run/user/1000"
		case strings.HasPrefix(value, "DEV_WORKSPACE_CODEX_HOME="):
			f.env[i] = "DEV_WORKSPACE_CODEX_HOME=" + home
		case strings.HasPrefix(value, "DEV_WORKSPACES_CODEX_PROVIDERS="):
			f.env[i] = "DEV_WORKSPACES_CODEX_PROVIDERS=" + catalogPath
		}
	}
	f.env = append(f.env, "DEV_WORKSPACES_RUNTIME_DIR="+filepath.Join(root, "runtime"), "DEV_WORKSPACE_NAME="+f.name, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus", "TERM=xterm-256color", "SHELL=/run/current-system/sw/bin/bash")
	h.ordinarySocket = f.socket
	h.beforeNativeRequest = f.observe
	h.canaryListener, err = net.Listen("tcp4", "127.0.0.1:"+managedSmokeCanaryPort)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	h.canary = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.canaryHits.Add(1); w.WriteHeader(500) }), ReadHeaderTimeout: time.Second}
	go func() { _ = h.canary.Serve(h.canaryListener) }()
	t.Log("phase=counter_before_deny")
	before := h.counter("before_deny")
	probe, cancel := context.WithTimeout(h.context(), 100*time.Millisecond)
	connection, probeErr := (&net.Dialer{}).DialContext(probe, "tcp4", "127.0.0.1:"+managedSmokeCanaryPort)
	if connection != nil {
		_ = connection.Close()
	}
	cancel()
	h.baseline = h.counter("after_deny")
	if probeErr == nil || h.baseline <= before || h.canaryHits.Load() != 0 {
		t.Fatal("VM denied-egress prerequisite failed")
	}
	f.nativeImage, err = providerForkVerifyNativeImage(filepath.Join(h.manifest.PackageRoot, "libexec/codex/libexec/codex/bin/codex"), h.manifest.NativeSHA256)
	if err != nil {
		t.Fatal("managed native image prerequisite unavailable")
	}
	f.defineUnit("native", "workspace-codex@"+f.name+".service", "run-codex")
	f.defineUnit("tmux", "workspace-tmux@"+f.name+".service", "run-tmux")
	f.defineUnit("portal", "workspace-portal@"+f.name+".service", "run-portal")
	f.defineUnit("provider", "workspace-codex-provider@"+f.name+".service", "run-provider-worker")
	// This publication may spend the remaining operational allocation; it no
	// longer promises six-second refusal. Later starts and assertions retain
	// that same owner, with no renewal or admission of a late command result.
	initialReload, err := providerForkInitialReloadContext(operational)
	if err == nil {
		_, err = managedSmokeCommandResult(initialReload, exec.CommandContext(initialReload, "/run/current-system/sw/bin/systemctl", "--user", "daemon-reload"))
	}
	if err != nil {
		t.Fatalf("phase=unit_control action=daemon-reload parent=%s %s", managedSmokeContextResult(operational.Err()), managedSmokeFailureText(err))
	}
	f.start("tmux")
	f.startNative("initial")
	return f
}

func (f *managedProviderFork) defineUnit(key, name, action string) {
	f.t.Helper()
	dir := "/run/user/1000/systemd/user"
	if err := os.MkdirAll(dir, 0700); err != nil {
		f.t.Fatal("fixture prerequisite or identity unavailable")
	}
	path := filepath.Join(dir, name)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		f.t.Fatal("fixture unit already exists")
	}
	args := append([]string{"/run/current-system/sw/bin/env", "-i"}, f.env...)
	if key == "native" {
		args = append(args, "LOG_FORMAT=json", "RUST_LOG=warn,codex_app_server::app_server_tracing=info,codex_app_server::message_processor=trace")
	}
	args = append(args, filepath.Join(f.smoke.manifest.PackageRoot, "bin/workspace-host"), action, f.name)
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = strconv.Quote(strings.ReplaceAll(arg, "%", "%%"))
	}
	managedSmokeWrite(f.t, path, "[Unit]\nDescription=Disposable provider fork fixture\n[Service]\nType=simple\nRestart=no\nKillMode=control-group\nTimeoutStopSec=3s\nUMask=0077\nExecStart=:"+strings.Join(quoted, " ")+"\n[Install]\nWantedBy=default.target\n", 0600)
	f.unitFiles = append(f.unitFiles, path)
	f.units[key] = &managedSmokeUnit{name: name, root: f.smoke.root}
}
func providerForkSystemctl(parent context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	return managedSmokeCommandResult(ctx, exec.CommandContext(ctx, "/run/current-system/sw/bin/systemctl", append([]string{"--user"}, args...)...))
}
func (f *managedProviderFork) systemctlContext(ctx context.Context, args ...string) []byte {
	f.t.Helper()
	data, err := providerForkSystemctl(ctx, args...)
	if err != nil {
		action := "unknown"
		if len(args) > 0 {
			action = providerForkCutEnum(args[0], "start", "show", "stop", "disable", "daemon-reload")
		}
		f.t.Fatalf("phase=unit_control action=%s parent=%s %s", action, managedSmokeContextResult(ctx.Err()), managedSmokeFailureText(err))
	}
	return data
}
func (f *managedProviderFork) systemctl(args ...string) []byte {
	f.t.Helper()
	return f.systemctlContext(f.smoke.context(), args...)
}
func (f *managedProviderFork) start(key string) {
	f.t.Helper()
	unit := f.units[key]
	f.systemctl("start", unit.name)
	managedSmokeAwait(f.t, f.smoke.context(), 5*time.Second, "unit_main", func(ctx context.Context) bool {
		data := f.systemctlContext(ctx, "show", unit.name, "--property=MainPID", "--property=ControlGroup")
		var pid int
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MainPID=") {
				pid, _ = strconv.Atoi(strings.TrimPrefix(line, "MainPID="))
			}
			if strings.HasPrefix(line, "ControlGroup=") {
				unit.group = strings.TrimPrefix(line, "ControlGroup=")
			}
		}
		process, ok := managedSmokeProcessAt(pid)
		if !ok {
			return false
		}
		if !strings.HasPrefix(unit.group, "/user.slice/user-1000.slice/") || process.group != unit.group {
			f.t.Fatal("owned unit cgroup mismatch")
		}
		unit.main = process
		return true
	})
}
func (f *managedProviderFork) stopOwned(ctx context.Context, key string) (err error) {
	unit := f.units[key]
	if unit == nil {
		return nil
	}
	defer func() {
		if key == "native" && err == nil {
			f.nativeJoined = true
		}
	}()
	if unit.group == "" {
		data, err := providerForkSystemctl(ctx, "show", unit.name, "--property=MainPID", "--property=ControlGroup")
		if err != nil {
			return err
		}
		pid := -1
		groupSeen := false
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MainPID=") {
				parsed, err := strconv.Atoi(strings.TrimPrefix(line, "MainPID="))
				if err == nil && parsed >= 0 {
					pid = parsed
				}
			}
			if strings.HasPrefix(line, "ControlGroup=") {
				unit.group = strings.TrimPrefix(line, "ControlGroup=")
				groupSeen = true
			}
		}
		if pid < 0 || !groupSeen {
			return managedSmokeFailure("result=unit_identity_unobserved")
		}
		if unit.group == "" {
			if pid == 0 {
				return nil
			}
			return managedSmokeFailure("result=unit_identity_unobserved")
		}
		process, ok := managedSmokeProcessAt(pid)
		if ok && process.group != unit.group {
			return managedSmokeFailure("result=worker_cgroup_changed")
		}
		unit.main = process
	}
	if !strings.HasPrefix(unit.group, "/user.slice/user-1000.slice/") {
		return managedSmokeFailure("result=foreign_cgroup")
	}
	if _, err := providerForkSystemctl(ctx, "stop", unit.name); err != nil {
		return err
	}
	if managedSmokeAlive(unit.main) || !managedSmokeCgroupEmpty(unit.group) {
		return managedSmokeFailure("result=owned_service_unaccounted")
	}
	return nil
}
func (f *managedProviderFork) stop(key string) {
	f.t.Helper()
	if err := f.stopOwned(f.smoke.context(), key); err != nil {
		f.t.Fatal("phase=unit_stop " + managedSmokeFailureText(err))
	}
}

// The selected native publishes an alias on Unix. Moving that entry does not
// move its protected socket, and native teardown cannot find the moved alias.
// Keep the exact entry proof until its old owner has independently joined.
func (f *managedProviderFork) cleanupNativeEndpoints() error {
	if f.nativeEntryPath != "" {
		if info, err := os.Lstat(f.nativeEntryPath); !os.IsNotExist(err) && !f.nativeJoined {
			f.endpointUnaccounted = true
			return managedSmokeEndpointFailure("native_holder", managedSmokeEndpointType(info), "owner_not_joined")
		}
		if err := f.nativeEntry.remove(f.nativeEntryPath, "native_holder"); err != nil {
			f.endpointUnaccounted = true
			return err
		}
	}
	for _, endpoint := range []struct{ path, role string }{{f.socket, "public"}, {f.upstream, "native_holder"}} {
		if err := managedSmokeEndpointAbsent(endpoint.path, endpoint.role); err != nil {
			f.endpointUnaccounted = true
			return err
		}
	}
	if f.endpointUnaccounted {
		return managedSmokeEndpointFailure("native_holder", "unobserved", "prior_unaccounted")
	}
	return nil
}

func (f *managedProviderFork) prepareNativeEndpoints(phase string) error {
	if phase == "restart" {
		if !f.nativeJoined {
			return managedSmokeEndpointFailure("native_holder", "unobserved", "owner_not_joined")
		}
		return f.cleanupNativeEndpoints()
	}
	for _, endpoint := range []struct{ path, role string }{{f.socket, "public"}, {f.upstream, "native_holder"}} {
		if err := managedSmokeEndpointAbsent(endpoint.path, endpoint.role); err != nil {
			f.endpointUnaccounted = true
			return err
		}
	}
	return nil
}

func (f *managedProviderFork) holdNativeEndpoint() error {
	if err := managedSmokeEndpointAbsent(f.upstream, "native_holder"); err != nil {
		f.endpointUnaccounted = true
		return err
	}
	entry, err := managedSmokeCaptureEndpoint(f.socket, "native_public")
	if err != nil {
		f.endpointUnaccounted = true
		return err
	}
	f.nativeEntry, f.nativeEntryPath = entry, f.socket
	if err := os.Rename(f.socket, f.upstream); err != nil {
		f.endpointUnaccounted = true
		return managedSmokeEndpointFailure("native_public", managedSmokeEndpointType(entry.info), "rename_failed")
	}
	f.nativeEntryPath = f.upstream
	if err := entry.verify(f.upstream, "native_holder"); err != nil {
		f.endpointUnaccounted = true
		return err
	}
	return nil
}

func (f *managedProviderFork) startNative(phase string) {
	f.t.Helper()
	f.t.Log("phase=native_start")
	if err := f.prepareNativeEndpoints(phase); err != nil {
		f.t.Fatal("phase=native_endpoint " + managedSmokeFailureText(err))
	}
	f.nativeJoined = false
	f.start("native")
	target := providerForkNativeTarget{main: f.units["native"].main, image: f.nativeImage, socket: f.socket}
	readUnit := func() ([]byte, error) {
		return providerForkSystemctl(f.smoke.context(), "show", f.units["native"].name, "--property=MainPID,ControlGroup,ActiveState,SubState,Result,ExecMainCode,ExecMainStatus")
	}
	// Align remaining managed startup with Host#wait_for_codex_sockets. This
	// single fixture allowance is not a native-only timer or a product SLA.
	started := time.Now()
	if failure := target.await(f.smoke.context(), phase, 15*time.Second, started, target.facts, readUnit); failure != "" {
		f.nativeStartupFailure(target, failure, providerForkNativeJournal)
	}
	// The transparent fixture proxy gets its own epoch on every restart.
	// It never supplies native results or keeps the captured generation alive.
	if f.smoke.context().Err() != nil || !time.Now().Before(started.Add(15*time.Second)) {
		f.nativeStartupFailure(target, target.failure(phase, "observation_expired", time.Since(started), readUnit), providerForkNativeJournal)
	}
	if err := f.holdNativeEndpoint(); err != nil {
		f.t.Fatal("phase=native_endpoint " + managedSmokeFailureText(err))
	}
	target.socket = f.upstream
	facts := target.facts()
	if f.smoke.context().Err() != nil || !time.Now().Before(started.Add(15*time.Second)) {
		f.nativeStartupFailure(target, target.failure(phase, "observation_expired", time.Since(started), readUnit), providerForkNativeJournal)
	}
	if facts.process != "same" || facts.state != "running" || facts.executable != "selected" || facts.socket != "present" {
		f.nativeStartupFailure(target, target.failure(phase, "admission_raced", time.Since(started), readUnit), providerForkNativeJournal)
	}
	if err := f.nativeEntry.verify(f.upstream, "native_holder"); err != nil {
		f.endpointUnaccounted = true
		f.t.Fatal("phase=native_endpoint " + managedSmokeFailureText(err))
	}
	if managedSmokeExpired(f.smoke.context()) != nil || !time.Now().Before(started.Add(15*time.Second)) {
		f.nativeStartupFailure(target, target.failure(phase, "observation_expired", time.Since(started), readUnit), providerForkNativeJournal)
	}
	f.smoke.proxyFailure.Store(false)
	f.smoke.ordinary = f.newOrdinaryClient(f.socket)
	f.smoke.startProxy(f.upstream)
}

func providerForkNativeJournal(ctx context.Context, unit string) ([]byte, error) {
	return providerForkNativeJournalForPID(ctx, unit, 0)
}

func providerForkNativeJournalForPID(ctx context.Context, unit string, pid int) ([]byte, error) {
	args := []string{"--user", "--boot=0", "--unit=" + unit, "--output=json", "--all", "--no-pager"}
	if pid > 0 {
		args = append(args, "_PID="+strconv.Itoa(pid), "--lines=40")
	}
	return managedSmokeCommandResult(ctx, exec.CommandContext(ctx, "/run/current-system/sw/bin/journalctl", args...))
}

func (f *managedProviderFork) captureNativeHistory(refusal string) string {
	unit := f.units["native"]
	if unit == nil {
		return "unavailable"
	}
	main := unit.main
	return f.captureNativeStartup(providerForkNativeTarget{main: main}, refusal, func(ctx context.Context, name string) ([]byte, error) {
		if !managedSmokeAlive(main) {
			return nil, errors.New("captured native process is unavailable")
		}
		// This bounded process tail is not an exact request/cutoff certificate.
		// Overflow/failure stays unavailable; missing logs do not prove nonreceipt.
		return providerForkNativeJournalForPID(ctx, name, main.pid)
	})
}

type providerForkNativeProcessEvidence struct {
	PID, ProcessGroup int
	Start, Cgroup     string
}

func providerForkNativeProcessRecord(p managedSmokeProcess) providerForkNativeProcessEvidence {
	return providerForkNativeProcessEvidence{p.pid, p.processGroup, p.start, p.group}
}

type providerForkNativeEvidence struct {
	Schema                                   int
	Refusal, Unit                            string
	Captured, Before, After                  providerForkNativeProcessEvidence
	ProcessStatus, Executable, JournalStatus string
	CommandLine                              []byte
	Journal                                  string
}

// This one after-refusal sample covers only the captured unit root, not its
// subgroups or cleanup accounting. Local synchronous reads cannot be preempted
// by expiry checks; empty, raced or unavailable observations stay inconclusive.
type providerForkStopStat struct {
	pid, ppid, group int
	start            uint64
	state            string
}

type providerForkStopTask struct {
	TaskID, PID, TGID, PPID, ProcessGroup                int
	StartTicks                                           uint64
	IdentityKnown, SignalsKnown                          bool
	PendingSIGKILL, SharedPendingSIGKILL                 bool
	Availability, Membership, State, Role, SyscallStatus string
	SyscallNumber                                        int64
}

type providerForkStopEvidence struct {
	Schema                    int
	Observation, Availability string
	Scope                     string `json:"scope"`
	Subgroups                 string `json:"subgroups"`
	AfterRefusal, NonAtomic   bool
	SampleUnixNano, ElapsedMS int64
	Tasks                     []providerForkStopTask
}

func providerForkStopParseStat(data []byte) (providerForkStopStat, bool) {
	var result providerForkStopStat
	left, right := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if left < 2 || right <= left {
		return result, false
	}
	id, err := strconv.Atoi(strings.TrimSpace(string(data[:left])))
	fields := strings.Fields(string(data[right+1:]))
	if err != nil || id <= 0 || len(fields) < 20 || len(fields[0]) != 1 || !strings.Contains("RSDZTtXxKWPI", fields[0]) {
		return result, false
	}
	ppid, e1 := strconv.Atoi(fields[1])
	group, e2 := strconv.Atoi(fields[2])
	start, e3 := strconv.ParseUint(fields[19], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || ppid < 0 || group <= 0 || start == 0 {
		return result, false
	}
	return providerForkStopStat{id, ppid, group, start, fields[0]}, true
}

func providerForkStopIDs(data []byte) ([]int, bool) {
	if len(data) > 8192 {
		return nil, false
	}
	var ids []int
	seen := map[int]bool{}
	for _, value := range strings.Fields(string(data)) {
		id, err := strconv.Atoi(value)
		if err != nil || id <= 0 || strconv.Itoa(id) != value {
			return ids, false
		}
		if !seen[id] {
			if len(ids) == 64 {
				return ids, false
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, true
}

func providerForkStopUnknownTask(id int, status string) providerForkStopTask {
	return providerForkStopTask{TaskID: id, Availability: status, Membership: "unavailable", State: "unavailable", Role: "unavailable", SyscallStatus: "unavailable", SyscallNumber: -1}
}

func providerForkStopRead(ctx context.Context, id int, name string, bound int64) ([]byte, error) {
	if err := managedSmokeExpired(ctx); err != nil {
		return nil, err
	}
	data, err := managedSmokeRead(filepath.Join("/proc", strconv.Itoa(id), name), bound)
	if expired := managedSmokeExpired(ctx); expired != nil {
		return nil, expired
	}
	return data, err
}

func providerForkStopGroup(data []byte) (string, bool) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "0::") {
		return "", false
	}
	group := strings.TrimPrefix(lines[0], "0::")
	return group, filepath.IsAbs(group) && filepath.Clean(group) == group
}

// Only fixed invocation shapes cross the private boundary; no argv is retained.
func (f *managedProviderFork) providerStopRoleArgs(args []string, ruby, portal bool) string {
	pkg := f.smoke.manifest.PackageRoot
	if ruby && len(args) == 4 && args[1] == filepath.Join(pkg, "libexec/.workspace-host-wrapped") && args[2] == "run-provider-worker" && args[3] == f.name {
		return "provider_worker"
	}
	uuid := func(value string) bool {
		return len(value) == 36 && value[8] == '-' && value[13] == '-' && value[18] == '-' && value[23] == '-' && managedSmokeHex(strings.ReplaceAll(value, "-", ""), 16)
	}
	if ruby && len(args) == 9 && args[1] == filepath.Join(pkg, "libexec/.workspace-host-wrapped") && args[2] == "provider" && args[4] == f.name && uuid(args[5]) && args[6] == f.operationPath(args[5]) && managedSmokeHex(args[7], 32) {
		switch {
		case args[3] == "fork-reserve" && args[8] == "reserve":
			return "fork_reserve"
		case args[3] == "fork-reserve" && args[8] == "first-intent":
			return "fork_first_intent"
		case args[3] == "fork-commit" && args[8] == "commit":
			return "fork_commit"
		}
	}
	if portal && len(args) == 19 && args[0] == filepath.Join(pkg, "bin/workspace-portal") && uuid(args[18]) {
		expected := []string{args[0], "codex-provider", "fork-run", "--workspace", f.workspace, "--state-root", f.state, "--socket", f.socket, "--host-profile", filepath.Join(f.smoke.root, "profile"), "--authority", filepath.Join(f.runtime, "authority"), "--snapshot", f.operationPath(args[18]), "--target", args[16], "--operation", args[18]}
		if (args[16] == "openai" || args[16] == "pool-b") && reflect.DeepEqual(args, expected) {
			return "fork_run"
		}
	}
	return "other"
}

func (f *managedProviderFork) providerStopRole(ctx context.Context, id int) string {
	if managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	exe, err := os.Stat(filepath.Join("/proc", strconv.Itoa(id), "exe"))
	if err != nil || managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	script := filepath.Join(f.smoke.manifest.PackageRoot, "libexec/.workspace-host-wrapped")
	scriptFile, scriptErr := os.Open(script)
	var interpreter string
	if scriptErr == nil {
		info, statErr := scriptFile.Stat()
		line, readErr := bufio.NewReader(io.LimitReader(scriptFile, 4096)).ReadString('\n')
		closeErr := scriptFile.Close()
		if statErr != nil || !info.Mode().IsRegular() || readErr != nil || closeErr != nil {
			scriptErr = errors.New("selected script unavailable")
		} else if strings.HasPrefix(line, "#!") {
			fields := strings.Fields(strings.TrimPrefix(line, "#!"))
			if len(fields) == 1 && filepath.IsAbs(fields[0]) && filepath.Clean(fields[0]) == fields[0] {
				interpreter = fields[0]
			}
		}
	}
	rubyInfo, rubyErr := os.Stat(interpreter)
	portalInfo, portalErr := os.Stat(filepath.Join(f.smoke.manifest.PackageRoot, "bin/workspace-portal"))
	if managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	ruby := scriptErr == nil && rubyErr == nil && os.SameFile(exe, rubyInfo)
	portal := portalErr == nil && os.SameFile(exe, portalInfo)
	if !ruby && !portal {
		if scriptErr != nil || rubyErr != nil || portalErr != nil {
			return "unavailable"
		}
		return "other"
	}
	data, err := providerForkStopRead(ctx, id, "cmdline", 64*1024)
	if err != nil || len(data) == 0 || data[len(data)-1] != 0 {
		return "unavailable"
	}
	args := strings.Split(string(data[:len(data)-1]), "\x00")
	if ruby && (len(args) < 2 || args[0] != interpreter || args[1] != script) {
		return "other"
	}
	after, exeErr := os.Stat(filepath.Join("/proc", strconv.Itoa(id), "exe"))
	afterArgs, argsErr := providerForkStopRead(ctx, id, "cmdline", 64*1024)
	if exeErr != nil || argsErr != nil || !os.SameFile(exe, after) || !bytes.Equal(data, afterArgs) {
		return "unavailable"
	}
	return f.providerStopRoleArgs(args, ruby, portal)
}

func (f *managedProviderFork) providerStopTask(ctx context.Context, before providerForkStopStat, capturedGroup string) providerForkStopTask {
	row := providerForkStopUnknownTask(before.pid, "unavailable")
	groupBytes, e1 := providerForkStopRead(ctx, before.pid, "cgroup", 8192)
	group, groupOK := providerForkStopGroup(groupBytes)
	status, e2 := providerForkStopRead(ctx, before.pid, "status", 8192)
	values := map[string]string{}
	validStatus := true
	for _, line := range strings.Split(string(status), "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found || !slices.Contains([]string{"Pid", "Tgid", "PPid", "SigPnd", "ShdPnd"}, key) {
			continue
		}
		if _, duplicate := values[key]; duplicate {
			validStatus = false
		}
		values[key] = strings.TrimSpace(value)
	}
	pid, pe := strconv.Atoi(values["Pid"])
	tgid, te := strconv.Atoi(values["Tgid"])
	ppid, ppe := strconv.Atoi(values["PPid"])
	pending, pne := strconv.ParseUint(values["SigPnd"], 16, 64)
	shared, she := strconv.ParseUint(values["ShdPnd"], 16, 64)
	role := f.providerStopRole(ctx, before.pid)
	call, callErr := providerForkStopRead(ctx, before.pid, "syscall", 4096)
	afterBytes, e3 := providerForkStopRead(ctx, before.pid, "stat", 8192)
	after, statOK := providerForkStopParseStat(afterBytes)
	afterGroupBytes, e4 := providerForkStopRead(ctx, before.pid, "cgroup", 8192)
	afterGroup, afterGroupOK := providerForkStopGroup(afterGroupBytes)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || !groupOK || !afterGroupOK || !statOK || !validStatus || te != nil || tgid <= 0 || managedSmokeExpired(ctx) != nil {
		return row
	}
	if before.pid != after.pid || before.start != after.start || before.group != after.group || group != afterGroup || pe != nil || ppe != nil || pid != before.pid || ppid != before.ppid || after.ppid != before.ppid {
		return providerForkStopUnknownTask(before.pid, "raced")
	}
	if group != capturedGroup {
		return providerForkStopUnknownTask(before.pid, "raced")
	}
	row.Availability, row.IdentityKnown, row.PID, row.PPID, row.ProcessGroup, row.StartTicks = "available", true, before.pid, before.ppid, before.group, before.start
	row.Membership, row.State, row.Role, row.TGID = "root", before.state, role, tgid
	if validStatus && pne == nil && she == nil && len(values["SigPnd"]) == 16 && len(values["ShdPnd"]) == 16 {
		row.SignalsKnown, row.PendingSIGKILL, row.SharedPendingSIGKILL = true, pending&(1<<8) != 0, shared&(1<<8) != 0
	} else {
		row.Availability = "partial"
	}
	if callErr == nil {
		fields := strings.Fields(string(call))
		if len(fields) == 1 && fields[0] == "running" {
			row.SyscallStatus = "running"
		} else if len(fields) > 0 {
			if number, err := strconv.ParseInt(fields[0], 10, 64); err == nil && number >= 0 {
				row.SyscallStatus, row.SyscallNumber = "number", number
			}
		}
	}
	if row.SyscallStatus == "unavailable" || role == "unavailable" {
		row.Availability = "partial"
	}
	return row
}

func (f *managedProviderFork) providerStopSnapshot(ctx context.Context, unit *managedSmokeUnit) (evidence providerForkStopEvidence) {
	started := time.Now()
	evidence = providerForkStopEvidence{Schema: 1, Observation: "stop_owned_return", Scope: "unit_root_only", Subgroups: "not_sampled", AfterRefusal: true, NonAtomic: true, Availability: "unavailable", SampleUnixNano: started.UnixNano()}
	defer func() { evidence.ElapsedMS = time.Since(started).Milliseconds() }()
	root := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(unit.group, "/"))
	if managedSmokeExpired(ctx) != nil {
		return evidence
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || managedSmokeExpired(ctx) != nil {
		return evidence
	}
	before, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return evidence
	}
	// One root membership read deliberately leaves any nested members unknown.
	data, err := managedSmokeRead(filepath.Join(root, "cgroup.threads"), 8192)
	if err != nil || managedSmokeExpired(ctx) != nil {
		return evidence
	}
	ids, valid := providerForkStopIDs(data)
	if len(ids) == 0 {
		return evidence
	}
	evidence.Availability = "available"
	if !valid {
		evidence.Availability = "partial"
	}
	for _, id := range ids {
		row := providerForkStopUnknownTask(id, "unavailable")
		if data, err := providerForkStopRead(ctx, id, "stat", 8192); err == nil {
			if lifetime, ok := providerForkStopParseStat(data); ok && lifetime.pid == id {
				row = f.providerStopTask(ctx, lifetime, unit.group)
			}
		}
		evidence.Tasks = append(evidence.Tasks, row)
		if row.Availability != "available" {
			evidence.Availability = "partial"
		}
	}
	// Compare only this root's numeric identity, without adopting it for cleanup.
	var after *syscall.Stat_t
	if managedSmokeExpired(ctx) == nil {
		if info, err := os.Lstat(root); err == nil && info.IsDir() {
			after, _ = info.Sys().(*syscall.Stat_t)
		}
	}
	if after == nil || before.Dev != after.Dev || before.Ino != after.Ino || managedSmokeExpired(ctx) != nil {
		evidence.Availability = "partial"
		for i, row := range evidence.Tasks {
			evidence.Tasks[i] = providerForkStopUnknownTask(row.TaskID, "raced")
		}
	}
	return evidence
}

func (f *managedProviderFork) captureProviderStop() string {
	if f.providerStopSampled {
		return "not_sampled"
	}
	f.providerStopSampled = true
	unit := f.units["provider"]
	ctx, cancel, skipped := f.unitSampleContext(unit)
	if skipped != "" {
		return "not_sampled"
	}
	defer cancel()
	start, startErr := strconv.ParseUint(unit.main.start, 10, 64)
	if f.name == "" || unit.name != "workspace-codex-provider@"+f.name+".service" || unit.main.pid <= 0 || unit.main.processGroup <= 0 || startErr != nil || start == 0 || unit.main.group != unit.group || unit.group == "" || !filepath.IsAbs(unit.group) || filepath.Clean(unit.group) != unit.group || !strings.HasPrefix(unit.group, "/user.slice/user-1000.slice/") || filepath.Base(unit.group) != unit.name {
		return "not_sampled"
	}
	directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
	info, err := os.Lstat(directory)
	if err != nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "unavailable"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() || managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	destination := filepath.Join(directory, "provider-stop.json")
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return "unavailable"
	}
	evidence := f.providerStopSnapshot(ctx, unit)
	return providerForkPublishStop(ctx, directory, info, evidence)
}

func providerForkPublishStop(ctx context.Context, directory string, info os.FileInfo, evidence providerForkStopEvidence) string {
	if info == nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 || managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return "unavailable"
	}
	data, err := json.Marshal(evidence)
	currentDirectory, directoryErr := os.Lstat(directory)
	if err != nil || len(data) > 64*1024 || directoryErr != nil || !os.SameFile(info, currentDirectory) || currentDirectory.Mode().Perm() != 0700 || managedSmokeExpired(ctx) != nil || providerForkWriteFirstPrivate(filepath.Join(directory, "provider-stop.json"), data) != nil || managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	return evidence.Availability
}

func (f *managedProviderFork) captureNativeStartup(target providerForkNativeTarget, refusal string, journal func(context.Context, string) ([]byte, error)) string {
	directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
	info, err := os.Lstat(directory)
	if err != nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 || f.hard == nil {
		return "unavailable"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	unit := f.units["native"]
	if !ok || int(owner.Uid) != os.Geteuid() || unit == nil || unit.main != target.main || target.main.pid <= 0 {
		return "unavailable"
	}
	ctx, cancel := context.WithTimeout(f.hard, 6*time.Second)
	defer cancel()
	if managedSmokeExpired(ctx) != nil {
		return "unavailable"
	}
	evidence := providerForkNativeEvidence{Schema: 1, Refusal: refusal, Unit: unit.name, Captured: providerForkNativeProcessRecord(target.main), ProcessStatus: "unavailable", JournalStatus: "unavailable"}
	before, beforeOK := managedSmokeProcessAt(target.main.pid)
	evidence.Before = providerForkNativeProcessRecord(before)
	if beforeOK && before == target.main {
		executable, exeErr := os.Readlink(fmt.Sprintf("/proc/%d/exe", target.main.pid))
		cmdline, cmdErr := managedSmokeRead(fmt.Sprintf("/proc/%d/cmdline", target.main.pid), 64*1024)
		after, afterOK := managedSmokeProcessAt(target.main.pid)
		evidence.After = providerForkNativeProcessRecord(after)
		if afterOK && after == target.main && exeErr == nil && len(executable) <= 4096 && cmdErr == nil && managedSmokeExpired(ctx) == nil {
			evidence.ProcessStatus, evidence.Executable, evidence.CommandLine = "available", executable, cmdline
		}
	}
	// This exact-unit journal is separate, non-atomic evidence; neither a late
	// executable nor socket observation can change the original refusal.
	if managedSmokeExpired(ctx) == nil {
		data, err := journal(ctx, unit.name)
		if err == nil && len(data) <= 64*1024 && managedSmokeExpired(ctx) == nil {
			evidence.JournalStatus, evidence.Journal = "available", string(data)
		}
	}
	data, err := json.Marshal(evidence)
	if managedSmokeExpired(ctx) != nil || err != nil || len(data) > providerForkSettingsEvidenceLimit || providerForkWriteFirstPrivate(filepath.Join(directory, "native-startup.json"), data) != nil {
		return "unavailable"
	}
	return "available"
}

func (f *managedProviderFork) nativeStartupFailure(target providerForkNativeTarget, refusal string, journal func(context.Context, string) ([]byte, error)) {
	f.t.Helper()
	original := "managed native startup refused: " + refusal
	f.t.Log(original)
	f.t.Log("phase=native_evidence outcome=" + f.captureNativeStartup(target, refusal, journal))
	f.t.Fatal(original)
}

type providerForkNativeTarget struct {
	main   managedSmokeProcess
	image  providerForkNativeImage
	socket string
}

type providerForkNativeImage struct {
	path string
	info os.FileInfo
}

// Hash the opened selected image once before native launch. Admission/restart
// bind /proc/exe to this immutable file, rather than scanning it in the socket
// observation or refusal sample. This proof never crosses fixture lifetimes.
func providerForkVerifyNativeImage(path, expected string) (providerForkNativeImage, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return providerForkNativeImage{}, fmt.Errorf("native image path unavailable")
	}
	file, err := os.Open(canonical)
	if err != nil {
		return providerForkNativeImage{}, fmt.Errorf("native image unavailable")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return providerForkNativeImage{}, fmt.Errorf("native image identity unavailable")
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return providerForkNativeImage{}, fmt.Errorf("native image read failed")
	}
	if hex.EncodeToString(digest.Sum(nil)) != expected {
		return providerForkNativeImage{}, fmt.Errorf("native image digest mismatch")
	}
	return providerForkNativeImage{path: canonical, info: info}, nil
}

func (image providerForkNativeImage) matches(executable string) bool {
	path, err := filepath.EvalSymlinks(executable)
	if err != nil || path != image.path || image.info == nil {
		return false
	}
	info, err := os.Stat(executable)
	return err == nil && os.SameFile(info, image.info)
}

type providerForkNativeFacts struct{ process, executable, socket, state string }

func providerForkNativeProcess(main managedSmokeProcess) (string, string) {
	current, live := managedSmokeProcessAt(main.pid)
	if live && current != main {
		return "changed", "unknown"
	}
	// The ordinary reader excludes zombies. Only a readable terminal stat for
	// this exact lifetime establishes exit; absence is still unobserved.
	data, err := managedSmokeRead(fmt.Sprintf("/proc/%d/stat", main.pid), 4096)
	if err == nil {
		end := strings.LastIndexByte(string(data), ')')
		if end >= 0 {
			fields := strings.Fields(string(data[end+1:]))
			if len(fields) >= 20 {
				_, startErr := strconv.ParseUint(fields[19], 10, 64)
				if startErr != nil {
					return "unobserved", "unknown"
				}
				if fields[19] != main.start {
					return "changed", "unknown"
				}
			}
			if len(fields) >= 20 && (fields[0] == "Z" || fields[0] == "X") {
				group, groupErr := managedSmokeRead(fmt.Sprintf("/proc/%d/cgroup", main.pid), 4096)
				processGroup, parseErr := strconv.Atoi(fields[2])
				if groupErr == nil && parseErr == nil {
					if processGroup != main.processGroup || strings.TrimSpace(strings.TrimPrefix(string(group), "0::")) != main.group {
						return "changed", "unknown"
					}
					return "same", "terminal"
				}
			}
			if live && len(fields) >= 20 && len(fields[0]) == 1 && strings.Contains("RSDTtIWKP", fields[0]) {
				return "same", "running"
			}
		}
	}
	return "unobserved", "unknown"
}

func (target providerForkNativeTarget) facts() providerForkNativeFacts {
	process, state := providerForkNativeProcess(target.main)
	facts := providerForkNativeFacts{process: process, state: state, executable: "unobserved", socket: "unobserved"}
	executable := fmt.Sprintf("/proc/%d/exe", target.main.pid)
	if path, err := os.Readlink(executable); err == nil && target.image.path != "" && target.image.info != nil {
		if info, err := os.Stat(executable); err == nil {
			facts.executable = "nonselected"
			if path == target.image.path && os.SameFile(info, target.image.info) {
				facts.executable = "selected"
			}
		}
	}
	if info, err := os.Stat(target.socket); err == nil {
		facts.socket = "non_socket"
		if info.Mode()&os.ModeSocket != 0 {
			facts.socket = "present"
		}
	} else if os.IsNotExist(err) {
		facts.socket = "absent"
	}
	after, afterState := providerForkNativeProcess(target.main)
	if process == "changed" || after == "changed" {
		facts.process, facts.state, facts.executable = "changed", "unknown", "unobserved"
	} else if process != "same" || after != "same" {
		facts.process, facts.state, facts.executable = "unobserved", "unknown", "unobserved"
	} else {
		facts.state = afterState
	}
	return facts
}

func (target providerForkNativeTarget) await(parent context.Context, phase string, budget time.Duration, started time.Time, sample func() providerForkNativeFacts, readUnit func() ([]byte, error)) string {
	deadline := started.Add(budget)
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	reason := "observation_expired"
	// Reads remain synchronous: this is an admission cutoff, not a preemptive
	// return cap. Check after completed work as well as before starting more.
	for managedSmokeExpired(ctx) == nil && time.Now().Before(deadline) {
		facts := sample()
		if managedSmokeExpired(ctx) != nil || !time.Now().Before(deadline) {
			break
		}
		if facts.process == "changed" {
			reason = "ownership_changed"
			break
		}
		if facts.state == "terminal" {
			reason = "terminal_before_readiness"
			break
		}
		if facts.process == "same" && facts.state == "running" && facts.executable == "selected" && facts.socket == "present" {
			after := sample()
			if managedSmokeExpired(ctx) != nil || !time.Now().Before(deadline) {
				reason = "observation_expired"
			} else if after == facts {
				return ""
			} else {
				reason = "admission_raced"
			}
			break
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	if parent.Err() != nil {
		reason = "scenario_" + managedSmokeContextResult(parent.Err())
	}
	return target.failure(phase, reason, time.Since(started), readUnit)
}

type providerForkNativeUnit struct {
	query, active, sub, result, group string
	pid, code, status                 int
}

func providerForkReadNativeUnit(data []byte, err error) providerForkNativeUnit {
	unit := providerForkNativeUnit{query: "unavailable", active: "unobserved", sub: "unobserved", result: "unobserved", pid: -1, code: -1, status: -1}
	if err != nil {
		return unit
	}
	fields := map[string]string{}
	malformed := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if _, duplicate := fields[key]; !ok || duplicate {
			malformed = true
		}
		fields[key] = value
	}
	unit.query = "available"
	for _, key := range []string{"MainPID", "ControlGroup", "ActiveState", "SubState", "Result", "ExecMainCode", "ExecMainStatus"} {
		if _, ok := fields[key]; !ok {
			unit.query = "partial"
		}
	}
	for key, value := range fields {
		switch key {
		case "MainPID", "ExecMainCode", "ExecMainStatus":
			number, parseErr := strconv.Atoi(value)
			if parseErr != nil || number < 0 || key == "ExecMainCode" && number > 6 || key == "ExecMainStatus" && number > 255 {
				malformed = true
				continue
			}
			switch key {
			case "MainPID":
				unit.pid = number
			case "ExecMainCode":
				unit.code = number
			case "ExecMainStatus":
				unit.status = number
			}
		case "ControlGroup":
			unit.group = value
		case "ActiveState":
			switch value {
			case "active", "inactive", "failed", "activating", "deactivating", "reloading", "maintenance":
				unit.active = value
			default:
				malformed = true
			}
		case "SubState":
			switch value {
			case "running", "dead", "failed", "exited", "start-pre", "start", "start-post", "stop", "stop-sigterm", "stop-sigkill", "stop-post", "auto-restart", "reload":
				unit.sub = value
			default:
				malformed = true
			}
		case "Result":
			switch value {
			case "success", "exit-code", "signal", "core-dump", "timeout", "watchdog", "start-limit-hit", "resources", "protocol", "oom-kill", "exec-condition":
				unit.result = value
			default:
				malformed = true
			}
		default:
			malformed = true
		}
	}
	if malformed {
		return providerForkNativeUnit{query: "malformed", active: "unobserved", sub: "unobserved", result: "unobserved", pid: -1, code: -1, status: -1}
	}
	return unit
}

func (target providerForkNativeTarget) failure(phase, reason string, observed time.Duration, readUnit func() ([]byte, error)) string {
	if phase != "initial" && phase != "restart" {
		phase = "unobserved"
	}
	started := time.Now()
	before := target.facts()
	unit := providerForkReadNativeUnit(readUnit())
	facts := target.facts()
	if before.process == "changed" || facts.process == "changed" || unit.pid > 0 && unit.pid != target.main.pid || unit.group != "" && unit.group != target.main.group {
		facts.process, facts.executable, facts.state = "changed", "unobserved", "unknown"
	} else if before.process != facts.process {
		facts.process, facts.executable, facts.state = "unobserved", "unobserved", "unknown"
		unit.query = "raced"
	}
	terminal := unit.query == "available" && unit.pid == 0 && (unit.active == "inactive" || unit.active == "failed") && unit.code > 0 && unit.status >= 0
	if terminal {
		if facts.process == "unobserved" || facts.state == "terminal" {
			facts.state = "terminal"
		} else {
			facts.state, unit.query = "unknown", "raced"
		}
	}
	if facts.state == "terminal" && unit.query == "available" && (unit.pid > 0 || unit.active == "active" || unit.active == "activating") {
		facts.state, unit.query = "unknown", "raced"
	}
	// This is a later diagnostic sample, never a second admission opportunity.
	// Socket mode is not FD ownership/RPC liveness; context and process facts
	// do not replace the ordinary service/group cleanup and joins.
	return fmt.Sprintf("phase=%s reason=%s observation_ms=%d sample_ms=%d process=%s executable=%s socket=%s state=%s unit_query=%s active=%s sub=%s result=%s code_known=%t code=%d status_known=%t status=%d", phase, reason, observed.Milliseconds(), time.Since(started).Milliseconds(), facts.process, facts.executable, facts.socket, facts.state, unit.query, unit.active, unit.sub, unit.result, unit.code >= 0, unit.code, unit.status >= 0, unit.status)
}
func (f *managedProviderFork) stopProxy() error { return f.smoke.stopProxy() }
func (f *managedProviderFork) cli(args ...string) []byte {
	f.t.Helper()
	f.t.Log("phase=cli_setup")
	// Match the public initialization envelope. The original operational
	// deadline still bounds these sequential setup calls together.
	ctx, cancel := context.WithTimeout(f.smoke.context(), 210*time.Second)
	defer cancel()
	output, failure := f.runCLI(ctx, args...)
	if failure != "" {
		f.t.Fatalf("supported CLI setup failed: %s", failure)
	}
	return output
}

type providerForkCLIResult struct {
	label, facts            string
	command                 *exec.Cmd
	stdout, stderr          []byte
	err, contextErr, cutoff error
	overflow, success       bool
}

func (result providerForkCLIResult) assignmentBusy(slug string) bool {
	var exit *exec.ExitError
	return result.label == "team_assign" && !result.success && errors.As(result.err, &exit) && result.command != nil && result.command.ProcessState != nil &&
		result.command.ProcessState.Exited() && result.command.ProcessState.ExitCode() == 1 &&
		result.contextErr == nil && result.cutoff == nil && !result.overflow && !errors.Is(result.err, exec.ErrWaitDelay) &&
		len(result.stdout) == 0 && bytes.Equal(result.stderr, []byte("error: another dev-session command is changing "+slug+"\n"))
}

func (f *managedProviderFork) cliFailure(result providerForkCLIResult) string {
	f.t.Log("supported CLI setup failed: " + result.facts)
	f.t.Log("phase=cli_evidence outcome=" + f.handoffCLIFailure(result.label, result.facts, result.stdout, result.stderr, result.overflow))
	return result.facts
}

func (f *managedProviderFork) runCLI(ctx context.Context, args ...string) ([]byte, string) {
	result := f.runCLICommand(ctx, args...)
	if result.success {
		return append(result.stdout, result.stderr...), ""
	}
	return nil, f.cliFailure(result)
}

func (f *managedProviderFork) runCLICommand(ctx context.Context, args ...string) providerForkCLIResult {
	label := "other"
	if len(args) > 0 && args[0] == "start" {
		label = "start"
	} else if len(args) > 1 && args[0] == "team" {
		switch args[1] {
		case "add":
			label = "team_add"
		case "assign":
			label = "team_assign"
		}
	}
	command := exec.Command(filepath.Join(f.smoke.manifest.PackageRoot, "bin/dev-session"), append([]string{"--workspace", f.name}, args...)...)
	command.Dir, command.Env = f.workspace, f.env
	command.WaitDelay = 2 * time.Second
	var stdout, stderr managedSmokeOutput
	command.Stdout, command.Stderr = &stdout, &stderr
	seen, stage, event := false, "unobserved", "unobserved"
	var decoder *creationprogress.Decoder
	if label == "start" {
		command.Env = append(append([]string(nil), f.env...), creationprogress.Environment+"=1")
		decoder = creationprogress.NewDecoder(&stderr, func(progress creationprogress.Event) {
			seen, stage, event = true, progress.Stage, progress.Event
		})
		command.Stderr = decoder
	}
	started := time.Now()
	err := managedSmokeExpired(ctx)
	if err == nil {
		err = runNamingProcess(ctx, command, 0)
	}
	contextErr, elapsed := ctx.Err(), time.Since(started)
	// Run has joined the stream copies. A last reported finish is not proof
	// of readiness; neither this context sample nor Run identifies a killer
	// or certifies descendant/service cleanup.
	if decoder != nil {
		_ = decoder.Close()
	}
	overflow := stdout.overflow || stderr.overflow || len(stdout.data)+len(stderr.data) > 64*1024
	cutoff := managedSmokeExpired(ctx)
	result := providerForkCLIResult{label: label, command: command, stdout: stdout.data, stderr: stderr.data, err: err, contextErr: contextErr, cutoff: cutoff, overflow: overflow}
	result.success = err == nil && cutoff == nil && !overflow
	result.facts = fmt.Sprintf("command=%s %s cutoff=%s progress_seen=%t progress_stage=%s progress_event=%s", label, managedSmokeCommandFailure(contextErr, elapsed, command, err, overflow), managedSmokeContextResult(cutoff), seen, stage, event)
	return result
}

type providerForkCLIFailureEvidence struct {
	Schema       int     `json:"schema"`
	Phase        string  `json:"phase"`
	Command      string  `json:"command"`
	Failure      string  `json:"failure"`
	OutputStatus string  `json:"outputStatus"`
	Stdout       *[]byte `json:"stdout,omitempty"`
	Stderr       *[]byte `json:"stderr,omitempty"`
}

func (f *managedProviderFork) handoffCLIFailure(label, failure string, stdout, stderr []byte, overflow bool) string {
	directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
	info, err := os.Lstat(directory)
	if err != nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 || f.hard == nil || managedSmokeExpired(f.hard) != nil {
		return "unavailable"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return "unavailable"
	}
	evidence := providerForkCLIFailureEvidence{Schema: 1, Phase: "cli_failure_joined_output", Command: label, Failure: failure, OutputStatus: "unavailable_overflow"}
	if !overflow {
		// These joined buffers have no inter-stream chronology and prove no
		// assignment admission or cleanup, including after a deadline stop.
		out, errout := append([]byte{}, stdout...), append([]byte{}, stderr...)
		evidence.OutputStatus, evidence.Stdout, evidence.Stderr = "retained", &out, &errout
	}
	data, err := json.Marshal(evidence)
	if err != nil || len(data) > providerForkSettingsEvidenceLimit || managedSmokeExpired(f.hard) != nil || providerForkWriteFirstPrivate(filepath.Join(directory, "cli-failure.json"), data) != nil {
		return "unavailable"
	}
	return "available"
}

func TestManagedProviderForkCLIWiring(t *testing.T) {
	for _, mode := range []string{"start", "team_add", "team_assign", "failure", "failure_unavailable", "unobserved", "canceled", "deadline", "limit", "overflow", "truncated", "missing", "descendant"} {
		t.Run(mode, func(t *testing.T) {
			root, workspace := t.TempDir(), t.TempDir()
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private CLI evidence directory unavailable")
			}
			fixtureMode := mode
			if mode == "failure_unavailable" {
				directory, fixtureMode = filepath.Join(directory, "absent"), "failure"
			}
			t.Setenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR", directory)
			hard, cancelHard := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancelHard()
			record := filepath.Join(t.TempDir(), "entered")
			args := []string{"start", "private-goal-canary"}
			options := "1"
			if strings.HasPrefix(mode, "team_") {
				args, options = []string{"team", strings.TrimPrefix(mode, "team_"), "private-goal-canary"}, "0"
			}
			t.Setenv(creationprogress.Environment, "parent-private-canary")
			t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
			environment := append(os.Environ(), creationprogress.Environment+"=0", "MANAGED_PROVIDER_CLI_FIXTURE="+fixtureMode, "MANAGED_PROVIDER_CLI_RECORD="+record, "MANAGED_PROVIDER_CLI_CWD="+workspace, "MANAGED_PROVIDER_CLI_OPTIONS="+options, "MANAGED_PROVIDER_CLI_ARGS="+strings.Join(append([]string{"--workspace", "fixture"}, args...), "\n"))
			original := append([]string(nil), environment...)
			f := &managedProviderFork{t: t, hard: hard, smoke: &managedSmokeHarness{manifest: managedSmokeManifest{PackageRoot: root}}, workspace: workspace, name: "fixture", env: environment}
			if mode != "missing" {
				if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
				script := "#!/bin/sh\nexec " + strconv.Quote(os.Args[0]) + " -test.run=^TestManagedProviderForkCLIChildFixture$ -- \"$@\"\n"
				if err := os.WriteFile(filepath.Join(root, "bin/dev-session"), []byte(script), 0700); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var joined chan struct{}
			if mode == "canceled" {
				joined = make(chan struct{})
				go func() {
					defer close(joined)
					for ctx.Err() == nil {
						if _, err := os.Stat(record); err == nil {
							cancel()
							return
						}
						time.Sleep(time.Millisecond)
					}
				}()
			}
			output, failure := f.runCLI(ctx, args...)
			if joined != nil {
				<-joined
			}
			if mode == "descendant" || mode == "canceled" {
				data, err := os.ReadFile(record + ".child")
				if err != nil {
					t.Fatal("owned CLI descendant receipt unavailable")
				}
				pid, _ := strconv.Atoi(string(data))
				// Group KILL is issued before return; allow the synthetic child to
				// reach terminal state before observing the result, without another killer.
				if err := managedSmokeWait(context.Background(), time.Second, func(context.Context) (bool, error) {
					_, live := managedSmokeProcessAt(pid)
					return !live, nil
				}); err != nil {
					t.Fatal("CLI retained a live owned descendant after group cleanup")
				}
			}
			if !reflect.DeepEqual(f.env, original) || os.Getenv(creationprogress.Environment) != "parent-private-canary" {
				t.Fatal("CLI progress opt-in mutated the inherited environment")
			}
			data, evidenceErr := os.ReadFile(filepath.Join(directory, "cli-failure.json"))
			if failure == "" || mode == "failure_unavailable" {
				if !os.IsNotExist(evidenceErr) {
					t.Fatal("CLI success or unavailable write published failure evidence")
				}
			} else {
				var evidence providerForkCLIFailureEvidence
				info, statErr := os.Stat(filepath.Join(directory, "cli-failure.json"))
				if evidenceErr != nil || statErr != nil || info.Mode().Perm() != 0600 || len(data) > providerForkSettingsEvidenceLimit || json.Unmarshal(data, &evidence) != nil || evidence.Schema != 1 || evidence.Phase != "cli_failure_joined_output" || evidence.Command != "start" || evidence.Failure != failure {
					t.Fatal("joined CLI evidence unavailable before cleanup")
				}
				if mode == "overflow" {
					var fields map[string]json.RawMessage
					_ = json.Unmarshal(data, &fields)
					if evidence.OutputStatus != "unavailable_overflow" || fields["stdout"] != nil || fields["stderr"] != nil {
						t.Fatal("overflowing CLI streams presented as complete")
					}
				} else if evidence.OutputStatus != "retained" || evidence.Stdout == nil || evidence.Stderr == nil {
					t.Fatal("bounded CLI streams were not retained separately")
				} else if (mode == "failure" || mode == "unobserved") && (string(*evidence.Stdout) != "private-stdout-canary" || string(*evidence.Stderr) != "private-stderr-canary"+creationprogress.Prefix+"{private-stderr-canary") {
					t.Fatal("CLI joined output or progress filtering changed")
				}
			}
			switch mode {
			case "start", "team_add", "team_assign", "descendant":
				if failure != "" || string(output) != "ordinary stdout\nordinary stderr\n" {
					t.Fatal("CLI wiring changed ordinary output or retained valid progress")
				}
			case "limit":
				if failure != "" || len(output) != 64*1024 {
					t.Fatal("valid progress consumed the ordinary output allowance")
				}
			case "truncated":
				if failure != "" || string(output) != creationprogress.Prefix+"{" {
					t.Fatal("CLI did not close and drain the progress decoder")
				}
			default:
				if output != nil || failure == "" {
					t.Fatal("failed CLI returned ordinary data or lost its diagnostic")
				}
				for _, private := range []string{root, workspace, "private-goal-canary", "private-stdout-canary", "private-stderr-canary", "privatemembercanary", "parent-private-canary"} {
					if strings.Contains(failure, private) {
						t.Fatal("CLI failure diagnostic exposed private command data")
					}
				}
				if mode == "canceled" || mode == "deadline" {
					category := "canceled"
					if mode == "deadline" {
						category = "deadline_exceeded"
					}
					if !strings.Contains(failure, "context="+category+" ") || !strings.Contains(failure, "process=signaled exit=-1 signal=") || !strings.Contains(failure, "progress_seen=true progress_stage=team_member progress_event=finish") {
						t.Fatal("CLI lost the owning context/process/progress snapshot")
					}
				} else if mode == "overflow" {
					if !strings.Contains(failure, "context=active ") || !strings.Contains(failure, "exit=0 signal=0 result=overflow wait_delay=false overflow=true ") {
						t.Fatal("combined ordinary output overflow was accepted")
					}
				} else if mode == "missing" {
					if !strings.Contains(failure, "process=not_started exit=-1 signal=-1 ") {
						t.Fatal("CLI start failure was not retained safely")
					}
				} else if !strings.Contains(failure, "context=active ") || !strings.Contains(failure, "process=exited exit=7 signal=0 result=run_failed wait_delay=false overflow=false ") {
					t.Fatal("CLI nonzero exit did not retain its fixed process result")
				}
				if mode == "unobserved" || mode == "missing" {
					if !strings.Contains(failure, "progress_seen=false progress_stage=unobserved progress_event=unobserved") {
						t.Fatal("unobserved progress became a false stage observation")
					}
				}
			}
		})
	}
}

func TestManagedProviderForkAssignmentAdmission(t *testing.T) {
	const slug = "public-admission"
	if control := os.Getenv("MANAGED_PROVIDER_CLI_FIXTURE"); strings.HasPrefix(control, "assign_control_") {
		mode := strings.TrimPrefix(control, "assign_control_")
		root, workspace := t.TempDir(), t.TempDir()
		directory, record := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR"), os.Getenv("MANAGED_PROVIDER_CLI_RECORD")
		budget := 2 * time.Second
		if mode == "cutoff" {
			budget = 120 * time.Millisecond
		}
		parent, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		hard, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		environment := append(os.Environ(), creationprogress.Environment+"=0", "MANAGED_PROVIDER_CLI_FIXTURE=assignment_"+mode, "MANAGED_PROVIDER_CLI_CWD="+workspace)
		f := &managedProviderFork{t: t, hard: hard, smoke: &managedSmokeHarness{ctx: parent, manifest: managedSmokeManifest{PackageRoot: root}}, workspace: workspace, name: "fixture", env: environment}
		if os.Mkdir(filepath.Join(root, "bin"), 0700) != nil {
			t.Fatal("control package unavailable")
		}
		script := "#!/bin/sh\nexec " + strconv.Quote(os.Args[0]) + " -test.run=^TestManagedProviderForkCLIChildFixture$ -- \"$@\"\n"
		if os.WriteFile(filepath.Join(root, "bin/dev-session"), []byte(script), 0700) != nil {
			t.Fatal("control CLI unavailable")
		}
		t.Cleanup(func() {
			data, err := os.ReadFile(record)
			if err != nil {
				t.Error("assignment attempts unobserved")
				return
			}
			rows := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
			want := 1
			if mode == "success" || mode == "admitted" {
				want = 2
			}
			if mode == "cutoff" {
				if len(rows) < 1 {
					t.Error("no bounded admission attempt")
				}
			} else if len(rows) != want {
				t.Error("wrong admission attempt count")
			}
			for _, row := range rows[1:] {
				if !bytes.Equal(row, rows[0]) {
					t.Error("assignment identity or arguments changed")
				}
			}
			evidence, readErr := os.ReadFile(filepath.Join(directory, "cli-failure.json"))
			if mode == "success" || mode == "facts" {
				if !os.IsNotExist(readErr) {
					t.Error("admission consumed failure evidence")
				}
			} else {
				var held providerForkCLIFailureEvidence
				if readErr != nil || json.Unmarshal(evidence, &held) != nil || held.Command != "team_assign" || held.OutputStatus != "retained" || held.Stdout == nil || held.Stderr == nil {
					t.Error("terminal assignment evidence missing before cleanup")
				} else if mode == "admitted" && !bytes.Contains(*held.Stderr, []byte("If it may have been sent, retry with --message-id ")) {
					t.Error("intermediate busy hid final admitted error")
				} else if mode == "between" {
					if !strings.Contains(held.Failure, "context=active ") || !strings.Contains(held.Failure, "cutoff=active ") {
						t.Error("outer expiry rewrote the last active return")
					}
					t.Log("assignment_return_active_verified")
				}
			}
			t.Log("assignment_cleanup_joined")
		})
		if mode == "facts" {
			result := f.runCLICommand(parent, "team", "assign", slug, "--as-is", "--from", "lead", "--to", "implementer0", "--message", "public-assignment-canary", "--message-id", "0123456789abcdef0123456789abcdef")
			if !result.assignmentBusy(slug) {
				t.Fatal("actual bare refusal was not eligible")
			}
			altered := result
			altered.err = errors.Join(result.err, exec.ErrWaitDelay)
			if altered.assignmentBusy(slug) {
				t.Fatal("reported wait delay admitted")
			}
			altered = result
			altered.contextErr = context.Canceled
			if altered.assignmentBusy(slug) {
				t.Fatal("inactive return admitted")
			}
			altered = result
			altered.cutoff = context.DeadlineExceeded
			if altered.assignmentBusy(slug) {
				t.Fatal("expired return admitted")
			}
			altered = result
			altered.overflow = true
			if altered.assignmentBusy(slug) {
				t.Fatal("overflow admitted")
			}
			altered = result
			altered.command = &exec.Cmd{}
			if altered.assignmentBusy(slug) {
				t.Fatal("missing process outcome admitted")
			}
			return
		}
		if mode == "between" {
			// Reuse the existing wait-boundary context: the first three deadline
			// reads stay active, then the owner's post-attempt check expires.
			boundary := &providerForkAdmissionBoundaryContext{Context: context.Background(), checks: -1}
			_, failure := f.runAssignment(boundary, slug, "team", "assign", slug, "--as-is", "--from", "lead", "--to", "implementer0", "--message", "public-assignment-canary", "--message-id", "0123456789abcdef0123456789abcdef")
			f.t.Fatalf("supported CLI setup failed: %s", failure)
		}
		f.assign(slug, "implementer0", "public-assignment-canary")
		if mode != "success" {
			t.Error("terminal outcome permitted continuation")
		}
		return
	}
	for _, mode := range []string{"success", "admitted", "wrong_slug", "extra", "stdout", "signal", "other_exit", "cutoff", "between", "facts"} {
		t.Run(mode, func(t *testing.T) {
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private admission evidence directory unavailable")
			}
			record := filepath.Join(directory, "attempts")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkAssignmentAdmission$", "-test.v")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_CLI_FIXTURE=assign_control_"+mode, "MANAGED_PROVIDER_CLI_RECORD="+record, "MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR="+directory)
			output, err := command.CombinedOutput()
			text := string(output)
			if ctx.Err() != nil || !strings.Contains(text, "assignment_cleanup_joined") || strings.Contains(text, "Error:") {
				t.Fatal("assignment owner/control did not join")
			}
			success := mode == "success" || mode == "facts"
			if (err == nil) != success {
				t.Fatal("assignment admission outcome changed")
			}
			if !success && (command.ProcessState == nil || command.ProcessState.ExitCode() != 1 || !strings.Contains(text, "phase=cli_evidence outcome=available")) {
				t.Fatal("terminal refusal or evidence lost")
			}
			if (mode == "cutoff" || mode == "between") && !strings.Contains(text, "admission_context=deadline_exceeded") {
				t.Fatal("outer admission expiry missing")
			}
			if mode == "between" && !strings.Contains(text, "assignment_return_active_verified") {
				t.Fatal("last active return not retained separately")
			}
			for _, private := range []string{slug, "public-assignment-canary", directory} {
				if strings.Contains(text, private) {
					t.Fatal("assignment output leaked held values")
				}
			}
		})
	}
}

func TestManagedProviderForkCLIChildFixture(t *testing.T) {
	mode := os.Getenv("MANAGED_PROVIDER_CLI_FIXTURE")
	if mode == "" {
		return
	}
	if mode == "portal_process" {
		record, gate, socket := os.Getenv("MANAGED_PROVIDER_CLI_RECORD"), os.Getenv("MANAGED_PROVIDER_PORTAL_GATE"), os.Getenv("MANAGED_PROVIDER_PORTAL_SOCKET")
		if namingTestPublish(record, []byte("started")) != nil {
			os.Exit(3)
		}
		for {
			if _, err := os.Stat(record + ".stop"); err == nil {
				os.Exit(0)
			}
			if _, err := os.Stat(gate); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		listener, err := net.Listen("unix", socket)
		if err != nil {
			os.Exit(3)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && r.URL.Path == "/healthz" {
				if os.WriteFile(record+".health", nil, 0600) != nil {
					os.Exit(3)
				}
				w.WriteHeader(200)
				return
			}
			var body struct {
				OperationID string `json:"operationId"`
			}
			if r.Method != "POST" || r.URL.Path != "/api/codex-providers/recover" || r.Header.Get("Origin") != managedSmokeOrigin || json.NewDecoder(r.Body).Decode(&body) != nil || body.OperationID != "f06a5b6c-892e-4de4-a7a8-321c94b96dd1" {
				w.WriteHeader(400)
				return
			}
			file, err := os.OpenFile(record+".posts", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
			if err != nil {
				os.Exit(3)
			}
			_, _ = file.WriteString("post\n")
			_ = file.Close()
			if os.Getenv("MANAGED_PROVIDER_PORTAL_LOST") == "1" {
				connection, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = connection.Close()
				}
				return
			}
			if os.Getenv("MANAGED_PROVIDER_PORTAL_REFUSE") == "1" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		})}
		done := make(chan struct{})
		go func() { defer close(done); _ = server.Serve(listener) }()
		for {
			if _, err := os.Stat(record + ".stop"); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		_ = server.Close()
		<-done
		os.Exit(0)
	}
	if mode == "native_process" {
		if namingTestPublish(os.Getenv("MANAGED_PROVIDER_CLI_RECORD"), []byte("ready")) != nil {
			os.Exit(3)
		}
		for {
			if _, err := os.Stat(os.Getenv("MANAGED_PROVIDER_NATIVE_RELEASE")); err == nil {
				status, _ := strconv.Atoi(os.Getenv("MANAGED_PROVIDER_NATIVE_EXIT"))
				os.Exit(status)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if strings.HasPrefix(mode, "assignment_") {
		mode = strings.TrimPrefix(mode, "assignment_")
		cwd, _ := os.Getwd()
		args := os.Args[3:]
		prefix := []string{"--workspace", "fixture", "team", "assign", "public-admission", "--as-is", "--from", "lead", "--to", "implementer0", "--message", "public-assignment-canary", "--message-id"}
		if cwd != os.Getenv("MANAGED_PROVIDER_CLI_CWD") || len(args) != len(prefix)+1 || !reflect.DeepEqual(args[:len(prefix)], prefix) || !managedSmokeHex(args[len(prefix)], 16) || os.Getenv(creationprogress.Environment) != "0" {
			os.Exit(3)
		}
		record := os.Getenv("MANAGED_PROVIDER_CLI_RECORD")
		prior, err := os.ReadFile(record)
		if err != nil && !os.IsNotExist(err) {
			os.Exit(3)
		}
		row, _ := json.Marshal(args)
		if len(prior) > 0 {
			if !bytes.Equal(bytes.Split(prior, []byte("\n"))[0], row) {
				os.Exit(3)
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR"), "cli-failure.json")); !os.IsNotExist(err) {
				os.Exit(9)
			}
		}
		file, err := os.OpenFile(record, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(3)
		}
		_, err = file.Write(append(row, '\n'))
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			os.Exit(3)
		}
		attempt := bytes.Count(prior, []byte("\n")) + 1
		bare := "error: another dev-session command is changing public-admission\n"
		if mode == "success" && attempt == 2 {
			os.Exit(0)
		}
		switch mode {
		case "admitted":
			if attempt > 1 {
				fmt.Fprint(os.Stderr, bare+"If it may have been sent, retry with --message-id "+args[len(prefix)]+"\n")
				os.Exit(1)
			}
		case "wrong_slug":
			bare = strings.Replace(bare, "public-admission", "other-session", 1)
		case "extra":
			bare += "additional error\n"
		case "stdout":
			fmt.Fprint(os.Stdout, "ordinary output")
		case "signal":
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		case "other_exit":
			fmt.Fprint(os.Stderr, bare)
			os.Exit(2)
		}
		fmt.Fprint(os.Stderr, bare)
		os.Exit(1)
	}
	cwd, _ := os.Getwd()
	if cwd != os.Getenv("MANAGED_PROVIDER_CLI_CWD") || os.Getenv(creationprogress.Environment) != os.Getenv("MANAGED_PROVIDER_CLI_OPTIONS") || strings.Join(os.Args[3:], "\n") != os.Getenv("MANAGED_PROVIDER_CLI_ARGS") {
		os.Exit(3)
	}
	if os.Getenv(creationprogress.Environment) == "1" && mode != "unobserved" {
		fmt.Fprint(os.Stderr, creationprogress.Prefix+`{"stage":"team_member","event":"finish","elapsedMs":1,"member":"privatemembercanary"}`+"\n")
	}
	if mode == "descendant" || mode == "canceled" {
		child := exec.Command("/bin/sh", "-c", "trap '' TERM; exec sleep 30")
		if child.Start() != nil {
			os.Exit(3)
		}
		if os.WriteFile(os.Getenv("MANAGED_PROVIDER_CLI_RECORD")+".child", []byte(strconv.Itoa(child.Process.Pid)), 0600) != nil {
			os.Exit(3)
		}
	}
	switch mode {
	case "canceled", "deadline":
		if err := os.WriteFile(os.Getenv("MANAGED_PROVIDER_CLI_RECORD"), nil, 0600); err != nil {
			os.Exit(3)
		}
		for {
			time.Sleep(time.Second)
		}
	case "failure", "unobserved":
		fmt.Fprint(os.Stdout, "private-stdout-canary")
		fmt.Fprint(os.Stderr, "private-stderr-canary"+creationprogress.Prefix+"{private-stderr-canary")
		os.Exit(7)
	case "limit", "overflow":
		count := 32 * 1024
		if mode == "overflow" {
			count++
		}
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("o"), count))
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), count))
	case "truncated":
		fmt.Fprint(os.Stderr, creationprogress.Prefix+"{")
	default:
		fmt.Fprint(os.Stdout, "ordinary stdout\n")
		fmt.Fprint(os.Stderr, "ordinary stderr\n")
	}
	os.Exit(0)
}

func TestManagedProviderForkNativeProbeWiring(t *testing.T) {
	// Static wiring only: real setup/admission is exercised by the separately
	// selected native integration case, not by these source call-order checks.
	_, path, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("fixture source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal("fixture source unavailable")
	}
	calls := map[string][]string{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				switch name := call.Fun.(type) {
				case *ast.Ident:
					calls[function.Name.Name] = append(calls[function.Name.Name], name.Name)
				case *ast.SelectorExpr:
					calls[function.Name.Name] = append(calls[function.Name.Name], name.Sel.Name)
				}
			}
			return true
		})
	}
	full, prefix, focused := calls["newManagedProviderFork"], calls["newManagedProviderForkNative"], calls["TestManagedProviderForkNativeStartupIntegration"]
	if slices.Index(full, "newManagedProviderForkNative") < 0 || slices.Index(full, "startPortal") <= slices.Index(full, "newManagedProviderForkNative") || slices.Contains(prefix, "startPortal") || !slices.Contains(prefix, "startNative") || !slices.Contains(prefix, "Cleanup") || !reflect.DeepEqual(focused, []string{"newManagedProviderForkNative"}) {
		t.Fatal("full/focused startup no longer shares the native prefix before portal")
	}
}

func TestManagedProviderForkNativeRefusalEvidence(t *testing.T) {
	if mode := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_CONTROL"); mode != "" {
		directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
		if mode == "stop_refusal" {
			hard, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			f := &managedProviderFork{t: t, hard: hard, name: "private-stop-canary", smoke: &managedSmokeHarness{t: t, ctx: hard}, units: map[string]*managedSmokeUnit{"provider": {name: "workspace-codex-provider@private-stop-canary.service", group: "/foreign-private-cgroup-canary"}}}
			f.close() // Foreign captured ownership refuses before any command.
			t.Log("stop_cleanup_continued")
			if _, err := os.Lstat(filepath.Join(directory, "provider-stop.json")); !os.IsNotExist(err) {
				t.Error("invalid owner published a stop sample")
			}
			return
		}
		main, ok := managedSmokeProcessAt(os.Getpid())
		if !ok {
			t.Fatal("synthetic lifetime unavailable")
		}
		if mode == "changed" || mode == "history" {
			main.start += "-different"
		}
		hard, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if mode == "spent" {
			cancel()
		}
		if mode == "timeout" {
			cancel()
			hard, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
		}
		f := &managedProviderFork{t: t, hard: hard, units: map[string]*managedSmokeUnit{"native": {name: "private-native-unit-canary.service", main: main}}}
		t.Cleanup(func() {
			data, err := os.ReadFile(filepath.Join(directory, "native-startup.json"))
			if mode == "available" || mode == "changed" || mode == "journal_error" || mode == "history" {
				var evidence providerForkNativeEvidence
				info, statErr := os.Stat(filepath.Join(directory, "native-startup.json"))
				decodeErr := json.Unmarshal(data, &evidence)
				refusalOK := evidence.Refusal == "phase=initial reason=observation_expired"
				if mode == "history" {
					refusalOK = strings.HasPrefix(evidence.Refusal, "phase=history result=refused ")
				}
				if err != nil || statErr != nil || info.Mode().Perm() != 0600 || decodeErr != nil || !refusalOK || evidence.Captured.Start != main.start {
					t.Error("private refusal evidence unavailable before cleanup")
				} else {
					changed := mode == "changed" || mode == "history"
					if changed && (evidence.ProcessStatus != "unavailable" || evidence.Executable != "" || len(evidence.CommandLine) != 0) || !changed && evidence.ProcessStatus != "available" {
						t.Error("process sample adopted a changed or unavailable lifetime")
					}
					journalError := mode == "journal_error" || mode == "history"
					if journalError && evidence.JournalStatus != "unavailable" || !journalError && evidence.JournalStatus != "available" {
						t.Error("journal availability was confused with process ownership")
					}
					t.Log("private_capture_verified")
				}
			} else if mode == "existing" {
				if err != nil || string(data) != "private-existing-canary" {
					t.Error("capture replaced earlier evidence")
				}
			} else if !os.IsNotExist(err) {
				t.Error("failed optional capture unexpectedly published evidence")
			}
			t.Log("native_cleanup_joined")
		})
		if mode == "history" {
			// Exercise the actual terminal-history hook with a stale owned
			// process: the aid remains private and never queries a host journal.
			f.smoke = &managedSmokeHarness{t: t, ctx: hard}
			failure := f.awaitHistoryWithReader("private-history-id", "private-history-marker", func(context.Context, *workspacecodex.Client, string) (providerForkHistory, error) {
				return providerForkHistory{}, errors.New("private-history-refusal-canary")
			})
			t.Fatal(failure)
		}
		journal := func(ctx context.Context, unit string) ([]byte, error) {
			t.Log("capture_entered")
			deadline, hasDeadline := ctx.Deadline()
			hardDeadline, _ := hard.Deadline()
			if unit != f.units["native"].name || !hasDeadline || deadline.After(hardDeadline) || time.Until(deadline) > 6*time.Second {
				t.Error("capture escaped exact unit or original admin allowance")
			}
			if mode == "timeout" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if mode == "journal_error" {
				return nil, errors.New("private-journal-error-canary")
			}
			return []byte("private-journal-canary"), nil
		}
		f.nativeStartupFailure(providerForkNativeTarget{main: main}, "phase=initial reason=observation_expired", journal)
		return
	}
	t.Run("stop_projection", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		main, ok := managedSmokeProcessAt(os.Getpid())
		data, err := providerForkStopRead(ctx, os.Getpid(), "stat", 8192)
		before, valid := providerForkStopParseStat(data)
		if !ok || err != nil || !valid {
			t.Fatal("own lifetime unavailable")
		}
		f := &managedProviderFork{name: "private-stop-canary", workspace: "/private-workspace-canary", state: "/private-state-canary", socket: "/private-socket-canary", runtime: "/private-runtime-canary", smoke: &managedSmokeHarness{root: "/private-root-canary", manifest: managedSmokeManifest{PackageRoot: "/private-package-canary"}}}
		row := f.providerStopTask(ctx, before, main.group)
		if !row.IdentityKnown || row.PID != os.Getpid() || row.TGID != os.Getpid() || !row.SignalsKnown || row.StartTicks != before.start || !slices.Contains([]string{"number", "running", "unavailable"}, row.SyscallStatus) {
			t.Fatal("own process projection lost validated identity")
		}
		if row.Membership != "root" {
			t.Fatal("own root membership was not explicit")
		}
		if parent := filepath.Dir(main.group); parent != main.group {
			if nested := f.providerStopTask(ctx, before, parent); nested.IdentityKnown || nested.Availability != "raced" || nested.Role != "unavailable" || nested.SyscallStatus != "unavailable" {
				t.Fatal("descendant membership admitted as the captured root")
			}
		}
		stale := before
		stale.start++
		if raced := f.providerStopTask(ctx, stale, main.group); raced.Availability != "raced" || raced.IdentityKnown || raced.Role != "unavailable" || raced.SyscallStatus != "unavailable" {
			t.Fatal("stale identity retained a role or wait")
		}
		cancel()
		if spent := f.providerStopTask(ctx, before, main.group); spent.Availability != "unavailable" || spent.IdentityKnown {
			t.Fatal("spent owner admitted process evidence")
		}
		unit := &managedSmokeUnit{main: main, group: main.group}
		spent := f.providerStopSnapshot(ctx, unit)
		if spent.Availability != "unavailable" || spent.Scope != "unit_root_only" || spent.Subgroups != "not_sampled" || len(spent.Tasks) != 0 || unit.main != main {
			t.Fatal("spent root sample changed scope, ownership or admitted tasks")
		}
		for _, state := range []string{"Z", "X"} {
			literal := []byte("123 (private-comm-canary) " + state + " 1 123 " + strings.Repeat("0 ", 16) + "456 0\n")
			if parsed, ok := providerForkStopParseStat(literal); !ok || parsed.state != state || parsed.start != 456 {
				t.Fatal("terminal task state was dropped")
			}
		}
		if _, ok := providerForkStopParseStat([]byte("private-malformed-canary")); ok {
			t.Fatal("malformed task identity accepted")
		}
		if ids, ok := providerForkStopIDs([]byte("1\n1\n2\n")); !ok || !reflect.DeepEqual(ids, []int{1, 2}) {
			t.Fatal("membership deduplication changed")
		}
		var membership strings.Builder
		for id := 1; id <= 65; id++ {
			fmt.Fprintln(&membership, id)
		}
		if ids, ok := providerForkStopIDs([]byte(membership.String())); ok || len(ids) != 64 {
			t.Fatal("root task cap accepted excess membership")
		}
		if _, ok := providerForkStopIDs(bytes.Repeat([]byte("1"), 8193)); ok {
			t.Fatal("oversized membership accepted")
		}
		op, digest := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", strings.Repeat("b", 64)
		script := filepath.Join(f.smoke.manifest.PackageRoot, "libexec/.workspace-host-wrapped")
		worker := []string{"/selected-ruby-canary", script, "run-provider-worker", f.name}
		if f.providerStopRoleArgs(worker, true, false) != "provider_worker" || f.providerStopRoleArgs(worker, false, false) != "other" {
			t.Fatal("role lost selected executable admission")
		}
		for _, test := range []struct{ action, step, role string }{{"fork-reserve", "reserve", "fork_reserve"}, {"fork-reserve", "first-intent", "fork_first_intent"}, {"fork-commit", "commit", "fork_commit"}} {
			args := []string{worker[0], script, "provider", test.action, f.name, op, f.operationPath(op), digest, test.step}
			if f.providerStopRoleArgs(args, true, false) != test.role {
				t.Fatal("selected callback shape was not projected")
			}
			args[4] = "wrong-private-workspace-canary"
			if f.providerStopRoleArgs(args, true, false) != "other" {
				t.Fatal("foreign callback shape accepted")
			}
		}
		run := []string{filepath.Join(f.smoke.manifest.PackageRoot, "bin/workspace-portal"), "codex-provider", "fork-run", "--workspace", f.workspace, "--state-root", f.state, "--socket", f.socket, "--host-profile", filepath.Join(f.smoke.root, "profile"), "--authority", filepath.Join(f.runtime, "authority"), "--snapshot", f.operationPath(op), "--target", "pool-b", "--operation", op}
		if f.providerStopRoleArgs(run, false, true) != "fork_run" || f.providerStopRoleArgs(append(run, "private-extra-canary"), false, true) != "other" {
			t.Fatal("fork helper role accepted a changed vector")
		}
		evidence := providerForkStopEvidence{Schema: 1, Observation: "stop_owned_return", Scope: "unit_root_only", Subgroups: "not_sampled", Availability: "partial", AfterRefusal: true, NonAtomic: true, Tasks: []providerForkStopTask{row}}
		directory := t.TempDir()
		if os.Chmod(directory, 0700) != nil {
			t.Fatal("private directory unavailable")
		}
		info, err := os.Lstat(directory)
		if err != nil {
			t.Fatal("private directory unavailable")
		}
		active, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if providerForkPublishStop(active, directory, info, evidence) != "partial" {
			t.Fatal("private stop publication failed")
		}
		path := filepath.Join(directory, "provider-stop.json")
		original, err := os.ReadFile(path)
		privateInfo, statErr := os.Stat(path)
		if err != nil || statErr != nil || privateInfo.Mode().Perm() != 0600 {
			t.Fatal("private stop mode changed")
		}
		var published providerForkStopEvidence
		if json.Unmarshal(original, &published) != nil || published.Scope != "unit_root_only" || published.Subgroups != "not_sampled" {
			t.Fatal("root-only observation scope was lost")
		}
		for _, private := range []string{"private-", main.group, "syscall_arguments", "CommandLine", "Cached", "Directories", "Complete"} {
			if bytes.Contains(original, []byte(private)) {
				t.Fatal("stop projection retained private command or group content")
			}
		}
		if providerForkPublishStop(active, directory, info, providerForkStopEvidence{}) != "unavailable" {
			t.Fatal("second publication replaced first evidence")
		}
		current, _ := os.ReadFile(path)
		if !bytes.Equal(original, current) {
			t.Fatal("first private evidence changed")
		}
		second := t.TempDir()
		if os.Chmod(second, 0700) != nil {
			t.Fatal("private directory unavailable")
		}
		secondInfo, _ := os.Lstat(second)
		evidence.Tasks = make([]providerForkStopTask, 1000)
		if providerForkPublishStop(active, second, secondInfo, evidence) != "unavailable" {
			t.Fatal("oversized stop evidence was published")
		}
		stop()
		if providerForkPublishStop(active, second, secondInfo, providerForkStopEvidence{}) != "unavailable" {
			t.Fatal("spent owner published evidence")
		}
		if _, err := os.Lstat(filepath.Join(second, "provider-stop.json")); !os.IsNotExist(err) {
			t.Fatal("failed publication left an aid")
		}
	})
	for _, mode := range []string{"available", "changed", "journal_error", "history", "missing", "existing", "spent", "timeout", "stop_refusal"} {
		t.Run(mode, func(t *testing.T) {
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private control directory unavailable")
			}
			if mode == "missing" {
				directory = filepath.Join(directory, "absent")
			} else if mode == "existing" {
				managedSmokeWrite(t, filepath.Join(directory, "native-startup.json"), "private-existing-canary", 0600)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkNativeRefusalEvidence$", "-test.v")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_NATIVE_EVIDENCE_CONTROL="+mode, "MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR="+directory)
			output, err := command.CombinedOutput()
			text := string(output)
			if mode == "stop_refusal" {
				original, evidence, cleanup := strings.Index(text, "phase=provider_cleanup unit=provider result=foreign_cgroup"), strings.Index(text, "phase=provider_stop_evidence observation=after_refusal non_atomic=true result=not_sampled"), strings.Index(text, "stop_cleanup_continued")
				if err == nil || ctx.Err() != nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 1 || original < 0 || evidence <= original || cleanup <= evidence || strings.Contains(text, "private-") {
					t.Fatal("stop evidence changed the held refusal or remaining cleanup")
				}
				return
			}
			original := "managed native startup refused: phase=initial reason=observation_expired"
			if mode == "history" {
				original = "phase=history result=refused"
			}
			if err == nil || ctx.Err() != nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 1 || strings.Count(text, original) != 2 || !strings.Contains(text, "native_cleanup_joined") || strings.Contains(text, "--- PASS") || strings.Contains(text, "Error:") {
				t.Fatal("capture replaced the original refusal or skipped joined cleanup")
			}
			if entered := strings.Index(text, "capture_entered"); entered >= 0 && (entered < strings.Index(text, original) || entered > strings.Index(text, "native_cleanup_joined")) {
				t.Fatal("capture did not follow original refusal before cleanup")
			}
			for _, private := range []string{directory, "private-journal", "private-native-unit", "private-existing", "private-history"} {
				if strings.Contains(text, private) {
					t.Fatal("native capture exposed private process or journal data")
				}
			}
			if mode == "available" || mode == "changed" || mode == "journal_error" || mode == "history" {
				if !strings.Contains(text, "private_capture_verified") {
					t.Fatal("private capture was not verified before cleanup")
				}
			}
		})
	}
}

func TestManagedProviderForkNativeImage(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "private-image-canary")
	content := []byte("synthetic immutable image")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	digest := sha256.Sum256(content)
	expected := hex.EncodeToString(digest[:])
	image, err := providerForkVerifyNativeImage(path, expected)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || image.path != path || image.info == nil || !os.SameFile(info, image.info) {
		t.Fatal("verified image did not retain its actual opened-file identity")
	}
	copyPath := filepath.Join(root, "equal-content")
	if os.WriteFile(copyPath, content, 0600) != nil {
		t.Fatal("copy fixture unavailable")
	}
	if !image.matches(path) || image.matches(copyPath) || image.matches(filepath.Join(root, "missing")) {
		t.Fatal("shared naming image predicate accepted a foreign or missing file")
	}
	for _, candidate := range []struct{ path, digest string }{{path, strings.Repeat("0", 64)}, {root, expected}, {filepath.Join(root, "missing"), expected}} {
		image, err := providerForkVerifyNativeImage(candidate.path, candidate.digest)
		if err == nil || image.info != nil || image.path != "" || strings.Contains(err.Error(), root) {
			t.Fatal("failed image proof retained identity or exposed a private path")
		}
	}
}

func TestManagedProviderForkNativeStartup(t *testing.T) {
	selected, err := filepath.EvalSymlinks(os.Args[0])
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	digest := managedSmokeHash(t, selected)
	image, err := providerForkVerifyNativeImage(selected, digest)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	// A byte-identical copy must not stand in for the verified executable.
	copyPath := filepath.Join(t.TempDir(), "private-native-canary")
	input, err := os.Open(selected)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	output, err := os.Create(copyPath)
	if err != nil {
		_ = input.Close()
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	_, copyErr := io.Copy(output, input)
	_ = input.Close()
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatal("synthetic image copy failed")
	}
	copyImage, err := providerForkVerifyNativeImage(copyPath, digest)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	for _, mode := range []string{"selected", "nonselected", "foreign_identity", "missing_identity", "no_socket", "non_socket", "terminal_zero", "terminal_nonzero", "changed", "unavailable", "malformed", "foreign_unit", "contradictory", "raced", "late_socket", "late_sample", "late_recheck"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			record, release := filepath.Join(root, "record"), filepath.Join(root, "release")
			exit := 0
			if mode == "terminal_nonzero" {
				exit = 7
			}
			command := exec.Command(os.Args[0], "-test.run=^TestManagedProviderForkCLIChildFixture$")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_CLI_FIXTURE=native_process", "MANAGED_PROVIDER_CLI_RECORD="+record, "MANAGED_PROVIDER_NATIVE_RELEASE="+release, "MANAGED_PROVIDER_NATIVE_EXIT="+strconv.Itoa(exit), "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
			command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := command.Start(); err != nil {
				t.Fatal("fixture prerequisite or identity unavailable")
			}
			waited := false
			t.Cleanup(func() {
				if !waited {
					_ = command.Process.Kill()
					_ = command.Wait()
				}
			})
			namingTestWait(t, record)
			main, ok := managedSmokeProcessAt(command.Process.Pid)
			if !ok {
				t.Fatal("synthetic process lifetime unavailable")
			}
			target := providerForkNativeTarget{main: main, image: image, socket: filepath.Join(root, "private-socket-canary")}
			listen := func() {
				t.Helper()
				listener, err := net.Listen("unix", target.socket)
				if err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
				t.Cleanup(func() { _ = listener.Close() })
			}
			finish := func(reap bool) {
				t.Helper()
				if err := os.WriteFile(release, nil, 0600); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
				if reap {
					_ = command.Wait()
					waited = true
				} else {
					deadline := time.Now().Add(time.Second)
					for {
						_, state := providerForkNativeProcess(main)
						if state == "terminal" {
							break
						}
						if time.Now().After(deadline) {
							t.Fatal("synthetic terminal state unavailable")
						}
						time.Sleep(time.Millisecond)
					}
				}
			}
			if mode == "selected" || mode == "nonselected" || mode == "foreign_identity" || mode == "missing_identity" || mode == "late_sample" || mode == "late_recheck" {
				listen()
			}
			if mode == "nonselected" {
				target.image = copyImage
			} else if mode == "foreign_identity" {
				target.image.info = copyImage.info
			} else if mode == "missing_identity" {
				target.image.info = nil
			} else if mode == "non_socket" {
				if err := os.WriteFile(target.socket, nil, 0600); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
			} else if mode == "changed" {
				target.main.start = "0"
			} else if strings.HasPrefix(mode, "terminal_") {
				finish(false)
			} else if mode == "unavailable" {
				finish(true)
			}
			queries := 0
			readUnit := func() ([]byte, error) {
				queries++
				if mode == "unavailable" {
					return []byte("private-unit-canary"), fmt.Errorf("private-unit-canary")
				}
				pid, group, active, sub, result, code := main.pid, main.group, "active", "running", "success", 0
				if mode == "raced" {
					finish(true)
				}
				if strings.HasPrefix(mode, "terminal_") || mode == "raced" || mode == "contradictory" {
					pid, group, active, sub, code = 0, "", "inactive", "dead", 1
					if exit != 0 {
						active, sub, result = "failed", "failed", "exit-code"
					}
				} else if mode == "foreign_unit" {
					group = "/private-unit-canary"
				} else if mode == "late_socket" {
					listen()
				}
				data := fmt.Sprintf("MainPID=%d\nControlGroup=%s\nActiveState=%s\nSubState=%s\nResult=%s\nExecMainCode=%d\nExecMainStatus=%d\n", pid, group, active, sub, result, code, exit)
				if mode == "malformed" {
					data += "Result=private-unit-canary\n"
				}
				return []byte(data), nil
			}
			phase := "initial"
			if mode == "no_socket" {
				phase = "restart"
			}
			budget := 40 * time.Millisecond
			if mode == "selected" {
				budget = time.Second
			}
			samples := 0
			sample := func() providerForkNativeFacts {
				samples++
				facts := target.facts()
				if mode == "late_sample" || mode == "late_recheck" && samples == 2 {
					time.Sleep(60 * time.Millisecond)
				}
				return facts
			}
			failure := target.await(context.Background(), phase, budget, time.Now(), sample, readUnit)
			if mode == "selected" {
				if failure != "" || queries != 0 {
					t.Fatal("same selected process and socket were not quietly admitted")
				}
				return
			}
			if failure == "" || queries != 1 || !strings.Contains(failure, "phase="+phase+" ") {
				t.Fatal("startup refusal lost its single bounded sample")
			}
			for _, private := range []string{root, selected, "private-unit-canary", "private-native-canary", "private-socket-canary", "MainPID=", "ControlGroup="} {
				if strings.Contains(failure, private) {
					t.Fatal("startup sample exposed private process or unit data")
				}
			}
			var expected []string
			switch mode {
			case "nonselected", "foreign_identity":
				expected = []string{"reason=observation_expired", "executable=nonselected", "state=running"}
			case "no_socket", "non_socket":
				expected = []string{"executable=selected", "socket=absent", "state=running"}
				if mode == "non_socket" {
					expected[1] = "socket=non_socket"
				}
			case "terminal_zero", "terminal_nonzero":
				expected = []string{"reason=terminal_before_readiness", "process=same", "state=terminal", "code_known=true code=1", "status_known=true status=" + strconv.Itoa(exit)}
			case "changed", "foreign_unit":
				expected = []string{"process=changed", "state=unknown"}
			case "unavailable":
				expected = []string{"process=unobserved", "state=unknown", "unit_query=unavailable", "code_known=false"}
			case "malformed":
				expected = []string{"process=same", "unit_query=malformed", "result=unobserved", "code_known=false"}
			case "raced":
				expected = []string{"process=unobserved", "state=unknown", "unit_query=raced"}
			case "contradictory":
				expected = []string{"process=same", "state=unknown", "unit_query=raced"}
			case "late_socket":
				expected = []string{"reason=observation_expired", "socket=present", "state=running"}
			case "missing_identity":
				expected = []string{"executable=unobserved", "state=running"}
			case "late_sample", "late_recheck":
				expected = []string{"reason=observation_expired", "executable=selected", "socket=present"}
				want := 1
				if mode == "late_recheck" {
					want = 2
				}
				if samples != want {
					t.Fatal("expired sample started more observation work")
				}
			}
			for _, token := range expected {
				if !strings.Contains(failure, token) {
					t.Fatal("startup decision or evidence category contradicted its owned fixture")
				}
			}
		})
	}
}
func (f *managedProviderFork) goal(marker string) string {
	path := filepath.Join(f.smoke.root, marker+".txt")
	managedSmokeWrite(f.t, path, marker+"\nReturn the fixed synthetic answer without tools.\n", 0600)
	return path
}
func (f *managedProviderFork) summary(slug string) *session.Summary {
	f.t.Helper()
	summary, err := session.Find(f.workspace, slug)
	if err != nil || summary.Codex.ThreadID == "" {
		f.t.Fatal("supported original summary unavailable")
	}
	return summary
}
func (f *managedProviderFork) assign(slug, address, marker string) {
	f.t.Helper()
	f.t.Log("phase=cli_setup")
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		f.t.Fatal("assignment identity unavailable")
	}
	// One identity/argv and the original CLI envelope cover admission only. The
	// bare Ruby refusal is before dispatch; admitted/uncertain errors never repeat.
	args := []string{"team", "assign", slug, "--as-is", "--from", "lead", "--to", address, "--message", marker, "--message-id", hex.EncodeToString(id[:])}
	ctx, cancel := context.WithTimeout(f.smoke.context(), 210*time.Second)
	defer cancel()
	if _, failure := f.runAssignment(ctx, slug, args...); failure != "" {
		f.t.Fatalf("supported CLI setup failed: %s", failure)
	}
}

func (f *managedProviderFork) runAssignment(ctx context.Context, slug string, args ...string) ([]byte, string) {
	var last providerForkCLIResult
	err := managedSmokeWait(ctx, 0, func(parent context.Context) (bool, error) {
		last = f.runCLICommand(parent, args...)
		if last.success {
			return true, nil
		}
		if last.assignmentBusy(slug) {
			f.t.Log("phase=assignment_admission result=busy")
			return false, nil
		}
		return false, errors.New("assignment command refused")
	})
	if err == nil {
		return append(last.stdout, last.stderr...), ""
	}
	failure := "command=team_assign attempt=unobserved"
	if last.command != nil {
		failure = f.cliFailure(last)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// Preserve the last joined attempt's actual return facts in its artifact;
		// expiry between attempts is a distinct outer observation, not a killed CLI.
		failure += " admission_context=" + managedSmokeContextResult(err)
	}
	return nil, failure
}

func (f *managedProviderFork) read(expected providerForkCutRequest) []byte {
	f.t.Helper()
	f.t.Helper()
	data, err := managedSmokeRead(f.operationPath(expected.operation), 16<<20)
	if err != nil {
		f.operationFailure("operation_snapshot", expected, "result=read_unavailable")
	}
	return data
}
func (f *managedProviderFork) operationPath(id string) string {
	return filepath.Join(f.state, "providers", f.name, id+".snapshot.json")
}

func (f *managedProviderFork) settingsSinkAbsent(expected providerForkCutRequest) bool {
	_, err := os.Lstat(f.operationPath(expected.operation) + providerForkSettingsEvidenceSuffix)
	return os.IsNotExist(err)
}

func (f *managedProviderFork) prepareSettingsEvidence(expected providerForkCutRequest, epoch string, frozen []byte) {
	f.settingsSource = nil
	if !f.settingsCutAbsent || !f.settingsSinkAbsent(expected) {
		return
	}
	var source providerForkSnapshot
	data, err := readProviderForkJSON(f.operationPath(expected.operation), &source)
	catalog, catalogErr := codexproviders.ReadCatalog(filepath.Join(f.smoke.root, "registry", "providers.json"))
	if err != nil || catalogErr != nil || !bytes.Equal(data, frozen) || validateProviderForkSnapshot(source, f.operationPath(expected.operation), catalog) != nil || source.OperationID != expected.operation || source.SourcePackage != f.smoke.manifest.PackageRoot || epoch == "" || epoch == source.SocketIdentity {
		return
	}
	f.settingsSource, f.settingsDigest, f.settingsEpoch = &source, providerForkDigest(data), epoch
	f.settingsPath = f.operationPath(expected.operation) + providerForkSettingsEvidenceSuffix
}

// This evidence is mandatory failure handoff, not optional state projection.
// The original refusal is already logged; expired operational time does not
// suppress a bounded private copy while the original hard tail is still live.
func (f *managedProviderFork) handoffSettingsEvidence() {
	f.t.Helper()
	outcome := "unavailable"
	if f.hard == nil || managedSmokeExpired(f.hard) != nil {
		f.t.Log("phase=settings_evidence outcome=not_sampled_deadline")
		return
	}
	defer func() { f.t.Log("phase=settings_evidence outcome=" + outcome) }()
	if f.settingsSource == nil {
		return
	}
	directory := os.Getenv("MANAGED_PROVIDER_SETTINGS_EVIDENCE_DIR")
	info, err := os.Lstat(directory)
	if err != nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 {
		return
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return
	}
	before, err := os.Lstat(f.settingsPath)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm() != 0600 || before.Size() > providerForkSettingsEvidenceLimit {
		return
	}
	fileOwner, ok := before.Sys().(*syscall.Stat_t)
	if !ok || int(fileOwner.Uid) != os.Geteuid() {
		return
	}
	var diagnostic providerForkSettingsDiagnostic
	data, err := readProviderForkJSON(f.settingsPath, &diagnostic)
	if err != nil || len(data) > providerForkSettingsEvidenceLimit || !diagnostic.matches(*f.settingsSource, f.settingsDigest, f.settingsEpoch) {
		return
	}
	after, err := os.Lstat(f.settingsPath)
	if err != nil || !os.SameFile(before, after) || managedSmokeExpired(f.hard) != nil {
		return
	}
	if providerForkWriteFirstPrivate(filepath.Join(directory, "settings-mismatch.json"), data) == nil {
		outcome = "available"
	}
}

type providerForkCutRequest struct {
	operation, target, session string
	inherit                    bool
}

type providerForkCutState struct {
	Catalog, State, Receipt, Operation, Phase, Stage string
	Snapshot, SnapshotIdentity                       string
	Journal, JournalIdentity, JournalStage           string
	CountsKnown                                      bool
	NotAttempted, Intent, KnownChild, Verified       int
	Armed                                            bool
}

func providerForkCutReadStatus(err error, opaque string) string {
	if os.IsNotExist(err) {
		return "absent"
	}
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		return "read_unavailable"
	}
	return opaque
}

func providerForkCutEnum(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return "unknown"
}

func (f *managedProviderFork) cutState(expected providerForkCutRequest) string {
	sample := providerForkCutState{Catalog: "not_sampled", State: "not_sampled", Receipt: "unknown", Operation: "unknown", Phase: "unknown", Stage: "unknown", Snapshot: "not_sampled", SnapshotIdentity: "unknown", Journal: "not_sampled", JournalIdentity: "unknown", JournalStage: "unknown", NotAttempted: -1, Intent: -1, KnownChild: -1, Verified: -1}
	finish := func() string {
		f.mu.Lock()
		sample.Armed = f.cutOperation == expected.operation
		f.mu.Unlock()
		data, _ := json.Marshal(sample) // Only fixed categories, booleans/counts.
		return string(data)
	}
	catalog, err := codexproviders.ReadCatalog(filepath.Join(f.smoke.root, "registry", "providers.json"))
	if err != nil {
		sample.Catalog = providerForkCutReadStatus(err, "rejected")
		return finish()
	}
	sample.Catalog = "valid"
	state, err := codexproviders.ReadBindingState(f.state, f.name, f.workspace, f.socket, catalog)
	if err != nil {
		sample.State = providerForkCutReadStatus(err, "rejected")
	} else {
		sample.State, sample.Receipt, sample.Operation = "valid", "absent", "absent"
		if receipt, ok := state.Receipts[expected.operation]; ok {
			sample.Receipt = "mismatch"
			if receipt.Target == expected.target && receipt.Session == expected.session && receipt.Inherit == expected.inherit {
				sample.Receipt = "match"
			}
		}
		if operation := state.Operation; operation != nil {
			sample.Operation = "other"
			if operation.ID == expected.operation {
				sample.Operation = "mismatch"
				if operation.Target == expected.target && operation.Session == expected.session && operation.Inherit == expected.inherit {
					sample.Operation = "exact"
					sample.Phase = providerForkCutEnum(operation.Phase, "waiting", "applying", "applied", "failed", "canceled", "recovery-required")
					sample.Stage = providerForkCutEnum(operation.Stage, "accepted", "waiting-creation", "waiting-package", "draining", "preparing", "forking", "verifying", "committing", "restoring-terminals")
				}
			}
		}
	}
	var source providerForkSnapshot
	path := f.operationPath(expected.operation)
	sourceBytes, err := readProviderForkJSON(path, &source)
	if err != nil {
		sample.Snapshot = providerForkCutReadStatus(err, "rejected")
		return finish()
	}
	if validateProviderForkSnapshot(source, path, catalog) != nil {
		sample.Snapshot = "rejected"
		return finish()
	}
	sample.Snapshot, sample.SnapshotIdentity = "valid", "mismatch"
	operation := source.State.Operation
	if source.OperationID != expected.operation || source.Workspace != f.name || source.Root != f.workspace || source.Socket != f.socket || source.SourcePackage != f.smoke.manifest.PackageRoot || operation == nil || operation.Target != expected.target || operation.Session != expected.session || operation.Inherit != expected.inherit {
		sample.Snapshot = "rejected"
		return finish()
	}
	sample.SnapshotIdentity = "match"
	data, err := managedSmokeRead(path+".journal", 16<<20)
	if err != nil {
		sample.Journal = providerForkCutReadStatus(err, "read_unavailable")
		return finish()
	}
	// The live operation may have advanced. The journal reserves this original
	// source and byte/package proof, not the later live state's revision.
	journal, err := codexproviders.DecodeForkJournal(data, source.State, catalog)
	if err != nil {
		sample.Journal = "rejected"
		return finish()
	}
	sample.JournalIdentity = "mismatch"
	if journal.SourceSnapshotDigest != providerForkDigest(sourceBytes) || journal.SourcePackage != source.SourcePackage {
		sample.Journal = "rejected"
		return finish()
	}
	sample.Journal, sample.JournalIdentity = "valid", "match"
	sample.JournalStage = providerForkCutEnum(journal.Stage, "preparing", "forking", "verifying", "committing", "restoring-terminals")
	sample.CountsKnown = true
	sample.NotAttempted, sample.Intent, sample.KnownChild, sample.Verified = 0, 0, 0, 0
	for _, participant := range journal.Participants {
		switch participant.State {
		case "not-attempted":
			sample.NotAttempted++
		case "intent":
			sample.Intent++
		case "known-child":
			sample.KnownChild++
		case "verified":
			sample.Verified++
		}
	}
	return finish()
}

// Reuse the real transaction fixture's frozen source and durable known child;
// only relocate its artifacts to the managed fixture's existing exact paths.
func managedProviderForkCutFixture(t *testing.T) (*managedProviderFork, providerForkCutRequest, providerForkSnapshot, codexproviders.ForkJournal) {
	t.Helper()
	transaction := newForkProviderFixture(t)
	transaction.childReadFailure = "one-child"
	if err := transaction.run(); err == nil {
		t.Fatal("synthetic dependent read unexpectedly succeeded")
	}
	journal := transaction.journal()
	f := &managedProviderFork{t: t, state: transaction.root, workspace: transaction.root, name: "work", socket: transaction.source.Socket, cut: make(chan codexproviders.ForkParticipant, 1)}
	f.smoke = &managedSmokeHarness{t: t, root: transaction.root, manifest: managedSmokeManifest{PackageRoot: transaction.source.SourcePackage}}
	expected := providerForkCutRequest{operation: transaction.source.OperationID, target: "pool"}
	f.arm(expected.operation)
	catalogPath := filepath.Join(f.smoke.root, "registry", "providers.json")
	if err := os.MkdirAll(filepath.Dir(catalogPath), 0700); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	if err := providerAtomicJSON(catalogPath, transaction.catalog); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	path := f.operationPath(expected.operation)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	source := transaction.source
	source.CatalogDigest, source.State.Operation.CatalogDigest, source.State.Operation.Snapshot = catalog.Digest, catalog.Digest, path
	if err := providerAtomicJSON(path, source); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	sourceBytes, err := readProviderForkJSON(path, new(providerForkSnapshot))
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	journal.CatalogDigest, journal.SourceSnapshotDigest = catalog.Digest, providerForkDigest(sourceBytes)
	if err := writeProviderForkJournal(path+".journal", journal, source, catalog); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	state := transaction.state
	state.Operation.CatalogDigest, state.Operation.Snapshot = catalog.Digest, path
	state.Receipts = map[string]codexproviders.RequestReceipt{expected.operation: {Target: expected.target, CatalogDigest: catalog.Digest}}
	statePath, err := codexproviders.StatePath(f.state, f.name)
	if err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	if err := providerAtomicJSON(statePath, state); err != nil {
		t.Fatal("fixture prerequisite or identity unavailable")
	}
	return f, expected, source, journal
}

func managedProviderForkSettingsFixture(t *testing.T, child ...bool) *managedProviderFork {
	t.Helper()
	f, expected, _, _ := managedProviderForkCutFixture(t)
	frozen, err := os.ReadFile(f.operationPath(expected.operation))
	if err != nil {
		t.Fatal("settings source unavailable")
	}
	f.settingsCutAbsent = f.settingsSinkAbsent(expected)
	if os.Chmod(f.socket, 0600) != nil {
		t.Fatal("replacement endpoint control unavailable")
	}
	epoch, err := session.SocketIdentity(f.socket)
	if err != nil {
		t.Fatal("replacement endpoint identity unavailable")
	}
	f.prepareSettingsEvidence(expected, epoch, frozen)
	if f.settingsSource == nil {
		t.Fatal("validated source evidence binding unavailable")
	}
	p := f.settingsSource.Participants[0]
	key, checkpoint := "approvalPolicy", "before-participants"
	if len(child) > 0 && child[0] {
		key, checkpoint = "collaborationMode", "participant-child-absent"
	}
	value, present := p.Thread.Original[key]
	mismatch := &providerForkSettingsMismatch{Checkpoint: checkpoint, Participant: 0, Role: "lead", Differences: []providerForkSettingsDifference{{Key: key, FrozenPresent: present, CurrentPresent: true, Frozen: value, Current: "private-current-canary"}}}
	retainProviderForkSettingsDiagnostic(f.operationPath(expected.operation), *f.settingsSource, f.settingsDigest, epoch, mismatch)
	if mismatch.evidence != "available" {
		t.Fatal("private evidence writer unavailable")
	}
	return f
}

func TestManagedProviderForkSettingsHandoff(t *testing.T) {
	for _, mode := range []string{"expired_operation", "child_expired_operation", "spent_hard", "stale_epoch", "malformed", "replaced", "existing_destination", "unproved_absence"} {
		t.Run(mode, func(t *testing.T) {
			f := managedProviderForkSettingsFixture(t, mode == "child_expired_operation")
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private evidence directory unavailable")
			}
			t.Setenv("MANAGED_PROVIDER_SETTINGS_EVIDENCE_DIR", directory)
			operation, stopOperation := context.WithCancel(context.Background())
			stopOperation()
			f.smoke.ctx = operation
			hard, stopHard := context.WithTimeout(context.Background(), time.Second)
			defer stopHard()
			f.hard = hard
			original, err := os.ReadFile(f.settingsPath)
			if err != nil {
				t.Fatal("private evidence unavailable")
			}
			var check providerForkSettingsDiagnostic
			if _, err := readProviderForkJSON(f.settingsPath, &check); err != nil {
				t.Fatal("private diagnostic decoding failed")
			}
			if !check.matches(*f.settingsSource, f.settingsDigest, f.settingsEpoch) {
				t.Fatal("private diagnostic binding failed")
			}
			destination := filepath.Join(directory, "settings-mismatch.json")
			switch mode {
			case "spent_hard":
				stopHard()
			case "stale_epoch":
				f.settingsEpoch += "-different"
			case "unproved_absence":
				f.settingsSource = nil
			case "malformed":
				if os.WriteFile(f.settingsPath, []byte("private-malformed-canary"), 0600) != nil {
					t.Fatal("malformed evidence fixture unavailable")
				}
			case "replaced":
				if os.Remove(f.settingsPath) != nil || os.Symlink(filepath.Join(directory, "other"), f.settingsPath) != nil {
					t.Fatal("replacement evidence fixture unavailable")
				}
			case "existing_destination":
				if os.WriteFile(destination, []byte("private-existing-canary"), 0600) != nil {
					t.Fatal("existing destination fixture unavailable")
				}
			}
			f.handoffSettingsEvidence()
			copied, err := os.ReadFile(destination)
			switch mode {
			case "expired_operation", "child_expired_operation":
				info, statErr := os.Stat(destination)
				if err != nil || statErr != nil || !bytes.Equal(original, copied) || info.Mode().Perm() != 0600 {
					t.Fatal("spent operation suppressed exact private handoff under live hard tail")
				}
			case "existing_destination":
				if err != nil || string(copied) != "private-existing-canary" {
					t.Fatal("handoff overwrote or adopted prior evidence")
				}
			default:
				if !os.IsNotExist(err) {
					t.Fatal("unproved evidence was handed off")
				}
			}
		})
	}
}

func TestManagedProviderForkCutState(t *testing.T) {
	f, expected, source, journal := managedProviderForkCutFixture(t)
	statePath, _ := codexproviders.StatePath(f.state, f.name)
	path := f.operationPath(expected.operation)
	baseline := map[string][]byte{}
	for _, name := range []string{statePath, path, path + ".journal", filepath.Join(f.smoke.root, "registry", "providers.json")} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal("fixture prerequisite or identity unavailable")
		}
		baseline[name] = data
	}
	for _, mode := range []string{"known", "waiting", "failed_later_live", "intent", "state_absent", "catalog_rejected", "snapshot_rejected", "snapshot_mismatch", "journal_absent", "journal_unavailable", "journal_rejected", "journal_proof_mismatch", "receipt_mismatch", "operation_other", "unknown_enum", "disarmed"} {
		t.Run(mode, func(t *testing.T) {
			for name, data := range baseline {
				_ = os.RemoveAll(name)
				managedSmokeWrite(t, name, string(data), 0600)
			}
			f.arm(expected.operation)
			f.smoke.manifest.PackageRoot = source.SourcePackage
			var live codexproviders.State
			if err := json.Unmarshal(baseline[statePath], &live); err != nil {
				t.Fatal("fixture prerequisite or identity unavailable")
			}
			currentJournal := journal
			currentJournal.Participants = append([]codexproviders.ForkParticipant(nil), journal.Participants...)
			switch mode {
			case "waiting":
				live.Operation.Phase, live.Operation.Stage = "waiting", "accepted"
			case "failed_later_live":
				live.Operation.Phase, live.BindingRevision = "failed", live.BindingRevision+5
			case "intent":
				currentJournal.Stage = "forking"
				currentJournal.Participants[0].State, currentJournal.Participants[0].ChildThreadID = "intent", ""
			case "snapshot_mismatch":
				f.smoke.manifest.PackageRoot = "/nix/store/private-package-canary"
			case "journal_proof_mismatch":
				currentJournal.SourceSnapshotDigest = strings.Repeat("c", 64)
			case "receipt_mismatch":
				live.Receipts[expected.operation] = codexproviders.RequestReceipt{Target: "openai", CatalogDigest: live.Operation.CatalogDigest}
			case "operation_other":
				live.Operation.ID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			case "unknown_enum":
				live.Operation.Stage = "private-enum-canary"
			case "disarmed":
				f.arm("")
			}
			if err := providerAtomicJSON(statePath, live); err != nil {
				t.Fatal("fixture prerequisite or identity unavailable")
			}
			if err := providerAtomicJSON(path+".journal", currentJournal); err != nil {
				t.Fatal("fixture prerequisite or identity unavailable")
			}
			switch mode {
			case "state_absent":
				_ = os.Remove(statePath)
			case "catalog_rejected":
				managedSmokeWrite(t, filepath.Join(f.smoke.root, "registry", "providers.json"), "private-payload-canary", 0600)
			case "snapshot_rejected":
				managedSmokeWrite(t, path, "private-payload-canary", 0600)
			case "journal_absent":
				_ = os.Remove(path + ".journal")
			case "journal_unavailable":
				_ = os.Remove(path + ".journal")
				if err := os.Mkdir(path+".journal", 0700); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
			case "journal_rejected":
				managedSmokeWrite(t, path+".journal", "private-payload-canary", 0600)
			}
			text := f.cutState(expected)
			for _, private := range []string{f.state, f.socket, expected.operation, source.SourcePackage, "private-package-canary", "private-payload-canary", "private-enum-canary"} {
				if strings.Contains(text, private) {
					t.Fatal("cut-state projection exposed private data")
				}
			}
			var sample providerForkCutState
			if json.Unmarshal([]byte(text), &sample) != nil || sample.Armed != (mode != "disarmed") {
				t.Fatal("cut-state projection lost its typed arm sample")
			}
			unknownCounts := strings.HasPrefix(mode, "journal_") || strings.HasPrefix(mode, "snapshot_") || mode == "catalog_rejected"
			if unknownCounts {
				if sample.CountsKnown || sample.NotAttempted != -1 || sample.Intent != -1 || sample.KnownChild != -1 || sample.Verified != -1 {
					t.Fatal("rejected progress became observed zero or partial counts")
				}
			} else if !sample.CountsKnown || sample.NotAttempted != 1 || mode == "intent" && sample.Intent != 1 || mode != "intent" && sample.KnownChild != 1 {
				t.Fatal("projection did not validate the original frozen journal")
			}
			switch mode {
			case "catalog_rejected":
				if sample.Catalog != "rejected" || sample.State != "not_sampled" {
					t.Fatal("rejected catalog acquired dependent facts")
				}
			case "journal_absent":
				if sample.Journal != "absent" {
					t.Fatal("absent journal lost")
				}
			case "journal_unavailable":
				if sample.Journal != "read_unavailable" {
					t.Fatal("unreadable journal became absence or invalidity")
				}
			case "waiting":
				if sample.Phase != "waiting" || sample.Stage != "accepted" {
					t.Fatal("accepted state not retained")
				}
			case "failed_later_live":
				if sample.Phase != "failed" || sample.Journal != "valid" {
					t.Fatal("later live state replaced frozen journal reservation")
				}
			case "state_absent":
				if sample.State != "absent" || sample.Operation != "unknown" {
					t.Fatal("missing state synthesized a legacy result")
				}
			case "snapshot_mismatch":
				if sample.SnapshotIdentity != "mismatch" {
					t.Fatal("typed package identity mismatch lost")
				}
			case "journal_proof_mismatch":
				if sample.JournalIdentity != "mismatch" {
					t.Fatal("typed snapshot byte proof mismatch lost")
				}
			case "journal_rejected", "snapshot_rejected":
				if sample.JournalIdentity != "unknown" || mode == "snapshot_rejected" && sample.SnapshotIdentity != "unknown" {
					t.Fatal("opaque rejection invented identity mismatch")
				}
			case "receipt_mismatch":
				if sample.Receipt != "mismatch" {
					t.Fatal("request tuple mismatch lost")
				}
			case "operation_other":
				if sample.Operation != "other" || sample.Phase != "unknown" {
					t.Fatal("other operation projected as this request")
				}
			}
		})
	}
}

func TestManagedProviderForkOperationFailure(t *testing.T) {
	if mode := os.Getenv("MANAGED_PROVIDER_UNIT_FIXTURE"); mode != "" {
		switch mode {
		case "canceled_query":
			_, _ = io.Copy(io.Discard, os.Stdin)
		case "unavailable":
			os.Exit(1)
		case "malformed":
			fmt.Print("Result=private-unit-result-canary\n")
		case "terminal":
			fmt.Print("MainPID=0\nControlGroup=\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=2\nExecMainStatus=15\n")
		case "portal":
			pid, err := strconv.Atoi(os.Getenv("MANAGED_PROVIDER_UNIT_PID"))
			if err != nil || pid <= 0 {
				os.Exit(1)
			}
			fmt.Printf("MainPID=%d\nControlGroup=%s\nActiveState=active\nSubState=running\nResult=success\nExecMainCode=0\nExecMainStatus=0\n", pid, os.Getenv("MANAGED_PROVIDER_UNIT_GROUP"))
		default:
			fmt.Print("MainPID=0\nControlGroup=/private-group-canary\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=2\nExecMainStatus=15\n")
		}
		os.Exit(0)
	}
	if mode := os.Getenv("MANAGED_PROVIDER_FAILURE_FIXTURE"); mode != "" {
		f, expected, _, _ := managedProviderForkCutFixture(t)
		if mode == "settings_expired" {
			f = managedProviderForkSettingsFixture(t)
			expected = providerForkCutRequest{operation: f.settingsSource.OperationID, target: f.settingsSource.State.Operation.Target}
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private evidence directory unavailable")
			}
			t.Setenv("MANAGED_PROVIDER_SETTINGS_EVIDENCE_DIR", directory)
			t.Cleanup(func() {
				if _, err := os.Stat(filepath.Join(directory, "settings-mismatch.json")); err != nil {
					t.Error("private handoff missing before cleanup")
				} else {
					t.Log("settings_copy_verified")
				}
			})
		}
		t.Cleanup(func() { t.Log("cleanup_continued") })
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		if mode == "deadline" {
			cancel()
			parent, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Millisecond))
			defer cancel()
		}
		f.smoke.ctx = parent
		hardBudget := 4 * time.Second
		if mode == "active" {
			hardBudget = 10 * time.Second
		}
		if mode == "spent_hard" {
			hardBudget = time.Second
		} else if mode == "canceled_query" {
			hardBudget = 2*time.Second + 60*time.Millisecond
		}
		var stop context.CancelFunc
		f.hard, stop = context.WithTimeout(context.Background(), hardBudget)
		defer stop()
		f.units = map[string]*managedSmokeUnit{"provider": {name: "private-unit-canary"}}
		if mode == "absent_unit" {
			delete(f.units, "provider")
		}
		statePath, _ := codexproviders.StatePath(f.state, f.name)
		data, err := os.ReadFile(statePath)
		var state codexproviders.State
		if err != nil || json.Unmarshal(data, &state) != nil {
			t.Fatal("operation fixture unavailable")
		}
		state.Operation.Phase = "failed"
		if providerAtomicJSON(statePath, state) != nil {
			t.Fatal("operation fixture unavailable")
		}
		if mode == "expired" || mode == "spent_hard" {
			cancel()
		}
		last, waitErr := providerForkOperationWait(parent, func(context.Context) (bool, error) {
			_, ready, err := f.operationState(expected)
			return ready, err
		})
		contextAtReturn := managedSmokeExpired(parent)
		if mode == "settings_expired" {
			cancel()
		}
		if mode == "projection_unavailable" {
			managedSmokeWrite(t, filepath.Join(f.smoke.root, "registry", "providers.json"), "private-failure-canary", 0600)
		}
		query := func(ctx context.Context, args ...string) ([]byte, error) {
			t.Log("query_entered")
			deadline, ok := ctx.Deadline()
			hard, _ := f.hard.Deadline()
			if !ok || deadline.After(hard.Add(-2*time.Second)) || time.Until(deadline) > 6*time.Second || mode == "active" && time.Until(deadline) < 5*time.Second || len(args) != 3 || args[1] != f.units["provider"].name {
				t.Fatal("worker query escaped its exact owner or hard tail")
			}
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkOperationFailure$")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_UNIT_FIXTURE="+mode)
			input, writer, err := os.Pipe()
			if err != nil {
				t.Fatal("query fixture unavailable")
			}
			defer input.Close()
			defer writer.Close()
			command.Stdin = input
			data, err := managedSmokeCommandResult(ctx, command)
			t.Log("query_joined")
			if mode == "canceled_query" && (err == nil || ctx.Err() == nil || command.ProcessState == nil) {
				t.Fatal("worker query cancellation was not joined")
			}
			if mode == "later_cancel" {
				cancel()
			}
			return data, err
		}
		f.operationFailureAt("operation_apply", "result="+managedSmokeContextResult(waitErr)+" refusal="+providerForkOperationRefusal(waitErr), contextAtReturn, last, query, func() {
			t.Log("sampler_entered")
			f.operationSample(expected)
		})
		return
	}
	for _, mode := range []string{"active", "expired", "deadline", "spent_hard", "absent_unit", "unavailable", "malformed", "canceled_query", "projection_unavailable", "later_cancel", "settings_expired", "portal_selected", "portal_other", "portal_unavailable", "portal_raced", "portal_terminal", "portal_malformed", "portal_spent"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkOperationFailure$", "-test.v")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_FAILURE_FIXTURE="+mode)
			if strings.HasPrefix(mode, "portal_") {
				command.Args = []string{os.Args[0], "-test.run=^TestManagedProviderForkPortalReadiness$", "-test.v"}
				command.Env = append(os.Environ(), "MANAGED_PROVIDER_PORTAL_CONTROL="+mode)
			}
			var output managedSmokeOutput
			command.Stdout, command.Stderr = &output, &output
			command.WaitDelay = 2 * time.Second
			err := command.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || ctx.Err() != nil || output.overflow {
				t.Fatal("failure-owner fixture did not return its expected failure")
			}
			text := string(output.data)
			if mode == "settings_expired" {
				first := strings.Index(text, "phase=operation_apply parent=")
				copy := strings.Index(text, "phase=settings_evidence outcome=available")
				if first < 0 || copy <= first || !strings.Contains(text, "settings_copy_verified") || !strings.Contains(text, "cleanup_continued") || strings.Contains(text, "private-current-canary") || strings.Contains(text, "sampler_entered") {
					t.Fatal("original refusal, expired-operation handoff or cleanup ownership changed")
				}
				return
			}
			if strings.HasPrefix(mode, "portal_") {
				first := strings.Index(text, "boundary=return")
				sample := strings.Index(text, "phase=portal_sample startup=")
				if first < 0 || sample <= first || !strings.Contains(text, "cleanup_continued") || !strings.Contains(text, "portal_owner_joined") {
					t.Fatal("portal result did not precede its sample and continued owned cleanup")
				}
				query, joins := strings.Count(text, "portal_query_entered"), strings.Count(text, "portal_query_joined")
				if mode == "portal_spent" {
					if query != 0 || joins != 0 || !strings.Contains(text, "query=not_sampled_deadline") {
						t.Fatal("spent hard tail started portal evidence")
					}
				} else if query != 1 || joins != 1 || strings.Index(text, "portal_query_entered") <= sample {
					t.Fatal("portal sample did not own one joined exact query")
				}
				want := map[string]string{"portal_selected": "image=selected_portal state=running query=available", "portal_other": "image=other_image state=running query=available", "portal_unavailable": "image=unavailable state=running query=unavailable", "portal_raced": "image=raced state=unknown query=raced", "portal_terminal": "image=unavailable state=terminal query=available", "portal_malformed": "image=selected_portal state=running query=malformed"}[mode]
				if want != "" && !strings.Contains(text, want) {
					t.Fatal("portal image/unit sample lost its precise known or unknown category")
				}
				clocks := map[string]map[string]int64{}
				for _, line := range strings.Split(text, "\n") {
					if !strings.Contains(line, "boundary=") || !strings.Contains(line, "startup=restart") {
						continue
					}
					values, boundary := map[string]int64{}, ""
					for _, field := range strings.Fields(line) {
						key, value, _ := strings.Cut(field, "=")
						if key == "boundary" {
							boundary = value
						}
						if number, err := strconv.ParseInt(value, 10, 64); err == nil {
							values[key] = number
						}
					}
					if clocks[boundary] == nil {
						clocks[boundary] = values
					}
				}
				entry, health, returned := clocks["entry"], clocks["health_entry"], clocks["return"]
				if len(entry) == 0 || len(health) == 0 || len(returned) == 0 || entry["remaining_ms"] < health["remaining_ms"] || health["remaining_ms"] < returned["remaining_ms"] || returned["remaining_ms"] < 0 || returned["total_elapsed_ms"] < health["total_elapsed_ms"] || returned["total_elapsed_ms"] < returned["health_elapsed_ms"] || health["health_elapsed_ms"] < 0 {
					t.Fatal("portal boundary clocks renewed or confused their original budget")
				}
				// Both values use the same monotonic clock; allow millisecond rounding.
				arithmetic := entry["remaining_ms"] - returned["remaining_ms"] - (returned["total_elapsed_ms"] - entry["total_elapsed_ms"])
				if arithmetic < -2 || arithmetic > 2 {
					t.Fatal("portal remaining budget and elapsed clock disagree")
				}
				for _, private := range []string{"private-unit-canary", "private-unit-result-canary", "private-group-canary", "pfrdy-"} {
					if strings.Contains(text, private) {
						t.Fatal("portal sample exposed private data")
					}
				}
				return
			}
			reason := strings.Index(text, "phase=operation_apply parent=")
			worker := strings.Index(text, "phase=worker_result sample=entry")
			sample := strings.Index(text, "sampler_entered")
			projection := strings.Index(text, "after_refusal, non_atomic")
			if reason < 0 || worker <= reason || !strings.Contains(text, "cleanup_continued") {
				t.Fatal("original result did not precede evidence and continued cleanup")
			}
			spent := mode == "expired" || mode == "deadline" || mode == "spent_hard"
			if spent {
				category := "canceled"
				if mode == "deadline" {
					category = "deadline_exceeded"
				}
				if !strings.Contains(text, "parent="+category+" result="+category+" refusal=unobserved predicate_sampled=false") {
					t.Fatal("spent-owner result was not retained")
				}
			} else if !strings.Contains(text, "parent=active result=refused refusal=operation_terminal_failed predicate_sampled=true") {
				t.Fatal("original typed result was replaced by later context")
			}
			queries := strings.Count(text, "query_entered")
			joins := strings.Count(text, "query_joined")
			if mode == "spent_hard" || mode == "absent_unit" {
				if queries != 0 || joins != 0 || !strings.Contains(text, "query=not_sampled_") {
					t.Fatal("unavailable hard tail or owner started query work")
				}
			} else if queries != 1 || joins != 1 || strings.Index(text, "query_entered") <= worker {
				t.Fatal("worker sample did not have exactly one joined query")
			}
			if spent || mode == "later_cancel" {
				if sample >= 0 || projection >= 0 || !strings.Contains(text, "operation failure sample: not_sampled_deadline") {
					t.Fatal("expired operational parent entered optional decoding")
				}
			} else if sample <= worker || projection <= sample || joins == 1 && strings.Index(text, "query_joined") >= sample {
				t.Fatal("projection preceded original result or worker query")
			}
			if mode == "active" && (!strings.Contains(text, `"CountsKnown":true`) || !strings.Contains(text, "query=available active=inactive sub=dead result=success code_known=true code=2 status_known=true status=15")) {
				t.Fatal("valid safe sample was lost")
			}
			if mode == "projection_unavailable" && (!strings.Contains(text, `"Catalog":"rejected"`) || !strings.Contains(text, `"CountsKnown":false`)) {
				t.Fatal("unavailable projection became positive evidence")
			}
			wantQuery := map[string]string{"unavailable": "unavailable", "canceled_query": "unavailable", "malformed": "malformed"}[mode]
			if wantQuery != "" && !strings.Contains(text, "query="+wantQuery+" active=unobserved") {
				t.Fatal("worker uncertainty was not retained")
			}
			for _, private := range []string{"private-package-canary", "private-payload-canary", "privatemembercanary", "private-failure-canary", "private-unit-canary", "private-unit-result-canary", "private-group-canary"} {
				if strings.Contains(text, private) {
					t.Fatal("failure owner exposed private data")
				}
			}
		})
	}
}

// Cross the deadline between the completion and admission checks without a
// scheduler race or a real long wait. The actual shared wait still decides.
type providerForkAdmissionBoundaryContext struct {
	context.Context
	checks int
}

func (ctx *providerForkAdmissionBoundaryContext) Deadline() (time.Time, bool) {
	ctx.checks++
	if ctx.checks > 2 {
		return time.Now().Add(-time.Millisecond), true
	}
	return time.Now().Add(time.Second), true
}

func TestManagedProviderForkOperationWait(t *testing.T) {
	t.Run("deadline_ownership", func(t *testing.T) {
		hard, stop := context.WithTimeout(context.Background(), 40*time.Second)
		defer stop()
		operational, cancel, err := providerForkOperationalContext(hard)
		if err != nil {
			t.Fatal("operational deadline unavailable")
		}
		defer cancel()
		hardDeadline, _ := hard.Deadline()
		deadline, _ := operational.Deadline()
		if !deadline.Equal(hardDeadline.Add(-30 * time.Second)) {
			t.Fatal("operational deadline renewed or lost its reporting tail")
		}
		initial, err := providerForkInitialReloadContext(operational)
		if err != nil || initial != operational || time.Until(deadline) <= 6*time.Second {
			t.Fatal("initial reload clipped or replaced its finite operational owner")
		}
		initialAgain, err := providerForkInitialReloadContext(operational)
		if err != nil || initialAgain != initial {
			t.Fatal("initial reload derivation renewed its owner")
		}
		for _, test := range []struct{ script, want string }{
			{"exit 0", ""},
			{"printf private-initial-canary >&2; exit 7", "process=exited exit=7"},
			{"head -c 65537 /dev/zero", "result=overflow"},
		} {
			command := exec.CommandContext(initial, "sh", "-c", test.script)
			_, err := managedSmokeCommandResult(initial, command)
			facts := managedSmokeFailureText(err)
			if (err == nil) != (test.want == "") || !strings.Contains(facts, test.want) || strings.Contains(facts, "private-initial-canary") || command.ProcessState == nil || command.WaitDelay != 2*time.Second {
				t.Fatal("initial reload command lost its joined safe result")
			}
		}
		shortInitial, stopInitial := context.WithTimeout(operational, 50*time.Millisecond)
		defer stopInitial()
		initial, err = providerForkInitialReloadContext(shortInitial)
		if err != nil || initial != shortInitial {
			t.Fatal("short initial owner changed")
		}
		blocked := exec.CommandContext(initial, "sh", "-c", "exec sleep 2")
		_, err = managedSmokeCommandResult(initial, blocked)
		if err == nil || blocked.ProcessState == nil || !strings.Contains(managedSmokeFailureText(err), "context=deadline_exceeded") {
			t.Fatal("initial owner did not cancel and join its command")
		}
		if initial, err := providerForkInitialReloadContext(shortInitial); initial != nil || managedSmokeFailureText(err) != "result=deadline_exceeded" {
			t.Fatal("spent initial owner was admitted")
		}
		notStarted := exec.CommandContext(shortInitial, "sh", "-c", "exit 0")
		_, err = managedSmokeCommandResult(shortInitial, notStarted)
		if err == nil || notStarted.Process != nil || !strings.Contains(managedSmokeFailureText(err), "process=not_started") {
			t.Fatal("spent initial owner launched a child")
		}
		lateOwner, stopLate := context.WithTimeout(operational, 20*time.Millisecond)
		defer stopLate()
		if _, err := providerForkInitialReloadContext(lateOwner); err != nil {
			t.Fatal("late-result control owner unavailable")
		}
		// Deliberately omit CommandContext only here: a real zero-exit child
		// finishes after its owner so the shared return check must reject it.
		late := exec.Command("sh", "-c", "exec sleep 0.04")
		_, err = managedSmokeCommandResult(lateOwner, late)
		if err == nil || late.ProcessState == nil || !late.ProcessState.Success() || !strings.Contains(managedSmokeFailureText(err), "cutoff=deadline_exceeded") {
			t.Fatal("completed late initial result was admitted")
		}
		for _, authority := range []context.Context{nil, context.Background()} {
			if initial, err := providerForkInitialReloadContext(authority); initial != nil || managedSmokeFailureText(err) != "result=operational_deadline_unavailable" {
				t.Fatal("missing initial owner became unbounded")
			}
		}
		reload, cancelReload, err := providerForkFinalReloadContext(hard)
		if err != nil {
			t.Fatal("final reload owner unavailable")
		}
		defer cancelReload()
		reloadDeadline, _ := reload.Deadline()
		if !reloadDeadline.Equal(hardDeadline.Add(-2 * time.Second)) {
			t.Fatal("final reload lost its absolute join reserve")
		}
		cancel()
		if initial, err := providerForkInitialReloadContext(operational); initial != nil || managedSmokeFailureText(err) != "result=canceled" {
			t.Fatal("canceled initial owner was renewed")
		}
		if hard.Err() != nil || reload.Err() != nil {
			t.Fatal("operational cancellation spent the hard reporting parent")
		}
		repeated, cancelRepeated, err := providerForkFinalReloadContext(hard)
		if err != nil {
			t.Fatal("repeated final reload owner unavailable")
		}
		defer cancelRepeated()
		repeatedDeadline, _ := repeated.Deadline()
		if !repeatedDeadline.Equal(reloadDeadline) {
			t.Fatal("final reload derivation renewed its owner")
		}
		stop()
		if !errors.Is(reload.Err(), context.Canceled) || !errors.Is(repeated.Err(), context.Canceled) {
			t.Fatal("hard cancellation did not reach final reload")
		}
		short, stopShort := context.WithTimeout(context.Background(), time.Millisecond)
		defer stopShort()
		if _, _, err := providerForkOperationalContext(short); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("spent operational allocation admitted setup")
		}
		if _, _, err := providerForkOperationalContext(context.Background()); err == nil {
			t.Fatal("missing test deadline became unbounded")
		}
		for _, authority := range []context.Context{nil, context.Background()} {
			reload, cancelReload, err := providerForkFinalReloadContext(authority)
			if cancelReload != nil {
				cancelReload()
			}
			if reload != nil || managedSmokeFailureText(err) != "hard_deadline_unavailable" {
				t.Fatal("missing final reload authority became runnable")
			}
		}
		shortHard, cancelShortHard := context.WithTimeout(context.Background(), time.Second)
		defer cancelShortHard()
		expired, cancelExpired, err := providerForkFinalReloadContext(shortHard)
		if err != nil {
			t.Fatal("spent final reload cutoff was not passed to command accounting")
		}
		defer cancelExpired()
		command := exec.CommandContext(expired, "/bin/sh", "-c", "exit 0")
		_, err = managedSmokeCommandResult(expired, command)
		facts := managedSmokeFailureText(err)
		if err == nil || command.Process != nil || !strings.Contains(facts, "context=deadline_exceeded") || !strings.Contains(facts, "process=not_started") {
			t.Fatal("spent final reload allocation started a child or lost safe facts")
		}
	})
	for _, mode := range []string{"late_ready", "masked_terminal", "admission_boundary"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			var parent context.Context = ctx
			if mode == "admission_boundary" {
				parent = &providerForkAdmissionBoundaryContext{Context: context.Background()}
			}
			last, err := providerForkOperationWait(parent, func(ctx context.Context) (bool, error) {
				if mode == "admission_boundary" {
					return true, nil
				}
				<-ctx.Done()
				if mode == "masked_terminal" {
					return false, providerForkOperationError("operation_terminal_failed")
				}
				return true, nil
			})
			if !errors.Is(err, context.DeadlineExceeded) || !last.sampled {
				t.Fatal("expiry lost precedence over actual completed predicate")
			}
			want := map[string]string{"late_ready": "predicate=late_ready_refused", "masked_terminal": "predicate_refusal=operation_terminal_failed", "admission_boundary": "predicate=admission_boundary_expired"}[mode]
			if !strings.Contains(last.text(), want) || mode == "admission_boundary" && last.context != nil {
				t.Fatal("completed sample was confused with wait admission result")
			}
		})
	}

	f, expected, _, journal := managedProviderForkCutFixture(t)
	statePath, _ := codexproviders.StatePath(f.state, f.name)
	original, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal("operation fixture unavailable")
	}
	for _, mode := range []string{"terminal", "unknown", "spent_parent", "actual_cut", "applied_without_cut", "receipt_mismatch"} {
		t.Run(mode, func(t *testing.T) {
			var state codexproviders.State
			if json.Unmarshal(original, &state) != nil {
				t.Fatal("operation fixture invalid")
			}
			f.cut = make(chan codexproviders.ForkParticipant, 1)
			switch mode {
			case "terminal":
				state.Operation.Phase = "failed"
			case "applied_without_cut":
				state.Operation.Phase, state.Operation.Stage = "applied", "restoring-terminals"
			case "receipt_mismatch":
				receipt := state.Receipts[expected.operation]
				receipt.Target = "openai"
				state.Receipts[expected.operation] = receipt
			}
			if providerAtomicJSON(statePath, state) != nil {
				t.Fatal("operation fixture write failed")
			}
			if mode == "unknown" {
				_ = os.Remove(statePath)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			if mode == "actual_cut" || mode == "spent_parent" {
				f.cut <- journal.Participants[0]
			}
			if mode == "spent_parent" {
				cancel()
			}
			known, last, err := f.waitCutResult(ctx, expected)
			if last.sampled != (mode != "spent_parent") {
				t.Fatal("actual predicate sampling boundary changed")
			}
			switch mode {
			case "actual_cut":
				if err != nil || known.ChildThreadID != journal.Participants[0].ChildThreadID || len(f.cut) != 0 {
					t.Fatal("wait replaced the actual cut channel with sampled progress")
				}
			case "spent_parent":
				if !errors.Is(err, context.Canceled) || len(f.cut) != 1 {
					t.Fatal("spent scenario consumed a cut")
				}
			case "unknown":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("missing evidence became terminal/readiness")
				}
			default:
				want := map[string]string{"terminal": "operation_terminal_failed", "applied_without_cut": "applied_without_cut", "receipt_mismatch": "receipt_identity_mismatch"}[mode]
				if providerForkOperationRefusal(err) != want {
					t.Fatal("validated operation refusal was not prompt and typed")
				}
			}
			if err != nil && strings.Contains(err.Error(), expected.operation) {
				t.Fatal("operation refusal exposed identity")
			}
		})
	}
}

// Use the same start/health and mutation owners as the managed constructor and
// restart. Each synthetic process owns its listener and is joined before rebind.
func TestManagedProviderForkPortalReadiness(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pfrdy-")
	if err != nil {
		t.Fatal("portal fixture unavailable")
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	control := os.Getenv("MANAGED_PROVIDER_PORTAL_CONTROL")
	if control != "" {
		t.Cleanup(func() { t.Log("cleanup_continued") })
	}
	if os.Mkdir(filepath.Join(root, "bin"), 0700) != nil || os.Symlink(os.Args[0], filepath.Join(root, "bin", "workspace-portal")) != nil {
		t.Fatal("selected synthetic process image unavailable")
	}
	socket := filepath.Join(root, "portal.sock")
	f := &managedProviderFork{t: t, portal: socket, smoke: &managedSmokeHarness{t: t}, units: map[string]*managedSmokeUnit{}}
	f.smoke.manifest.PackageRoot = root
	body := map[string]any{"operationId": "f06a5b6c-892e-4de4-a7a8-321c94b96dd1"}
	posts := func(record string) int {
		data, err := os.ReadFile(record + ".posts")
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal("portal POST receipt unavailable")
		}
		return bytes.Count(data, []byte("post\n"))
	}
	// A spent parent must not launch another generation.
	spent, stop := context.WithCancel(context.Background())
	stop()
	f.smoke.ctx = spent
	started, probed := false, false
	if f.startPortalWith("initial", func() { started = true }, func(context.Context) (int, error) { probed = true; return 200, nil }, providerForkSystemctl) == nil || started || probed {
		t.Fatal("spent parent launched a portal")
	}
	if f.smoke.healthWith(spent, 0, "naming_health", func(context.Context) (int, error) { probed = true; return 200, nil }) == nil || probed {
		t.Fatal("spent naming parent entered a health probe")
	}
	var priorEpoch string
	modes := []string{"initial", "restart_lost", "naming", "naming_late", "owner_changed", "owner_unavailable", "canceled_wait", "late_health", "refused"}
	if control != "" {
		modes = []string{control}
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			f.t = t
			// Inspect, never sleep through, a deadline longer than the removed
			// startup4/5s child so a shortened loop fails the actual probe seam.
			parent, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f.smoke.ctx = parent
			hardBudget := 4 * time.Second
			if mode == "portal_spent" {
				hardBudget = time.Second
			}
			var stopHard context.CancelFunc
			f.hard, stopHard = context.WithTimeout(context.Background(), hardBudget)
			defer stopHard()
			f.portalUnaccounted = false
			record, gate := filepath.Join(root, mode), filepath.Join(root, mode+".gate")
			var command *exec.Cmd
			var done chan error
			joined := false
			join := func() {
				if command == nil || joined {
					return
				}
				_ = os.WriteFile(record+".stop", nil, 0600)
				select {
				case err := <-done:
					if err != nil {
						t.Error("synthetic portal did not exit normally")
					}
				case <-time.After(time.Second):
					_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
					<-done
					t.Error("synthetic portal required forced cleanup")
				}
				joined = true
				t.Log("portal_owner_joined")
			}
			defer join()
			probe := func(ctx context.Context) (int, error) {
				deadline, _ := ctx.Deadline()
				original, _ := parent.Deadline()
				if !deadline.Equal(original) {
					t.Fatal("startup health shortened or renewed its original parent")
				}
				status, _, err := f.smoke.httpWith(ctx, socket, "GET", "/healthz", nil, func(request context.Context) {
					bounded, ok := request.Deadline()
					if !ok || !bounded.Before(original) || time.Until(bounded) > 2*time.Second {
						t.Fatal("actual HTTP probe lost its separate two-second bound")
					}
				})
				if (mode == "late_health" || mode == "naming_late" || control != "") && err == nil && status == http.StatusOK {
					if mode == "portal_terminal" {
						join()
					}
					cancel() // Actual200 cannot authorize admission after expiry.
				}
				return status, err
			}
			var gateDone chan struct{}
			start := func() {
				image := os.Args[0]
				if mode == "portal_other" {
					image = filepath.Join(root, "other-image")
					input, openErr := os.Open(os.Args[0])
					output, createErr := os.OpenFile(image, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0700)
					if openErr != nil || createErr != nil {
						t.Fatal("second synthetic image unavailable")
					}
					_, copyErr := io.Copy(output, input)
					closeInput, closeOutput := input.Close(), output.Close()
					if copyErr != nil || closeInput != nil || closeOutput != nil {
						t.Fatal("second synthetic image incomplete")
					}
				}
				if mode == "portal_unavailable" {
					if os.Remove(filepath.Join(root, "bin", "workspace-portal")) != nil {
						t.Fatal("partial image fixture unavailable")
					}
				}
				command = exec.Command(image, "-test.run=^TestManagedProviderForkCLIChildFixture$")
				lost, refused := "0", "0"
				if mode == "restart_lost" {
					lost = "1"
				}
				if mode == "refused" {
					refused = "1"
				}
				command.Env = append(os.Environ(), "MANAGED_PROVIDER_CLI_FIXTURE=portal_process", "MANAGED_PROVIDER_CLI_RECORD="+record, "MANAGED_PROVIDER_PORTAL_GATE="+gate, "MANAGED_PROVIDER_PORTAL_SOCKET="+socket, "MANAGED_PROVIDER_PORTAL_LOST="+lost, "MANAGED_PROVIDER_PORTAL_REFUSE="+refused)
				command.Stdout, command.Stderr = io.Discard, io.Discard
				command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if command.Start() != nil {
					t.Fatal("synthetic portal process unavailable")
				}
				done = make(chan error, 1)
				go func() { done <- command.Wait() }()
				namingTestWait(t, record)
				main, ok := managedSmokeProcessAt(command.Process.Pid)
				if !ok {
					t.Fatal("synthetic portal lifetime unavailable")
				}
				f.units["portal"] = &managedSmokeUnit{main: main, group: main.group}
				if control != "" {
					f.units["portal"].name = "private-unit-canary"
				}
				switch mode {
				case "owner_changed":
					f.units["portal"].main.start = "0"
				case "owner_unavailable":
					f.units["portal"].main.pid = -1
				case "canceled_wait":
					cancel()
				default:
					gateDone = make(chan struct{})
					go func() {
						defer close(gateDone)
						time.Sleep(25 * time.Millisecond)
						if posts(record) != 0 {
							t.Error("POST reached the portal before health admission")
						}
						if os.WriteFile(gate, nil, 0600) != nil {
							t.Error("portal readiness gate unavailable")
						}
					}()
				}
			}
			query := func(ctx context.Context, args ...string) ([]byte, error) {
				t.Log("portal_query_entered")
				deadline, ok := ctx.Deadline()
				hard, _ := f.hard.Deadline()
				if !ok || deadline.After(hard.Add(-2*time.Second)) || time.Until(deadline) > 6*time.Second || len(args) != 3 || args[1] != f.units["portal"].name {
					t.Fatal("portal query escaped its hard tail or exact unit")
				}
				if mode == "portal_raced" {
					join()
				}
				unitMode := "portal"
				switch mode {
				case "portal_malformed":
					unitMode = "malformed"
				case "portal_unavailable":
					unitMode = "unavailable"
				case "portal_terminal":
					unitMode = "terminal"
				}
				unit := f.units["portal"]
				command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkOperationFailure$")
				command.Env = append(os.Environ(), "MANAGED_PROVIDER_UNIT_FIXTURE="+unitMode, "MANAGED_PROVIDER_UNIT_PID="+strconv.Itoa(unit.main.pid), "MANAGED_PROVIDER_UNIT_GROUP="+unit.main.group)
				data, err := managedSmokeCommandResult(ctx, command)
				t.Log("portal_query_joined")
				return data, err
			}
			var err error
			if mode == "naming" || mode == "naming_late" {
				start()
				err = f.smoke.healthWith(parent, 0, "naming_health", probe)
			} else {
				phase := "restart"
				if mode == "initial" {
					phase = "initial"
				}
				err = f.startPortalWith(phase, start, probe, query)
			}
			if gateDone != nil {
				<-gateDone
			}
			rejected := mode == "owner_changed" || mode == "owner_unavailable" || mode == "canceled_wait" || mode == "late_health" || mode == "naming_late" || control != ""
			if rejected {
				if err == nil || posts(record) != 0 {
					t.Fatal("unproved portal owner admitted mutation")
				}
				if (mode == "owner_changed" || mode == "owner_unavailable") && !f.portalUnaccounted {
					t.Fatal("unknown portal lifetime became accounted")
				}
				if mode == "late_health" && (!strings.Contains(managedSmokeFailureText(err), "result=canceled parent=canceled") || !strings.Contains(managedSmokeFailureText(err), "status_known=true status=200 result=success")) {
					t.Fatal("late actual health was admitted or confused with wait result")
				}
				if mode == "naming_late" && (!strings.Contains(managedSmokeFailureText(err), "result=canceled parent=canceled") || !strings.Contains(managedSmokeFailureText(err), "status=200 result=success")) {
					t.Fatal("late naming health was admitted or confused with wait result")
				}
				if strings.Contains(managedSmokeFailureText(err), root) {
					t.Fatal("portal refusal exposed private location")
				}
				if control != "" {
					t.Fatal(managedSmokeFailureText(err)) // Actual failure owner/unwind.
				}
				return
			}
			if err != nil {
				t.Fatal(managedSmokeFailureText(err))
			}
			if _, err := os.Stat(record + ".health"); err != nil {
				t.Fatal("common start helper skipped actual health admission")
			}
			epoch, err := session.SocketIdentity(socket)
			if err != nil || epoch == priorEpoch {
				t.Fatal("portal rebind did not establish a new endpoint epoch")
			}
			priorEpoch = epoch
			err = f.requestResult(parent, "/api/codex-providers/recover", body)
			switch mode {
			case "restart_lost":
				if err == nil || !strings.Contains(managedSmokeFailureText(err), "http=eof") || !strings.Contains(managedSmokeFailureText(err), "status_known=false") {
					t.Fatal("lost response did not remain uncertain")
				}
			case "refused":
				if err == nil || !strings.Contains(managedSmokeFailureText(err), "status_known=true status=409") {
					t.Fatal("server refusal lost observed status")
				}
			default:
				if err != nil {
					t.Fatal(managedSmokeFailureText(err))
				}
			}
			if posts(record) != 1 {
				t.Fatal("recovery POST was missing or retried")
			}
			if err != nil && strings.Contains(managedSmokeFailureText(err), root) {
				t.Fatal("transport refusal exposed private location")
			}
			join()
			if _, err := os.Lstat(socket); !os.IsNotExist(err) {
				t.Fatal("joined portal retained its socket before rebind")
			}
		})
	}
}

func TestManagedProviderForkHTTPFailure(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pfhttp-")
	if err != nil {
		t.Fatal("HTTP fixture unavailable")
	}
	defer os.RemoveAll(root)
	f := &managedProviderFork{portal: filepath.Join(root, "missing.sock")}
	body := map[string]any{"operationId": "f06a5b6c-892e-4de4-a7a8-321c94b96dd1"}
	parent, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := f.requestResult(parent, "/api/codex-providers/recover", body); err == nil || !strings.Contains(managedSmokeFailureText(err), "http=dial_absent operation=dial") {
		t.Fatal("actual missing endpoint lost typed dial refusal")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: f.portal, Net: "unix"})
	if err != nil {
		t.Fatal("refused endpoint unavailable")
	}
	listener.SetUnlinkOnClose(false)
	_ = listener.Close()
	if err := f.requestResult(parent, "/api/codex-providers/recover", body); err == nil || !strings.Contains(managedSmokeFailureText(err), "http=dial_refused operation=dial") {
		t.Fatal("actual stopped endpoint lost typed dial refusal")
	}
	wrapped := fmt.Errorf("private-transport-canary: %w", &net.OpError{Op: "write", Net: "unix", Err: syscall.ECONNRESET})
	message := managedSmokeFailureText(managedSmokeHTTPFailure(nil, wrapped, 202))
	if !strings.Contains(message, "http=reset operation=write") || !strings.Contains(message, "status_known=true status=202") || strings.Contains(message, "private-transport-canary") {
		t.Fatal("wrapped transport facts lost status or exposed raw error")
	}
}

// Exercise the fixture's actual alias/rename/proxy/cleanup helpers twice. The
// synthetic native owns a protected socket; it never runs the selected binary.
func TestManagedProviderForkEndpointLifecycle(t *testing.T) {
	f, expected, _, journal := managedProviderForkCutFixture(t)
	root, err := os.MkdirTemp("/tmp", "pfe-")
	if err != nil {
		t.Fatal("endpoint fixture unavailable")
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	f.socket, f.upstream = filepath.Join(root, "public.sock"), filepath.Join(root, "holder.sock")
	f.smoke.ordinarySocket = f.socket
	f.smoke.beforeNativeRequest = f.observe
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	f.smoke.ctx = ctx
	t.Cleanup(func() {
		if err := f.stopProxy(); err != nil {
			t.Error(managedSmokeFailureText(err))
		}
	})
	var previousEpoch string
	for epoch := 0; epoch < 2; epoch++ {
		if err := f.prepareNativeEndpoints("initial"); err != nil {
			t.Fatal(managedSmokeFailureText(err))
		}
		physical := filepath.Join(root, fmt.Sprintf("protected-%d.sock", epoch))
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: physical, Net: "unix"})
		if err != nil {
			t.Fatal("synthetic native listener unavailable")
		}
		nativeCtx, stopNative := context.WithCancel(ctx)
		var handlers sync.WaitGroup
		forwarded := make(chan struct{}, 4)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlers.Add(1)
			defer handlers.Done()
			connection, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer connection.CloseNow()
			for {
				kind, data, err := connection.Read(nativeCtx)
				if err != nil {
					return
				}
				select {
				case forwarded <- struct{}{}:
				case <-nativeCtx.Done():
					return
				}
				if connection.Write(nativeCtx, kind, data) != nil {
					return
				}
			}
		})}
		serveDone := make(chan struct{})
		go func() { defer close(serveDone); _ = server.Serve(listener) }()
		var once sync.Once
		joinNative := func() { once.Do(func() { stopNative(); _ = server.Close(); <-serveDone; handlers.Wait() }) }
		t.Cleanup(joinNative)
		if os.Symlink(physical, f.socket) != nil {
			t.Fatal("native alias fixture unavailable")
		}
		resolved, statErr := os.Stat(f.socket)
		advertised, lstatErr := os.Lstat(f.socket)
		if statErr != nil || lstatErr != nil || resolved.Mode()&os.ModeSocket == 0 || advertised.Mode()&os.ModeSymlink == 0 {
			t.Fatal("native alias/socket distinction lost")
		}
		f.nativeJoined = false
		if err := f.holdNativeEndpoint(); err != nil {
			t.Fatal(managedSmokeFailureText(err))
		}
		moved, err := os.Lstat(f.upstream)
		if err != nil || !os.SameFile(advertised, moved) || f.nativeEntry.verify(f.upstream, "native_holder") != nil {
			t.Fatal("rename changed the captured directory entry")
		}
		f.smoke.startProxy(f.upstream)
		currentEpoch, err := session.SocketIdentity(f.socket)
		if err != nil || currentEpoch == previousEpoch {
			t.Fatal("new proxy endpoint epoch not established")
		}
		previousEpoch = currentEpoch
		transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", f.socket)
		}}
		t.Cleanup(transport.CloseIdleConnections)
		client, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
		if err != nil {
			t.Fatal("endpoint proxy dial failed")
		}
		t.Cleanup(func() { _ = client.CloseNow() })
		raw := []byte(`{"id":1,"method":"config/read"}`)
		if client.Write(ctx, websocket.MessageText, raw) != nil {
			t.Fatal("endpoint frame write failed")
		}
		if _, reply, err := client.Read(ctx); err != nil || !bytes.Equal(reply, raw) {
			t.Fatal("renamed alias did not forward actual traffic")
		}
		select {
		case <-forwarded:
		case <-ctx.Done():
			t.Fatal("native forwarding unobserved")
		}
		f.arm(expected.operation)
		raw, _ = json.Marshal(map[string]any{"id": 2, "method": "thread/read", "params": map[string]any{"threadId": journal.Participants[0].ChildThreadID, "excludeTurns": true}})
		if client.Write(ctx, websocket.MessageText, raw) != nil {
			t.Fatal("cut frame write failed")
		}
		select {
		case known := <-f.cut:
			if known.ChildThreadID != journal.Participants[0].ChildThreadID {
				t.Fatal("wrong actual cut")
			}
		case <-ctx.Done():
			t.Fatal("actual cut missing")
		}
		select {
		case <-forwarded:
			t.Fatal("held cut forwarded before cancellation")
		default:
		}
		if err := f.stopProxy(); err != nil {
			t.Fatal(managedSmokeFailureText(err))
		}
		if _, _, err := client.Read(ctx); err == nil {
			t.Fatal("held client did not join proxy cancellation")
		}
		if managedSmokeEndpointAbsent(f.socket, "public") != nil {
			t.Fatal("captured proxy entry survived closure")
		}
		target, err := os.Stat(physical)
		if err != nil || target.Mode()&os.ModeSocket == 0 {
			t.Fatal("proxy cleanup removed protected native socket")
		}
		if err := f.prepareNativeEndpoints("restart"); err == nil {
			t.Fatal("restart removed an entry before native join")
		}
		if f.nativeEntry.verify(f.upstream, "native_holder") != nil {
			t.Fatal("premature restart altered the native alias")
		}
		joinNative()
		f.nativeJoined = true // Independent synthetic owner/handler join, not absence.
		if _, err := os.Stat(f.upstream); !os.IsNotExist(err) {
			t.Fatal("native closure did not leave a dangling moved alias")
		}
		if f.nativeEntry.verify(f.upstream, "native_holder") != nil {
			t.Fatal("dangling alias lost its captured identity")
		}
		if err := f.prepareNativeEndpoints("restart"); err != nil {
			t.Fatal(managedSmokeFailureText(err))
		}
		if managedSmokeEndpointAbsent(f.upstream, "native_holder") != nil {
			t.Fatal("captured holder entry not removed")
		}
	}
}

func TestManagedProviderForkEndpointRefusal(t *testing.T) {
	for _, mode := range []string{"initial_file", "initial_alias", "replaced_socket", "replaced_alias", "unproved", "unreadable", "absent", "direct_socket", "proxy_partial", "proxy_replaced"} {
		t.Run(mode, func(t *testing.T) {
			root, err := os.MkdirTemp("/tmp", "pfr-")
			if err != nil {
				t.Fatal("endpoint refusal fixture unavailable")
			}
			defer os.RemoveAll(root)
			public, holder, target := filepath.Join(root, "public"), filepath.Join(root, "holder"), filepath.Join(root, "target")
			f := &managedProviderFork{t: t, socket: public, upstream: holder, smoke: &managedSmokeHarness{t: t, ordinarySocket: public}}
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: target, Net: "unix"})
			if err != nil {
				t.Fatal("target fixture unavailable")
			}
			defer listener.Close()
			if strings.HasPrefix(mode, "proxy_") {
				proxy, err := net.ListenUnix("unix", &net.UnixAddr{Name: public, Net: "unix"})
				if err != nil {
					t.Fatal("proxy fixture unavailable")
				}
				proxy.SetUnlinkOnClose(false)
				defer proxy.Close()
				if mode == "proxy_replaced" {
					if err := f.smoke.ownProxy(proxy); err != nil {
						t.Fatal(managedSmokeFailureText(err))
					}
				}
				if os.Remove(public) != nil || os.WriteFile(public, []byte("private-replacement"), 0600) != nil {
					t.Fatal("proxy replacement unavailable")
				}
				if mode == "proxy_partial" {
					if err := f.smoke.ownProxy(proxy); err == nil {
						t.Fatal("partial proxy adopted non-socket")
					}
				}
				if err := f.stopProxy(); err == nil {
					t.Fatal("unproved proxy cleanup became accounted")
				}
				if data, err := os.ReadFile(public); err != nil || string(data) != "private-replacement" {
					t.Fatal("proxy close deleted an unproved/replaced entry")
				}
				if err := f.stopProxy(); err == nil {
					t.Fatal("endpoint uncertainty was lost by repeated cleanup")
				}
				return
			}
			if mode == "initial_file" {
				if os.WriteFile(public, []byte("private-replacement"), 0600) != nil {
					t.Fatal("file fixture unavailable")
				}
			} else {
				if os.Symlink(target, public) != nil {
					t.Fatal("alias fixture unavailable")
				}
			}
			if strings.HasPrefix(mode, "initial_") {
				if err := f.prepareNativeEndpoints("initial"); err == nil {
					t.Fatal("initial preflight adopted a preexisting entry")
				}
				if _, err := os.Lstat(public); err != nil {
					t.Fatal("initial refusal deleted existing entry")
				}
				return
			}
			if mode == "direct_socket" {
				if os.Remove(public) != nil {
					t.Fatal("alias removal failed")
				}
				direct, err := net.ListenUnix("unix", &net.UnixAddr{Name: public, Net: "unix"})
				if err != nil {
					t.Fatal("direct socket fixture unavailable")
				}
				direct.SetUnlinkOnClose(false)
				defer direct.Close()
			}
			if err := f.holdNativeEndpoint(); err != nil {
				t.Fatal(managedSmokeFailureText(err))
			}
			f.nativeJoined = true
			switch mode {
			case "replaced_socket":
				if os.Remove(holder) != nil {
					t.Fatal("holder fixture unavailable")
				}
				replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: holder, Net: "unix"})
				if err != nil {
					t.Fatal("replacement socket unavailable")
				}
				replacement.SetUnlinkOnClose(false)
				defer replacement.Close()
			case "replaced_alias":
				if os.Remove(holder) != nil || os.Symlink(public, holder) != nil {
					t.Fatal("replacement alias unavailable")
				}
			case "unproved":
				f.nativeEntry.info = nil
			case "unreadable":
				if os.WriteFile(public, []byte("private-replacement"), 0600) != nil {
					t.Fatal("unreadable fixture unavailable")
				}
				f.nativeEntryPath = filepath.Join(public, "not-directory")
			case "absent":
				if os.Remove(holder) != nil {
					t.Fatal("absent holder fixture unavailable")
				}
			}
			err = f.prepareNativeEndpoints("restart")
			if mode == "absent" || mode == "direct_socket" {
				if err != nil {
					t.Fatal(managedSmokeFailureText(err))
				}
			} else {
				if err == nil {
					t.Fatal("restart adopted a replaced or unproved entry")
				}
				if _, err := os.Lstat(holder); err != nil {
					t.Fatal("refusal deleted retained holder")
				}
				message := managedSmokeFailureText(err)
				if !strings.Contains(message, "endpoint=") || !strings.Contains(message, "type=") || !strings.Contains(message, "proof=") || strings.Contains(message, root) || strings.Contains(message, "private-replacement") {
					t.Fatal("endpoint refusal lost fixed private categories")
				}
			}
			if _, err := os.Stat(target); err != nil {
				t.Fatal("endpoint cleanup removed protected target")
			}
		})
	}
}

func TestManagedProviderForkObserveProxy(t *testing.T) {
	f, expected, _, journal := managedProviderForkCutFixture(t)
	for _, mode := range []string{"missing", "unavailable", "intent", "unmatched", "known", "malformed_request", "malformed_journal"} {
		t.Run(mode, func(t *testing.T) {
			path := f.operationPath(expected.operation) + ".journal"
			_ = os.RemoveAll(path)
			current := journal
			current.Participants = append([]codexproviders.ForkParticipant(nil), journal.Participants...)
			if mode == "intent" {
				current.Stage = "forking"
				current.Participants[0].State, current.Participants[0].ChildThreadID = "intent", ""
			}
			if mode != "missing" {
				if err := providerAtomicJSON(path, current); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
			}
			if mode == "unavailable" {
				_ = os.Remove(path)
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
			} else if mode == "malformed_journal" {
				managedSmokeWrite(t, path, "{", 0600)
			}
			f.arm(expected.operation)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			forwarded, connected, joined := make(chan struct{}, 4), make(chan struct{}, 4), make(chan struct{}, 4)
			upstream := threadCommandAppServer(t, func(connection *websocket.Conn) error {
				connected <- struct{}{}
				defer func() { _ = connection.CloseNow(); joined <- struct{}{} }()
				for {
					kind, raw, err := connection.Read(ctx)
					if err != nil {
						return nil
					}
					forwarded <- struct{}{}
					if err := connection.Write(ctx, kind, raw); err != nil {
						return nil
					}
				}
			})
			directory, err := os.MkdirTemp("/tmp", "pfc-")
			if err != nil {
				t.Fatal("fixture prerequisite or identity unavailable")
			}
			t.Cleanup(func() { _ = os.RemoveAll(directory) })
			f.smoke.ordinarySocket = filepath.Join(directory, "proxy.sock")
			f.smoke.beforeNativeRequest = f.observe
			f.smoke.startProxy(upstream)
			var clients []*websocket.Conn
			t.Cleanup(func() {
				for _, client := range clients {
					_ = client.CloseNow()
				}
				if err := f.stopProxy(); err != nil {
					t.Error(managedSmokeFailureText(err))
				}
				for range clients {
					select {
					case <-connected:
					case <-time.After(time.Second):
						t.Error("synthetic upstream did not start")
					}
					select {
					case <-joined:
					case <-time.After(time.Second):
						t.Error("synthetic upstream did not join")
					}
				}
			})
			dial := func() *websocket.Conn {
				t.Helper()
				transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", f.smoke.ordinarySocket)
				}}
				t.Cleanup(transport.CloseIdleConnections)
				client, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
				if err != nil {
					t.Fatal("synthetic proxy connection failed")
				}
				clients = append(clients, client)
				return client
			}
			child := journal.Participants[0].ChildThreadID
			if mode == "unmatched" {
				child = "unmatched-child"
			}
			raw, _ := json.Marshal(map[string]any{"id": 1, "method": "thread/read", "params": map[string]any{"threadId": child, "excludeTurns": true}})
			if mode == "malformed_request" {
				raw = []byte("{")
				if f.observe(ctx, raw) == nil {
					t.Fatal("malformed request changed observer behavior")
				}
			}
			client := dial()
			if err := client.Write(ctx, websocket.MessageText, raw); err != nil {
				t.Fatal("synthetic frame write failed")
			}
			if mode == "known" {
				select {
				case participant := <-f.cut:
					if participant.State != "known-child" || participant.ChildThreadID != child {
						t.Fatal("cut did not retain exact durable participant")
					}
				case <-ctx.Done():
					t.Fatal("actual observer never delivered the cut")
				}
				select {
				case <-forwarded:
					t.Fatal("known-child request forwarded before cut cancellation")
				default:
				}
				// The held connection is blocked; another connection proves the
				// now-disarmed hook forwards without sending a duplicate cut.
				second := dial()
				if err := second.Write(ctx, websocket.MessageText, raw); err != nil {
					t.Fatal("fixture prerequisite or identity unavailable")
				}
				if _, reply, err := second.Read(ctx); err != nil || !bytes.Equal(reply, raw) {
					t.Fatal("disarmed request did not forward")
				}
				<-forwarded
				select {
				case <-f.cut:
					t.Fatal("disarmed hook sent another cut")
				default:
				}
				f.smoke.proxyStop()
				if _, _, err := client.Read(ctx); err == nil {
					t.Fatal("held request survived proxy cancellation")
				}
			} else if strings.HasPrefix(mode, "malformed_") {
				if _, _, err := client.Read(ctx); err == nil {
					t.Fatal("malformed input was forwarded")
				}
				select {
				case <-forwarded:
					t.Fatal("malformed input reached upstream")
				default:
				}
			} else {
				if _, reply, err := client.Read(ctx); err != nil || !bytes.Equal(reply, raw) {
					t.Fatal("non-cut request did not forward")
				}
				<-forwarded
			}
			select {
			case <-f.cut:
				t.Fatal("unexpected or duplicate cut")
			default:
			}
		})
	}
}

func (f *managedProviderFork) journal(expected providerForkCutRequest) codexproviders.ForkJournal {
	f.t.Helper()
	var journal codexproviders.ForkJournal
	data, err := managedSmokeRead(f.operationPath(expected.operation)+".journal", 16<<20)
	if err != nil || json.Unmarshal(data, &journal) != nil {
		f.operationFailure("operation_journal", expected, "result=journal_unavailable_or_rejected")
	}
	return journal
}
func (f *managedProviderFork) arm(id string) { f.mu.Lock(); defer f.mu.Unlock(); f.cutOperation = id }
func (f *managedProviderFork) observe(ctx context.Context, raw []byte) error {
	var request struct {
		Method string
		Params struct{ ThreadID string }
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return err
	}
	f.mu.Lock()
	if request.Method == "thread/fork" {
		f.forks[request.Params.ThreadID]++
	}
	id := f.cutOperation
	f.mu.Unlock()
	if id == "" || request.Method != "thread/read" {
		return nil
	}
	data, err := managedSmokeRead(f.operationPath(id)+".journal", 16<<20)
	if err != nil {
		return nil
	} // No journal yet, so this cannot be the cut.
	var journal codexproviders.ForkJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return err
	}
	for _, p := range journal.Participants {
		if p.State == "known-child" && p.ChildThreadID == request.Params.ThreadID {
			f.mu.Lock()
			armed := f.cutOperation == id
			if armed {
				f.cutOperation = ""
			}
			f.mu.Unlock()
			if armed {
				f.cut <- p
				<-ctx.Done()
				return ctx.Err()
			}
		}
	}
	return nil
}
func (f *managedProviderFork) forkCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forks[id]
}
func (f *managedProviderFork) request(path string, body map[string]any, expected providerForkCutRequest) {
	f.t.Helper()
	if err := f.requestResult(f.smoke.context(), path, body); err != nil {
		f.operationFailure("operation_accept", expected, managedSmokeFailureText(err))
	}
}

// This mutation is issued once. A failed transport can follow peer acceptance;
// neither readiness nor the idempotency key permits an automatic retry here.
func (f *managedProviderFork) requestResult(parent context.Context, path string, body map[string]any) error {
	data, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(parent, 18*time.Second)
	defer cancel()
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", f.portal)
	}}
	defer transport.CloseIdleConnections()
	if err := managedSmokeExpired(ctx); err != nil {
		return managedSmokeFailure("http=not_started context=" + managedSmokeContextResult(err) + " status_known=false status=0")
	}
	request, err := http.NewRequestWithContext(ctx, "POST", "http://managed-smoke.example.test"+path, bytes.NewReader(data))
	if err != nil {
		return managedSmokeHTTPFailure(ctx.Err(), err, 0)
	}
	request.Header.Set("Origin", managedSmokeOrigin)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
			if response.Body != nil {
				_ = response.Body.Close()
			}
		}
		return managedSmokeHTTPFailure(ctx.Err(), err, status)
	}
	defer response.Body.Close()
	// Only discard bounded response bytes. Acceptance is202 plus the subsequent
	// strict durable proof, not a new response-body or response-size contract.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if managedSmokeExpired(ctx) != nil {
		return managedSmokeFailure(fmt.Sprintf("http=late_result context=%s status_known=true status=%d", managedSmokeContextResult(ctx.Err()), response.StatusCode))
	}
	if response.StatusCode != http.StatusAccepted {
		return managedSmokeFailure(fmt.Sprintf("http=refused context=%s status_known=true status=%d", managedSmokeContextResult(ctx.Err()), response.StatusCode))
	}
	return nil
}

// Type=simple MainPID admission can precede Ruby/Go initialization and HTTP
// binding. Initial and restarted generations share this one readiness owner.
func (f *managedProviderFork) startPortal(phase string) {
	f.t.Helper()
	if err := f.startPortalWith(phase, func() { f.start("portal") }, f.portalHealthProbe, providerForkSystemctl); err != nil {
		f.t.Fatal(managedSmokeFailureText(err))
	}
}

func (f *managedProviderFork) portalHealthProbe(ctx context.Context) (int, error) {
	status, _, err := f.smoke.http(ctx, f.portal, "GET", "/healthz", nil)
	return status, err
}

// Boundary clocks share the original monotonic deadline. They describe budget
// position, not a startup substage or a promise that the remaining work fits.
func providerForkPortalClock(parent context.Context, started, healthStarted time.Time) string {
	now := time.Now()
	deadline, known := parent.Deadline()
	remaining, health := int64(-1), int64(-1)
	if known {
		remaining = max(0, deadline.Sub(now).Milliseconds())
	}
	if !healthStarted.IsZero() {
		health = now.Sub(healthStarted).Milliseconds()
	}
	return fmt.Sprintf("total_elapsed_ms=%d health_elapsed_known=%t health_elapsed_ms=%d remaining_known=%t remaining_ms=%d", now.Sub(started).Milliseconds(), !healthStarted.IsZero(), health, known, remaining)
}

func (f *managedProviderFork) startPortalWith(phase string, start func(), probe func(context.Context) (int, error), query func(context.Context, ...string) ([]byte, error)) error {
	parent := f.smoke.context()
	phase = providerForkCutEnum(phase, "initial", "restart")
	started, healthStarted := time.Now(), time.Time{}
	owner, last, status := "unobserved", "http=unobserved", 0
	var unit *managedSmokeUnit
	var captured managedSmokeProcess
	f.t.Logf("phase=portal_start startup=%s boundary=entry context=%s %s", phase, managedSmokeContextResult(managedSmokeExpired(parent)), providerForkPortalClock(parent, started, healthStarted))
	finish := func(err, parentAtReturn error) error {
		original := fmt.Sprintf("phase=portal_health startup=%s boundary=return result=%s parent=%s owner=%s %s status_known=%t status=%d %s", phase, managedSmokeContextResult(err), managedSmokeContextResult(parentAtReturn), owner, providerForkPortalClock(parent, started, healthStarted), status != 0, status, last)
		f.t.Log(original) // Held result FIRST; optional evidence cannot hide it.
		if err != nil {
			f.portalStartupSample(phase, unit, captured, query)
			return managedSmokeFailure(original)
		}
		return nil
	}
	if err := managedSmokeExpired(parent); err != nil {
		return finish(err, err)
	}
	start()
	healthStarted = time.Now()
	f.t.Logf("phase=portal_start startup=%s boundary=health_entry context=%s %s", phase, managedSmokeContextResult(managedSmokeExpired(parent)), providerForkPortalClock(parent, started, healthStarted))
	unit = f.units["portal"]
	if unit == nil {
		f.portalUnaccounted = true
		return finish(managedSmokeFailure("phase=portal_health owner=unobserved"), managedSmokeExpired(parent))
	}
	captured = unit.main
	checkOwner := func() error {
		current, ok := managedSmokeProcessAt(captured.pid)
		owner = "unobserved"
		if ok && captured.pid > 0 && captured.start != "" && captured.group != "" {
			owner = "changed"
			if current == captured {
				owner = "same"
			}
		}
		if owner != "same" {
			f.portalUnaccounted = true
			return managedSmokeFailure("phase=portal_health owner=" + owner)
		}
		return nil
	}
	// Host configuration and strict application construction precede listening;
	// they have no total five-second startup contract. Observe this generation
	// only within the original operational deadline. Each HTTP probe stays2s.
	err := managedSmokeWait(parent, 0, func(ctx context.Context) (bool, error) {
		if err := checkOwner(); err != nil {
			return false, err
		}
		var err error
		status, err = probe(ctx)
		last = managedSmokeFailureText(err)
		if proof := checkOwner(); proof != nil {
			return false, proof
		}
		return err == nil && status == http.StatusOK, nil
	})
	parentAtReturn := managedSmokeExpired(parent)
	if err != nil {
		return finish(err, parentAtReturn)
	}
	if err := checkOwner(); err != nil {
		return finish(err, parentAtReturn)
	}
	if err := managedSmokeExpired(parent); err != nil {
		return finish(err, parentAtReturn)
	}
	return finish(nil, parentAtReturn)
}

// This later, non-atomic sample is never another readiness opportunity. Missing
// process evidence alone cannot establish exit, and other_image names no stage.
func (f *managedProviderFork) portalStartupSample(phase string, unit *managedSmokeUnit, captured managedSmokeProcess, query func(context.Context, ...string) ([]byte, error)) {
	f.t.Helper()
	f.t.Logf("phase=portal_sample startup=%s sample=entry observation=after_refusal non_atomic=true", phase)
	ctx, cancel, skipped := f.unitSampleContext(unit)
	if skipped != "" {
		f.t.Logf("phase=portal_sample query=%s image=unavailable process=unobserved state=unknown", skipped)
		return
	}
	defer cancel()
	before, _ := providerForkNativeProcess(captured)
	image := "unavailable"
	if before == "same" {
		selected, selectedErr := os.Stat(filepath.Join(f.smoke.manifest.PackageRoot, "bin/workspace-portal"))
		current, currentErr := os.Stat(fmt.Sprintf("/proc/%d/exe", captured.pid))
		if selectedErr == nil && currentErr == nil {
			image = "other_image"
			if os.SameFile(selected, current) {
				image = "selected_portal"
			}
		}
	}
	sample := providerForkReadNativeUnit(query(ctx, "show", unit.name, "--property=MainPID,ControlGroup,ActiveState,SubState,Result,ExecMainCode,ExecMainStatus"))
	process, state := providerForkNativeProcess(captured)
	if before == "changed" || process == "changed" || sample.pid > 0 && sample.pid != captured.pid || sample.group != "" && sample.group != captured.group {
		process, image, state, sample.query = "changed", "raced", "unknown", "raced"
	} else if before != process {
		process, image, state, sample.query = "unobserved", "raced", "unknown", "raced"
	}
	terminal := sample.query == "available" && sample.pid == 0 && (sample.active == "inactive" || sample.active == "failed") && sample.code > 0 && sample.status >= 0
	if terminal {
		if process == "unobserved" || state == "terminal" {
			state = "terminal"
		} else {
			image, state, sample.query = "raced", "unknown", "raced"
		}
	}
	if state == "terminal" && sample.query == "available" && (sample.pid > 0 || sample.active == "active" || sample.active == "activating") {
		image, state, sample.query = "raced", "unknown", "raced"
	}
	f.t.Logf("phase=portal_sample startup=%s observation=after_refusal non_atomic=true process=%s image=%s state=%s query=%s active=%s sub=%s result=%s code_known=%t code=%d status_known=%t status=%d", phase, process, image, state, sample.query, sample.active, sample.sub, sample.result, sample.code >= 0, sample.code, sample.status >= 0, sample.status)
}

// Read only strict local state while waiting. Unavailable/rejected evidence is
// unknown; validated terminal or wrong-request state refuses promptly. No GET
// helper starts a new worker or extends the original fork-run context.
type providerForkOperationError string

func (err providerForkOperationError) Error() string { return string(err) }

func (f *managedProviderFork) operationState(expected providerForkCutRequest) (codexproviders.State, bool, error) {
	catalog, err := codexproviders.ReadCatalog(filepath.Join(f.smoke.root, "registry", "providers.json"))
	if err != nil {
		return codexproviders.State{}, false, nil
	}
	state, err := codexproviders.ReadBindingState(f.state, f.name, f.workspace, f.socket, catalog)
	if err != nil {
		return codexproviders.State{}, false, nil
	}
	if receipt, ok := state.Receipts[expected.operation]; ok && (receipt.Target != expected.target || receipt.Session != expected.session || receipt.Inherit != expected.inherit) {
		return state, false, providerForkOperationError("receipt_identity_mismatch")
	}
	op := state.Operation
	if op == nil {
		return state, false, nil
	}
	if op.ID != expected.operation || op.Target != expected.target || op.Session != expected.session || op.Inherit != expected.inherit {
		return state, false, providerForkOperationError("operation_identity_mismatch")
	}
	switch op.Phase {
	case "failed", "canceled", "recovery-required":
		return state, false, providerForkOperationError("operation_terminal_" + op.Phase)
	case "applied":
		return state, true, nil
	default:
		return state, false, nil
	}
}

// Only the last completed actual predicate is retained. This adds no reads or
// per-poll output and cannot change the shared wait's expiry precedence.
type providerForkPredicateSample struct {
	sampled, ready   bool
	admissionExpired bool
	refusal          string
	context          error
}

func providerForkOperationWait(ctx context.Context, predicate func(context.Context) (bool, error)) (providerForkPredicateSample, error) {
	var last providerForkPredicateSample
	err := managedSmokeWait(ctx, 0, func(ctx context.Context) (bool, error) {
		ready, err := predicate(ctx)
		last = providerForkPredicateSample{sampled: true, ready: ready, refusal: providerForkOperationRefusal(err), context: managedSmokeExpired(ctx)}
		return ready, err
	})
	last.admissionExpired = errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	return last, err
}

func (last providerForkPredicateSample) text() string {
	readiness, refusal, owner := "unobserved", "unobserved", "unobserved"
	if last.sampled {
		readiness, refusal, owner = "not_ready_or_unknown", last.refusal, managedSmokeContextResult(last.context)
		if last.ready {
			readiness = "ready"
			if last.context != nil {
				readiness = "late_ready_refused"
			} else if last.admissionExpired {
				readiness = "admission_boundary_expired"
			}
		}
	}
	return fmt.Sprintf("predicate_sampled=%t predicate=%s predicate_refusal=%s predicate_context=%s", last.sampled, readiness, refusal, owner)
}

func (f *managedProviderFork) operationFailure(phase string, expected providerForkCutRequest, result string) {
	f.t.Helper()
	f.operationFailureAt(phase, result, managedSmokeExpired(f.smoke.context()), providerForkPredicateSample{}, providerForkSystemctl, func() { f.operationSample(expected) })
}

func (f *managedProviderFork) operationSample(expected providerForkCutRequest) {
	f.t.Helper()
	if managedSmokeExpired(f.smoke.context()) != nil {
		f.t.Log("operation failure sample: not_sampled_deadline")
		return
	}
	f.t.Log("operation failure sample (after_refusal, non_atomic):", f.cutState(expected))
}

func (f *managedProviderFork) operationWorkerSample(query func(context.Context, ...string) ([]byte, error)) {
	f.t.Helper()
	f.t.Log("phase=worker_result sample=entry observation=after_refusal non_atomic=true")
	unit := f.units["provider"]
	ctx, cancel, skipped := f.unitSampleContext(unit)
	if skipped != "" {
		f.t.Log("phase=worker_result query=" + skipped)
		return
	}
	defer cancel()
	sample := providerForkReadNativeUnit(query(ctx, "show", unit.name, "--property=MainPID,ControlGroup,ActiveState,SubState,Result,ExecMainCode,ExecMainStatus"))
	f.t.Logf("phase=worker_result observation=after_refusal non_atomic=true query=%s active=%s sub=%s result=%s code_known=%t code=%d status_known=%t status=%d", sample.query, sample.active, sample.sub, sample.result, sample.code >= 0, sample.code, sample.status >= 0, sample.status)
}

// The already-owned exact unit shares the original hard tail and sole command
// Wait owner. Neither an expired observation nor another caller renews it.
func (f *managedProviderFork) unitSampleContext(unit *managedSmokeUnit) (context.Context, context.CancelFunc, string) {
	if unit == nil || unit.name == "" {
		return nil, nil, "not_sampled_owner"
	}
	if f.hard == nil {
		return nil, nil, "not_sampled_deadline"
	}
	deadline, ok := f.hard.Deadline()
	deadline = deadline.Add(-2 * time.Second) // Preserve the command's existing WaitDelay.
	if !ok || managedSmokeExpired(f.hard) != nil || !time.Now().Before(deadline) {
		return nil, nil, "not_sampled_deadline"
	}
	if cap := time.Now().Add(6 * time.Second); cap.Before(deadline) {
		deadline = cap
	}
	ctx, cancel := context.WithDeadline(f.hard, deadline)
	return ctx, cancel, ""
}

// Optional evidence must never precede the refusal it explains. Local reads
// remain synchronous, and the Go hard timer can still preempt even this log.
func (f *managedProviderFork) operationFailureAt(phase, result string, contextAtReturn error, last providerForkPredicateSample, query func(context.Context, ...string) ([]byte, error), sample func()) {
	f.t.Helper()
	original := fmt.Sprintf("phase=%s parent=%s %s %s", phase, managedSmokeContextResult(contextAtReturn), result, last.text())
	f.t.Log(original)
	f.handoffSettingsEvidence()
	f.operationWorkerSample(query)
	if managedSmokeExpired(f.smoke.context()) != nil {
		f.t.Log("operation failure sample: not_sampled_deadline")
	} else {
		sample()
	}
	f.t.Fatal(original)
}

func (f *managedProviderFork) waitCutResult(ctx context.Context, expected providerForkCutRequest) (codexproviders.ForkParticipant, providerForkPredicateSample, error) {
	var known codexproviders.ForkParticipant
	last, err := providerForkOperationWait(ctx, func(ctx context.Context) (bool, error) {
		select {
		case known = <-f.cut:
			return true, nil
		default:
		}
		_, applied, err := f.operationState(expected)
		if err != nil {
			return false, err
		}
		if applied {
			return false, providerForkOperationError("applied_without_cut")
		}
		return false, nil
	})
	return known, last, err
}

func (f *managedProviderFork) waitCut(expected providerForkCutRequest) codexproviders.ForkParticipant {
	f.t.Helper()
	known, last, err := f.waitCutResult(f.smoke.context(), expected)
	contextAtReturn := managedSmokeExpired(f.smoke.context())
	if err != nil {
		f.operationFailureAt("durable_cut", "result="+managedSmokeContextResult(err)+" refusal="+providerForkOperationRefusal(err), contextAtReturn, last, providerForkSystemctl, func() { f.operationSample(expected) })
	}
	return known
}

func providerForkOperationRefusal(err error) string {
	if refusal, ok := err.(providerForkOperationError); ok {
		return string(refusal)
	}
	return "unobserved"
}

func (f *managedProviderFork) applied(expected providerForkCutRequest) codexproviders.State {
	f.t.Helper()
	f.t.Log("phase=operation_apply")
	var state codexproviders.State
	last, err := providerForkOperationWait(f.smoke.context(), func(ctx context.Context) (bool, error) {
		var ready bool
		var err error
		state, ready, err = f.operationState(expected)
		return ready, err
	})
	contextAtReturn := managedSmokeExpired(f.smoke.context())
	if err != nil {
		f.operationFailureAt("operation_apply", "result="+managedSmokeContextResult(err)+" refusal="+providerForkOperationRefusal(err), contextAtReturn, last, providerForkSystemctl, func() { f.operationSample(expected) })
	}
	for _, projection := range f.journal(expected).Projections {
		if !projection.Manifest || !projection.Authority || !projection.Recovery || !projection.Terminal {
			f.operationFailure("operation_projection", expected, "result=incomplete_projection")
		}
	}
	return state
}
func (f *managedProviderFork) readThread(id string) map[string]any {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.smoke.context(), 3*time.Second)
	defer cancel()
	var result struct{ Thread map[string]any }
	if err := f.smoke.ordinary.Request(ctx, "thread/read", map[string]any{"threadId": id, "excludeTurns": true}, &result); err != nil {
		f.t.Fatalf("phase=thread_read %s", managedSmokeRPCFailure(ctx, err))
	}
	return result.Thread
}
func (f *managedProviderFork) threadSnapshot(id string) any {
	f.t.Helper()
	metadata := f.readThread(id)
	selected := map[string]any{}
	for _, key := range []string{"id", "cwd", "modelProvider", "name", "forkedFromId"} {
		selected[key] = metadata[key]
	}
	ctx, cancel := context.WithTimeout(f.smoke.context(), 3*time.Second)
	defer cancel()
	history, err := readProviderForkHistory(ctx, &workspacecodex.Client{Client: f.smoke.ordinary}, id)
	if err != nil {
		f.t.Fatalf("phase=history_read %s", managedSmokeRPCFailure(ctx, err))
	}
	return struct {
		Metadata map[string]any
		History  providerForkHistory
	}{selected, history}
}

// This observer retains only the current complete read and allocated RPC.
// Wire identity comes from the actual downstream handshake and request ID,
// never from method, arrival order, thread, client name or the current context.
// Local and proxy observations are separate; none proves native execution.
type providerForkHistoryScopeKey struct{}
type providerForkHistoryScope struct {
	owner           *providerForkHistoryRoundTrip
	retired, failed bool
	last            providerForkRoundTripSnapshot
	wait            *providerForkFailedReturn
}
type providerForkRoundTripSnapshot struct{ write, reply, returned, termination, client string }

func providerForkRoundTripUnknown() providerForkRoundTripSnapshot {
	return providerForkRoundTripSnapshot{"unavailable", "unavailable", "unavailable", "unavailable", "unavailable"}
}
func (s providerForkRoundTripSnapshot) String() string {
	return fmt.Sprintf("proxy_write=%s proxy_reply=%s proxy_return=%s proxy_termination=%s client_rpc=%s", s.write, s.reply, s.returned, s.termination, s.client)
}

type providerForkHistoryRoundTrip struct {
	mu      sync.Mutex
	scope   *providerForkHistoryScope
	current *providerForkHistoryRPC
}
type providerForkHistoryRPC struct {
	scope            *providerForkHistoryScope
	ctx              context.Context
	deadline         time.Time
	accept, method   string
	generation, id   uint64
	pair             *providerForkHistoryPair
	retired, invalid bool
	replied          bool
	facts            providerForkRoundTripSnapshot
	bound            providerForkReturnPosition
}
type providerForkHistoryPair struct {
	owner     *providerForkHistoryRoundTrip
	reading   bool // Observation loop has started; not physical Read/absence proof.
	accept    string
	current   *providerForkHistoryRPC    // owner.mu; may be retired, then inert
	returning providerForkReturnPosition // owner.mu; executing return goroutine only
}

func (o *providerForkHistoryRoundTrip) begin(ctx context.Context) (context.Context, *providerForkHistoryScope) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.scope != nil {
		o.scope.retired = true
		o.scope.owner = nil
		o.scope.wait = nil
	}
	o.retire()
	scope := &providerForkHistoryScope{owner: o, last: providerForkRoundTripUnknown()}
	o.scope = scope
	return context.WithValue(ctx, providerForkHistoryScopeKey{}, scope), scope
}
func (o *providerForkHistoryRoundTrip) retire() {
	if r := o.current; r != nil {
		r.retired = true
		r.ctx = nil
		r.accept = ""
		r.id, r.generation = 0, 0
		r.scope = nil
		r.pair = nil
		r.bound = providerForkReturnPosition{}
		o.current = nil
	}
}
func (o *providerForkHistoryRoundTrip) observe(ctx context.Context, e codex.RequestObservation) {
	scope, _ := ctx.Value(providerForkHistoryScopeKey{}).(*providerForkHistoryScope)
	if scope == nil {
		return
	}
	entry := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	if scope.owner != o || scope.retired || o.scope != scope {
		return
	}
	if e.Phase == codex.RequestStarted {
		if o.current != nil {
			o.current.invalid = true
			scope.retired = true
			return
		}
		method := ""
		switch e.Method {
		case "thread/turns/list":
			method = "turns"
		case "thread/items/list":
			method = "items"
		default:
			return
		}
		deadline, ok := ctx.Deadline()
		r := &providerForkHistoryRPC{scope: scope, ctx: ctx, deadline: deadline, accept: e.WebSocketAccept, generation: e.Generation, id: e.RequestID, method: method, facts: providerForkRoundTripUnknown()}
		r.invalid = !ok || len(e.WebSocketAccept) != 28 || e.Generation == 0 || e.RequestID == 0 || ctx.Err() != nil || !entry.Before(deadline) || !time.Now().Before(deadline)
		o.current = r
		scope.failed = false
		scope.last = providerForkRoundTripUnknown()
		scope.wait = nil
		return
	}
	if e.Phase != codex.RequestFinished {
		return
	}
	r := o.current
	if r == nil || r.scope != scope {
		return
	}
	if r.accept != e.WebSocketAccept || r.id != e.RequestID || r.generation != e.Generation || (r.method == "turns" && e.Method != "thread/turns/list") || (r.method == "items" && e.Method != "thread/items/list") {
		r.invalid = true
	}
	facts := r.facts
	if r.invalid {
		facts = providerForkRoundTripUnknown()
	}
	facts.client = "success"
	if e.Failed {
		facts.client = "failed"
	}
	scope.last, scope.failed = facts, e.Failed
	scope.wait = nil
	if e.Failed && !r.invalid && r.pair != nil && facts.termination == "not_observed" {
		scope.wait = &providerForkFailedReturn{pair: r.pair, bound: r.bound, finished: r.pair.returning}
	}
	o.retire()
}
func (o *providerForkHistoryRoundTrip) finish(scope *providerForkHistoryScope, err error) providerForkRoundTripSnapshot {
	result, wait := o.finishFailure(scope, err)
	if wait != nil {
		*wait = providerForkFailedReturn{}
	}
	return result
}
func (o *providerForkHistoryRoundTrip) finishFailure(scope *providerForkHistoryScope, err error) (providerForkRoundTripSnapshot, *providerForkFailedReturn) {
	o.mu.Lock()
	defer o.mu.Unlock()
	result := providerForkRoundTripUnknown()
	var wait *providerForkFailedReturn
	// A later pre-start error cannot reuse a successful preceding page's record.
	if o.scope == scope && !scope.retired && scope.failed && err != nil {
		result = scope.last
		wait = scope.wait
	}
	scope.wait = nil
	scope.retired = true
	scope.owner = nil
	if o.scope == scope {
		o.retire()
		o.scope = nil
	}
	return result, wait
}
func (r *providerForkHistoryRPC) timely(at time.Time) bool {
	return r.ctx != nil && r.ctx.Err() == nil && at.Before(r.deadline)
}
func providerForkWireID(raw json.RawMessage) (uint64, bool) {
	id, err := strconv.ParseUint(string(raw), 10, 64)
	return id, err == nil && id != 0
}
func (p *providerForkHistoryPair) ready() {
	p.owner.mu.Lock()
	defer p.owner.mu.Unlock()
	p.reading = true
}
func (p *providerForkHistoryPair) request(raw []byte) *providerForkHistoryRPC {
	var envelope struct {
		ID     json.RawMessage
		Method string
	}
	err := json.Unmarshal(raw, &envelope)
	id, ok := providerForkWireID(envelope.ID)
	entry := time.Now()
	o := p.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.current
	if r == nil || r.retired || r.accept != p.accept {
		return nil
	}
	if err != nil {
		r.invalid = true
		return nil
	}
	if !ok || id != r.id || envelope.Method == "" {
		return nil
	}
	method := "thread/" + r.method + "/list"
	if envelope.Method != method || (r.pair != nil && r.pair != p) || !r.timely(entry) || !r.timely(time.Now()) {
		r.invalid = true
		return nil
	}
	r.pair = p
	r.bound = p.returning
	p.current = r
	r.facts.reply = "unavailable"
	if p.reading {
		r.facts.reply = "not_observed"
	}
	r.facts.termination = "not_observed"
	return r
}
func (p *providerForkHistoryPair) reply(raw []byte) *providerForkHistoryRPC {
	var envelope struct {
		ID            json.RawMessage
		Method        json.RawMessage
		Result, Error json.RawMessage
	}
	err := json.Unmarshal(raw, &envelope)
	id, ok := providerForkWireID(envelope.ID)
	entry := time.Now()
	o := p.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	r := p.current
	if r == nil || r.retired || r.pair != p {
		return nil
	}
	if err != nil {
		r.invalid = true
		return nil
	}
	// A native server request with the same ID is not a reply.
	if !ok || id != r.id || len(envelope.Method) != 0 {
		return nil
	}
	if (len(envelope.Result) == 0) == (len(envelope.Error) == 0) {
		r.invalid = true
		return nil
	}
	value := "result"
	if len(envelope.Error) != 0 {
		value = "error"
	}
	if !r.timely(entry) || !r.timely(time.Now()) {
		r.facts.reply = "unavailable"
		return nil
	}
	if r.replied {
		r.invalid = true
		return nil
	}
	r.facts.reply = value
	r.replied = true
	return r
}
func (p *providerForkHistoryPair) complete(r *providerForkHistoryRPC, component string, err error) {
	if r == nil {
		return
	}
	entry := time.Now()
	o := p.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	if r.retired || r.pair != p {
		return
	}
	value := "complete"
	if err != nil {
		value = "incomplete"
	}
	if !r.timely(entry) || !r.timely(time.Now()) {
		value = "unavailable"
	}
	switch component {
	case "write":
		r.facts.write = value
	case "return":
		r.facts.returned = value
	}
}
func (p *providerForkHistoryPair) terminate(direction string) {
	entry := time.Now()
	o := p.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	p.endReturnLocked()
	r := p.current
	if r == nil || r.retired || r.pair != p {
		return
	}
	if !r.timely(entry) || !r.timely(time.Now()) {
		r.facts.termination = "unavailable"
		return
	}
	if r.facts.termination == "not_observed" {
		r.facts.termination = direction
	} else if r.facts.termination != direction && r.facts.termination != "unavailable" {
		r.facts.termination = "both"
	}
}

// The Provider fixture's ordinary metadata, snapshot, complete-history and idle
// calls are sequential. Only the complete reader owns this client while armed;
// it installs no subscriptions or background history callers, and TUI/portal
// clients are separate. If another concurrent history caller is added,
// this callback API cannot correlate concurrent same-method callers: attribution
// must become unavailable or receive a separately settled design.
// Extra prompt writes, initialization, overlap and incomplete sequences fail
// closed. IDs, durations, payloads and errors are never retained here.
type providerForkHistoryDelivery struct {
	mu                                  sync.Mutex
	active, invalid, rpcFailed, written bool
	phase                               uint8
	method                              string
}

const (
	providerForkDeliveryIdle uint8 = iota
	providerForkDeliveryLocked
	providerForkDeliveryAcquired
	providerForkDeliveryWritten
	providerForkDeliveryFailed
	providerForkDeliveryRPC
)

func (f *managedProviderFork) newOrdinaryClient(socket string) *codex.Client {
	delivery := &providerForkHistoryDelivery{}
	f.historyDelivery = delivery // Each client epoch owns its callback state.
	if f.historyRoundTrip == nil {
		f.historyRoundTrip = &providerForkHistoryRoundTrip{}
	}
	if f.smoke != nil && f.smoke.historyRoundTrip == nil {
		f.smoke.historyRoundTrip = f.historyRoundTrip
	}
	return codex.NewWithOptions(socket, codex.ClientOptions{DeliveryObserver: delivery.observe, ObserveRequest: f.historyRoundTrip.observe})
}

func (delivery *providerForkHistoryDelivery) begin(ctx context.Context) {
	delivery.mu.Lock()
	defer delivery.mu.Unlock()
	if delivery.active {
		delivery.invalid = true
		return
	}
	delivery.active = managedSmokeExpired(ctx) == nil
	delivery.invalid = !delivery.active
	delivery.phase = providerForkDeliveryIdle
	delivery.method = ""
	delivery.rpcFailed, delivery.written = false, false
}

func (delivery *providerForkHistoryDelivery) observe(event codex.DeliveryEvent) {
	delivery.mu.Lock()
	defer delivery.mu.Unlock()
	if !delivery.active || delivery.invalid {
		return
	}
	switch event.Stage {
	case "writer-lock":
		if delivery.phase != providerForkDeliveryIdle && (delivery.phase != providerForkDeliveryRPC || delivery.rpcFailed) {
			delivery.invalid = true
			return
		}
		delivery.phase = providerForkDeliveryLocked
		delivery.method = ""
		delivery.written, delivery.rpcFailed = false, false
		if event.Failed {
			delivery.phase = providerForkDeliveryFailed
		}
	case "writer-acquisition":
		if delivery.phase != providerForkDeliveryLocked {
			delivery.invalid = true
			return
		}
		delivery.phase = providerForkDeliveryAcquired
		if event.Failed {
			delivery.phase = providerForkDeliveryFailed
		}
	case "transmission":
		if delivery.phase != providerForkDeliveryAcquired {
			delivery.invalid = true
			return
		}
		delivery.phase = providerForkDeliveryWritten
		if event.Failed {
			delivery.phase = providerForkDeliveryFailed
		}
	case "rpc:thread/turns/list", "rpc:thread/items/list":
		if (delivery.phase != providerForkDeliveryWritten && delivery.phase != providerForkDeliveryFailed) || (delivery.phase == providerForkDeliveryFailed && !event.Failed) {
			delivery.invalid = true
			return
		}
		delivery.written = delivery.phase == providerForkDeliveryWritten
		delivery.rpcFailed = event.Failed
		delivery.phase = providerForkDeliveryRPC
		delivery.method = "turns"
		if event.Stage == "rpc:thread/items/list" {
			delivery.method = "items"
		}
	default:
		delivery.invalid = true
	}
}

func (delivery *providerForkHistoryDelivery) finish(err error) (string, string) {
	delivery.mu.Lock()
	defer delivery.mu.Unlock()
	defer func() { delivery.active = false }()
	var transport *codex.TransportError
	if !delivery.active || delivery.invalid || delivery.phase != providerForkDeliveryRPC || !delivery.rpcFailed || !errors.As(err, &transport) {
		return "unavailable", "unavailable"
	}
	if delivery.written {
		// This proves only completion of the local WebSocket write to the proxy,
		// never native receipt, handler completion, turn state or safe resend.
		return delivery.method, "after_write"
	}
	return delivery.method, "write_incomplete" // Partial transmission remains possible.
}

func (f *managedProviderFork) history(id, marker string) {
	f.t.Helper()
	f.t.Log("phase=history")
	if failure := f.awaitHistory(id, marker); failure != "" {
		f.t.Fatal(failure)
	}
}

// Only terminal continuation uses this observation-only reader. Keep the
// production Full snapshot/equality and seed paths unchanged. Turns retain
// metadata/status; complete explicit item pages retain turn linkage and content.
// This local pagination copy deliberately keeps the same bounds/refusals.
func readProviderForkContinuationHistory(ctx context.Context, client *workspacecodex.Client, thread string) (providerForkHistory, error) {
	result := providerForkHistory{Turns: []json.RawMessage{}, Items: []json.RawMessage{}}
	bytesRead := 0
	for _, method := range []string{"thread/turns/list", "thread/items/list"} {
		cursor := ""
		seen := map[string]bool{}
		for {
			params := map[string]any{"threadId": thread, "limit": 100, "sortDirection": "asc"}
			if method == "thread/turns/list" {
				params["itemsView"] = "notLoaded"
			}
			if cursor != "" {
				params["cursor"] = cursor
			}
			var page struct {
				Data *[]json.RawMessage `json:"data"`
				Next *string            `json:"nextCursor"`
			}
			if err := client.Request(ctx, method, params, &page); err != nil {
				return result, err
			}
			if page.Data == nil {
				return result, errors.New("fork history page is absent")
			}
			for _, raw := range *page.Data {
				bytesRead += len(raw)
				if bytesRead > 16<<20 {
					return result, errors.New("fork history exceeds snapshot bounds")
				}
				var value any
				d := json.NewDecoder(bytes.NewReader(raw))
				d.UseNumber()
				if err := d.Decode(&value); err != nil {
					return result, err
				}
				canonical, err := json.Marshal(value)
				if err != nil {
					return result, err
				}
				if method == "thread/turns/list" {
					result.Turns = append(result.Turns, canonical)
				} else {
					result.Items = append(result.Items, canonical)
				}
			}
			if page.Next == nil {
				break
			}
			if *page.Next == "" || seen[*page.Next] || len(*page.Data) == 0 {
				return result, errors.New("fork history cursor is empty or repeated")
			}
			seen[*page.Next] = true
			cursor = *page.Next
		}
	}
	return result, nil
}

func (f *managedProviderFork) awaitHistory(id, marker string) string {
	return f.awaitHistoryWithReader(id, marker, readProviderForkHistory)
}

func (f *managedProviderFork) awaitHistoryWithReader(id, marker string, read func(context.Context, *workspacecodex.Client, string) (providerForkHistory, error)) string {
	operation := f.smoke.context()
	lastRead, lastHistory, lastOperation := "rpc=unobserved context=unobserved", "unobserved", "unobserved"
	lastMethod, lastDelivery := "unavailable", "unavailable"
	lastProxy := providerForkRoundTripUnknown()
	var lastWait *providerForkFailedReturn
	defer func() {
		if lastWait != nil {
			*lastWait = providerForkFailedReturn{}
		}
	}()
	err := managedSmokeWait(operation, 8*time.Second, func(parent context.Context) (bool, error) {
		ctxRead, stopRead := context.WithTimeout(parent, 3*time.Second)
		lastMethod, lastDelivery = "unavailable", "unavailable"
		if lastWait != nil {
			*lastWait = providerForkFailedReturn{}
			lastWait = nil
		}
		if f.historyDelivery != nil {
			f.historyDelivery.begin(ctxRead)
		}
		var scope *providerForkHistoryScope
		if f.historyRoundTrip != nil {
			ctxRead, scope = f.historyRoundTrip.begin(ctxRead)
		}
		history, err := read(ctxRead, &workspacecodex.Client{Client: f.smoke.ordinary}, id)
		if f.historyDelivery != nil {
			lastMethod, lastDelivery = f.historyDelivery.finish(err)
		}
		// Sample before cancellation. An outer refusal never rewrites the last
		// completed observation as a deadline-killed request.
		if scope != nil {
			lastProxy, lastWait = f.historyRoundTrip.finishFailure(scope, err)
		}
		lastRead = managedSmokeRPCFailure(ctxRead, err)
		lastHistory = managedSmokeContextResult(managedSmokeExpired(parent))
		lastOperation = managedSmokeContextResult(managedSmokeExpired(operation))
		stopRead()
		if err != nil {
			var transport *codex.TransportError
			if errors.As(err, &transport) && managedSmokeExpired(parent) == nil && managedSmokeExpired(operation) == nil {
				// Observations may repeat; discard every partial page and restart both
				// paginations on the next tick under this same history/operation owner.
				return false, nil
			}
			return false, err
		}
		data, _ := json.Marshal(history)
		ctx, cancel := context.WithTimeout(parent, time.Second)
		defer cancel()
		return bytes.Contains(data, []byte(marker)) && bytes.Contains(data, []byte("ordinary-smoke-completed")) && f.smoke.ordinary.RequireThreadTurnsIdle(ctx, id) == nil, nil
	})
	if err != nil {
		failure := fmt.Sprintf("phase=history result=%s parent=%s last_read={%s} read_history_parent=%s read_operation_parent=%s history_method=%s delivery=%s %s", managedSmokeContextResult(err), managedSmokeContextResult(managedSmokeExpired(operation)), lastRead, lastHistory, lastOperation, lastMethod, lastDelivery, lastProxy)
		// Original refusal is published before the synchronous stop-the-world sample.
		// It has no cancellation API or wall-time guarantee; no context is renewed.
		f.t.Log(failure)
		wait := lastWait.capture(operation).String()
		// The existing private aid is sampled once, after the terminal refusal
		// and before cleanup. Its separate hard-parent allowance cannot turn
		// late native logs into progress before the original history cutoff.
		f.t.Log("phase=native_evidence outcome=" + f.captureNativeHistory(failure))
		return failure + " " + wait
	}
	return ""
}

func TestManagedProviderForkHistoryObservation(t *testing.T) {
	for _, view := range []string{"full", "notLoaded"} {
		t.Run(view, func(t *testing.T) {
			for _, mode := range []string{"recover", "rpc_refusal", "bad_cursor", "repeating_cursor", "shape", "missing_data", "empty_page_cursor", "outer_expiry", "canceled_parent"} {
				t.Run(mode, func(t *testing.T) {
					const thread, marker = "public-history-thread", "public-history-marker"
					stopped, done, started := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
					var observed []string
					var handlerError error
					socket := threadCommandAppServer(t, func(connection *websocket.Conn) (handlerErr error) {
						select {
						case started <- struct{}{}:
						default:
							return errors.New("unexpected extra history connection")
						}
						defer func() { handlerError = handlerErr; close(done) }()
						defer connection.CloseNow()
						if err := threadCommandHandshake(connection); err != nil {
							return err
						}
						var withheldID any
						for {
							request, err := threadCommandReadObject(connection)
							if err != nil {
								select {
								case <-stopped:
									return nil
								default:
									return err
								}
							}
							method, _ := request["method"].(string)
							params, _ := request["params"].(map[string]any)
							cursor, _ := params["cursor"].(string)
							kind := "turns:first"
							if method == "thread/items/list" {
								kind = "items:first"
							} else if method != "thread/turns/list" {
								return errors.New("unexpected mutation or observation RPC")
							}
							if cursor != "" {
								kind = "turns:later"
							}
							if params["sortDirection"] == "desc" {
								kind = "turns:idle"
							}
							observed = append(observed, kind)
							step := len(observed)
							if params["threadId"] != thread {
								return errors.New("history target changed")
							}
							if kind == "turns:idle" {
								if mode != "recover" || step != 7 || params["limit"] != float64(1) || params["itemsView"] != "notLoaded" {
									return errors.New("partial history admitted or idle request changed")
								}
							} else if params["limit"] != float64(100) || params["sortDirection"] != "asc" || (method == "thread/turns/list" && params["itemsView"] != view) || (method == "thread/items/list" && params["itemsView"] != nil) {
								return errors.New("history pagination options changed")
							}
							result := map[string]any{"data": []any{}}
							switch mode {
							case "recover":
								want := []string{"turns:first", "turns:later", "turns:first", "items:first", "turns:first", "items:first", "turns:idle"}
								if step > len(want) || kind != want[step-1] {
									return errors.New("history did not restart complete pagination")
								}
								switch step {
								case 1:
									result = map[string]any{"data": []any{map[string]any{"id": "discarded-partial", "text": marker + " ordinary-smoke-completed"}}, "nextCursor": "later"}
								case 2:
									if cursor != "later" {
										return errors.New("partial cursor changed")
									}
									withheldID = request["id"]
									continue // Actual3s read deadline, not a synthetic error.
								case 3:
									if request["id"] == nil || request["id"] == withheldID {
										return errors.New("fresh request identity missing")
									}
									result["data"] = []any{map[string]any{"id": "fresh-without-marker", "text": "ordinary-smoke-completed"}}
								case 6:
									result["data"] = []any{map[string]any{"id": "fresh-complete", "text": marker + " ordinary-smoke-completed"}}
								case 7:
									result["data"] = []any{map[string]any{"id": "idle-turn", "status": "completed"}}
								}
							case "rpc_refusal":
								if step != 1 {
									return errors.New("RPC refusal repeated history")
								}
								if err := threadCommandWriteObject(connection, map[string]any{"id": request["id"], "error": map[string]any{"code": -32000, "message": "public refusal"}}); err != nil {
									return err
								}
								continue
							case "bad_cursor":
								if step != 1 {
									return errors.New("bad cursor repeated history")
								}
								result = map[string]any{"data": []any{map[string]any{"id": "public-item"}}, "nextCursor": ""}
							case "repeating_cursor":
								if step > 2 || (step == 1 && kind != "turns:first") || (step == 2 && (kind != "turns:later" || cursor != "repeat")) {
									return errors.New("repeating cursor started a fresh read")
								}
								result = map[string]any{"data": []any{map[string]any{"id": "public-item"}}, "nextCursor": "repeat"}
							case "missing_data":
								if step != 1 {
									return errors.New("absent data repeated history")
								}
								result = map[string]any{}
							case "empty_page_cursor":
								if step != 1 {
									return errors.New("empty page repeated history")
								}
								result = map[string]any{"data": []any{}, "nextCursor": "public-next"}
							case "shape":
								if step != 1 {
									return errors.New("invalid page repeated history")
								}
								result = map[string]any{"data": map[string]any{}}
							case "outer_expiry":
								if step != 1 {
									return errors.New("expired parent admitted another read")
								}
								continue
							default:
								return errors.New("canceled parent issued a history RPC")
							}
							if err := threadCommandWriteObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
								return err
							}
						}
					})
					f := &managedProviderFork{t: t}
					client := f.newOrdinaryClient(socket)
					joined := false
					join := func() {
						if joined {
							return
						}
						joined = true
						close(stopped)
						client.Close()
						select {
						case <-started:
							select {
							case <-done:
							case <-time.After(time.Second):
								t.Error("history handler did not join")
							}
						default:
						}
						if handlerError != nil {
							t.Error("history server failed", handlerError)
						}
					}
					t.Cleanup(join)
					operation, cancel := context.WithCancel(context.Background())
					if mode == "outer_expiry" {
						operation, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
					}
					defer cancel()
					if mode == "canceled_parent" {
						cancel()
					}
					f.smoke = &managedSmokeHarness{ctx: operation, ordinary: client}
					if mode != "canceled_parent" {
						if err := client.Ensure(operation); err != nil {
							t.Fatal("control initialization failed")
						}
					}
					failure := ""
					if view == "full" {
						failure = f.awaitHistory(thread, marker)
					} else {
						failure = f.awaitHistoryWithReader(thread, marker, readProviderForkContinuationHistory)
					}
					join()
					if mode == "recover" {
						if failure != "" || !reflect.DeepEqual(observed, []string{"turns:first", "turns:later", "turns:first", "items:first", "turns:first", "items:first", "turns:idle"}) {
							t.Fatal("complete history did not recover without partial reuse", failure)
						}
					} else {
						want := 1
						if mode == "repeating_cursor" {
							want = 2
						}
						if mode == "canceled_parent" {
							want = 0
						}
						if failure == "" || len(observed) != want {
							t.Fatal("terminal history error continued observation")
						}
						if mode == "outer_expiry" && (!strings.Contains(failure, "result=deadline_exceeded ") || !strings.Contains(failure, "last_read={rpc=transport_error context=deadline_exceeded}")) {
							t.Fatal("outer/read deadline categories lost")
						}
						if mode == "outer_expiry" && !strings.Contains(failure, "history_method=turns delivery=after_write") {
							t.Fatal("withheld reply lost completed-write boundary")
						}
						if mode == "canceled_parent" && !strings.Contains(failure, "history_method=unavailable delivery=unavailable") {
							t.Fatal("spent parent fabricated delivery")
						}
						if mode == "canceled_parent" && !strings.Contains(failure, "last_read={rpc=unobserved context=unobserved}") {
							t.Fatal("spent parent fabricated a read")
						}
						if mode != "outer_expiry" && mode != "canceled_parent" && strings.Contains(failure, "rpc=transport_error") {
							t.Fatal("hard history error became transport")
						}
						if mode != "outer_expiry" && mode != "canceled_parent" && !strings.Contains(failure, "context=active} read_history_parent=active read_operation_parent=active") {
							t.Fatal("read facts were sampled after child cancellation")
						}
					}
					for _, value := range []string{thread, marker, "later", "repeat", "public refusal"} {
						if strings.Contains(failure, value) {
							t.Fatal("history failure exposed held values")
						}
					}
				})
			}
		})
	}
}

func TestManagedProviderForkHistoryDelivery(t *testing.T) {
	transport := &codex.TransportError{Err: context.DeadlineExceeded}
	for _, test := range []struct {
		name, method, boundary string
		stages                 []string
		canceled, hard         bool
	}{
		{"written", "items", "after_write", []string{"writer-lock", "writer-acquisition", "transmission", "rpc:thread/items/list"}, false, false},
		{"writer_failure", "turns", "write_incomplete", []string{"writer-lock", "writer-acquisition!", "rpc:thread/turns/list"}, false, false},
		{"pre_request_cancellation", "unavailable", "unavailable", []string{"writer-lock", "writer-acquisition", "transmission", "rpc:thread/turns/list"}, true, false},
		{"extra_writer", "unavailable", "unavailable", []string{"writer-lock", "writer-acquisition", "transmission", "writer-lock", "rpc:thread/turns/list"}, false, false},
		{"initialize", "unavailable", "unavailable", []string{"writer-lock", "writer-acquisition", "transmission", "rpc:initialize"}, false, false},
		{"incomplete", "unavailable", "unavailable", []string{"writer-lock", "rpc:thread/turns/list"}, false, false},
		{"hard_error", "unavailable", "unavailable", []string{"writer-lock", "writer-acquisition", "transmission", "rpc:thread/turns/list"}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if test.canceled {
				cancel()
			}
			delivery := &providerForkHistoryDelivery{}
			delivery.begin(ctx)
			for _, stage := range test.stages {
				failed := strings.HasSuffix(stage, "!") || strings.HasPrefix(stage, "rpc:")
				delivery.observe(codex.DeliveryEvent{Stage: strings.TrimSuffix(stage, "!"), Failed: failed,
					ThreadID: "public-discarded-thread", ClientUserMessageID: "public-discarded-message", Duration: time.Hour})
			}
			var err error = transport
			if test.hard {
				err = errors.New("public hard refusal")
			}
			method, boundary := delivery.finish(err)
			if method != test.method || boundary != test.boundary {
				t.Fatalf("delivery categories = %s/%s, want %s/%s", method, boundary, test.method, test.boundary)
			}
			// The next complete read cannot inherit this read's attribution, and
			// callbacks outside an armed read cannot create it.
			delivery.observe(codex.DeliveryEvent{Stage: "rpc:thread/items/list", Failed: true})
			delivery.begin(context.Background())
			if method, boundary = delivery.finish(transport); method != "unavailable" || boundary != "unavailable" {
				t.Fatal("delivery attribution survived complete-read reset")
			}
		})
	}
}

func (f *managedProviderFork) checkSwitch(slug, root string, member teamruntime.Member, original *teamruntime.Roster, state codexproviders.State, provider, previousRoot, previousMember string) (string, string) {
	f.t.Helper()
	if f.summary(slug).Codex.ThreadID != root {
		f.t.Fatal("logical root changed")
	}
	store, err := teamruntime.NewStore(f.state, f.workspace)
	if err != nil {
		f.t.Fatal("fixture prerequisite or identity unavailable")
	}
	roster, err := store.Load(slug, root)
	if err != nil || !reflect.DeepEqual(original, roster) {
		f.t.Fatal("original retained roster changed")
	}
	binding := state.Bindings[slug]
	if binding.RootThreadID != root || len(binding.Conversations) != 2 {
		f.t.Fatal("binding lost original root/member links")
	}
	rootRow, memberRow := binding.Conversations[root], binding.Conversations[member.Thread]
	for _, pair := range []struct {
		row            codexproviders.ConversationBinding
		source, marker string
	}{{rootRow, previousRoot, "PORTAL_ROOT_SEED"}, {memberRow, previousMember, "PORTAL_MEMBER_SEED"}} {
		thread := f.readThread(pair.row.ThreadID)
		if pair.row.Provider != provider || pair.row.ThreadID == pair.source || thread["forkedFromId"] != pair.source || thread["modelProvider"] != provider {
			f.t.Fatal("exact native child/parent/provider changed")
		}
		f.history(pair.row.ThreadID, pair.marker)
	}
	if rootRow.Member != "lead" || memberRow.Member != member.Address {
		f.t.Fatal("retained member address changed")
	}
	return rootRow.ThreadID, memberRow.ThreadID
}
func (f *managedProviderFork) continueTerminal(slug, child, marker string, provider int) {
	f.t.Helper()
	tmux := func(args ...string) string {
		return strings.TrimSpace(string(managedSmokeCommand(f.t, f.smoke.context(), "terminal_control", 6*time.Second, "/run/current-system/sw/bin/tmux", append([]string{"-S", f.tmux}, args...)...)))
	}
	if tmux("show-options", "-v", "-t", slug, "@dev_session_codex_thread") != child {
		f.t.Fatal("managed terminal did not rebind")
	}
	pane := tmux("show-options", "-v", "-t", slug, "@dev_session_codex_pane")
	if !strings.HasPrefix(pane, "%") {
		f.t.Fatal("real terminal is not resuming the exact current child")
	}
	display := tmux("display-message", "-p", "-t", pane, providerForkTerminalDisplay)
	command, pid, dead := providerForkTerminalDisplayTarget(display, pane)
	if !strings.Contains(command, "resume "+child) {
		f.t.Fatal("real terminal is not resuming the exact current child")
	}
	var main managedSmokeProcess
	if unit := f.units["tmux"]; unit != nil {
		main = unit.main
	}
	captureTarget := providerForkTerminalBefore(f.smoke.context(), pid, dead, f.nativeImage.info, main, f.tmux)
	f.awaitTerminalReady(child, pane, func(ctx context.Context, evidence *providerForkTerminalReadyEvidence) []byte {
		return f.captureTerminal(ctx, "/run/current-system/sw/bin/tmux", pane, captureTarget, evidence)
	})
	count := func(p *managedSmokeProvider) int { p.mu.Lock(); defer p.mu.Unlock(); return p.posts }
	before, other := count(f.providers[provider]), count(f.providers[1-provider])
	providerForkSendTerminalInput(tmux, pane, marker)
	// This observation consumes complete explicit item pages; nested Full
	// hydration is redundant here. Frozen production/seed histories keep Full.
	f.t.Log("phase=history")
	if failure := f.awaitHistoryWithReader(child, marker, readProviderForkContinuationHistory); failure != "" {
		f.t.Fatal(failure)
	}
	if count(f.providers[provider]) != before+1 || count(f.providers[1-provider]) != other {
		f.t.Fatal("terminal continuation used the wrong provider")
	}
}

func providerForkSendTerminalInput(tmux func(...string) string, pane, marker string) {
	// The selected TUI may fold Enter into a rapid unbracketed paste burst.
	// Explicit paste clears that burst; original history/idle checks still own
	// submission acceptance, including restricted or reconnecting composers.
	tmux("send-keys", "-t", pane, "-l", "\x1b[200~"+marker+"\x1b[201~")
	tmux("send-keys", "-t", pane, "Enter")
}

func TestManagedProviderForkTerminalInput(t *testing.T) {
	const control = "MANAGED_PROVIDER_TERMINAL_INPUT_CONTROL"
	if root := os.Getenv(control); root != "" {
		stty := func(args ...string) {
			command := exec.Command("stty", args...)
			command.Stdin = os.Stdin
			if err := command.Run(); err != nil {
				t.Fatal("raw terminal receiver setup failed")
			}
		}
		stty("raw", "-echo")
		if os.WriteFile(filepath.Join(root, "ready"), []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
			t.Fatal("raw terminal receiver readiness failed")
		}
		var data []byte
		for len(data) < 1024 {
			var next [1]byte
			if _, err := io.ReadFull(os.Stdin, next[:]); err != nil {
				t.Fatal("raw terminal receiver read failed")
			}
			data = append(data, next[0])
			if next[0] == '\r' {
				break
			}
		}
		// Include any extra bytes after Enter; the receiver's finite quiet read
		// is only a transport control, never a production input delay.
		stty("min", "0", "time", "1")
		extra, err := io.ReadAll(io.LimitReader(os.Stdin, 1024))
		if err != nil || os.WriteFile(filepath.Join(root, "observed"), append(data, extra...), 0600) != nil {
			t.Fatal("raw terminal receiver result failed")
		}
		return
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal("real tmux is required for the terminal input control")
	}
	root, err := os.MkdirTemp("", "provider-paste-")
	if err != nil {
		t.Fatal("private terminal control directory unavailable")
	}
	joined := false
	t.Cleanup(func() {
		if joined {
			_ = os.RemoveAll(root)
		}
	})
	socket := filepath.Join(root, "tmux.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var server, receiver managedSmokeProcess
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = exec.CommandContext(cleanup, tmuxPath, "-S", socket, "kill-server").Run()
		if err := managedSmokeWait(cleanup, 0, func(context.Context) (bool, error) {
			return !managedSmokeAlive(server) && !managedSmokeAlive(receiver), nil
		}); err != nil {
			t.Error("terminal input control did not join its receiver/server")
			return
		}
		if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
			t.Error("terminal input control socket removal failed")
			return
		}
		_, socketErr := os.Lstat(socket)
		joined = os.IsNotExist(socketErr)
		if !joined {
			t.Error("terminal input control socket remained after joins")
		}
	})
	tmux := func(args ...string) string {
		return strings.TrimSpace(string(managedSmokeCommand(t, ctx, "terminal_input_control", 2*time.Second, tmuxPath, append([]string{"-S", socket}, args...)...)))
	}
	tmux("-f", "/dev/null", "new-session", "-d", "-s", "paste", "-e", control+"="+root, os.Args[0], "-test.run=^TestManagedProviderForkTerminalInput$")
	pid, err := strconv.Atoi(tmux("display-message", "-p", "-t", "paste", "#{pid}"))
	if err != nil {
		t.Fatal("terminal input control server identity unavailable")
	}
	var ok bool
	if server, ok = managedSmokeProcessAt(pid); !ok {
		t.Fatal("terminal input control server lifetime unavailable")
	}
	managedSmokeAwait(t, ctx, 2*time.Second, "terminal_input_receiver", func(context.Context) bool {
		data, err := os.ReadFile(filepath.Join(root, "ready"))
		pid, parseErr := strconv.Atoi(string(data))
		if err != nil || parseErr != nil {
			return false
		}
		receiver, ok = managedSmokeProcessAt(pid)
		return ok
	})
	pane := tmux("display-message", "-p", "-t", "paste", "#{pane_id}")
	const marker = "PUBLIC_TERMINAL_INPUT"
	providerForkSendTerminalInput(tmux, pane, marker)
	var observed []byte
	managedSmokeAwait(t, ctx, 2*time.Second, "terminal_input_observed", func(context.Context) bool {
		var err error
		observed, err = os.ReadFile(filepath.Join(root, "observed"))
		return err == nil
	})
	if !bytes.Equal(observed, []byte("\x1b[200~"+marker+"\x1b[201~\r")) {
		t.Fatal("terminal input was not one exact bracketed paste followed by one Enter")
	}
}

// This discriminator concerns capture refusal, not the failed TUI's transport.
// All local reads are synchronous: expiry checks are cooperative, not preemption.
const providerForkTerminalDisplay = "#{pane_id}\t#{pane_pid}\t#{pane_dead}\t#{pane_start_command}"

func providerForkTerminalDisplayTarget(display, pane string) (string, int, string) {
	fields := strings.SplitN(display, "\t", 4)
	if len(fields) != 4 {
		return display, 0, "unavailable"
	}
	pid, err := strconv.Atoi(fields[1])
	id, idErr := strconv.Atoi(strings.TrimPrefix(fields[0], "%"))
	if fields[0] != pane || idErr != nil || id < 0 || fields[0] != "%"+strconv.Itoa(id) || err != nil || pid <= 0 || strconv.Itoa(pid) != fields[1] || (fields[2] != "0" && fields[2] != "1") {
		return fields[3], 0, "unavailable"
	}
	return fields[3], pid, fields[2]
}

type providerForkTerminalStderr struct {
	data               []byte
	present, truncated bool
}

func (sink *providerForkTerminalStderr) Write(data []byte) (int, error) {
	sink.present = sink.present || len(data) != 0
	keep := min(len(data), 4096-len(sink.data))
	sink.data = append(sink.data, data[:keep]...)
	sink.truncated = sink.truncated || keep < len(data)
	return len(data), nil // Drain excess through the same Run/Wait; never block it.
}

func (sink *providerForkTerminalStderr) category(pane, socket string) string {
	if sink.truncated {
		return "truncated"
	}
	if !sink.present {
		return "empty"
	}
	switch string(sink.data) {
	case "can't find pane: " + pane + "\n":
		return "exact-target-missing"
	case "error connecting to " + socket + " (No such file or directory)\n":
		return "selected-socket-absent"
	case "no server running on " + socket + "\n", "error connecting to " + socket + " (Connection refused)\n":
		return "selected-socket-refused"
	case "error connecting to " + socket + " (Permission denied)\n":
		return "selected-socket-permission"
	case "server exited unexpectedly\n":
		return "server-exited"
	}
	return "unclassified"
}

type providerForkTerminalProcess struct {
	Category   string `json:"category"`
	PID        int    `json:"pid,omitempty"`
	StartTicks uint64 `json:"startTicks,omitempty"`
	State      string `json:"state,omitempty"`
	Executable string `json:"executable,omitempty"`
}

type providerForkTerminalObservation struct {
	Stage      string `json:"stage"`
	PaneDead   string `json:"paneDead,omitempty"`
	Pane, Tmux providerForkTerminalProcess
	Socket     string `json:"socket"`
}

type providerForkTerminalTarget struct {
	before providerForkTerminalObservation
	socket os.FileInfo // Exact selected inode, retained only in memory.
}

type providerForkTerminalCaptureFailure struct {
	Command         string `json:"command"`
	StderrPresent   bool   `json:"stderrPresent"`
	StderrTruncated bool   `json:"stderrTruncated"`
	StderrCategory  string `json:"stderrCategory"`
	NonAtomic       bool   `json:"nonAtomic"`
	Before, After   providerForkTerminalObservation
}

func providerForkTerminalObservationEnd(ctx context.Context) time.Time {
	end := time.Now().Add(100 * time.Millisecond)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	return end
}

func providerForkTerminalObservationActive(ctx context.Context, end time.Time) bool {
	return managedSmokeExpired(ctx) == nil && time.Now().Before(end)
}

func providerForkTerminalBefore(ctx context.Context, pid int, dead string, native os.FileInfo, main managedSmokeProcess, socket string) providerForkTerminalTarget {
	unknown := providerForkTerminalProcess{Category: "unavailable"}
	target := providerForkTerminalTarget{before: providerForkTerminalObservation{Stage: "before-wait", PaneDead: dead, Pane: unknown, Tmux: unknown, Socket: "unavailable"}}
	end := providerForkTerminalObservationEnd(ctx)
	// Bracket only the displayed pane's executable comparison with stat reads.
	if pid > 0 && providerForkTerminalObservationActive(ctx, end) {
		data, err := providerForkStopRead(ctx, pid, "stat", 4096)
		stat, ok := providerForkStopParseStat(data)
		if err == nil && ok && stat.pid == pid && providerForkTerminalObservationActive(ctx, end) {
			executable := "unavailable"
			info, exeErr := os.Stat(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
			if exeErr == nil && native != nil {
				executable = "other"
				if os.SameFile(info, native) {
					executable = "selected-native"
				}
			}
			if providerForkTerminalObservationActive(ctx, end) {
				data, err = providerForkStopRead(ctx, pid, "stat", 4096)
				after, valid := providerForkStopParseStat(data)
				if err == nil && valid && after.pid == pid && after.start == stat.start && providerForkTerminalObservationActive(ctx, end) {
					target.before.Pane = providerForkTerminalProcess{Category: "captured", PID: pid, StartTicks: stat.start, State: after.state, Executable: executable}
				}
			}
		}
	}
	if providerForkTerminalObservationActive(ctx, end) {
		start, err := strconv.ParseUint(main.start, 10, 64)
		if main.pid > 0 && err == nil && start > 0 {
			target.before.Tmux = providerForkTerminalProcess{Category: "captured", PID: main.pid, StartTicks: start}
		}
		info, err := os.Lstat(socket)
		if err == nil && info.Mode()&os.ModeSocket != 0 && providerForkTerminalObservationActive(ctx, end) {
			target.socket, target.before.Socket = info, "captured"
		}
	}
	return target
}

func providerForkTerminalCompare(ctx context.Context, end time.Time, captured providerForkTerminalProcess) providerForkTerminalProcess {
	result := providerForkTerminalProcess{Category: "unavailable"}
	if captured.Category != "captured" || captured.PID <= 0 || captured.StartTicks == 0 || !providerForkTerminalObservationActive(ctx, end) {
		return result
	}
	data, err := providerForkStopRead(ctx, captured.PID, "stat", 4096)
	if !providerForkTerminalObservationActive(ctx, end) {
		return result
	}
	if os.IsNotExist(err) {
		result.Category = "absent"
	} else if stat, ok := providerForkStopParseStat(data); err == nil && ok && stat.pid == captured.PID {
		result.Category, result.State = "same-captured-lifetime", stat.state
		if stat.start != captured.StartTicks {
			result.Category = "different-lifetime"
		}
	}
	return result
}

func (target providerForkTerminalTarget) after(ctx context.Context, socket string) providerForkTerminalObservation {
	end := providerForkTerminalObservationEnd(ctx)
	result := providerForkTerminalObservation{Stage: "after-error", Socket: "unavailable"}
	result.Pane = providerForkTerminalCompare(ctx, end, target.before.Pane)
	result.Tmux = providerForkTerminalCompare(ctx, end, target.before.Tmux)
	if target.socket != nil && providerForkTerminalObservationActive(ctx, end) {
		info, err := os.Lstat(socket)
		if providerForkTerminalObservationActive(ctx, end) {
			switch {
			case os.IsNotExist(err):
				result.Socket = "absent"
			case err == nil && info.Mode()&os.ModeSocket != 0 && os.SameFile(info, target.socket):
				result.Socket = "same-captured-inode"
			case err == nil:
				result.Socket = "replaced-or-non-socket"
			}
		}
	}
	return result
}

func (f *managedProviderFork) captureTerminal(parent context.Context, tmux, pane string, target providerForkTerminalTarget, evidence *providerForkTerminalReadyEvidence) []byte {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	var stderr providerForkTerminalStderr // Reset for every capture, including successes.
	output, _, err := managedSmokeRunStderr(ctx, exec.CommandContext(ctx, tmux, "-S", f.tmux, "capture-pane", "-p", "-t", pane), &stderr)
	if err != nil {
		// Hold the original command refusal FIRST. Optional observation stays on
		// this still-active capture owner and cannot admit input or change it.
		f.t.Log("managed naming smoke: phase=terminal_read parent=" + managedSmokeContextResult(parent.Err()) + " " + managedSmokeFailureText(err))
		evidence.CaptureFailure = &providerForkTerminalCaptureFailure{Command: managedSmokeFailureText(err), StderrPresent: stderr.present, StderrTruncated: stderr.truncated, StderrCategory: stderr.category(pane, f.tmux), NonAtomic: true, Before: target.before, After: target.after(ctx, f.tmux)}
		f.t.FailNow()
	}
	return output
}

type providerForkTerminalReadyEvidence struct {
	Schema           int                                 `json:"schema"`
	Phase            string                              `json:"phase"`
	Child            string                              `json:"child"`
	Pane             string                              `json:"pane"`
	Observed         bool                                `json:"observed"`
	SampleElapsedMS  *int64                              `json:"sampleElapsedMs,omitempty"`
	FailureElapsedMS int64                               `json:"failureElapsedMs"`
	Stdout           []byte                              `json:"stdout,omitempty"`
	CaptureFailure   *providerForkTerminalCaptureFailure `json:"captureFailure,omitempty"`
}

func providerForkTerminalScreenReady(output []byte) bool {
	// The selected TUI renders the catalog display name, not the wire slug.
	// Match its ordinary prompt/footer/help layout without interpreting history.
	prompt, footer := false, false
	for _, row := range strings.Split(string(output), "\n") {
		row = strings.Trim(row, " ") // Visual indentation and fixed-width padding.
		if row == "›" || strings.HasPrefix(row, "› ") {
			prompt, footer = true, false
		} else if prompt && (row == "GPT-5.5 low" || strings.HasPrefix(row, "GPT-5.5 low · ")) {
			footer = true
		} else if footer && (row == "? for shortcuts" || row == "← for agents · ? for shortcuts") {
			return true
		}
	}
	return false
}

func (f *managedProviderFork) awaitTerminalReady(child, pane string, capture func(context.Context, *providerForkTerminalReadyEvidence) []byte) {
	f.t.Helper()
	started, ready := time.Now(), false
	evidence := providerForkTerminalReadyEvidence{Schema: 1, Phase: "terminal_ready_last_successful", Child: child, Pane: pane}
	defer func() {
		if !ready && f.t.Failed() {
			// Fatalf has already logged the original refusal. This historical
			// sample precedes cleanup and never claims the pane's cutoff state.
			evidence.FailureElapsedMS = time.Since(started).Milliseconds()
			f.t.Log("phase=terminal_evidence outcome=" + f.handoffTerminalReadyEvidence(evidence))
		}
	}()
	// Asynchronous restoration shares the original operational deadline with
	// both directions and later mandatory assertions, and may consume it all.
	// Each capture keeps its six-second cap; no probe renews the parent.
	managedSmokeAwait(f.t, f.smoke.context(), 0, "terminal_ready", func(ctx context.Context) bool {
		output := capture(ctx, &evidence)
		if len(output) <= 64*1024 && managedSmokeExpired(ctx) == nil {
			elapsed := time.Since(started).Milliseconds()
			evidence.Observed, evidence.SampleElapsedMS = true, &elapsed
			evidence.Stdout = append([]byte(nil), output...)
		}
		return providerForkTerminalScreenReady(output)
	})
	ready = true
}

func (f *managedProviderFork) handoffTerminalReadyEvidence(evidence providerForkTerminalReadyEvidence) string {
	directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
	info, err := os.Lstat(directory)
	if err != nil || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !info.IsDir() || info.Mode().Perm() != 0700 || f.hard == nil || managedSmokeExpired(f.hard) != nil {
		return "unavailable"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return "unavailable"
	}
	if evidence.CaptureFailure != nil {
		section, err := json.Marshal(evidence.CaptureFailure)
		if err != nil || len(section) > 8192 {
			return "unavailable"
		}
	}
	data, err := json.Marshal(evidence)
	if err != nil || len(data) > providerForkSettingsEvidenceLimit || managedSmokeExpired(f.hard) != nil || providerForkWriteFirstPrivate(filepath.Join(directory, "terminal-ready.json"), data) != nil {
		return "unavailable"
	}
	return "available"
}

func TestManagedProviderForkTerminalReadyEvidence(t *testing.T) {
	const screen, child, pane = "public-terminal-screen-canary", "public-child-canary", "%123456"
	// Public selected-native status_line_model_with_reasoning_context_remaining_footer
	// and agents_navigation_status layouts, with the retained model and effort.
	normalScreens := []string{
		"› Ask Codex to do anything\n\n  GPT-5.5 low · Context 100% left · /tmp/project\n  ? for shortcuts\n",
		"  › Explain this codebase                         \n\n    GPT-5.5 low          \n    ? for shortcuts     \n",
		"› Ask Codex to do anything\n\n  GPT-5.5 low · /tmp/project\n  ← for agents · ? for shortcuts\n",
	}
	if mode := os.Getenv("MANAGED_PROVIDER_TERMINAL_EVIDENCE_CONTROL"); mode != "" {
		directory := os.Getenv("MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR")
		budget := 100 * time.Millisecond
		if mode == "target" || mode == "socket" {
			budget = 3 * time.Second
		}
		if mode == "ready" {
			budget = 10 * time.Second // Exercise inheritance beyond the old local cap without waiting.
		}
		parent, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		hard, cancelHard := context.WithTimeout(context.Background(), 4*time.Second)
		t.Cleanup(cancelHard)
		f := &managedProviderFork{t: t, hard: hard, smoke: &managedSmokeHarness{ctx: parent}}
		selectedPane := pane
		input, reads := false, 0
		t.Cleanup(func() {
			data, err := os.ReadFile(filepath.Join(directory, "terminal-ready.json"))
			if mode == "ready" || mode == "missing" {
				if !os.IsNotExist(err) {
					t.Error("unexpected readiness evidence")
				}
			} else {
				var evidence providerForkTerminalReadyEvidence
				info, statErr := os.Stat(filepath.Join(directory, "terminal-ready.json"))
				if err != nil || statErr != nil || info.Mode().Perm() != 0600 || len(data) > providerForkSettingsEvidenceLimit || json.Unmarshal(data, &evidence) != nil || evidence.Schema != 1 || evidence.Phase != "terminal_ready_last_successful" || evidence.Child != child || evidence.Pane != selectedPane || ((mode != "target" && mode != "socket") && (!evidence.Observed || evidence.SampleElapsedMS == nil || *evidence.SampleElapsedMS > evidence.FailureElapsedMS || string(evidence.Stdout) != screen)) {
					t.Error("last successful private screen missing before cleanup")
				} else {
					if mode != "target" && mode != "socket" {
						t.Log("historical_screen_verified")
					}
					if mode == "target" || mode == "socket" {
						failure := evidence.CaptureFailure
						expected := "exact-target-missing"
						if mode == "socket" {
							expected = "selected-socket-refused"
						}
						verified := failure != nil && failure.NonAtomic && failure.StderrPresent && !failure.StderrTruncated && failure.StderrCategory == expected && failure.Before.Stage == "before-wait" && failure.After.Stage == "after-error" && failure.Before.Pane.Category == "captured" && failure.Before.Pane.Executable == "other" && (failure.After.Pane.Category == "absent" || failure.After.Pane.Category == "same-captured-lifetime" && strings.Contains("ZXx", failure.After.Pane.State))
						if verified {
							verified = mode == "target" && failure.After.Tmux.Category == "same-captured-lifetime" && failure.After.Socket == "same-captured-inode" || mode == "socket" && failure.After.Tmux.Category == "absent" && failure.After.Socket == "same-captured-inode"
						}
						if strings.Contains(string(data), f.tmux) || strings.Contains(string(data), "can't find pane:") || strings.Contains(string(data), "error connecting to") {
							t.Error("capture stderr or socket path escaped fixed projection")
							verified = false
						}
						if verified {
							t.Log("capture_refusal_verified")
						} else {
							t.Error("real capture refusal or captured boundary unavailable")
						}
					}
				}
			}
			if mode != "ready" && input {
				t.Error("refused readiness permitted input")
				return
			}
			t.Log("terminal_cleanup_joined")
		})
		capture := func(ctx context.Context, _ *providerForkTerminalReadyEvidence) []byte {
			reads++
			if mode == "wait" {
				return []byte(screen)
			}
			if reads == 1 {
				return managedSmokeCommand(t, ctx, "terminal_read", 6*time.Second, "/bin/sh", "-c", "printf %s "+screen)
			}
			return managedSmokeCommand(t, ctx, "terminal_read", 6*time.Second, "/bin/sh", "-c", "exec sleep 1")
		}
		if mode == "target" || mode == "socket" {
			tmuxPath, err := exec.LookPath("tmux")
			if err != nil {
				t.Fatal("real tmux is required for capture refusal controls")
			}
			root, err := os.MkdirTemp("", "pf-terminal-")
			if err != nil {
				t.Fatal("private tmux directory unavailable")
			}
			f.tmux = filepath.Join(root, "tmux.sock")
			server := exec.CommandContext(hard, tmuxPath, "-D", "-f", "/dev/null", "-S", f.tmux)
			server.Stdout, server.Stderr = io.Discard, io.Discard
			server.WaitDelay = 2 * time.Second
			if server.Start() != nil {
				t.Fatal("private tmux server failed to start")
			}
			waited := false
			var panePID, keeperPID int
			t.Cleanup(func() {
				if !waited {
					cleanup, stop := context.WithTimeout(context.Background(), time.Second)
					defer stop()
					_ = exec.CommandContext(cleanup, tmuxPath, "-S", f.tmux, "kill-server").Run()
					_ = server.Wait()
				}
				joined := server.ProcessState != nil
				for _, pid := range []int{panePID, keeperPID} {
					data, err := managedSmokeRead(fmt.Sprintf("/proc/%d/stat", pid), 4096)
					stat, valid := providerForkStopParseStat(data)
					joined = joined && pid > 0 && (os.IsNotExist(err) || err == nil && valid && strings.Contains("ZXx", stat.state))
				}
				if !joined {
					t.Error("private tmux server/panes did not join")
				} else {
					_ = os.RemoveAll(root)
					t.Log("private_tmux_joined")
				}
			})
			managedSmokeAwait(t, parent, time.Second, "private_tmux_socket", func(context.Context) bool {
				info, err := os.Lstat(f.tmux)
				return err == nil && info.Mode()&os.ModeSocket != 0
			})
			tmux := func(args ...string) string {
				return strings.TrimSpace(string(managedSmokeCommand(t, parent, "private_tmux_control", time.Second, tmuxPath, append([]string{"-S", f.tmux}, args...)...)))
			}
			tmux("new-session", "-d", "-s", "keep", "sleep 20")
			tmux("new-session", "-d", "-s", "target", "sleep 20")
			keeperPID, _ = strconv.Atoi(tmux("display-message", "-p", "-t", "keep", "#{pane_pid}"))
			selectedPane = tmux("display-message", "-p", "-t", "target", "#{pane_id}")
			var dead string
			_, panePID, dead = providerForkTerminalDisplayTarget(tmux("display-message", "-p", "-t", selectedPane, providerForkTerminalDisplay), selectedPane)
			main, ok := managedSmokeProcessAt(server.Process.Pid)
			if !ok || panePID <= 0 {
				t.Fatal("private tmux identities unavailable")
			}
			image, _ := os.Stat(os.Args[0])
			before := providerForkTerminalBefore(parent, panePID, dead, image, main, f.tmux)
			if mode == "target" {
				tmux("kill-session", "-t", "target")
			} else {
				// Foreground tmux leaves the selected socket inode after joining;
				// the actual capture must categorize its refused connection.
				tmux("kill-server")
				_ = server.Wait()
				waited = true
			}
			managedSmokeAwait(t, parent, time.Second, "private_pane_join", func(context.Context) bool {
				data, err := providerForkStopRead(parent, panePID, "stat", 4096)
				stat, ok := providerForkStopParseStat(data)
				return os.IsNotExist(err) || err == nil && ok && strings.Contains("ZXx", stat.state)
			})
			f.awaitTerminalReady(child, selectedPane, func(ctx context.Context, evidence *providerForkTerminalReadyEvidence) []byte {
				return f.captureTerminal(ctx, tmuxPath, selectedPane, before, evidence)
			})
		} else if mode == "ready" {
			parentDeadline, _ := parent.Deadline()
			for _, normal := range normalScreens {
				first := true
				f.awaitTerminalReady(child, pane, func(ctx context.Context, _ *providerForkTerminalReadyEvidence) []byte {
					deadline, known := ctx.Deadline()
					if !known || !deadline.Equal(parentDeadline) {
						t.Fatal("terminal readiness clipped or renewed the original parent")
					}
					if first {
						first = false
						return []byte(screen)
					}
					return []byte(normal)
				})
			}
		} else {
			f.awaitTerminalReady(child, pane, capture)
		}
		input = true
		return
	}
	t.Run("bounded_projection", func(t *testing.T) {
		var sink providerForkTerminalStderr
		data := bytes.Repeat([]byte("private-stderr-canary"), 400)
		if n, err := sink.Write(data); err != nil || n != len(data) || len(sink.data) != 4096 || sink.category(pane, "private-socket") != "truncated" {
			t.Fatal("stderr prefix did not drain overflow")
		}
		sink = providerForkTerminalStderr{}
		if sink.category(pane, "private-socket") != "empty" {
			t.Fatal("stderr reset retained an earlier attempt")
		}
		for _, text := range []string{"private-stderr-canary", "can't find pane: %other\n", "can't find pane: " + pane + "\nextra\n"} {
			sink = providerForkTerminalStderr{}
			_, _ = sink.Write([]byte(text))
			if sink.category(pane, "private-socket") != "unclassified" {
				t.Fatal("unsupported stderr acquired meaning")
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		target := providerForkTerminalBefore(ctx, os.Getpid(), "0", nil, managedSmokeProcess{}, "private-socket")
		if target.before.Pane.Category != "unavailable" || target.after(ctx, "private-socket").Pane.Category != "unavailable" {
			t.Fatal("spent owner admitted identity reads")
		}
		active, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		data, err := providerForkStopRead(active, os.Getpid(), "stat", 4096)
		stat, ok := providerForkStopParseStat(data)
		if err != nil || !ok {
			t.Fatal("control lifetime unavailable")
		}
		captured := providerForkTerminalProcess{Category: "captured", PID: stat.pid, StartTicks: stat.start}
		if providerForkTerminalCompare(active, providerForkTerminalObservationEnd(active), captured).Category != "same-captured-lifetime" {
			t.Fatal("same captured lifetime unavailable")
		}
		captured.StartTicks++
		if providerForkTerminalCompare(active, providerForkTerminalObservationEnd(active), captured).Category != "different-lifetime" {
			t.Fatal("different lifetime reported as absence")
		}
		captured.PID = 1 << 30
		if providerForkTerminalCompare(active, providerForkTerminalObservationEnd(active), captured).Category != "absent" {
			t.Fatal("missing exact PID reported as unknown")
		}
		var discarded bytes.Buffer
		command := exec.CommandContext(active, "/bin/sh", "-c", "printf private-stderr-canary >&2; printf public-output; exit 7")
		command.Stderr = &discarded
		output, facts, runErr := managedSmokeRun(active, command)
		if runErr == nil || output != nil || discarded.Len() != 0 || !strings.Contains(facts, "exit=7") || strings.Contains(facts, "private-stderr-canary") {
			t.Fatal("default stderr discard changed safe command failure")
		}
	})
	t.Run("display_negatives", func(t *testing.T) {
		for _, invalid := range []string{
			strings.Replace(normalScreens[0], "GPT-5.5", "gpt-5.5", 1),
			strings.Replace(normalScreens[0], "GPT-5.5", "GPT-6", 1),
			strings.Replace(normalScreens[0], " low", " high", 1),
			strings.Replace(normalScreens[0], "GPT-5.5 low", "GPT-5.5 low-extra", 1),
			strings.Replace(normalScreens[2], "← for agents", "← for history", 1),
			strings.Replace(normalScreens[2], "? for shortcuts", "? for shortcuts · extra", 1),
			"Try new model\nUse existing model\nGPT-5.5 low\n? for shortcuts\n",
			"Try new model\nUse existing model\nGPT-5.5 low\n← for agents · ? for shortcuts\n",
			"Error: GPT-5.5 low is unavailable\n? for shortcuts\n",
			"› Explain GPT-5.5 low\nAssistant: GPT-5.5 low\n? for shortcuts\n",
			"  GPT-5.5 low\n› Ask Codex to do anything\n? for shortcuts\n",
		} {
			if providerForkTerminalScreenReady([]byte(invalid)) {
				t.Fatal("non-ready public screen admitted")
			}
		}
	})
	for _, mode := range []string{"command", "wait", "ready", "missing", "target", "socket"} {
		t.Run(mode, func(t *testing.T) {
			directory := t.TempDir()
			if os.Chmod(directory, 0700) != nil {
				t.Fatal("private control directory unavailable")
			}
			if mode == "missing" {
				directory = filepath.Join(directory, "absent")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedProviderForkTerminalReadyEvidence$", "-test.v")
			command.Env = append(os.Environ(), "MANAGED_PROVIDER_TERMINAL_EVIDENCE_CONTROL="+mode, "MANAGED_PROVIDER_NATIVE_EVIDENCE_DIR="+directory)
			output, err := command.CombinedOutput()
			text := string(output)
			if ctx.Err() != nil || command.ProcessState == nil || !strings.Contains(text, "terminal_cleanup_joined") || strings.Contains(text, "Error:") {
				t.Fatal("readiness control or cleanup failed")
			}
			if mode == "ready" {
				if err != nil || strings.Contains(text, "phase=terminal_evidence") {
					t.Fatal("ready path emitted refusal evidence")
				}
			} else {
				original := "phase=terminal_read"
				if mode == "wait" {
					original = "phase=terminal_ready result=deadline_exceeded"
				}
				refusal, handoff, cleanup := strings.Index(text, original), strings.Index(text, "phase=terminal_evidence"), strings.Index(text, "terminal_cleanup_joined")
				if (mode == "target" || mode == "socket") && (!strings.Contains(text, "capture_refusal_verified") || !strings.Contains(text, "private_tmux_joined")) {
					var aid providerForkTerminalReadyEvidence
					data, readErr := os.ReadFile(filepath.Join(directory, "terminal-ready.json"))
					if readErr == nil && json.Unmarshal(data, &aid) == nil && aid.CaptureFailure != nil {
						failure := aid.CaptureFailure
						t.Fatalf("capture refusal control: stderr=%s pane=%s tmux=%s socket=%s projection=%t joins=%t", failure.StderrCategory, failure.After.Pane.Category, failure.After.Tmux.Category, failure.After.Socket, strings.Contains(text, "capture_refusal_verified"), strings.Contains(text, "private_tmux_joined"))
					}
					t.Fatal("capture refusal control lost its projection or owned joins")
				}
				if err == nil || command.ProcessState.ExitCode() != 1 || refusal < 0 || handoff <= refusal || cleanup <= handoff || strings.Contains(text, "--- PASS") || mode != "missing" && mode != "target" && mode != "socket" && !strings.Contains(text, "historical_screen_verified") || mode == "missing" && !strings.Contains(text, "outcome=unavailable") {
					t.Fatal("readiness evidence lost original refusal, sample or cleanup")
				}
			}
			for _, private := range []string{screen, child, pane, directory} {
				if strings.Contains(text, private) {
					t.Fatal("readiness evidence leaked private values")
				}
			}
		})
	}
}

func (f *managedProviderFork) assertControl(slug, root string, before any) {
	f.t.Helper()
	if f.summary(slug).Codex.ThreadID != root || !reflect.DeepEqual(f.threadSnapshot(root), before) {
		f.t.Fatal("explicit control changed")
	}
	status, data, err := f.smoke.http(f.smoke.context(), f.portal, "GET", "/api/codex-providers?session="+slug, nil)
	var view managedProviderForkView
	if err != nil || status != 200 || json.Unmarshal(data, &view) != nil || view.Active != "openai" || view.Inherited {
		f.t.Fatal("explicit control provider changed")
	}
}
func (f *managedProviderFork) close() {
	f.t.Log("phase=provider_cleanup")
	ctx := context.Background()
	accounted := !f.portalUnaccounted
	if f.portalUnaccounted {
		f.t.Error("phase=provider_cleanup portal_owner=unaccounted")
	}
	// Failure reporting never prevents the remaining exact owned joins.
	for _, key := range []string{"provider", "portal"} {
		if err := f.stopOwned(ctx, key); err != nil {
			f.t.Error("phase=provider_cleanup unit=" + key + " " + managedSmokeFailureText(err))
			accounted = false
			if key == "provider" {
				f.t.Log("phase=provider_stop_evidence observation=after_refusal non_atomic=true result=" + f.captureProviderStop())
			}
		}
	}
	if err := f.stopProxy(); err != nil {
		f.t.Error("phase=provider_cleanup " + managedSmokeFailureText(err))
		accounted = false
	}
	for _, key := range []string{"native", "tmux"} {
		if err := f.stopOwned(ctx, key); err != nil {
			f.t.Error("phase=provider_cleanup unit=" + key + " " + managedSmokeFailureText(err))
			accounted = false
		}
	}
	if err := f.cleanupNativeEndpoints(); err != nil {
		f.t.Error("phase=provider_cleanup " + managedSmokeFailureText(err))
		accounted = false
	}
	for _, p := range f.providers {
		if p != nil {
			p.release()
			_ = p.server.Close()
			p.mu.Lock()
			failure := p.failure
			p.mu.Unlock()
			if failure != "" {
				f.t.Error(failure)
				accounted = false
			}
		}
	}
	if f.smoke.canary != nil {
		_ = f.smoke.canary.Close()
	}
	accounted = f.smoke.finalEgress(f.smoke.readCounter, f.t.Error) && accounted
	if !accounted {
		return
	} // Retain private state/unit definitions for uncertain effects.
	// Publish persistent disable and recorded file removals together in the
	// mandatory final reload, after the owners passed their accounting checks.
	if unit := f.units["provider"]; unit != nil {
		if _, err := providerForkSystemctl(ctx, "disable", "--no-reload", unit.name); err != nil {
			f.t.Log("phase=provider_cleanup action=disable_provider " + managedSmokeFailureText(err))
			f.t.Error("phase=provider_cleanup result=unaccounted")
			return
		}
	}
	for _, path := range f.unitFiles {
		if err := os.Remove(path); err != nil {
			f.t.Error("phase=provider_cleanup result=unaccounted")
			return
		}
	}
	if len(f.unitFiles) > 0 {
		reload, cancelReload, err := providerForkFinalReloadContext(f.hard)
		if err == nil {
			_, err = managedSmokeCommandResult(reload, exec.CommandContext(reload, "/run/current-system/sw/bin/systemctl", "--user", "daemon-reload"))
			cancelReload()
		}
		if err != nil {
			f.t.Log("phase=provider_cleanup action=final_reload " + managedSmokeFailureText(err))
			f.t.Error("phase=provider_cleanup result=unaccounted")
			return
		}
	}
	_ = os.RemoveAll(f.smoke.root)
}

func TestManagedProviderForkHistoryRoundTrip(t *testing.T) {
	for _, mode := range []string{"pages", "withheld", "separate_same_id", "delayed_A", "reconnect", "late_reply", "termination", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			operation, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			lateRelease, lateSent := make(chan struct{}), make(chan struct{})
			requests := make(chan uint64, 8)
			peers := make(chan struct{}, 4)
			var connections atomic.Int32
			upstream := threadCommandAppServer(t, func(conn *websocket.Conn) error {
				ordinal := connections.Add(1)
				defer func() { conn.CloseNow(); peers <- struct{}{} }()
				if err := threadCommandHandshake(conn); err != nil {
					return err
				}
				var delayed any
				step := 0
				for {
					req, err := threadCommandReadObject(conn)
					if err != nil {
						return nil
					}
					step++
					method, _ := req["method"].(string)
					if method != "thread/turns/list" && method != "thread/items/list" {
						return errors.New("unexpected nonhistory RPC")
					}
					id := uint64(req["id"].(float64))
					requests <- id
					if mode == "termination" {
						return nil
					}
					if mode == "late_reply" {
						select {
						case <-lateRelease:
						case <-operation.Done():
							return nil
						}
						if err := threadCommandWriteObject(conn, map[string]any{"id": req["id"], "result": map[string]any{"data": []any{}}}); err != nil {
							return err
						}
						close(lateSent)
						continue
					}
					if mode == "withheld" || (mode == "separate_same_id" && ordinal == 1) {
						delayed = req["id"]
						continue
					}
					if mode == "delayed_A" && step == 1 {
						delayed = req["id"]
						continue
					}
					if mode == "delayed_A" && step == 2 {
						if err := threadCommandWriteObject(conn, map[string]any{"id": delayed, "result": map[string]any{"data": []any{map[string]any{"text": "public-late-A"}}}}); err != nil {
							return err
						}
					}
					result := map[string]any{"data": []any{}}
					if mode == "pages" && step == 1 {
						result["nextCursor"] = "public-next"
						result["data"] = []any{map[string]any{"id": "public-page"}}
					}
					if err := threadCommandWriteObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
						return err
					}
				}
			})
			root, err := os.MkdirTemp("/tmp", "prt-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			h := &managedSmokeHarness{t: t, ctx: operation, ordinarySocket: filepath.Join(root, "proxy.sock")}
			f := &managedProviderFork{t: t, smoke: h}
			h.ordinary = f.newOrdinaryClient(h.ordinarySocket)
			h.startProxy(upstream)
			joined := false
			join := func() {
				if joined {
					return
				}
				joined = true
				if err := h.stopProxy(); err != nil {
					t.Error("proxy join failed")
				}
				for i := int32(0); i < connections.Load(); i++ {
					select {
					case <-peers:
					case <-time.After(time.Second):
						t.Error("upstream handler not joined")
					}
				}
			}
			t.Cleanup(join)
			if err := h.ordinary.Ensure(operation); err != nil {
				t.Fatal("client initialization failed")
			}
			read := func(ctx context.Context) (providerForkRoundTripSnapshot, error) {
				scoped, scope := f.historyRoundTrip.begin(ctx)
				_, err := readProviderForkHistory(scoped, &workspacecodex.Client{Client: h.ordinary}, "public-roundtrip-thread")
				f.historyRoundTrip.mu.Lock()
				last := scope.last
				f.historyRoundTrip.mu.Unlock()
				frozen := f.historyRoundTrip.finish(scope, err)
				if err == nil {
					return last, nil
				}
				return frozen, err
			}
			switch mode {
			case "pages":
				facts, err := read(operation)
				if err != nil || facts.write != "complete" || facts.reply != "result" || facts.client != "success" {
					t.Fatal("page exchange not associated", facts, err)
				}
				if len(requests) != 3 {
					t.Fatal("complete reader did not retain exact pagination")
				}
				// A subsequent pre-start cancellation must not borrow that success.
				h.ordinary.Close()
				ctx, cancel := context.WithCancel(operation)
				cancel()
				facts, err = read(ctx)
				if err == nil || facts != providerForkRoundTripUnknown() {
					t.Fatal("pre-start error borrowed prior page", facts)
				}
			case "separate_same_id":
				ctx, cancel := context.WithTimeout(operation, 150*time.Millisecond)
				defer cancel()
				results := make(chan providerForkRoundTripSnapshot, 1)
				go func() { facts, _ := read(ctx); results <- facts }()
				var ordinaryID uint64
				select {
				case ordinaryID = <-requests:
				case <-operation.Done():
					t.Fatal("ordinary request absent")
				}
				other := codex.New(h.ordinarySocket)
				if err := other.Request(operation, "thread/turns/list", nil, nil); err != nil {
					other.Close()
					t.Fatal("independent request failed")
				}
				other.Close()
				select {
				case otherID := <-requests:
					if otherID != ordinaryID {
						t.Fatal("control failed to reuse numeric ID")
					}
				case <-operation.Done():
					t.Fatal("independent request absent")
				}
				var facts providerForkRoundTripSnapshot
				select {
				case facts = <-results:
				case <-operation.Done():
					t.Fatal("ordinary read not joined")
				}
				if facts.write != "complete" || facts.reply != "not_observed" || facts.client != "failed" {
					t.Fatal("independent client contaminated observation", facts)
				}
			case "delayed_A":
				ctx, cancel := context.WithTimeout(operation, 80*time.Millisecond)
				a, err := read(ctx)
				cancel()
				if err == nil || a.reply != "not_observed" {
					t.Fatal("A did not time out with covered observation", a)
				}
				b, err := read(operation)
				if err != nil || b.reply != "result" || b.client != "success" || a.reply != "not_observed" {
					t.Fatal("late A contaminated B", a, b, err)
				}
			case "reconnect":
				a, err := read(operation)
				if err != nil || a.reply != "result" {
					t.Fatal("first connection unobserved")
				}
				h.ordinary.Close()
				h.ordinary = f.newOrdinaryClient(h.ordinarySocket)
				b, err := read(operation)
				if err != nil || b.reply != "result" || connections.Load() != 2 {
					t.Fatal("reconnected handshake did not associate", b)
				}
			case "canceled":
				h.ordinary.Close()
				ctx, cancel := context.WithCancel(operation)
				cancel()
				facts, err := read(ctx)
				if err == nil || facts != providerForkRoundTripUnknown() {
					t.Fatal("cancellation fabricated exchange", facts)
				}
			default:
				ctx, cancel := context.WithTimeout(operation, 80*time.Millisecond)
				defer cancel()
				facts, err := read(ctx)
				if err == nil || facts.write != "complete" || facts.client != "failed" {
					t.Fatal("failed exchange lost independent write", facts)
				}
				if mode == "termination" {
					if facts.termination != "upstream" && facts.termination != "both" {
						t.Fatal("exact pair termination unobserved", facts)
					}
				} else if facts.reply != "not_observed" {
					t.Fatal("withheld reply misclassified", facts)
				}
				if mode == "late_reply" {
					close(lateRelease)
					select {
					case <-lateSent:
					case <-operation.Done():
						t.Fatal("late peer write not joined")
					}
					if facts.reply != "not_observed" {
						t.Fatal("late reply upgraded frozen snapshot")
					}
				}
			}
			join()
			f.historyRoundTrip.mu.Lock()
			defer f.historyRoundTrip.mu.Unlock()
			if f.historyRoundTrip.scope != nil || f.historyRoundTrip.current != nil {
				t.Fatal("observer retained retired scope/context")
			}
		})
	}
}

func TestManagedProviderForkHistoryRoundTripCutoff(t *testing.T) {
	for _, mode := range []string{"cutoff", "overlap", "duplicate_pair", "server_request", "uncovered", "uncovered_positive"} {
		t.Run(mode, func(t *testing.T) {
			o := &providerForkHistoryRoundTrip{}
			parent, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			ctx, scope := o.begin(parent)
			event := codex.RequestObservation{Phase: codex.RequestStarted, WebSocketAccept: strings.Repeat("a", 28), Generation: 1, RequestID: 42, Method: "thread/turns/list"}
			o.observe(ctx, event)
			p := &providerForkHistoryPair{owner: o, accept: event.WebSocketAccept}
			if mode != "uncovered" && mode != "uncovered_positive" {
				p.ready()
			}
			request := []byte(`{"id":42,"method":"thread/turns/list"}`)
			r := p.request(request)
			if r == nil {
				t.Fatal("public control association absent")
			}
			p.complete(r, "write", nil)
			switch mode {
			case "cutoff":
				// Positive write survives; a known observation beyond cutoff is unavailable,
				// not an absence claim. Synthetic cancellation gates no production I/O.
				cancel()
				p.reply([]byte(`{"id":42,"result":{}}`))
			case "overlap":
				o.observe(ctx, event)
			case "duplicate_pair":
				q := &providerForkHistoryPair{owner: o, accept: event.WebSocketAccept}
				q.request(request)
			case "uncovered_positive":
				p.ready()
				p.reply([]byte(`{"id":42,"result":{}}`))
			case "server_request":
				p.reply([]byte(`{"id":42,"method":"public/server/request","result":{}}`))
			}
			event.Phase = codex.RequestFinished
			event.Failed = true
			o.observe(ctx, event)
			facts := o.finish(scope, context.DeadlineExceeded)
			if mode == "cutoff" {
				if facts.write != "complete" || facts.reply != "unavailable" {
					t.Fatal("cutoff overwrote positive facts or invented absence", facts)
				}
			} else if mode == "uncovered" {
				if facts.write != "complete" || facts.reply != "unavailable" {
					t.Fatal("uncovered window became absent reply", facts)
				}
			} else if mode == "uncovered_positive" {
				if facts.reply != "result" {
					t.Fatal("independent positive reply lost", facts)
				}
			} else if mode == "server_request" {
				if facts.reply != "not_observed" {
					t.Fatal("server request became reply", facts)
				}
			} else if facts.write != "unavailable" || facts.reply != "unavailable" {
				t.Fatal("ambiguous association accepted", facts)
			}
			if r.ctx != nil || r.accept != "" || r.id != 0 || r.scope != nil {
				t.Fatal("retired record kept private identity/context")
			}
		})
	}
}

const nativeHistorySeed = "NATIVE_HISTORY_SEED_USER"
const nativeHistoryAnswer = "NATIVE_HISTORY_SEED_ANSWER"
const nativeHistoryHeldInput = "NATIVE_HISTORY_HELD_USER"

// A single synthetic request per route. The created event is on the wire before
// the B hold is admitted; releasing it completes that original response only.
type nativeHistoryProvider struct {
	mu                                sync.Mutex
	server                            *httptest.Server
	counts                            [2]int
	fault, active, completed, closing bool
	held                              context.Context
	entered, release, exited          chan struct{}
	once                              sync.Once
}

func newNativeHistoryProvider(ctx context.Context) *nativeHistoryProvider {
	p := &nativeHistoryProvider{entered: make(chan struct{}), release: make(chan struct{}), exited: make(chan struct{})}
	p.server = httptest.NewUnstartedServer(http.HandlerFunc(p.serveHTTP))
	p.server.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	p.server.Config.ReadHeaderTimeout = time.Second
	p.server.Start()
	return p
}
func (p *nativeHistoryProvider) unblock() { p.once.Do(func() { close(p.release) }) }
func (p *nativeHistoryProvider) state() (bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	live := p.active && p.held != nil && p.held.Err() == nil && !p.completed && !p.fault
	select {
	case <-p.release:
		live = false
	default:
	}
	return live, p.counts == [2]int{1, 1} && !p.fault
}
func (p *nativeHistoryProvider) close(ctx context.Context) bool {
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.unblock()
	p.server.CloseClientConnections()
	joined := make(chan struct{})
	go func() { p.server.Close(); close(joined) }()
	select {
	case <-joined:
		return true
	case <-ctx.Done():
		return false
	}
}
func nativeHistoryMessages(input []map[string]any) ([3]int, bool) {
	var counts [3]int
	for _, item := range input {
		kind, _ := item["type"].(string)
		if kind == "function_call" || kind == "function_call_output" {
			return counts, false
		}
		role, _ := item["role"].(string)
		if role != "user" && role != "assistant" {
			continue
		}
		content, _ := item["content"].([]any)
		for _, raw := range content {
			part, _ := raw.(map[string]any)
			text, _ := part["text"].(string)
			for i, marker := range []string{nativeHistorySeed, nativeHistoryAnswer, nativeHistoryHeldInput} {
				if strings.Contains(text, marker) {
					if (i == 1) != (role == "assistant") || text != marker {
						return counts, false
					}
					counts[i]++
				}
			}
		}
	}
	return counts, true
}
func (p *nativeHistoryProvider) serveHTTP(w http.ResponseWriter, r *http.Request) {
	route := -1
	if r.URL.Path == "/A/v1/responses" {
		route = 0
	}
	if r.URL.Path == "/B/v1/responses" {
		route = 1
	}
	var request struct {
		Model     string
		Reasoning struct{ Effort string }
		Input     []map[string]any
	}
	data, readErr := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	decoder := json.NewDecoder(bytes.NewReader(data))
	valid := readErr == nil && len(data) <= 1<<20 && decoder.Decode(&request) == nil && decoder.Decode(new(any)) == io.EOF
	markers, shape := nativeHistoryMessages(request.Input)
	want := [3]int{1, 0, 0}
	if route == 1 {
		want = [3]int{1, 1, 1}
	}
	p.mu.Lock()
	if route >= 0 {
		p.counts[route]++
	}
	valid = valid && shape && r.Method == http.MethodPost && route >= 0 && request.Model == "gpt-5.5" && request.Reasoning.Effort == "low" && markers == want && !p.closing
	if route >= 0 {
		valid = valid && p.counts[route] == 1
	}
	if !valid {
		p.fault = true
	}
	p.mu.Unlock()
	if !valid {
		http.Error(w, "synthetic request refused", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(value any) bool {
		data, _ := json.Marshal(value)
		_, err := fmt.Fprintf(w, "data: %s\n\n", data)
		return err == nil
	}
	if !event(map[string]any{"type": "response.created", "response": map[string]any{"id": "native-history-response"}}) || http.NewResponseController(w).Flush() != nil {
		return
	}
	if route == 1 {
		p.mu.Lock()
		p.active = true
		p.held = r.Context()
		p.mu.Unlock()
		close(p.entered)
		defer func() {
			p.mu.Lock()
			p.active, p.held = false, nil
			p.mu.Unlock()
			close(p.exited)
		}()
		select {
		case <-p.release:
		case <-r.Context().Done():
			return
		}
	}
	answer := nativeHistoryAnswer
	if route == 1 {
		answer = "native-history-held-complete"
	}
	if !event(map[string]any{"type": "response.output_item.done", "item": map[string]any{"type": "message", "role": "assistant", "id": "native-history-answer", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": answer}}}}) {
		return
	}
	if !event(map[string]any{"type": "response.completed", "response": map[string]any{"id": "native-history-response", "usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}}) {
		return
	}
	if route == 1 {
		p.mu.Lock()
		p.completed = true
		p.mu.Unlock()
	}
}

type nativeHistoryPage struct {
	Data *[]json.RawMessage `json:"data"`
	Next *string            `json:"nextCursor"`
}
type nativeHistorySeedProof struct{ turn string }

// Exact seed semantics are checked on decoded messages, never substring matches
// against instructions, diagnostics or other turn content. Active-page presence
// is optional: admitted turn plus the live provider hold owns that precondition.
func nativeHistoryValidatePage(ctx context.Context, page nativeHistoryPage, seed nativeHistorySeedProof, activeID string) (string, string) {
	if managedSmokeExpired(ctx) != nil {
		return "late", "unavailable"
	}
	if page.Data == nil || len(*page.Data) > 2 || page.Next != nil {
		return "invalid_page", "unavailable"
	}
	found := 0
	active := "absent"
	for _, raw := range *page.Data {
		var turn struct {
			ID, Status string
			Items      []map[string]any
		}
		if json.Unmarshal(raw, &turn) != nil || turn.ID == "" {
			return "invalid_page", "unavailable"
		}
		if turn.ID == seed.turn {
			found++
			if turn.Status != "completed" {
				return "seed_incomplete", "unavailable"
			}
			users, answers := 0, 0
			for _, item := range turn.Items {
				switch item["type"] {
				case "userMessage":
					content, _ := item["content"].([]any)
					for _, raw := range content {
						part, _ := raw.(map[string]any)
						if part["text"] == nativeHistorySeed {
							users++
						} else {
							return "seed_changed", "unavailable"
						}
					}
				case "agentMessage":
					if item["text"] == nativeHistoryAnswer {
						answers++
					} else {
						return "seed_changed", "unavailable"
					}
				}
			}
			if users != 1 || answers != 1 {
				return "seed_changed", "unavailable"
			}
		} else if activeID != "" && turn.ID == activeID {
			if active != "absent" {
				return "invalid_page", "unavailable"
			}
			switch turn.Status {
			case "inProgress":
				active = "in_progress"
			case "completed", "interrupted", "failed":
				active = turn.Status
			default:
				return "invalid_page", "unavailable"
			}
		} else {
			return "invalid_page", "unavailable"
		}
	}
	if found == 0 {
		return "seed_missing", active
	}
	if found != 1 {
		return "seed_duplicate", active
	}
	if managedSmokeExpired(ctx) != nil {
		return "late", "unavailable"
	}
	return "valid", active
}

type nativeHistoryReadParams struct {
	Thread    string `json:"threadId"`
	Limit     int    `json:"limit"`
	Direction string `json:"sortDirection"`
	View      string `json:"itemsView"`
}
type nativeHistoryReadResult struct {
	rpc, validation, active, delivery string
	proxy                             providerForkRoundTripSnapshot
}

func nativeHistoryRead(ctx context.Context, client *codex.Client, delivery *providerForkHistoryDelivery, observer *providerForkHistoryRoundTrip, params nativeHistoryReadParams, seed nativeHistorySeedProof, active string) nativeHistoryReadResult {
	delivery.begin(ctx)
	var scope *providerForkHistoryScope
	if observer != nil {
		ctx, scope = observer.begin(ctx)
	}
	var page nativeHistoryPage
	err := client.Request(ctx, "thread/turns/list", params, &page)
	_, firstHop := delivery.finish(err)
	// The unchanged delivery helper reports typed transport failures only.
	// Unavailable on success is unreported telemetry, not an incomplete write.
	result := nativeHistoryReadResult{rpc: managedSmokeRPCFailure(ctx, err), validation: "rpc_failed", active: "unavailable", delivery: firstHop, proxy: providerForkRoundTripUnknown()}
	if scope != nil {
		observer.mu.Lock()
		last := scope.last
		observer.mu.Unlock()
		result.proxy = observer.finish(scope, err)
		if err == nil {
			result.proxy = last
		}
	}
	if err == nil {
		result.validation, result.active = nativeHistoryValidatePage(ctx, page, seed, active)
	}
	return result
}

// Only the two intentional measured reads share this start barrier/deadline.
// A failed leg never cancels its sibling; both goroutines join before return.
func nativeHistoryPair(ctx context.Context, reads [2]func(context.Context) nativeHistoryReadResult) ([2]nativeHistoryReadResult, error) {
	var results [2]nativeHistoryReadResult
	deadline := time.Now().Add(3 * time.Second)
	if end, ok := ctx.Deadline(); !ok || end.Before(deadline) || managedSmokeExpired(ctx) != nil {
		return results, errors.New("paired budget unavailable")
	}
	start := make(chan struct{})
	done := make(chan struct {
		index  int
		result nativeHistoryReadResult
	}, 2)
	calls := [2]context.Context{}
	stops := [2]context.CancelFunc{}
	for i := range calls {
		calls[i], stops[i] = context.WithDeadline(ctx, deadline)
		defer stops[i]()
	}
	var workers sync.WaitGroup
	workers.Add(len(reads))
	for i := range reads {
		go func(i int) {
			defer workers.Done()
			<-start
			done <- struct {
				index  int
				result nativeHistoryReadResult
			}{i, reads[i](calls[i])}
		}(i)
	}
	close(start)
	for range reads {
		r := <-done
		results[r.index] = r.result
	}
	workers.Wait()
	return results, nil
}

type nativeHistoryLifecycle struct {
	Thread                                                     struct{ ID, Cwd, ForkedFromID string }
	Model, ModelProvider, ReasoningEffort, ApprovalPolicy, Cwd string
	Sandbox                                                    map[string]any
}

func nativeHistoryLifecycleValid(r nativeHistoryLifecycle, cwd, provider, parent, wantID string) bool {
	return r.Thread.ID != "" && r.Thread.ID != parent && (wantID == "" || r.Thread.ID == wantID) && r.Thread.Cwd == cwd && r.Thread.ForkedFromID == parent && r.Cwd == cwd && r.Model == "gpt-5.5" && r.ModelProvider == provider && r.ReasoningEffort == "low" && r.ApprovalPolicy == "never" && r.Sandbox["type"] == "readOnly"
}
func nativeHistoryAwaitSeed(ctx context.Context, c *codex.Client, id string, seed nativeHistorySeedProof) error {
	return managedSmokeWait(ctx, 8*time.Second, func(parent context.Context) (bool, error) {
		read, stop := context.WithTimeout(parent, 3*time.Second)
		history, err := readProviderForkHistory(read, &workspacecodex.Client{Client: c}, id)
		if err != nil {
			var transport *codex.TransportError
			retry := errors.As(err, &transport) && managedSmokeExpired(parent) == nil && managedSmokeExpired(ctx) == nil
			stop()
			if retry {
				return false, nil
			}
			return false, managedSmokeFailure("seed_read_refused")
		}
		state, _ := nativeHistoryValidatePage(read, nativeHistoryPage{Data: &history.Turns}, seed, "")
		stop()
		if state == "seed_missing" || state == "seed_incomplete" {
			return false, nil
		}
		if state != "valid" {
			return false, managedSmokeFailure("seed_history_invalid")
		}
		idle, done := context.WithTimeout(parent, time.Second)
		defer done()
		return c.RequireThreadTurnsIdle(idle, id) == nil, nil
	})
}

// One all-0.172 native state and one held turn, with simultaneous independent
// direct/proxy reads. Both-pass ends this branch as bounded non-reproduction;
// it neither explains nor qualifies the managed recovery/TUI/full scenario.
func TestManagedProviderForkNativeHistoryResponse(t *testing.T) {
	operation, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	const selected = "/nix/store/k1jbc6a7g28vf74i7hxq2q2i3i8kcg3d-dev-workspace-0.2.0/libexec/codex/libexec/codex/bin/codex"
	binary := os.Getenv("LIVE_SWITCH_CODEX")
	if binary != selected {
		t.Fatal("phase=native_history_setup prerequisite=selected_binary")
	}
	image, err := providerForkVerifyNativeImage(binary, managedSmokeNativeHash)
	if err != nil {
		t.Fatal("phase=native_history_setup prerequisite=native_image")
	}
	if source, err := os.Stat("/nix/store/06gr2x0sp5fzjjybbwkf6ngd72ssbszg-source"); err != nil || !source.IsDir() {
		t.Fatal("phase=native_history_setup prerequisite=native_source")
	}
	root, err := os.MkdirTemp("/tmp", "nhr-")
	if err != nil {
		t.Fatal("phase=native_history_setup prerequisite=private_state")
	}
	home, cwd, socket := filepath.Join(root, "home"), filepath.Join(root, "work"), filepath.Join(root, "native.sock")
	var provider *nativeHistoryProvider
	var command *exec.Cmd
	var main managedSmokeProcess
	var waitDone chan struct{}
	var clients [3]*codex.Client
	var harness *managedSmokeHarness
	// Cleanup has one Wait owner and one separate bounded tail. Unknown ownership
	// never licenses another process signal or removal of uncertain private state.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		accounted := true
		if provider != nil {
			provider.unblock()
		}
		cancel()
		for _, c := range clients {
			if c != nil {
				c.Close()
			}
		}
		if harness != nil {
			proxyJoined := make(chan error, 1)
			go func() { proxyJoined <- harness.stopProxy() }()
			select {
			case err := <-proxyJoined:
				if err != nil {
					accounted = false
					t.Error("phase=native_history_cleanup proxy=unaccounted")
				}
			case <-cleanup.Done():
				accounted = false
				t.Error("phase=native_history_cleanup proxy=unjoined")
			}
		}
		if provider != nil {
			if !provider.close(cleanup) {
				accounted = false
				t.Error("phase=native_history_cleanup provider=unjoined")
			}
			provider.mu.Lock()
			unexpected := provider.fault || provider.counts[0] > 1 || provider.counts[1] > 1
			provider.mu.Unlock()
			if unexpected {
				accounted = false
				t.Error("phase=native_history_cleanup provider=unexpected_requests")
			}
		}
		if command != nil && command.Process != nil {
			select {
			case <-waitDone:
			default:
				if current, live := managedSmokeProcessAt(command.Process.Pid); live && current == main && main.processGroup == main.pid {
					_ = syscall.Kill(-main.processGroup, syscall.SIGTERM)
				} else {
					_ = command.Process.Signal(syscall.SIGTERM)
				}
				grace := time.NewTimer(2 * time.Second)
				select {
				case <-waitDone:
					if !grace.Stop() {
						select {
						case <-grace.C:
						default:
						}
					}
				case <-cleanup.Done():
					_ = command.Process.Kill()
				case <-grace.C:
					if current, live := managedSmokeProcessAt(command.Process.Pid); live && current == main && main.processGroup == main.pid {
						_ = syscall.Kill(-main.processGroup, syscall.SIGKILL)
					} else {
						_ = command.Process.Kill()
					}
				}
			}
			select {
			case <-waitDone:
			case <-cleanup.Done():
				accounted = false
				t.Error("phase=native_history_cleanup native=unjoined")
			}
			if main.pid == 0 || !managedSmokeGroupEmpty(main) {
				accounted = false
				t.Error("phase=native_history_cleanup group=unaccounted")
			}
		}
		if accounted {
			if os.RemoveAll(root) != nil {
				t.Error("phase=native_history_cleanup state=unremoved")
			}
		} else {
			t.Error("phase=native_history_cleanup state=retained")
		}
	})
	for _, dir := range []string{home, cwd, filepath.Join(root, "config"), filepath.Join(root, "state"), filepath.Join(root, "cache")} {
		if os.MkdirAll(dir, 0700) != nil {
			t.Fatal("phase=native_history_setup prerequisite=private_directories")
		}
	}
	provider = newNativeHistoryProvider(operation)
	config := "model_provider=\"A\"\nmodel=\"gpt-5.5\"\nmodel_reasoning_effort=\"low\"\napproval_policy=\"never\"\nsandbox_mode=\"read-only\"\n[shell_environment_policy]\ninherit=\"none\"\n"
	for _, route := range []string{"A", "B"} {
		config += "[model_providers." + route + "]\nname=" + strconv.Quote(route) + "\nbase_url=" + strconv.Quote(provider.server.URL+"/"+route+"/v1") + "\nwire_api=\"responses\"\nsupports_websockets=false\nrequires_openai_auth=false\nrequest_max_retries=0\nstream_max_retries=0\n"
	}
	if os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600) != nil {
		t.Fatal("phase=native_history_setup prerequisite=private_config")
	}
	startup, stopStartup := context.WithTimeout(operation, 10*time.Second)
	defer stopStartup()
	command = exec.Command(binary, "app-server", "--strict-config", "--listen", "unix://"+socket)
	command.Dir = cwd
	command.Stdout, command.Stderr = io.Discard, io.Discard
	command.Env = []string{"PATH=/run/current-system/sw/bin", "HOME=" + home, "CODEX_HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(root, "config"), "XDG_STATE_HOME=" + filepath.Join(root, "state"), "XDG_CACHE_HOME=" + filepath.Join(root, "cache"), "CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED=1"}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if command.Start() != nil {
		command = nil
		t.Fatal("phase=native_history_setup prerequisite=native_launch")
	}
	waitDone = make(chan struct{})
	go func() { _ = command.Wait(); close(waitDone) }()
	var live bool
	main, live = managedSmokeProcessAt(command.Process.Pid)
	if !live || main.processGroup != main.pid || !image.matches(fmt.Sprintf("/proc/%d/exe", main.pid)) {
		t.Fatal("phase=native_history_setup prerequisite=owned_native_image")
	}
	directDelivery := &providerForkHistoryDelivery{}
	harness = &managedSmokeHarness{t: t, ctx: operation, ordinarySocket: filepath.Join(root, "proxy.sock")}
	fixture := &managedProviderFork{t: t, smoke: harness}
	clients[0] = codex.New(socket)
	clients[1] = codex.NewWithOptions(socket, codex.ClientOptions{DeliveryObserver: directDelivery.observe})
	clients[2] = fixture.newOrdinaryClient(harness.ordinarySocket)
	harness.ordinary = clients[2]
	harness.startProxy(socket)
	err = managedSmokeWait(startup, 0, func(context.Context) (bool, error) {
		select {
		case <-waitDone:
			return false, errors.New("native exited")
		default:
		}
		info, err := os.Stat(socket)
		return err == nil && info.Mode()&os.ModeSocket != 0, nil
	})
	if err == nil {
		for _, c := range clients {
			if err = c.Ensure(startup); err != nil {
				break
			}
		}
	}
	stopStartup()
	if err != nil {
		t.Fatal("phase=native_history_setup prerequisite=native_startup")
	}
	settings := func(provider string) map[string]any {
		return map[string]any{"cwd": cwd, "model": "gpt-5.5", "modelProvider": provider, "approvalPolicy": "never", "sandbox": "read-only", "config": map[string]any{"model_reasoning_effort": "low", "shell_environment_policy": map[string]any{"inherit": "none"}}}
	}
	var parent nativeHistoryLifecycle
	if clients[0].Request(operation, "thread/start", settings("A"), &parent) != nil || !nativeHistoryLifecycleValid(parent, cwd, "A", "", "") {
		t.Fatal("phase=native_history_setup prerequisite=parent")
	}
	if clients[0].SetName(operation, parent.Thread.ID, "Native history parent") != nil {
		t.Fatal("phase=native_history_setup prerequisite=parent_name")
	}
	metadata := func(id, parent, provider string) bool {
		var m struct {
			Thread struct{ ID, Cwd, ForkedFromID, ModelProvider, HistoryMode string }
		}
		return clients[0].Request(operation, "thread/read", map[string]any{"threadId": id, "includeTurns": false}, &m) == nil && m.Thread.ID == id && m.Thread.Cwd == cwd && m.Thread.ForkedFromID == parent && m.Thread.ModelProvider == provider && m.Thread.HistoryMode == "paginated"
	}
	if !metadata(parent.Thread.ID, "", "A") {
		t.Fatal("phase=native_history_setup prerequisite=parent_metadata")
	}
	turn := func(id, input string) (string, bool) {
		var r struct{ Turn struct{ ID, Status string } }
		err := clients[0].Request(operation, "turn/start", map[string]any{"threadId": id, "input": []any{map[string]any{"type": "text", "text": input}}, "model": "gpt-5.5", "effort": "low", "approvalPolicy": "never", "sandboxPolicy": map[string]any{"type": "readOnly"}}, &r)
		return r.Turn.ID, err == nil && r.Turn.ID != "" && r.Turn.Status == "inProgress"
	}
	seedID, admitted := turn(parent.Thread.ID, nativeHistorySeed)
	if !admitted {
		t.Fatal("phase=native_history_setup prerequisite=seed_admission")
	}
	seed := nativeHistorySeedProof{turn: seedID}
	if nativeHistoryAwaitSeed(operation, clients[0], parent.Thread.ID, seed) != nil {
		t.Fatal("phase=native_history_setup prerequisite=completed_seed")
	}
	forkParams := settings("B")
	forkParams["threadId"], forkParams["excludeTurns"] = parent.Thread.ID, true
	var fork nativeHistoryLifecycle
	if clients[0].Request(operation, "thread/fork", forkParams, &fork) != nil || !nativeHistoryLifecycleValid(fork, cwd, "B", parent.Thread.ID, "") {
		t.Fatal("phase=native_history_setup prerequisite=fork")
	}
	resume := settings("B")
	resume["threadId"], resume["excludeTurns"] = fork.Thread.ID, true
	var loaded nativeHistoryLifecycle
	if clients[0].Request(operation, "thread/resume", resume, &loaded) != nil || !nativeHistoryLifecycleValid(loaded, cwd, "B", parent.Thread.ID, fork.Thread.ID) || !metadata(fork.Thread.ID, parent.Thread.ID, "B") {
		t.Fatal("phase=native_history_setup prerequisite=child_resume")
	}
	ids, err := clients[0].LoadedThreadIDs(operation)
	if err != nil || !slices.Contains(ids, fork.Thread.ID) || nativeHistoryAwaitSeed(operation, clients[0], fork.Thread.ID, seed) != nil {
		t.Fatal("phase=native_history_setup prerequisite=loaded_inherited_seed")
	}
	active, admitted := turn(fork.Thread.ID, nativeHistoryHeldInput)
	if !admitted {
		t.Fatal("phase=native_history_setup prerequisite=held_admission")
	}
	select {
	case <-provider.entered:
	case <-operation.Done():
		t.Fatal("phase=native_history_setup prerequisite=provider_hold")
	}
	if held, counts := provider.state(); !held || !counts {
		t.Fatal("phase=native_history_setup prerequisite=held_state")
	}
	params := nativeHistoryReadParams{fork.Thread.ID, 100, "asc", "full"}
	results, err := nativeHistoryPair(operation, [2]func(context.Context) nativeHistoryReadResult{
		func(ctx context.Context) nativeHistoryReadResult {
			return nativeHistoryRead(ctx, clients[1], directDelivery, nil, params, seed, active)
		},
		func(ctx context.Context) nativeHistoryReadResult {
			return nativeHistoryRead(ctx, clients[2], fixture.historyDelivery, fixture.historyRoundTrip, params, seed, active)
		},
	})
	if err != nil {
		t.Fatal("phase=native_history_setup prerequisite=paired_budget")
	}
	held, counts := provider.state()
	result := "both_pass_non_reproduction"
	if !held || !counts {
		result = "held_state_lost"
	} else if results[0].validation != "valid" || results[1].validation != "valid" {
		result = "paired_refusal"
	}
	t.Logf("phase=native_history_pair result=%s direct={%s validation=%s active=%s delivery=%s} proxy={%s validation=%s active=%s delivery=%s %s}", result, results[0].rpc, results[0].validation, results[0].active, results[0].delivery, results[1].rpc, results[1].validation, results[1].active, results[1].delivery, results[1].proxy)
	provider.unblock()
	if result != "both_pass_non_reproduction" {
		t.Fatal("phase=native_history_pair result=" + result)
	}
}

func TestManagedProviderForkNativeHistoryProvider(t *testing.T) {
	for _, mode := range []string{"release", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			provider := newNativeHistoryProvider(ctx)
			t.Cleanup(func() {
				cancel()
				cleanup, done := context.WithTimeout(context.Background(), time.Second)
				defer done()
				if !provider.close(cleanup) {
					t.Error("synthetic provider not joined")
				}
			})
			request := func(route string, held bool, call context.Context) *http.Response {
				input := []map[string]any{{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": nativeHistorySeed}}}}
				if held {
					input = append(input, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": nativeHistoryAnswer}}}, map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": nativeHistoryHeldInput}}})
				}
				raw, _ := json.Marshal(map[string]any{"model": "gpt-5.5", "reasoning": map[string]any{"effort": "low"}, "input": input})
				req, _ := http.NewRequestWithContext(call, http.MethodPost, provider.server.URL+"/"+route+"/v1/responses", bytes.NewReader(raw))
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal("synthetic HTTP request failed")
				}
				return resp
			}
			seed := request("A", false, ctx)
			body, err := io.ReadAll(io.LimitReader(seed.Body, 4096))
			seed.Body.Close()
			if err != nil || !bytes.Contains(body, []byte(`"response.completed"`)) {
				t.Fatal("seed SSE did not complete")
			}
			call, stop := context.WithCancel(ctx)
			defer stop()
			held := request("B", true, call)
			defer held.Body.Close()
			scanner := bufio.NewScanner(held.Body)
			if !scanner.Scan() || !strings.Contains(scanner.Text(), `"response.created"`) {
				t.Fatal("created event not actually flushed")
			}
			select {
			case <-provider.entered:
			case <-ctx.Done():
				t.Fatal("provider hold not entered")
			}
			if live, counts := provider.state(); !live || !counts {
				t.Fatal("invalid held/count precondition")
			}
			provider.mu.Lock()
			completed := provider.completed
			provider.mu.Unlock()
			if completed {
				t.Fatal("completion published while held")
			}
			drained := make(chan []string, 1)
			readerDone := make(chan struct{})
			go func() {
				defer close(readerDone)
				var events []string
				for scanner.Scan() {
					line := scanner.Text()
					if strings.HasPrefix(line, "data: ") {
						var event struct{ Type string }
						if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil {
							events = append(events, event.Type)
						}
					}
				}
				drained <- events
			}()
			t.Cleanup(func() {
				stop()
				held.Body.Close()
				select {
				case <-readerDone:
				case <-time.After(time.Second):
					t.Error("synthetic HTTP reader not joined")
				}
			})
			select {
			case <-drained:
				t.Fatal("held stream ended before release/cancellation")
			default:
			}
			if mode == "release" {
				provider.unblock()
			} else {
				stop()
			}
			var events []string
			select {
			case events = <-drained:
			case <-ctx.Done():
				t.Fatal("HTTP reader not joined")
			}
			select {
			case <-provider.exited:
			case <-ctx.Done():
				t.Fatal("held provider handler not joined")
			}
			if slices.Contains(events, "response.completed") != (mode == "release") {
				t.Fatal("stream completion differs from hold disposition")
			}
			if _, counts := provider.state(); !counts {
				t.Fatal("request counts changed unexpectedly")
			}
			extra := request("A", false, ctx)
			extra.Body.Close()
			if extra.StatusCode != http.StatusBadRequest {
				t.Fatal("additional model request not refused")
			}
		})
	}
}

func TestManagedProviderForkNativeHistoryValidation(t *testing.T) {
	seed := nativeHistorySeedProof{turn: "public-seed-turn"}
	base := map[string]any{"id": seed.turn, "status": "completed", "items": []any{map[string]any{"type": "userMessage", "content": []any{map[string]any{"type": "text", "text": nativeHistorySeed}}}, map[string]any{"type": "agentMessage", "text": nativeHistoryAnswer}}}
	for _, mode := range []string{"valid", "missing", "wrong", "duplicate", "cursor", "late", "active", "no_data"} {
		t.Run(mode, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			data := []json.RawMessage{raw}
			page := nativeHistoryPage{Data: &data}
			switch mode {
			case "missing":
				data = nil
			case "wrong":
				data[0] = bytes.Replace(raw, []byte(nativeHistoryAnswer), []byte("public-wrong-answer"), 1)
			case "duplicate":
				data = append(data, raw)
			case "cursor":
				cursor := "public-next"
				page.Next = &cursor
			case "no_data":
				page.Data = nil
			case "active":
				data = append(data, json.RawMessage(`{"id":"public-active","status":"inProgress","items":[]}`))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "late" {
				cancel()
			}
			state, active := nativeHistoryValidatePage(ctx, page, seed, "public-active")
			if (state == "valid") != (mode == "valid" || mode == "active") {
				t.Fatal("page validator accepted/refused wrong finite case")
			}
			if mode == "active" && active != "in_progress" {
				t.Fatal("active status not categorical")
			}
		})
	}
}

func TestManagedProviderForkNativeHistoryPairOwnership(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	entered := make(chan time.Time, 2)
	release := make(chan struct{})
	finished := make(chan struct{})
	var results [2]nativeHistoryReadResult
	var err error
	go func() {
		defer close(finished)
		results, err = nativeHistoryPair(ctx, [2]func(context.Context) nativeHistoryReadResult{
			func(call context.Context) nativeHistoryReadResult {
				deadline, _ := call.Deadline()
				entered <- deadline
				return nativeHistoryReadResult{validation: "rpc_failed"}
			},
			func(call context.Context) nativeHistoryReadResult {
				deadline, _ := call.Deadline()
				entered <- deadline
				select {
				case <-release:
				case <-call.Done():
				}
				return nativeHistoryReadResult{validation: managedSmokeContextResult(call.Err())}
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("paired control owner not joined")
		}
	})
	first, second := <-entered, <-entered
	if !first.Equal(second) {
		close(release)
		<-finished
		t.Fatal("pair deadlines differ")
	}
	select {
	case <-finished:
		t.Fatal("first refusal canceled or failed to join sibling")
	default:
	}
	close(release)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("paired workers not joined")
	}
	if err != nil || results[0].validation != "rpc_failed" || results[1].validation != "active" {
		t.Fatal("sibling outcome changed after first refusal")
	}
	short, stop := context.WithCancel(ctx)
	stop()
	calls := 0
	if _, err := nativeHistoryPair(short, [2]func(context.Context) nativeHistoryReadResult{func(context.Context) nativeHistoryReadResult { calls++; return nativeHistoryReadResult{} }, func(context.Context) nativeHistoryReadResult { calls++; return nativeHistoryReadResult{} }}); err == nil || calls != 0 {
		t.Fatal("spent parent admitted paired reads")
	}
}

// Private runtime text contract, verified by the actual selected Go/websocket
// controls below. This is not a public goroutine-ID API or a portable profiler.
// The owner captures only its own complete header once, before traffic.
type providerForkReturnPosition struct {
	id, step uint64
	phase    string
}
type providerForkFailedReturn struct {
	pair            *providerForkHistoryPair
	bound, finished providerForkReturnPosition
}
type providerForkWaitSnapshot struct{ wait, span string }

func (s providerForkWaitSnapshot) String() string {
	return "proxy_wait=" + s.wait + " proxy_wait_span=" + s.span + " proxy_wait_evidence=post_refusal_stack_not_continuous"
}
func providerForkWaitUnavailable() providerForkWaitSnapshot {
	return providerForkWaitSnapshot{"unavailable", "unavailable"}
}
func providerForkStackHeader(line []byte) (uint64, string, bool) {
	tail, ok := bytes.CutPrefix(line, []byte("goroutine "))
	if !ok {
		return 0, "", false
	}
	number, rest, ok := bytes.Cut(tail, []byte(" ["))
	if !ok || !bytes.HasSuffix(rest, []byte("]:")) {
		return 0, "", false
	}
	id, err := strconv.ParseUint(string(number), 10, 64)
	state := string(rest[:len(rest)-2])
	switch state {
	case "running", "runnable", "IO wait", "select", "semacquire", "sync.Mutex.Lock":
	default:
		return id, state, false
	}
	return id, state, err == nil && id != 0
}
func (p *providerForkHistoryPair) returnOwner() {
	var buffer [512]byte
	n := runtime.Stack(buffer[:], false)
	line, _, complete := bytes.Cut(buffer[:n], []byte("\n"))
	id, _, ok := providerForkStackHeader(line)
	clear(buffer[:])
	if !complete || !ok {
		id = 0
	}
	p.owner.mu.Lock()
	defer p.owner.mu.Unlock()
	p.returning = providerForkReturnPosition{id: id, step: 1, phase: "between"}
}
func (p *providerForkHistoryPair) endReturnLocked() {
	p.returning.id = 0
	p.returning.phase = "ended"
	if p.returning.step != ^uint64(0) {
		p.returning.step++
	}
}
func (p *providerForkHistoryPair) returnStep(phase string) {
	p.owner.mu.Lock()
	defer p.owner.mu.Unlock()
	if p.returning.phase == "ended" {
		return
	}
	if phase == "ended" || p.returning.step == ^uint64(0) {
		p.endReturnLocked()
		return
	}
	p.returning.step++
	p.returning.phase = phase
}
func (r *providerForkFailedReturn) capture(ctx context.Context) providerForkWaitSnapshot {
	if r == nil {
		return providerForkWaitUnavailable()
	}
	defer func() { *r = providerForkFailedReturn{} }()
	if r.pair == nil || managedSmokeExpired(ctx) != nil {
		return providerForkWaitUnavailable()
	}
	p := r.pair
	p.owner.mu.Lock()
	before := p.returning
	p.owner.mu.Unlock()
	if before.id == 0 || before.phase == "ended" || before.id != r.bound.id || before.id != r.finished.id {
		return providerForkWaitUnavailable()
	}
	// ONE synchronous stop-the-world call only after terminal original refusal.
	// Fixed memory/count is bounded; elapsed cost is neither cancellable nor given
	// an invented wall bound. No I/O, memory lock, goroutine or renewed budget here.
	if managedSmokeExpired(ctx) != nil {
		return providerForkWaitUnavailable()
	}
	var buffer [256 * 1024]byte
	n := runtime.Stack(buffer[:], true)
	p.owner.mu.Lock()
	after := p.returning
	p.owner.mu.Unlock()
	result := providerForkWaitUnavailable()
	if managedSmokeExpired(ctx) == nil {
		result = providerForkClassifyWait(buffer[:n], n == len(buffer), *r, before, after)
	}
	clear(buffer[:])
	return result
}
func providerForkClassifyWait(dump []byte, truncated bool, r providerForkFailedReturn, before, after providerForkReturnPosition) providerForkWaitSnapshot {
	unavailable := providerForkWaitUnavailable()
	if r.pair == nil || truncated || !bytes.HasSuffix(dump, []byte("\n")) || before.id == 0 || before.id != after.id || before.id != r.bound.id || before.id != r.finished.id || before.phase == "ended" || after.phase == "ended" {
		return unavailable
	}
	var owner []byte
	state := ""
	matches := 0
	for _, block := range bytes.Split(dump, []byte("\n\n")) {
		header, _, _ := bytes.Cut(block, []byte("\n"))
		id, wait, ok := providerForkStackHeader(header)
		if id == before.id && !ok {
			return unavailable
		}
		if ok && id == before.id {
			matches++
			owner = block
			state = wait
		}
	}
	if matches != 1 || bytes.Contains(owner, []byte("frames elided")) || bytes.Contains(owner, []byte("stack unavailable")) {
		return unavailable
	}
	// Read function symbols only. Arguments, paths and all other owners are never
	// decoded or retained. Ordered chains exclude stale publication after Write.
	chain := func(names ...string) bool {
		remaining := owner
		for _, name := range names {
			found := false
			for len(remaining) > 0 {
				line, rest, _ := bytes.Cut(remaining, []byte("\n"))
				remaining = rest
				if bytes.HasPrefix(line, []byte(name+"(")) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	const ws = "github.com/coder/websocket."
	const caller = "github.com/aither64/dev-workspace/portal/cmd/workspace-portal.managedSmokeProxyReturn"
	if !chain(caller) {
		return unavailable
	}
	if before != after {
		return providerForkWaitSnapshot{"other_or_racing_wait", "unavailable"}
	}
	same := before == r.bound && before == r.finished
	networkWrite := state == "IO wait" && chain("internal/poll.runtime_pollWait", "internal/poll.(*FD).Write", "net.(*netFD).Write", "net.(*conn).Write", ws+"(*Conn).writeFrame", ws+"(*Conn).write", ws+"(*Conn).Write", caller)
	writerAdmission := state == "select" && chain(ws+"(*mu).lock", ws+"(*msgWriter).reset", ws+"(*Conn).writer", ws+"(*Conn).write", ws+"(*Conn).Write", caller)
	if before.phase == "downstream_write" && same && (networkWrite || writerAdmission) {
		return providerForkWaitSnapshot{"prior_return_write_wait", "same_call_at_boundaries"}
	}
	networkRead := state == "IO wait" && chain("internal/poll.runtime_pollWait", "internal/poll.(*FD).Read", "net.(*netFD).Read", "net.(*conn).Read", ws+"(*Conn).Read", caller)
	if before.phase == "upstream_read" && networkRead {
		span := "snapshot_only"
		if same {
			span = "same_call_at_boundaries"
		}
		return providerForkWaitSnapshot{"upstream_read_wait_at_snapshot", span}
	}
	return providerForkWaitSnapshot{"other_or_racing_wait", "snapshot_only"}
}

// These controls use actual selected runtime stacks and the real proxy. The
// raw-peer case deliberately drives observer callbacks with its validated Dial
// handshake/real sent ID; it does not prove Client.Request callback generation.
func TestManagedProviderForkFailureWaitSnapshot(t *testing.T) {
	t.Log("runtime_contract=" + runtime.Version() + " websocket_contract=v1.8.14")
	t.Run("prior_write_and_negatives", func(t *testing.T) {
		operation, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		release := make(chan struct{})
		received := make(chan struct{}, 1)
		peers := make(chan struct{}, 2)
		var connections atomic.Int32
		upstream := threadCommandAppServer(t, func(conn *websocket.Conn) error {
			ordinal := connections.Add(1)
			defer func() { conn.CloseNow(); peers <- struct{}{} }()
			request, err := threadCommandReadObject(conn)
			if err != nil {
				return nil
			}
			if err := threadCommandWriteObject(conn, map[string]any{"id": request["id"], "result": map[string]any{}}); err != nil {
				return nil
			}
			if ordinal == 1 {
				select {
				case <-release:
				case <-operation.Done():
					return nil
				}
				// Fixed finite frame and socket buffers belong ONLY to this control.
				if err := conn.Write(operation, websocket.MessageText, bytes.Repeat([]byte("x"), 768*1024)); err != nil {
					return nil
				}
			}
			for {
				if _, err := threadCommandReadObject(conn); err != nil {
					return nil
				}
				received <- struct{}{}
			}
		})
		root, err := os.MkdirTemp("/tmp", "pws-")
		if err != nil {
			t.Fatal("private socket setup")
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		o := &providerForkHistoryRoundTrip{}
		h := &managedSmokeHarness{t: t, ctx: operation, ordinarySocket: filepath.Join(root, "proxy.sock"), historyRoundTrip: o}
		h.startProxy(upstream)
		raw, err := h.proxyListener.SyscallConn()
		if err != nil {
			t.Fatal("private socket control")
		}
		socketErr := error(nil)
		if raw.Control(func(fd uintptr) {
			socketErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, 1024)
		}) != nil || socketErr != nil {
			t.Fatal("private send buffer control")
		}
		var clients []*websocket.Conn
		var transports []*http.Transport
		t.Cleanup(func() {
			cancel()
			for _, c := range clients {
				c.CloseNow()
			}
			for _, tr := range transports {
				tr.CloseIdleConnections()
			}
			if h.stopProxy() != nil {
				t.Error("proxy join")
			}
			for i := int32(0); i < connections.Load(); i++ {
				select {
				case <-peers:
				case <-time.After(time.Second):
					t.Error("upstream join")
				}
			}
		})
		prepare := func(id uint64) (*websocket.Conn, codex.RequestObservation, *providerForkHistoryPair) {
			tr := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, "unix", h.ordinarySocket)
				if err == nil {
					err = c.(*net.UnixConn).SetReadBuffer(1024)
					if err != nil {
						c.Close()
					}
				}
				return c, err
			}}
			transports = append(transports, tr)
			c, response, err := websocket.Dial(operation, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
			if err != nil {
				t.Fatal("actual raw Dial")
			}
			clients = append(clients, c)
			e := codex.RequestObservation{Phase: codex.RequestStarted, WebSocketAccept: response.Header.Get("Sec-WebSocket-Accept"), Generation: id, RequestID: id, Method: "thread/turns/list"}
			ctx, scope := o.begin(operation)
			o.observe(ctx, e)
			payload, _ := json.Marshal(map[string]any{"id": id, "method": "thread/turns/list"})
			if c.Write(operation, websocket.MessageText, payload) != nil {
				t.Fatal("raw request")
			}
			if _, _, err := c.Read(operation); err != nil {
				t.Fatal("raw preparation reply")
			}
			o.mu.Lock()
			var p *providerForkHistoryPair
			if o.current != nil {
				p = o.current.pair
			}
			o.mu.Unlock()
			e.Phase = codex.RequestFinished
			o.observe(ctx, e)
			if _, wait := o.finishFailure(scope, nil); wait != nil || p == nil {
				t.Fatal("success retained failure or pair absent")
			}
			return c, e, p
		}
		first, event, pair := prepare(41)
		_, _, other := prepare(42)
		if err := managedSmokeWait(operation, time.Second, func(context.Context) (bool, error) {
			o.mu.Lock()
			defer o.mu.Unlock()
			return pair.returning.id != 0 && other.returning.id != 0 && pair.returning.id != other.returning.id, nil
		}); err != nil {
			t.Fatal("same-function self-owner identities")
		}
		close(release)
		if err := managedSmokeWait(operation, time.Second, func(context.Context) (bool, error) {
			o.mu.Lock()
			defer o.mu.Unlock()
			return pair.returning.phase == "downstream_write", nil
		}); err != nil {
			t.Fatal("prior downstream write not entered")
		}
		call, stop := context.WithTimeout(operation, 150*time.Millisecond)
		defer stop()
		scoped, scope := o.begin(call)
		event.Phase = codex.RequestStarted
		event.RequestID = 43
		o.observe(scoped, event)
		payload := []byte(`{"id":43,"method":"thread/turns/list"}`)
		if first.Write(call, websocket.MessageText, payload) != nil {
			t.Fatal("measured raw request")
		}
		select {
		case <-received:
		case <-operation.Done():
			t.Fatal("actual forwarding absent")
		}
		<-call.Done()
		event.Phase = codex.RequestFinished
		event.Failed = true
		o.observe(scoped, event)
		_, record := o.finishFailure(scope, context.DeadlineExceeded)
		if record == nil || record.pair != pair {
			t.Fatal("final failed owner absent")
		}
		defer func() { *record = providerForkFailedReturn{} }()
		o.mu.Lock()
		before := pair.returning
		o.mu.Unlock()
		var dump [256 * 1024]byte
		n := runtime.Stack(dump[:], true)
		defer clear(dump[:])
		o.mu.Lock()
		after := pair.returning
		o.mu.Unlock()
		if got := providerForkClassifyWait(dump[:n], n == len(dump), *record, before, after); got.wait != "prior_return_write_wait" || got.span != "same_call_at_boundaries" {
			t.Fatal("actual selected write wait contract unsupported", got)
		}
		for _, fault := range []string{"changed_step", "wrong_owner", "ended", "truncated", "unsupported", "duplicate_header"} {
			b, a := before, after
			data := dump[:n]
			truncated := false
			switch fault {
			case "changed_step":
				a.step++
			case "wrong_owner":
				o.mu.Lock()
				b.id = other.returning.id
				o.mu.Unlock()
				a.id = b.id
			case "ended":
				a.phase = "ended"
			case "truncated":
				truncated = true
			case "unsupported":
				data = []byte("goroutine unsupported\n")
			case "duplicate_header":
				data = []byte(fmt.Sprintf("goroutine %d [IO wait]:\n\ngoroutine %d [IO wait]:\n", b.id, b.id))
			}
			got := providerForkClassifyWait(data, truncated, *record, b, a)
			if fault == "unsupported" || fault == "duplicate_header" {
				clear(data)
			}
			if got.wait == "prior_return_write_wait" {
				t.Fatal("negative admitted prior wait", fault)
			}
		}
		wrong := *record
		wrong.pair = other
		if got := wrong.capture(operation); got.wait != "unavailable" || wrong.pair != nil {
			t.Fatal("wrong pair borrowed owner")
		}
	})
	t.Run("real_client_read_and_retirement", func(t *testing.T) {
		operation, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		seen := make(chan struct{}, 1)
		upstream := threadCommandAppServer(t, func(conn *websocket.Conn) error {
			defer close(done)
			defer conn.CloseNow()
			if threadCommandHandshake(conn) != nil {
				return nil
			}
			for {
				if _, err := threadCommandReadObject(conn); err != nil {
					return nil
				}
				seen <- struct{}{}
			}
		})
		root, err := os.MkdirTemp("/tmp", "prs-")
		if err != nil {
			t.Fatal("private socket setup")
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		h := &managedSmokeHarness{t: t, ctx: operation, ordinarySocket: filepath.Join(root, "proxy.sock")}
		f := &managedProviderFork{t: t, smoke: h}
		h.ordinary = f.newOrdinaryClient(h.ordinarySocket)
		h.startProxy(upstream)
		t.Cleanup(func() {
			cancel()
			if h.stopProxy() != nil {
				t.Error("proxy join")
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("upstream join")
			}
		})
		if h.ordinary.Ensure(operation) != nil {
			t.Fatal("real client initialization")
		}
		call, stop := context.WithTimeout(operation, 100*time.Millisecond)
		defer stop()
		ctx, scope := f.historyRoundTrip.begin(call)
		err = h.ordinary.Request(ctx, "thread/turns/list", nil, nil)
		_, record := f.historyRoundTrip.finishFailure(scope, err)
		if err == nil || record == nil {
			t.Fatal("withheld real RPC owner absent")
		}
		select {
		case <-seen:
		default:
			t.Fatal("withheld request absent")
		}
		copyRecord := *record
		originalPair := record.pair
		if got := record.capture(operation); got.wait != "upstream_read_wait_at_snapshot" || got.span != "same_call_at_boundaries" || record.pair != nil {
			t.Fatal("actual selected read wait contract unsupported", got)
		}
		// Simulate a completed write whose phase publication was stale: the actual
		// linked owner is now in Read, so a write flag alone must never be positive.
		o := f.historyRoundTrip
		o.mu.Lock()
		saved := copyRecord.pair.returning
		copyRecord.pair.returning.phase = "downstream_write"
		copyRecord.bound = copyRecord.pair.returning
		copyRecord.finished = copyRecord.bound
		o.mu.Unlock()
		if got := copyRecord.capture(operation); got.wait == "prior_return_write_wait" {
			t.Fatal("completed-call stale publication became write wait")
		}
		o.mu.Lock()
		if o.current != nil || o.scope != nil {
			t.Error("retirement retained current scope")
		}
		o.mu.Unlock()
		o.mu.Lock() // restore only the synthetic publication fault, never I/O.
		if originalPair.returning.id == saved.id && originalPair.returning.step == saved.step {
			originalPair.returning = saved
		}
		o.mu.Unlock()
		h.ordinary.Close()
		canceled, stopCanceled := context.WithCancel(operation)
		stopCanceled()
		scoped, next := o.begin(canceled)
		err = h.ordinary.Request(scoped, "thread/turns/list", nil, nil)
		if _, wait := o.finishFailure(next, err); err == nil || wait != nil {
			t.Fatal("pre-start failure borrowed retired scope")
		}
	})
}

func TestManagedProviderForkContinuationHistorySemantics(t *testing.T) {
	const thread, marker = "public-continuation-thread", "public-continuation-marker"
	item := func(id, kind, text string) map[string]any {
		return map[string]any{"id": id, "type": kind, "text": text}
	}
	oldItem := item("public-old-item", "agentMessage", "public-old-content")
	input := map[string]any{"id": "public-input", "type": "userMessage", "content": []any{map[string]any{"type": "text", "text": marker}}}
	answer := item("public-answer", "agentMessage", "ordinary-smoke-completed")
	entries := []any{
		map[string]any{"turnId": "public-old-turn", "item": oldItem, "startedAtMs": json.Number("17000000000000001"), "completedAtMs": nil},
		map[string]any{"turnId": "public-new-turn", "item": input, "startedAtMs": nil, "completedAtMs": nil},
		map[string]any{"turnId": "public-new-turn", "item": answer, "startedAtMs": 2, "completedAtMs": 3},
	}
	turns := func(full bool) []any {
		view := "notLoaded"
		first, second := []any{}, []any{}
		if full {
			view = "full"
			first = []any{oldItem}
			second = []any{input, answer}
		}
		return []any{
			map[string]any{"id": "public-old-turn", "rootTurnId": "public-lineage", "status": "failed", "error": map[string]any{"message": "public-error"}, "startedAt": json.Number("17000000000000001"), "completedAt": 2, "durationMs": 3, "items": first, "itemsView": view},
			map[string]any{"id": "public-new-turn", "rootTurnId": "public-lineage", "status": "completed", "error": nil, "startedAt": 4, "completedAt": 5, "durationMs": 6, "items": second, "itemsView": view},
		}
	}
	stopped, done := make(chan struct{}), make(chan struct{})
	requests := 0
	var handlerError error
	var connections atomic.Int32
	socket := threadCommandAppServer(t, func(conn *websocket.Conn) (failure error) {
		if connections.Add(1) != 1 {
			conn.CloseNow()
			return nil
		}
		defer func() { handlerError = failure; close(done) }()
		defer conn.CloseNow()
		if err := threadCommandHandshake(conn); err != nil {
			return err
		}
		for {
			request, err := threadCommandReadObject(conn)
			if err != nil {
				select {
				case <-stopped:
					return nil
				default:
					return err
				}
			}
			requests++
			method, _ := request["method"].(string)
			params, _ := request["params"].(map[string]any)
			want := map[string]any{"threadId": thread, "limit": float64(100), "sortDirection": "asc"}
			result := map[string]any{}
			if requests == 13 {
				if method != "thread/turns/list" {
					return errors.New("idle method changed")
				}
				want["limit"], want["sortDirection"], want["itemsView"] = float64(1), "desc", "notLoaded"
				result["data"] = []any{map[string]any{"id": "public-new-turn", "status": "completed"}}
			} else {
				if requests > 12 {
					return errors.New("history added another observation")
				}
				full := (requests-1)/4 == 1
				position := (requests - 1) % 4
				pageTurns := turns(full)
				switch position {
				case 0, 1:
					if method != "thread/turns/list" {
						return errors.New("turn pagination order changed")
					}
					want["itemsView"] = "notLoaded"
					if full {
						want["itemsView"] = "full"
					}
					result["data"] = pageTurns[position : position+1]
					if position == 0 {
						result["nextCursor"] = "public-turn-page"
					} else {
						want["cursor"] = "public-turn-page"
					}
				case 2, 3:
					if method != "thread/items/list" {
						return errors.New("explicit item pagination order changed")
					}
					if position == 2 {
						result["data"] = entries[:1]
						result["nextCursor"] = "public-item-page"
					} else {
						want["cursor"] = "public-item-page"
						result["data"] = entries[1:]
					}
				}
			}
			if !reflect.DeepEqual(params, want) {
				return errors.New("selected reader request shape changed")
			}
			if err := threadCommandWriteObject(conn, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	client := codex.New(socket)
	joined := false
	join := func() {
		if joined {
			return
		}
		joined = true
		close(stopped)
		client.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("semantic handler join")
			return
		}
		if handlerError != nil {
			t.Error("semantic handler failed", handlerError)
		}
	}
	t.Cleanup(join)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wrapped := &workspacecodex.Client{Client: client}
	observed, err := readProviderForkContinuationHistory(ctx, wrapped, thread)
	if err != nil {
		t.Fatal("selected NotLoaded reader refused complete pages")
	}
	baseline, err := readProviderForkHistory(ctx, wrapped, thread)
	if err != nil {
		t.Fatal("production Full reader changed")
	}
	canonical := func(values []any) []json.RawMessage {
		var result []json.RawMessage
		for _, v := range values {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal("control JSON")
			}
			result = append(result, raw)
		}
		return result
	}
	if !reflect.DeepEqual(observed.Turns, canonical(turns(false))) || !reflect.DeepEqual(observed.Items, canonical(entries)) {
		t.Fatal("turn metadata or explicit item linkage/order/content changed")
	}
	if !reflect.DeepEqual(baseline.Turns, canonical(turns(true))) || !reflect.DeepEqual(baseline.Items, observed.Items) {
		t.Fatal("Full baseline or complete explicit items changed")
	}
	assertionContent := func(history providerForkHistory) bool {
		raw, _ := json.Marshal(history)
		return bytes.Contains(raw, []byte(marker)) && bytes.Contains(raw, []byte("ordinary-smoke-completed"))
	}
	turnBytes, _ := json.Marshal(observed.Turns)
	if bytes.Contains(turnBytes, []byte(marker)) || !assertionContent(observed) || !assertionContent(baseline) || reflect.DeepEqual(observed, baseline) {
		t.Fatal("assertion-equivalent content or raw representation distinction lost")
	}
	f := &managedProviderFork{t: t, smoke: &managedSmokeHarness{ctx: ctx, ordinary: client}}
	if failure := f.awaitHistoryWithReader(thread, marker, readProviderForkContinuationHistory); failure != "" {
		t.Fatal("complete continuation observation or independent idle refused")
	}
	join()
	if requests != 13 {
		t.Fatal("complete reader or independent idle request missing")
	}
}

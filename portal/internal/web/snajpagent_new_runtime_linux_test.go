package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestSnajpagentNewRuntimeProvisionsWorkerRequests(t *testing.T) {
	receipt := snajpagentNewFixture()
	receipt.Workspace = t.TempDir()
	config := []byte("fixture config\n")
	receipt.Snajpagent.ConfigDigest = planDigest(string(config))
	runtime := snajpagentNewRuntime{
		AppStorePath:  "/nix/store/" + strings.Repeat("x", 32) + "-fixture",
		HostStateRoot: filepath.Join(t.TempDir(), "runtime"),
		PackageRoot: func(_ context.Context, root, app string, register bool) error {
			if !register {
				t.Fatal("incomplete layout reached package root verification")
			}
			return os.Symlink(app, root)
		},
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	member := filepath.Join(spec.InstanceDirectory, "members", "lead")
	dotdir := filepath.Join(member, "dotdir")
	if err := provisionSnajpagentNew(t.Context(), runtime, spec, dotdir, config, true, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	ready := supervisor.Observation{
		Version: 1, Descriptor: spec.Descriptor, Digest: planDigest("fixture host launch"),
		BootID: "12345678-2222-4222-8222-123456789012", InvocationID: strings.Repeat("9", 32),
		PID: 123, PIDStart: "12345",
	}
	ref, err := supervisor.StageWorker(spec.InstanceDirectory, ready, spec.Worker)
	if err != nil || ref.Member != spec.Worker.Member || ref.RequestID != spec.Worker.ID {
		t.Fatalf("stage worker after provisioning: %+v, %v", ref, err)
	}

	requests := filepath.Join(member, "requests")
	if err := os.Rename(requests, filepath.Join(member, "fixture-saved-requests")); err != nil {
		t.Fatal(err)
	}
	if err := provisionSnajpagentNew(t.Context(), runtime, spec, dotdir, config, false, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verify-only accepted incomplete layout: %v", err)
	}
	if _, err := os.Lstat(requests); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verify-only changed the requests directory: %v", err)
	}
}

func TestSnajpagentNewRuntimeContinuesExactAcceptedInput(t *testing.T) {
	s, prepared, receipt, _ := snajpagentTextCompositionFixture(t)
	ctx := t.Context()
	peer := newSnajpagentCompositionPeer()
	provider := providerconfig.Config{
		GatewayBaseURL: "http://127.0.0.1:41234/v1",
		GatewayKeyFile: filepath.Join(t.TempDir(), "fixture-key"),
		Primary: providerconfig.Selection{
			Profile: receipt.Request.Profile,
			Model:   providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort},
		},
	}
	config, err := providerconfig.Prepare(provider)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(config.INI))
	_, fresh, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
	if err != nil || fresh == nil {
		t.Fatal(err)
	}

	runtime := snajpagentNewRuntime{
		AppStorePath: s.config.PackageRoot, HostStateRoot: filepath.Join(t.TempDir(), "runtime"),
		Provider: provider, host: peer, provision: fresh,
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	member := filepath.Join(spec.InstanceDirectory, "members", "lead")
	dotdir := filepath.Join(member, "dotdir")
	if err := os.MkdirAll(spec.Worker.WorkingDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	rootCalls, renders, ownerChecks := 0, 0, 0
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		rootCalls++
		if root != spec.PackageRoot || app != s.config.PackageRoot || register != (rootCalls == 1) {
			return errors.New("unexpected GC root proof")
		}
		if register {
			if err := verifySnajpagentNewConfig(filepath.Join(member, "config.ini"), config.INI); err != nil {
				return err
			}
			return os.Symlink(app, root)
		}
		return nil
	}
	runtime.Render = func(_ context.Context, received snajpagentCreationReceipt) (string, error) {
		renders++
		if !received.sameRequest(receipt) {
			return "", errors.New("render received a different receipt")
		}
		return prepared.Wire, nil
	}
	originalRenderer := runtime.Render
	runtime.Render = func(context.Context, snajpagentCreationReceipt) (string, error) {
		return "different render", nil
	}
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("changed render = %v", err)
	}
	runtime.Render = originalRenderer
	runtime.Provider.GatewayBaseURL = "http://127.0.0.1:41235/v1"
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("changed provider source = %v", err)
	}
	runtime.Provider = provider
	if _, err := os.Stat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) || rootCalls != 0 || peer.started != 0 {
		t.Fatalf("rejected source provisioned or started: %v", err)
	}
	renders = 0

	peerDone := make(chan error, 1)
	id := receipt.Request.InitialInput.OperationID
	runtime.verifyOwner = func(_ context.Context, candidateDotdir, executable string, owner ownerlaunch.Owner) error {
		ownerChecks++
		if candidateDotdir != dotdir || executable != filepath.Join(runtime.AppStorePath, "bin", "snajpagent") || owner != peer.owner {
			return errors.New("wrong original owner projection")
		}
		if ownerChecks != 1 {
			return nil
		}
		sessionDir := filepath.Join(dotdir, "sessions", owner.SessionID)
		if err := os.MkdirAll(sessionDir, 0700); err != nil {
			return err
		}
		startSnajpagentNewRuntimePeer(t, sessionDir, peerDone, func(w *initialInputWirePeer, index int) error {
			if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
				return err
			}
			switch index {
			case 0:
				if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
					return err
				}
				return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": prepared.Wire},
					initialInputFrame{"type": "result", "id": id, "status": "pending"})
			case 1:
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
					return err
				}
			case 2:
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": id},
					initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}); err != nil {
					return err
				}
			}
			return w.closed()
		})
		return nil
	}
	progress, err := s.runSnajpagentNew(ctx, receipt, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("pending native input = %s, %v", progress.Phase, err)
	}
	path := s.snajpagentInitialInputPath(receipt)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	portalConfig := s.config
	s.Close()
	s, err = New(portalConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	checkRegistry := s.config.CheckWorkspaceRegistration
	s.config.CheckWorkspaceRegistration = func(context.Context, string, string) error { return errors.New("stale registration") }
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); err == nil || rootCalls != 1 || ownerChecks != 1 {
		t.Fatalf("stale registration reached root or owner: %v", err)
	}
	s.config.CheckWorkspaceRegistration = checkRegistry

	progress, err = s.runSnajpagentNew(ctx, receipt, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("unknown native input after restart = %s, %v", progress.Phase, err)
	}
	progress, err = s.runSnajpagentNew(ctx, receipt, runtime)
	if err != nil || progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 || progress.Input.Sequence != 25 {
		t.Fatalf("original committed input = %s, %v", progress.Phase, err)
	}
	awaitInitialInputPeer(t, peerDone)
	progress, err = s.runSnajpagentNew(ctx, receipt, runtime)
	if err != nil || progress.Phase != sessionlaunch.Ready {
		t.Fatalf("ready replay = %s, %v", progress.Phase, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, after) || renders != 1 || rootCalls != 3 || ownerChecks != 3 ||
		peer.started != 1 || peer.workersStarted != 1 {
		t.Fatalf("replayed an effect or rewrote evidence: render=%d root=%d owner=%d host=%d worker=%d err=%v",
			renders, rootCalls, ownerChecks, peer.started, peer.workersStarted, err)
	}
}

func TestSnajpagentNewProvisionRejectsColdRepair(t *testing.T) {
	s, prepared, receipt, _ := snajpagentTextCompositionFixture(t)
	ctx := t.Context()
	provider := providerconfig.Config{
		GatewayBaseURL: "http://127.0.0.1:41234/v1",
		GatewayKeyFile: filepath.Join(t.TempDir(), "fixture-key"),
		Primary: providerconfig.Selection{
			Profile: receipt.Request.Profile,
			Model:   providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort},
		},
	}
	config, err := providerconfig.Prepare(provider)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(config.INI))
	_, fresh, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
	if err != nil || fresh == nil {
		t.Fatalf("fresh receipt = %v, %v", fresh, err)
	}
	if _, adopted, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt); err != nil || adopted != nil {
		t.Fatalf("exact adopted receipt = %v, %v", adopted, err)
	}
	peer := newSnajpagentCompositionPeer()
	runtime := snajpagentNewRuntime{
		AppStorePath: s.config.PackageRoot, HostStateRoot: filepath.Join(t.TempDir(), "runtime"),
		Provider: provider, host: peer,
		Render: func(context.Context, snajpagentCreationReceipt) (string, error) { return prepared.Wire, nil },
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	if err := os.MkdirAll(spec.Worker.WorkingDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	rootCalls := 0
	runtime.PackageRoot = func(_ context.Context, _, _ string, register bool) error {
		rootCalls++
		if !register {
			t.Error("missing retained root reached the store")
		}
		return errors.New("fixture interruption before root registration")
	}
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || rootCalls != 0 {
		t.Fatalf("adoption attempted provisioning: %v, %d root calls", err, rootCalls)
	}
	if _, err := os.Lstat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adoption created runtime state: %v", err)
	}
	runtime.provision = fresh
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || rootCalls != 1 {
		t.Fatalf("fresh interruption = %v, %d root calls", err, rootCalls)
	}
	configPath := filepath.Join(spec.InstanceDirectory, "members", "lead", "config.ini")
	before, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || rootCalls != 1 {
		t.Fatalf("used grant registered twice: %v, %d root calls", err, rootCalls)
	}
	portalConfig := s.config
	s.Close()
	s, err = New(portalConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || rootCalls != 1 {
		t.Fatalf("cold replay attempted provisioning: %v, %d root calls", err, rootCalls)
	}
	after, err := os.Stat(configPath)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) ||
		verifySnajpagentNewConfig(configPath, config.INI) != nil || peer.started != 0 || peer.workersStarted != 0 {
		t.Fatalf("cold replay changed config or launched: %v, host=%d worker=%d", err, peer.started, peer.workersStarted)
	}
	profile := s.config.HostProfile
	target, err := os.Readlink(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, profile+".replacement"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(profile+".replacement", profile); err != nil {
		t.Fatal(err)
	}
	if _, err := s.runSnajpagentNew(ctx, receipt, runtime); err == nil ||
		!strings.Contains(err.Error(), "superseded workspace package") || rootCalls != 1 {
		t.Fatalf("replaced profile reached root proof: %v, %d root calls", err, rootCalls)
	}
}

func startSnajpagentNewRuntimePeer(t *testing.T, directory string, done chan<- error, exchange func(*initialInputWirePeer, int) error) {
	t.Helper()
	startSnajpagentNewRuntimePeerConnections(t, directory, done, 3, exchange)
}

func startSnajpagentNewRuntimePeerConnections(t *testing.T, directory string, done chan<- error, connections int, exchange func(*initialInputWirePeer, int) error) {
	t.Helper()
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		dir.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		_ = dir.Close()
	})
	if err := os.Chmod(address, 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		for index := range connections {
			conn, err := listener.AcceptUnix()
			if err != nil {
				done <- err
				return
			}
			if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err == nil {
				err = exchange(&initialInputWirePeer{conn}, index)
			}
			_ = conn.Close()
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
}

type pairedNewFixture struct {
	server    *Server
	prepared  snajpagentPreparedNew
	receipt   snajpagentCreationReceipt
	runtime   snajpagentNewRuntime
	spec      sessionlaunch.Spec
	peer      *snajpagentCompositionPeer
	scope     inputdelivery.ManagedProvisionScope
	storeUses int
	owners    int
	renders   int
}

func newPairedNewFixture(t *testing.T, storeVersion int) *pairedNewFixture {
	t.Helper()
	return newPairedNewFixtureWithMenu(t, storeVersion, false)
}

func newPairedNewFixtureWithMenu(t *testing.T, storeVersion int, selectable bool) *pairedNewFixture {
	t.Helper()
	return newPairedNewFixtureWithProviderMode(t, storeVersion, selectable, false)
}

func newPairedNewFixtureWithProviderMode(t *testing.T, storeVersion int, selectable, mixed bool) *pairedNewFixture {
	t.Helper()
	return newPairedNewFixtureWithGoals(t, storeVersion, selectable, mixed, false)
}

func newPairedNewFixtureWithGoals(t *testing.T, storeVersion int, selectable, mixed, automaticGoals bool) *pairedNewFixture {
	t.Helper()
	s, prepared, receipt, _ := snajpagentCompositionFixture(t)
	receipt.Request.HostProvider = "fixture-gateway"
	preparation := &prepared.Preparation
	receipt.Request.InitialInput.AttachmentIDs = []string{}
	receipt.Request.InitialInput.PayloadDigest = receipt.Request.InitialInput.digest()
	preparation.Snapshot.Input.Attachments = []string{}
	prepared.Wire = receipt.Request.InitialInput.Text
	receipt.Request.InitialInput.WireSHA256 = planDigest(prepared.Wire)
	preparation.Snapshot.Goal = prepared.Wire
	preparation.Snapshot.Input.Provider = receipt.Request.HostProvider
	if mixed {
		preset := managedFullTeamFixture(2)
		preset.LeadModel, preset.LeadEffort = receipt.Request.Model, receipt.Request.Effort
		for i := range preset.Members {
			preset.Members[i].Model, preset.Members[i].Effort = preset.LeadModel, preset.LeadEffort
		}
		team, err := freezeSnajpagentNewTeam(preset, nil)
		if err != nil {
			t.Fatal(err)
		}
		receipt.Schema, receipt.Request.Team = snajpagentTeamNewReceiptSchema, team
		receipt.Snajpagent.IRCControlVersion, receipt.Snajpagent.NativeTeamFallback = 2, true
		preparation.Snapshot.Input.Team = preparationValue{true, preset.ID}
		preparation.Snapshot.Input.Catalog = preparationValue{true, preset.CatalogDigest}
		preparation.Snapshot.ManagedTeam = team
		preparation.Schema, preparation.InputVersion = managedTeamPreparationSchema, managedTeamPreparationSchema
	}
	if automaticGoals {
		preparation.Snapshot.Input.AutomaticGoals = &automaticGoals
		receipt.Request.AutomaticGoal, receipt.Snajpagent.GoalPolicyV1 = true, true
	}
	preparation.InputDigest = versionedPreparationDigest(preparation.Snapshot.Input, preparation.InputVersion)
	preparation.SnapshotDigest = preparationDigest(preparation.Snapshot)
	receipt.Request.PreparationDigest = preparation.SnapshotDigest
	services, provider, _ := installedWorkerFixture(t, s, receipt.Request)
	provider.GatewayExactTokenCountOff = true
	var preparedConfig providerconfig.Prepared
	var err error
	switch {
	case mixed:
		menu := fullFallbackTestMenu(provider, receipt.Request.HostProvider)
		menu.Profiles[0].Models[0].Efforts = []string{receipt.Request.Effort}
		services.SelectionMenu, services.ManagedSessionV1 = &menu, true
		services.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
		services.CheckNativeTeam = services.CheckTeam
		services.CheckNativeTeamFallback = services.CheckTeam
		services.CheckNativeTeamGoals, services.CheckGoalPolicy = services.CheckTeam, services.CheckTeam
		services.CheckProviderMenu = services.CheckTeam
		preparedConfig.INI, err = prepareSnajpagentFullFallbackConfig(provider, "lead", &menu)
	case selectable:
		menu := testSnajpagentSelectionMenu()
		menu.Initial = provider.Primary
		gateway := &menu.Profiles[0]
		gateway.HostProvider, gateway.KeyFile = receipt.Request.HostProvider, provider.GatewayKeyFile
		gateway.BaseURL, gateway.EndpointSHA256 = provider.GatewayBaseURL, planDigest(provider.GatewayBaseURL)
		gateway.Models = []providerconfig.LaunchModel{{ID: receipt.Request.Model, Efforts: []string{receipt.Request.Effort}}}
		services.SelectionMenu, services.ManagedSessionV1 = &menu, true
		services.CheckProviderMenu = func(ctx context.Context) error { return ctx.Err() }
		receipt.Snajpagent.GoalPolicyV1 = true
		preparedConfig, err = providerconfig.PrepareSelectable(provider, menu)
	default:
		preparedConfig, err = providerconfig.Prepare(provider)
	}
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(preparedConfig.INI))
	services.GatewayTurns = GatewayTurnsWrite
	f := attachPairedNewFixture(t, s, prepared, receipt, services, provider, newSnajpagentCompositionPeer(), storeVersion)
	s.config.SnajpagentNew = services
	f.runtime.SelectionMenu = services.SelectionMenu
	if mixed {
		f.runtime.nativeTeamNew = true
		s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
		s.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{
			HostStateRoot: services.HostStateRoot,
			protected:     &snajpagentProtectedHistoryServices{checkPair: func(ctx context.Context) error { return ctx.Err() }},
		}}
		s.config.snajpagentWebNew = &snajpagentWebNew{runtime: f.runtime, gateway: services.GatewayProvider}
	}
	f.spec = newSnajpagentLaunchSpec(receipt, f.runtime)
	marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, receipt.Workspace)
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		t.Fatal(err)
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.ProvisionManaged(ctx, s.config.UserStateRoot, f.scope,
		gate, func(context.Context, inputdelivery.ManagedProvisionScope) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func attachPairedNewFixture(t *testing.T, s *Server, prepared snajpagentPreparedNew, receipt snajpagentCreationReceipt,
	services *SnajpagentNewServices, provider providerconfig.Config, peer *snajpagentCompositionPeer, storeVersion int) *pairedNewFixture {
	t.Helper()
	f := &pairedNewFixture{server: s, prepared: prepared, receipt: receipt, peer: peer,
		scope: inputdelivery.ManagedProvisionScope{
			Workspace: receipt.Workspace, WorkspaceName: receipt.WorkspaceName, StoreVersion: storeVersion,
		}}
	ctx := t.Context()
	var provision *snajpagentProvisionGrant
	if s.snajpagentGatewayTurns() == "" && receipt.Request.Team == nil {
		_, accepted, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
		if err != nil || accepted == nil {
			t.Fatalf("private fixture acceptance: %v", err)
		}
		provision = accepted
	} else {
		// Seed an independently accepted receipt for the second slug. The
		// legacy acceptance helper carries no paired write grant.
		transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		err = s.withSnajpagentDestination(ctx, transition, receipt, func() error {
			return s.publishSnajpagentCreationReceipt(receipt)
		})
		if err != nil {
			t.Fatal(err)
		}
		_, raw, err := s.readSnajpagentCreationReceipt(receipt.Request.Slug)
		if err != nil {
			t.Fatal(err)
		}
		provision = &snajpagentProvisionGrant{server: s, receiptSHA: planDigest(string(raw))}
	}
	f.runtime = snajpagentNewRuntime{
		AppStorePath: s.config.PackageRoot, HostStateRoot: services.HostStateRoot, Provider: provider,
		host: peer, gatewayTurns: services.GatewayTurns, provision: provision,
		PackageRoot: func(_ context.Context, root, app string, register bool) error {
			if register {
				return os.Symlink(app, root)
			}
			return nil
		},
		Render: func(_ context.Context, got snajpagentCreationReceipt) (string, error) {
			f.renders++
			if !receipt.sameRequest(got) {
				return "", sessionlaunch.ErrConflict
			}
			return prepared.Wire, nil
		},
		managedPolicy: func(ctx context.Context, got snajpagentCreationReceipt) error {
			if !receipt.sameRequest(got) {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
		openProvisionedDelivery: func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
			managed, err := inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, f.scope, func(ctx context.Context, run func() error) error {
				f.storeUses++
				return gate(ctx, run)
			})
			return snajpagentDeliveryStore{managed: managed, scope: f.scope}, err
		},
		verifyOwner: func(context.Context, string, string, ownerlaunch.Owner) error {
			f.owners++
			return sessionlaunch.ErrHeld
		},
	}
	f.spec = newSnajpagentLaunchSpec(receipt, f.runtime)
	if err := os.MkdirAll(f.spec.Worker.WorkingDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *pairedNewFixture) stage(t *testing.T) sessionlaunch.Progress {
	t.Helper()
	ctx := t.Context()
	dotdir := filepath.Join(f.spec.InstanceDirectory, "members", "lead", "dotdir")
	ini, err := snajpagentAcceptedProvider(f.runtime.Provider, f.receipt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := provisionSnajpagentNew(ctx, f.runtime, f.spec, dotdir, ini, true, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	progress, err := f.server.withSnajpagentCreationController(ctx, f.receipt, f.spec, f.peer, f.peer,
		func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
			return controller.Continue(ctx, f.spec)
		})
	if err != nil || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("fixture lead = %s, %v", progress.Phase, err)
	}
	return progress
}

func (f *pairedNewFixture) seedCollision(t *testing.T, progress sessionlaunch.Progress, retired bool) {
	t.Helper()
	ctx := t.Context()
	transition, unlock, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := f.server.requireRegisteredWorkspace(ctx, transition); err != nil {
		t.Fatal(err)
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.OpenProvisionedManaged(ctx, f.server.config.UserStateRoot, f.scope, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	ref := snajpagentRetainedInitialInputRef(progress, f.receipt)
	claim := snajpagentDeliveryClaim{Recipient: ref.Conversation, Owner: ref.Owner, RequestID: ref.OperationID}
	row := managedLeadReservation(claim)
	if won, err := store.CAS(ctx, nil, row, managedLeadAdmission(claim, row)); err != nil || !won {
		t.Fatalf("seed native tuple = %t, %v", won, err)
	}
	if retired {
		retired := row
		retired.Retired = true
		if won, err := store.CAS(ctx, &row, retired, managedLeadAdmission(claim, retired)); err != nil || !won {
			t.Fatalf("retire native tuple = %t, %v", won, err)
		}
	}
}

func (f *pairedNewFixture) wirePeer(t *testing.T, connections, wantGateCalls int, run func(*initialInputWirePeer, int) error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	f.runtime.verifyOwner = func(_ context.Context, dotdir, executable string, owner ownerlaunch.Owner) error {
		f.owners++
		if dotdir != filepath.Join(f.spec.InstanceDirectory, "members", "lead", "dotdir") ||
			executable != filepath.Join(f.spec.Descriptor.AppStorePath, "bin", "snajpagent") || owner != f.peer.owner {
			return sessionlaunch.ErrConflict
		}
		if f.owners != 1 {
			return nil
		}
		if f.storeUses != wantGateCalls {
			return fmt.Errorf("store has not closed after the claim checks: %d gate calls, want %d", f.storeUses, wantGateCalls)
		}
		directory := filepath.Join(dotdir, "sessions", owner.SessionID)
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		startSnajpagentNewRuntimePeerConnections(t, directory, done, connections, run)
		return nil
	}
	return done
}

func (f *pairedNewFixture) exchange(w *initialInputWirePeer, state bool) error {
	owner := f.peer.owner
	if !state {
		return w.hello(owner.SessionID, owner.InstanceID)
	}
	features := []string{"observe", "control", "submit", "receipts", sessionview.GoalPauseCapability}
	request := f.receipt.Request
	observation := initialInputFrame{
		"seq": 1, "end": 64, "sha256": strings.Repeat("a", 64), "schema": 4,
		"active": false, "active_turn_id": nil, "provider": string(request.Profile),
		"model": request.Model, "effort": request.Effort, "service_tier": "",
		"active_goal_count": 0, "goal_set_revision": 0,
	}
	if f.receipt.Snajpagent.GoalPolicyV1 {
		features = append(features, sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability)
		observation[sessionview.GoalPolicyMarker] = initialInputFrame{
			"selectable": false, "policy_generation": 0, "enabled": false, "phase": "active",
		}
	} else {
		observation["managed_new_off_v1"] = 1
	}
	if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
		"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
	}); err != nil {
		return err
	}
	return w.reply(initialInputFrame{"type": "state", "state": observation})
}

func (f *pairedNewFixture) run(ctx context.Context) (sessionlaunch.Progress, error) {
	return f.server.runSnajpagentNew(ctx, f.receipt, f.runtime)
}

func (f *pairedNewFixture) noIssuance(t *testing.T) {
	t.Helper()
	if _, err := f.server.readSnajpagentInitialInput(f.receipt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("held worker left a compound slot: %v", err)
	}
}

func TestSnajpagentPairedNewRequiresPrivateJoin(t *testing.T) {
	for _, name := range []string{"read", "unknown", "legacy-bit", "missing-policy", "wrong-policy", "missing-opener", "missing-provision",
		"standalone", "live-collision", "retired-collision", "withdrawn-after-observation"} {
		t.Run(name, func(t *testing.T) {
			f := newPairedNewFixture(t, 1)
			s, ctx := f.server, t.Context()
			want, uses, owners := sessionlaunch.ErrHeld, 0, 0
			switch name {
			case "read":
				s.config.SnajpagentNew.GatewayTurns = GatewayTurnsRead
			case "unknown":
				s.config.SnajpagentNew.GatewayTurns = "other"
			case "legacy-bit":
				s.config.SnajpagentNew.GatewayTextV1 = true
			case "missing-policy":
				f.runtime.managedPolicy = nil
			case "wrong-policy":
				f.runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error { return sessionlaunch.ErrHeld }
			case "missing-opener":
				f.runtime.openProvisionedDelivery = nil
			case "missing-provision":
				f.stage(t)
				marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, f.receipt.Workspace)
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				uses = 1
			case "standalone":
				f.stage(t)
				endpoint := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
					t.Error("standalone paired wrapper resolved an endpoint")
					return nil, nil, sessionlaunch.ErrHeld
				}
				err := s.dispatchSnajpagentInitialInput(ctx, f.receipt, f.spec, f.peer, f.peer, f.prepared.Wire, endpoint)
				if !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatalf("standalone paired wrapper = %v", err)
				}
				f.noIssuance(t)
				return
			case "live-collision", "retired-collision":
				f.seedCollision(t, f.stage(t), name == "retired-collision")
				want, uses = errSnajpagentDeliveryClaimCollision, 5
			case "withdrawn-after-observation":
				f.stage(t)
				done := f.wirePeer(t, 1, 5, func(w *initialInputWirePeer, _ int) error {
					if err := f.exchange(w, true); err != nil {
						return err
					}
					return w.closed()
				})
				fresh := f.runtime.managedPolicy
				liveChecks := 0
				f.runtime.managedPolicy = func(ctx context.Context, got snajpagentCreationReceipt) error {
					if f.owners > 0 {
						liveChecks++
						// Two policy checks surround the provider check on
						// connection. Withdraw at the post-state action check.
						if liveChecks > 2 {
							return sessionlaunch.ErrHeld
						}
					}
					return fresh(ctx, got)
				}
				defer awaitInitialInputPeer(t, done)
				uses, owners = 5, 1
			}
			if _, err := f.run(ctx); !errors.Is(err, want) {
				t.Fatalf("paired New refusal = %v, want %v", err, want)
			}
			f.noIssuance(t)
			if f.storeUses != uses || f.owners != owners {
				t.Fatalf("store gate use=%d, owner resolutions=%d, want %d/%d", f.storeUses, f.owners, uses, owners)
			}
			if uses == 0 && (f.peer.started != 0 || f.peer.workersStarted != 0 || f.renders != 0) {
				t.Fatal("a cold ungranted worker started fresh work")
			}
		})
	}
}

func (f *pairedNewFixture) submit(w *initialInputWirePeer, status string) error {
	if err := f.exchange(w, true); err != nil {
		return err
	}
	if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
		return err
	}
	if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
		return err
	}
	id := f.receipt.Request.InitialInput.OperationID
	issuance, err := f.server.readSnajpagentInitialInput(f.receipt)
	if err != nil || issuance.Observation.OperationID != id || issuance.Wire != f.prepared.Wire {
		return fmt.Errorf("Submit without the exact compound issuance: %v", err)
	}
	frame := initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": f.prepared.Wire}
	if private := issuance.PrivateInput; private != nil {
		in := f.receipt.Request.InitialInput
		if len(in.AttachmentIDs) != 1 || in.Text != "" {
			return fmt.Errorf("unexpected file-only New fixture")
		}
		path := filepath.Join(f.server.uploadStore.Directory, "files", in.AttachmentIDs[0], "file.txt")
		if in.PrivateInputSHA256 != planDigest("0\x00"+path+"\x00") {
			return fmt.Errorf("New did not commit the file-only annotation")
		}
		frame["private_input"] = initialInputFrame{"visible_bytes": 0, "literals": []string{path}}
	} else if f.receipt.Request.InitialInput.PrivateInputSHA256 != "" {
		return fmt.Errorf("required private annotation did not survive issuance")
	}
	if err := w.expect(frame); err != nil {
		return err
	}
	return w.reply(f.nativeResult(status))
}

func (f *pairedNewFixture) nativeResult(status string) initialInputFrame {
	result := initialInputFrame{"type": "result", "id": f.receipt.Request.InitialInput.OperationID, "status": status}
	if status == "committed" {
		result["seq"], result["event"], result["draft_cleared"] = 25, "input_received", 0
	}
	return result
}

func (f *pairedNewFixture) passiveLookup(w *initialInputWirePeer, status string) error {
	if err := f.exchange(w, f.receipt.Snajpagent.GoalPolicyV1); err != nil {
		return err
	}
	if err := w.exchange(initialInputFrame{"type": "receipt", "id": f.receipt.Request.InitialInput.OperationID}, f.nativeResult(status)); err != nil {
		return err
	}
	return w.closed()
}

func (f *pairedNewFixture) prepareTracking(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	child := filepath.Join(f.server.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNAJPAGENT_TRACKING_TEST_RUBY", source)
	if err := os.WriteFile(child, []byte("#!/bin/sh\nexec ruby \"$SNAJPAGENT_TRACKING_TEST_RUBY\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runWebGit(t, "-C", f.receipt.Workspace, "init", "-q")
	if err := os.Remove(f.spec.Worker.WorkingDirectory); err != nil {
		t.Fatal(err)
	}
	_, err = f.server.withSnajpagentCreationControllerLocks(ctx, f.receipt, f.spec, f.peer, f.peer,
		func(ctx context.Context, _ *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
			return sessionlaunch.Progress{}, f.server.writeSnajpagentTracking(ctx, f.receipt, "prepare", locks)
		})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentPairedNewColdRecoveryAndTracking(t *testing.T) {
	f := newPairedNewFixture(t, 1)
	f.prepareTracking(t)
	ctx := t.Context()
	done := f.wirePeer(t, 3, 5, func(w *initialInputWirePeer, index int) error {
		switch index {
		case 0:
			return f.submit(w, "pending")
		case 1:
			return f.passiveLookup(w, "unknown")
		default:
			return f.passiveLookup(w, "committed")
		}
	})
	progress, err := f.run(ctx)
	if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved || f.storeUses != 5 || f.owners != 1 {
		t.Fatalf("first paired Pending = %s, %v; store=%d owner=%d", progress.Phase, err, f.storeUses, f.owners)
	}
	path := f.server.snajpagentInitialInputPath(f.receipt)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := f.server.config
	f.server.Close()
	config.SnajpagentNew.GatewayTurns = GatewayTurnsRead
	cold, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cold.Close)
	ini, err := os.ReadFile(filepath.Join(f.spec.InstanceDirectory, "members", "lead", "config.ini"))
	if err != nil || !bytes.Contains(ini, []byte("\nexact_token_count = false\n")) ||
		planDigest(string(ini)) != f.receipt.Snajpagent.ConfigDigest {
		t.Fatalf("paired worker did not launch its frozen count-off INI: %v", err)
	}
	// No caller-issued write, store or provisioning handle survives restart.
	f.runtime.openProvisionedDelivery, f.runtime.managedPolicy, f.runtime.provision = nil, nil, nil
	progress, err = cold.runSnajpagentNew(ctx, f.receipt, f.runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("cold unknown = %s, %v", progress.Phase, err)
	}
	progress, err = cold.runSnajpagentNew(ctx, f.receipt, f.runtime)
	if err != nil || progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 || progress.Input.Sequence != 25 {
		t.Fatalf("cold original commit = %s, %v", progress.Phase, err)
	}
	awaitInitialInputPeer(t, done)

	progress, err = cold.runTrackedSnajpagentNew(ctx, f.receipt, f.runtime)
	tracking, trackingErr := session.FindSnajpagentTracking(f.receipt.Workspace, f.receipt.Request.Slug)
	if err != nil || progress.Phase != sessionlaunch.Ready || trackingErr != nil || !matchesSnajpagentTracking(tracking, f.receipt, "ready") {
		t.Fatalf("read-only r3 repair = %s, %v; tracking: %v", progress.Phase, err, trackingErr)
	}
	assertManagedNewFile(t, path, original)
	if f.storeUses != 5 || f.owners != 3 || f.renders != 1 || f.peer.started != 1 || f.peer.workersStarted != 1 {
		t.Fatalf("cold recovery or tracking repair repeated fresh work: store=%d owners=%d render=%d host=%d worker=%d",
			f.storeUses, f.owners, f.renders, f.peer.started, f.peer.workersStarted)
	}
}

func (f *pairedNewFixture) sendClaim(ctx context.Context, id string, publish func(snajpagentDeliveryClaim) error) (resultErr error) {
	s, receipt := f.server, f.receipt
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	_, raw, err := s.readSnajpagentCreationReceipt(receipt.Request.Slug)
	if err != nil {
		return err
	}
	progress := sessionlaunch.Progress{Lead: f.peer.owner, Binding: session.BackendBinding{
		Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Backend: snajpagentNewBackend, SessionIncarnation: receipt.Snajpagent.SessionIncarnation,
	}}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	claim := snajpagentDeliveryClaim{Recipient: ref.Conversation, Owner: ref.Owner, RequestID: id}
	gate := func(_ context.Context, run func() error) error { return run() }
	managed, err := inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, f.scope, gate)
	if err != nil {
		return err
	}
	defer func() { resultErr = joinSnajpagentNewClose(resultErr, closeSnajpagentNewDelivery(ctx, managed)) }()
	store := snajpagentDeliveryStore{managed: managed, scope: f.scope}
	return s.withSnajpagentDeliveryClaim(ctx, transition, store, claim, func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if scope.WorkspaceName != receipt.WorkspaceName || scope.Workspace != receipt.Workspace || scope.Slug != receipt.Request.Slug {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return SnajpagentReceiptAdmission{
			DeletionHistorySHA256: receipt.DeletionHistorySHA256, ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw)),
		}, ctx.Err()
	}, nil, publish)
}

func TestSnajpagentPairedNewReciprocalSend(t *testing.T) {
	f := newPairedNewFixture(t, 2)
	f.prepareTracking(t)
	f.stage(t)
	ctx := t.Context()
	const otherID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	unexpected := func(snajpagentDeliveryClaim) error {
		t.Error("blocked Send reached publication")
		return sessionlaunch.ErrHeld
	}
	if err := f.sendClaim(ctx, otherID, unexpected); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Send without r3 = %v", err)
	}
	open := f.runtime.openProvisionedDelivery
	f.runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if err := f.sendClaim(wait, otherID, unexpected); !errors.Is(err, context.DeadlineExceeded) {
			return snajpagentDeliveryStore{}, fmt.Errorf("Send runtime SH passed the New EX: %v", err)
		}
		return open(ctx, gate)
	}
	exchange := func(f *pairedNewFixture) func(*initialInputWirePeer, int) error {
		return func(w *initialInputWirePeer, index int) error {
			if index == 0 {
				return f.submit(w, "committed")
			}
			return f.passiveLookup(w, "committed")
		}
	}
	done := f.wirePeer(t, 2, 6, exchange(f))
	progress, err := f.server.runTrackedSnajpagentNew(ctx, f.receipt, f.runtime)
	if err != nil || progress.Binding.Revision != 3 || f.storeUses != 6 {
		t.Fatalf("New wins runtime EX = %s, %v, store=%d", progress.Phase, err, f.storeUses)
	}
	awaitInitialInputPeer(t, done)
	if err := f.sendClaim(ctx, f.receipt.Request.InitialInput.OperationID, unexpected); !errors.Is(err, errSnajpagentDeliveryClaimCollision) {
		t.Fatalf("same native ID after r3 = %v", err)
	}

	receipt := f.receipt
	receipt.Request.Slug = "2026-12-11-other"
	receipt.Request.PreparationID = "87777777-7777-4777-8777-777777777777"
	receipt.ReceiptID = strings.Repeat("b", 64)
	receipt.DeletionHistorySHA256, err = session.CompletedRemovalHistory(receipt.Workspace, receipt.Request.Slug, f.server.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.HostInstanceID = "91111111-1111-4111-8111-111111111111"
	receipt.Snajpagent.HostRequestID = "92222222-2222-4222-8222-222222222222"
	receipt.Snajpagent.WorkerRequestID = "93333333-3333-4333-8333-333333333333"
	receipt.Snajpagent.SessionIncarnation, receipt.Snajpagent.LeadIncarnation = strings.Repeat("f", 64), strings.Repeat("4", 64)
	prepared := f.prepared
	snapshot := *prepared.Preparation.Snapshot
	snapshot.Input.CustomName = "other"
	prepared.Preparation.Snapshot = &snapshot
	prepared.Preparation.InputDigest = versionedPreparationDigest(snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(&snapshot)
	receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
	prepared.Preparation.Slug, prepared.Preparation.RequestID, prepared.Preparation.ReceiptID, prepared.Preparation.Epoch =
		receipt.Request.Slug, receipt.Request.PreparationID, receipt.ReceiptID, receipt.DeletionHistorySHA256
	peer := newSnajpagentCompositionPeer()
	peer.owner.SessionID, peer.owner.InstanceID, peer.owner.PID = strings.Repeat("5", 32), strings.Repeat("6", 32), 457
	other := attachPairedNewFixture(t, f.server, prepared, receipt, f.server.config.SnajpagentNew, f.runtime.Provider, peer, f.scope.StoreVersion)
	if other.spec.InstanceDirectory == f.spec.InstanceDirectory || other.peer.owner == f.peer.owner {
		t.Fatal("second slug shared the first instance")
	}
	secondWire := other.wirePeer(t, 2, 6, exchange(other))
	// The Send preflight has positively joined the original Ready lead and
	// retains runtime SH during publication. Exercise New while it is held.
	if err := f.sendClaim(ctx, otherID, func(snajpagentDeliveryClaim) error {
		wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := f.run(wait); !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("New runtime EX passed the Send SH: %v", err)
		}
		progress, err := other.run(ctx)
		if err == nil && (progress.Binding.Revision != 3 || other.storeUses != 6) {
			err = fmt.Errorf("different slug New = %s, store=%d", progress.Phase, other.storeUses)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	awaitInitialInputPeer(t, secondWire)
	if f.storeUses != 6 || f.owners != 2 || f.renders != 1 || other.owners != 2 || f.peer.started != 1 || other.peer.started != 1 {
		t.Fatalf("lock order repeated work or shared an owner: New1 %d/%d/%d, New2 %d/%d",
			f.storeUses, f.owners, f.renders, other.storeUses, other.owners)
	}
}

func TestSnajpagentPairedNewHoldsPendingSelectionOnOtherSlug(t *testing.T) {
	f := newPairedNewFixture(t, 2)
	progress := f.stage(t)
	ctx := t.Context()
	gate := func(_ context.Context, run func() error) error { return run() }
	managed, err := inputdelivery.OpenProvisionedManaged(ctx, f.server.config.UserStateRoot, f.scope, gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = managed.Close(context.WithoutCancel(ctx)) })
	store := snajpagentDeliveryStore{managed: managed, scope: f.scope}
	_, release, err := f.server.lockSnajpagentWriterClaims(ctx, store, unix.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer release()
		ref := snajpagentRetainedInitialInputRef(progress, f.receipt)
		ref.Conversation.Session.Slug = "2026-12-11-other"
		seedSnajpagentSelection(t, ctx, managed, ref.Conversation, ref.Owner, managedTestRequestID, strings.Repeat("e", 32), false)
		err = managed.Close(ctx)
	}()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(ctx); !errors.Is(err, errSnajpagentDeliveryClaimCollision) || f.owners != 0 {
		t.Fatalf("pending selection allowed New to reach the worker: %v, owners=%d", err, f.owners)
	}
	f.noIssuance(t)
	if err := probeSnajpagentClaimsExclusive(f.server); err != nil {
		t.Fatalf("held New leaked the directory lease: %v", err)
	}
}

func TestSnajpagentPairedNewReleasesClaimsOnCheckedCloseFailure(t *testing.T) {
	f := newPairedNewFixture(t, 2)
	f.stage(t)
	lostClose := errors.New("fixture could not confirm delivery close")
	open := f.runtime.openProvisionedDelivery
	f.runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		return open(ctx, func(ctx context.Context, run func() error) error {
			err := gate(ctx, run)
			if f.storeUses == 6 {
				if got := probeSnajpagentClaimsExclusive(f.server); !errors.Is(got, unix.EWOULDBLOCK) {
					t.Errorf("checked close lost the directory lease: %v", got)
				}
				return errors.Join(err, lostClose)
			}
			return err
		})
	}
	if _, err := f.run(t.Context()); !errors.Is(err, lostClose) || !errors.Is(err, sessionlaunch.ErrHeld) || f.owners != 0 {
		t.Fatalf("close failure reached New's input owner: %v, owners=%d", err, f.owners)
	}
	f.noIssuance(t)
	if err := probeSnajpagentClaimsExclusive(f.server); err != nil {
		t.Fatalf("failed close leaked the directory lease: %v", err)
	}
}

func TestSnajpagentPairedNewUnconfirmedCompoundSync(t *testing.T) {
	f := newPairedNewFixture(t, 2)
	f.stage(t)
	ctx := t.Context()
	lostSync := errors.New("fixture lost compound directory sync")
	syncs := 0
	f.server.preparationSync = func(dir string) error {
		syncs++
		if err := probeSnajpagentClaimsExclusive(f.server); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Errorf("provider could reserve before New issuance sync: %v", err)
		}
		issuance, err := f.server.readSnajpagentInitialInput(f.receipt)
		if dir != f.server.creationDirectory() || err != nil || issuance.Wire != f.prepared.Wire {
			t.Errorf("sync cut missed the compound publication: %v", err)
		}
		return lostSync
	}
	done := f.wirePeer(t, 2, 6, func(w *initialInputWirePeer, index int) error {
		if index == 0 {
			if err := f.exchange(w, true); err != nil {
				return err
			}
			return w.closed()
		}
		return f.passiveLookup(w, "unknown")
	})
	if _, err := f.run(ctx); !errors.Is(err, lostSync) || !errors.Is(err, sessionlaunch.ErrHeld) || syncs != 1 {
		t.Fatalf("unconfirmed compound publication = %v, syncs=%d", err, syncs)
	}
	if err := probeSnajpagentClaimsExclusive(f.server); err != nil {
		t.Fatalf("New retained the lock after uncertain publication: %v", err)
	}
	path := f.server.snajpagentInitialInputPath(f.receipt)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(ctx); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("unconfirmed compound received a fresh dispatch: %v", err)
	}
	awaitInitialInputPeer(t, done)
	assertManagedNewFile(t, path, original)
	if syncs != 1 || f.storeUses != 6 || f.owners != 2 || f.renders != 1 {
		t.Fatalf("passive recovery repeated fresh work: syncs=%d store=%d owners=%d renders=%d", syncs, f.storeUses, f.owners, f.renders)
	}
}

func pairedNewDeliveryFDs(t *testing.T, db string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		switch strings.TrimSuffix(target, " (deleted)") {
		case db, db + "-wal", db + "-shm", db + "-journal":
			count++
		}
	}
	return count
}

func TestSnajpagentPairedNewClosesUnboundStore(t *testing.T) {
	for _, name := range []string{"raw without scope", "raw with scope", "wrong version", "crossed name", "crossed workspace", "crossed state root"} {
		t.Run(name, func(t *testing.T) {
			version := 2
			raw := strings.HasPrefix(name, "raw ")
			if raw {
				version = 1
			}
			f := newPairedNewFixture(t, version)
			f.stage(t)
			ctx, s := t.Context(), f.server
			root := s.config.UserStateRoot
			scope := f.scope
			actualRoot := root
			if name == "crossed state root" {
				actualRoot = t.TempDir()
				if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(actualRoot, scope.Workspace)), 0700); err != nil {
					t.Fatal(err)
				}
				withFixtureTransition := func() (err error) {
					_, release, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
					if err != nil {
						return err
					}
					defer release()
					gate := func(_ context.Context, run func() error) error { return run() }
					managed, err := inputdelivery.ProvisionManaged(ctx, actualRoot, scope, gate,
						func(context.Context, inputdelivery.ManagedProvisionScope) error { return nil })
					return joinSnajpagentNewClose(err, closeSnajpagentNewDelivery(ctx, managed))
				}
				if err := withFixtureTransition(); err != nil {
					t.Fatal(err)
				}
			}
			db := inputdelivery.ManagedPath(actualRoot, scope.Workspace)
			var openFDs int
			f.runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
				counted := func(ctx context.Context, run func() error) error {
					f.storeUses++
					return gate(ctx, run)
				}
				if raw {
					managed, err := inputdelivery.OpenManaged(ctx, actualRoot, scope.Workspace, counted)
					openFDs = pairedNewDeliveryFDs(t, db)
					label := scope
					if name == "raw without scope" {
						label = inputdelivery.ManagedProvisionScope{}
					}
					return snajpagentDeliveryStore{managed: managed, scope: label}, err
				}
				managed, err := inputdelivery.OpenProvisionedManaged(ctx, actualRoot, scope, counted)
				openFDs = pairedNewDeliveryFDs(t, db)
				label := scope
				switch name {
				case "wrong version":
					label.StoreVersion = 0
				case "crossed name":
					label.WorkspaceName = "other"
				case "crossed workspace":
					label.Workspace = "/other"
				}
				return snajpagentDeliveryStore{managed: managed, scope: label}, err
			}
			progress, err := f.run(ctx)
			if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved ||
				progress.Lead != f.peer.owner || f.owners != 0 || f.peer.started != 1 || f.peer.workersStarted != 1 {
				t.Fatalf("unbound store reached an effect: phase=%s owner checks=%d error=%v", progress.Phase, f.owners, err)
			}
			f.noIssuance(t)
			wantCalls := 4
			if raw {
				wantCalls = 2
			}
			if openFDs == 0 || pairedNewDeliveryFDs(t, db) != 0 || f.storeUses != wantCalls {
				t.Fatalf("unbound handle was not closed before probes: initial FDs=%d, gate calls=%d, want %d", openFDs, f.storeUses, wantCalls)
			}
		})
	}
}

func TestSnajpagentPairedNewClosesStoreOnLateHold(t *testing.T) {
	for _, test := range []struct {
		name, fault string
		cancelled   bool
	}{
		{name: "withdrawn", fault: "registration"},
		{name: "cancelled", fault: "registration", cancelled: true},
		{name: "unproved provision record", fault: "provision"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPairedNewFixture(t, 2)
			f.stage(t)
			s := f.server
			db := inputdelivery.ManagedPath(s.config.UserStateRoot, f.receipt.Workspace)
			countDeliveryFDs := func() int { return pairedNewDeliveryFDs(t, db) }
			if open := countDeliveryFDs(); open != 0 {
				t.Fatalf("fixture started with %d open delivery descriptors", open)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			withdrawn := errors.New("fixture registration withdrawn after opening delivery")
			var failures, openAtFailure int
			want := error(withdrawn)
			if test.fault == "registration" {
				registered := s.config.CheckWorkspaceRegistration
				s.config.CheckWorkspaceRegistration = func(ctx context.Context, name, root string) error {
					// The owning connection opens before the third gate call.
					if f.storeUses < 3 {
						return registered(ctx, name, root)
					}
					failures++
					openAtFailure = countDeliveryFDs()
					if test.cancelled {
						cancel()
						return errors.Join(withdrawn, ctx.Err())
					}
					return withdrawn
				}
				if test.cancelled {
					want = context.Canceled
				}
			} else {
				want = os.ErrNotExist
				marker := inputdelivery.ManagedProvisionPath(s.config.UserStateRoot, f.receipt.Workspace)
				open := f.runtime.openProvisionedDelivery
				f.runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
					return open(ctx, func(ctx context.Context, run func() error) error {
						// Lose the record at the final validation in the opener.
						if f.storeUses == 3 {
							failures++
							openAtFailure = countDeliveryFDs()
							if err := os.Remove(marker); err != nil {
								t.Error(err)
							}
						}
						return gate(ctx, run)
					})
				}
			}
			_, err := f.run(ctx)
			if !errors.Is(err, sessionlaunch.ErrHeld) || !errors.Is(err, want) ||
				failures != 1 || openAtFailure == 0 {
				t.Fatalf("late delivery hold = %v, failures=%d, open at failure=%d", err, failures, openAtFailure)
			}
			f.noIssuance(t)
			if f.owners != 0 || f.peer.started != 1 || f.peer.workersStarted != 1 {
				t.Fatal("late delivery hold reached the native input owner or launched again")
			}
			if open := countDeliveryFDs(); open != 0 {
				t.Fatalf("late delivery hold retained %d delivery descriptors", open)
			}
			if f.storeUses != 4 {
				t.Fatalf("store gate calls=%d, want three open calls and close", f.storeUses)
			}
		})
	}
}

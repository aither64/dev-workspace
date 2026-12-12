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

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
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
	s, prepared, receipt, _ := snajpagentCompositionFixture(t)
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
	s, prepared, receipt, _ := snajpagentCompositionFixture(t)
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
		for index := range 3 {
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

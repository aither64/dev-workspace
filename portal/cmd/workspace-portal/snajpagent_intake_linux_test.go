package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func TestSnajpagentComposerServingRequiresDurableSend(t *testing.T) {
	for _, args := range [][]string{
		{"--durable-snajpagent-composer"},
		{"--durable-snajpagent-composer", "--durable-snajpagent-send", "--initialize-snajpagent-intake"},
	} {
		err := serve(args)
		if err == nil || err.Error() != "durable Composer requires durable Send serving without intake initialization" {
			t.Errorf("serve(%v) = %v", args, err)
		}
	}
	_, options := newServeFlagSet()
	if options.durableSnajpagentComposer {
		t.Fatal("Composer enabled by default")
	}
}

func TestSnajpagentIntakeServingBindsWritePair(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	options := serveOptions{
		workspace: t.TempDir(), workspaceName: "intake-fixture", userStateRoot: root, transitionLock: filepath.Join(root, "transition.lock"),
		serving: &portalServingSelection{
			executable: "/viewer/bin/workspace-portal", declaredPrimary: "/primary", previousPrimary: "/previous",
			freshManagedNew: true, check: func() error { return nil },
		},
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	installed := portalweb.SnajpagentNewServices{
		ManagedSessionV1: true, GatewayTurns: portalweb.GatewayTurnsWrite,
		CheckAuthority: check, CheckHistoryPair: check, CheckOperator: check,
		PairedLifecycleCLI: "/viewer/bin/dev-session",
		PairedWriter:       &portalweb.SnajpagentPairedWriter{PackageRoot: "/primary", Check: check},
	}
	registration := func(ctx context.Context, name, workspace string) error {
		if name != options.workspaceName || workspace != options.workspace {
			return errPortalServingSelection
		}
		return ctx.Err()
	}
	if err := checkSnajpagentIntakeServing(ctx, options, &installed, registration); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*portalweb.SnajpagentNewServices){
		func(got *portalweb.SnajpagentNewServices) { got.GatewayTurns = portalweb.GatewayTurnsRead },
		func(got *portalweb.SnajpagentNewServices) { got.PairedLifecycleCLI = "/primary/bin/dev-session" },
		func(got *portalweb.SnajpagentNewServices) { got.CheckOperator = nil },
		func(got *portalweb.SnajpagentNewServices) {
			got.PairedWriter = &portalweb.SnajpagentPairedWriter{PackageRoot: "/other", Check: check}
		},
	} {
		changed := installed
		change(&changed)
		if err := checkSnajpagentIntakeServing(ctx, options, &changed, registration); err == nil {
			t.Fatal("durable Send selection admitted a crossed writer, mode or CLI")
		}
	}
}

func TestSnajpagentIntakeExplicitInitializer(t *testing.T) {
	ctx := t.Context()
	options := serveOptions{userStateRoot: t.TempDir(), workspaceName: "intake-fixture", workspace: t.TempDir()}
	options.transitionLock = filepath.Join(options.userStateRoot, "transition.lock")
	lock, err := os.OpenFile(options.transitionLock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	check := func(ctx context.Context) error { return ctx.Err() }
	scope := inputdelivery.ManagedProvisionScope{WorkspaceName: options.workspaceName, Workspace: options.workspace, StoreVersion: 2}
	path := inputdelivery.ManagedProvisionPath(options.userStateRoot, options.workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := initializeSnajpagentIntake(ctx, options, check); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("init opened an unprovisioned store: %v", err)
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.ProvisionManaged(ctx, options.userStateRoot, scope, gate,
		func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	available := func(want bool) {
		t.Helper()
		store, err := inputdelivery.OpenProvisionedManaged(ctx, options.userStateRoot, scope, gate)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.IntakeAvailable(ctx)
		if errors.Join(err, store.Close(ctx)) != nil || got != want {
			t.Fatalf("intake available = %t, want %t (%v)", got, want, err)
		}
	}
	if err := initializeSnajpagentIntake(ctx, options, func(context.Context) error { return errPortalServingSelection }); err == nil {
		t.Fatal("initializer skipped current selection")
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := initializeSnajpagentIntake(ctx, options, check); err == nil {
		t.Fatal("initializer crossed a package transition")
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	available(false)
	if err := initializeSnajpagentIntake(ctx, options, check); err != nil {
		t.Fatal(err)
	}
	available(true)
}

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func checkSnajpagentIntakeServing(ctx context.Context, options serveOptions, installed *portalweb.SnajpagentNewServices,
	registration workspaceRegistrationReader,
) error {
	selection := options.serving
	if selection == nil || selection.check == nil || !selection.freshManagedNew || selection.declaredPrimary == "" ||
		installed == nil || !installed.ManagedSessionV1 || installed.GatewayTurns != portalweb.GatewayTurnsWrite ||
		installed.CheckOperator == nil ||
		installed.CheckHistoryPair == nil || installed.CheckAuthority == nil || installed.PairedLifecycleCLI == "" ||
		installed.PairedLifecycleCLI != selection.pairedLifecycleCLI() ||
		installed.PairedWriter == nil || installed.PairedWriter.PackageRoot != selection.declaredPrimary ||
		installed.PairedWriter.Check == nil || registration == nil ||
		options.transitionLock != filepath.Join(options.userStateRoot, "transition.lock") {
		return errPortalServingSelection
	}
	if err := errors.Join(selection.check(), registration(ctx, options.workspaceName, options.workspace),
		maintenance.RequireAdmission(options.userStateRoot, options.hostProfile, options.workspace),
		installed.CheckAuthority(ctx), installed.CheckHistoryPair(ctx), installed.PairedWriter.Check(ctx)); err != nil {
		return errPortalServingSelection
	}
	return ctx.Err()
}

func initializeSnajpagentIntake(ctx context.Context, options serveOptions, check func(context.Context) error) (result error) {
	lock, err := openPairedWriterIntakeFile(options.transitionLock)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return errPortalServingSelection
	}
	held, err := lock.Stat()
	if err != nil {
		return err
	}
	gate := func(ctx context.Context, run func() error) error {
		current, err := os.Lstat(options.transitionLock)
		if err != nil || !os.SameFile(held, current) || check(ctx) != nil {
			return errPortalServingSelection
		}
		return run()
	}
	store, err := inputdelivery.OpenProvisionedManaged(ctx, options.userStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: options.workspaceName, Workspace: options.workspace, StoreVersion: 2,
	}, gate)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	return store.InitializeIntake(ctx)
}
